package sessionexec

import (
	"context"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestObserveIdleFencesInputAndReconnect(t *testing.T) {
	d := NewDirectory()
	const id = "session"
	free := func(context.Context) bool { return true }
	for _, q := range []*Queue{d.Writes(), d.Recovery()} {
		release := q.Take(id)
		if d.ObserveIdle(t.Context(), id, free) {
			t.Error("occupied queue passed")
		}
		release()
	}
	if d.ObserveIdle(t.Context(), id, func(context.Context) bool {
		d.Input().Arrive(id)()
		return true
	}) {
		t.Fatal("missed overlapping input")
	}
	if d.ObserveIdle(t.Context(), id, func(ctx context.Context) bool {
		d.Connect(ctx)
		return true
	}) {
		t.Fatal("crossed a reconnect")
	}
	if !d.ObserveIdle(t.Context(), id, func(context.Context) bool {
		d.Input().Arrive("other")()
		return true
	}) {
		t.Fatal("unrelated input vetoed a stop")
	}
}

func TestRecentStartsWithdrawOnlyTheirOwnAttempt(t *testing.T) {
	var starts RecentStarts
	then := time.Unix(1000, 0)
	now := then.Add(time.Second)
	drop := starts.Begin("agent", then, time.Minute)
	starts.Begin("agent", now, time.Minute)
	drop()
	if !starts.Within("agent", now, time.Minute, now.UnixNano()) || starts.Within("agent", now, time.Minute, now.UnixNano()+1) ||
		starts.Within("agent", now.Add(time.Minute), time.Minute, 0) {
		t.Fatal("wrong start window or stop ordering")
	}
	drop = starts.Begin("agent", now, time.Minute)
	starts.Begin("agent", now, time.Minute)
	drop()
	if !starts.Within("agent", now, time.Minute, 0) {
		t.Fatal("withdrew a later attempt with the same timestamp")
	}
	starts.Seen("agent")
	if starts.Within("agent", now, time.Minute, 0) {
		t.Fatal("start still held after observation")
	}
}

func TestRecentStartsBackwardClockAndObserveIdleNilCallback(t *testing.T) {
	var starts RecentStarts
	t0 := time.Unix(2000, 0)
	starts.Begin("agent", t0, time.Minute)
	// Backward clock jump must not treat future-dated start as within window.
	if starts.Within("agent", t0.Add(-time.Second), time.Minute, 0) {
		t.Fatal("RecentStarts.Within returned true when clock stepped backward")
	}
	// Begin after a backward clock jump must prune future-dated stale marks.
	starts.Begin("other", t0.Add(-2*time.Second), time.Minute)
	if starts.Within("agent", t0, time.Minute, 0) {
		t.Fatal("RecentStarts.Begin failed to prune future-dated mark on backward clock jump")
	}

	d := NewDirectory()
	if d.ObserveIdle(t.Context(), "s1", nil) {
		t.Fatal("ObserveIdle(nil) returned true, want false")
	}
}

func TestRapidRecentStartsWindowAndBackwardClock(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var starts RecentStarts
		base := time.Unix(1_700_000_000, 0)
		window := time.Duration(rapid.IntRange(1, 60_000).Draw(rt, "windowMS")) * time.Millisecond
		delta := time.Duration(rapid.IntRange(-30_000, 90_000).Draw(rt, "deltaMS")) * time.Millisecond
		starts.Begin("agent", base, window)
		got := starts.Within("agent", base.Add(delta), window, 0)
		want := delta >= 0 && delta < window
		if got != want {
			rt.Fatalf("Within(delta=%s, window=%s) = %v, want %v", delta, window, got, want)
		}
	})
}
