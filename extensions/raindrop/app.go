package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

type app struct {
	mu        sync.RWMutex
	api       *apiClient
	defaultID int64
	hub       hubNotifier

	lastOK  time.Time
	lastErr error
	cols    []collection
	colsAt  time.Time

	receipts *saveStore
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app {
	return &app{api: newAPIClient(defaultAPIBase, ""), receipts: newSaveStore("")}
}

// snapshot publishes the current collaborators under the read lock so a request
// never reads a field while init replaces it.
func (a *app) snapshot() (*apiClient, hubNotifier, *saveStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.api, a.hub, a.receipts
}

func (a *app) defaultCollectionID() int64 {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.defaultID
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("Raindrop initialization parameters are missing")
	}
	var cfg struct {
		DefaultCollection string `json:"default_collection"`
	}
	if err := in.Config(&cfg); err != nil {
		return nil, fmt.Errorf("configuration: %w", err)
	}
	id, err := strconv.ParseInt(cfg.DefaultCollection, 10, 64)
	if cfg.DefaultCollection != "" && (err != nil || id < -1) {
		return nil, errors.New("default_collection must be -1, 0 or a positive collection ID")
	}
	token := strings.TrimSpace(in.Secrets["access_token"])
	if err := validateToken(token); err != nil {
		return nil, err
	}
	store, err := openSaveStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	// Keep the interface nil when the hub pointer is nil; assigning a typed-nil
	// *ext.Hub directly would make a.hub != nil and panic on Invalidate.
	var notifier hubNotifier
	if hub != nil {
		notifier = hub
	}
	a.mu.Lock()
	old := a.api
	a.api = newAPIClient(defaultAPIBase, token)
	a.defaultID, a.hub, a.receipts = id, notifier, store
	a.cols, a.colsAt = nil, time.Time{}
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil {
		old.close()
	}
	return nil, nil
}

// record stores the result only when it belongs to the current API client, so a
// call still in flight across credential rotation cannot overwrite new state.
func (a *app) record(c *apiClient, err error) {
	if a == nil || c == nil || errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.api != c {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) read[T any](c *apiClient, fn func() (T, error)) (T, error) {
	result, err := fn()
	a.record(c, err)
	return result, err
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	state := "ok"
	if a.api == nil || strings.TrimSpace(a.api.token) == "" {
		state = "not_configured"
	}
	result := map[string]any{"state": state, "account": "Raindrop 个人书签"}
	if a.lastErr != nil {
		result["error"] = clipText(a.lastErr.Error(), 200)
		if errors.Is(a.lastErr, errBadToken) {
			result["state"] = "not_signed_in"
		} else if errors.Is(a.lastErr, errRateLimited) {
			result["state"] = "rate_limited"
		} else if state == "ok" {
			result["state"] = "error"
		}
	}
	if !a.lastOK.IsZero() {
		result["last_sync"] = a.lastOK
	}
	return result
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	trimmedParams := bytes.TrimSpace(raw)
	if len(trimmedParams) > maxConnectorBytes {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	// The hub sends a single JSON null for parameter-less calls; the old decoder
	// accepted it. Only that exact null is skipped: "null {}", non-objects and
	// duplicate/case-folded keys still fail strict decoding.
	if len(trimmedParams) > 0 && !bytes.Equal(trimmedParams, []byte("null")) {
		if err := decodeStrictJSONObject(raw, &in, strictJSONOptions{allowUnknown: true, exactStructKeys: true}); err != nil {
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
		return map[string]any{"tools": tools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": []tool{saveTool}}, nil
	case "actions.describe":
		if in.Name != saveTool.Name {
			return nil, fmt.Errorf("unknown action %q", in.Name)
		}
		return a.describeSave(in.Args)
	case "actions.do":
		if in.Name != saveTool.Name {
			return nil, fmt.Errorf("unknown action %q", in.Name)
		}
		if !validRequestID(in.RequestID) {
			return nil, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		item, err := a.saveOnce(ctx, in.RequestID, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": "Saved to Raindrop:\n" + formatBookmark(item), "message_ref": strconv.FormatInt(item.ID, 10)}, nil
	}
	return nil, ext.UnknownMethod("connector." + method)
}

func clipText(s string, limit int) string {
	r := []rune(s)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return s
}

func randomID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func pageLink(id int64) string {
	return "https://app.raindrop.io/my/0/item/" + url.PathEscape(strconv.FormatInt(id, 10)) + "/preview"
}
