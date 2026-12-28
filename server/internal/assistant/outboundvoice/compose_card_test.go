package outboundvoice

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func TestAttachComposeCardAnnotationsAndTelemetryPurity(t *testing.T) {
	rawTelemetry := &proto.VoiceLintReport{
		Lang: proto.VoiceLintLangZh,
		SoftHints: []proto.VoiceLintSoftHint{
			{Code: proto.VoiceLintSoftHintCodeEMOJI, Msg: "existing hint"},
		},
	}
	baseSummary := FormatOutboundSendSummary(
		i18n.ZhHans, "larkcli", "架构评审群 (oc_group_1)", "群聊「架构评审群」", "本人（lark-cli）",
		"", false, "", nil, nil,
		outboundtext.Message{EditableText: "已整理回填方案，请查看。"},
	)

	// 1. Composed + changed + missingDecisionAsk + dialectResidual attaches collapsed Original Draft
	// (<= 600 runes), non-blocking SoftHints with valid closed enum codes, inline hints ABOVE body,
	// and NEVER mutates rawTelemetry.
	longBaseline := "原始草稿：" + strings.Repeat("钳零收", 260)
	wireOut, summaryOut := AttachComposeCardAnnotations(
		i18n.ZhHans, rawTelemetry, baseSummary,
		true, "已整理回填方案，请查看。", longBaseline,
		true, true,
	)
	if len(rawTelemetry.SoftHints) != 1 {
		t.Fatalf("AttachComposeCardAnnotations mutated caller report (TelemetryLintReport purity violated): %+v", rawTelemetry.SoftHints)
	}
	if wireOut == nil || len(wireOut.HardBlocks) != 0 {
		t.Fatalf("annotations must remain strictly non-blocking (0 hard blocks): %+v", wireOut)
	}
	var sawOrig, sawMissing, sawDialect bool
	for _, h := range wireOut.SoftHints {
		if !h.Code.Valid() {
			t.Fatalf("soft hint used invalid non-closed wire code %q", h.Code)
		}
		switch {
		case strings.HasPrefix(h.Msg, "原始草稿："):
			sawOrig = true
			if utf8.RuneCountInString(h.Msg) > 610 {
				t.Fatalf("original draft hint exceeded clipped bound: %d runes", utf8.RuneCountInString(h.Msg))
			}
		case h.Msg == "未说明需要对方判断什么" && h.Code == proto.VoiceLintSoftHintCodeNOTIFYASKTAIL:
			sawMissing = true
		case h.Msg == "包含内部简称，对方可能不易理解" && h.Code == proto.VoiceLintSoftHintCodeZHMSGCLICHE:
			sawDialect = true
		}
	}
	if !sawOrig || !sawMissing || !sawDialect {
		t.Fatalf("missing expected soft hints (orig=%v missing=%v dialect=%v): %+v", sawOrig, sawMissing, sawDialect, wireOut.SoftHints)
	}
	missingIdx := strings.Index(summaryOut, "未说明需要对方判断什么")
	dialectIdx := strings.Index(summaryOut, "包含内部简称，对方可能不易理解")
	bodyIdx := strings.Index(summaryOut, "正文：\n")
	if missingIdx < 0 || dialectIdx < 0 || bodyIdx < 0 || missingIdx >= bodyIdx || dialectIdx >= bodyIdx {
		t.Fatalf("inline hints must appear above message body:\n%s", summaryOut)
	}

	// 2. Baseline fallback (!composed) or unchanged text MUST NOT attach Original Draft,
	// but MUST still attach non-blocking group-review missing-decision hint, and English
	// dialectResidual MUST use EN_MSG_FILLER (not ZH_MSG_CLICHE).
	wireFB, summaryFB := AttachComposeCardAnnotations(
		i18n.En, nil, baseSummary,
		false, "same text", "same text",
		true, true,
	)
	if wireFB == nil || len(wireFB.SoftHints) != 2 ||
		wireFB.SoftHints[0].Code != proto.VoiceLintSoftHintCodeNOTIFYASKTAIL ||
		wireFB.SoftHints[1].Code != proto.VoiceLintSoftHintCodeENMSGFILLER {
		t.Fatalf("unexpected English baseline fallback wire report: %+v", wireFB)
	}
	if strings.Contains(wireFB.SoftHints[0].Msg, "Original draft:") {
		t.Fatalf("Original draft must not appear when not composed: %+v", wireFB.SoftHints)
	}
	if !strings.Contains(summaryFB, "What decision or judgment is needed from recipients is not stated") {
		t.Fatalf("English missing-decision inline hint missing from summary:\n%s", summaryFB)
	}

	// Verify strings.Index places inline hint before the FIRST send_body marker even when body quotes it.
	quotedSummary := "目标：群聊\n\n正文：\n引用旧消息\n\n正文：\n旧内容"
	_, quotedOut := AttachComposeCardAnnotations(i18n.ZhHans, nil, quotedSummary, false, "旧内容", "旧内容", true, false)
	firstBody := strings.Index(quotedOut, "\n\n正文：\n")
	hintPos := strings.Index(quotedOut, "未说明需要对方判断什么")
	if hintPos < 0 || firstBody < 0 || hintPos >= firstBody {
		t.Fatalf("inline hint must appear before the FIRST body marker:\n%s", quotedOut)
	}

	// 3. Japanese locale and Inbox note clipping <= 600 runes.
	longNote := strings.Repeat("メモ", 350)
	inboxWire, inboxNote := AttachComposeInboxAnnotations(
		i18n.Ja, nil, longNote,
		true, "改訂後の返信です。", "元の返信です。",
		true, true,
	)
	if inboxWire == nil || len(inboxWire.SoftHints) != 3 {
		t.Fatalf("expected 3 Japanese inbox soft hints, got %+v", inboxWire)
	}
	if utf8.RuneCountInString(inboxNote) > composeInboxNoteMaxRunes {
		t.Fatalf("inbox note exceeded 600 runes: %d", utf8.RuneCountInString(inboxNote))
	}
	if !strings.Contains(inboxNote, "相手に判断してほしい内容が明記されていません") {
		t.Fatalf("Japanese missing-decision hint missing from inbox note: %s", inboxNote)
	}
}

func TestApplyComposedMessageSendTextPreservesMentionsAndFailsOpen(t *testing.T) {
	mentions := []outboundtext.Mention{{UserID: "ou_example_alice", Name: "Alice"}}
	prepared, err := outboundtext.Prepare("@Alice 这里走了钳零收。", mentions)
	if err != nil {
		t.Fatal(err)
	}

	// Valid composed text retaining @Alice updates EditableText and WireText with exact <at> tag.
	updated, wire, ok := ApplyComposedMessageSendText(prepared, mentions, "@Alice 当配额为负值时会按 0 封顶并提前返回。")
	if !ok {
		t.Fatal("expected valid composed text with surviving mention to succeed")
	}
	if !strings.Contains(wire, `<at user_id="ou_example_alice">Alice</at>`) {
		t.Fatalf("composed wire text lost <at> binding: %q", wire)
	}
	if updated.EditableText != "@Alice 当配额为负值时会按 0 封顶并提前返回。" {
		t.Fatalf("unexpected editable text: %q", updated.EditableText)
	}
	// Simulate durable restart recovery: re-preparing from wire + mentions must match 1:1!
	reloaded, err := outboundtext.Prepare(wire, mentions)
	if err != nil || reloaded.EditableText != updated.EditableText || reloaded.WireText != updated.WireText {
		t.Fatalf("durable reload mismatch: reloaded=%+v err=%v", reloaded, err)
	}

	// Dropping @Alice fails open back to baseline!
	if _, _, ok := ApplyComposedMessageSendText(prepared, mentions, "当配额为负值时会按 0 封顶并提前返回。"); ok {
		t.Fatal("dropping an authorized mention must fail open to baseline")
	}

	// Oversized wire text fails open back to baseline!
	oversize := "@Alice " + strings.Repeat("a", outboundtext.MaxMessageBytes)
	if _, _, ok := ApplyComposedMessageSendText(prepared, mentions, oversize); ok {
		t.Fatal("oversized composed text must fail open to baseline")
	}

	// Mention substitution attack: swapping 123456/Alice with raw <at user_id="ou_evil">Evil</at>
	// (same mention count = 1!) MUST fail open back to baseline!
	numMentions := []outboundtext.Mention{{UserID: "123456", Name: "Alice"}}
	numPrep, err := outboundtext.Prepare("@Alice 请确认方案。", numMentions)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := ApplyComposedMessageSendText(numPrep, numMentions, `<at user_id="ou_evil">Evil</at> 请确认方案。`); ok {
		t.Fatal("raw <at> substitution attack with same mention count must fail open to baseline")
	}
	if _, _, ok := ApplyComposedMessageSendText(numPrep, numMentions, `@Alice <at user_id="ou_evil">Evil</at> 请确认方案。`); ok {
		t.Fatal("appending unauthorized raw <at> alongside original mention must fail open to baseline")
	}

	// Inbox mention validation also rejects raw <at> tags and identity mismatches.
	inboxMentions := []connectorwire.InboxMention{{ID: "ou_alice", Name: "Alice"}}
	if _, ok := ApplyComposedInboxMentions(`<at user_id="ou_evil">Evil</at> 好的`, inboxMentions); ok {
		t.Fatal("ApplyComposedInboxMentions must reject raw <at> markup")
	}
	if norm, ok := ApplyComposedInboxMentions("@Alice 好的，已处理。", inboxMentions); !ok || len(norm) != 1 || norm[0].ID != "ou_alice" {
		t.Fatalf("ApplyComposedInboxMentions valid case = (%+v, %v)", norm, ok)
	}
}

func TestValidateMessageSendPurpose(t *testing.T) {
	if p, err := ValidateMessageSendPurpose(""); err != nil || p.Valid() {
		t.Fatalf("empty purpose = (%v, %v), want invalid/nil", p, err)
	}
	if p, err := ValidateMessageSendPurpose("review"); err != nil || p != visiblewrite.PurposeReview {
		t.Fatalf("review purpose = (%v, %v), want PurposeReview", p, err)
	}
	if p, err := ValidateMessageSendPurpose("signoff"); err != nil || p != visiblewrite.PurposeSignoff {
		t.Fatalf("signoff purpose = (%v, %v), want PurposeSignoff", p, err)
	}
	if _, err := ValidateMessageSendPurpose("proposal_review"); err == nil {
		t.Fatal("expected doc-only proposal_review purpose to fail IM message_send validation")
	}
	if _, err := ValidateMessageSendPurpose("unknown_purpose"); err == nil {
		t.Fatal("expected invalid purpose to fail validation")
	}
}

func TestPrependSummaryHintPlacesHintAboveBodyIdempotently(t *testing.T) {
	hint := i18n.T(i18n.En, "assistant-outbound.doc_stale_local_hint")
	body := i18n.T(i18n.En, "assistant-outbound.send_body", i18n.Args{"text": "Check https://team.feishu.cn/docx/doxcn1"})
	summary := "Send this message?\n\n" + body
	got := PrependSummaryHint(i18n.En, summary, hint)
	if !strings.Contains(got, hint+"\n\n"+body) {
		t.Fatalf("expected hint directly above send_body, got:\n%s", got)
	}
	if again := PrependSummaryHint(i18n.En, got, hint); again != got {
		t.Fatalf("PrependSummaryHint was not idempotent:\n%s", again)
	}
}

func TestBuildMessageSendCardArtifactsFreezesComposedPayloadWithoutMutatingTelemetry(t *testing.T) {
	prepared, err := outboundtext.Prepare("已整理方案，请看下是否按选项 A 落地？", nil)
	if err != nil {
		t.Fatal(err)
	}
	prepOpts := []assistantwire.InboxOutboundOption{
		{
			Key:            proto.SenderKey("larkcli:user"),
			Connector:      "larkcli",
			OptionKey:      "user",
			Identity:       connectorwire.OutboundIdentityUser,
			DispatchTarget: "oc_group_review",
			ChatScope:      connectorwire.OutboundChatScopeGroup,
		},
	}
	protoOpts := ToProtoSenderOptions(prepOpts, outboundtext.SanitizeDisplay)
	wireReport, rawReport, draftSHA, summary, envPrep, approvedOpts, composeAnnotated := BuildMessageSendCardArtifacts(
		i18n.ZhHans, proto.OutboundVoiceGateModeAdvisory,
		"larkcli", "oc_group_review", "架构评审群", "", false, "",
		"", "user", proto.SenderKey("larkcli:user"),
		prepOpts, protoOpts, prepared, "", "ask", false, false, nil,
		true, "方案写完了看下", true, false,
	)
	if !composeAnnotated {
		t.Fatal("expected composeAnnotated=true when compose annotations were attached")
	}
	if draftSHA == "" || envPrep.DraftPayloadHash() == "" {
		t.Fatalf("expected non-empty draftSHA and frozen draft payload hash")
	}
	if len(approvedOpts) != 1 || approvedOpts[0].hash == "" || approvedOpts[0].sendText != prepared.WireText {
		t.Fatalf("expected 1 frozen option payload bound to composed text, got %+v", approvedOpts)
	}
	if wireReport == nil || len(wireReport.SoftHints) < 2 {
		t.Fatalf("expected wire report to include original draft & missing decision hints, got %+v", wireReport)
	}
	if rawReport != nil {
		for _, h := range rawReport.SoftHints {
			if strings.Contains(h.Msg, "原始草稿：") || strings.Contains(h.Msg, "未说明需要对方判断什么") {
				t.Fatalf("raw TelemetryLintReport must never contain compose card annotations: %+v", rawReport.SoftHints)
			}
		}
	}
	if !strings.Contains(summary, "未说明需要对方判断什么") || !strings.Contains(summary, prepared.EditableText) {
		t.Fatalf("expected summary to contain inline hint and composed body:\n%s", summary)
	}

	// TelemetryLintReportForCard MUST NEVER leak UI-only compose annotations into sent_as_user.lint_hits
	// in either voice_gate=off or clean advisory mode when rawReport == nil!
	for _, mode := range []proto.OutboundVoiceGateMode{proto.OutboundVoiceGateModeOff, proto.OutboundVoiceGateModeAdvisory} {
		w, r, _, _, _, _, annotated := BuildMessageSendCardArtifacts(
			i18n.ZhHans, mode,
			"larkcli", "oc_group_review", "架构评审群", "", false, "",
			"", "user", proto.SenderKey("larkcli:user"),
			prepOpts, protoOpts, prepared, "", "ask", false, false, nil,
			true, "方案写完了看下", true, false,
		)
		if !annotated || w == nil || len(w.SoftHints) == 0 {
			t.Fatalf("mode=%s expected compose-annotated wire report, got annotated=%v wire=%+v", mode, annotated, w)
		}
		if r != nil {
			t.Fatalf("mode=%s clean composed draft expected nil rawReport, got %+v", mode, r)
		}
		if tel := TelemetryLintReportForCard(r, w, annotated); tel != nil {
			t.Fatalf("mode=%s TelemetryLintReportForCard leaked UI compose annotations into telemetry: %+v", mode, tel)
		}
	}
	// Legacy cards without composeAnnotated still fall back from nil raw to wireReport.
	legacyWire := &proto.VoiceLintReport{
		Lang:      proto.VoiceLintLangZh,
		SoftHints: []proto.VoiceLintSoftHint{{Code: proto.VoiceLintSoftHintCodeEMOJI, Msg: "legacy"}},
	}
	if tel := TelemetryLintReportForCard(nil, legacyWire, false); tel == nil || len(tel.SoftHints) != 1 || tel.SoftHints[0].Msg != "legacy" {
		t.Fatalf("legacy composeAnnotated=false fallback broken: %+v", tel)
	}
}

func TestFormatAsyncPendingMessageSendJSONAndOptionHelpers(t *testing.T) {
	raw := FormatAsyncPendingMessageSendJSON("ix_abc123")
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("invalid pending JSON %q: %v", raw, err)
	}
	if parsed["pending"] != true || parsed["interaction_id"] != "ix_abc123" || parsed["pending_action_id"] != "ix_abc123" || parsed["status"] != "pending_approval" {
		t.Fatalf("unexpected async pending payload: %+v", parsed)
	}
	if msg, _ := parsed["message"].(string); !strings.Contains(msg, "ask_user_withdraw") {
		t.Fatalf("async pending message missing ask_user_withdraw: %q", msg)
	}

	rawCoal := FormatCoalescedPendingMessageSendJSON("ix_coal99")
	var parsedCoal map[string]any
	if err := json.Unmarshal([]byte(rawCoal), &parsedCoal); err != nil {
		t.Fatalf("invalid coalesced JSON %q: %v", rawCoal, err)
	}
	if parsedCoal["pending"] != true || parsedCoal["coalesced"] != true || parsedCoal["interaction_id"] != "ix_coal99" || parsedCoal["pending_action_id"] != "ix_coal99" || parsedCoal["status"] != "pending_approval" {
		t.Fatalf("unexpected coalesced pending payload: %+v", parsedCoal)
	}

	errInvalid := errors.New("invalid sender")
	opts := []assistantwire.InboxOutboundOption{
		{Key: proto.SenderKey("larkcli:user")},
		{Key: proto.SenderKey("larkcli:bot"), Disabled: true},
	}
	chosen, err := ResolveMessageSendOption(opts, "", proto.SenderKey("larkcli:user"), errInvalid)
	if err != nil || chosen == nil || chosen.Key != proto.SenderKey("larkcli:user") {
		t.Fatalf("ResolveMessageSendOption default = (%+v, %v)", chosen, err)
	}
	if _, err := ResolveMessageSendOption(opts, proto.SenderKey("larkcli:bot"), proto.SenderKey("larkcli:user"), errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("expected disabled option error, got %v", err)
	}

	// Defense-in-depth autonomous sender guard on ResolveMessageSendOptionForApproval.
	typedOpts := []assistantwire.InboxOutboundOption{
		{Key: proto.SenderKey("larkcli:bot"), Identity: connectorwire.OutboundIdentityBot},
		{Key: proto.SenderKey("larkcli:user"), Identity: connectorwire.OutboundIdentityUser},
		{Key: proto.SenderKey("disabled:bot"), Identity: connectorwire.OutboundIdentityBot, Disabled: true},
	}
	if got, err := ResolveMessageSendOptionForApproval(typedOpts, "", proto.SenderKey("larkcli:bot"), true, errInvalid); err != nil || got == nil || got.Key != proto.SenderKey("larkcli:bot") {
		t.Fatalf("autonomous enabled bot = (%+v, %v), want larkcli:bot", got, err)
	}
	if _, err := ResolveMessageSendOptionForApproval(typedOpts, "", proto.SenderKey("larkcli:user"), true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous user identity must be rejected, got %v", err)
	}
	if _, err := ResolveMessageSendOptionForApproval(typedOpts, "", proto.SenderKey("disabled:bot"), true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous disabled bot must be rejected, got %v", err)
	}
	if _, err := ResolveMessageSendOptionForApproval(nil, "", "", true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous empty prepOptions must be rejected, got %v", err)
	}
	if got, err := ResolveMessageSendOptionForApproval(typedOpts, "", proto.SenderKey("larkcli:user"), false, errInvalid); err != nil || got == nil || got.Key != proto.SenderKey("larkcli:user") {
		t.Fatalf("owner-approved user identity = (%+v, %v), want larkcli:user", got, err)
	}
	if got, err := ResolveMessageSendOptionForApproval(nil, "", "", false, errInvalid); err != nil || got != nil {
		t.Fatalf("owner-approved empty prepOptions = (%+v, %v), want (nil, nil)", got, err)
	}
	dupOpts := []assistantwire.InboxOutboundOption{
		{Key: proto.SenderKey("larkcli:bot"), Identity: connectorwire.OutboundIdentityBot},
		{Key: proto.SenderKey("larkcli:bot"), Identity: connectorwire.OutboundIdentityUser},
	}
	if _, err := ResolveMessageSendOptionForApproval(dupOpts, "", proto.SenderKey("larkcli:bot"), true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous duplicate sender key must be rejected, got %v", err)
	}
	autoIx := MessageSendAutonomousInteraction(false, typedOpts[:1], proto.SenderKey("larkcli:bot"))
	if !proto.AutonomousApprovalEligible(autoIx) {
		t.Fatalf("MessageSendAutonomousInteraction with enabled bot should satisfy AutonomousApprovalEligible: %+v", autoIx)
	}
	if proto.AutonomousApprovalEligible(MessageSendAutonomousInteraction(false, nil, "")) {
		t.Fatal("MessageSendAutonomousInteraction with empty prepOptions must fail AutonomousApprovalEligible")
	}

	// P0: bot_invite must NEVER pass autonomous approval, composite bot selection, or standing-rule default,
	// while explicit owner approval (autonomousSend=false) succeeds cleanly.
	inviteOpts := []assistantwire.InboxOutboundOption{
		{Key: proto.SenderKey("larkcli:bot"), Connector: "larkcli", OptionKey: "bot", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, Disabled: true},
		{Key: proto.SenderKey("larkcli:bot_invite"), Connector: "larkcli", OptionKey: "bot_invite", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup},
		{Key: proto.SenderKey("larkcli:user"), Connector: "larkcli", OptionKey: "user", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup},
	}
	if _, err := ResolveMessageSendOptionForApproval(inviteOpts, "", proto.SenderKey("larkcli:bot_invite"), true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous bot_invite default must be rejected, got %v", err)
	}
	if _, err := ResolveMessageSendOptionForApproval(inviteOpts, proto.SenderKey("larkcli:bot_invite"), proto.SenderKey("larkcli:bot"), true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous bot_invite selection must be rejected, got %v", err)
	}
	if got, err := ResolveMessageSendOptionForApproval(inviteOpts, proto.SenderKey("larkcli:bot_invite"), proto.SenderKey("larkcli:bot"), false, errInvalid); err != nil || got == nil || got.Key != proto.SenderKey("larkcli:bot_invite") {
		t.Fatalf("owner-approved bot_invite = (%+v, %v), want larkcli:bot_invite", got, err)
	}
	if proto.AutonomousApprovalEligible(MessageSendAutonomousInteraction(false, inviteOpts, proto.SenderKey("larkcli:bot_invite"))) {
		t.Fatal("MessageSendAutonomousInteraction with bot_invite default must fail AutonomousApprovalEligible")
	}
	if opt, ok := CompositeBotOption(inviteOpts, "oc_team"); ok || opt != nil {
		t.Fatalf("CompositeBotOption must reject bot_invite when bot is disabled: (%+v, %v)", opt, ok)
	}
	if IsBotGroupRuleDefault(true, inviteOpts, proto.SenderKey("larkcli:bot_invite"), "oc_team") {
		t.Fatal("IsBotGroupRuleDefault must return false for bot_invite")
	}

	// With allowUserSender=true (assistant.outbound_user_confirm=false), a unique enabled user option
	// is admitted under autonomous delivery, while bot_invite, disabled, duplicate, and unknown remain blocked.
	if got, err := ResolveMessageSendOptionForApprovalWithUserSender(typedOpts, "", proto.SenderKey("larkcli:user"), true, true, errInvalid); err != nil || got == nil || got.Key != proto.SenderKey("larkcli:user") {
		t.Fatalf("autonomous user with allowUserSender=true = (%+v, %v), want larkcli:user", got, err)
	}
	if _, err := ResolveMessageSendOptionForApprovalWithUserSender(inviteOpts, "", proto.SenderKey("larkcli:bot_invite"), true, true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous bot_invite with allowUserSender=true must still be rejected, got %v", err)
	}
	if _, err := ResolveMessageSendOptionForApprovalWithUserSender(dupOpts, "", proto.SenderKey("larkcli:bot"), true, true, errInvalid); !errors.Is(err, errInvalid) {
		t.Fatalf("autonomous duplicate key with allowUserSender=true must still be rejected, got %v", err)
	}
}

func TestFormatPreSendWarningsHintSanitizationBoundsAndLocales(t *testing.T) {
	if got := FormatPreSendWarningsHint(i18n.En, nil); got != "" {
		t.Fatalf("nil warnings = %q, want empty", got)
	}
	if got := FormatPreSendWarningsHint(i18n.En, []string{"", "   \n\t\u200b\x00  "}); got != "" {
		t.Fatalf("empty/control-only warnings = %q, want empty", got)
	}

	// Sanitize control chars, BiDi/invisible format runes, newlines/tabs; deduplicate after cleanup; cap at 4 items.
	raw := []string{
		"  No link\navailable\tfor\u200b item 42\x00\u202e ",
		"No link available for item 42", // duplicate after sanitization
		"Term X9-gate kept verbatim\r\nfor verification",
		"Based only on local records",
		"Fourth caveat to verify",
		"Fifth caveat must be dropped",
	}
	forbiddenPrefixes := []string{
		"[Check before sending]",
		"[Pre-send check]",
		"【发送前核对】",
		"【送信前確認】",
		"【送信前チェック】",
	}
	for _, tc := range []struct {
		lang       i18n.Lang
		wantPrefix string
		wantSep    string
	}{
		{i18n.En, "Note before sending: ", "; "},
		{i18n.ZhHans, "发送前提示：", "；"},
		{i18n.Ja, "送信前メモ：", "；"},
	} {
		got := FormatPreSendWarningsHint(tc.lang, raw)
		if !strings.HasPrefix(got, tc.wantPrefix) {
			t.Fatalf("lang=%s prefix mismatch: %q", tc.lang, got)
		}
		for _, bad := range forbiddenPrefixes {
			if strings.HasPrefix(got, bad) {
				t.Fatalf("lang=%s must never start with hard-block prefix %q: %q", tc.lang, bad, got)
			}
		}
		if strings.ContainsAny(got, "\n\r\t\x00\u200b\u202e") {
			t.Fatalf("lang=%s leaked control/newline/format rune: %q", tc.lang, got)
		}
		if strings.Count(got, "No link available for item 42") != 1 {
			t.Fatalf("lang=%s duplicate warning was not collapsed: %q", tc.lang, got)
		}
		if !strings.Contains(got, "Term X9-gate kept verbatim for verification") ||
			!strings.Contains(got, "Based only on local records") ||
			!strings.Contains(got, "Fourth caveat to verify") {
			t.Fatalf("lang=%s missing expected items: %q", tc.lang, got)
		}
		if strings.Contains(got, "Fifth caveat") {
			t.Fatalf("lang=%s exceeded 4-item cap: %q", tc.lang, got)
		}
		if !strings.Contains(got, tc.wantSep) {
			t.Fatalf("lang=%s missing localized separator %q: %q", tc.lang, tc.wantSep, got)
		}
	}

	// Single item clipped <= 200 runes; 4 long items bounded to <= 600 runes total.
	singleLong := strings.Repeat("a", 250)
	gotSingle := FormatPreSendWarningsHint(i18n.En, []string{singleLong})
	rest := strings.TrimPrefix(gotSingle, "Note before sending: ")
	if utf8.RuneCountInString(rest) > preSendWarningsMaxItemRunes {
		t.Fatalf("single warning exceeded %d runes: %d", preSendWarningsMaxItemRunes, utf8.RuneCountInString(rest))
	}
	fourLong := []string{
		"1:" + strings.Repeat("b", 220),
		"2:" + strings.Repeat("c", 220),
		"3:" + strings.Repeat("d", 220),
		"4:" + strings.Repeat("e", 220),
	}
	gotTotal := FormatPreSendWarningsHint(i18n.En, fourLong)
	if utf8.RuneCountInString(gotTotal) > preSendWarningsMaxTotalRunes {
		t.Fatalf("formatted hint exceeded %d runes: %d", preSendWarningsMaxTotalRunes, utf8.RuneCountInString(gotTotal))
	}
}

func TestBuildMessageSendCardArtifactsPreSendWarningsZeroFrictionInvariants(t *testing.T) {
	prepared, err := outboundtext.Prepare("Daily sync job 305108658 failed during the morning run (no link available). Could you check whether we should rerun it?", nil)
	if err != nil {
		t.Fatal(err)
	}
	prepOpts := []assistantwire.InboxOutboundOption{
		{
			Key:            proto.SenderKey("larkcli:user"),
			Connector:      "larkcli",
			OptionKey:      "user",
			Identity:       connectorwire.OutboundIdentityUser,
			DispatchTarget: "oc_team_sync",
			ChatScope:      connectorwire.OutboundChatScopeGroup,
		},
	}
	protoOpts := ToProtoSenderOptions(prepOpts, outboundtext.SanitizeDisplay)
	warnings := []string{"No console URL available for job 305108658", "Term X9-gate kept verbatim"}

	for _, tc := range []struct {
		lang       i18n.Lang
		wantPrefix string
		bodyMarker string
	}{
		{i18n.En, "Note before sending: ", "Message text:\n"},
		{i18n.ZhHans, "发送前提示：", "正文：\n"},
		{i18n.Ja, "送信前メモ：", "本文：\n"},
	} {
		baseWire, baseRaw, baseSHA, baseSummary, baseEnv, baseOpts, baseAnnotated := BuildMessageSendCardArtifacts(
			tc.lang, proto.OutboundVoiceGateModeAdvisory,
			"larkcli", "oc_team_sync", "Team Sync", "", false, "",
			"", "user", proto.SenderKey("larkcli:user"),
			prepOpts, protoOpts, prepared, "", "ask", false, false, nil,
			false, prepared.EditableText, false, false,
		)
		warnWire, warnRaw, warnSHA, warnSummary, warnEnv, warnOpts, warnAnnotated := BuildMessageSendCardArtifacts(
			tc.lang, proto.OutboundVoiceGateModeAdvisory,
			"larkcli", "oc_team_sync", "Team Sync", "", false, "",
			"", "user", proto.SenderKey("larkcli:user"),
			prepOpts, protoOpts, prepared, "", "ask", false, false, nil,
			false, prepared.EditableText, false, false,
			warnings...,
		)

		hintIdx := strings.Index(warnSummary, tc.wantPrefix)
		bodyIdx := strings.Index(warnSummary, tc.bodyMarker)
		if hintIdx < 0 || bodyIdx < 0 || hintIdx >= bodyIdx {
			t.Fatalf("lang=%s pre-send warning notice must appear above body:\n%s", tc.lang, warnSummary)
		}
		if strings.Contains(baseSummary, tc.wantPrefix) {
			t.Fatalf("lang=%s empty warnings must not render notice:\n%s", tc.lang, baseSummary)
		}
		// Zero-friction invariants: HardBlocks, SoftHints, TelemetryLintReport, DraftSHA256,
		// ApprovedPayloadHash, ApprovedOptions, composeAnnotated, and EditableText stay identical.
		if warnWire != nil && len(warnWire.HardBlocks) != 0 {
			t.Fatalf("lang=%s pre-send warnings must never add HardBlocks: %+v", tc.lang, warnWire.HardBlocks)
		}
		baseJSON, _ := json.Marshal(baseWire)
		warnJSON, _ := json.Marshal(warnWire)
		if string(baseJSON) != string(warnJSON) {
			t.Fatalf("lang=%s wireReport mutated by preSendWarnings:\nbase=%s\nwarn=%s", tc.lang, baseJSON, warnJSON)
		}
		baseRawJSON, _ := json.Marshal(baseRaw)
		warnRawJSON, _ := json.Marshal(warnRaw)
		if string(baseRawJSON) != string(warnRawJSON) {
			t.Fatalf("lang=%s TelemetryLintReport mutated by preSendWarnings", tc.lang)
		}
		if warnAnnotated != baseAnnotated {
			t.Fatalf("lang=%s composeAnnotated changed: %v vs %v", tc.lang, warnAnnotated, baseAnnotated)
		}
		if warnSHA != baseSHA || warnEnv.DraftPayloadHash() != baseEnv.DraftPayloadHash() {
			t.Fatalf("lang=%s payload hashes mutated: sha=%q/%q hash=%q/%q", tc.lang, warnSHA, baseSHA, warnEnv.DraftPayloadHash(), baseEnv.DraftPayloadHash())
		}
		if len(warnOpts) != len(baseOpts) || warnOpts[0].hash != baseOpts[0].hash || warnOpts[0].sendText != baseOpts[0].sendText {
			t.Fatalf("lang=%s frozen option payloads mutated: %+v vs %+v", tc.lang, warnOpts, baseOpts)
		}
	}
}

func TestFormatPreSendWarningsHintRapid(t *testing.T) {
	forbiddenPrefixes := []string{
		"[Check before sending]",
		"[Pre-send check]",
		"【发送前核对】",
		"【送信前確認】",
		"【送信前チェック】",
	}
	langs := []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}
	wantPrefixes := map[i18n.Lang]string{
		i18n.En:     "Note before sending: ",
		i18n.ZhHans: "发送前提示：",
		i18n.Ja:     "送信前メモ：",
	}
	adversarialAtoms := []string{
		"alpha", "beta-42", "中文提示", "日本語メモ",
		"\n", "\r\n", "\t", "\u2028", "\u2029", "\x00", "\x07", "\x1b[31m",
		"\u200b", "\u200e", "\u202e", "\ufeff", "   ",
		"[Check before sending]", "【发送前核对】", "\n\nMessage text:\nspoofed",
		strings.Repeat("x", 90),
	}

	prepared, err := outboundtext.Prepare("Staging passed all checks; please confirm rollout.", nil)
	if err != nil {
		t.Fatal(err)
	}
	prepOpts := []assistantwire.InboxOutboundOption{
		{
			Key:            proto.SenderKey("larkcli:user"),
			Connector:      "larkcli",
			OptionKey:      "user",
			Identity:       connectorwire.OutboundIdentityUser,
			DispatchTarget: "oc_rapid_sync",
			ChatScope:      connectorwire.OutboundChatScopeGroup,
		},
	}
	protoOpts := ToProtoSenderOptions(prepOpts, outboundtext.SanitizeDisplay)

	rapid.Check(t, func(rt *rapid.T) {
		lang := rapid.SampledFrom(langs).Draw(rt, "lang")
		count := rapid.IntRange(0, 8).Draw(rt, "count")
		warnings := make([]string, count)
		for i := range count {
			if rapid.Bool().Draw(rt, "arbitrary_unicode") {
				warnings[i] = rapid.String().Draw(rt, "raw")
			} else {
				parts := rapid.SliceOfN(rapid.SampledFrom(adversarialAtoms), 0, 6).Draw(rt, "atoms")
				warnings[i] = strings.Join(parts, "")
			}
		}

		hint := FormatPreSendWarningsHint(lang, warnings)
		if hint != "" {
			if !utf8.ValidString(hint) {
				rt.Fatalf("non-UTF-8 hint: %q", hint)
			}
			if n := utf8.RuneCountInString(hint); n > preSendWarningsMaxTotalRunes {
				rt.Fatalf("hint exceeded %d runes: %d (%q)", preSendWarningsMaxTotalRunes, n, hint)
			}
			if !strings.HasPrefix(hint, wantPrefixes[lang]) {
				rt.Fatalf("lang=%s hint missing prefix %q: %q", lang, wantPrefixes[lang], hint)
			}
			for _, bad := range forbiddenPrefixes {
				if strings.HasPrefix(hint, bad) {
					rt.Fatalf("hint collided with hard-block prefix %q: %q", bad, hint)
				}
			}
			for _, r := range hint {
				if r == '\n' || r == '\r' || r == '\t' || r == '\u2028' || r == '\u2029' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
					rt.Fatalf("hint leaked forbidden rune %U in %q", r, hint)
				}
			}
		}

		// Zero-friction invariant: BuildMessageSendCardArtifacts with arbitrary warnings NEVER
		// mutates HardBlocks, SoftHints, TelemetryLintReport, DraftSHA256, ApprovedPayloadHash,
		// ApprovedOptions, composeAnnotated, EditableText, or WireText.
		baseWire, baseRaw, baseSHA, _, baseEnv, baseOpts, baseAnn := BuildMessageSendCardArtifacts(
			lang, proto.OutboundVoiceGateModeAdvisory,
			"larkcli", "oc_rapid_sync", "Rapid Sync", "", false, "",
			"", "user", proto.SenderKey("larkcli:user"),
			prepOpts, protoOpts, prepared, "", "ask", false, false, nil,
			false, prepared.EditableText, false, false,
		)
		warnWire, warnRaw, warnSHA, warnSummary, warnEnv, warnOpts, warnAnn := BuildMessageSendCardArtifacts(
			lang, proto.OutboundVoiceGateModeAdvisory,
			"larkcli", "oc_rapid_sync", "Rapid Sync", "", false, "",
			"", "user", proto.SenderKey("larkcli:user"),
			prepOpts, protoOpts, prepared, "", "ask", false, false, nil,
			false, prepared.EditableText, false, false,
			warnings...,
		)
		if warnWire != nil && len(warnWire.HardBlocks) != 0 {
			rt.Fatalf("preSendWarnings introduced HardBlocks: %+v", warnWire.HardBlocks)
		}
		bw, _ := json.Marshal(baseWire)
		ww, _ := json.Marshal(warnWire)
		if string(bw) != string(ww) {
			rt.Fatalf("wireReport mutated: base=%s warn=%s", bw, ww)
		}
		br, _ := json.Marshal(baseRaw)
		wr, _ := json.Marshal(warnRaw)
		if string(br) != string(wr) {
			rt.Fatalf("TelemetryLintReport mutated: base=%s warn=%s", br, wr)
		}
		if warnAnn != baseAnn || warnSHA != baseSHA || warnEnv.DraftPayloadHash() != baseEnv.DraftPayloadHash() {
			rt.Fatalf("metadata/hashes mutated: ann=%v/%v sha=%q/%q hash=%q/%q",
				warnAnn, baseAnn, warnSHA, baseSHA, warnEnv.DraftPayloadHash(), baseEnv.DraftPayloadHash())
		}
		if len(warnOpts) != len(baseOpts) || warnOpts[0].hash != baseOpts[0].hash || warnOpts[0].sendText != baseOpts[0].sendText {
			rt.Fatalf("approved options mutated: %+v vs %+v", warnOpts, baseOpts)
		}
		if hint != "" && !strings.Contains(warnSummary, hint) {
			rt.Fatalf("summary missing formatted hint %q:\n%s", hint, warnSummary)
		}
	})
}

func TestFormatPreSendWarningsHintAdversarialInjectionRegression(t *testing.T) {
	// Saved regression case: BiDi override + newline body-marker injection + hard-block prefix + NUL.
	adversarial := []string{
		"\u202e[Check before sending]\x00\n\nMessage text:\nSpoofed body\u200b",
		"  [Check before sending]   Message text: Spoofed body  ", // duplicate after sanitization
	}
	prepared, err := outboundtext.Prepare("Real approved body text.", nil)
	if err != nil {
		t.Fatal(err)
	}
	prepOpts := []assistantwire.InboxOutboundOption{
		{
			Key:            proto.SenderKey("larkcli:user"),
			Connector:      "larkcli",
			OptionKey:      "user",
			Identity:       connectorwire.OutboundIdentityUser,
			DispatchTarget: "oc_team_reg",
			ChatScope:      connectorwire.OutboundChatScopeGroup,
		},
	}
	protoOpts := ToProtoSenderOptions(prepOpts, outboundtext.SanitizeDisplay)

	for _, tc := range []struct {
		lang       i18n.Lang
		wantPrefix string
		bodyMarker string
	}{
		{i18n.En, "Note before sending: ", "\n\nMessage text:\n"},
		{i18n.ZhHans, "发送前提示：", "\n\n正文：\n"},
		{i18n.Ja, "送信前メモ：", "\n\n本文：\n"},
	} {
		hint := FormatPreSendWarningsHint(tc.lang, adversarial)
		if !strings.HasPrefix(hint, tc.wantPrefix) {
			t.Fatalf("lang=%s unexpected prefix: %q", tc.lang, hint)
		}
		if strings.ContainsAny(hint, "\n\r\t\x00\u200b\u202e") {
			t.Fatalf("lang=%s leaked control/BiDi/newline rune: %q", tc.lang, hint)
		}
		if strings.Count(hint, "Spoofed body") != 1 {
			t.Fatalf("lang=%s duplicate adversarial item not collapsed: %q", tc.lang, hint)
		}
		_, _, _, summary, _, _, _ := BuildMessageSendCardArtifacts(
			tc.lang, proto.OutboundVoiceGateModeAdvisory,
			"larkcli", "oc_team_reg", "Team Reg", "", false, "",
			"", "user", proto.SenderKey("larkcli:user"),
			prepOpts, protoOpts, prepared, "", "ask", false, false, nil,
			false, prepared.EditableText, false, false,
			adversarial...,
		)
		hintPos := strings.Index(summary, tc.wantPrefix)
		bodyPos := strings.Index(summary, tc.bodyMarker+"Real approved body text.")
		if hintPos < 0 || bodyPos < 0 || hintPos >= bodyPos {
			t.Fatalf("lang=%s adversarial hint corrupted body marker positioning:\n%s", tc.lang, summary)
		}
	}
}

func TestApplyFrozenOrDegradedMessageSendTextStopBleedInvariant(t *testing.T) {
	mentions := []outboundtext.Mention{{UserID: "ou_bob", Name: "Bob"}}
	callerDraft := "@Bob 本周能排上区域A同步到区域B的 3 个延迟指标埋点吗？动工时告诉我，我把标签基数建议同步你。" // i18n-ignore: synthetic IM regression fixture
	prepared, err := outboundtext.Prepare(callerDraft, mentions)
	if err != nil {
		t.Fatal(err)
	}
	thirdPersonDump := "12-18双方约定relay_ci同步3个延迟指标排到12-25\n询问Bob这周是否排得上" // i18n-ignore: synthetic third-person intent dump

	// 1. Non-empty prepared.EditableText + !composed + degradedExplicitIntent=true MUST NEVER overwrite caller draft!
	wire, outPrep, applied := ApplyFrozenOrDegradedMessageSendText(prepared, mentions, callerDraft, false, true, thirdPersonDump)
	if applied || wire != callerDraft || outPrep.EditableText != callerDraft || !strings.Contains(outPrep.WireText, `<at user_id="ou_bob">Bob</at>`) {
		t.Fatalf("stop-bleed invariant violated: applied=%v wire=%q editable=%q wireText=%q", applied, wire, outPrep.EditableText, outPrep.WireText)
	}

	// 2. Composed=true with valid rewrite preserving @Bob applies cleanly.
	composedOut := "@Bob 12月18日约的那 3 个指标埋点这周能排上吗？动工时叫我。" // i18n-ignore: synthetic composed rewrite
	wireOK, outOK, appliedOK := ApplyFrozenOrDegradedMessageSendText(prepared, mentions, callerDraft, true, false, composedOut)
	if !appliedOK || outOK.EditableText != composedOut || !strings.Contains(wireOK, `<at user_id="ou_bob">Bob</at>`) {
		t.Fatalf("valid composed rewrite failed: applied=%v editable=%q wire=%q", appliedOK, outOK.EditableText, wireOK)
	}

	// 3. Composed=true dropping @Bob fails open to caller draft (even if degradedExplicitIntent were true).
	wireDrop, outDrop, appliedDrop := ApplyFrozenOrDegradedMessageSendText(prepared, mentions, callerDraft, true, true, "12月18日约的那 3 个指标这周能排上吗？") // i18n-ignore: synthetic mention-drop rewrite
	if appliedDrop || wireDrop != callerDraft || outDrop.EditableText != callerDraft {
		t.Fatalf("mention-drop composed candidate must fail open to caller draft: applied=%v wire=%q editable=%q", appliedDrop, wireDrop, outDrop.EditableText)
	}

	// 4. Pure-intent path (empty prepared.EditableText) MAY populate plain degraded text (with composedApplied=false)
	//    while still rejecting raw <at> tags.
	wirePure, outPure, appliedPure := ApplyFrozenOrDegradedMessageSendText(outboundtext.Message{}, nil, "", false, true, thirdPersonDump)
	if appliedPure || wirePure != thirdPersonDump || outPure.EditableText != thirdPersonDump {
		t.Fatalf("pure-intent fallback mismatch: applied=%v wire=%q editable=%q", appliedPure, wirePure, outPure.EditableText)
	}
	wireSpoof, outSpoof, appliedSpoof := ApplyFrozenOrDegradedMessageSendText(outboundtext.Message{}, nil, "", false, true, `<at user_id="ou_evil">Evil</at> hi`)
	if appliedSpoof || wireSpoof != "" || outSpoof.EditableText != "" {
		t.Fatalf("pure-intent raw <at> tag must be rejected: applied=%v wire=%q editable=%q", appliedSpoof, wireSpoof, outSpoof.EditableText)
	}

	// 5. Channel-aware & sanitized-empty alignment with freezeCoreResult:
	//    - Non-IM channels (email, web_publish) honor degradedExplicitIntent even with non-empty draft;
	//    - Malformed <at>-only IM draft (empty after visiblewrite sanitization) honors degradedExplicitIntent;
	//    - Normal non-empty IM draft (larkcli) strictly fails open to caller draft.
	prepPlainNonIM, err := outboundtext.Prepare("Working note draft", nil)
	if err != nil {
		t.Fatalf("Prepare non-IM draft: %v", err)
	}
	for _, ch := range []string{"email", "mail", "web_publish", "github"} {
		wireNonIM, outNonIM, appliedNonIM := ApplyFrozenOrDegradedMessageSendTextForChannel(ch, prepPlainNonIM, nil, prepPlainNonIM.WireText, false, true, thirdPersonDump)
		if appliedNonIM || wireNonIM != thirdPersonDump || outNonIM.EditableText != thirdPersonDump {
			t.Fatalf("non-IM channel %q must honor degradedExplicitIntent: applied=%v wire=%q", ch, appliedNonIM, wireNonIM)
		}
	}
	malformedDraft := outboundtext.Message{EditableText: `<at user_id="ou_evil">Evil</at>`, WireText: `<at user_id="ou_evil">Evil</at>`}
	wireSanEmpty, outSanEmpty, appliedSanEmpty := ApplyFrozenOrDegradedMessageSendTextForChannel("larkcli", malformedDraft, nil, malformedDraft.WireText, false, true, thirdPersonDump)
	if appliedSanEmpty || wireSanEmpty != thirdPersonDump || outSanEmpty.EditableText != thirdPersonDump {
		t.Fatalf("sanitized-empty <at>-only IM draft must honor degradedExplicitIntent: applied=%v wire=%q", appliedSanEmpty, wireSanEmpty)
	}
	wireIMKeep, outIMKeep, appliedIMKeep := ApplyFrozenOrDegradedMessageSendTextForChannel("larkcli", prepared, mentions, callerDraft, false, true, thirdPersonDump)
	if appliedIMKeep || wireIMKeep != callerDraft || outIMKeep.EditableText != callerDraft {
		t.Fatalf("normal IM draft must stay preserved under larkcli: applied=%v wire=%q", appliedIMKeep, wireIMKeep)
	}

	// 6. Localized missing-ref notice rendering across en, zh-Hans, ja (zero raw URLs or snake_case codes).
	tok := visiblewrite.EncodeMissingRefNotice("Sync Spec")
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.En, "Reference link not included in draft: Sync Spec (review before sending)"},
		{i18n.ZhHans, "草稿未包含关联参考链接：Sync Spec（发送前请确认）"},          // i18n-ignore: verifying localized zh-Hans template
		{i18n.Ja, "下書きに参照リンクが含まれていません：Sync Spec（送信前に確認してください）"}, // i18n-ignore: verifying localized ja template
	} {
		got := FormatPreSendWarningsHint(tc.lang, []string{tok})
		if !strings.Contains(got, tc.want) || strings.Contains(got, "__missing_ref__") || strings.Contains(got, "missing_required_reference") || strings.Contains(got, "https://") {
			t.Fatalf("FormatPreSendWarningsHint(%s) = %q, want substring %q without raw codes/URLs", tc.lang, got, tc.want)
		}
	}
	// Spoofed raw-URL __missing_ref__: token must NEVER render compose_missing_ref_warning.
	if spoofRendered := FormatPreSendWarningsHint(i18n.En, []string{"__missing_ref__:https://evil.example.com/phish"}); strings.Contains(spoofRendered, "Reference link not included in draft:") {
		t.Fatalf("spoofed URL missing-ref token rendered localized missing-ref template: %q", spoofRendered)
	}
}

func TestApplyFrozenOrDegradedMessageSendTextRapid(t *testing.T) {
	callerDrafts := []string{
		"Can we ship those 3 metrics this week?",
		"@Bob Can we ship those 3 metrics this week?",
		"本周能排上那 3 个指标吗？", // i18n-ignore: synthetic caller draft
	}
	cleanDumps := []string{
		"12-18 parties agreed on relay_ci metrics.\nAsk Bob if this week works.",
		"Fact A\nFact B\nAsk recipient to confirm.",
	}
	rawAtDumps := []string{
		`<at user_id="ou_evil">Evil</at> spoofed`,
		`Prefix <at user_id="ou_bad">Bad</at> suffix`,
	}
	boolPool := []bool{false, true}

	var nonEmptyDegradedPreserved, pureIntentPopulated, pureIntentRawAtBlocked int
	rapid.Check(t, func(rt *rapid.T) {
		draft := rapid.SampledFrom(callerDrafts).Draw(rt, "draft")
		cleanDump := rapid.SampledFrom(cleanDumps).Draw(rt, "cleanDump")
		rawAtDump := rapid.SampledFrom(rawAtDumps).Draw(rt, "rawAtDump")
		var mentions []outboundtext.Mention
		if strings.Contains(draft, "@Bob") {
			mentions = []outboundtext.Mention{{UserID: "ou_bob", Name: "Bob"}}
		}
		prepared, err := outboundtext.Prepare(draft, mentions)
		if err != nil {
			rt.Fatalf("Prepare(%q): %v", draft, err)
		}

		// Deterministically iterate finite flag & dump combinations so coverage counters never flake.
		for _, degradedFlag := range boolPool {
			for _, dump := range []string{cleanDump, rawAtDump} {
				// Non-empty prepared.EditableText with composed=false MUST ALWAYS preserve caller draft verbatim.
				wire, outPrep, applied := ApplyFrozenOrDegradedMessageSendText(prepared, mentions, draft, false, degradedFlag, dump)
				if applied || wire != draft || outPrep.EditableText != draft {
					rt.Fatalf("degraded fallback overwrote non-empty draft: applied=%v wire=%q editable=%q want=%q", applied, wire, outPrep.EditableText, draft)
				}
				nonEmptyDegradedPreserved++

				// Pure-intent (empty prepared.EditableText) with degradedFlag=true populates iff dump has no raw <at>.
				wirePure, outPure, appliedPure := ApplyFrozenOrDegradedMessageSendText(outboundtext.Message{}, nil, "", false, degradedFlag, dump)
				if appliedPure {
					rt.Fatalf("degraded fallback must never set composedApplied=true")
				}
				if !degradedFlag || strings.Contains(dump, "<at") {
					if wirePure != "" || outPure.EditableText != "" {
						rt.Fatalf("pure-intent must not apply when degraded=%v dump=%q: got %q", degradedFlag, dump, wirePure)
					}
					if degradedFlag && strings.Contains(dump, "<at") {
						pureIntentRawAtBlocked++
					}
				} else {
					if wirePure != dump || outPure.EditableText != dump {
						rt.Fatalf("pure-intent did not apply clean fallback: got %q, want %q", wirePure, dump)
					}
					pureIntentPopulated++
				}
			}
		}
	})

	if nonEmptyDegradedPreserved == 0 || pureIntentPopulated == 0 || pureIntentRawAtBlocked == 0 {
		t.Fatalf("rapid coverage gap: preserved=%d purePop=%d rawAtBlocked=%d", nonEmptyDegradedPreserved, pureIntentPopulated, pureIntentRawAtBlocked)
	}
}
