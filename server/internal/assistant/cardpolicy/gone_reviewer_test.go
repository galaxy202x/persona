package cardpolicy

import (
	"testing"
	"time"
)

func TestOccurrenceCreatedAtMatches(t *testing.T) {
	created := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		wake time.Time
		card time.Time
		want bool
	}{
		{"same occurrence", created, created, true},
		{"zero wake identity never matches", time.Time{}, created, false},
		{"same id newer card", created.Add(time.Hour), created, false},
		{"older wake", created.Add(-time.Hour), created, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := OccurrenceCreatedAtMatches(tc.wake, tc.card); got != tc.want {
				t.Fatalf("OccurrenceCreatedAtMatches = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGenerationCurrent(t *testing.T) {
	if !GenerationCurrent(7, 7) {
		t.Fatal("an unchanged generation is current")
	}
	if GenerationCurrent(7, 8) {
		t.Fatal("a generation that moved during resolution is not current")
	}
	if GenerationCurrent(8, 7) {
		t.Fatal("an older sampled generation is not current")
	}
}
