package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type retryHub struct {
	*testHub
	config      assistantwire.InboxConfig
	unavailable atomic.Bool
}

func (hub *retryHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == assistantwire.InboxConfigMethod {
		if hub.unavailable.Load() {
			return nil, errors.New("unavailable")
		}
		return json.Marshal(hub.config)
	}
	return hub.testHub.AppCall(ctx, call)
}

type retryStore struct {
	*failingReconcileStore
	spaces map[string]string
	hub    *retryHub
	saving chan struct{}
	resume chan struct{}
}

func (store *retryStore) ConversationSpaces(_ context.Context, ids []string) (map[string]string, error) {
	notes := map[string]string{}
	for _, id := range ids {
		if space, ok := store.spaces[id]; ok {
			notes[id] = space
		}
	}
	return notes, nil
}

func (store *retryStore) PutInboxItem(ctx context.Context, id string, data []byte, updated time.Time, done *time.Time) error {
	if id == "lost" {
		return errors.New("storage unavailable")
	}
	if store.saving != nil && !store.hub.unavailable.Load() {
		close(store.saving)
		<-store.resume
	}
	store.hub.unavailable.Store(true)
	return store.failingReconcileStore.PutInboxItem(ctx, id, data, updated, done)
}

func retryFixture(t *testing.T, enabled bool) (*assistant.Service, *retryStore) {
	t.Helper()
	hub := &retryHub{testHub: &testHub{}, config: assistantwire.InboxConfig{
		Agent:      assistantwire.InboxAgentConfig{Enabled: enabled, Concurrency: 1},
		Visibility: &assistantwire.InboxVisibilityConfig{DirectChats: true},
	}}
	store := &retryStore{failingReconcileStore: &failingReconcileStore{items: map[string][]byte{}}, hub: hub}
	store.spaces = map[string]string{}
	past := time.Now().UTC().Add(-time.Hour)
	for _, id := range []string{"first", "second", "closed", "running", "suggested", "lost", "hidden", "private", "mixed", "legacy"} {
		item := assistant.InboxItem{ID: id, Last: "1", Source: "mail", Kind: "mail", UpdatedAt: past,
			Agent:    &assistant.InboxAgent{State: assistant.AgentFailed, MachineID: "server", SessionID: id},
			Handling: &assistantwire.InboxHandling{State: assistant.HandlingFailed}}
		switch id {
		case "closed":
			item.DoneAt = &past
		case "running":
			item.Agent.State = assistant.AgentRunning
		case "suggested":
			item.Suggestion = &assistant.InboxSuggestion{Kind: "reply", Text: "ready", Version: 1}
		case "hidden":
			item.VisibilityExcluded = true
		case "private":
			item.Source, item.Kind = "lark", assistant.KindDM
		case "mixed":
			item.VisibilityContentRefs = []assistantwire.InboxMergeRef{{ID: "private", Source: "lark"}}
		case "legacy":
			item.Handling, item.Agent.SessionID = nil, ""
		}
		store.items[id], _ = json.Marshal(item)
		store.spaces[id] = ""
	}
	return assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}}), store
}

func postRetry(service *assistant.Service, role, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/bulk", strings.NewReader(body))
	request.Header.Set(assistant.RoleHeader, role)
	response := httptest.NewRecorder()
	service.ServeHTTP(response, request)
	return response
}

func TestInboxBulkRetry(t *testing.T) {
	service, store := retryFixture(t, true)
	response := postRetry(service, "full", `{"action":"retry","items":[{"id":"second","version":"old"}],"ids":["first","first","second","lost","private","hidden","absent","closed","running","suggested","legacy"]}`)
	var out struct {
		Action                 string
		Changed                []assistant.InboxItem
		IDs, Unchanged, Failed []string
		Skipped                []struct{ ID, Reason string }
		Undo                   any
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &out) != nil || out.Action != "retry" || out.Undo != nil ||
		!slices.Equal(out.IDs, []string{"first", "legacy"}) || len(out.Changed) != 2 || out.Changed[0].Handling.State != assistant.HandlingLooking ||
		!slices.Equal(out.Unchanged, []string{"closed", "running", "suggested"}) || !slices.Equal(out.Failed, []string{"lost"}) ||
		!slices.Equal(out.Skipped, []struct{ ID, Reason string }{{"second", "changed"}, {"private", "missing"}, {"hidden", "missing"}, {"absent", "missing"}}) {
		t.Fatalf("%d %s", response.Code, response.Body)
	}
	var saved assistant.InboxItem
	if err := json.Unmarshal(store.items["first"], &saved); err != nil || saved.Agent.DeferredAt == nil || saved.Agent.HasReadyPending() || !saved.Agent.HasRetryNote() {
		t.Fatalf("retry bypassed wake admission: %s", store.items["first"])
	}
	store.hub.unavailable.Store(false)
	replay := postRetry(service, "full", `{"action":"retry","ids":["first","legacy","lost"]}`)
	if replay.Code != 200 || !strings.Contains(replay.Body.String(), `"unchanged":["first","legacy"]`) || !strings.Contains(replay.Body.String(), `"failed":["lost"]`) {
		t.Fatalf("replay or rollback: %s", replay.Body)
	}
}

func TestInboxBulkRetryGuards(t *testing.T) {
	service, store := retryFixture(t, false)
	const body = `{"action":"retry","ids":["first"]}`
	for _, role := range []string{"answer", "extension", "unknown"} {
		if got := postRetry(service, role, body); got.Code != 403 {
			t.Fatalf("%s: %d %s", role, got.Code, got.Body)
		}
	}
	if got := postRetry(service, "full", body); got.Code != 200 || !strings.Contains(got.Body.String(), `"reason":"disabled"`) {
		t.Fatalf("disabled: %d %s", got.Code, got.Body)
	}
	store.hub.unavailable.Store(true)
	if got := postRetry(service, "full", body); got.Code != 503 {
		t.Fatalf("cached settings: %d %s", got.Code, got.Body)
	}
}

func TestInboxBulkRetryDuringSave(t *testing.T) {
	service, store := retryFixture(t, true)
	store.saving, store.resume = make(chan struct{}), make(chan struct{})
	const body = `{"action":"retry","ids":["first","second","mixed"]}`
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- postRetry(service, "full", body) }()
	select {
	case <-store.saving:
	case <-time.After(5 * time.Second):
		close(store.resume)
		t.Fatal("no write started")
	}
	second := postRetry(service, "full", body)
	close(store.resume)
	saved := <-first
	if saved.Code != 200 || !strings.Contains(saved.Body.String(), `"ids":["first","second"]`) || !strings.Contains(saved.Body.String(), `{"id":"mixed","reason":"missing"}`) ||
		second.Code != 200 || !strings.Contains(second.Body.String(), `"changed":[]`) {
		t.Fatalf("first %s, duplicate %s", saved.Body, second.Body)
	}
	for _, id := range []string{"first", "second"} {
		var item assistant.InboxItem
		if err := json.Unmarshal(store.items[id], &item); err != nil || item.Agent.DeferredAt == nil || item.Agent.HasReadyPending() || len(item.Agent.Pending) != 1 {
			t.Fatalf("unexpected wake: %s", store.items[id])
		}
	}
}

func TestInboxBulkRetryFilter(t *testing.T) {
	service, _ := retryFixture(t, true)
	if got := postRetry(service, "full", `{"action":"retry","items":`+bulkItems(1001)+`}`); got.Code != 413 {
		t.Fatalf("limit: %d", got.Code)
	}
	got := postRetry(service, "full", `{"action":"retry","filter":{},"as_of":"2000-01-01T00:00:00Z"}`)
	if got.Code != 200 || strings.Count(got.Body.String(), `"reason":"changed"`) != 4 || strings.Contains(got.Body.String(), "private") || strings.Contains(got.Body.String(), "hidden") {
		t.Fatalf("filter: %d %s", got.Code, got.Body)
	}
}

type unavailableSpaces struct{ *retryStore }

func (*unavailableSpaces) ConversationSpaces(context.Context, []string) (map[string]string, error) {
	return nil, errors.New("space lookup unavailable")
}

func TestInboxBulkRetryPrivateSessionLookupFailure(t *testing.T) {
	_, fixture := retryFixture(t, true)
	store := &unavailableSpaces{fixture}
	service := assistant.New(assistant.Options{Hub: store.hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	response := postRetry(service, "full", `{"action":"retry","ids":["first","second"]}`)
	var out struct {
		Skipped []struct{ ID, Reason string }
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &out) != nil ||
		!slices.Equal(out.Skipped, []struct{ ID, Reason string }{{"first", "missing"}, {"second", "missing"}}) || store.hub.unavailable.Load() {
		t.Fatalf("private sessions must not be written: %s", response.Body)
	}
}

func TestInboxBulkRetryUnknownSession(t *testing.T) {
	service, store := retryFixture(t, true)
	store.items = map[string][]byte{"first": store.items["first"]}
	delete(store.spaces, "first")
	explicit := postRetry(service, "full", `{"action":"retry","ids":["first"]}`)
	filtered := postRetry(service, "full", `{"action":"retry","filter":{},"as_of":"2099-01-01T00:00:00Z"}`)
	if explicit.Code != 200 || !strings.Contains(explicit.Body.String(), `"skipped":[{"id":"first","reason":"missing"}]`) ||
		filtered.Code != 200 || strings.Contains(filtered.Body.String(), "first") || store.hub.unavailable.Load() {
		t.Fatalf("unknown session exposed or written: %s / %s", explicit.Body, filtered.Body)
	}
}

func TestInboxBulkRetryLinkedAgentConcurrency(t *testing.T) {
	for _, state := range []string{"stopped", "missing"} {
		t.Run(state, func(t *testing.T) {
			hub := newInboxModelTestHub()
			hub.concurrency = 1
			_, store := retryFixture(t, true)
			store.items, store.spaces = map[string][]byte{}, map[string]string{}
			now := time.Now().UTC().Add(-time.Minute)
			ids := []string{"first", "second"}
			for _, id := range ids {
				child := "child-" + id
				seedFailedInboxItem(t, store.failingReconcileStore, id, id, now)
				item := readStoredInboxItem(t, store.failingReconcileStore, id)
				item.Chain = append(item.Chain, assistant.InboxChainEntry{Kind: assistant.ChainAgent, At: now,
					Link: &assistant.InboxChainLink{Type: assistant.LinkSession, MachineID: "server", SessionID: child}})
				store.items[id], _ = json.Marshal(item)
				hub.sessions["server"] = append(hub.sessions["server"], proto.Session{MachineID: "server", SessionID: id, Assistant: true,
					Agent: "claude", Launcher: "claude", Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}})
				if state == "stopped" {
					hub.sessions["server"] = append(hub.sessions["server"], proto.Session{MachineID: "server", SessionID: child, Status: proto.StatusIdle, UpdatedAt: now})
				} else {
					store.spaces[child] = ""
				}
			}
			seedInboxAgentModelSetting(t, store.failingReconcileStore, assistantwire.ModelBinding{Provider: "launcher.claude"})
			service := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: t.Logf})
			response := postRetry(service, "full", `{"action":"retry","ids":["first","second"]}`)
			if response.Code != 200 || !strings.Contains(response.Body.String(), `"ids":["first","second"]`) {
				t.Fatal(response.Body.String())
			}
			waitUntil(t, 5*time.Second, "one admitted retry and one held after child resolution", func() bool {
				held := 0
				for _, id := range ids {
					item := readStoredInboxItem(t, store.failingReconcileStore, id)
					if item.Handling.State != assistant.HandlingLooking {
						return false
					}
					if item.Agent.DeferredAt != nil && !item.Agent.HasReadyPending() && item.Agent.HasRetryNote() {
						held++
					}
				}
				hub.mu.Lock()
				defer hub.mu.Unlock()
				return held == 1 && len(hub.sentParams) == 1 && hub.startCalls == 0
			})
		})
	}
}

func TestInboxBulkRetryFilterRespectsConcurrency(t *testing.T) {
	hub := newInboxModelTestHub()
	hub.concurrency = 1
	store := &failingReconcileStore{items: map[string][]byte{}}
	for _, id := range []string{"first", "second"} {
		seedFailedInboxItem(t, store, id, "", time.Now().UTC().Add(-time.Minute))
	}
	seedInboxAgentModelSetting(t, store, assistantwire.ModelBinding{Provider: "launcher.claude"})
	service := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: t.Logf})
	cutoff := time.Now().UTC().Format(time.RFC3339Nano)
	response := postRetry(service, "full", `{"action":"retry","filter":{"tier":"action"},"as_of":"`+cutoff+`"}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"ids":["first","second"]`) {
		t.Fatalf("expected both items to be accepted: %s", response.Body)
	}
	waitUntil(t, 5*time.Second, "one running item and one queued retry", func() bool {
		states := map[string]int{}
		for _, id := range []string{"first", "second"} {
			item := readStoredInboxItem(t, store, id)
			states[item.Agent.State]++
		}
		return states[assistant.AgentRunning] == 1 && states[assistant.AgentQueued] == 1
	})
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if hub.startCalls != 1 {
		t.Fatalf("expected one start at capacity one, got %d", hub.startCalls)
	}
}
