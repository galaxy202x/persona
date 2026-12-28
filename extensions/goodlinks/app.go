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
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "goodlinks"
const pageUI = "goodlinks"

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

func toHubNotifier(hub *ext.Hub) hubNotifier {
	// A typed-nil *ext.Hub stored in the interface would be non-nil and panic on
	// the first Invalidate call, so normalize before crossing the interface.
	if hub == nil {
		return nil
	}
	return hub
}

func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

// install atomically swaps runtime state and closes the previous client's idle
// connections so replaced or removed credentials cannot linger.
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

func (a *app) installWithStore(dir string, next *client, hub hubNotifier) error {
	targetPath, err := resolveWriteStorePath(dir)
	if err != nil {
		a.install(newClient("", ""), hub, nil)
		return err
	}
	a.mu.RLock()
	existing := a.receipts
	a.mu.RUnlock()

	var opened *writeStore
	if existing == nil || existing.path != targetPath {
		opened, err = openWriteStore(dir)
		if err != nil {
			a.install(newClient("", ""), hub, nil)
			return err
		}
	}

	a.mu.Lock()
	old := a.client
	if a.receipts == nil || a.receipts.path != targetPath {
		if opened == nil {
			a.mu.Unlock()
			opened, err = openWriteStore(dir)
			if err != nil {
				a.install(newClient("", ""), hub, nil)
				return err
			}
			a.mu.Lock()
			old = a.client
		}
		if a.receipts == nil || a.receipts.path != targetPath {
			a.receipts = opened
		}
	}
	a.client = next
	a.hub = hub
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
	return nil
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil {
		return nil, errors.New("missing application state")
	}
	if in == nil {
		return nil, errors.New("missing initialization parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if rawCfg := bytes.TrimSpace(in.InitializeParams.Config); len(rawCfg) > 0 && !bytes.Equal(rawCfg, []byte("null")) {
		if err := validateSingleObject(rawCfg, maxConfigBytes); err != nil {
			a.install(newClient("", ""), toHubNotifier(hub), nil)
			return nil, errors.New("invalid GoodLinks configuration JSON")
		}
	}
	if err := in.Config(&cfg); err != nil {
		a.install(newClient("", ""), toHubNotifier(hub), nil)
		return nil, err
	}
	token := strings.TrimSpace(in.Secrets["api_token"])
	if token == "" {
		// Empty configuration means disabled: drop the previous client so a
		// removed token cannot keep serving reads or writes.
		a.install(newClient("", ""), toHubNotifier(hub), nil)
		return nil, nil
	}
	if err := validToken(token); err != nil {
		a.install(newClient("", ""), toHubNotifier(hub), nil)
		return nil, err
	}
	rawURL := strings.TrimSpace(cfg.InstanceURL)
	if rawURL == "" {
		rawURL = "http://127.0.0.1:9428"
	}
	base, err := instanceURL(rawURL)
	if err != nil {
		a.install(newClient("", ""), toHubNotifier(hub), nil)
		return nil, err
	}
	if err := a.installWithStore(in.Info().DataDir, newClient(base, token), toHubNotifier(hub)); err != nil {
		return nil, err
	}
	return nil, nil
}

func instanceURL(raw string) (string, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" || !utf8.ValidString(clean) || hasUnsafeRune(clean) || strings.Contains(clean, `\`) {
		return "", errors.New("GoodLinks API URL must be a clean loopback address")
	}
	u, err := url.Parse(clean)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("GoodLinks API URL must be a clean loopback address")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("GoodLinks API must use HTTP or HTTPS")
	}
	if u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1" {
		return "", errors.New("GoodLinks API is local-only; configure a loopback address")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) record(c *client, err error) {
	if a == nil || c == nil || errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Ignore a late result from a client that init has since replaced.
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
	c := a.client
	lastOK, lastErr := a.lastOK, a.lastErr
	a.mu.RUnlock()

	var token string
	configured := false
	if c != nil {
		token = c.token
		configured = c.base != "" && token != ""
	}

	state := "ok"
	if !configured {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "GoodLinks 本地阅读库"}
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
	if len(raw) > maxConnectorParamBytes {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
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
