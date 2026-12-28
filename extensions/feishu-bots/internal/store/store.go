// Package store persists multi-bot configurations, proactive trigger rules,
// shadow briefs, pending L2 confirmation drafts, non-owner permits, thread-to-session
// routes, and meeting records inside the extension's private data directory.
package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	RoutePerThread = "per_thread"
	RoutePerChat   = "per_chat"
	RouteNewEach   = "new_each"

	PermitOwnerOnly = "owner_only"
	PermitAskOwner  = "ask_owner"
	PermitAllowAll  = "allow_all"

	ModeShadow  = "shadow"  // L1 silent research & cache
	ModeConfirm = "confirm" // L2 silent research + owner DM confirm card
	ModeTriage  = "triage"  // L2.5 silent triage + direct reply or NO_REPLY
	ModeReply   = "reply"   // L3 direct reply

	WildcardChatID        = "*"
	DefaultTriageCooldown = 180

	DefaultMeetingQACooldownSec = 10
	MaxMeetingQACooldownSec     = 3600

	RegStatusPending   = "pending"
	RegStatusCompleted = "completed"
	RegStatusExpired   = "expired"
	RegStatusDenied    = "denied"
	RegStatusFailed    = "failed"

	CalAuthStatusPending   = "pending"
	CalAuthStatusCompleted = "completed"
	CalAuthStatusExpired   = "expired"
	CalAuthStatusDenied    = "denied"
	CalAuthStatusFailed    = "failed"
)

// BotConfig defines one independent Feishu bot instance.
type BotConfig struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Enabled      bool   `json:"enabled"`
	AppID        string `json:"app_id"`
	AppSecret    string `json:"app_secret,omitempty"`
	Domain       string `json:"domain"` // "feishu" or "lark"
	OwnerOpenID  string `json:"owner_open_id,omitempty"`
	SystemPrompt string `json:"system_prompt,omitempty"`
	Space        string `json:"space,omitempty"`
	Launcher     string `json:"launcher,omitempty"`
	MachineID    string `json:"machine_id,omitempty"`
	RouteMode    string `json:"route_mode"`  // per_thread | per_chat | new_each (never enters main chat)
	PermitMode   string `json:"permit_mode"` // owner_only | ask_owner | allow_all

	DefaultShadow bool          `json:"default_shadow,omitempty"`
	Rules         []TriggerRule `json:"rules,omitempty"`

	// Meeting auto-join configuration per bot.
	Meeting MeetingConfig `json:"meeting,omitempty"`

	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// MeetingConfig controls how a bot joins Feishu VC meetings automatically or on invite,
// and optionally answers explicit wake-triggered in-meeting questions in read-only mode.
type MeetingConfig struct {
	AutoJoin               bool      `json:"auto_join,omitempty"`
	AcceptInvites          bool      `json:"accept_invites,omitempty"`
	TitleKeywords          []string  `json:"title_keywords,omitempty"`
	ExcludeKeywords        []string  `json:"exclude_keywords,omitempty"`
	CalendarUserToken      string    `json:"calendar_user_token,omitempty"`
	CalendarRefreshToken   string    `json:"calendar_refresh_token,omitempty"`
	CalendarTokenExpiresAt time.Time `json:"calendar_token_expires_at,omitzero"`
	CalendarAuthError      string    `json:"calendar_auth_error,omitempty"`
	Greeting               string    `json:"greeting,omitempty"`
	SummaryPrompt          string    `json:"summary_prompt,omitempty"`
	SummaryChatID          string    `json:"summary_chat_id,omitempty"`

	// Live wake-triggered in-meeting Q&A settings (opt-in, default disabled).
	QAEnabled     bool     `json:"qa_enabled,omitempty"`
	WakeKeywords  []string `json:"wake_keywords,omitempty"`
	QACooldownSec int      `json:"qa_cooldown_sec,omitempty"`
	Space         string   `json:"space,omitempty"`
	Launcher      string   `json:"launcher,omitempty"`
	Model         string   `json:"model,omitempty"`
	Effort        string   `json:"effort,omitempty"`
	AckReaction   string   `json:"ack_reaction,omitempty"`
}

// HasCalendarAuth reports whether any calendar user token or refresh token is stored.
func (m MeetingConfig) HasCalendarAuth() bool {
	return strings.TrimSpace(m.CalendarUserToken) != "" || strings.TrimSpace(m.CalendarRefreshToken) != ""
}

// EffectiveQACooldown returns the per-meeting Q&A cooldown in seconds (default 10s).
func (m MeetingConfig) EffectiveQACooldown() int {
	if m.QACooldownSec > 0 {
		return m.QACooldownSec
	}
	return DefaultMeetingQACooldownSec
}

// Validate normalizes and validates meeting settings.
func (m *MeetingConfig) Validate() error {
	m.TitleKeywords = cleanStringList(m.TitleKeywords)
	m.ExcludeKeywords = cleanStringList(m.ExcludeKeywords)
	m.WakeKeywords = cleanStringList(m.WakeKeywords)
	m.AckReaction = strings.TrimSpace(m.AckReaction)
	if utf8.RuneCountInString(m.AckReaction) > 64 {
		return fmt.Errorf("meeting_ack_reaction exceeds 64 characters")
	}
	m.CalendarUserToken = strings.TrimSpace(m.CalendarUserToken)
	m.CalendarRefreshToken = strings.TrimSpace(m.CalendarRefreshToken)
	m.CalendarAuthError = strings.TrimSpace(m.CalendarAuthError)
	m.Greeting = strings.TrimSpace(m.Greeting)
	m.SummaryPrompt = strings.TrimSpace(m.SummaryPrompt)
	m.SummaryChatID = strings.TrimSpace(m.SummaryChatID)
	if m.SummaryChatID != "" && !ValidChatID(m.SummaryChatID) {
		return fmt.Errorf("invalid meeting_summary_chat_id %q: expected Feishu chat_id starting with oc_", m.SummaryChatID)
	}
	m.Space = strings.TrimSpace(m.Space)
	m.Launcher = strings.TrimSpace(m.Launcher)
	m.Model = strings.TrimSpace(m.Model)
	m.Effort = strings.ToLower(strings.TrimSpace(m.Effort))

	if m.QACooldownSec < 0 || m.QACooldownSec > MaxMeetingQACooldownSec {
		return fmt.Errorf("invalid meeting_qa_cooldown_sec %d: want 0..%d", m.QACooldownSec, MaxMeetingQACooldownSec)
	}
	if utf8.RuneCountInString(m.Space) > 64 || hasControlChar(m.Space) {
		return fmt.Errorf("invalid meeting_space %q", m.Space)
	}
	if utf8.RuneCountInString(m.Launcher) > 64 || hasControlChar(m.Launcher) {
		return fmt.Errorf("invalid meeting_launcher %q", m.Launcher)
	}
	if utf8.RuneCountInString(m.Model) > 128 || hasControlOrSpace(m.Model) {
		return fmt.Errorf("invalid meeting_model %q", m.Model)
	}
	if m.Effort == "default" {
		m.Effort = ""
	}
	if m.Effort != "" {
		if m.Effort == "off" {
			m.Effort = "none"
		}
		switch m.Effort {
		case "auto", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		default:
			return fmt.Errorf("invalid meeting_effort %q: want default|auto|none|minimal|low|medium|high|xhigh|max|ultra", m.Effort)
		}
	}
	return nil
}

func cleanStringList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		key := strings.ToLower(v)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// TriggerRule mirrors self-agent's proactive group rule model (L1/L2/L2.5/L3 + wildcard "*").
type TriggerRule struct {
	ID                 string `json:"id"`
	Name               string `json:"name,omitempty"`
	ChatID             string `json:"chat_id"` // exact oc_... or "*"
	ChatNamePattern    string `json:"chat_name_pattern,omitempty"`
	ChatDescPattern    string `json:"chat_desc_pattern,omitempty"`
	ChatExcludePattern string `json:"chat_exclude_pattern,omitempty"`
	Pattern            string `json:"pattern,omitempty"`
	Prompt             string `json:"prompt,omitempty"`
	Mode               string `json:"mode"` // shadow | confirm | triage | reply
	Enabled            bool   `json:"enabled"`
	TriggerOnJoin      bool   `json:"trigger_on_join,omitempty"`
	IncludeBots        bool   `json:"include_bots,omitempty"`
	CooldownSec        int    `json:"cooldown_sec,omitempty"`
}

// EffectiveCooldown returns the rule cooldown in seconds (default 180s for triage).
func (r TriggerRule) EffectiveCooldown() int {
	if r.CooldownSec > 0 {
		return r.CooldownSec
	}
	if r.Mode == ModeTriage {
		return DefaultTriageCooldown
	}
	return 0
}

// NormalizeMode validates and normalizes proactive trigger mode aliases.
func NormalizeMode(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ModeReply, "l3", "auto":
		return ModeReply, true
	case ModeShadow, "l1":
		return ModeShadow, true
	case ModeConfirm, "l2":
		return ModeConfirm, true
	case ModeTriage, "l2.5", "smart", "oncall":
		return ModeTriage, true
	default:
		return "", false
	}
}

// Validate validates and normalizes a BotConfig before saving.
func (b *BotConfig) Validate() error {
	b.ID = strings.TrimSpace(b.ID)
	if !validID.MatchString(b.ID) {
		return fmt.Errorf("invalid bot_id %q: use 1-48 lowercase letters, digits, '-' or '_'", b.ID)
	}
	b.Name = strings.TrimSpace(b.Name)
	if b.Name == "" {
		b.Name = b.ID
	}
	b.AppID = strings.TrimSpace(b.AppID)
	b.AppSecret = strings.TrimSpace(b.AppSecret)
	if b.Domain == "" {
		b.Domain = "feishu"
	}
	if b.Domain != "feishu" && b.Domain != "lark" {
		return fmt.Errorf("invalid domain %q: want feishu or lark", b.Domain)
	}
	if b.RouteMode == "" {
		b.RouteMode = RoutePerThread
	}
	switch b.RouteMode {
	case RoutePerThread, RoutePerChat, RouteNewEach:
	default:
		return fmt.Errorf("invalid route_mode %q", b.RouteMode)
	}
	if b.PermitMode == "" {
		b.PermitMode = PermitAskOwner
	}
	switch b.PermitMode {
	case PermitOwnerOnly, PermitAskOwner, PermitAllowAll:
	default:
		return fmt.Errorf("invalid permit_mode %q", b.PermitMode)
	}
	for i := range b.Rules {
		if err := b.Rules[i].Validate(); err != nil {
			return err
		}
	}
	if err := b.Meeting.Validate(); err != nil {
		return err
	}
	return nil
}

// Validate checks a trigger rule and compiles all regex fields.
func (r *TriggerRule) Validate() error {
	r.ID = strings.TrimSpace(r.ID)
	if !validID.MatchString(r.ID) {
		return fmt.Errorf("invalid rule_id %q", r.ID)
	}
	r.ChatID = strings.TrimSpace(r.ChatID)
	if r.ChatID == "" {
		return errors.New("rule chat_id is required (use '*' for wildcard dynamic groups)")
	}
	mode, ok := NormalizeMode(r.Mode)
	if !ok {
		return fmt.Errorf("invalid mode %q: want shadow|confirm|triage|reply", r.Mode)
	}
	r.Mode = mode
	if r.CooldownSec < 0 || r.CooldownSec > 86400 {
		return fmt.Errorf("invalid cooldown_sec %d: want 0..86400", r.CooldownSec)
	}
	for name, pat := range map[string]string{
		"pattern":              r.Pattern,
		"chat_name_pattern":    r.ChatNamePattern,
		"chat_desc_pattern":    r.ChatDescPattern,
		"chat_exclude_pattern": r.ChatExcludePattern,
	} {
		if strings.TrimSpace(pat) != "" {
			if _, err := regexp.Compile(pat); err != nil {
				return fmt.Errorf("invalid regex in %s: %w", name, err)
			}
		}
	}
	return nil
}

var (
	validID     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$`)
	validChatID = regexp.MustCompile(`^oc_[A-Za-z0-9_-]{1,125}$`)
)

// ValidChatID reports whether id is a valid Feishu group chat_id ("oc_" + 1..125 ASCII [A-Za-z0-9_-]).
func ValidChatID(id string) bool {
	return validChatID.MatchString(id)
}

// Redacted returns a copy of BotConfig with secrets stripped for display / tool output.
func (b BotConfig) Redacted() BotConfig {
	cp := b
	cp.AppSecret = ""
	cp.Meeting.CalendarUserToken = ""
	cp.Meeting.CalendarRefreshToken = ""
	return cp
}

// SessionBinding maps one (botID, routeKey) to an isolated Persona conversation (never main).
type SessionBinding struct {
	BotID       string    `json:"bot_id"`
	RouteKey    string    `json:"route_key"`
	MachineID   string    `json:"machine_id"`
	SessionID   string    `json:"session_id"`
	LastMessage time.Time `json:"last_message"`
}

// ShadowBrief stores an L1 silent background research conclusion for later 3-layer recall.
type ShadowBrief struct {
	ID              string    `json:"id"`
	BotID           string    `json:"bot_id"`
	ChatID          string    `json:"chat_id"`
	ThreadID        string    `json:"thread_id,omitempty"`
	SourceMessageID string    `json:"source_message_id"`
	RootMessageID   string    `json:"root_message_id,omitempty"`
	RuleID          string    `json:"rule_id"`
	SourceSnippet   string    `json:"source_snippet"`
	Analysis        string    `json:"analysis"`
	CreatedAt       time.Time `json:"created_at"`
}

// PendingConfirm stores an L2 draft waiting for owner DM card approval before posting to the group.
type PendingConfirm struct {
	ID              string    `json:"id"`
	BotID           string    `json:"bot_id"`
	ChatID          string    `json:"chat_id"`
	ThreadID        string    `json:"thread_id,omitempty"`
	SourceMessageID string    `json:"source_message_id"`
	ReplyInThread   bool      `json:"reply_in_thread,omitempty"`
	Title           string    `json:"title"`
	Draft           string    `json:"draft"`
	Status          string    `json:"status"` // pending | sent | dismissed
	CreatedAt       time.Time `json:"created_at"`
}

// PermitGrant records permanent user or chat-level non-owner approvals.
type PermitGrant struct {
	AllowedUsers map[string]bool `json:"allowed_users,omitempty"`
	AllowedChats map[string]bool `json:"allowed_chats,omitempty"`
}

// PendingPermit stores one non-owner @mention request waiting for owner DM confirmation.
type PendingPermit struct {
	ID           string    `json:"id"`
	BotID        string    `json:"bot_id"`
	ChatID       string    `json:"chat_id"`
	ThreadID     string    `json:"thread_id,omitempty"`
	RootID       string    `json:"root_id,omitempty"`
	MessageID    string    `json:"message_id"`
	SenderOpenID string    `json:"sender_open_id"`
	Text         string    `json:"text"`
	Status       string    `json:"status"` // pending | allowed | denied
	CreatedAt    time.Time `json:"created_at"`
}

// MeetingRecord tracks one bot meeting attendance attempt / session.
type MeetingRecord struct {
	ID             string    `json:"id"`
	BotID          string    `json:"bot_id"`
	MeetingID      string    `json:"meeting_id,omitempty"`
	MeetingNo      string    `json:"meeting_no,omitempty"`
	Topic          string    `json:"topic,omitempty"`
	Status         string    `json:"status"` // joining | active | ended | failed
	EndReason      string    `json:"end_reason,omitempty"`
	JoinedAt       time.Time `json:"joined_at,omitzero"`
	EndedAt        time.Time `json:"ended_at,omitzero"`
	LastActivityAt time.Time `json:"last_activity_at,omitzero"`
	LinesCount     int       `json:"lines_count,omitempty"`
	PollPageToken  string    `json:"poll_page_token,omitempty"`
	SummaryChatID  string    `json:"summary_chat_id,omitempty"`
	Summary        string    `json:"summary,omitempty"`
	Error          string    `json:"error,omitempty"`
}

var pageTokenParamRe = regexp.MustCompile(`(?i)([?&]page_token=)[^&\s"'<>]+`)

// Public returns a copy of MeetingRecord safe for external MCP/HTTP/UI listing
// (omitting internal poll cursors and stripping any page_token embedded in error URLs).
func (m MeetingRecord) Public() MeetingRecord {
	cp := m
	rawCursor := strings.TrimSpace(cp.PollPageToken)
	cp.PollPageToken = ""
	if cp.Error != "" {
		cp.Error = pageTokenParamRe.ReplaceAllString(cp.Error, "${1}[REDACTED]")
		if rawCursor != "" {
			cp.Error = strings.ReplaceAll(cp.Error, rawCursor, "[REDACTED]")
		}
	}
	if cp.EndReason != "" {
		cp.EndReason = pageTokenParamRe.ReplaceAllString(cp.EndReason, "${1}[REDACTED]")
		if rawCursor != "" {
			cp.EndReason = strings.ReplaceAll(cp.EndReason, rawCursor, "[REDACTED]")
		}
	}
	return cp
}

// PendingRegistration tracks an in-progress or recently finished Feishu device-code
// app registration for one bot_id. DeviceCode and AppSecret are always sealed with
// KeyRing (AES-256-GCM) before hitting disk and stripped by Redacted().
type PendingRegistration struct {
	BotID             string    `json:"bot_id"`
	Region            string    `json:"region"` // "feishu" | "lark"
	DeviceCode        string    `json:"device_code,omitempty"`
	VerificationURL   string    `json:"verification_url,omitempty"`
	UserCode          string    `json:"user_code,omitempty"`
	ExpiresAt         time.Time `json:"expires_at,omitzero"`
	IntervalSec       int       `json:"interval_sec,omitempty"`
	Status            string    `json:"status"` // pending | completed | expired | denied | failed
	LastError         string    `json:"last_error,omitempty"`
	ConfigureNote     string    `json:"configure_note,omitempty"`
	AppID             string    `json:"app_id,omitempty"`
	AppSecret         string    `json:"app_secret,omitempty"`
	BaseAppID         *string   `json:"base_app_id,omitempty"`
	OwnerOpenID       string    `json:"owner_open_id,omitempty"`
	EnableGroupAllMsg bool      `json:"enable_group_all_msg,omitempty"`
	EnableMeeting     bool      `json:"enable_meeting,omitempty"`
	EnableCalendar    bool      `json:"enable_calendar,omitempty"`
	LifecycleID       string    `json:"lifecycle_id,omitempty"`
	CreatedAt         time.Time `json:"created_at,omitzero"`
	UpdatedAt         time.Time `json:"updated_at,omitzero"`
}

func clonePendingRegistration(r PendingRegistration) PendingRegistration {
	if r.BaseAppID != nil {
		v := *r.BaseAppID
		r.BaseAppID = &v
	}
	return r
}

// Redacted returns a copy of PendingRegistration with all secret credentials removed.
func (r PendingRegistration) Redacted() PendingRegistration {
	cp := clonePendingRegistration(r)
	cp.DeviceCode = ""
	cp.AppSecret = ""
	return cp
}

// PendingCalendarAuth tracks an in-progress or recently finished Feishu Calendar
// User OAuth device-code authorization (RFC 8628) for one bot_id.
// DeviceCode is always sealed with KeyRing (AES-256-GCM) on disk and stripped by Redacted().
type PendingCalendarAuth struct {
	BotID           string    `json:"bot_id"`
	Region          string    `json:"region"` // "feishu" | "lark"
	DeviceCode      string    `json:"device_code,omitempty"`
	VerificationURL string    `json:"verification_url,omitempty"`
	UserCode        string    `json:"user_code,omitempty"`
	Scope           string    `json:"scope,omitempty"`
	ExpiresAt       time.Time `json:"expires_at,omitzero"`
	IntervalSec     int       `json:"interval_sec,omitempty"`
	Status          string    `json:"status"` // pending | completed | expired | denied | failed
	LastError       string    `json:"last_error,omitempty"`
	CreatedAt       time.Time `json:"created_at,omitzero"`
	UpdatedAt       time.Time `json:"updated_at,omitzero"`
}

// Redacted returns a copy of PendingCalendarAuth with DeviceCode stripped.
func (a PendingCalendarAuth) Redacted() PendingCalendarAuth {
	cp := a
	cp.DeviceCode = ""
	return cp
}

// PluginSettings holds extension-wide defaults inherited by newly created bots.
type PluginSettings struct {
	DefaultDomain                 string   `json:"default_domain,omitempty"` // feishu | lark
	DefaultOwnerOpenID            string   `json:"default_owner_open_id,omitempty"`
	DefaultRouteMode              string   `json:"default_route_mode,omitempty"`  // per_thread | per_chat | new_each
	DefaultPermitMode             string   `json:"default_permit_mode,omitempty"` // ask_owner | owner_only | allow_all
	DefaultSpace                  string   `json:"default_space,omitempty"`
	DefaultLauncher               string   `json:"default_launcher,omitempty"`
	DefaultMachineID              string   `json:"default_machine_id,omitempty"`
	DefaultShadow                 bool     `json:"default_shadow,omitempty"`
	DefaultMeetingAutoJoin        bool     `json:"default_meeting_auto_join,omitempty"`
	DefaultMeetingAcceptInvites   bool     `json:"default_meeting_accept_invites,omitempty"`
	DefaultMeetingTitleKeywords   []string `json:"default_meeting_title_keywords,omitempty"`
	DefaultMeetingExcludeKeywords []string `json:"default_meeting_exclude_keywords,omitempty"`
}

// DefaultPluginSettings returns the fallback plugin defaults when none are stored yet.
func DefaultPluginSettings() PluginSettings {
	return PluginSettings{
		DefaultDomain:     "feishu",
		DefaultRouteMode:  RoutePerThread,
		DefaultPermitMode: PermitAskOwner,
	}
}

// Validate normalizes and validates PluginSettings before persistence.
func (p *PluginSettings) Validate() error {
	p.DefaultDomain = strings.ToLower(strings.TrimSpace(p.DefaultDomain))
	if p.DefaultDomain == "" {
		p.DefaultDomain = "feishu"
	}
	if p.DefaultDomain != "feishu" && p.DefaultDomain != "lark" {
		return fmt.Errorf("invalid default_domain %q: want feishu or lark", p.DefaultDomain)
	}

	p.DefaultOwnerOpenID = strings.TrimSpace(p.DefaultOwnerOpenID)
	if len(p.DefaultOwnerOpenID) > 80 || hasControlOrSpace(p.DefaultOwnerOpenID) {
		return fmt.Errorf("invalid default_owner_open_id %q", p.DefaultOwnerOpenID)
	}

	p.DefaultRouteMode = strings.TrimSpace(p.DefaultRouteMode)
	if p.DefaultRouteMode == "" {
		p.DefaultRouteMode = RoutePerThread
	}
	switch p.DefaultRouteMode {
	case RoutePerThread, RoutePerChat, RouteNewEach:
	default:
		return fmt.Errorf("invalid default_route_mode %q", p.DefaultRouteMode)
	}

	p.DefaultPermitMode = strings.TrimSpace(p.DefaultPermitMode)
	if p.DefaultPermitMode == "" {
		p.DefaultPermitMode = PermitAskOwner
	}
	switch p.DefaultPermitMode {
	case PermitOwnerOnly, PermitAskOwner, PermitAllowAll:
	default:
		return fmt.Errorf("invalid default_permit_mode %q", p.DefaultPermitMode)
	}

	p.DefaultSpace = strings.TrimSpace(p.DefaultSpace)
	if utf8.RuneCountInString(p.DefaultSpace) > 64 || hasControlChar(p.DefaultSpace) {
		return fmt.Errorf("invalid default_space %q", p.DefaultSpace)
	}
	p.DefaultLauncher = strings.TrimSpace(p.DefaultLauncher)
	if utf8.RuneCountInString(p.DefaultLauncher) > 64 || hasControlChar(p.DefaultLauncher) {
		return fmt.Errorf("invalid default_launcher %q", p.DefaultLauncher)
	}
	p.DefaultMachineID = strings.TrimSpace(p.DefaultMachineID)
	if utf8.RuneCountInString(p.DefaultMachineID) > 64 || hasControlChar(p.DefaultMachineID) {
		return fmt.Errorf("invalid default_machine_id %q", p.DefaultMachineID)
	}
	p.DefaultMeetingTitleKeywords = cleanStringList(p.DefaultMeetingTitleKeywords)
	p.DefaultMeetingExcludeKeywords = cleanStringList(p.DefaultMeetingExcludeKeywords)
	return nil
}

// NewBotConfig builds a BotConfig initialized from the plugin's defaults.
func (p PluginSettings) NewBotConfig(botID string, enabled bool) BotConfig {
	eff := p
	if eff.DefaultDomain != "feishu" && eff.DefaultDomain != "lark" {
		eff.DefaultDomain = "feishu"
	}
	switch eff.DefaultRouteMode {
	case RoutePerThread, RoutePerChat, RouteNewEach:
	default:
		eff.DefaultRouteMode = RoutePerThread
	}
	switch eff.DefaultPermitMode {
	case PermitOwnerOnly, PermitAskOwner, PermitAllowAll:
	default:
		eff.DefaultPermitMode = PermitAskOwner
	}
	return BotConfig{
		ID:            strings.TrimSpace(botID),
		Enabled:       enabled,
		Domain:        eff.DefaultDomain,
		OwnerOpenID:   eff.DefaultOwnerOpenID,
		Space:         eff.DefaultSpace,
		Launcher:      eff.DefaultLauncher,
		MachineID:     eff.DefaultMachineID,
		RouteMode:     eff.DefaultRouteMode,
		PermitMode:    eff.DefaultPermitMode,
		DefaultShadow: eff.DefaultShadow,
		Meeting: MeetingConfig{
			AutoJoin:        eff.DefaultMeetingAutoJoin,
			AcceptInvites:   eff.DefaultMeetingAcceptInvites,
			TitleKeywords:   cleanStringList(eff.DefaultMeetingTitleKeywords),
			ExcludeKeywords: cleanStringList(eff.DefaultMeetingExcludeKeywords),
		},
	}
}

type stateFile struct {
	Settings             PluginSettings                 `json:"settings,omitempty"`
	Bots                 map[string]BotConfig           `json:"bots"`
	Sessions             map[string]SessionBinding      `json:"sessions"`
	ShadowBriefs         []ShadowBrief                  `json:"shadow_briefs,omitempty"`
	PendingConfirms      map[string]PendingConfirm      `json:"pending_confirms,omitempty"`
	Permits              map[string]PermitGrant         `json:"permits,omitempty"`
	PendingPermits       map[string]PendingPermit       `json:"pending_permits,omitempty"`
	SeenChats            map[string]map[string]bool     `json:"seen_chats,omitempty"`
	Meetings             []MeetingRecord                `json:"meetings,omitempty"`
	ExternalEvents       map[string]time.Time           `json:"external_meeting_events,omitempty"`
	PendingRegistrations map[string]PendingRegistration `json:"pending_registrations,omitempty"`
	PendingCalendarAuths map[string]PendingCalendarAuth `json:"pending_calendar_auths,omitempty"`
}

// Store provides thread-safe atomic persistence in the extension's private data directory (0600).
type Store struct {
	mu                 sync.RWMutex
	transcriptMu       sync.Mutex
	transcriptStats    map[string]transcriptFileStats
	path               string
	keyring            *KeyRing
	secretErrs         map[string]string
	regSecretErrs      map[string]string
	calAuthSecretErrs  map[string]string
	maxTranscriptLines int
	maxTranscriptBytes int
	data               stateFile
}

// Open loads or initializes the state file under dir.
func Open(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("store: data dir is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, wrapStorePathError("prepare data directory", err)
	}
	s := &Store{
		path: filepath.Join(dir, "state.json"),
		data: emptyState(),
	}
	raw, err := readRegularFile(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return s, nil
		}
		return nil, wrapStorePathError("read state.json", err)
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &s.data); err != nil {
			return nil, fmt.Errorf("store: decode state.json: %w", err)
		}
		ensureMaps(&s.data)
	}
	return s, nil
}

func emptyState() stateFile {
	return stateFile{
		Bots:                 map[string]BotConfig{},
		Sessions:             map[string]SessionBinding{},
		PendingConfirms:      map[string]PendingConfirm{},
		Permits:              map[string]PermitGrant{},
		PendingPermits:       map[string]PendingPermit{},
		SeenChats:            map[string]map[string]bool{},
		ExternalEvents:       map[string]time.Time{},
		PendingRegistrations: map[string]PendingRegistration{},
		PendingCalendarAuths: map[string]PendingCalendarAuth{},
	}
}

func ensureMaps(st *stateFile) {
	if st.Bots == nil {
		st.Bots = map[string]BotConfig{}
	}
	if st.Sessions == nil {
		st.Sessions = map[string]SessionBinding{}
	}
	if st.PendingConfirms == nil {
		st.PendingConfirms = map[string]PendingConfirm{}
	}
	if st.Permits == nil {
		st.Permits = map[string]PermitGrant{}
	}
	if st.PendingPermits == nil {
		st.PendingPermits = map[string]PendingPermit{}
	}
	if st.SeenChats == nil {
		st.SeenChats = map[string]map[string]bool{}
	}
	if st.ExternalEvents == nil {
		st.ExternalEvents = map[string]time.Time{}
	}
	if st.PendingRegistrations == nil {
		st.PendingRegistrations = map[string]PendingRegistration{}
	}
	if st.PendingCalendarAuths == nil {
		st.PendingCalendarAuths = map[string]PendingCalendarAuth{}
	}
}

func (s *Store) saveLocked() error {
	raw, err := s.marshalSealedStateLocked()
	if err != nil {
		return err
	}
	if err := writeAtomicFile(s.path, raw); err != nil {
		return wrapStorePathError("write state.json", err)
	}
	return nil
}

// GetSettings returns the extension-wide default settings with fallback values applied.
func (s *Store) GetSettings() PluginSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := s.data.Settings
	if out.DefaultDomain == "" {
		out.DefaultDomain = "feishu"
	}
	if out.DefaultRouteMode == "" {
		out.DefaultRouteMode = RoutePerThread
	}
	if out.DefaultPermitMode == "" {
		out.DefaultPermitMode = PermitAskOwner
	}
	return out
}

// SaveSettings validates and persists extension-wide default settings without altering existing bots.
func (s *Store) SaveSettings(cfg PluginSettings) (PluginSettings, error) {
	if err := cfg.Validate(); err != nil {
		return PluginSettings{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.data.Settings
	s.data.Settings = cfg
	if err := s.saveLocked(); err != nil {
		s.data.Settings = prev
		return PluginSettings{}, err
	}
	return cfg, nil
}

func cloneBotConfig(b BotConfig) BotConfig {
	cp := b
	if b.Rules != nil {
		cp.Rules = append([]TriggerRule(nil), b.Rules...)
	}
	if b.Meeting.TitleKeywords != nil {
		cp.Meeting.TitleKeywords = append([]string(nil), b.Meeting.TitleKeywords...)
	}
	if b.Meeting.ExcludeKeywords != nil {
		cp.Meeting.ExcludeKeywords = append([]string(nil), b.Meeting.ExcludeKeywords...)
	}
	if b.Meeting.WakeKeywords != nil {
		cp.Meeting.WakeKeywords = append([]string(nil), b.Meeting.WakeKeywords...)
	}
	return cp
}

// ListBots returns all bots sorted by ID.
func (s *Store) ListBots() []BotConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]BotConfig, 0, len(s.data.Bots))
	for _, b := range s.data.Bots {
		out = append(out, cloneBotConfig(b))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// GetBot fetches one bot by ID.
func (s *Store) GetBot(id string) (BotConfig, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.data.Bots[strings.TrimSpace(id)]
	if !ok {
		return BotConfig{}, false
	}
	return cloneBotConfig(b), true
}

// UpsertBot creates or updates a bot, preserving existing secrets when omitted.
func (s *Store) UpsertBot(b BotConfig) (BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b = cloneBotConfig(b)
	b.ID = strings.TrimSpace(b.ID)
	appIDChanged := false
	if prev, ok := s.data.Bots[b.ID]; ok {
		targetAppID := strings.TrimSpace(b.AppID)
		appIDChanged = targetAppID != "" && targetAppID != strings.TrimSpace(prev.AppID)
		if appIDChanged {
			// Credentials and calendar OAuth state belong to the previous Feishu app.
			b.Meeting.CalendarUserToken = ""
			b.Meeting.CalendarRefreshToken = ""
			b.Meeting.CalendarTokenExpiresAt = time.Time{}
			b.Meeting.CalendarAuthError = ""
		} else {
			if strings.TrimSpace(b.AppSecret) == "" {
				b.AppSecret = prev.AppSecret
			}
			if strings.TrimSpace(b.Meeting.CalendarUserToken) == "" {
				b.Meeting.CalendarUserToken = prev.Meeting.CalendarUserToken
			}
			if strings.TrimSpace(b.Meeting.CalendarRefreshToken) == "" {
				b.Meeting.CalendarRefreshToken = prev.Meeting.CalendarRefreshToken
			}
			if b.Meeting.CalendarTokenExpiresAt.IsZero() && strings.TrimSpace(b.Meeting.CalendarUserToken) == prev.Meeting.CalendarUserToken {
				b.Meeting.CalendarTokenExpiresAt = prev.Meeting.CalendarTokenExpiresAt
			}
		}
		if b.Rules == nil {
			b.Rules = append([]TriggerRule(nil), prev.Rules...)
		}
	}
	if err := b.Validate(); err != nil {
		return BotConfig{}, err
	}
	b.UpdatedAt = time.Now().UTC()
	prev, hadPrev := s.data.Bots[b.ID]
	prevCalAuth, hadCalAuth := s.data.PendingCalendarAuths[b.ID]
	s.data.Bots[b.ID] = b
	if appIDChanged {
		delete(s.data.PendingCalendarAuths, b.ID)
	}
	if err := s.saveLocked(); err != nil {
		if hadPrev {
			s.data.Bots[b.ID] = prev
		} else {
			delete(s.data.Bots, b.ID)
		}
		if hadCalAuth {
			s.data.PendingCalendarAuths[b.ID] = prevCalAuth
		}
		return BotConfig{}, err
	}
	if s.secretErrs != nil && !IsSealed(b.AppSecret) && !IsSealed(b.Meeting.CalendarUserToken) && !IsSealed(b.Meeting.CalendarRefreshToken) {
		delete(s.secretErrs, b.ID)
	}
	return cloneBotConfig(b), nil
}

var (
	// ErrBotNotFound reports that the target bot no longer exists in the store.
	ErrBotNotFound = errors.New("bot not found")
	// ErrBotAppChanged reports that the target bot was rebound to a different Feishu AppID.
	ErrBotAppChanged = errors.New("bot app credentials changed")
	// ErrCalendarAuthChanged reports that the stored calendar refresh token changed or was cleared.
	ErrCalendarAuthChanged = errors.New("calendar auth changed")
	// ErrRegistrationStale reports that a pending registration was removed, replaced,
	// or belongs to a bot that was deleted or recreated.
	ErrRegistrationStale = errors.New("registration is no longer current")
)

// UpdateBotCalendarToken atomically updates only the calendar OAuth fields on an existing bot,
// preserving concurrent edits to other settings and refusing to resurrect a deleted bot or
// apply a token obtained for a different AppID.
func (s *Store) UpdateBotCalendarToken(botID, expectedAppID, accessToken, refreshToken string, replaceEmptyRefresh bool, expiresAt time.Time) (BotConfig, error) {
	return s.updateBotCalendarToken(botID, expectedAppID, nil, accessToken, refreshToken, replaceEmptyRefresh, expiresAt)
}

// UpdateBotCalendarTokenIfRefresh updates calendar tokens only when the stored refresh token
// still matches expectedRefreshToken, fencing stale refreshes against ClearCalendarAuth or a
// concurrent re-authorization.
func (s *Store) UpdateBotCalendarTokenIfRefresh(botID, expectedAppID, expectedRefreshToken, accessToken, refreshToken string, expiresAt time.Time) (BotConfig, error) {
	return s.updateBotCalendarToken(botID, expectedAppID, &expectedRefreshToken, accessToken, refreshToken, false, expiresAt)
}

func (s *Store) updateBotCalendarToken(botID, expectedAppID string, expectedRefresh *string, accessToken, refreshToken string, replaceEmptyRefresh bool, expiresAt time.Time) (BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := strings.TrimSpace(botID)
	prev, ok := s.data.Bots[id]
	if !ok {
		return BotConfig{}, fmt.Errorf("%w: %q", ErrBotNotFound, id)
	}
	if exp := strings.TrimSpace(expectedAppID); exp != "" && strings.TrimSpace(prev.AppID) != exp {
		return BotConfig{}, fmt.Errorf("%w: bot %q", ErrBotAppChanged, id)
	}
	if expectedRefresh != nil && strings.TrimSpace(prev.Meeting.CalendarRefreshToken) != strings.TrimSpace(*expectedRefresh) {
		return BotConfig{}, fmt.Errorf("%w: bot %q", ErrCalendarAuthChanged, id)
	}
	b := cloneBotConfig(prev)
	b.Meeting.CalendarUserToken = strings.TrimSpace(accessToken)
	if rt := strings.TrimSpace(refreshToken); rt != "" || replaceEmptyRefresh {
		b.Meeting.CalendarRefreshToken = rt
	}
	b.Meeting.CalendarTokenExpiresAt = expiresAt.UTC()
	b.Meeting.CalendarAuthError = ""
	if err := b.Meeting.Validate(); err != nil {
		return BotConfig{}, err
	}
	b.UpdatedAt = time.Now().UTC()
	s.data.Bots[id] = b
	if err := s.saveLocked(); err != nil {
		s.data.Bots[id] = prev
		return BotConfig{}, err
	}
	if s.secretErrs != nil && !IsSealed(b.AppSecret) && !IsSealed(b.Meeting.CalendarUserToken) && !IsSealed(b.Meeting.CalendarRefreshToken) {
		delete(s.secretErrs, id)
	}
	return cloneBotConfig(b), nil
}

// ApplyRegistrationCredentials atomically binds one-click registration credentials to an
// existing bot, refusing to resurrect a deleted bot or overwrite a concurrent AppID rebind.
// expectedBaseAppID is nil for legacy pending registrations created before the fence existed.
// It also requires a current pending registration carrying the same credentials so a late
// poll result cannot apply to a bot recreated under the same ID.
func (s *Store) ApplyRegistrationCredentials(botID string, expectedBaseAppID *string, appID, appSecret, ownerOpenID, domain string, acceptInvites bool) (BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := strings.TrimSpace(botID)
	cur, ok := s.data.PendingRegistrations[id]
	if !ok ||
		strings.TrimSpace(cur.AppID) != strings.TrimSpace(appID) ||
		strings.TrimSpace(cur.AppSecret) != strings.TrimSpace(appSecret) ||
		!sameOptionalString(cur.BaseAppID, expectedBaseAppID) {
		return BotConfig{}, fmt.Errorf("%w: registration for %q was removed or replaced", ErrRegistrationStale, id)
	}
	return s.applyRegistrationCredentialsLocked(id, expectedBaseAppID, appID, appSecret, ownerOpenID, domain, acceptInvites)
}

// ApplyRegistrationCredentialsFor binds credentials only while reg is still the current
// pending registration for an existing bot. domain must already be normalized by the caller.
func (s *Store) ApplyRegistrationCredentialsFor(reg PendingRegistration, domain string) (BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.requireCurrentRegistrationLocked(reg); err != nil {
		return BotConfig{}, err
	}
	return s.applyRegistrationCredentialsLocked(
		strings.TrimSpace(reg.BotID),
		reg.BaseAppID,
		reg.AppID,
		reg.AppSecret,
		reg.OwnerOpenID,
		domain,
		reg.EnableMeeting,
	)
}

func sameOptionalString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return strings.TrimSpace(*a) == strings.TrimSpace(*b)
}

func (s *Store) requireCurrentRegistrationLocked(reg PendingRegistration) error {
	id := strings.TrimSpace(reg.BotID)
	if _, ok := s.data.Bots[id]; !ok {
		return fmt.Errorf("%w: bot %q was removed", ErrRegistrationStale, id)
	}
	cur, ok := s.data.PendingRegistrations[id]
	if !ok ||
		reg.CreatedAt.IsZero() ||
		!cur.CreatedAt.Equal(reg.CreatedAt) ||
		cur.LifecycleID != reg.LifecycleID {
		return fmt.Errorf("%w: registration for %q was removed or replaced", ErrRegistrationStale, id)
	}
	return nil
}

func (s *Store) applyRegistrationCredentialsLocked(botID string, expectedBaseAppID *string, appID, appSecret, ownerOpenID, domain string, acceptInvites bool) (BotConfig, error) {
	id := strings.TrimSpace(botID)
	prev, ok := s.data.Bots[id]
	if !ok {
		return BotConfig{}, fmt.Errorf("%w: %q", ErrBotNotFound, id)
	}
	if expectedBaseAppID != nil {
		curApp := strings.TrimSpace(prev.AppID)
		targetApp := strings.TrimSpace(appID)
		alreadyApplied := curApp == targetApp && strings.TrimSpace(prev.AppSecret) == strings.TrimSpace(appSecret)
		if curApp != strings.TrimSpace(*expectedBaseAppID) && !alreadyApplied {
			return BotConfig{}, fmt.Errorf("%w: bot %q", ErrBotAppChanged, id)
		}
	}
	b := cloneBotConfig(prev)
	appIDChanged := strings.TrimSpace(prev.AppID) != strings.TrimSpace(appID)
	b.AppID = strings.TrimSpace(appID)
	b.AppSecret = strings.TrimSpace(appSecret)
	if appIDChanged {
		b.Meeting.CalendarUserToken = ""
		b.Meeting.CalendarRefreshToken = ""
		b.Meeting.CalendarTokenExpiresAt = time.Time{}
		b.Meeting.CalendarAuthError = ""
	}
	if d := strings.TrimSpace(domain); d != "" {
		b.Domain = d
	}
	if strings.TrimSpace(b.OwnerOpenID) == "" && strings.TrimSpace(ownerOpenID) != "" {
		b.OwnerOpenID = strings.TrimSpace(ownerOpenID)
	}
	b.Enabled = true
	if acceptInvites && !b.Meeting.AcceptInvites {
		b.Meeting.AcceptInvites = true
	}
	if err := b.Validate(); err != nil {
		return BotConfig{}, err
	}
	b.UpdatedAt = time.Now().UTC()
	prevCalAuth, hadCalAuth := s.data.PendingCalendarAuths[id]
	s.data.Bots[id] = b
	if appIDChanged {
		delete(s.data.PendingCalendarAuths, id)
	}
	if err := s.saveLocked(); err != nil {
		s.data.Bots[id] = prev
		if hadCalAuth {
			s.data.PendingCalendarAuths[id] = prevCalAuth
		}
		return BotConfig{}, err
	}
	if s.secretErrs != nil && !IsSealed(b.AppSecret) && !IsSealed(b.Meeting.CalendarUserToken) && !IsSealed(b.Meeting.CalendarRefreshToken) {
		delete(s.secretErrs, id)
	}
	return cloneBotConfig(b), nil
}

// FailBotCalendarAuth atomically clears expired/revoked calendar tokens and records authErr
// on an existing bot matching expectedAppID without overwriting concurrent bot edits.
func (s *Store) FailBotCalendarAuth(botID, expectedAppID, authErr string) (BotConfig, error) {
	return s.failBotCalendarAuth(botID, expectedAppID, nil, authErr)
}

// FailBotCalendarAuthIfRefresh clears dead calendar tokens only when the stored refresh
// token still matches expectedRefreshToken.
func (s *Store) FailBotCalendarAuthIfRefresh(botID, expectedAppID, expectedRefreshToken, authErr string) (BotConfig, error) {
	return s.failBotCalendarAuth(botID, expectedAppID, &expectedRefreshToken, authErr)
}

func (s *Store) failBotCalendarAuth(botID, expectedAppID string, expectedRefresh *string, authErr string) (BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := strings.TrimSpace(botID)
	prev, ok := s.data.Bots[id]
	if !ok {
		return BotConfig{}, fmt.Errorf("%w: %q", ErrBotNotFound, id)
	}
	if exp := strings.TrimSpace(expectedAppID); exp != "" && strings.TrimSpace(prev.AppID) != exp {
		return BotConfig{}, fmt.Errorf("%w: bot %q", ErrBotAppChanged, id)
	}
	if expectedRefresh != nil && strings.TrimSpace(prev.Meeting.CalendarRefreshToken) != strings.TrimSpace(*expectedRefresh) {
		return BotConfig{}, fmt.Errorf("%w: bot %q", ErrCalendarAuthChanged, id)
	}
	b := cloneBotConfig(prev)
	b.Meeting.CalendarUserToken = ""
	b.Meeting.CalendarRefreshToken = ""
	b.Meeting.CalendarTokenExpiresAt = time.Time{}
	b.Meeting.CalendarAuthError = strings.TrimSpace(authErr)
	b.UpdatedAt = time.Now().UTC()
	s.data.Bots[id] = b
	if err := s.saveLocked(); err != nil {
		s.data.Bots[id] = prev
		return BotConfig{}, err
	}
	if s.secretErrs != nil && !IsSealed(b.AppSecret) {
		delete(s.secretErrs, id)
	}
	return cloneBotConfig(b), nil
}

// ClearBotCalendarAuth explicitly clears saved calendar OAuth/manual tokens and auth error for botID.
func (s *Store) ClearBotCalendarAuth(botID string) (BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := strings.TrimSpace(botID)
	b, ok := s.data.Bots[id]
	if !ok {
		return BotConfig{}, fmt.Errorf("bot %q not found", id)
	}
	prev := b
	b.Meeting.CalendarUserToken = ""
	b.Meeting.CalendarRefreshToken = ""
	b.Meeting.CalendarTokenExpiresAt = time.Time{}
	b.Meeting.CalendarAuthError = ""
	b.UpdatedAt = time.Now().UTC()
	s.data.Bots[id] = b
	if err := s.saveLocked(); err != nil {
		s.data.Bots[id] = prev
		return BotConfig{}, err
	}
	if s.secretErrs != nil && !IsSealed(b.AppSecret) {
		delete(s.secretErrs, id)
	}
	return b, nil
}

// DeleteBot removes a bot and its associated routes, permits, confirmations, and briefs.
func (s *Store) DeleteBot(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = strings.TrimSpace(id)
	prevBot, ok := s.data.Bots[id]
	if !ok {
		return false, nil
	}
	prevPermit, hadPermit := s.data.Permits[id]
	prevSeen, hadSeen := s.data.SeenChats[id]
	prevReg, hadReg := s.data.PendingRegistrations[id]
	prevCalAuth, hadCalAuth := s.data.PendingCalendarAuths[id]
	removedSessions := map[string]SessionBinding{}
	for k, v := range s.data.Sessions {
		if v.BotID == id {
			removedSessions[k] = v
		}
	}
	removedConfirms := map[string]PendingConfirm{}
	for k, v := range s.data.PendingConfirms {
		if v.BotID == id {
			removedConfirms[k] = v
		}
	}
	removedPermits := map[string]PendingPermit{}
	for k, v := range s.data.PendingPermits {
		if v.BotID == id {
			removedPermits[k] = v
		}
	}
	prevBriefs := s.data.ShadowBriefs
	keptBriefs := make([]ShadowBrief, 0, len(prevBriefs))
	for _, b := range prevBriefs {
		if b.BotID != id {
			keptBriefs = append(keptBriefs, b)
		}
	}

	delete(s.data.Bots, id)
	delete(s.data.Permits, id)
	delete(s.data.SeenChats, id)
	delete(s.data.PendingRegistrations, id)
	delete(s.data.PendingCalendarAuths, id)
	for k := range removedSessions {
		delete(s.data.Sessions, k)
	}
	for k := range removedConfirms {
		delete(s.data.PendingConfirms, k)
	}
	for k := range removedPermits {
		delete(s.data.PendingPermits, k)
	}
	s.data.ShadowBriefs = keptBriefs

	if err := s.saveLocked(); err != nil {
		s.data.Bots[id] = prevBot
		if hadPermit {
			s.data.Permits[id] = prevPermit
		}
		if hadSeen {
			s.data.SeenChats[id] = prevSeen
		}
		if hadReg {
			s.data.PendingRegistrations[id] = prevReg
		}
		if hadCalAuth {
			s.data.PendingCalendarAuths[id] = prevCalAuth
		}
		for k, v := range removedSessions {
			s.data.Sessions[k] = v
		}
		for k, v := range removedConfirms {
			s.data.PendingConfirms[k] = v
		}
		for k, v := range removedPermits {
			s.data.PendingPermits[k] = v
		}
		s.data.ShadowBriefs = prevBriefs
		return false, err
	}
	if s.secretErrs != nil {
		delete(s.secretErrs, id)
	}
	if s.regSecretErrs != nil {
		delete(s.regSecretErrs, id)
	}
	if s.calAuthSecretErrs != nil {
		delete(s.calAuthSecretErrs, id)
	}
	return true, nil
}

// UpsertRule adds, updates, or deletes a trigger rule on botID.
func (s *Store) UpsertRule(botID string, rule TriggerRule, remove bool) (BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	botID = strings.TrimSpace(botID)
	prevBot, ok := s.data.Bots[botID]
	if !ok {
		return BotConfig{}, fmt.Errorf("bot %q not found", botID)
	}
	bot := cloneBotConfig(prevBot)
	if remove {
		rule.ID = strings.TrimSpace(rule.ID)
		filtered := make([]TriggerRule, 0, len(bot.Rules))
		for _, r := range bot.Rules {
			if r.ID != rule.ID {
				filtered = append(filtered, r)
			}
		}
		bot.Rules = filtered
	} else {
		if err := rule.Validate(); err != nil {
			return BotConfig{}, err
		}
		replaced := false
		for i := range bot.Rules {
			if bot.Rules[i].ID == rule.ID {
				bot.Rules[i] = rule
				replaced = true
				break
			}
		}
		if !replaced {
			bot.Rules = append(bot.Rules, rule)
		}
	}
	bot.UpdatedAt = time.Now().UTC()
	s.data.Bots[botID] = bot
	if err := s.saveLocked(); err != nil {
		s.data.Bots[botID] = prevBot
		return BotConfig{}, err
	}
	return cloneBotConfig(bot), nil
}

// GetSession looks up a conversation binding for (botID, routeKey).
func (s *Store) GetSession(botID, routeKey string) (SessionBinding, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.data.Sessions[botID+"::"+routeKey]
	return b, ok
}

// SaveSession persists a conversation binding.
func (s *Store) SaveSession(b SessionBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b.LastMessage = time.Now().UTC()
	key := b.BotID + "::" + b.RouteKey
	prev, hadPrev := s.data.Sessions[key]
	var prevAll map[string]SessionBinding
	if len(s.data.Sessions) >= 2000 {
		prevAll = make(map[string]SessionBinding, len(s.data.Sessions))
		for k, v := range s.data.Sessions {
			prevAll[k] = v
		}
	}
	s.data.Sessions[key] = b
	// Bound total stored routes to 2000.
	if len(s.data.Sessions) > 2000 {
		type kv struct {
			k string
			t time.Time
		}
		all := make([]kv, 0, len(s.data.Sessions))
		for k, v := range s.data.Sessions {
			all = append(all, kv{k, v.LastMessage})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
		for _, item := range all[:len(all)-1800] {
			delete(s.data.Sessions, item.k)
		}
	}
	if err := s.saveLocked(); err != nil {
		if prevAll != nil {
			s.data.Sessions = prevAll
		} else if hadPrev {
			s.data.Sessions[key] = prev
		} else {
			delete(s.data.Sessions, key)
		}
		return err
	}
	return nil
}

// DeleteSession clears one thread/chat route (used by /clear or /new).
func (s *Store) DeleteSession(botID, routeKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := botID + "::" + routeKey
	prev, hadPrev := s.data.Sessions[key]
	delete(s.data.Sessions, key)
	if err := s.saveLocked(); err != nil {
		if hadPrev {
			s.data.Sessions[key] = prev
		}
		return err
	}
	return nil
}

// AddShadowBrief records an L1 silent research brief (bounded to 500 newest entries).
func (s *Store) AddShadowBrief(brief ShadowBrief) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if brief.ID == "" {
		brief.ID = NewID("sb")
	}
	if brief.CreatedAt.IsZero() {
		brief.CreatedAt = time.Now().UTC()
	}
	prev := s.data.ShadowBriefs
	s.data.ShadowBriefs = append(s.data.ShadowBriefs, brief)
	if len(s.data.ShadowBriefs) > 500 {
		s.data.ShadowBriefs = s.data.ShadowBriefs[len(s.data.ShadowBriefs)-500:]
	}
	if err := s.saveLocked(); err != nil {
		s.data.ShadowBriefs = prev
		return err
	}
	return nil
}

// RecallShadowBriefs performs 3-layer recall (exact message/root -> same thread -> recent chat within 30m).
func (s *Store) RecallShadowBriefs(botID, chatID, threadID, parentID, rootID string, now time.Time) []ShadowBrief {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var exact, sameThread, recentChat []ShadowBrief
	cutoff := now.Add(-30 * time.Minute)
	for i := len(s.data.ShadowBriefs) - 1; i >= 0; i-- {
		b := s.data.ShadowBriefs[i]
		if b.BotID != botID || b.ChatID != chatID {
			continue
		}
		switch {
		case (parentID != "" && b.SourceMessageID == parentID) || (rootID != "" && (b.SourceMessageID == rootID || b.RootMessageID == rootID)):
			exact = append(exact, b)
		case threadID != "" && b.ThreadID == threadID:
			sameThread = append(sameThread, b)
		case b.CreatedAt.After(cutoff):
			recentChat = append(recentChat, b)
		}
	}
	var out []ShadowBrief
	out = append(out, exact...)
	out = append(out, sameThread...)
	out = append(out, recentChat...)
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

const maxPendingCardEntries = 500

// SaveConfirm stores a pending L2 confirmation draft (bounded to maxPendingCardEntries).
func (s *Store) SaveConfirm(c PendingConfirm) (PendingConfirm, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.ID == "" {
		c.ID = NewID("cf")
	}
	if c.Status == "" {
		c.Status = "pending"
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	prev, hadPrev := s.data.PendingConfirms[c.ID]
	var prevAll map[string]PendingConfirm
	if len(s.data.PendingConfirms) >= maxPendingCardEntries {
		prevAll = make(map[string]PendingConfirm, len(s.data.PendingConfirms))
		for k, v := range s.data.PendingConfirms {
			prevAll[k] = v
		}
	}
	s.data.PendingConfirms[c.ID] = c
	if len(s.data.PendingConfirms) > maxPendingCardEntries {
		prunePendingConfirmsLocked(s.data.PendingConfirms, maxPendingCardEntries)
	}
	if err := s.saveLocked(); err != nil {
		if prevAll != nil {
			s.data.PendingConfirms = prevAll
		} else if hadPrev {
			s.data.PendingConfirms[c.ID] = prev
		} else {
			delete(s.data.PendingConfirms, c.ID)
		}
		return PendingConfirm{}, err
	}
	return c, nil
}

func prunePendingConfirmsLocked(m map[string]PendingConfirm, capSize int) {
	type item struct {
		id       string
		resolved bool
		at       time.Time
	}
	all := make([]item, 0, len(m))
	for k, v := range m {
		all = append(all, item{id: k, resolved: v.Status != "pending", at: v.CreatedAt})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].resolved != all[j].resolved {
			return all[i].resolved
		}
		if !all[i].at.Equal(all[j].at) {
			return all[i].at.Before(all[j].at)
		}
		return all[i].id < all[j].id
	})
	for _, it := range all[:len(all)-capSize] {
		delete(m, it.id)
	}
}

// ClaimConfirm transitions a pending L2 confirmation atomically so double-taps cannot double-post.
func (s *Store) ClaimConfirm(id, nextStatus string) (PendingConfirm, bool, error) {
	return s.ClaimConfirmForBot("", id, nextStatus)
}

// ClaimConfirmForBot atomically claims a pending L2 confirmation owned by botID (when non-empty).
func (s *Store) ClaimConfirmForBot(botID, id, nextStatus string) (PendingConfirm, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	botID = strings.TrimSpace(botID)
	c, ok := s.data.PendingConfirms[id]
	if !ok || c.Status != "pending" {
		return PendingConfirm{}, false, nil
	}
	if botID != "" && c.BotID != botID {
		return PendingConfirm{}, false, nil
	}
	prev := c
	c.Status = nextStatus
	s.data.PendingConfirms[id] = c
	if err := s.saveLocked(); err != nil {
		s.data.PendingConfirms[id] = prev
		return PendingConfirm{}, false, err
	}
	return c, true, nil
}

// IsPermitted checks whether senderOpenID in chatID is already allowed for botID.
func (s *Store) IsPermitted(botID, chatID, senderOpenID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	g := s.data.Permits[botID]
	return g.AllowedUsers[senderOpenID] || g.AllowedChats[chatID]
}

// GrantPermit permanently approves a user or an entire chat on botID.
func clonePermitGrant(g PermitGrant) PermitGrant {
	cp := PermitGrant{}
	if g.AllowedUsers != nil {
		cp.AllowedUsers = make(map[string]bool, len(g.AllowedUsers))
		for k, v := range g.AllowedUsers {
			cp.AllowedUsers[k] = v
		}
	}
	if g.AllowedChats != nil {
		cp.AllowedChats = make(map[string]bool, len(g.AllowedChats))
		for k, v := range g.AllowedChats {
			cp.AllowedChats[k] = v
		}
	}
	return cp
}

func (s *Store) GrantPermit(botID, chatID, userOpenID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, hadPrev := s.data.Permits[botID]
	g := clonePermitGrant(prev)
	if chatID != "" {
		if g.AllowedChats == nil {
			g.AllowedChats = map[string]bool{}
		}
		g.AllowedChats[chatID] = true
	}
	if userOpenID != "" {
		if g.AllowedUsers == nil {
			g.AllowedUsers = map[string]bool{}
		}
		g.AllowedUsers[userOpenID] = true
	}
	s.data.Permits[botID] = g
	if err := s.saveLocked(); err != nil {
		if hadPrev {
			s.data.Permits[botID] = prev
		} else {
			delete(s.data.Permits, botID)
		}
		return err
	}
	return nil
}

// SavePendingPermit stores a pending non-owner request for owner DM approval (bounded to maxPendingCardEntries).
func (s *Store) SavePendingPermit(p PendingPermit) (PendingPermit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.ID == "" {
		p.ID = NewID("pm")
	}
	if p.Status == "" {
		p.Status = "pending"
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	prev, hadPrev := s.data.PendingPermits[p.ID]
	var prevAll map[string]PendingPermit
	if len(s.data.PendingPermits) >= maxPendingCardEntries {
		prevAll = make(map[string]PendingPermit, len(s.data.PendingPermits))
		for k, v := range s.data.PendingPermits {
			prevAll[k] = v
		}
	}
	s.data.PendingPermits[p.ID] = p
	if len(s.data.PendingPermits) > maxPendingCardEntries {
		prunePendingPermitsLocked(s.data.PendingPermits, maxPendingCardEntries)
	}
	if err := s.saveLocked(); err != nil {
		if prevAll != nil {
			s.data.PendingPermits = prevAll
		} else if hadPrev {
			s.data.PendingPermits[p.ID] = prev
		} else {
			delete(s.data.PendingPermits, p.ID)
		}
		return PendingPermit{}, err
	}
	return p, nil
}

func prunePendingPermitsLocked(m map[string]PendingPermit, capSize int) {
	type item struct {
		id       string
		resolved bool
		at       time.Time
	}
	all := make([]item, 0, len(m))
	for k, v := range m {
		all = append(all, item{id: k, resolved: v.Status != "pending", at: v.CreatedAt})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].resolved != all[j].resolved {
			return all[i].resolved
		}
		if !all[i].at.Equal(all[j].at) {
			return all[i].at.Before(all[j].at)
		}
		return all[i].id < all[j].id
	})
	for _, it := range all[:len(all)-capSize] {
		delete(m, it.id)
	}
}

// ClaimPendingPermit atomically resolves a pending permit request.
func (s *Store) ClaimPendingPermit(id, nextStatus string) (PendingPermit, bool, error) {
	return s.ClaimPendingPermitForBot("", id, nextStatus)
}

// ClaimPendingPermitForBot atomically resolves a pending permit owned by botID (when non-empty).
func (s *Store) ClaimPendingPermitForBot(botID, id, nextStatus string) (PendingPermit, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	botID = strings.TrimSpace(botID)
	p, ok := s.data.PendingPermits[id]
	if !ok || p.Status != "pending" {
		return PendingPermit{}, false, nil
	}
	if botID != "" && p.BotID != botID {
		return PendingPermit{}, false, nil
	}
	prev := p
	p.Status = nextStatus
	s.data.PendingPermits[id] = p
	if err := s.saveLocked(); err != nil {
		s.data.PendingPermits[id] = prev
		return PendingPermit{}, false, err
	}
	return p, true, nil
}

// MarkChatsSeen records existing chat IDs and returns which ones were newly discovered.
// On the first call for a bot (when watermark was empty), it seeds all IDs without reporting them as new
// so historical chats are never replayed.
func (s *Store) MarkChatsSeen(botID string, chatIDs []string) ([]string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.data.SeenChats[botID]
	initial := len(prev) == 0
	seen := make(map[string]bool, len(prev)+len(chatIDs))
	for cid, v := range prev {
		seen[cid] = v
	}
	s.data.SeenChats[botID] = seen
	var newly []string
	for _, cid := range chatIDs {
		if cid == "" {
			continue
		}
		if !seen[cid] {
			seen[cid] = true
			if !initial {
				newly = append(newly, cid)
			}
		}
	}
	if err := s.saveLocked(); err != nil {
		if prev == nil {
			delete(s.data.SeenChats, botID)
		} else {
			s.data.SeenChats[botID] = prev
		}
		return nil, initial, err
	}
	return newly, initial, nil
}

// SaveMeeting appends or updates a meeting record (keeping the latest 100) and
// removes persisted transcript JSONL files for any evicted finished meetings.
// Still-active/joining meetings are never evicted so live transcript files stay intact.
func (s *Store) SaveMeeting(rec MeetingRecord) error {
	var evictedIDs []string

	s.mu.Lock()
	prevMeetings := append([]MeetingRecord(nil), s.data.Meetings...)
	if rec.ID == "" {
		rec.ID = NewID("mt")
	}
	replaced := false
	for i := range s.data.Meetings {
		if s.data.Meetings[i].ID == rec.ID {
			s.data.Meetings[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		s.data.Meetings = append(s.data.Meetings, rec)
		if len(s.data.Meetings) > 100 {
			toEvict := len(s.data.Meetings) - 100
			kept := make([]MeetingRecord, 0, len(s.data.Meetings))
			for _, existing := range s.data.Meetings {
				if toEvict > 0 && existing.Status != "active" && existing.Status != "joining" {
					if existing.ID != "" {
						evictedIDs = append(evictedIDs, existing.ID)
					}
					toEvict--
					continue
				}
				kept = append(kept, existing)
			}
			s.data.Meetings = kept
		}
	}
	err := s.saveLocked()
	if err != nil {
		s.data.Meetings = prevMeetings
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	for _, id := range evictedIDs {
		_ = s.DeleteMeetingTranscript(id)
	}
	return nil
}

// FindMeeting resolves a meeting record by record ID ("mt_..."), Feishu meeting_id,
// or 9-digit meeting_no (optionally filtered by botID). When query is empty, it returns
// the newest meeting matching botID.
func (s *Store) FindMeeting(botID, query string) (MeetingRecord, bool) {
	botID = strings.TrimSpace(botID)
	q := strings.TrimSpace(query)
	s.mu.RLock()
	defer s.mu.RUnlock()

	if q == "" {
		for i := len(s.data.Meetings) - 1; i >= 0; i-- {
			m := s.data.Meetings[i]
			if botID != "" && m.BotID != botID {
				continue
			}
			return m, true
		}
		return MeetingRecord{}, false
	}

	// Priority: exact record ID -> Feishu meeting_id -> meeting_no (newest first).
	for i := len(s.data.Meetings) - 1; i >= 0; i-- {
		m := s.data.Meetings[i]
		if botID != "" && m.BotID != botID {
			continue
		}
		if m.ID == q {
			return m, true
		}
	}
	for i := len(s.data.Meetings) - 1; i >= 0; i-- {
		m := s.data.Meetings[i]
		if botID != "" && m.BotID != botID {
			continue
		}
		if m.MeetingID != "" && m.MeetingID == q {
			return m, true
		}
	}
	digits := digitsOnly(q)
	for i := len(s.data.Meetings) - 1; i >= 0; i-- {
		m := s.data.Meetings[i]
		if botID != "" && m.BotID != botID {
			continue
		}
		if m.MeetingNo != "" && (m.MeetingNo == q || (digits != "" && digitsOnly(m.MeetingNo) == digits)) {
			return m, true
		}
	}
	return MeetingRecord{}, false
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ListMeetings returns recent meeting records (optionally filtered by botID), newest first.
func (s *Store) ListMeetings(botID string) []MeetingRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []MeetingRecord
	for i := len(s.data.Meetings) - 1; i >= 0; i-- {
		m := s.data.Meetings[i]
		if botID != "" && m.BotID != botID {
			continue
		}
		out = append(out, m)
	}
	return out
}

// HasExternalMeetingEvent reports whether an external auto-join event key is
// recorded within the given retention window relative to now.
func (s *Store) HasExternalMeetingEvent(key string, now time.Time, retention time.Duration) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	at, ok := s.data.ExternalEvents[key]
	if !ok {
		return false
	}
	if retention > 0 && now.Sub(at) >= retention {
		return false
	}
	return true
}

// RecordExternalMeetingEvent persists an external auto-join event key for
// restart-resilient idempotency, pruning entries older than retention and
// capping the stored set to maxEntries newest keys.
func (s *Store) RecordExternalMeetingEvent(key string, now time.Time, retention time.Duration, maxEntries int) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prevEvents := make(map[string]time.Time, len(s.data.ExternalEvents))
	for k, at := range s.data.ExternalEvents {
		prevEvents[k] = at
	}
	events := make(map[string]time.Time, len(prevEvents)+1)
	for k, at := range prevEvents {
		events[k] = at
	}
	if retention > 0 {
		cutoff := now.Add(-retention)
		for k, at := range events {
			if !at.After(cutoff) {
				delete(events, k)
			}
		}
	}
	events[key] = now
	if maxEntries > 0 && len(events) > maxEntries {
		type kv struct {
			k string
			t time.Time
		}
		all := make([]kv, 0, len(events))
		for k, t := range events {
			all = append(all, kv{k: k, t: t})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].t.Equal(all[j].t) {
				return all[i].k < all[j].k
			}
			return all[i].t.Before(all[j].t)
		})
		for _, item := range all[:len(all)-maxEntries] {
			delete(events, item.k)
		}
	}
	s.data.ExternalEvents = events
	if err := s.saveLocked(); err != nil {
		s.data.ExternalEvents = prevEvents
		return err
	}
	return nil
}

// SaveRegistration persists a PendingRegistration keyed by bot_id.
// DeviceCode and AppSecret are encrypted with KeyRing when marshaled to disk.
func (s *Store) SaveRegistration(reg PendingRegistration) (PendingRegistration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveRegistrationLocked(reg)
}

// SaveRegistrationForBot persists a new registration only while the bot still exists with
// the same UpdatedAt snapshot captured before the registration began.
func (s *Store) SaveRegistrationForBot(reg PendingRegistration, expectedBotUpdatedAt time.Time) (PendingRegistration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := strings.TrimSpace(reg.BotID)
	bot, ok := s.data.Bots[id]
	if !ok {
		return PendingRegistration{}, fmt.Errorf("%w: bot %q was removed", ErrRegistrationStale, id)
	}
	if !bot.UpdatedAt.Equal(expectedBotUpdatedAt) {
		return PendingRegistration{}, fmt.Errorf("%w: bot %q changed", ErrRegistrationStale, id)
	}
	return s.saveRegistrationLocked(reg)
}

// SaveRegistrationIfCurrent updates a pending registration only while the bot and the same
// registration lifecycle (CreatedAt) are still present, so late poll results cannot recreate
// deleted registrations or write to a bot recreated under the same ID.
func (s *Store) SaveRegistrationIfCurrent(reg PendingRegistration) (PendingRegistration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.requireCurrentRegistrationLocked(reg); err != nil {
		return PendingRegistration{}, err
	}
	return s.saveRegistrationLocked(reg)
}

func (s *Store) saveRegistrationLocked(reg PendingRegistration) (PendingRegistration, error) {
	reg = clonePendingRegistration(reg)
	reg.BotID = strings.TrimSpace(reg.BotID)
	if !validID.MatchString(reg.BotID) {
		return PendingRegistration{}, fmt.Errorf("invalid bot_id %q", reg.BotID)
	}
	if reg.Region == "" {
		reg.Region = "feishu"
	}
	if reg.Status == "" {
		reg.Status = RegStatusPending
	}
	now := time.Now().UTC()
	prev, hadPrev := s.data.PendingRegistrations[reg.BotID]
	if reg.CreatedAt.IsZero() {
		if hadPrev && !prev.CreatedAt.IsZero() {
			reg.CreatedAt = prev.CreatedAt
		} else {
			reg.CreatedAt = now
		}
	}
	if reg.LifecycleID == "" && hadPrev {
		reg.LifecycleID = prev.LifecycleID
	}
	reg.UpdatedAt = now
	s.data.PendingRegistrations[reg.BotID] = reg
	if err := s.saveLocked(); err != nil {
		if hadPrev {
			s.data.PendingRegistrations[reg.BotID] = prev
		} else {
			delete(s.data.PendingRegistrations, reg.BotID)
		}
		return PendingRegistration{}, err
	}
	if s.regSecretErrs != nil && !IsSealed(reg.DeviceCode) && !IsSealed(reg.AppSecret) {
		delete(s.regSecretErrs, reg.BotID)
	}
	return clonePendingRegistration(reg), nil
}

// GetRegistration returns the stored registration state for botID, if any.
func (s *Store) GetRegistration(botID string) (PendingRegistration, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.data.PendingRegistrations[strings.TrimSpace(botID)]
	return clonePendingRegistration(r), ok
}

// ListRegistrations returns all stored registration records sorted by BotID.
func (s *Store) ListRegistrations() []PendingRegistration {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PendingRegistration, 0, len(s.data.PendingRegistrations))
	for _, r := range s.data.PendingRegistrations {
		out = append(out, clonePendingRegistration(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BotID < out[j].BotID })
	return out
}

// DeleteRegistration removes the registration state for botID.
func (s *Store) DeleteRegistration(botID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := strings.TrimSpace(botID)
	prev, ok := s.data.PendingRegistrations[id]
	if !ok {
		return false, nil
	}
	delete(s.data.PendingRegistrations, id)
	if s.regSecretErrs != nil {
		delete(s.regSecretErrs, id)
	}
	if err := s.saveLocked(); err != nil {
		s.data.PendingRegistrations[id] = prev
		return false, err
	}
	return true, nil
}

// SaveCalendarAuth persists a PendingCalendarAuth keyed by bot_id.
// DeviceCode is encrypted with KeyRing when marshaled to disk.
func (s *Store) SaveCalendarAuth(auth PendingCalendarAuth) (PendingCalendarAuth, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	auth.BotID = strings.TrimSpace(auth.BotID)
	if !validID.MatchString(auth.BotID) {
		return PendingCalendarAuth{}, fmt.Errorf("invalid bot_id %q", auth.BotID)
	}
	if auth.Region == "" {
		auth.Region = "feishu"
	}
	if auth.Status == "" {
		auth.Status = CalAuthStatusPending
	}
	now := time.Now().UTC()
	if auth.CreatedAt.IsZero() {
		if prev, ok := s.data.PendingCalendarAuths[auth.BotID]; ok && !prev.CreatedAt.IsZero() {
			auth.CreatedAt = prev.CreatedAt
		} else {
			auth.CreatedAt = now
		}
	}
	auth.UpdatedAt = now
	prev, hadPrev := s.data.PendingCalendarAuths[auth.BotID]
	s.data.PendingCalendarAuths[auth.BotID] = auth
	if err := s.saveLocked(); err != nil {
		if hadPrev {
			s.data.PendingCalendarAuths[auth.BotID] = prev
		} else {
			delete(s.data.PendingCalendarAuths, auth.BotID)
		}
		return PendingCalendarAuth{}, err
	}
	if s.calAuthSecretErrs != nil && !IsSealed(auth.DeviceCode) {
		delete(s.calAuthSecretErrs, auth.BotID)
	}
	return auth, nil
}

// GetCalendarAuth returns the stored calendar OAuth state for botID, if any.
func (s *Store) GetCalendarAuth(botID string) (PendingCalendarAuth, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.data.PendingCalendarAuths[strings.TrimSpace(botID)]
	return a, ok
}

// ListCalendarAuths returns all stored calendar OAuth records sorted by BotID.
func (s *Store) ListCalendarAuths() []PendingCalendarAuth {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PendingCalendarAuth, 0, len(s.data.PendingCalendarAuths))
	for _, a := range s.data.PendingCalendarAuths {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BotID < out[j].BotID })
	return out
}

// DeleteCalendarAuth removes the calendar OAuth state for botID.
func (s *Store) DeleteCalendarAuth(botID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := strings.TrimSpace(botID)
	prev, ok := s.data.PendingCalendarAuths[id]
	if !ok {
		return false, nil
	}
	delete(s.data.PendingCalendarAuths, id)
	if s.calAuthSecretErrs != nil {
		delete(s.calAuthSecretErrs, id)
	}
	if err := s.saveLocked(); err != nil {
		s.data.PendingCalendarAuths[id] = prev
		return false, err
	}
	return true, nil
}

// NewID generates a short collision-resistant hex identifier with prefix.
func NewID(prefix string) string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return prefix + "_" + hex.EncodeToString(buf[:])
}
