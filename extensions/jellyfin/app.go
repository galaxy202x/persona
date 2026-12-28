package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "jellyfin"
const pageUI = "watching"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

// hubNotifierFrom normalizes a typed-nil *ext.Hub before storing it in the
// interface: a typed-nil pointer would otherwise make a.hub non-nil and panic
// on the first Invalidate call.
func hubNotifierFrom(hub *ext.Hub) hubNotifier {
	if hub == nil {
		return nil
	}
	return hub
}

// snapshot publishes the current collaborators under the read lock so a
// request never reads a field while init replaces it.
func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

// install atomically swaps runtime state and closes the previous client's idle
// connections so replaced, failed or cleared credentials cannot linger.
func (a *app) install(next *client, hub hubNotifier, store *writeStore) {
	a.mu.Lock()
	old := a.client
	a.client = next
	a.hub = hub
	if store != nil {
		a.receipts = store
	}
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("missing Jellyfin initialization parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := in.Config(&cfg); err != nil {
		a.install(newClient("", ""), hubNotifierFrom(hub), newWriteStore(""))
		return nil, err
	}
	token := ""
	if in.Secrets != nil {
		token = in.Secrets["api_token"]
	}

	// Only a fully empty configuration (no instance URL and no key) means the
	// connector is disabled. A URL without a key is a half configuration, and
	// a key containing whitespace/control characters is invalid; both tear
	// down the previous client before returning an error.
	if cfg.InstanceURL == "" && token == "" {
		a.install(newClient("", ""), hubNotifierFrom(hub), newWriteStore(""))
		return nil, nil
	}
	if token == "" {
		a.install(newClient("", ""), hubNotifierFrom(hub), newWriteStore(""))
		return nil, errors.New("Jellyfin API key is required when an instance URL is configured")
	}
	if err := validateToken(token); err != nil {
		a.install(newClient("", ""), hubNotifierFrom(hub), newWriteStore(""))
		return nil, err
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		a.install(newClient("", ""), hubNotifierFrom(hub), newWriteStore(""))
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		a.install(newClient("", ""), hubNotifierFrom(hub), newWriteStore(""))
		return nil, err
	}
	a.install(newClient(base, token), hubNotifierFrom(hub), store)
	return nil, nil
}

// record reports whether the current connection accepted this outcome.
// Ignore cancellation and results arriving after credential rotation.
// Multi-page reads use the same check before publishing their report.
func (a *app) record(c *client, err error) bool {
	if a == nil || c == nil || errors.Is(err, context.Canceled) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != c {
		return false
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
	return true
}

func (a *app) status() map[string]any {
	// Read the client and its status together in one critical section so a
	// credential swap cannot mix one client's token with another's timestamps.
	a.mu.RLock()
	c := a.client
	token := ""
	configured := false
	if c != nil {
		token = c.token
		configured = c.base != "" && token != ""
	}
	lastOK, lastErr := a.lastOK, a.lastErr
	a.mu.RUnlock()

	state := "ok"
	if !configured {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Jellyfin 继续观看"}
	if lastErr != nil {
		out["error"] = clipText(redactSecrets(lastErr.Error(), token), 200)
		switch {
		case errors.Is(lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
	}
	if !lastOK.IsZero() {
		out["last_sync"] = lastOK
	}
	return out
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	if err := decodeEnvelopeObject(raw, &in); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
	}
	if in.Contribution != "" && in.Contribution != connectorID {
		return nil, ext.NoContribution(in.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return map[string]any{"tools": readTools}, nil
	case "tools.call":
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(callCtx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		return describeAction(in.Name, in.Args)
	case "actions.do":
		if !validRequestID(in.RequestID) {
			return nil, errInvalidRequestID
		}
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return a.doAction(callCtx, in.RequestID, in.Name, in.Args)
	}
	return nil, ext.UnknownMethod("connector." + method)
}

func main() {
	log.SetFlags(0)
	ext.Main(program(newApp()))
}

var about = func() (out struct{ ID, Version string }) {
	if err := json.Unmarshal(manifest, &out); err != nil {
		panic(err)
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
