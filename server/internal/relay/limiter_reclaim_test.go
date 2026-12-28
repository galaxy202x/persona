package relay

import (
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestLimiterReclaimsStaggeredExpiredBucketsAtCapacity(t *testing.T) {
	t.Run("staggered expiration after partial sweep does not lock out for full refill", func(t *testing.T) {
		l := newLimiter(voipPerMin, voipBurst) // refill = 30m
		l.maxKeys = 4
		t0 := time.Unix(1_800_000_000, 0)

		// Fill capacity with one early key at t0 and three keys 1s later.
		requiref(t, l.allowAt("dev:0", t0), "dev:0 rejected below cap")
		for i := 1; i < 4; i++ {
			requiref(t, l.allowAt(fmt.Sprintf("dev:%d", i), t0.Add(time.Second)), "dev:%d rejected below cap", i)
		}

		// Right after dev:0 expires (t0 + refill + 1ns), a sweep reclaims dev:0 and fills capacity again.
		t1 := t0.Add(l.refill + time.Nanosecond)
		requiref(t, l.allowAt("dev:4", t1), "dev:4 rejected after dev:0 expired")

		// Two seconds later, dev:1, dev:2, and dev:3 are ALL expired (older than 30m).
		// New devices MUST be admitted immediately instead of being locked out for the remaining ~30m.
		t2 := t0.Add(l.refill + 2*time.Second)
		for i := 5; i < 8; i++ {
			requiref(t, l.allowAt(fmt.Sprintf("dev:%d", i), t2), "dev:%d locked out while expired buckets sat at head", i)
		}
		if len(l.buckets) != 4 {
			t.Fatalf("buckets = %d, want 4", len(l.buckets))
		}
		// dev:4 (created at t1) must NOT have been evicted.
		if _, ok := l.buckets["dev:4"]; !ok {
			t.Fatal("fresh bucket dev:4 was evicted")
		}
	})

	t.Run("sweep triggered before expiry does not block reclamation once oldest expires", func(t *testing.T) {
		l := newLimiter(regPerMin, regBurst) // refill = 30s
		l.maxKeys = 4
		t0 := time.Unix(1_800_000_000, 0)

		// First two keys at t0, next two at t0 + 10s, then an overflow triggers sweep at t0 + 10s.
		requiref(t, l.allowAt("ip:0", t0), "ip:0 rejected")
		requiref(t, l.allowAt("ip:1", t0), "ip:1 rejected")
		requiref(t, l.allowAt("ip:2", t0.Add(10*time.Second)), "ip:2 rejected")
		requiref(t, l.allowAt("ip:3", t0.Add(10*time.Second)), "ip:3 rejected")
		requiref(t, !l.allowAt("ip:overflow", t0.Add(10*time.Second)), "overflow accepted while all buckets fresh")

		// At t0 + refill + 1ms, ip:0 and ip:1 are expired even though only (refill - 10s) elapsed since the overflow sweep.
		tExpired := t0.Add(l.refill + time.Millisecond)
		requiref(t, l.allowAt("ip:4", tExpired), "ip:4 locked out after ip:0 expired")
		requiref(t, l.allowAt("ip:5", tExpired), "ip:5 locked out after ip:1 expired")
		// ip:2 and ip:3 are still fresh; a 5th concurrent active key must still fail closed.
		requiref(t, !l.allowAt("ip:still-full", tExpired), "unseen key accepted when all remaining buckets are fresh")
	})
}

func TestLimiterStaggeredExpirationAndCapacityInvariantProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxKeys := rapid.IntRange(2, 8).Draw(rt, "max_keys")
		l := newLimiter(60, 4) // refill = 4s
		l.maxKeys = maxKeys
		now := time.Unix(1_800_000_000, 0)

		// Track last access timestamp of every currently tracked key in a reference model.
		tracked := map[string]time.Time{}
		steps := rapid.IntRange(10, 40).Draw(rt, "steps")
		nextID := 0

		for step := range steps {
			advanceMS := rapid.IntRange(0, 2500).Draw(rt, fmt.Sprintf("dt_%d", step))
			now = now.Add(time.Duration(advanceMS) * time.Millisecond)
			staleBefore := now.Add(-l.refill)

			useFresh := len(tracked) == 0 || rapid.Bool().Draw(rt, fmt.Sprintf("fresh_%d", step))
			var key string
			if useFresh {
				key = fmt.Sprintf("k:%d", nextID)
				nextID++
			} else {
				// Pick an existing key deterministically.
				idx := rapid.IntRange(0, nextID-1).Draw(rt, fmt.Sprintf("existing_%d", step))
				key = fmt.Sprintf("k:%d", idx)
			}

			_, known := tracked[key]
			hasExpiredTracked := false
			for _, at := range tracked {
				if at.Before(staleBefore) {
					hasExpiredTracked = true
					break
				}
			}

			allowed := l.allowAt(key, now)

			// Hard capacity bound must always hold.
			if len(l.buckets) > maxKeys {
				rt.Fatalf("step %d: buckets %d exceeded maxKeys %d", step, len(l.buckets), maxKeys)
			}

			// Invariant: a fresh key must NEVER be rejected when capacity is available OR any tracked bucket is expired.
			if !known && (len(tracked) < maxKeys || hasExpiredTracked) && !allowed {
				rt.Fatalf("step %d: fresh key %s rejected at now=%v despite len=%d/%d hasExpired=%v",
					step, key, now, len(tracked), maxKeys, hasExpiredTracked)
			}
			// Invariant: a fresh key must ALWAYS be rejected when at capacity with zero expired buckets.
			if !known && len(tracked) >= maxKeys && !hasExpiredTracked && allowed {
				rt.Fatalf("step %d: fresh key %s admitted past cap %d with no expired buckets", step, key, maxKeys)
			}

			// Sync reference map with limiter's live buckets and verify no fresh (unexpired) bucket was ever evicted.
			for k, at := range tracked {
				if !at.Before(staleBefore) {
					if _, stillThere := l.buckets[k]; !stillThere {
						rt.Fatalf("step %d: unexpired key %s (at=%v, staleBefore=%v) was prematurely evicted", step, k, at, staleBefore)
					}
				}
			}
			clear(tracked)
			for k, b := range l.buckets {
				tracked[k] = b.at
			}
		}
	})
}
