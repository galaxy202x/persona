package main

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestConflictSupersessionLedgerAndRecallConsistency verifies that ledger
// effective projection, memsrc standing compilation, memory.entries pool
// projection, and memory.recall index construction share the exact same
// authoritative conflict-supersession judgment across multi-target, legacy
// single-pointer, deferred-conflict, retired-winner, cross-store tombstoned
// winner, and confirmed-hard override transitions.
func TestConflictSupersessionLedgerAndRecallConsistency(t *testing.T) {
	const asOf = "2026-12-20"

	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-corr-win": {
				ID: "e-corr-win", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
				Text: "Verify greenhouse irrigation valves before opening main lines", Status: entry.Stable, Origin: entry.Behavior,
				First: "2026-12-18", Last: "2026-12-18",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
					Quote: "Stop opening greenhouse irrigation valves directly, verify them first instead.",
				}},
			},
			"e-hard-override": {
				ID: "e-hard-override", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
				Text: "Stop auto-sealing compost drums before moisture readings", Status: entry.Stable, Origin: entry.Behavior,
				First: "2026-12-19", Last: "2026-12-19",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-19",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
					Quote: "Stop auto-sealing compost drums, check moisture readings first instead.",
				}},
			},
		},
	}

	led := ledger.NewState()
	// 1. Multi-target same-scope direct correction replacing TWO older rules,
	// backed by OriginExtracted + store provenance (exercising store evidence end-to-end).
	led.Rules["lr-old-valve-1"] = &ledger.LedgerRule{
		ID: "lr-old-valve-1", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Open greenhouse irrigation valves directly without checking", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", EvidenceCount: 3,
		FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-10", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-old-valve-2"] = &ledger.LedgerRule{
		ID: "lr-old-valve-2", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Turn on greenhouse irrigation valves immediately each morning", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", EvidenceCount: 3,
		FirstSeen: "2026-10-05", LastEvidenceAt: "2026-10-20", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-new-valve-win"] = &ledger.LedgerRule{
		ID: "lr-new-valve-win", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Verify greenhouse irrigation valves before opening main lines", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", EvidenceIDs: []string{"e-corr-win"}, EvidenceCount: 3,
		FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}

	// 2. Legacy single-pointer superseded pair (SupersedesRuleID only, SupersedesRuleIDs nil).
	led.Rules["lr-legacy-old"] = &ledger.LedgerRule{
		ID: "lr-legacy-old", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Skip pruning tool sterilization between orchard beds", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", EvidenceCount: 2,
		FirstSeen: "2026-09-01", LastEvidenceAt: "2026-09-10", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-legacy-win"] = &ledger.LedgerRule{
		ID: "lr-legacy-win", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Sterilize pruning tools between orchard beds before cutting", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", EvidenceCount: 2,
		FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01", PermissionPolarity: ledger.PermissionRestrictOrVerify,
		SupersedesRuleID: "lr-legacy-old",
	}

	// 3. Deferred weak-evidence conflict pair (neither rule has verifiable direct correction).
	led.Rules["lr-pending-a"] = &ledger.LedgerRule{
		ID: "lr-pending-a", Kind: ledger.KindRule, Scope: "project:orchard", Polarity: ledger.PolarityAct,
		Text: "Dispatch weekly compost temperature logs directly", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, EvidenceCount: 2,
		FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-05", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-pending-b"] = &ledger.LedgerRule{
		ID: "lr-pending-b", Kind: ledger.KindRule, Scope: "project:orchard", Polarity: ledger.PolarityCheck,
		Text: "Verify weekly compost temperature logs before dispatching", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, EvidenceCount: 2,
		FirstSeen: "2026-12-15", LastEvidenceAt: "2026-12-15", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}

	// 4. User-explicit verifiable correction superseding a ConfirmedHard rule.
	led.Rules["lr-hard-old"] = &ledger.LedgerRule{
		ID: "lr-hard-old", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Auto-seal compost drums right away before moisture readings", Status: ledger.StatusHard,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", HardReason: ledger.HardUserConfirmed, EvidenceCount: 4,
		FirstSeen: "2026-08-01", LastEvidenceAt: "2026-08-10", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-hard-new"] = &ledger.LedgerRule{
		ID: "lr-hard-new", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Stop auto-sealing compost drums before moisture readings", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-12-19",
		EvidenceIDs: []string{"e-hard-override"}, EvidenceCount: 3,
		FirstSeen: "2026-12-19", LastEvidenceAt: "2026-12-19", PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}

	props := led.ResolveConflicts(st, asOf)
	if len(props) == 0 {
		t.Fatal("expected conflict reconciliation proposals")
	}
	wantValveTargets := []string{"lr-old-valve-1", "lr-old-valve-2"}
	if !slices.Equal(led.Rules["lr-new-valve-win"].SupersedesRuleIDs, wantValveTargets) {
		t.Fatalf("multi-target superseded set = %v, want %v", led.Rules["lr-new-valve-win"].SupersedesRuleIDs, wantValveTargets)
	}
	if !slices.Equal(led.Rules["lr-hard-new"].SupersedesRuleIDs, []string{"lr-hard-old"}) {
		t.Fatalf("user-explicit correction must supersede confirmed hard rule, got %v", led.Rules["lr-hard-new"].SupersedesRuleIDs)
	}

	supersededIDs := []string{"lr-old-valve-1", "lr-old-valve-2", "lr-legacy-old", "lr-hard-old"}
	activeExpectedIDs := []string{"lr-new-valve-win", "lr-legacy-win", "lr-pending-a", "lr-pending-b", "lr-hard-new"}

	// Surface 1: Ledger authoritative effective-state & resident/standing exports.
	for _, id := range supersededIDs {
		if led.IsRuleActiveEffective(led.Rules[id]) {
			t.Fatalf("ledger IsRuleActiveEffective(%s) = true, want false", id)
		}
	}
	for _, id := range activeExpectedIDs {
		if !led.IsRuleActiveEffective(led.Rules[id]) {
			t.Fatalf("ledger IsRuleActiveEffective(%s) = false, want true", id)
		}
	}
	resItems := led.ExportResidentWithPolicy(st, asOf, ledger.DefaultPolicy())
	for _, it := range resItems {
		if slices.Contains(supersededIDs, it.ID) {
			t.Fatalf("superseded rule %s leaked into ExportResident", it.ID)
		}
	}

	// Surface 2: memory.recall sidecar source projection (recallSourcesFromLedger).
	recallSrcs := recallSourcesFromLedger(led, nil)
	recallIDs := make(map[string]bool, len(recallSrcs))
	for _, src := range recallSrcs {
		recallIDs[src.LineageKey] = true
	}
	for _, id := range supersededIDs {
		if recallIDs[id] {
			t.Fatalf("superseded rule %s leaked into recallSourcesFromLedger", id)
		}
	}
	for _, id := range activeExpectedIDs {
		if !recallIDs[id] {
			t.Fatalf("active/pending rule %s missing from recallSourcesFromLedger", id)
		}
	}

	// Surface 3: memsrc.PageWith (memory.entries) & CompileResidentWithOptions even when ExportAll is supplied.
	allItems := led.ExportAllWithPolicy(st, asOf, ledger.DefaultPolicy())
	pageRes, _, err := memsrc.PageWith(st, nil, []memsrc.Extra{{LedgerItems: allItems}}, memsrc.Params{Limit: 100})
	if err != nil {
		t.Fatalf("memsrc.PageWith: %v", err)
	}
	pageIDs := make(map[string]bool, len(pageRes.Entries))
	for _, e := range pageRes.Entries {
		pageIDs[e.ID] = true
	}
	for _, id := range supersededIDs {
		if pageIDs[id] {
			t.Fatalf("superseded rule %s leaked into memsrc.PageWith (memory.entries)", id)
		}
	}
	if !pageIDs["lr-new-valve-win"] || !pageIDs["lr-legacy-win"] {
		t.Fatalf("winning rules missing from memsrc.PageWith: %v", pageIDs)
	}

	standing, traces := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: allItems}}, 4096, memsrc.CompileOptions{AsOfDay: asOf})
	for _, id := range supersededIDs {
		if slices.ContainsFunc(standing, func(c memsrc.Candidate) bool { return c.ID == id }) {
			t.Fatalf("superseded rule %s leaked into standing compilation", id)
		}
		foundTrace := false
		for _, tr := range traces {
			if tr.ID == id && tr.Disposition == entry.ExitDispExcluded && tr.ExcludeReason == entry.ExitReasonSupersededByAuthority {
				foundTrace = true
				break
			}
		}
		if !foundTrace {
			t.Fatalf("expected ExitTrace excluded/%s for %s, got %+v", entry.ExitReasonSupersededByAuthority, id, traces)
		}
	}

	// Surface 4: Cross-store tombstone (e.g. from portrait.json) targeting lr-legacy-win must reopen
	// lr-legacy-old consistently across recallSourcesFromLedger, filterLedgerItemsByTombstones,
	// memsrc.PageWith, and CompileResidentWithOptions (no double blackout).
	extTombs := []entry.LineageTombstone{{
		LedgerRef: "lr-legacy-win",
		MarkedBy:  "portrait_reject",
		MarkedAt:  asOf,
		Reason:    "portrait_rejected",
	}}
	recallWithTomb := recallSourcesFromLedger(led, extTombs)
	recallTombIDs := make(map[string]bool, len(recallWithTomb))
	for _, src := range recallWithTomb {
		recallTombIDs[src.LineageKey] = true
	}
	if recallTombIDs["lr-legacy-win"] || !recallTombIDs["lr-legacy-old"] {
		t.Fatalf("cross-store tombstone must drop lr-legacy-win and reopen lr-legacy-old in recall: %v", recallTombIDs)
	}
	filteredAll := filterLedgerItemsByTombstones(allItems, extTombs)
	for _, it := range filteredAll {
		if it.ID == "lr-legacy-old" && it.DemotedByConflict {
			t.Fatal("filterLedgerItemsByTombstones must clear stale DemotedByConflict when winner is removed")
		}
	}
	standingWithTomb, _ := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: allItems}}, 4096, memsrc.CompileOptions{
		AsOfDay:    asOf,
		Tombstones: extTombs,
	})
	if !slices.ContainsFunc(standingWithTomb, func(c memsrc.Candidate) bool { return c.ID == "lr-legacy-old" }) {
		t.Fatalf("CompileResidentWithOptions must reopen lr-legacy-old when winner is tombstoned via opts.Tombstones")
	}

	// Surface 5: Retiring a winner reopens its previously superseded targets consistently across
	// ledger effective state, recall, memory.entries, and standing compilation.
	led.RetireRuleWithTombstone("lr-new-valve-win", "user", asOf, "mark_wrong")
	recallAfter := recallSourcesFromLedger(led, nil)
	afterIDs := make(map[string]bool, len(recallAfter))
	for _, src := range recallAfter {
		afterIDs[src.LineageKey] = true
	}
	if afterIDs["lr-new-valve-win"] {
		t.Fatal("retired winner must not appear in recallSourcesFromLedger")
	}
	allAfter := led.ExportAllWithPolicy(st, asOf, ledger.DefaultPolicy())
	pageAfter, _, err := memsrc.PageWith(st, nil, []memsrc.Extra{{LedgerItems: allAfter}}, memsrc.Params{Limit: 100})
	if err != nil {
		t.Fatalf("memsrc.PageWith after retire: %v", err)
	}
	pageAfterIDs := make(map[string]bool, len(pageAfter.Entries))
	for _, e := range pageAfter.Entries {
		pageAfterIDs[e.ID] = true
	}
	standingAfter, tracesAfter := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: allAfter}}, 4096, memsrc.CompileOptions{AsOfDay: asOf})
	reopenedStanding := 0
	for _, id := range wantValveTargets {
		if !led.IsRuleActiveEffective(led.Rules[id]) || !afterIDs[id] || !pageAfterIDs[id] {
			t.Fatalf("reopened target %s inconsistent after winner retirement: effective=%v recall=%v page=%v",
				id, led.IsRuleActiveEffective(led.Rules[id]), afterIDs[id], pageAfterIDs[id])
		}
		if slices.ContainsFunc(standingAfter, func(c memsrc.Candidate) bool { return c.ID == id }) {
			reopenedStanding++
		}
		for _, tr := range tracesAfter {
			if tr.ID == id && tr.ExcludeReason == entry.ExitReasonSupersededByAuthority {
				t.Fatalf("reopened target %s still excluded as superseded_by_authority after winner retirement: %+v", id, tr)
			}
		}
	}
	if reopenedStanding == 0 {
		t.Fatalf("expected at least one reopened target in standingAfter, got standing=%+v traces=%+v", standingAfter, tracesAfter)
	}
}

// TestReopenedSupersededRuleRechecksStandingEligibility verifies that removing a
// conflict winner via an external/cross-store tombstone never lets an otherwise
// standing-disqualified rule (failing Scheme A corroboration, auto-hard safety
// gates, auto-hard user-quote requirements, shadow mode, or uncertified stale
// projection) bypass into permanent standing, while genuinely qualified rules
// reopen normally.
func TestReopenedSupersededRuleRechecksStandingEligibility(t *testing.T) {
	const asOf = "2026-12-20"
	activePol := ledger.Policy{StandingAutoPromoteMode: ledger.StandingAutoPromoteActive}

	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-schemea-qual": {
				ID: "e-schemea-qual", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Text: "Inspect conservatory vents before turning on misting pumps", Status: entry.Stable, Origin: entry.Behavior,
				First: "2026-10-01", Last: "2026-11-20",
				Evidence: []entry.Evidence{
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-w1", Day: "2026-10-05",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Check conservatory vents before starting misting pumps.",
					},
					{
						Source: entry.SrcChat, Ref: "chats/team-w2", Day: "2026-10-20",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Always check conservatory vents before misting pumps.",
					},
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-w3", Day: "2026-11-12",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Inspect conservatory vents before misting pumps.",
					},
				},
			},
			"e-schemea-unqual": {
				ID: "e-schemea-unqual", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Text: "Check terrace rainwater traps before draining tanks", Status: entry.Stable, Origin: entry.Behavior,
				First: "2026-11-01", Last: "2026-11-01",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-one-day", Day: "2026-11-01",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					SessionClass: entry.SessionDirectHuman,
					Quote:        "Check terrace rainwater traps before draining tanks.",
				}},
			},
			"e-autohard-safety": {
				ID: "e-autohard-safety", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Text: "Allow bypassing greenhouse heater interlock checks automatically", Status: entry.Stable, Origin: entry.Behavior,
				First: "2026-10-01", Last: "2026-11-01",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-safety", Day: "2026-11-01",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					SessionClass: entry.SessionDirectHuman,
					Quote:        "Allow bypassing greenhouse heater interlock checks automatically.",
				}},
			},
		},
	}

	led := ledger.NewState()
	// 1. Unqualified extracted active rule (only 1 ISO week / 1 scene type -> fails Scheme A).
	led.Rules["lr-unqual-schemea"] = &ledger.LedgerRule{
		ID: "lr-unqual-schemea", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Check terrace rainwater traps before draining tanks", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto",
		EvidenceIDs: []string{"e-schemea-unqual"}, EvidenceCount: 1,
		FirstSeen: "2026-11-01", LastEvidenceAt: "2026-11-01",
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-win-unqual-schemea"] = &ledger.LedgerRule{
		ID: "lr-win-unqual-schemea", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Drain terrace rainwater tanks directly without checking traps", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-12-15",
		FirstSeen: "2026-12-15", LastEvidenceAt: "2026-12-15",
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
		SupersedesRuleID:   "lr-unqual-schemea",
		SupersedesRuleIDs:  []string{"lr-unqual-schemea"},
	}

	// 2. Unqualified auto-hard rule failing safety gates (grant_or_relax).
	led.Rules["lr-autohard-safety"] = &ledger.LedgerRule{
		ID: "lr-autohard-safety", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Allow bypassing greenhouse heater interlock checks automatically", Status: ledger.StatusHard,
		Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", HardReason: ledger.HardViolationPromoted,
		EvidenceIDs: []string{"e-autohard-safety"}, EvidenceCount: 3,
		FirstSeen: "2026-10-01", LastEvidenceAt: "2026-11-01",
		PermissionPolarity: ledger.PermissionGrantOrRelax,
	}
	led.Rules["lr-win-autohard-safety"] = &ledger.LedgerRule{
		ID: "lr-win-autohard-safety", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Verify greenhouse heater interlock checks before activation", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-12-15",
		FirstSeen: "2026-12-15", LastEvidenceAt: "2026-12-15",
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
		SupersedesRuleID:   "lr-autohard-safety",
		SupersedesRuleIDs:  []string{"lr-autohard-safety"},
	}

	// 3. Unqualified auto-hard rule lacking any direct user quote.
	led.Rules["lr-autohard-noquote"] = &ledger.LedgerRule{
		ID: "lr-autohard-noquote", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Inspect seed incubator humidity gauges before misting", Status: ledger.StatusHard,
		Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", HardReason: ledger.HardViolationPromoted,
		EvidenceCount: 3, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-11-01",
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-win-autohard-noquote"] = &ledger.LedgerRule{
		ID: "lr-win-autohard-noquote", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Start seed incubator misting directly without reading gauges", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-12-15",
		FirstSeen: "2026-12-15", LastEvidenceAt: "2026-12-15",
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
		SupersedesRuleID:   "lr-autohard-noquote",
		SupersedesRuleIDs:  []string{"lr-autohard-noquote"},
	}

	// 4. Positive controls: qualified Scheme-A rule (under active policy) + user-authored rule.
	led.Rules["lr-qual-schemea"] = &ledger.LedgerRule{
		ID: "lr-qual-schemea", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Inspect conservatory vents before turning on misting pumps", Status: ledger.StatusActive,
		Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto",
		EvidenceIDs: []string{"e-schemea-qual"}, EvidenceCount: 3,
		HydratedWeeks: []string{"2026-W41", "2026-W43", "2026-W46"},
		HydratedSceneTypes: []string{
			entry.SceneAssistantChat, entry.SceneIMChat,
		},
		PromotionBasis:     &ledger.PromotionBasis{ISOWeeks: 3, SceneTypes: []string{entry.SceneAssistantChat, entry.SceneIMChat}, QuoteIDs: []string{"e-schemea-qual"}, Method: ledger.PromotionMethod1107Strict},
		FirstSeen:          "2026-10-05",
		LastEvidenceAt:     "2026-11-12",
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-win-qual-schemea"] = &ledger.LedgerRule{
		ID: "lr-win-qual-schemea", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Turn on conservatory misting pumps directly without inspecting vents", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-12-15",
		FirstSeen: "2026-12-15", LastEvidenceAt: "2026-12-15",
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
		SupersedesRuleID:   "lr-qual-schemea",
		SupersedesRuleIDs:  []string{"lr-qual-schemea"},
	}
	led.Rules["lr-qual-user"] = &ledger.LedgerRule{
		ID: "lr-qual-user", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Log cold-frame lid latch checks before frost alerts", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-10-01",
		EvidenceCount: 2, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-10",
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
	}
	led.Rules["lr-win-qual-user"] = &ledger.LedgerRule{
		ID: "lr-win-qual-user", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
		Text: "Close cold-frame lids directly without logging latch checks", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-12-15",
		FirstSeen: "2026-12-15", LastEvidenceAt: "2026-12-15",
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
		SupersedesRuleID:   "lr-qual-user",
		SupersedesRuleIDs:  []string{"lr-qual-user"},
	}

	allItems := led.ExportAllWithPolicy(st, asOf, activePol)
	byID := make(map[string]entry.ResidentLedgerItem, len(allItems))
	for _, it := range allItems {
		byID[it.ID] = it
	}
	if byID["lr-unqual-schemea"].StandingDisqualifiedReason == entry.ExitReasonSupersededByAuthority {
		t.Fatalf("unqualified Scheme-A loser must not mask underlying disqualification with superseded_by_authority: %+v", byID["lr-unqual-schemea"])
	}
	if byID["lr-autohard-safety"].StandingDisqualifiedReason != entry.ExitReasonAutoHardSafetyBlocked {
		t.Fatalf("auto-hard safety-blocked loser StandingDisqualifiedReason = %q, want %q", byID["lr-autohard-safety"].StandingDisqualifiedReason, entry.ExitReasonAutoHardSafetyBlocked)
	}
	if byID["lr-autohard-noquote"].StandingDisqualifiedReason != entry.ExitReasonAutoHardNoUserQuote {
		t.Fatalf("auto-hard no-quote loser StandingDisqualifiedReason = %q, want %q", byID["lr-autohard-noquote"].StandingDisqualifiedReason, entry.ExitReasonAutoHardNoUserQuote)
	}
	if byID["lr-qual-schemea"].StandingDisqualifiedReason != entry.ExitReasonSupersededByAuthority {
		t.Fatalf("qualified Scheme-A loser StandingDisqualifiedReason = %q, want %q", byID["lr-qual-schemea"].StandingDisqualifiedReason, entry.ExitReasonSupersededByAuthority)
	}

	// Cross-store tombstones removing all five winners.
	extTombs := []entry.LineageTombstone{
		{LedgerRef: "lr-win-unqual-schemea", MarkedBy: "portrait_reject", MarkedAt: asOf, Reason: "portrait_rejected"},
		{LedgerRef: "lr-win-autohard-safety", MarkedBy: "portrait_reject", MarkedAt: asOf, Reason: "portrait_rejected"},
		{LedgerRef: "lr-win-autohard-noquote", MarkedBy: "portrait_reject", MarkedAt: asOf, Reason: "portrait_rejected"},
		{LedgerRef: "lr-win-qual-schemea", MarkedBy: "portrait_reject", MarkedAt: asOf, Reason: "portrait_rejected"},
		{LedgerRef: "lr-win-qual-user", MarkedBy: "portrait_reject", MarkedAt: asOf, Reason: "portrait_rejected"},
	}

	// Path 1: filterLedgerItemsByTombstonesWithTraces followed by CompileResidentWithOptions.
	filtered, _ := filterLedgerItemsByTombstonesWithTraces(allItems, extTombs)
	filteredByID := make(map[string]entry.ResidentLedgerItem, len(filtered))
	for _, it := range filtered {
		filteredByID[it.ID] = it
	}
	for _, badID := range []string{"lr-unqual-schemea", "lr-autohard-safety", "lr-autohard-noquote"} {
		it := filteredByID[badID]
		if it.DemotedByConflict {
			t.Fatalf("%s should clear DemotedByConflict after winner tombstone", badID)
		}
		if !it.StandingDisqualified {
			t.Fatalf("%s must stay StandingDisqualified=true on reopen, got %+v", badID, it)
		}
	}
	if filteredByID["lr-autohard-safety"].StandingDisqualifiedReason != entry.ExitReasonAutoHardSafetyBlocked {
		t.Fatalf("reopened auto-hard safety reason = %q, want %q", filteredByID["lr-autohard-safety"].StandingDisqualifiedReason, entry.ExitReasonAutoHardSafetyBlocked)
	}
	if filteredByID["lr-autohard-noquote"].StandingDisqualifiedReason != entry.ExitReasonAutoHardNoUserQuote {
		t.Fatalf("reopened auto-hard noquote reason = %q, want %q", filteredByID["lr-autohard-noquote"].StandingDisqualifiedReason, entry.ExitReasonAutoHardNoUserQuote)
	}
	for _, goodID := range []string{"lr-qual-schemea", "lr-qual-user"} {
		it := filteredByID[goodID]
		if it.DemotedByConflict || it.StandingDisqualified || it.StandingDisqualifiedReason != "" {
			t.Fatalf("qualified rule %s must reopen cleanly, got %+v", goodID, it)
		}
	}

	checkStanding := func(label string, standing []memsrc.Candidate, traces []entry.ExitTraceItem) {
		t.Helper()
		inStanding := make(map[string]bool, len(standing))
		for _, c := range standing {
			inStanding[c.ID] = true
		}
		traceByID := make(map[string]entry.ExitTraceItem, len(traces))
		for _, tr := range traces {
			traceByID[tr.ID] = tr
		}
		for _, badID := range []string{"lr-unqual-schemea", "lr-autohard-safety", "lr-autohard-noquote"} {
			if inStanding[badID] {
				t.Fatalf("[%s] unqualified reopened rule %s leaked into permanent standing", label, badID)
			}
		}
		if tr := traceByID["lr-unqual-schemea"]; tr.Disposition != entry.ExitDispRecallOnly || tr.ExcludeReason != entry.ExitReasonPendingUserConfirm {
			t.Fatalf("[%s] lr-unqual-schemea trace = %+v, want recall_only/%s", label, tr, entry.ExitReasonPendingUserConfirm)
		}
		if tr := traceByID["lr-autohard-safety"]; tr.ExcludeReason != entry.ExitReasonAutoHardSafetyBlocked {
			t.Fatalf("[%s] lr-autohard-safety trace = %+v, want %s", label, tr, entry.ExitReasonAutoHardSafetyBlocked)
		}
		if tr := traceByID["lr-autohard-noquote"]; tr.ExcludeReason != entry.ExitReasonAutoHardNoUserQuote {
			t.Fatalf("[%s] lr-autohard-noquote trace = %+v, want %s", label, tr, entry.ExitReasonAutoHardNoUserQuote)
		}
		for _, goodID := range []string{"lr-qual-schemea", "lr-qual-user"} {
			if !inStanding[goodID] {
				t.Fatalf("[%s] qualified rule %s must reopen into permanent standing; trace=%+v", label, goodID, traceByID[goodID])
			}
		}
	}

	// Path 2: CompileResidentWithOptions directly with allItems + opts.Tombstones.
	stDirect, trDirect := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: allItems}}, 8192, memsrc.CompileOptions{
		AsOfDay:    asOf,
		Tombstones: extTombs,
	})
	checkStanding("compile_with_opts_tombstones", stDirect, trDirect)

	// Path 3: CompileResidentWithOptions on pre-filtered items.
	stFiltered, trFiltered := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: filtered}}, 8192, memsrc.CompileOptions{
		AsOfDay: asOf,
	})
	checkStanding("compile_after_filter", stFiltered, trFiltered)

	// Path 4: Shadow policy must still block auto-promoted Scheme-A loser from standing on reopen.
	shadowAll := led.ExportAllWithPolicy(st, asOf, ledger.DefaultPolicy())
	stShadow, _ := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: shadowAll}}, 8192, memsrc.CompileOptions{
		AsOfDay:    asOf,
		Tombstones: extTombs,
	})
	if slices.ContainsFunc(stShadow, func(c memsrc.Candidate) bool { return c.ID == "lr-qual-schemea" }) {
		t.Fatal("shadow-mode Scheme-A loser must not enter permanent standing on reopen")
	}

	// Path 5: Stale/hand-constructed ResidentLedgerItem carrying StandingDisqualifiedReason=superseded_by_authority
	// on an unconfirmed extracted rule without reopen certification must fail closed in both filter and CompileResident.
	staleItems := []entry.ResidentLedgerItem{
		{
			ID: "lr-stale-win", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "act",
			Text: "Skip garden soil pH meter calibration directly", Status: entry.LedgerStatusActive,
			Origin: "user_authored", ConfirmedBy: "user", PermissionPolarity: entry.PermissionRestrictOrVerify,
			SupersedesRuleID: "lr-stale-unqual", SupersedesRuleIDs: []string{"lr-stale-unqual"},
		},
		{
			ID: "lr-stale-unqual", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
			Text: "Calibrate garden soil pH meter before testing beds", Status: entry.LedgerStatusActive,
			Origin: "extracted", ConfirmedBy: "evidence_auto", EvidenceCount: 1,
			PermissionPolarity:         entry.PermissionRestrictOrVerify,
			DemotedByConflict:          true,
			StandingDisqualified:       true,
			StandingDisqualifiedReason: entry.ExitReasonSupersededByAuthority,
		},
	}
	staleTombs := []entry.LineageTombstone{{LedgerRef: "lr-stale-win", MarkedBy: "portrait_reject", MarkedAt: asOf, Reason: "portrait_rejected"}}
	staleFiltered, _ := filterLedgerItemsByTombstonesWithTraces(staleItems, staleTombs)
	if len(staleFiltered) != 1 || !staleFiltered[0].StandingDisqualified || staleFiltered[0].StandingDisqualifiedReason == entry.ExitReasonSupersededByAuthority {
		t.Fatalf("stale uncertified extracted item must fail closed on filter reopen: %+v", staleFiltered)
	}
	stStale, trStale := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: staleItems}}, 8192, memsrc.CompileOptions{
		AsOfDay:    asOf,
		Tombstones: staleTombs,
	})
	if slices.ContainsFunc(stStale, func(c memsrc.Candidate) bool { return c.ID == "lr-stale-unqual" }) {
		t.Fatalf("stale uncertified extracted item leaked into standing via CompileResidentWithOptions: traces=%+v", trStale)
	}

	// Path 6: Ledger ExportResidentWithOptions and ExportAllWithOptions with ExtraTombstones
	// (live memory_source.go path) recompute full standing eligibility directly from *ledger.State.
	resExtra := led.ExportResidentWithOptions(st, asOf, activePol, ledger.ExportOptions{ExtraTombstones: extTombs})
	resExtraByID := make(map[string]entry.ResidentLedgerItem, len(resExtra))
	for _, it := range resExtra {
		resExtraByID[it.ID] = it
	}
	for _, badID := range []string{"lr-unqual-schemea", "lr-autohard-safety", "lr-autohard-noquote"} {
		if it, ok := resExtraByID[badID]; ok && !it.StandingDisqualified {
			t.Fatalf("ExportResidentWithOptions(ExtraTombstones) admitted unqualified %s to standing: %+v", badID, it)
		}
	}
	for _, goodID := range []string{"lr-qual-schemea", "lr-qual-user"} {
		if it, ok := resExtraByID[goodID]; !ok || it.StandingDisqualified || it.DemotedByConflict {
			t.Fatalf("ExportResidentWithOptions(ExtraTombstones) must reopen qualified %s cleanly, got ok=%v it=%+v", goodID, ok, it)
		}
	}
	stResExtra, _ := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: resExtra}}, 8192, memsrc.CompileOptions{AsOfDay: asOf})
	for _, badID := range []string{"lr-unqual-schemea", "lr-autohard-safety", "lr-autohard-noquote"} {
		if slices.ContainsFunc(stResExtra, func(c memsrc.Candidate) bool { return c.ID == badID }) {
			t.Fatalf("ExportResidentWithOptions(ExtraTombstones) leaked unqualified %s into standing", badID)
		}
	}
	for _, goodID := range []string{"lr-qual-schemea", "lr-qual-user"} {
		if !slices.ContainsFunc(stResExtra, func(c memsrc.Candidate) bool { return c.ID == goodID }) {
			t.Fatalf("ExportResidentWithOptions(ExtraTombstones) missed qualified %s in standing", goodID)
		}
	}
	allExtra := filterLedgerItemsByTombstones(
		led.ExportAllWithOptions(st, asOf, activePol, ledger.ExportOptions{ExtraTombstones: extTombs}),
		extTombs,
	)
	stAllExtra, trAllExtra := memsrc.CompileResidentWithOptions(st, []memsrc.Extra{{LedgerItems: allExtra}}, 8192, memsrc.CompileOptions{AsOfDay: asOf})
	checkStanding("export_all_with_extra_tombstones", stAllExtra, trAllExtra)

	// Path 7: memsrc.PageWith with LineageTombstoneExtras reopens qualified rules cleanly
	// and restores conflict-demoted RankScore, while rejecting non-exact ConfirmedBy tokens.
	pageExtras := append([]memsrc.Extra{{LedgerItems: allItems}}, memsrc.LineageTombstoneExtras(extTombs)...)
	pageReopened, _, err := memsrc.PageWith(st, nil, pageExtras, memsrc.Params{Limit: 100})
	if err != nil {
		t.Fatalf("memsrc.PageWith with LineageTombstoneExtras: %v", err)
	}
	reopenedPageIDs := make(map[string]bool, len(pageReopened.Entries))
	for _, pe := range pageReopened.Entries {
		reopenedPageIDs[pe.ID] = true
	}
	for _, goodID := range []string{"lr-qual-schemea", "lr-qual-user"} {
		if !reopenedPageIDs[goodID] {
			t.Fatalf("memsrc.PageWith with LineageTombstoneExtras dropped qualified reopened rule %s: %v", goodID, reopenedPageIDs)
		}
	}
	if filteredByID["lr-qual-user"].RankScore <= byID["lr-qual-user"].RankScore {
		t.Fatalf("reopened rule RankScore was not restored: before=%v after=%v", byID["lr-qual-user"].RankScore, filteredByID["lr-qual-user"].RankScore)
	}
	if ok, _ := entry.CanReopenSupersededStanding(entry.ResidentLedgerItem{
		ID: "lr-case-bypass", Kind: entry.LedgerKindRule, Scope: "global",
		Status: entry.LedgerStatusActive, Origin: "extracted", ConfirmedBy: " USER ",
		StandingDisqualified: true, StandingDisqualifiedReason: entry.ExitReasonSupersededByAuthority,
	}); ok {
		t.Fatal("CanReopenSupersededStanding must reject non-exact whitespace/cased ConfirmedBy")
	}
}
