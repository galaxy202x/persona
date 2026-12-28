// Package wa implements the native Persona WhatsApp connector on top of go.mau.fi/whatsmeow
// and pure-Go SQLite (modernc.org/sqlite, CGO_ENABLED=0).
//
// Device credentials and Signal keys are kept purely in memory and flushed encrypted to the hub's
// connector_secrets store (vault.go); only the rebuildable local message/chat/contact search index
// resides in the extension's DataDir.
package wa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/wa/spec"
)

var (
	errNotConnected = errors.New("未连接到 WhatsApp，请先在「设置 › 连接器 › WhatsApp」登录或等待重连")

	retryFirst   = 5 * time.Second
	retryLast    = 5 * time.Minute
	newsSettle   = 2 * time.Second
	capCheckStep = 200
)

// Conn is the WhatsApp Persona connector implementing Accounts, Login, Events, Inbox, Archive,
// Threads, ReadTools, Catalog, Actions, and Runner.
type Conn struct {
	backend Backend
	store   *Store
	cfg     Config
	zone    *time.Location
	now     func() time.Time
	agent   *agentRunner

	mu        sync.Mutex
	status    connector.Status
	lastSync  time.Time
	lastEvent time.Time
	selfJID   string
	selfLID   string
	ingested  int

	// Login state machine (login.go)
	loginMu  sync.Mutex
	pending  *pendingLogin
	loginGen uint64
	closed   bool

	// Session generation fence and active connection cancellation
	sessionGen   atomic.Uint64
	connCancelMu sync.Mutex
	connCancel   context.CancelFunc

	// Signal channels for Run() and Watch()
	wake      chan struct{}
	newsChats chan struct{}
	newsInbox chan struct{}

	// Pending on-demand backfill waiters by chat JID
	backfillMu sync.Mutex
	backfills  map[string][]chan int

	// Serializes account-level store wipe/reset + replyGen advance (write lock)
	// against local store write-backs (read lock). Lock order: storeLifecycleMu
	// before replyMu / avatarMu / mu / store.mu; never held across network I/O
	// or agent locks.
	storeLifecycleMu sync.RWMutex

	// Idempotent inbox reply singleflight + bounded cache by ClientID
	replyMu             sync.Mutex
	replyGen            atomic.Uint64
	replyRunning        map[string]*inflightReply
	sentReply           map[string]completedReply
	replyOrder          []string
	onReplyWait         func() // optional test hook fired right before waiting on an in-flight reply
	onBeforeReplyRecord func() // optional test hook fired after replyMu unlock and before local store write

	// In-memory avatar byte cache (bounded)
	avatarMu sync.Mutex
	avatars  map[string]connector.Media
}

// New constructs a production WhatsApp connector backed by whatsmeow, encrypted Hub secrets,
// and a local SQLite index in dataDir.
func New(ctx context.Context, secrets connector.Secrets, dataDir string, zone *time.Location, cfg Config) (*Conn, error) {
	return NewWithHub(ctx, secrets, dataDir, zone, cfg, "", "", nil)
}

// NewWithHub constructs a production WhatsApp connector with Hub HTTP and RPC credentials for /agent.
func NewWithHub(ctx context.Context, secrets connector.Secrets, dataDir string, zone *time.Location, cfg Config, hubURL, hubToken string, rpc HubRPCCaller) (*Conn, error) {
	store, err := OpenStore(dataDir)
	if err != nil {
		return nil, err
	}
	backend, err := NewWhatsmeowBackend(ctx, secrets, store)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	return NewWithDepsHub(backend, store, dataDir, zone, cfg, newHubAPI(hubURL, hubToken), rpc), nil
}

// NewWithDeps constructs a Conn with an explicit Backend and Store (used by tests and New).
func NewWithDeps(backend Backend, store *Store, zone *time.Location, cfg Config) *Conn {
	return NewWithDepsHub(backend, store, "", zone, cfg, nil, nil)
}

// NewWithDepsHub constructs a Conn with explicit Backend, Store, dataDir, and Hub clients.
func NewWithDepsHub(backend Backend, store *Store, dataDir string, zone *time.Location, cfg Config, hub *hubAPI, rpc HubRPCCaller) *Conn {
	if isNilInterface(backend) {
		backend = nil
	}
	if isNilInterface(rpc) {
		rpc = nil
	}
	if cfg.MaxStorageMB < 16 || cfg.MaxStorageMB > 1024 {
		cfg.MaxStorageMB = DefaultConfig().MaxStorageMB
	}
	c := &Conn{
		backend:      backend,
		store:        store,
		cfg:          cfg,
		zone:         zone,
		now:          time.Now,
		status:       connector.Status{State: connector.StateNotSignedIn, Error: "还没登录 WhatsApp"},
		wake:         make(chan struct{}, 1),
		newsChats:    make(chan struct{}, 1),
		newsInbox:    make(chan struct{}, 1),
		backfills:    map[string][]chan int{},
		replyRunning: map[string]*inflightReply{},
		sentReply:    map[string]completedReply{},
		avatars:      map[string]connector.Media{},
	}
	if backend != nil {
		if acc, jid, lid := backend.AccountInfo(); jid != "" {
			c.selfJID = jid
			c.selfLID = lid
			c.status = connector.Status{
				State:   connector.StateError,
				Account: acc,
				Via:     c.viaLabel(),
				Error:   "正在连接 WhatsApp（使用已保存的加密会话）",
			}
		}
	}
	c.agent = newAgentRunner(c, dataDir, hub, rpc)
	return c
}

// CheckSettings validates extension configuration JSON for settings.check.
func (c *Conn) CheckSettings(raw json.RawMessage) error {
	return ValidateConfigJSON(raw)
}

func (c *Conn) isSelfChat(chatJID string) bool {
	c.mu.Lock()
	selfPN, selfLID := c.selfJID, c.selfLID
	c.mu.Unlock()
	return matchesSelf(chatJID, selfPN, selfLID, c.store)
}

func (*Conn) ID() string                   { return spec.ID }
func (*Conn) Name() string                 { return spec.Name }
func (*Conn) Manifest() connector.Manifest { return spec.Manifest() }

// Status answers from memory (never dials WhatsApp).
func (c *Conn) Status(context.Context) connector.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.status
	st.LastSync = c.lastSync
	st.LastEvent = c.lastEvent
	return st
}

func (c *Conn) setStatus(st connector.Status) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status = st
}

func (c *Conn) viaLabel() string {
	mode := "多设备协议 · 静默在线"
	if !c.cfg.QuietPresence {
		mode = "多设备协议"
	}
	return mode
}

func (c *Conn) kick() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Conn) notifyChats() {
	select {
	case c.newsChats <- struct{}{}:
	default:
	}
}

func (c *Conn) notifyInbox() {
	select {
	case c.newsInbox <- struct{}{}:
	default:
	}
}

func (c *Conn) setActiveConnect(cancel context.CancelFunc) {
	c.connCancelMu.Lock()
	c.connCancel = cancel
	c.connCancelMu.Unlock()
}

func (c *Conn) clearActiveConnect(cancel context.CancelFunc) {
	c.connCancelMu.Lock()
	c.connCancel = nil
	c.connCancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *Conn) cancelActiveConnect() {
	c.connCancelMu.Lock()
	cancel := c.connCancel
	c.connCancel = nil
	c.connCancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *Conn) drainWake() {
	for {
		select {
		case <-c.wake:
		default:
			return
		}
	}
}

func (c *Conn) currentReplyGen() uint64 {
	return c.replyGen.Load()
}

func (c *Conn) withStoreForGen(expectedGen uint64, fn func()) bool {
	c.storeLifecycleMu.RLock()
	defer c.storeLifecycleMu.RUnlock()
	if c.replyGen.Load() != expectedGen {
		return false
	}
	fn()
	return true
}

func (c *Conn) withStoreForSessionGen(sessionGen uint64, expectedReplyGen *atomic.Uint64, fn func()) bool {
	if c.store == nil {
		return false
	}
	c.storeLifecycleMu.RLock()
	defer c.storeLifecycleMu.RUnlock()
	if c.sessionGen.Load() != sessionGen || expectedReplyGen == nil || c.replyGen.Load() != expectedReplyGen.Load() {
		return false
	}
	fn()
	return true
}

func (c *Conn) clearSessionCachesLocked() {
	c.avatarMu.Lock()
	c.avatars = map[string]connector.Media{}
	c.avatarMu.Unlock()

	c.replyMu.Lock()
	c.replyGen.Add(1)
	c.replyRunning = map[string]*inflightReply{}
	c.sentReply = map[string]completedReply{}
	c.replyOrder = nil
	c.replyMu.Unlock()
}

func (c *Conn) clearSessionCaches() {
	c.storeLifecycleMu.Lock()
	c.clearSessionCachesLocked()
	c.storeLifecycleMu.Unlock()
}

func (c *Conn) wipeSessionStore() {
	c.storeLifecycleMu.Lock()
	c.clearSessionCachesLocked()
	if c.store != nil {
		_ = c.store.Wipe()
	}
	c.storeLifecycleMu.Unlock()
}

func (c *Conn) switchAccount(jid, lid string) {
	c.applyAccountSwitch(jid, lid, false, 0, nil)
}

func (c *Conn) applyAccountSwitch(jid, lid string, fenced bool, sessionGen uint64, expectedReplyGen *atomic.Uint64) bool {
	norm := NormalizeJID(jid)
	c.storeLifecycleMu.Lock()
	if fenced {
		if c.sessionGen.Load() != sessionGen || expectedReplyGen == nil || c.replyGen.Load() != expectedReplyGen.Load() {
			c.storeLifecycleMu.Unlock()
			return false
		}
	}
	c.mu.Lock()
	prev := NormalizeJID(c.selfJID)
	c.mu.Unlock()
	accountChanged := prev != "" && norm != "" && prev != norm
	if accountChanged {
		c.clearSessionCachesLocked()
	}
	storeWiped := false
	if jid != "" && c.store != nil {
		if accountChanged {
			_ = c.store.Wipe()
			storeWiped = true
		}
		if wiped, _ := c.store.ResetForAccountWithReport(jid); wiped {
			storeWiped = true
		}
		if lid != "" {
			_ = c.store.PutLIDMapping(lid, jid)
		}
	}
	if storeWiped && !accountChanged {
		c.clearSessionCachesLocked()
	}
	newReplyGen := c.replyGen.Load()
	if fenced && expectedReplyGen != nil {
		expectedReplyGen.Store(newReplyGen)
	}
	c.storeLifecycleMu.Unlock()
	if (accountChanged || storeWiped) && c.agent != nil {
		c.agent.resetForAccountChange()
	}
	if norm != "" && c.agent != nil {
		if !fenced || (c.sessionGen.Load() == sessionGen && c.replyGen.Load() == newReplyGen) {
			c.agent.reconcileAccount(norm)
		}
	}
	return true
}

// Run maintains the long-lived WhatsApp connection while a paired session exists, with exponential
// backoff reconnects and graceful shutdown cleanup.
func (c *Conn) Run(ctx context.Context) {
	var agentDone chan struct{}
	if c.agent != nil {
		agentDone = make(chan struct{})
		go func() {
			defer close(agentDone)
			c.agent.loop(ctx)
		}()
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if agentDone != nil {
			select {
			case <-agentDone:
			case <-sctx.Done():
			}
		}
		_ = c.Close(sctx)
	}()

	wait := retryFirst
	for ctx.Err() == nil {
		if c.backend == nil || !c.backend.HasSession(ctx) {
			c.setStatus(connector.Status{
				State: connector.StateNotSignedIn,
				Error: "还没登录 WhatsApp（支持二维码扫码或手机号 8 位配对码）",
			})
			select {
			case <-ctx.Done():
				return
			case <-c.wake:
			}
			wait = retryFirst
			continue
		}

		c.drainWake()
		gen := c.sessionGen.Add(1)
		acc, jid, lid := c.backend.AccountInfo()
		c.switchAccount(jid, lid)
		c.mu.Lock()
		c.selfJID, c.selfLID = jid, lid
		if c.status.State != connector.StateOK {
			c.status = connector.Status{
				State:   connector.StateError,
				Account: acc,
				Via:     c.viaLabel(),
				Error:   "正在连接 WhatsApp…",
			}
		}
		c.mu.Unlock()

		start := c.now()
		connCtx, stopConn := context.WithCancel(ctx)
		c.setActiveConnect(stopConn)
		// Cancel active connection immediately if wake fires (e.g. Logout or re-login).
		wakeDone := make(chan struct{})
		go func() {
			select {
			case <-c.wake:
				stopConn()
			case <-wakeDone:
			case <-connCtx.Done():
			}
		}()

		err := c.backend.Connect(connCtx, c.cfg.QuietPresence, c.callbacksForGen(gen))
		close(wakeDone)
		c.clearActiveConnect(stopConn)

		if ctx.Err() != nil {
			return
		}
		if !c.backend.HasSession(ctx) {
			// Logged out remotely or locally.
			wait = retryFirst
			continue
		}
		if c.now().Sub(start) > time.Minute {
			wait = retryFirst
		}
		if err != nil && !errors.Is(err, context.Canceled) && c.sessionGen.Load() == gen {
			accNow, _, _ := c.backend.AccountInfo()
			c.setStatus(connector.Status{
				State:   connector.StateError,
				Account: accNow,
				Via:     c.viaLabel(),
				Error:   fmt.Sprintf("WhatsApp 连接中断：%s，%s 后自动重连", scrubError(err), wait.Round(time.Second)),
			})
			log.Printf("whatsapp connect ended (%s); retrying in %s", scrubError(err), wait)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-c.wake:
			timer.Stop()
			wait = retryFirst
		case <-timer.C:
			wait = min(wait*2, retryLast)
		}
	}
}

func (c *Conn) callbacks() BackendCallbacks {
	return c.callbacksForGen(c.sessionGen.Load())
}

func (c *Conn) callbacksForGen(gen uint64) BackendCallbacks {
	var expectedReplyGen atomic.Uint64
	expectedReplyGen.Store(c.replyGen.Load())
	active := func() bool {
		return c.sessionGen.Load() == gen && c.replyGen.Load() == expectedReplyGen.Load()
	}
	return BackendCallbacks{
		OnConnected: func(account, jid, lid string) {
			if !c.applyAccountSwitch(jid, lid, true, gen, &expectedReplyGen) {
				return
			}
			c.mu.Lock()
			if !active() {
				c.mu.Unlock()
				return
			}
			c.selfJID = jid
			c.selfLID = lid
			c.lastEvent = c.now()
			c.status = connector.Status{
				State:   connector.StateOK,
				Account: account,
				Via:     c.viaLabel(),
			}
			c.mu.Unlock()
			c.notifyChats()
			c.notifyInbox()
		},
		OnDisconnected: func(err error) {
			if !active() {
				return
			}
			c.mu.Lock()
			if !active() {
				c.mu.Unlock()
				return
			}
			acc := c.status.Account
			c.status = connector.Status{
				State:   connector.StateError,
				Account: acc,
				Via:     c.viaLabel(),
				Error:   "与 WhatsApp 断开连接，正在自动重连…",
			}
			c.mu.Unlock()
		},
		OnLoggedOut: func(reason string) {
			if c.replyGen.Load() != expectedReplyGen.Load() {
				return
			}
			if !c.sessionGen.CompareAndSwap(gen, gen+1) {
				return
			}
			c.cancelActiveConnect()
			if c.agent != nil {
				c.agent.resetForAccountChange()
			}
			c.wipeSessionStore()
			c.mu.Lock()
			c.selfJID, c.selfLID = "", ""
			c.lastSync = time.Time{}
			c.status = connector.Status{
				State: connector.StateNotSignedIn,
				Error: "WhatsApp 会话已失效（" + sanitizeSingleLine(reason) + "），请重新登录",
			}
			c.mu.Unlock()
		},
		OnStreamReplaced: func() {
			if !active() {
				return
			}
			c.mu.Lock()
			if !active() {
				c.mu.Unlock()
				return
			}
			acc := c.status.Account
			c.status = connector.Status{
				State:   connector.StateError,
				Account: acc,
				Via:     c.viaLabel(),
				Error:   "检测到同会话在其他实例连接（StreamReplaced），请避免重复运行",
			}
			c.mu.Unlock()
		},
		OnLIDMapping: func(pair LIDPair) {
			c.withStoreForSessionGen(gen, &expectedReplyGen, func() {
				_ = c.store.PutLIDMapping(pair.LID, pair.PN)
			})
		},
		OnContact: func(ct Contact) {
			c.withStoreForSessionGen(gen, &expectedReplyGen, func() {
				_ = c.store.UpsertContact(ct)
			})
		},
		OnChat: func(ch Chat) {
			c.withStoreForSessionGen(gen, &expectedReplyGen, func() {
				_ = c.store.UpsertChat(ch)
			})
		},
		OnGroup: func(jid, name string, members int) {
			c.withStoreForSessionGen(gen, &expectedReplyGen, func() {
				_ = c.store.UpsertChat(Chat{JID: jid, Kind: "group", Name: name, MemberCount: members})
			})
		},
		OnMessage: func(msg Message, chatHint Chat, isLive bool) {
			if !active() || c.store == nil {
				return
			}
			var skipInbox bool
			var launch func()
			if c.agent != nil {
				skipInbox, launch = c.agent.prepareIncoming(msg, chatHint, isLive)
			}
			var inserted bool
			var err error
			if !c.withStoreForSessionGen(gen, &expectedReplyGen, func() {
				inserted, err = c.store.UpsertMessageWithOptions(msg, chatHint, isLive, skipInbox)
			}) {
				return
			}
			if err != nil {
				log.Printf("whatsapp store message error: %v", err)
				return
			}
			c.mu.Lock()
			c.lastEvent = c.now()
			c.ingested++
			needCap := c.ingested%capCheckStep == 0
			c.mu.Unlock()
			if needCap {
				c.enforceCap(context.Background())
			}
			if inserted {
				c.notifyChats()
			}
			if isLive && !skipInbox {
				c.notifyInbox()
			}
			if launch != nil {
				launch()
			}
		},
		OnReaction: func(chatJID, targetID, senderJID, emoji string) {
			c.withStoreForSessionGen(gen, &expectedReplyGen, func() {
				_ = c.store.ApplyReaction(chatJID, targetID, senderJID, emoji)
			})
		},
		OnEdit: func(chatJID, targetID, newText string) {
			if c.withStoreForSessionGen(gen, &expectedReplyGen, func() {
				_ = c.store.ApplyEdit(chatJID, targetID, newText)
			}) {
				c.notifyChats()
				c.notifyInbox()
			}
		},
		OnRevoke: func(chatJID, targetID string) {
			if c.withStoreForSessionGen(gen, &expectedReplyGen, func() {
				_ = c.store.ApplyRevoke(chatJID, targetID)
			}) {
				c.notifyChats()
				c.notifyInbox()
			}
		},
		OnChatRead: func(chatJID string, read bool) {
			if c.withStoreForSessionGen(gen, &expectedReplyGen, func() {
				_ = c.store.SetChatRead(chatJID, read)
			}) {
				c.notifyInbox()
			}
		},
		OnChatMute: func(chatJID string, mutedUntil int64) {
			if c.withStoreForSessionGen(gen, &expectedReplyGen, func() {
				_ = c.store.SetChatMute(chatJID, mutedUntil)
			}) {
				c.notifyInbox()
			}
		},
		OnChatArchive: func(chatJID string, archived bool) {
			if c.withStoreForSessionGen(gen, &expectedReplyGen, func() {
				_ = c.store.SetChatArchive(chatJID, archived)
			}) {
				c.notifyInbox()
			}
		},
		OnHistoryBatch: func(chatJID string, onDemand bool, count int) {
			if !active() {
				return
			}
			if count > 0 {
				c.enforceCap(context.Background())
				c.notifyChats()
				c.notifyInbox()
			}
			if onDemand {
				c.signalBackfill(chatJID, count)
			}
		},
	}
}

func (c *Conn) enforceCap(ctx context.Context) {
	if c.store == nil || c.cfg.MaxStorageMB <= 0 {
		return
	}
	maxBytes := int64(c.cfg.MaxStorageMB) << 20
	if _, err := c.store.EnforceStorageCap(ctx, maxBytes, defaultMaxRows); err != nil {
		log.Printf("whatsapp storage cap check: %v", err)
	}
}

func (c *Conn) registerBackfillWaiter(chatJID string) (chan int, func()) {
	ch := make(chan int, 4)
	c.backfillMu.Lock()
	c.backfills[chatJID] = append(c.backfills[chatJID], ch)
	c.backfillMu.Unlock()
	cleanup := func() {
		c.backfillMu.Lock()
		list := c.backfills[chatJID]
		for i, w := range list {
			if w == ch {
				list = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(list) == 0 {
			delete(c.backfills, chatJID)
		} else {
			c.backfills[chatJID] = list
		}
		c.backfillMu.Unlock()
	}
	return ch, cleanup
}

func (c *Conn) signalBackfill(chatJID string, count int) {
	c.backfillMu.Lock()
	waiters := append([]chan int(nil), c.backfills[chatJID]...)
	c.backfillMu.Unlock()
	for _, ch := range waiters {
		select {
		case ch <- count:
		default:
		}
	}
}

// Watch batches live WhatsApp changes and notifies the hub for archive (ScopeChats) and inbox (ScopeInbox).
func (c *Conn) Watch(ctx context.Context, changed func(connector.Scope)) error {
	for {
		var scopeChats, scopeInbox bool
		select {
		case <-ctx.Done():
			return nil
		case <-c.newsChats:
			scopeChats = true
		case <-c.newsInbox:
			scopeInbox = true
		}

		// Settle bursty events into one hub notification.
		timer := time.NewTimer(newsSettle)
	settle:
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-c.newsChats:
				scopeChats = true
			case <-c.newsInbox:
				scopeInbox = true
			case <-timer.C:
				break settle
			}
		}
		if scopeChats {
			changed(connector.ScopeChats)
		}
		if scopeInbox {
			changed(connector.ScopeInbox)
		}
	}
}

// Close cancels pending logins, flushes encrypted credentials, and closes the local index.
func (c *Conn) Close(ctx context.Context) error {
	c.loginMu.Lock()
	c.closed = true
	c.loginGen++
	p := c.pending
	c.pending = nil
	c.loginMu.Unlock()
	if p != nil && p.session != nil {
		p.session.Cancel()
	}
	c.sessionGen.Add(1)
	c.cancelActiveConnect()
	var errs []error
	if c.backend != nil {
		if err := c.backend.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if c.store != nil {
		if err := c.store.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (c *Conn) when(t time.Time) string {
	if c.zone == nil {
		return t.UTC().Format("2006-01-02 15:04 UTC")
	}
	return t.In(c.zone).Format("2006-01-02 15:04")
}

func (c *Conn) stamp(t time.Time) string {
	if c.zone == nil {
		return t.UTC().Format(time.RFC3339)
	}
	return t.In(c.zone).Format(time.RFC3339)
}

var (
	scrubURLQueryRe = regexp.MustCompile(`(https?://[^\s?#]+)\?[^\s#"'` + "`" + `]+`)
	scrubAuthRe     = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[^\s,;"]+`)
	scrubSecretKVRe = regexp.MustCompile(`(?i)\b(proxy-authorization|authorization|api[_-]?key|token|secret|password|passwd)\b(\s*[:=]\s*)(?:(?:bearer|basic|digest|token)\s+)?[^\s,;"]+`)
)

func isURLAuthorityStop(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']':
		return true
	}
	return false
}

// scrubURLUserinfo redacts the userinfo segment (up to the last '@' inside the
// URL authority) so passwords containing '@' cannot leak their suffix.
func scrubURLUserinfo(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if i+3 <= len(s) && s[i:i+3] == "://" {
			start := i + 3
			j := start
			for j < len(s) && !isURLAuthorityStop(s[j]) {
				j++
			}
			authority := s[start:j]
			if at := strings.LastIndexByte(authority, '@'); at >= 0 {
				b.WriteString(s[i:start])
				b.WriteString("[redacted]@")
				i = start + at + 1
				continue
			}
			b.WriteString(s[i:j])
			i = j
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func scrubError(err error) string {
	if err == nil {
		return ""
	}
	return scrubErrorText(err.Error())
}

func scrubErrorText(msg string) string {
	msg = scrubURLUserinfo(msg)
	msg = scrubURLQueryRe.ReplaceAllString(msg, "${1}?[redacted]")
	msg = scrubAuthRe.ReplaceAllString(msg, "${1} [redacted]")
	msg = scrubSecretKVRe.ReplaceAllString(msg, "${1}${2}[redacted]")
	msg = sanitizeSingleLine(msg)
	return clipRunes(msg, 240)
}
