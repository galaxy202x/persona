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
	"github.com/nwverse/persona/sdk/go/wire"
)

const connectorID = "linear"
const pageUI = "linear"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
	teams    []team
	teamsAt  time.Time
	ws       workspace
	wsAt     time.Time
	cache    map[string]cached
	focus    *focusIssue
	sync     *todoSync
}

// cached is a short-lived read the page reuses while one moves between tabs; writes drop it.
type cached struct {
	at  time.Time
	val any
}

const (
	cacheTTL  = 45 * time.Second
	cacheMost = 64
)

// focusIssue is the issue the owner handed to the assistant from the page (linear_focus).
type focusIssue struct {
	ID, Identifier, Title, URL string
	At                         time.Time
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app {
	a := &app{client: newClient(apiURL, ""), receipts: newWriteStore("")}
	a.sync = a.newSync(newSyncStore(""), nil)
	return a
}

func (a *app) api() *client {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client
}

func (a *app) writeReceipts() *writeStore {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.receipts
}

func (a *app) notifyPage() {
	a.mu.RLock()
	hub := a.hub
	a.mu.RUnlock()
	if hub != nil {
		_ = hub.Invalidate(pageUI)
	}
}

func (a *app) newSync(store *syncStore, hub todoHub) *todoSync {
	return &todoSync{store: store, hub: hub, now: time.Now,
		client: a.api,
		teams:  a.teamsRead,
		changed: func() {
			a.invalidate()
			a.notifyPage()
		}}
}

func (a *app) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	var notifier hubNotifier
	if hub != nil {
		notifier = hub
	}
	a.mu.Lock()
	prev := a.sync
	oldClient := a.client
	a.client, a.hub, a.receipts = newClient(apiURL, in.Secrets["api_key"]), notifier, store
	a.lastOK, a.lastErr = time.Time{}, nil
	a.teams, a.teamsAt = nil, time.Time{}
	a.ws, a.wsAt, a.cache = workspace{}, time.Time{}, nil
	env := ext.Env()
	var todos todoHub
	if h, err := newHubTodos(cmpOr(in.Hub.URL, env.HubURL), cmpOr(in.Hub.Token, env.HubToken)); err == nil {
		todos = h
	}
	a.sync = a.newSync(openSyncStore(in.Info().DataDir), todos)
	a.sync.parentCtx = ctx
	if hub != nil {
		a.sync.sent = ledger(hub)
	}
	nextSync := a.sync
	a.mu.Unlock()
	if oldClient != nil && oldClient.http != nil {
		oldClient.http.CloseIdleConnections()
	}
	if prev != nil {
		prev.stopKick()
	}
	if ctx != nil {
		context.AfterFunc(ctx, nextSync.stopKick)
	}
	return nil, nil
}

// ledger records the sync's writes in the hub's sent-as-user ledger. Best effort, as the hub
// defines it: the write has happened by then.
func ledger(hub *ext.Hub) func(context.Context, syncLink, string, string) {
	return func(ctx context.Context, l syncLink, what, text string) {
		target := map[string]json.RawMessage{"issue": mustJSON(l.Identifier), "todo": mustJSON(l.TodoID), "change": mustJSON(what)}
		_ = hub.RecordSent(ctx, wire.ConnectorSentRecordParams{Contribution: connectorID, Target: target, Text: text,
			Summary: "Linear " + l.Identifier + " · " + what, MessageRef: l.IssueID, Setting: syncJob})
	}
}

func (a *app) record(err error) {
	if err != nil && errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

// invalidate drops cached reads after a write so the next render shows it.
func (a *app) invalidate() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cache, a.teamsAt, a.wsAt = nil, time.Time{}, time.Time{}
}

// cachedRead returns a recent result for key, or loads and remembers it.
func cachedRead[T any](a *app, key string, load func() (T, error)) (T, error) {
	a.mu.RLock()
	c, ok := a.cache[key]
	a.mu.RUnlock()
	if ok && time.Since(c.at) < cacheTTL {
		if v, ok := c.val.(T); ok {
			return v, nil
		}
	}
	v, err := load()
	a.record(err)
	if err != nil {
		return v, err
	}
	a.mu.Lock()
	if a.cache == nil || len(a.cache) >= cacheMost {
		a.cache = map[string]cached{}
	}
	a.cache[key] = cached{at: time.Now(), val: v}
	a.mu.Unlock()
	return v, nil
}

// workspaceRead returns viewer, members, labels, project statuses, open projects, current
// and upcoming cycles and initiatives, cached for two minutes.
func (a *app) workspaceRead(ctx context.Context) (workspace, error) {
	a.mu.RLock()
	ws, at := a.ws, a.wsAt
	a.mu.RUnlock()
	if !at.IsZero() && time.Since(at) < 2*time.Minute {
		return ws, nil
	}
	ws, err := a.api().meta(ctx)
	a.record(err)
	if err != nil {
		return workspace{}, err
	}
	a.mu.Lock()
	a.ws, a.wsAt = ws, time.Now()
	a.mu.Unlock()
	return ws, nil
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	state := "ok"
	if a.client.key == "" {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Linear 分配给我的工作项"}
	if a.lastErr != nil {
		out["error"] = clipText(sanitizeSecret(a.lastErr.Error(), a.client.key), 200)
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

func (a *app) todoSync() *todoSync {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.sync
}

func (a *app) event(_ context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "todo.changed" {
		var e wire.TodoChangedEvent
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, err
		}
		a.todoSync().heard(e.ID, e.What)
	}
	if method == "leader.changed" {
		var e wire.LeaderChangedEvent
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, err
		}
		a.todoSync().heardDirection(e.ID)
	}
	return nil, nil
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
		UI: map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Schedules: map[string]ext.ScheduleRunner{syncJob: func(ctx context.Context, _ *ext.Hub, _ wire.ScheduleRunParams) (wire.ScheduleRunResult, error) {
			if err := a.todoSync().run(ctx); err != nil {
				return wire.ScheduleRunResult{}, &ext.Error{Code: "sync_" + syncErrorCode(err), Message: err.Error()}
			}
			return wire.ScheduleRunResult{}, nil
		}},
		Namespaces: map[string]ext.Handler{"connector": a.connector, "event": a.event}}
}
