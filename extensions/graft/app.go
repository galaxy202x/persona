package main

import (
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

const (
	connectorID = "graft"
	pageUI      = "graft"
)

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	gen      uint64
	lastOK   time.Time
	lastErr  error
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app {
	return &app{client: newClient("", ""), receipts: newWriteStore("")}
}

func closeIdleClient(c *client) {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

// clearCredentials fences in-flight status updates and drops the active client
// after credential removal or a rejected init. The caller closes the old client.
func (a *app) clearCredentials() *client {
	a.mu.Lock()
	defer a.mu.Unlock()
	oldClient := a.client
	a.gen++
	a.client = newClient("", "")
	a.hub = nil
	a.lastOK = time.Time{}
	a.lastErr = nil
	return oldClient
}

func (a *app) snapshot() (*client, hubNotifier, *writeStore, uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts, a.gen
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("Graft initialization parameters are missing")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := in.Config(&cfg); err != nil {
		closeIdleClient(a.clearCredentials())
		return nil, err
	}
	instance := strings.TrimSpace(cfg.InstanceURL)
	token := strings.TrimSpace(in.Secrets["access_token"])
	if instance == "" && token == "" {
		closeIdleClient(a.clearCredentials())
		return nil, nil
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		closeIdleClient(a.clearCredentials())
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		closeIdleClient(a.clearCredentials())
		return nil, err
	}
	var notifier hubNotifier
	if hub != nil {
		notifier = hub
	}
	a.mu.Lock()
	oldClient := a.client
	a.gen++
	a.client = newClient(base, token)
	a.hub = notifier
	a.receipts = store
	a.lastOK = time.Time{}
	a.lastErr = nil
	a.mu.Unlock()
	closeIdleClient(oldClient)
	return nil, nil
}

func instanceURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("Graft instance URL must be a clean absolute address")
	}
	host := u.Hostname()
	if u.Scheme != "https" && !(u.Scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1")) {
		return "", errors.New("Graft requires HTTPS except on the local machine")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) record(gen uint64, err error) {
	if err != nil && errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if gen != a.gen {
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
	state := "ok"
	token := ""
	if a.client == nil || a.client.token == "" || a.client.base == "" {
		state = "not_configured"
	} else {
		token = a.client.token
	}
	out := map[string]any{"state": state, "account": "Graft 冲突雷达与合并证明"}
	if a.lastErr != nil {
		out["error"] = clipText(redactSecrets(a.lastErr.Error(), token), 200)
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
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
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
		if len(in.RequestID) == 0 || len(in.RequestID) > 128 || strings.TrimSpace(in.RequestID) == "" {
			return nil, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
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
	return ext.Program{
		ID:         about.ID,
		Version:    about.Version,
		Manifest:   manifest,
		Init:       a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector},
	}
}
