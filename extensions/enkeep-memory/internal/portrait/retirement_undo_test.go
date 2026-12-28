package portrait

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file use synthetic, neutral placeholders.

func TestRejectClaimsForLedgerBatchOpRecordsAllMatchedRefsAndBlocksPartialUndo(t *testing.T) {
	newBatchPortrait := func() (*Portrait, string, string) {
		p := New("en")
		p.GeneratedAt = "2026-12-01T08:00:00Z"
		p.DataThrough = "2026-12-01"
		secG, _ := p.Section(entry.PortraitDimGuardrails)
		secV, _ := p.Section(entry.PortraitDimValuesBeliefs)
		secG.Claims = append(secG.Claims, PortraitClaim{
			ID:              "pc-only-1",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            "Water ferns at noon",
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      SourceLedgerSynced,
			Confidence:      ConfidenceHigh,
			GuardrailExempt: true,
			LedgerRef:       "lr-loser-1",
			EvidenceIDs:     []string{"lr-loser-1", "ev-l1"},
			UpdatedAt:       "2026-12-01T08:00:00Z",
		})
		secV.Claims = append(secV.Claims, PortraitClaim{
			ID:          "pc-shared",
			Dimension:   entry.PortraitDimValuesBeliefs,
			Text:        "Prefer balanced hydration rhythms for ferns and orchids",
			Status:      entry.PortraitStatusConfirmed,
			SourceKind:  SourceSelfStatement,
			Confidence:  ConfidenceHigh,
			EvidenceIDs: []string{"ev-l1", "ev-l2"},
			UpdatedAt:   "2026-12-01T08:00:00Z",
		})
		p.Normalize()
		return p, "pc-only-1", "pc-shared"
	}

	specs := []LedgerRejectSpec{
		{
			LedgerRef:      "lr-loser-1",
			ExclusiveEvIDs: []string{"ev-l1"},
			Text:           "Water ferns at noon",
			MarkedBy:       "conflict_retire",
			At:             "2026-12-05T10:00:00Z",
			Reason:         "conflict_retired",
		},
		{
			LedgerRef:      "lr-loser-2",
			ExclusiveEvIDs: []string{"ev-l2"},
			Text:           "Mist orchids at midnight",
			MarkedBy:       "conflict_retire",
			At:             "2026-12-05T10:00:00Z",
			Reason:         "conflict_retired",
		},
	}

	t.Run("partial_undo_blocks_shared_claim_when_second_loser_blocked", func(t *testing.T) {
		p, only1, shared := newBatchPortrait()
		ops, _ := p.RejectClaimsForLedgerBatchOp("rop-batch-1", specs)
		if len(ops) != 2 {
			t.Fatalf("ops len = %d, want 2: %+v", len(ops), ops)
		}
		var sharedOp ClaimOp
		for _, op := range ops {
			if op.ClaimID == shared {
				sharedOp = op
			}
		}
		if sharedOp.LedgerRef != "lr-loser-1" || !slices.Equal(sharedOp.MatchedLedgerRefs, []string{"lr-loser-1", "lr-loser-2"}) {
			t.Fatalf("sharedOp refs mismatch: LedgerRef=%q MatchedLedgerRefs=%v", sharedOp.LedgerRef, sharedOp.MatchedLedgerRefs)
		}
		if sharedOp.After.Revision != sharedOp.Before.Revision+1 {
			t.Fatalf("shared claim revision should advance once: before=%d after=%d", sharedOp.Before.Revision, sharedOp.After.Revision)
		}

		restored, conflicts, _ := p.UndoClaimsForOp(
			"rop-batch-1",
			ops,
			map[string]bool{"lr-loser-1": true},
			map[string]bool{"lr-loser-2": true},
		)
		if !slices.Equal(restored, []string{only1}) {
			t.Fatalf("restored = %v, want [%s]", restored, only1)
		}
		if len(conflicts) != 1 || conflicts[0].ClaimID != shared || conflicts[0].Reason != "linked_rule_conflict" {
			t.Fatalf("conflicts = %+v, want linked_rule_conflict for %s", conflicts, shared)
		}
		if cl1, ok := p.FindClaim(only1); !ok || cl1.Status != entry.PortraitStatusConfirmed {
			t.Fatalf("only1 should be confirmed: ok=%v cl=%+v", ok, cl1)
		}
		if clS, ok := p.FindClaim(shared); !ok || clS.Status != entry.PortraitStatusRejected {
			t.Fatalf("shared claim should stay rejected: ok=%v cl=%+v", ok, clS)
		}
		// Tombstone for restored lr-loser-1 must be gone; tombstone for blocked lr-loser-2 must survive.
		if p.IsLineageTombstoned("lr-loser-1", []string{"ev-l1"}, "Water ferns at noon") {
			t.Fatalf("restored lr-loser-1 still tombstoned: %+v", p.RejectedLineages)
		}
		if !p.IsLineageTombstoned("lr-loser-2", []string{"ev-l2"}, "Mist orchids at midnight") {
			t.Fatalf("blocked lr-loser-2 lost tombstone protection: %+v", p.RejectedLineages)
		}
	})

	t.Run("independent_external_tombstone_on_second_matched_ref_blocks_undo", func(t *testing.T) {
		p, only1, shared := newBatchPortrait()
		ops, _ := p.RejectClaimsForLedgerBatchOp("rop-batch-2", specs)
		// Independent external tombstone targeting the 2nd matched ref (lr-loser-2) with no op ID.
		p.AddLineageTombstone(entry.LineageTombstone{
			LedgerRef: "lr-loser-2",
			MarkedBy:  "hub_mark_wrong",
			MarkedAt:  "2026-12-06T09:00:00Z",
			Reason:    "independent_wrong",
		})

		restored, conflicts, _ := p.UndoClaimsForOp(
			"rop-batch-2",
			ops,
			map[string]bool{"lr-loser-1": true, "lr-loser-2": true},
			nil,
		)
		if !slices.Equal(restored, []string{only1}) {
			t.Fatalf("restored = %v, want [%s]", restored, only1)
		}
		if len(conflicts) != 1 || conflicts[0].ClaimID != shared || conflicts[0].Reason != "independently_rejected" {
			t.Fatalf("conflicts = %+v, want independently_rejected for %s", conflicts, shared)
		}
		// Subsequent rebuild with live lr-loser-1 must NOT synthesize an unscoped evidence tombstone
		// from conflicted pc-shared that cross-infects restored pc-only-1.
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"ev-l1": {
					ID: "ev-l1", Facet: entry.Judgement, Grain: entry.Action, Type: "decision",
					Text: "Water ferns at noon", Status: entry.Candidate, Count: 1, Last: "2026-12-01",
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: "chats/ev-l1", Day: "2026-12-01",
						Who: entry.WhoSelf, Role: "user", Quote: "Water ferns at noon",
						Authority: entry.AuthDirectSelfStatement,
					}},
				},
			},
		}
		rebuilt := Build(st, BuildOptions{
			Now:         time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC),
			Lang:        "en",
			DataThrough: "2026-12-01",
			Existing:    p,
			LedgerItems: []entry.ResidentLedgerItem{{
				ID: "lr-loser-1", Kind: entry.LedgerKindGuardrail, Scope: "global",
				Text: "Water ferns at noon", Status: entry.LedgerStatusActive,
				Origin: "user_authored", GuardrailExempt: true,
				CoveredIDs: []string{"ev-l1"}, LastEvidenceAt: "2026-12-01",
			}},
		})
		if cl1, ok := rebuilt.FindClaim(ClaimID(entry.PortraitDimGuardrails, "Water ferns at noon")); !ok || cl1.Status != entry.PortraitStatusConfirmed {
			t.Fatalf("rebuilt live lr-loser-1 claim cross-infected after ref-only external conflict: ok=%v cl=%+v tombstones=%+v", ok, cl1, rebuilt.RejectedLineages)
		}
	})

	t.Run("independent_other_rule_evidence_tombstone_blocks_unlinked_claim_without_stripping", func(t *testing.T) {
		p := New("en")
		p.GeneratedAt = "2026-12-01T08:00:00Z"
		p.DataThrough = "2026-12-01"
		secV, _ := p.Section(entry.PortraitDimValuesBeliefs)
		secV.Claims = append(secV.Claims, PortraitClaim{
			ID: "pc-unlinked", Dimension: entry.PortraitDimValuesBeliefs,
			Text: "Track watering and repotting together", Status: entry.PortraitStatusConfirmed,
			SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh,
			EvidenceIDs: []string{"ev-l1", "ev-l3"},
			UpdatedAt:   "2026-12-01T08:00:00Z",
		})
		p.Normalize()

		ops, _ := p.RejectClaimsForLedgerBatchOp("rop-batch-3", specs[:1])
		// Independent rule-targeted tombstone for lr-rule-3 covering ev-l3.
		p.AddLineageTombstone(entry.LineageTombstone{
			LedgerRef:   "lr-rule-3",
			EvidenceIDs: []string{"ev-l3"},
			MarkedBy:    "ledger_retire",
			MarkedAt:    "2026-12-06T09:00:00Z",
			OperationID: "rop-rule-3",
		})

		restored, conflicts, _ := p.UndoClaimsForOp("rop-batch-3", ops, map[string]bool{"lr-loser-1": true}, nil)
		if len(restored) != 0 || len(conflicts) != 1 || conflicts[0].ClaimID != "pc-unlinked" || conflicts[0].Reason != "independently_rejected" {
			t.Fatalf("expected independently_rejected for unlinked claim, got restored=%v conflicts=%+v", restored, conflicts)
		}
		if cl, ok := p.FindClaim("pc-unlinked"); !ok || cl.Status != entry.PortraitStatusRejected {
			t.Fatalf("pc-unlinked should remain rejected: ok=%v cl=%+v", ok, cl)
		}
		// lr-rule-3's tombstone must retain ev-l3 intact!
		foundL3 := false
		for _, ts := range p.RejectedLineages {
			if ts.LedgerRef == "lr-rule-3" && slices.Contains(ts.EvidenceIDs, "ev-l3") {
				foundL3 = true
			}
		}
		if !foundL3 {
			t.Fatalf("undo stripped ev-l3 from independent lr-rule-3 tombstone: %+v", p.RejectedLineages)
		}
	})

	t.Run("legacy_claim_op_without_matched_ledger_refs_remains_compatible", func(t *testing.T) {
		p, only1, _ := newBatchPortrait()
		ops, _ := p.RejectClaimsForLedgerBatchOp("rop-legacy-1", specs[:1])
		// Strip MatchedLedgerRefs to simulate a persisted op written before this field existed.
		for i := range ops {
			ops[i].MatchedLedgerRefs = nil
		}
		restored, conflicts, _ := p.UndoClaimsForOp(
			"rop-legacy-1",
			ops,
			nil,
			map[string]bool{"lr-loser-1": true},
		)
		if len(restored) != 0 || len(conflicts) != 2 {
			t.Fatalf("legacy ClaimOp fallback mismatch: restored=%v conflicts=%+v", restored, conflicts)
		}
		if cl1, ok := p.FindClaim(only1); !ok || cl1.Status != entry.PortraitStatusRejected {
			t.Fatalf("only1 should stay rejected under legacy LedgerRef fallback: ok=%v cl=%+v", ok, cl1)
		}
	})
}

func TestReconcileRestoredRulePreservesNewerAndSiblingTombstones(t *testing.T) {
	p := New("en")
	p.GeneratedAt = "2026-12-01T08:00:00Z"
	p.DataThrough = "2026-12-01"
	secG, _ := p.Section(entry.PortraitDimGuardrails)
	secG.Claims = append(secG.Claims,
		PortraitClaim{
			ID: "pc-a", Dimension: entry.PortraitDimGuardrails, Text: "Rule A",
			Status: entry.PortraitStatusRejected, SourceKind: SourceLedgerSynced,
			Confidence: ConfidenceHigh, GuardrailExempt: true,
			LedgerRef: "lr-a", EvidenceIDs: []string{"lr-a", "ev-shared", "ev-a"},
			UpdatedAt: "2026-12-05T10:00:00Z", Revision: 2,
		},
		PortraitClaim{
			ID: "pc-b", Dimension: entry.PortraitDimGuardrails, Text: "Rule B",
			Status: entry.PortraitStatusRejected, SourceKind: SourceLedgerSynced,
			Confidence: ConfidenceHigh, GuardrailExempt: true,
			LedgerRef: "lr-b", EvidenceIDs: []string{"lr-b", "ev-shared", "ev-b"},
			UpdatedAt: "2026-12-05T10:00:00Z", Revision: 2,
		},
	)
	p.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef: "lr-a", EvidenceIDs: []string{"ev-a"}, TextFingerprint: "Rule A",
		MarkedBy: "ledger_retire", MarkedAt: "2026-12-05T10:00:00Z", OperationID: "rop-allowed-a",
	})
	p.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef: "lr-b", EvidenceIDs: []string{"ev-shared", "ev-b"}, TextFingerprint: "Rule B",
		MarkedBy: "ledger_retire", MarkedAt: "2026-12-05T10:00:00Z", OperationID: "rop-other-b",
	})
	p.Normalize()

	// Case 1: Allowed op is removed, sibling lr-b tombstone is narrowed (not deleted), pc-a restored, pc-b untouched.
	if !p.ReconcileRestoredRule("lr-a", []string{"ev-shared", "ev-a"}, "Rule A", []string{"rop-allowed-a"}, "2026-12-06T10:00:00Z", "2026-12-06T10:00:05Z") {
		t.Fatal("expected ReconcileRestoredRule to report changed=true")
	}
	if clA, ok := p.FindClaim("pc-a"); !ok || clA.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("pc-a not restored: ok=%v cl=%+v", ok, clA)
	}
	if clB, ok := p.FindClaim("pc-b"); !ok || clB.Status != entry.PortraitStatusRejected {
		t.Fatalf("pc-b disturbed: ok=%v cl=%+v", ok, clB)
	}
	if len(p.RejectedLineages) != 1 || p.RejectedLineages[0].LedgerRef != "lr-b" || !slices.Equal(p.RejectedLineages[0].EvidenceIDs, []string{"ev-b"}) {
		t.Fatalf("unexpected remaining tombstones: %+v", p.RejectedLineages)
	}

	// Case 2: Re-reject pc-a with a strictly newer timestamp (legacy untargeted/empty opID) -> ReconcileRestoredRule
	// with older restoredAt must preserve it and NOT un-reject pc-a.
	p.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef: "lr-a", EvidenceIDs: []string{"ev-a"}, TextFingerprint: "Rule A",
		MarkedBy: "portrait_reject", MarkedAt: "2026-12-06T10:05:00Z",
	})
	for i := range p.Sections {
		for j := range p.Sections[i].Claims {
			if p.Sections[i].Claims[j].ID == "pc-a" {
				p.Sections[i].Claims[j].Status = entry.PortraitStatusRejected
				p.Sections[i].Claims[j].UpdatedAt = "2026-12-06T10:05:00Z"
			}
		}
	}
	if p.ReconcileRestoredRule("lr-a", []string{"ev-shared", "ev-a"}, "Rule A", []string{"rop-allowed-a"}, "2026-12-06T10:00:00Z", "2026-12-06T10:06:00Z") {
		t.Fatal("ReconcileRestoredRule mutated portrait despite strictly newer independent rejection")
	}
	if clA, ok := p.FindClaim("pc-a"); !ok || clA.Status != entry.PortraitStatusRejected {
		t.Fatalf("pc-a was mistakenly un-rejected over newer tombstone: ok=%v cl=%+v", ok, clA)
	}
}

func TestBuildDoesNotCrossInfectLiveRuleFromUnlinkedClaimBlockedByOtherLoser(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"ev-l1": {
				ID: "ev-l1", Facet: entry.Judgement, Grain: entry.Action, Type: "decision",
				Text: "Water ferns at noon", Status: entry.Candidate, Count: 1, Last: "2026-12-01",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/ev-l1", Day: "2026-12-01",
					Who: entry.WhoSelf, Role: "user", Quote: "Water ferns at noon",
					Authority: entry.AuthDirectSelfStatement,
				}},
			},
			"ev-l2": {
				ID: "ev-l2", Facet: entry.Judgement, Grain: entry.Action, Type: "decision",
				Text: "Mist orchids at midnight", Status: entry.Candidate, Count: 1, Last: "2026-12-01",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/ev-l2", Day: "2026-12-01",
					Who: entry.WhoSelf, Role: "user", Quote: "Mist orchids at midnight",
					Authority: entry.AuthDirectSelfStatement,
				}},
			},
		},
	}

	// Same-dimension test: unlinked rejected guardrail sharing ev-l1 and ev-l2 (blocked only by
	// lr-loser-2's ev-l2 tombstone) must NOT cross-infect restored live guardrail lr-loser-1.
	existing := New("en")
	existing.DataThrough = "2026-12-01"
	secG, _ := existing.Section(entry.PortraitDimGuardrails)
	claimL1ID := ClaimID(entry.PortraitDimGuardrails, "Water ferns at noon")
	claimSharedID := ClaimID(entry.PortraitDimGuardrails, "Keep fern and orchid watering separate")
	secG.Claims = append(secG.Claims,
		PortraitClaim{
			ID: claimL1ID, Dimension: entry.PortraitDimGuardrails, Text: "Water ferns at noon",
			Status: entry.PortraitStatusConfirmed, SourceKind: SourceLedgerSynced,
			Confidence: ConfidenceHigh, GuardrailExempt: true,
			LedgerRef: "lr-loser-1", EvidenceIDs: []string{"lr-loser-1", "ev-l1"},
			UpdatedAt: "2026-12-05T10:00:00Z",
		},
		PortraitClaim{
			ID: claimSharedID, Dimension: entry.PortraitDimGuardrails, Text: "Keep fern and orchid watering separate",
			Status: entry.PortraitStatusRejected, SourceKind: SourceSelfStatement,
			Confidence: ConfidenceHigh, GuardrailExempt: true,
			EvidenceIDs: []string{"ev-l1", "ev-l2"},
			UpdatedAt:   "2026-12-05T10:00:00Z",
		},
	)
	existing.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef: "lr-loser-2", EvidenceIDs: []string{"ev-l2"}, TextFingerprint: "Mist orchids at midnight",
		MarkedBy: "conflict_retire", MarkedAt: "2026-12-05T10:00:00Z", OperationID: "rop-l2-active",
	})
	existing.Normalize()

	rebuilt := Build(st, BuildOptions{
		Now:         now,
		Lang:        "en",
		DataThrough: "2026-12-01",
		Existing:    existing,
		LedgerItems: []entry.ResidentLedgerItem{{
			ID: "lr-loser-1", Kind: entry.LedgerKindGuardrail, Scope: "global",
			Text: "Water ferns at noon", Status: entry.LedgerStatusActive,
			Origin: "user_authored", GuardrailExempt: true,
			CoveredIDs: []string{"ev-l1"}, LastEvidenceAt: "2026-12-01",
		}},
	})
	cl1, ok1 := rebuilt.FindClaim(claimL1ID)
	if !ok1 || cl1.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("live lr-loser-1 claim cross-infected on rebuild: ok=%v cl=%+v", ok1, cl1)
	}
	clS, okS := rebuilt.FindClaim(claimSharedID)
	if !okS || clS.Status != entry.PortraitStatusRejected {
		t.Fatalf("shared claim blocked by lr-loser-2 tombstone did not stay rejected: ok=%v cl=%+v", okS, clS)
	}

	// Unlinked live claim sharing ev-l1 in the same dimension as blocked pc-shared must ALSO stay
	// confirmed (and not cascade-poison lr-loser-1).
	stUnlinked := &store.State{
		Entries: map[string]*entry.Entry{
			"ev-l1": {
				ID: "ev-l1", Facet: entry.Persona, Grain: entry.Action, Type: "values",
				Text: "Appreciate midday sunlight across the greenhouse", Status: entry.Stable, Count: 2, Last: "2026-12-01",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/ev-l1-val", Day: "2026-12-01",
					Who: entry.WhoSelf, Role: "user", Quote: "Appreciate midday sunlight across the greenhouse",
					Authority: entry.AuthDirectSelfStatement,
				}},
			},
		},
	}
	existing2 := New("en")
	existing2.DataThrough = "2026-12-01"
	secV2, _ := existing2.Section(entry.PortraitDimValuesBeliefs)
	unlinkedL1ID := ClaimID(entry.PortraitDimValuesBeliefs, "Appreciate midday sunlight across the greenhouse")
	sharedV2ID := ClaimID(entry.PortraitDimValuesBeliefs, "Prefer balanced hydration rhythms")
	secV2.Claims = append(secV2.Claims,
		PortraitClaim{
			ID: unlinkedL1ID, Dimension: entry.PortraitDimValuesBeliefs, Text: "Appreciate midday sunlight across the greenhouse",
			Status: entry.PortraitStatusConfirmed, SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh,
			EvidenceIDs: []string{"ev-l1"}, UpdatedAt: "2026-12-05T10:00:00Z",
		},
		PortraitClaim{
			ID: sharedV2ID, Dimension: entry.PortraitDimValuesBeliefs, Text: "Prefer balanced hydration rhythms",
			Status: entry.PortraitStatusRejected, SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh,
			EvidenceIDs: []string{"ev-l1", "ev-l2"}, UpdatedAt: "2026-12-05T10:00:00Z",
		},
	)
	existing2.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef: "lr-loser-2", EvidenceIDs: []string{"ev-l2"}, TextFingerprint: "Mist orchids at midnight",
		MarkedBy: "conflict_retire", MarkedAt: "2026-12-05T10:00:00Z", OperationID: "rop-l2-active",
	})
	existing2.Normalize()

	rebuilt2 := Build(stUnlinked, BuildOptions{
		Now: now, Lang: "en", DataThrough: "2026-12-01", Existing: existing2,
		LedgerItems: []entry.ResidentLedgerItem{{
			ID: "lr-loser-1", Kind: entry.LedgerKindGuardrail, Scope: "global",
			Text: "Water ferns at noon", Status: entry.LedgerStatusActive,
			Origin: "user_authored", GuardrailExempt: true,
			CoveredIDs: []string{"ev-l1"}, LastEvidenceAt: "2026-12-01",
		}},
	})
	if clU, ok := rebuilt2.FindClaim(unlinkedL1ID); !ok || clU.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("restored unlinked ev-l1 claim was cross-infected by blocked shared claim: ok=%v cl=%+v", ok, clU)
	}
	if clG, ok := rebuilt2.FindClaim(ClaimID(entry.PortraitDimGuardrails, "Water ferns at noon")); !ok || clG.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("restored live lr-loser-1 was cascade-poisoned: ok=%v cl=%+v", ok, clG)
	}
}

func TestBuildPreservesLevel4NearDuplicateNegationFirst(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"ev-near-2": {
				ID: "ev-near-2", Facet: entry.Persona, Grain: entry.Action, Type: "values",
				Text:   "Value steady daily soil checks over sudden seasonal greenhouse overhauls",
				Status: entry.Stable, Count: 2, Last: "2026-12-07", Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/ev-near-2", Day: "2026-12-07",
					Who: entry.WhoSelf, Role: "user",
					Quote:     "Value steady daily soil checks over sudden seasonal greenhouse overhauls",
					Authority: entry.AuthDirectSelfStatement,
				}},
			},
		},
	}
	existing := New("en")
	existing.DataThrough = "2026-12-06"
	secV, _ := existing.Section(entry.PortraitDimValuesBeliefs)
	secV.Claims = append(secV.Claims, PortraitClaim{
		ID:        ClaimID(entry.PortraitDimValuesBeliefs, "Value steady daily soil checks over sudden seasonal overhauls"),
		Dimension: entry.PortraitDimValuesBeliefs,
		Text:      "Value steady daily soil checks over sudden seasonal overhauls",
		Status:    entry.PortraitStatusRejected, SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh,
		EvidenceIDs: []string{"ev-near-1"}, UpdatedAt: "2026-12-06T09:00:00Z",
	})
	existing.AddLineageTombstone(entry.LineageTombstone{
		EvidenceIDs:     []string{"ev-near-1"},
		TextFingerprint: "Value steady daily soil checks over sudden seasonal overhauls",
		MarkedBy:        "portrait_reject",
		MarkedAt:        "2026-12-06T09:00:00Z",
		OperationID:     "rop-near-1",
	})
	existing.Normalize()

	rebuilt := Build(st, BuildOptions{
		Now: now, Lang: "en", DataThrough: "2026-12-07", Existing: existing,
	})
	secAfter, _ := rebuilt.Section(entry.PortraitDimValuesBeliefs)
	for _, cl := range secAfter.Claims {
		if cl.Status != entry.PortraitStatusRejected {
			t.Fatalf("Level 4 near-duplicate resurrected as live claim %q alongside rejected claim: %+v", cl.Status, secAfter.Claims)
		}
	}
}

func TestReconcileRestoredRuleLocalTimezoneDateComparison(t *testing.T) {
	// At 2026-12-29 01:00:00.100+08:00 (still 2026-12-28 in UTC), a legacy date-only tombstone
	// stamped with local date "2026-12-29" must NOT be treated as strictly newer than restoredAt.
	restoredAt := "2026-12-29T01:00:00.100000000+08:00"
	if isStrictlyAfterTimestamp("2026-12-29", restoredAt) {
		t.Fatal("same local day date-only timestamp falsely treated as strictly after UTC+8 restoredAt")
	}
	if !isStrictlyAfterTimestamp("2026-12-30", restoredAt) {
		t.Fatal("next local day should be strictly after restoredAt")
	}
	if !isStrictlyAfterTimestamp("2026-12-29T01:00:00.200000000+08:00", restoredAt) {
		t.Fatal("later sub-second timestamp should be strictly after restoredAt")
	}
	if isStrictlyAfterTimestamp("2026-12-28T17:00:00.050000000Z", restoredAt) {
		t.Fatal("earlier UTC instant should not be strictly after UTC+8 restoredAt")
	}
}

func TestDropOrphanedBuildRejectedClaimsOnUndoAndReconcile(t *testing.T) {
	p := New("en")
	p.GeneratedAt = "2026-12-01T08:00:00Z"
	p.DataThrough = "2026-12-01"
	secG, _ := p.Section(entry.PortraitDimGuardrails)
	secT, _ := p.Section(entry.PortraitDimThinkingDecision)
	secG.Claims = append(secG.Claims, PortraitClaim{
		ID: "pc-rule-a", Dimension: entry.PortraitDimGuardrails, Text: "Close vents in frost",
		Status: entry.PortraitStatusConfirmed, SourceKind: SourceLedgerSynced,
		Confidence: ConfidenceHigh, GuardrailExempt: true,
		LedgerRef: "lr-a", EvidenceIDs: []string{"lr-a", "ev-a"},
		UpdatedAt: "2026-12-01T08:00:00Z",
	})
	p.Normalize()

	ops, _ := p.RejectClaimsForLedgerOp("rop-a", "lr-a", []string{"ev-a"}, "Keep vents closed", "ledger_retire", "2026-12-05T10:00:00Z", "retired")
	// Simulate a background portrait.Build creating an untracked Revision==0 build-rejected claim
	// from ev-a while lr-a is retired, PLUS a second Revision==0 claim covered by another rule lr-b,
	// PLUS an explicitly rejected Revision==1 claim.
	p.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef: "lr-b", EvidenceIDs: []string{"ev-b"}, MarkedBy: "ledger_retire", MarkedAt: "2026-12-05T10:00:00Z", OperationID: "rop-b",
	})
	secT, _ = p.Section(entry.PortraitDimThinkingDecision)
	secT.Claims = append(secT.Claims,
		PortraitClaim{
			ID: "pc-build-orphan", Dimension: entry.PortraitDimThinkingDecision, Text: "Keep vents closed",
			Status: entry.PortraitStatusRejected, SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh,
			EvidenceIDs: []string{"ev-a"}, UpdatedAt: "2026-12-01", Revision: 0,
		},
		PortraitClaim{
			ID: "pc-build-still-blocked", Dimension: entry.PortraitDimThinkingDecision, Text: "Both A and B",
			Status: entry.PortraitStatusRejected, SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh,
			EvidenceIDs: []string{"ev-a", "ev-b"}, UpdatedAt: "2026-12-01", Revision: 0,
		},
		PortraitClaim{
			ID: "pc-explicit-rev1", Dimension: entry.PortraitDimThinkingDecision, Text: "User explicitly rejected",
			Status: entry.PortraitStatusRejected, SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh,
			EvidenceIDs: []string{"ev-a"}, UpdatedAt: "2026-12-05T10:01:00Z", Revision: 1,
		},
	)

	restored, conflicts, _ := p.UndoClaimsForOp("rop-a", ops, map[string]bool{"lr-a": true}, nil)
	if !slices.Equal(restored, []string{"pc-rule-a"}) || len(conflicts) != 0 {
		t.Fatalf("unexpected undo result: restored=%v conflicts=%+v", restored, conflicts)
	}
	if _, stillOrphan := p.FindClaim("pc-build-orphan"); stillOrphan {
		t.Fatal("untracked Revision==0 build-rejected claim was not dropped when its sole op tombstone was undone")
	}
	if clB, ok := p.FindClaim("pc-build-still-blocked"); !ok || clB.Status != entry.PortraitStatusRejected {
		t.Fatalf("claim still covered by lr-b tombstone should remain rejected: ok=%v cl=%+v", ok, clB)
	}
	if clE, ok := p.FindClaim("pc-explicit-rev1"); !ok || clE.Status != entry.PortraitStatusRejected {
		t.Fatalf("explicitly rejected Revision>=1 claim should never be dropped: ok=%v cl=%+v", ok, clE)
	}
}

func TestRejectClaimForOpPopulatesNormalizedEvidenceIDsPerClaim(t *testing.T) {
	p := New("en")
	p.GeneratedAt = "2026-12-01T08:00:00Z"
	p.DataThrough = "2026-12-01"
	secV, _ := p.Section(entry.PortraitDimValuesBeliefs)
	secV.Claims = append(secV.Claims,
		PortraitClaim{
			ID: "pc-target", Dimension: entry.PortraitDimValuesBeliefs,
			Text: "Combined fern and orchid cadence", Status: entry.PortraitStatusConfirmed,
			SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh,
			EvidenceIDs: []string{"ev-b@chats/2@2026-12-01", "ev-a@chats/1@2026-12-01", "ev-a"},
			UpdatedAt:   "2026-12-01T08:00:00Z",
		},
		PortraitClaim{
			ID: "pc-c1", Dimension: entry.PortraitDimValuesBeliefs,
			Text: "Only fern cadence", Status: entry.PortraitStatusConfirmed,
			SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh,
			EvidenceIDs: []string{"ev-c1", "ev-a@chats/1@2026-12-01"},
			UpdatedAt:   "2026-12-01T08:00:00Z",
		},
	)
	p.Normalize()

	ops, _, ok := p.RejectClaimForOp("rop-ev-1", "pc-target", "", []string{"ev-a", "ev-b"}, []string{"ev-a", "ev-b"}, "2026-12-05T10:00:00Z", false)
	if !ok || len(ops) != 2 {
		t.Fatalf("RejectClaimForOp: ok=%v ops=%+v, want 2 ops", ok, ops)
	}
	byID := map[string]ClaimOp{}
	for _, op := range ops {
		byID[op.ClaimID] = op
	}
	if !slices.Equal(byID["pc-target"].EvidenceIDs, []string{"ev-a", "ev-b"}) {
		t.Fatalf("pc-target EvidenceIDs = %v, want [ev-a ev-b]", byID["pc-target"].EvidenceIDs)
	}
	if !slices.Equal(byID["pc-c1"].EvidenceIDs, []string{"ev-a", "ev-c1"}) {
		t.Fatalf("pc-c1 EvidenceIDs = %v, want [ev-a ev-c1]", byID["pc-c1"].EvidenceIDs)
	}
	// Mutating returned ClaimOp.EvidenceIDs must not alias PortraitClaim.EvidenceIDs.
	byID["pc-c1"].EvidenceIDs[0] = "mutated"
	clC1, _ := p.FindClaim("pc-c1")
	if slices.Contains(clC1.EvidenceIDs, "mutated") {
		t.Fatalf("ClaimOp.EvidenceIDs aliased PortraitClaim.EvidenceIDs: %v", clC1.EvidenceIDs)
	}

	// Verify RejectClaimsForLedgerBatchOp also carries normalized EvidenceIDs (excluding ledger refs).
	p2 := New("en")
	p2.GeneratedAt = "2026-12-01T08:00:00Z"
	p2.DataThrough = "2026-12-01"
	secG, _ := p2.Section(entry.PortraitDimGuardrails)
	secG.Claims = append(secG.Claims, PortraitClaim{
		ID: "pc-g1", Dimension: entry.PortraitDimGuardrails, Text: "Water ferns at noon",
		Status: entry.PortraitStatusConfirmed, SourceKind: SourceLedgerSynced,
		Confidence: ConfidenceHigh, GuardrailExempt: true,
		LedgerRef: "lr-r1", EvidenceIDs: []string{"lr-r1", "ev-a@chats/1@2026-12-01"},
		UpdatedAt: "2026-12-01T08:00:00Z",
	})
	p2.Normalize()
	batchOps, _ := p2.RejectClaimsForLedgerBatchOp("rop-ev-2", []LedgerRejectSpec{{
		LedgerRef: "lr-r1", ExclusiveEvIDs: []string{"ev-a"}, Text: "Water ferns at noon",
		MarkedBy: "ledger_retire", At: "2026-12-05T10:00:00Z", Reason: "retired",
	}})
	if len(batchOps) != 1 || !slices.Equal(batchOps[0].EvidenceIDs, []string{"ev-a"}) {
		t.Fatalf("RejectClaimsForLedgerBatchOp EvidenceIDs = %+v, want [[ev-a]]", batchOps)
	}
}

func TestBuildIsolatesUnlinkedRestoredClaimFromTextAndScopedUntargetedTombstones(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"ev-a": {
				ID: "ev-a", Facet: entry.Judgement, Grain: entry.Action, Type: "decision",
				Text: "Water ferns only at noon", Status: entry.Candidate, Count: 1, Last: "2026-12-01",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/ev-a", Day: "2026-12-01",
					Who: entry.WhoSelf, Role: "user", Quote: "Water ferns only at noon",
					Authority: entry.AuthDirectSelfStatement,
				}},
			},
			"ev-b": {
				ID: "ev-b", Facet: entry.Judgement, Grain: entry.Action, Type: "decision",
				Text: "Mist orchids only at midnight", Status: entry.Candidate, Count: 1, Last: "2026-12-01",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/ev-b", Day: "2026-12-01",
					Who: entry.WhoSelf, Role: "user", Quote: "Mist orchids only at midnight",
					Authority: entry.AuthDirectSelfStatement,
				}},
			},
		},
	}

	// Case 1: Rejected unlinked target blocked by untargeted tombstone whose EvidenceIDs omit ev-a
	// (e.g., after enforceTombstoneOnClaimScoped enriches a text-only preserved tombstone with ev-b/ev-target)
	// must NOT cross-infect restored unlinked claim sharing ev-a.
	existing1 := New("en")
	existing1.DataThrough = "2026-12-01"
	secV1, _ := existing1.Section(entry.PortraitDimValuesBeliefs)
	c1ID := ClaimID(entry.PortraitDimValuesBeliefs, "Noon watering keeps patio ferns thriving")
	targetID := ClaimID(entry.PortraitDimValuesBeliefs, "Combine fern and orchid schedules")
	secV1.Claims = append(secV1.Claims,
		PortraitClaim{
			ID: targetID, Dimension: entry.PortraitDimValuesBeliefs, Text: "Combine fern and orchid schedules",
			Status: entry.PortraitStatusRejected, SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh,
			EvidenceIDs: []string{"ev-target", "ev-a", "ev-b"}, UpdatedAt: "2026-12-05T10:00:00Z",
		},
		PortraitClaim{
			ID: c1ID, Dimension: entry.PortraitDimValuesBeliefs, Text: "Noon watering keeps patio ferns thriving",
			Status: entry.PortraitStatusConfirmed, SourceKind: SourceUserEdited, Confidence: ConfidenceHigh,
			UserEdit:    &entry.UserEdit{Text: "Noon watering keeps patio ferns thriving", At: "2026-12-01T08:00:00Z"},
			EvidenceIDs: []string{"ev-c1", "ev-a"}, UpdatedAt: "2026-12-05T10:00:00Z",
		},
	)
	existing1.AddLineageTombstone(entry.LineageTombstone{
		EvidenceIDs:     []string{"ev-b", "ev-target"},
		TextFingerprint: "Combine fern and orchid schedules",
		MarkedBy:        "portrait_reject",
		MarkedAt:        "2026-12-05T10:00:00Z",
	})
	existing1.Normalize()

	rebuilt1 := Build(st, BuildOptions{
		Now: now, Lang: "en", DataThrough: "2026-12-01", Existing: existing1,
		LedgerItems: []entry.ResidentLedgerItem{{
			ID: "lr-r1", Kind: entry.LedgerKindGuardrail, Scope: "global",
			Text: "Water ferns only at noon", Status: entry.LedgerStatusActive,
			Origin: "user_authored", GuardrailExempt: true,
			CoveredIDs: []string{"ev-a"}, LastEvidenceAt: "2026-12-01",
		}},
	})
	if cl1, ok := rebuilt1.FindClaim(c1ID); !ok || cl1.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("case 1: unlinked restored claim cross-infected by narrowed untargeted tombstone: ok=%v cl=%+v", ok, cl1)
	}

	// Case 2: Deleted rule tombstone coalesced with text-only tombstone ({LedgerRef:"lr-r1", EvidenceIDs:nil, TextFingerprint:r1Text})
	// matching unlinked rejected target must NOT cross-infect unlinked restored claim sharing ev-b.
	existing2 := New("en")
	existing2.DataThrough = "2026-12-01"
	secV2, _ := existing2.Section(entry.PortraitDimValuesBeliefs)
	c2ID := ClaimID(entry.PortraitDimValuesBeliefs, "Midnight misting shields indoor orchids from dry air")
	target2ID := ClaimID(entry.PortraitDimValuesBeliefs, "Water ferns only at noon")
	secV2.Claims = append(secV2.Claims,
		PortraitClaim{
			ID: target2ID, Dimension: entry.PortraitDimValuesBeliefs, Text: "Water ferns only at noon",
			Status: entry.PortraitStatusRejected, SourceKind: SourceSelfStatement, Confidence: ConfidenceHigh,
			EvidenceIDs: []string{"ev-target", "ev-a", "ev-b"}, UpdatedAt: "2026-12-05T10:00:00Z",
		},
		PortraitClaim{
			ID: c2ID, Dimension: entry.PortraitDimValuesBeliefs, Text: "Midnight misting shields indoor orchids from dry air",
			Status: entry.PortraitStatusConfirmed, SourceKind: SourceUserEdited, Confidence: ConfidenceHigh,
			UserEdit:    &entry.UserEdit{Text: "Midnight misting shields indoor orchids from dry air", At: "2026-12-01T08:00:00Z"},
			EvidenceIDs: []string{"ev-c2", "ev-b"}, UpdatedAt: "2026-12-05T10:00:00Z",
		},
	)
	existing2.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef:       "lr-r1",
		TextFingerprint: "Water ferns only at noon",
		MarkedBy:        "portrait_reject",
		MarkedAt:        "2026-12-05T10:00:00Z",
	})
	existing2.Normalize()

	rebuilt2 := Build(st, BuildOptions{
		Now: now, Lang: "en", DataThrough: "2026-12-01", Existing: existing2,
		LedgerItems: []entry.ResidentLedgerItem{{
			ID: "lr-r2", Kind: entry.LedgerKindGuardrail, Scope: "global",
			Text: "Mist orchids only at midnight", Status: entry.LedgerStatusActive,
			Origin: "user_authored", GuardrailExempt: true,
			CoveredIDs: []string{"ev-b"}, LastEvidenceAt: "2026-12-01",
		}},
	})
	if cl2, ok := rebuilt2.FindClaim(c2ID); !ok || cl2.Status != entry.PortraitStatusConfirmed {
		t.Fatalf("case 2: unlinked restored claim cross-infected by deleted-rule text tombstone: ok=%v cl=%+v", ok, cl2)
	}
}
