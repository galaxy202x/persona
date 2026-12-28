package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	connectorID = "gtasks"
	pageUI      = "google-tasks"
)

type hubNotifier interface {
	Invalidate(string) error
	AuthChanged() error
}

type app struct {
	mu              sync.RWMutex
	pollMu          sync.Mutex
	loopMu          sync.Mutex
	client          *client
	hub             hubNotifier
	eventHub        assistantEventSender
	receipts        *writeStore
	reminders       *reminderStore
	reminderCfg     reminderConfig
	defaultTaskList string
	timezone        string
	now             func() time.Time
	lastOK          time.Time
	lastErr         error
	lists           []taskList
	listsMore       bool
	listsAt         time.Time
	pollCancel      context.CancelFunc
	pollDone        chan struct{}
}

func newApp() *app {
	ts := newTokenSource(oauthConfig{}, nil)
	return &app{
		client:          newClient(defaultTasksBase, ts),
		receipts:        newWriteStore(""),
		reminders:       newReminderStore(""),
		reminderCfg:     defaultReminderConfig(),
		defaultTaskList: "@default",
		now:             time.Now,
	}
}

func (a *app) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if in == nil {
		return nil, &ext.Error{Code: "invalid", Message: "missing initialize parameters"}
	}
	a.stopReminderLoop()

	dataDir := in.Info().DataDir
	store, err := openWriteStore(dataDir)
	if err != nil {
		return nil, err
	}
	remStore, err := openReminderStore(dataDir)
	if err != nil {
		return nil, err
	}
	var cfg struct {
		DefaultTaskList     string  `json:"default_tasklist"`
		ProactiveReminders  *bool   `json:"proactive_reminders"`
		PollIntervalMinutes *int    `json:"poll_interval_minutes"`
		QuietHours          *string `json:"quiet_hours"`
	}
	_ = in.Config(&cfg)
	defList := strings.TrimSpace(cfg.DefaultTaskList)
	if defList == "" {
		defList = "@default"
	} else if err := validID(defList); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: "invalid default_tasklist configuration"}
	}
	remCfg := parseReminderConfig(cfg.ProactiveReminders, cfg.PollIntervalMinutes, cfg.QuietHours)

	ts := newTokenSource(oauthConfig{
		TokenURL: defaultTokenURL,
		AuthURL:  defaultAuthURL,
		DataDir:  dataDir,
	}, nil)

	a.mu.Lock()
	prevClient := a.client
	a.client = newClient(defaultTasksBase, ts)
	if hub != nil {
		a.hub = hub
		a.eventHub = hub
	} else {
		a.hub = nil
		a.eventHub = nil
	}
	a.receipts = store
	a.reminders = remStore
	a.reminderCfg = remCfg
	a.defaultTaskList = defList
	a.timezone = in.Hub.Timezone
	a.clearListsCacheLocked()
	a.lastOK = time.Time{}
	a.lastErr = nil
	a.mu.Unlock()

	if prevClient != nil && prevClient.auth != nil {
		prevClient.auth.mu.Lock()
		prevClient.auth.gen++
		if prevClient.auth.refreshing != nil {
			prevClient.auth.refreshing.cancel()
			prevClient.auth.refreshing = nil
		}
		prevClient.auth.mu.Unlock()
	}

	if remCfg.Enabled && hub != nil {
		a.startReminderLoop(ctx)
	}
	return nil, nil
}

func (a *app) snapshotClient() *client {
	a.mu.RLock()
	cli := a.client
	a.mu.RUnlock()
	return cli
}

func (a *app) record(err error) {
	a.recordFor(nil, err)
}

func (a *app) recordFor(cli *client, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, errNotFound) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if cli != nil && a.client != cli {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = a.nowTimeLocked(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) nowTimeLocked() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	state := "ok"
	if a.client == nil || a.client.auth == nil || !a.client.auth.hasClientCredentials() {
		state = "not_configured"
	} else if !a.client.configured() {
		state = "not_signed_in"
	}
	out := map[string]any{"state": state, "account": "Google Tasks"}
	if a.lastErr != nil {
		out["error"] = clipText(a.lastErr.Error(), 200)
		switch {
		case errors.Is(a.lastErr, errNotConfigured):
			out["state"] = "not_configured"
		case errors.Is(a.lastErr, errNotConnected), errors.Is(a.lastErr, errAuth):
			out["state"] = "not_signed_in"
		case errors.Is(a.lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case errors.Is(a.lastErr, errServiceDisabled), errors.Is(a.lastErr, errInsufficientScope), errors.Is(a.lastErr, errForbidden):
			out["state"] = "error"
		case state == "ok":
			out["state"] = "error"
		}
	}
	if !a.lastOK.IsZero() {
		out["last_sync"] = a.lastOK
	}
	return out
}

func (a *app) defaultListID() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.defaultTaskList != "" {
		return a.defaultTaskList
	}
	return "@default"
}

func (a *app) clearListsCacheLocked() {
	a.lists, a.listsMore, a.listsAt = nil, false, time.Time{}
}

func (a *app) cachedLists(ctx context.Context) ([]taskList, error) {
	return a.cachedListsFor(ctx, a.snapshotClient())
}

func (a *app) cachedListsFor(ctx context.Context, cli *client) ([]taskList, error) {
	lists, _, err := a.cachedListsWithMoreFor(ctx, cli)
	return lists, err
}

func (a *app) cachedListsWithMoreFor(ctx context.Context, cli *client) ([]taskList, bool, error) {
	if cli == nil {
		return nil, false, errNotConfigured
	}
	a.mu.RLock()
	if a.client == cli && !a.listsAt.IsZero() && a.nowTimeLocked().Sub(a.listsAt) < 2*time.Minute && len(a.lists) > 0 {
		cached := slices.Clone(a.lists)
		more := a.listsMore
		a.mu.RUnlock()
		return cached, more, nil
	}
	a.mu.RUnlock()

	fresh, more, err := cli.listTaskListsWithMore(ctx)
	a.recordFor(cli, err)
	if err != nil {
		return nil, false, err
	}
	a.mu.Lock()
	if a.client == cli {
		a.lists, a.listsMore, a.listsAt = slices.Clone(fresh), more, a.nowTimeLocked()
	}
	a.mu.Unlock()
	return fresh, more, nil
}

func (a *app) noteLocallyCreatedTask(item task) {
	a.mu.RLock()
	rem := a.reminders
	a.mu.RUnlock()
	if rem != nil {
		rem.noteKnownTask(item.TaskListID, item.ID, item.Due, a.nowTime())
	}
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	if len(raw) > 0 {
		if err := decodeEnvelopeJSONObject(raw, maxConnectorParamBytes, &in); err != nil {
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
		if isWriteAction(in.Name) {
			return nil, fmt.Errorf("%s is a write action and requires confirmation via actions.do", in.Name)
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		a.mu.RLock()
		tz := a.timezone
		a.mu.RUnlock()
		r := &ext.UIRequest{UIParams: wire.UIParams{TZ: tz}}
		text, err := a.callTool(ctx, r, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		return a.describe(in.Name, in.Args)
	case "actions.do":
		if !validReceiptID(in.RequestID) {
			return nil, errInvalidReceiptID
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return a.doAction(ctx, in.RequestID, in.Name, in.Args)
	}
	return nil, ext.UnknownMethod("connector." + method)
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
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
	return ext.Program{
		ID:           about.ID,
		Version:      about.Version,
		Manifest:     manifest,
		Init:         a.init,
		UI:           map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		RoutineFacts: map[string]ext.RoutineFactsCollector{routineFactsID: a.collectRoutineFacts},
		Namespaces:   map[string]ext.Handler{"connector": a.connector, "auth": ext.AuthHandler(a)},
	}
}
