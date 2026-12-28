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

const connectorID = "anytype"
const pageUI = "anytype"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
}

type hubNotifier interface{ Invalidate(string) error }

type connectorToolsResponse struct {
	Tools []tool `json:"tools"`
}

type connectorTextResponse struct {
	Text string `json:"text"`
}

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func hubNotifierFrom(hub *ext.Hub) hubNotifier {
	if hub == nil {
		return nil
	}
	return hub
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("missing init parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if cfgTrimmed := bytes.TrimSpace(in.InitializeParams.Config); len(cfgTrimmed) > 0 && !bytes.Equal(cfgTrimmed, []byte("null")) {
		if err := checkStrictJSONObject(cfgTrimmed, maxArgsBytes, true); err != nil {
			return nil, errors.New("invalid Anytype configuration")
		}
		if err := checkTopLevelKeyCase(cfgTrimmed, false, "instance_url"); err != nil {
			return nil, errors.New("invalid Anytype configuration")
		}
	}
	if err := in.Config(&cfg); err != nil {
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	apiKey := strings.TrimSpace(in.Secrets["api_key"])
	if apiKey == "" {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.client, a.hub, a.receipts = newClient("", ""), hubNotifierFrom(hub), store
		a.lastOK, a.lastErr = time.Time{}, nil
		return nil, nil
	}
	if strings.TrimSpace(cfg.InstanceURL) == "" {
		cfg.InstanceURL = "http://127.0.0.1:31009"
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.client, a.hub, a.receipts = newClient(base, apiKey), hubNotifierFrom(hub), store
	a.lastOK, a.lastErr = time.Time{}, nil
	return nil, nil
}

func instanceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !utf8.ValidString(trimmed) {
		return "", errors.New("Anytype API URL must be valid UTF-8")
	}
	for _, r := range trimmed {
		if hasUnsafeInlineChar(r) {
			return "", errors.New("Anytype API URL must not contain control characters")
		}
	}
	if trimmed == "" || len(trimmed) > 2048 || strings.ContainsAny(trimmed, `?#\`) {
		return "", errors.New("Anytype API URL must be a clean absolute address")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", errors.New("Anytype API URL must be a clean absolute address")
	}
	if strings.HasSuffix(u.Host, ":") || strings.ContainsAny(u.Host, " \t") {
		return "", errors.New("Anytype API URL must be a clean absolute address")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", errors.New("Anytype API URL has an invalid port")
		}
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "." || host == ".." || strings.Contains(host, "%") {
		return "", errors.New("Anytype API URL must be a clean absolute address")
	}
	if scheme != "https" && !(scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1")) {
		return "", errors.New("Anytype requires HTTPS except on the local machine")
	}
	rawPath := u.EscapedPath()
	lowerPath := strings.ToLower(rawPath)
	if strings.Contains(lowerPath, "%2e") || strings.Contains(lowerPath, "%2f") || strings.Contains(lowerPath, "%5c") || strings.Contains(lowerPath, "%00") {
		return "", errors.New("Anytype API URL path contains unsafe segments")
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	if cleanPath != "" {
		if !strings.HasPrefix(cleanPath, "/") {
			return "", errors.New("Anytype API URL path is invalid")
		}
		for _, seg := range strings.Split(strings.TrimPrefix(cleanPath, "/"), "/") {
			if seg == "" || seg == "." || seg == ".." || strings.TrimSpace(seg) != seg {
				return "", errors.New("Anytype API URL path contains unsafe segments")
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

func (a *app) record(err error) {
	if a == nil {
		return
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || !isServiceHealthError(err) {
			return
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) recordFor(c *client, err error) {
	if a == nil || c == nil {
		return
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || !isServiceHealthError(err) {
			return
		}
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

func (a *app) deps() (*client, hubNotifier, *writeStore) {
	if a == nil {
		return newClient("", ""), nil, nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	c, hub, receipts := a.client, a.hub, a.receipts
	if c == nil {
		c = newClient("", "")
	}
	return c, hub, receipts
}

func (a *app) status() map[string]any {
	state := "ok"
	var token string
	var lastErr error
	var lastOK time.Time
	if a == nil {
		state = "not_configured"
	} else {
		a.mu.RLock()
		if a.client != nil {
			token = a.client.token
		}
		if a.client == nil || a.client.base == "" || token == "" {
			state = "not_configured"
		} else if !validAPIKey(token) {
			state = "not_signed_in"
		}
		lastErr = a.lastErr
		lastOK = a.lastOK
		a.mu.RUnlock()
	}
	out := map[string]any{"state": state, "account": "Anytype 本地知识库"}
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
	} else if state == "not_signed_in" {
		out["error"] = errToken.Error()
	}
	if !lastOK.IsZero() {
		out["last_sync"] = lastOK
	}
	return out
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if a == nil {
		return nil, errors.New("Anytype extension is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	if len(raw) > maxConnectorParamBytes {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := checkStrictJSONObject(trimmed, maxConnectorParamBytes, true); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		if err := checkTopLevelKeyCase(trimmed, false, "contribution", "name", "args", "request_id"); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		if err := json.Unmarshal(trimmed, &in); err != nil {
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
		return describeAction(in.Name, in.Args)
	case "actions.do":
		if err := validRequestID(in.RequestID); err != nil {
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
