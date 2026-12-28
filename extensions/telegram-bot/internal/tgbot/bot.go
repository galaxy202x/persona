// Package tgbot implements a personal Telegram Bot API channel and connector.
// Only the single owner who pairs with the 6-digit code in a private chat can
// talk to Persona; groups and strangers are ignored or given a rate-limited notice.
package tgbot

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// ExtID is the extension manifest id; ID is the connector and channel contribution id.
	ExtID   = "telegram-bot"
	ID      = "telegrambot"
	Name    = "Telegram 机器人" // i18n-ignore: stable localized connector name
	MaxText = 4000
)

var (
	// Capabilities are the connector's capabilities: status and interactive login.
	Capabilities = []string{wire.ConnectorCapabilityStatus, wire.ConnectorCapabilityLogin}
	// Network is the host allowlist declared in the manifest.
	Network = []string{"api.telegram.org"}
)

// Item is the connector item declared in the manifest.
func Item() wire.ConnectorItem {
	return wire.ConnectorItem{ID: ID, Name: Name, Capabilities: Capabilities}
}

// Channel is the channel item declared in the manifest.
func Channel() wire.ChannelItem {
	return wire.ChannelItem{
		ID:          ID,
		Name:        Name,
		Kind:        "im",
		Connector:   ID,
		Bind:        "fields",
		Description: "在 Telegram 里私聊自己的 Bot：填 BotFather 令牌并用配对码绑定本人，消息进主对话，回答发回 Telegram", // i18n-ignore: matches manifest
		Capabilities: wire.ChannelCapabilities{
			ImagesIn:  true,
			ImagesOut: true,
			FilesIn:   true,
			Format:    "plain",
			MaxText:   MaxText,
			Asks:      "buttons",
			Push:      true,
			Typing:    true,
		},
	}
}

// Hub delivers owner messages (channel.receive) and button presses (channel.press) to Persona.
type Hub interface {
	Receive(ctx context.Context, m wire.ChannelMessage) error
	Press(ctx context.Context, p wire.ChannelPressParams) (wire.ChannelPressResult, error)
}

// Secrets loads, saves, and deletes the hub-encrypted connector secret.
type Secrets interface {
	Load(ctx context.Context) ([]byte, error)
	Save(ctx context.Context, data []byte) error
	Delete(ctx context.Context) error
}

// Options configures a Bot instance.
type Options struct {
	Hub  Hub
	Lang string
	// Buttons: the channel declares asks: buttons, so questions come with buttons and their presses are asked for.
	Buttons   bool
	BaseURL   string
	NewClient func(token, proxy string) (*Client, error)
	Now       func() time.Time
}

type credentials struct {
	Token       string `json:"token"`
	Proxy       string `json:"proxy,omitempty"`
	BotID       int64  `json:"bot_id,omitempty"`
	BotUsername string `json:"bot_username,omitempty"`
	OwnerID     int64  `json:"owner_id"`
	OwnerName   string `json:"owner_name,omitempty"`
	ChatID      int64  `json:"chat_id"`
}

type state struct {
	Creds  *credentials `json:"creds,omitempty"`
	Offset int64        `json:"offset,omitempty"`
	Seen   []int64      `json:"seen,omitempty"`
}

// Bot implements the Telegram Bot connector and channel.
type Bot struct {
	opt     Options
	secrets Secrets

	// Lock ordering: pendingPair.mu -> secretMu -> mu.
	secretMu   sync.Mutex
	mu         sync.Mutex
	st         state
	loaded     bool
	status     wire.ConnectorStatus
	client     *Client
	pair       *pendingPair
	wake       chan struct{}
	pollCancel context.CancelFunc
	pollID     uint64
	runCtx     context.Context
	sessionGen uint64
	typing     *typingLoop
	replied    map[int64]time.Time
	sendGen    uint64
}

var errCannotSend = errors.New("nowhere to send to yet")

// New constructs a Bot.
func New(opt Options, secrets Secrets) *Bot {
	if opt.BaseURL == "" {
		opt.BaseURL = DefaultBaseURL
	}
	if opt.NewClient == nil {
		base := opt.BaseURL
		opt.NewClient = func(token, proxy string) (*Client, error) {
			return NewClient(base, token, proxy)
		}
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	return &Bot{
		opt:     opt,
		secrets: secrets,
		wake:    make(chan struct{}, 1),
		replied: map[int64]time.Time{},
		status:  wire.ConnectorStatus{State: wire.ConnectorStateNotSignedIn, Error: t(langOf(opt.Lang), "bot.not_bound")},
	}
}

func (b *Bot) lang() string { return langOf(b.opt.Lang) }

// Status returns the connector's current status from memory.
func (b *Bot) Status(context.Context) wire.ConnectorStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

func (b *Bot) isLoaded() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.loaded
}

func sameCreds(a, b *credentials) bool {
	return a != nil && b != nil &&
		a.Token == b.Token &&
		a.ChatID == b.ChatID &&
		a.OwnerID == b.OwnerID
}

func (b *Bot) setStatusForSession(gen uint64, creds *credentials, s wire.ConnectorStatus) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sessionGen != gen || !sameCreds(b.st.Creds, creds) {
		return false
	}
	if s.LastEvent.IsZero() {
		s.LastEvent = b.status.LastEvent
	}
	b.status = s
	return true
}

func (b *Bot) setStatusIfUnbound(gen uint64, s wire.ConnectorStatus) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sessionGen != gen || (b.st.Creds != nil && b.st.Creds.Token != "" && b.st.Creds.ChatID != 0) {
		return false
	}
	if s.LastEvent.IsZero() {
		s.LastEvent = b.status.LastEvent
	}
	b.status = s
	return true
}

func (b *Bot) setStatusIfNotLoaded(s wire.ConnectorStatus) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.loaded {
		return
	}
	if s.LastEvent.IsZero() {
		s.LastEvent = b.status.LastEvent
	}
	b.status = s
}

func (b *Bot) kick() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

func (b *Bot) load(ctx context.Context) error {
	b.mu.Lock()
	if b.loaded {
		b.mu.Unlock()
		return nil
	}
	b.mu.Unlock()
	if b.secrets == nil {
		b.mu.Lock()
		b.loaded = true
		b.mu.Unlock()
		return nil
	}
	b.secretMu.Lock()
	defer b.secretMu.Unlock()
	b.mu.Lock()
	if b.loaded {
		b.mu.Unlock()
		return nil
	}
	b.mu.Unlock()
	data, err := b.secrets.Load(ctx)
	if err != nil {
		return err
	}
	var st state
	if len(data) > 0 {
		if err := json.Unmarshal(data, &st); err != nil {
			log.Printf("telegram-bot: saved state could not be decoded, starting fresh")
			st = state{}
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		b.st, b.loaded = st, true
	}
	return nil
}

func (b *Bot) persistState(ctx context.Context, gen uint64) error {
	if b.secrets == nil {
		return nil
	}
	b.secretMu.Lock()
	defer b.secretMu.Unlock()
	b.mu.Lock()
	if b.sessionGen != gen || b.st.Creds == nil {
		b.mu.Unlock()
		return nil
	}
	data, err := json.Marshal(b.st)
	b.mu.Unlock()
	if err != nil {
		return err
	}
	return b.secrets.Save(ctx, data)
}

func (b *Bot) cancelPollLocked() {
	if b.pollCancel != nil {
		b.pollCancel()
		b.pollCancel = nil
	}
}

func (b *Bot) isCurrentSession(gen uint64, creds *credentials) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sessionGen == gen && sameCreds(b.st.Creds, creds)
}

// kinds are the updates the bot asks for besides messages.
func (b *Bot) kinds() []string {
	if b.opt.Buttons {
		return []string{"callback_query"}
	}
	return nil
}

// Run polls Telegram updates whenever a bound bot token is present.
func (b *Bot) Run(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	b.mu.Lock()
	b.runCtx = ctx
	b.mu.Unlock()
	defer b.stopTyping()

	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if !b.isLoaded() {
			if err := b.load(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				b.setStatusIfNotLoaded(wire.ConnectorStatus{
					State: wire.ConnectorStateError,
					Error: t(b.lang(), "bot.cannot_load", "error", err.Error()),
				})
				if !sleep(ctx, b.wake, backoff) {
					return
				}
				if backoff < 30*time.Second {
					backoff *= 2
				}
				continue
			}
			backoff = 2 * time.Second
		}
		b.mu.Lock()
		creds := b.st.Creds
		offset := b.st.Offset
		pairing := b.pair != nil
		gen := b.sessionGen
		b.mu.Unlock()

		if creds == nil || creds.Token == "" || creds.ChatID == 0 {
			if !b.setStatusIfUnbound(gen, wire.ConnectorStatus{
				State: wire.ConnectorStateNotSignedIn,
				Error: t(b.lang(), "bot.not_bound"),
			}) {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-b.wake:
			}
			continue
		}
		if pairing {
			// Pause background polling while LoginStep("pair") reads updates.
			if !sleep(ctx, b.wake, 2*time.Second) {
				return
			}
			continue
		}

		c, err := b.ensureClient(creds)
		if err != nil {
			b.setStatusForSession(gen, creds, wire.ConnectorStatus{
				State: wire.ConnectorStateError,
				Error: t(b.lang(), "bot.bad_config", "error", err.Error()),
			})
			if !sleep(ctx, b.wake, 15*time.Second) {
				return
			}
			continue
		}

		if !b.setStatusForSession(gen, creds, wire.ConnectorStatus{
			State:   wire.ConnectorStateOk,
			Account: accountLabel(b.lang(), creds),
			Via:     t(b.lang(), "bot.via"),
		}) {
			continue
		}

		cycleCtx, cycleCancel := context.WithCancel(ctx)
		b.mu.Lock()
		if b.sessionGen != gen || !sameCreds(b.st.Creds, creds) || b.pair != nil {
			b.mu.Unlock()
			cycleCancel()
			continue
		}
		b.pollID++
		myPollID := b.pollID
		b.pollCancel = cycleCancel
		b.mu.Unlock()

		endCycle := func() {
			cycleCancel()
			b.mu.Lock()
			if b.pollID == myPollID {
				b.pollCancel = nil
			}
			b.mu.Unlock()
		}

		updates, err := c.GetUpdates(cycleCtx, offset, 25, b.kinds()...)
		if err != nil {
			endCycle()
			if ctx.Err() != nil {
				return
			}
			if cycleCtx.Err() != nil {
				continue
			}
			if !b.isCurrentSession(gen, creds) {
				continue
			}
			var ae *APIError
			if errors.As(err, &ae) && ae.Unauthorized() {
				if !b.setStatusForSession(gen, creds, wire.ConnectorStatus{
					State: wire.ConnectorStateNotSignedIn,
					Error: t(b.lang(), "bot.revoked"),
				}) {
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-b.wake:
				}
				continue
			}
			if !b.setStatusForSession(gen, creds, wire.ConnectorStatus{
				State:   wire.ConnectorStateError,
				Account: accountLabel(b.lang(), creds),
				Error:   t(b.lang(), "bot.retrying", "error", err.Error()),
			}) {
				continue
			}
			if !sleep(ctx, b.wake, backoff) {
				return
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}

		backoff = 2 * time.Second
		for _, upd := range updates {
			if cycleCtx.Err() != nil {
				break
			}
			next := int64(math.MaxInt64)
			if upd.UpdateID < math.MaxInt64 {
				next = upd.UpdateID + 1
			}
			if upd.Message != nil {
				if !b.handleMessageInSession(cycleCtx, c, gen, *creds, *upd.Message) {
					break
				}
				if !b.advanceOffsetForSession(cycleCtx, gen, *creds, next) {
					break
				}
				if cycleCtx.Err() != nil {
					break
				}
				continue
			}
			if !b.advanceOffset(cycleCtx, gen, next) {
				break
			}
			if cycleCtx.Err() != nil {
				break
			}
			if b.opt.Buttons && upd.CallbackQuery != nil {
				b.handleCallbackInSession(cycleCtx, c, gen, *creds, *upd.CallbackQuery)
			}
		}
		endCycle()
	}
}

func (b *Bot) ensureClient(creds *credentials) (*Client, error) {
	b.mu.Lock()
	c := b.client
	b.mu.Unlock()
	if c != nil && c.token == creds.Token && c.proxy == strings.TrimSpace(creds.Proxy) {
		return c, nil
	}
	nc, err := b.opt.NewClient(creds.Token, creds.Proxy)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	if b.client == nil || b.client.token != creds.Token || b.client.proxy != strings.TrimSpace(creds.Proxy) {
		b.client = nc
	} else {
		nc = b.client
	}
	b.mu.Unlock()
	return nc, nil
}

func (b *Bot) advanceOffset(ctx context.Context, gen uint64, next int64) bool {
	if ctx.Err() != nil {
		return false
	}
	b.mu.Lock()
	if b.sessionGen != gen || b.st.Creds == nil {
		b.mu.Unlock()
		return false
	}
	changed := next > b.st.Offset
	if changed {
		b.st.Offset = next
	}
	b.mu.Unlock()
	if changed {
		if err := b.persistState(ctx, gen); err != nil && ctx.Err() == nil {
			log.Printf("telegram-bot: save secret: %v", err)
		}
	}
	return true
}

func (b *Bot) advanceOffsetForSession(ctx context.Context, gen uint64, creds credentials, next int64) bool {
	b.mu.Lock()
	if b.sessionGen != gen || !sameCreds(b.st.Creds, &creds) {
		b.mu.Unlock()
		return false
	}
	changed := next > b.st.Offset
	if changed {
		b.st.Offset = next
	}
	b.mu.Unlock()
	if changed {
		saveCtx, cancel := detachedSaveContext(ctx)
		defer cancel()
		if err := b.persistState(saveCtx, gen); err != nil && saveCtx.Err() == nil {
			log.Printf("telegram-bot: save secret: %v", err)
		}
	}
	return true
}

func detachedSaveContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx != nil && ctx.Err() == nil {
		return ctx, func() {}
	}
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, 5*time.Second)
}

// Logout clears all stored credentials and runtime state.
func (b *Bot) Logout(ctx context.Context) error {
	b.stopTyping()
	b.secretMu.Lock()
	defer b.secretMu.Unlock()
	b.mu.Lock()
	b.sessionGen++
	b.cancelPollLocked()
	b.st = state{}
	b.loaded = true
	b.client = nil
	b.pair = nil
	b.replied = map[int64]time.Time{}
	b.sendGen++
	b.status = wire.ConnectorStatus{
		State: wire.ConnectorStateNotSignedIn,
		Error: t(b.lang(), "bot.not_bound"),
	}
	b.mu.Unlock()
	var err error
	if b.secrets != nil {
		err = b.secrets.Delete(ctx)
	}
	b.kick()
	return err
}

func accountLabel(l string, c *credentials) string {
	botName := "@" + c.BotUsername
	if c.BotUsername == "" {
		botName = "Bot"
	}
	if c.OwnerName != "" {
		return t(l, "bot.account", "bot", botName, "owner", c.OwnerName)
	}
	return botName
}

func sleep(ctx context.Context, wake <-chan struct{}, d time.Duration) bool {
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-wake:
		return true
	case <-tm.C:
		return true
	}
}
