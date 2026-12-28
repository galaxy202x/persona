package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "memos"
const pageUI = "notes"

type app struct {
	mu       sync.RWMutex
	client   *client
	username string
	creator  string
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
	gen      uint64
}

type appSnapshot struct {
	client   *client
	username string
	creator  string
	hub      hubNotifier
	receipts *writeStore
	gen      uint64
}

type connectorParams struct {
	Contribution string          `json:"contribution"`
	Name         string          `json:"name"`
	Args         json.RawMessage `json:"args"`
	RequestID    string          `json:"request_id"`
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func (a *app) snapshot() appSnapshot {
	if a == nil {
		return appSnapshot{client: newClient("", ""), receipts: newWriteStore("")}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	cli := a.client
	if cli == nil {
		cli = newClient("", "")
	}
	receipts := a.receipts
	if receipts == nil {
		receipts = newWriteStore("")
	}
	return appSnapshot{
		client:   cli,
		username: a.username,
		creator:  a.creator,
		hub:      a.hub,
		receipts: receipts,
		gen:      a.gen,
	}
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("missing init parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
		Username    string `json:"username"`
	}
	if err := in.Config(&cfg); err != nil {
		return nil, err
	}
	token := in.Secrets["access_token"]
	if strings.TrimSpace(cfg.InstanceURL) == "" && strings.TrimSpace(cfg.Username) == "" && strings.TrimSpace(token) == "" {
		a.mu.Lock()
		old := a.client
		a.client = newClient("", "")
		a.username = ""
		a.creator = ""
		a.hub = hub
		a.receipts = newWriteStore("")
		a.lastOK = time.Time{}
		a.lastErr = nil
		a.gen++
		a.mu.Unlock()
		old.closeIdleConnections()
		return nil, nil
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		return nil, err
	}
	if err := validUsername(cfg.Username); err != nil {
		return nil, err
	}
	if err := validAccessToken(token); err != nil {
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	old := a.client
	a.client = newClient(base, token)
	a.client.locale = in.Hub.Locale
	a.username = cfg.Username
	a.creator = "users/" + cfg.Username
	a.hub = hub
	a.receipts = store
	a.lastOK = time.Time{}
	a.lastErr = nil
	a.gen++
	a.mu.Unlock()
	old.closeIdleConnections()
	return nil, nil
}

func (a *app) recordFor(gen uint64, err error) {
	if a == nil {
		return
	}
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errNotFound) || isInputError(err)) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gen != gen {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) status() map[string]any {
	state := "ok"
	var lastErr error
	var lastOK time.Time
	if a == nil {
		state = "not_configured"
	} else {
		a.mu.RLock()
		if a.client == nil || a.client.base == "" || a.client.token == "" || a.username == "" {
			state = "not_configured"
		}
		lastErr, lastOK = a.lastErr, a.lastOK
		a.mu.RUnlock()
	}
	out := map[string]any{"state": state, "account": "Memos 个人笔记"}
	if lastErr != nil {
		out["error"] = clipText(sanitizeSingleLine(lastErr.Error()), 200)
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
	var in connectorParams
	if len(raw) > 0 {
		if err := decodeStrictObject(raw, &in, strictJSONOpts{
			maxBytes:        maxJSONInputBytes,
			allowNull:       true,
			allowUnknown:    true,
			caseFoldTopKeys: true,
		}); err != nil {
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
