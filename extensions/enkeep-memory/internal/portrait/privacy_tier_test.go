package portrait

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestPortraitPrivacyTiers_L5_LedgerRef_ReadTimeCompute_AndFailClosed(t *testing.T) {
	stStore, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	stStore.S.DomainRelabelVersion = 1
	stStore.S.Entries["e-work"] = &entry.Entry{
		ID: "e-work", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable, Domain: entry.Work,
		Text: "prefers small focused pull requests with clear tests", Count: 3, Last: "2026-12-20",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chat/1", Day: "2026-12-20", Who: entry.WhoSelf, Quote: "keep PRs small"}},
	}
	stStore.S.Entries["e-hobby"] = &entry.Entry{
		ID: "e-hobby", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable, Domain: entry.Life,
		Text: "enjoys weekend landscape photography", Count: 3, Last: "2026-12-20",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chat/2", Day: "2026-12-20", Who: entry.WhoSelf, Quote: "shooting landscapes on Sunday"}},
	}
	ruleTiers := map[string]entry.PrivacyTier{
		"lr-work":   entry.PrivacyWorkOrGeneral,
		"lr-health": entry.PrivacyOwnerHealth,
	}
	ruleLookup := func(id string) (entry.PrivacyTier, entry.SourceKind) {
		if tier, ok := ruleTiers[id]; ok {
			return tier, entry.SourceNormal
		}
		return entry.PrivacyOwnerLife, entry.SourceMissing
	}

	opts := BuildOptions{
		Now:  time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC),
		Lang: "en",
		LedgerItems: []entry.ResidentLedgerItem{
			{ID: "lr-work", Kind: entry.LedgerKindGuardrail, Status: "hard", Text: "always verify before replying", EvidenceCount: 3},
			{ID: "lr-health", Kind: entry.LedgerKindGuardrail, Status: "hard", Text: "track personal recovery cadence", EvidenceCount: 3},
			{ID: "lr-dangling", Kind: entry.LedgerKindGuardrail, Status: "hard", Text: "dangling ledger ref rule", EvidenceCount: 3},
		},
	}
	baseline := Build(stStore.S, opts)

	idx, err := stStore.EnsurePrivacyIndex(nil)
	if err != nil {
		t.Fatalf("EnsurePrivacyIndex: %v", err)
	}
	built := Build(stStore.S, opts)

	// PR 1 must not alter any outbound portrait output (BioOverview, BioSentences, BasisHash, counts).
	if built.BioOverview != baseline.BioOverview || built.BasisHash != baseline.BasisHash ||
		built.ConfirmedCount != baseline.ConfirmedCount || built.SensitiveCount != baseline.SensitiveCount {
		t.Fatalf("portrait output changed after EnsurePrivacyIndex: baseline=%+v built=%+v", baseline, built)
	}

	// Read-time ComputeClaimPrivacyTier propagates LedgerRef tiers (work, health, and missing->fail-closed life).
	seen := map[string]entry.PrivacyTier{}
	for _, sec := range built.Sections {
		for _, cl := range sec.Claims {
			if cl.LedgerRef != "" {
				tier, _ := ComputeClaimPrivacyTier(cl, idx.Lookup, ruleLookup, stStore.S.DomainRelabelVersion, idx.Explicit)
				seen[cl.LedgerRef] = tier
			}
		}
	}
	if seen["lr-work"] != entry.PrivacyWorkOrGeneral {
		t.Errorf("claim lr-work tier = %q, want %q", seen["lr-work"], entry.PrivacyWorkOrGeneral)
	}
	if seen["lr-health"] != entry.PrivacyOwnerHealth {
		t.Errorf("claim lr-health tier = %q, want %q", seen["lr-health"], entry.PrivacyOwnerHealth)
	}
	if seen["lr-dangling"] != entry.PrivacyOwnerLife {
		t.Errorf("claim lr-dangling (missing LedgerRef) tier = %q, want %q", seen["lr-dangling"], entry.PrivacyOwnerLife)
	}

	// JSON serialization omits any privacy tier, and RefreshWithFingerprint reuse reflects updated rule tiers on next read.
	dir := t.TempDir()
	raw, _, _, err := SaveBytes(dir, built)
	if err != nil {
		t.Fatalf("SaveBytes: %v", err)
	}
	if strings.Contains(string(raw), "privacy_tier") || strings.Contains(string(raw), "PrivacyTier") {
		t.Fatalf("portrait.json must omit PrivacyTier: %s", string(raw))
	}
	refreshed, _, saved, err := RefreshWithFingerprint(context.Background(), stStore.S, dir, RefreshOptions{
		Now:         func() time.Time { return opts.Now },
		Lang:        opts.Lang,
		LedgerItems: opts.LedgerItems,
		SkipModel:   true,
	})
	if err != nil || saved {
		t.Fatalf("RefreshWithFingerprint reuse = (saved=%v, err=%v), want (false, nil)", saved, err)
	}
	ruleTiers["lr-work"] = entry.PrivacyOwnerLife
	for _, sec := range refreshed.Sections {
		for _, cl := range sec.Claims {
			tier, _ := ComputeClaimPrivacyTier(cl, idx.Lookup, ruleLookup, stStore.S.DomainRelabelVersion, idx.Explicit)
			if cl.LedgerRef == "lr-health" && tier != entry.PrivacyOwnerHealth {
				t.Errorf("reused claim lr-health tier = %q, want %q", tier, entry.PrivacyOwnerHealth)
			}
			if cl.LedgerRef == "lr-work" && tier != entry.PrivacyOwnerLife {
				t.Errorf("reused claim lr-work after rule upgrade = %q, want %q", tier, entry.PrivacyOwnerLife)
			}
			// Nil lookup fails closed (never work_or_general).
			nilTier, _ := ComputeClaimPrivacyTier(cl, nil, ruleLookup, stStore.S.DomainRelabelVersion, nil)
			if nilTier == entry.PrivacyWorkOrGeneral || !nilTier.Valid() {
				t.Errorf("nil-lookup claim %s tier = %q, want owner_life or owner_health", cl.ID, nilTier)
			}
		}
	}

	// L5 + MF-4 guardrail concrete private text + R2-MF-2 edit back keeps stricter of orig/shown.
	cHobby := PortraitClaim{ID: "cl-hobby", Dimension: entry.PortraitDimNonWorkInterests, EvidenceIDs: []string{"cl-hobby", "e-work"}}
	if got, _ := ComputeClaimPrivacyTier(cHobby, idx.Lookup, ruleLookup, 1, nil); got != entry.PrivacyOwnerLife {
		t.Fatalf("L5 non_work_interests claim = %q, want %q", got, entry.PrivacyOwnerLife)
	}
	cGuardrailConcrete := PortraitClaim{
		ID: "cl-ge", Dimension: entry.PortraitDimGuardrails, GuardrailExempt: true,
		EvidenceIDs: []string{"e-work"}, Text: "remind me about blood pressure medication prescription",
	}
	if got, _ := ComputeClaimPrivacyTier(cGuardrailConcrete, idx.Lookup, ruleLookup, 0, nil); got != entry.PrivacyOwnerHealth {
		t.Fatalf("MF-4 guardrail-exempt claim with concrete private text (v0) = %q, want %q", got, entry.PrivacyOwnerHealth)
	}
	cEditedBack := PortraitClaim{
		ID: "cl-eb", Dimension: entry.PortraitDimThinkingDecision,
		EvidenceIDs: []string{"e-work"}, Text: "track resting heart rate every morning",
		UserEdit: &entry.UserEdit{Text: "keep standups short"},
	}
	if got, _ := ComputeClaimPrivacyTier(cEditedBack, idx.Lookup, ruleLookup, 0, nil); got != entry.PrivacyOwnerHealth {
		t.Fatalf("R2-MF-2 claim edited back to plain text = %q, want %q", got, entry.PrivacyOwnerHealth)
	}
	if b, err := json.Marshal(refreshed); err != nil || strings.Contains(string(b), "PrivacyTier") {
		t.Fatalf("json.Marshal(refreshed) err=%v or leaked PrivacyTier", err)
	}
}
