package main

import (
	"testing"
	"time"
)

func TestParseSinceHandlesZonesAndRFC3339(t *testing.T) {
	// Date-only windows are UTC midnight in every time zone, so the same query sees the same boundary on every
	// computer and execution path.
	utcNow := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	utcWant := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if got := parseSince("2026-11-01", utcNow); !got.Equal(utcWant) {
		t.Fatalf("UTC date parse = %v, want %v", got, utcWant)
	}
	loc := time.FixedZone("UTC-03", -3*3600)
	localNow := time.Date(2026, 12, 29, 1, 0, 0, 0, loc)
	dayWant := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	if got := parseSince("2026-12-29", localNow); !got.Equal(dayWant) {
		t.Fatalf("date-only since in a non-UTC zone = %v, want UTC midnight %v", got, dayWant)
	}
	hits := []*SearchHit{
		{ID: "after", UpdatedAt: time.Date(2026, 12, 29, 0, 30, 0, 0, time.UTC)},
		{ID: "before", UpdatedAt: time.Date(2026, 12, 28, 23, 30, 0, 0, time.UTC)},
	}
	kept := evalWhere(hits, nil, map[string]string{"since": "2026-12-29"}, localNow)
	if len(kept) != 1 || kept[0].ID != "after" {
		t.Fatalf("date window kept %+v, want only the session after UTC midnight", kept)
	}

	// Relative windows and RFC3339 with an explicit offset remain exact regardless of the host time zone.
	if got, want := parseSince("2H", localNow), localNow.Add(-2*time.Hour); !got.Equal(want) {
		t.Fatalf("relative since = %v, want %v", got, want)
	}
	if got, want := parseSince("2026-12-29T00:00:00-03:00", localNow), time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("RFC3339 offset since = %v, want %v", got, want)
	}
	if got, want := parseSince("2026-12-29T00:00:00Z", localNow), dayWant; !got.Equal(want) {
		t.Fatalf("RFC3339 UTC since = %v, want %v", got, want)
	}
}
