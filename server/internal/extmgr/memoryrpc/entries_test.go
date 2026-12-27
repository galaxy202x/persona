package memoryrpc

import (
	"strings"
	"testing"
	"time"
)

func TestDayRolledOverAndSourceCacheReuse(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	t0 := time.Date(2026, 12, 26, 23, 55, 0, 0, loc)

	if DayRolledOver(time.Time{}, t0) {
		t.Fatal("zero cachedAt must not roll over")
	}
	if DayRolledOver(t0, t0.Add(-time.Second)) {
		t.Fatal("clock step-back must not roll over")
	}
	if DayRolledOver(t0, t0.Add(4*time.Minute+59*time.Second)) {
		t.Fatal("same calendar day must not roll over")
	}
	if !DayRolledOver(t0, t0.Add(6*time.Minute)) {
		t.Fatal("crossing local midnight must roll over")
	}

	if !CanReuseSourceCache(true, false, true, t0, t0.Add(4*time.Minute), SourceCacheFresh) {
		t.Fatal("expected targeted healthy same-day cache within 15m to be reusable")
	}
	if CanReuseSourceCache(true, false, true, t0, t0.Add(6*time.Minute), SourceCacheFresh) {
		t.Fatal("cache from previous calendar day must not be reused")
	}
	midday := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	if !CanReuseSourceCache(true, false, true, midday, midday.Add(14*time.Minute+59*time.Second), SourceCacheFresh) {
		t.Fatal("expected cache at 14m59s to be reusable")
	}
	if CanReuseSourceCache(true, false, true, midday, midday.Add(SourceCacheFresh), SourceCacheFresh) {
		t.Fatal("cache at 15m fallback boundary must not be reused")
	}
	if CanReuseSourceCache(false, false, true, midday, midday.Add(time.Minute), SourceCacheFresh) {
		t.Fatal("untargeted read must not reuse cache")
	}
	if CanReuseSourceCache(true, true, true, midday, midday.Add(time.Minute), SourceCacheFresh) {
		t.Fatal("dirty source must not reuse cache")
	}
}

func TestResolvePullReasonAndFormatFullPullLog(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	t0 := time.Date(2026, 12, 26, 23, 55, 0, 0, loc)
	midday := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "plugin_restart",
			got:  ResolvePullReason(true, true, true, true, true, PullReasonEvent, midday, midday.Add(time.Minute), SourceCacheFresh),
			want: PullReasonPluginRestart,
		},
		{
			name: "dirty_generation_changed",
			got:  ResolvePullReason(false, true, false, false, true, PullReasonGenerationChanged, midday, midday.Add(time.Minute), SourceCacheFresh),
			want: PullReasonGenerationChanged,
		},
		{
			name: "dirty_default_event",
			got:  ResolvePullReason(false, true, false, false, true, "", midday, midday.Add(time.Minute), SourceCacheFresh),
			want: PullReasonEvent,
		},
		{
			name: "retry_after_failure",
			got:  ResolvePullReason(false, true, true, false, false, PullReasonGenerationChanged, midday, midday.Add(time.Minute), SourceCacheFresh),
			want: PullReasonRetry,
		},
		{
			name: "reconfigured",
			got:  ResolvePullReason(false, false, false, true, false, "", time.Time{}, midday, SourceCacheFresh),
			want: PullReasonGenerationChanged,
		},
		{
			name: "cold",
			got:  ResolvePullReason(false, false, false, false, false, "", time.Time{}, midday, SourceCacheFresh),
			want: PullReasonCold,
		},
		{
			name: "day_rollover",
			got:  ResolvePullReason(false, false, false, false, true, "", t0, t0.Add(6*time.Minute), SourceCacheFresh),
			want: PullReasonDayRollover,
		},
		{
			name: "fallback_ttl",
			got:  ResolvePullReason(false, false, false, false, true, "", midday, midday.Add(SourceCacheFresh), SourceCacheFresh),
			want: PullReasonFallbackTTL,
		},
		{
			name: "untargeted_fresh_sibling",
			got:  ResolvePullReason(false, false, false, false, true, "", midday, midday.Add(2*time.Minute), SourceCacheFresh),
			want: PullReasonUntargeted,
		},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
	}

	if got := SourceFreshWindow(false); got != SourceCacheFresh {
		t.Fatalf("SourceFreshWindow(false) = %s, want %s", got, SourceCacheFresh)
	}
	if got := SourceFreshWindow(true); got != 2*SourceCacheFresh {
		t.Fatalf("SourceFreshWindow(true) = %s, want %s", got, 2*SourceCacheFresh)
	}
	if got := ChangedDirtyReason(true, 1); got != PullReasonPluginRestart {
		t.Fatalf("ChangedDirtyReason(true, 1) = %q, want %q", got, PullReasonPluginRestart)
	}
	if got := ChangedDirtyReason(false, 2); got != PullReasonGenerationChanged {
		t.Fatalf("ChangedDirtyReason(false, 2) = %q, want %q", got, PullReasonGenerationChanged)
	}
	if got := ChangedDirtyReason(false, 0); got != PullReasonEvent {
		t.Fatalf("ChangedDirtyReason(false, 0) = %q, want %q", got, PullReasonEvent)
	}
	if !InitialProcReady(0, 0, 1) || !InitialProcReady(0, 1, 1) {
		t.Fatal("InitialProcReady must allow 0 -> curGen first-ready transition")
	}
	if InitialProcReady(0, 0, 0) || InitialProcReady(0, 1, 2) || InitialProcReady(1, 1, 2) {
		t.Fatal("InitialProcReady must reject unready or post-restart generation mismatches")
	}

	line := FormatFullPullLog("qa-mem", "memory-a", PullReasonGenerationChanged, 250*time.Millisecond, 3, true)
	for _, want := range []string{
		"plugin qa-mem: memory.entries: full pull",
		"contribution=memory-a",
		"reason=generation_changed",
		"duration=250ms",
		"pages=3",
		"ok=true",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("FormatFullPullLog = %q, missing %q", line, want)
		}
	}

	clamped := FormatFullPullLog("qa-mem", "memory-a", "", -5*time.Second, 0, false)
	if !strings.Contains(clamped, "reason=untargeted") || !strings.Contains(clamped, "duration=0s") || !strings.Contains(clamped, "ok=false") {
		t.Fatalf("unexpected clamped log line: %q", clamped)
	}
}
