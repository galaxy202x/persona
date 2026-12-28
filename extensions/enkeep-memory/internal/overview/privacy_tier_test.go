package overview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestOverviewPrivacyTier_O2_CoveredIDs_PolesRejected_AndImmutableSwap(t *testing.T) {
	type rec struct {
		t entry.PrivacyTier
		k entry.SourceKind
	}
	recs := map[string]rec{
		"cold-work": {entry.PrivacyWorkOrGeneral, entry.SourceNormal},
		"e-life":    {entry.PrivacyOwnerLife, entry.SourceNormal},
		"e-health":  {entry.PrivacyOwnerHealth, entry.SourceNormal},
	}
	lookup := func(id string) (entry.PrivacyTier, entry.SourceKind) {
		if r, ok := recs[id]; ok {
			return r.t, r.k
		}
		return entry.PrivacyUnset, entry.SourceMissing
	}

	cases := []struct {
		name      string
		p         *Pattern
		rv        int
		want      entry.PrivacyTier
		wantMixed bool
	}{
		{"O2_cold_work", &Pattern{ID: "ov:1", Facet: string(entry.Workflow), EvidenceIDs: []string{"cold-work"}}, 1, entry.PrivacyWorkOrGeneral, false},
		{"wm_mixed", &Pattern{ID: "ov:2", Facet: string(entry.Workflow), EvidenceIDs: []string{"cold-work", "e-life"}}, 1, entry.PrivacyWorkOrGeneral, true},
		{"world_mixed", &Pattern{ID: "ov:3", Facet: string(entry.World), EvidenceIDs: []string{"cold-work", "e-life"}}, 1, entry.PrivacyOwnerLife, false},
		{"wm_health", &Pattern{ID: "ov:4", Facet: string(entry.Tools), EvidenceIDs: []string{"cold-work", "e-health"}}, 1, entry.PrivacyOwnerHealth, false},
		{"dangling", &Pattern{ID: "ov:5", Facet: string(entry.Workflow), EvidenceIDs: []string{"missing-id"}}, 1, entry.PrivacyOwnerLife, false},
		// Missing test #2: CoveredIDs propagates life/health/missing.
		{"covered_health", &Pattern{ID: "ov:c1", Facet: string(entry.Workflow), EvidenceIDs: []string{"cold-work"}, CoveredIDs: []string{"e-health"}}, 1, entry.PrivacyOwnerHealth, false},
		{"covered_life_nonwm", &Pattern{ID: "ov:c2", Facet: string(entry.World), EvidenceIDs: []string{"cold-work"}, CoveredIDs: []string{"e-life"}}, 1, entry.PrivacyOwnerLife, false},
		{"covered_missing", &Pattern{ID: "ov:c3", Facet: string(entry.Workflow), EvidenceIDs: []string{"cold-work"}, CoveredIDs: []string{"no-such"}}, 1, entry.PrivacyOwnerLife, false},
		// Bug #5: Rejected and Poles carry legacy health text (v0).
		{"rejected_health_v0", &Pattern{ID: "ov:r1", Facet: string(entry.Workflow), EvidenceIDs: []string{"cold-work"}, Rejected: "skipping blood pressure checks"}, 0, entry.PrivacyOwnerHealth, false},
		{"poles_when_health_v0", &Pattern{ID: "ov:p1", Facet: string(entry.Workflow), EvidenceIDs: []string{"cold-work"}, Poles: []Pole{{When: "checking resting heart rate", Choice: "log daily"}}}, 0, entry.PrivacyOwnerHealth, false},
		{"poles_choice_health_v0", &Pattern{ID: "ov:p2", Facet: string(entry.Workflow), EvidenceIDs: []string{"cold-work"}, Poles: []Pole{{When: "evening", Choice: "record medication log"}}}, 0, entry.PrivacyOwnerHealth, false},
	}
	for _, tc := range cases {
		got, _, mixed := ComputePatternPrivacyTier(tc.p, lookup, tc.rv, nil)
		if got != tc.want || mixed != tc.wantMixed {
			t.Errorf("%s: ComputePatternPrivacyTier = (%q, mixed=%v), want (%q, mixed=%v)", tc.name, got, mixed, tc.want, tc.wantMixed)
		}
	}

	// Fail-closed when lookup is nil (index unavailable) and JSON omits any privacy tier field.
	if got, _, _ := ComputePatternPrivacyTier(&Pattern{ID: "ov:nil", Facet: string(entry.Workflow), EvidenceIDs: []string{"cold-work"}}, nil, 1, nil); got != entry.PrivacyOwnerLife {
		t.Fatalf("nil lookup pattern = %q, want owner_life", got)
	}
	if got, _, _ := ComputePatternPrivacyTier(&Pattern{ID: "ov:nil-h", Facet: string(entry.Workflow), Categories: []string{"health"}}, nil, 1, nil); got != entry.PrivacyOwnerHealth {
		t.Fatalf("nil lookup own-health pattern = %q, want owner_health", got)
	}
	raw, err := json.Marshal(&Pattern{ID: "ov:json", Facet: string(entry.Workflow), Lifecycle: Core, EvidenceIDs: []string{"cold-work"}, Text: "verify"})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(raw), "privacy_tier") || strings.Contains(string(raw), "PrivacyTier") {
		t.Fatalf("Pattern JSON must not contain PrivacyTier: %s", string(raw))
	}
}
