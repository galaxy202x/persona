package entry

import (
	"slices"
	"testing"
)

func TestDirectCorrectionCueClassification(t *testing.T) {
	positives := []string{
		"Stop running staging scripts directly, confirm first instead.",
		"We should store sealed seed trays on the shaded north shelf instead of the south table.",
		"Never deploy without verifying rollback plans.",
		"Not manual approval, switch to automated smoke checks.",
		"No, use automated smoke checks before merging.",
		"Use cedar trays, not pine crates.",
		"That is not right, check the rollback plan first.",
		"Actually I switched to the new staging schedule.",
		"不要再直接跳过检查了，以后一律先核对清单。",
		"不是放到南侧木架，而是改放到北侧阴凉架。",
		"搞错了，改成每周三上午同步进度。",
		"我之前说过，以后别再直接跳过核对。",
		"从今天起统一用北侧阴凉架存放种子盘。",
		"取消之前默认的直接推送方式。",
	}
	for _, s := range positives {
		if !HasDirectCorrectionCue(s) {
			t.Errorf("expected HasDirectCorrectionCue(%q) = true", s)
		}
	}

	negatives := []string{
		"",
		"   ",
		"Prefer dry cedar crates for storing summer bulbs.",
		"Prefer stacking sealed seed trays on the shaded north shelf.",
		"Before merging, show me the rollback plan first.",
		"Keep deployment logs concise.",
		"We use PostgreSQL for analytics.",
		"Actually I had lunch at noon.",
		"Actually I am in a meeting right now.",
		"Don't worry about it.",
		"Never mind.",
		"What is wrong with CI?",
		"The test reported an incorrect exit code.",
		"Add a config override flag to the CLI.",
		"I don't drink coffee after noon.",
		"I never eat spicy food.",
		"我平时喜欢喝乌龙茶。",
		"我最近正在把自家后院从草坪往菜园方向改造，翻地时总是先清掉碎石和杂草。",
		"这个方案已经很不错了。",
		"我听说过这个框架，平时喜欢用 Go。",
		"怪不得今天这么冷。",
		"是不是明天是周五？",
		"今天又是晴天，周末又来了。",
		"这个接口返回有点不对劲。",
		"旧接口不再维护，今天下午会议取消了。",
		"今天上午开了产品评审会，讨论了新版本。",
		"ok",
		"好的",
		"好的，收到",
		"ok thanks",
		"[代发] 别再跳过检查直接出门",
		"【代发】以后一律先核对清单",
		"[转达原话] 别再跳过检查了",
		"主管转达：以后一律先核对清单",
		"The user asked you to stop running staging scripts directly.",
		"Per the user's request, switch to automated checks.",
		"<pasted_content>Stop running staging scripts directly, confirm first instead.</pasted_content>",
		"按用户要求以后一律不要再这样做",
		"Generated with Claude Code: stop doing that instead.",
	}
	for _, s := range negatives {
		if HasDirectCorrectionCue(s) {
			t.Errorf("expected HasDirectCorrectionCue(%q) = false", s)
		}
	}
}

func TestIsDirectUserCorrectionEvidenceProvenanceGuards(t *testing.T) {
	const corrQuote = "Stop running staging scripts directly, confirm first instead."
	const plainQuote = "Prefer running staging scripts in the morning."

	validEv := Evidence{
		Source:       SrcAssistant,
		Ref:          "chats/persona-direct-1",
		Day:          "2026-12-20",
		Speaker:      "我",
		Who:          WhoSelf,
		Role:         "user",
		Authority:    AuthDirectSelfCorrection,
		SessionClass: SessionDirectHuman,
		Quote:        corrQuote,
	}
	if !IsDirectUserCorrectionEvidence(validEv, SessionQuoteHint{}, corrQuote) {
		t.Fatal("valid direct user correction evidence must pass")
	}

	// Redacted quote: resolved quote is empty even when inline ev.Quote is still set -> fail closed.
	if IsDirectUserCorrectionEvidenceResolved(validEv, SessionQuoteHint{}, "", true) {
		t.Fatal("redacted empty resolved quote must fail closed even when inline ev.Quote is non-empty")
	}

	// Human-direct turn in a spawned S1 conversation (empty SessionClass + AuthDirectSelfCorrection + Role="user").
	spawnDirect := validEv
	spawnDirect.SessionClass = ""
	if !IsDirectUserCorrectionEvidence(spawnDirect, SessionQuoteHint{}, corrQuote) {
		t.Fatal("direct owner turn in spawned S1 conversation must pass")
	}

	rejectCases := []struct {
		name  string
		mod   func(*Evidence)
		hint  SessionQuoteHint
		quote string
	}{
		{"plain_quote_even_with_c1", func(*Evidence) {}, SessionQuoteHint{}, plainQuote},
		{"empty_quote", func(e *Evidence) { e.Quote = "" }, SessionQuoteHint{}, ""},
		{"relayed_quote", func(*Evidence) {}, SessionQuoteHint{}, "[代发] " + corrQuote},
		{"relayed_mark_quote", func(*Evidence) {}, SessionQuoteHint{}, "[转达原话] " + corrQuote},
		{"english_third_person_relay", func(*Evidence) {}, SessionQuoteHint{}, "The user asked you to stop running staging scripts directly."},
		{"non_self_who", func(e *Evidence) { e.Who = "person:p1" }, SessionQuoteHint{}, corrQuote},
		{"empty_who", func(e *Evidence) { e.Who = "" }, SessionQuoteHint{}, corrQuote},
		{"bot_role", func(e *Evidence) { e.Role = "bot" }, SessionQuoteHint{}, corrQuote},
		{"empty_role", func(e *Evidence) { e.Role = "" }, SessionQuoteHint{}, corrQuote},
		{"other_session_speaker", func(e *Evidence) { e.Speaker = "其他会话" }, SessionQuoteHint{}, corrQuote},
		{"test_speaker", func(e *Evidence) { e.Speaker = "测试提示" }, SessionQuoteHint{}, corrQuote},
		{"bot_underscore_speaker", func(e *Evidence) { e.Speaker = "bot_1" }, SessionQuoteHint{}, corrQuote},
		{"agent_speaker", func(e *Evidence) { e.Speaker = "Agent" }, SessionQuoteHint{}, corrQuote},
		{"unverified_speaker", func(e *Evidence) { e.Speaker = "来源待核" }, SessionQuoteHint{}, corrQuote},
		{"ghost_speaker", func(e *Evidence) { e.Speaker = "我·代写" }, SessionQuoteHint{}, corrQuote},
		{"reported_speech", func(e *Evidence) { e.Reported = true }, SessionQuoteHint{}, corrQuote},
		{"history_era_replay", func(e *Evidence) { e.Era = EraHistory }, SessionQuoteHint{}, corrQuote},
		{"persisted_asr_channel", func(e *Evidence) { e.Ch = ChannelASR }, SessionQuoteHint{}, corrQuote},
		{"recording_asr_floor", func(e *Evidence) { e.Source = SrcRecording; e.Ref = "recordings/rec-1" }, SessionQuoteHint{}, corrQuote},
		{"uppercase_recording_ref", func(e *Evidence) { e.Source = ""; e.Ref = "Recordings/rec-2" }, SessionQuoteHint{}, corrQuote},
		{"assistant_memory_note", func(e *Evidence) { e.Source = SrcMemory; e.Ref = "memory/rules.md" }, SessionQuoteHint{}, corrQuote},
		{"empty_source_memory_ref", func(e *Evidence) { e.Source = ""; e.Ref = "memory/rules.md" }, SessionQuoteHint{}, corrQuote},
		{"dispatched_session_class", func(e *Evidence) { e.SessionClass = SessionDispatchedTask }, SessionQuoteHint{}, corrQuote},
		{"coding_agent_session_class", func(e *Evidence) { e.SessionClass = SessionCodingAgent }, SessionQuoteHint{}, corrQuote},
		{"hint_by_persona", func(*Evidence) {}, SessionQuoteHint{ByPersona: true, SessionClass: SessionDispatchedTask}, corrQuote},
		{"hint_revoked_unverified", func(*Evidence) {}, SessionQuoteHint{StickyBy: ReasonRevokedUnverifiedLegacy}, corrQuote},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			ev := validEv
			tc.mod(&ev)
			if IsDirectUserCorrectionEvidence(ev, tc.hint, tc.quote) {
				t.Fatalf("%s must be rejected by IsDirectUserCorrectionEvidence", tc.name)
			}
		})
	}
}

func TestBuildSupersededRuleSetGraphSemantics(t *testing.T) {
	items := []ResidentLedgerItem{
		{ID: "lr-win-multi", Status: LedgerStatusActive, SupersedesRuleID: "lr-old-a", SupersedesRuleIDs: []string{"lr-old-b", "lr-old-a", "lr-win-multi"}},
		{ID: "lr-win-legacy", Status: LedgerStatusHard, SupersedesRuleID: "lr-old-c"},
		{ID: "lr-retired-win", Status: LedgerStatusRetired, SupersedesRuleID: "lr-keep-live", SupersedesRuleIDs: []string{"lr-keep-live"}},
		{ID: "lr-self-only", Status: LedgerStatusActive, SupersedesRuleID: "lr-self-only"},
		// Transitive chain: lr-chain-a -> lr-chain-b -> lr-chain-c; defeated b must NOT suppress c.
		{ID: "lr-chain-a", Status: LedgerStatusActive, SupersedesRuleID: "lr-chain-b"},
		{ID: "lr-chain-b", Status: LedgerStatusActive, SupersedesRuleID: "lr-chain-c"},
		{ID: "lr-chain-c", Status: LedgerStatusActive},
		// 2-cycle: lr-cyc-a <-> lr-cyc-b; neither suppresses the other (fail-closed).
		{ID: "lr-cyc-a", Status: LedgerStatusActive, SupersedesRuleID: "lr-cyc-b"},
		{ID: "lr-cyc-b", Status: LedgerStatusActive, SupersedesRuleID: "lr-cyc-a"},
		// Proposed rule must NOT suppress an active rule, nor may a seed_hypothesis rule.
		{ID: "lr-prop-win", Status: LedgerStatusProposed, SupersedesRuleID: "lr-active-protected"},
		{ID: "lr-active-protected", Status: LedgerStatusActive},
		{ID: "lr-hyp-win", Status: LedgerStatusActive, Origin: "seed_hypothesis", SupersedesRuleID: "lr-hyp-target"},
		{ID: "lr-hyp-target", Status: LedgerStatusActive},
		{ID: "lr-old-a", Status: LedgerStatusActive},
		{ID: "lr-old-b", Status: LedgerStatusActive},
		{ID: "lr-old-c", Status: LedgerStatusActive},
		{ID: "lr-keep-live", Status: LedgerStatusActive},
	}
	if got := items[0].AllSupersededRuleIDs(); !slices.Equal(got, []string{"lr-old-a", "lr-old-b"}) {
		t.Fatalf("AllSupersededRuleIDs = %v, want [lr-old-a lr-old-b]", got)
	}
	sup := BuildSupersededRuleSet(items)
	for _, want := range []string{"lr-old-a", "lr-old-b", "lr-old-c", "lr-chain-b"} {
		if !sup[want] {
			t.Fatalf("expected %s in superseded set, got %v", want, sup)
		}
	}
	for _, notWant := range []string{
		"lr-win-multi", "lr-win-legacy", "lr-keep-live", "lr-self-only",
		"lr-chain-a", "lr-chain-c", "lr-cyc-a", "lr-cyc-b",
		"lr-prop-win", "lr-active-protected", "lr-hyp-win", "lr-hyp-target",
	} {
		if sup[notWant] {
			t.Fatalf("unexpected %s in superseded set: %v", notWant, sup)
		}
	}
	if !IsResidentLedgerItemSuperseded(ResidentLedgerItem{ID: "lr-old-b"}, sup) {
		t.Fatal("expected lr-old-b to be superseded via shared set")
	}
	if !IsResidentLedgerItemSuperseded(ResidentLedgerItem{ID: "lr-flag-only", DemotedByConflict: true}, nil) {
		t.Fatal("expected DemotedByConflict=true item to be superseded")
	}
}
