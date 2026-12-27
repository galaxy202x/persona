package httpauth

import (
	"fmt"
	"testing"
	"time"
)

type testLoginPolicy struct {
	failures   int
	window     time.Duration
	block      time.Duration
	maxSources int
}

func (p testLoginPolicy) Failures() int         { return p.failures }
func (p testLoginPolicy) Window() time.Duration { return p.window }
func (p testLoginPolicy) Block() time.Duration  { return p.block }
func (p testLoginPolicy) MaxSources() int       { return p.maxSources }

func TestLoginLimiterBackwardClockAndReducedCap(t *testing.T) {
	cfg := testLoginPolicy{failures: 2, window: 10 * time.Second, block: 20 * time.Second, maxSources: 4}
	var l LoginLimiter
	base := time.Unix(1700000000, 0)

	l.Fail("admin-a", base, cfg)
	l.Fail("admin-a", base, cfg)
	steppedBack := base.Add(-time.Hour)
	if retry := l.Retry("admin-a", steppedBack, cfg); retry > cfg.block {
		t.Fatalf("Retry after 1h backward clock step = %v, want <= %v", retry, cfg.block)
	}
	if retry := l.Retry("admin-a", steppedBack.Add(cfg.block), cfg); retry != 0 {
		t.Fatalf("block did not expire %v after backward clock step: retry = %v", cfg.block, retry)
	}

	// Backward clock step must not stall periodic sweep.
	var l2 LoginLimiter
	l2.Fail("x", base, cfg)
	l2.buckets["expired"] = loginBucket{failures: 1, until: steppedBack.Add(-time.Second)}
	l2.Retry("other", steppedBack, cfg)
	if _, ok := l2.buckets["expired"]; ok {
		t.Fatal("sweep stalled after backward clock step and left expired bucket")
	}

	// Unblocked failure window must not stretch beyond cfg.Window() across a backward clock step.
	var l3 LoginLimiter
	l3.Fail("u", base, cfg)
	// Stepping back 1h then advancing 11s (> window=10s) must reset the unblocked failure count.
	l3.Retry("u", steppedBack, cfg)
	if n := l3.Fail("u", steppedBack.Add(11*time.Second), cfg); n != 1 {
		t.Fatalf("unblocked failure count after backward clock + window expiry = %d, want 1", n)
	}

	// Lowering MaxSources below current table size must trim down to the new cap.
	var l4 LoginLimiter
	for i := 0; i < 4; i++ {
		l4.Fail(fmt.Sprintf("src-%d", i), base, cfg)
	}
	small := cfg
	small.maxSources = 2
	l4.Fail("src-new", base, small)
	if len(l4.buckets) > 2 {
		t.Fatalf("buckets after lowering MaxSources = %d, want <= 2", len(l4.buckets))
	}
}
