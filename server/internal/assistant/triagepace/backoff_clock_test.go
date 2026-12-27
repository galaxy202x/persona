package triagepace

import (
	"errors"
	"math"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

func TestBackoffOverflowAndInvalidJitter(t *testing.T) {
	// Near MaxInt64, doubling wait must saturate at most rather than wrapping negative.
	hugeMost := time.Duration(math.MaxInt64 - 100)
	hugeLeast := time.Duration(math.MaxInt64/2 + 10)
	for _, tc := range []struct {
		name   string
		fails  int
		least  time.Duration
		most   time.Duration
		jitter float64
	}{
		{"doubling_overflow", 4, hugeLeast, hugeMost, 0.5},
		{"many_fails_huge_most", 64, time.Minute, hugeMost, 0.5},
		{"jitter_addition_overflow", 1, hugeMost - 1, hugeMost, 1.0},
		{"nan_jitter_uncapped", 1, time.Minute, 30 * time.Minute, math.NaN()},
		{"nan_jitter_capped", 10, time.Minute, 30 * time.Minute, math.NaN()},
		{"neg_inf_jitter", 10, time.Minute, 30 * time.Minute, math.Inf(-1)},
		{"pos_inf_jitter", 10, time.Minute, 30 * time.Minute, math.Inf(1)},
		{"out_of_range_low_jitter", 2, time.Minute, 30 * time.Minute, -5.0},
		{"out_of_range_high_jitter", 2, time.Minute, 30 * time.Minute, 5.0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Backoff(tc.fails, tc.least, tc.most, tc.jitter)
			if got <= 0 || got > tc.most {
				t.Fatalf("Backoff(%d, %v, %v, %v) = %v, want in (0, %v]", tc.fails, tc.least, tc.most, tc.jitter, got, tc.most)
			}
		})
	}

	if got := Backoff(10, time.Minute, 30*time.Minute, math.NaN()); got != Backoff(10, time.Minute, 30*time.Minute, 0.5) {
		t.Fatalf("NaN jitter at cap: got %v, want neutral 0.5 value %v", got, Backoff(10, time.Minute, 30*time.Minute, 0.5))
	}
	if got := Backoff(1, time.Minute, 30*time.Minute, math.NaN()); got != time.Minute {
		t.Fatalf("NaN jitter uncapped: got %v, want %v", got, time.Minute)
	}
	if got := Backoff(3, 0, time.Minute, 0.5); got != 0 {
		t.Fatalf("zero least: got %v, want 0", got)
	}
	if got := Backoff(3, -time.Second, time.Minute, 0.5); got != 0 {
		t.Fatalf("negative least: got %v, want 0", got)
	}
	if got := Backoff(3, time.Minute, 0, 0.5); got != 0 {
		t.Fatalf("zero most: got %v, want 0", got)
	}
	if got := Backoff(3, time.Minute, -time.Second, 0.5); got != 0 {
		t.Fatalf("negative most: got %v, want 0", got)
	}
}

func TestBookBackwardClockSteps(t *testing.T) {
	t0 := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	b := &Book{jitter: func() float64 { return 0.5 }}

	// Triage cooldown must not freeze when wall clock steps backward before last.at.
	b.Sorted("gh:1", "Bob: hi\n", t0)
	m := NewMove("comment", "new comment", "Bob: hi\nnew comment\n", "2", "1")
	if step := b.Triage("gh:1", m, nil, DefaultCooldown, t0.Add(time.Minute)); !step.Waits() {
		t.Fatalf("within cooldown: got %+v, want wait", step)
	}
	if step := b.Triage("gh:1", m, nil, DefaultCooldown, t0.Add(-5*time.Minute)); !step.Asks() || step.Why() != "due" {
		t.Fatalf("after backward clock step: got %+v, want asks (due)", step)
	}

	// AdmitHeld must not stay pinned beyond AdmitMost when wall clock jumps backward.
	b.Held("p:1", inboxcontext.TriageFailed, "500", true, t0)
	b.Held("p:1", inboxcontext.TriageFailed, "500", true, t0) // until = t0 + 1m
	if _, _, held := b.AdmitHeld("p:1", t0.Add(10*time.Second)); !held {
		t.Fatal("expected held within normal backoff")
	}
	if _, _, held := b.AdmitHeld("p:1", t0.Add(-AdmitMost)); held {
		t.Fatal("AdmitHeld stayed pinned past AdmitMost after backward clock step")
	}

	// fail() must reset stale future failure runs after a large backward clock jump.
	failErr := errors.New("upstream 503")
	for range 5 {
		b.RouteRetry("ev:1", "triage", failErr, t0)
	}
	past := t0.Add(-(RouteMost + time.Hour))
	retry := b.RouteRetry("ev:1", "triage", failErr, past)
	if wait := retry.Sub(past); wait != RouteLeast {
		t.Fatalf("RouteRetry after large backward jump waited %v, want %v", wait, RouteLeast)
	}

	// RuledDue / DeferRuled / RuledWait must recover when wall clock steps backward past RuledMost.
	ruled := []string{"a", "b"}
	at := func(string) time.Time { return t0 }
	_ = RuledDue(b, ruled, t0, at) // sets until = t0 + 10m
	farBack := t0.Add(-RuledMost)
	if wait, _ := b.RuledWait(farBack); wait > RuledMost || wait > 0 {
		t.Fatalf("RuledWait after backward jump = %v, want <= 0", wait)
	}
	b.DeferRuled(farBack)
	if wait, _ := b.RuledWait(farBack); wait != RuledLeast {
		t.Fatalf("DeferRuled after backward jump left wait = %v, want %v", wait, RuledLeast)
	}
	// Set a far-future ruled wait again and confirm RuledDue recovers without stalling.
	_ = RuledDue(b, ruled, t0.Add(time.Hour), at)
	if got := RuledDue(b, ruled, farBack, at); len(got) != 2 {
		t.Fatalf("RuledDue after backward jump returned %v, want 2 items", got)
	}
}

func TestNilBookSafe(t *testing.T) {
	var b *Book
	now := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	m := NewMove("comment", "hi", "hi\n", "2", "1")
	if step := b.Triage("id", m, nil, DefaultCooldown, now); !step.Asks() {
		t.Fatalf("nil Book.Triage = %+v, want asks", step)
	}
	if _, _, held := b.AdmitHeld("id", now); held {
		t.Fatal("nil Book.AdmitHeld returned held=true")
	}
	b.Held("id", inboxcontext.TriageFailed, "err", true, now)
	b.Admitted("id", Saw("hi", nil), true)()
	if retry, err := b.Route("k", "triage", nil, now); err != nil || !retry.IsZero() {
		t.Fatalf("nil Book.Route(nil) = (%v, %v)", retry, err)
	}
	errBoom := errors.New("boom")
	if retry, err := b.Route("k", "triage", errBoom, now); err != errBoom || retry.Sub(now) != RouteLeast {
		t.Fatalf("nil Book.Route(err) = (%v, %v)", retry, err)
	}
	if retry := b.RouteRetry("k", "triage", errBoom, now); retry.Sub(now) != RouteLeast {
		t.Fatalf("nil Book.RouteRetry = %v", retry)
	}
	b.Related("lark", "chat", "10", true)
	if b.ModelRead("lark", "chat")("10") {
		t.Fatal("nil Book.ModelRead returned true")
	}
	b.RuledAnswered()
	b.DeferRuled(now)
	if got := RuledDue(b, []string{"a"}, now, func(string) time.Time { return now }); len(got) != 1 {
		t.Fatalf("nil RuledDue = %v, want 1 item", got)
	}
	if wait, fails := b.RuledWait(now); wait != 0 || fails != 0 {
		t.Fatalf("nil Book.RuledWait = (%v, %d), want (0, 0)", wait, fails)
	}
	b.EndRuledWait()
	b.Sorted("id", "hi", now)
	b.Sort("id", Saw("hi", nil))()
	b.Keep("id", m)()
	b.Forget("id")
}

func TestBackoffRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		fails := rapid.IntRange(-5, 1000).Draw(t, "fails")
		least := time.Duration(rapid.Int64Range(-1000, math.MaxInt64).Draw(t, "least"))
		most := time.Duration(rapid.Int64Range(-1000, math.MaxInt64).Draw(t, "most"))
		var jitter float64
		switch rapid.IntRange(0, 4).Draw(t, "jitter_kind") {
		case 0:
			jitter = rapid.Float64Range(0, 1).Draw(t, "jitter_unit")
		case 1:
			jitter = rapid.Float64Range(-100, 100).Draw(t, "jitter_wide")
		case 2:
			jitter = math.NaN()
		case 3:
			jitter = math.Inf(1)
		case 4:
			jitter = math.Inf(-1)
		}
		got := Backoff(fails, least, most, jitter)
		if least <= 0 || most <= 0 {
			if got != 0 {
				t.Fatalf("non-positive bounds (%v, %v): got %v, want 0", least, most, got)
			}
			return
		}
		if got < 0 || got > most {
			t.Fatalf("Backoff(%d, %v, %v, %v) = %v outside [0, %v]", fails, least, most, jitter, got, most)
		}
	})
}

func TestBookClockRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
		b := &Book{jitter: func() float64 { return 0.5 }}
		steps := rapid.IntRange(15, 60).Draw(t, "steps")
		m := NewMove("comment", "update", "line\n", "2", "1")
		ruled := []string{"r1", "r2"}
		at := func(string) time.Time { return now }

		for range steps {
			switch rapid.IntRange(0, 5).Draw(t, "op") {
			case 0: // forward step
				now = now.Add(time.Duration(rapid.Int64Range(0, int64(3*time.Hour)).Draw(t, "fwd")))
			case 1: // backward step
				now = now.Add(-time.Duration(rapid.Int64Range(int64(time.Second), int64(4*time.Hour)).Draw(t, "back")))
			case 2: // sort + check cooldown
				b.Sorted("it:1", "line\n", now)
				if step := b.Triage("it:1", m, nil, DefaultCooldown, now); !step.Waits() {
					t.Fatalf("expected wait right after sort, got %+v", step)
				}
			case 3: // held failure + verify bounded wait
				b.Held("p:1", inboxcontext.TriageFailed, "500", true, now)
				if _, _, held := b.AdmitHeld("p:1", now.Add(-AdmitMost-time.Second)); held {
					t.Fatal("AdmitHeld exceeded AdmitMost after backward step")
				}
			case 4: // route retry + verify wait <= RouteMost
				retry := b.RouteRetry("ev:1", "triage", errors.New("503"), now)
				if wait := retry.Sub(now); wait < 0 || wait > RouteMost {
					t.Fatalf("RouteRetry wait %v outside [0, %v]", wait, RouteMost)
				}
			case 5: // ruled retry + verify RuledWait <= RuledMost
				_ = RuledDue(b, ruled, now, at)
				if wait, _ := b.RuledWait(now); wait > RuledMost {
					t.Fatalf("RuledWait %v exceeded RuledMost %v", wait, RuledMost)
				}
			}
		}
	})
}
