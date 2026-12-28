package resident

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/update"
)

// companionRecord is what a node process leaves about a companion it supervises for the next one, should it be killed
// outright with no hot exit to write a generation (a crash, SIGKILL): the exact runner, the output it applied and the
// adapter state a hot exit would have written. It holds no message text and no credentials. The next node makes a
// companion entry of it (importLegacyRunnerRecords) instead of reclaiming a runner that kept the companion alive.
type CompanionRecord = companionRecord
type companionRecord struct {
	Slot        *SlotReceipt    `json:"slot,omitempty"`
	Conv        string          `json:"conv"`
	Runtime     string          `json:"runtime"`
	ChildPID    int             `json:"child_pid,omitempty"`
	ChildStart  string          `json:"child_start,omitempty"`
	RunnerPID   int             `json:"runner_pid"`
	RunnerStart string          `json:"runner_start"`
	LastSeq     uint64          `json:"last_seq"`
	State       json.RawMessage `json:"state"`
}

// ReadCompanionRecords reads every companion record under dir, removing the unreadable ones and temporary files.
func ReadCompanionRecords(dir string, companionRuntime func(string) bool, logf func(string, ...any)) map[string]companionRecord {
	out := map[string]companionRecord{}

	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		conv, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || strings.HasPrefix(e.Name(), ".") {
			if strings.HasPrefix(e.Name(), ".tmp-") {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
			continue
		}
		path := filepath.Join(dir, e.Name())
		var rec companionRecord
		b, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(b, &rec)
		}
		if err == nil && rec.Conv != conv {
			err = errors.New("record names another companion")
		}
		if err == nil && !companionRuntime(rec.Runtime) {
			err = fmt.Errorf("no companion runtime %q", rec.Runtime)
		}
		if err != nil {
			logf("companion %s: unreadable handover record dropped: %v", conv, err)
			_ = os.Remove(path)
			continue
		}
		out[conv] = rec
	}
	return out
}

// Only a completed local detach carries this receipt. A periodic crash
// record alone must never turn an explicit stop into a transfer.
type SlotReceipt = slotReceipt
type slotReceipt struct {
	Version int
	At      time.Time
	Binary  string
}

func BinaryStamp(info os.FileInfo) string {
	dev, ino, ok := update.FileDevIno(info)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d:%d", dev, ino, info.Size(), info.ModTime().UnixNano())
}

// CompanionTransfer coordinates one runtime under exclusive socket ownership.
type CompanionTransfer = companionTransfer
type companionTransfer struct {
	DataDir, RecordDir, Runtime, Prefix string
	Records                             *RecordStore
	Logf                                func(string, ...any)
}

type AttachCompanion func(sessionhost.Hosted, CompanionRecord, *noderunner.Client, runnerproto.Metadata) error

func (t companionTransfer) Publish(meta runnerproto.Metadata, state []byte, cursor uint64, bin os.FileInfo, timeout time.Duration) bool {
	rec := companionRecord{Conv: meta.Conv, Runtime: meta.Runtime, RunnerPID: meta.PID, ChildPID: meta.ChildPID, ChildStart: meta.ChildStartTime, RunnerStart: meta.StartTime, LastSeq: cursor, State: state, Slot: &SlotReceipt{Version: 1, At: time.Now(), Binary: BinaryStamp(bin)}}
	data, err := json.Marshal(rec)
	if err == nil {
		err = t.Records.Write("companion:"+rec.Conv, filepath.Join(t.RecordDir, rec.Conv+".json"), data, nil)
	}
	if err == nil {
		return true
	}
	t.Logf("companion: handover record: %v", err)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if _, err := noderunner.Reclaim(ctx, t.DataDir, rec.Conv); err != nil {
		t.Logf("companion: reclaim after failed handover: %v", err)
	}
	return false
}

// The standalone socket lock is held before the first runtime hello.
// Reconcile even unreadable records against the live inventory. Never
// launch alongside a runner whose cleanup has not been confirmed.
func (t companionTransfer) Recover(ctx context.Context, possible bool, retire func(string, string), attach AttachCompanion) error {
	records := ReadCompanionRecords(t.RecordDir, func(id string) bool { return id == t.Runtime }, t.Logf)
	live, err := noderunner.RuntimeInventory(t.DataDir, t.Prefix, t.Runtime)
	if err != nil {
		return err
	}
	// A receipt or bound socket can outlive the metadata. Include every
	// rendezvous before deciding there is just one candidate to attach.
	seen := make(map[string]bool)
	for _, e := range live {
		seen[string(e.Conv)] = true
	}
	for conv := range records {
		if strings.HasPrefix(conv, t.Prefix) && !seen[conv] {
			live = append(live, sessionhost.Hosted{Conv: sessionhost.ConvID(conv)})
		}
	}
	for _, e := range live {
		conv := string(e.Conv)
		rec := records[conv]
		if len(live) == 1 && possible && e.Runtime == t.Runtime {
			if err := t.adopt(ctx, e, rec, attach); err == nil {
				return nil
			} else {
				t.Logf("companion: cannot take over %s: %v", conv, err)
			}
		}
		if err := t.cleanup(ctx, e, rec); err != nil {
			return fmt.Errorf("%s: %w", conv, err)
		}
		retire(t.DataDir, conv)
	}
	return nil
}

// A missing start mark does not prove exit. Only a conclusive absence
// or a different, verified start mark makes the recorded PID safe to forget.
func gone(pid int, start string) bool {
	if pid <= 1 {
		return true
	}
	id, known := osproc.IdentifyKnown(pid)
	if !known {
		return !osproc.Alive(pid)
	}
	want := (osproc.ProcIdentity{Start: start}).Canonical()
	return id.Start == "" || (want.Start != "" && !want.Matches(id))
}

// pendingExit retains the evidence needed for passive checks after the
// last active retry. No signal or record removal is safe in this state.
type pendingExit struct {
	error
	exited func() bool
}

func (t companionTransfer) cleanup(ctx context.Context, e sessionhost.Hosted, rec CompanionRecord) error {
	if e.Runtime == "" {
		exited := func() bool { return gone(rec.RunnerPID, rec.RunnerStart) && gone(rec.ChildPID, rec.ChildStart) }
		if !exited() {
			return &pendingExit{errors.New("missing metadata with a potentially live companion"), exited}
		}
	} else {
		// Reclaim removes metadata even when it cannot identify a child.
		// Do not call it until any unidentifiable PID has actually exited.
		for _, process := range []struct {
			pid   int
			start string
		}{{e.HostPID, e.HostStart}, {e.ChildPID, e.ChildStart}} {
			pid, start := process.pid, process.start
			if (osproc.ProcIdentity{Start: start}).Canonical().Start == "" && !gone(pid, start) {
				return &pendingExit{fmt.Errorf("still waiting for unverifiable pid %d", pid), func() bool { return gone(pid, start) }}
			}
		}
	}
	if _, err := noderunner.Reclaim(ctx, t.DataDir, string(e.Conv)); err != nil {
		return err
	}
	for !gone(e.ChildPID, e.ChildStart) || !gone(e.HostPID, e.HostStart) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

func (t companionTransfer) adopt(ctx context.Context, e sessionhost.Hosted, rec companionRecord, attach AttachCompanion) error {
	slot := rec.Slot
	if slot == nil || slot.Version != 1 || time.Since(slot.At) < 0 || time.Since(slot.At) >= time.Minute ||
		rec.Runtime != e.Runtime || rec.RunnerPID != e.HostPID || rec.RunnerStart != e.HostStart || e.ChildPID <= 1 || !(osproc.ProcIdentity{Start: e.ChildStart}).StillIs(e.ChildPID) {
		return errors.New("missing, stale or incompatible transfer")
	}
	client, meta, err := noderunner.Adopt(ctx, t.DataDir, rec.Conv, rec.RunnerPID, rec.RunnerStart, rec.LastSeq)
	if err != nil {
		return err
	}
	e.Companion, e.AdapterBlob, e.OutSeq = true, rec.State, rec.LastSeq
	if meta.Runtime != e.Runtime || meta.ChildPID != e.ChildPID || meta.ChildStartTime != e.ChildStart {
		_ = client.Close()
		return errors.New("companion identity changed during attach")
	}
	if err := attach(e, rec, client, meta); err != nil {
		_ = client.Close()
		return err
	}
	t.Logf("companion: took over %s (pid %d, seq %d)", rec.Conv, e.ChildPID, rec.LastSeq)
	return nil
}

// AwaitRecovery limits rapid retries. Once exhausted, wait for evidence of
// exit on a slower cadence instead of giving up or launching in parallel.
func (t companionTransfer) AwaitRecovery(ctx context.Context, err error, recover func(context.Context) error) bool {
	for attempt := 0; err != nil; attempt++ {
		delay := 10 * time.Second
		if attempt < 3 {
			delay = time.Second << attempt
		}
		if attempt <= 3 {
			t.Logf("companion startup blocked (next check in %s): %v", delay, err)
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
		}
		var pending *pendingExit
		if attempt >= 3 && errors.As(err, &pending) && !pending.exited() {
			continue
		}
		err = recover(ctx)
	}
	return true
}
