package memrecall

import (
	"testing"
	"time"
)

func TestRetryBackoffAndRefreshWindow(t *testing.T) {
	cases := []struct {
		failures int
		want     time.Duration
	}{
		{0, 10 * time.Second},
		{1, 10 * time.Second},
		{2, 20 * time.Second},
		{3, 30 * time.Second},
		{4, 30 * time.Second},
		{100, 30 * time.Second},
	}
	for _, tc := range cases {
		if got := RetryBackoff(tc.failures); got != tc.want {
			t.Errorf("RetryBackoff(%d) = %s, want %s", tc.failures, got, tc.want)
		}
		if got := CacheRefreshWindow(true, tc.failures); got != tc.want {
			t.Errorf("CacheRefreshWindow(true, %d) = %s, want %s", tc.failures, got, tc.want)
		}
	}
	if got := CacheRefreshWindow(false, 5); got != CacheFresh {
		t.Errorf("CacheRefreshWindow(false, 5) = %s, want %s", got, CacheFresh)
	}
	if CacheFresh != 15*time.Minute {
		t.Errorf("CacheFresh = %s, want 15m fallback TTL", CacheFresh)
	}
}

func TestCacheDayRolloverAndRefreshReason(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	t0 := time.Date(2026, 12, 26, 23, 55, 0, 0, loc)

	if CacheDayRolledOver(time.Time{}, t0) {
		t.Fatal("zero at must not report day rollover")
	}
	if CacheDayRolledOver(t0, t0.Add(-time.Minute)) {
		t.Fatal("clock step-back must not report day rollover")
	}
	if CacheDayRolledOver(t0, t0.Add(4*time.Minute+59*time.Second)) {
		t.Fatal("same calendar day must not report day rollover")
	}
	if !CacheDayRolledOver(t0, t0.Add(6*time.Minute)) {
		t.Fatal("crossing local midnight within 15m must report day rollover")
	}
	// Crossing UTC midnight while still on the same local calendar day must not roll over.
	utcMid := time.Date(2026, 12, 26, 7, 55, 0, 0, loc) // 23:55 UTC previous day
	if CacheDayRolledOver(utcMid, utcMid.Add(10*time.Minute)) {
		t.Fatal("same local day across UTC midnight must not roll over")
	}

	if got := CacheRefreshReason(time.Time{}, false, true, false, 0, t0); got != CacheRefreshCold {
		t.Fatalf("cold reason = %q, want %q", got, CacheRefreshCold)
	}
	if got := CacheRefreshReason(t0, false, true, false, 0, t0.Add(time.Minute)); got != CacheRefreshGenerationChanged {
		t.Fatalf("gen change reason = %q, want %q", got, CacheRefreshGenerationChanged)
	}
	if got := CacheRefreshReason(t0, true, false, false, 0, t0.Add(time.Minute)); got != CacheRefreshEvent {
		t.Fatalf("event reason = %q, want %q", got, CacheRefreshEvent)
	}
	if got := CacheRefreshReason(t0, true, true, false, 0, t0.Add(4*time.Minute)); got != "" {
		t.Fatalf("healthy same-day within 15m reason = %q, want empty", got)
	}
	if got := CacheRefreshReason(t0, true, true, false, 0, t0.Add(6*time.Minute)); got != CacheRefreshDayRollover {
		t.Fatalf("day rollover reason = %q, want %q", got, CacheRefreshDayRollover)
	}
	daytime := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	if got := CacheRefreshReason(daytime, true, true, false, 0, daytime.Add(14*time.Minute+59*time.Second)); got != "" {
		t.Fatalf("14m59s reason = %q, want empty", got)
	}
	if got := CacheRefreshReason(daytime, true, true, false, 0, daytime.Add(15*time.Minute)); got != CacheRefreshFallbackTTL {
		t.Fatalf("15m fallback reason = %q, want %q", got, CacheRefreshFallbackTTL)
	}
	if got := CacheRefreshReason(daytime, true, true, true, 1, daytime.Add(9*time.Second)); got != "" {
		t.Fatalf("failed within retry backoff reason = %q, want empty", got)
	}
	if got := CacheRefreshReason(daytime, true, true, true, 1, daytime.Add(10*time.Second)); got != CacheRefreshRetry {
		t.Fatalf("failed past retry backoff reason = %q, want %q", got, CacheRefreshRetry)
	}
}

func TestCacheStaleWindowBoundaries(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	if !CacheShouldKeepStale(true, true, t0, t0.Add(14*time.Minute+59*time.Second)) {
		t.Fatal("expected stale batch retained at 14m59s")
	}
	if !CacheShouldKeepStale(true, true, t0, t0.Add(15*time.Minute)) {
		t.Fatal("expected stale batch retained at exact 15m boundary")
	}
	if CacheShouldKeepStale(true, true, t0, t0.Add(15*time.Minute+time.Second)) {
		t.Fatal("expected stale batch dropped past 15m")
	}
	if !CacheShouldKeepStale(false, true, t0, t0.Add(time.Minute)) {
		t.Fatal("generation change with outage inside stale window must retain previous non-empty batch")
	}
	if CacheShouldKeepStale(false, true, t0, t0.Add(15*time.Minute+time.Second)) {
		t.Fatal("generation change past stale ceiling must drop stale batch")
	}
	if CacheShouldKeepStale(true, false, t0, t0.Add(time.Minute)) {
		t.Fatal("empty previous batch must not report keep-stale")
	}
	if CacheShouldKeepStale(true, true, time.Time{}, t0.Add(time.Minute)) {
		t.Fatal("zero staleSince must not keep stale batch")
	}

	if CacheStaleExpired(false, t0, t0.Add(20*time.Minute)) {
		t.Fatal("healthy cache must not expire as failed-stale")
	}
	if CacheStaleExpired(true, t0, t0.Add(15*time.Minute)) {
		t.Fatal("failed cache at exact 15m must not be expired yet")
	}
	if !CacheStaleExpired(true, t0, t0.Add(15*time.Minute+time.Second)) {
		t.Fatal("failed cache past 15m must expire")
	}
	if CacheStaleExpired(true, time.Time{}, t0.Add(20*time.Minute)) {
		t.Fatal("zero staleSince must not report stale expired")
	}
}
