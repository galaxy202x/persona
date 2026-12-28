package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/meeting"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/proactive"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (s *Service) handleMCPTools(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if len(raw) > maxMCPParamsBytes {
		return nil, invalidToolArg(fmt.Sprintf("request exceeds maximum size %d bytes", maxMCPParamsBytes))
	}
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

const maxWriteReceipts = 1000

type listToolInput struct {
	BotID string `json:"bot_id"`
}

type upsertBotToolInput struct {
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

type deleteBotToolInput struct {
	BotID string `json:"bot_id"`
}

type setRuleToolInput struct {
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

type joinMeetingToolInput struct {
	BotID          string `json:"bot_id"`
	MeetingNo      string `json:"meeting_no"`
	Password       string `json:"password"`
	SummaryChatID  string `json:"summary_chat_id"`
	LeaveMeetingID string `json:"leave_meeting_id"`
}

type registerStartToolInput struct {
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

type registerStatusToolInput struct {
	BotID string `json:"bot_id"`
	Poll  bool   `json:"poll"`
}

type meetingTranscriptToolInput struct {
	MeetingID string `json:"meeting_id"`
	BotID     string `json:"bot_id"`
	Limit     *int   `json:"limit"`
	Offset    *int   `json:"offset"`
	Tail      *bool  `json:"tail"`
}

func decodeStrictJSON(raw json.RawMessage, dst any, allowEmpty bool) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if allowEmpty {
			return nil
		}
		return &ext.Error{Code: "invalid", Message: "arguments object is required"}
	}
	canonical, err := canonicalizeJSONArgs(trimmed)
	if err != nil {
		if errors.Is(err, errJSONTrailing) {
			return &ext.Error{Code: "invalid", Message: "arguments must contain a single JSON object"}
		}
		return &ext.Error{Code: "invalid", Message: err.Error()}
	}
	dec := json.NewDecoder(bytes.NewReader(canonical))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return &ext.Error{Code: "invalid", Message: err.Error()}
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); err != io.EOF {
		return &ext.Error{Code: "invalid", Message: "arguments must contain a single JSON object"}
	}
	return nil
}

func (s *Service) describeWriteTool(name string, args json.RawMessage) (wire.MCPToolDescribeResult, error) {
	switch name {
	case "feishubots_upsert_bot":
		var in upsertBotToolInput
		if err := decodeStrictJSON(args, &in, false); err != nil {
			return wire.MCPToolDescribeResult{}, err
		}
		if err := validateUpsertBotInput(&in); err != nil {
			return wire.MCPToolDescribeResult{}, err
		}
		botID := strings.TrimSpace(in.BotID)
		label := botID
		if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
			label = strings.TrimSpace(*in.Name)
		}
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Create or update Feishu bot %q (%s) configuration and reconnect its long connection.", label, botID),
		}, nil

	case "feishubots_delete_bot":
		var in deleteBotToolInput
		if err := decodeStrictJSON(args, &in, false); err != nil {
			return wire.MCPToolDescribeResult{}, err
		}
		if err := validateDeleteBotInput(&in); err != nil {
			return wire.MCPToolDescribeResult{}, err
		}
		botID := strings.TrimSpace(in.BotID)
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Stop and delete Feishu bot %q along with its stored credentials and routes.", botID),
		}, nil

	case "feishubots_set_rule":
		var in setRuleToolInput
		if err := decodeStrictJSON(args, &in, false); err != nil {
			return wire.MCPToolDescribeResult{}, err
		}
		if err := validateSetRuleInput(&in); err != nil {
			return wire.MCPToolDescribeResult{}, err
		}
		botID := strings.TrimSpace(in.BotID)
		ruleID := strings.TrimSpace(in.RuleID)
		if in.Delete {
			return wire.MCPToolDescribeResult{
				Summary: fmt.Sprintf("Delete proactive rule %q from Feishu bot %q.", ruleID, botID),
			}, nil
		}
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Save proactive rule %q (chat=%s, mode=%s) on Feishu bot %q.", ruleID, in.ChatID, in.Mode, botID),
		}, nil

	case "feishubots_join_meeting":
		var in joinMeetingToolInput
		if err := decodeStrictJSON(args, &in, false); err != nil {
			return wire.MCPToolDescribeResult{}, err
		}
		if err := validateJoinMeetingInput(&in); err != nil {
			return wire.MCPToolDescribeResult{}, err
		}
		botID := strings.TrimSpace(in.BotID)
		if strings.TrimSpace(in.LeaveMeetingID) != "" {
			return wire.MCPToolDescribeResult{
				Summary: fmt.Sprintf("Have Feishu bot %q leave meeting %s.", botID, in.LeaveMeetingID),
			}, nil
		}
		if strings.TrimSpace(in.MeetingNo) == "" {
			return wire.MCPToolDescribeResult{
				Summary: fmt.Sprintf("List recent Feishu meetings for bot %q.", botID),
			}, nil
		}
		if chatID := strings.TrimSpace(in.SummaryChatID); chatID != "" {
			if !feishu.ValidChatID(chatID) {
				return wire.MCPToolDescribeResult{}, &ext.Error{Code: "invalid", Message: "summary_chat_id must be a valid Feishu chat_id starting with oc_"}
			}
			return wire.MCPToolDescribeResult{
				Summary: fmt.Sprintf("Have Feishu bot %q join live Feishu meeting %s and deliver summary to group %s.", botID, in.MeetingNo, chatID),
			}, nil
		}
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Have Feishu bot %q join live Feishu meeting %s.", botID, in.MeetingNo),
		}, nil

	case "feishubots_register_start":
		var in registerStartToolInput
		if err := decodeStrictJSON(args, &in, false); err != nil {
			return wire.MCPToolDescribeResult{}, err
		}
		if err := validateRegisterStartInput(&in); err != nil {
			return wire.MCPToolDescribeResult{}, err
		}
		botID := strings.TrimSpace(in.BotID)
		label := botID
		if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
			label = strings.TrimSpace(*in.Name)
		}
		domain := ""
		if in.Domain != nil {
			domain = *in.Domain
		}
		region := feishu.NormalizeRegion(domain)
		return wire.MCPToolDescribeResult{
			Summary: fmt.Sprintf("Start one-click Feishu (%s) device-code app registration for bot %q (%s) and launch background polling.", region, label, botID),
		}, nil

	case "feishubots_list", "feishubots_register_status", "feishubots_meeting_transcript":
		return wire.MCPToolDescribeResult{}, &ext.Error{Code: wire.ErrorCodeUnsupported, Message: name + " is a read-only tool; use mcp_tools.call"}

	default:
		return wire.MCPToolDescribeResult{}, ext.NoContribution(name)
	}
}

func requestKey(name string, args json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 {
		return "", invalidToolArg("arguments object is required")
	}
	normalized, err := canonicalizeJSONArgs(trimmed)
	if err != nil {
		if errors.Is(err, errJSONTrailing) {
			return "", invalidToolArg("arguments must contain a single JSON object")
		}
		return "", invalidToolArg(err.Error())
	}
	sum := sha256.Sum256(append([]byte(name+"\x00"), normalized...))
	return hex.EncodeToString(sum[:]), nil
}

// doWriteTool executes an approved write once per request_id.
// Concurrent calls sharing request_id coalesce via singleflight (or return conflict
// when arguments differ). Receipts are recorded ONLY after successful execution with
// bounded FIFO eviction; a failed attempt is never marked completed.
func (s *Service) doWriteTool(ctx context.Context, name string, args json.RawMessage, reqID string) (wire.MCPToolCallResult, error) {
	key, keyErr := requestKey(name, args)
	if keyErr != nil {
		return wire.MCPToolCallResult{}, keyErr
	}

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
	if s.inFlightWrites == nil {
		s.inFlightWrites = map[string]*inFlightWrite{}
	}
	if cur, ok := s.inFlightWrites[reqID]; ok {
		if cur.key != key {
			s.mu.Unlock()
			return wire.MCPToolCallResult{}, &ext.Error{
				Code:    "conflict",
				Message: fmt.Sprintf("request_id %q is already in flight with different tool arguments", reqID),
			}
		}
		done := cur.done
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return wire.MCPToolCallResult{}, ctx.Err()
		case <-done:
			return cur.result, cur.err
		}
	}
	flight := &inFlightWrite{key: key, done: make(chan struct{})}
	s.inFlightWrites[reqID] = flight
	s.mu.Unlock()

	var (
		res       wire.MCPToolCallResult
		err       error
		completed bool
	)
	func() {
		defer func() {
			s.mu.Lock()
			if !completed && err == nil {
				err = errors.New("write tool aborted unexpectedly")
			}
			flight.result = res
			flight.err = err
			delete(s.inFlightWrites, reqID)
			if completed && err == nil {
				if _, exists := s.receipts[reqID]; !exists {
					s.receiptOrder = append(s.receiptOrder, reqID)
					for len(s.receiptOrder) > maxWriteReceipts {
						oldest := s.receiptOrder[0]
						s.receiptOrder = s.receiptOrder[1:]
						delete(s.receipts, oldest)
					}
				}
				s.receipts[reqID] = writeReceipt{key: key, result: res}
			}
			close(flight.done)
			s.mu.Unlock()
		}()
		res, err = s.executeWriteTool(ctx, name, args)
		completed = true
	}()
	return res, err
}

func (s *Service) executeWriteTool(ctx context.Context, name string, args json.RawMessage) (wire.MCPToolCallResult, error) {
	switch name {
	case "feishubots_upsert_bot":
		return s.toolUpsertBot(args)
	case "feishubots_delete_bot":
		return s.toolDeleteBot(args)
	case "feishubots_set_rule":
		return s.toolSetRule(args)
	case "feishubots_join_meeting":
		return s.toolJoinMeeting(ctx, args)
	case "feishubots_register_start":
		return s.toolRegisterStart(ctx, args)
	case "feishubots_list", "feishubots_register_status", "feishubots_meeting_transcript":
		return wire.MCPToolCallResult{}, &ext.Error{Code: wire.ErrorCodeUnsupported, Message: name + " is a read-only tool; use mcp_tools.call"}
	default:
		return wire.MCPToolCallResult{}, ext.NoContribution(name)
	}
}

func mcpJSON(v any) (wire.MCPToolCallResult, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	return wire.MCPToolCallResult{Text: string(b)}, nil
}

func (s *Service) toolList(args json.RawMessage) (wire.MCPToolCallResult, error) {
	st, _, mgr := s.snapshotDeps()
	if st == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	var in listToolInput
	if err := decodeStrictJSON(args, &in, true); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	if err := validateListInput(&in); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	in.BotID = strings.TrimSpace(in.BotID)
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
		AutoJoin            bool                  `json:"auto_join"`
		AcceptInvites       bool                  `json:"accept_invites"`
		ActiveMeetingsCount int                   `json:"active_meetings_count,omitempty"`
		ActiveMeetings      []store.MeetingRecord `json:"active_meetings,omitempty"`
		MeetingLauncherURL  string                `json:"meeting_launcher_url,omitempty"`
		HasCalendarAuth     bool                  `json:"has_calendar_auth"`
		HasCalendarRefresh  bool                  `json:"has_calendar_refresh"`
		CalendarAuthStatus  string                `json:"calendar_auth_status"`
		CalendarTokenExpiry string                `json:"calendar_token_expires_at,omitempty"`
		CalendarAuthError   string                `json:"calendar_auth_error,omitempty"`
		PendingAuthURL      string                `json:"pending_calendar_auth_url,omitempty"`
		PendingAuthCode     string                `json:"pending_calendar_auth_code,omitempty"`
		LastScanAt          string                `json:"last_scan_at,omitempty"`
		LastScanStatus      string                `json:"last_scan_status,omitempty"`
		LastScanDetail      string                `json:"last_scan_detail,omitempty"`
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
	bots := st.ListBots()
	var rows []botRow
	for _, b := range bots {
		if in.BotID != "" && b.ID != in.BotID {
			continue
		}
		hasSecret := b.AppSecret != ""
		calAuth, hasCalAuthRec := st.GetCalendarAuth(b.ID)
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
		if mgr != nil {
			if activeMts := mgr.ActiveMeetings(b.ID); len(activeMts) > 0 {
				ms.ActiveMeetingsCount = len(activeMts)
				ms.ActiveMeetings = activeMts
			}
			if scanSt, ok := mgr.LastScanStatus(b.ID); ok {
				if !scanSt.LastScanAt.IsZero() {
					ms.LastScanAt = scanSt.LastScanAt.UTC().Format("2006-01-02T15:04:05Z")
				}
				ms.LastScanStatus = scanSt.Status
				ms.LastScanDetail = scanSt.Detail
			}
		}

		row := botRow{BotConfig: b.Redacted(), HasSecret: hasSecret, MeetingStatus: ms}
		if secErr := st.BotSecretError(b.ID); secErr != "" {
			row.LastError = "credentials locked: " + secErr
		} else if store.IsSealed(b.AppSecret) || store.IsSealed(b.Meeting.CalendarUserToken) || store.IsSealed(b.Meeting.CalendarRefreshToken) {
			row.LastError = "credentials locked: bot_secrets_key unavailable"
		} else if r := s.currentRunner(b.ID); r != nil {
			st := r.conn.State()
			row.Connected = st.Connected
			row.LastError = st.Error
		}
		if reg, ok := st.GetRegistration(b.ID); ok {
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
	rawMeetings := st.ListMeetings(in.BotID)
	meetings := make([]store.MeetingRecord, 0, len(rawMeetings))
	for _, m := range rawMeetings {
		meetings = append(meetings, publicMeetingRecord(m))
	}
	type listOutput struct {
		Settings store.PluginSettings  `json:"settings"`
		Bots     []botRow              `json:"bots"`
		Meetings []store.MeetingRecord `json:"meetings"`
	}
	return mcpJSON(listOutput{
		Settings: st.GetSettings(),
		Bots:     rows,
		Meetings: meetings,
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
	if pub.Summary != "" {
		pub.Summary = proactive.SanitizeOutbound(pub.Summary)
	}
	return pub
}

func (s *Service) toolUpsertBot(args json.RawMessage) (wire.MCPToolCallResult, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	var in upsertBotToolInput
	if err := decodeStrictJSON(args, &in, false); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	if err := validateUpsertBotInput(&in); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	botID := strings.TrimSpace(in.BotID)
	oldCfg, exists := st.GetBot(botID)
	cfg := oldCfg
	if !exists {
		cfg = st.GetSettings().NewBotConfig(botID, true)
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

	saved, err := st.UpsertBot(cfg)
	if err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	if !saved.Enabled || (exists && (strings.TrimSpace(oldCfg.AppID) != strings.TrimSpace(saved.AppID) ||
		strings.TrimSpace(oldCfg.Domain) != strings.TrimSpace(saved.Domain))) {
		s.stopBotMeetings(saved.ID)
	}
	s.syncAllRunners()
	type upsertOut struct {
		OK  bool            `json:"ok"`
		Bot store.BotConfig `json:"bot"`
	}
	return mcpJSON(upsertOut{OK: true, Bot: saved.Redacted()})
}

func (s *Service) toolDeleteBot(args json.RawMessage) (wire.MCPToolCallResult, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	var in deleteBotToolInput
	if err := decodeStrictJSON(args, &in, false); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	if err := validateDeleteBotInput(&in); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	botID := strings.TrimSpace(in.BotID)
	deleted, err := st.DeleteBot(botID)
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	s.stopRegistrationPoller(botID)
	s.stopCalAuthPoller(botID)
	s.stopBotMeetings(botID)
	s.syncAllRunners()
	type deleteOut struct {
		OK      bool   `json:"ok"`
		Deleted bool   `json:"deleted"`
		BotID   string `json:"bot_id"`
	}
	return mcpJSON(deleteOut{OK: true, Deleted: deleted, BotID: botID})
}

func (s *Service) toolSetRule(args json.RawMessage) (wire.MCPToolCallResult, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	var in setRuleToolInput
	if err := decodeStrictJSON(args, &in, false); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	if err := validateSetRuleInput(&in); err != nil {
		return wire.MCPToolCallResult{}, err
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
	saved, err := st.UpsertRule(strings.TrimSpace(in.BotID), rule, in.Delete)
	if err != nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	s.syncAllRunners()
	type setRuleOut struct {
		OK    bool                `json:"ok"`
		BotID string              `json:"bot_id"`
		Rules []store.TriggerRule `json:"rules"`
	}
	return mcpJSON(setRuleOut{OK: true, BotID: saved.ID, Rules: saved.Rules})
}

func (s *Service) toolJoinMeeting(ctx context.Context, args json.RawMessage) (wire.MCPToolCallResult, error) {
	st, _, mgr := s.snapshotDeps()
	if st == nil || mgr == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	var in joinMeetingToolInput
	if err := decodeStrictJSON(args, &in, false); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	if err := validateJoinMeetingInput(&in); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	cfg, ok := st.GetBot(strings.TrimSpace(in.BotID))
	if !ok {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: fmt.Sprintf("bot %q not found", in.BotID)}
	}
	if strings.TrimSpace(in.LeaveMeetingID) != "" {
		if err := mgr.Leave(ctx, cfg.ID, in.LeaveMeetingID); err != nil {
			return wire.MCPToolCallResult{}, err
		}
		type leaveOut struct {
			OK   bool   `json:"ok"`
			Left string `json:"left"`
		}
		return mcpJSON(leaveOut{OK: true, Left: in.LeaveMeetingID})
	}
	if strings.TrimSpace(in.MeetingNo) == "" {
		rawMeetings := st.ListMeetings(cfg.ID)
		meetings := make([]store.MeetingRecord, 0, len(rawMeetings))
		for _, m := range rawMeetings {
			meetings = append(meetings, publicMeetingRecord(m))
		}
		activeMeetings := mgr.ActiveMeetings(cfg.ID)
		type listMeetingsOut struct {
			ActiveMeetings []store.MeetingRecord `json:"active_meetings,omitempty"`
			Meetings       []store.MeetingRecord `json:"meetings"`
		}
		return mcpJSON(listMeetingsOut{ActiveMeetings: activeMeetings, Meetings: meetings})
	}
	summaryChatID := strings.TrimSpace(in.SummaryChatID)
	if summaryChatID != "" && !feishu.ValidChatID(summaryChatID) {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "summary_chat_id must be a valid Feishu chat_id starting with oc_"}
	}
	client := s.clientFor(cfg)
	if client == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "bot is missing App ID / App Secret"}
	}
	rec, err := mgr.JoinByNumberWithOptions(ctx, cfg, client, in.MeetingNo, in.Password, "Manual join", meeting.JoinOptions{
		SummaryChatID: summaryChatID,
	})
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	type joinOut struct {
		OK      bool                `json:"ok"`
		Meeting store.MeetingRecord `json:"meeting"`
	}
	return mcpJSON(joinOut{OK: true, Meeting: publicMeetingRecord(rec)})
}

func (s *Service) toolRegisterStart(ctx context.Context, args json.RawMessage) (wire.MCPToolCallResult, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	var in registerStartToolInput
	if err := decodeStrictJSON(args, &in, false); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	if err := validateRegisterStartInput(&in); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	botID := strings.TrimSpace(in.BotID)

	cfg, exists := st.GetBot(botID)
	if !exists {
		cfg = st.GetSettings().NewBotConfig(botID, false)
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
		saved, err := st.UpsertBot(cfg)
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
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	var in registerStatusToolInput
	if err := decodeStrictJSON(args, &in, false); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	if err := validateRegisterStatusInput(&in); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	botID := strings.TrimSpace(in.BotID)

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
		reg, ok = st.GetRegistration(botID)
	}

	connected := false
	if r := s.currentRunner(botID); r != nil {
		connected = r.conn.State().Connected
	}

	if !ok {
		// Check whether the bot already exists and is bound.
		if cfg, exists := st.GetBot(botID); exists {
			type boundStatusOut struct {
				BotID       string `json:"bot_id"`
				Status      string `json:"status"`
				AppID       string `json:"app_id"`
				OwnerOpenID string `json:"owner_open_id"`
				Connected   bool   `json:"connected"`
			}
			return mcpJSON(boundStatusOut{
				BotID:       botID,
				Status:      "none",
				AppID:       cfg.AppID,
				OwnerOpenID: cfg.OwnerOpenID,
				Connected:   connected,
			})
		}
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: fmt.Sprintf("no registration or bot found for %q", botID)}
	}

	red := reg.Redacted()
	type regStatusOut struct {
		BotID           string `json:"bot_id"`
		Status          string `json:"status"`
		Region          string `json:"region"`
		VerificationURL string `json:"verification_url"`
		UserCode        string `json:"user_code"`
		IntervalSec     int    `json:"interval_sec"`
		AppID           string `json:"app_id"`
		OwnerOpenID     string `json:"owner_open_id"`
		Connected       bool   `json:"connected"`
		ConfigureNote   string `json:"configure_note"`
		LastError       string `json:"last_error"`
		ExpiresAt       string `json:"expires_at,omitempty"`
	}
	out := regStatusOut{
		BotID:           red.BotID,
		Status:          red.Status,
		Region:          red.Region,
		VerificationURL: red.VerificationURL,
		UserCode:        red.UserCode,
		IntervalSec:     red.IntervalSec,
		AppID:           red.AppID,
		OwnerOpenID:     red.OwnerOpenID,
		Connected:       connected,
		ConfigureNote:   red.ConfigureNote,
		LastError:       red.LastError,
	}
	if !red.ExpiresAt.IsZero() {
		out.ExpiresAt = red.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z")
	}
	return mcpJSON(out)
}

func (s *Service) toolMeetingTranscript(args json.RawMessage) (wire.MCPToolCallResult, error) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "extension is not initialized"}
	}
	var in meetingTranscriptToolInput
	if err := decodeStrictJSON(args, &in, true); err != nil {
		return wire.MCPToolCallResult{}, err
	}
	if err := validateMeetingTranscriptInput(&in); err != nil {
		return wire.MCPToolCallResult{}, err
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

	rec, ok := st.FindMeeting(botID, query)
	if !ok {
		if query != "" {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: fmt.Sprintf("meeting %q not found", query)}
		}
		if botID != "" {
			return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: fmt.Sprintf("no meetings found for bot %q", botID)}
		}
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid", Message: "no meeting records found"}
	}

	page, err := st.ReadMeetingTranscript(rec.ID, store.TranscriptQuery{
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
