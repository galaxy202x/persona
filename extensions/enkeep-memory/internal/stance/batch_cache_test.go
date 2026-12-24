package stance

import (
	"context"
	"testing"
)

func cacheBatchUnit(ref string) Unit {
	return Unit{
		Source:           "docs",
		Ref:              ref,
		Day:              "2026-12-24",
		Title:            "Batch cache decision",
		Body:             "Repeated extraction calls should only cache the large static prefix when multiple units run.",
		HasSummaryOrBody: true,
		SpeakerStatus:    SpeakerVerifiedSelf,
		SpeakerVerified:  true,
		OriginSpace:      "work",
		Projects:         []string{"proj-cache"},
		UpdatedAt:        "2026-12-24T09:00:00Z",
	}
}

func TestExtractUnitCacheSystemDecision(t *testing.T) {
	ctx := context.Background()
	rt := DefaultNoGPTRoute()
	u := cacheBatchUnit("docs/cache-single")

	t.Run("direct single call stays off", func(t *testing.T) {
		fm := &fakeStanceModel{}
		if _, err := ExtractUnit(ctx, fm, rt, u, nil); err != nil {
			t.Fatalf("ExtractUnit: %v", err)
		}
		if len(fm.calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(fm.calls))
		}
		if fm.calls[0].CacheSystem {
			t.Fatal("single ExtractUnit set CacheSystem=true")
		}
	})

	t.Run("explicit batch multiplicity opts in", func(t *testing.T) {
		fm := &fakeStanceModel{}
		if _, err := ExtractUnit(ctx, fm, rt, u, nil, true); err != nil {
			t.Fatalf("ExtractUnit(batch): %v", err)
		}
		if len(fm.calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(fm.calls))
		}
		if !fm.calls[0].CacheSystem {
			t.Fatal("batch ExtractUnit did not set CacheSystem=true")
		}
	})
}

func TestExtractBatchUnlockedPropagatesBatchMultiple(t *testing.T) {
	tests := []struct {
		name  string
		units []Unit
		want  bool
	}{
		{name: "one unit", units: []Unit{cacheBatchUnit("docs/cache-one")}, want: false},
		{name: "two units", units: []Unit{cacheBatchUnit("docs/cache-two-a"), cacheBatchUnit("docs/cache-two-b")}, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fm := &fakeStanceModel{}
			snap := &State{}
			if _, _, err := extractBatchUnlocked(context.Background(), snap, fm, DefaultNoGPTRoute(), tc.units, RunOptions{}); err != nil {
				t.Fatalf("extractBatchUnlocked: %v", err)
			}
			if len(fm.calls) != len(tc.units) {
				t.Fatalf("calls = %d, want %d", len(fm.calls), len(tc.units))
			}
			for i, req := range fm.calls {
				if req.CacheSystem != tc.want {
					t.Fatalf("call %d CacheSystem = %v, want %v", i, req.CacheSystem, tc.want)
				}
			}
		})
	}
}
