package stoploss

import (
	"errors"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestTryHydrateThrottleRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		st := &flakyStopLossStore{
			failSnap: true,
			snap:     proto.StopLossSnapshot{Revision: 1},
		}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))

		var (
			lastAttempt time.Time
			hasAttempt  bool
			wantCalls   int
			hydrated    bool
		)

		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			// Exercise backward jumps, exact boundaries, zero deltas, and forward jumps.
			deltaKind := rapid.IntRange(0, 4).Draw(rt, "deltaKind")
			var minInterval time.Duration
			switch rapid.IntRange(0, 3).Draw(rt, "intervalKind") {
			case 0:
				minInterval = -time.Second
			case 1:
				minInterval = 0
			case 2:
				minInterval = time.Duration(rapid.Int64Range(1, 10_000).Draw(rt, "intervalNs"))
			case 3:
				minInterval = time.Duration(rapid.Int64Range(1, 30).Draw(rt, "intervalSec")) * time.Second
			}

			switch deltaKind {
			case 0: // backward jump
				now = now.Add(-time.Duration(rapid.Int64Range(1, int64(time.Minute)).Draw(rt, "backNs")))
			case 1: // exact same timestamp
			case 2: // exact minInterval - 1ns boundary (when minInterval > 0)
				if hasAttempt && minInterval > 0 {
					now = lastAttempt.Add(minInterval - 1)
				}
			case 3: // exact minInterval boundary (when minInterval > 0)
				if hasAttempt && minInterval > 0 {
					now = lastAttempt.Add(minInterval)
				}
			case 4: // forward jump
				now = now.Add(time.Duration(rapid.Int64Range(1, int64(time.Minute)).Draw(rt, "fwdNs")))
			}

			storeDown := rapid.Bool().Draw(rt, "storeDown")
			st.mu.Lock()
			st.failSnap = storeDown
			st.mu.Unlock()

			got := ctrl.TryHydrate(t.Context(), minInterval)
			if hydrated {
				if !got || st.snapCalls != wantCalls {
					rt.Fatalf("hydrated TryHydrate = %v calls=%d, want true calls=%d", got, st.snapCalls, wantCalls)
				}
				continue
			}

			throttled := minInterval > 0 && hasAttempt && !now.Before(lastAttempt) && now.Sub(lastAttempt) < minInterval
			if throttled {
				if got || st.snapCalls != wantCalls {
					rt.Fatalf("throttled TryHydrate(delta=%v, minInterval=%v) = %v calls=%d, want false calls=%d",
						now.Sub(lastAttempt), minInterval, got, st.snapCalls, wantCalls)
				}
				continue
			}

			wantCalls++
			lastAttempt = now
			hasAttempt = true
			if storeDown {
				if got || st.snapCalls != wantCalls || ctrl.IsHydrated() {
					rt.Fatalf("failed TryHydrate = %v hydrated=%v calls=%d, want false/false/%d",
						got, ctrl.IsHydrated(), st.snapCalls, wantCalls)
				}
			} else {
				hydrated = true
				if !got || st.snapCalls != wantCalls || !ctrl.IsHydrated() {
					rt.Fatalf("succeeded TryHydrate = %v hydrated=%v calls=%d, want true/true/%d",
						got, ctrl.IsHydrated(), st.snapCalls, wantCalls)
				}
			}
		}
	})
}

func TestSweepAndInterruptSafetyAndCompletenessRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var st NodeState
		st.Reset()
		st.ApplySync(proto.StopLossSnapshot{
			Revision:  1,
			MachineID: wireids.MachineID("m-1"),
			Directives: []proto.StopLossDirective{
				{
					ID: "sl-m", Scope: proto.StopLossScopeModel, Target: "target-model",
					Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 1,
				},
			},
		})

		ids := []string{"s0", "s1", "s2", "s3", "s4"}
		models := []string{"", "target-model", "other-model"}
		launchers := []string{"", "claude", "codex"}

		sessionModel := map[string]string{}
		sessionLauncher := map[string]string{}
		for _, id := range ids {
			sessionModel[id] = rapid.SampledFrom(models).Draw(rt, "model_"+id)
			sessionLauncher[id] = rapid.SampledFrom(launchers).Draw(rt, "launcher_"+id)
		}

		var procs [][2]string
		nProcs := rapid.IntRange(0, 6).Draw(rt, "nProcs")
		for range nProcs {
			id := rapid.SampledFrom(ids).Draw(rt, "procID")
			l := ""
			if rapid.Bool().Draw(rt, "procHasLauncher") {
				l = sessionLauncher[id]
			}
			procs = append(procs, [2]string{id, l})
		}

		var rts []proto.Session
		nRts := rapid.IntRange(0, 6).Draw(rt, "nRts")
		for range nRts {
			id := rapid.SampledFrom(ids).Draw(rt, "rtID")
			working := rapid.Bool().Draw(rt, "working")
			status := proto.StatusIdle
			if working {
				status = proto.StatusWorking
			}
			m := ""
			if rapid.Bool().Draw(rt, "rtHasModel") {
				m = sessionModel[id]
			}
			l := ""
			if rapid.Bool().Draw(rt, "rtHasLauncher") {
				l = sessionLauncher[id]
			}
			rts = append(rts, proto.Session{
				SessionID:           id,
				Launcher:            l,
				Model:               m,
				Status:              status,
				PendingInteractions: rapid.IntRange(0, 2).Draw(rt, "pending"),
			})
		}

		protectedSet := map[string]bool{}
		procFailSet := map[string]bool{}
		for _, id := range ids {
			if rapid.Bool().Draw(rt, "prot_"+id) {
				protectedSet[id] = true
			}
			if rapid.Bool().Draw(rt, "fail_"+id) {
				procFailSet[id] = true
			}
		}

		// Compute expected safety & eligibility facts.
		hasPending := map[string]bool{}
		rtModel := map[string]string{}
		rtWorking := map[string]bool{}
		for _, sess := range rts {
			if sess.PendingInteractions > 0 {
				hasPending[sess.SessionID] = true
			}
			if rtModel[sess.SessionID] == "" && sess.Model != "" {
				rtModel[sess.SessionID] = sess.Model
			}
			if sess.Status == proto.StatusWorking || sess.State == proto.StateWorking {
				rtWorking[sess.SessionID] = true
			}
		}
		inProc := map[string]bool{}
		for _, p := range procs {
			inProc[p[0]] = true
		}

		var procCalls, rtCalls []string
		got := st.SweepAndInterrupt(
			procs,
			rts,
			nil,
			func(sid string) bool { return protectedSet[sid] },
			func(sid string) error {
				procCalls = append(procCalls, sid)
				if procFailSet[sid] {
					return errors.New("proc failed")
				}
				return nil
			},
			func(sid string) error {
				rtCalls = append(rtCalls, sid)
				return nil
			},
		)

		// Invariant 1: Never interrupt any protected or pending-interaction session.
		for _, sid := range slices.Concat(procCalls, rtCalls, got) {
			if protectedSet[sid] || hasPending[sid] {
				rt.Fatalf("interrupted protected/pending session %q (protected=%v pending=%v)", sid, protectedSet[sid], hasPending[sid])
			}
		}
		// Invariant 2: No duplicate interrupted IDs.
		seen := map[string]bool{}
		for _, sid := range got {
			if seen[sid] {
				rt.Fatalf("duplicate interrupted session %q in %v", sid, got)
			}
			seen[sid] = true
		}
		// Invariant 3: Every unprotected non-pending session matching target-model is interrupted if active.
		for _, id := range ids {
			if protectedSet[id] || hasPending[id] || rtModel[id] != "target-model" {
				continue
			}
			canProc := inProc[id] && !procFailSet[id]
			canRT := rtWorking[id]
			want := canProc || canRT
			if seen[id] != want {
				rt.Fatalf("session %q interrupted=%v, want %v (inProc=%v procFail=%v rtWorking=%v)", id, seen[id], want, inProc[id], procFailSet[id], rtWorking[id])
			}
		}
	})
}
