package usage

import (
	"math"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func TestSummarizeAndModelHoursSaturateExtremeCounters(t *testing.T) {
	st := &store.State{Format: 2, Days: []store.Day{
		{Date: "2026-11-12", Machine: "m-a", Buckets: []store.Bucket{{
			Minute: time.Date(2026, 11, 12, 9, 0, 0, 0, loc).Unix(),
			Model:  "alpha", Input: math.MaxInt64, Requests: math.MaxInt,
		}}},
		{Date: "2026-11-13", Machine: "m-a", Buckets: []store.Bucket{{
			Minute: time.Date(2026, 11, 13, 9, 0, 0, 0, loc).Unix(),
			Model:  "alpha", Input: math.MaxInt64, Requests: math.MaxInt,
		}}},
	}}

	r := Summarize(st, today(), 7, loc, Filter{})
	if r.Total.Input != math.MaxInt64 || r.Total.Total() != math.MaxInt64 || r.Total.Requests != math.MaxInt {
		t.Fatalf("saturated total = %+v total=%d, want MaxInt64 tokens and MaxInt requests", r.Total, r.Total.Total())
	}
	checkedDays := 0
	for _, d := range r.Trend {
		if d.Date != "2026-11-12" && d.Date != "2026-11-13" {
			continue
		}
		checkedDays++
		if d.Input != math.MaxInt64 || d.Total() != math.MaxInt64 || d.Requests != math.MaxInt {
			t.Fatalf("saturated trend day %+v total=%d, want MaxInt64 tokens and MaxInt requests", d, d.Total())
		}
	}
	if checkedDays != 2 {
		t.Fatalf("checked %d trend days, want 2", checkedDays)
	}
	if len(r.Models) != 1 || r.Models[0].Input != math.MaxInt64 || r.Models[0].Total() != math.MaxInt64 || r.Models[0].Requests != math.MaxInt {
		t.Fatalf("saturated model share = %+v, want MaxInt64 tokens and MaxInt requests", r.Models)
	}
	hours := ModelHours(st, "alpha", loc)
	if len(hours) != 2 {
		t.Fatalf("ModelHours returned %d hours, want 2", len(hours))
	}
	for _, h := range hours {
		if h.Input != math.MaxInt64 || h.Total() != math.MaxInt64 || h.Requests != math.MaxInt {
			t.Fatalf("saturated hour %+v total=%d, want MaxInt64 tokens and MaxInt requests", h, h.Total())
		}
	}
	if got := (Tokens{Input: math.MaxInt64, Output: 1}).Total(); got != math.MaxInt64 {
		t.Fatalf("Tokens.Total() overflow = %d, want MaxInt64", got)
	}
	if got := (Tokens{Input: math.MinInt64, Output: -1}).Total(); got != math.MinInt64 {
		t.Fatalf("Tokens.Total() underflow = %d, want MinInt64", got)
	}
}
