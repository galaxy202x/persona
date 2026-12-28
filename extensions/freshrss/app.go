package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "freshrss"
const pageUI = "freshrss"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient("", "", ""), receipts: newWriteStore("")} }

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("missing FreshRSS initialization parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := in.Config(&cfg); err != nil {
		return nil, err
	}
	username, password := in.Secrets["api_username"], in.Secrets["api_password"]
	if strings.TrimSpace(cfg.InstanceURL) == "" && strings.TrimSpace(username) == "" && strings.TrimSpace(password) == "" {
		// Credentials removed: drop the in-memory client (and its cached session),
		// close its idle connections and clear any hub notifier so no stale
		// credential is ever sent.
		var old *client
		a.mu.Lock()
		old = a.client
		a.client = newClient("", "", "")
		a.hub = nil
		a.receipts = newWriteStore("")
		a.lastOK, a.lastErr = time.Time{}, nil
		a.mu.Unlock()
		closeIdleConnections(old)
		return nil, nil
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	var notifier hubNotifier
	if hub != nil {
		notifier = hub
	}
	next := newClient(base, username, password)
	var old *client
	a.mu.Lock()
	old = a.client
	a.client, a.hub, a.receipts = next, notifier, store
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	closeIdleConnections(old)
	return nil, nil
}

func closeIdleConnections(c *client) {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

// snapshot returns the initialized dependencies under the read lock so request
// handlers never race with an init replacement of the client or store.
func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

func (a *app) api() *client {
	c, _, _ := a.snapshot()
	return c
}

func instanceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	// Reject raw whitespace, control characters and backslashes before parsing
	// so encoded CR/LF or host/path confusion cannot smuggle through.
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n\x00\\") {
		return "", errors.New("FreshRSS API URL must be a clean absolute address")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("FreshRSS API URL must be a clean absolute address")
	}
	for _, r := range u.Path {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("FreshRSS API URL must be a clean absolute address")
		}
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) {
		return "", errors.New("FreshRSS requires HTTPS except on the local machine")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) record(err error) {
	a.recordFor(nil, err)
}

// recordFor only records an error for the client that produced it, so a late
// failure from a replaced client cannot overwrite the new instance's state.
func (a *app) recordFor(c *client, err error) {
	if err != nil && errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if c != nil && a.client != c {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	c := a.client
	state := "ok"
	if c == nil || c.password == "" || c.username == "" {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "FreshRSS 阅读"}
	if a.lastErr != nil {
		message := a.lastErr.Error()
		if c != nil {
			message = c.redact(message)
		}
		out["error"] = clipText(message, 200)
		switch {
		case errors.Is(a.lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(a.lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
	}
	if !a.lastOK.IsZero() {
		out["last_sync"] = a.lastOK
	}
	return out
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := decodeStrictEnvelope(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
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
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		return describeAction(in.Name, in.Args)
	case "actions.do":
		if err := validRequestID(in.RequestID); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return a.doAction(ctx, in.RequestID, in.Name, in.Args)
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
