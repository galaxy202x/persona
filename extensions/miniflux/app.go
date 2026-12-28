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

const connectorID = "miniflux"
const pageUI = "miniflux"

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

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("missing Miniflux initialization parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := in.Config(&cfg); err != nil {
		a.resetClient()
		return nil, err
	}
	secret := in.Secrets["api_key"]
	if strings.TrimSpace(cfg.InstanceURL) == "" && strings.TrimSpace(secret) == "" {
		// Credentials removed: drop the in-memory client, hub notifier and
		// receipts so no stale key is ever sent, and close idle connections.
		a.resetAll()
		return nil, nil
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		// A half configuration with an invalid URL must report the error but
		// must not leave the previous credential live.
		a.resetClient()
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		a.resetClient()
		return nil, err
	}
	var notifier hubNotifier
	if hub != nil {
		notifier = hub
	}
	next := newClient(base, secret)
	a.mu.Lock()
	old := a.client
	a.client, a.hub, a.receipts = next, notifier, store
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	old.close()
	return nil, nil
}

// resetClient drops the credential-bearing client while retaining the
// receipt store; the old transport's idle connections are closed outside the
// lock.
func (a *app) resetClient() {
	a.mu.Lock()
	old := a.client
	a.client = newClient("", "")
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	old.close()
}

// resetAll clears the client, hub notifier and in-memory receipts when the
// credentials are removed entirely.
func (a *app) resetAll() {
	a.mu.Lock()
	old := a.client
	a.client = newClient("", "")
	a.hub = nil
	a.receipts = newWriteStore("")
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	old.close()
}

func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

func instanceURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("Miniflux instance URL must be a clean absolute address")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) {
		return "", errors.New("Miniflux requires HTTPS except on the local machine")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// recordFor records the outcome of a call made with cli. A re-init may have
// replaced a.client while a request was in flight; the stale snapshot must not
// overwrite the current client's status.
func (a *app) recordFor(cli *client, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != cli {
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
	token := ""
	if a.client != nil {
		token = a.client.token
	}
	state := "ok"
	if token == "" {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Miniflux 个人阅读队列"}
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
	if err := decodeStrictEnvelope(raw, &in); err != nil {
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
