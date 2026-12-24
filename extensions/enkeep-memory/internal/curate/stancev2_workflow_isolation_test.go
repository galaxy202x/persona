package curate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

func stanceIsolationFixture() ([]triage.Decision, map[string]*Unit) {
	u := &Unit{
		Ref: "chats/library-review",
		Day: "2026-12-20",
		Meta: kbsrc.Meta{
			ID: "library-review", Kind: "dm", Name: "Synthetic Library Review",
			Space: "work", Projects: []string{"catalog"}, BodyState: kbsrc.BodyStateComplete,
		},
		Lines: []norm.Line{
			{N: 1, Time: "09:00", Speaker: "Partner", Body: "Should the catalog switch happen before the identifier audit?"},
			{N: 2, Time: "09:01", Speaker: "Owner", Body: "No: audit the identifiers first, rehearse on a small sample, then switch."},
			{N: 3, Time: "09:02", Speaker: "Owner", Body: "Keep a rollback copy until every sampled record resolves."},
		},
		Who: map[int]string{1: "person:p1", 2: entry.WhoSelf, 3: entry.WhoSelf},
	}
	admitted := []triage.Decision{{
		Chat: u.Ref, Action: triage.Include,
		Shown: map[int]bool{1: true, 2: true, 3: true},
	}}
	return admitted, map[string]*Unit{u.Ref: u}
}

// TestStanceV2UnitsByteStableAfterWorkflowChanges pins the Stage 2 unit bytes.
// The builder receives only admitted triage decisions and their units, never
// the entry store, so workflow extraction fields and lifecycle class changes
// cannot add an entry scan or alter this payload.
func TestStanceV2UnitsByteStableAfterWorkflowChanges(t *testing.T) {
	admitted, byRef := stanceIsolationFixture()
	units := buildStanceV2UnitsFromAdmitted("2026-12-20", admitted, byRef, 2, nil)
	if len(units) != 1 {
		t.Fatalf("units = %d, want 1", len(units))
	}
	raw, err := json.Marshal(units)
	if err != nil {
		t.Fatalf("marshal stance units: %v", err)
	}
	sum := sha256.Sum256(raw)
	got := hex.EncodeToString(sum[:])
	// Recorded from the builder before the workflow structure fields were added.
	const want = "cc05bbc4b5445f46b50b545b7476713ad39ab756627b8612b0f4edee1daf0628"
	if got != want {
		t.Fatalf("Stage 2 unit bytes changed: sha256=%s, want %s; body=%s", got, want, raw)
	}

	const iterations = 20
	start := time.Now()
	for i := 0; i < iterations; i++ {
		_ = buildStanceV2UnitsFromAdmitted("2026-12-20", admitted, byRef, 2, nil)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("%d Stage 2 constructions took %s, want under 5s (possible extra scan)", iterations, elapsed)
	}
}

func BenchmarkBuildStanceV2UnitsFromAdmitted(b *testing.B) {
	admitted, byRef := stanceIsolationFixture()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = buildStanceV2UnitsFromAdmitted("2026-12-20", admitted, byRef, 2, nil)
	}
}
