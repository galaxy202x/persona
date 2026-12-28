package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	connectorID       = "mattermost"
	pageUI            = "mattermost"
	maxInstanceURLLen = 2048
)

type app struct {
	mu      sync.RWMutex
	client  *client
	gen     uint64
	lastOK  time.Time
	lastErr error
	// hub names the user's current time zone; timezone is the one given at start, for when it cannot be asked.
	hub      zoneSource
	timezone string
}

type toolsListResult struct {
	Tools []tool `json:"tools"`
}

type toolCallResult struct {
	Text string `json:"text"`
}

func newApp() *app { return &app{client: newClient("", "")} }

func (a *app) currentClient() *client {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("missing Mattermost initialization parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := decodeStrictJSONObject(in.InitializeParams.Config, &cfg, strictJSONOptions{
		maxBytes:         maxConfigBytes,
		allowEmpty:       true,
		allowNullAsEmpty: true,
		allowUnknown:     true,
	}); err != nil {
		return nil, err
	}
	token, err := parseToken(in.Secrets["api_token"])
	if err != nil {
		return nil, err
	}
	var base string
	if strings.TrimSpace(cfg.InstanceURL) != "" || token != "" {
		base, err = instanceURL(cfg.InstanceURL)
		if err != nil {
			return nil, err
		}
	}
	nextClient := newClient(base, token)
	a.mu.Lock()
	oldClient := a.client
	a.client = nextClient
	a.gen++
	a.lastOK = time.Time{}
	a.lastErr = nil
	a.timezone = in.Hub.Timezone
	if hub != nil {
		a.hub = hub
	} else {
		a.hub = nil
	}
	a.mu.Unlock()
	if oldClient != nil && oldClient.http != nil {
		oldClient.http.CloseIdleConnections()
	}
	return nil, nil
}

func instanceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxInstanceURLLen || !utf8.ValidString(trimmed) {
		return "", errors.New("Mattermost instance URL must be a clean absolute address")
	}
	if strings.ContainsAny(trimmed, "?#\\") {
		return "", errors.New("Mattermost instance URL must be a clean absolute address")
	}
	if strings.ContainsFunc(trimmed, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) || isLineSeparator(r)
	}) {
		return "", errors.New("Mattermost instance URL must be a clean absolute address")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || strings.HasSuffix(u.Host, ":") ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || u.RawPath != "" {
		return "", errors.New("Mattermost instance URL must be a clean absolute address")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.Contains(host, "%") {
		return "", errors.New("Mattermost instance URL must be a clean absolute address")
	}
	if port := u.Port(); port != "" {
		for i := range len(port) {
			if port[i] < '0' || port[i] > '9' {
				return "", errors.New("Mattermost instance URL port is invalid")
			}
		}
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return "", errors.New("Mattermost instance URL port is invalid")
		}
	}
	addr, addrErr := netip.ParseAddr(host)
	if addrErr == nil {
		unmapped := addr.Unmap()
		if unmapped.IsUnspecified() || unmapped.IsLinkLocalUnicast() || unmapped.IsLinkLocalMulticast() || unmapped.IsMulticast() {
			return "", errors.New("Mattermost instance URL points to a disallowed network address")
		}
	}
	isLoopback := host == "localhost" || (addrErr == nil && !addr.Is4In6() && addr.IsLoopback() && (addr.Is6() || (addr.As4()[1] == 0 && addr.As4()[2] == 0 && addr.As4()[3] == 1)))
	if scheme != "https" && !(scheme == "http" && isLoopback) {
		return "", errors.New("Mattermost requires HTTPS except on the local machine")
	}
	escapedLower := strings.ToLower(u.EscapedPath())
	if strings.Contains(escapedLower, "%2f") || strings.Contains(escapedLower, "%5c") || strings.Contains(escapedLower, "%2e") {
		return "", errors.New("Mattermost instance URL path is invalid")
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", errors.New("Mattermost instance URL must not contain path traversal segments")
		}
	}
	u.Scheme = scheme
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) record(c *client, err error) {
	if a == nil || errors.Is(err, context.Canceled) || errors.Is(err, errNotConfigured) {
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
	state := "ok"
	var tok string
	var tokenInvalid bool
	var lastErr error
	var lastOK time.Time
	if a == nil {
		state = "not_configured"
	} else {
		a.mu.RLock()
		if a.client == nil || !a.client.configured() {
			state = "not_configured"
		} else {
			tok = a.client.token
		}
		tokenInvalid = a.client != nil && a.client.tokenInvalid
		lastErr = a.lastErr
		lastOK = a.lastOK
		a.mu.RUnlock()
	}
	out := map[string]any{"state": state, "account": "Mattermost 未读消息"}
	if tokenInvalid {
		out["state"] = "not_signed_in"
		out["error"] = errInvalidToken.Error()
		return out
	}
	if lastErr != nil {
		out["error"] = clipText(redactSecrets(lastErr.Error(), tok), 200)
		switch {
		case errors.Is(lastErr, errToken), errors.Is(lastErr, errInvalidToken):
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
	if a == nil {
		return nil, errors.New("Mattermost extension is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
	}
	if len(raw) > 0 {
		if err := decodeStrictJSONObject(raw, &in, strictJSONOptions{
			maxBytes:         maxConnectorParamBytes,
			allowEmpty:       true,
			allowNullAsEmpty: true,
			allowUnknown:     true,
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
		return toolsListResult{Tools: readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return toolCallResult{Text: text}, nil
	case "actions.list":
		return toolsListResult{Tools: []tool{}}, nil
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
