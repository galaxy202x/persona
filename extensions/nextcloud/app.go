package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "nextcloud"
const pageUI = "files"

type app struct {
	noteDrafts  []*noteDraft
	reviewClock func() time.Time
	noteGate    chan struct{}
	mu          sync.RWMutex
	client      *client
	hub         hubNotifier
	receipts    *writeStore
	lastOK      time.Time
	lastErr     error
}

type hubNotifier interface{ Invalidate(string) error }

type connectorToolsResponse struct {
	Tools []tool `json:"tools"`
}

type connectorTextResponse struct {
	Text string `json:"text"`
}

func newApp() *app { return &app{client: newClient("", "", ""), receipts: newWriteStore("")} }

func toHubNotifier(hub *ext.Hub) hubNotifier {
	if hub == nil {
		return nil
	}
	return hub
}

func closeClientIdle(c *client) {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func (a *app) clearCredentials() {
	a.mu.Lock()
	old := a.client
	a.dropNoteLocked("")
	a.client = newClient("", "", "")
	a.hub = nil
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	closeClientIdle(old)
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if in == nil {
		return nil, errors.New("missing init parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if cfgTrimmed := bytes.TrimSpace(in.InitializeParams.Config); len(cfgTrimmed) > 0 && !bytes.Equal(cfgTrimmed, []byte("null")) {
		if err := checkStrictJSONObject(cfgTrimmed, maxArgsBytes, true); err != nil {
			a.clearCredentials()
			return nil, errors.New("invalid Nextcloud configuration")
		}
		if err := checkTopLevelKeyCase(cfgTrimmed, false, "instance_url"); err != nil {
			a.clearCredentials()
			return nil, errors.New("invalid Nextcloud configuration")
		}
	}
	if err := in.Config(&cfg); err != nil {
		a.clearCredentials()
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		a.clearCredentials()
		return nil, err
	}
	notifier := toHubNotifier(hub)
	if strings.TrimSpace(cfg.InstanceURL) == "" && strings.TrimSpace(in.Secrets["username"]) == "" && strings.TrimSpace(in.Secrets["app_password"]) == "" {
		a.mu.Lock()
		old := a.client
		a.dropNoteLocked("")
		a.client, a.hub, a.receipts = newClient("", "", ""), notifier, store
		a.lastOK, a.lastErr = time.Time{}, nil
		a.mu.Unlock()
		closeClientIdle(old)
		return nil, nil
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		a.clearCredentials()
		return nil, err
	}
	next := newClient(base, in.Secrets["username"], in.Secrets["app_password"])
	next.locale = in.Hub.Locale
	a.mu.Lock()
	old := a.client
	a.dropNoteLocked("")
	a.client, a.hub, a.receipts = next, notifier, store
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	closeClientIdle(old)
	return nil, nil
}

func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

func instanceURL(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", errors.New("Nextcloud instance URL must be valid UTF-8")
	}
	for _, r := range raw {
		if hasUnsafeInlineChar(r) {
			return "", errors.New("Nextcloud instance URL must not contain control characters")
		}
	}
	trimmed := strings.Trim(raw, " ")
	if trimmed == "" || len(trimmed) > 2048 || strings.ContainsAny(trimmed, `?#\`) {
		return "", errors.New("Nextcloud instance URL must be a clean absolute address")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", errors.New("Nextcloud instance URL must be a clean absolute address")
	}
	if strings.HasSuffix(u.Host, ":") || strings.ContainsAny(u.Host, " \t") {
		return "", errors.New("Nextcloud instance URL must be a clean absolute address")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", errors.New("Nextcloud instance URL has an invalid port")
		}
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "." || host == ".." || strings.Contains(host, "%") {
		return "", errors.New("Nextcloud instance URL must be a clean absolute address")
	}
	if scheme != "https" && !(scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1")) {
		return "", errors.New("Nextcloud requires HTTPS except on the local machine")
	}
	rawPath := u.EscapedPath()
	lowerPath := strings.ToLower(rawPath)
	if strings.Contains(lowerPath, "%2e") || strings.Contains(lowerPath, "%2f") || strings.Contains(lowerPath, "%5c") || strings.Contains(lowerPath, "%00") {
		return "", errors.New("Nextcloud instance URL path contains unsafe segments")
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	if cleanPath != "" {
		if !strings.HasPrefix(cleanPath, "/") {
			return "", errors.New("Nextcloud instance URL path is invalid")
		}
		for _, seg := range strings.Split(strings.TrimPrefix(cleanPath, "/"), "/") {
			if seg == "" || seg == "." || seg == ".." || strings.TrimSpace(seg) != seg {
				return "", errors.New("Nextcloud instance URL path contains unsafe segments")
			}
		}
	}
	u.Scheme = scheme
	u.Path = cleanPath
	u.RawPath = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func isServiceHealthError(err error) bool {
	return errors.Is(err, errToken) || errors.Is(err, errRateLimited) || errors.Is(err, errUnavailable) || errors.Is(err, errServer)
}

func affectsConnectionHealth(err error) bool {
	return err == nil || !errors.Is(err, context.Canceled) && isServiceHealthError(err)
}

func (a *app) record(err error) {
	if !affectsConnectionHealth(err) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.recordLocked(err)
}

func (a *app) recordLocked(err error) {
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
	var username, password string
	if a.client != nil {
		username, password = a.client.username, a.client.password
	}
	if a.client == nil || a.client.base == "" || username == "" || password == "" {
		state = "not_configured"
	} else if !validUsername(username) || !validPassword(password) {
		state = "not_signed_in"
	}
	out := map[string]any{"state": state, "account": "Nextcloud 个人文件"}
	if a.lastErr != nil {
		out["error"] = clipText(redactSecrets(a.lastErr.Error(), username, password), 200)
		switch {
		case errors.Is(a.lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(a.lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
	} else if state == "not_signed_in" {
		out["error"] = errToken.Error()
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
	limit := maxConnectorParamBytes
	noteWrite := method == "actions.describe" || method == "actions.do"
	if method == "tools.call" || noteWrite {
		limit = maxNoteInputBytes + (16 << 10)
	}
	if len(raw) > limit {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := checkStrictJSONObject(trimmed, limit, true); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		if err := checkTopLevelKeyCase(trimmed, false, "contribution", "name", "args", "request_id"); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		if err := json.Unmarshal(trimmed, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
	}
	largeNote := method == "tools.call" && in.Name == prepareNoteTool || noteWrite && in.Name == createNoteAction
	if len(raw) > maxConnectorParamBytes && (!largeNote || len(raw)-len(in.Args) > 16<<10) {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	if in.Contribution != "" && in.Contribution != connectorID {
		return nil, ext.NoContribution(in.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return connectorToolsResponse{Tools: readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return connectorTextResponse{Text: text}, nil
	case "actions.list":
		return connectorToolsResponse{Tools: actionTools}, nil
	case "actions.describe":
		return a.describeConnectorNote(in.Name, in.Args)
	case "actions.do":
		if err := validRequestID(in.RequestID); err != nil {
			return nil, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return a.commitConnectorNote(ctx, in.RequestID, in.Name, in.Args)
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
	if out.ID == "" || out.Version == "" {
		panic("invalid embedded extension manifest: missing id or version")
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
