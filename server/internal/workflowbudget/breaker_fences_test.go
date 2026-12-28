package workflowbudget_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/workflowbudget"
	"pgregory.net/rapid"
)

type scriptedBreakerStore struct {
	mu           sync.Mutex
	reserveFn    func(ctx context.Context, p db.WorkflowBudgetReserveParams) (db.WorkflowBudgetResult, error)
	recordFn     func(ctx context.Context, p db.WorkflowUsageParams) (db.WorkflowBudgetResult, error)
	listFn       func(ctx context.Context, state assistantwire.BudgetState, limit int) ([]assistantwire.WorkflowBudgetSnapshot, error)
	resumeFn     func(ctx context.Context, wf assistantwire.WorkflowID, req assistantwire.WorkflowBudgetResumeRequest) (assistantwire.WorkflowBudgetSnapshot, bool, error)
}

func (s *scriptedBreakerStore) ReserveWorkflowBudget(ctx context.Context, p db.WorkflowBudgetReserveParams) (db.WorkflowBudgetResult, error) {
	s.mu.Lock()
	fn := s.reserveFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, p)
	}
	return db.WorkflowBudgetResult{Allowed: true}, nil
}

func (s *scriptedBreakerStore) RecordWorkflowUsage(ctx context.Context, p db.WorkflowUsageParams) (db.WorkflowBudgetResult, error) {
	s.mu.Lock()
	fn := s.recordFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, p)
	}
	return db.WorkflowBudgetResult{Allowed: true}, nil
}

func (s *scriptedBreakerStore) ReconcileWorkflowSessionUsage(ctx context.Context, p db.WorkflowUsageParams) (db.WorkflowBudgetResult, error) {
	return s.RecordWorkflowUsage(ctx, p)
}

func (s *scriptedBreakerStore) ReleaseWorkflowReservation(context.Context, assistantwire.WorkflowID, int64) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	return assistantwire.WorkflowBudgetSnapshot{}, false, nil
}

func (s *scriptedBreakerStore) LoadWorkflowBudget(context.Context, assistantwire.WorkflowID) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	return assistantwire.WorkflowBudgetSnapshot{}, false, nil
}

func (s *scriptedBreakerStore) ListWorkflowBudgets(ctx context.Context, state assistantwire.BudgetState, limit int) ([]assistantwire.WorkflowBudgetSnapshot, error) {
	s.mu.Lock()
	fn := s.listFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, state, limit)
	}
	return nil, nil
}

func (s *scriptedBreakerStore) ResumeWorkflowBudget(ctx context.Context, wf assistantwire.WorkflowID, req assistantwire.WorkflowBudgetResumeRequest) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
	s.mu.Lock()
	fn := s.resumeFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, wf, req)
	}
	return assistantwire.WorkflowBudgetSnapshot{}, false, nil
}

func TestBreakerModeAndRevisionFences(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	t.Run("HydratePausedIgnoredInShadowMode", func(t *testing.T) {
		st := &scriptedBreakerStore{
			listFn: func(_ context.Context, _ assistantwire.BudgetState, _ int) ([]assistantwire.WorkflowBudgetSnapshot, error) {
				return []assistantwire.WorkflowBudgetSnapshot{{
					WorkflowID:      "todo:paused-1",
					State:           assistantwire.BudgetStatePaused,
					PausedDimension: assistantwire.BudgetDimTokens,
					PausedAt:        t0,
					Revision:        3,
				}}, nil
			},
		}
		ctrl := workflowbudget.NewController(st, workflowbudget.WithMode(workflowbudget.ModeShadow))
		if err := ctrl.HydratePaused(ctx); err != nil {
			t.Fatalf("HydratePaused: %v", err)
		}
		for _, bs := range ctrl.BreakerSnapshots(t0) {
			if bs.State() == breakerreg.StatePaused {
				t.Fatalf("HydratePaused injected StatePaused in ModeShadow: %+v", bs)
			}
		}
	})

	t.Run("InFlightEnforceReserveDoesNotInjectPausedAfterSwitchToShadow", func(t *testing.T) {
		inDB := make(chan struct{})
		release := make(chan struct{})
		st := &scriptedBreakerStore{
			reserveFn: func(_ context.Context, p db.WorkflowBudgetReserveParams) (db.WorkflowBudgetResult, error) {
				close(inDB)
				<-release
				return db.WorkflowBudgetResult{
					Allowed:           false,
					JustPaused:        true,
					BreachedDimension: assistantwire.BudgetDimTokens,
					Snapshot: assistantwire.WorkflowBudgetSnapshot{
						WorkflowID:      p.Scope.WorkflowID,
						State:           assistantwire.BudgetStatePaused,
						PausedDimension: assistantwire.BudgetDimTokens,
						PausedAt:        t0,
						Revision:        2,
					},
				}, nil
			},
		}
		ctrl := workflowbudget.NewController(st, workflowbudget.WithMode(workflowbudget.ModeEnforce))
		sc := workflowbudget.NewScope("todo:mode-race", workflowbudget.ScopeTodoTree, "", "mode-race", "")
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = ctrl.Reserve(ctx, workflowbudget.NewReservation(sc, 100, 1, 0))
		}()
		<-inDB
		ctrl.SetMode(workflowbudget.ModeShadow)
		close(release)
		<-done
		for _, bs := range ctrl.BreakerSnapshots(t0) {
			if bs.State() == breakerreg.StatePaused {
				t.Fatalf("in-flight enforce mutation injected StatePaused after switch to ModeShadow: %+v", bs)
			}
		}
	})

	t.Run("StaleResumeDoesNotEraseNewerPause", func(t *testing.T) {
		inResume := make(chan struct{})
		releaseResume := make(chan struct{})
		st := &scriptedBreakerStore{
			resumeFn: func(_ context.Context, wf assistantwire.WorkflowID, _ assistantwire.WorkflowBudgetResumeRequest) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
				close(inResume)
				<-releaseResume
				return assistantwire.WorkflowBudgetSnapshot{
					WorkflowID: wf,
					State:      assistantwire.BudgetStateActive,
					Revision:   4,
				}, true, nil
			},
			reserveFn: func(_ context.Context, p db.WorkflowBudgetReserveParams) (db.WorkflowBudgetResult, error) {
				return db.WorkflowBudgetResult{
					Allowed:           false,
					JustPaused:        true,
					BreachedDimension: assistantwire.BudgetDimAttempts,
					Snapshot: assistantwire.WorkflowBudgetSnapshot{
						WorkflowID:      p.Scope.WorkflowID,
						State:           assistantwire.BudgetStatePaused,
						PausedDimension: assistantwire.BudgetDimAttempts,
						PausedAt:        t0.Add(time.Second),
						Revision:        5,
					},
				}, nil
			},
		}
		ctrl := workflowbudget.NewController(st, workflowbudget.WithMode(workflowbudget.ModeEnforce))
		wf := assistantwire.WorkflowID("todo:resume-race")
		sc := workflowbudget.NewScope(wf, workflowbudget.ScopeTodoTree, "", "resume-race", "")

		resumeDone := make(chan struct{})
		go func() {
			defer close(resumeDone)
			_, _, _ = ctrl.Resume(ctx, wf, assistantwire.WorkflowBudgetResumeRequest{AddAttempts: 1})
		}()
		<-inResume
		// Newer pause at revision 5 commits while older Resume (revision 4) is still returning.
		_, _ = ctrl.Reserve(ctx, workflowbudget.NewReservation(sc, 0, 1, 0))
		close(releaseResume)
		<-resumeDone

		bs := ctrl.BreakerSnapshots(t0)
		if len(bs) != 1 || bs[0].State() != breakerreg.StatePaused || bs[0].Scope() != string(wf) {
			t.Fatalf("stale Resume erased newer pause: got %+v, want StatePaused for %s", bs, wf)
		}
	})

	t.Run("ActiveMutationClearFencesStaleHydratePaused", func(t *testing.T) {
		st := &scriptedBreakerStore{
			reserveFn: func(_ context.Context, p db.WorkflowBudgetReserveParams) (db.WorkflowBudgetResult, error) {
				return db.WorkflowBudgetResult{
					Allowed: true,
					Snapshot: assistantwire.WorkflowBudgetSnapshot{
						WorkflowID: p.Scope.WorkflowID,
						State:      assistantwire.BudgetStateActive,
						Revision:   6,
					},
				}, nil
			},
			listFn: func(_ context.Context, _ assistantwire.BudgetState, _ int) ([]assistantwire.WorkflowBudgetSnapshot, error) {
				return []assistantwire.WorkflowBudgetSnapshot{{
					WorkflowID:      "todo:cleared-by-active",
					State:           assistantwire.BudgetStatePaused,
					PausedDimension: assistantwire.BudgetDimTokens,
					PausedAt:        t0,
					Revision:        5,
				}}, nil
			},
		}
		ctrl := workflowbudget.NewController(st, workflowbudget.WithMode(workflowbudget.ModeEnforce))
		sc := workflowbudget.NewScope("todo:cleared-by-active", workflowbudget.ScopeTodoTree, "", "cleared-by-active", "")
		if _, err := ctrl.Reserve(ctx, workflowbudget.NewReservation(sc, 10, 1, 0)); err != nil {
			t.Fatalf("Reserve: %v", err)
		}
		// Stale HydratePaused reading pre-resume revision 5 must not resurrect the breaker.
		if err := ctrl.HydratePaused(ctx); err != nil {
			t.Fatalf("HydratePaused: %v", err)
		}
		bs := ctrl.BreakerSnapshots(t0)
		if len(bs) != 1 || bs[0].State() != breakerreg.StateClosed {
			t.Fatalf("stale HydratePaused resurrected cleared breaker: %+v", bs)
		}
	})

	t.Run("ClearedRevCapacityEvictsOldestNotAll", func(t *testing.T) {
		var mu sync.Mutex
		revs := map[assistantwire.WorkflowID]int64{}
		st := &scriptedBreakerStore{
			resumeFn: func(_ context.Context, wf assistantwire.WorkflowID, _ assistantwire.WorkflowBudgetResumeRequest) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
				mu.Lock()
				revs[wf] += 10
				rev := revs[wf]
				mu.Unlock()
				return assistantwire.WorkflowBudgetSnapshot{
					WorkflowID: wf,
					State:      assistantwire.BudgetStateActive,
					Revision:   rev,
				}, true, nil
			},
			listFn: func(_ context.Context, _ assistantwire.BudgetState, _ int) ([]assistantwire.WorkflowBudgetSnapshot, error) {
				return []assistantwire.WorkflowBudgetSnapshot{{
					WorkflowID:      "todo:recent-resumed",
					State:           assistantwire.BudgetStatePaused,
					PausedDimension: assistantwire.BudgetDimTokens,
					PausedAt:        t0,
					Revision:        5,
				}}, nil
			},
		}
		ctrl := workflowbudget.NewController(st, workflowbudget.WithMode(workflowbudget.ModeEnforce))
		// Fill clearedRev to capacity with older workflows, then resume recent-resumed, then one more workflow.
		for i := range breakerreg.DefaultMaxActive - 1 {
			wf := assistantwire.WorkflowID(fmt.Sprintf("todo:old-%03d", i))
			if _, ok, err := ctrl.Resume(ctx, wf, assistantwire.WorkflowBudgetResumeRequest{}); err != nil || !ok {
				t.Fatalf("Resume(%s): ok=%v err=%v", wf, ok, err)
			}
		}
		if _, ok, err := ctrl.Resume(ctx, "todo:recent-resumed", assistantwire.WorkflowBudgetResumeRequest{}); err != nil || !ok {
			t.Fatalf("Resume(recent-resumed): ok=%v err=%v", ok, err)
		}
		// Trigger single-entry eviction by resuming one additional workflow.
		if _, ok, err := ctrl.Resume(ctx, "todo:trigger-evict", assistantwire.WorkflowBudgetResumeRequest{}); err != nil || !ok {
			t.Fatalf("Resume(trigger-evict): ok=%v err=%v", ok, err)
		}
		// Stale HydratePaused for recent-resumed (rev 5 < 10) must still be fenced!
		if err := ctrl.HydratePaused(ctx); err != nil {
			t.Fatalf("HydratePaused: %v", err)
		}
		bs := ctrl.BreakerSnapshots(t0)
		if len(bs) != 1 || bs[0].State() != breakerreg.StateClosed {
			t.Fatalf("capacity overflow wiped recent workflow's clearedRev fence: %+v", bs)
		}
	})
}

func TestBreakerCacheRevisionAndModeProperty(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		var nextReserve db.WorkflowBudgetResult
		var nextResume assistantwire.WorkflowBudgetSnapshot
		var nextHydrate []assistantwire.WorkflowBudgetSnapshot
		st := &scriptedBreakerStore{
			reserveFn: func(_ context.Context, _ db.WorkflowBudgetReserveParams) (db.WorkflowBudgetResult, error) {
				return nextReserve, nil
			},
			resumeFn: func(_ context.Context, _ assistantwire.WorkflowID, _ assistantwire.WorkflowBudgetResumeRequest) (assistantwire.WorkflowBudgetSnapshot, bool, error) {
				return nextResume, true, nil
			},
			listFn: func(_ context.Context, _ assistantwire.BudgetState, _ int) ([]assistantwire.WorkflowBudgetSnapshot, error) {
				return nextHydrate, nil
			},
		}
		initMode := rapid.SampledFrom([]workflowbudget.Mode{workflowbudget.ModeOff, workflowbudget.ModeShadow, workflowbudget.ModeEnforce}).Draw(rt, "initMode")
		ctrl := workflowbudget.NewController(st, workflowbudget.WithMode(initMode))

		workflows := []assistantwire.WorkflowID{"todo:w1", "todo:w2", "todo:w3", "todo:w4"}
		// Track max cleared revision seen per workflow in enforce/shadow.
		maxRevCleared := map[assistantwire.WorkflowID]int64{}
		maxRevPaused := map[assistantwire.WorkflowID]int64{}

		steps := rapid.IntRange(8, 35).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("op_%d", step))
			wf := rapid.SampledFrom(workflows).Draw(rt, fmt.Sprintf("wf_%d", step))
			rev := rapid.Int64Range(1, 12).Draw(rt, fmt.Sprintf("rev_%d", step))

			switch op {
			case 0: // Switch mode
				m := rapid.SampledFrom([]workflowbudget.Mode{workflowbudget.ModeOff, workflowbudget.ModeShadow, workflowbudget.ModeEnforce}).Draw(rt, fmt.Sprintf("mode_%d", step))
				ctrl.SetMode(m)
			case 1: // Reserve returning paused
				nextReserve = db.WorkflowBudgetResult{
					Allowed:           false,
					JustPaused:        true,
					BreachedDimension: assistantwire.BudgetDimTokens,
					Snapshot: assistantwire.WorkflowBudgetSnapshot{
						WorkflowID:      wf,
						State:           assistantwire.BudgetStatePaused,
						PausedDimension: assistantwire.BudgetDimTokens,
						PausedAt:        t0.Add(time.Duration(rev) * time.Second),
						Revision:        rev,
					},
				}
				modeBefore := ctrl.Mode()
				_, _ = ctrl.Reserve(ctx, workflowbudget.NewReservation(workflowbudget.NewScope(wf, workflowbudget.ScopeTodoTree, "", "", ""), 10, 1, 0))
				if modeBefore == workflowbudget.ModeEnforce && rev > maxRevCleared[wf] && rev > maxRevPaused[wf] {
					maxRevPaused[wf] = rev
				}
			case 2: // Reserve returning active (non-degraded)
				nextReserve = db.WorkflowBudgetResult{
					Allowed: true,
					Snapshot: assistantwire.WorkflowBudgetSnapshot{
						WorkflowID: wf,
						State:      assistantwire.BudgetStateActive,
						Revision:   rev,
					},
				}
				modeBefore := ctrl.Mode()
				_, _ = ctrl.Reserve(ctx, workflowbudget.NewReservation(workflowbudget.NewScope(wf, workflowbudget.ScopeTodoTree, "", "", ""), 10, 1, 0))
				if modeBefore != workflowbudget.ModeOff && rev > maxRevCleared[wf] {
					maxRevCleared[wf] = rev
				}
			case 3: // Resume
				nextResume = assistantwire.WorkflowBudgetSnapshot{
					WorkflowID: wf,
					State:      assistantwire.BudgetStateActive,
					Revision:   rev,
				}
				_, _, _ = ctrl.Resume(ctx, wf, assistantwire.WorkflowBudgetResumeRequest{})
				if rev > maxRevCleared[wf] {
					maxRevCleared[wf] = rev
				}
			case 4: // HydratePaused replay
				nextHydrate = []assistantwire.WorkflowBudgetSnapshot{{
					WorkflowID:      wf,
					State:           assistantwire.BudgetStatePaused,
					PausedDimension: assistantwire.BudgetDimTokens,
					PausedAt:        t0.Add(time.Duration(rev) * time.Second),
					Revision:        rev,
				}}
				_ = ctrl.HydratePaused(ctx)
				if ctrl.Mode() == workflowbudget.ModeEnforce && rev > maxRevCleared[wf] && rev > maxRevPaused[wf] {
					maxRevPaused[wf] = rev
				}
			}

			// Invariant checks after every operation:
			mode := ctrl.Mode()
			snaps := ctrl.BreakerSnapshots(t0)
			if len(snaps) > breakerreg.DefaultMaxActive {
				rt.Fatalf("BreakerSnapshots len=%d exceeds cap %d", len(snaps), breakerreg.DefaultMaxActive)
			}
			for _, bs := range snaps {
				switch mode {
				case workflowbudget.ModeOff:
					if bs.State() != breakerreg.StateClosed {
						rt.Fatalf("ModeOff exposed non-closed breaker: %+v", bs)
					}
				case workflowbudget.ModeShadow:
					if bs.State() == breakerreg.StatePaused {
						rt.Fatalf("ModeShadow exposed StatePaused breaker: %+v", bs)
					}
				case workflowbudget.ModeEnforce:
					if bs.State() == breakerreg.StateDegraded {
						rt.Fatalf("ModeEnforce exposed StateDegraded breaker: %+v", bs)
					}
					if bs.State() == breakerreg.StatePaused {
						w := assistantwire.WorkflowID(bs.Scope())
						if maxRevCleared[w] >= maxRevPaused[w] {
							rt.Fatalf("ModeEnforce exposed stale paused breaker for %s (cleared=%d paused=%d)", w, maxRevCleared[w], maxRevPaused[w])
						}
					}
				}
			}
		}
	})
}
