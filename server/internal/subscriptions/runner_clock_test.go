package subscriptions

import (
	"context"
	"testing"
	"time"
)

func TestNextDailyDSTAndNilLocation(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load America/New_York: %v", err)
	}

	// Spring-forward gap: on 2026-03-08 in America/New_York clocks jump from 01:59:59 EST to 03:00:00 EDT.
	// At 01:45 EST (06:45 UTC), a daily 02:30 schedule must shift forward across the gap to 03:30 EDT (07:30 UTC),
	// not resolve backward to 01:30 EST and skip March 8 completely.
	beforeGap := time.Date(2026, 3, 8, 1, 45, 0, 0, ny)
	got := nextDaily("02:30", beforeGap, ny)
	want := time.Date(2026, 3, 8, 3, 30, 0, 0, ny).UTC()
	if !got.Equal(want) {
		t.Fatalf("spring-forward nextDaily(02:30, %s) = %s (%s), want %s (%s)",
			beforeGap, got, got.In(ny), want, want.In(ny))
	}

	// After the shifted run at 03:30 EDT, the next run is tomorrow at 02:30 EDT.
	gotAfterGap := nextDaily("02:30", want, ny)
	wantTomorrow := time.Date(2026, 3, 9, 2, 30, 0, 0, ny).UTC()
	if !gotAfterGap.Equal(wantTomorrow) {
		t.Fatalf("after spring-forward run nextDaily(02:30, %s) = %s, want %s", want, gotAfterGap, wantTomorrow)
	}

	// Fall-back ambiguous hour: on 2026-11-01 in America/New_York 01:30 occurs twice (EDT then EST).
	// Run once on the first pass (01:30 EDT = 05:30 UTC) and advance to Nov 2 afterwards.
	beforeFall := time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC) // 01:00 EDT
	gotFall := nextDaily("01:30", beforeFall, ny)
	wantFirstPass := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC) // 01:30 EDT
	if !gotFall.Equal(wantFirstPass) {
		t.Fatalf("fall-back nextDaily(01:30, %s) = %s, want %s", beforeFall, gotFall, wantFirstPass)
	}
	gotAfterFall := nextDaily("01:30", wantFirstPass, ny)
	wantNov2 := time.Date(2026, 11, 2, 1, 30, 0, 0, ny).UTC()
	if !gotAfterFall.Equal(wantNov2) {
		t.Fatalf("after fall-back run nextDaily(01:30, %s) = %s, want %s", wantFirstPass, gotAfterFall, wantNov2)
	}

	// Month boundary rollover (Jan 31 -> Feb 1) must not trigger false DST gap shifting.
	jan31Late := time.Date(2026, 1, 31, 9, 0, 0, 0, ny)
	gotFeb1 := nextDaily("08:00", jan31Late, ny)
	wantFeb1 := time.Date(2026, 2, 1, 8, 0, 0, 0, ny).UTC()
	if !gotFeb1.Equal(wantFeb1) {
		t.Fatalf("month rollover nextDaily = %s, want %s", gotFeb1, wantFeb1)
	}

	// Nil location must fall back to UTC without panicking.
	nowUTC := time.Date(2026, 6, 1, 7, 0, 0, 0, time.UTC)
	gotNilLoc := nextDaily("08:00", nowUTC, nil)
	wantNilLoc := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	if !gotNilLoc.Equal(wantNilLoc) {
		t.Fatalf("nil location nextDaily = %s, want %s", gotNilLoc, wantNilLoc)
	}
}

type recordingClock struct {
	fakeClock
	slept []time.Duration
}

func (c *recordingClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.slept = append(c.slept, d)
	c.mu.Unlock()
	return c.fakeClock.Sleep(ctx, d)
}

func TestGatePruneAndRunOneOnBackwardClockStep(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	g := &gate{calls: []time.Time{base, base.Add(-10 * time.Minute)}}
	// Step backward by 2 hours: future-dated timestamps must be pruned so the hourly budget is not stranded.
	g.prune(base.Add(-2 * time.Hour))
	if len(g.calls) != 0 {
		t.Fatalf("gate.prune after backward clock step kept %d future calls, want 0", len(g.calls))
	}

	// Verify runOne bounds the connector pacing sleep after a backward clock jump.
	e := newEnv(t)
	rc := &recordingClock{fakeClock: fakeClock{t: base}}
	svc := New(Options{Store: e.store, Connectors: e.conns, Clock: rc})
	sub := e.turnOn(e.create(itemsRecipe()))

	// First run at base sets g.last = base.
	svc.RunDue(e.ctx)
	if e.conn.callCount() != 1 {
		t.Fatalf("initial run calls = %d, want 1", e.conn.callCount())
	}

	// Step the clock backward by 2 hours and trigger RunNow.
	rc.advance(-2 * time.Hour)
	if _, err := svc.RunNow(e.ctx, sub.ID, Actor{}); err != nil {
		t.Fatal(err)
	}
	svc.RunDue(e.ctx)
	if e.conn.callCount() != 2 {
		t.Fatalf("second run calls = %d, want 2", e.conn.callCount())
	}
	for _, d := range rc.slept {
		if d > callGap+callJitter {
			t.Fatalf("backward clock step caused unbounded pacing sleep %v (max %v)", d, callGap+callJitter)
		}
	}
}
