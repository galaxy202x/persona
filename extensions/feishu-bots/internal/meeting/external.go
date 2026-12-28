package meeting

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/proactive"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

// ExternalAutoJoinRequest carries a normalized external meeting auto-join trigger.
type ExternalAutoJoinRequest struct {
	MeetingNo     string
	Topic         string
	EventKey      string
	BotID         string
	Password      string
	SummaryChatID string
}

// ExternalAutoJoinResult describes the structured outcome of AutoJoinExternal.
// It never includes any bot credentials or tokens.
type ExternalAutoJoinResult struct {
	Joined    bool                 `json:"joined"`
	Status    string               `json:"status"` // joined | already_joined | duplicate_event | skipped | no_matching_bot | conflict | failed
	Reason    string               `json:"reason,omitempty"`
	BotID     string               `json:"bot_id,omitempty"`
	MeetingID string               `json:"meeting_id,omitempty"`
	Meeting   *store.MeetingRecord `json:"meeting,omitempty"`
}

// AutoJoinExternal evaluates configured bots against an externally triggered meeting
// notification (for example, a Hub-authenticated local HTTP request), enforcing:
//   - bounded, restart-resilient event_key deduplication (recorded only after a join
//     succeeds or when this extension already holds the meeting via single-bot arbitration),
//   - per-bot Enabled + Meeting.AutoJoin + credentials + MatchesTitle filtering,
//   - single-bot-per-meeting arbitration, and
//   - non-retryable conflict short-circuiting (such as Feishu error 121007).
func (m *Manager) AutoJoinExternal(
	ctx context.Context,
	req ExternalAutoJoinRequest,
	bots []store.BotConfig,
	clientOf func(store.BotConfig) *feishu.Client,
) ExternalAutoJoinResult {
	meetingNo := feishu.ExtractMeetingNo(req.MeetingNo)
	if meetingNo == "" {
		return ExternalAutoJoinResult{
			Joined: false,
			Status: "failed",
			Reason: fmt.Sprintf("invalid Feishu meeting number %q (expected 9 digits)", req.MeetingNo),
		}
	}
	topic := strings.TrimSpace(req.Topic)
	eventKey := strings.TrimSpace(req.EventKey)
	targetBotID := strings.TrimSpace(req.BotID)
	password := strings.TrimSpace(req.Password)
	summaryChatID := strings.TrimSpace(req.SummaryChatID)
	if summaryChatID != "" && !feishu.ValidChatID(summaryChatID) {
		return ExternalAutoJoinResult{
			Joined: false,
			Status: "failed",
			Reason: fmt.Sprintf("invalid Feishu summary_chat_id %q (expected oc_...)", req.SummaryChatID),
		}
	}
	now := m.now().UTC()

	// 1. Check event_key deduplication and serialize concurrent callers sharing the same event_key.
	if eventKey != "" {
		if m.claimOrDetectDuplicateExternalEvent(eventKey, now) {
			if summaryChatID != "" {
				m.backfillSummaryChatID(meetingNo, summaryChatID)
			}
			return ExternalAutoJoinResult{
				Joined: false,
				Status: "duplicate_event",
				Reason: "event_key already processed",
			}
		}
		defer m.releaseInFlightExternalEvent(eventKey)
	}

	// 2. Single-bot-per-meeting arbitration before touching Feishu APIs.
	// Only persist event_key when the meeting is confirmed active (not merely mid-join),
	// so a concurrent join failure never suppresses legitimate retries of another event_key.
	if summaryChatID != "" {
		m.backfillSummaryChatID(meetingNo, summaryChatID)
	}
	if holderBotID, holderMeetingID, holderRec, active, held := m.meetingHolder(meetingNo); held {
		if active && eventKey != "" {
			m.recordExternalEvent(eventKey, now)
		}
		reason := fmt.Sprintf("meeting %s is already attended by bot %q", meetingNo, holderBotID)
		if !active {
			reason = fmt.Sprintf("meeting %s is currently being joined by bot %q", meetingNo, holderBotID)
		}
		res := ExternalAutoJoinResult{
			Joined:    false,
			Status:    "already_joined",
			Reason:    reason,
			BotID:     holderBotID,
			MeetingID: holderMeetingID,
		}
		if holderRec != nil {
			cp := *holderRec
			res.Meeting = &cp
		}
		return res
	}

	// 3. Targeted bot mode: evaluate only req.BotID and return structured skipped results.
	if targetBotID != "" {
		var bot store.BotConfig
		found := false
		for _, candidate := range bots {
			if candidate.ID == targetBotID {
				bot = candidate
				found = true
				break
			}
		}
		if !found {
			return ExternalAutoJoinResult{
				Joined: false,
				Status: "skipped",
				BotID:  targetBotID,
				Reason: fmt.Sprintf("bot %q not found", targetBotID),
			}
		}
		if reason := m.checkExternalBotEligibility(bot, topic, clientOf); reason != "" {
			return ExternalAutoJoinResult{
				Joined: false,
				Status: "skipped",
				BotID:  bot.ID,
				Reason: reason,
			}
		}
		client := clientOf(bot)
		if client == nil {
			return ExternalAutoJoinResult{
				Joined: false,
				Status: "skipped",
				BotID:  bot.ID,
				Reason: "bot has no available Feishu client",
			}
		}
		return m.attemptExternalJoin(ctx, bot, client, meetingNo, password, topic, eventKey, summaryChatID, now)
	}

	// 4. Auto-select mode: walk bots in deterministic ID order and try the first eligible bot.
	ordered := append([]store.BotConfig(nil), bots...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })

	var lastFail *ExternalAutoJoinResult
	var skipReasons []string
	for _, bot := range ordered {
		if !bot.Enabled || !bot.Meeting.AutoJoin {
			continue
		}
		if !MatchesTitle(bot.Meeting, topic) {
			skipReasons = append(skipReasons, fmt.Sprintf("%s: title_mismatch", bot.ID))
			continue
		}
		if reason := m.checkExternalBotReady(bot); reason != "" {
			skipReasons = append(skipReasons, fmt.Sprintf("%s: %s", bot.ID, reason))
			continue
		}
		client := clientOf(bot)
		if client == nil {
			skipReasons = append(skipReasons, fmt.Sprintf("%s: client_unavailable", bot.ID))
			continue
		}

		res := m.attemptExternalJoin(ctx, bot, client, meetingNo, password, topic, eventKey, summaryChatID, now)
		if res.Joined || res.Status == "already_joined" || res.Status == "conflict" {
			return res
		}
		cp := res
		lastFail = &cp
	}

	if lastFail != nil {
		return *lastFail
	}

	reason := "no enabled auto-join bot matched this meeting"
	if len(skipReasons) > 0 {
		reason = "no eligible bot matched: " + strings.Join(skipReasons, "; ")
	}
	return ExternalAutoJoinResult{
		Joined: false,
		Status: "no_matching_bot",
		Reason: reason,
	}
}

func (m *Manager) checkExternalBotEligibility(bot store.BotConfig, topic string, clientOf func(store.BotConfig) *feishu.Client) string {
	if !bot.Enabled {
		return "bot is disabled"
	}
	if !bot.Meeting.AutoJoin {
		return "bot has meeting auto_join disabled"
	}
	if !MatchesTitle(bot.Meeting, topic) {
		return "meeting topic does not match bot title rules"
	}
	if reason := m.checkExternalBotReady(bot); reason != "" {
		return reason
	}
	if clientOf == nil {
		return "Feishu client provider unavailable"
	}
	return ""
}

func (m *Manager) checkExternalBotReady(bot store.BotConfig) string {
	if strings.TrimSpace(bot.AppID) == "" {
		return "missing app_id"
	}
	if strings.TrimSpace(bot.AppSecret) == "" {
		return "missing app_secret"
	}
	if store.IsSealed(bot.AppSecret) || (m.store != nil && m.store.BotSecretError(bot.ID) != "") {
		return "credentials_locked"
	}
	return ""
}

func (m *Manager) attemptExternalJoin(
	ctx context.Context,
	bot store.BotConfig,
	client *feishu.Client,
	meetingNo, password, topic, eventKey, summaryChatID string,
	now time.Time,
) ExternalAutoJoinResult {
	rec, err := m.JoinByNumberWithOptions(ctx, bot, client, meetingNo, password, topic, JoinOptions{
		SummaryChatID: summaryChatID,
	})
	if err == nil {
		if eventKey != "" {
			m.recordExternalEvent(eventKey, now)
		}
		cp := sanitizePublicMeetingRecord(rec)
		return ExternalAutoJoinResult{
			Joined:    true,
			Status:    "joined",
			BotID:     bot.ID,
			MeetingID: rec.MeetingID,
			Meeting:   &cp,
		}
	}

	// If another goroutine won single-bot arbitration for this meeting while we were preparing,
	// report already_joined; record event_key only if that holder is already active in the meeting.
	if summaryChatID != "" {
		m.backfillSummaryChatID(meetingNo, summaryChatID)
	}
	if holderBotID, holderMeetingID, holderRec, active, held := m.meetingHolder(meetingNo); held {
		if active && eventKey != "" {
			m.recordExternalEvent(eventKey, now)
		}
		reason := fmt.Sprintf("meeting %s is already attended by bot %q", meetingNo, holderBotID)
		if !active {
			reason = fmt.Sprintf("meeting %s is currently being joined by bot %q", meetingNo, holderBotID)
		}
		res := ExternalAutoJoinResult{
			Joined:    false,
			Status:    "already_joined",
			Reason:    reason,
			BotID:     holderBotID,
			MeetingID: holderMeetingID,
		}
		if holderRec != nil {
			cp := *holderRec
			res.Meeting = &cp
		}
		return res
	}

	// Non-retryable conflict (e.g. Feishu 121007: meeting already has a bot):
	// stop trying additional bots and do NOT mark event_key as processed.
	if isNonRetryableJoinConflict(err) {
		return ExternalAutoJoinResult{
			Joined: false,
			Status: "conflict",
			BotID:  bot.ID,
			Reason: err.Error(),
		}
	}

	return ExternalAutoJoinResult{
		Joined: false,
		Status: "failed",
		BotID:  bot.ID,
		Reason: err.Error(),
	}
}

func isNonRetryableJoinConflict(err error) bool {
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code == codeMeetingAlreadyHasBot
	}
	return false
}

func sanitizePublicMeetingRecord(rec store.MeetingRecord) store.MeetingRecord {
	pub := rec.Public()
	if pub.Error != "" {
		pub.Error = proactive.SanitizeOutbound(pub.Error)
	}
	if pub.Summary != "" {
		pub.Summary = proactive.SanitizeOutbound(pub.Summary)
	}
	return pub
}

func (m *Manager) meetingHolder(meetingNo string) (botID string, meetingID string, rec *store.MeetingRecord, active bool, held bool) {
	m.mu.Lock()
	holder := m.activeByMeeting[meetingNo]
	holderBot, joining := m.joiningByMeeting[meetingNo]
	m.mu.Unlock()
	if holder != nil {
		cp := sanitizePublicMeetingRecord(holder.recordSnapshot())
		return holder.bot.ID, cp.MeetingID, &cp, true, true
	}
	if joining {
		return holderBot, "", nil, false, true
	}
	return "", "", nil, false, false
}

// claimOrDetectDuplicateExternalEvent returns true if eventKey is already processed
// (within externalEventRetention) or currently being processed by a concurrent request.
// Otherwise it marks eventKey in-flight and returns false.
func (m *Manager) claimOrDetectDuplicateExternalEvent(eventKey string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExternalEventsLocked(now)
	if _, inFlight := m.inFlightExtEvents[eventKey]; inFlight {
		return true
	}
	if at, seen := m.seenExternalEvts[eventKey]; seen && now.Sub(at) < externalEventRetention {
		return true
	}
	if m.store != nil && m.store.HasExternalMeetingEvent(eventKey, now, externalEventRetention) {
		m.seenExternalEvts[eventKey] = now
		return true
	}
	m.inFlightExtEvents[eventKey] = struct{}{}
	return false
}

func (m *Manager) releaseInFlightExternalEvent(eventKey string) {
	m.mu.Lock()
	delete(m.inFlightExtEvents, eventKey)
	m.mu.Unlock()
}

func (m *Manager) recordExternalEvent(eventKey string, now time.Time) {
	m.mu.Lock()
	m.pruneExternalEventsLocked(now)
	m.seenExternalEvts[eventKey] = now
	if len(m.seenExternalEvts) > maxExternalEventEntries {
		type kv struct {
			k string
			t time.Time
		}
		all := make([]kv, 0, len(m.seenExternalEvts))
		for k, t := range m.seenExternalEvts {
			all = append(all, kv{k: k, t: t})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].t.Equal(all[j].t) {
				return all[i].k < all[j].k
			}
			return all[i].t.Before(all[j].t)
		})
		for _, item := range all[:len(all)-maxExternalEventEntries] {
			delete(m.seenExternalEvts, item.k)
		}
	}
	st := m.store
	m.mu.Unlock()

	if st != nil {
		if err := st.RecordExternalMeetingEvent(eventKey, now, externalEventRetention, maxExternalEventEntries); err != nil {
			m.logf("feishu-bots: persist external meeting event key %q failed: %v", eventKey, err)
		}
	}
}

func (m *Manager) pruneExternalEventsLocked(now time.Time) {
	if len(m.seenExternalEvts) == 0 {
		return
	}
	cutoff := now.Add(-externalEventRetention)
	for k, at := range m.seenExternalEvts {
		if !at.After(cutoff) {
			delete(m.seenExternalEvts, k)
		}
	}
}
