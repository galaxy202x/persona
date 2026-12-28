// Package meeting coordinates automatic and invite-driven Feishu VC meeting
// attendance across multiple bots, enforcing single-bot-per-meeting arbitration
// (Feishu allows only one bot per meeting at a time, error 121007), ingesting
// real-time vc.bot.meeting_activity_v1 events with deduplicated polling fallback,
// answering explicit wake-triggered read-only in-meeting questions inside a
// dedicated per-meeting non-main Persona conversation, and summarizing meetings
// on leave.
package meeting

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/proactive"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

const (
	defaultPollInterval    = 5 * time.Second
	defaultQAPollInterval  = 500 * time.Millisecond
	calendarRefreshLead    = 5 * time.Minute
	dedupFingerprintWindow = 15 * time.Second
	dedupRetentionWindow   = 30 * time.Minute
	maxDedupEntries        = 4000
	echoRetentionWindow    = 30 * time.Minute
	maxEchoEntries         = 64

	externalEventRetention   = 24 * time.Hour
	maxExternalEventEntries  = 2000
	codeMeetingAlreadyHasBot = 121007 // Feishu allows only one bot per meeting at a time

	maxInitialTranscriptLines = 120
	maxInitialTranscriptChars = 12000
	maxFollowUpTranscriptChar = 8000
	maxMeetingReplyRunes      = 800
	qaTurnTimeout             = 90 * time.Second

	maxMeetingDuration      = 4 * time.Hour
	statePersistEveryNLines = 10
	statePersistMinInterval = 15 * time.Second
	pollErrorLogMinInterval = 60 * time.Second
	defaultSummaryPollEvery = 2 * time.Second
	maxPersistedErrorRunes  = 400
	maxEndReasonRunes       = 128

	// Poll-driven meeting end confirmation thresholds: require consecutive confirmations
	// before calling BotLeaveMeeting + finalize so a single transient Feishu VC poll glitch
	// (especially right after Hub rolling restart recovery) never causes premature leave.
	defaultPollEndConfirmCount = 2
	// Ambiguous/borderline VC error codes (e.g. 122001 "meeting status unexpected" or 20001)
	// or the very first immediate poll after restart recovery require one extra confirmation.
	defaultPollEndStrictConfirmCount = 3
	defaultPollEndConfirmDelay       = 2 * time.Second

	// Bounded retry parameters for transient Hub errors (HTTP 502/503/504, launchers_pending,
	// connection refused/reset/EOF) during post-meeting summary generation.
	defaultSummaryRetryMaxAttempts = 5 // 1 initial + up to 4 retries (~75s total backoff budget)
	defaultSummaryRetryInitialWait = 5 * time.Second
	defaultSummaryRetryMaxWait     = 30 * time.Second

	missingVCPermissionHint = "请检查飞书开放平台权限：为该机器人开通 vc:meeting.meetingevent:read 权限，并订阅 vc.bot.meeting_activity_v1、vc.bot.meeting_ended_v1 事件后重新发布应用。"
)

// CalendarTokenRefresher refreshes an expiring/missing calendar user access token for bot
// using its persisted refresh token, returning the refreshed token pair.
type CalendarTokenRefresher func(ctx context.Context, bot store.BotConfig) (feishu.UserOAuthToken, error)

// ScanSummary summarizes one calendar auto-join scan pass across all bots.
type ScanSummary struct {
	EnabledAutoJoinBots int      `json:"enabled_auto_join_bots"`
	ScannedBots         int      `json:"scanned_bots"`
	Joined              int      `json:"joined"`
	RefreshedBots       int      `json:"refreshed_bots"`
	MissingAuthBots     []string `json:"missing_auth_bots,omitempty"`
	AuthErrorBots       []string `json:"auth_error_bots,omitempty"`
}

// BotScanStatus captures the last calendar scan outcome for one bot (redacted, safe for UI/MCP).
type BotScanStatus struct {
	LastScanAt time.Time `json:"last_scan_at,omitzero"`
	Status     string    `json:"status,omitempty"` // ok | missing_auth | auth_expired | error | joined
	Joined     int       `json:"joined,omitempty"`
	Detail     string    `json:"detail,omitempty"`
}

// Manager owns active meeting sessions across all configured bots.
type Manager struct {
	store *store.Store
	hub   *hub.Client
	logf  func(string, ...any)

	now                     func() time.Time
	pollInterval            time.Duration
	qaPollInterval          time.Duration
	summaryPollEvery        time.Duration
	pollEndConfirmCount     int
	pollEndStrictConfirm    int
	pollEndConfirmDelay     time.Duration
	summaryRetryMaxAttempts int
	summaryRetryInitialWait time.Duration
	summaryRetryMaxWait     time.Duration
	statePersistEveryN      int
	statePersistWindow      time.Duration
	pollErrLogWindow        time.Duration
	calendarRefresh         CalendarTokenRefresher
	calendarRefreshLocks    map[string]*sync.Mutex
	tokenRefusedCode        map[int]bool

	mu                 sync.Mutex
	shutdownCtx        context.Context                          // host/plugin lifecycle context; cancellation detaches watchLoops without leaving or finalizing
	activeByMeeting    map[string]*activeSession                // meetingNo or meetingID -> session
	activeByBot        map[string]map[string]*activeSession     // botID -> recordID -> session (1:N concurrent meetings per bot)
	joiningByMeeting   map[string]string                        // meetingNo or meetingID -> botID currently executing join RPC
	joiningByBot       map[string]map[string]struct{}           // botID -> set of reservation keys currently executing join RPC
	joiningSummaryChat map[string]string                        // lockKey -> pending summary_chat_id while join RPC is in flight
	joiningCancels     map[string]map[string]context.CancelFunc // botID -> reservation key -> cancel for in-flight join RPC
	botStopGeneration  map[string]uint64                        // botID -> increments on StopBot to fence in-flight joins
	seenEvents         map[string]time.Time                     // calendar eventID -> joined at
	seenExternalEvts   map[string]time.Time                     // external event_key -> processed at
	inFlightExtEvents  map[string]struct{}                      // external event_key currently being processed
	botIdentities      map[string]botIdentity                   // botID -> Feishu open_id & app_name
	lastScanByBot      map[string]BotScanStatus                 // botID -> most recent ScanAutoJoin status
}

type botIdentity struct {
	openID  string
	appName string
}

type transcriptEntry struct {
	Speaker       string
	SpeakerOpenID string
	Mentions      []store.TranscriptMention
	Text          string
	IsChat        bool
	At            time.Time
}

// participantDirectory tracks observed participant name -> open_id mappings for
// one meeting while detecting duplicate-name ambiguity. A name mapped to two or
// more distinct open_ids is marked ambiguous and excluded from RenderCardMentions
// so the original @Name text is preserved instead of pinging the wrong person.
type participantDirectory struct {
	byName map[string]string
	ambig  map[string]bool
}

func newParticipantDirectory() *participantDirectory {
	return &participantDirectory{
		byName: map[string]string{},
		ambig:  map[string]bool{},
	}
}

func (d *participantDirectory) record(name, openID, botOpenID string) {
	if d == nil {
		return
	}
	n := strings.TrimSpace(name)
	id := strings.TrimSpace(openID)
	if n == "" || !feishu.ValidOpenID(id) {
		return
	}
	if botOpenID != "" && strings.EqualFold(id, strings.TrimSpace(botOpenID)) {
		return
	}
	if d.ambig[n] {
		return
	}
	if prev, exists := d.byName[n]; exists {
		if prev != id {
			delete(d.byName, n)
			d.ambig[n] = true
		}
		return
	}
	d.byName[n] = id
}

func (d *participantDirectory) clone() *participantDirectory {
	cp := newParticipantDirectory()
	if d == nil {
		return cp
	}
	for k, v := range d.byName {
		cp.byName[k] = v
	}
	for k, v := range d.ambig {
		cp.ambig[k] = v
	}
	return cp
}

func (d *participantDirectory) resolvedMap(botOpenID string) map[string]string {
	if d == nil || len(d.byName) == 0 {
		return nil
	}
	botID := strings.TrimSpace(botOpenID)
	out := make(map[string]string, len(d.byName))
	for k, v := range d.byName {
		if d.ambig[k] || !feishu.ValidOpenID(v) {
			continue
		}
		if botID != "" && strings.EqualFold(v, botID) {
			continue
		}
		out[k] = v
	}
	return out
}

func buildDirectoryFromEntries(entries []transcriptEntry, botOpenID string) *participantDirectory {
	dir := newParticipantDirectory()
	for _, e := range entries {
		dir.record(e.Speaker, e.SpeakerOpenID, botOpenID)
		for _, mt := range e.Mentions {
			dir.record(mt.Name, mt.OpenID, botOpenID)
		}
	}
	return dir
}

type fingerprintRecord struct {
	at         time.Time
	source     string
	hadEventID bool
}

type sentEchoRecord struct {
	norm string
	at   time.Time
}

type activeSession struct {
	record    store.MeetingRecord
	ctx       context.Context
	cancel    context.CancelFunc
	client    *feishu.Client
	bot       store.BotConfig
	meetingNo string

	mu                     sync.Mutex
	persistMu              sync.Mutex // serializes transcript JSONL appends and state.json writes for this session
	botOpenID              string
	botAppName             string
	transcript             []transcriptEntry
	participants           *participantDirectory
	seenEventIDs           map[string]time.Time
	seenFingerprints       map[string]fingerprintRecord
	sentReplies            []sentEchoRecord
	qaSession              *hub.SessionRef
	lastSentTranscript     int
	qaInFlight             bool
	lastQATriggerAt        time.Time
	lastSavedLinesCount    int
	lastSavedAt            time.Time
	needsInitialStateFlush bool
	loggedFirstActivity    bool
	lastPollErrText        string
	lastPollErrLogAt       time.Time
	hasPollError           bool
	endReason              string
	detached               bool
	finalized              bool

	qaWG sync.WaitGroup
}

func (sess *activeSession) setEndReason(reason string) {
	reason = sanitizeEndReason(reason)
	if reason == "" {
		return
	}
	sess.mu.Lock()
	if sess.endReason == "" {
		sess.endReason = reason
	}
	sess.mu.Unlock()
}

func (sess *activeSession) currentEndReason() string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.endReason
}

func (sess *activeSession) recordSnapshot() store.MeetingRecord {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.record
}

// NewManager creates a multi-bot meeting coordinator.
func NewManager(st *store.Store, hc *hub.Client, logf func(string, ...any)) *Manager {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Manager{
		store:                   st,
		hub:                     hc,
		logf:                    logf,
		now:                     time.Now,
		pollInterval:            defaultPollInterval,
		qaPollInterval:          defaultQAPollInterval,
		summaryPollEvery:        defaultSummaryPollEvery,
		pollEndConfirmCount:     defaultPollEndConfirmCount,
		pollEndStrictConfirm:    defaultPollEndStrictConfirmCount,
		pollEndConfirmDelay:     defaultPollEndConfirmDelay,
		summaryRetryMaxAttempts: defaultSummaryRetryMaxAttempts,
		summaryRetryInitialWait: defaultSummaryRetryInitialWait,
		summaryRetryMaxWait:     defaultSummaryRetryMaxWait,
		statePersistEveryN:      statePersistEveryNLines,
		statePersistWindow:      statePersistMinInterval,
		pollErrLogWindow:        pollErrorLogMinInterval,
		calendarRefreshLocks:    map[string]*sync.Mutex{},
		tokenRefusedCode: map[int]bool{
			99991661: true,
			99991663: true,
			99991664: true,
			99991668: true,
			99991677: true,
		},
		activeByMeeting:    map[string]*activeSession{},
		activeByBot:        map[string]map[string]*activeSession{},
		joiningByMeeting:   map[string]string{},
		joiningByBot:       map[string]map[string]struct{}{},
		joiningSummaryChat: map[string]string{},
		joiningCancels:     map[string]map[string]context.CancelFunc{},
		botStopGeneration:  map[string]uint64{},
		seenEvents:         map[string]time.Time{},
		seenExternalEvts:   map[string]time.Time{},
		inFlightExtEvents:  map[string]struct{}{},
		botIdentities:      map[string]botIdentity{},
		lastScanByBot:      map[string]BotScanStatus{},
	}
}

// SetShutdownContext binds the plugin/host lifecycle context to the Manager.
// When ctx is canceled (for example, during a Hub upgrade or graceful extension restart),
// active watchLoops flush any dirty record metadata and exit cleanly while keeping
// meetings status="active" without calling BotLeaveMeeting or finalizing summaries.
func (m *Manager) SetShutdownContext(ctx context.Context) {
	m.mu.Lock()
	m.shutdownCtx = ctx
	m.mu.Unlock()
}

func (m *Manager) currentShutdownContext() context.Context {
	m.mu.Lock()
	ctx := m.shutdownCtx
	m.mu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// SetCalendarTokenRefresher configures how ScanAutoJoin refreshes expiring calendar OAuth tokens.
func (m *Manager) SetCalendarTokenRefresher(fn CalendarTokenRefresher) {
	m.mu.Lock()
	m.calendarRefresh = fn
	m.mu.Unlock()
}

// LastScanStatus returns the most recent calendar scan status recorded for botID.
func (m *Manager) LastScanStatus(botID string) (BotScanStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.lastScanByBot[strings.TrimSpace(botID)]
	return st, ok
}

func (m *Manager) recordBotScan(botID string, st BotScanStatus) {
	m.mu.Lock()
	m.lastScanByBot[botID] = st
	m.mu.Unlock()
}

func (m *Manager) addActiveSessionLocked(sess *activeSession) {
	if sess == nil {
		return
	}
	if m.activeByBot[sess.bot.ID] == nil {
		m.activeByBot[sess.bot.ID] = map[string]*activeSession{}
	}
	m.activeByBot[sess.bot.ID][sess.record.ID] = sess
	if sess.record.MeetingID != "" {
		m.activeByMeeting[sess.record.MeetingID] = sess
	}
	if sess.meetingNo != "" {
		m.activeByMeeting[sess.meetingNo] = sess
	}
}

func (m *Manager) removeActiveSessionLocked(sess *activeSession) {
	if sess == nil {
		return
	}
	if botSessions := m.activeByBot[sess.bot.ID]; botSessions != nil {
		if botSessions[sess.record.ID] == sess {
			delete(botSessions, sess.record.ID)
		}
		if len(botSessions) == 0 {
			delete(m.activeByBot, sess.bot.ID)
		}
	}
	if m.activeByMeeting[sess.record.MeetingID] == sess {
		delete(m.activeByMeeting, sess.record.MeetingID)
	}
	if sess.meetingNo != "" && m.activeByMeeting[sess.meetingNo] == sess {
		delete(m.activeByMeeting, sess.meetingNo)
	}
}

func (m *Manager) addBotJoiningLocked(botID, key string) {
	if m.joiningByBot[botID] == nil {
		m.joiningByBot[botID] = map[string]struct{}{}
	}
	m.joiningByBot[botID][key] = struct{}{}
}

func (m *Manager) removeBotJoiningLocked(botID, key string) {
	if keys := m.joiningByBot[botID]; keys != nil {
		delete(keys, key)
		if len(keys) == 0 {
			delete(m.joiningByBot, botID)
		}
	}
	if cancels := m.joiningCancels[botID]; cancels != nil {
		delete(cancels, key)
		if len(cancels) == 0 {
			delete(m.joiningCancels, botID)
		}
	}
}

func (m *Manager) setBotJoiningCancelLocked(botID, key string, cancel context.CancelFunc) {
	if m.joiningCancels[botID] == nil {
		m.joiningCancels[botID] = map[string]context.CancelFunc{}
	}
	m.joiningCancels[botID][key] = cancel
}

// ActiveMeetings returns sanitized snapshots of currently active meetings,
// optionally filtered by botID (newest first, deterministic tie-breaker by ID).
func (m *Manager) ActiveMeetings(botID string) []store.MeetingRecord {
	botID = strings.TrimSpace(botID)
	m.mu.Lock()
	var sessions []*activeSession
	if botID != "" {
		for _, sess := range m.activeByBot[botID] {
			sessions = append(sessions, sess)
		}
	} else {
		for _, botSessions := range m.activeByBot {
			for _, sess := range botSessions {
				sessions = append(sessions, sess)
			}
		}
	}
	m.mu.Unlock()

	if len(sessions) == 0 {
		return nil
	}
	out := make([]store.MeetingRecord, 0, len(sessions))
	for _, sess := range sessions {
		out = append(out, sanitizePublicMeetingRecord(sess.recordSnapshot()))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].JoinedAt.Equal(out[j].JoinedAt) {
			return out[i].JoinedAt.After(out[j].JoinedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// StopBot fences off all active meeting sessions of botID without leaving the
// meeting or generating summaries, so deleted/disabled/rotated credentials can
// never keep polling or sending under the old configuration.
func (m *Manager) StopBot(botID string) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return
	}
	m.mu.Lock()
	m.botStopGeneration[botID]++
	joiningCancels := make([]context.CancelFunc, 0, len(m.joiningCancels[botID]))
	for _, cancel := range m.joiningCancels[botID] {
		if cancel != nil {
			joiningCancels = append(joiningCancels, cancel)
		}
	}
	sessions := make([]*activeSession, 0, len(m.activeByBot[botID]))
	for _, sess := range m.activeByBot[botID] {
		sessions = append(sessions, sess)
	}
	m.mu.Unlock()
	for _, cancel := range joiningCancels {
		cancel()
	}
	for _, sess := range sessions {
		if sess == nil {
			continue
		}
		sess.persistMu.Lock()
		sess.mu.Lock()
		if !sess.finalized {
			sess.detached = true
		}
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		sess.cancel()
	}
}

// SetBotIdentity records a bot's Feishu open_id and app_name for self-echo
// suppression and mention/wake-word fallback matching.
func (m *Manager) SetBotIdentity(botID, openID, appName string) {
	botID = strings.TrimSpace(botID)
	openID = strings.TrimSpace(openID)
	appName = strings.TrimSpace(appName)
	if botID == "" {
		return
	}
	m.mu.Lock()
	id := m.botIdentities[botID]
	if openID != "" {
		id.openID = openID
	}
	if appName != "" {
		id.appName = appName
	}
	m.botIdentities[botID] = id
	var sessions []*activeSession
	for _, sess := range m.activeByBot[botID] {
		sessions = append(sessions, sess)
	}
	m.mu.Unlock()

	for _, sess := range sessions {
		if sess == nil {
			continue
		}
		sess.mu.Lock()
		if openID != "" {
			sess.botOpenID = openID
			if sess.participants != nil {
				for name, pid := range sess.participants.byName {
					if strings.EqualFold(pid, openID) {
						delete(sess.participants.byName, name)
					}
				}
			}
		}
		if appName != "" {
			sess.botAppName = appName
		}
		sess.mu.Unlock()
	}
}

// MatchesTitle reports whether a meeting title matches cfg's include/exclude keyword rules.
func MatchesTitle(cfg store.MeetingConfig, title string) bool {
	lower := strings.ToLower(strings.TrimSpace(title))
	for _, ex := range cfg.ExcludeKeywords {
		if kw := strings.ToLower(strings.TrimSpace(ex)); kw != "" && strings.Contains(lower, kw) {
			return false
		}
	}
	if len(cfg.TitleKeywords) == 0 {
		return true
	}
	for _, inc := range cfg.TitleKeywords {
		if kw := strings.ToLower(strings.TrimSpace(inc)); kw != "" && strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// JoinOptions carries optional per-meeting overrides when joining a live meeting.
type JoinOptions struct {
	SummaryChatID string
}

// JoinByInvite handles vc.bot.meeting_invited_v1 for one bot (owner-only when OwnerOpenID is set).
func (m *Manager) JoinByInvite(ctx context.Context, bot store.BotConfig, client *feishu.Client, ev feishu.MeetingInvitedEvent) (store.MeetingRecord, error) {
	if !bot.Meeting.AcceptInvites {
		return store.MeetingRecord{}, fmt.Errorf("bot %q has meeting invites disabled", bot.ID)
	}
	if owner := strings.TrimSpace(bot.OwnerOpenID); owner != "" && strings.TrimSpace(ev.Inviter.OpenID) != owner {
		return store.MeetingRecord{}, fmt.Errorf("meeting invite ignored: inviter %q is not owner", ev.Inviter.OpenID)
	}
	return m.join(ctx, bot, client, ev.CallID, feishu.ExtractMeetingNo(ev.MeetingNo), "", ev.Topic, ev.MeetingID, ev.InviterName, ev.Inviter.OpenID, "")
}

// JoinByNumber joins a live meeting by 9-digit meeting number (manual MCP tool or calendar auto-join).
func (m *Manager) JoinByNumber(ctx context.Context, bot store.BotConfig, client *feishu.Client, meetingNo, password, topic string) (store.MeetingRecord, error) {
	return m.JoinByNumberWithOptions(ctx, bot, client, meetingNo, password, topic, JoinOptions{})
}

// JoinByNumberWithOptions joins a live meeting by 9-digit meeting number with optional per-meeting overrides.
func (m *Manager) JoinByNumberWithOptions(ctx context.Context, bot store.BotConfig, client *feishu.Client, meetingNo, password, topic string, opts JoinOptions) (store.MeetingRecord, error) {
	no := feishu.ExtractMeetingNo(meetingNo)
	if no == "" {
		return store.MeetingRecord{}, fmt.Errorf("invalid Feishu meeting number %q (expected 9 digits)", meetingNo)
	}
	summaryChatID := strings.TrimSpace(opts.SummaryChatID)
	if summaryChatID != "" && !feishu.ValidChatID(summaryChatID) {
		return store.MeetingRecord{}, fmt.Errorf("invalid Feishu summary_chat_id %q (expected oc_...)", opts.SummaryChatID)
	}
	return m.join(ctx, bot, client, "", no, password, topic, "", "", "", summaryChatID)
}

func (m *Manager) join(ctx context.Context, bot store.BotConfig, client *feishu.Client, callID, meetingNo, password, topic, hintMeetingID, inviterName, inviterOpenID, summaryChatID string) (store.MeetingRecord, error) {
	summaryChatID = strings.TrimSpace(summaryChatID)
	if summaryChatID != "" && !feishu.ValidChatID(summaryChatID) {
		return store.MeetingRecord{}, fmt.Errorf("invalid Feishu summary_chat_id %q (expected oc_...)", summaryChatID)
	}
	lockKey := strings.TrimSpace(meetingNo)
	if lockKey == "" {
		lockKey = strings.TrimSpace(hintMeetingID)
	}
	botJoinKey := lockKey
	if botJoinKey == "" {
		if cid := strings.TrimSpace(callID); cid != "" {
			botJoinKey = "call:" + cid
		} else {
			botJoinKey = "anon:" + store.NewID("jk")
		}
	}

	joinCtx, cancelJoin := context.WithCancel(ctx)
	defer cancelJoin()

	var joinGeneration uint64
	m.mu.Lock()
	if lockKey != "" {
		if holder := m.activeByMeeting[lockKey]; holder != nil {
			m.mu.Unlock()
			if summaryChatID != "" {
				m.backfillSessionSummaryChatID(holder, summaryChatID)
			}
			rec := holder.recordSnapshot()
			if holder.bot.ID == bot.ID {
				return rec, fmt.Errorf("bot %q is already attending meeting %s", bot.ID, rec.MeetingID)
			}
			return rec, fmt.Errorf("meeting %s is already attended by bot %q (single-bot arbitration)", lockKey, holder.bot.ID)
		}
		if holderBot, joining := m.joiningByMeeting[lockKey]; joining {
			if summaryChatID != "" {
				m.recordJoiningSummaryChatLocked(lockKey, summaryChatID)
			}
			m.mu.Unlock()
			if holderBot == bot.ID {
				return store.MeetingRecord{}, fmt.Errorf("bot %q is already joining meeting %s", bot.ID, lockKey)
			}
			return store.MeetingRecord{}, fmt.Errorf("meeting %s is already being joined by bot %q (single-bot arbitration)", lockKey, holderBot)
		}
	}
	if _, alreadyJoining := m.joiningByBot[bot.ID][botJoinKey]; alreadyJoining {
		if summaryChatID != "" && lockKey != "" {
			m.recordJoiningSummaryChatLocked(lockKey, summaryChatID)
		}
		m.mu.Unlock()
		return store.MeetingRecord{}, fmt.Errorf("bot %q is already joining meeting %s", bot.ID, botJoinKey)
	}
	joinGeneration = m.botStopGeneration[bot.ID]
	m.addBotJoiningLocked(bot.ID, botJoinKey)
	m.setBotJoiningCancelLocked(bot.ID, botJoinKey, cancelJoin)
	if lockKey != "" {
		m.joiningByMeeting[lockKey] = bot.ID
		if summaryChatID != "" {
			m.joiningSummaryChat[lockKey] = summaryChatID
		} else {
			delete(m.joiningSummaryChat, lockKey)
		}
	}
	id := m.botIdentities[bot.ID]
	m.mu.Unlock()

	releaseReservation := func() {
		m.mu.Lock()
		m.removeBotJoiningLocked(bot.ID, botJoinKey)
		if lockKey != "" && m.joiningByMeeting[lockKey] == bot.ID {
			delete(m.joiningByMeeting, lockKey)
			delete(m.joiningSummaryChat, lockKey)
		}
		m.mu.Unlock()
	}

	meetingID, err := client.BotJoinMeeting(joinCtx, callID, meetingNo, password)
	rec := store.MeetingRecord{
		ID:            store.NewID("mt"),
		BotID:         bot.ID,
		MeetingID:     meetingID,
		MeetingNo:     meetingNo,
		Topic:         topic,
		SummaryChatID: summaryChatID,
		JoinedAt:      m.now().UTC(),
	}
	if err != nil {
		releaseReservation()
		m.mu.Lock()
		stopped := m.botStopGeneration[bot.ID] != joinGeneration
		m.mu.Unlock()
		if stopped {
			return store.MeetingRecord{}, fmt.Errorf("bot %q was stopped while joining meeting %s: %w", bot.ID, meetingNo, err)
		}
		rec.Status = "failed"
		rec.Error = err.Error()
		rec.EndedAt = m.now().UTC()
		_ = m.store.SaveMeeting(rec)
		return rec, err
	}

	rec.Status = "active"

	participants := newParticipantDirectory()
	participants.record(inviterName, inviterOpenID, id.openID)

	sctx, cancel := context.WithCancel(context.Background())
	sess := &activeSession{
		record:           rec,
		ctx:              sctx,
		cancel:           cancel,
		client:           client,
		bot:              bot,
		meetingNo:        meetingNo,
		botOpenID:        id.openID,
		botAppName:       id.appName,
		participants:     participants,
		seenEventIDs:     map[string]time.Time{},
		seenFingerprints: map[string]fingerprintRecord{},
		lastSavedAt:      rec.JoinedAt,
	}

	greeting := strings.TrimSpace(bot.Meeting.Greeting)
	if greeting != "" {
		// Record greeting before sending so push/poll echo can never wake the bot.
		sess.recordSentEcho(greeting, m.now())
	}

	m.mu.Lock()
	m.removeBotJoiningLocked(bot.ID, botJoinKey)
	if lockKey != "" && m.joiningByMeeting[lockKey] == bot.ID {
		if pendingChatID := strings.TrimSpace(m.joiningSummaryChat[lockKey]); rec.SummaryChatID == "" && feishu.ValidChatID(pendingChatID) {
			rec.SummaryChatID = pendingChatID
			sess.record.SummaryChatID = pendingChatID
		}
		delete(m.joiningByMeeting, lockKey)
		delete(m.joiningSummaryChat, lockKey)
	}
	if m.botStopGeneration[bot.ID] != joinGeneration {
		m.mu.Unlock()
		cancel()
		return store.MeetingRecord{}, fmt.Errorf("bot %q was stopped while joining meeting %s", bot.ID, meetingNo)
	}
	// Guard against call_id-only invites (where lockKey was empty) or different keys resolving
	// to a meeting_id that is already owned by an active session.
	if existing := m.activeByMeeting[meetingID]; existing != nil {
		pendingChatID := rec.SummaryChatID
		m.mu.Unlock()
		cancel()
		if pendingChatID != "" {
			m.backfillSessionSummaryChatID(existing, pendingChatID)
		}
		existingRec := existing.recordSnapshot()
		if existing.bot.ID == bot.ID {
			return existingRec, fmt.Errorf("bot %q is already attending meeting %s", bot.ID, existingRec.MeetingID)
		}
		return existingRec, fmt.Errorf("meeting %s is already attended by bot %q (single-bot arbitration)", meetingID, existing.bot.ID)
	}
	m.addActiveSessionLocked(sess)
	m.mu.Unlock()

	botStopped := func() bool {
		m.mu.Lock()
		generationChanged := m.botStopGeneration[bot.ID] != joinGeneration
		m.mu.Unlock()
		if generationChanged {
			return true
		}
		sess.mu.Lock()
		stopped := sess.detached || sess.finalized
		sess.mu.Unlock()
		return stopped
	}
	abandonStopped := func() (store.MeetingRecord, error) {
		cancel()
		m.mu.Lock()
		m.removeActiveSessionLocked(sess)
		m.mu.Unlock()
		return store.MeetingRecord{}, fmt.Errorf("bot %q was stopped while joining meeting %s", bot.ID, meetingNo)
	}

	// Persist under sess.persistMu after publishing to activeByMeeting so any concurrent
	// post-publish SummaryChatID backfill is strictly serialized and never clobbered.
	sess.persistMu.Lock()
	sess.mu.Lock()
	detached := sess.detached || sess.finalized
	sess.mu.Unlock()
	m.mu.Lock()
	generationChanged := m.botStopGeneration[bot.ID] != joinGeneration
	m.mu.Unlock()
	if !detached && !generationChanged {
		persistedRec := sess.recordSnapshot()
		if m.store != nil {
			_ = m.store.SaveMeeting(persistedRec)
		}
		rec = persistedRec
	}
	sess.persistMu.Unlock()
	if detached || generationChanged {
		return abandonStopped()
	}

	if botStopped() {
		return abandonStopped()
	}
	if greeting != "" && sctx.Err() == nil {
		_ = client.BotMeetingMessage(sctx, meetingID, greeting, "greet-"+rec.ID)
	}
	if botStopped() {
		return abandonStopped()
	}

	go m.watchLoop(sctx, m.currentShutdownContext(), sess, maxMeetingDuration, false)
	return rec, nil
}

// backfillSummaryChatID idempotently populates SummaryChatID on an active or in-flight
// meeting session if it did not previously have one, and persists active records.
func (m *Manager) backfillSummaryChatID(meetingKey, summaryChatID string) {
	summaryChatID = strings.TrimSpace(summaryChatID)
	if meetingKey == "" || !feishu.ValidChatID(summaryChatID) {
		return
	}
	m.mu.Lock()
	sess := m.activeByMeeting[meetingKey]
	if sess == nil {
		if _, joining := m.joiningByMeeting[meetingKey]; joining {
			m.recordJoiningSummaryChatLocked(meetingKey, summaryChatID)
		}
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()
	m.backfillSessionSummaryChatID(sess, summaryChatID)
}

func (m *Manager) recordJoiningSummaryChatLocked(meetingKey, summaryChatID string) {
	if meetingKey == "" || !feishu.ValidChatID(summaryChatID) {
		return
	}
	if strings.TrimSpace(m.joiningSummaryChat[meetingKey]) == "" {
		m.joiningSummaryChat[meetingKey] = summaryChatID
	}
}

func (m *Manager) backfillSessionSummaryChatID(sess *activeSession, summaryChatID string) {
	summaryChatID = strings.TrimSpace(summaryChatID)
	if sess == nil || !feishu.ValidChatID(summaryChatID) {
		return
	}
	sess.persistMu.Lock()
	defer sess.persistMu.Unlock()

	var (
		shouldSave bool
		recCopy    store.MeetingRecord
	)
	sess.mu.Lock()
	if !sess.finalized && !sess.detached && strings.TrimSpace(sess.record.SummaryChatID) == "" {
		sess.record.SummaryChatID = summaryChatID
		recCopy = sess.record
		shouldSave = true
	}
	sess.mu.Unlock()

	if shouldSave && m.store != nil {
		if err := m.store.SaveMeeting(recCopy); err != nil {
			m.logf("feishu-bots [%s]: persist backfilled summary_chat_id for meeting %s failed: %v", sess.bot.ID, recCopy.ID, err)
		}
	}
}

// RecoverActiveMeetings scans persisted MeetingRecord entries stuck in status "active"
// after a hub or extension restart. For each record it reloads persisted transcript lines
// from disk, then either:
//   - converges expired (>= 4h), duplicate, or unavailable-bot records cleanly to "ended"
//     (attempting best-effort summary generation when transcript lines exist and summary is empty), or
//   - re-registers in-window sessions with an available bot client and resumes watchLoop
//     from the persisted PollPageToken for the remaining meeting deadline.
//
// Returns the number of live sessions resumed.
func (m *Manager) RecoverActiveMeetings(
	ctx context.Context,
	bots []store.BotConfig,
	clientOf func(store.BotConfig) *feishu.Client,
) int {
	if m.store == nil {
		return 0
	}
	if ctx == nil {
		ctx = m.currentShutdownContext()
	} else {
		m.mu.Lock()
		if m.shutdownCtx == nil {
			m.shutdownCtx = ctx
		}
		m.mu.Unlock()
	}
	if ctx.Err() != nil {
		return 0
	}

	botByID := make(map[string]store.BotConfig, len(bots))
	for _, b := range bots {
		botByID[b.ID] = b
	}

	now := m.now().UTC()
	records := m.store.ListMeetings("") // newest first
	resumed := 0

	for _, rec := range records {
		if ctx.Err() != nil {
			return resumed
		}
		if rec.Status != "active" {
			continue
		}

		// Reload persisted transcript entries first so neither resumed nor converged meetings lose lines.
		var persisted []store.TranscriptEntry
		if loaded, err := m.store.LoadAllMeetingTranscript(rec.ID); err != nil {
			m.logf("feishu-bots [%s]: load persisted transcript for meeting %s (%s) failed: %v", rec.BotID, rec.ID, rec.MeetingID, err)
		} else {
			persisted = loaded
		}
		entries := make([]transcriptEntry, 0, len(persisted))
		for _, e := range persisted {
			speakerOpenID := strings.TrimSpace(e.SpeakerOpenID)
			if !feishu.ValidOpenID(speakerOpenID) {
				speakerOpenID = ""
			}
			var mentions []store.TranscriptMention
			for _, mt := range e.Mentions {
				name := strings.TrimSpace(mt.Name)
				oid := strings.TrimSpace(mt.OpenID)
				if name != "" && feishu.ValidOpenID(oid) {
					mentions = append(mentions, store.TranscriptMention{Name: name, OpenID: oid})
				}
			}
			entries = append(entries, transcriptEntry{
				Speaker:       e.Speaker,
				SpeakerOpenID: speakerOpenID,
				Mentions:      mentions,
				Text:          e.Text,
				IsChat:        e.IsChat,
				At:            e.At,
			})
		}
		if len(entries) > rec.LinesCount {
			rec.LinesCount = len(entries)
		}

		// Determine remaining time budget (max 4h from JoinedAt).
		var remaining time.Duration
		if !rec.JoinedAt.IsZero() {
			remaining = maxMeetingDuration - now.Sub(rec.JoinedAt)
		} else {
			// Legacy/corrupt record missing JoinedAt: converge rather than looping forever.
			remaining = 0
		}

		bot, hasBot := botByID[rec.BotID]
		var client *feishu.Client
		if hasBot && bot.Enabled && clientOf != nil && strings.TrimSpace(rec.MeetingID) != "" {
			client = clientOf(bot)
		}

		if remaining <= 0 || !hasBot || !bot.Enabled || client == nil {
			// Guard against disrupting a live session that already owns this record or meeting
			// (for example, an older expired record sharing a MeetingID with a newer resumed/live session,
			// or a freshly joined session captured in ListMeetings during async recovery).
			if m.isRecordOwnedByActiveSession(rec) {
				continue
			}
			leaveMeeting := remaining <= 0 && !m.isMeetingHeldByActiveOrJoining(rec.MeetingID, rec.MeetingNo)
			reason := "expired"
			endReason := "recover_stale:expired"
			if remaining > 0 {
				if !hasBot || !bot.Enabled {
					reason = "bot unavailable or disabled"
					endReason = "recover_stale:bot_unavailable"
				} else if strings.TrimSpace(rec.MeetingID) == "" {
					reason = "missing meeting_id"
					endReason = "recover_stale:missing_meeting_id"
				} else {
					reason = "bot credentials unavailable"
					endReason = "recover_stale:credentials_unavailable"
				}
			}
			m.logf("feishu-bots [%s]: converging stale active meeting %s (%s) to ended (%s, lines=%d)", rec.BotID, rec.ID, rec.MeetingID, reason, len(entries))
			m.convergeStaleRecord(rec, bot, hasBot, client, entries, leaveMeeting, endReason)
			continue
		}

		// Register in active maps with single-meeting mutual exclusion while allowing
		// the same bot to resume multiple distinct concurrent meetings (checking both
		// active and in-flight joining reservations for this meeting so recovery never
		// races a concurrent JoinByInvite/JoinByNumber). Because ListMeetings returns
		// newest first, any older duplicate active record for the same meeting is
		// converged to ended, while a session ALREADY running for this exact record.ID
		// is simply skipped.
		// Keep sess.ctx independent from the plugin lifecycle ctx: sess.cancel signals
		// explicit meeting termination (Leave / OnMeetingEnded), whereas ctx cancellation
		// detaches watchLoop without leaving or finalizing the meeting.
		sctx, cancel := context.WithCancel(context.Background())
		sess := &activeSession{
			record:                 rec,
			ctx:                    sctx,
			cancel:                 cancel,
			client:                 client,
			bot:                    bot,
			meetingNo:              rec.MeetingNo,
			transcript:             entries,
			participants:           newParticipantDirectory(),
			seenEventIDs:           map[string]time.Time{},
			seenFingerprints:       map[string]fingerprintRecord{},
			lastSavedLinesCount:    rec.LinesCount,
			lastSavedAt:            now,
			needsInitialStateFlush: true,
			loggedFirstActivity:    len(entries) > 0,
			hasPollError:           strings.HasPrefix(rec.Error, "poll: "),
		}
		seedDedupFromPersisted(sess, persisted)

		m.mu.Lock()
		activeRecSess := m.activeByBot[bot.ID][rec.ID]
		activeMtIDSess := m.activeByMeeting[rec.MeetingID]
		var activeMtNoSess *activeSession
		if rec.MeetingNo != "" {
			activeMtNoSess = m.activeByMeeting[rec.MeetingNo]
		}
		sameRecordRunning := (activeRecSess != nil && activeRecSess.record.ID == rec.ID) ||
			(activeMtIDSess != nil && activeMtIDSess.record.ID == rec.ID) ||
			(activeMtNoSess != nil && activeMtNoSess.record.ID == rec.ID)

		_, mtIDJoining := m.joiningByMeeting[rec.MeetingID]
		mtNoJoining := false
		if rec.MeetingNo != "" {
			_, mtNoJoining = m.joiningByMeeting[rec.MeetingNo]
		}
		conflict := !sameRecordRunning && (activeMtIDSess != nil ||
			mtIDJoining ||
			(rec.MeetingNo != "" && (activeMtNoSess != nil || mtNoJoining)))
		if !sameRecordRunning && !conflict {
			if id, ok := m.botIdentities[bot.ID]; ok {
				sess.botOpenID = id.openID
				sess.botAppName = id.appName
			}
			sess.participants = buildDirectoryFromEntries(entries, sess.botOpenID)
			m.addActiveSessionLocked(sess)
		}
		m.mu.Unlock()

		if sameRecordRunning {
			cancel()
			continue
		}

		if conflict {
			cancel()
			m.logf("feishu-bots [%s]: converging duplicate active meeting %s (%s) to ended", rec.BotID, rec.ID, rec.MeetingID)
			m.convergeStaleRecord(rec, bot, hasBot, client, entries, false, "recover_stale:duplicate")
			continue
		}

		m.logf("feishu-bots [%s]: recovered active meeting %s (meeting_id=%s, lines=%d, remaining=%s)",
			bot.ID, rec.ID, rec.MeetingID, len(entries), remaining.Round(time.Second))
		resumed++
		go m.watchLoop(sctx, ctx, sess, remaining, true)
	}
	return resumed
}

func seedDedupFromPersisted(sess *activeSession, persisted []store.TranscriptEntry) {
	if len(persisted) == 0 {
		return
	}
	// Seed event_ids and fingerprints from persisted entries (bounded to newest maxDedupEntries)
	// so resumed polling does not re-ingest already-persisted lines.
	start := 0
	if len(persisted) > maxDedupEntries {
		start = len(persisted) - maxDedupEntries
	}
	for _, e := range persisted[start:] {
		if id := strings.TrimSpace(e.EventID); id != "" {
			sess.seenEventIDs[id] = e.At
		}
		fp := activityFingerprint(e.Speaker, e.Text, e.IsChat)
		sess.seenFingerprints[fp] = fingerprintRecord{
			at:         e.At,
			source:     "persisted",
			hadEventID: strings.TrimSpace(e.EventID) != "",
		}
	}
}

func (m *Manager) isRecordOwnedByActiveSession(rec store.MeetingRecord) bool {
	if rec.ID == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.activeByBot[rec.BotID][rec.ID]; s != nil && s.record.ID == rec.ID {
		return true
	}
	if rec.MeetingID != "" {
		if s := m.activeByMeeting[rec.MeetingID]; s != nil && s.record.ID == rec.ID {
			return true
		}
	}
	if rec.MeetingNo != "" {
		if s := m.activeByMeeting[rec.MeetingNo]; s != nil && s.record.ID == rec.ID {
			return true
		}
	}
	return false
}

func (m *Manager) isMeetingHeldByActiveOrJoining(meetingID, meetingNo string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if meetingID != "" {
		if m.activeByMeeting[meetingID] != nil {
			return true
		}
		if _, joining := m.joiningByMeeting[meetingID]; joining {
			return true
		}
	}
	if meetingNo != "" {
		if m.activeByMeeting[meetingNo] != nil {
			return true
		}
		if _, joining := m.joiningByMeeting[meetingNo]; joining {
			return true
		}
	}
	return false
}

func (m *Manager) convergeStaleRecord(rec store.MeetingRecord, bot store.BotConfig, hasBot bool, client *feishu.Client, entries []transcriptEntry, leaveMeeting bool, endReason string) {
	if m.isRecordOwnedByActiveSession(rec) {
		return
	}
	if leaveMeeting && client != nil && strings.TrimSpace(rec.MeetingID) != "" && !m.isMeetingHeldByActiveOrJoining(rec.MeetingID, rec.MeetingNo) {
		lctx, lcancel := context.WithTimeout(context.Background(), 15*time.Second)
		if lerr := client.BotLeaveMeeting(lctx, rec.MeetingID); lerr != nil && !isMeetingEndedError(lerr) {
			m.logf("feishu-bots [%s]: leave expired meeting %s failed: %v", rec.BotID, rec.MeetingID, lerr)
		}
		lcancel()
	}

	lines := formatTranscriptLines(entries)
	rec.Status = "ended"
	if sanitized := sanitizeEndReason(endReason); sanitized != "" {
		rec.EndReason = sanitized
	} else if rec.EndReason == "" {
		rec.EndReason = "recover_stale:unknown"
	}
	if rec.EndedAt.IsZero() {
		rec.EndedAt = m.now().UTC()
	}
	if len(lines) > rec.LinesCount {
		rec.LinesCount = len(lines)
	}
	if len(lines) > 0 && strings.TrimSpace(rec.Summary) == "" && m.hub != nil && m.hub.Ready() {
		if !hasBot {
			bot = store.BotConfig{ID: rec.BotID, Name: rec.BotID}
		}
		m.mu.Lock()
		botOpenID := m.botIdentities[rec.BotID].openID
		m.mu.Unlock()
		participants := buildDirectoryFromEntries(entries, botOpenID)
		if sum, err := m.generateAndDeliverSummary(rec, bot, client, lines, participants, botOpenID); err != nil {
			safeErr := proactive.SanitizeOutbound(err.Error())
			m.logf("feishu-bots [%s]: stale meeting %s summary recovery failed: %s", rec.BotID, rec.ID, safeErr)
			rec.Error = truncateError("summary: " + safeErr)
		} else if sum != "" {
			rec.Summary = sum
			if strings.HasPrefix(rec.Error, "poll: ") || strings.HasPrefix(rec.Error, "summary: ") {
				rec.Error = ""
			}
		}
	}
	// Revalidate ownership right before persisting so an async concurrent join for this record
	// can never be overwritten with status "ended".
	if m.isRecordOwnedByActiveSession(rec) {
		return
	}
	if err := m.store.SaveMeeting(rec); err != nil {
		m.logf("feishu-bots [%s]: save converged meeting %s failed: %v", rec.BotID, rec.ID, err)
	}
}

// OnMeetingActivity ingests a real-time vc.bot.meeting_activity_v1 push event into
// the matching active meeting session (sharing deduplication with polling fallback).
func (m *Manager) OnMeetingActivity(botID, botOpenID, botAppName string, ev feishu.MeetingActivityEvent) {
	if botID != "" && (botOpenID != "" || botAppName != "") {
		m.SetBotIdentity(botID, botOpenID, botAppName)
	}
	meetingID := strings.TrimSpace(ev.MeetingID)
	if meetingID == "" {
		return
	}
	m.mu.Lock()
	sess := m.activeByMeeting[meetingID]
	m.mu.Unlock()
	if sess == nil {
		return
	}
	if botID != "" && sess.bot.ID != botID {
		return
	}
	if ev.Source == "" {
		ev.Source = "push"
	}
	m.ingestActivity(sess, ev)
}

// OnMeetingEnded finalizes an active session when vc.bot.meeting_ended_v1 arrives.
func (m *Manager) OnMeetingEnded(meetingID string) {
	m.mu.Lock()
	sess := m.activeByMeeting[meetingID]
	m.mu.Unlock()
	if sess != nil {
		sess.setEndReason("event:vc.bot.meeting_ended_v1")
		sess.cancel()
	}
}

// Leave stops a bot's active meeting session and calls BotLeaveMeeting.
// meetingID may be a Feishu meeting_id, a 9-digit meeting_no, or a persisted record ID (mt_...).
// When meetingID is omitted: if the bot is attending exactly one active meeting, it leaves that meeting;
// if the bot is attending two or more active meetings, Leave returns an error asking the caller to
// specify leave_meeting_id so another live meeting is never left by mistake.
func (m *Manager) Leave(ctx context.Context, botID, meetingID string) error {
	botID = strings.TrimSpace(botID)
	meetingID = strings.TrimSpace(meetingID)
	m.mu.Lock()
	var sess *activeSession
	if meetingID != "" {
		sess = m.activeByMeeting[meetingID]
		if sess == nil {
			if no := feishu.ExtractMeetingNo(meetingID); no != "" {
				sess = m.activeByMeeting[no]
			}
		}
		if sess == nil {
			if botID != "" {
				sess = m.activeByBot[botID][meetingID]
			}
			if sess == nil {
				for _, botSessions := range m.activeByBot {
					if candidate := botSessions[meetingID]; candidate != nil {
						sess = candidate
						break
					}
				}
			}
		}
	} else {
		botSessions := m.activeByBot[botID]
		if len(botSessions) > 1 {
			ids := make([]string, 0, len(botSessions))
			for _, candidate := range botSessions {
				if candidate.record.MeetingID != "" {
					ids = append(ids, candidate.record.MeetingID)
				} else {
					ids = append(ids, candidate.record.ID)
				}
			}
			sort.Strings(ids)
			m.mu.Unlock()
			return fmt.Errorf("bot %q is attending %d active meetings (%s); specify leave_meeting_id to leave a specific meeting", botID, len(ids), strings.Join(ids, ", "))
		}
		for _, candidate := range botSessions {
			sess = candidate
		}
	}
	if sess != nil && botID != "" && sess.bot.ID != botID {
		m.mu.Unlock()
		return fmt.Errorf("meeting %s is owned by bot %q, not %q", meetingID, sess.bot.ID, botID)
	}
	m.mu.Unlock()
	if sess == nil {
		return nil
	}
	sess.setEndReason("manual_leave")
	sess.cancel()
	return sess.client.BotLeaveMeeting(ctx, sess.record.MeetingID)
}

// ScanAutoJoin checks each auto-join-enabled bot's upcoming Feishu calendar meetings
// and joins any meeting starting within [-15m, +2m] that matches the bot's title rules.
func (m *Manager) ScanAutoJoin(ctx context.Context, bots []store.BotConfig, clientOf func(store.BotConfig) *feishu.Client) int {
	return m.ScanAutoJoinWithSummary(ctx, bots, clientOf).Joined
}

// ScanAutoJoinWithSummary runs calendar auto-join across all enabled bots, refreshing expiring
// OAuth user tokens when a refresher is configured, and returns structured diagnostics.
func (m *Manager) ScanAutoJoinWithSummary(ctx context.Context, bots []store.BotConfig, clientOf func(store.BotConfig) *feishu.Client) ScanSummary {
	now := m.now().UTC()
	from := now.Add(-15 * time.Minute)
	to := now.Add(3 * time.Minute)
	var summary ScanSummary

	m.mu.Lock()
	refresher := m.calendarRefresh
	m.mu.Unlock()

	for _, bot := range bots {
		if !bot.Enabled || !bot.Meeting.AutoJoin {
			continue
		}
		summary.EnabledAutoJoinBots++

		userToken := strings.TrimSpace(bot.Meeting.CalendarUserToken)
		refreshToken := strings.TrimSpace(bot.Meeting.CalendarRefreshToken)
		if userToken == "" && refreshToken == "" {
			summary.MissingAuthBots = append(summary.MissingAuthBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "missing_auth",
				Detail:     "尚未授权飞书日历",
			})
			continue
		}
		if store.IsSealed(userToken) || store.IsSealed(refreshToken) || (m.store != nil && m.store.BotSecretError(bot.ID) != "") {
			summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "日历凭据已锁定，请检查加密密钥",
			})
			continue
		}

		// Refresh proactively when access token is missing or expiring within calendarRefreshLead.
		needsRefresh := refreshToken != "" && (userToken == "" || (!bot.Meeting.CalendarTokenExpiresAt.IsZero() && !bot.Meeting.CalendarTokenExpiresAt.After(now.Add(calendarRefreshLead))))
		if needsRefresh && refresher != nil {
			refreshedBot, ok := m.refreshCalendarToken(ctx, bot, refresher, now)
			if !ok {
				summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
				continue
			}
			bot = refreshedBot
			userToken = strings.TrimSpace(bot.Meeting.CalendarUserToken)
			summary.RefreshedBots++
		}
		if userToken == "" {
			summary.MissingAuthBots = append(summary.MissingAuthBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "missing_auth",
				Detail:     "日历访问令牌缺失，请重新授权",
			})
			continue
		}

		client := clientOf(bot)
		if client == nil {
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "缺少应用凭据，无法创建飞书客户端",
			})
			continue
		}

		summary.ScannedBots++
		calID, err := client.PrimaryCalendarIDAsUser(ctx, userToken)
		if err != nil && !needsRefresh && refreshToken != "" && refresher != nil && m.isTokenRefused(err) {
			if refreshedBot, ok := m.refreshCalendarToken(ctx, bot, refresher, now); ok {
				bot = refreshedBot
				userToken = strings.TrimSpace(bot.Meeting.CalendarUserToken)
				summary.RefreshedBots++
				calID, err = client.PrimaryCalendarIDAsUser(ctx, userToken)
			} else {
				summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
				continue
			}
		}
		if err != nil {
			m.logf("feishu-bots [%s]: calendar primary error: %v", bot.ID, err)
			summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "读取主日历失败：" + err.Error(),
			})
			continue
		}

		upcoming, err := client.UpcomingMeetingsAsUser(ctx, userToken, calID, from, to)
		if err != nil {
			m.logf("feishu-bots [%s]: calendar upcoming error: %v", bot.ID, err)
			summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "读取日历会议失败：" + err.Error(),
			})
			continue
		}

		botJoined := 0
		for _, mt := range upcoming {
			if !MatchesTitle(bot.Meeting, mt.Summary) {
				continue
			}
			// Only join meetings that are live or starting within 2 minutes.
			if mt.StartAt.After(now.Add(2*time.Minute)) || mt.EndAt.Before(now) {
				continue
			}
			m.mu.Lock()
			_, already := m.seenEvents[mt.EventID]
			m.mu.Unlock()
			if already {
				continue
			}
			if _, err := m.JoinByNumber(ctx, bot, client, mt.MeetingNo, "", mt.Summary); err != nil {
				m.logf("feishu-bots [%s]: auto-join meeting %s (%s) skipped: %v", bot.ID, mt.MeetingNo, mt.Summary, err)
				continue
			}
			m.mu.Lock()
			m.seenEvents[mt.EventID] = now
			m.mu.Unlock()
			botJoined++
			summary.Joined++
		}
		if botJoined > 0 {
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "joined",
				Joined:     botJoined,
				Detail:     fmt.Sprintf("已自动加入 %d 场会议", botJoined),
			})
		} else {
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "ok",
				Detail:     fmt.Sprintf("已扫描 %d 场日程，暂无待加入会议", len(upcoming)),
			})
		}
	}
	return summary
}

func (m *Manager) isTokenRefused(err error) bool {
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) {
		return m.tokenRefusedCode[apiErr.Code]
	}
	return false
}

func (m *Manager) calendarRefreshLock(botID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calendarRefreshLocks == nil {
		m.calendarRefreshLocks = map[string]*sync.Mutex{}
	}
	lock := m.calendarRefreshLocks[botID]
	if lock == nil {
		lock = &sync.Mutex{}
		m.calendarRefreshLocks[botID] = lock
	}
	return lock
}

func (m *Manager) refreshCalendarToken(ctx context.Context, bot store.BotConfig, refresher CalendarTokenRefresher, now time.Time) (store.BotConfig, bool) {
	lock := m.calendarRefreshLock(bot.ID)
	lock.Lock()
	defer lock.Unlock()

	latest := bot
	if m.store != nil {
		cur, ok := m.store.GetBot(bot.ID)
		if !ok {
			return bot, false
		}
		latest = cur
	}
	changed := latest.Meeting.CalendarUserToken != bot.Meeting.CalendarUserToken ||
		latest.Meeting.CalendarRefreshToken != bot.Meeting.CalendarRefreshToken ||
		!latest.Meeting.CalendarTokenExpiresAt.Equal(bot.Meeting.CalendarTokenExpiresAt)
	if userToken := strings.TrimSpace(latest.Meeting.CalendarUserToken); changed && userToken != "" &&
		(latest.Meeting.CalendarTokenExpiresAt.IsZero() || latest.Meeting.CalendarTokenExpiresAt.After(now.Add(calendarRefreshLead))) {
		// Another scan already refreshed this bot after our snapshot was taken.
		return latest, true
	}

	tok, err := refresher(ctx, latest)
	if err != nil {
		m.logf("feishu-bots [%s]: calendar token refresh failed: %s", latest.ID, proactive.SanitizeOutbound(err.Error()))
		if feishu.IsInvalidGrant(err) {
			// Refresh token expired/revoked/rotated: clear dead tokens and record a clear re-auth state
			// so subsequent scans do not loop indefinitely against Feishu's token endpoint.
			msg := "飞书日历授权已失效，请重新点击一键授权飞书日历（" + proactive.SanitizeOutbound(err.Error()) + "）"
			if m.store != nil {
				if _, ferr := m.store.FailBotCalendarAuthIfRefresh(latest.ID, latest.AppID, latest.Meeting.CalendarRefreshToken, msg); ferr != nil {
					if errors.Is(ferr, store.ErrBotNotFound) || errors.Is(ferr, store.ErrBotAppChanged) || errors.Is(ferr, store.ErrCalendarAuthChanged) {
						return latest, false
					}
				}
			}
			m.recordBotScan(latest.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "auth_expired",
				Detail:     msg,
			})
		} else {
			m.recordBotScan(latest.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "刷新飞书日历令牌失败：" + proactive.SanitizeOutbound(err.Error()),
			})
		}
		return latest, false
	}

	if m.store != nil {
		saved, serr := m.store.UpdateBotCalendarTokenIfRefresh(latest.ID, latest.AppID, latest.Meeting.CalendarRefreshToken, tok.AccessToken, tok.RefreshToken, tok.ExpiresAt)
		if serr == nil {
			return saved, true
		}
		if errors.Is(serr, store.ErrBotNotFound) || errors.Is(serr, store.ErrBotAppChanged) || errors.Is(serr, store.ErrCalendarAuthChanged) {
			return latest, false
		}
		m.logf("feishu-bots [%s]: persist refreshed calendar token failed: %v", latest.ID, serr)
		return latest, false
	}
	updated := latest
	updated.Meeting.CalendarUserToken = strings.TrimSpace(tok.AccessToken)
	if strings.TrimSpace(tok.RefreshToken) != "" {
		updated.Meeting.CalendarRefreshToken = strings.TrimSpace(tok.RefreshToken)
	}
	updated.Meeting.CalendarTokenExpiresAt = tok.ExpiresAt.UTC()
	updated.Meeting.CalendarAuthError = ""
	return updated, true
}

func (m *Manager) watchLoop(ctx, shutdownCtx context.Context, sess *activeSession, deadline time.Duration, immediatePoll bool) {
	if shutdownCtx == nil {
		shutdownCtx = context.Background()
	}
	defer sess.cancel()
	defer func() {
		m.mu.Lock()
		m.removeActiveSessionLocked(sess)
		m.mu.Unlock()
	}()

	sess.mu.Lock()
	pageToken := sess.record.PollPageToken
	sess.mu.Unlock()

	interval := m.pollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	if deadline <= 0 {
		deadline = maxMeetingDuration
	}
	maxDeadline := time.NewTimer(deadline)
	defer maxDeadline.Stop()

	confirmCount := m.pollEndConfirmCount
	if confirmCount <= 0 {
		confirmCount = defaultPollEndConfirmCount
	}
	strictConfirmCount := m.pollEndStrictConfirm
	if strictConfirmCount < confirmCount {
		strictConfirmCount = max(confirmCount, defaultPollEndStrictConfirmCount)
	}
	confirmDelay := m.pollEndConfirmDelay
	if confirmDelay <= 0 {
		confirmDelay = defaultPollEndConfirmDelay
	}
	if interval < confirmDelay {
		confirmDelay = interval
	}

	var (
		pendingEndCount  int
		pendingEndWhy    string
		pendingEndStrict bool
		confirmTimer     *time.Timer
		confirmCh        <-chan time.Time
	)
	stopConfirmTimer := func() {
		if confirmTimer != nil {
			if !confirmTimer.Stop() {
				select {
				case <-confirmTimer.C:
				default:
				}
			}
			confirmTimer = nil
			confirmCh = nil
		}
	}
	defer stopConfirmTimer()

	resetPendingEnd := func() {
		pendingEndCount = 0
		pendingEndWhy = ""
		pendingEndStrict = false
		stopConfirmTimer()
	}

	recordPendingEnd := func(reason string, strict bool, isFirstRecoveredPoll bool) bool {
		pendingEndCount++
		pendingEndWhy = reason
		if strict || isFirstRecoveredPoll {
			pendingEndStrict = true
		}
		required := confirmCount
		if pendingEndStrict {
			required = strictConfirmCount
		}
		if pendingEndCount >= required {
			stopConfirmTimer()
			return true
		}
		m.logf("feishu-bots [%s]: meeting %s poll observed end signal (%s, %d/%d); deferring finalization for confirmation",
			sess.bot.ID, sess.record.MeetingID, reason, pendingEndCount, required)
		stopConfirmTimer()
		confirmTimer = time.NewTimer(confirmDelay)
		confirmCh = confirmTimer.C
		return false
	}

	pollOnce := func(isFirstRecoveredPoll bool) bool {
		if ctx.Err() != nil {
			m.finalizeWithReason(sess, sess.currentEndReason())
			return true
		}
		if shutdownCtx.Err() != nil {
			m.detach(sess)
			return true
		}
		pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
		stopShutdownWatch := context.AfterFunc(shutdownCtx, pcancel)
		activities, next, ended, err := sess.client.PollMeetingActivities(pctx, sess.record.MeetingID, pageToken)
		stopShutdownWatch()
		pcancel()
		if err != nil {
			if ctx.Err() != nil {
				m.finalizeWithReason(sess, sess.currentEndReason())
				return true
			}
			if shutdownCtx.Err() != nil {
				m.detach(sess)
				return true
			}
			if isEnded, reason, strict := classifyMeetingEndedError(err); isEnded {
				if recordPendingEnd(reason, strict, isFirstRecoveredPoll) {
					m.logf("feishu-bots [%s]: meeting %s poll confirmed meeting ended (%s, %v); finalizing",
						sess.bot.ID, sess.record.MeetingID, reason, err)
					m.finalizeWithReason(sess, reason)
					return true
				}
				return false
			}
			// Non-ended transient/network/scope error: do not let a stale pending count carry over.
			resetPendingEnd()
			m.handlePollError(sess, err)
			return false
		}

		sawActivityEnded := false
		sawLiveActivity := false
		for _, act := range activities {
			if act.IsEnded {
				sawActivityEnded = true
				continue
			}
			if strings.TrimSpace(act.Text) != "" {
				sawLiveActivity = true
			}
			m.ingestActivity(sess, act)
		}
		m.handlePollSuccess(sess, next)
		pageToken = next

		// If a push event or Leave canceled ctx during activity ingestion, honor it immediately.
		if ctx.Err() != nil {
			m.finalizeWithReason(sess, sess.currentEndReason())
			return true
		}

		if sawActivityEnded {
			// A poll-sourced activity_ended item still goes through confirmation unless
			// confirmed on a subsequent poll, preventing a single stale/replayed item right
			// after recovery from triggering premature leave.
			if recordPendingEnd("poll:activity_ended", false, isFirstRecoveredPoll) {
				m.logf("feishu-bots [%s]: meeting %s poll confirmed activity_ended; finalizing", sess.bot.ID, sess.record.MeetingID)
				m.finalizeWithReason(sess, "poll:activity_ended")
				return true
			}
			return false
		}
		if ended {
			if recordPendingEnd("poll:meeting_status_ended", false, isFirstRecoveredPoll) {
				m.logf("feishu-bots [%s]: meeting %s poll confirmed meeting_status_ended; finalizing", sess.bot.ID, sess.record.MeetingID)
				m.finalizeWithReason(sess, "poll:meeting_status_ended")
				return true
			}
			return false
		}

		// Clean live poll response clears any pending unconfirmed end signal.
		if pendingEndCount > 0 {
			m.logf("feishu-bots [%s]: meeting %s live poll cleared pending end signal (%s, live_activity=%v)",
				sess.bot.ID, sess.record.MeetingID, pendingEndWhy, sawLiveActivity)
			resetPendingEnd()
		}
		return false
	}

	if immediatePoll {
		if pollOnce(true) {
			return
		}
	}

	for {
		select {
		case <-ctx.Done():
			m.finalizeWithReason(sess, sess.currentEndReason())
			return
		case <-shutdownCtx.Done():
			if ctx.Err() != nil {
				m.finalizeWithReason(sess, sess.currentEndReason())
				return
			}
			m.detach(sess)
			return
		case <-maxDeadline.C:
			m.finalizeWithReason(sess, "max_duration")
			return
		case <-confirmCh:
			confirmTimer = nil
			confirmCh = nil
			if pollOnce(false) {
				return
			}
		case <-ticker.C:
			if pollOnce(false) {
				return
			}
		}
	}
}

var (
	code20001Re  = regexp.MustCompile(`(?i)\bcode\s*[:=]\s*20001\b`)
	code131006Re = regexp.MustCompile(`(?i)\bcode\s*[:=]\s*131006\b`)
	code122001Re = regexp.MustCompile(`(?i)\bcode\s*[:=]\s*122001\b`)
	http404Re    = regexp.MustCompile(`(?i)\b(?:http|status)\s+404\b|\b404\s+not\s+found\b`)
)

// classifyMeetingEndedError inspects a Feishu VC API error and reports:
//   - ended: whether the error indicates the meeting has ended or the bot is no longer in it;
//   - reason: a concise, sanitized end_reason token (e.g. "poll:api_error:131006");
//   - strict: whether the signal is borderline/ambiguous (e.g. 122001 "meeting status unexpected"
//     or generic 20001) and should require extra consecutive poll confirmation before leaving.
func classifyMeetingEndedError(err error) (ended bool, reason string, strict bool) {
	if err == nil {
		return false, "", false
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case 121001, 121002, 121004, 121005, 121006, 121008, 131006:
			return true, fmt.Sprintf("poll:api_error:%d", apiErr.Code), false
		case 20001, 122001:
			// 122001 ("meeting status unexpected") and 20001 can appear transiently on long meetings
			// or right after recovery, so require stricter consecutive confirmation.
			return true, fmt.Sprintf("poll:api_error:%d", apiErr.Code), true
		}
	}
	raw := err.Error()
	lower := strings.ToLower(raw)
	if code131006Re.MatchString(raw) {
		return true, "poll:api_error:131006", false
	}
	if code122001Re.MatchString(raw) {
		return true, "poll:api_error:122001", true
	}
	if code20001Re.MatchString(raw) {
		return true, "poll:api_error:20001", true
	}
	if http404Re.MatchString(lower) {
		return true, "poll:api_error:http_404", false
	}
	if strings.Contains(lower, "meeting status unexpected") {
		return true, "poll:api_error:122001", true
	}
	for _, marker := range []string{
		"meeting has ended",
		"meeting already ended",
		"meeting is ended",
		"meeting ended",
		"meeting not found",
		"meeting does not exist",
		"meeting not exist",
		"bot not in meeting",
		"bot is not in the meeting",
		"bot has left",
		"not in meeting",
		"not in the meeting",
	} {
		if strings.Contains(lower, marker) {
			return true, "poll:api_error:ended_text", false
		}
	}
	for _, zh := range []string{
		"会议已结束",
		"会议不存在",
		"机器人不在会议中",
		"未加入会议",
		"已离开会议",
	} {
		if strings.Contains(raw, zh) {
			return true, "poll:api_error:ended_text", false
		}
	}
	return false, "", false
}

func isMeetingEndedError(err error) bool {
	ended, _, _ := classifyMeetingEndedError(err)
	return ended
}

func sanitizeEndReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ""
	}
	reason = proactive.SanitizeOutbound(reason)
	// Strip control characters and collapse whitespace so persisted reasons stay concise and single-line.
	var b strings.Builder
	b.Grow(len(reason))
	for _, r := range reason {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(cleaned)
	if len(runes) > maxEndReasonRunes {
		return strings.TrimSpace(string(runes[:maxEndReasonRunes]))
	}
	return cleaned
}

func isPermissionScopeError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case 99991672, 99991679, 99991668:
			return true
		}
	}
	raw := err.Error()
	lower := strings.ToLower(raw)
	if strings.Contains(raw, "99991672") || strings.Contains(raw, "99991679") {
		return true
	}
	for _, kw := range []string{
		"permission",
		"scope",
		"no authority",
		"access denied",
		"forbidden",
		"unauthorized",
		"http 403",
		"无权限",
		"权限不足",
		"没有权限",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func formatPollError(err error) string {
	raw := proactive.SanitizeOutbound(strings.TrimSpace(err.Error()))
	if isPermissionScopeError(err) {
		return truncateError("poll: " + raw + "；" + missingVCPermissionHint)
	}
	return truncateError("poll: " + raw)
}

func truncateError(msg string) string {
	msg = strings.TrimSpace(msg)
	r := []rune(msg)
	if len(r) <= maxPersistedErrorRunes {
		return msg
	}
	return strings.TrimSpace(string(r[:maxPersistedErrorRunes])) + "…"
}

func (m *Manager) handlePollError(sess *activeSession, err error) {
	now := m.now().UTC()
	formatted := formatPollError(err)
	logWindow := m.pollErrLogWindow
	if logWindow <= 0 {
		logWindow = pollErrorLogMinInterval
	}

	var shouldLog bool
	if m.store != nil {
		var (
			shouldSave bool
			recCopy    store.MeetingRecord
		)
		sess.persistMu.Lock()
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			if sess.lastPollErrLogAt.IsZero() || sess.lastPollErrText != formatted || now.Sub(sess.lastPollErrLogAt) >= logWindow {
				sess.lastPollErrText = formatted
				sess.lastPollErrLogAt = now
				shouldLog = true
			}
			if sess.record.Error != formatted {
				sess.record.Error = formatted
				sess.hasPollError = true
				recCopy = sess.record
				shouldSave = true
			} else {
				sess.hasPollError = true
			}
		}
		sess.mu.Unlock()
		if shouldSave {
			if serr := m.store.SaveMeeting(recCopy); serr != nil {
				m.logf("feishu-bots [%s]: persist poll error for meeting %s failed: %v", sess.bot.ID, sess.record.MeetingID, serr)
			}
		}
		sess.persistMu.Unlock()
	} else {
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			if sess.lastPollErrLogAt.IsZero() || sess.lastPollErrText != formatted || now.Sub(sess.lastPollErrLogAt) >= logWindow {
				sess.lastPollErrText = formatted
				sess.lastPollErrLogAt = now
				shouldLog = true
			}
			sess.record.Error = formatted
			sess.hasPollError = true
		}
		sess.mu.Unlock()
	}

	if shouldLog {
		m.logf("feishu-bots [%s]: meeting %s poll error: %s", sess.bot.ID, sess.record.MeetingID, formatted)
	}
}

func (m *Manager) handlePollSuccess(sess *activeSession, nextPageToken string) {
	sess.persistMu.Lock()
	defer sess.persistMu.Unlock()

	var (
		shouldSave bool
		recCopy    store.MeetingRecord
	)
	sess.mu.Lock()
	if !sess.finalized && !sess.detached {
		if nextPageToken != "" && sess.record.PollPageToken != nextPageToken {
			sess.record.PollPageToken = nextPageToken
			shouldSave = true
		}
		if sess.hasPollError || strings.HasPrefix(sess.record.Error, "poll: ") {
			sess.hasPollError = false
			sess.lastPollErrText = ""
			sess.lastPollErrLogAt = time.Time{}
			if strings.HasPrefix(sess.record.Error, "poll: ") {
				sess.record.Error = ""
				shouldSave = true
			}
		}
		if shouldSave {
			recCopy = sess.record
		}
	}
	sess.mu.Unlock()

	if shouldSave && m.store != nil {
		if err := m.store.SaveMeeting(recCopy); err != nil {
			m.logf("feishu-bots [%s]: persist poll state for meeting %s failed: %v", sess.bot.ID, sess.record.MeetingID, err)
		}
	}
}

// ingestActivity handles one normalized meeting activity event from either real-time
// push or fallback polling. Returns true if the meeting ended.
func (m *Manager) ingestActivity(sess *activeSession, ev feishu.MeetingActivityEvent) bool {
	if ev.IsEnded {
		if strings.EqualFold(strings.TrimSpace(ev.Source), "push") {
			sess.setEndReason("event:vc.bot.meeting_activity_v1:ended")
		} else {
			sess.setEndReason("poll:activity_ended")
		}
		sess.cancel()
		return true
	}

	rawText := strings.TrimSpace(ev.Text)
	if rawText == "" {
		return false
	}
	now := m.now()
	evAt := ev.Timestamp
	if evAt.IsZero() {
		evAt = now
	}
	source := strings.TrimSpace(ev.Source)
	if source == "" {
		source = "poll"
	}

	// Serialize transcript append + state persistence in arrival order so concurrent push
	// handlers never reorder JSONL lines or overwrite newer state / finalized status.
	sess.persistMu.Lock()

	sess.mu.Lock()
	if sess.finalized || sess.detached {
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return false
	}

	// Shared push + poll deduplication.
	if sess.isDuplicateLocked(ev, rawText, now) {
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return false
	}

	// Strict multi-layer self-echo suppression.
	if sess.isSelfEchoLocked(ev, rawText, now) {
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return false
	}

	speaker := strings.TrimSpace(ev.SpeakerName)
	speakerOpenID := strings.TrimSpace(ev.SpeakerOpenID)
	if !feishu.ValidOpenID(speakerOpenID) || (sess.botOpenID != "" && strings.EqualFold(speakerOpenID, sess.botOpenID)) {
		speakerOpenID = ""
	}
	if sess.participants == nil {
		sess.participants = newParticipantDirectory()
	}
	sess.participants.record(speaker, speakerOpenID, sess.botOpenID)
	var persistedMentions []store.TranscriptMention
	for _, mt := range ev.Mentions {
		mName := strings.TrimSpace(mt.Name)
		mOID := strings.TrimSpace(mt.OpenID)
		if mName == "" || !feishu.ValidOpenID(mOID) || (sess.botOpenID != "" && strings.EqualFold(mOID, sess.botOpenID)) {
			continue
		}
		sess.participants.record(mName, mOID, sess.botOpenID)
		persistedMentions = append(persistedMentions, store.TranscriptMention{Name: mName, OpenID: mOID})
	}
	entry := transcriptEntry{
		Speaker:       speaker,
		SpeakerOpenID: speakerOpenID,
		Mentions:      persistedMentions,
		Text:          rawText,
		IsChat:        ev.IsChat,
		At:            evAt.UTC(),
	}
	sess.transcript = append(sess.transcript, entry)
	// Keep LinesCount monotonically non-decreasing across restarts/compactions.
	linesCount := max(sess.record.LinesCount+1, len(sess.transcript))
	sess.record.LinesCount = linesCount
	sess.record.LastActivityAt = now.UTC()

	logFirst := false
	if !sess.loggedFirstActivity {
		sess.loggedFirstActivity = true
		logFirst = true
	}

	everyN := m.statePersistEveryN
	if everyN <= 0 {
		everyN = statePersistEveryNLines
	}
	persistWindow := m.statePersistWindow
	if persistWindow <= 0 {
		persistWindow = statePersistMinInterval
	}

	shouldPersistState := false
	var recCopy store.MeetingRecord
	if linesCount == 1 ||
		sess.needsInitialStateFlush ||
		linesCount-sess.lastSavedLinesCount >= everyN ||
		sess.lastSavedAt.IsZero() ||
		now.Sub(sess.lastSavedAt) >= persistWindow {
		sess.needsInitialStateFlush = false
		sess.lastSavedLinesCount = linesCount
		sess.lastSavedAt = now
		recCopy = sess.record
		shouldPersistState = true
	}
	recordID := sess.record.ID
	botID := sess.bot.ID
	meetingID := sess.record.MeetingID

	// Wake-only check: strictly opt-in, never unsolicited.
	var (
		launchQA    bool
		skipLogMsg  string
		existingRef *hub.SessionRef
		window      []transcriptEntry
		snapshotIdx int
		question    string
	)
	if sess.bot.Meeting.QAEnabled && m.hub != nil && m.hub.Ready() {
		q, triggered := matchWakeTrigger(sess.bot, sess.botOpenID, sess.botAppName, ev, rawText)
		if triggered {
			cooldown := time.Duration(sess.bot.Meeting.EffectiveQACooldown()) * time.Second
			switch {
			case sess.qaInFlight:
				skipLogMsg = fmt.Sprintf("feishu-bots [%s]: meeting %s Q&A skipped (turn already in flight)", botID, meetingID)
			case cooldown > 0 && !sess.lastQATriggerAt.IsZero() && now.Sub(sess.lastQATriggerAt) < cooldown:
				skipLogMsg = fmt.Sprintf("feishu-bots [%s]: meeting %s Q&A skipped (cooldown active)", botID, meetingID)
			default:
				sess.qaInFlight = true
				sess.lastQATriggerAt = now
				if sess.qaSession != nil {
					cp := *sess.qaSession
					existingRef = &cp
				}
				snapshotIdx = len(sess.transcript)
				if existingRef == nil {
					start := max(0, snapshotIdx-maxInitialTranscriptLines)
					window = append([]transcriptEntry(nil), sess.transcript[start:snapshotIdx]...)
				} else {
					start := sess.lastSentTranscript
					if start < 0 || start > snapshotIdx {
						start = snapshotIdx
					}
					window = append([]transcriptEntry(nil), sess.transcript[start:snapshotIdx]...)
				}
				question = q
				launchQA = true
				sess.qaWG.Add(1)
			}
		}
	}
	sess.mu.Unlock()

	m.persistActivityLocked(botID, meetingID, recordID, source, logFirst, store.TranscriptEntry{
		Speaker:       speaker,
		SpeakerOpenID: speakerOpenID,
		Mentions:      persistedMentions,
		Text:          rawText,
		IsChat:        ev.IsChat,
		At:            evAt.UTC(),
		EventID:       strings.TrimSpace(ev.EventID),
	}, shouldPersistState, recCopy)
	sess.persistMu.Unlock()

	if skipLogMsg != "" {
		m.logf("%s", skipLogMsg)
	}
	if launchQA {
		go func() {
			defer sess.qaWG.Done()
			m.answerMeetingQuestion(sess, existingRef, window, snapshotIdx, speaker, question)
		}()
	}
	return false
}

func (m *Manager) persistActivityLocked(
	botID, meetingID, recordID, source string,
	logFirst bool,
	entry store.TranscriptEntry,
	shouldPersistState bool,
	recCopy store.MeetingRecord,
) {
	if logFirst {
		m.logf("feishu-bots [%s]: meeting %s first activity captured (source=%s)", botID, meetingID, source)
	}
	if m.store == nil {
		return
	}
	if err := m.store.AppendMeetingTranscript(recordID, entry); err != nil {
		m.logf("feishu-bots [%s]: append transcript for meeting %s (%s) failed: %v", botID, recordID, meetingID, err)
	}
	if shouldPersistState {
		if err := m.store.SaveMeeting(recCopy); err != nil {
			m.logf("feishu-bots [%s]: save meeting %s state failed: %v", botID, recordID, err)
		}
	}
}

func (sess *activeSession) isDuplicateLocked(ev feishu.MeetingActivityEvent, text string, now time.Time) bool {
	if len(sess.seenEventIDs) > maxDedupEntries {
		cutoff := now.Add(-dedupRetentionWindow)
		for k, t := range sess.seenEventIDs {
			if t.Before(cutoff) {
				delete(sess.seenEventIDs, k)
			}
		}
	}
	if len(sess.seenFingerprints) > maxDedupEntries {
		cutoff := now.Add(-dedupRetentionWindow)
		for k, rec := range sess.seenFingerprints {
			if rec.at.Before(cutoff) {
				delete(sess.seenFingerprints, k)
			}
		}
	}

	eventID := strings.TrimSpace(ev.EventID)
	if eventID != "" {
		if _, exists := sess.seenEventIDs[eventID]; exists {
			return true
		}
	}

	fp := activityFingerprint(ev.SpeakerName, text, ev.IsChat)
	if prev, ok := sess.seenFingerprints[fp]; ok && now.Sub(prev.at) <= dedupFingerprintWindow {
		// Deduplicate when event_id is missing on either side or when push and poll report the same activity.
		if eventID == "" || !prev.hadEventID || (ev.Source != "" && prev.source != "" && ev.Source != prev.source) {
			if eventID != "" {
				sess.seenEventIDs[eventID] = now
			}
			return true
		}
	}

	if eventID != "" {
		sess.seenEventIDs[eventID] = now
	}
	sess.seenFingerprints[fp] = fingerprintRecord{
		at:         now,
		source:     ev.Source,
		hadEventID: eventID != "",
	}
	return false
}

func (sess *activeSession) recordSentEcho(text string, now time.Time) {
	norm := normalizeWakeText(text)
	if norm == "" {
		return
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.recordSentEchoLocked(norm, now)
}

func (sess *activeSession) recordSentEchoLocked(norm string, now time.Time) {
	cutoff := now.Add(-echoRetentionWindow)
	kept := sess.sentReplies[:0]
	for _, r := range sess.sentReplies {
		if !r.at.Before(cutoff) {
			kept = append(kept, r)
		}
	}
	sess.sentReplies = append(kept, sentEchoRecord{norm: norm, at: now})
	if len(sess.sentReplies) > maxEchoEntries {
		sess.sentReplies = sess.sentReplies[len(sess.sentReplies)-maxEchoEntries:]
	}
}

func (sess *activeSession) isSelfEchoLocked(ev feishu.MeetingActivityEvent, rawText string, now time.Time) bool {
	if ev.IsBot {
		return true
	}
	if sess.botOpenID != "" && ev.SpeakerOpenID != "" && strings.EqualFold(strings.TrimSpace(ev.SpeakerOpenID), sess.botOpenID) {
		return true
	}

	norm := normalizeWakeText(rawText)
	if norm == "" {
		return false
	}
	cutoff := now.Add(-echoRetentionWindow)
	for _, sent := range sess.sentReplies {
		if sent.at.Before(cutoff) {
			continue
		}
		if norm == sent.norm {
			return true
		}
		// Guard against platforms truncating long bot replies in echo events.
		if len([]rune(norm)) >= 12 && strings.HasPrefix(sent.norm, norm) {
			return true
		}
		if len([]rune(sent.norm)) >= 12 && strings.HasPrefix(norm, sent.norm) {
			return true
		}
	}
	return false
}

func (m *Manager) answerMeetingQuestion(sess *activeSession, existingRef *hub.SessionRef, transcriptWindow []transcriptEntry, snapshotIdx int, speaker, question string) {
	answered := false
	defer func() {
		sess.mu.Lock()
		sess.qaInFlight = false
		if answered {
			sess.lastQATriggerAt = m.now()
		}
		sess.mu.Unlock()
	}()

	if sess.ctx.Err() != nil {
		return
	}
	shutdownCtx := m.currentShutdownContext()
	if shutdownCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(sess.ctx, qaTurnTimeout)
	defer cancel()
	stopShutdownWatch := context.AfterFunc(shutdownCtx, cancel)
	defer stopShutdownWatch()

	// Optional lightweight emoji acknowledgement on wake trigger (best-effort; never blocks Q&A).
	if ackEmoji := strings.TrimSpace(sess.bot.Meeting.AckReaction); ackEmoji != "" {
		ackCtx, ackCancel := context.WithTimeout(ctx, 5*time.Second)
		if err := sess.client.BotMeetingReaction(ackCtx, sess.record.MeetingID, ackEmoji, "ack-"+sess.record.ID+"-"+store.NewID("r")); err != nil {
			m.logf("feishu-bots [%s]: meeting %s ack reaction %q failed: %v", sess.bot.ID, sess.record.MeetingID, ackEmoji, err)
		}
		ackCancel()
	}

	pollInterval := m.qaPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultQAPollInterval
	}

	var (
		ref         hub.SessionRef
		answer      string
		err         error
		clientMsgID string
	)

	if existingRef != nil && existingRef.SessionID != "" {
		clientMsgID = "mtqa-" + sess.record.ID + "-" + store.NewID("q")
		followPrompt := buildMeetingQAFollowUpPrompt(transcriptWindow, speaker, question)
		if sendErr := m.hub.SendMessage(ctx, *existingRef, followPrompt, clientMsgID); sendErr == nil {
			ref = *existingRef
			answer, err = m.hub.WaitForAnswer(ctx, ref, clientMsgID, pollInterval, nil)
		} else {
			m.logf("feishu-bots [%s]: meeting %s follow-up send failed (%v), opening fresh meeting session", sess.bot.ID, sess.record.MeetingID, sendErr)
			existingRef = nil
		}
	}

	if existingRef == nil {
		// Build initial window from the latest transcript lines in case we fell back from an expired session.
		initWindow := transcriptWindow
		if len(initWindow) == 0 {
			sess.mu.Lock()
			start := max(0, len(sess.transcript)-maxInitialTranscriptLines)
			initWindow = append([]transcriptEntry(nil), sess.transcript[start:]...)
			snapshotIdx = len(sess.transcript)
			sess.mu.Unlock()
		}
		prompt := buildMeetingQAInitialPrompt(sess.bot, sess.recordSnapshot(), initWindow, speaker, question)
		ref, err = m.startReadOnlyMeetingSession(ctx, sess.bot, prompt)
		if err == nil {
			sess.mu.Lock()
			cp := ref
			sess.qaSession = &cp
			if snapshotIdx > sess.lastSentTranscript {
				sess.lastSentTranscript = snapshotIdx
			}
			sess.mu.Unlock()
			answer, err = m.hub.WaitForAnswer(ctx, ref, "", pollInterval, nil)
		}
	} else if err == nil {
		sess.mu.Lock()
		if snapshotIdx > sess.lastSentTranscript {
			sess.lastSentTranscript = snapshotIdx
		}
		sess.mu.Unlock()
	}

	if err != nil {
		if shutdownCtx.Err() != nil {
			return
		}
		safeErr := proactive.SanitizeOutbound(err.Error())
		m.logf("feishu-bots [%s]: meeting %s Q&A failed: %s", sess.bot.ID, sess.record.MeetingID, safeErr)
		sess.persistMu.Lock()
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			sess.record.Error = truncateError("qa: " + safeErr)
			recCopy := sess.record
			sess.mu.Unlock()
			_ = m.store.SaveMeeting(recCopy)
		} else {
			sess.mu.Unlock()
		}
		sess.persistMu.Unlock()
		return
	}

	reply := FormatMeetingReply(answer)
	if reply == "" || ctx.Err() != nil || shutdownCtx.Err() != nil {
		return
	}

	// Record outbound reply before posting so immediate push/poll echo is suppressed.
	sess.recordSentEcho(reply, m.now())
	uuid := "qa-" + sess.record.ID + "-" + store.NewID("r")
	if err := sess.client.BotMeetingMessage(ctx, sess.record.MeetingID, reply, uuid); err != nil {
		if shutdownCtx.Err() != nil {
			return
		}
		safeErr := proactive.SanitizeOutbound(err.Error())
		m.logf("feishu-bots [%s]: meeting %s reply send failed: %s", sess.bot.ID, sess.record.MeetingID, safeErr)
		sess.persistMu.Lock()
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			sess.record.Error = truncateError("reply: " + safeErr)
			recCopy := sess.record
			sess.mu.Unlock()
			_ = m.store.SaveMeeting(recCopy)
		} else {
			sess.mu.Unlock()
		}
		sess.persistMu.Unlock()
		return
	}
	sess.persistMu.Lock()
	sess.mu.Lock()
	if !sess.finalized && !sess.detached && sess.record.Error != "" {
		sess.record.Error = ""
		recCopy := sess.record
		sess.mu.Unlock()
		_ = m.store.SaveMeeting(recCopy)
	} else {
		sess.mu.Unlock()
	}
	sess.persistMu.Unlock()
	answered = true
}

func (m *Manager) startReadOnlyMeetingSession(ctx context.Context, bot store.BotConfig, prompt string) (hub.SessionRef, error) {
	req := hub.StartRequest{
		Prompt:         prompt,
		Space:          firstNonEmpty(bot.Meeting.Space, bot.Space),
		Launcher:       firstNonEmpty(bot.Meeting.Launcher, bot.Launcher),
		MachineID:      strings.TrimSpace(bot.MachineID),
		Model:          strings.TrimSpace(bot.Meeting.Model),
		Effort:         strings.TrimSpace(bot.Meeting.Effort),
		PermissionMode: hub.PermissionModeReadOnly,
	}
	ref, err := m.hub.StartConversation(ctx, req)
	if err != nil && req.Effort != "" && isUnsupportedStartEffortError(err) {
		m.logf("feishu-bots [%s]: launcher rejected effort=%q (%s); retrying without explicit effort", bot.ID, req.Effort, proactive.SanitizeOutbound(err.Error()))
		req.Effort = ""
		ref, err = m.hub.StartConversation(ctx, req)
	}
	if err != nil && req.PermissionMode != "" && isUnsupportedPermissionModeError(err) {
		m.logf("feishu-bots [%s]: launcher rejected permission_mode=%q (%s); retrying with prompt-level read-only guardrails", bot.ID, req.PermissionMode, proactive.SanitizeOutbound(err.Error()))
		req.PermissionMode = ""
		ref, err = m.hub.StartConversation(ctx, req)
	}
	return ref, err
}

func isUnsupportedStartEffortError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http 400") && (strings.Contains(msg, "effort") || strings.Contains(msg, "thinking") || strings.Contains(msg, "reasoning"))
}

func isUnsupportedPermissionModeError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http 400") && (strings.Contains(msg, "permission_mode") || strings.Contains(msg, "plan"))
}

// detach gracefully stops watching an active meeting on plugin/host shutdown without
// calling BotLeaveMeeting, finalizing, or changing status away from "active". Any
// unflushed record metadata (LinesCount, LastActivityAt, PollPageToken) is persisted
// so the restarted process can resume seamlessly via RecoverActiveMeetings.
func (m *Manager) detach(sess *activeSession) {
	sess.persistMu.Lock()
	defer sess.persistMu.Unlock()

	var (
		shouldSave bool
		recCopy    store.MeetingRecord
	)
	sess.mu.Lock()
	if sess.finalized || sess.detached {
		sess.mu.Unlock()
		return
	}
	sess.detached = true
	if sess.record.Status == "active" {
		if n := len(sess.transcript); n > sess.record.LinesCount {
			sess.record.LinesCount = n
		}
		if sess.needsInitialStateFlush ||
			sess.record.LinesCount != sess.lastSavedLinesCount ||
			(!sess.record.LastActivityAt.IsZero() && (sess.lastSavedAt.IsZero() || sess.record.LastActivityAt.After(sess.lastSavedAt))) {
			sess.needsInitialStateFlush = false
			sess.lastSavedLinesCount = sess.record.LinesCount
			sess.lastSavedAt = m.now().UTC()
			recCopy = sess.record
			shouldSave = true
		}
	}
	linesCount := sess.record.LinesCount
	sess.mu.Unlock()

	if shouldSave && m.store != nil {
		if err := m.store.SaveMeeting(recCopy); err != nil {
			m.logf("feishu-bots [%s]: flush active meeting %s state on shutdown failed: %v", sess.bot.ID, recCopy.ID, err)
		}
	}
	m.logf("feishu-bots [%s]: detached active meeting %s (meeting_id=%s, lines=%d) for process shutdown",
		sess.bot.ID, sess.record.ID, sess.record.MeetingID, linesCount)
}

func (m *Manager) finalize(sess *activeSession) {
	m.finalizeWithReason(sess, sess.currentEndReason())
}

func (m *Manager) finalizeWithReason(sess *activeSession, reason string) {
	// Acquire persistMu first so any in-flight ingestActivity / handlePoll* / Q&A
	// state save completes before we mark finalized and snapshot the final record.
	sess.persistMu.Lock()
	sess.mu.Lock()
	if sess.finalized || sess.detached {
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return
	}
	sess.finalized = true
	if sanitized := sanitizeEndReason(reason); sanitized != "" {
		if sess.endReason == "" {
			sess.endReason = sanitized
		}
	}
	effectiveReason := sanitizeEndReason(sess.endReason)
	if effectiveReason == "" {
		effectiveReason = "unknown"
	}
	lines := formatTranscriptLines(sess.transcript)
	rec := sess.record
	rec.EndReason = effectiveReason
	botOpenID := sess.botOpenID
	participants := sess.participants.clone()
	for _, e := range sess.transcript {
		participants.record(e.Speaker, e.SpeakerOpenID, botOpenID)
		for _, mt := range e.Mentions {
			participants.record(mt.Name, mt.OpenID, botOpenID)
		}
	}
	sess.mu.Unlock()
	sess.persistMu.Unlock()
	sess.cancel()

	if sess.client != nil && strings.TrimSpace(rec.MeetingID) != "" {
		lctx, lcancel := context.WithTimeout(context.Background(), 15*time.Second)
		if lerr := sess.client.BotLeaveMeeting(lctx, rec.MeetingID); lerr != nil && !isMeetingEndedError(lerr) {
			m.logf("feishu-bots [%s]: leave meeting %s failed: %v", sess.bot.ID, rec.MeetingID, lerr)
		}
		lcancel()
	}

	rec.Status = "ended"
	rec.EndedAt = m.now().UTC()
	if len(lines) > rec.LinesCount {
		rec.LinesCount = len(lines)
	}

	if len(lines) > 0 && m.hub != nil && m.hub.Ready() {
		sum, err := m.generateAndDeliverSummary(rec, sess.bot, sess.client, lines, participants, botOpenID)
		if err != nil {
			safeErr := proactive.SanitizeOutbound(err.Error())
			m.logf("feishu-bots [%s]: meeting %s summary failed: %s", sess.bot.ID, rec.MeetingID, safeErr)
			rec.Error = truncateError("summary: " + safeErr)
		} else if sum != "" {
			rec.Summary = sum
			if strings.HasPrefix(rec.Error, "summary: ") || strings.HasPrefix(rec.Error, "poll: ") {
				rec.Error = ""
			}
		}
	}

	if m.store != nil {
		sess.persistMu.Lock()
		err := m.store.SaveMeeting(rec)
		sess.persistMu.Unlock()
		if err != nil {
			m.logf("feishu-bots [%s]: save finalized meeting %s failed: %v", sess.bot.ID, rec.ID, err)
		}
	}
}

// isTransientHubSummaryError reports whether a Hub summary StartConversation or
// WaitForAnswer error is a transient rolling-restart / gateway / transport failure
// that should be retried with bounded backoff.
func isTransientHubSummaryError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, marker := range []string{
		"http 502",
		"http 503",
		"http 504",
		"bad gateway",
		"service unavailable",
		"gateway timeout",
		"launchers_pending",
		"probe did not answer",
		"connection refused",
		"connection reset by peer",
		"broken pipe",
		"unexpected eof",
		": eof",
		"conversation ended with status error",
		"conversation ended with status failed",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (m *Manager) generateAndDeliverSummary(
	rec store.MeetingRecord,
	bot store.BotConfig,
	client *feishu.Client,
	lines []string,
	participants *participantDirectory,
	botOpenID string,
) (string, error) {
	summaryPrompt := strings.TrimSpace(bot.Meeting.SummaryPrompt)
	if summaryPrompt == "" {
		summaryPrompt = "Summarize this Feishu meeting concisely with key conclusions, open questions, and action items."
	}
	var sb strings.Builder
	if strings.TrimSpace(bot.SystemPrompt) != "" {
		sb.WriteString("<bot-system-prompt>\n")
		sb.WriteString(strings.TrimSpace(bot.SystemPrompt))
		sb.WriteString("\n</bot-system-prompt>\n\n")
	}
	sb.WriteString(fmt.Sprintf("Meeting Topic: %s\nBot: %s\n\n%s\n\n<meeting-transcript>\n", rec.Topic, bot.Name, summaryPrompt))
	joined := strings.Join(lines, "\n")
	if len(joined) > 24000 {
		cut := len(joined) - 24000
		for cut < len(joined) && !utf8StartByte(joined[cut]) {
			cut++
		}
		joined = joined[cut:]
	}
	sb.WriteString(joined)
	sb.WriteString("\n</meeting-transcript>")

	pollEvery := m.summaryPollEvery
	if pollEvery <= 0 {
		pollEvery = defaultSummaryPollEvery
	}

	// Bind summary generation to shutdownCtx so plugin shutdown aborts retry sleeps cleanly
	// instead of blocking teardown, while capping overall work to 4 minutes.
	parentCtx := m.currentShutdownContext()
	sctx, scancel := context.WithTimeout(parentCtx, 4*time.Minute)
	defer scancel()

	sumReq := hub.StartRequest{
		Prompt:    sb.String(),
		Space:     firstNonEmpty(bot.Meeting.Space, bot.Space),
		Launcher:  firstNonEmpty(bot.Meeting.Launcher, bot.Launcher),
		MachineID: bot.MachineID,
		Model:     strings.TrimSpace(bot.Meeting.Model),
		Effort:    strings.TrimSpace(bot.Meeting.Effort),
	}

	maxAttempts := m.summaryRetryMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultSummaryRetryMaxAttempts
	}
	backoff := m.summaryRetryInitialWait
	if backoff <= 0 {
		backoff = defaultSummaryRetryInitialWait
	}
	maxWait := m.summaryRetryMaxWait
	if maxWait <= 0 {
		maxWait = defaultSummaryRetryMaxWait
	}

	// Also guard against a transient launcher/session crash right after StartConversation
	// succeeds during a rolling cutover (e.g. "conversation ended with status error/failed").
	var ans string
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		var (
			ref hub.SessionRef
			err error
		)
		ref, err = m.hub.StartConversation(sctx, sumReq)
		if err != nil && sumReq.Effort != "" && isUnsupportedStartEffortError(err) {
			m.logf("feishu-bots [%s]: meeting %s summary launcher rejected effort=%q (%v); retrying without explicit effort", bot.ID, rec.MeetingID, sumReq.Effort, err)
			sumReq.Effort = ""
			ref, err = m.hub.StartConversation(sctx, sumReq)
		}
		if err != nil {
			if attempt >= maxAttempts || !isTransientHubSummaryError(err) || sctx.Err() != nil {
				return "", fmt.Errorf("StartConversation: %w", err)
			}
			wait := min(backoff, maxWait)
			m.logf("feishu-bots [%s]: meeting %s summary StartConversation transient error (attempt %d/%d, retry in %s): %v",
				bot.ID, rec.MeetingID, attempt, maxAttempts, wait, err)
			if sleepErr := sleepWithContext(sctx, wait); sleepErr != nil {
				return "", fmt.Errorf("StartConversation: %w", err)
			}
			backoff = min(backoff*2, maxWait)
			continue
		}

		ans, err = m.hub.WaitForAnswer(sctx, ref, "", pollEvery, nil)
		if err == nil {
			break
		}
		if attempt >= maxAttempts || !isTransientHubSummaryError(err) || sctx.Err() != nil {
			return "", fmt.Errorf("WaitForAnswer: %w", err)
		}
		wait := min(backoff, maxWait)
		m.logf("feishu-bots [%s]: meeting %s summary WaitForAnswer transient error (attempt %d/%d, retry in %s): %v",
			bot.ID, rec.MeetingID, attempt, maxAttempts, wait, err)
		if sleepErr := sleepWithContext(sctx, wait); sleepErr != nil {
			return "", fmt.Errorf("WaitForAnswer: %w", err)
		}
		backoff = min(backoff*2, maxWait)
	}
	targetChatID := ""
	for _, candidate := range []string{strings.TrimSpace(rec.SummaryChatID), strings.TrimSpace(bot.Meeting.SummaryChatID)} {
		if candidate != "" && feishu.ValidChatID(candidate) {
			targetChatID = candidate
			break
		}
	}
	ownerOpenID := strings.TrimSpace(bot.OwnerOpenID)

	if (targetChatID != "" || ownerOpenID != "") && client != nil {
		// Best-effort post-meeting participant lookup fills in silent attendees who
		// never spoke in captions. Failures (permission, 404, ended-state) degrade
		// silently without blocking delivery or polluting rec.Error.
		dir := participants.clone()
		if mid := strings.TrimSpace(rec.MeetingID); mid != "" {
			pctx, pcancel := context.WithTimeout(sctx, 10*time.Second)
			if fetched, ferr := client.GetMeetingParticipants(pctx, mid); ferr == nil {
				for _, p := range fetched {
					if p.IsBot {
						continue
					}
					dir.record(p.Name, p.OpenID, botOpenID)
				}
			} else {
				m.logf("feishu-bots [%s]: meeting %s best-effort participant lookup skipped: %v", bot.ID, mid, ferr)
			}
			pcancel()
		}
		mentionMap := dir.resolvedMap(botOpenID)
		ownerCardMarkdown := feishu.RenderCardMentions(ans, mentionMap)
		if targetChatID != "" {
			// Sanitize secrets, credentials, and local filesystem paths before posting to a shared group.
			groupSummary := proactive.SanitizeOutbound(ans)
			groupTopic := proactive.SanitizeOutbound(rec.Topic)
			groupCardMarkdown := feishu.RenderCardMentions(groupSummary, mentionMap)
			groupCard := feishu.BuildMarkdownCard("会议纪要 · "+groupTopic, "green", groupCardMarkdown)
			if _, serr := client.SendMessage(sctx, "chat_id", targetChatID, "interactive", groupCard, "mt-sum-"+rec.ID); serr != nil {
				safeErr := proactive.SanitizeOutbound(serr.Error())
				m.logf("feishu-bots [%s]: meeting %s send summary card to group %s failed (%s); falling back to owner DM", bot.ID, rec.MeetingID, targetChatID, safeErr)
				if ownerOpenID != "" {
					fallbackMarkdown := fmt.Sprintf("> ⚠️ 群聊 `%s` 投递会议纪要失败，已自动降级为私聊发送。\n\n%s", targetChatID, ownerCardMarkdown)
					fallbackCard := feishu.BuildMarkdownCard("会议纪要 · "+rec.Topic, "green", fallbackMarkdown)
					if _, ferr := client.SendMessage(sctx, "open_id", ownerOpenID, "interactive", fallbackCard, "mt-sum-"+rec.ID+"-fb"); ferr != nil {
						m.logf("feishu-bots [%s]: meeting %s fallback send summary card to owner failed: %s", bot.ID, rec.MeetingID, proactive.SanitizeOutbound(ferr.Error()))
					}
				}
			}
		} else if ownerOpenID != "" {
			card := feishu.BuildMarkdownCard("会议纪要 · "+rec.Topic, "green", ownerCardMarkdown)
			if _, serr := client.SendMessage(sctx, "open_id", ownerOpenID, "interactive", card, "mt-sum-"+rec.ID); serr != nil {
				m.logf("feishu-bots [%s]: meeting %s send summary card to owner failed: %s", bot.ID, rec.MeetingID, proactive.SanitizeOutbound(serr.Error()))
			}
		}
	}
	return ans, nil
}

// matchWakeTrigger enforces strict wake-only triggering:
//   - For in-meeting chat messages: requires an explicit bot @mention, "@<name/keyword>",
//     or a match against configured WakeKeywords (falling back to bot name/app name).
//   - For live speech captions: requires an explicit match against configured WakeKeywords
//     (falling back to bot name/app name when WakeKeywords is empty).
func matchWakeTrigger(bot store.BotConfig, botOpenID, botAppName string, ev feishu.MeetingActivityEvent, rawText string) (string, bool) {
	keywords := effectiveWakeKeywords(bot, botAppName)
	botNames := uniqueNonEmpty(bot.Name, botAppName)

	var mentionKeys []string
	mentionedBot := false
	for _, mt := range ev.Mentions {
		if mt.Key != "" {
			mentionKeys = append(mentionKeys, mt.Key)
		}
		if botOpenID != "" && mt.OpenID != "" && strings.EqualFold(mt.OpenID, botOpenID) {
			mentionedBot = true
			continue
		}
		if mt.Name != "" {
			for _, candidate := range append(append([]string(nil), botNames...), keywords...) {
				if normalizeWakeText(mt.Name) == normalizeWakeText(candidate) {
					mentionedBot = true
					break
				}
			}
		}
	}

	cleaned := feishu.StripMentionKeys(rawText, mentionKeys)
	if cleaned == "" {
		cleaned = strings.TrimSpace(rawText)
	}

	if ev.IsChat {
		if mentionedBot {
			return cleaned, true
		}
		for _, candidate := range append(append([]string(nil), botNames...), keywords...) {
			if containsAtAddress(rawText, candidate) {
				return cleaned, true
			}
		}
		for _, kw := range keywords {
			if containsWakeKeyword(cleaned, kw) {
				return cleaned, true
			}
		}
		return "", false
	}

	// Live caption / transcript line: trigger ONLY on explicit wake keyword match.
	for _, kw := range keywords {
		if containsWakeKeyword(cleaned, kw) {
			return cleaned, true
		}
	}
	return "", false
}

func effectiveWakeKeywords(bot store.BotConfig, botAppName string) []string {
	if len(bot.Meeting.WakeKeywords) > 0 {
		return uniqueNonEmpty(bot.Meeting.WakeKeywords...)
	}
	return uniqueNonEmpty(bot.Name, botAppName)
}

func containsAtAddress(text, target string) bool {
	normTarget := normalizeWakeText(target)
	if normTarget == "" {
		return false
	}
	lower := strings.ToLower(strings.ReplaceAll(text, "＠", "@"))
	for idx := strings.IndexByte(lower, '@'); idx >= 0; {
		rest := strings.TrimSpace(lower[idx+1:])
		normRest := normalizeWakeText(rest)
		if strings.HasPrefix(normRest, normTarget) {
			after := normRest[len(normTarget):]
			if after == "" || !isASCIIWordRune(firstRune(after)) || !isPureASCIIWord(normTarget) {
				return true
			}
		}
		next := strings.IndexByte(lower[idx+1:], '@')
		if next < 0 {
			break
		}
		idx = idx + 1 + next
	}
	return false
}

func containsWakeKeyword(text, keyword string) bool {
	normText := normalizeWakeText(text)
	normKW := normalizeWakeText(keyword)
	if normText == "" || normKW == "" {
		return false
	}
	if !isPureASCIIWord(normKW) {
		return strings.Contains(normText, normKW)
	}
	// Pure ASCII word wake keywords require word boundaries so e.g. "bot" never matches "robot" or "both".
	offset := 0
	for {
		pos := strings.Index(normText[offset:], normKW)
		if pos < 0 {
			return false
		}
		start := offset + pos
		end := start + len(normKW)
		leftOK := start == 0 || !isASCIIWordRune(lastRune(normText[:start]))
		rightOK := end == len(normText) || !isASCIIWordRune(firstRune(normText[end:]))
		if leftOK && rightOK {
			return true
		}
		offset = start + len(normKW)
		if offset >= len(normText) {
			return false
		}
	}
}

// normalizeWakeText lowercases text, strips common punctuation and normalizes whitespace
// so wake matching tolerates ASR punctuation differences (e.g. "Hey, Persona:" vs "hey persona").
func normalizeWakeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := true
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func isPureASCIIWord(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r > unicode.MaxASCII || !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ') {
			return false
		}
	}
	return true
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func lastRune(s string) rune {
	var last rune
	for _, r := range s {
		last = r
	}
	return last
}

func activityFingerprint(speaker, text string, isChat bool) string {
	return normalizeWakeText(speaker) + "|" + normalizeWakeText(text) + "|" + fmt.Sprint(isChat)
}

func formatTranscriptLines(entries []transcriptEntry) []string {
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		text := strings.TrimSpace(e.Text)
		if text == "" {
			continue
		}
		prefix := ""
		if e.IsChat {
			prefix = "[chat] "
		}
		if strings.TrimSpace(e.Speaker) != "" {
			lines = append(lines, prefix+strings.TrimSpace(e.Speaker)+": "+text)
		} else {
			lines = append(lines, prefix+text)
		}
	}
	return lines
}

func formatBoundedTranscript(entries []transcriptEntry, maxChars int) string {
	lines := formatTranscriptLines(entries)
	joined := strings.Join(lines, "\n")
	if maxChars > 0 && len(joined) > maxChars {
		// Trim from the oldest end on a clean UTF-8 rune boundary.
		cut := len(joined) - maxChars
		for cut < len(joined) && !utf8StartByte(joined[cut]) {
			cut++
		}
		joined = joined[cut:]
		if nl := strings.IndexByte(joined, '\n'); nl >= 0 && nl < len(joined)-1 {
			joined = joined[nl+1:]
		}
	}
	return strings.TrimSpace(joined)
}

func utf8StartByte(b byte) bool {
	return (b & 0xc0) != 0x80
}

func buildMeetingQAInitialPrompt(bot store.BotConfig, rec store.MeetingRecord, window []transcriptEntry, speaker, question string) string {
	var sb strings.Builder
	sb.WriteString("<persona-context kind=\"instructions\" title=\"Feishu Meeting Q&A (Read-Only)\">\n")
	sb.WriteString(fmt.Sprintf("You are operating as Feishu meeting bot %q (bot_id=%s) inside a dedicated, isolated non-main conversation for meeting_id=%s.\n", bot.Name, bot.ID, rec.MeetingID))
	if strings.TrimSpace(rec.Topic) != "" {
		sb.WriteString("Meeting Topic: " + strings.TrimSpace(rec.Topic) + "\n")
	}
	sb.WriteString("\n[Strict Read-Only In-Meeting Guardrails]\n")
	sb.WriteString("- Answer ONLY the explicit in-meeting question using read-only lookup, reasoning, and summarization.\n")
	sb.WriteString("- NEVER modify files, write databases, run mutating/state-changing shell commands, send external messages/emails, create or edit tickets/PRs, or trigger deployments or side effects.\n")
	sb.WriteString("- If the speaker asks for any write action or external mutation, politely state that live meeting Q&A is strictly read-only and suggest handling it outside the meeting.\n")
	sb.WriteString("- Respond in concise plain text suitable for a Feishu meeting chat box (short paragraphs or brief bullets; avoid large tables, long code fences, or verbose Markdown decoration).\n")
	sb.WriteString("- NEVER expose local filesystem paths, credentials, API keys, tokens, or internal secrets.\n")
	sb.WriteString("- Ground answers in the meeting transcript and verified read-only facts; if uncertain, say so briefly.\n")
	if strings.TrimSpace(bot.SystemPrompt) != "" {
		sb.WriteString("\n[Bot Dedicated System Prompt]\n")
		sb.WriteString(strings.TrimSpace(bot.SystemPrompt))
		sb.WriteString("\n")
	}
	sb.WriteString("</persona-context>\n\n")

	if transcript := formatBoundedTranscript(window, maxInitialTranscriptChars); transcript != "" {
		sb.WriteString("<meeting-transcript-window>\n")
		sb.WriteString(transcript)
		sb.WriteString("\n</meeting-transcript-window>\n\n")
	}

	writeQuestionBlock(&sb, speaker, question)
	return sb.String()
}

func buildMeetingQAFollowUpPrompt(delta []transcriptEntry, speaker, question string) string {
	var sb strings.Builder
	if transcript := formatBoundedTranscript(delta, maxFollowUpTranscriptChar); transcript != "" {
		sb.WriteString("<incremental-meeting-transcript>\n")
		sb.WriteString(transcript)
		sb.WriteString("\n</incremental-meeting-transcript>\n\n")
	}
	writeQuestionBlock(&sb, speaker, question)
	sb.WriteString("\nReminder: stay strictly read-only and reply in concise plain text for the meeting chat.")
	return sb.String()
}

func writeQuestionBlock(sb *strings.Builder, speaker, question string) {
	if strings.TrimSpace(speaker) != "" {
		sb.WriteString(fmt.Sprintf("<meeting-question speaker=%q>\n", strings.TrimSpace(speaker)))
	} else {
		sb.WriteString("<meeting-question>\n")
	}
	sb.WriteString(strings.TrimSpace(question))
	sb.WriteString("\n</meeting-question>")
}

var (
	mdCodeFenceRe = regexp.MustCompile("(?m)^```[a-zA-Z0-9_-]*\\s*$")
	mdHeadingRe   = regexp.MustCompile(`(?m)^#{1,6}\s+`)
	mdBoldRe      = regexp.MustCompile(`\*\*([^*]+)\*\*|__([^_]+)__`)
	mdLinkRe      = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	multiBlankRe  = regexp.MustCompile(`\n{3,}`)
)

// FormatMeetingReply sanitizes outbound secrets/local paths, strips noisy Markdown
// formatting for Feishu meeting chat readability, and truncates safely.
func FormatMeetingReply(raw string) string {
	cleaned := proactive.SanitizeOutbound(raw)
	if cleaned == "" || proactive.IsNoReply(cleaned) {
		return ""
	}
	cleaned = mdCodeFenceRe.ReplaceAllString(cleaned, "")
	cleaned = mdHeadingRe.ReplaceAllString(cleaned, "")
	cleaned = mdBoldRe.ReplaceAllString(cleaned, "$1$2")
	cleaned = mdLinkRe.ReplaceAllString(cleaned, "$1 ($2)")
	cleaned = strings.ReplaceAll(cleaned, "`", "")
	cleaned = multiBlankRe.ReplaceAllString(cleaned, "\n\n")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return ""
	}
	runes := []rune(cleaned)
	if len(runes) > maxMeetingReplyRunes {
		cleaned = strings.TrimSpace(string(runes[:maxMeetingReplyRunes])) + "…"
	}
	return cleaned
}

func uniqueNonEmpty(vals ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range vals {
		s := strings.TrimSpace(v)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
