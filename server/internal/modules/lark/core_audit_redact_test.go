package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/extensions/lark/formats"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

const maxFeishuCallerKeyLen = 46

var testFeishuCallerKeyRE = regexp.MustCompile(`^[A-Za-z0-9:_-]+$`)

type auditRetryCall struct {
	method   string
	content  string
	fallback string
	key      string
}

type auditRetryScriptHost struct {
	Host
	postErrs        []error
	postContentErrs []error
	calls           []auditRetryCall
}

func (h *auditRetryScriptHost) Post(_ context.Context, _ assistantwire.ChannelTarget, _ string, card *botcard.Card, fallback, key string) (string, error) {
	content := ""
	if card != nil {
		content = card.JSON()
	}
	h.calls = append(h.calls, auditRetryCall{method: "Post", content: content, fallback: fallback, key: key})
	if len(h.postErrs) == 0 {
		return fmt.Sprintf("om_post_%d", len(h.calls)), nil
	}
	err := h.postErrs[0]
	h.postErrs = h.postErrs[1:]
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("om_post_%d", len(h.calls)), nil
}

func (h *auditRetryScriptHost) PostContent(_ context.Context, _ assistantwire.ChannelTarget, _ string, content, fallback, key string) (string, error) {
	h.calls = append(h.calls, auditRetryCall{method: "PostContent", content: content, fallback: fallback, key: key})
	if len(h.postContentErrs) == 0 {
		return fmt.Sprintf("om_redacted_%d", len(h.calls)), nil
	}
	err := h.postContentErrs[0]
	h.postContentErrs = h.postContentErrs[1:]
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("om_redacted_%d", len(h.calls)), nil
}

func TestCoreBotPostToAuditRedactRetrySucceeds(t *testing.T) {
	svc := newTestService(t, newFakeHub())
	svc.lang = string(i18n.En)
	auditErr := &botcard.APIError{
		Op:   "send",
		Code: 230028,
		Msg:  "The messages do NOT pass the audit, ext=contain sensitive data: EMAIL_ADDRESS",
	}
	h := &auditRetryScriptHost{
		Host:            svc,
		postErrs:        []error{auditErr},
		postContentErrs: []error{nil},
	}
	c := core{h: host{h, given(svc)}, t: &turns{h: host{h, given(svc)}}}

	const rawEmail = "author@example.com"
	card := botcard.NewCard("Commit summary", botcard.Blue, "Co-Authored-By: "+rawEmail).
		Markdown("Co-Authored-By: Dev <" + rawEmail + ">").
		Buttons(botcard.Btn("Inspect", botcard.Default, map[string]any{"a": "inspect", "email": rawEmail}))
	longKey := strings.Repeat("k", 48)

	mid, err := c.botPostTo(t.Context(), feishuTarget{}, "om_parent", card, "Fallback "+rawEmail, longKey)
	if err != nil {
		t.Fatalf("botPostTo error = %v, want nil", err)
	}
	if mid != "om_redacted_2" {
		t.Fatalf("message_id = %q, want om_redacted_2", mid)
	}
	if len(h.calls) != 2 {
		t.Fatalf("calls = %d, want 2 (Post + PostContent redacted retry)", len(h.calls))
	}
	retry := h.calls[1]
	if retry.method != "PostContent" {
		t.Fatalf("second call = %s, want PostContent", retry.method)
	}
	wantRetryKey := formats.AuditDerivedKey(longKey, "redacted")
	if retry.key != wantRetryKey || len(retry.key) > maxFeishuCallerKeyLen || !testFeishuCallerKeyRE.MatchString(retry.key) {
		t.Fatalf("derived retry key = %q (len=%d), want %q (<=%d, valid charset)", retry.key, len(retry.key), wantRetryKey, maxFeishuCallerKeyLen)
	}
	if strings.Contains(retry.fallback, rawEmail) {
		t.Fatalf("redacted fallback leaked email: %q", retry.fallback)
	}
	if err := botcard.ValidateCardNesting(retry.content); err != nil {
		t.Fatalf("redacted card nesting invalid: %v\n%s", err, retry.content)
	}
	wantNote := i18n.T(i18n.En, "assistant-feishu_cards.sensitive_redacted_note")
	if !strings.Contains(retry.content, wantNote) {
		t.Fatalf("redacted card missing notation note %q:\n%s", wantNote, retry.content)
	}
	// Verify display markdown and summary lost the email while callback value kept it.
	var parsed map[string]any
	if err := json.Unmarshal([]byte(retry.content), &parsed); err != nil {
		t.Fatalf("invalid redacted card JSON: %v", err)
	}
	els := parsed["body"].(map[string]any)["elements"].([]any)
	md := els[0].(map[string]any)["content"].(string)
	if strings.Contains(md, rawEmail) {
		t.Fatalf("markdown still contains raw email: %q", md)
	}
	if summary := parsed["config"].(map[string]any)["summary"].(map[string]any)["content"].(string); strings.Contains(summary, rawEmail) {
		t.Fatalf("summary still contains raw email: %q", summary)
	}
	// Callback value inside column_set -> column -> button -> behaviors -> value must stay untouched.
	if !strings.Contains(retry.content, `"email":"`+rawEmail+`"`) {
		t.Fatalf("callback payload did not preserve email field:\n%s", retry.content)
	}
	// Logs must record category/count only and never the raw sensitive value.
	svc.tmu.Lock()
	joinedLogs := strings.Join(svc.logs, "\n")
	svc.tmu.Unlock()
	if strings.Contains(joinedLogs, rawEmail) {
		t.Fatalf("logs leaked raw sensitive value:\n%s", joinedLogs)
	}
	if !strings.Contains(joinedLogs, "categories=EMAIL_ADDRESS") || !strings.Contains(joinedLogs, "hits=") {
		t.Fatalf("logs missing category/hit count:\n%s", joinedLogs)
	}
}

func TestCoreBotPostToAuditRedactRetryStillRejectedFallsBack(t *testing.T) {
	svc := newTestService(t, newFakeHub())
	svc.lang = string(i18n.En)
	auditErr := &botcard.APIError{
		Op:   "send",
		Code: 230028,
		Msg:  "The messages do NOT pass the audit, ext=contain sensitive data: EMAIL_ADDRESS",
	}
	h := &auditRetryScriptHost{
		Host:            svc,
		postErrs:        []error{auditErr, nil},
		postContentErrs: []error{auditErr},
	}
	c := core{h: host{h, given(svc)}, t: &turns{h: host{h, given(svc)}}}

	card := botcard.NewCard("Note", botcard.Blue, "Note").Markdown("Contact alice@example.com")
	mid, err := c.botPostTo(t.Context(), feishuTarget{}, "", card, "Contact alice@example.com", "k1")
	if err != nil {
		t.Fatalf("botPostTo error = %v, want nil after safe fallback", err)
	}
	if mid != "om_post_3" {
		t.Fatalf("message_id = %q, want om_post_3", mid)
	}
	if len(h.calls) != 3 {
		t.Fatalf("calls = %d, want 3 (Post, PostContent redacted, Post safe fallback)", len(h.calls))
	}
	if h.calls[1].method != "PostContent" || h.calls[1].key != formats.AuditDerivedKey("k1", "redacted") {
		t.Fatalf("unexpected call 2: %+v", h.calls[1])
	}
	if h.calls[2].method != "Post" || h.calls[2].key != formats.AuditDerivedKey("k1", "sensitive") {
		t.Fatalf("unexpected call 3: %+v", h.calls[2])
	}
	notice := i18n.T(i18n.En, "assistant-feishu_cards.sensitive_card_notice")
	if !strings.Contains(h.calls[2].content, notice) {
		t.Fatalf("call 3 missing sensitive fallback notice:\n%s", h.calls[2].content)
	}
}

func TestCoreBotPostToAuditZeroHitsFallsBackDirectly(t *testing.T) {
	svc := newTestService(t, newFakeHub())
	svc.lang = string(i18n.En)
	auditErr := &botcard.APIError{
		Op:   "send",
		Code: 230028,
		Msg:  "The messages do NOT pass the audit",
	}
	h := &auditRetryScriptHost{
		Host:     svc,
		postErrs: []error{auditErr, nil},
	}
	c := core{h: host{h, given(svc)}, t: &turns{h: host{h, given(svc)}}}

	card := botcard.NewCard("Clean", botcard.Blue, "Clean").Markdown("No structured PII patterns here")
	mid, err := c.botPostTo(t.Context(), feishuTarget{}, "", card, "No structured PII patterns here", "k0")
	if err != nil {
		t.Fatalf("botPostTo error = %v, want nil", err)
	}
	if mid != "om_post_2" {
		t.Fatalf("message_id = %q, want om_post_2", mid)
	}
	if len(h.calls) != 2 {
		t.Fatalf("calls = %d, want 2 (skip PostContent retry on 0 hits)", len(h.calls))
	}
	if h.calls[1].method != "Post" || h.calls[1].key != formats.AuditDerivedKey("k0", "sensitive") {
		t.Fatalf("expected direct safe fallback Post, got %+v", h.calls[1])
	}
}

func TestCoreBotPostToAuditRedactRetrySendNotStartedPassthrough(t *testing.T) {
	svc := newTestService(t, newFakeHub())
	svc.lang = string(i18n.En)
	auditErr := &botcard.APIError{
		Op:   "send",
		Code: 230028,
		Msg:  "The messages do NOT pass the audit, ext=contain sensitive data: EMAIL_ADDRESS",
	}
	fenceErr := notStartedSend{errors.New("writer lease lost")}
	h := &auditRetryScriptHost{
		Host:            svc,
		postErrs:        []error{auditErr},
		postContentErrs: []error{fmt.Errorf("post content: %w", fenceErr)},
	}
	c := core{h: host{h, given(svc)}, t: &turns{h: host{h, given(svc)}}}

	card := botcard.NewCard("Note", botcard.Blue, "Note").Markdown("Contact alice@example.com")
	_, err := c.botPostTo(t.Context(), feishuTarget{}, "", card, "Contact alice@example.com", "kf")
	if !errors.Is(err, fenceErr) {
		t.Fatalf("botPostTo error = %v, want %v", err, fenceErr)
	}
	if len(h.calls) != 2 {
		t.Fatalf("calls = %d, want 2 (must stop immediately on SendNotStarted)", len(h.calls))
	}
}

func TestCoreBotPostToAuditRedactRetryTransientErrorDoesNotFallback(t *testing.T) {
	svc := newTestService(t, newFakeHub())
	svc.lang = string(i18n.En)
	auditErr := &botcard.APIError{
		Op:   "send",
		Code: 230028,
		Msg:  "The messages do NOT pass the audit, ext=contain sensitive data: EMAIL_ADDRESS",
	}
	transientErr := errors.New("gateway timeout")
	h := &auditRetryScriptHost{
		Host:            svc,
		postErrs:        []error{auditErr},
		postContentErrs: []error{transientErr},
	}
	c := core{h: host{h, given(svc)}, t: &turns{h: host{h, given(svc)}}}

	card := botcard.NewCard("Note", botcard.Blue, "Note").Markdown("Contact alice@example.com")
	_, err := c.botPostTo(t.Context(), feishuTarget{}, "", card, "Contact alice@example.com", "kt")
	if !errors.Is(err, transientErr) {
		t.Fatalf("botPostTo error = %v, want %v", err, transientErr)
	}
	if len(h.calls) != 2 {
		t.Fatalf("calls = %d, want 2 (transient retry failure must not degrade to empty safe card)", len(h.calls))
	}
}

func TestCoreBotPostToAuditLongMultiCardKeysDoNotCollide(t *testing.T) {
	svc := newTestService(t, newFakeHub())
	svc.lang = string(i18n.En)
	auditErr := &botcard.APIError{
		Op:   "send",
		Code: 230028,
		Msg:  "The messages do NOT pass the audit, ext=contain sensitive data: EMAIL_ADDRESS",
	}
	h := &auditRetryScriptHost{
		Host:            svc,
		postErrs:        []error{auditErr, nil, auditErr, nil},
		postContentErrs: []error{auditErr, auditErr},
	}
	c := core{h: host{h, given(svc)}, t: &turns{h: host{h, given(svc)}}}

	// 40+ byte occurrence_key base with trailing multi-card indices "0" and "1" (push.go / postMirror).
	baseOccurrenceKey := "occ:digest:2026-12-28:1234567890abcdef123456:"
	if len(baseOccurrenceKey) < 40 {
		t.Fatalf("test setup error: base len = %d, want >= 40", len(baseOccurrenceKey))
	}
	for i := 0; i < 2; i++ {
		card := botcard.NewCard("Part", botcard.Blue, "Part").Markdown("Contact alice@example.com")
		key := baseOccurrenceKey + strconv.Itoa(i)
		if _, err := c.botPostTo(t.Context(), feishuTarget{}, "", card, "Contact alice@example.com", key); err != nil {
			t.Fatalf("card %d botPostTo error = %v", i, err)
		}
	}

	if len(h.calls) != 6 {
		t.Fatalf("calls = %d, want 6 (2 cards x [Post, PostContent redacted, Post safe fallback])", len(h.calls))
	}
	derivedKeys := []string{
		h.calls[1].key, // card 0 redacted
		h.calls[2].key, // card 0 sensitive
		h.calls[4].key, // card 1 redacted
		h.calls[5].key, // card 1 sensitive
	}
	seenKeys := make(map[string]bool, len(derivedKeys))
	seenUUIDs := make(map[string]bool, len(derivedKeys))
	for _, k := range derivedKeys {
		if k == "" || len(k) > maxFeishuCallerKeyLen || !testFeishuCallerKeyRE.MatchString(k) {
			t.Fatalf("invalid derived key %q (len=%d)", k, len(k))
		}
		if seenKeys[k] {
			t.Fatalf("colliding derived retry/fallback key %q across multi-card push: %v", k, derivedKeys)
		}
		seenKeys[k] = true
		uuid := "k:" + k + ":c"
		if len(uuid) > 50 || seenUUIDs[uuid] {
			t.Fatalf("invalid or colliding PostCard UUID %q", uuid)
		}
		seenUUIDs[uuid] = true
	}
}

func TestCoreBotPostToAuditFormDefaultValueOnlyFallsBack(t *testing.T) {
	svc := newTestService(t, newFakeHub())
	svc.lang = string(i18n.En)
	auditErr := &botcard.APIError{
		Op:   "send",
		Code: 230028,
		Msg:  "The messages do NOT pass the audit, ext=contain sensitive data: EMAIL_ADDRESS, PHONE_NUMBER",
	}
	h := &auditRetryScriptHost{
		Host:     svc,
		postErrs: []error{auditErr, nil},
	}
	c := core{h: host{h, given(svc)}, t: &turns{h: host{h, given(svc)}}}

	// Editable draft card where sensitive email/phone only lives in input.default_value.
	box := botcard.Input("text", "Draft", "", true)
	box["default_value"] = "Reach alice@example.com or 13800138000"
	sel := botcard.Select("sender", "Sender", []botcard.Option{{Label: "Primary", Value: "alice@example.com"}}, false)
	sel["initial_option"] = "alice@example.com"
	card := botcard.NewCard("Reply draft", botcard.Orange, "Reply draft").
		Markdown("Review and send your reply.").
		Form("draft", []any{box, sel}, botcard.Submit("Send", botcard.Primary, "send_submit", map[string]any{"a": "ib", "op": "send"}))

	mid, err := c.botPostTo(t.Context(), feishuTarget{}, "", card, "Reply draft", "draft_key_1")
	if err != nil {
		t.Fatalf("botPostTo error = %v, want nil", err)
	}
	if mid != "om_post_2" {
		t.Fatalf("message_id = %q, want om_post_2", mid)
	}
	// Must skip PostContent redacted retry (hits == 0 because form defaults are preserved)
	// and fall back directly to the safe card instead of mutating default_value.
	if len(h.calls) != 2 {
		t.Fatalf("calls = %d, want 2 (Post + direct safe fallback Post)", len(h.calls))
	}
	if h.calls[1].method != "Post" || h.calls[1].key != formats.AuditDerivedKey("draft_key_1", "sensitive") {
		t.Fatalf("unexpected fallback call: %+v", h.calls[1])
	}
	notice := i18n.T(i18n.En, "assistant-feishu_cards.sensitive_card_notice")
	if !strings.Contains(h.calls[1].content, notice) {
		t.Fatalf("fallback card missing sensitive notice:\n%s", h.calls[1].content)
	}
}

func TestCoreBotPostToAuditFormDefaultValuePreservedWhenProseRedacted(t *testing.T) {
	svc := newTestService(t, newFakeHub())
	svc.lang = string(i18n.En)
	auditErr := &botcard.APIError{
		Op:   "send",
		Code: 230028,
		Msg:  "The messages do NOT pass the audit, ext=contain sensitive data: EMAIL_ADDRESS",
	}
	// Redacted retry still rejected by Feishu -> must fall back to safe card after preserving default_value.
	h := &auditRetryScriptHost{
		Host:            svc,
		postErrs:        []error{auditErr, nil},
		postContentErrs: []error{auditErr},
	}
	c := core{h: host{h, given(svc)}, t: &turns{h: host{h, given(svc)}}}

	const (
		proseEmail = "prose@example.org"
		draftEmail = "draft@example.com"
	)
	box := botcard.Input("text", "Draft", "", true)
	box["default_value"] = "Send to " + draftEmail
	card := botcard.NewCard("Reply draft", botcard.Orange, "Reply draft").
		Markdown("Incoming message from "+proseEmail).
		Form("draft", []any{box}, botcard.Submit("Send", botcard.Primary, "send_submit", map[string]any{"a": "ib", "op": "send"}))

	mid, err := c.botPostTo(t.Context(), feishuTarget{}, "", card, "Incoming message from "+proseEmail, "draft_key_2")
	if err != nil {
		t.Fatalf("botPostTo error = %v, want nil", err)
	}
	if mid != "om_post_3" {
		t.Fatalf("message_id = %q, want om_post_3", mid)
	}
	if len(h.calls) != 3 {
		t.Fatalf("calls = %d, want 3 (Post, PostContent redacted, Post safe fallback)", len(h.calls))
	}
	retry := h.calls[1]
	if retry.method != "PostContent" || retry.key != formats.AuditDerivedKey("draft_key_2", "redacted") {
		t.Fatalf("unexpected retry call: %+v", retry)
	}
	if strings.Contains(retry.content, proseEmail) {
		t.Fatalf("retry card leaked prose email:\n%s", retry.content)
	}
	if !strings.Contains(retry.content, `"default_value":"Send to `+draftEmail+`"`) {
		t.Fatalf("retry card mutated input default_value:\n%s", retry.content)
	}
	if h.calls[2].method != "Post" || h.calls[2].key != formats.AuditDerivedKey("draft_key_2", "sensitive") {
		t.Fatalf("unexpected fallback call: %+v", h.calls[2])
	}
}
