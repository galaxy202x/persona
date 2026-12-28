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

const connectorID = "zulip"
const pageUI = "zulip"

type app struct {
	mu      sync.RWMutex
	client  *client
	lastOK  time.Time
	lastErr error
}

func newApp() *app { return &app{client: newClient("", "", "")} }

func (a *app) currentClient() *client {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client
}

func (a *app) init(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("Zulip initialization parameters are missing")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := decodeStrictObject(in.InitializeParams.Config, maxArgsBytes, &cfg, false, "instance_url"); err != nil {
		return nil, errors.New("invalid Zulip configuration")
	}
	email := strings.TrimSpace(in.Secrets["api_email"])
	token := strings.TrimSpace(in.Secrets["api_token"])
	baseRaw := strings.TrimSpace(cfg.InstanceURL)
	if baseRaw == "" {
		a.replaceClient(newClient("", "", ""))
		return nil, nil
	}
	base, err := instanceURL(baseRaw)
	if err != nil {
		// Never leave the previous client's credentials reachable after a rejected config change.
		a.replaceClient(newClient("", "", ""))
		return nil, err
	}
	if email == "" || token == "" {
		a.replaceClient(newClient("", "", ""))
		return nil, nil
	}
	a.replaceClient(newClient(base, email, token))
	return nil, nil
}

func (a *app) replaceClient(next *client) {
	a.mu.Lock()
	old := a.client
	a.client = next
	a.lastOK = time.Time{}
	a.lastErr = nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
}

func instanceURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("Zulip instance URL must be a clean absolute address")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) {
		return "", errors.New("Zulip requires HTTPS except on the local machine")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) record(c *client, err error) {
	if a == nil || c == nil {
		return
	}
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, errNotFound)) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != c {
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
	if a.client == nil || a.client.base == "" || a.client.email == "" || a.client.token == "" {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Zulip 未读消息"}
	if a.lastErr != nil {
		out["error"] = clipText(a.lastErr.Error(), 200)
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
	if ctx == nil {
		ctx = context.Background()
	}
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
	}
	if err := decodeConnectorObject(raw, &in); err != nil {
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
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": []tool{}}, nil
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
