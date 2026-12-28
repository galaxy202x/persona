package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

const inboxTwinPath = "/api/v1/settings/inbox-twin"

func TestInboxTwinMachineHTTP(t *testing.T) {
	ctx := t.Context()
	manager := newTestManager(t)
	manager.store = &batchInboxStore{memStore: newMemStore()}
	manager.cfg.Inbox.Agent.Machine = "original"
	addAvailabilityMachine(t, manager, "offline", proto.NodeInfo{})
	var changes []assistantwire.InboxTwinChanged
	captureTwinChanges(t, manager, &changes)
	request := twinHTTP(t, manager)
	check := func(body, want string) {
		t.Helper()
		request(body, map[string]any{"machine": want})
		cfg, err := manager.readInboxConfig(ctx, assistantwire.InboxConfigParams{Cached: true})
		if err != nil || cfg.Agent.Machine != want || cfg.Agent.Enabled {
			t.Fatalf("%s: config %+v, error %v", body, cfg.Agent, err)
		}
		if body != "" {
			if len(changes) != 1 || changes[0].Machine == nil || *changes[0].Machine != want {
				t.Fatalf("expected one notification for %q: %+v", want, changes)
			}
			changes = nil
		}
	}
	check("", "original")
	rejectTwinPatches(t, manager, `{"enabled":true,"machine":null}`, `{"enabled":true,"machine":false}`,
		`{"enabled":true,"machine":1}`, `{"enabled":true,"machine":"unknown"}`, `{"enabled":true,"machine":" "}`)
	if len(changes) != 0 {
		t.Fatalf("invalid patches emitted changes: %+v", changes)
	}
	check("", "original")
	check(`{"machine":"offline"}`, "offline")
	check(`{"concurrency":2}`, "offline")
	check("", "offline")
	check(`{"machine":""}`, "")
	check("", "")
	if manager.cfg.Inbox.Agent.Machine != "original" {
		t.Fatal("changed file config")
	}
}

func TestInboxTwinMachineConfirmation(t *testing.T) {
	ctx := t.Context()
	manager := newTestManager(t)
	manager.store = newMemStore()
	computer := newMachine(manager, MachineConfig{ID: "desk", Name: "Office"})
	manager.byID["desk"] = computer
	manager.machines = append(manager.machines, computer)
	var changes []assistantwire.InboxTwinChanged
	captureTwinChanges(t, manager, &changes)
	set := func(value string) error {
		_, err := manager.personaSettings(ctx, "example", "example", json.RawMessage(`{"action":"set","key":"inbox.agent.machine","value":`+value+`}`))
		return err
	}
	var allow bool
	cards := 0
	hubOf(manager).answer = func(card proto.Interaction) proto.Resolution {
		cards++
		var preview struct{ Before, After, Note string }
		if card.DecisionClass != proto.DecisionInPerson || json.Unmarshal(card.ToolInput, &preview) != nil ||
			preview.Before != manager.twinMachineLabel("") || preview.After != "Office (desk)" || !strings.Contains(preview.Note, preview.Before) {
			t.Fatalf("unexpected confirmation: %+v %s", card, card.ToolInput)
		}
		return proto.Resolution{Allow: &allow}
	}
	if set(`"Office"`) == nil || set(`null`) == nil || set(`""`) != nil || cards != 0 {
		t.Fatal("invalid or unchanged machine must not prompt")
	}
	if err := set(`"desk"`); err != nil || len(changes) != 0 || cards != 1 {
		t.Fatalf("denial: %v, changes %+v, cards %d", err, changes, cards)
	}
	allow = true
	if err := set(`"desk"`); err != nil || len(changes) != 1 || cards != 2 {
		t.Fatalf("approval: %v, changes %+v, cards %d", err, changes, cards)
	}
	got, err := manager.personaSettings(ctx, "example", "example", json.RawMessage(`{"action":"get","key":"inbox.agent.machine"}`))
	if err != nil || got != "Office (desk)" {
		t.Fatalf("get: %q, %v", got, err)
	}
}

func TestInboxTwinSettingsHTTP(t *testing.T) {
	ctx := t.Context()
	h := newTestManager(t)
	store := &batchInboxStore{memStore: newMemStore()}
	h.store = store
	h.cfg.Inbox.Agent.Enabled = true
	h.cfg.Inbox.Agent.Concurrency = 3
	var notifications []bool
	h.opts.Assistant = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != assistantwire.MethodInboxTwinChanged {
			t.Fatalf("unexpected method %q", method)
		}
		var change assistantwire.InboxTwinChanged
		if err := json.Unmarshal(raw, &change); err != nil {
			t.Fatal(err)
		}
		cfg, err := h.readInboxConfig(ctx, assistantwire.InboxConfigParams{Cached: true})
		if err != nil || cfg.Agent.Enabled != change.Enabled {
			t.Fatalf("notification before commit: config %v, change %v, error %v", cfg.Agent.Enabled, change.Enabled, err)
		}
		notifications = append(notifications, change.Enabled)
		return json.RawMessage(`{}`), nil
	}
	mux := h.routes()
	check := func(method, body string, enabled bool, source string, writable bool) {
		t.Helper()
		code, out := call(t, mux, method, inboxTwinPath, h.cfg.Token, body)
		if code != http.StatusOK || out["enabled"] != enabled || out["source"] != source ||
			out["writable"] != writable || out["restart_required"] != false {
			t.Fatalf("%s %s: %d %v", method, body, code, out)
		}
		cfg, err := h.readInboxConfig(ctx, assistantwire.InboxConfigParams{Cached: true})
		if err != nil || cfg.Agent.Enabled != enabled || cfg.Agent.Concurrency != 3 || !h.cfg.Inbox.Agent.Enabled {
			t.Fatalf("live config: %+v, file config: %+v, error: %v", cfg.Agent, h.cfg.Inbox.Agent, err)
		}
		if !strings.Contains(h.twinState(ctx), map[bool]string{true: "the AI twin is on", false: "the AI twin is off"}[enabled]) {
			t.Fatalf("wrong twin description: %s", h.twinState(ctx))
		}
		if (h.withTwinOff(ctx, "rule") == "rule") != enabled {
			t.Fatalf("wrong twin note for enabled=%v: %s", enabled, h.withTwinOff(ctx, "rule"))
		}
	}
	check(http.MethodGet, "", true, "config", true)
	before := store.calls.Load()
	if _, err := h.readInboxConfig(ctx, assistantwire.InboxConfigParams{Cached: true}); err != nil || store.calls.Load() != before || before == 0 {
		t.Fatal("expected cached batch")
	}
	change, err := h.textSetting(ctx, json.RawMessage(`"Updated"`), "Rules", h.inboxRules, "inbox.rules")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := change.apply(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if cfg, err := h.readInboxConfig(ctx, assistantwire.InboxConfigParams{Cached: true}); err != nil || cfg.Rules != "Updated" {
		t.Fatalf("stale rules: %q %v", cfg.Rules, err)
	}
	check(http.MethodPut, `{"enabled":false}`, false, "database", true)
	check(http.MethodGet, "", false, "database", true)
	check(http.MethodPut, `{"enabled":true}`, true, "database", true)
	if len(notifications) != 2 || notifications[0] || !notifications[1] {
		t.Fatalf("switch notifications: %v", notifications)
	}
	for _, body := range []string{"", "null", "true", "{}", `{"enabled":null}`, `{"enabled":"false"}`,
		`{"enabled":1}`, `{"enabled":false,"extra":true}`, `{"enabled":false}{}`} {
		code, out := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, body)
		if code != http.StatusBadRequest {
			t.Errorf("accepted invalid value %q: %d %v", body, code, out)
		}
	}
	if code, _ := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":false}`+strings.Repeat(" ", 1024)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body returned %d", code)
	}
	if len(notifications) != 2 {
		t.Fatalf("invalid request changed the switch: %v", notifications)
	}
	check(http.MethodGet, "", true, "database", true)
	h.store = nil
	check(http.MethodGet, "", true, "config", false)
	code, out := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":false}`)
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_read_only" {
		t.Fatalf("PUT without database: %d %v", code, out)
	}
}

type inboxTwinFailStore struct{ Store }

func (inboxTwinFailStore) PutSetting(context.Context, string, any) error {
	return errors.New("fixture write failure")
}

func TestInboxTwinSettingsStoreFailure(t *testing.T) {
	h := newTestManager(t)
	h.store = inboxTwinFailStore{newMemStore()}
	h.opts.Assistant = func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		t.Fatal("the assistant was notified about an uncommitted change")
		return nil, nil
	}
	mux := h.routes()
	code, out := call(t, mux, http.MethodPut, inboxTwinPath, h.cfg.Token, `{"enabled":true}`)
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_unavailable" {
		t.Fatalf("PUT on write failure: %d %v", code, out)
	}
	h.store = newMemStore()
	if err := h.store.PutSetting(t.Context(), inboxTwinKey, "invalid"); err != nil {
		t.Fatal(err)
	}
	code, out = call(t, mux, http.MethodGet, inboxTwinPath, h.cfg.Token, "")
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_unavailable" {
		t.Fatalf("GET on invalid stored state: %d %v", code, out)
	}
	if _, err := h.inboxConfigView(t.Context()); err == nil {
		t.Fatal("a corrupt setting looked like a successful configuration read")
	}
}

func TestInboxTwinSettingsPostgresPersistsAcrossReload(t *testing.T) {
	database, _ := tokenRecordOn(t)
	ctx := t.Context()
	t.Cleanup(func() {
		for _, key := range []string{inboxTwinKey, inboxTwinMachineKey} {
			var old json.RawMessage
			if _, err := database.TakeSetting(context.Background(), key, &old); err != nil {
				t.Error(err)
			}
		}
	})
	h := newTestManager(t)
	h.store = database
	if got, err := h.inboxTwin(ctx); err != nil || got.Enabled || got.Source != "config" {
		t.Fatalf("unset switch: %+v, %v", got, err)
	}
	addAvailabilityMachine(t, h, "desk", proto.NodeInfo{})
	twinHTTP(t, h)(`{"enabled":true,"machine":"desk"}`, map[string]any{"enabled": true, "machine": "desk"})

	reopened, err := db.Open(ctx, os.Getenv(dbtest.Env), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reloaded := newTestManager(t)
	reloaded.store = reopened
	cfg, err := reloaded.inboxConfigView(ctx)
	if err != nil || !cfg.Agent.Enabled || cfg.Agent.Machine != "desk" || reloaded.cfg.Inbox.Agent.Enabled {
		t.Fatalf("stored override after reload: %+v, %v", cfg.Agent, err)
	}
	if got, err := reloaded.personaSettings(ctx, "", "", json.RawMessage(`{"action":"get","key":"inbox.agent.enabled"}`)); err != nil || got != "true" {
		t.Fatalf("persona_settings get: %s, %v", got, err)
	}
}

func TestInboxTwinToolRequiresApproval(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	approved, cards := false, 0
	hubOf(h).answer = func(ix proto.Interaction) proto.Resolution {
		if ix.ToolName != "persona_settings" || ix.Kind != proto.IxPermission {
			t.Fatalf("wrong card: %+v", ix)
		}
		cards++
		return proto.Resolution{Allow: &approved}
	}
	args := json.RawMessage(`{"action":"set","key":"inbox.agent.enabled","value":true}`)
	for _, allow := range []bool{false, true} {
		approved = allow
		if _, err := h.personaSettings(t.Context(), "example", "example", args); err != nil {
			t.Fatal(err)
		}
		if state, err := h.inboxTwin(t.Context()); err != nil || state.Enabled != allow {
			t.Fatalf("after approval=%v: %+v %v", allow, state, err)
		}
	}
	if cards != 2 {
		t.Fatalf("approval cards: %d, want 2", cards)
	}
}

func captureTwinChanges(t *testing.T, h *Manager, changes *[]assistantwire.InboxTwinChanged) {
	h.opts.Assistant = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method != assistantwire.MethodInboxTwinChanged {
			t.Fatalf("unexpected method %q", method)
		}
		var change assistantwire.InboxTwinChanged
		if err := json.Unmarshal(raw, &change); err != nil {
			t.Fatal(err)
		}
		*changes = append(*changes, change)
		return json.RawMessage(`{}`), nil
	}
}

type batchInboxStore struct {
	*memStore
	calls atomic.Int64
}

func (s *batchInboxStore) Settings(_ context.Context, keys []string) (map[string]json.RawMessage, error) {
	s.calls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]json.RawMessage)
	for _, k := range keys {
		if v, ok := s.settings[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func twinHTTP(t *testing.T, manager *Manager) func(string, map[string]any) {
	mux := manager.routes()
	return func(body string, want map[string]any) {
		t.Helper()
		method := http.MethodPut
		if body == "" {
			method = http.MethodGet
		}
		code, out := call(t, mux, method, inboxTwinPath, manager.cfg.Token, body)
		if code != http.StatusOK {
			t.Fatalf("%s %s: %d %v", method, body, code, out)
		}
		for key, expected := range want {
			if got, found := out[key]; !found || got != expected {
				t.Fatalf("%s %s: %s = %v, want %v (response %v)", method, body, key, got, expected, out)
			}
		}
	}
}

func rejectTwinPatches(t *testing.T, manager *Manager, bodies ...string) {
	t.Helper()
	mux := manager.routes()
	for _, body := range bodies {
		if code, out := call(t, mux, http.MethodPut, inboxTwinPath, manager.cfg.Token, body); code != http.StatusBadRequest {
			t.Errorf("accepted invalid body %s: %d %v", body, code, out)
		}
	}
}

func checkCorruptTwin(t *testing.T, key string, bad int) {
	t.Helper()
	manager := newTestManager(t)
	manager.store = newMemStore()
	if err := manager.store.PutSetting(t.Context(), key, bad); err != nil {
		t.Fatal(err)
	}
	code, out := call(t, manager.routes(), http.MethodGet, inboxTwinPath, manager.cfg.Token, "")
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_unavailable" {
		t.Fatalf("corrupt %s returned %d %v", key, code, out)
	}
}

func TestInboxTwinAutoStartAgentSettingsHTTPAndConfig(t *testing.T) {
	ctx := t.Context()
	h := newTestManager(t)
	h.store = newMemStore()
	h.cfg.Inbox.Agent.Enabled = true
	var notifications []assistantwire.InboxTwinChanged
	captureTwinChanges(t, h, &notifications)
	check := twinHTTP(t, h)

	check("", map[string]any{"enabled": true, "auto_start_agent": false, "auto_start_delay_minutes": float64(5), "source": "config"})

	check(`{"auto_start_agent":true,"auto_start_delay_minutes":0}`,
		map[string]any{"enabled": true, "auto_start_agent": true, "auto_start_delay_minutes": float64(0), "source": "database"})
	cfg, err := h.inboxConfigView(ctx)
	if err != nil || !cfg.Agent.Enabled || !cfg.Agent.AutoStartAgent || cfg.Agent.AutoStartDelayMinutes == nil || *cfg.Agent.AutoStartDelayMinutes != 0 {
		t.Fatalf("inboxConfigView after delay 0: %+v, err=%v", cfg.Agent, err)
	}
	if cfg.Agent.EffectiveAutoStartDelayMinutes() != 0 {
		t.Fatalf("EffectiveAutoStartDelayMinutes = %d, want 0", cfg.Agent.EffectiveAutoStartDelayMinutes())
	}

	// Legacy PUT with only enabled preserves auto_start_agent and delay=0.
	check(`{"enabled":false}`, map[string]any{"enabled": false, "auto_start_agent": true, "auto_start_delay_minutes": float64(0)})

	// Partial PUT updating delay to 60 preserves enabled and auto_start_agent.
	check(`{"auto_start_delay_minutes":60}`, map[string]any{"enabled": false, "auto_start_agent": true, "auto_start_delay_minutes": float64(60)})

	if len(notifications) != 3 {
		t.Fatalf("notifications count = %d, want 3", len(notifications))
	}
	if !notifications[0].AutoStartAgent || notifications[0].AutoStartDelayMinutes == nil || *notifications[0].AutoStartDelayMinutes != 0 {
		t.Fatalf("first notification lost delay=0: %+v", notifications[0])
	}
	if notifications[1].Enabled || !notifications[1].AutoStartAgent || notifications[1].AutoStartDelayMinutes == nil || *notifications[1].AutoStartDelayMinutes != 0 {
		t.Fatalf("second notification lost preserved fields: %+v", notifications[1])
	}
	if notifications[2].AutoStartDelayMinutes == nil || *notifications[2].AutoStartDelayMinutes != 60 {
		t.Fatalf("third notification delay mismatch: %+v", notifications[2])
	}

	// Reject out-of-range, null, fractional, or wrong-typed auto-start fields.
	rejectTwinPatches(t, h,
		`{"auto_start_agent":null}`, `{"auto_start_agent":"true"}`,
		`{"auto_start_delay_minutes":null}`, `{"auto_start_delay_minutes":-1}`,
		`{"auto_start_delay_minutes":61}`, `{"auto_start_delay_minutes":5.5}`,
		`{"auto_start_delay_minutes":"5"}`,
		`{"enabled":true,"auto_start_delay_minutes":99}`,
	)
	if len(notifications) != 3 {
		t.Fatalf("invalid requests emitted notifications: %+v", notifications)
	}

	// Corrupt stored delay fails closed.
	if err := h.store.PutSetting(ctx, inboxTwinAutoStartDelayKey, 999); err != nil {
		t.Fatal(err)
	}
	code, out := call(t, h.routes(), http.MethodGet, inboxTwinPath, h.cfg.Token, "")
	if code != http.StatusServiceUnavailable || out["code"] != "inbox_twin_unavailable" {
		t.Fatalf("GET on corrupt delay: %d %v", code, out)
	}
}

func TestInboxTwinAutoStartConfigZeroDefault(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	zero := 0
	h.cfg.Inbox.Agent.Enabled = true
	h.cfg.Inbox.Agent.AutoStartAgent = true
	h.cfg.Inbox.Agent.AutoStartDelayMinutes = &zero
	got, err := h.inboxTwin(t.Context())
	if err != nil || !got.Enabled || !got.AutoStartAgent || got.AutoStartDelayMinutes != 0 || got.Source != "config" {
		t.Fatalf("config zero delay: %+v, err=%v", got, err)
	}
}

func TestInboxTwinAutoStartSelfSettingsRequireApproval(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	approveTwinSettings(t, h,
		`{"action":"set","key":"inbox.agent.auto_start_agent","value":true}`,
		`{"action":"set","key":"inbox.agent.auto_start_delay_minutes","value":0}`,
	)
	state, err := h.inboxTwin(t.Context())
	if err != nil || !state.AutoStartAgent || state.AutoStartDelayMinutes != 0 {
		t.Fatalf("after self_settings: %+v, err=%v", state, err)
	}
	gotBool, err := h.personaSettings(t.Context(), "", "", json.RawMessage(`{"action":"get","key":"inbox.agent.auto_start_agent"}`))
	if err != nil || gotBool != "true" {
		t.Fatalf("get auto_start_agent = %q, err=%v", gotBool, err)
	}
	gotDelay, err := h.personaSettings(t.Context(), "", "", json.RawMessage(`{"action":"get","key":"inbox.agent.auto_start_delay_minutes"}`))
	if err != nil || gotDelay != "0" {
		t.Fatalf("get auto_start_delay_minutes = %q, err=%v", gotDelay, err)
	}
}

func TestInboxTwinOffHoursConcurrencyDebounceHTTP(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	cfgOffDelay := 2
	h.cfg.Inbox.Agent.Enabled = true
	h.cfg.Inbox.Agent.Concurrency = 3
	h.cfg.Inbox.Agent.AutoStartOffHoursDelayMinutes = &cfgOffDelay
	var notifications []assistantwire.InboxTwinChanged
	captureTwinChanges(t, h, &notifications)
	check := twinHTTP(t, h)
	ctx := t.Context()

	check("",
		map[string]any{"auto_start_off_hours_only": false, "auto_start_off_hours_delay_minutes": float64(2), "concurrency": float64(3), "group_debounce_seconds": float64(0)})

	check(`{"auto_start_agent":true,"auto_start_off_hours_only":true,"auto_start_off_hours_delay_minutes":1,"concurrency":5,"group_debounce_seconds":30}`,
		map[string]any{"auto_start_off_hours_only": true, "auto_start_off_hours_delay_minutes": float64(1), "concurrency": float64(5), "group_debounce_seconds": float64(30)})
	cfg, err := h.inboxConfigView(ctx)
	if err != nil || !cfg.Agent.AutoStartOffHoursOnly || cfg.Agent.AutoStartOffHoursDelayMinutes == nil ||
		*cfg.Agent.AutoStartOffHoursDelayMinutes != 1 || cfg.Agent.Concurrency != 5 || cfg.Agent.GroupDebounceSeconds != 30 {
		t.Fatalf("inboxConfigView = %+v, err=%v", cfg.Agent, err)
	}

	// Clearing auto_start_off_hours_delay_minutes with null overrides manager.json config back to nil.
	check(`{"auto_start_off_hours_delay_minutes":null}`, map[string]any{"auto_start_off_hours_delay_minutes": nil, "concurrency": float64(5)})
	cfg, err = h.inboxConfigView(ctx)
	if err != nil || cfg.Agent.AutoStartOffHoursDelayMinutes != nil {
		t.Fatalf("expected nil off-hours delay after null clear, got %+v err=%v", cfg.Agent, err)
	}

	// Boundary values: off-hours delay 0, concurrency 1, debounce 120 and 0.
	check(`{"auto_start_off_hours_delay_minutes":0,"concurrency":1,"group_debounce_seconds":120}`,
		map[string]any{"auto_start_off_hours_delay_minutes": float64(0), "concurrency": float64(1), "group_debounce_seconds": float64(120)})

	if len(notifications) != 3 {
		t.Fatalf("notifications = %d, want 3", len(notifications))
	}
	if !notifications[0].AutoStartOffHoursOnly || notifications[0].Concurrency != 5 ||
		notifications[0].GroupDebounceSeconds == nil || *notifications[0].GroupDebounceSeconds != 30 {
		t.Fatalf("first notification mismatch: %+v", notifications[0])
	}
	if notifications[1].AutoStartOffHoursDelayMinutes != nil {
		t.Fatalf("second notification should carry nil off-hours delay: %+v", notifications[1])
	}
	if notifications[2].AutoStartOffHoursDelayMinutes == nil || *notifications[2].AutoStartOffHoursDelayMinutes != 0 ||
		notifications[2].Concurrency != 1 || notifications[2].GroupDebounceSeconds == nil || *notifications[2].GroupDebounceSeconds != 120 {
		t.Fatalf("third notification mismatch: %+v", notifications[2])
	}

	// Reject invalid values for all new fields.
	rejectTwinPatches(t, h,
		`{"auto_start_off_hours_only":null}`, `{"auto_start_off_hours_only":"true"}`,
		`{"auto_start_off_hours_delay_minutes":-1}`, `{"auto_start_off_hours_delay_minutes":61}`,
		`{"auto_start_off_hours_delay_minutes":"1"}`,
		`{"concurrency":null}`, `{"concurrency":0}`,
		`{"concurrency":6}`, `{"concurrency":"2"}`,
		`{"group_debounce_seconds":null}`, `{"group_debounce_seconds":-1}`,
		`{"group_debounce_seconds":121}`, `{"group_debounce_seconds":"30"}`,
	)
	if len(notifications) != 3 {
		t.Fatalf("invalid requests emitted notifications: %+v", notifications)
	}

	// Corrupt stored values fail closed.
	checkCorruptTwin(t, inboxTwinConcurrencyKey, 99)
	checkCorruptTwin(t, inboxTwinGroupDebounceKey, 999)
	checkCorruptTwin(t, inboxTwinAutoStartOffHoursDelayKey, 99)
}

func TestInboxTwinPolicyConcurrencySelfSettingsRequireApproval(t *testing.T) {
	h := newTestManager(t)
	h.store = newMemStore()
	approveTwinSettings(t, h,
		`{"action":"set","key":"inbox.agent.auto_start_off_hours_only","value":true}`,
		`{"action":"set","key":"inbox.agent.auto_start_off_hours_delay_minutes","value":1}`,
		`{"action":"set","key":"inbox.agent.concurrency","value":4}`,
		`{"action":"set","key":"inbox.agent.group_debounce_seconds","value":30}`,
		`{"action":"set","key":"inbox.agent.auto_start_off_hours_delay_minutes","value":null}`,
	)
	state, err := h.inboxTwin(t.Context())
	if err != nil || !state.AutoStartOffHoursOnly || state.AutoStartOffHoursDelayMinutes != nil ||
		state.Concurrency != 4 || state.GroupDebounceSeconds != 30 {
		t.Fatalf("final state = %+v, err=%v", state, err)
	}
}

func TestInboxTwinSecondLevelDelayDMDebounceAndActiveCooldown(t *testing.T) {
	ctx := t.Context()
	h := newTestManager(t)
	h.store = newMemStore()
	var notifications []assistantwire.InboxTwinChanged
	captureTwinChanges(t, h, &notifications)
	check := twinHTTP(t, h)

	// Defaults: 300s / 5m delay, 0s DM debounce, 180s active chat cooldown.
	check("",
		map[string]any{"auto_start_delay_seconds": float64(300), "auto_start_delay_minutes": float64(5), "dm_debounce_seconds": float64(0), "active_chat_cooldown_seconds": float64(180)})

	// Set 30s sub-minute auto-start delay, 15s DM debounce, and 240s active chat cooldown.
	check(`{"auto_start_delay_seconds":30,"dm_debounce_seconds":15,"active_chat_cooldown_seconds":240}`,
		map[string]any{"auto_start_delay_seconds": float64(30), "auto_start_delay_minutes": float64(0), "dm_debounce_seconds": float64(15), "active_chat_cooldown_seconds": float64(240)})
	if len(notifications) != 1 || notifications[0].AutoStartDelaySeconds == nil || *notifications[0].AutoStartDelaySeconds != 30 ||
		notifications[0].DMDebounceSeconds == nil || *notifications[0].DMDebounceSeconds != 15 ||
		notifications[0].ActiveChatCooldownSeconds == nil || *notifications[0].ActiveChatCooldownSeconds != 240 {
		t.Fatalf("notification = %+v", notifications)
	}

	// Verify inbox.config propagates all three new fields.
	cfgView, err := h.inboxConfigView(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cfgView.Agent.EffectiveAutoStartDelaySeconds() != 30 || cfgView.Agent.EffectiveDMDebounceSeconds() != 15 ||
		cfgView.Agent.EffectiveActiveChatCooldownSeconds() != 240 {
		t.Fatalf("inboxConfigView.Agent = %+v", cfgView.Agent)
	}

	// Legacy minutes-only PUT syncs auto_start_delay_seconds back to minutes * 60.
	check(`{"auto_start_delay_minutes":2}`, map[string]any{"auto_start_delay_minutes": float64(2), "auto_start_delay_seconds": float64(120)})

	// Setting 0 disables active chat cooldown cleanly.
	check(`{"active_chat_cooldown_seconds":0}`, map[string]any{"active_chat_cooldown_seconds": float64(0)})

	// Reject out-of-range and bad types for all three new fields.
	rejectTwinPatches(t, h,
		`{"auto_start_delay_seconds":null}`, `{"auto_start_delay_seconds":-1}`,
		`{"auto_start_delay_seconds":3601}`, `{"auto_start_delay_seconds":"30"}`,
		`{"dm_debounce_seconds":null}`, `{"dm_debounce_seconds":-1}`,
		`{"dm_debounce_seconds":121}`,
		`{"active_chat_cooldown_seconds":null}`, `{"active_chat_cooldown_seconds":-1}`,
		`{"active_chat_cooldown_seconds":1801}`,
	)

	// Corrupt stored values fail closed.
	checkCorruptTwin(t, inboxTwinAutoStartDelaySecondsKey, 9999)
	checkCorruptTwin(t, inboxTwinDMDebounceKey, 999)
	checkCorruptTwin(t, inboxTwinActiveChatCooldownKey, 9999)

	// persona_settings requires owner approval for all three new keys and handles 30s -> 0m transition cleanly.
	approveTwinSettings(t, h,
		`{"action":"set","key":"inbox.agent.auto_start_delay_seconds","value":30}`,
		`{"action":"set","key":"inbox.agent.dm_debounce_seconds","value":20}`,
		`{"action":"set","key":"inbox.agent.active_chat_cooldown_seconds","value":300}`,
		`{"action":"set","key":"inbox.agent.auto_start_delay_minutes","value":0}`,
	)
	state, err := h.inboxTwin(ctx)
	if err != nil || state.AutoStartDelaySeconds != 0 || state.AutoStartDelayMinutes != 0 ||
		state.DMDebounceSeconds != 20 || state.ActiveChatCooldownSeconds != 300 {
		t.Fatalf("final self-settings state = %+v, err=%v", state, err)
	}

	// Same-chat session reuse window defaults to 20 min, accepts 0..60, rejects out-of-range, and requires approval via persona_settings.
	if state.SessionReuseWindowMinutes != assistantwire.DefaultInboxSessionReuseMinutes {
		t.Fatalf("default SessionReuseWindowMinutes = %d, want %d", state.SessionReuseWindowMinutes, assistantwire.DefaultInboxSessionReuseMinutes)
	}
	check(`{"session_reuse_window_minutes":30}`, map[string]any{"session_reuse_window_minutes": float64(30)})
	cfgView, err = h.inboxConfigView(ctx)
	if err != nil || cfgView.Agent.EffectiveSessionReuseWindowMinutes() != 30 {
		t.Fatalf("inboxConfigView.Agent.SessionReuseWindowMinutes = %+v, err=%v", cfgView.Agent.SessionReuseWindowMinutes, err)
	}
	check(`{"session_reuse_window_minutes":0}`, map[string]any{"session_reuse_window_minutes": float64(0)})
	rejectTwinPatches(t, h,
		`{"session_reuse_window_minutes":null}`, `{"session_reuse_window_minutes":-1}`,
		`{"session_reuse_window_minutes":61}`, `{"session_reuse_window_minutes":"20"}`,
	)
	checkCorruptTwin(t, inboxTwinSessionReuseKey, 99)
	approveTwinSettings(t, h, `{"action":"set","key":"inbox.agent.session_reuse_window_minutes","value":25}`)
	state, err = h.inboxTwin(ctx)
	if err != nil || state.SessionReuseWindowMinutes != 25 {
		t.Fatalf("final SessionReuseWindowMinutes = %d, err=%v", state.SessionReuseWindowMinutes, err)
	}
}

func approveTwinSettings(t *testing.T, manager *Manager, payloads ...string) {
	t.Helper()
	cards := 0
	hubOf(manager).answer = func(card proto.Interaction) proto.Resolution {
		if card.ToolName != "persona_settings" || card.Kind != proto.IxPermission || card.DecisionClass != proto.DecisionDirection {
			t.Fatalf("card %d = %+v, want persona_settings permission with DecisionDirection", cards, card)
		}
		cards++
		allow := true
		return proto.Resolution{Allow: &allow}
	}
	for index, payload := range payloads {
		if _, err := manager.personaSettings(t.Context(), "example", "example", json.RawMessage(payload)); err != nil || cards != index+1 {
			t.Fatalf("personaSettings %s: %v, cards = %d, want %d", payload, err, cards, index+1)
		}
	}
}
