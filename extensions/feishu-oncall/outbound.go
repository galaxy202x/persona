package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var messageIDPattern = regexp.MustCompile("^om_[A-Za-z0-9_-]{1,128}$")
var errDestination = errors.New("message destination unverified: check chat, topic and message IDs")

// transientDestinationError wraps a transient Feishu/CLI lookup failure during
// verifyDestination while still matching errDestination via errors.Is so
// fail-closed callers reject unverified sends and outbox delivery can retry.
type transientDestinationError struct {
	cause error
}

func (e *transientDestinationError) Error() string   { return errDestination.Error() }
func (e *transientDestinationError) Unwrap() []error { return []error{errDestination, e.cause} }

// A message-only Feishu endpoint does not receive chat_id. Resolve the ID
// independently, including for stored destinations recovered after restart.
func (b *feishuBot) verifyDestination(ctx context.Context, chat, thread string, ids ...string) error {
	if !validFeishuOpenChatIDRe.MatchString(chat) || !b.isAllowedChat(chat) || thread != "" && !userOpenIDSafeRe.MatchString(thread) {
		return errDestination
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		if !messageIDPattern.MatchString(id) {
			return errDestination
		}
		seen[id] = true
		data, err := b.larkAPI(ctx, "GET", "/open-apis/im/v1/messages/"+id, nil, nil)
		if err != nil {
			if errors.Is(err, errLarkRejected) {
				return errDestination
			}
			return &transientDestinationError{cause: err}
		}
		items, _ := data["items"].([]any)
		if len(items) != 1 {
			return errDestination
		}
		m, _ := items[0].(map[string]any)
		topic, ok := m["thread_id"].(string)
		if m["message_id"] != id || m["chat_id"] != chat || topic != thread || !ok && m["thread_id"] != nil || m["deleted"] == true {
			return errDestination
		}
	}
	if thread != "" && len(seen) == 0 {
		return errDestination
	}
	return nil
}

func (b *feishuBot) verifyDispatch(ctx context.Context, r oncallDispatchReq) error {
	_, err := b.previewDispatch(ctx, r)
	return err
}

func (b *feishuBot) canReadHistory(chat, name string) bool {
	if !b.isAllowedChat(chat) {
		return false
	}
	if b.policyLoader != nil {
		if blocked, _ := b.policyLoader.Load().CheckChatBlocked("", chat, name); blocked {
			return false
		}
	}
	if !b.cfg.GroupMessagesOnly {
		return true
	}
	s := b.store
	s.mu.Lock()
	defer s.mu.Unlock()
	var kind string
	return s.db != nil && s.db.QueryRow("SELECT chat_type FROM oncall_chats WHERE chat_id=?", chat).Scan(&kind) == nil && kind == "group"
}

// History is an assistant-only surface. A bound task may use the dedicated
// evidence tool but cannot enumerate the owner's other cases.
func (s *oncallStore) denyHistory(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var bound bool
	return s.db == nil || s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM persona_jobs WHERE persona_session_id=? OR persona_todo_id=?)", id, id).Scan(&bound) != nil || bound
}

type completeArgs struct {
	CaseRef string `json:"case_ref"`
	completeInvestigationInput
}

// Use the same case lookup in approval and intake. Preview never records
// an alert reference, allocates a case or reserves a progress card.
func (s *oncallStore) dispatchFollowup(chat, topic, parent, root string) (*oncallCase, error) {
	for _, id := range []string{parent, root} {
		if id != "" {
			if c, err := s.FindCaseByMessage(chat, topic, id, true); err != nil || c != nil {
				return c, err
			}
		}
	}
	return s.FindCaseByThread(chat, topic)
}

func (b *feishuBot) previewDispatch(ctx context.Context, a oncallDispatchReq) (oncallDispatchReq, error) {
	requestRoot := a.RootID
	if a.ThreadID != "" && a.MessageID == "" && a.CaseRef == "" {
		return a, errDestination
	}
	var c *oncallCase
	var err error
	if a.CaseRef != "" {
		c, err = b.store.GetCaseByRef(a.CaseRef)
		if err != nil || c == nil || c.ChatID != a.ChatID || c.ThreadID != "" && c.ThreadID != a.ThreadID {
			return a, errDestination
		}
	}
	c, err = b.dispatchIncident(a.ChatID, a.ThreadID, c)
	if err != nil {
		return a, err
	}
	alert, err := b.referencedAlert(a.ChatID, "", a.MessageID, a.ParentID, a.RootID)
	if err != nil {
		return a, err
	}
	if alert != nil {
		c, err = b.alertCase(alert, a.ThreadID, c)
		a.RootID = alert.RootMessageID
	} else if c == nil && !a.ForceNewCase && !(a.ThreadID == "" && b.incidentGroup(a.ChatID)) {
		c, err = b.store.dispatchFollowup(a.ChatID, a.ThreadID, a.ParentID, a.RootID)
	}
	if err != nil {
		return a, err
	}
	if c != nil {
		a.CaseRef, a.Title, a.RootID = c.ID, c.Title, c.RootMessageID
		if a.ThreadID != "" && a.MessageID == "" {
			a.MessageID = nonEmpty(c.LastCardMessageID, c.RootMessageID)
		}
	}
	if a.ThreadID != "" && a.MessageID == "" {
		return a, errDestination
	}
	if err := b.verifyDestination(ctx, a.ChatID, a.ThreadID, a.MessageID, a.ParentID, requestRoot, a.RootID); err != nil {
		return a, err
	}
	return a, nil
}

func completionEvidence(c *oncallCase, job *oncallPersonaJob, meta parsedOncallMeta, failure string) (string, string) {
	trigger := nonEmpty(c.Title, "Persona 统一托管排障")
	if job != nil && strings.TrimSpace(job.TriggerText) != "" {
		trigger = job.TriggerText
	}
	if failure == "" && meta.evidenceBlocked(trigger) {
		failure = "关键证据未取得，请检查取证工具和查询权限后重试"
	}
	return trigger, failure
}

func (b *feishuBot) reviewCompletion(ctx context.Context, a completeArgs) (string, error) {
	c, err := b.store.GetCaseByRef(a.CaseRef)
	if err != nil || c == nil {
		return "", errors.New("case not found")
	}
	run, err := b.store.GetRun(a.RunID)
	if err != nil || run == nil || run.CaseID != c.ID {
		return "", errors.New("expected running run_id for case")
	}
	job, err := b.store.GetPersonaJobByRun(run.ID)
	if err != nil {
		return "", errDestination
	}
	var target string
	if job != nil {
		if job.ChatID != c.ChatID || job.ThreadID != c.ThreadID {
			return "", errDestination
		}
		target = job.ProgressMessageID
	}
	body, meta := parseAndStripOncallMeta(a.ReplyMarkdown)
	if a.UseBoundOutput {
		resolved, err := inspectBoundOutput(b.store, b.effectiveBrainDir(), c.ID, run, a.ReviewedHash, b.now().UnixMilli(), false)
		if err != nil {
			return "", err
		}
		_, _, inner, ok := findLastOncallMetaSpan(a.ReplyMarkdown)
		if !ok || a.Error != "" || a.ReviewedHash == "" || computeReportSnapshotHash(sanitizeReplyText(body, len(body)+1), inner) != resolved.ReportSHA256 {
			return "", errors.New("supply the exact reviewed reply_markdown including metadata and reviewed_hash before approval")
		}
	}
	clean, err := validateReviewedReport(body, a.Error, meta)
	if err != nil {
		return "", err
	}
	trigger, failure := completionEvidence(c, job, meta, strings.TrimSpace(a.Error))
	if strings.Contains(trigger, "已达与友军机器人") && !noReplyOnlyRe.MatchString(clean) {
		clean = stripFinalPeerBotMentions(clean, b.peerAtStripRe)
	}
	title := nonEmpty(meta.Title, c.Title)
	if err := checkVisible(title, a.SenderName); err != nil {
		return "", err
	}
	if err := b.verifyDestination(ctx, c.ChatID, c.ThreadID, run.TriggerMessageID, c.RootMessageID, target); err != nil {
		return "", err
	}
	return fmt.Sprintf("Complete %s run %s in %s topic=%s message=%s root=%s card=%s title=%q error=%q report=%q", c.ID, run.ID, c.ChatID, c.ThreadID, run.TriggerMessageID, c.RootMessageID, target, title, failure, clean), nil
}

func (b *feishuBot) outwardSummary(ctx context.Context, name string, raw []byte) (string, error) {
	switch name {
	case "feishuoncall_complete":
		var a completeArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", err
		}
		return b.reviewCompletion(ctx, a)
	case "feishuoncall_reply":
		var a oncallReplyReq
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", err
		}
		if err := b.verifyDestination(ctx, a.ChatID, a.ThreadID, a.ReplyToMessageID); err != nil {
			return "", err
		}
		if a.CaseRef != "" {
			c, err := b.store.GetCaseByRef(a.CaseRef)
			if err != nil || c == nil || c.ChatID != a.ChatID || c.ThreadID != a.ThreadID {
				return "", errDestination
			}
		}
		draft, err := b.prepareReply(ctx, a)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Reply to %s topic=%s message=%s in_thread=%t format=%s title=%q text=%q", a.ChatID, a.ThreadID, a.ReplyToMessageID, draft.inThread, draft.format, draft.title, draft.body), nil
	default:
		var a oncallDispatchReq
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", err
		}
		a, err := b.previewDispatch(ctx, a)
		if err != nil {
			return "", err
		}
		if err := checkVisible(a.Title, a.Text, a.SenderName); err != nil {
			return "", err
		}
		action := "Dispatch and send progress"
		if name == "feishuoncall_invite_and_dispatch" {
			action = "Invite bot if absent, dispatch and send progress"
		}
		return fmt.Sprintf("%s in %s topic=%s message=%s parent=%s root=%s case=%s title=%q text=%q", action, a.ChatID, a.ThreadID, a.MessageID, a.ParentID, a.RootID, a.CaseRef, nonEmpty(a.Title, truncRunesRaw(strings.Join(strings.Fields(a.Text), " "), 60)), a.Text), nil
	}
}

type replyDraft struct {
	format, title, body string
	inThread            bool
	members             []oncallReplyMention
	warnings            []string
}

// Preview and delivery use the same rendering and outbound checks. Resolve
// membership again at delivery so a departed member cannot be mentioned.
func (b *feishuBot) prepareReply(ctx context.Context, req oncallReplyReq) (*replyDraft, error) {
	d := &replyDraft{
		format:   nonEmpty(strings.ToLower(strings.TrimSpace(req.Format)), "markdown_card"),
		title:    sanitizeReplyText(req.Title, 80),
		body:     sanitizeReplyText(req.Text, lightReplyMaxLen),
		inThread: req.ThreadID != "" || req.ReplyInThread && strings.TrimSpace(req.ReplyToMessageID) != "",
	}
	if d.format != "markdown_card" && d.format != "text" {
		return nil, errors.New("invalid format: expected markdown_card or text")
	}
	if err := checkVisible(req.Text, req.Title); err != nil {
		return nil, err
	}
	if d.body == "" {
		return nil, errors.New("text is empty after sanitization")
	}
	if d.format == "markdown_card" {
		d.body = guardCardMarkdown(d.body)
	}
	d.members, d.warnings = b.resolveReplyMentions(ctx, strings.TrimSpace(req.ChatID), req.MentionNames, req.MentionOpenIDs)
	d.body = applyReplyMentions(d.body, d.format, d.members)
	if err := checkVisible(d.body, d.title); err != nil {
		return nil, err
	}
	return d, nil
}
