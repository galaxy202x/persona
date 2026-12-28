package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/guestworkspace"
	"github.com/nwverse/persona/server/internal/rpc"
)

func parseConfig(raw json.RawMessage) config {
	var in struct {
		guestPolicy
		People        ruleRows      `json:"guest_sender_rules"`
		Rooms         ruleRows      `json:"guest_group_rules"`
		Enabled       bool          `json:"guest_dm_enabled"`
		Mode          string        `json:"guest_dm_mode"`
		Senders       []string      `json:"guest_dm_allowed_senders"`
		Chats         []string      `json:"guest_dm_allowed_chats"`
		Projects      []string      `json:"guest_dm_project_summaries"`
		Topics        []string      `json:"guest_dm_topic_summaries"`
		Memory        []string      `json:"guest_dm_memory_files"`
		MainSummaries []string      `json:"guest_dm_main_chat_summaries"`
		OwnerNote     string        `json:"guest_dm_owner_note"`
		VisitorRules  []visitorRule `json:"guest_dm_visitor_rules"`
		ReadOnlyTools bool          `json:"guest_dm_readonly_tools"`
		FullSession   bool          `json:"guest_dm_full_session"`
		Review        string        `json:"guest_dm_review"`
		ReviewError   string        `json:"guest_dm_on_review_error"`
		ReviewPrompt  string        `json:"guest_dm_review_prompt"`
		GuestPrompt   string        `json:"guest_dm_prompt"`
		HoldNotice    string        `json:"guest_dm_hold_notice"`
		Hourly        int           `json:"guest_dm_per_sender_hourly"`
		Daily         int           `json:"guest_dm_per_sender_daily"`
		QuestionMax   int           `json:"guest_dm_question_max_chars"`
		AnswerMax     int           `json:"guest_dm_max_answer_chars"`
		IdleHours     int           `json:"guest_dm_conversation_idle_hours"`
	}
	if len(raw) > 0 {
		if json.Unmarshal(raw, &in) != nil {
			return config{mode: modeOff}
		}
	}
	c := config{policy: in.guestPolicy, enabled: in.Enabled, mode: in.Mode, senders: map[string]bool{}, chats: map[string]bool{},
		projects: normalizeSummarySlugs(in.Projects), topics: normalizeSummarySlugs(in.Topics),
		memory: in.Memory, mainSummaries: in.MainSummaries,
		ownerNote: in.OwnerNote, visitorRules: normalizeVisitorRules(in.VisitorRules),
		readonlyTools: in.ReadOnlyTools, fullSession: in.FullSession,
		review: in.Review, reviewError: in.ReviewError, reviewPrompt: strings.TrimSpace(in.ReviewPrompt),
		guestPrompt: strings.TrimSpace(in.GuestPrompt),
		holdNotice:  strings.TrimSpace(in.HoldNotice), hourly: in.Hourly, daily: in.Daily,
		questionMax: in.QuestionMax, answerMax: in.AnswerMax, idleHours: in.IdleHours}
	if !c.rules.load(in.People, in.Rooms) ||
		(c.rules.active() && (len(in.Senders) > 32 || !validIDs(in.Chats) || !validIDs(in.Excluded) || !validIDs(in.Groups) || !slices.Contains([]string{"", "off", "allowlist", "all_except"}, in.Scope))) {
		return config{mode: modeOff}
	}
	for _, id := range in.Senders {
		if id = strings.TrimSpace(id); id != "" {
			c.senders[id] = true
		}
	}
	for _, id := range in.Chats {
		if id = strings.TrimSpace(id); id != "" {
			c.chats[id] = true
		}
	}
	if c.mode == "" {
		c.mode = modeOff
	}
	if c.review == "" {
		c.review = "model_and_rules"
	}
	if c.reviewError == "" {
		c.reviewError = "confirm"
	}
	if c.hourly <= 0 {
		c.hourly = defaultHourly
	}
	if c.daily <= 0 {
		c.daily = defaultDaily
	}
	if c.questionMax <= 0 {
		c.questionMax = questionMax
	}
	if c.answerMax <= 0 {
		c.answerMax = answerMax
	}
	if c.idleHours <= 0 {
		c.idleHours = defaultIdleHours
	}
	return c
}

// normalizeSummarySlugs trims entries, drops blanks and duplicates while preserving order, and enforces maxSummarySlugs.
// Returning a fresh slice (or nil when empty) avoids sharing backing arrays with decoded config input.
func normalizeSummarySlugs(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	limit := min(len(in), maxSummarySlugs)
	seen := make(map[string]bool, limit)
	out := make([]string, 0, limit)
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if len(out) == maxSummarySlugs {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// normalizeVisitorRules drops empty rules and trims the ids; malformed entries are ignored rather than widening access.
func normalizeVisitorRules(in []visitorRule) []visitorRule {
	out := make([]visitorRule, 0, len(in))
	for _, r := range in {
		r.Sender = strings.TrimSpace(r.Sender)
		r.Chat = strings.TrimSpace(r.Chat)
		r.Rules = strings.TrimSpace(r.Rules)
		if r.Sender == "" || r.Rules == "" {
			continue
		}
		out = append(out, r)
	}
	return out
}

// rulesFor returns the exact sender+chat rule, then a sender-wide rule (empty chat), then "".
func (c config) rulesFor(sender, chat string) string {
	for _, r := range c.visitorRules {
		if r.Sender == sender && r.Chat == chat {
			return r.Rules
		}
	}
	for _, r := range c.visitorRules {
		if r.Sender == sender && r.Chat == "" {
			return r.Rules
		}
	}
	return ""
}

func (p guestPolicy) topics(sender string) (string, string) {
	allow, deny := p.Allow, p.Deny
	for _, rule := range p.Overrides {
		if strings.TrimSpace(rule.Sender) == sender {
			if strings.TrimSpace(rule.Allow) != "" {
				allow = rule.Allow
			}
			if strings.TrimSpace(rule.Deny) != "" {
				deny = rule.Deny
			}
			break
		}
	}
	return allow, deny
}

func (p guestPolicy) groupAllowed(chat string) bool {
	switch p.Scope {
	case "", "allowlist":
		return len(p.Groups) <= 32 && slices.Contains(p.Groups, chat)
	case "all_except":
		if len(p.Excluded) > 32 {
			return false
		}
		for _, id := range p.Excluded {
			if id = strings.TrimSpace(id); id == "" || id == chat {
				return false
			}
		}
		return true
	}
	return false
}

func (c config) forMessage(m message) config {
	if m.Guest == nil {
		return c
	}
	return c.resolve(m.Guest.SenderID, m.ChatID, m.ChatKind == string(channel.ChatKindGroup))
}

func admission(c config, m message) string {
	return c.forMessage(m).validate(m)
}

func (c config) validate(m message) string {
	if !c.enabled || c.mode == "" || c.mode == modeOff {
		return "off"
	}
	if c.mode != modeShadow && c.mode != modeConfirm && c.mode != modeAuto {
		return "bad_mode"
	}
	group := m.ChatKind == string(channel.ChatKindGroup)
	if m.Guest == nil || m.Owner == nil || *m.Owner || (!group && m.ChatKind != string(channel.ChatKindDirect)) || (group && !c.policy.groupAllowed(m.ChatID)) {
		return "not_guest_dm"
	}
	g := m.Guest
	if g.Version == 3 && !c.rules.active() {
		return "bad_descriptor"
	}
	if group {
		if (g.Version != 2 && g.Version != 3) || g.Trigger != "mention" || strings.TrimSpace(m.TopicRoot) != m.TopicRoot || m.TopicRoot == "" || m.TopicRoot == "0" || len(m.TopicRoot) > 256 || strings.ContainsAny(m.TopicRoot, ":\r\n") {
			return "bad_descriptor"
		}
	} else if (g.Version != guestVersion && g.Version != 2 && g.Version != 3) || (g.Trigger != "agent" && g.Trigger != "mention" && !(g.Version >= 2 && c.policy.Plain && g.Trigger == "plain")) {
		return "bad_descriptor"
	}
	if m.ID == "" || g.RequestID != m.ID || g.ChatID != m.ChatID || m.ChatID == "" || g.SenderID == "" || g.SenderID == "me" {
		return "bad_identity"
	}
	if !c.senders[g.SenderID] || len(c.senders) == 0 {
		return "sender_not_allowed"
	}
	if !group && len(c.chats) > 0 && !c.chats[m.ChatID] {
		return "chat_not_allowed"
	}
	if m.Context != "" || m.Quote != "" || m.Forward != "" || m.Thread != "" || m.Topic != "" ||
		len(m.Images) != 0 || len(m.Files) != 0 {
		return "unsupported_context"
	}
	question := strings.TrimSpace(m.Text)
	if question == "" || utf8.RuneCountInString(question) > c.questionMax {
		return "bad_question"
	}
	if c.reviewError != "confirm" && c.reviewError != "block" || c.review != "rules" && c.review != "model_and_rules" {
		return "bad_review_policy"
	}
	return ""
}

func (s *Service) init() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]seenRequest{}
	}
	if s.hours == nil {
		s.hours = map[string][]time.Time{}
	}
	if s.days == nil {
		s.days = map[string][]time.Time{}
	}
	if s.running == nil {
		s.running = map[string]bool{}
	}
}

// Take reserves one request: "", duplicate, ignored, busy or rate_limited. A duplicate of an admitted or still
// pending request is an idempotent receipt; a duplicate of a topic-gate miss stays ignored.
func (s *Service) Take(key, messageID string, now time.Time, hourly, daily int) string {
	s.init()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, req := range s.seen {
		if now.Sub(req.at) > 24*time.Hour {
			delete(s.seen, id)
		}
	}
	if req, ok := s.seen[messageID]; ok {
		if req.outcome == seenIgnored {
			return "ignored"
		}
		return "duplicate"
	}
	if s.running[key] {
		return "busy"
	}
	hour := s.hours[key]
	for len(hour) > 0 && now.Sub(hour[0]) >= time.Hour {
		hour = hour[1:]
	}
	day := s.days[key]
	for len(day) > 0 && now.Sub(day[0]) >= 24*time.Hour {
		day = day[1:]
	}
	if len(hour) >= hourly || len(day) >= daily {
		s.hours[key], s.days[key] = hour, day
		return "rate_limited"
	}
	s.seen[messageID] = seenRequest{at: now, outcome: seenPending}
	s.hours[key] = append(hour, now)
	s.days[key] = append(day, now)
	s.running[key] = true
	return ""
}

// outcome reports the recorded state of a message id, or "" when it is unknown or expired.
func (s *Service) outcome(messageID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req, ok := s.seen[messageID]; ok {
		return req.outcome
	}
	return ""
}

// rememberSource binds a newly reserved request to the channel contribution it was verified on.
func (s *Service) rememberSource(messageID, channelID string) {
	if channelID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if req, ok := s.seen[messageID]; ok {
		req.channel = channelID
		s.seen[messageID] = req
	}
}

// RequestSource returns the verified channel for an admitted request, so later
// audit and reply callbacks use the same source. Unknown requests (for example
// after a process restart) report false rather than guessing a name.
func (s *Service) RequestSource(messageID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.seen[messageID]
	if !ok || req.channel == "" {
		return "", false
	}
	return req.channel, true
}

// MarkAdmitted records that the assistant accepted the request. A later transport retry then receives the same
// positive acknowledgement without starting another turn.
func (s *Service) MarkAdmitted(messageID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req, ok := s.seen[messageID]; ok {
		req.outcome = seenAdmitted
		s.seen[messageID] = req
	}
}

// MarkIgnored records that the topic gate deliberately did not start a turn, so retries keep the silent semantics.
func (s *Service) MarkIgnored(messageID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req, ok := s.seen[messageID]; ok {
		req.outcome = seenIgnored
		s.seen[messageID] = req
	}
}

// Release forgets an assistant rejection so a retry of the same id is not a duplicate and the failed hand-over does
// not consume quota.
func (s *Service) Release(key, messageID string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req, ok := s.seen[messageID]; ok && req.at.Equal(at) {
		delete(s.seen, messageID)
	}
	s.hours[key] = dropTime(s.hours[key], at)
	s.days[key] = dropTime(s.days[key], at)
}

func dropTime(list []time.Time, at time.Time) []time.Time {
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Equal(at) {
			return append(list[:i:i], list[i+1:]...)
		}
	}
	return list
}

// Done clears the in-flight reservation.
func (s *Service) Done(key string) {
	s.mu.Lock()
	delete(s.running, key)
	s.mu.Unlock()
}

// HourlyCount returns the current hour bucket length for focused integration assertions.
func (s *Service) HourlyCount(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.hours[key])
}

// A guarded refusal must not open the connector's local answer guard.
func (m message) refused() error {
	if m.Guest != nil && m.Guest.Version >= 2 {
		return &rpc.Error{Code: assistantwire.CodeGuestIgnored, Message: "not_admitted"}
	}
	return nil
}

// Receive handles one plugin channel.receive only after the manager's own policy admits it. It never issues an owner
// action and never calls the ordinary channels.receive path. channelID is the verified contribution the call arrived on.
func (s *Service) Receive(ctx context.Context, h Host, channelID string, raw json.RawMessage) (bool, error) {
	var m message
	if err := json.Unmarshal(raw, &m); err != nil {
		return true, err
	}
	cfg := parseConfig(h.ConfigRaw()).forMessage(m)
	if why := cfg.validate(m); why != "" {
		if why != "off" && why != "sender_not_allowed" && why != "not_guest_dm" {
			h.Audit("refused", why, map[string]any{"chat_id": m.ChatID, "request_id": m.ID})
		}
		return true, m.refused()
	}
	key := m.Guest.SenderID + "/" + m.ChatID
	now := time.Now().UTC()
	switch why := s.Take(key, m.ID, now, cfg.hourly, cfg.daily); why {
	case "":
		s.rememberSource(m.ID, channelID)
	case "busy":
		h.Audit("refused", guestBusy, map[string]any{"chat_id": m.ChatID, "request_id": m.ID})
		return true, &rpc.Error{Code: assistantwire.CodeGuestBusy, Message: "another visitor request is being handed over"}
	case "duplicate":
		// The first hand-over already reserved this message id and may have started its turn; its receipt can be
		// lost on the transport. Recover the same positive acknowledgement so the connector binds the answer target
		// to this request, without calling the assistant a second time.
		h.Audit("duplicate", "", map[string]any{"chat_id": m.ChatID, "request_id": m.ID})
		return true, nil
	default:
		// "ignored" repeats a topic-gate miss and "rate_limited" a throttled request: both stay silent to the
		// connector's answer guard.
		h.Audit("refused", why, map[string]any{"chat_id": m.ChatID, "request_id": m.ID})
		return true, m.refused()
	}
	defer s.Done(key)
	expiresAt := time.Now().Add(30 * time.Minute)
	turn := cfg.guestTurn(m, expiresAt)
	if turn.Group || m.Guest.Trigger == "plain" {
		turn.FullSession = false
	} else if wh, ok := h.(WorkspaceHost); ok {
		if revision, tools, autoSend, granted := s.WorkspaceBinding(ctx, wh, m.Guest.SenderID, m.ChatID, m.ID); granted {
			if turn.Mode != modeShadow {
				turn.Mode = modeConfirm
			}
			turn.WorkspaceRevision = revision
			turn.WorkspaceTools = tools
			turn.WorkspaceAutoSend = autoSend
			turn.ExpiresAt = time.Now().Add(guestworkspace.GuestDuration + 20*time.Second)
		}
	}
	h.Audit("triggered", "", map[string]any{
		"chat_id": m.ChatID, "sender_id": m.Guest.SenderID, "request_id": m.ID, "mode": cfg.mode,
	})
	err := h.CallAssistant(ctx, turn)
	if err != nil {
		var ignored *rpc.Error
		if errors.As(err, &ignored) && ignored.Code == assistantwire.CodeGuestIgnored {
			reason := "topic_error"
			if ignored.Message == "topic_miss" {
				reason = "topic_miss"
			}
			h.Audit("ignored", reason, map[string]any{"request_id": m.ID})
			s.MarkIgnored(m.ID)
			return true, err
		}
		s.Release(key, m.ID, now)
		reason := "assistant_unavailable"
		var re *rpc.Error
		if errors.As(err, &re) && (re.Code == assistantwire.CodeGuestBusy || re.Code == assistantwire.CodeGuestStartRefused) {
			reason = re.Code
		}
		h.Audit("failed", reason, map[string]any{"request_id": m.ID})
		return true, err
	}
	// The assistant accepted the request. Keep the id as admitted so a retried receipt is idempotent.
	s.MarkAdmitted(m.ID)
	return true, nil
}

// guestTurn builds one admitted turn with defensively cloned slices. Owner-selected direct-DM project/topic
// summaries stay as a bounded deterministic baseline alongside the read-only tool tier, and are omitted in groups.
func (c config) guestTurn(m message, expiresAt time.Time) assistantwire.LarkxDMGuestTurn {
	turn := assistantwire.LarkxDMGuestTurn{
		RequestID: assistantwire.LarkxDMRequestID(m.ID), MessageID: assistantwire.LarkxDMRequestID(m.ID),
		ChatID: assistantwire.LarkxDMRequestChatID(m.ChatID), SenderID: assistantwire.LarkxDMSenderID(m.Guest.SenderID),
		Question: strings.TrimSpace(m.Text), Mode: c.mode, TopicRoot: strings.TrimSpace(m.TopicRoot),
		ProjectSlugs: slices.Clone(c.projects), TopicSlugs: slices.Clone(c.topics),
		MemoryFiles: slices.Clone(c.memory), MainSummaries: slices.Clone(c.mainSummaries), OwnerNote: c.ownerNote,
		VisitorRules: c.rulesFor(m.Guest.SenderID, m.ChatID), ReadOnlyTools: c.readonlyTools, FullSession: c.fullSession,
		Review:        c.review,
		OnReviewError: c.reviewError, ReviewPrompt: c.reviewPrompt,
		GuestPrompt: c.guestPrompt, HoldNotice: c.holdNotice,
		MaxAnswer: c.answerMax, IdleHours: c.idleHours, ExpiresAt: expiresAt,
	}
	// New triggers never inherit a full session or a direct-chat workspace grant.
	turn.Group = m.ChatKind == string(channel.ChatKindGroup)
	turn.TopicAllow, turn.TopicDeny = c.policy.topics(m.Guest.SenderID)
	turn.Guarded = turn.Group || m.Guest.Trigger == "plain" || turn.TopicAllow != "" || turn.TopicDeny != ""
	if turn.Group {
		turn.ProjectSlugs, turn.TopicSlugs = nil, nil
		turn.MemoryFiles, turn.MainSummaries = nil, nil
	}
	return turn
}

// Audit forwards assistant metadata with the fixed larkx_dm_ prefix. No question or draft is accepted.
func Audit(h Host, a assistantwire.LarkxDMGuestAudit) {
	if a.Action == "" || len(a.Action) > 40 {
		return
	}
	h.Audit(a.Action, a.Reason, map[string]any{"chat_id": a.ChatID, "sender_id": a.SenderID,
		"request_id": a.Request, "session_id": a.Session})
}
