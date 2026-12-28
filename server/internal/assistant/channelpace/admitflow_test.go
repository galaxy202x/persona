package channelpace_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
)

type pendingHost struct {
	rows       []channelpace.PendingRow
	active     map[int64]bool
	launched   []int64
	reads      int
	failReads  bool
	loaded     bool
	markedLoad int
}

func (h *pendingHost) AdmissionsLoaded() bool { return h.loaded }
func (h *pendingHost) PendingRows(context.Context) ([]channelpace.PendingRow, error) {
	h.reads++
	if h.failReads {
		return nil, errors.New("read failed")
	}
	return h.rows, nil
}
func (h *pendingHost) AdmissionActive(seq int64) bool { return h.active[seq] }
func (h *pendingHost) LaunchPending(row channelpace.PendingRow) {
	h.launched = append(h.launched, row.Seq())
}
func (h *pendingHost) MarkAdmissionsLoaded() {
	h.loaded = true
	h.markedLoad++
}

func TestLoadPendingLaunchesNewRowsInSequenceOrderOnce(t *testing.T) {
	h := &pendingHost{
		rows: []channelpace.PendingRow{
			channelpace.NewPendingRow(1, "chat", "t1", 2),
			channelpace.NewPendingRow(2, "chat", "t1", 2),
			channelpace.NewPendingRow(3, "chat", "t2", 2),
		},
		active: map[int64]bool{2: true},
	}
	if err := channelpace.LoadPending(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 3}; !reflect.DeepEqual(h.launched, want) {
		t.Fatalf("launched %v, want %v in database sequence order", h.launched, want)
	}
	if h.markedLoad != 1 {
		t.Fatalf("marked loaded %d times", h.markedLoad)
	}
	if err := channelpace.LoadPending(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if h.reads != 1 || len(h.launched) != 2 {
		t.Fatalf("second load reread rows (%d) or relaunched %v", h.reads, h.launched)
	}
}

func TestLoadPendingReadFailureDoesNotMarkLoaded(t *testing.T) {
	h := &pendingHost{failReads: true}
	if err := channelpace.LoadPending(context.Background(), h); err == nil {
		t.Fatal("a failed pending read was reported as success")
	}
	if h.loaded || h.markedLoad != 0 || len(h.launched) != 0 {
		t.Fatalf("failed load changed state: loaded=%v marks=%d launched=%v", h.loaded, h.markedLoad, h.launched)
	}
}

type recoveryHost struct {
	pendingHost
	channelpace.NoticeHost
	locked        bool
	readLockState []bool
	logs          []string
}

func (h *recoveryHost) Lock()            { h.locked = true }
func (h *recoveryHost) Unlock()          { h.locked = false }
func (*recoveryHost) SweepTryLock() bool { return false }
func (h *recoveryHost) Logf(format string, args ...any) {
	h.logs = append(h.logs, format)
}
func (h *recoveryHost) PendingRows(ctx context.Context) ([]channelpace.PendingRow, error) {
	h.readLockState = append(h.readLockState, h.locked)
	return h.pendingHost.PendingRows(ctx)
}

func TestAdmissionFallbackRescansOnlyInactiveRows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var recovery channelpace.Recovery
		h := &recoveryHost{}
		recovery.Recover(t.Context(), h)
		h.rows = []channelpace.PendingRow{channelpace.NewPendingRow(1, "chat", "topic", 1), channelpace.NewPendingRow(2, "chat", "topic", 1)}
		h.active = map[int64]bool{1: true}
		recovery.Recover(t.Context(), h)
		if h.reads != 1 {
			t.Fatal("early rescan")
		}
		<-time.After(15 * time.Second)
		recovery.Recover(t.Context(), h)
		if !reflect.DeepEqual(h.launched, []int64{2}) {
			t.Fatalf("launched %v", h.launched)
		}
		// Initial load must hold the lock barrier; periodic rescan must query DB unlocked.
		if want := []bool{true, false}; !reflect.DeepEqual(h.readLockState, want) {
			t.Fatalf("PendingRows lock states = %v, want %v", h.readLockState, want)
		}
	})
}

func TestAdmissionFallbackFailureBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var recovery channelpace.Recovery
		h := &recoveryHost{}
		recovery.Recover(t.Context(), h) // initial load succeeds
		h.failReads = true
		<-time.After(15 * time.Second)
		recovery.Recover(t.Context(), h) // periodic rescan fails
		if h.reads != 2 || len(h.logs) != 1 {
			t.Fatalf("reads=%d logs=%d, want 2/1", h.reads, len(h.logs))
		}
		// A 5s tick after DB failure must not hammer the database.
		<-time.After(5 * time.Second)
		recovery.Recover(t.Context(), h)
		if h.reads != 2 {
			t.Fatalf("failed rescan retried early: reads=%d", h.reads)
		}
		// After the full 15s backoff elapses, rescan runs again.
		<-time.After(10 * time.Second)
		h.failReads = false
		h.rows = []channelpace.PendingRow{channelpace.NewPendingRow(3, "chat", "topic", 1)}
		recovery.Recover(t.Context(), h)
		if h.reads != 3 || !reflect.DeepEqual(h.launched, []int64{3}) {
			t.Fatalf("reads=%d launched=%v, want 3/[3]", h.reads, h.launched)
		}
	})
}
