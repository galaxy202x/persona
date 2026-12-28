// Command persona-alipan is the connector extension that wraps a user-installed
// aliyunpan CLI (github.com/tickstep/aliyunpan, Apache-2.0). The binary is never
// bundled: the extension execs it with an ALIYUNPAN_CONFIG_DIR inside the
// extension data directory so login tokens stay isolated and mode 0700/0600.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

// packagedManifest strips source-only fields before serving the protocol.
// Mirrors the persona-adb extension's local helper to keep this module on the
// same Go toolchain as the copied SDK.
func packagedManifest(raw []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		panic("invalid embedded manifest")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			panic(fmt.Errorf("invalid manifest key: %w", err))
		}
		key := keyTok.(string)
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			panic(fmt.Errorf("invalid manifest value %s: %w", key, err))
		}
		fields[key] = val
	}
	if _, err := dec.Token(); err != nil {
		panic(fmt.Errorf("invalid manifest end: %w", err))
	}
	delete(fields, "tags")
	delete(fields, "replaces")
	delete(fields, "icon")
	out, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return out
}

var manifest = packagedManifest(authorManifest)

var about = func() struct {
	ID      string `json:"id"`
	Version string `json:"version"`
} {
	var a struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &a); err != nil {
		panic(err)
	}
	return a
}()

// hubConfig is the manifest configuration subset.
type hubConfig struct {
	RequireConfirmation *bool `json:"require_confirmation"`
}

func (c hubConfig) confirmationRequired() bool {
	return c.RequireConfirmation == nil || *c.RequireConfirmation
}

// errCredentialGeneration is returned when a stale credential owner tries to
// persist a token after a newer initialization superseded it.
var errCredentialGeneration = errors.New("credential generation superseded")

// credentialGate serializes generation changes and credential writes. Token
// writes are also serialized per token path so two clients sharing a store
// cannot interleave, while generation checks and writes stay atomic with init.
type credentialGate struct {
	initMu sync.Mutex
	genMu  sync.Mutex
	epoch  *atomic.Uint64

	pathsMu sync.Mutex
	paths   map[string]*sync.Mutex
}

func (g *credentialGate) current() uint64 {
	if g == nil || g.epoch == nil {
		return 0
	}
	return g.epoch.Load()
}

func (g *credentialGate) next() uint64 {
	if g == nil || g.epoch == nil {
		return 0
	}
	g.genMu.Lock()
	defer g.genMu.Unlock()
	return g.epoch.Add(1)
}

func (g *credentialGate) lockToken(path string) func() {
	if g == nil || path == "" {
		return func() {}
	}
	key := filepath.Clean(path)
	g.pathsMu.Lock()
	if g.paths == nil {
		g.paths = map[string]*sync.Mutex{}
	}
	mu := g.paths[key]
	if mu == nil {
		mu = &sync.Mutex{}
		g.paths[key] = mu
	}
	g.pathsMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// ifCurrent runs fn while holding genMu only if gen still owns the gate, so a
// generation bump cannot happen between the check and the write.
func (g *credentialGate) ifCurrent(gen uint64, fn func() error) error {
	if g == nil || g.epoch == nil {
		return fn()
	}
	g.genMu.Lock()
	defer g.genMu.Unlock()
	if g.epoch.Load() != gen {
		return errCredentialGeneration
	}
	return fn()
}

// app holds the hub-side runtime state.
type app struct {
	mu        sync.RWMutex
	epoch     atomic.Uint64
	gate      credentialGate
	gen       uint64
	cfg       hubConfig
	hub       *ext.Hub
	dataDir   string
	audit     *auditLog
	login     *officialLoginSession
	web       *webClient
	open      *openClient
	openLogin *openAuthSession
	openCreds openCredentials

	// now is indirected for tests.
	now func() time.Time
}

// runtime is an immutable-by-generation snapshot of the credential-bearing
// collaborators. It is read under the app lock so a request never observes a
// field while Init replaces it.
type runtime struct {
	cfg       hubConfig
	hub       *ext.Hub
	dataDir   string
	audit     *auditLog
	login     *officialLoginSession
	web       *webClient
	open      *openClient
	openLogin *openAuthSession
	openCreds openCredentials
	gen       uint64
}

func (a *app) snapshot() runtime {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return runtime{
		cfg:       a.cfg,
		hub:       a.hub,
		dataDir:   a.dataDir,
		audit:     a.audit,
		login:     a.login,
		web:       a.web,
		open:      a.open,
		openLogin: a.openLogin,
		openCreds: a.openCreds,
		gen:       a.gen,
	}
}

// install atomically replaces the runtime and returns the previous snapshot so
// its idle connections can be closed outside the lock.
func (a *app) install(next runtime) runtime {
	a.mu.Lock()
	old := runtime{
		cfg:       a.cfg,
		hub:       a.hub,
		dataDir:   a.dataDir,
		audit:     a.audit,
		login:     a.login,
		web:       a.web,
		open:      a.open,
		openLogin: a.openLogin,
		openCreds: a.openCreds,
		gen:       a.gen,
	}
	a.cfg = next.cfg
	a.hub = next.hub
	a.dataDir = next.dataDir
	a.audit = next.audit
	a.login = next.login
	a.web = next.web
	a.open = next.open
	a.openLogin = next.openLogin
	a.openCreds = next.openCreds
	a.gen = next.gen
	a.mu.Unlock()
	return old
}

// closeIdle releases pooled connections of a replaced generation. It must run
// outside a.mu.
func closeIdle(rt runtime) {
	if rt.web != nil {
		rt.web.closeIdle()
	}
	if rt.open != nil {
		rt.open.closeIdle()
	}
	if rt.login != nil {
		rt.login.closeIdle()
	}
}

func newApp() *app {
	a := &app{now: time.Now}
	a.gate.epoch = &a.epoch
	return a
}

// init rebuilds every credential-bearing collaborator for the hub. A rejected
// configuration or missing parameters install an empty runtime and close the
// previous clients so stale credentials/paths are never reused. Concurrent
// initializations are serialized so an older generation cannot install last.
func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("initialize parameters are missing")
	}
	a.gate.initMu.Lock()
	defer a.gate.initMu.Unlock()
	if a.gate.epoch == nil {
		a.gate.epoch = &a.epoch
	}
	now := a.now
	if now == nil {
		now = time.Now
	}
	cfg, err := decodeHubConfig(in.InitializeParams.Config)
	if err != nil {
		gen := a.gate.next()
		old := a.install(runtime{gen: gen})
		closeIdle(old)
		return nil, err
	}
	gen := a.gate.next()
	dataDir := in.Info().DataDir
	audit := newAuditLog(dataDir)
	store := &tokenStore{path: filepath.Join(dataDir, "official-token.json")}
	login := newOfficialLoginSession(dataDir, now, &a.epoch, gen)
	login.gate = &a.gate
	web := newWebClient(store)
	web.gate = &a.gate
	web.gen = gen
	openCreds := openCredentials{
		AppID:     strings.TrimSpace(in.Secrets["alipan_app_id"]),
		AppSecret: strings.TrimSpace(in.Secrets["alipan_app_secret"]),
	}
	open := newOpenClient(openCreds, store)
	open.gate = &a.gate
	open.gen = gen
	openLogin := newOpenAuthSession(open, dataDir, now, &a.epoch, gen)
	openLogin.gate = &a.gate
	old := a.install(runtime{
		cfg:       cfg,
		hub:       hub,
		dataDir:   dataDir,
		audit:     audit,
		login:     login,
		web:       web,
		open:      open,
		openLogin: openLogin,
		openCreds: openCreds,
		gen:       gen,
	})
	closeIdle(old)
	return nil, nil
}

func main() {
	a := newApp()
	ext.Main(ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init:     a.init,
		Namespaces: map[string]ext.Handler{
			"connector": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				return a.handleConnector(ctx, method, params)
			},
		},
	})
}

// dataPath joins a path under the extension data directory. It falls back to a
// temp directory when the hub did not provide one (unit tests / standalone).
func (a *app) dataPath(elem ...string) string {
	a.mu.RLock()
	dir := a.dataDir
	a.mu.RUnlock()
	if dir == "" {
		dir = os.TempDir() + "/persona-alipan"
	}
	return joinPath(append([]string{dir}, elem...)...)
}
