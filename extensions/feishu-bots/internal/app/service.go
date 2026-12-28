// Package app implements the feishu-bots Persona extension:
// multi-bot Feishu Open Platform lifecycle, per-bot dedicated system prompt &
// isolated non-main conversation routing, self-agent L1/L2/L2.5/L3 proactive
// engine, non-owner DM approval cards, MCP tools, declarative UI, and calendar/
// invite meeting auto-join.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/meeting"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/proactive"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const ExtensionID = "feishu-bots"

// Service coordinates all running Feishu bot instances.
type Service struct {
	version  string
	manifest json.RawMessage
	logf     func(string, ...any)

	mu             sync.Mutex
	ctx            context.Context
	runCancel      context.CancelFunc
	extHub         *ext.Hub
	store          *store.Store
	hub            *hub.Client
	tracker        *proactive.Tracker
	meeting        *meeting.Manager
	registrar      *feishu.Registrar
	userOAuth      *feishu.UserOAuthClient
	clientFactory  func(appID, appSecret, domain string) *feishu.Client
	nowFn          func() time.Time
	runners        map[string]*botRunner
	regPollers     map[string]*pollerHandle
	regGates       map[string]chan struct{}
	calAuthPollers map[string]*pollerHandle
	calAuthGates   map[string]chan struct{}
	seenMsg        map[string]time.Time
	receipts       map[string]writeReceipt
	receiptOrder   []string
	inFlightWrites map[string]*inFlightWrite
}

type pollerHandle struct {
	cancel context.CancelFunc
}

type inFlightWrite struct {
	key    string
	done   chan struct{}
	result wire.MCPToolCallResult
	err    error
}

type writeReceipt struct {
	key    string
	result wire.MCPToolCallResult
}

type hubSecretAdapter struct {
	secrets ext.Secrets
}

func (a hubSecretAdapter) Get(ctx context.Context, key string) (bool, string, error) {
	res, err := a.secrets.Get(ctx, key)
	if err != nil {
		return false, "", err
	}
	return res.Exists, res.Value, nil
}

func (a hubSecretAdapter) PutIfAbsent(ctx context.Context, key, value string) (bool, error) {
	res, err := a.secrets.PutIfAbsent(ctx, key, value)
	if err != nil {
		return false, err
	}
	return res.Created, nil
}

type botRunner struct {
	botID     string
	appID     string
	appSecret string
	domain    string

	cfgMu  sync.RWMutex
	cfg    store.BotConfig
	client *feishu.Client
	conn   *feishu.Conn
	info   feishu.BotInfo
	ctx    context.Context
	cancel context.CancelFunc

	chatMu    sync.Mutex
	chatCache map[string]cachedChat
}

func (r *botRunner) id() string {
	if r.botID != "" {
		return r.botID
	}
	r.cfgMu.RLock()
	id := r.cfg.ID
	r.cfgMu.RUnlock()
	return id
}

func (r *botRunner) appIDValue() string {
	if r.appID != "" {
		return r.appID
	}
	r.cfgMu.RLock()
	id := r.cfg.AppID
	r.cfgMu.RUnlock()
	return id
}

func (r *botRunner) config() store.BotConfig {
	r.cfgMu.RLock()
	cfg := r.cfg
	r.cfgMu.RUnlock()
	return cfg
}

func (r *botRunner) setConfig(cfg store.BotConfig) {
	r.cfgMu.Lock()
	r.cfg = cfg
	r.cfgMu.Unlock()
}

func (r *botRunner) baseContext() context.Context {
	if r != nil && r.ctx != nil {
		return r.ctx
	}
	return context.Background()
}

type cachedChat struct {
	info feishu.ChatInfo
	at   time.Time
}

// New constructs a Service backed by manifest and version.
func New(version string, manifest json.RawMessage) *Service {
	return &Service{
		version:        version,
		manifest:       manifest,
		logf:           log.Printf,
		tracker:        proactive.NewTracker(),
		registrar:      feishu.NewRegistrar(),
		userOAuth:      feishu.NewUserOAuthClient(),
		nowFn:          func() time.Time { return time.Now().UTC() },
		runners:        map[string]*botRunner{},
		regPollers:     map[string]*pollerHandle{},
		regGates:       map[string]chan struct{}{},
		calAuthPollers: map[string]*pollerHandle{},
		calAuthGates:   map[string]chan struct{}{},
		seenMsg:        map[string]time.Time{},
		receipts:       map[string]writeReceipt{},
		inFlightWrites: map[string]*inFlightWrite{},
	}
}

// WithRegistrar overrides the Feishu device-code Registrar (primarily for tests).
func (s *Service) WithRegistrar(r *feishu.Registrar) *Service {
	if r != nil {
		s.mu.Lock()
		s.registrar = r
		s.mu.Unlock()
	}
	return s
}

// WithUserOAuth overrides the Feishu User OAuth client (primarily for tests).
func (s *Service) WithUserOAuth(u *feishu.UserOAuthClient) *Service {
	if u != nil {
		s.mu.Lock()
		s.userOAuth = u
		s.mu.Unlock()
	}
	return s
}

// WithFeishuClientFactory overrides how Feishu Open Platform clients are created (primarily for tests).
func (s *Service) WithFeishuClientFactory(fn func(appID, appSecret, domain string) *feishu.Client) *Service {
	s.mu.Lock()
	s.clientFactory = fn
	s.mu.Unlock()
	return s
}

func (s *Service) now() time.Time {
	s.mu.Lock()
	fn := s.nowFn
	s.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now().UTC()
}

func (s *Service) nowLocked() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now().UTC()
}

func (s *Service) snapshotDeps() (*store.Store, *hub.Client, *meeting.Manager) {
	s.mu.Lock()
	st, hc, mgr := s.store, s.hub, s.meeting
	s.mu.Unlock()
	return st, hc, mgr
}

func (s *Service) getRegistrar() *feishu.Registrar {
	s.mu.Lock()
	r := s.registrar
	if r == nil {
		r = feishu.NewRegistrar()
		s.registrar = r
	}
	s.mu.Unlock()
	return r
}

func (s *Service) getUserOAuth() *feishu.UserOAuthClient {
	s.mu.Lock()
	u := s.userOAuth
	if u == nil {
		u = feishu.NewUserOAuthClient()
		s.userOAuth = u
	}
	s.mu.Unlock()
	return u
}

func (s *Service) newFeishuClient(appID, appSecret, domain string) *feishu.Client {
	s.mu.Lock()
	fn := s.clientFactory
	s.mu.Unlock()
	if fn != nil {
		return fn(appID, appSecret, domain)
	}
	return feishu.NewClient(appID, appSecret, domain)
}

func (s *Service) ensureKeyRing(ctx context.Context) error {
	s.mu.Lock()
	st := s.store
	eh := s.extHub
	s.mu.Unlock()
	if st == nil || st.HasKeyRing() {
		return nil
	}
	if eh == nil {
		return nil
	}
	kr, err := store.EnsureKeyRing(ctx, hubSecretAdapter{secrets: eh.Secrets()}, "")
	if err != nil {
		return err
	}
	if kr != nil {
		if serr := st.SetKeyRing(kr); serr != nil {
			s.logf("feishu-bots: keyring setup warning: %v", serr)
		}
	}
	return nil
}

// Program wires the Service into Persona's official Go extension SDK.
func (s *Service) Program() ext.Program {
	return ext.Program{
		ID:       ExtensionID,
		Version:  s.version,
		Manifest: s.manifest,
		Init:     s.init,
		Namespaces: map[string]ext.Handler{
			ext.MCPToolsNamespace: s.handleMCPTools,
		},
		UI: map[string]ext.Page{
			ExtensionID: {
				Render: s.renderUI,
				Action: s.actionUI,
			},
		},
		Schedules: map[string]ext.ScheduleRunner{
			"meeting-auto-join": s.runMeetingSchedule,
		},
		HTTP: s.httpHandler(),
	}
}

func (s *Service) init(ctx context.Context, in *ext.Init, extHub *ext.Hub) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var dataDir, fallbackKey, hubURL, hubToken string
	if in != nil {
		dataDir = in.Info().DataDir
		if in.Secrets != nil {
			fallbackKey = in.Secrets[store.SecretKeyName]
		}
		hubURL, hubToken = in.Hub.URL, in.Hub.Token
	}
	if strings.TrimSpace(dataDir) == "" {
		dataDir = ext.Env().Data
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("feishu-bots: missing extension data directory")
	}
	st, err := store.Open(dataDir)
	if err != nil {
		return nil, err
	}

	if fallbackKey == "" {
		fallbackKey = ext.Env().Secrets[store.SecretKeyName]
	}
	if fallbackKey != "" {
		if kr, kerr := store.NewKeyRing(fallbackKey); kerr == nil {
			if serr := st.SetKeyRing(kr); serr != nil {
				s.logf("feishu-bots: keyring setup warning: %v", serr)
			}
		} else {
			s.logf("feishu-bots: invalid bot_secrets_key: %v", kerr)
		}
	} else if st.HasSealedSecrets() && extHub != nil {
		if kr, kerr := store.EnsureKeyRing(ctx, hubSecretAdapter{secrets: extHub.Secrets()}, ""); kerr == nil && kr != nil {
			if serr := st.SetKeyRing(kr); serr != nil {
				s.logf("feishu-bots: keyring setup warning: %v", serr)
			}
		}
	}

	if hubURL == "" || hubToken == "" {
		env := ext.Env()
		if hubURL == "" {
			hubURL = env.HubURL
		}
		if hubToken == "" {
			hubToken = env.HubToken
		}
	}
	hc := hub.New(hubURL, hubToken)

	runCtx, runCancel := context.WithCancel(ctx)
	mgr := meeting.NewManager(st, hc, s.logf)
	mgr.SetShutdownContext(runCtx)
	mgr.SetCalendarTokenRefresher(s.refreshBotCalendarToken)

	s.mu.Lock()
	if s.runCancel != nil {
		s.runCancel()
	}
	for id, r := range s.runners {
		if r != nil && r.cancel != nil {
			r.cancel()
		}
		delete(s.runners, id)
	}
	for id, h := range s.regPollers {
		if h != nil && h.cancel != nil {
			h.cancel()
		}
		delete(s.regPollers, id)
	}
	for id, h := range s.calAuthPollers {
		if h != nil && h.cancel != nil {
			h.cancel()
		}
		delete(s.calAuthPollers, id)
	}
	s.ctx = runCtx
	s.runCancel = runCancel
	s.extHub = extHub
	s.store = st
	s.hub = hc
	s.meeting = mgr
	s.mu.Unlock()

	s.syncAllRunners()
	go mgr.RecoverActiveMeetings(runCtx, st.ListBots(), s.clientFor)
	s.resumePendingRegistrations()
	s.resumePendingCalendarAuths()
	go s.dynamicJoinPollLoop(runCtx)

	return nil, nil
}

func (s *Service) syncAllRunners() {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return
	}
	bots := st.ListBots()
	want := map[string]store.BotConfig{}
	for _, b := range bots {
		if b.Enabled && b.AppID != "" && b.AppSecret != "" && !store.IsSealed(b.AppSecret) && st.BotSecretError(b.ID) == "" {
			want[b.ID] = b
		}
	}

	s.mu.Lock()
	if s.store != st {
		s.mu.Unlock()
		return
	}
	mgr := s.meeting
	var stoppedBotIDs []string
	for id, r := range s.runners {
		next, ok := want[id]
		if !ok || r.appID != next.AppID || r.appSecret != next.AppSecret || r.domain != next.Domain {
			r.cancel()
			delete(s.runners, id)
			stoppedBotIDs = append(stoppedBotIDs, id)
		} else {
			r.setConfig(next)
		}
	}
	if s.ctx != nil {
		for id, cfg := range want {
			if _, exists := s.runners[id]; exists {
				continue
			}
			s.startRunnerLocked(cfg)
		}
	}
	s.mu.Unlock()
	for _, id := range stoppedBotIDs {
		if mgr != nil {
			mgr.StopBot(id)
		}
	}
}

func (s *Service) startRunnerLocked(cfg store.BotConfig) {
	rctx, cancel := context.WithCancel(s.ctx)
	fn := s.clientFactory
	var client *feishu.Client
	if fn != nil {
		client = fn(cfg.AppID, cfg.AppSecret, cfg.Domain)
	} else {
		client = feishu.NewClient(cfg.AppID, cfg.AppSecret, cfg.Domain)
	}
	runner := &botRunner{
		botID:     cfg.ID,
		appID:     cfg.AppID,
		appSecret: cfg.AppSecret,
		domain:    cfg.Domain,
		cfg:       cfg,
		client:    client,
		ctx:       rctx,
		cancel:    cancel,
		chatCache: map[string]cachedChat{},
	}
	runner.conn = feishu.NewConn(client, func(ctx context.Context, payload []byte) (any, error) {
		return s.onFeishuPayload(ctx, runner, payload)
	}, s.logf)
	s.runners[cfg.ID] = runner
	mgr := s.meeting

	go func() {
		infoCtx, infoCancel := context.WithTimeout(rctx, 10*time.Second)
		if info, err := client.BotInfo(infoCtx); err == nil {
			runner.chatMu.Lock()
			runner.info = info
			runner.chatMu.Unlock()
			if mgr != nil {
				mgr.SetBotIdentity(cfg.ID, info.OpenID, info.AppName)
			}
		}
		infoCancel()
		runner.conn.Run(rctx)
	}()
}

func (s *Service) stopBotMeetings(botID string) {
	_, _, mgr := s.snapshotDeps()
	if mgr != nil {
		mgr.StopBot(botID)
	}
}

func (s *Service) currentRunner(botID string) *botRunner {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runners[botID]
}

func (s *Service) clientFor(bot store.BotConfig) *feishu.Client {
	if r := s.currentRunner(bot.ID); r != nil &&
		strings.TrimSpace(r.appID) == strings.TrimSpace(bot.AppID) &&
		strings.TrimSpace(r.appSecret) == strings.TrimSpace(bot.AppSecret) &&
		strings.TrimSpace(r.domain) == strings.TrimSpace(bot.Domain) {
		return r.client
	}
	if bot.AppID == "" || bot.AppSecret == "" || store.IsSealed(bot.AppSecret) {
		return nil
	}
	st, _, _ := s.snapshotDeps()
	if st != nil && st.BotSecretError(bot.ID) != "" {
		return nil
	}
	return s.newFeishuClient(bot.AppID, bot.AppSecret, bot.Domain)
}

const (
	dedupeTTL  = 15 * time.Minute
	maxSeenMsg = 2000
)

func (s *Service) dedupe(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowLocked()
	if t, ok := s.seenMsg[key]; ok {
		if now.Sub(t) < dedupeTTL {
			return false
		}
		delete(s.seenMsg, key)
	}
	if len(s.seenMsg) >= maxSeenMsg {
		cutoff := now.Add(-dedupeTTL)
		for k, t := range s.seenMsg {
			if !t.After(cutoff) {
				delete(s.seenMsg, k)
			}
		}
		if len(s.seenMsg) >= maxSeenMsg {
			type seenItem struct {
				k string
				t time.Time
			}
			all := make([]seenItem, 0, len(s.seenMsg))
			for k, t := range s.seenMsg {
				all = append(all, seenItem{k: k, t: t})
			}
			sort.Slice(all, func(i, j int) bool {
				if all[i].t.Equal(all[j].t) {
					return all[i].k < all[j].k
				}
				return all[i].t.Before(all[j].t)
			})
			target := maxSeenMsg - maxSeenMsg/10
			for _, item := range all[:len(all)-target] {
				delete(s.seenMsg, item.k)
			}
		}
	}
	s.seenMsg[key] = now
	return true
}

func (s *Service) onFeishuPayload(ctx context.Context, runner *botRunner, payload []byte) (any, error) {
	var env feishu.EventEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return nil, err
	}
	botID := runner.id()
	expectedAppID := runner.appIDValue()
	if hdrAppID := strings.TrimSpace(env.Header.AppID); hdrAppID != "" && expectedAppID != "" && hdrAppID != expectedAppID {
		s.logf("feishu-bots [%s]: ignoring event %s for mismatched app_id %q (expected %q)", botID, env.Header.EventType, hdrAppID, expectedAppID)
		return nil, nil
	}
	st, _, mgr := s.snapshotDeps()
	switch env.Header.EventType {
	case "im.message.receive_v1":
		var ev feishu.MessageEvent
		if err := json.Unmarshal(env.Event, &ev); err != nil {
			return nil, err
		}
		if ev.Message.MessageID == "" || !s.dedupe(botID+":msg:"+ev.Message.MessageID) {
			return nil, nil
		}
		go s.handleMessageEvent(runner, ev)
		return nil, nil

	case "im.chat.member.bot.added_v1":
		var ev feishu.BotAddedEvent
		if err := json.Unmarshal(env.Event, &ev); err != nil {
			return nil, err
		}
		if ev.ChatID != "" && s.dedupe(botID+":join:"+ev.ChatID) {
			go s.handleBotAdded(runner, ev.ChatID)
		}
		return nil, nil

	case "vc.bot.meeting_invited_v1":
		ev, err := feishu.ParseMeetingInvitedEvent(env.Event)
		if err != nil {
			if st != nil {
				_ = st.SaveMeeting(store.MeetingRecord{
					ID:       store.NewID("mt"),
					BotID:    botID,
					Status:   "failed",
					JoinedAt: time.Now().UTC(),
					EndedAt:  time.Now().UTC(),
					Error:    "parse invite error: " + err.Error(),
				})
			}
			return nil, err
		}
		dedupeKey := strings.TrimSpace(ev.CallID)
		if dedupeKey == "" {
			dedupeKey = strings.TrimSpace(env.Header.EventID)
		}
		if dedupeKey == "" {
			dedupeKey = strings.TrimSpace(ev.MeetingNo)
		}
		if dedupeKey == "" {
			dedupeKey = strings.TrimSpace(ev.MeetingID)
		}
		if dedupeKey != "" && mgr != nil && s.dedupe(botID+":mt:"+dedupeKey) {
			go func() {
				var cfg store.BotConfig
				var ok bool
				if st != nil {
					cfg, ok = st.GetBot(botID)
				}
				if !ok {
					cfg = runner.config()
				}
				jctx, cancel := context.WithTimeout(runner.baseContext(), 20*time.Second)
				defer cancel()
				if _, err := mgr.JoinByInvite(jctx, cfg, runner.client, ev); err != nil {
					s.logf("feishu-bots [%s]: meeting invite error: %v", cfg.ID, err)
				}
			}()
		}
		return nil, nil

	case "vc.bot.meeting_ended_v1":
		if ev, err := feishu.ParseMeetingEndedEvent(env.Event); err == nil && mgr != nil {
			if ev.MeetingID != "" {
				mgr.OnMeetingEnded(ev.MeetingID)
			}
			if ev.MeetingNo != "" {
				mgr.OnMeetingEnded(ev.MeetingNo)
			}
		}
		return nil, nil

	case "vc.bot.meeting_activity_v1":
		evs, err := feishu.ParseMeetingActivityEvents(env.Header.EventID, env.Event)
		if err != nil {
			s.logf("feishu-bots [%s]: parse vc.bot.meeting_activity_v1 (event_id=%s) failed: %v", botID, env.Header.EventID, err)
			return nil, err
		}
		if len(evs) > 0 && mgr != nil {
			runner.chatMu.Lock()
			botOpenID := runner.info.OpenID
			botAppName := runner.info.AppName
			runner.chatMu.Unlock()
			events := append([]feishu.MeetingActivityEvent(nil), evs...)
			go func() {
				for _, ev := range events {
					if ev.MeetingID == "" {
						continue
					}
					mgr.OnMeetingActivity(botID, botOpenID, botAppName, ev)
				}
			}()
		}
		return nil, nil

	case "card.action.trigger":
		var ev feishu.CardActionEvent
		if err := json.Unmarshal(env.Event, &ev); err != nil {
			return nil, err
		}
		return s.handleCardAction(ctx, runner, ev), nil
	}
	return nil, nil
}

func (s *Service) getChatInfo(ctx context.Context, runner *botRunner, chatID string) feishu.ChatInfo {
	runner.chatMu.Lock()
	if c, ok := runner.chatCache[chatID]; ok && time.Since(c.at) < 10*time.Minute {
		runner.chatMu.Unlock()
		return c.info
	}
	runner.chatMu.Unlock()

	info, err := runner.client.GetChat(ctx, chatID)
	if err != nil {
		return feishu.ChatInfo{ChatID: chatID}
	}
	runner.chatMu.Lock()
	runner.chatCache[chatID] = cachedChat{info: info, at: time.Now()}
	runner.chatMu.Unlock()
	return info
}

func (s *Service) handleMessageEvent(runner *botRunner, ev feishu.MessageEvent) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return
	}
	cfg, ok := st.GetBot(runner.id())
	if !ok || !cfg.Enabled {
		return
	}
	senderOpenID := ev.Sender.SenderID.OpenID
	isBotSender := strings.ToLower(ev.Sender.SenderType) == "app" || strings.ToLower(ev.Sender.SenderType) == "bot"
	rawText := feishu.ExtractMessageText(ev.Message.MessageType, ev.Message.Content)

	runner.chatMu.Lock()
	botOpenID := runner.info.OpenID
	runner.chatMu.Unlock()

	mentionedBot := false
	var mentionKeys []string
	for _, m := range ev.Message.Mentions {
		mentionKeys = append(mentionKeys, m.Key)
		if botOpenID != "" && m.ID.OpenID == botOpenID {
			mentionedBot = true
		}
	}
	text := feishu.StripMentionKeys(rawText, mentionKeys)
	if text == "" {
		text = rawText
	}

	isDM := ev.Message.ChatType == "p2p"
	isOwner := cfg.OwnerOpenID == "" || senderOpenID == cfg.OwnerOpenID

	// Slash commands (always owner-only).
	if isOwner && (isDM || mentionedBot) && strings.HasPrefix(text, "/") {
		if s.handleSlashCommand(cfg, runner, ev, text) {
			return
		}
	}

	// Direct message or explicit @mention -> passive interactive response.
	if isDM || mentionedBot {
		if isBotSender {
			return
		}
		if !isOwner {
			if !s.authorizeNonOwner(cfg, runner, ev, text) {
				return
			}
		}
		s.runInteractiveTurn(cfg, runner, ev, text)
		return
	}

	// Unmentioned group message -> proactive L1/L2/L2.5/L3 rule engine.
	ctx, cancel := context.WithTimeout(runner.baseContext(), 15*time.Second)
	chat := s.getChatInfo(ctx, runner, ev.Message.ChatID)
	cancel()
	mr := proactive.MatchRule(cfg, chat, text, isBotSender, false)
	if !mr.Matched {
		return
	}
	release, admitted := s.tracker.TryStart(cfg.ID, chat.ChatID, mr.Rule.ID, mr.Mode, text, mr.Rule.EffectiveCooldown(), false)
	if !admitted {
		return
	}
	s.runProactiveTurn(cfg, runner, chat, ev.Message.MessageID, ev.Message.ThreadID, ev.Message.RootID, text, mr, release)
}

func (s *Service) handleBotAdded(runner *botRunner, chatID string) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return
	}
	cfg, ok := st.GetBot(runner.id())
	if !ok || !cfg.Enabled {
		return
	}
	ctx, cancel := context.WithTimeout(runner.baseContext(), 20*time.Second)
	chat := s.getChatInfo(ctx, runner, chatID)
	msgs, _ := runner.client.ListChatMessages(ctx, chatID, 15)
	cancel()

	mr := proactive.MatchRule(cfg, chat, "", false, true)
	if !mr.Matched {
		return
	}
	release, admitted := s.tracker.TryStart(cfg.ID, chat.ChatID, mr.Rule.ID, mr.Mode, "", mr.Rule.EffectiveCooldown(), true)
	if !admitted {
		return
	}

	var lines []string
	var anchorMsgID, anchorThreadID, anchorRootID string
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		t := feishu.ExtractMessageText(m.MsgType, m.Body.Content)
		if t != "" {
			lines = append(lines, t)
			if anchorMsgID == "" {
				anchorMsgID = m.MessageID
				anchorThreadID = m.ThreadID
				anchorRootID = m.RootID
			}
		}
	}
	contextText := strings.Join(lines, "\n")
	if contextText == "" {
		contextText = "(Bot joined group: " + chat.Name + ")"
	}
	s.runProactiveTurn(cfg, runner, chat, anchorMsgID, anchorThreadID, anchorRootID, contextText, mr, release)
}

func (s *Service) dynamicJoinPollLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		s.pollDynamicJoins(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) pollDynamicJoins(ctx context.Context) {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return
	}
	for _, cfg := range st.ListBots() {
		if !cfg.Enabled {
			continue
		}
		hasJoinRule := false
		for _, r := range cfg.Rules {
			if r.Enabled && r.TriggerOnJoin {
				hasJoinRule = true
				break
			}
		}
		if !hasJoinRule {
			continue
		}
		runner := s.currentRunner(cfg.ID)
		if runner == nil {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		chats, _, err := runner.client.ListChats(pctx, "")
		cancel()
		if err != nil {
			continue
		}
		ids := make([]string, 0, len(chats))
		for _, c := range chats {
			ids = append(ids, c.ChatID)
		}
		newly, _, err := st.MarkChatsSeen(cfg.ID, ids)
		if err != nil {
			continue
		}
		for _, cid := range newly {
			if s.dedupe(cfg.ID + ":join:" + cid) {
				go s.handleBotAdded(runner, cid)
			}
		}
	}
}

func (s *Service) handleSlashCommand(cfg store.BotConfig, runner *botRunner, ev feishu.MessageEvent, text string) bool {
	st, hc, _ := s.snapshotDeps()
	if st == nil {
		return false
	}
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return false
	}
	cmd := strings.ToLower(fields[0])
	routeKey := routeKeyFor(cfg.RouteMode, ev.Message.ChatID, ev.Message.ThreadID, ev.Message.RootID, ev.Message.MessageID)
	ctx, cancel := context.WithTimeout(runner.baseContext(), 15*time.Second)
	defer cancel()

	switch cmd {
	case "/clear", "/new":
		_ = st.DeleteSession(cfg.ID, routeKey)
		_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "text", feishu.TextContent("已清空当前机器人会话上下文，下一条消息将开启新的独立对话（不进入主对话）。"), ev.Message.ThreadID != "", "")
		return true
	case "/stop", "/abort":
		if sess, ok := st.GetSession(cfg.ID, routeKey); ok && hc != nil {
			_ = hc.Interrupt(ctx, hub.SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID})
			_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "text", feishu.TextContent("已发送中断信号。"), ev.Message.ThreadID != "", "")
		} else {
			_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "text", feishu.TextContent("当前没有运行中的会话。"), ev.Message.ThreadID != "", "")
		}
		return true
	case "/status":
		stConn := runner.conn.State()
		summary := fmt.Sprintf("Bot: %s (%s)\n路由模式: %s（独立非主对话）\n放行模式: %s\n规则数: %d | 默认L1预研: %v\n自动入会: %v | 接收邀请: %v | 会中问答: %v\n长连接: %v",
			cfg.Name, cfg.ID, cfg.RouteMode, cfg.PermitMode, len(cfg.Rules), cfg.DefaultShadow, cfg.Meeting.AutoJoin, cfg.Meeting.AcceptInvites, cfg.Meeting.QAEnabled, stConn.Connected)
		_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "text", feishu.TextContent(summary), ev.Message.ThreadID != "", "")
		return true
	case "/permit":
		if len(fields) >= 2 {
			switch strings.ToLower(fields[1]) {
			case "allow_chat":
				_ = st.GrantPermit(cfg.ID, ev.Message.ChatID, "")
				_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "text", feishu.TextContent("已对本群永久放行非 Owner 成员 @ 本机器人。"), ev.Message.ThreadID != "", "")
				return true
			}
		}
		return false
	}
	return false
}

func (s *Service) authorizeNonOwner(cfg store.BotConfig, runner *botRunner, ev feishu.MessageEvent, text string) bool {
	st, _, _ := s.snapshotDeps()
	switch cfg.PermitMode {
	case store.PermitAllowAll:
		return true
	case store.PermitOwnerOnly:
		return false
	default: // PermitAskOwner
		if st == nil {
			return false
		}
		if st.IsPermitted(cfg.ID, ev.Message.ChatID, ev.Sender.SenderID.OpenID) {
			return true
		}
		if cfg.OwnerOpenID == "" {
			return false
		}
		pm, err := st.SavePendingPermit(store.PendingPermit{
			BotID:        cfg.ID,
			ChatID:       ev.Message.ChatID,
			ThreadID:     ev.Message.ThreadID,
			RootID:       ev.Message.RootID,
			MessageID:    ev.Message.MessageID,
			SenderOpenID: ev.Sender.SenderID.OpenID,
			Text:         text,
		})
		if err != nil {
			return false
		}
		card := feishu.BuildMarkdownCard(
			"群成员请求授权 · "+cfg.Name,
			"orange",
			fmt.Sprintf("**发送者**：`%s`\n**群 ID**：`%s`\n**消息内容**：\n> %s", pm.SenderOpenID, pm.ChatID, clipText(pm.Text, 400)),
			feishu.CardButton{Text: "本次允许", Type: "primary", Value: map[string]string{"action": "permit_once", "id": pm.ID}},
			feishu.CardButton{Text: "永远允许此人", Type: "default", Value: map[string]string{"action": "permit_user", "id": pm.ID}},
			feishu.CardButton{Text: "本群永久放行", Type: "default", Value: map[string]string{"action": "permit_chat", "id": pm.ID}},
			feishu.CardButton{Text: "拒绝", Type: "danger", Value: map[string]string{"action": "permit_deny", "id": pm.ID}},
		)
		ctx, cancel := context.WithTimeout(runner.baseContext(), 10*time.Second)
		_, _ = runner.client.SendMessage(ctx, "open_id", cfg.OwnerOpenID, "interactive", card, "pm-"+pm.ID)
		cancel()
		return false
	}
}

func (s *Service) runInteractiveTurn(cfg store.BotConfig, runner *botRunner, ev feishu.MessageEvent, text string) {
	ctx, cancel := context.WithTimeout(runner.baseContext(), 6*time.Minute)
	defer cancel()

	reactionID, _ := runner.client.AddReaction(ctx, ev.Message.MessageID, "OnIt")
	defer func() {
		if reactionID != "" {
			dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = runner.client.DeleteReaction(dctx, ev.Message.MessageID, reactionID)
			dcancel()
		}
	}()

	// Recall any L1 shadow briefs cached for this chat / thread / quoted message.
	st, _, _ := s.snapshotDeps()
	var briefs []store.ShadowBrief
	if st != nil {
		briefs = st.RecallShadowBriefs(cfg.ID, ev.Message.ChatID, ev.Message.ThreadID, ev.Message.ParentID, ev.Message.RootID, time.Now())
	}

	routeKey := routeKeyFor(cfg.RouteMode, ev.Message.ChatID, ev.Message.ThreadID, ev.Message.RootID, ev.Message.MessageID)
	prompt := buildBotPrompt(cfg, text, "", briefs, "")

	var progressMsgID string
	inThread := ev.Message.ThreadID != ""
	answer, err := s.executeConversationTurn(ctx, cfg, routeKey, prompt, ev.Message.MessageID, func(elapsed time.Duration) {
		card := feishu.BuildMarkdownCard(cfg.Name+" · 排查中", "blue", fmt.Sprintf("正在处理中（已耗时 %ds），完成后将在此更新结果。", int(elapsed.Seconds())))
		if mid, rerr := runner.client.ReplyMessage(ctx, ev.Message.MessageID, "interactive", card, inThread, "prog-"+ev.Message.MessageID); rerr == nil {
			progressMsgID = mid
		}
	})
	if err != nil {
		errMsg := proactive.SanitizeOutbound(err.Error())
		errCard := feishu.BuildMarkdownCard(cfg.Name+" · 处理失败", "red", "执行失败："+clipText(errMsg, 800))
		if progressMsgID != "" {
			_ = runner.client.UpdateCard(ctx, progressMsgID, errCard)
		} else {
			_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "interactive", errCard, inThread, "err-"+ev.Message.MessageID)
		}
		return
	}

	if ev.Message.ChatType != "p2p" {
		answer = proactive.SanitizeOutbound(answer)
	}
	card := feishu.BuildMarkdownCard(cfg.Name, "blue", answer)
	if progressMsgID != "" {
		_ = runner.client.UpdateCard(ctx, progressMsgID, card)
	} else {
		_, _ = runner.client.ReplyMessage(ctx, ev.Message.MessageID, "interactive", card, inThread, "ans-"+ev.Message.MessageID)
	}
	_, _ = runner.client.AddReaction(ctx, ev.Message.MessageID, "DONE")
}

func (s *Service) runProactiveTurn(cfg store.BotConfig, runner *botRunner, chat feishu.ChatInfo, msgID, threadID, rootID, text string, mr proactive.MatchResult, release func(bool)) {
	replied := false
	defer func() { release(replied) }()

	ctx, cancel := context.WithTimeout(runner.baseContext(), 4*time.Minute)
	defer cancel()

	var modeInstruction string
	switch mr.Mode {
	case store.ModeShadow:
		modeInstruction = "L1 SILENT SHADOW RESEARCH: Investigate silently and return a concise structured brief (root cause hypothesis, verified evidence, next check). Do not address the group directly."
	case store.ModeConfirm:
		modeInstruction = "L2 DRAFT FOR OWNER CONFIRMATION: Investigate silently and write a concise, ready-to-post group reply. Never expose secrets or local filesystem paths."
	case store.ModeTriage:
		modeInstruction = "L2.5 SMART TRIAGE: Investigate silently. If this is noise, casual chatter, already handled, or you have no actionable verified insight, output strictly `NO_REPLY`. Otherwise output a concise, high-signal conclusion card body."
	default:
		modeInstruction = "L3 AUTO REPLY: Answer concisely and accurately based on verified evidence."
	}
	if strings.TrimSpace(mr.Rule.Prompt) != "" {
		modeInstruction += "\nRule Instructions: " + strings.TrimSpace(mr.Rule.Prompt)
	}

	prompt := buildBotPrompt(cfg, text, modeInstruction, nil, chat.Name)
	routeKey := fmt.Sprintf("proactive:%s:%s:%s", mr.Mode, chat.ChatID, firstNonEmpty(threadID, rootID, msgID))

	answer, err := s.executeConversationTurn(ctx, cfg, routeKey, prompt, msgID, nil)
	if err != nil {
		s.logf("feishu-bots [%s]: proactive (%s) failed: %s", cfg.ID, mr.Mode, proactive.SanitizeOutbound(err.Error()))
		return
	}
	sanitized := proactive.SanitizeOutbound(answer)

	// Always cache L1/L2 conclusions for subsequent 3-layer @mention recall.
	st, _, _ := s.snapshotDeps()
	if st != nil && (mr.Mode == store.ModeShadow || mr.Mode == store.ModeConfirm) {
		_ = st.AddShadowBrief(store.ShadowBrief{
			BotID:           cfg.ID,
			ChatID:          chat.ChatID,
			ThreadID:        threadID,
			SourceMessageID: msgID,
			RootMessageID:   rootID,
			RuleID:          mr.Rule.ID,
			SourceSnippet:   clipText(text, 200),
			Analysis:        clipText(sanitized, 2000),
		})
	}

	switch mr.Mode {
	case store.ModeShadow:
		// Zero group disturbance.
		return

	case store.ModeConfirm:
		if st == nil || cfg.OwnerOpenID == "" || proactive.IsNoReply(sanitized) {
			return
		}
		replyInThread := threadID != "" || chat.ChatMode == "topic"
		cf, err := st.SaveConfirm(store.PendingConfirm{
			BotID:           cfg.ID,
			ChatID:          chat.ChatID,
			ThreadID:        threadID,
			SourceMessageID: msgID,
			ReplyInThread:   replyInThread,
			Title:           cfg.Name + " · 群回复确认",
			Draft:           sanitized,
		})
		if err != nil {
			return
		}
		card := feishu.BuildMarkdownCard(
			fmt.Sprintf("L2 外发确认 · %s (%s)", cfg.Name, firstNonEmpty(chat.Name, chat.ChatID)),
			"orange",
			sanitized,
			feishu.CardButton{Text: "发送到原群", Type: "primary", Value: map[string]string{"action": "confirm_send", "id": cf.ID}},
			feishu.CardButton{Text: "忽略", Type: "default", Value: map[string]string{"action": "confirm_dismiss", "id": cf.ID}},
		)
		_, _ = runner.client.SendMessage(ctx, "open_id", cfg.OwnerOpenID, "interactive", card, "cf-"+cf.ID)
		replied = true

	case store.ModeTriage:
		if proactive.IsNoReply(sanitized) {
			return
		}
		// Match self-agent fix(161d2c7): in normal groups, quote-reply into main chat stream unless already in a thread or topic group.
		replyInThread := threadID != "" || chat.ChatMode == "topic"
		card := feishu.BuildMarkdownCard(cfg.Name+" · 智能分诊", "blue", sanitized)
		if msgID != "" {
			_, err = runner.client.ReplyMessage(ctx, msgID, "interactive", card, replyInThread, "tri-"+msgID)
		} else {
			_, err = runner.client.SendMessage(ctx, "chat_id", chat.ChatID, "interactive", card, "tri-"+store.NewID("j"))
		}
		if err == nil {
			replied = true
		}

	case store.ModeReply:
		if proactive.IsNoReply(sanitized) {
			return
		}
		replyInThread := threadID != "" || chat.ChatMode == "topic"
		card := feishu.BuildMarkdownCard(cfg.Name, "blue", sanitized)
		if msgID != "" {
			_, err = runner.client.ReplyMessage(ctx, msgID, "interactive", card, replyInThread, "rep-"+msgID)
		} else {
			_, err = runner.client.SendMessage(ctx, "chat_id", chat.ChatID, "interactive", card, "rep-"+store.NewID("j"))
		}
		if err == nil {
			replied = true
		}
	}
}

func (s *Service) handleCardAction(ctx context.Context, runner *botRunner, ev feishu.CardActionEvent) any {
	st, _, _ := s.snapshotDeps()
	if st == nil {
		return toastResp("扩展尚未初始化")
	}
	cfg, ok := st.GetBot(runner.id())
	if !ok {
		return toastResp("机器人配置不存在")
	}
	ownerOpenID := strings.TrimSpace(cfg.OwnerOpenID)
	operatorOpenID := strings.TrimSpace(ev.Operator.OpenID)
	if ownerOpenID == "" || operatorOpenID == "" || operatorOpenID != ownerOpenID {
		return toastResp("仅机器人 Owner 可操作此卡片")
	}
	act := ev.Action.Value["action"]
	id := ev.Action.Value["id"]

	switch act {
	case "confirm_send":
		cf, ok, _ := st.ClaimConfirmForBot(cfg.ID, id, "sent")
		if !ok {
			return toastResp("该确认草稿已处理")
		}
		go func() {
			sctx, cancel := context.WithTimeout(runner.baseContext(), 15*time.Second)
			defer cancel()
			card := feishu.BuildMarkdownCard(cfg.Name, "blue", cf.Draft)
			if cf.SourceMessageID != "" {
				_, _ = runner.client.ReplyMessage(sctx, cf.SourceMessageID, "interactive", card, cf.ReplyInThread, "cf-out-"+cf.ID)
			} else {
				_, _ = runner.client.SendMessage(sctx, "chat_id", cf.ChatID, "interactive", card, "cf-out-"+cf.ID)
			}
			if ev.Context.OpenMessageID != "" {
				done := feishu.BuildMarkdownCard("已发送到原群 · "+cfg.Name, "green", cf.Draft)
				_ = runner.client.UpdateCard(sctx, ev.Context.OpenMessageID, done)
			}
		}()
		return toastResp("正在发送到原群…")

	case "confirm_dismiss":
		cf, ok, _ := st.ClaimConfirmForBot(cfg.ID, id, "dismissed")
		if !ok {
			return toastResp("该确认草稿已处理")
		}
		if ev.Context.OpenMessageID != "" {
			go func() {
				sctx, cancel := context.WithTimeout(runner.baseContext(), 10*time.Second)
				defer cancel()
				done := feishu.BuildMarkdownCard("已忽略 · "+cfg.Name, "grey", cf.Draft)
				_ = runner.client.UpdateCard(sctx, ev.Context.OpenMessageID, done)
			}()
		}
		return toastResp("已忽略")

	case "permit_once", "permit_user", "permit_chat":
		pm, ok, _ := st.ClaimPendingPermitForBot(cfg.ID, id, "allowed")
		if !ok {
			return toastResp("该授权请求已处理")
		}
		if act == "permit_user" {
			_ = st.GrantPermit(cfg.ID, "", pm.SenderOpenID)
		} else if act == "permit_chat" {
			_ = st.GrantPermit(cfg.ID, pm.ChatID, "")
		}
		go func() {
			var replay feishu.MessageEvent
			replay.Sender.SenderID.OpenID = pm.SenderOpenID
			replay.Sender.SenderType = "user"
			replay.Message.MessageID = pm.MessageID
			replay.Message.ChatID = pm.ChatID
			replay.Message.ThreadID = pm.ThreadID
			replay.Message.RootID = pm.RootID
			replay.Message.ChatType = "group"
			s.runInteractiveTurn(cfg, runner, replay, pm.Text)
		}()
		return toastResp("已放行，正在处理原消息…")

	case "permit_deny":
		_, ok, _ := st.ClaimPendingPermitForBot(cfg.ID, id, "denied")
		if !ok {
			return toastResp("该授权请求已处理")
		}
		return toastResp("已拒绝")
	}
	return toastResp("未知操作")
}

func toastResp(msg string) map[string]any {
	return map[string]any{
		"toast": map[string]string{
			"type":    "info",
			"content": msg,
		},
	}
}

func (s *Service) executeConversationTurn(ctx context.Context, cfg store.BotConfig, routeKey, prompt, msgID string, onProgress func(time.Duration)) (string, error) {
	st, hc, _ := s.snapshotDeps()
	if hc == nil || !hc.Ready() {
		return "", errors.New("persona hub API token unavailable (grant assistant.ask, agents.read, agents.control)")
	}
	clientMsgID := ""
	if msgID != "" {
		clientMsgID = "feishubots-" + cfg.ID + "-" + msgID
	}

	if cfg.RouteMode != store.RouteNewEach && st != nil {
		if existing, ok := st.GetSession(cfg.ID, routeKey); ok && existing.SessionID != "" {
			ref := hub.SessionRef{MachineID: existing.MachineID, SessionID: existing.SessionID}
			sendClientMsgID := clientMsgID
			if sendClientMsgID == "" {
				sendClientMsgID = "feishubots-" + cfg.ID + "-" + store.NewID("m")
			}
			if err := hc.SendMessage(ctx, ref, prompt, sendClientMsgID); err == nil {
				_ = st.SaveSession(existing)
				return hc.WaitForAnswer(ctx, ref, sendClientMsgID, 2*time.Second, onProgress)
			}
			// Fall through to open a fresh isolated conversation if the old session expired.
		}
	}

	ref, err := hc.StartConversation(ctx, hub.StartRequest{
		Prompt:    prompt,
		Space:     cfg.Space,
		Launcher:  cfg.Launcher,
		MachineID: cfg.MachineID,
	})
	if err != nil {
		return "", err
	}
	if cfg.RouteMode != store.RouteNewEach && st != nil {
		_ = st.SaveSession(store.SessionBinding{
			BotID:     cfg.ID,
			RouteKey:  routeKey,
			MachineID: ref.MachineID,
			SessionID: ref.SessionID,
		})
	}
	return hc.WaitForAnswer(ctx, ref, "", 2*time.Second, onProgress)
}

func buildBotPrompt(cfg store.BotConfig, userText, modeInstruction string, briefs []store.ShadowBrief, chatName string) string {
	var sb strings.Builder
	sb.WriteString("<persona-context kind=\"instructions\" title=\"Feishu Bot: ")
	sb.WriteString(cfg.Name)
	sb.WriteString("\">\n")
	sb.WriteString("You are operating as the dedicated Feishu bot \"")
	sb.WriteString(cfg.Name)
	sb.WriteString("\" (bot_id=")
	sb.WriteString(cfg.ID)
	sb.WriteString(") in an isolated non-main conversation.\n")
	if chatName != "" {
		sb.WriteString("Feishu Group: ")
		sb.WriteString(chatName)
		sb.WriteString("\n")
	}
	if strings.TrimSpace(cfg.SystemPrompt) != "" {
		sb.WriteString("\n[Bot Dedicated System Prompt]\n")
		sb.WriteString(strings.TrimSpace(cfg.SystemPrompt))
		sb.WriteString("\n")
	}
	if modeInstruction != "" {
		sb.WriteString("\n[Mode Directives]\n")
		sb.WriteString(modeInstruction)
		sb.WriteString("\n")
	}
	if len(briefs) > 0 {
		sb.WriteString("\n<shadow-triage-cache>\n")
		sb.WriteString("Recent silent L1 background research cached for this chat:\n")
		for _, b := range briefs {
			sb.WriteString("- [")
			sb.WriteString(b.CreatedAt.Format(time.RFC3339))
			sb.WriteString("] ")
			sb.WriteString(b.Analysis)
			sb.WriteString("\n")
		}
		sb.WriteString("</shadow-triage-cache>\n")
	}
	sb.WriteString("</persona-context>\n\n")
	sb.WriteString(userText)
	return sb.String()
}

func routeKeyFor(mode, chatID, threadID, rootID, msgID string) string {
	switch mode {
	case store.RoutePerChat:
		return "chat:" + chatID
	case store.RouteNewEach:
		return "msg:" + msgID
	default:
		if threadID != "" {
			return "thread:" + chatID + ":" + threadID
		}
		if rootID != "" {
			return "root:" + chatID + ":" + rootID
		}
		return "chat:" + chatID
	}
}

func (s *Service) runMeetingSchedule(ctx context.Context, _ *ext.Hub, _ wire.ScheduleRunParams) (wire.ScheduleRunResult, error) {
	st, _, mgr := s.snapshotDeps()
	if st == nil || mgr == nil {
		return wire.ScheduleRunResult{}, nil
	}
	mgr.ScanAutoJoin(ctx, st.ListBots(), s.clientFor)
	return wire.ScheduleRunResult{}, nil
}

func clipText(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes]) + "…"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
