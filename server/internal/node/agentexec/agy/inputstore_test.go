package agy

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type fakeLogFileInfo struct {
	name string
	size int64
	mod  time.Time
}

func (f fakeLogFileInfo) Name() string       { return f.name }
func (f fakeLogFileInfo) Size() int64        { return f.size }
func (f fakeLogFileInfo) Mode() fs.FileMode  { return 0o600 }
func (f fakeLogFileInfo) ModTime() time.Time { return f.mod }
func (f fakeLogFileInfo) IsDir() bool        { return false }
func (f fakeLogFileInfo) Sys() any           { return nil }

func TestInputStoreNilGuards(t *testing.T) {
	var s *inputStore
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	info := fakeLogFileInfo{name: "task.log", size: 12, mod: now}

	if got := s.messages("conv-1", t.TempDir(), now); len(got.Ended) != 0 || !got.Restart.IsZero() {
		t.Fatalf("nil messages = %+v, want empty", got)
	}
	if s.quietFor("p", info, now) {
		t.Fatal("nil quietFor = true, want false")
	}
	if s.isOver("p", info, now) {
		t.Fatal("nil isOver = true, want false")
	}
	s.markOver("p", info, now)
	if _, ok := s.scan("pane-1", now); ok {
		t.Fatal("nil scan = ok, want false")
	}
	s.setScan("pane-1", agyinput.NewPaneScan(now))
	if got := s.cardTask("card-1"); got != "" {
		t.Fatalf("nil cardTask = %q, want empty", got)
	}
	if _, ok := s.started("pane-1", now); ok {
		t.Fatal("nil started = ok, want false")
	}
	s.setStarted("pane-1", now, now)
	if _, ok := s.card("card-1", now); ok {
		t.Fatal("nil card = ok, want false")
	}
	s.keepCard("card-1", proto.Interaction{ID: "card-1"}, now)
	s.prune(now)

	var nonNil inputStore
	if nonNil.quietFor("p", nil, now) {
		t.Fatal("nil FileInfo quietFor = true, want false")
	}
	if nonNil.isOver("p", nil, now) {
		t.Fatal("nil FileInfo isOver = true, want false")
	}
	nonNil.markOver("p", nil, now)
}

func TestInputStoreBackwardClockHandling(t *testing.T) {
	t0 := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	info := fakeLogFileInfo{name: "task.log", size: 42, mod: t0}

	t.Run("quietFor_resets_since_on_backward_clock_without_dropping_over", func(t *testing.T) {
		var s inputStore
		if s.quietFor("log-1", info, t0) {
			t.Fatal("initial quietFor should be false")
		}
		s.markOver("log-1", info, t0)

		// Clock steps backward by 10 minutes; quietFor resets its baseline to backNow
		// so subsequent Quiet duration reaches quiet instead of stalling for 10 minutes.
		backNow := t0.Add(-10 * time.Minute)
		if s.quietFor("log-1", info, backNow) {
			t.Fatal("quietFor immediately after backward clock should be false")
		}
		if !s.isOver("log-1", info, backNow) {
			t.Fatal("backward clock reset in quietFor must preserve over marker")
		}
		if !s.quietFor("log-1", info, backNow.Add(agyinput.Quiet)) {
			t.Fatal("quietFor must become true once agyinput.Quiet elapses after backward clock jump")
		}
	})

	t.Run("scan_and_started_expire_on_backward_clock", func(t *testing.T) {
		var s inputStore
		s.setScan("pane-1", agyinput.NewPaneScan(t0))
		s.setStarted("pane-1", t0.Add(-time.Minute), t0)

		if _, ok := s.scan("pane-1", t0.Add(-time.Second)); ok {
			t.Fatal("scan must not return a cached entry when clock steps backward")
		}
		if _, ok := s.started("pane-1", t0.Add(-time.Second)); ok {
			t.Fatal("started must not return a cached entry when clock steps backward")
		}
	})

	t.Run("prune_evicts_all_maps_on_backward_clock", func(t *testing.T) {
		var s inputStore
		s.quietFor("log-1", info, t0)
		s.messages("conv-1", t.TempDir(), t0)
		s.setStarted("pane-1", t0, t0)
		s.setScan("pane-1", agyinput.NewPaneScan(t0))
		s.keepCard("card-1", proto.Interaction{ID: "card-1"}, t0)

		s.prune(t0.Add(-time.Second))

		if len(s.logs) != 0 || len(s.convs) != 0 || len(s.starts) != 0 || len(s.scans) != 0 || len(s.cards) != 0 {
			t.Fatalf("prune on backward clock left entries: logs=%d convs=%d starts=%d scans=%d cards=%d",
				len(s.logs), len(s.convs), len(s.starts), len(s.scans), len(s.cards))
		}
	})
}

func TestRapidInputStoreClockWindows(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var s inputStore
		t0 := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
		info := fakeLogFileInfo{name: "task.log", size: 100, mod: t0}

		s.setScan("p", agyinput.NewPaneScan(t0))
		s.setStarted("p", t0.Add(-time.Minute), t0)
		s.quietFor("l", info, t0)
		s.keepCard("c", proto.Interaction{ID: "c"}, t0)

		deltaSec := rapid.IntRange(-600, 600).Draw(rt, "deltaSec")
		t1 := t0.Add(time.Duration(deltaSec) * time.Second)
		elapsed := t1.Sub(t0)

		_, scanOK := s.scan("p", t1)
		wantScan := elapsed >= 0 && elapsed < agyinput.ScanKeep
		if scanOK != wantScan {
			rt.Fatalf("scan(delta=%v) = %v, want %v", elapsed, scanOK, wantScan)
		}

		_, startedOK := s.started("p", t1)
		wantStarted := elapsed >= 0 && elapsed < agyinput.StartKeep
		if startedOK != wantStarted {
			rt.Fatalf("started(delta=%v) = %v, want %v", elapsed, startedOK, wantStarted)
		}

		quiet1 := s.quietFor("l", info, t1)
		wantQuiet1 := elapsed >= agyinput.Quiet
		if quiet1 != wantQuiet1 {
			rt.Fatalf("quietFor(delta=%v) = %v, want %v", elapsed, quiet1, wantQuiet1)
		}
		if elapsed < 0 {
			// After a backward jump resets l.since to t1, waiting agyinput.Quiet must succeed.
			if !s.quietFor("l", info, t1.Add(agyinput.Quiet)) {
				rt.Fatalf("quietFor stalled after backward jump t1=%v", t1)
			}
		}

		s.prune(t1)
		// "c" and "p" were last seen at t0; prune uses keep=1m.
		wantPruned := elapsed < 0 || elapsed > time.Minute
		_, hasCard := s.cards["c"]
		_, hasScan := s.scans["p"]
		_, hasStart := s.starts["p"]
		if hasCard == wantPruned || hasScan == wantPruned || hasStart == wantPruned {
			rt.Fatalf("prune(delta=%v): hasCard=%v hasScan=%v hasStart=%v wantPruned=%v",
				elapsed, hasCard, hasScan, hasStart, wantPruned)
		}
	})
}

func TestRapidInputStorePruneAtConcurrentVsRollback(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var s inputStore
		t0 := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
		info := fakeLogFileInfo{name: "task.log", size: 100, mod: t0}

		// Entry written BEFORE the snapshot generation (subject to clock-rollback pruning).
		preOffsetSec := rapid.IntRange(-120, 120).Draw(rt, "preOffsetSec")
		preAt := t0.Add(time.Duration(preOffsetSec) * time.Second)
		s.markOver("pre-log", info, preAt)
		s.keepCard("pre-card", proto.Interaction{ID: "pre-card"}, preAt)
		s.setStarted("pre-pane", preAt, preAt)
		s.setScan("pre-pane", agyinput.NewPaneScan(preAt))

		snapGen := s.snapshotGen()

		// Entry written AFTER snapGen by a concurrent call (e.g. InputOrchAnswer with a later wall time).
		concDelaySec := rapid.IntRange(1, 300).Draw(rt, "concDelaySec")
		concAt := t0.Add(time.Duration(concDelaySec) * time.Second)
		s.markOver("conc-log", info, concAt)
		s.keepCard("conc-card", proto.Interaction{ID: "conc-card"}, concAt)
		s.setStarted("conc-pane", concAt, concAt)
		s.setScan("conc-pane", agyinput.NewPaneScan(concAt))
		s.messages("conc-conv", t.TempDir(), concAt)

		// Snapshot caller finishes later and prunes using its earlier t0 and snapGen.
		s.pruneAt(t0, snapGen)

		// Concurrent newer writes must NEVER be discarded regardless of concDelaySec.
		if !s.isOver("conc-log", info, concAt) {
			rt.Fatalf("pruneAt discarded concurrent over state (concDelay=%ds)", concDelaySec)
		}
		if _, ok := s.cards["conc-card"]; !ok {
			rt.Fatalf("pruneAt discarded concurrent card (concDelay=%ds)", concDelaySec)
		}
		if _, ok := s.starts["conc-pane"]; !ok {
			rt.Fatalf("pruneAt discarded concurrent start (concDelay=%ds)", concDelaySec)
		}
		if _, ok := s.scans["conc-pane"]; !ok {
			rt.Fatalf("pruneAt discarded concurrent scan (concDelay=%ds)", concDelaySec)
		}
		if _, ok := s.convs["conc-conv"]; !ok {
			rt.Fatalf("pruneAt discarded concurrent conv (concDelay=%ds)", concDelaySec)
		}

		// Pre-snapshot entries are pruned iff t0-preAt > 1m OR preAt > t0 (genuine clock rollback).
		wantPrePruned := t0.Sub(preAt) > time.Minute || t0.Before(preAt)
		_, hasPreLog := s.logs["pre-log"]
		_, hasPreCard := s.cards["pre-card"]
		_, hasPreStart := s.starts["pre-pane"]
		_, hasPreScan := s.scans["pre-pane"]
		if hasPreLog == wantPrePruned || hasPreCard == wantPrePruned || hasPreStart == wantPrePruned || hasPreScan == wantPrePruned {
			rt.Fatalf("pre-snapshot prune mismatch (preOffset=%ds): log=%v card=%v start=%v scan=%v wantPruned=%v",
				preOffsetSec, hasPreLog, hasPreCard, hasPreStart, hasPreScan, wantPrePruned)
		}
	})
}

func TestInputOrchCardsPrunePreservesConcurrentAnswerState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("InputOrchCards is disabled on Windows")
	}
	root := t.TempDir()
	conv := inputOrchTestID
	logDir := filepath.Join(root, "brain", conv, ".system_generated", "tasks")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "task-1.log")
	if err := os.WriteFile(logPath, []byte(inputOrchTestSignIn), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	msgDir := filepath.Join(root, "brain", conv, ".system_generated", "messages")
	if err := os.MkdirAll(msgDir, 0o700); err != nil {
		t.Fatal(err)
	}

	var store InputStore
	// Pre-seed logPath as already quiet so InputOrchCards reaches PaneProcesses, and
	// pre-populate an entry from a future clock before InputOrchCards starts.
	store.quietFor(logPath, info, time.Now().Add(-agyinput.Quiet-time.Second))
	staleInfo := fakeLogFileInfo{name: "stale.log", size: 7, mod: time.Now()}
	store.markOver("/stale/log", staleInfo, time.Now().Add(10*time.Minute))

	inScan := make(chan struct{})
	resumeScan := make(chan struct{})
	var pauseOnce sync.Once
	deps := InputOrchDeps{
		AgentName: inputOrchAgent,
		Store:     &store,
		AgentRows: func() []InputOrchAgent {
			return []InputOrchAgent{{ID: inputOrchTestRow, Agent: inputOrchAgent, Pane: inputOrchTestPane, Status: proto.StatusWorking}}
		},
		Conversation: func(id, pane string) string { return conv },
		RootFor:      func(string) string { return root },
		Tasks:        func(string, string, time.Time) BackgroundTasks { return BackgroundTasks{} },
		PaneProcesses: func(context.Context, string) ([]int, error) {
			pauseOnce.Do(func() {
				close(inScan)
				<-resumeScan
			})
			return nil, nil
		},
		ProcessStartTime: func(int) (time.Time, bool) { return time.Time{}, false },
		ProcessChildren:  func(context.Context) (map[int][]int, error) { return nil, nil },
		PaneTitle:        func(*proto.Session, string) {},
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = InputOrchCards(deps, context.Background())
	}()

	// Wait until InputOrchCards has captured its snapshotGen and now, then simulate a
	// concurrent InputOrchAnswer marking the log over and touching messages with a later timestamp.
	select {
	case <-inScan:
	case <-done:
		t.Fatal("InputOrchCards finished before reaching PaneProcesses")
	}
	later := time.Now().Add(5 * time.Second)
	store.markOver(logPath, info, later)
	store.messages(conv, msgDir, later)
	close(resumeScan)
	<-done

	if !store.isOver(logPath, info, later) {
		t.Fatal("InputOrchCards prune evicted over marker written by concurrent call")
	}
	store.mu.Lock()
	_, hasConv := store.convs[conv]
	_, hasStale := store.logs["/stale/log"]
	store.mu.Unlock()
	if !hasConv {
		t.Fatal("InputOrchCards prune evicted conversation message cache refreshed by concurrent call")
	}
	if hasStale {
		t.Fatal("InputOrchCards prune failed to evict pre-snapshot future-timestamp entry")
	}
}

func TestInputStoreMergeMessageNotesReattachesAfterPrune(t *testing.T) {
	var s inputStore
	t0 := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	orphan := &inputConvSeen{read: map[string]bool{}, ended: map[string]bool{}, seen: t0}
	s.convs = map[string]*inputConvSeen{"conv-1": orphan}

	// Simulate prune evicting conv-1 while disk I/O ran unlocked.
	s.prune(t0.Add(2 * time.Minute))
	if _, ok := s.convs["conv-1"]; ok {
		t.Fatal("expected prune to evict conv-1")
	}

	restartAt := t0.Add(30 * time.Second)
	s.mu.Lock()
	got := s.mergeMessageNotesLocked("conv-1", orphan, map[string]inputorchMessageNote{
		"m1.json": {Task: "task-1", Restart: restartAt},
	}, t0.Add(2*time.Minute+time.Second))
	s.mu.Unlock()

	if !got.Ended["task-1"] || !got.Restart.Equal(restartAt) {
		t.Fatalf("merged conv = %+v, want task-1 ended and restart=%v", got, restartAt)
	}
	if cur := s.convs["conv-1"]; cur == nil || !cur.read["m1.json"] || !cur.ended["task-1"] {
		t.Fatalf("expected conv-1 reattached with read/ended notes, got %+v", cur)
	}
}
