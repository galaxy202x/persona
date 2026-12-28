package collab

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/collabwire"
	"pgregory.net/rapid"
)

type failingKVCell struct {
	mu          sync.Mutex
	raw         []byte
	saves       int
	failOnSaveN int // 1-based save call to fail; 0 means never fail
	failErr     error
}

func (c *failingKVCell) load() ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.raw), nil
}

func (c *failingKVCell) save(b []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.saves++
	if c.failOnSaveN > 0 && c.saves == c.failOnSaveN {
		if c.failErr != nil {
			return c.failErr
		}
		return errors.New("injected kv save failure")
	}
	c.raw = slices.Clone(b)
	return nil
}

type eventLog struct {
	mu     sync.Mutex
	events []collabwire.CollabEvent
}

func (l *eventLog) add(ev collabwire.CollabEvent) {
	l.mu.Lock()
	l.events = append(l.events, ev)
	l.mu.Unlock()
}

func (l *eventLog) reset() {
	l.mu.Lock()
	l.events = nil
	l.mu.Unlock()
}

func (l *eventLog) snapshot() []collabwire.CollabEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

func setupAtomicReviewPanel(tb testing.TB, cell *failingKVCell, runner ReviewRunner) (*Engine, *MemoryStore, collabwire.Group, *eventLog) {
	tb.Helper()
	store, err := NewKVStore(cell.load, cell.save)
	if err != nil {
		tb.Fatalf("NewKVStore: %v", err)
	}
	evLog := &eventLog{}
	eng := NewEngine(store, WithReviewRunner(runner), WithEventListener(evLog.add))
	ctx := context.Background()
	g, err := eng.CreateGroup(ctx, collabwire.CreateGroupRequest{
		ID:            "grp_rp_atomic",
		Name:          "Review Panel Atomic",
		Topic:         "Atomic persistence",
		DefaultPolicy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeReviewPanel},
	})
	if err != nil {
		tb.Fatalf("CreateGroup: %v", err)
	}
	for _, m := range []collabwire.AddMemberRequest{
		{GroupID: g.ID, ParticipantID: "p_owner", DisplayName: "Owner", Kind: collabwire.ParticipantKindHuman, Role: collabwire.GroupMemberRoleOwner},
		{GroupID: g.ID, ParticipantID: "p_rev_a", DisplayName: "Rev A", Kind: collabwire.ParticipantKindCodingAgent, Role: collabwire.GroupMemberRoleReviewer},
		{GroupID: g.ID, ParticipantID: "p_rev_b", DisplayName: "Rev B", Kind: collabwire.ParticipantKindPersonaAgent, Role: collabwire.GroupMemberRoleReviewer},
	} {
		if _, err := eng.AddMember(ctx, m); err != nil {
			tb.Fatalf("AddMember(%s): %v", m.ParticipantID, err)
		}
	}
	return eng, store, g, evLog
}

func testReviewPanelRequest(g collabwire.Group) collabwire.ReviewPanelRequest {
	return collabwire.ReviewPanelRequest{
		GroupID:  g.ID,
		ActorID:  "p_owner",
		Subject:  "Patch review",
		Artifact: "diff --git a/foo.go b/foo.go",
		Reviewers: []collabwire.ReviewPanelReviewer{
			{ParticipantID: "p_rev_a", Model: "model-a"},
			{ParticipantID: "p_rev_b", Model: "model-b"},
		},
	}
}

func TestReviewPanelStartIsAtomicOnStoreFailure(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	blockingRunner := ReviewRunnerFunc(func(context.Context, collabwire.ReviewAssignment) (collabwire.ReviewOpinion, error) {
		entered <- struct{}{}
		<-release
		return collabwire.ReviewOpinion{Verdict: collabwire.ReviewVerdictAccept, Summary: "ok"}, nil
	})
	cell := &failingKVCell{}
	eng, _, g, evLog := setupAtomicReviewPanel(t, cell, blockingRunner)

	cell.mu.Lock()
	savesBeforeStart := cell.saves
	cell.mu.Unlock()
	evLog.reset()

	done := make(chan error, 1)
	go func() {
		_, err := eng.RunReviewPanel(context.Background(), testReviewPanelRequest(g))
		done <- err
	}()
	<-entered
	<-entered

	cell.mu.Lock()
	savesAfterStart := cell.saves
	cell.failOnSaveN = savesAfterStart + 1
	cell.mu.Unlock()
	evLog.reset()

	close(release)
	if err := <-done; err == nil {
		t.Fatal("expected RunReviewPanel to fail when finish persistence fails")
	}

	if got := savesAfterStart - savesBeforeStart; got != 1 {
		t.Fatalf("startReviewPanel performed %d KV flushes, want 1 atomic flush", got)
	}

	msgs, err := eng.listAllMessages(context.Background(), g.ID)
	if err != nil {
		t.Fatalf("listAllMessages: %v", err)
	}
	if len(msgs) != 0 {
		t.Fatalf("failed finishReviewPanel leaked %d half-committed messages into store", len(msgs))
	}
	for _, ev := range evLog.snapshot() {
		if ev.Kind == collabwire.CollabEventKindMessageAppended || ev.Kind == collabwire.CollabEventKindRunStopped {
			t.Fatalf("failed finishReviewPanel emitted uncommitted event %s", ev.Kind)
		}
	}

	reopened, err := NewKVStore(cell.load, cell.save)
	if err != nil {
		t.Fatalf("reopen KVStore: %v", err)
	}
	reloadedGroup, ok, err := reopened.GetGroup(context.Background(), g.ID)
	if err != nil || !ok {
		t.Fatalf("reloaded GetGroup = (%+v, %v, %v)", reloadedGroup, ok, err)
	}
	if reloadedGroup.ActiveRunID == "" {
		t.Fatal("reloaded group lost ActiveRunID after failed finish flush")
	}
	reloadedRun, ok, err := reopened.GetRun(context.Background(), reloadedGroup.ActiveRunID)
	if err != nil || !ok || reloadedRun.Status != collabwire.GroupRunStatusRunning {
		t.Fatalf("reloaded run = (%+v, %v, %v), want Running", reloadedRun, ok, err)
	}
}

func TestReviewPanelFinishRollsBackPartialWritesOnPutGroupFailure(t *testing.T) {
	cell := &failingKVCell{}
	runner := ReviewRunnerFunc(func(context.Context, collabwire.ReviewAssignment) (collabwire.ReviewOpinion, error) {
		return collabwire.ReviewOpinion{Verdict: collabwire.ReviewVerdictAccept, Summary: "looks good"}, nil
	})
	eng, _, g, evLog := setupAtomicReviewPanel(t, cell, runner)

	cell.mu.Lock()
	savesBefore := cell.saves
	cell.failOnSaveN = savesBefore + 2
	cell.mu.Unlock()
	evLog.reset()

	if _, err := eng.RunReviewPanel(context.Background(), testReviewPanelRequest(g)); err == nil {
		t.Fatal("expected injected save error")
	}

	reopened, err := NewKVStore(cell.load, cell.save)
	if err != nil {
		t.Fatalf("reopen KVStore: %v", err)
	}
	reloadedGroup, ok, _ := reopened.GetGroup(context.Background(), g.ID)
	if !ok {
		t.Fatal("missing group")
	}
	msgs, _, _, err := reopened.ListMessages(context.Background(), g.ID, 0, 0, 100)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 0 {
		t.Fatalf("partial messages persisted despite save failure: %d", len(msgs))
	}
	reopened.mu.RLock()
	runCount := len(reopened.state.Runs)
	reopened.mu.RUnlock()
	if reloadedGroup.ActiveRunID == "" && runCount != 0 {
		t.Fatalf("orphaned run left behind when start PutGroup failed: active=%q runs=%d", reloadedGroup.ActiveRunID, runCount)
	}
	for _, ev := range evLog.snapshot() {
		if ev.Kind == collabwire.CollabEventKindMessageAppended || ev.Kind == collabwire.CollabEventKindRunStopped {
			t.Fatalf("uncommitted event emitted on failed save: %s", ev.Kind)
		}
	}
}

func TestReviewPanelCallerCancelIsAtomicOnStoreFailure(t *testing.T) {
	cell := &failingKVCell{}
	entered := make(chan struct{}, 2)
	runner := ReviewRunnerFunc(func(ctx context.Context, _ collabwire.ReviewAssignment) (collabwire.ReviewOpinion, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return collabwire.ReviewOpinion{}, ctx.Err()
	})
	eng, _, g, evLog := setupAtomicReviewPanel(t, cell, runner)

	reqCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := eng.RunReviewPanel(reqCtx, testReviewPanelRequest(g))
		done <- err
	}()
	<-entered
	<-entered

	cell.mu.Lock()
	savesAfterStart := cell.saves
	cell.failOnSaveN = savesAfterStart + 1
	cell.mu.Unlock()
	evLog.reset()

	cancel()
	if err := <-done; err == nil {
		t.Fatal("expected error when canceled review panel stop flush fails")
	}
	for _, ev := range evLog.snapshot() {
		if ev.Kind == collabwire.CollabEventKindRunStopped {
			t.Fatalf("failed caller-cancel stop emitted uncommitted RunStopped event")
		}
	}
	reopened, err := NewKVStore(cell.load, cell.save)
	if err != nil {
		t.Fatalf("reopen KVStore: %v", err)
	}
	reloadedGroup, _, _ := reopened.GetGroup(context.Background(), g.ID)
	reloadedRun, ok, _ := reopened.GetRun(context.Background(), reloadedGroup.ActiveRunID)
	if !ok || reloadedRun.Status != collabwire.GroupRunStatusRunning {
		t.Fatalf("group/run diverged after failed cancel stop: active=%q run=%+v", reloadedGroup.ActiveRunID, reloadedRun)
	}
}

func TestReviewPanelAtomicPersistenceInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// failOffset: 0 = no failure, 1 = fail start commit, 2 = fail finish commit.
		failOffset := rapid.IntRange(0, 2).Draw(rt, "failOffset")
		cancelCaller := rapid.Bool().Draw(rt, "cancelCaller")
		verdictA := rapid.SampledFrom([]collabwire.ReviewVerdict{collabwire.ReviewVerdictAccept, collabwire.ReviewVerdictRework}).Draw(rt, "verdictA")
		verdictB := rapid.SampledFrom([]collabwire.ReviewVerdict{collabwire.ReviewVerdictAccept, collabwire.ReviewVerdictRework}).Draw(rt, "verdictB")

		cell := &failingKVCell{}
		reqCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var cancelOnce sync.Once
		runner := ReviewRunnerFunc(func(ctx context.Context, a collabwire.ReviewAssignment) (collabwire.ReviewOpinion, error) {
			if cancelCaller {
				cancelOnce.Do(cancel)
				<-ctx.Done()
				return collabwire.ReviewOpinion{}, ctx.Err()
			}
			v := verdictA
			if a.Reviewer.ParticipantID == "p_rev_b" {
				v = verdictB
			}
			return collabwire.ReviewOpinion{Verdict: v, Summary: "review"}, nil
		})

		eng, _, g, evLog := setupAtomicReviewPanel(t, cell, runner)
		cell.mu.Lock()
		baseSaves := cell.saves
		if failOffset > 0 {
			cell.failOnSaveN = baseSaves + failOffset
		}
		cell.mu.Unlock()
		evLog.reset()

		_, err := eng.RunReviewPanel(reqCtx, testReviewPanelRequest(g))

		reopened, rerr := NewKVStore(cell.load, cell.save)
		if rerr != nil {
			rt.Fatalf("reopen KVStore: %v", rerr)
		}
		rg, ok, _ := reopened.GetGroup(context.Background(), g.ID)
		if !ok {
			rt.Fatal("group missing after reopen")
		}
		msgs, _, _, _ := reopened.ListMessages(context.Background(), g.ID, 0, 0, 100)
		reopened.mu.RLock()
		runCount := len(reopened.state.Runs)
		reopened.mu.RUnlock()
		evs := evLog.snapshot()

		switch failOffset {
		case 0:
			cell.mu.Lock()
			totalSaves := cell.saves - baseSaves
			cell.mu.Unlock()
			if totalSaves != 2 {
				rt.Fatalf("expected exactly 2 atomic KV flushes (start + finish), got %d", totalSaves)
			}
			if rg.ActiveRunID != "" {
				rt.Fatalf("group ActiveRunID=%q after finished panel, want empty", rg.ActiveRunID)
			}
			if cancelCaller {
				if !errors.Is(err, context.Canceled) {
					rt.Fatalf("canceled panel err=%v, want context.Canceled", err)
				}
				if len(msgs) != 1 || msgs[0].Kind != collabwire.GroupMessageKindSystem {
					rt.Fatalf("canceled panel persisted %+v, want 1 system guardrail message", msgs)
				}
			} else {
				if err != nil {
					rt.Fatalf("successful panel err=%v", err)
				}
				if len(msgs) != 3 { // 2 opinions + 1 summary
					rt.Fatalf("completed panel persisted %d messages, want 3", len(msgs))
				}
			}
		case 1:
			if err == nil {
				rt.Fatal("start save failure did not return error")
			}
			if rg.ActiveRunID != "" || runCount != 0 || len(msgs) != 0 {
				rt.Fatalf("start rollback incomplete: active=%q runs=%d msgs=%d", rg.ActiveRunID, runCount, len(msgs))
			}
			if len(evs) != 0 {
				rt.Fatalf("failed start emitted %d uncommitted events: %+v", len(evs), evs)
			}
		case 2:
			if err == nil {
				rt.Fatal("finish save failure did not return error")
			}
			if rg.ActiveRunID == "" || runCount != 1 || len(msgs) != 0 {
				rt.Fatalf("finish rollback inconsistent: active=%q runs=%d msgs=%d", rg.ActiveRunID, runCount, len(msgs))
			}
			run, rok, _ := reopened.GetRun(context.Background(), rg.ActiveRunID)
			if !rok || run.Status != collabwire.GroupRunStatusRunning {
				rt.Fatalf("run after failed finish rollback = (%+v, %v), want Running", run, rok)
			}
			for _, ev := range evs {
				if ev.Kind == collabwire.CollabEventKindMessageAppended || ev.Kind == collabwire.CollabEventKindRunStopped {
					rt.Fatalf("failed finish emitted uncommitted event %s", ev.Kind)
				}
			}
		}
	})
}
