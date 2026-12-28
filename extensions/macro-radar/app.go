package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const assistantContributionID = "macro-radar"

// hubNotifier is the subset of *ext.Hub this extension calls. Keeping it as an
// interface and only assigning a non-nil concrete pointer prevents a typed-nil
// *ext.Hub from satisfying the interface and panicking on method calls.
type hubNotifier interface {
	Invalidate(string) error
	ConnectorChanged(string, string) error
	Badge(string, string, string) error
}

type app struct {
	mu          sync.RWMutex
	cfg         Config
	store       *Store
	fetcher     *Fetcher
	hub         hubNotifier
	loc         *time.Location
	dataDir     string
	token       string
	socket      string
	now         func() time.Time
	disableAuto bool // tests can disable background polling
	gen         uint64
	lastSyncErr string
	loopCancel  context.CancelFunc
}

func newApp() *app {
	return &app{
		cfg:     defaultConfig(),
		fetcher: newFetcher(),
		socket:  ext.Env().Socket,
		now:     time.Now,
	}
}

func (a *app) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	cfg := defaultConfig()
	if err := in.Config(&cfg); err != nil {
		// A rejected configuration must not leave the previous store, hub or
		// credential live. Close idle transports so no old connection remains.
		a.resetRuntime()
		return nil, err
	}
	cfg = cfg.normalized()

	dir := strings.TrimSpace(in.Info().DataDir)
	if dir == "" {
		dir = strings.TrimSpace(ext.Env().Data)
	}
	if dir == "" {
		a.resetRuntime()
		return nil, errors.New("扩展数据目录不可用")
	}

	tz := strings.TrimSpace(in.Hub.Timezone)
	loc, err := time.LoadLocation(tz)
	if tz == "" || err != nil {
		loc, err = time.LoadLocation("Asia/Shanghai")
		if err != nil {
			loc = time.Local
		}
	}

	gen, err := a.setupGen(dir, loc, cfg, hub)
	if err != nil {
		a.resetRuntime()
		return nil, err
	}

	// Start at most one background sync loop for the active generation without
	// blocking initialize or test shutdown.
	var loopCtx context.Context
	var prevCancel context.CancelFunc
	a.mu.Lock()
	if a.gen == gen && !a.disableAuto && a.fetcher != nil {
		prevCancel = a.loopCancel
		var cancel context.CancelFunc
		loopCtx, cancel = context.WithCancel(ctx)
		a.loopCancel = cancel
	}
	a.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}
	if loopCtx != nil {
		go a.syncLoop(loopCtx)
	}
	return nil, nil
}

// resetRuntime drops every in-memory runtime handle and invalidates any
// in-flight generation. Idle HTTP connections and any active sync loop are
// stopped outside the lock.
func (a *app) resetRuntime() {
	a.mu.Lock()
	old := a.fetcher
	cancelLoop := a.loopCancel
	a.loopCancel = nil
	a.store = nil
	a.hub = nil
	a.token = ""
	a.dataDir = ""
	a.lastSyncErr = ""
	a.gen++
	a.mu.Unlock()
	if cancelLoop != nil {
		cancelLoop()
	}
	if old != nil && old.Client != nil {
		old.Client.CloseIdleConnections()
	}
}

func (a *app) setup(dir string, loc *time.Location, cfg Config, hub *ext.Hub) error {
	_, err := a.setupGen(dir, loc, cfg, hub)
	return err
}

func (a *app) setupGen(dir string, loc *time.Location, cfg Config, hub *ext.Hub) (uint64, error) {
	st, err := openStore(dir, loc, a.now)
	if err != nil {
		return 0, err
	}
	tok, err := loadOrCreateToken(dir)
	if err != nil {
		return 0, err
	}
	var notifier hubNotifier
	if hub != nil {
		notifier = hub
	}
	a.mu.Lock()
	oldCancel := a.loopCancel
	a.loopCancel = nil
	a.store = st
	a.dataDir = dir
	a.token = tok
	a.loc = loc
	a.cfg = cfg.normalized()
	a.hub = notifier
	a.lastSyncErr = ""
	a.gen++
	gen := a.gen
	a.mu.Unlock()
	if oldCancel != nil {
		oldCancel()
	}
	return gen, nil
}

func (a *app) currentGeneration() uint64 {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.gen
}

// atomicState reads every runtime handle under a single lock so status and
// notifications never observe a half-replaced generation.
func (a *app) atomicState() (cfg Config, st *Store, loc *time.Location, hub hubNotifier, token, lastErr string, gen uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg, a.store, a.loc, a.hub, a.token, a.lastSyncErr, a.gen
}

func (a *app) getStore() *Store {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.store
}

func (a *app) getConfig() Config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

func (a *app) getLoc() *time.Location {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.loc != nil {
		return a.loc
	}
	return time.Local
}

// handleCredentials injects Unix socket path and Bearer token into macro-radar-api for the assistant.
func (a *app) handleCredentials(ctx context.Context, _ ext.Empty) (map[string]any, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	env := map[string]string{}
	if a.socket != "" && a.token != "" {
		env["MACRO_RADAR_API_SOCKET"] = a.socket
		env["MACRO_RADAR_API_TOKEN"] = a.token
	}
	return map[string]any{"env": env}, nil
}

func (a *app) syncLoop(ctx context.Context) {
	// Wait briefly before first sync so short-lived conformance tests exit cleanly without triggering network I/O.
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}

	a.syncNow(ctx)

	interval := time.Duration(a.getConfig().SyncIntervalMinutes) * time.Minute
	if interval < 15*time.Minute {
		interval = 15 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.syncNow(ctx)
		}
	}
}

func (a *app) syncNow(ctx context.Context) (int, int, map[string]SourceSync) {
	// Read every runtime handle in one critical section so a re-init between
	// the reads cannot mix an old generation's store with a new config/location.
	a.mu.RLock()
	cfg := a.cfg
	st := a.store
	loc := a.loc
	fetcher := a.fetcher
	gen := a.gen
	a.mu.RUnlock()
	if st == nil || fetcher == nil {
		return 0, 0, nil
	}
	d := st.Snapshot()
	now := a.now()

	syncCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	fetched, markets, stats := fetcher.SyncAll(syncCtx, cfg, d.ThemeRules, now, loc)

	// A caller cancellation (shutdown or re-init) must not be persisted as a
	// source failure or merged into state. The error chain stays intact in the
	// fetcher; here we only branch on the context, never string-match it.
	if errors.Is(syncCtx.Err(), context.Canceled) {
		return 0, 0, stats
	}
	// A re-init replaced the store while this refresh was in flight. Discard
	// the late result instead of writing the old generation's data.
	if a.currentGeneration() != gen || a.getStore() != st {
		return 0, 0, stats
	}

	a.redactStats(stats)
	added, updated, err := st.MergeSynced(fetched, markets, stats)
	if err == nil {
		a.recordSyncHealth(gen, stats)
		a.notifyUpdatedFor(gen)
	} else {
		a.setLastSyncErr(gen, a.sanitizeError(err.Error()))
	}
	return added, updated, stats
}

// redactStats strips credentials from every per-source health error before it
// is persisted or returned over the local API.
func (a *app) redactStats(stats map[string]SourceSync) {
	for name, stat := range stats {
		if stat.LastError != "" {
			stat.LastError = clipRunes(a.sanitizeError(stat.LastError), 300)
			stats[name] = stat
		}
	}
}

// recordSyncHealth keeps the most recent non-empty source error for status,
// but only when the refresh still belongs to the current generation.
func (a *app) recordSyncHealth(gen uint64, stats map[string]SourceSync) {
	lastErr := ""
	for _, stat := range stats {
		if stat.LastError != "" {
			lastErr = stat.LastError
			break
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gen != gen {
		return
	}
	a.lastSyncErr = lastErr
}

func (a *app) setLastSyncErr(gen uint64, msg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gen != gen {
		return
	}
	a.lastSyncErr = clipRunes(msg, 200)
}

// notifyUpdated reflects the current generation. UI/HTTP callers have no
// background generation, so they notify whatever generation is current.
func (a *app) notifyUpdated() {
	_, _, _, _, _, _, gen := a.atomicState()
	a.notifyUpdatedFor(gen)
}

// notifyUpdatedFor only publishes hub updates if gen is still current. The
// generation check happens under the lock before any hub call.
func (a *app) notifyUpdatedFor(gen uint64) {
	a.mu.RLock()
	if a.gen != gen {
		a.mu.RUnlock()
		return
	}
	hub := a.hub
	st := a.store
	cfg := a.cfg
	loc := a.loc
	a.mu.RUnlock()
	if hub == nil {
		return
	}
	_ = hub.Invalidate("")
	_ = hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
	if st != nil {
		sum := summarizeData(st.Snapshot(), cfg, a.now(), loc)
		if sum.NextFocusTitle != "" && sum.NextFocusDays >= 0 && sum.NextFocusDays <= cfg.RemindDays {
			tone := wire.ToneCaution
			if sum.NextFocusDays <= 1 {
				tone = wire.ToneDanger
			}
			_ = hub.Badge(uiNavID, strconv.Itoa(max(1, sum.Upcoming7dHighCount)), tone)
		} else {
			_ = hub.Badge(uiNavID, "", "")
		}
	}
}

const maxTokenBytes = 1 << 10

var errUnsafeTokenFile = errors.New("本地调用令牌文件不安全")

// openTokenFile is a test seam: production opens via os.Open. Tests replace
// it to simulate the path being swapped in the Lstat-to-Open gap.
var openTokenFile = os.Open

func loadOrCreateToken(dir string) (string, error) {
	p := filepath.Join(dir, "api-token")
	lstat, err := os.Lstat(p)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// No token yet; create one below.
	case err != nil:
		return "", err
	default:
		if lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() || lstat.Size() > maxTokenBytes {
			return "", errUnsafeTokenFile
		}
		f, openErr := openTokenFile(p)
		if openErr != nil {
			// Do not silently create a replacement after the path vanished or
			// became unreadable in the Lstat-to-Open gap.
			return "", openErr
		}
		info, statErr := f.Stat()
		if statErr != nil {
			_ = f.Close()
			return "", statErr
		}
		// Verify the descriptor points at the exact regular file we lstat'ed
		// before reading, closing the replacement/symlink TOCTOU window.
		if !info.Mode().IsRegular() || info.Size() > maxTokenBytes || !os.SameFile(lstat, info) {
			_ = f.Close()
			return "", errUnsafeTokenFile
		}
		raw, readErr := io.ReadAll(io.LimitReader(f, maxTokenBytes+1))
		_ = f.Close()
		if readErr != nil {
			return "", readErr
		}
		if len(raw) > maxTokenBytes {
			return "", errUnsafeTokenFile
		}
		if t := strings.TrimSpace(string(raw)); len(t) >= 32 && validTokenText(t) {
			return t, nil
		}
		// Same regular file but the stored value is missing or malformed;
		// regenerate it atomically below.
	}

	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	if err := pluginkit.WriteFileAtomic(p, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

// validTokenText ensures a token read from disk is plain hex/base64-ish text
// without control or bidi spoofing characters.
func validTokenText(t string) bool {
	for _, r := range t {
		if unicode.IsControl(r) || isBidiControl(r) {
			return false
		}
	}
	return true
}
