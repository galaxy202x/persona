package entry

import "testing"

func TestAllowInScene_FullMatrixAndSameSpaceReadback(t *testing.T) {
	cases := []struct {
		name   string
		tier   PrivacyTier
		origin string
		req    SceneRequest
		want   bool
	}{
		{"unset_always_denied_owner_main", PrivacyUnset, "", SceneRequest{CallerScene: SceneOwnerMain}, false},
		{"unset_always_denied_same_space", PrivacyUnset, "alpha", SceneRequest{CallerScene: SceneWorkSpace, Space: "alpha"}, false},
		{"work_allowed_work_space_ondemand", PrivacyWorkOrGeneral, "", SceneRequest{CallerScene: SceneWorkSpace}, true},
		{"work_allowed_work_space_standing", PrivacyWorkOrGeneral, "", SceneRequest{CallerScene: SceneWorkSpace, Mode: InjectStanding}, true},
		{"life_blocked_other_work_space", PrivacyOwnerLife, "personal-a", SceneRequest{CallerScene: SceneWorkSpace, Space: "work-b"}, false},
		{"life_allowed_same_space_ondemand", PrivacyOwnerLife, "personal-a", SceneRequest{CallerScene: SceneWorkSpace, Space: "personal-a"}, true},
		{"life_allowed_same_space_trimmed_ci", PrivacyOwnerLife, " Personal-A ", SceneRequest{CallerScene: SceneWorkSpace, Space: "personal-a "}, true},
		{"life_blocked_same_space_whitespace", PrivacyOwnerLife, "   ", SceneRequest{CallerScene: SceneWorkSpace, Space: "   "}, false},
		{"life_blocked_same_space_empty", PrivacyOwnerLife, "", SceneRequest{CallerScene: SceneWorkSpace, Space: ""}, false},
		{"life_blocked_same_space_standing", PrivacyOwnerLife, "personal-a", SceneRequest{CallerScene: SceneWorkSpace, Space: "personal-a", Mode: InjectStanding}, false},
		{"health_blocked_same_space_work_scene", PrivacyOwnerHealth, "personal-a", SceneRequest{CallerScene: SceneWorkSpace, Space: "personal-a"}, false},
		{"life_allowed_owner_main_ondemand", PrivacyOwnerLife, "", SceneRequest{CallerScene: SceneOwnerMain}, true},
		{"health_allowed_owner_main_ondemand", PrivacyOwnerHealth, "", SceneRequest{CallerScene: SceneOwnerMain}, true},
		{"work_allowed_owner_main_standing", PrivacyWorkOrGeneral, "", SceneRequest{CallerScene: SceneOwnerMain, Mode: InjectStanding}, true},
		{"work_allowed_owner_leader_standing", PrivacyWorkOrGeneral, "", SceneRequest{CallerScene: SceneOwnerLeader, Mode: InjectStanding}, true},
		{"work_allowed_owner_private_standing", PrivacyWorkOrGeneral, "", SceneRequest{CallerScene: SceneOwnerPrivateSpace, Mode: InjectStanding}, true},
		{"work_allowed_handoff_standing", PrivacyWorkOrGeneral, "", SceneRequest{CallerScene: SceneDevAgentHandoff, Mode: InjectStanding}, true},
		{"life_blocked_owner_main_standing", PrivacyOwnerLife, "", SceneRequest{CallerScene: SceneOwnerMain, Mode: InjectStanding}, false},
		{"health_blocked_owner_main_standing", PrivacyOwnerHealth, "", SceneRequest{CallerScene: SceneOwnerMain, Mode: InjectStanding}, false},
		{"life_allowed_owner_private_space", PrivacyOwnerLife, "", SceneRequest{CallerScene: SceneOwnerPrivateSpace, Space: "life-space"}, true},
		{"health_blocked_life_private_space", PrivacyOwnerHealth, "", SceneRequest{CallerScene: SceneOwnerPrivateSpace, Space: "life-space", Domain: Life}, false},
		{"health_allowed_health_private_space", PrivacyOwnerHealth, "", SceneRequest{CallerScene: SceneOwnerPrivateSpace, Space: "health", Domain: Health}, true},
		{"life_blocked_outward", PrivacyOwnerLife, "alpha", SceneRequest{CallerScene: SceneOutward, Space: "alpha"}, false},
		{"work_blocked_outward_standing", PrivacyWorkOrGeneral, "", SceneRequest{CallerScene: SceneOutward, Mode: InjectStanding}, false},
		{"work_blocked_lockscreen_standing", PrivacyWorkOrGeneral, "", SceneRequest{CallerScene: SceneLockscreenPush, Mode: InjectStanding}, false},
		{"life_blocked_handoff", PrivacyOwnerLife, "alpha", SceneRequest{CallerScene: SceneDevAgentHandoff, Space: "alpha"}, false},
		{"life_blocked_lockscreen", PrivacyOwnerLife, "alpha", SceneRequest{CallerScene: SceneLockscreenPush, Space: "alpha"}, false},
		// MF-5: empty and unknown CallerScene fail closed for BOTH on-demand and standing, even for work_or_general.
		{"work_blocked_empty_scene_ondemand", PrivacyWorkOrGeneral, "alpha", SceneRequest{CallerScene: "", Space: "alpha"}, false},
		{"work_blocked_empty_scene_standing", PrivacyWorkOrGeneral, "alpha", SceneRequest{CallerScene: "", Space: "alpha", Mode: InjectStanding}, false},
		{"work_blocked_unknown_scene_ondemand", PrivacyWorkOrGeneral, "alpha", SceneRequest{CallerScene: "custom_unknown", Space: "alpha"}, false},
		{"work_blocked_unknown_scene_standing", PrivacyWorkOrGeneral, "alpha", SceneRequest{CallerScene: "custom_unknown", Space: "alpha", Mode: InjectStanding}, false},
		{"life_blocked_empty_scene", PrivacyOwnerLife, "alpha", SceneRequest{CallerScene: "", Space: "alpha"}, false},
		{"health_blocked_third_party_life_only", PrivacyOwnerHealth, "", SceneRequest{CallerScene: SceneThirdPartyExt, AuthorizedTiers: []string{"life"}}, false},
		{"life_allowed_third_party_life_only", PrivacyOwnerLife, "", SceneRequest{CallerScene: SceneThirdPartyExt, AuthorizedTiers: []string{"life"}}, true},
		{"health_allowed_third_party_health", PrivacyOwnerHealth, "", SceneRequest{CallerScene: SceneThirdPartyExt, AuthorizedTiers: []string{"health"}}, true},
		{"standing_blocked_third_party", PrivacyWorkOrGeneral, "", SceneRequest{CallerScene: SceneThirdPartyExt, Mode: InjectStanding}, false},
	}
	for _, tc := range cases {
		if got := AllowInScene(tc.tier, tc.origin, tc.req); got != tc.want {
			t.Errorf("%s: AllowInScene(%q, %q, %+v) = %v, want %v", tc.name, tc.tier, tc.origin, tc.req, got, tc.want)
		}
	}
}

func TestClassifyEntryOwn_StrictHealthGuardrailSensitiveCatsRemovedAndHints(t *testing.T) {
	explicit := map[string]string{" Life-Space ": "personal", "WORK-TEAM": Work}

	// MF-4: IsHealthTag uses recall_index.go stem substring match.
	for _, tag := range []string{"health", "mental_health", "medical_history", "clinical_note", "symptom_log", "diagnosis_v2", "健康档案", "医疗记录"} {
		if !IsHealthTag(tag) {
			t.Errorf("IsHealthTag(%q) = false, want true", tag)
		}
	}
	for _, tag := range []string{"", "work", "finance", "sleep", "body"} {
		if IsHealthTag(tag) {
			t.Errorf("IsHealthTag(%q) = true, want false", tag)
		}
	}

	// Strict health: even facet=tools with model-tagged health or legacy health text must be health.
	toolsHealthCat := &Entry{
		ID: "t-1", Facet: Tools, Domain: Work,
		Categories: []Category{{Name: CatHealth, By: ByModel}},
		Text:       "sync pipeline retries on timeout",
	}
	if got, _ := ClassifyEntryOwn(toolsHealthCat, 1, explicit); got != PrivacyOwnerHealth {
		t.Fatalf("tools model health category = %q, want %q", got, PrivacyOwnerHealth)
	}
	// MF-4: GuardrailExempt NEVER exempts a health category (even ByModel).
	exemptHealthCat := &Entry{
		ID: "t-exempt-h", Facet: Interaction, Domain: Work, GuardrailExempt: true,
		Categories: []Category{{Name: CatHealth, By: ByModel}},
		Text:       "keep replies concise",
	}
	if got, _ := ClassifyEntryOwn(exemptHealthCat, 1, explicit); got != PrivacyOwnerHealth {
		t.Fatalf("guardrail-exempt health category = %q, want %q", got, PrivacyOwnerHealth)
	}
	// MF-4: GuardrailExempt with concrete private disclosure must NOT exempt legacy health text or life category.
	exemptConcrete := &Entry{
		ID: "t-exempt-concrete", Facet: Interaction, Domain: Work, GuardrailExempt: true,
		Categories: []Category{{Name: CatFinance, By: ByModel}},
		Text:       "after medication prescription and salary review, be concise",
	}
	if got, _ := ClassifyEntryOwn(exemptConcrete, 0, explicit); got != PrivacyOwnerHealth {
		t.Fatalf("guardrail-exempt with concrete private text (v0) = %q, want %q", got, PrivacyOwnerHealth)
	}
	if got, _ := ClassifyEntryOwn(exemptConcrete, 1, explicit); got != PrivacyOwnerLife {
		t.Fatalf("guardrail-exempt with concrete private text (v1) = %q, want %q", got, PrivacyOwnerLife)
	}

	// Missing test #7: Entry.Sensitive single-field fallback (Categories empty).
	sensitiveOnlyLife := &Entry{ID: "s-life", Facet: World, Domain: Work, Sensitive: CatFinance, Text: "budget tracking"}
	if got, _ := ClassifyEntryOwn(sensitiveOnlyLife, 1, explicit); got != PrivacyOwnerLife {
		t.Fatalf("Sensitive=finance only = %q, want %q", got, PrivacyOwnerLife)
	}
	sensitiveOnlyHealth := &Entry{ID: "s-health", Facet: World, Domain: Work, Sensitive: CatHealth, Text: "routine log"}
	if got, _ := ClassifyEntryOwn(sensitiveOnlyHealth, 1, explicit); got != PrivacyOwnerHealth {
		t.Fatalf("Sensitive=health only = %q, want %q", got, PrivacyOwnerHealth)
	}

	// Missing test #8: Entry.CatsRemoved prevents false blocking (even for health/finance).
	removedCat := &Entry{
		ID: "r-cat", Facet: World, Domain: Work,
		Categories:  []Category{{Name: CatHealth, By: ByModel}, {Name: CatFinance, By: ByModel}},
		Sensitive:   CatFinance,
		CatsRemoved: []string{CatHealth, CatFinance},
		Text:        "api quota tracking",
	}
	if got, _ := ClassifyEntryOwn(removedCat, 1, explicit); got != PrivacyWorkOrGeneral {
		t.Fatalf("CatsRemoved should clear false categories: got %q, want %q", got, PrivacyWorkOrGeneral)
	}

	// MF-7: SealFullTextPrivacyHints preserves full-text classification after slim stripping, and Clear resets it.
	slimEntry := &Entry{
		ID: "slim-1", Facet: Tools, Domain: Work,
		Text: "resting heart rate sensor batch fails on rate limit",
	}
	slimEntry.SealFullTextPrivacyHints()
	slimEntry.Text = "" // simulate slim stripping
	if got, _ := ClassifyEntryOwn(slimEntry, 0, explicit); got != PrivacyOwnerHealth {
		t.Fatalf("slimmed entry with sealed legacy health hint (v0) = %q, want %q", got, PrivacyOwnerHealth)
	}
	if got, _ := ClassifyEntryOwn(slimEntry, 1, explicit); got != PrivacyWorkOrGeneral {
		t.Fatalf("slimmed entry with sealed hint (v1) = %q, want %q", got, PrivacyWorkOrGeneral)
	}
	slimEntry.ClearFullTextPrivacyHints()
	if got, _ := ClassifyEntryOwn(slimEntry, 0, explicit); got != PrivacyWorkOrGeneral {
		t.Fatalf("after ClearFullTextPrivacyHints on empty text (v0) = %q, want %q", got, PrivacyWorkOrGeneral)
	}

	slimExempt := &Entry{
		ID: "slim-2", Facet: Interaction, Domain: Work, GuardrailExempt: true,
		Categories: []Category{{Name: CatFinance, By: ByModel}},
		Text:       "my salary mortgage figure should stay private",
	}
	slimExempt.SealFullTextPrivacyHints()
	slimExempt.Text = "" // simulate slim stripping
	if got, _ := ClassifyEntryOwn(slimExempt, 1, explicit); got != PrivacyOwnerLife {
		t.Fatalf("slimmed guardrail-exempt entry with concrete private hint = %q, want %q", got, PrivacyOwnerLife)
	}

	// R2-MF-2: ActEdit (e.User.Text / e.Shown()) must be scanned alongside original e.Text; editing back keeps stricter tier.
	editedToHealth := &Entry{
		ID: "edit-1", Facet: World, Domain: Work, Text: "daily checklist",
		User: &UserEdit{Text: "每天早上记录静息心率和血压"},
	}
	if got, _ := ClassifyEntryOwn(editedToHealth, 0, nil); got != PrivacyOwnerHealth {
		t.Fatalf("R2-MF-2 editedToHealth (unsealed) = %q, want %q", got, PrivacyOwnerHealth)
	}
	editedToHealth.SealFullTextPrivacyHints()
	editedToHealth.Text, editedToHealth.User.Text = "", ""
	if got, _ := ClassifyEntryOwn(editedToHealth, 0, nil); got != PrivacyOwnerHealth {
		t.Fatalf("R2-MF-2 editedToHealth (sealed+slimmed) = %q, want %q", got, PrivacyOwnerHealth)
	}
	editedBackToPlain := &Entry{
		ID: "edit-2", Facet: World, Domain: Work, Text: "每天早上记录静息心率和血压",
		User: &UserEdit{Text: "ordinary sprint checklist"},
	}
	if got, _ := ClassifyEntryOwn(editedBackToPlain, 0, nil); got != PrivacyOwnerHealth {
		t.Fatalf("R2-MF-2 editedBackToPlain (stricter of orig/shown) = %q, want %q", got, PrivacyOwnerHealth)
	}
	editedBackToPlain.SealFullTextPrivacyHints()
	editedBackToPlain.Text, editedBackToPlain.User.Text = "", ""
	if got, _ := ClassifyEntryOwn(editedBackToPlain, 0, nil); got != PrivacyOwnerHealth {
		t.Fatalf("R2-MF-2 editedBackToPlain (sealed+slimmed) = %q, want %q", got, PrivacyOwnerHealth)
	}

	// L6: domain=life/health with empty categories + mixed-case/whitespace explicit space map (bug #1).
	if got, _ := ClassifyEntryOwn(&Entry{ID: "w-l6-1", Facet: World, Domain: Life, Text: "personal errands"}, 1, explicit); got != PrivacyOwnerLife {
		t.Fatalf("L6 domain=life empty cats = %q, want %q", got, PrivacyOwnerLife)
	}
	if got, _ := ClassifyEntryOwn(&Entry{ID: "w-l6-2", Facet: World, Domain: Health, Text: "annual checkup"}, 1, explicit); got != PrivacyOwnerHealth {
		t.Fatalf("L6 domain=health empty cats = %q, want %q", got, PrivacyOwnerHealth)
	}
	if got, _ := ClassifyEntryOwn(&Entry{ID: "w-sp-1", Facet: World, Domain: Life, OriginSpace: "work-team", Text: "family note"}, 1, explicit); got != PrivacyOwnerLife {
		t.Fatalf("explicit work space must not override domain=life: got %q", got)
	}
	if got, _ := ClassifyEntryOwn(&Entry{ID: "w-sp-2", Facet: World, Domain: Work, OriginSpace: "life-space", Text: "shopping note"}, 1, explicit); got != PrivacyOwnerLife {
		t.Fatalf("mixed-case explicit life space must elevate work entry: got %q", got)
	}
	if got, _ := ClassifyEntryOwn(&Entry{ID: "w-sp-3", Facet: World, Domain: Work, OriginSpace: "health", Text: "routine note"}, 1, nil); got != PrivacyOwnerHealth {
		t.Fatalf("built-in health space must yield health: got %q", got)
	}
	if got, _ := ClassifyEntryOwn(&Entry{ID: "w-sp-4", Facet: World, Domain: Work, OriginSpace: "personal-custom", Text: "build script"}, 1, explicit); got != PrivacyWorkOrGeneral {
		t.Fatalf("unset space without explicit domain should not guess from slug: got %q", got)
	}
}

func TestResolveDerivedTier_ThreeSources_L2_L5_O4_O5(t *testing.T) {
	type entryRec struct {
		tier PrivacyTier
		kind SourceKind
	}
	recs := map[string]entryRec{
		"e-work":        {PrivacyWorkOrGeneral, SourceNormal},
		"e-life":        {PrivacyOwnerLife, SourceNormal},
		"e-health":      {PrivacyOwnerHealth, SourceNormal},
		"e-tomb-work":   {PrivacyWorkOrGeneral, SourceTombstone},
		"e-tomb-health": {PrivacyOwnerHealth, SourceTombstone},
	}
	lookup := func(id string) (PrivacyTier, SourceKind) {
		if r, ok := recs[id]; ok {
			return r.tier, r.kind
		}
		return PrivacyUnset, SourceMissing
	}

	// L2: rule with mixed work+health MUST be health; mixed work+life stays work.
	if got, _, _ := ResolveDerivedTier(PrivacyWorkOrGeneral, "work", DerivedRuleAuto, []string{"e-work", "e-health"}, "", "", lookup, nil); got != PrivacyOwnerHealth {
		t.Fatalf("L2 mixed work+health rule = %q, want %q", got, PrivacyOwnerHealth)
	}
	if got, reason, _ := ResolveDerivedTier(PrivacyWorkOrGeneral, "work", DerivedRuleAuto, []string{"e-work", "e-life"}, "", "", lookup, nil); got != PrivacyWorkOrGeneral || reason != "rule_mixed_work_life" {
		t.Fatalf("L2 mixed work+life rule = (%q, %q), want (work_or_general, rule_mixed_work_life)", got, reason)
	}

	// MF-3: tombstone health STILL raises to health; tombstone work cannot prove work alone, but does not block normal work.
	if got, _, _ := ResolveDerivedTier(PrivacyWorkOrGeneral, "work", DerivedRuleAuto, []string{"e-work", "e-tomb-health"}, "", "", lookup, nil); got != PrivacyOwnerHealth {
		t.Fatalf("tombstone health backing = %q, want %q", got, PrivacyOwnerHealth)
	}
	if got, _, _ := ResolveDerivedTier(PrivacyWorkOrGeneral, "work", DerivedRuleAuto, []string{"e-tomb-work"}, "", "", lookup, nil); got != PrivacyOwnerLife {
		t.Fatalf("tombstone-only work backing = %q, want %q", got, PrivacyOwnerLife)
	}
	if got, _, _ := ResolveDerivedTier(PrivacyWorkOrGeneral, "work", DerivedRuleAuto, []string{"e-tomb-work", "e-work"}, "", "", lookup, nil); got != PrivacyWorkOrGeneral {
		t.Fatalf("tombstone work + normal work backing = %q, want %q", got, PrivacyWorkOrGeneral)
	}
	// MF-3: missing LedgerRef fails closed to owner_life even when other evidence is work.
	if got, reason, _ := ResolveDerivedTier(PrivacyWorkOrGeneral, "work", DerivedStrict, []string{"e-work"}, "cl-1", "missing-rule", lookup, func(string) (PrivacyTier, SourceKind) {
		return PrivacyUnset, SourceMissing
	}); got != PrivacyOwnerLife || reason != "backing:unknown" {
		t.Fatalf("missing LedgerRef = (%q, %q), want (owner_life, backing:unknown)", got, reason)
	}

	// O4: unbacked user-owned rule falls back to own tier; unbacked auto rule fails closed to life; syn: ignored.
	if got, _, _ := ResolveDerivedTier(PrivacyWorkOrGeneral, "work", DerivedRuleUserOwned, []string{"syn:seed-1"}, "", "", lookup, nil); got != PrivacyWorkOrGeneral {
		t.Fatalf("O4 unbacked user-owned rule = %q, want %q", got, PrivacyWorkOrGeneral)
	}
	if got, _, _ := ResolveDerivedTier(PrivacyOwnerLife, "cat:finance", DerivedRuleUserOwned, nil, "", "", lookup, nil); got != PrivacyOwnerLife {
		t.Fatalf("O4 unbacked user-owned life rule = %q, want %q", got, PrivacyOwnerLife)
	}
	if got, _, _ := ResolveDerivedTier(PrivacyWorkOrGeneral, "work", DerivedRuleAuto, []string{"syn:auto-1"}, "", "", lookup, nil); got != PrivacyOwnerLife {
		t.Fatalf("O4 unbacked auto rule = %q, want %q", got, PrivacyOwnerLife)
	}

	// L5: portrait non_work_interests dimension always classifies as owner_life.
	if got, _ := ClassifyOwnMeta("", PortraitDimNonWorkInterests, "", nil, nil, false, 1, "weekend photography"); got != PrivacyOwnerLife {
		t.Fatalf("L5 non_work_interests = %q, want %q", got, PrivacyOwnerLife)
	}

	// O5: colleague work fact stays work while private evaluation is life/health; unbackedFact fails closed to life.
	factTier, privTier := ClassifyPersonExportTiers([]string{"e-work"}, []string{"e-life", "e-health"}, false, lookup)
	if factTier != PrivacyWorkOrGeneral || privTier != PrivacyOwnerHealth {
		t.Fatalf("O5 person export tiers = (%q, %q), want (work_or_general, owner_health)", factTier, privTier)
	}
	unbackedFactTier, _ := ClassifyPersonExportTiers([]string{"e-work"}, nil, true, lookup)
	if unbackedFactTier != PrivacyOwnerLife {
		t.Fatalf("unbackedFact=true FactPrivacyTier = %q, want %q", unbackedFactTier, PrivacyOwnerLife)
	}

	// §1.5 fail-closed: nil lookup must never return work_or_general (even for user-owned rules or empty factIDs).
	for _, mode := range []DerivedMode{DerivedStrict, DerivedWorkMethod, DerivedRuleAuto, DerivedRuleUserOwned} {
		if got, reason, _ := ResolveDerivedTier(PrivacyWorkOrGeneral, "work", mode, []string{"e-work"}, "", "", nil, nil); got != PrivacyOwnerLife || reason != "index_unavailable" {
			t.Fatalf("nil lookup mode=%d = (%q, %q), want (owner_life, index_unavailable)", mode, got, reason)
		}
		if got, _, _ := ResolveDerivedTier(PrivacyOwnerHealth, "cat:health", mode, nil, "", "", nil, nil); got != PrivacyOwnerHealth {
			t.Fatalf("nil lookup own-health mode=%d = %q, want owner_health", mode, got)
		}
	}
	if got, _, _ := ResolveDerivedTier(PrivacyWorkOrGeneral, "work", DerivedStrict, nil, "cl-1", "lr-h", nil, func(string) (PrivacyTier, SourceKind) {
		return PrivacyOwnerHealth, SourceNormal
	}); got != PrivacyOwnerHealth {
		t.Fatalf("nil lookup with own-health LedgerRef = %q, want owner_health", got)
	}
	if ft, pt := ClassifyPersonExportTiers(nil, nil, false, nil); ft != PrivacyOwnerLife || pt != PrivacyOwnerLife {
		t.Fatalf("ClassifyPersonExportTiers(nil lookup) = (%q, %q), want (owner_life, owner_life)", ft, pt)
	}
}
