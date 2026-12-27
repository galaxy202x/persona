package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/meeting"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/proactive"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (s *Service) handleMCPTools(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "call":
		var req wire.MCPToolCallParams
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		switch req.Contribution.String() {
		case "feishubots_list":
			return s.toolList(json.RawMessage(req.Args))
		case "feishubots_register_status":
			return s.toolRegisterStatus(ctx, json.RawMessage(req.Args))
		case "feishubots_meeting_transcript":
			return s.toolMeetingTranscript(json.RawMessage(req.Args))
		case "feishubots_upsert_bot", "feishubots_delete_bot", "feishubots_set_rule", "feishubots_join_meeting", "feishubots_register_start":
			return nil, &ext.Error{Code: wire.ErrorCodeUnsupported, Message: req.Contribution.String() + " is a write tool; use mcp_tools.describe + mcp_tools.do"}
		default:
			return nil, ext.NoContribution(req.Contribution.String())
		}

	case "describe":
		var req wire.MCPToolCallParams
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		return s.describeWriteTool(req.Contribution.String(), json.RawMessage(req.Args))

	case "do":
		var req wire.MCPToolDoParams
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		if req.RequestID == "" {
			return nil, &ext.Error{Code: "invalid", Message: "request_id is required"}
		}
		return s.doWriteTool(ctx, req.Contribution.String(), json.RawMessage(req.Args), req.RequestID.String())

	default:
		return nil, ext.UnknownMethod(ext.MCPToolsNamespace + "." + method)
	}
}

func (s *Service) describeWriteTool(name string, args json.RawMessage) (wire.MCPToolDescribeResult, error) {
	switch name {
	case "feishubots_upsert_bot":
		var in struct {
			BotID string `json:"bot_id"`
			Name  string `json:"name"`
		}
		if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.BotID) == "" {
			return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: "bot_id is required"}
		}
		label := strings.TrimSpace(in.Name)
		if label == "" {
			label = in.BotID
		}
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Create or update Feishu bot %q (%s) configuration and reconnect its long connection.", label, in.BotID),
		}, nil

	case "feishubots_delete_bot":
		var in struct {
			BotID string `json:"bot_id"`
		}
		if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.BotID) == "" {
			return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: "bot_id is required"}
		}
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Stop and delete Feishu bot %q along with its stored credentials and routes.", in.BotID),
		}, nil

	case "feishubots_set_rule":
		var in struct {
			BotID  string `json:"bot_id"`
			RuleID string `json:"rule_id"`
			ChatID string `json:"chat_id"`
			Mode   string `json:"mode"`
			Delete bool   `json:"delete"`
		}
		if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.BotID) == "" || strings.TrimSpace(in.RuleID) == "" {
			return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: "bot_id and rule_id are required"}
		}
		if in.Delete {
			return wire.MCPToolDescribeResult{
				Summary: fmt.Sprintf("Delete proactive rule %q from Feishu bot %q.", in.RuleID, in.BotID),
			}, nil
		}
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Save proactive rule %q (chat=%s, mode=%s) on Feishu bot %q.", in.RuleID, in.ChatID, in.Mode, in.BotID),
		}, nil

	case "feishubots_join_meeting":
		var in struct {
			BotID          string `json:"bot_id"`
			MeetingNo      string `json:"meeting_no"`
			SummaryChatID  string `json:"summary_chat_id"`
			LeaveMeetingID string `json:"leave_meeting_id"`
		}
		if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.BotID) == "" {
			return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: "bot_id is required"}
		}
		if strings.TrimSpace(in.LeaveMeetingID) != "" {
			return wire.MCPToolDescribeResult{
				Summary: fmt.Sprintf("Have Feishu bot %q leave meeting %s.", in.BotID, in.LeaveMeetingID),
			}, nil
		}
		if strings.TrimSpace(in.MeetingNo) == "" {
			return wire.MCPToolDescribeResult{
				Summary: fmt.Sprintf("List recent Feishu meetings for bot %q.", in.BotID),
			}, nil
		}
		if chatID := strings.TrimSpace(in.SummaryChatID); chatID != "" {
			if !feishu.ValidChatID(chatID) {
				return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: "summary_chat_id must be a valid Feishu chat_id starting with oc_"}
			}
			return wire.MCPToolDescribeResult{
				Summary: fmt.Sprintf("Have Feishu bot %q join live Feishu meeting %s and deliver summary to group %s.", in.BotID, in.MeetingNo, chatID),
			}, nil
		}
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Have Feishu bot %q join live Feishu meeting %s.", in.BotID, in.MeetingNo),
		}, nil

	case "feishubots_register_start":
		var in struct {
			BotID             string `json:"bot_id"`
			Name              string `json:"name"`
			Domain            string `json:"domain"`
			AppID             string `json:"app_id"`
			EnableGroupAllMsg bool   `json:"enable_group_all_msg"`
			EnableMeeting     bool   `json:"enable_meeting"`
		}
		if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.BotID) == "" {
			return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: "bot_id is required"}
		}
		label := strings.TrimSpace(in.Name)
		if label == "" {
			label = in.BotID
		}
		region := feishu.NormalizeRegion(in.Domain)
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Start one-click Feishu (%s) device-code app registration for bot %q (%s) and launch background polling.", region, label, in.BotID),
		}, nil

	case "feishubots_list", "feishubots_register_status", "feishubots_meeting_transcript":
		return wire.MCPToolDescribeResult{}, &ext.Error{Code: wire.ErrorCodeUnsupported, Message: name + " is a read-only tool; use mcp_tools.call"}

	default:
		return wire.MCPToolDescribeResult{}, ext.NoContribution(name)
	}
}

func requestKey(name string, args json.RawMessage) string {
	var canonical any
	normalized := args
	if json.Unmarshal(args, &canonical) == nil {
		if b, err := json.Marshal(canonical); err == nil {
			normalized = b
		}
	}
	sum := sha256.Sum256(append([]byte(name+"\x00"), normalized...))
	return hex.EncodeToString(sum[:])
}

// doWriteTool executes an approved write once per request_id.
// Receipts are recorded ONLY after successful execution; a failed attempt is never marked completed,
// and reusing a completed request_id with different tool/arguments returns a conflict error.
func (s *Service) doWriteTool(ctx context.Context, name string, args json.RawMessage, reqID string) (wire.MCPToolCallResult, error) {
	key := requestKey(name, args)

	s.mu.Lock()
	if prev, ok := s.receipts[reqID]; ok {
		s.mu.Unlock()
		if prev.key != key {
			return wire.MCPToolCallResult{}, &ext.Error{
				Code:    "conflict",
				Message: fmt.Sprintf("request_id %q was already used with different tool arguments", reqID),
			}
		}
		return prev.result, nil
	}
	s.mu.Unlock()

	var (
		res wire.MCPToolCallResult
		err error
	)
	switch name {
	case "feishubots_upsert_bot":
		res, err = s.toolUpsertBot(args)
	case "feishubots_delete_bot":
		res, err = s.toolDeleteBot(args)
	case "feishubots_set_rule":
		res, err = s.toolSetRule(args)
	case "feishubots_join_meeting":
		res, err = s.toolJoinMeeting(ctx, args)
	case "feishubots_register_start":
		res, err = s.toolRegisterStart(ctx, args)
	case "feishubots_list", "feishubots_register_status", "feishubots_meeting_transcript":
		return wire.MCPToolCallResult{}, &ext.Error{Code: wire.ErrorCodeUnsupported, Message: name + " is a read-only tool; use mcp_tools.call"}
	default:
		return wire.MCPToolCallResult{}, ext.NoContribution(name)
	}
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}

	s.mu.Lock()
	if len(s.receipts) > 1000 {
		clear(s.receipts)
	}
	s.receipts[reqID] = writeReceipt{key: key, result: res}
	s.mu.Unlock()
	return res, nil
}

func mcpJSON(v any) (wire.MCPToolCallResult, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	return wire.MCPToolCallResult{Text: string(b)}, nil
}

func (s *Service) toolList(args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID string `json:"bot_id"`
	}
	if len(args) > 0 {
		_ = json.Unmarshal(args, &in)
	}
	type regSummary struct {
		Status          string `json:"status"`
		Region          string `json:"region"`
		VerificationURL string `json:"verification_url,omitempty"`
		UserCode        string `json:"user_code,omitempty"`
		ExpiresAt       string `json:"expires_at,omitempty"`
		IntervalSec     int    `json:"interval_sec,omitempty"`
		AppID           string `json:"app_id,omitempty"`
		OwnerOpenID     string `json:"owner_open_id,omitempty"`
		ConfigureNote   string `json:"configure_note,omitempty"`
		LastError       string `json:"last_error,omitempty"`
	}
	type meetingStatusSummary struct {
		AutoJoin            bool   `json:"auto_join"`
		AcceptInvites       bool   `json:"accept_invites"`
		MeetingLauncherURL  string `json:"meeting_launcher_url,omitempty"`
		HasCalendarAuth     bool   `json:"has_calendar_auth"`
		HasCalendarRefresh  bool   `json:"has_calendar_refresh"`
		CalendarAuthStatus  string `json:"calendar_auth_status"`
		CalendarTokenExpiry string `json:"calendar_token_expires_at,omitempty"`
		CalendarAuthError   string `json:"calendar_auth_error,omitempty"`
		PendingAuthURL      string `json:"pending_calendar_auth_url,omitempty"`
		PendingAuthCode     string `json:"pending_calendar_auth_code,omitempty"`
		LastScanAt          string `json:"last_scan_at,omitempty"`
		LastScanStatus      string `json:"last_scan_status,omitempty"`
		LastScanDetail      string `json:"last_scan_detail,omitempty"`
	}
	type botRow struct {
		store.BotConfig
		Connected     bool                 `json:"connected"`
		LastError     string               `json:"last_error,omitempty"`
		HasSecret     bool                 `json:"has_secret"`
		MeetingStatus meetingStatusSummary `json:"meeting_status"`
		Registration  *regSummary          `json:"registration,omitempty"`
	}
	now := s.now()
	bots := s.store.ListBots()
	var rows []botRow
	for _, b := range bots {
		if in.BotID != "" && b.ID != in.BotID {
			continue
		}
		hasSecret := b.AppSecret != ""
		calAuth, hasCalAuthRec := s.store.GetCalendarAuth(b.ID)
		calStatus := calendarAuthStateSlug(b, calAuth, hasCalAuthRec, now)
		ms := meetingStatusSummary{
			AutoJoin:           b.Meeting.AutoJoin,
			AcceptInvites:      b.Meeting.AcceptInvites,
			HasCalendarAuth:    b.Meeting.HasCalendarAuth(),
			HasCalendarRefresh: strings.TrimSpace(b.Meeting.CalendarRefreshToken) != "",
			CalendarAuthStatus: calStatus,
			CalendarAuthError:  b.Meeting.CalendarAuthError,
		}
		if b.AppID != "" {
			ms.MeetingLauncherURL = feishu.MeetingLauncherURL(b.Domain, b.AppID)
		}
		if !b.Meeting.CalendarTokenExpiresAt.IsZero() {
			ms.CalendarTokenExpiry = b.Meeting.CalendarTokenExpiresAt.UTC().Format("2006-01-02T15:04:05Z")
		}
		if hasCalAuthRec && calAuth.Status == store.CalAuthStatusPending {
			redAuth := calAuth.Redacted()
			ms.PendingAuthURL = redAuth.VerificationURL
			ms.PendingAuthCode = redAuth.UserCode
		}
		if s.meeting != nil {
			if scanSt, ok := s.meeting.LastScanStatus(b.ID); ok {
				if !scanSt.LastScanAt.IsZero() {
					ms.LastScanAt = scanSt.LastScanAt.UTC().Format("2006-01-02T15:04:05Z")
				}
				ms.LastScanStatus = scanSt.Status
				ms.LastScanDetail = scanSt.Detail
			}
		}

		row := botRow{BotConfig: b.Redacted(), HasSecret: hasSecret, MeetingStatus: ms}
		if secErr := s.store.BotSecretError(b.ID); secErr != "" {
			row.LastError = "credentials locked: " + secErr
		} else if store.IsSealed(b.AppSecret) || store.IsSealed(b.Meeting.CalendarUserToken) || store.IsSealed(b.Meeting.CalendarRefreshToken) {
			row.LastError = "credentials locked: bot_secrets_key unavailable"
		} else if r := s.currentRunner(b.ID); r != nil {
			st := r.conn.State()
			row.Connected = st.Connected
			row.LastError = st.Error
		}
		if reg, ok := s.store.GetRegistration(b.ID); ok {
			red := reg.Redacted()
			exp := ""
			if !red.ExpiresAt.IsZero() {
				exp = red.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z")
			}
			row.Registration = &regSummary{
				Status:          red.Status,
				Region:          red.Region,
				VerificationURL: red.VerificationURL,
				UserCode:        red.UserCode,
				ExpiresAt:       exp,
				IntervalSec:     red.IntervalSec,
				AppID:           red.AppID,
				OwnerOpenID:     red.OwnerOpenID,
				ConfigureNote:   red.ConfigureNote,
				LastError:       red.LastError,
			}
		}
		rows = append(rows, row)
	}
	rawMeetings := s.store.ListMeetings(in.BotID)
	meetings := make([]store.MeetingRecord, 0, len(rawMeetings))
	for _, m := range rawMeetings {
		meetings = append(meetings, publicMeetingRecord(m))
	}
	return mcpJSON(map[string]any{
		"settings": s.store.GetSettings(),
		"bots":     rows,
		"meetings": meetings,
	})
}

func publicMeetingRecord(m store.MeetingRecord) store.MeetingRecord {
	pub := m.Public()
	if pub.Error != "" {
		pub.Error = proactive.SanitizeOutbound(pub.Error)
	}
	if pub.EndReason != "" {
		pub.EndReason = proactive.SanitizeOutbound(pub.EndReason)
	}
	return pub
}

func (s *Service) toolUpsertBot(args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID                  string   `json:"bot_id"`
		Name                   *string  `json:"name"`
		Enabled                *bool    `json:"enabled"`
		AppID                  *string  `json:"app_id"`
		Domain                 *string  `json:"domain"`
		OwnerOpenID            *string  `json:"owner_open_id"`
		SystemPrompt           *string  `json:"system_prompt"`
		Space                  *string  `json:"space"`
		Launcher               *string  `json:"launcher"`
		MachineID              *string  `json:"machine_id"`
		RouteMode              *string  `json:"route_mode"`
		PermitMode             *string  `json:"permit_mode"`
		DefaultShadow          *bool    `json:"default_shadow"`
		MeetingAutoJoin        *bool    `json:"meeting_auto_join"`
		MeetingAcceptInvites   *bool    `json:"meeting_accept_invites"`
		MeetingTitleKeywords   []string `json:"meeting_title_keywords"`
		MeetingExcludeKeywords []string `json:"meeting_exclude_keywords"`
		MeetingGreeting        *string  `json:"meeting_greeting"`
		MeetingSummaryPrompt   *string  `json:"meeting_summary_prompt"`
		MeetingSummaryChatID   *string  `json:"meeting_summary_chat_id"`
		MeetingQAEnabled       *bool    `json:"meeting_qa_enabled"`
		MeetingWakeKeywords    []string `json:"meeting_wake_keywords"`
		MeetingQACooldownSec   *int     `json:"meeting_qa_cooldown_sec"`
		MeetingSpace           *string  `json:"meeting_space"`
		MeetingLauncher        *string  `json:"meeting_launcher"`
		MeetingModel           *string  `json:"meeting_model"`
		MeetingEffort          *string  `json:"meeting_effort"`
		MeetingAckReaction     *string  `json:"meeting_ack_reaction"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	cfg, exists := s.store.GetBot(in.BotID)
	if !exists {
		cfg = s.store.GetSettings().NewBotConfig(in.BotID, true)
	}
	if in.Name != nil {
		cfg.Name = *in.Name
	}
	if in.Enabled != nil {
		cfg.Enabled = *in.Enabled
	}
	if in.AppID != nil {
		cfg.AppID = *in.AppID
	}
	if in.Domain != nil {
		cfg.Domain = *in.Domain
	}
	if in.OwnerOpenID != nil {
		cfg.OwnerOpenID = *in.OwnerOpenID
	}
	if in.SystemPrompt != nil {
		cfg.SystemPrompt = *in.SystemPrompt
	}
	if in.Space != nil {
		cfg.Space = *in.Space
	}
	if in.Launcher != nil {
		cfg.Launcher = *in.Launcher
	}
	if in.MachineID != nil {
		cfg.MachineID = *in.MachineID
	}
	if in.RouteMode != nil {
		cfg.RouteMode = *in.RouteMode
	}
	if in.PermitMode != nil {
		cfg.PermitMode = *in.PermitMode
	}
	if in.DefaultShadow != nil {
		cfg.DefaultShadow = *in.DefaultShadow
	}
	if in.MeetingAutoJoin != nil {
		cfg.Meeting.AutoJoin = *in.MeetingAutoJoin
	}
	if in.MeetingAcceptInvites != nil {
		cfg.Meeting.AcceptInvites = *in.MeetingAcceptInvites
	}
	if in.MeetingTitleKeywords != nil {
		cfg.Meeting.TitleKeywords = in.MeetingTitleKeywords
	}
	if in.MeetingExcludeKeywords != nil {
		cfg.Meeting.ExcludeKeywords = in.MeetingExcludeKeywords
	}
	if in.MeetingGreeting != nil {
		cfg.Meeting.Greeting = *in.MeetingGreeting
	}
	if in.MeetingSummaryPrompt != nil {
		cfg.Meeting.SummaryPrompt = *in.MeetingSummaryPrompt
	}
	if in.MeetingSummaryChatID != nil {
		cfg.Meeting.SummaryChatID = *in.MeetingSummaryChatID
	}
	if in.MeetingQAEnabled != nil {
		cfg.Meeting.QAEnabled = *in.MeetingQAEnabled
	}
	if in.MeetingWakeKeywords != nil {
		cfg.Meeting.WakeKeywords = in.MeetingWakeKeywords
	}
	if in.MeetingQACooldownSec != nil {
		cfg.Meeting.QACooldownSec = *in.MeetingQACooldownSec
	}
	if in.MeetingSpace != nil {
		cfg.Meeting.Space = *in.MeetingSpace
	}
	if in.MeetingLauncher != nil {
		cfg.Meeting.Launcher = *in.MeetingLauncher
	}
	if in.MeetingModel != nil {
		cfg.Meeting.Model = *in.MeetingModel
	}
	if in.MeetingEffort != nil {
		cfg.Meeting.Effort = *in.MeetingEffort
	}
	if in.MeetingAckReaction != nil {
		cfg.Meeting.AckReaction = *in.MeetingAckReaction
	}

	saved, err := s.store.UpsertBot(cfg)
	if err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	s.syncAllRunners()
	return mcpJSON(map[string]any{"ok": true, "bot": saved.Redacted()})
}

func (s *Service) toolDeleteBot(args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID string `json:"bot_id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	deleted, err := s.store.DeleteBot(in.BotID)
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	s.stopRegistrationPoller(in.BotID)
	s.stopCalAuthPoller(in.BotID)
	s.syncAllRunners()
	return mcpJSON(map[string]any{"ok": true, "deleted": deleted, "bot_id": in.BotID})
}

func (s *Service) toolSetRule(args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID              string `json:"bot_id"`
		RuleID             string `json:"rule_id"`
		Delete             bool   `json:"delete"`
		Name               string `json:"name"`
		ChatID             string `json:"chat_id"`
		ChatNamePattern    string `json:"chat_name_pattern"`
		ChatDescPattern    string `json:"chat_desc_pattern"`
		ChatExcludePattern string `json:"chat_exclude_pattern"`
		Pattern            string `json:"pattern"`
		Prompt             string `json:"prompt"`
		Mode               string `json:"mode"`
		Enabled            *bool  `json:"enabled"`
		TriggerOnJoin      bool   `json:"trigger_on_join"`
		IncludeBots        bool   `json:"include_bots"`
		CooldownSec        int    `json:"cooldown_sec"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	rule := store.TriggerRule{
		ID:                 in.RuleID,
		Name:               in.Name,
		ChatID:             in.ChatID,
		ChatNamePattern:    in.ChatNamePattern,
		ChatDescPattern:    in.ChatDescPattern,
		ChatExcludePattern: in.ChatExcludePattern,
		Pattern:            in.Pattern,
		Prompt:             in.Prompt,
		Mode:               in.Mode,
		Enabled:            enabled,
		TriggerOnJoin:      in.TriggerOnJoin,
		IncludeBots:        in.IncludeBots,
		CooldownSec:        in.CooldownSec,
	}
	saved, err := s.store.UpsertRule(in.BotID, rule, in.Delete)
	if err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	s.syncAllRunners()
	return mcpJSON(map[string]any{"ok": true, "bot_id": saved.ID, "rules": saved.Rules})
}

func (s *Service) toolJoinMeeting(ctx context.Context, args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID          string `json:"bot_id"`
		MeetingNo      string `json:"meeting_no"`
		Password       string `json:"password"`
		SummaryChatID  string `json:"summary_chat_id"`
		LeaveMeetingID string `json:"leave_meeting_id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	cfg, ok := s.store.GetBot(in.BotID)
	if !ok {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: fmt.Sprintf("bot %q not found", in.BotID)}
	}
	if strings.TrimSpace(in.LeaveMeetingID) != "" {
		if err := s.meeting.Leave(ctx, cfg.ID, in.LeaveMeetingID); err != nil {
			return wire.MCPToolCallResult{}, err
		}
		return mcpJSON(map[string]any{"ok": true, "left": in.LeaveMeetingID})
	}
	if strings.TrimSpace(in.MeetingNo) == "" {
		rawMeetings := s.store.ListMeetings(cfg.ID)
		meetings := make([]store.MeetingRecord, 0, len(rawMeetings))
		for _, m := range rawMeetings {
			meetings = append(meetings, publicMeetingRecord(m))
		}
		return mcpJSON(map[string]any{"meetings": meetings})
	}
	summaryChatID := strings.TrimSpace(in.SummaryChatID)
	if summaryChatID != "" && !feishu.ValidChatID(summaryChatID) {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "summary_chat_id must be a valid Feishu chat_id starting with oc_"}
	}
	client := s.clientFor(cfg)
	if client == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "bot is missing App ID / App Secret"}
	}
	rec, err := s.meeting.JoinByNumberWithOptions(ctx, cfg, client, in.MeetingNo, in.Password, "Manual join", meeting.JoinOptions{
		SummaryChatID: summaryChatID,
	})
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	return mcpJSON(map[string]any{"ok": true, "meeting": publicMeetingRecord(rec)})
}

func (s *Service) toolRegisterStart(ctx context.Context, args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID                string   `json:"bot_id"`
		Name                 *string  `json:"name"`
		SystemPrompt         *string  `json:"system_prompt"`
		RouteMode            *string  `json:"route_mode"`
		PermitMode           *string  `json:"permit_mode"`
		Domain               *string  `json:"domain"`
		AppID                *string  `json:"app_id"`
		EnableGroupAllMsg    bool     `json:"enable_group_all_msg"`
		EnableMeeting        bool     `json:"enable_meeting"`
		EnableCalendar       bool     `json:"enable_calendar"`
		MeetingAutoJoin      *bool    `json:"meeting_auto_join"`
		MeetingAcceptInvites *bool    `json:"meeting_accept_invites"`
		MeetingTitleKeywords []string `json:"meeting_title_keywords"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	botID := strings.TrimSpace(in.BotID)
	if botID == "" {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "bot_id is required"}
	}

	cfg, exists := s.store.GetBot(botID)
	if !exists {
		cfg = s.store.GetSettings().NewBotConfig(botID, false)
	}
	changed := !exists
	if in.Name != nil {
		cfg.Name = *in.Name
		changed = true
	}
	if in.SystemPrompt != nil {
		cfg.SystemPrompt = *in.SystemPrompt
		changed = true
	}
	if in.RouteMode != nil {
		cfg.RouteMode = *in.RouteMode
		changed = true
	}
	if in.PermitMode != nil {
		cfg.PermitMode = *in.PermitMode
		changed = true
	}
	if in.Domain != nil && strings.TrimSpace(*in.Domain) != "" {
		cfg.Domain = feishu.NormalizeRegion(*in.Domain)
		changed = true
	}
	if in.MeetingAutoJoin != nil {
		cfg.Meeting.AutoJoin = *in.MeetingAutoJoin
		changed = true
	}
	if in.MeetingAcceptInvites != nil {
		cfg.Meeting.AcceptInvites = *in.MeetingAcceptInvites
		changed = true
	}
	if in.MeetingTitleKeywords != nil {
		cfg.Meeting.TitleKeywords = in.MeetingTitleKeywords
		changed = true
	}
	enableMeeting := in.EnableMeeting || cfg.Meeting.AutoJoin || cfg.Meeting.AcceptInvites || cfg.Meeting.QAEnabled
	if enableMeeting && in.MeetingAcceptInvites == nil && !cfg.Meeting.AcceptInvites {
		cfg.Meeting.AcceptInvites = true
		changed = true
	}
	if changed {
		saved, err := s.store.UpsertBot(cfg)
		if err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		cfg = saved
	}

	region := cfg.Domain
	if in.Domain != nil && strings.TrimSpace(*in.Domain) != "" {
		region = *in.Domain
	}
	appID := cfg.AppID
	if in.AppID != nil && strings.TrimSpace(*in.AppID) != "" {
		appID = strings.TrimSpace(*in.AppID)
	}

	reg, err := s.StartRegistration(ctx, RegisterStartOpts{
		BotID:             cfg.ID,
		Region:            region,
		AppID:             appID,
		EnableGroupAllMsg: in.EnableGroupAllMsg,
		EnableMeeting:     enableMeeting,
		EnableCalendar:    in.EnableCalendar,
	})
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	red := reg.Redacted()
	return mcpJSON(map[string]any{
		"ok":                     true,
		"bot_id":                 red.BotID,
		"status":                 red.Status,
		"region":                 red.Region,
		"verification_url":       red.VerificationURL,
		"user_code":              red.UserCode,
		"expires_at":             red.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"),
		"interval_sec":           red.IntervalSec,
		"enable_group_all_msg":   red.EnableGroupAllMsg,
		"enable_meeting":         red.EnableMeeting,
		"enable_calendar":        red.EnableCalendar,
		"meeting_auto_join":      cfg.Meeting.AutoJoin,
		"meeting_accept_invites": cfg.Meeting.AcceptInvites,
		"meeting_title_keywords": cfg.Meeting.TitleKeywords,
	})
}

func (s *Service) toolRegisterStatus(ctx context.Context, args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		BotID string `json:"bot_id"`
		Poll  bool   `json:"poll"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	botID := strings.TrimSpace(in.BotID)
	if botID == "" {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "bot_id is required"}
	}

	var (
		reg store.PendingRegistration
		ok  bool
		err error
	)
	if in.Poll {
		reg, ok, err = s.PollRegistrationOnce(ctx, botID)
		if err != nil {
			return wire.MCPToolCallResult{}, err
		}
	} else {
		reg, ok = s.store.GetRegistration(botID)
	}

	connected := false
	if r := s.currentRunner(botID); r != nil {
		connected = r.conn.State().Connected
	}

	if !ok {
		// Check whether the bot already exists and is bound.
		if cfg, exists := s.store.GetBot(botID); exists {
			return mcpJSON(map[string]any{
				"bot_id":        botID,
				"status":        "none",
				"app_id":        cfg.AppID,
				"owner_open_id": cfg.OwnerOpenID,
				"connected":     connected,
			})
		}
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: fmt.Sprintf("no registration or bot found for %q", botID)}
	}

	red := reg.Redacted()
	out := map[string]any{
		"bot_id":           red.BotID,
		"status":           red.Status,
		"region":           red.Region,
		"verification_url": red.VerificationURL,
		"user_code":        red.UserCode,
		"interval_sec":     red.IntervalSec,
		"app_id":           red.AppID,
		"owner_open_id":    red.OwnerOpenID,
		"connected":        connected,
		"configure_note":   red.ConfigureNote,
		"last_error":       red.LastError,
	}
	if !red.ExpiresAt.IsZero() {
		out["expires_at"] = red.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z")
	}
	return mcpJSON(out)
}

func (s *Service) toolMeetingTranscript(args json.RawMessage) (wire.MCPToolCallResult, error) {
	var in struct {
		MeetingID string `json:"meeting_id"`
		BotID     string `json:"bot_id"`
		Limit     *int   `json:"limit"`
		Offset    *int   `json:"offset"`
		Tail      *bool  `json:"tail"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
		}
	}

	limit := 200
	if in.Limit != nil {
		if *in.Limit < 1 || *in.Limit > 1000 {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "limit must be between 1 and 1000"}
		}
		limit = *in.Limit
	}
	offset := 0
	if in.Offset != nil {
		if *in.Offset < 0 {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "offset must be >= 0"}
		}
		offset = *in.Offset
	}
	tail := true
	if in.Tail != nil {
		tail = *in.Tail
	} else if in.Offset != nil && *in.Offset > 0 {
		tail = false
	}

	botID := strings.TrimSpace(in.BotID)
	query := strings.TrimSpace(in.MeetingID)

	rec, ok := s.store.FindMeeting(botID, query)
	if !ok {
		if query != "" {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: fmt.Sprintf("meeting %q not found", query)}
		}
		if botID != "" {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: fmt.Sprintf("no meetings found for bot %q", botID)}
		}
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "no meeting records found"}
	}

	page, err := s.store.ReadMeetingTranscript(rec.ID, store.TranscriptQuery{
		Limit:  limit,
		Offset: offset,
		Tail:   tail,
	})
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}

	type transcriptRow struct {
		Speaker string `json:"speaker,omitempty"`
		Text    string `json:"text"`
		IsChat  bool   `json:"is_chat"`
		At      string `json:"at"`
	}
	entries := make([]transcriptRow, 0, len(page.Entries))
	for _, e := range page.Entries {
		at := ""
		if !e.At.IsZero() {
			at = e.At.UTC().Format("2006-01-02T15:04:05Z")
		}
		entries = append(entries, transcriptRow{
			Speaker: e.Speaker,
			Text:    e.Text,
			IsChat:  e.IsChat,
			At:      at,
		})
	}

	linesCount := rec.LinesCount
	if page.Total > linesCount {
		linesCount = page.Total
	}

	pub := publicMeetingRecord(rec)
	out := map[string]any{
		"id":             pub.ID,
		"bot_id":         pub.BotID,
		"meeting_id":     pub.MeetingID,
		"meeting_no":     pub.MeetingNo,
		"topic":          pub.Topic,
		"status":         pub.Status,
		"end_reason":     pub.EndReason,
		"lines_count":    linesCount,
		"summary":        pub.Summary,
		"error":          pub.Error,
		"total_lines":    page.Total,
		"returned_lines": len(entries),
		"truncated":      page.Truncated,
		"entries":        entries,
	}
	if !rec.JoinedAt.IsZero() {
		out["joined_at"] = rec.JoinedAt.UTC().Format("2006-01-02T15:04:05Z")
	} else {
		out["joined_at"] = ""
	}
	if !rec.EndedAt.IsZero() {
		out["ended_at"] = rec.EndedAt.UTC().Format("2006-01-02T15:04:05Z")
	} else {
		out["ended_at"] = ""
	}
	return mcpJSON(out)
}
