package memguard

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestCooldownBackwardClockRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		writes := 0
		w := &watcher{
			dir:       t.TempDir(),
			role:      "assistant",
			pid:       7,
			threshold: 512 * mib,
			now:       func() time.Time { return now },
			read:      func() usage { return usage{inUse: 600 * mib, live: 860 * mib, heapAlloc: 870 * mib} },
			write:     func(string) error { writes++; return nil },
		}

		const softLimit = int64(1000 * mib)
		policy := liveHeapPolicy{
			alertPercent:   80,
			recoverPercent: 70,
			alertSamples:   1,
			recoverSamples: 2,
			cooldown:       15 * time.Minute,
		}
		var alertCount int
		m := newLiveHeapMonitor("assistant", policy, func(string, ...any) { alertCount++ })

		var (
			lastSnap   time.Time
			hasSnap    bool
			wantWrites int
			lastAlert  time.Time
			hasAlert   bool
			wantAlerts int
		)

		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			switch rapid.IntRange(0, 4).Draw(rt, "deltaKind") {
			case 0: // backward step
				now = now.Add(-time.Duration(rapid.Int64Range(1, int64(2*time.Hour)).Draw(rt, "backNs")))
			case 1: // same timestamp
			case 2: // exact cooldown - 1ns from last snapshot
				if hasSnap {
					now = lastSnap.Add(cooldown - 1)
				}
			case 3: // exact cooldown boundary from last alert
				if hasAlert {
					now = lastAlert.Add(policy.cooldown)
				}
			case 4: // forward step
				now = now.Add(time.Duration(rapid.Int64Range(1, int64(30*time.Minute)).Draw(rt, "fwdNs")))
			}

			high := usage{inUse: 600 * mib, live: 860 * mib, heapAlloc: 870 * mib}
			w.maybeSnapshot(now, high)
			snapAllowed := !hasSnap || now.Before(lastSnap) || now.Sub(lastSnap) >= cooldown
			if snapAllowed {
				wantWrites++
				lastSnap = now
				hasSnap = true
			}
			if writes != wantWrites {
				rt.Fatalf("writes=%d want=%d (now=%v lastSnap=%v)", writes, wantWrites, now, lastSnap)
			}

			m.observe(now, softLimit, high, "")
			alertAllowed := !hasAlert || now.Before(lastAlert) || now.Sub(lastAlert) >= policy.cooldown
			if alertAllowed {
				wantAlerts++
				lastAlert = now
				hasAlert = true
			}
			if alertCount != wantAlerts {
				rt.Fatalf("alerts=%d want=%d (now=%v lastAlert=%v)", alertCount, wantAlerts, now, lastAlert)
			}
		}
	})
}
