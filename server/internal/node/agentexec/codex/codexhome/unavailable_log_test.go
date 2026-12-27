package codexhome

import (
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestUnavailableLogLineFormat(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	got := UnavailableLogLine(NewUnavailableLogInfo(
		"/tmp/codex", ReasonProbeRunning, "", 0, 12, 3, now,
		now.Add(-5*time.Second), now.Add(-61*time.Second), now.Add(-2*time.Second),
	))
	want := "codex home unavailable home=\"/tmp/codex\" reason=probe_running snapshot_rows=12 " +
		"scan_ms=5000 probe_ms=61000 refresh_ms=2000 suppressed=3 holder=- held_ms=0"
	if got != want {
		t.Fatalf("line = %q\nwant %q", got, want)
	}
}

func TestUnavailableLogLineDefaultsAndHolder(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	got := UnavailableLogLine(NewUnavailableLogInfo(
		"h", ReasonError, "worker-1", 7*time.Millisecond, 0, 0, now, time.Time{}, time.Time{}, time.Time{},
	))
	if !strings.Contains(got, "holder=worker-1") || !strings.Contains(got, "held_ms=7") {
		t.Fatalf("holder/held not rendered: %q", got)
	}
	if strings.Contains(got, "scan_ms=-") || strings.Contains(got, "probe_ms=-") || strings.Contains(got, "refresh_ms=-") {
		t.Fatalf("zero starts must clamp to 0ms: %q", got)
	}
}

func TestUnavailableLogGateFirstCallBackwardClockAndNegativeHeld(t *testing.T) {
	// Nil gate must safely allow without panicking.
	var nilGate *UnavailableLogGate
	if ok, sup := nilGate.Allow(time.Unix(100, 0), time.Minute); !ok || sup != 0 {
		t.Fatalf("nil gate Allow = (%v, %d), want (true, 0)", ok, sup)
	}

	// First call at a small/epoch timestamp must not be suppressed against zero last.
	var g UnavailableLogGate
	if ok, sup := g.Allow(time.Time{}.Add(time.Second), time.Minute); !ok || sup != 0 {
		t.Fatalf("first call Allow = (%v, %d), want (true, 0)", ok, sup)
	}

	// Backward clock jump must not suppress forever.
	t0 := time.Unix(1_700_000_000, 0)
	var g2 UnavailableLogGate
	if ok, _ := g2.Allow(t0, time.Minute); !ok {
		t.Fatal("initial emit must be allowed")
	}
	if ok, _ := g2.Allow(t0.Add(10*time.Second), time.Minute); ok {
		t.Fatal("call within window must be suppressed")
	}
	if ok, sup := g2.Allow(t0.Add(-5*time.Second), time.Minute); !ok || sup != 1 {
		t.Fatalf("backward clock jump Allow = (%v, %d), want (true, 1)", ok, sup)
	}

	// Negative held duration must clamp to 0ms.
	line := UnavailableLogLine(NewUnavailableLogInfo(
		"h", ReasonError, "w", -25*time.Millisecond, 0, 0, t0, time.Time{}, time.Time{}, time.Time{},
	))
	if !strings.Contains(line, "held_ms=0") {
		t.Fatalf("negative held duration was not clamped to 0: %q", line)
	}
}

func TestRapidUnavailableLogGateWindowAndBackwardClock(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var g UnavailableLogGate
		base := time.Unix(1_700_000_000, 0)
		window := time.Duration(rapid.IntRange(1, 60_000).Draw(rt, "windowMS")) * time.Millisecond
		if ok, sup := g.Allow(base, window); !ok || sup != 0 {
			rt.Fatalf("first Allow = (%v, %d), want (true, 0)", ok, sup)
		}
		delta := time.Duration(rapid.IntRange(-30_000, 90_000).Draw(rt, "deltaMS")) * time.Millisecond
		ok, sup := g.Allow(base.Add(delta), window)
		wantOK := delta < 0 || delta >= window
		if ok != wantOK || sup != 0 {
			rt.Fatalf("Allow(delta=%s, window=%s) = (%v, %d), want (%v, 0)", delta, window, ok, sup, wantOK)
		}
	})
}
