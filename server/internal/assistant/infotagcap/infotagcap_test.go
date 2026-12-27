package infotagcap

import (
	"slices"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestBookShortBudgetBelowCapKeepsUnknown(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i < 2; i++ {
		if !b.BeforeShort("s1", "fp", "key", now) {
			t.Fatal("an uncapped short send was settled to the track floor")
		}
		if b.Failures("s1") != 0 {
			t.Fatal("a short timeout created failure state below the cap")
		}
	}
	if !b.Before("s1", "fp", "key", now) {
		t.Fatal("short timeouts consumed the full-length attempt")
	}
}

func TestBookShortBudgetAdmitsNewContentAtCap(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i < DefaultCap; i++ {
		b.RecordFailure("s1", "fp", "old", "turn-a", now)
	}
	b.RecordFailure("s1", "fp", "old", "turn-b", now)
	if !b.BeforeShort("s1", "fp", "new", now) {
		t.Fatal("new content at the cap did not get a short model attempt")
	}
	if b.BeforeShort("s1", "fp", "new", now.Add(time.Second)) {
		t.Fatal("repeated short sends were not bounded")
	}
	if !b.Before("s1", "fp", "new", now.Add(time.Second)) {
		t.Fatal("a short timeout blocked the full-length recovery attempt")
	}
}

func TestBookModelChangeResetsBelowCap(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	for name, gate := range map[string]func(*Book, string, string, string, time.Time) bool{"full": (*Book).Before, "short": (*Book).BeforeShort} {
		t.Run(name, func(t *testing.T) {
			var b Book
			b.RecordFailure("s1", "fp-a", "key", "turn-a", now)
			b.RecordFailure("s1", "fp-a", "key", "turn-b", now)
			if !gate(&b, "s1", "fp-b", "key", now) {
				t.Fatal("model change did not probe")
			}
			if b.Failures("s1") != 0 {
				t.Fatal("model change preserved the old streak below the cap")
			}
			if b.RecordFailure("s1", "fp-a", "key", "turn-c", now) || b.Failures("s1") != 1 {
				t.Fatal("switching back restored the previous model's failures")
			}
		})
	}
}

func TestBookAlternatingInputsKeepTheirProbeBounds(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i < DefaultCap; i++ {
		b.RecordFailure("s1", "fp", "key-a", "turn-a", now)
	}
	b.RecordFailure("s1", "fp", "key-a", "turn-b", now)
	if !b.Before("s1", "fp", "key-b", now) {
		t.Fatal("new content did not get a probe")
	}
	if b.Before("s1", "fp", "key-a", now) || b.Before("s1", "fp", "key-b", now) {
		t.Fatal("alternating previously probed inputs bypassed their bounds")
	}
	if !b.Before("s1", "fp", "key-a", now.Add(DefaultProbe+time.Second)) {
		t.Fatal("expired input probe was not allowed")
	}
}

func TestBookUnknownTurnCannotReachTheCap(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i < DefaultCap+2; i++ {
		if b.RecordFailure("s1", "fp", "key", "", now) {
			t.Fatal("an unknown turn identity reached the two-turn cap")
		}
	}
	if b.RecordFailure("s1", "fp", "key", "turn-a", now) {
		t.Fatal("one known turn reached the cap")
	}
	if !b.RecordFailure("s1", "fp", "key", "turn-b", now) {
		t.Fatal("two known turn generations did not reach the cap")
	}
}

func TestBookShortFailureReachingCapArmsShortOnly(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var b Book
	b.RecordFailure("s1", "fp", "key", "turn-a", now)
	b.RecordFailure("s1", "fp", "key", "turn-b", now)
	if !b.BeforeShort("s1", "fp", "key", now) || !b.RecordShortFailure("s1", "fp", "key", "turn-b", now) {
		t.Fatal("the short failure did not reach the cap")
	}
	if b.BeforeShort("s1", "fp", "key", now) {
		t.Fatal("the cap-reaching short failure did not arm the short bound")
	}
	if !b.Before("s1", "fp", "key", now) {
		t.Fatal("the cap-reaching short failure consumed full recovery")
	}
}

func TestBookShortFailureKeepsFullRecovery(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i < DefaultCap; i++ {
		b.RecordFailure("s1", "fp", "old", "turn-a", now)
	}
	b.RecordFailure("s1", "fp", "old", "turn-b", now)
	if !b.BeforeShort("s1", "fp", "new", now) || !b.RecordShortFailure("s1", "fp", "new", "turn-c", now) {
		t.Fatal("changed content did not get and record its short attempt")
	}
	if !b.Before("s1", "fp", "new", now) {
		t.Fatal("a non-deadline short failure consumed the full-length recovery")
	}
	if b.BeforeShort("s1", "fp", "new", now) {
		t.Fatal("the short failure did not retain its short-send bound")
	}
}

func TestBookRequiresTwoTurnsBeforeFallback(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i < DefaultCap+2; i++ {
		if capped := b.RecordFailure("s1", "fp", "key", "turn-1", now); capped {
			t.Fatal("failures within one turn must not relax unknown to floor-known")
		}
		if !b.Before("s1", "fp", "key", now) {
			t.Fatal("one-turn burst must remain on the existing failure path")
		}
	}
	if !b.RecordFailure("s1", "fp", "key", "turn-2", now) {
		t.Fatal("failure in a second turn did not reach cap")
	}
	if b.Before("s1", "fp", "key", now) {
		t.Fatal("two-turn cap did not fall back")
	}
	if !b.Before("s2", "fp", "key", now) {
		t.Fatal("another sid was suppressed")
	}
	b.RecordSuccess("s1")
	if !b.Before("s1", "fp", "key", now) {
		t.Fatal("success did not reset")
	}
}

func TestBookModelContentAndTimeProbes(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i < DefaultCap; i++ {
		b.RecordFailure("s1", "fp-a", "key-a", "turn-a", now)
	}
	b.RecordFailure("s1", "fp-a", "key-a", "turn-b", now)
	if !b.Before("s1", "fp-b", "key-a", now) {
		t.Fatal("model change did not probe")
	}
	for i := 0; i < DefaultCap; i++ {
		b.RecordFailure("s1", "fp-b", "key-a", "turn-c", now)
	}
	b.RecordFailure("s1", "fp-b", "key-a", "turn-d", now)
	if !b.Before("s1", "fp-b", "key-b", now) {
		t.Fatal("new content did not probe")
	}
	if b.Before("s1", "fp-b", "key-b", now) {
		t.Fatal("concurrent same-key probe was not leased")
	}
	later := now.Add(DefaultProbe + time.Second)
	if !b.Before("s1", "fp-b", "key-b", later) {
		t.Fatal("time probe was not allowed")
	}
	if b.Before("s1", "fp-b", "key-b", later) {
		t.Fatal("probe lease did not block a second caller")
	}
}

func TestTurnTextHandlesNonPositiveMaxRunes(t *testing.T) {
	for _, limit := range []int{0, -1, -100} {
		if got := TurnText("ask", "answer", limit); got != "" {
			t.Fatalf("TurnText(..., %d) = %q, want empty", limit, got)
		}
	}
}

func TestCachePutRespectsMaxAndUpdatesExistingInPlace(t *testing.T) {
	var c Cache
	c.Put("k1", []string{"finance"}, 0)
	if _, ok := c.Get("k1"); ok {
		t.Fatal("Cache.Put with max=0 stored an entry")
	}
	c.Put("k1", []string{"finance"}, -3)
	if _, ok := c.Get("k1"); ok {
		t.Fatal("Cache.Put with negative max stored an entry")
	}

	c.Put("k1", []string{"finance"}, 2)
	c.Put("k2", []string{"health"}, 2)
	// Updating an existing key at capacity must not wipe sibling entries.
	c.Put("k1", []string{"emotion"}, 2)
	got1, ok1 := c.Get("k1")
	got2, ok2 := c.Get("k2")
	if !ok1 || !slices.Equal(got1, []string{"emotion"}) {
		t.Fatalf("k1 after update = (%v, %v), want ([emotion], true)", got1, ok1)
	}
	if !ok2 || !slices.Equal(got2, []string{"health"}) {
		t.Fatalf("sibling k2 was wiped on in-place update: (%v, %v)", got2, ok2)
	}

	// Lowering max below current size must still enforce len(c.m) <= max.
	c.Put("k1", []string{"legal_id"}, 1)
	if len(c.m) > 1 {
		t.Fatalf("len(c.m) = %d after max reduced to 1, want <= 1", len(c.m))
	}
}

func TestBookBackwardClockClampsProbeDeadlines(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i < DefaultCap; i++ {
		b.RecordFailure("s1", "fp", "k1", "turn-a", t0)
	}
	b.RecordFailure("s1", "fp", "k1", "turn-b", t0)

	// Arm a short-only probe on k2 as well.
	if !b.BeforeShort("s1", "fp", "k2", t0) {
		t.Fatal("expected initial short probe for k2")
	}

	// Wall clock steps backward by 2 hours.
	tBack := t0.Add(-2 * time.Hour)
	if b.Before("s1", "fp", "k1", tBack) {
		t.Fatal("backward clock must preserve rate limit immediately")
	}
	if b.BeforeShort("s1", "fp", "k2", tBack) {
		t.Fatal("backward clock must preserve short rate limit immediately")
	}
	// After DefaultProbe from tBack, full recovery on k1 must be allowed again.
	if !b.Before("s1", "fp", "k1", tBack.Add(DefaultProbe)) {
		t.Fatal("full probe remained blocked beyond DefaultProbe after backward clock step")
	}
	// After 30s from tBack, short probe on k2 must be allowed again.
	if !b.BeforeShort("s1", "fp", "k2", tBack.Add(30*time.Second)) {
		t.Fatal("short probe remained blocked beyond 30s after backward clock step")
	}
}

func TestRapidInfotagcapInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. TurnText never panics and never exceeds max(0, maxRunes).
		ask := rapid.String().Draw(rt, "ask")
		answer := rapid.String().Draw(rt, "answer")
		limit := rapid.IntRange(-10, 64).Draw(rt, "limit")
		out := TurnText(ask, answer, limit)
		if limit <= 0 {
			if out != "" {
				rt.Fatalf("TurnText(..., %d) = %q, want empty", limit, out)
			}
		} else if utf8.RuneCountInString(out) > limit {
			rt.Fatalf("TurnText exceeded limit %d: got %d runes", limit, utf8.RuneCountInString(out))
		}

		// 2. Cache.Put enforces len(c.m) <= max(0, max) and preserves siblings on in-place update.
		var cache Cache
		steps := rapid.IntRange(1, 20).Draw(rt, "cacheSteps")
		for range steps {
			k := rapid.SampledFrom([]string{"a", "b", "c", "d"}).Draw(rt, "k")
			capMax := rapid.IntRange(-2, 4).Draw(rt, "capMax")
			prevHad := false
			prevLen := len(cache.m)
			if cache.m != nil {
				_, prevHad = cache.m[k]
			}
			cache.Put(k, []string{k}, capMax)
			if capMax <= 0 {
				if len(cache.m) != 0 {
					rt.Fatalf("len(cache.m) = %d with capMax=%d", len(cache.m), capMax)
				}
				continue
			}
			if len(cache.m) > capMax {
				rt.Fatalf("len(cache.m) = %d > capMax=%d", len(cache.m), capMax)
			}
			if prevHad && prevLen <= capMax && len(cache.m) != prevLen {
				rt.Fatalf("in-place update at len=%d <= max=%d altered size to %d", prevLen, capMax, len(cache.m))
			}
		}

		// 3. Book probes stay bounded to <= DefaultProbe / 30s across backward clock jumps.
		var book Book
		base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
		for i := 0; i < DefaultCap; i++ {
			book.RecordFailure("s1", "fp", "k", "turn-a", base)
		}
		book.RecordFailure("s1", "fp", "k", "turn-b", base)
		jumpBack := time.Duration(rapid.IntRange(1, 180).Draw(rt, "jumpMin")) * time.Minute
		tBack := base.Add(-jumpBack)
		if book.Before("s1", "fp", "k", tBack) {
			rt.Fatal("Before bypassed rate limit on backward jump")
		}
		if !book.Before("s1", "fp", "k", tBack.Add(DefaultProbe)) {
			rt.Fatalf("Before still blocked at tBack+DefaultProbe after -%s jump", jumpBack)
		}
		if !book.BeforeShort("s1", "fp", "kShort", base) {
			rt.Fatal("expected initial short probe for kShort")
		}
		if book.BeforeShort("s1", "fp", "kShort", tBack) {
			rt.Fatal("BeforeShort bypassed rate limit on backward jump")
		}
		if !book.BeforeShort("s1", "fp", "kShort", tBack.Add(shortProbe)) {
			rt.Fatalf("BeforeShort still blocked at tBack+shortProbe after -%s jump", jumpBack)
		}
	})
}
