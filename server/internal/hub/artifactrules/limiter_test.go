package artifactrules

import (
	"fmt"
	"testing"
	"time"
)

func TestIngressBackwardClockAndEviction(t *testing.T) {
	var lim Ingress
	limits := NewIngressLimits(60, 60) // ipRate = 1/s, ipBurst = 15; tokRate = 1/s, tokBurst = 15

	base := time.Unix(1700000000, 0)
	// First request succeeds and leaves 14 credits in html:ip and html:tok.
	rel, ok := lim.Enter("203.0.113.10:1234", "tok-a", true, limits, base)
	if !ok {
		t.Fatal("initial enter unexpectedly denied")
	}
	rel()

	// Wall clock steps backward by 60 seconds: credit must NOT go negative.
	steppedBack := base.Add(-60 * time.Second)
	rel, ok = lim.Enter("203.0.113.10:1234", "tok-a", true, limits, steppedBack)
	if !ok {
		t.Fatal("enter after 60s backward clock step was spuriously denied")
	}
	rel()

	// Exhaust remaining credits at steppedBack, then advance 1 second: refill must resume immediately.
	for i := 0; i < 13; i++ {
		rel, ok = lim.Enter("203.0.113.10:1234", "tok-a", true, limits, steppedBack)
		if !ok {
			t.Fatalf("expected burst request %d to succeed after backward clock step", i)
		}
		rel()
	}
	if _, ok := lim.Enter("203.0.113.10:1234", "tok-a", true, limits, steppedBack); ok {
		t.Fatal("expected bucket to be exhausted after 15 requests")
	}
	rel, ok = lim.Enter("203.0.113.10:1234", "tok-a", true, limits, steppedBack.Add(time.Second))
	if !ok {
		t.Fatal("expected bucket to refill 1s after backward clock step")
	}
	rel()

	// Fill bucket map to cap 8192 with future timestamps relative to a backward-stepped now.
	var capped Ingress
	future := base.Add(30 * time.Second)
	capped.buckets = make(map[string]bucket, 8192)
	for i := 0; i < 8192; i++ {
		capped.buckets[fmt.Sprintf("seed:%d", i)] = bucket{
			credit:   10,
			at:       future,
			timeSeen: future.Add(time.Duration(i) * time.Millisecond),
		}
	}
	rel, ok = capped.Enter("203.0.113.99:4321", "tok-new", true, limits, base)
	if !ok {
		t.Fatal("enter at bucket cap unexpectedly denied")
	}
	rel()
	if got := len(capped.buckets); got > 8192 {
		t.Fatalf("buckets grew past 8192 cap after backward clock step: got %d", got)
	}
	if _, hasIP := capped.buckets["html:ip:"+SourceKey("203.0.113.99:4321")]; !hasIP {
		t.Fatal("newly inserted IP bucket was evicted by its own token bucket insertion")
	}
	if _, hasTok := capped.buckets["html:tok:tok-new"]; !hasTok {
		t.Fatal("newly inserted token bucket missing")
	}
}

func TestIngressRejectedTokenDoesNotDrainIPBucket(t *testing.T) {
	var lim Ingress
	limits := NewIngressLimits(40, 60) // ipBurst = max(10, 10) = 10; tokBurst = max(15, 15) = 15
	now := time.Unix(1700000000, 0)

	// Exhaust hot token from other IPs so html:tok:hot has 0 credit.
	for i := 0; i < 15; i++ {
		rel, ok := lim.Enter(fmt.Sprintf("198.51.100.%d:1000", i+1), "hot", true, limits, now)
		if !ok {
			t.Fatalf("priming request %d failed", i)
		}
		rel()
	}

	// Victim IP hits the already-exhausted hot token 12 times (> ipBurst=10).
	const victimIP = "203.0.113.50:5555"
	for i := 0; i < 12; i++ {
		if _, ok := lim.Enter(victimIP, "hot", true, limits, now); ok {
			t.Fatalf("expected request %d to exhausted token to be denied", i)
		}
	}

	// Victim IP must still have its full IP burst (10) available for another artifact token.
	for i := 0; i < 10; i++ {
		rel, ok := lim.Enter(victimIP, "other-tok", true, limits, now)
		if !ok {
			t.Fatalf("victim IP request %d to unrelated artifact was denied after rejected hot-token hits", i)
		}
		rel()
	}
}

func TestIngressRateLimitExcludesSubresources(t *testing.T) {
	var lim Ingress
	now := time.Unix(1700000000, 0)
	limits := NewIngressLimits(60, 120)

	// 50 asset requests must NOT exhaust the HTML page-open bucket.
	for i := range 50 {
		rel, ok := lim.Enter("2001:db8:abcd:0012::"+fmt.Sprintf("%x", i+1), "tokhash", false, limits, now)
		if !ok {
			t.Fatalf("asset request %d unexpectedly rate-limited", i)
		}
		rel()
	}
	// HTML page open must still succeed immediately afterwards.
	rel, ok := lim.Enter("2001:db8:abcd:0012::99", "tokhash", true, limits, now)
	if !ok {
		t.Fatal("HTML page open after 50 assets should not be rate-limited")
	}
	rel()
}

func TestStateLimiterSpendsAllBucketsOrNone(t *testing.T) {
	var l StateLimiter
	now := time.Now()
	small := Rate{perMin: 60, burst: 1}
	if _, ok := l.Take(now, RateKey{"a", small}, RateKey{"b", small}); !ok {
		t.Fatal("first take")
	}
	if _, ok := l.Take(now, RateKey{"c", small}, RateKey{"b", small}); ok {
		t.Fatal("b should be empty")
	}
	if _, ok := l.Take(now, RateKey{"c", small}); !ok {
		t.Fatal("c was spent by a refused take")
	}
}

func TestSourceKeyGroupsIPv6ByPrefix(t *testing.T) {
	if got := SourceKey("2001:db8:1:2:aaaa::1:443"); got != "2001:db8:1:2::/64" {
		t.Fatalf("ipv6 source key = %q", got)
	}
	if got := SourceKey("[2001:db8:1:2:bbbb::9]:443"); got != "2001:db8:1:2::/64" {
		t.Fatalf("bounded ipv6 source key = %q", got)
	}
	if got := SourceKey("192.0.2.4:1234"); got != "192.0.2.4" {
		t.Fatalf("ipv4 source key = %q", got)
	}
	if got := SourceKey("[::ffff:192.0.2.4]:1"); got != "192.0.2.4" {
		t.Fatalf("mapped ipv4 source key = %q", got)
	}
}

func TestStateLimiterBackwardClockNonPositiveRateAndDuplicateKeys(t *testing.T) {
	var l StateLimiter
	base := time.Unix(1700000000, 0)
	rate := NewRate(60, 5) // 1/s, burst 5

	if _, ok := l.Take(base, NewRateKey("a", rate)); !ok {
		t.Fatal("initial take unexpectedly denied")
	}
	// A 60-second backward clock step must not drive bucket credits negative.
	steppedBack := base.Add(-60 * time.Second)
	for i := range 4 {
		if retry, ok := l.Take(steppedBack, NewRateKey("a", rate)); !ok {
			t.Fatalf("burst take %d after backward clock step denied (retry=%v)", i, retry)
		}
	}
	if retry, ok := l.Take(steppedBack, NewRateKey("a", rate)); ok || retry != time.Second {
		t.Fatalf("exhausted bucket after backward step: ok=%v retry=%v, want false and 1s", ok, retry)
	}
	if _, ok := l.Take(steppedBack.Add(time.Second), NewRateKey("a", rate)); !ok {
		t.Fatal("bucket did not refill 1s after backward clock step")
	}

	// Non-positive refill rate must never overflow retry duration to negative.
	var zeroRate StateLimiter
	if retry, ok := zeroRate.Take(base, NewRateKey("z", NewRate(0, 0))); ok || retry <= 0 {
		t.Fatalf("zero-rate take = (retry=%v, ok=%v), want positive retry and false", retry, ok)
	}

	// Duplicate keys in a single Take call must both consume credit atomically.
	var dup StateLimiter
	burst1 := NewRate(60, 1)
	if _, ok := dup.Take(base, NewRateKey("same", burst1), NewRateKey("same", burst1)); ok {
		t.Fatal("duplicate key with burst=1 succeeded on two spends in one Take")
	}
	if _, ok := dup.Take(base, NewRateKey("same", burst1)); !ok {
		t.Fatal("failed duplicate-key Take mutated the bucket")
	}
}

func TestLimiterReleaseCallbacksAreIdempotent(t *testing.T) {
	var ingress Ingress
	limits := NewIngressLimits(60, 60)
	now := time.Unix(1700000000, 0)
	rel, ok := ingress.Enter("203.0.113.10:1234", "tok", true, limits, now)
	if !ok {
		t.Fatal("ingress Enter denied")
	}
	rel()
	rel()
	if ingress.active != 0 {
		t.Fatalf("ingress.active after duplicate release = %d, want 0", ingress.active)
	}

	var state StateLimiter
	srel, ok := state.Enter()
	if !ok {
		t.Fatal("state Enter denied")
	}
	srel()
	srel()
	if state.active != 0 {
		t.Fatalf("state.active after duplicate release = %d, want 0", state.active)
	}
}

func TestStateLimiterCapEvictionPreservesExistingAndBoundsSize(t *testing.T) {
	base := time.Unix(1700000000, 0)
	rate := NewRate(60, 10)

	// 1. At cap, a Take touching only existing keys must not evict unrelated live buckets.
	var atCap StateLimiter
	atCap.buckets = make(map[string]bucket, stateBucketsLimit)
	for i := 0; i < stateBucketsLimit; i++ {
		atCap.buckets[fmt.Sprintf("seed:%d", i)] = bucket{credit: 10, at: base, timeSeen: base}
	}
	if _, ok := atCap.Take(base, NewRateKey("seed:0", rate), NewRateKey("seed:1", rate)); !ok {
		t.Fatal("take on existing keys at cap denied")
	}
	if got := len(atCap.buckets); got != stateBucketsLimit {
		t.Fatalf("existing-key take at cap changed bucket count to %d, want %d", got, stateBucketsLimit)
	}
	for i := 0; i < stateBucketsLimit; i++ {
		if _, ok := atCap.buckets[fmt.Sprintf("seed:%d", i)]; !ok {
			t.Fatalf("live bucket seed:%d was spuriously evicted on existing-key take", i)
		}
	}

	// 2. At cap, a Take mixing many existing keys and new keys must never evict a pending key
	// and must never allow len(buckets) to exceed stateBucketsLimit.
	for round := 0; round < 32; round++ {
		var mixed StateLimiter
		mixed.buckets = make(map[string]bucket, stateBucketsLimit)
		keys := make([]RateKey, 0, 513)
		for i := 0; i < stateBucketsLimit; i++ {
			k := fmt.Sprintf("k:%d", i)
			mixed.buckets[k] = bucket{credit: 10, at: base, timeSeen: base}
			if i < 512 {
				keys = append(keys, NewRateKey(k, rate))
			}
		}
		keys = append(keys, NewRateKey("brand-new", rate))
		if _, ok := mixed.Take(base, keys...); !ok {
			t.Fatalf("round %d: mixed take denied", round)
		}
		if got := len(mixed.buckets); got > stateBucketsLimit {
			t.Fatalf("round %d: buckets grew past cap: got %d, want <= %d", round, got, stateBucketsLimit)
		}
		if _, ok := mixed.buckets["brand-new"]; !ok {
			t.Fatalf("round %d: brand-new key missing after take", round)
		}
	}

	// 3. Just below cap with expired buckets present, adding multiple new keys must sweep expired
	// entries first instead of evicting live buckets.
	var withExpired StateLimiter
	withExpired.buckets = make(map[string]bucket, stateBucketsLimit-1)
	for i := 0; i < stateBucketsLimit-2; i++ {
		withExpired.buckets[fmt.Sprintf("live:%d", i)] = bucket{credit: 10, at: base, timeSeen: base}
	}
	withExpired.buckets["stale:0"] = bucket{credit: 10, at: base.Add(-10 * time.Minute), timeSeen: base.Add(-10 * time.Minute)}
	if _, ok := withExpired.Take(base, NewRateKey("fresh:1", rate), NewRateKey("fresh:2", rate)); !ok {
		t.Fatal("take crossing cap with stale entry denied")
	}
	if _, ok := withExpired.buckets["stale:0"]; ok {
		t.Fatal("stale bucket survived while crossing cap")
	}
	for i := 0; i < stateBucketsLimit-2; i++ {
		if _, ok := withExpired.buckets[fmt.Sprintf("live:%d", i)]; !ok {
			t.Fatalf("live bucket live:%d evicted despite stale bucket being eligible for TTL sweep", i)
		}
	}
}

func TestIngressNegativeRateDoesNotDrainCredit(t *testing.T) {
	var lim Ingress
	limits := NewIngressLimits(-60, -60) // negative rates must not drain existing credit over time
	base := time.Unix(1700000000, 0)

	rel, ok := lim.Enter("203.0.113.10:1234", "tok-neg", true, limits, base)
	if !ok {
		t.Fatal("initial enter unexpectedly denied")
	}
	rel()

	// After 30 seconds idle, remaining initial burst (9 IP / 14 token) must still be available.
	rel, ok = lim.Enter("203.0.113.10:1234", "tok-neg", true, limits, base.Add(30*time.Second))
	if !ok {
		t.Fatal("negative rate drained bucket credit during idle interval")
	}
	rel()
}
