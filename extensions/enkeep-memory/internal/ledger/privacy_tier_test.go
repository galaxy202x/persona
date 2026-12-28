package ledger

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestLedgerPrivacyTier_L2_O4_BoundClasses_Guardrail_AndReadTimeExport(t *testing.T) {
	type rec struct {
		t entry.PrivacyTier
		k entry.SourceKind
	}
	recs := map[string]rec{
		"e-work":        {entry.PrivacyWorkOrGeneral, entry.SourceNormal},
		"e-life":        {entry.PrivacyOwnerLife, entry.SourceNormal},
		"e-health":      {entry.PrivacyOwnerHealth, entry.SourceNormal},
		"e-tomb-health": {entry.PrivacyOwnerHealth, entry.SourceTombstone},
	}
	lookup := func(id string) (entry.PrivacyTier, entry.SourceKind) {
		if r, ok := recs[id]; ok {
			return r.t, r.k
		}
		return entry.PrivacyOwnerLife, entry.SourceMissing
	}

	cases := []struct {
		name string
		rule *LedgerRule
		rv   int
		want entry.PrivacyTier
	}{
		{"L2_mixed_health", &LedgerRule{ID: "lr-1", Status: StatusHard, Origin: "extracted", EvidenceIDs: []string{"e-work", "e-health"}, Text: "always verify"}, 1, entry.PrivacyOwnerHealth},
		{"L2_user_mixed_health", &LedgerRule{ID: "lr-2", Status: StatusActive, Origin: "user_authored", EvidenceIDs: []string{"e-work", "e-health"}, Text: "track metrics"}, 1, entry.PrivacyOwnerHealth},
		{"L2_mixed_life", &LedgerRule{ID: "lr-3", Status: StatusHard, Origin: "extracted", EvidenceIDs: []string{"e-work", "e-life"}, Text: "keep concise"}, 1, entry.PrivacyWorkOrGeneral},
		{"O4_user_unbacked", &LedgerRule{ID: "lr-4", Status: StatusActive, Origin: "user_authored", EvidenceIDs: []string{"syn:manual-1"}, Text: "run tests"}, 1, entry.PrivacyWorkOrGeneral},
		{"O4_auto_unbacked", &LedgerRule{ID: "lr-5", Status: StatusActive, Origin: "extracted", EvidenceIDs: []string{"syn:auto-1"}, Text: "auto rule"}, 1, entry.PrivacyOwnerLife},
		// Missing test #1: BoundClasses propagates life/health/missing.
		{"bound_classes_health", &LedgerRule{ID: "lr-bc-h", Status: StatusActive, Origin: "extracted", EvidenceIDs: []string{"e-work"}, BoundClasses: []string{"e-health"}, Text: "bound health"}, 1, entry.PrivacyOwnerHealth},
		{"bound_classes_life_only", &LedgerRule{ID: "lr-bc-l", Status: StatusActive, Origin: "extracted", BoundClasses: []string{"e-life"}, Text: "bound life"}, 1, entry.PrivacyOwnerLife},
		{"bound_classes_missing", &LedgerRule{ID: "lr-bc-m", Status: StatusActive, Origin: "extracted", EvidenceIDs: []string{"e-work"}, BoundClasses: []string{"no-such-class"}, Text: "bound missing"}, 1, entry.PrivacyOwnerLife},
		// MF-3: deleted/wrong health entry still elevates rule to health.
		{"tombstone_health", &LedgerRule{ID: "lr-th", Status: StatusActive, Origin: "extracted", EvidenceIDs: []string{"e-work", "e-tomb-health"}, Text: "with tombstone health"}, 1, entry.PrivacyOwnerHealth},
		// MF-4: GuardrailExempt with concrete private text cannot exempt legacy health text.
		{"guardrail_concrete_private_no_exempt", &LedgerRule{ID: "lr-ge-bad", Status: StatusActive, Origin: "user_authored", GuardrailExempt: true, Text: "remind about medication prescription and blood pressure"}, 0, entry.PrivacyOwnerHealth},
		{"guardrail_clean_exempt", &LedgerRule{ID: "lr-ge-ok", Status: StatusActive, Origin: "user_authored", GuardrailExempt: true, Text: "resting heart rate dashboard api retry rule"}, 0, entry.PrivacyWorkOrGeneral},
	}
	for _, tc := range cases {
		if got, _ := ComputeRulePrivacyTier(tc.rule, lookup, tc.rv, nil); got != tc.want {
			t.Errorf("%s: ComputeRulePrivacyTier = %q, want %q", tc.name, got, tc.want)
		}
	}

	// Non-must-fix #1: RulePrivacyLookup follows MergedInto via State.Resolve.
	ls := NewState()
	ls.Rules["lr-old"] = &LedgerRule{ID: "lr-old", Status: StatusRetired, Origin: "extracted", MergedInto: "lr-target", EvidenceIDs: []string{"e-work"}, Text: "old shell"}
	ls.Rules["lr-target"] = &LedgerRule{ID: "lr-target", Status: StatusActive, Origin: "extracted", EvidenceIDs: []string{"e-work", "e-health"}, Text: "canonical target"}
	rl := RulePrivacyLookup(ls, lookup, 1, nil)
	if got, rk := rl("lr-old"); rk != entry.SourceNormal || got != entry.PrivacyOwnerHealth {
		t.Fatalf("RulePrivacyLookup(merged lr-old) = (%q, %d), want (owner_health, SourceNormal)", got, rk)
	}
	if got, rk := rl("lr-absent"); rk != entry.SourceMissing || got != entry.PrivacyOwnerLife {
		t.Fatalf("RulePrivacyLookup(missing) = (%q, %d), want (owner_life, SourceMissing)", got, rk)
	}

	// Group 3: ResidentItems / toResidentItemWithBatch computes PrivacyTier on read from State.PrivacyIndex()
	// and fails closed to owner_life when index is nil or empty (never work_or_general or unset).
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.S.DomainRelabelVersion = 1
	st.PutNewEntry(&entry.Entry{
		ID: "e-w", Facet: entry.Workflow, Grain: entry.Action, Status: entry.Stable, Domain: entry.Work,
		Text: "run targeted checks before commit", Count: 3, Last: "2026-12-20",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "c/1", Day: "2026-12-20", Who: entry.WhoSelf, Quote: "check first"}},
	})
	st.PutNewEntry(&entry.Entry{
		ID: "e-h", Facet: entry.World, Grain: entry.Action, Status: entry.Stable, Domain: entry.Health,
		Text: "annual blood pressure review", Count: 2, Last: "2026-12-20",
	})
	if err := st.Save(); err != nil {
		t.Fatalf("st.Save: %v", err)
	}

	expState := NewState()
	expState.Rules["lr-res-work"] = &LedgerRule{
		ID: "lr-res-work", Kind: entry.LedgerKindGuardrail, Status: StatusHard, Origin: "extracted",
		ConfirmedBy: "user", EvidenceIDs: []string{"e-w"}, EvidenceCount: 3, LastEvidenceAt: "2026-12-20",
		Text: "always run checks before commit",
	}
	expState.Rules["lr-res-health"] = &LedgerRule{
		ID: "lr-res-health", Kind: entry.LedgerKindGuardrail, Status: StatusHard, Origin: "extracted",
		ConfirmedBy: "user", EvidenceIDs: []string{"e-w", "e-h"}, EvidenceCount: 3, LastEvidenceAt: "2026-12-20",
		Text: "track recovery rhythm carefully",
	}
	items := expState.ExportResidentWithPolicy(st.S, "2026-12-26", DefaultPolicy())
	byID := map[string]entry.ResidentLedgerItem{}
	for _, it := range items {
		byID[it.ID] = it
	}
	if byID["lr-res-work"].PrivacyTier != entry.PrivacyWorkOrGeneral {
		t.Fatalf("ResidentLedgerItem lr-res-work = %q, want work_or_general", byID["lr-res-work"].PrivacyTier)
	}
	if byID["lr-res-health"].PrivacyTier != entry.PrivacyOwnerHealth {
		t.Fatalf("ResidentLedgerItem lr-res-health = %q, want owner_health", byID["lr-res-health"].PrivacyTier)
	}
	raw, err := json.Marshal(byID["lr-res-work"])
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(raw), "privacy_tier") || strings.Contains(string(raw), "PrivacyTier") {
		t.Fatalf("ResidentLedgerItem JSON must not contain PrivacyTier: %s", string(raw))
	}

	// Fail-closed when State has nil PrivacyIndex or empty PrivacyIndex (even for user-confirmed rule).
	nilIdxState := &store.State{DomainRelabelVersion: 1, Entries: st.S.Entries}
	for _, it := range expState.ExportResidentWithPolicy(nilIdxState, "2026-12-26", DefaultPolicy()) {
		if it.PrivacyTier != entry.PrivacyOwnerLife {
			t.Fatalf("nil-index ResidentLedgerItem %s = %q, want owner_life", it.ID, it.PrivacyTier)
		}
	}
	emptySt, _ := store.Open("")
	_ = emptySt.Save()
	for _, it := range expState.ExportResidentWithPolicy(emptySt.S, "2026-12-26", DefaultPolicy()) {
		if it.PrivacyTier != entry.PrivacyOwnerLife {
			t.Fatalf("empty-index ResidentLedgerItem %s = %q, want owner_life", it.ID, it.PrivacyTier)
		}
	}
}
