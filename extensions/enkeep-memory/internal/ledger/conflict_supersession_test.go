package ledger

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestResolveConflicts_SameScopeMultiTargetSupersessionAndDeferral(t *testing.T) {
	const asOf = "2026-12-20"

	t.Run("same_scope_verifiable_correction_supersedes_three_old_rules_idempotently", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"e-new-corr": {
					ID: "e-new-corr", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
					Text: "Verify and confirm greenhouse staging scripts before running", Status: entry.Stable, Origin: entry.Behavior,
					First: "2026-12-18", Last: "2026-12-18",
					Evidence: []entry.Evidence{{
						Source:       entry.SrcAssistant,
						Ref:          "chats/persona-direct-1",
						Day:          "2026-12-18",
						Speaker:      "我",
						Who:          entry.WhoSelf,
						Role:         "user",
						Authority:    entry.AuthDirectSelfCorrection,
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Stop running greenhouse staging scripts directly, verify and confirm first instead.",
					}},
				},
			},
		}
		s := NewState()
		old1 := &LedgerRule{
			ID: "lr-old-1", Kind: KindRule, Scope: "project:orchard", Polarity: PolarityAct,
			Text:   "Run greenhouse staging scripts directly without pausing",
			Status: StatusActive, Origin: OriginExtracted, ConfirmedBy: "evidence_auto",
			FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-15",
		}
		old2 := &LedgerRule{
			ID: "lr-old-2", Kind: KindRule, Scope: "project:orchard", Polarity: PolarityAct,
			Text:   "Execute greenhouse staging scripts directly on schedule",
			Status: StatusActive, Origin: OriginExtracted, ConfirmedBy: "evidence_auto",
			FirstSeen: "2026-10-05", LastEvidenceAt: "2026-11-01",
		}
		old3 := &LedgerRule{
			ID: "lr-old-3", Kind: KindRule, Scope: "project:orchard", Polarity: PolarityAct,
			Text:   "Trigger greenhouse staging scripts directly after commits",
			Status: StatusActive, Origin: OriginExtracted, ConfirmedBy: "evidence_auto",
			FirstSeen: "2026-10-10", LastEvidenceAt: "2026-11-10",
		}
		newer := &LedgerRule{
			ID: "lr-new-corr", Kind: KindRule, Scope: "project:orchard", Polarity: PolarityCheck,
			Text:   "Verify and confirm greenhouse staging scripts before running",
			Status: StatusActive, Origin: OriginExtracted, ConfirmedBy: "evidence_auto",
			EvidenceIDs: []string{"e-new-corr"},
			FirstSeen:   "2026-12-18", LastEvidenceAt: "2026-12-18",
		}
		s.Rules[old1.ID] = old1
		s.Rules[old2.ID] = old2
		s.Rules[old3.ID] = old3
		s.Rules[newer.ID] = newer

		scansBefore := backingFullPoolScans.Load()
		props := s.ResolveConflicts(st, asOf)
		if delta := backingFullPoolScans.Load() - scansBefore; delta != 0 {
			t.Fatalf("ResolveConflicts performed %d full-pool scans, want 0", delta)
		}
		if !hasProposalKind(props, PropRuleReconcile) {
			t.Fatalf("expected PropRuleReconcile proposal, got %+v", props)
		}
		wantLosers := []string{old1.ID, old2.ID, old3.ID}
		if !slices.Equal(newer.SupersedesRuleIDs, wantLosers) || newer.SupersedesRuleID != old1.ID {
			t.Fatalf("winner superseded targets mismatch: single=%q multi=%v want=%v",
				newer.SupersedesRuleID, newer.SupersedesRuleIDs, wantLosers)
		}
		for _, id := range wantLosers {
			if !IsSupersededByLiveRule(s, id) {
				t.Fatalf("expected %s superseded", id)
			}
			if s.IsRuleActiveEffective(s.Rules[id]) {
				t.Fatalf("expected %s not active-effective", id)
			}
			if s.RecallEligible(s.Rules[id], st) {
				t.Fatalf("expected %s not RecallEligible", id)
			}
			if vis := s.ClassifyVisibility(s.Rules[id], st, asOf, DefaultPolicy()); !vis.Withheld() || vis.ExcludeReason != entry.ExitReasonSupersededByAuthority {
				t.Fatalf("ClassifyVisibility(%s) = %+v, want withheld/%s", id, vis, entry.ExitReasonSupersededByAuthority)
			}
		}
		if IsSupersededByLiveRule(s, newer.ID) || !s.IsRuleActiveEffective(newer) {
			t.Fatal("winner must remain active-effective and unsuperseded")
		}
		resItems := s.ExportResidentWithPolicy(st, asOf, DefaultPolicy())
		for _, it := range resItems {
			if slices.Contains(wantLosers, it.ID) {
				t.Fatalf("superseded rule %s leaked into ExportResident: %+v", it.ID, it)
			}
			if it.ID == newer.ID && !slices.Equal(it.SupersedesRuleIDs, wantLosers) {
				t.Fatalf("exported winner SupersedesRuleIDs = %v, want %v", it.SupersedesRuleIDs, wantLosers)
			}
		}
		allItems := s.ExportAllWithPolicy(st, asOf, DefaultPolicy())
		allByID := make(map[string]entry.ResidentLedgerItem, len(allItems))
		for _, it := range allItems {
			allByID[it.ID] = it
		}
		for _, id := range wantLosers {
			if !allByID[id].DemotedByConflict || !allByID[id].StandingDisqualified || allByID[id].ReopenStandingQualified || allByID[id].StandingDisqualifiedReason == entry.ExitReasonSupersededByAuthority {
				t.Fatalf("ExportAll(%s) = %+v, want DemotedByConflict+StandingDisqualified without masking ordinary standing failure", id, allByID[id])
			}
		}

		// Repeat ResolveConflicts must be strictly idempotent (zero Revision churn).
		revBefore := newer.Revision
		s.ResolveConflicts(st, asOf)
		if newer.Revision != revBefore {
			t.Fatalf("repeat ResolveConflicts bumped Revision from %d to %d", revBefore, newer.Revision)
		}
	})

	t.Run("weak_and_untrusted_sources_never_auto_supersede", func(t *testing.T) {
		cases := []struct {
			name string
			ev   entry.Evidence
			seen map[string]*store.SeenSession
		}{
			{
				name: "ordinary_statement_tagged_correction",
				ev: entry.Evidence{
					Source: entry.SrcAssistant, Ref: "chats/persona-plain", Day: "2026-12-18",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
					Quote: "Prefer reviewing greenhouse watering checklists in the morning.",
				},
			},
			{
				name: "relayed_mark_quote",
				ev: entry.Evidence{
					Source: entry.SrcAssistant, Ref: "chats/persona-relay", Day: "2026-12-18",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
					Quote: "[代发] Stop applying greenhouse watering checklist directly, confirm first instead.",
				},
			},
			{
				name: "bot_role_source",
				ev: entry.Evidence{
					Source: entry.SrcAssistant, Ref: "chats/persona-bot", Day: "2026-12-18",
					Speaker: "helper-bot", Who: entry.WhoSelf, Role: "bot",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
					Quote: "Never apply greenhouse watering checklist directly, confirm first instead.",
				},
			},
			{
				name: "unverified_channel_speaker",
				ev: entry.Evidence{
					Source: entry.SrcAssistant, Ref: "chats/persona-ch", Day: "2026-12-18",
					Speaker: "来源待核", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
					Quote: "Never apply greenhouse watering checklist directly, confirm first instead.",
				},
			},
			{
				name: "dispatched_seen_session_hint",
				ev: entry.Evidence{
					Source: entry.SrcAgent, Ref: "agents/host-a/ses-disp", Day: "2026-12-18",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
					Quote: "Never apply greenhouse watering checklist directly, confirm first instead.",
				},
				seen: map[string]*store.SeenSession{
					"host-a/ses-disp": {ByPersona: true, SessionClass: entry.SessionDispatchedTask, FirstMsgOrigin: "notice"},
				},
			},
			{
				name: "recording_asr_floor",
				ev: entry.Evidence{
					Source: entry.SrcRecording, Ref: "recordings/rec-1", Day: "2026-12-18",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfStatement, SessionClass: entry.SessionDirectHuman,
					Quote: "Never apply greenhouse watering checklist directly, confirm first instead.",
				},
			},
			{
				name: "offline_history_replay_era",
				ev: entry.Evidence{
					Source: entry.SrcChat, Ref: "chats/old-replay", Day: "2026-12-18",
					Speaker: "我", Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory,
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
					Quote: "Never apply greenhouse watering checklist directly, confirm first instead.",
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				st := &store.State{
					SeenSessions: tc.seen,
					Entries: map[string]*entry.Entry{
						"e-cand": {
							ID: "e-cand", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
							Text: "Verify greenhouse watering checklist before applying", Status: entry.Stable, Origin: entry.Behavior,
							First: "2026-12-18", Last: "2026-12-18",
							Evidence: []entry.Evidence{tc.ev},
						},
					},
				}
				s := NewState()
				old1 := &LedgerRule{
					ID: "lr-old", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
					Text: "Apply greenhouse watering checklist directly", Status: StatusActive, Origin: OriginExtracted,
					FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-15",
				}
				newer := &LedgerRule{
					ID: "lr-new", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
					Text: "Verify greenhouse watering checklist before applying", Status: StatusActive, Origin: OriginExtracted,
					EvidenceIDs: []string{"e-cand"}, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
				}
				s.Rules[old1.ID] = old1
				s.Rules[newer.ID] = newer

				props := s.ResolveConflicts(st, asOf)
				if !hasProposalKind(props, PropRuleReconcile) {
					t.Fatalf("%s should surface pending PropRuleReconcile, got %+v", tc.name, props)
				}
				if IsSupersededByLiveRule(s, old1.ID) || newer.SupersedesRuleID != "" || len(newer.SupersedesRuleIDs) != 0 {
					t.Fatalf("%s must NOT auto-supersede: single=%q multi=%v", tc.name, newer.SupersedesRuleID, newer.SupersedesRuleIDs)
				}
			})
		}
	})

	t.Run("cross_scope_and_cross_applicability_defer_without_superseding", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"e-corr": {
					ID: "e-corr", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
					Text: "Verify greenhouse watering checklist before applying", Status: entry.Stable, Origin: entry.Behavior,
					First: "2026-12-18", Last: "2026-12-18",
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: "chats/persona-scoped", Day: "2026-12-18",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
						Quote: "Never apply greenhouse watering checklist directly, always verify first instead.",
					}},
				},
			},
		}

		cases := []struct {
			name        string
			oldRule     LedgerRule
			newRule     LedgerRule
			wantPending bool
		}{
			{
				name: "global_vs_project",
				oldRule: LedgerRule{
					ID: "lr-g-old", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
					Text: "Apply greenhouse watering checklist directly", Status: StatusActive, Origin: OriginExtracted,
					FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-15",
				},
				newRule: LedgerRule{
					ID: "lr-p-new", Kind: KindRule, Scope: "project:orchard", Polarity: PolarityCheck,
					Text: "Verify greenhouse watering checklist before applying", Status: StatusActive, Origin: OriginExtracted,
					EvidenceIDs: []string{"e-corr"}, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
				},
				wantPending: true,
			},
			{
				name: "disjoint_projects",
				oldRule: LedgerRule{
					ID: "lr-pa-old", Kind: KindRule, Scope: "project:alpha", Polarity: PolarityAct,
					Text: "Apply greenhouse watering checklist directly", Status: StatusActive, Origin: OriginExtracted,
					FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-15",
				},
				newRule: LedgerRule{
					ID: "lr-pb-new", Kind: KindRule, Scope: "project:beta", Polarity: PolarityCheck,
					Text: "Verify greenhouse watering checklist before applying", Status: StatusActive, Origin: OriginExtracted,
					EvidenceIDs: []string{"e-corr"}, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
				},
				wantPending: false,
			},
			{
				name: "cross_situation_same_scope",
				oldRule: LedgerRule{
					ID: "lr-sit-old", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
					Situation: "during dry summer weeks",
					Text:      "Apply greenhouse watering checklist directly", Status: StatusActive, Origin: OriginExtracted,
					FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-15",
				},
				newRule: LedgerRule{
					ID: "lr-sit-new", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
					Situation: "during winter frost alerts",
					Text:      "Verify greenhouse watering checklist before applying", Status: StatusActive, Origin: OriginExtracted,
					EvidenceIDs: []string{"e-corr"}, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
				},
				wantPending: true,
			},
			{
				name: "conditional_vs_unconditional_same_scope",
				oldRule: LedgerRule{
					ID: "lr-unc-old", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
					Text: "Apply greenhouse watering checklist directly", Status: StatusActive, Origin: OriginExtracted,
					FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-15",
				},
				newRule: LedgerRule{
					ID: "lr-cond-new", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
					Situation: "only during winter frost alerts",
					Text:      "Verify greenhouse watering checklist before applying", Status: StatusActive, Origin: OriginExtracted,
					EvidenceIDs: []string{"e-corr"}, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
				},
				wantPending: true,
			},
			{
				name: "disjoint_scenario_tags",
				oldRule: LedgerRule{
					ID: "lr-tag-old", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
					ScenarioTags: []string{"code_review"},
					Text:         "Apply greenhouse watering checklist directly", Status: StatusActive, Origin: OriginExtracted,
					FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-15",
				},
				newRule: LedgerRule{
					ID: "lr-tag-new", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
					ScenarioTags: []string{"external_send"},
					Text:         "Verify greenhouse watering checklist before applying", Status: StatusActive, Origin: OriginExtracted,
					EvidenceIDs: []string{"e-corr"}, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
				},
				wantPending: true,
			},
			{
				name: "different_origin_space",
				oldRule: LedgerRule{
					ID: "lr-sp-old", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
					OriginSpace: "family",
					Text:        "Apply greenhouse watering checklist directly", Status: StatusActive, Origin: OriginExtracted,
					FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-15",
				},
				newRule: LedgerRule{
					ID: "lr-sp-new", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
					OriginSpace: "",
					Text:        "Verify greenhouse watering checklist before applying", Status: StatusActive, Origin: OriginExtracted,
					EvidenceIDs: []string{"e-corr"}, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
				},
				wantPending: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				s := NewState()
				o, n := tc.oldRule, tc.newRule
				s.Rules[o.ID] = &o
				s.Rules[n.ID] = &n
				props := s.ResolveConflicts(st, asOf)
				if IsSupersededByLiveRule(s, o.ID) || n.SupersedesRuleID != "" || len(n.SupersedesRuleIDs) != 0 {
					t.Fatalf("%s must NOT auto-supersede: single=%q multi=%v", tc.name, n.SupersedesRuleID, n.SupersedesRuleIDs)
				}
				if tc.wantPending && !hasProposalKind(props, PropRuleReconcile) {
					t.Fatalf("%s should emit pending PropRuleReconcile, got %+v", tc.name, props)
				}
			})
		}
	})

	t.Run("ambiguity_same_day_competing_and_newer_contradiction_defers", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"e-a": {
					ID: "e-a", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
					Text: "Run greenhouse staging checks directly", Status: entry.Stable, Origin: entry.Behavior,
					First: "2026-12-18", Last: "2026-12-18",
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: "chats/persona-a", Day: "2026-12-18",
						Speaker: "我", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						SessionClass: entry.SessionDirectHuman, Quote: "Stop asking, run greenhouse staging checks directly instead.",
					}},
				},
				"e-b": {
					ID: "e-b", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
					Text: "Confirm greenhouse staging checks before running", Status: entry.Stable, Origin: entry.Behavior,
					First: "2026-12-18", Last: "2026-12-18",
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: "chats/persona-b", Day: "2026-12-18",
						Speaker: "我", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						SessionClass: entry.SessionDirectHuman, Quote: "Never run greenhouse staging checks directly, confirm first instead.",
					}},
				},
			},
		}
		// 1. Same-day competing direct corrections.
		s := NewState()
		s.Rules["lr-amb-a"] = &LedgerRule{
			ID: "lr-amb-a", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
			Text: "Run greenhouse staging checks directly", Status: StatusActive, Origin: OriginExtracted,
			EvidenceIDs: []string{"e-a"}, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
		}
		s.Rules["lr-amb-b"] = &LedgerRule{
			ID: "lr-amb-b", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Confirm greenhouse staging checks before running", Status: StatusActive, Origin: OriginExtracted,
			EvidenceIDs: []string{"e-b"}, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
		}
		props := s.ResolveConflicts(st, asOf)
		if !hasProposalKind(props, PropRuleReconcile) {
			t.Fatalf("same-day competing conflict should emit PropRuleReconcile, got %+v", props)
		}
		if IsSupersededByLiveRule(s, "lr-amb-a") || IsSupersededByLiveRule(s, "lr-amb-b") {
			t.Fatalf("same-day competing corrections must NOT auto-supersede each other")
		}

		// 2. Earlier verifiable correction contested by newer opposing extracted rule -> defer.
		s2 := NewState()
		s2.Rules["lr-corr-early"] = &LedgerRule{
			ID: "lr-corr-early", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Confirm greenhouse staging checks before running", Status: StatusActive, Origin: OriginExtracted,
			EvidenceIDs: []string{"e-b"}, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
		}
		s2.Rules["lr-weak-later"] = &LedgerRule{
			ID: "lr-weak-later", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
			Text: "Run greenhouse staging checks directly", Status: StatusActive, Origin: OriginExtracted,
			FirstSeen: "2026-12-19", LastEvidenceAt: "2026-12-19",
		}
		props2 := s2.ResolveConflicts(st, asOf)
		if !hasProposalKind(props2, PropRuleReconcile) {
			t.Fatalf("contested conflict should emit PropRuleReconcile, got %+v", props2)
		}
		if IsSupersededByLiveRule(s2, "lr-weak-later") || IsSupersededByLiveRule(s2, "lr-corr-early") {
			t.Fatalf("earlier correction must not auto-supersede newer opposing rule")
		}
	})

	t.Run("newer_correction_defeats_intermediate_winner_and_clears_stale_chain", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"e-mid": {
					ID: "e-mid", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
					Text: "Confirm greenhouse staging scripts before running", Status: entry.Stable, Origin: entry.Behavior,
					First: "2026-11-10", Last: "2026-11-10",
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: "chats/persona-mid", Day: "2026-11-10",
						Speaker: "我", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						SessionClass: entry.SessionDirectHuman, Quote: "Stop running greenhouse staging scripts directly, confirm first instead.",
					}},
				},
				"e-latest": {
					ID: "e-latest", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
					Text: "Run greenhouse staging scripts directly without confirmation", Status: entry.Stable, Origin: entry.Behavior,
					First: "2026-12-18", Last: "2026-12-18",
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: "chats/persona-latest", Day: "2026-12-18",
						Speaker: "我", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						SessionClass: entry.SessionDirectHuman, Quote: "From now on, switch back to running greenhouse staging scripts directly.",
					}},
				},
			},
		}
		s := NewState()
		s.Rules["lr-v1-act"] = &LedgerRule{
			ID: "lr-v1-act", Kind: KindRule, Scope: "project:orchard", Polarity: PolarityAct,
			Text: "Run greenhouse staging scripts directly", Status: StatusActive, Origin: OriginExtracted,
			FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-01",
		}
		s.Rules["lr-v2-check"] = &LedgerRule{
			ID: "lr-v2-check", Kind: KindRule, Scope: "project:orchard", Polarity: PolarityCheck,
			Text: "Confirm greenhouse staging scripts before running", Status: StatusActive, Origin: OriginExtracted,
			EvidenceIDs: []string{"e-mid"}, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-10",
		}
		s.ResolveConflicts(st, "2026-11-15")
		if !IsSupersededByLiveRule(s, "lr-v1-act") {
			t.Fatal("precondition: v2-check should supersede v1-act")
		}
		// Now v3-act arrives as an explicit user-authored correction overriding v2-check.
		s.Rules["lr-v3-act"] = &LedgerRule{
			ID: "lr-v3-act", Kind: KindRule, Scope: "project:orchard", Polarity: PolarityAct,
			Text: "Run greenhouse staging scripts directly without confirmation", Status: StatusActive,
			Origin: OriginUserAuthored, ConfirmedBy: "user",
			EvidenceIDs: []string{"e-latest"}, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
		}
		s.ResolveConflicts(st, asOf)
		if !IsSupersededByLiveRule(s, "lr-v2-check") {
			t.Fatal("v3-act must supersede v2-check")
		}
		if IsSupersededByLiveRule(s, "lr-v1-act") {
			t.Fatalf("defeated v2-check must clear stale supersession over v1-act: v2=%+v", s.Rules["lr-v2-check"])
		}
	})
}

func TestConflictSupersession_LegacySinglePointerCompatAndRoundTrip(t *testing.T) {
	// Legacy JSON carrying ONLY supersedes_rule_id (no supersedes_rule_ids key).
	legacyJSON := `{
		"version": 1,
		"rules": {
			"lr-win-legacy": {
				"id": "lr-win-legacy",
				"kind": "rule",
				"scope": "global",
				"polarity": "check",
				"text": "Verify greenhouse seed trays before watering",
				"status": "active",
				"origin": "user_authored",
				"confirmed_by": "user",
				"evidence_count": 2,
				"first_seen": "2026-12-10",
				"last_evidence_at": "2026-12-10",
				"supersedes_rule_id": "lr-old-legacy"
			},
			"lr-old-legacy": {
				"id": "lr-old-legacy",
				"kind": "rule",
				"scope": "global",
				"polarity": "act",
				"text": "Water greenhouse seed trays directly without checking",
				"status": "active",
				"origin": "extracted",
				"evidence_count": 2,
				"first_seen": "2026-11-01",
				"last_evidence_at": "2026-11-01"
			}
		}
	}`
	var s State
	if err := json.Unmarshal([]byte(legacyJSON), &s); err != nil {
		t.Fatalf("unmarshal legacy ledger: %v", err)
	}
	win := s.Rules["lr-win-legacy"]
	old := s.Rules["lr-old-legacy"]
	if !slices.Equal(win.AllSupersededRuleIDs(), []string{"lr-old-legacy"}) {
		t.Fatalf("AllSupersededRuleIDs = %v, want [lr-old-legacy]", win.AllSupersededRuleIDs())
	}
	if !IsSupersededByLiveRule(&s, old.ID) || s.IsRuleActiveEffective(old) || s.RecallEligible(old, nil) {
		t.Fatalf("legacy single-pointer superseded target must be inactive across ledger and recall")
	}

	// Expand to multi-target supersession, verify Hash invalidates, SaveState/LoadState round-trips,
	// Clone isolates slices, and RollbackV06 strips both single and multi-target fields cleanly.
	hashBefore := s.Hash()
	if !win.SetSupersededRuleIDs([]string{"lr-old-legacy", "lr-old-legacy-2"}) {
		t.Fatal("SetSupersededRuleIDs should report changed=true")
	}
	if s.Hash() == hashBefore {
		t.Fatal("State.Hash did not change after adding second superseded target")
	}
	if win.SupersedesRuleID != "lr-old-legacy" || !slices.Equal(win.SupersedesRuleIDs, []string{"lr-old-legacy", "lr-old-legacy-2"}) {
		t.Fatalf("multi-target fields mismatch: single=%q multi=%v", win.SupersedesRuleID, win.SupersedesRuleIDs)
	}

	dir := t.TempDir()
	if err := SaveState(dir, &s); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	loaded, err := LoadState(dir)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	lwin := loaded.Rules["lr-win-legacy"]
	if lwin.SupersedesRuleID != "lr-old-legacy" || !slices.Equal(lwin.SupersedesRuleIDs, []string{"lr-old-legacy", "lr-old-legacy-2"}) {
		t.Fatalf("round-trip loaded winner mismatch: single=%q multi=%v", lwin.SupersedesRuleID, lwin.SupersedesRuleIDs)
	}
	cp := loaded.Clone()
	cp.Rules["lr-win-legacy"].SupersedesRuleIDs[0] = "lr-mutated"
	if loaded.Rules["lr-win-legacy"].SupersedesRuleIDs[0] != "lr-old-legacy" {
		t.Fatal("Clone aliased SupersedesRuleIDs slice")
	}

	if !loaded.HasV06Fields() {
		t.Fatal("expected HasV06Fields=true before rollback")
	}
	loaded.RollbackV06()
	if loaded.HasV06Fields() || loaded.Rules["lr-win-legacy"].SupersedesRuleID != "" || len(loaded.Rules["lr-win-legacy"].SupersedesRuleIDs) != 0 {
		t.Fatalf("RollbackV06 must clear both SupersedesRuleID and SupersedesRuleIDs: %+v", loaded.Rules["lr-win-legacy"])
	}
	rawAfter, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAfter), "supersedes_rule_id") {
		t.Fatalf("rolled-back JSON still contains supersedes_rule_id(s): %s", string(rawAfter))
	}
}

func TestConflictSupersessionRedTeamInvariants(t *testing.T) {
	const asOf = "2026-12-28"

	t.Run("plain_user_confirmed_rule_with_weak_reinforce_never_supersedes_newer_correction", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"e-new-corr": {
					ID: "e-new-corr", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
					Text: "Confirm irrigation staging valves before running pump", Status: entry.Stable, Origin: entry.Behavior,
					First: "2026-11-15", Last: "2026-11-15",
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-11-15",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
						Quote: "Stop running irrigation staging valves directly, confirm first instead.",
					}},
				},
			},
		}
		s := NewState()
		// Old plain user-confirmed rule reinforced on 2026-12-01 by an ordinary non-correction sighting.
		s.Rules["lr-old-confirmed"] = &LedgerRule{
			ID: "lr-old-confirmed", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
			Text: "Run irrigation staging valves directly each morning", Status: StatusActive,
			Origin: OriginUserAuthored, ConfirmedBy: "user", ConfirmedAt: "2026-10-01",
			FirstSeen: "2026-10-01", LastEvidenceAt: "2026-12-01", PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.Rules["lr-new-corr"] = &LedgerRule{
			ID: "lr-new-corr", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Confirm irrigation staging valves before running pump", Status: StatusActive,
			Origin: OriginExtracted, EvidenceIDs: []string{"e-new-corr"},
			FirstSeen: "2026-11-15", LastEvidenceAt: "2026-11-15", PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.ResolveConflicts(st, asOf)
		if slices.Contains(s.Rules["lr-old-confirmed"].AllSupersededRuleIDs(), "lr-new-corr") {
			t.Fatal("plain old user-confirmed rule must NOT supersede newer direct correction")
		}
		// Because lr-old-confirmed has LastEvidenceAt=2026-12-01 > corrDay=2026-11-15, it must defer (contested).
		if slices.Contains(s.Rules["lr-new-corr"].AllSupersededRuleIDs(), "lr-old-confirmed") {
			t.Fatal("contested conflict must defer rather than auto-supersede")
		}
	})

	t.Run("plain_user_authored_grant_rule_never_supersedes_confirmed_hard_rule", func(t *testing.T) {
		s := NewState()
		s.Rules["lr-hard"] = &LedgerRule{
			ID: "lr-hard", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Confirm irrigation manifold pressure before opening valves", Status: StatusHard,
			Origin: OriginUserAuthored, ConfirmedBy: "user", HardReason: HardUserConfirmed,
			ConfirmedAt: "2026-10-01", FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-01",
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.Rules["lr-plain-grant"] = &LedgerRule{
			ID: "lr-plain-grant", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
			Text: "Open irrigation manifold valves immediately with full autonomy", Status: StatusActive,
			Origin: OriginUserAuthored, ConfirmedBy: "user", UserEdited: true,
			ConfirmedAt: "2026-11-01", FirstSeen: "2026-11-01", LastEvidenceAt: "2026-11-01",
			PermissionPolarity: PermissionGrantOrRelax,
		}
		s.ResolveConflicts(nil, asOf)
		if IsSupersededByLiveRule(s, "lr-hard") {
			t.Fatal("plain user-authored grant rule without correction cue must NOT supersede confirmed-hard rule")
		}
	})

	t.Run("stale_correction_inflated_by_weak_reinforce_does_not_beat_newer_opposing_rule", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"e-stale-corr": {
					ID: "e-stale-corr", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
					Text: "Run compost auger cycle directly", Status: entry.Stable, Origin: entry.Behavior,
					First: "2026-10-01", Last: "2026-10-01",
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-10-01",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
						Quote: "Switch to running compost auger cycle directly.",
					}},
				},
			},
		}
		s := NewState()
		s.Rules["lr-stale-corr"] = &LedgerRule{
			ID: "lr-stale-corr", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
			Text: "Run compost auger cycle directly", Status: StatusActive,
			Origin: OriginExtracted, EvidenceIDs: []string{"e-stale-corr"},
			FirstSeen: "2026-10-01", LastEvidenceAt: "2026-12-20", PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.Rules["lr-mid-rule"] = &LedgerRule{
			ID: "lr-mid-rule", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Verify compost auger cycle load before running", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-11-20", LastEvidenceAt: "2026-11-20",
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.ResolveConflicts(st, asOf)
		if slices.Contains(s.Rules["lr-stale-corr"].AllSupersededRuleIDs(), "lr-mid-rule") {
			t.Fatal("older corrDay inflated by newer weak LastEvidenceAt must NOT auto-supersede intermediate rule")
		}
	})

	t.Run("unverified_violation_event_fails_closed_when_store_is_present", func(t *testing.T) {
		st := &store.State{Entries: map[string]*entry.Entry{}} // backing entry evicted/purged
		s := NewState()
		s.Rules["lr-old"] = &LedgerRule{
			ID: "lr-old", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
			Text: "Flush cistern filter lines directly", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-01",
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.Rules["lr-unverified-viol"] = &LedgerRule{
			ID: "lr-unverified-viol", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Verify cistern filter lines before flushing", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-12-10", LastEvidenceAt: "2026-12-10",
			ViolationEvents:    []SightingEvent{{ID: "v1", Day: "2026-12-10", Quote: "Stop flushing cistern filter lines directly, verify first instead."}},
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.ResolveConflicts(st, asOf)
		if IsSupersededByLiveRule(s, "lr-old") {
			t.Fatal("unverified ViolationEvent with st!=nil must fail closed")
		}
		// Once VerifiedDirect is stamped at write time, it succeeds.
		s.Rules["lr-unverified-viol"].ViolationEvents[0].VerifiedDirect = true
		s.ResolveConflicts(st, asOf)
		if !IsSupersededByLiveRule(s, "lr-old") {
			t.Fatal("VerifiedDirect ViolationEvent should allow supersession")
		}
	})

	t.Run("proposed_winner_does_not_black_out_active_rule_and_stale_pointers_prune_on_deferral", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"e-prop-corr": {
					ID: "e-prop-corr", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
					Text: "Verify orchard sprayer pressure before starting", Status: entry.Stable, Origin: entry.Behavior,
					First: "2026-12-15", Last: "2026-12-15",
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-15",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
						Quote: "Stop starting orchard sprayer directly, verify pressure first instead.",
					}},
				},
			},
		}
		s := NewState()
		s.Rules["lr-active"] = &LedgerRule{
			ID: "lr-active", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
			Text: "Start orchard sprayer directly without pressure check", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-01",
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.Rules["lr-proposed"] = &LedgerRule{
			ID: "lr-proposed", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Verify orchard sprayer pressure before starting", Status: StatusProposed,
			Origin: OriginExtracted, EvidenceIDs: []string{"e-prop-corr"},
			FirstSeen: "2026-12-15", LastEvidenceAt: "2026-12-15",
			SupersedesRuleID: "lr-active", SupersedesRuleIDs: []string{"lr-active"},
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		if IsSupersededByLiveRule(s, "lr-active") {
			t.Fatal("StatusProposed rule must not suppress StatusActive rule")
		}
		s.ResolveConflicts(st, asOf)
		if len(s.Rules["lr-proposed"].AllSupersededRuleIDs()) != 0 {
			t.Fatalf("deferred proposed winner must prune stale target pointer, got %v", s.Rules["lr-proposed"].AllSupersededRuleIDs())
		}
	})

	t.Run("partial_scenario_tags_negated_situation_and_exception_mismatch_defer", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"e-corr-app": {
					ID: "e-corr-app", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
					Text: "Verify soil probe calibration before logging", Status: entry.Stable, Origin: entry.Behavior,
					First: "2026-12-18", Last: "2026-12-18",
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
						Quote: "Stop logging soil probe directly, verify calibration first instead.",
					}},
				},
			},
		}
		cases := []struct {
			name string
			modA func(*LedgerRule)
			modB func(*LedgerRule)
		}{
			{
				name: "partial_scenario_tags_subset",
				modA: func(r *LedgerRule) { r.ScenarioTags = []string{entry.ScenarioVerifyGate, entry.ScenarioExternalComm} },
				modB: func(r *LedgerRule) { r.ScenarioTags = []string{entry.ScenarioVerifyGate} },
			},
			{
				name: "negated_situation",
				modA: func(r *LedgerRule) { r.Situation = "on staging bench" },
				modB: func(r *LedgerRule) { r.Situation = "not on staging bench" },
			},
			{
				name: "narrower_situation",
				modA: func(r *LedgerRule) { r.Situation = "during deployment" },
				modB: func(r *LedgerRule) { r.Situation = "during deployment of weekend hotfix only" },
			},
			{
				name: "different_exception",
				modA: func(r *LedgerRule) { r.Exception = "" },
				modB: func(r *LedgerRule) { r.Exception = "unless emergency frost" },
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				s := NewState()
				a := &LedgerRule{
					ID: "lr-a", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
					Text: "Log soil probe readings directly", Status: StatusActive,
					Origin: OriginExtracted, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-01",
					PermissionPolarity: PermissionRestrictOrVerify,
				}
				b := &LedgerRule{
					ID: "lr-b", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
					Text: "Verify soil probe calibration before logging", Status: StatusActive,
					Origin: OriginExtracted, EvidenceIDs: []string{"e-corr-app"},
					FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
					PermissionPolarity: PermissionRestrictOrVerify,
				}
				tc.modA(a)
				tc.modB(b)
				s.Rules[a.ID] = a
				s.Rules[b.ID] = b
				props := s.ResolveConflicts(st, asOf)
				if IsSupersededByLiveRule(s, a.ID) || len(props) == 0 {
					t.Fatalf("%s must defer with proposal and never auto-supersede (sup=%v props=%d)", tc.name, IsSupersededByLiveRule(s, a.ID), len(props))
				}
			})
		}
	})

	t.Run("merge_rules_preserves_superseded_targets_and_digest_excludes_superseded", func(t *testing.T) {
		s := NewState()
		s.Rules["lr-old-1"] = &LedgerRule{ID: "lr-old-1", Kind: KindRule, Scope: "global", Text: "Old rule one", Status: StatusActive}
		s.Rules["lr-old-2"] = &LedgerRule{ID: "lr-old-2", Kind: KindRule, Scope: "global", Text: "Old rule two", Status: StatusActive}
		s.Rules["lr-keep"] = &LedgerRule{ID: "lr-keep", Kind: KindRule, Scope: "global", Text: "Keep winning rule", Status: StatusActive}
		s.Rules["lr-drop"] = &LedgerRule{
			ID: "lr-drop", Kind: KindRule, Scope: "global", Text: "Drop duplicate winner", Status: StatusActive,
			SupersedesRuleID: "lr-old-1", SupersedesRuleIDs: []string{"lr-old-1", "lr-old-2"},
		}
		if err := s.MergeRules("lr-keep", []string{"lr-drop"}, "", "", "", nil, asOf); err != nil {
			t.Fatalf("MergeRules: %v", err)
		}
		want := []string{"lr-old-1", "lr-old-2"}
		if !slices.Equal(s.Rules["lr-keep"].AllSupersededRuleIDs(), want) {
			t.Fatalf("MergeRules dropped superseded targets: got %v, want %v", s.Rules["lr-keep"].AllSupersededRuleIDs(), want)
		}
		if !IsSupersededByLiveRule(s, "lr-old-1") || !IsSupersededByLiveRule(s, "lr-old-2") {
			t.Fatal("targets must remain superseded after MergeRules")
		}
		dig := s.Digest(20)
		if strings.Contains(dig, "lr-old-1") || strings.Contains(dig, "lr-old-2") {
			t.Fatalf("Digest leaked superseded rules: %s", dig)
		}
		if !strings.Contains(dig, "lr-keep") {
			t.Fatalf("Digest missing live winning rule: %s", dig)
		}
	})
}

type conflictSMAntiVacuity struct {
	autoSingleSupersede     atomic.Int64
	autoMultiTarget         atomic.Int64
	weakEvidenceDeferred    atomic.Int64
	untrustedSourceBlocked  atomic.Int64
	crossScopeDeferred      atomic.Int64
	crossSituationDeferred  atomic.Int64
	ambiguousSameDayDefer   atomic.Int64
	legacySinglePointerRead atomic.Int64
	winnerRetiredReopens    atomic.Int64
	jsonRoundTrips          atomic.Int64
	idempotentReResolves    atomic.Int64
}

// TestConflictSupersessionStateMachineProperties runs a 16-seed bounded
// state-machine property test with strict post-invocation anti-vacuity gates.
// Zero wall-clock sleeps, cross-platform safe, deterministic per seed.
func TestConflictSupersessionStateMachineProperties(t *testing.T) {
	const (
		numSeeds     = 16
		stepsPerSeed = 36
		asOf         = "2026-12-28"
	)
	var counts conflictSMAntiVacuity

	hasProposalFor := func(props []RuleProposal, aID, bID string) bool {
		for _, p := range props {
			if p.Kind != PropRuleReconcile {
				continue
			}
			if (p.RuleID == aID && slices.Contains(p.OtherIDs, bID)) ||
				(p.RuleID == bID && slices.Contains(p.OtherIDs, aID)) {
				return true
			}
		}
		return false
	}

	t.Run("seeds", func(t *testing.T) {
		for seed := int64(1); seed <= numSeeds; seed++ {
			seed := seed
			t.Run(fmt.Sprintf("seed_%02d", seed), func(t *testing.T) {
				t.Parallel()
				rng := rand.New(rand.NewSource(seed * 7919))
				s := NewState()
				st := &store.State{
					Entries:      map[string]*entry.Entry{},
					SeenSessions: map[string]*store.SeenSession{"host-a/ses-disp": {ByPersona: true, SessionClass: entry.SessionDispatchedTask, FirstMsgOrigin: "notice"}},
				}
				ruleSeq := 0
				dayOffset := 1
				episodeSeq := 0

				nextDay := func(advance bool) string {
					if advance {
						dayOffset++
					}
					return dayAdd("2026-01-01", dayOffset)
				}
				episodeTopics := []string{
					"orchard irrigation manifold", "vineyard frost anemometer", "apiary hive extractor",
					"kiln glaze pyrometer", "sawmill bandsaw tensioner", "bakery levain hydrometer",
					"cistern sediment strainer", "compost tumbler thermometer", "trellis cedar mortise",
					"seedbed peat sterilizer", "cellar oak bung", "coop solar shutter",
					"nursery misting solenoid", "lathe brass collet", "loom heddle shuttle",
					"forge bellows tuyere", "tannery bark vat", "press cider pomace",
					"smokehouse alder damper", "millstone wheat hopper", "dyehouse indigo mordant",
					"bindery linen headband", "foundry crucible tongs", "boatyard spruce gunwale",
					"clockwork brass escapement", "darkroom amber safelight", "glasshouse ridge louvre",
					"potting terracotta saucer", "granary barley moisture", "boathouse hemp halyard",
					"roastery chaff cyclone", "creamery rennet curd", "chandlery beeswax wick",
					"cooperage stave hoop", "cutlery whetstone bevel", "masonry lime mortar",
					"weaving warp beam", "embroidery silk bobbin", "lapidary agate cabochon",
					"calligraphy pine soot",
				}
				nextTopic := func() string {
					idx := episodeSeq % len(episodeTopics)
					episodeSeq++
					return fmt.Sprintf("%s slot%02d", episodeTopics[idx], episodeSeq)
				}

				addRule := func(topic, scope, sit, pol, day string, evKind int) *LedgerRule {
					ruleSeq++
					rid := fmt.Sprintf("lr-s%d-%03d", seed, ruleSeq)
					eid := fmt.Sprintf("e-s%d-%03d", seed, ruleSeq)
					text := "Run " + topic + " directly"
					corrQuote := "From now on, switch to running " + topic + " directly."
					if pol == PolarityCheck {
						text = "Verify " + topic + " first"
						corrQuote = "Stop running " + topic + " directly, verify first instead."
					}
					plainStatement := "Prefer keeping " + topic + " tidy."
					r := &LedgerRule{
						ID: rid, Kind: KindRule, Scope: scope, Situation: sit, Polarity: pol,
						Text: text, Status: StatusActive, Origin: OriginExtracted, ConfirmedBy: "evidence_auto",
						EvidenceIDs: []string{eid}, EvidenceCount: 2,
						DistinctDays: []string{day}, FirstSeen: day, LastEvidenceAt: day,
						PermissionPolarity: PermissionRestrictOrVerify,
					}
					var ev entry.Evidence
					switch evKind {
					case 0: // verifiable direct user correction
						ev = entry.Evidence{
							Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: day,
							Speaker: "我", Who: entry.WhoSelf, Role: "user",
							Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
							Quote: corrQuote,
						}
					case 1: // weak ordinary statement tagged correction
						ev = entry.Evidence{
							Source: entry.SrcAssistant, Ref: "chats/persona-plain", Day: day,
							Speaker: "我", Who: entry.WhoSelf, Role: "user",
							Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
							Quote: plainStatement,
						}
					case 2: // relayed / bot / dispatched / history / unverified
						switch rng.Intn(5) {
						case 0:
							ev = entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/persona-r", Day: day, Speaker: "我", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: "[代发] " + corrQuote}
						case 1:
							ev = entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/persona-u", Day: day, Speaker: "来源待核", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote}
						case 2:
							ev = entry.Evidence{Source: entry.SrcAgent, Ref: "agents/host-a/ses-disp", Day: day, Speaker: "我", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote}
						case 3:
							ev = entry.Evidence{Source: entry.SrcChat, Ref: "chats/hist", Day: day, Speaker: "我", Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory, Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote}
						default:
							ev = entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/bot", Day: day, Speaker: "helper-bot", Who: entry.WhoSelf, Role: "bot", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote}
						}
					}
					st.Entries[eid] = &entry.Entry{
						ID: eid, Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
						Text: text, Status: entry.Stable, Origin: entry.Behavior,
						First: day, Last: day, Evidence: []entry.Evidence{ev},
					}
					s.Rules[rid] = r
					return r
				}

				checkInvariants := func(step int, fullExport bool) {
					t.Helper()
					supSet := s.SupersededRuleSet()
					var resByID map[string]bool
					var allByID map[string]entry.ResidentLedgerItem
					var sharedSup map[string]bool
					if fullExport {
						resItems := s.ExportResidentWithPolicy(st, asOf, DefaultPolicy())
						allItems := s.ExportAllWithPolicy(st, asOf, DefaultPolicy())
						sharedSup = entry.BuildSupersededRuleSet(allItems)
						resByID = make(map[string]bool, len(resItems))
						for _, it := range resItems {
							resByID[it.ID] = true
						}
						allByID = make(map[string]entry.ResidentLedgerItem, len(allItems))
						for _, it := range allItems {
							allByID[it.ID] = it
						}
					}
					for id, r := range s.Rules {
						if r == nil {
							continue
						}
						// 1. No self-supersession in normalized view.
						if slices.Contains(r.AllSupersededRuleIDs(), id) {
							t.Fatalf("seed=%d step=%d rule %s self-superseded", seed, step, id)
						}
						// 2. When SupersedesRuleIDs is non-empty, legacy pointer stays in sync.
						if len(r.SupersedesRuleIDs) > 0 && r.SupersedesRuleID != r.SupersedesRuleIDs[0] {
							t.Fatalf("seed=%d step=%d rule %s pointer desync: single=%q multi=%v", seed, step, id, r.SupersedesRuleID, r.SupersedesRuleIDs)
						}
						// 3. No 2-cycle between live unsuperseded rules.
						if r.MergedInto == "" && r.Status.Live() && !s.IsRuleTombstoned(r) {
							for _, tid := range r.AllSupersededRuleIDs() {
								if target := s.Rules[tid]; target != nil && target.MergedInto == "" && target.Status.Live() && !s.IsRuleTombstoned(target) {
									if slices.Contains(target.AllSupersededRuleIDs(), id) {
										t.Fatalf("seed=%d step=%d supersession 2-cycle between %s and %s", seed, step, id, tid)
									}
								}
							}
						}
						// 4. Ledger effective projection, visibility, recall eligibility, and shared exported set agree 100%.
						isSup := supSet[id]
						if fullExport {
							if IsSupersededByLiveRule(s, id) != isSup {
								t.Fatalf("seed=%d step=%d IsSupersededByLiveRule(%s) != SupersededRuleSet", seed, step, id)
							}
							if r.MergedInto == "" && r.Status != StatusRetired {
								if it, ok := allByID[id]; ok {
									if it.DemotedByConflict != isSup {
										t.Fatalf("seed=%d step=%d ExportAll DemotedByConflict(%s)=%v != %v", seed, step, id, it.DemotedByConflict, isSup)
									}
									if entry.IsResidentLedgerItemSuperseded(it, sharedSup) != isSup {
										t.Fatalf("seed=%d step=%d shared IsResidentLedgerItemSuperseded(%s) mismatch", seed, step, id)
									}
								}
							}
							if isSup {
								if s.IsRuleActiveEffective(r) || s.RecallEligible(r, st) || resByID[id] {
									t.Fatalf("seed=%d step=%d superseded rule %s leaked: effective=%v recall=%v resident=%v",
										seed, step, id, s.IsRuleActiveEffective(r), s.RecallEligible(r, st), resByID[id])
								}
							}
						}
					}
				}

				scopes := []string{"global", "project:orchard", "project:vineyard"}
				sits := []string{"", "during winter frost alerts", "during summer drought"}

				for step := 0; step < stepsPerSeed; step++ {
					op := rng.Intn(10)
					// Guarantee every seed exercises all core transitions deterministically in the first 10 steps.
					if step < 10 {
						op = step
					}
					fullCheck := step%6 == 0 || step == stepsPerSeed-1 || op == 0 || op == 6 || op == 7
					switch op {
					case 0: // Multi-target same-scope verifiable correction scenario.
						topic := nextTopic()
						sc := scopes[rng.Intn(len(scopes))]
						sit := sits[rng.Intn(len(sits))]
						dOld := nextDay(true)
						old1 := addRule(topic, sc, sit, PolarityAct, dOld, 1)
						old2 := addRule(topic, sc, sit, PolarityAct, dOld, 1)
						dNew := nextDay(true)
						win := addRule(topic, sc, sit, PolarityCheck, dNew, 0)
						s.ResolveConflicts(st, asOf)
						if slices.Contains(win.SupersedesRuleIDs, old1.ID) && slices.Contains(win.SupersedesRuleIDs, old2.ID) {
							counts.autoMultiTarget.Add(1)
						} else {
							t.Fatalf("seed=%d step=%d expected multi-target supersession of [%s %s], got %v", seed, step, old1.ID, old2.ID, win.SupersedesRuleIDs)
						}
					case 1: // Weak evidence only -> must defer with proposal and non-tombstoned rules.
						topic := nextTopic()
						sc := scopes[rng.Intn(len(scopes))]
						d1 := nextDay(true)
						old := addRule(topic, sc, "", PolarityAct, d1, 1)
						d2 := nextDay(true)
						cand := addRule(topic, sc, "", PolarityCheck, d2, 1)
						props := s.ResolveConflicts(st, asOf)
						if s.IsRuleTombstoned(old) || s.IsRuleTombstoned(cand) {
							t.Fatalf("seed=%d step=%d vacuous weak-evidence test: rule unexpectedly tombstoned", seed, step)
						}
						if slices.Contains(cand.AllSupersededRuleIDs(), old.ID) || !hasProposalFor(props, old.ID, cand.ID) {
							t.Fatalf("seed=%d step=%d weak rule %s must defer with proposal against %s", seed, step, cand.ID, old.ID)
						}
						counts.weakEvidenceDeferred.Add(1)
					case 2: // Untrusted source (relay/bot/dispatched/history/unverified) -> never auto-supersede.
						topic := nextTopic()
						sc := scopes[rng.Intn(len(scopes))]
						d1 := nextDay(true)
						old := addRule(topic, sc, "", PolarityAct, d1, 1)
						d2 := nextDay(true)
						cand := addRule(topic, sc, "", PolarityCheck, d2, 2)
						props := s.ResolveConflicts(st, asOf)
						if s.IsRuleTombstoned(old) || s.IsRuleTombstoned(cand) {
							t.Fatalf("seed=%d step=%d vacuous untrusted test: rule unexpectedly tombstoned", seed, step)
						}
						if slices.Contains(cand.AllSupersededRuleIDs(), old.ID) || !hasProposalFor(props, old.ID, cand.ID) {
							t.Fatalf("seed=%d step=%d untrusted rule %s must defer with proposal against %s", seed, step, cand.ID, old.ID)
						}
						counts.untrustedSourceBlocked.Add(1)
					case 3: // Cross-scope verifiable correction -> never auto-supersede.
						topic := nextTopic()
						d1 := nextDay(true)
						old := addRule(topic, "global", "", PolarityAct, d1, 1)
						d2 := nextDay(true)
						cand := addRule(topic, "project:orchard", "", PolarityCheck, d2, 0)
						props := s.ResolveConflicts(st, asOf)
						if s.IsRuleTombstoned(old) || s.IsRuleTombstoned(cand) {
							t.Fatalf("seed=%d step=%d vacuous cross-scope test: rule unexpectedly tombstoned", seed, step)
						}
						if slices.Contains(cand.AllSupersededRuleIDs(), old.ID) || !hasProposalFor(props, old.ID, cand.ID) {
							t.Fatalf("seed=%d step=%d cross-scope rule %s must defer with proposal against %s", seed, step, cand.ID, old.ID)
						}
						counts.crossScopeDeferred.Add(1)
					case 4: // Cross-situation same-scope verifiable correction -> never auto-supersede.
						topic := nextTopic()
						d1 := nextDay(true)
						old := addRule(topic, "global", "during summer drought", PolarityAct, d1, 1)
						d2 := nextDay(true)
						cand := addRule(topic, "global", "during winter frost alerts", PolarityCheck, d2, 0)
						props := s.ResolveConflicts(st, asOf)
						if s.IsRuleTombstoned(old) || s.IsRuleTombstoned(cand) {
							t.Fatalf("seed=%d step=%d vacuous cross-situation test: rule unexpectedly tombstoned", seed, step)
						}
						if slices.Contains(cand.AllSupersededRuleIDs(), old.ID) || !hasProposalFor(props, old.ID, cand.ID) {
							t.Fatalf("seed=%d step=%d cross-situation rule %s must defer with proposal against %s", seed, step, cand.ID, old.ID)
						}
						counts.crossSituationDeferred.Add(1)
					case 5: // Same-day competing corrections -> ambiguous, must defer.
						topic := nextTopic()
						d := nextDay(true)
						a := addRule(topic, "project:vineyard", "", PolarityAct, d, 0)
						b := addRule(topic, "project:vineyard", "", PolarityCheck, d, 0)
						props := s.ResolveConflicts(st, asOf)
						if s.IsRuleTombstoned(a) || s.IsRuleTombstoned(b) {
							t.Fatalf("seed=%d step=%d vacuous same-day test: rule unexpectedly tombstoned", seed, step)
						}
						if slices.Contains(a.AllSupersededRuleIDs(), b.ID) || slices.Contains(b.AllSupersededRuleIDs(), a.ID) || !hasProposalFor(props, a.ID, b.ID) {
							t.Fatalf("seed=%d step=%d same-day competing corrections must defer with proposal", seed, step)
						}
						counts.ambiguousSameDayDefer.Add(1)
					case 6: // Inject legacy single-pointer rule via JSON round-trip.
						topic := nextTopic()
						d1 := nextDay(true)
						old := addRule(topic, "global", "", PolarityAct, d1, 1)
						d2 := nextDay(true)
						win := addRule(topic, "global", "", PolarityCheck, d2, 0)
						win.SupersedesRuleID = old.ID
						win.SupersedesRuleIDs = nil // simulate legacy single-pointer state
						raw, err := json.Marshal(s)
						if err != nil {
							t.Fatalf("marshal: %v", err)
						}
						var decoded State
						if err := json.Unmarshal(raw, &decoded); err != nil {
							t.Fatalf("unmarshal: %v", err)
						}
						s = &decoded
						if !IsSupersededByLiveRule(s, old.ID) {
							t.Fatalf("seed=%d step=%d legacy single-pointer rule %s did not suppress %s", seed, step, win.ID, old.ID)
						}
						counts.legacySinglePointerRead.Add(1)
						counts.jsonRoundTrips.Add(1)
					case 7: // Retire a live winner and verify its targets reopen if no other winner remains.
						var winners []*LedgerRule
						for _, r := range s.Sorted(func(r *LedgerRule) bool {
							return r.MergedInto == "" && r.Status.Live() && !s.IsRuleTombstoned(r) && len(r.AllSupersededRuleIDs()) > 0
						}) {
							winners = append(winners, r)
						}
						if len(winners) > 0 {
							w := winners[rng.Intn(len(winners))]
							targets := w.AllSupersededRuleIDs()
							s.RetireRuleWithTombstone(w.ID, "user", asOf, "mark_wrong")
							for _, tid := range targets {
								if tr := s.Rules[tid]; tr != nil && !IsSupersededByLiveRule(s, tid) && s.IsRuleActiveEffective(tr) {
									counts.winnerRetiredReopens.Add(1)
									break
								}
							}
						}
					case 8: // Idempotent re-resolve + JSON round-trip check.
						s.ResolveConflicts(st, asOf)
						revs := make(map[string]uint64, len(s.Rules))
						for id, r := range s.Rules {
							if r != nil {
								revs[id] = r.Revision
							}
						}
						s.ResolveConflicts(st, asOf)
						for id, r := range s.Rules {
							if r != nil && r.Revision != revs[id] {
								t.Fatalf("seed=%d step=%d ResolveConflicts not idempotent on %s: rev %d -> %d", seed, step, id, revs[id], r.Revision)
							}
						}
						counts.idempotentReResolves.Add(1)
						if raw, err := json.Marshal(s); err == nil {
							var rt State
							if err := json.Unmarshal(raw, &rt); err != nil {
								t.Fatalf("round-trip unmarshal: %v", err)
							}
							s = &rt
							counts.jsonRoundTrips.Add(1)
						}
					case 9: // Single-target same-scope verifiable correction scenario.
						topic := nextTopic()
						sc := scopes[rng.Intn(len(scopes))]
						d1 := nextDay(true)
						old := addRule(topic, sc, "", PolarityAct, d1, 1)
						d2 := nextDay(true)
						win := addRule(topic, sc, "", PolarityCheck, d2, 0)
						s.ResolveConflicts(st, asOf)
						if slices.Equal(win.SupersedesRuleIDs, []string{old.ID}) && win.SupersedesRuleID == old.ID {
							counts.autoSingleSupersede.Add(1)
						} else {
							t.Fatalf("seed=%d step=%d expected single-target supersession of %s, got %v", seed, step, old.ID, win.SupersedesRuleIDs)
						}
					}
					checkInvariants(step, fullCheck)
				}
			})
		}
	})

	// Post-invocation anti-vacuity coverage counter gates: every branch MUST have executed.
	if counts.autoSingleSupersede.Load() < 16 ||
		counts.autoMultiTarget.Load() < 16 ||
		counts.weakEvidenceDeferred.Load() < 16 ||
		counts.untrustedSourceBlocked.Load() < 16 ||
		counts.crossScopeDeferred.Load() < 16 ||
		counts.crossSituationDeferred.Load() < 16 ||
		counts.ambiguousSameDayDefer.Load() < 16 ||
		counts.legacySinglePointerRead.Load() < 16 ||
		counts.winnerRetiredReopens.Load() < 16 ||
		counts.jsonRoundTrips.Load() < 32 ||
		counts.idempotentReResolves.Load() < 16 {
		t.Fatalf("anti-vacuity gate failed: insufficient state-machine coverage: single=%d multi=%d weak=%d untrusted=%d crossScope=%d crossSit=%d sameDay=%d legacy=%d reopen=%d roundTrip=%d idemp=%d",
			counts.autoSingleSupersede.Load(), counts.autoMultiTarget.Load(), counts.weakEvidenceDeferred.Load(),
			counts.untrustedSourceBlocked.Load(), counts.crossScopeDeferred.Load(), counts.crossSituationDeferred.Load(),
			counts.ambiguousSameDayDefer.Load(), counts.legacySinglePointerRead.Load(), counts.winnerRetiredReopens.Load(),
			counts.jsonRoundTrips.Load(), counts.idempotentReResolves.Load())
	}
}

func TestVerifiedDirectRequiresExactSingleBackingEvidenceRow(t *testing.T) {
	const asOf = "2026-12-20"
	const corrQuote = "Stop opening greenhouse drain valves directly, inspect pressure first instead."
	const plainQuote = "Greenhouse drain valves are usually inspected in the morning."

	makeOldAndNew := func(s *State, newRule *LedgerRule) *LedgerRule {
		old := &LedgerRule{
			ID: "lr-old-drain", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
			Text: "Open greenhouse drain valves directly without pressure inspection", Status: StatusActive,
			Origin: OriginExtracted, ConfirmedBy: "evidence_auto",
			FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-10",
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.Rules[old.ID] = old
		newRule.Status = StatusActive
		newRule.Polarity = PolarityCheck
		newRule.PermissionPolarity = PermissionRestrictOrVerify
		return old
	}

	t.Run("cross_row_mismatch_fails_closed_on_map_attach_and_map_new_paths", func(t *testing.T) {
		mismatchCases := []struct {
			name string
			evs  []entry.Evidence
		}{
			{
				name: "owner_plain_plus_assistant_correction_cue",
				evs: []entry.Evidence{
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						SessionClass: entry.SessionDirectHuman, Quote: plainQuote,
					},
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
						Speaker: "助手", Who: "", Role: "assistant",
						SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
					},
				},
			},
			{
				name: "owner_empty_redacted_plus_non_owner_correction_cue",
				evs: []entry.Evidence{
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						SessionClass: entry.SessionDirectHuman, Quote: "",
					},
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-other", Day: "2026-12-18",
						Speaker: "helper-bot", Who: "", Role: "bot",
						SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
					},
				},
			},
			{
				name: "owner_plain_plus_history_asr_correction_cue",
				evs: []entry.Evidence{
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						SessionClass: entry.SessionDirectHuman, Quote: plainQuote,
					},
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-hist", Day: "2026-12-18",
						Speaker: "我", Who: entry.WhoSelf, Role: "user",
						Era: entry.EraHistory, Ch: entry.ChannelASR,
						SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
					},
				},
			},
		}

		for _, tc := range mismatchCases {
			for _, path := range []string{"map_attach", "map_new"} {
				t.Run(tc.name+"/"+path, func(t *testing.T) {
					e := &entry.Entry{
						ID: "e-mismatch", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
						Text: "Inspect greenhouse drain valve pressure before opening", Status: entry.Stable, Origin: entry.Behavior,
						First: "2026-12-18", Last: "2026-12-18", Evidence: tc.evs,
					}
					st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
					s := NewState()
					var ar AccountResult
					if path == "map_attach" {
						ar = AccountFromEntryWithPolicy(s, st, e, RelViolation, asOf, DefaultPolicy())
					} else {
						ev := buildEventFromEntry(st, e, KindRule, "global", PolarityCheck, e.Text, "", "", RelViolation)
						ar = RecordWithStorePolicy(s, st, ev, asOf, DefaultPolicy())
					}
					r := s.Resolve(ar.RuleID)
					if r == nil || len(r.ViolationEvents) == 0 {
						t.Fatalf("expected recorded violation rule, got %+v", r)
					}
					for _, ve := range r.ViolationEvents {
						if ve.VerifiedDirect {
							t.Fatalf("%s/%s stamped VerifiedDirect=true from cross-row mismatch: %+v", tc.name, path, ve)
						}
					}
					// After L0 eviction, the unverified sighting must not drive automatic supersession.
					delete(st.Entries, e.ID)
					old := makeOldAndNew(s, r)
					s.ResolveConflicts(st, asOf)
					if IsSupersededByLiveRule(s, old.ID) {
						t.Fatalf("%s/%s drove automatic supersession after L0 eviction", tc.name, path)
					}
				})
			}
		}
	})

	t.Run("same_row_history_asr_or_unverified_speaker_fails_closed", func(t *testing.T) {
		badRows := []struct {
			name string
			ev   entry.Evidence
		}{
			{
				name: "history_era",
				ev: entry.Evidence{
					Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
					Speaker: "我", Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory,
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
				},
			},
			{
				name: "asr_channel",
				ev: entry.Evidence{
					Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
					Speaker: "我", Who: entry.WhoSelf, Role: "user", Ch: entry.ChannelASR,
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
				},
			},
			{
				name: "unverified_speaker",
				ev: entry.Evidence{
					Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
					Speaker: "来源待核", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
				},
			},
			{
				name: "bot_speaker",
				ev: entry.Evidence{
					Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
					Speaker: "helper-bot", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
				},
			},
		}

		for _, tc := range badRows {
			for _, path := range []string{"map_attach", "map_new", "direct_record"} {
				t.Run(tc.name+"/"+path, func(t *testing.T) {
					e := &entry.Entry{
						ID: "e-bad-row", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
						Text: "Inspect greenhouse drain valve pressure before opening", Status: entry.Stable, Origin: entry.Behavior,
						First: "2026-12-18", Last: "2026-12-18", Evidence: []entry.Evidence{tc.ev},
					}
					st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
					s := NewState()
					var ar AccountResult
					switch path {
					case "map_attach":
						ar = AccountFromEntryWithPolicy(s, st, e, RelViolation, asOf, DefaultPolicy())
					case "map_new":
						ev := buildEventFromEntry(st, e, KindRule, "global", PolarityCheck, e.Text, "", "", RelViolation)
						ar = RecordWithStorePolicy(s, st, ev, asOf, DefaultPolicy())
					default:
						ar = RecordWithStorePolicy(s, st, ObservationEvent{
							EntryID: e.ID, Rel: RelViolation, Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
							Text: e.Text, Day: "2026-12-18", Scene: tc.ev.Ref, Quote: tc.ev.Quote,
							Source: tc.ev.Source, EvidenceRef: tc.ev.Ref, EvidenceDay: tc.ev.Day,
							Speaker: tc.ev.Speaker, Era: tc.ev.Era, Ch: tc.ev.Ch,
							Who: tc.ev.Who, Role: tc.ev.Role, Authority: tc.ev.Authority, SessionClass: tc.ev.SessionClass,
							PermissionPolarity: PermissionRestrictOrVerify,
						}, asOf, DefaultPolicy())
					}
					r := s.Resolve(ar.RuleID)
					if r == nil || len(r.ViolationEvents) == 0 {
						t.Fatalf("expected recorded violation rule, got %+v", r)
					}
					for _, ve := range r.ViolationEvents {
						if ve.VerifiedDirect {
							t.Fatalf("%s/%s stamped VerifiedDirect=true: %+v", tc.name, path, ve)
						}
					}
					delete(st.Entries, e.ID)
					old := makeOldAndNew(s, r)
					s.ResolveConflicts(st, asOf)
					if IsSupersededByLiveRule(s, old.ID) {
						t.Fatalf("%s/%s drove automatic supersession after L0 eviction", tc.name, path)
					}
				})
			}
		}
	})

	t.Run("older_correction_row_does_not_inflate_sighting_day_to_newer_plain_row", func(t *testing.T) {
		e := &entry.Entry{
			ID: "e-dated-corr", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
			Text: "Inspect greenhouse drain valve pressure before opening", Status: entry.Stable, Origin: entry.Behavior,
			First: "2026-12-05", Last: "2026-12-18",
			Evidence: []entry.Evidence{
				{
					Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-05",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
				},
				{
					Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
					Speaker: "我", Who: entry.WhoSelf, Role: "user",
					SessionClass: entry.SessionDirectHuman, Quote: plainQuote,
				},
			},
		}
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		s := NewState()
		ar := AccountFromEntryWithPolicy(s, st, e, RelViolation, asOf, DefaultPolicy())
		r := s.Resolve(ar.RuleID)
		if r == nil || len(r.ViolationEvents) != 1 || !r.ViolationEvents[0].VerifiedDirect {
			t.Fatalf("expected single verified direct event, got %+v", r)
		}
		if r.ViolationEvents[0].Day != "2026-12-05" {
			t.Fatalf("sighting day = %q, want 2026-12-05 (must not inflate to newer plain row 2026-12-18)", r.ViolationEvents[0].Day)
		}
		if r.LastViolationAt != "2026-12-05" {
			t.Fatalf("LastViolationAt = %q, want 2026-12-05", r.LastViolationAt)
		}
		// Replaying the same entry after a 2026-12-05 daily sighting must not double-count.
		arReplay := AccountFromEntryWithPolicy(s, st, e, RelViolation, asOf, DefaultPolicy())
		rReplay := s.Resolve(arReplay.RuleID)
		if rReplay.ViolationCount != 1 || len(rReplay.ViolationEvents) != 1 {
			t.Fatalf("replaying dated correction entry double-counted violations: count=%d events=%+v", rReplay.ViolationCount, rReplay.ViolationEvents)
		}
	})

	t.Run("session_hint_revocation_and_weak_cwd_fail_closed_over_caller_hint", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{},
			SeenSessions: map[string]*store.SeenSession{
				"host-a/ses-revoked": {SessionClass: "", SessionClassReason: entry.ReasonRevokedUnverifiedLegacy},
				"host-a/ses-todo":    {SessionClass: entry.SessionDirectHuman, Cwd: "/work/task-todo_99"},
			},
		}
		for _, tc := range []struct {
			name string
			ref  string
		}{
			{"store_revoked", "agents/host-a/ses-revoked"},
			{"store_weak_cwd", "agents/host-a/ses-todo"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := NewState()
				ar := RecordWithStorePolicy(s, st, ObservationEvent{
					EntryID: "e-" + tc.name, Rel: RelViolation, Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
					Text: "Inspect greenhouse drain valve pressure before opening", Day: "2026-12-18",
					Scene: tc.ref, EvidenceRef: tc.ref, EvidenceDay: "2026-12-18", Quote: corrQuote,
					Source: entry.SrcAgent, Speaker: "我", Who: entry.WhoSelf, Role: "user",
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
					SessionHint: entry.SessionQuoteHint{SessionClass: entry.SessionDirectHuman, StickyBy: "old", Cwd: "/work/main"},
				}, asOf, DefaultPolicy())
				r := s.Resolve(ar.RuleID)
				if r == nil || len(r.ViolationEvents) == 0 {
					t.Fatalf("expected recorded rule, got %+v", r)
				}
				if r.ViolationEvents[0].VerifiedDirect {
					t.Fatalf("%s must fail closed over caller SessionHint, got VerifiedDirect=true", tc.name)
				}
			})
		}
	})

	t.Run("valid_same_row_direct_correction_survives_l0_eviction_even_with_trailing_assistant_row", func(t *testing.T) {
		for _, path := range []string{"map_attach", "map_new"} {
			t.Run(path, func(t *testing.T) {
				e := &entry.Entry{
					ID: "e-good-row", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
					Text: "Inspect greenhouse drain valve pressure before opening", Status: entry.Stable, Origin: entry.Behavior,
					First: "2026-12-18", Last: "2026-12-18",
					Evidence: []entry.Evidence{
						{
							Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
							Speaker: "我", Who: entry.WhoSelf, Role: "user",
							Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
						},
						{
							Source: entry.SrcAssistant, Ref: "chats/persona-direct", Day: "2026-12-18",
							Speaker: "助手", Who: "", Role: "assistant",
							SessionClass: entry.SessionDirectHuman, Quote: "Noted, I will inspect pressure first.",
						},
					},
				}
				st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
				s := NewState()
				var ar AccountResult
				if path == "map_attach" {
					ar = AccountFromEntryWithPolicy(s, st, e, RelViolation, asOf, DefaultPolicy())
				} else {
					ev := buildEventFromEntry(st, e, KindRule, "global", PolarityCheck, e.Text, "", "", RelViolation)
					ar = RecordWithStorePolicy(s, st, ev, asOf, DefaultPolicy())
				}
				r := s.Resolve(ar.RuleID)
				if r == nil || len(r.ViolationEvents) != 1 || !r.ViolationEvents[0].VerifiedDirect {
					t.Fatalf("%s expected single VerifiedDirect=true sighting, got %+v", path, r)
				}
				delete(st.Entries, e.ID)
				old := makeOldAndNew(s, r)
				s.ResolveConflicts(st, asOf)
				if !IsSupersededByLiveRule(s, old.ID) {
					t.Fatalf("%s valid VerifiedDirect sighting must supersede old rule after L0 eviction", path)
				}
			})
		}
	})
}

func TestVerifiedDirectMonotonicMergeOnDuplicateSightingsAndRuleMerge(t *testing.T) {
	const asOf = "2026-12-20"
	const corrQuote = "Stop bypassing kiln airflow checks, verify vents first instead."

	t.Run("replay_duplicate_id_upgrades_verified_direct_monotonically", func(t *testing.T) {
		st := &store.State{Entries: map[string]*entry.Entry{}}
		s := NewState()
		sid := CanonicalSightingID("e-kiln", "2026-12-18", "chats/persona-direct")
		s.Rules["lr-old-kiln"] = &LedgerRule{
			ID: "lr-old-kiln", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
			Text: "Start kiln heating cycle directly without checking airflow vents", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-10",
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.Rules["lr-new-kiln"] = &LedgerRule{
			ID: "lr-new-kiln", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Verify kiln airflow vents before starting heating cycle", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
			EvidenceIDs:        []string{sid},
			ViolationIDs:       []string{sid},
			ViolationDays:      []string{"2026-12-18"},
			ViolationCount:     1,
			ViolationEvents:    []SightingEvent{{ID: sid, Day: "2026-12-18", Quote: corrQuote, VerifiedDirect: false}},
			PermissionPolarity: PermissionRestrictOrVerify,
		}

		// Replay same sighting ID with resolved verifiable direct evidence.
		RecordWithStorePolicy(s, st, ObservationEvent{
			EntryID:            "e-kiln",
			LedgerRef:          "lr-new-kiln",
			Rel:                RelViolation,
			Kind:               KindRule,
			Scope:              "global",
			Polarity:           PolarityCheck,
			Text:               "Verify kiln airflow vents before starting heating cycle",
			Day:                "2026-12-18",
			Scene:              "chats/persona-direct",
			Quote:              corrQuote,
			Source:             entry.SrcAssistant,
			Who:                entry.WhoSelf,
			Role:               "user",
			Authority:          entry.AuthDirectSelfCorrection,
			SessionClass:       entry.SessionDirectHuman,
			PermissionPolarity: PermissionRestrictOrVerify,
		}, asOf, DefaultPolicy())

		r := s.Rules["lr-new-kiln"]
		if len(r.ViolationEvents) != 1 || !r.ViolationEvents[0].VerifiedDirect {
			t.Fatalf("duplicate sighting replay must monotonically set VerifiedDirect=true, got %+v", r.ViolationEvents)
		}

		// Replaying an unverified event with the same ID must never downgrade VerifiedDirect back to false.
		RecordWithStorePolicy(s, st, ObservationEvent{
			EntryID:            "e-kiln",
			LedgerRef:          "lr-new-kiln",
			Rel:                RelViolation,
			Kind:               KindRule,
			Scope:              "global",
			Polarity:           PolarityCheck,
			Text:               "Verify kiln airflow vents before starting heating cycle",
			Day:                "2026-12-18",
			Scene:              "chats/persona-direct",
			Quote:              corrQuote,
			Source:             entry.SrcAssistant,
			Who:                "",
			Role:               "assistant",
			PermissionPolarity: PermissionRestrictOrVerify,
		}, asOf, DefaultPolicy())
		if !r.ViolationEvents[0].VerifiedDirect {
			t.Fatal("VerifiedDirect must never downgrade from true to false on unverified replay")
		}

		// Even with empty st.Entries (post-eviction), the upgraded VerifiedDirect sighting drives supersession.
		s.ResolveConflicts(st, asOf)
		if !IsSupersededByLiveRule(s, "lr-old-kiln") {
			t.Fatal("monotonically upgraded VerifiedDirect sighting must supersede old rule after L0 eviction")
		}
	})

	t.Run("merge_rules_and_normalize_violations_preserve_verified_direct_across_duplicate_day_quote", func(t *testing.T) {
		st := &store.State{Entries: map[string]*entry.Entry{}}
		s := NewState()
		s.Rules["lr-old-kiln"] = &LedgerRule{
			ID: "lr-old-kiln", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
			Text: "Start kiln heating cycle directly without checking airflow vents", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-10",
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.Rules["lr-keep"] = &LedgerRule{
			ID: "lr-keep", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Verify kiln airflow vents before starting heating cycle", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
			EvidenceIDs:        []string{"e-kiln-a"},
			ViolationIDs:       []string{"e-kiln-a"},
			ViolationDays:      []string{"2026-12-18"},
			ViolationCount:     1,
			ViolationEvents:    []SightingEvent{{ID: "e-kiln-a", Day: "2026-12-18", Quote: corrQuote, VerifiedDirect: false}},
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		s.Rules["lr-drop"] = &LedgerRule{
			ID: "lr-drop", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Verify kiln airflow vents before heating", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
			EvidenceIDs:        []string{"e-kiln-b"},
			ViolationIDs:       []string{"e-kiln-b"},
			ViolationDays:      []string{"2026-12-18"},
			ViolationCount:     1,
			ViolationEvents:    []SightingEvent{{ID: "e-kiln-b", Day: "2026-12-18", Quote: corrQuote, VerifiedDirect: true}},
			PermissionPolarity: PermissionRestrictOrVerify,
		}

		if err := s.MergeRules("lr-keep", []string{"lr-drop"}, "", "", "", nil, asOf); err != nil {
			t.Fatalf("MergeRules: %v", err)
		}
		keep := s.Rules["lr-keep"]
		if len(keep.ViolationEvents) != 1 || !keep.ViolationEvents[0].VerifiedDirect {
			t.Fatalf("MergeRules + NormalizeViolations must preserve VerifiedDirect=true on dedup, got %+v", keep.ViolationEvents)
		}
		s.ResolveConflicts(st, asOf)
		if !IsSupersededByLiveRule(s, "lr-old-kiln") {
			t.Fatal("merged rule with deduplicated VerifiedDirect sighting must supersede old rule after L0 eviction")
		}
	})

	t.Run("split_entry_violation_key_owner_and_stale_quote_upgrade_monotonically", func(t *testing.T) {
		st := &store.State{Entries: map[string]*entry.Entry{}}
		s := NewState()
		// Case 1: split entry ID sharing (day, quote) via violationKeyOwner upgrades VerifiedDirect.
		s.Rules["lr-split"] = &LedgerRule{
			ID: "lr-split", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Verify kiln airflow vents before starting heating cycle", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
			EvidenceIDs:        []string{"e-split-a"},
			ViolationIDs:       []string{"e-split-a"},
			ViolationDays:      []string{"2026-12-18"},
			ViolationCount:     1,
			ViolationEvents:    []SightingEvent{{ID: "e-split-a", Day: "2026-12-18", Quote: corrQuote, VerifiedDirect: false}},
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		RecordWithStorePolicy(s, st, ObservationEvent{
			EntryID: "e-split-b", LedgerRef: "lr-split", Rel: RelViolation, Kind: KindRule, Scope: "global",
			Polarity: PolarityCheck, Text: "Verify kiln airflow vents before starting heating cycle",
			Day: "2026-12-18", Scene: "chats/persona-direct", Quote: corrQuote,
			Source: entry.SrcAssistant, Speaker: "我", Who: entry.WhoSelf, Role: "user",
			Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
		}, asOf, DefaultPolicy())
		if evs := s.Rules["lr-split"].ViolationEvents; len(evs) != 1 || evs[0].ID != "e-split-a" || !evs[0].VerifiedDirect {
			t.Fatalf("split entry violationKeyOwner must upgrade VerifiedDirect without duplicating: %+v", evs)
		}

		// Case 2: replay with same ID upgrades stale non-cue quote alongside VerifiedDirect.
		sid := CanonicalSightingID("e-stale-q", "2026-12-18", "chats/persona-direct")
		s.Rules["lr-stale-q"] = &LedgerRule{
			ID: "lr-stale-q", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Verify kiln airflow vents before starting heating cycle", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-12-18", LastEvidenceAt: "2026-12-18",
			EvidenceIDs:        []string{sid},
			ViolationIDs:       []string{sid},
			ViolationDays:      []string{"2026-12-18"},
			ViolationCount:     1,
			ViolationEvents:    []SightingEvent{{ID: sid, Day: "2026-12-18", Quote: "Morning kiln checks are routine.", VerifiedDirect: false}},
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		RecordWithStorePolicy(s, st, ObservationEvent{
			EntryID: "e-stale-q", LedgerRef: "lr-stale-q", Rel: RelViolation, Kind: KindRule, Scope: "global",
			Polarity: PolarityCheck, Text: "Verify kiln airflow vents before starting heating cycle",
			Day: "2026-12-18", Scene: "chats/persona-direct", Quote: corrQuote,
			Source: entry.SrcAssistant, Speaker: "我", Who: entry.WhoSelf, Role: "user",
			Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
		}, asOf, DefaultPolicy())
		if evs := s.Rules["lr-stale-q"].ViolationEvents; len(evs) != 1 || !evs[0].VerifiedDirect || evs[0].Quote != corrQuote {
			t.Fatalf("replay must upgrade stale non-cue quote alongside VerifiedDirect: %+v", evs)
		}

		// Case 3: NormalizeViolations preserves VerifiedDirect and cue-bearing quote across punctuation variants.
		for _, order := range [][]bool{{false, true}, {true, false}} {
			r := &LedgerRule{
				ID: "lr-norm", ViolationIDs: []string{"e-1", "e-2"}, ViolationCount: 2,
				ViolationEvents: []SightingEvent{
					{ID: "e-1", Day: "2026-12-18", Quote: "Use cedar crates not pine", VerifiedDirect: order[0]},
					{ID: "e-2", Day: "2026-12-18", Quote: "Use cedar crates, not pine", VerifiedDirect: order[1]},
				},
			}
			NormalizeViolations(r)
			if len(r.ViolationEvents) != 1 || !r.ViolationEvents[0].VerifiedDirect {
				t.Fatalf("NormalizeViolations order %v lost VerifiedDirect: %+v", order, r.ViolationEvents)
			}
			if !order[0] && !entry.HasDirectCorrectionCue(r.ViolationEvents[0].Quote) {
				t.Fatalf("NormalizeViolations order %v failed to adopt cue-bearing verified quote: %+v", order, r.ViolationEvents)
			}
		}

		// Case 4: MergeRules with MaxStoredSightings (40) unique sightings must not evict VerifiedDirect pre-dedup.
		sCap := NewState()
		keepEvs := make([]SightingEvent, 0, MaxStoredSightings)
		keepEvs = append(keepEvs, SightingEvent{ID: "e-cap-0", Day: "2026-11-01", Quote: corrQuote, VerifiedDirect: true})
		for i := 1; i < MaxStoredSightings; i++ {
			keepEvs = append(keepEvs, SightingEvent{
				ID:    fmt.Sprintf("e-cap-%d", i),
				Day:   "2026-11-02",
				Quote: fmt.Sprintf("Verify kiln sensor reading batch %d before starting", i),
			})
		}
		sCap.Rules["lr-cap-keep"] = &LedgerRule{
			ID: "lr-cap-keep", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Verify kiln airflow vents before starting heating cycle", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-11-01", LastEvidenceAt: "2026-12-18",
			ViolationEvents: keepEvs, ViolationCount: MaxStoredSightings,
		}
		sCap.Rules["lr-cap-drop"] = &LedgerRule{
			ID: "lr-cap-drop", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
			Text: "Verify kiln airflow vents before heating", Status: StatusActive,
			Origin: OriginExtracted, FirstSeen: "2026-11-01", LastEvidenceAt: "2026-11-01",
			ViolationEvents: []SightingEvent{{ID: "e-cap-dup", Day: "2026-11-01", Quote: corrQuote, VerifiedDirect: false}},
			ViolationCount:  1,
		}
		if err := sCap.MergeRules("lr-cap-keep", []string{"lr-cap-drop"}, "", "", "", nil, asOf); err != nil {
			t.Fatalf("MergeRules at cap: %v", err)
		}
		foundVerified := false
		for _, ve := range sCap.Rules["lr-cap-keep"].ViolationEvents {
			if ve.Day == "2026-11-01" && ve.VerifiedDirect {
				foundVerified = true
				break
			}
		}
		if !foundVerified {
			t.Fatalf("MergeRules at MaxStoredSightings evicted VerifiedDirect=true before NormalizeViolations dedup")
		}
	})
}
