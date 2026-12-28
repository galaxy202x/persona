package recordingext

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"pgregory.net/rapid"
)

func TestExplainerStopDeletesIdleStateAndStaleTimerCannotResurrect(t *testing.T) {
	t.Run("stopExplainer deletes idle entry from map", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const id = "rec-stop-cleanup"
			docs := &companionFakeDocs{fakeStateDocs: fakeStateDocs{
				meta: &docwriter.Meta{ID: docwriter.RecordID(id), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
			}}
			app := &runtimeApp{
				docs:              docs,
				sessions:          &sessionport.Client{},
				zone:              time.UTC,
				explainerInterval: 50 * time.Millisecond,
				policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
					return sessionport.PolicySnapshot{LiveExplainerSupported: true, LiveExplainerEnabled: false}, nil
				},
			}

			app.kickExplainer(id, false)
			synctest.Wait()

			app.stopExplainer(id)
			app.explainerMu.Lock()
			_, stillPresent := app.explainers[id]
			app.explainerMu.Unlock()
			if stillPresent {
				t.Fatalf("stopExplainer(%q) leaked idle entry in app.explainers", id)
			}
		})
	})

	t.Run("stale timer fired across stopExplainer does not resurrect stopped explainer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const id = "rec-timer-resurrect"
			var policyChecks atomic.Int32
			docs := &companionFakeDocs{fakeStateDocs: fakeStateDocs{
				meta: &docwriter.Meta{ID: docwriter.RecordID(id), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
			}}
			app := &runtimeApp{
				docs:              docs,
				sessions:          &sessionport.Client{},
				zone:              time.UTC,
				explainerInterval: 50 * time.Millisecond,
				policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
					policyChecks.Add(1)
					return sessionport.PolicySnapshot{LiveExplainerSupported: true, LiveExplainerEnabled: false}, nil
				},
			}

			app.explainerMu.Lock()
			app.explainers = map[string]*explainerRunState{
				id: {lastRun: time.Now()},
			}
			app.explainerMu.Unlock()

			app.kickExplainer(id, false)
			app.explainerMu.Lock()
			st := app.explainers[id]
			if st == nil || st.timer == nil {
				app.explainerMu.Unlock()
				t.Fatal("expected kickExplainer to schedule interval timer")
			}
			// Advance the fake clock to the timer's exact deadline while holding explainerMu
			// so the callback fires and waits for explainerMu, matching the race where a timer
			// fires right before stopExplainer acquires explainerMu.
			<-time.After(50 * time.Millisecond)

			st.timer.Stop()
			st.timer = nil
			st.timerGen++
			st.pending = false
			st.stopped = true
			delete(app.explainers, id)
			app.explainerMu.Unlock()

			synctest.Wait()

			if got := policyChecks.Load(); got != 0 {
				t.Fatalf("stale timer resurrected stopped explainer and ran %d pass(es)", got)
			}
			app.explainerMu.Lock()
			_, resurrected := app.explainers[id]
			app.explainerMu.Unlock()
			if resurrected {
				t.Fatalf("stale timer recreated app.explainers[%q] after stop", id)
			}
		})
	})

	t.Run("stale timer callback does not clobber replacement timer or run unthrottled pass", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const id = "rec-timer-replace"
			var policyChecks atomic.Int32
			docs := &companionFakeDocs{fakeStateDocs: fakeStateDocs{
				meta: &docwriter.Meta{ID: docwriter.RecordID(id), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
			}}
			app := &runtimeApp{
				docs:              docs,
				sessions:          &sessionport.Client{},
				zone:              time.UTC,
				explainerInterval: 50 * time.Millisecond,
				policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
					policyChecks.Add(1)
					return sessionport.PolicySnapshot{LiveExplainerSupported: true, LiveExplainerEnabled: false}, nil
				},
			}

			// Schedule timer T1 (gen1).
			app.explainerMu.Lock()
			app.explainers = map[string]*explainerRunState{
				id: {lastRun: time.Now()},
			}
			app.explainerMu.Unlock()
			app.kickExplainer(id, false)

			app.explainerMu.Lock()
			gen1 := app.explainers[id].timerGen
			app.explainerMu.Unlock()

			// A forced kick supersedes T1, runs a pass, and a subsequent kick schedules T2.
			app.kickExplainer(id, true)
			synctest.Wait()
			if policyChecks.Load() != 1 {
				t.Fatalf("forced kick policyChecks = %d, want 1", policyChecks.Load())
			}

			app.explainerMu.Lock()
			app.explainers[id].lastRun = time.Now()
			app.explainerMu.Unlock()
			app.kickExplainer(id, false)

			app.explainerMu.Lock()
			t2 := app.explainers[id].timer
			gen2 := app.explainers[id].timerGen
			app.explainerMu.Unlock()
			if t2 == nil || gen2 == gen1 {
				t.Fatalf("expected distinct replacement timer: t2=%v gen1=%d gen2=%d", t2, gen1, gen2)
			}

			// Late callback from T1 must be ignored without clearing T2 or starting a pass.
			app.onExplainerTimer(id, gen1)
			synctest.Wait()

			app.explainerMu.Lock()
			curTimer := app.explainers[id].timer
			app.explainerMu.Unlock()
			if curTimer != t2 {
				t.Fatalf("stale timer clobbered replacement timer pointer")
			}
			if policyChecks.Load() != 1 {
				t.Fatalf("stale timer triggered unthrottled pass: policyChecks = %d, want 1", policyChecks.Load())
			}

			app.stopExplainer(id)
			synctest.Wait()
		})
	})

	t.Run("stopExplainer while running suppresses pending rerun and cleans map on exit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const id = "rec-stop-running"
			entered := make(chan struct{})
			release := make(chan struct{})
			var checks atomic.Int32
			docs := &companionFakeDocs{fakeStateDocs: fakeStateDocs{
				meta: &docwriter.Meta{ID: docwriter.RecordID(id), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
			}}
			app := &runtimeApp{
				docs:              docs,
				sessions:          &sessionport.Client{},
				zone:              time.UTC,
				explainerInterval: 50 * time.Millisecond,
				policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
					if checks.Add(1) == 1 {
						close(entered)
						<-release
					}
					return sessionport.PolicySnapshot{LiveExplainerSupported: true, LiveExplainerEnabled: false}, nil
				},
			}

			app.kickExplainer(id, false)
			<-entered

			// Queue a pending rerun while pass 1 is active, then stop the explainer.
			app.kickExplainer(id, false)
			app.stopExplainer(id)

			close(release)
			synctest.Wait()

			if got := checks.Load(); got != 1 {
				t.Fatalf("stopped explainer ran %d passes, want 1", got)
			}
			app.explainerMu.Lock()
			_, present := app.explainers[id]
			app.explainerMu.Unlock()
			if present {
				t.Fatalf("stopped running explainer leaked entry in app.explainers after exit")
			}
		})
	})
}

func TestRapidExplainerTimerGenerationInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		const id = "rec-rapid"
		steps := rapid.IntRange(5, 25).Draw(rt, "steps")
		ops := make([]int, steps)
		picks := make([]int, steps)
		for i := 0; i < steps; i++ {
			ops[i] = rapid.IntRange(0, 4).Draw(rt, "op")
			picks[i] = rapid.IntRange(0, 100).Draw(rt, "pick")
		}
		var failMsg string
		synctest.Test(t, func(stT *testing.T) {
			var passes atomic.Int32
			docs := &companionFakeDocs{fakeStateDocs: fakeStateDocs{
				meta: &docwriter.Meta{ID: docwriter.RecordID(id), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
			}}
			app := &runtimeApp{
				docs:              docs,
				sessions:          &sessionport.Client{},
				zone:              time.UTC,
				explainerInterval: 100 * time.Millisecond,
				policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
					passes.Add(1)
					return sessionport.PolicySnapshot{LiveExplainerSupported: true, LiveExplainerEnabled: false}, nil
				},
			}
			defer func() {
				app.stopExplainer(id)
				synctest.Wait()
			}()

			var staleGens []uint64
			for i := 0; i < steps; i++ {
				switch ops[i] {
				case 0: // throttled kick after a recent model run
					app.explainerMu.Lock()
					if app.explainers == nil {
						app.explainers = map[string]*explainerRunState{}
					}
					if cur := app.explainers[id]; cur != nil {
						cur.lastRun = time.Now()
					}
					app.explainerMu.Unlock()
					app.kickExplainer(id, false)
					synctest.Wait()
					app.explainerMu.Lock()
					if cur := app.explainers[id]; cur != nil && cur.timer != nil {
						staleGens = append(staleGens, cur.timerGen)
					}
					app.explainerMu.Unlock()
				case 1: // forced kick
					app.kickExplainer(id, true)
					synctest.Wait()
				case 2: // stop explainer
					app.stopExplainer(id)
					synctest.Wait()
					app.explainerMu.Lock()
					_, present := app.explainers[id]
					app.explainerMu.Unlock()
					if present {
						failMsg = "stopExplainer left entry in app.explainers after idle wait"
						return
					}
				case 3: // replay a stale timer generation (older than current)
					if len(staleGens) == 0 {
						continue
					}
					gen := staleGens[picks[i]%len(staleGens)]
					app.explainerMu.Lock()
					cur := app.explainers[id]
					isStale := cur == nil || cur.stopped || cur.timer == nil || cur.timerGen != gen
					prevTimer := (*time.Timer)(nil)
					if cur != nil {
						prevTimer = cur.timer
					}
					app.explainerMu.Unlock()
					if !isStale {
						continue
					}
					beforePasses := passes.Load()
					app.onExplainerTimer(id, gen)
					synctest.Wait()
					if passes.Load() != beforePasses {
						failMsg = fmt.Sprintf("stale timer gen %d started a pass", gen)
						return
					}
					app.explainerMu.Lock()
					after := app.explainers[id]
					if cur == nil && after != nil {
						app.explainerMu.Unlock()
						failMsg = fmt.Sprintf("stale timer gen %d resurrected stopped explainer", gen)
						return
					}
					if prevTimer != nil && (after == nil || after.timer != prevTimer) {
						app.explainerMu.Unlock()
						failMsg = fmt.Sprintf("stale timer gen %d clobbered active timer", gen)
						return
					}
					app.explainerMu.Unlock()
				case 4: // advance clock past interval so any armed timer fires cleanly
					<-time.After(110 * time.Millisecond)
					synctest.Wait()
				}
			}

			app.stopExplainer(id)
			synctest.Wait()
			app.explainerMu.Lock()
			_, leftover := app.explainers[id]
			app.explainerMu.Unlock()
			if leftover {
				failMsg = "leftover entry in app.explainers after final stopExplainer"
			}
		})
		if failMsg != "" {
			rt.Fatal(failMsg)
		}
	})
}
