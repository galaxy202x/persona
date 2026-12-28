// Command model-relay is a Persona extension that streams model API traffic
// from authenticated Persona devices to a configured upstream while keeping
// the upstream key inside the hub.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = packagedManifest(authorManifest)

// packagedManifest projects the source manifest to the runtime form the hub
// accepts: tags, replaces and icon are source-only fields.
func packagedManifest(raw []byte) []byte {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		panic("invalid embedded persona-extension.json")
	}
	delete(fields, "tags")
	delete(fields, "replaces")
	delete(fields, "icon")
	out, err := json.Marshal(fields)
	if err != nil {
		panic("cannot marshal packaged manifest")
	}
	return out
}

// app holds the hot configuration snapshot, the shared relay handler, and the
// request counters.
type app struct {
	mu        sync.RWMutex
	snap      *snapshot
	counts    *counters
	hubBase   string
	relay     *relay
	initGen   uint64
	stopClose func() bool
}

func newApp() *app {
	a := &app{counts: &counters{}}
	a.relay = newRelay(a.current, a.counts, "")
	return a
}

// current returns the active snapshot for the proxy.
func (a *app) current() *snapshot {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.snap
}

// hubURL returns the hub's own API base URL, used to build the client hint.
func (a *app) hubURL() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.hubBase
}

// init decodes settings and the hub-sealed secret and builds the validated
// snapshot the HTTP handler reads without taking the write lock per request.
// Failed re-initialization fails closed by clearing the active snapshot and
// retiring any pooled upstream transport.
func (a *app) init(ctx context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	if in == nil {
		a.applySnapshot(ctx, invalidSnapshot("configuration is invalid"), "", false)
		return nil, errors.New("initialize params missing")
	}
	var cfg Config
	if err := in.Config(&cfg); err != nil {
		a.applySnapshot(ctx, invalidSnapshot("configuration is invalid"), in.Hub.URL, true)
		return nil, err
	}
	apiKey := in.Secrets["upstream_api_key"]
	snap := buildSnapshot(cfg, apiKey)
	a.applySnapshot(ctx, snap, in.Hub.URL, true)
	return nil, nil
}

func invalidSnapshot(reason string) *snapshot {
	return &snapshot{
		cfg:    (Config{}).normalized(),
		reason: reason,
	}
}

func (a *app) applySnapshot(ctx context.Context, snap *snapshot, hubBase string, setHub bool) {
	a.mu.Lock()
	a.initGen++
	gen := a.initGen
	a.snap = snap
	if setHub {
		a.hubBase = hubBase
	}
	if a.stopClose != nil {
		a.stopClose()
		a.stopClose = nil
	}
	if ctx != nil && ctx.Done() != nil {
		a.stopClose = context.AfterFunc(ctx, func() {
			a.closeIdleForGen(gen)
		})
	}
	toClose := a.relay.detachStaleTransport(snap)
	a.mu.Unlock()

	if toClose != nil {
		toClose.CloseIdleConnections()
	}
}

func (a *app) closeIdleForGen(gen uint64) {
	a.mu.Lock()
	if a.initGen != gen {
		a.mu.Unlock()
		return
	}
	toClose := a.relay.detachStaleTransport(nil)
	a.mu.Unlock()

	if toClose != nil {
		toClose.CloseIdleConnections()
	}
}

// httpHandler returns the relay bound to this app's snapshot source.
func (a *app) httpHandler() http.Handler {
	return a.relay
}

func (a *app) program() ext.Program {
	var m struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	_ = json.Unmarshal(manifest, &m)

	p := ext.Program{
		ID:       m.ID,
		Version:  m.Version,
		Manifest: manifest,
		Init:     a.init,
		UI: map[string]ext.Page{
			"status": {Render: a.renderStatus},
		},
	}
	// The hub only hands the program a socket when runtime.http is declared;
	// guard the wiring so direct program tests never require the environment.
	if ext.Env().Socket != "" {
		p.HTTP = a.httpHandler()
	}
	return p
}

func main() {
	ext.Main(newApp().program())
}
