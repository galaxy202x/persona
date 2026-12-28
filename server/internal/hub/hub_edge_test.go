package hub

import (
	"bytes"
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// The edge switches only after the updated binary is ready.
func TestUpdateHandsOverToTheEdge(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, target, execs := updatingHub(t, p, "release")
	type call struct {
		target string
		build  int64
	}
	calls := make(chan call, 1)
	h.upd.Handover = func(_ context.Context, target string, build int64) error {
		calls <- call{target, build}
		return nil
	}
	h.upd.StartWatch = func(string, string) error { t.Error("a watchdog was started behind the edge"); return nil }
	ctx := context.Background()
	requireNoError(t, resultError(h.upd.Check(ctx)))
	requireNoError(t, h.upd.Begin(ctx, false))
	receipt := receiveWithin(t, calls, 5*time.Second, "never handed over")
	requireThat(t, receipt.target == target && receipt.build == 202611021700, "unexpected handoff: %+v", receipt)
	if len(execs()) != 0 {
		t.Fatalf("exec'd %v behind the edge", execs())
	}
	if b, _ := os.ReadFile(target); !bytes.Equal(b, p.script) {
		t.Fatal("the new binary is not in place for the edge to start")
	}
	if ok, _ := update.Load(update.PendingPath(h.upd.Dir), &update.Pending{}); !ok {
		t.Fatal("no pending marker for the new slot to confirm")
	}
}

// The old hub resumes when the edge cannot start the new binary.
func TestUpdateTheEdgeCouldNotStart(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, target, _ := updatingHub(t, p, "release")
	h.upd.Handover = func(context.Context, string, int64) error { return errors.New("it exited (code 1)") }
	ctx := context.Background()
	requireNoError(t, resultError(h.upd.Check(ctx)))
	requireNoError(t, h.upd.Begin(ctx, false))
	waitForUpdate(t, h.upd, "the failure", func() bool { return h.upd.View().State == "failed" })
	if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" {
		t.Fatal("the old binary was not put back")
	}
	if _, err := os.Stat(update.PendingPath(h.upd.Dir)); !os.IsNotExist(err) {
		t.Fatal("the pending marker stayed")
	}
	hs := h.upd.Settings.History
	if len(hs) != 1 || hs[0].Result != "failed" || !strings.Contains(hs[0].Reason, "it exited (code 1)") || len(h.upd.Settings.Bad) != 0 {
		t.Fatalf("history %+v, bad %v", hs, h.upd.Settings.Bad)
	}
}

// A confirmed update tells the edge, whose own 3-minute check of it ends.
func TestUpdateConfirmTellsTheEdge(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, target, _ := updatingHub(t, p, "release")
	h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
	told := 0
	h.upd.EdgeConfirmed = func() { told++ }
	var attempts atomic.Int32
	h.upd.EdgeRefresh = func(context.Context, string) error {
		_, err := os.Stat(update.PendingPath(h.upd.Dir))
		if !os.IsNotExist(err) || h.upd.AdoptionUnresolved() || h.upd.View().State != "updated" {
			t.Error("edge refresh before confirmation cleanup")
		}
		if attempts.Add(1) == 1 {
			return hubedge.ErrBusy
		}
		return nil
	}
	pending := update.Pending{FromBuild: 202611021500, ToBuild: 202611021700, Target: target, Prev: target + ".prev", Online: []string{"box"}, InstallComplete: true}
	requireNoError(t, update.Save(update.PendingPath(h.upd.Dir), pending))
	h.upd.Confirm(t.Context(), pending)
	requireThat(t, told == 1, "the edge was told %d times", told)
	waitFor(t, "idle edge retry", func() bool { return attempts.Load() == 2 })
}

// A confirmation that finds the marker claimed for going back yields: nothing is recorded, published or told.
func TestUpdateConfirmYieldsToAClaimedRollback(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, target, _ := updatingHub(t, p, "release")
	h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
	h.upd.EdgeConfirmed = func() { t.Error("told the edge an update is confirmed while it goes back") }
	pending := update.Pending{FromBuild: 202611021500, ToBuild: 202611021700, Target: target, Prev: target + ".prev", Online: []string{"box"}}
	marker := update.PendingPath(h.upd.Dir)
	requireNoError(t, update.Save(marker, pending))
	h.upd.Confirmed.Store(false)
	requireNoError(t, update.ClaimPending(marker))
	h.upd.Confirm(t.Context(), pending)
	requireThat(t, !h.upd.Confirmed.Load() && h.upd.View().State != "updated", "confirmed a claimed update: %+v", h.upd.View())
	requireNoError(t, update.ReturnClaim(marker)) // the claim is still the supervisor's
}

func TestEdgeOffAllowsDockerAndKeepsWindowsAndEnvOptOut(t *testing.T) {
	t.Setenv("PERSONA_HOME", shortTempDir(t))
	t.Setenv(EnvEdge, "")

	why := edgeOff(update.Build{Version: "test", Channel: update.Docker})
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		if why != "" {
			t.Fatalf("edgeOff(Docker) on %s = %q, want empty (Docker edge enabled)", runtime.GOOS, why)
		}
		t.Setenv(EnvEdge, "0")
		if off := edgeOff(update.Build{Version: "test", Channel: update.Docker}); off != EnvEdge+"=0" {
			t.Fatalf("edgeOff with %s=0 = %q, want %s=0", EnvEdge, off, EnvEdge)
		}
	} else if why == "" {
		t.Fatalf("edgeOff on %s returned empty, want Windows/non-Unix disabled reason", runtime.GOOS)
	}
}

// Reproduces #10826 (HI-CE1) on the hub installer side: when handover returns hubedge.ErrBusy,
// the installer restores the old binary, returns to waiting_idle with the busy item visible,
// and retries handover once the hub becomes idle again.
func TestUpdateHandoverBusyReturnsToWaitingIdleAndRetries(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, target, _ := updatingHub(t, p, "release")
	var attempts atomic.Int32
	firstAttempt := make(chan struct{})
	secondAttempt := make(chan struct{})
	h.upd.Handover = func(context.Context, string, int64) error {
		if attempts.Add(1) == 1 {
			setSessions(m, proto.Session{SessionID: "s1", Title: "Working turn", Status: proto.StatusWorking})
			close(firstAttempt)
			return hubedge.ErrBusy
		}
		close(secondAttempt)
		return nil
	}

	ctx := context.Background()
	requireNoError(t, resultError(h.upd.Check(ctx)))
	requireNoError(t, h.upd.Begin(ctx, false))

	// Bounded like the waits below: an update that never reaches the handover fails the test with where it stood
	// instead of hanging the package (on Windows the fixture's #!/bin/sh binary does not run, so it stops at the check).
	waitForUpdate(t, h.upd, "the first handover attempt", func() bool {
		select {
		case <-firstAttempt:
			return true
		default:
			return false
		}
	})
	waitForUpdate(t, h.upd, "waiting_idle after busy handover", func() bool {
		v := h.upd.View()
		return v.State == "waiting_idle" && len(v.Busy) == 1
	})
	if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" {
		t.Fatalf("old binary was not restored while waiting for idle: %q", b)
	}
	if _, err := os.Stat(update.PendingPath(h.upd.Dir)); !os.IsNotExist(err) {
		t.Fatalf("pending marker stayed while waiting for idle: %v", err)
	}

	// Clearing the busy session lets the installer swap again and complete handover.
	setSessions(m, proto.Session{SessionID: "s1", Title: "Working turn", Status: proto.StatusIdle})
	select {
	case <-secondAttempt:
	case <-time.After(5 * time.Second):
		t.Fatal("installer did not retry handover after becoming idle")
	}
	if b, _ := os.ReadFile(target); string(b) != string(p.script) {
		t.Fatal("new binary was not installed on retry")
	}
}

// Reproduces #10826 (HI-CE1) limits after a busy handover abort: turning auto updates off stops
// an automatic update, repeated busy aborts respect the original manualIdle ceiling, and
// "Update now" overrides the idle wait and makes canHandoverIdle return true.
func TestUpdateHandoverBusyRespectsLimitsAndUpdateNow(t *testing.T) {
	t.Run("auto off", func(t *testing.T) {
		p := newPublisher(t, "v2-202611021700", 202611021700)
		h, m, target, _ := updatingHub(t, p, "release")
		h.upd.Handover = func(context.Context, string, int64) error {
			setSessions(m, proto.Session{SessionID: "s1", Title: "Working turn", Status: proto.StatusWorking})
			return hubedge.ErrBusy
		}
		ctx := context.Background()
		requireNoError(t, resultError(h.upd.Check(ctx)))
		go h.upd.Install(ctx, true)
		waitForUpdate(t, h.upd, "waiting_idle", func() bool { return h.upd.View().State == "waiting_idle" })

		off := false
		h.upd.Mu.Lock()
		h.upd.Settings.Auto = &off
		h.upd.Mu.Unlock()

		waitForUpdate(t, h.upd, "failed after auto off", func() bool { return h.upd.View().State == "failed" })
		if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" {
			t.Fatal("old binary was not restored")
		}
	})

	t.Run("manualIdle ceiling", func(t *testing.T) {
		p := newPublisher(t, "v2-202611021700", 202611021700)
		h, _, target, _ := updatingHub(t, p, "release")
		h.upd.IdleEvery = 15 * time.Millisecond
		h.upd.ManualIdle = 80 * time.Millisecond
		h.upd.Handover = func(context.Context, string, int64) error { return hubedge.ErrBusy }

		ctx := context.Background()
		requireNoError(t, resultError(h.upd.Check(ctx)))
		requireNoError(t, h.upd.Begin(ctx, false))

		waitForUpdate(t, h.upd, "failed at manualIdle ceiling", func() bool { return h.upd.View().State == "failed" })
		if b, _ := os.ReadFile(target); string(b) != "#!/bin/sh\necho old\n" {
			t.Fatal("old binary was not restored after manualIdle timeout")
		}
	})

	t.Run("update now", func(t *testing.T) {
		p := newPublisher(t, "v2-202611021700", 202611021700)
		h, m, _, _ := updatingHub(t, p, "release")
		var attempts atomic.Int32
		second := make(chan struct{})
		h.upd.Handover = func(context.Context, string, int64) error {
			if attempts.Add(1) == 1 {
				setSessions(m, proto.Session{SessionID: "s1", Title: "Working turn", Status: proto.StatusWorking})
				return hubedge.ErrBusy
			}
			close(second)
			return nil
		}
		ctx := context.Background()
		requireNoError(t, resultError(h.upd.Check(ctx)))
		requireNoError(t, h.upd.Begin(ctx, false))
		waitForUpdate(t, h.upd, "waiting_idle", func() bool { return h.upd.View().State == "waiting_idle" })
		if h.upd.CanHandoverIdle() == nil {
			t.Fatal("canHandoverIdle should be false while a session is working and now is false")
		}
		requireNoError(t, h.upd.Begin(ctx, true))
		if h.upd.CanHandoverIdle() != nil {
			t.Fatal("canHandoverIdle should be true once Update now is requested")
		}
		receiveWithin(t, second, 5*time.Second, "Update now did not retry handover")
	})
}

// Reproduces #10826 (HI-CE6): when confirm() rolls back and starting the old binary fails,
// the update settles to failed with the reason, clears the edge's confirmation timer, notifies
// the owner, leaves updateActiveLocked false, and does not falsely report rolled_back while the
// new build is still serving; the old version records the rollback when it actually runs.
func TestUpdateFailedRollbackSettlesAndDefersRollbackRecordToOldBuild(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, target, _ := updatingHub(t, p, "release")
	h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
	h.version = h.build.Version
	h.upd.ConfirmIn = 20 * time.Millisecond

	requireNoError(t, os.WriteFile(target+".prev", []byte("#!/bin/sh\necho old\n"), 0o755))
	requireNoError(t, os.WriteFile(target, p.script, 0o755))
	pending := update.Pending{
		FromVersion: "v1-202611021500", FromBuild: 202611021500,
		ToVersion: "v2-202611021700", ToBuild: 202611021700,
		Target: target, Prev: target + ".prev",
		Online: []string{"box"}, Started: time.Now(), Auto: true,
	}
	requireNoError(t, update.Save(update.PendingPath(h.upd.Dir), pending))

	m.mu.Lock()
	m.online = false // confirm will fail and attempt rollback
	m.mu.Unlock()

	var mu sync.Mutex
	var notes []string
	h.upd.Notify = func(title, body string) {
		mu.Lock()
		notes = append(notes, title+": "+body)
		mu.Unlock()
	}
	edgeConfirmed := 0
	h.upd.EdgeConfirmed = func() { edgeConfirmed++ }
	h.upd.Exec = func(string) error { return errors.New("old binary failed db check") }

	bootUpdater(t, h.upd)
	if h.upd.View().Confirmed {
		t.Fatal("confirmed before confirm() ran")
	}

	ctx := context.Background()
	h.upd.Confirm(ctx, pending)

	v := h.upd.View()
	if v.State != "failed" || !v.Confirmed {
		t.Fatalf("after failed rollback: state=%q confirmed=%v error=%q, want failed/true", v.State, v.Confirmed, v.Error)
	}
	if !strings.Contains(v.Error, "box") || !strings.Contains(v.Error, "old binary failed db check") {
		t.Fatalf("error missing confirm or rollback cause: %q", v.Error)
	}
	if edgeConfirmed != 1 {
		t.Fatalf("edgeConfirmed = %d, want 1", edgeConfirmed)
	}
	h.upd.Mu.Lock()
	active := h.upd.UpdateActiveLocked()
	hs := slices.Clone(h.upd.Settings.History)
	bad := slices.Clone(h.upd.Settings.Bad)
	h.upd.Mu.Unlock()
	if active {
		t.Fatal("updateActiveLocked remained true after failed rollback")
	}
	if len(hs) != 1 || hs[0].Result != "failed" || len(bad) != 0 {
		t.Fatalf("history = %+v, bad = %v, want one failed entry and empty bad list", hs, bad)
	}
	mu.Lock()
	gotNotes := slices.Clone(notes)
	mu.Unlock()
	if len(gotNotes) != 1 || !strings.Contains(gotNotes[0], "old binary failed db check") {
		t.Fatalf("owner notifications = %v, want 1 failure notification", gotNotes)
	}

	// While the new build is still serving, recordRolledBack (and periodic check) must NOT report a rollback
	// or remove rolledback.json.
	h.upd.RecordRolledBack(ctx)
	if _, err := os.Stat(update.RolledBackPath(h.upd.Dir)); err != nil {
		t.Fatalf("serving build removed rolledback.json before the old build ran: %v", err)
	}
	if v := h.upd.View(); v.State != "failed" {
		t.Fatalf("recordRolledBack on serving build overwrote state to %q", v.State)
	}
	mu.Lock()
	noteCountAfter := len(notes)
	mu.Unlock()
	if noteCountAfter != 1 {
		t.Fatalf("serving build sent a false rollback notification (total %d)", noteCountAfter)
	}

	// When the restored old build actually starts, it reads rolledback.json and records the rollback.
	old := newTestHub(t)
	old.build = update.Make("v1-202611021500", "release", "202611021500", p.srv.URL+"/dl")
	old.version = old.build.Version
	old.upd.Dir, old.upd.Client = h.upd.Dir, p.srv.Client()
	var oldNotes []string
	old.upd.Notify = func(title, body string) { oldNotes = append(oldNotes, body) }
	old.upd.RecordRolledBack(ctx)
	if _, err := os.Stat(update.RolledBackPath(h.upd.Dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old build did not consume rolledback.json: %v", err)
	}
	if old.upd.View().State != "rolled_back" || len(oldNotes) != 1 || !slices.Contains(old.upd.Settings.Bad, int64(202611021700)) {
		t.Fatalf("old build did not record rollback: state=%q notes=%v bad=%v", old.upd.View().State, oldNotes, old.upd.Settings.Bad)
	}
}

// Even when the database itself is unreachable (the trigger for rollback), a failed rollback still settles
// in-memory state, clears edge confirmation, and notifies the owner.
func TestUpdateFailedRollbackSettlesWhenDatabaseUnavailable(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, _, target, _ := updatingHub(t, p, "release")
	h.build = update.Make("v2-202611021700", "release", "202611021700", p.srv.URL+"/dl")
	h.version = h.build.Version
	h.upd.ConfirmIn = 20 * time.Millisecond
	h.store = &updateSettingsErrorStore{
		settingsStore: settingsStore{vals: map[string][]byte{}},
		readErr:       errors.New("database unavailable"),
		writeErr:      errors.New("database unavailable"),
	}
	requireNoError(t, os.WriteFile(target+".prev", []byte("#!/bin/sh\necho old\n"), 0o755))
	requireNoError(t, os.WriteFile(target, p.script, 0o755))
	pending := update.Pending{
		FromVersion: "v1-202611021500", FromBuild: 202611021500,
		ToVersion: "v2-202611021700", ToBuild: 202611021700,
		Target: target, Prev: target + ".prev",
		Online: []string{"box"}, Started: time.Now(),
	}
	requireNoError(t, update.Save(update.PendingPath(h.upd.Dir), pending))

	edgeConfirmed := 0
	h.upd.EdgeConfirmed = func() { edgeConfirmed++ }
	notified := 0
	h.upd.Notify = func(string, string) { notified++ }
	h.upd.Exec = func(string) error { return errors.New("old binary failed db check") }

	bootUpdater(t, h.upd)
	h.upd.Confirm(context.Background(), pending)

	v := h.upd.View()
	if v.State != "failed" || !v.Confirmed || edgeConfirmed != 1 || notified != 1 {
		t.Fatalf("failed rollback with DB down did not settle: state=%q confirmed=%v edgeConfirmed=%d notified=%d", v.State, v.Confirmed, edgeConfirmed, notified)
	}
}
