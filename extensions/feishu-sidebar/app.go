package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
)

// Config is the extension's configuration (the manifest's form): the hub address the apps and Feishu reach, and the
// default same-site path the page opens with.
type Config struct {
	HubURL string `json:"hub_url,omitempty"`
	Path   string `json:"path,omitempty"`
}

// app is the running extension: the settings, and the hub address they resolve to.
type app struct {
	mu     sync.RWMutex
	cfg    Config
	hubURL string // the hub's public address ("" until the user sets it)
	locale string
}

func newApp() *app { return &app{} }

// init reads the settings. hub_url comes only from the configuration; there is no hub-provided fallback.
func (a *app) init(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	if in == nil {
		return nil, &ext.Error{Code: "invalid", Message: "init parameters required"}
	}
	var cfg Config
	if err := in.Config(&cfg); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	a.mu.Lock()
	a.cfg = cfg
	a.hubURL = strings.TrimSpace(cfg.HubURL)
	a.locale = in.Hub.Locale
	a.mu.Unlock()
	return nil, nil
}

func (a *app) snapshot() (hubURL, defaultPath, locale string) {
	a.mu.RLock()
	hubURL = a.hubURL
	p := strings.TrimSpace(a.cfg.Path)
	locale = a.locale
	a.mu.RUnlock()
	if p == "" {
		p = "/"
	}
	return hubURL, p, locale
}

// defaultPath is the path the page opens with: the setting, or the site root.
func (a *app) defaultPath() string {
	_, p, _ := a.snapshot()
	return p
}

// status answers connector.status from memory: the address is set or not, and whether it and the default path are valid.
func (a *app) status() map[string]any {
	hubURL, defPath, locale := a.snapshot()
	tr := textsFor(locale)
	if hubURL == "" {
		return map[string]any{"state": "not_configured", "error": tr.statusNoHubErr,
			"guide": []string{tr.statusNoHubGuide}}
	}
	if _, _, err := buildLinkFor(hubURL, defPath); err != nil {
		guide := tr.statusBadHubGuide
		if errors.Is(err, errBadPath) {
			guide = tr.pageBadConfigHint
		}
		return map[string]any{"state": "error", "error": tr.formatLinkError(err),
			"guide": []string{guide}}
	}
	return map[string]any{"state": "ok", "account": tr.statusAccount}
}

// connector answers the connector namespace: status and the assistant's tool.
func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var p struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
	}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &p); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
	}
	if p.Contribution != "" && p.Contribution != connectorID {
		return nil, ext.NoContribution(p.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return map[string]any{"tools": tools}, nil
	case "tools.call":
		text, err := a.callTool(ctx, p.Name, p.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	}
	return nil, ext.UnknownMethod("connector." + method)
}
