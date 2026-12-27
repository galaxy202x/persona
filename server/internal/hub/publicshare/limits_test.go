package publicshare

import (
	"fmt"
	"testing"
	"time"
)

func TestLimiterBackwardClockDoesNotDrainCreditOrSkipEviction(t *testing.T) {
	var lim limiter
	base := time.Unix(1700000000, 0)

	if !lim.allow("k", 1, 5, base) {
		t.Fatal("initial allow unexpectedly denied")
	}
	// A 60s backward clock step must not subtract credits or poison the bucket.
	steppedBack := base.Add(-60 * time.Second)
	for i := range 4 {
		if !lim.allow("k", 1, 5, steppedBack) {
			t.Fatalf("burst request %d after backward clock step was spuriously denied", i)
		}
	}
	if lim.allow("k", 1, 5, steppedBack) {
		t.Fatal("bucket should be exhausted after 5 requests")
	}
	if !lim.allow("k", 1, 5, steppedBack.Add(time.Second)) {
		t.Fatal("bucket failed to refill 1s after backward clock step")
	}

	// At capacity with all existing buckets stamped ahead of now, eviction must still remove the oldest entry.
	var capped limiter
	future := base.Add(30 * time.Second)
	capped.buckets = make(map[string]bucket, 4096)
	for i := range 4096 {
		capped.buckets[fmt.Sprintf("seed:%d", i)] = bucket{
			credit: 5,
			at:     future,
			seen:   future.Add(time.Duration(i) * time.Millisecond),
		}
	}
	if !capped.allow("new-key", 1, 5, base) {
		t.Fatal("allow at capacity unexpectedly denied")
	}
	if got := len(capped.buckets); got > 4096 {
		t.Fatalf("buckets grew past 4096 cap after backward clock step: got %d", got)
	}
	if _, ok := capped.buckets["seed:0"]; ok {
		t.Fatal("oldest bucket seed:0 was not evicted")
	}
	if _, ok := capped.buckets["new-key"]; !ok {
		t.Fatal("newly inserted bucket missing")
	}
}
