//go:build !persona_without_briefing && !persona_core_only

package integration_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

type briefingOmissionHub struct {
	*batchTestHub
	mu          sync.Mutex
	incomplete  bool
	existsCalls int
	existsReply bool
	sentTexts   []string
}

func (h *briefingOmissionHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceSessionsList:
		h.mu.Lock()
		inc := h.incomplete
		h.mu.Unlock()
		h.trustSettingsTestHub.mu.Lock()
		list := append([]proto.Session(nil), h.trustSettingsTestHub.sessions[call.Device]...)
		h.trustSettingsTestHub.mu.Unlock()
		payload := map[string]any{"sessions": list}
		if inc {
			payload["incomplete"] = true
		}
		return json.Marshal(payload)
	case devicewire.MethodSessionsExists:
		h.mu.Lock()
		h.existsCalls++
		exists := h.existsReply
		h.mu.Unlock()
		return json.Marshal(map[string]any{"exists": exists})
	case assistant.DeviceAssistantSend:
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		h.sentTexts = append(h.sentTexts, p.Text)
		h.mu.Unlock()
		return json.RawMessage(`{"session_id":"main-brief-chat"}`), nil
	default:
		return h.batchTestHub.DeviceCall(ctx, call)
	}
}

func TestBriefDirectionsFailsClosedOnIncompleteSnapshot(t *testing.T) {
	ctx := t.Context()
	store := moduleSettingsStore(t)
	if err := store.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{}); err != nil {
		t.Fatal(err)
	}
	baseHub := newBatchTestHub("en", false, assistant.Device{ID: "server", Name: "server", Online: true, Reachable: true})
	now := time.Now().UTC().Truncate(time.Second)
	baseHub.sessions["server"] = []proto.Session{
		{
			MachineID: "server",
			SessionID: "main-brief-chat",
			Assistant: true,
			Status:    proto.StatusIdle,
			State:     proto.StateIdle,
			UpdatedAt: now,
		},
	}
	hub := &briefingOmissionHub{
		batchTestHub: baseHub,
		incomplete:   true,
		existsReply:  false,
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})
	attachBriefingExtensionHost(t, svc, store)

	// Configure main conversation so briefDirections builds the main direction.
	doHTTP := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set(assistant.RoleHeader, "full")
		req.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		return rec
	}
	if rec := doHTTP(http.MethodPut, "/api/v1/assistant", `{"machine_id":"server","main":"main-brief-chat"}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/assistant: %d %s", rec.Code, rec.Body.String())
	}

	// Create an open todo owned by main with an unlisted active coding Agent.
	_, err := svc.CommitInboxTask(ctx, db.TodoRow{
		ID:        "todo_brief_guard",
		Title:     "Investigate cache sync",
		Origin:    "main-brief-chat",
		CreatedAt: now.Add(-10 * time.Minute),
		UpdatedAt: now.Add(-10 * time.Minute),
	}, func(ctx context.Context, row db.TodoRow) error { return store.CreateTodo(ctx, row) })
	if err != nil {
		t.Fatalf("CommitInboxTask: %v", err)
	}
	if err := svc.LinkTodoAgent(ctx, "todo_brief_guard", "server", "worker-brief-1", "Worker", "/repo", "claude"); err != nil {
		t.Fatalf("LinkTodoAgent: %v", err)
	}

	// 1. Incomplete snapshot: default "morning" routine has Facts=true, so running it drives briefDirections.
	//    It must fail closed with 0 sessions.exists probes and no orphan/closed wait line.
	if rec := doHTTP(http.MethodPost, "/api/v1/assistant/routines/morning/run", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("POST morning run (incomplete): %d %s", rec.Code, rec.Body.String())
	}
	hub.mu.Lock()
	callsIncomplete := hub.existsCalls
	sentCount1 := len(hub.sentTexts)
	firstText := ""
	if sentCount1 > 0 {
		firstText = hub.sentTexts[sentCount1-1]
	}
	hub.mu.Unlock()
	if sentCount1 != 1 {
		t.Fatalf("expected 1 briefing send after morning run, got %d", sentCount1)
	}
	if callsIncomplete != 0 {
		t.Fatalf("briefDirections on incomplete snapshot made %d probes, want 0", callsIncomplete)
	}
	if strings.Contains(firstText, "Investigate cache sync") && (strings.Contains(strings.ToLower(firstText), "closed") || strings.Contains(strings.ToLower(firstText), "orphan")) {
		t.Fatalf("briefDirections falsely reported orphaned/closed wait on incomplete snapshot:\n%s", firstText)
	}

	// 2. Complete snapshot + live node confirms exists=false: default "evening" routine also has Facts=true,
	//    so running it avoids same-day morning dedupe, probes once, and reports the stopped task.
	hub.mu.Lock()
	hub.incomplete = false
	hub.existsReply = false
	hub.mu.Unlock()
	if rec := doHTTP(http.MethodPost, "/api/v1/assistant/routines/evening/run", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("POST evening run (complete): %d %s", rec.Code, rec.Body.String())
	}
	hub.mu.Lock()
	callsComplete := hub.existsCalls
	sentCount2 := len(hub.sentTexts)
	secondText := ""
	if sentCount2 > 1 {
		secondText = hub.sentTexts[sentCount2-1]
	}
	hub.mu.Unlock()
	if sentCount2 != 2 {
		t.Fatalf("expected 2 briefing sends after evening run, got %d", sentCount2)
	}
	if callsComplete == 0 {
		t.Fatal("briefDirections on complete snapshot did not probe unlisted session")
	}
	if !strings.Contains(secondText, "Investigate cache sync") {
		t.Fatalf("briefDirections after confirmed absence omitted the stopped task from briefing text:\n%s", secondText)
	}
}

func attachBriefingExtensionHost(t *testing.T, service *assistant.Service, store *db.DB) {
	t.Helper()
	ctx := t.Context()
	dir, err := os.MkdirTemp("", "briefing-guard-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	market := extension.Official
	extension.Official = extension.OfficialMarket{}
	t.Cleanup(func() { extension.Official = market })
	aliases := []string{"briefing"}
	bootstraps := settings.BuiltinBootstraps(reviews.WeeklyBootstrap(store, time.UTC))
	for id := range bootstraps {
		if !slices.Contains(aliases, id) {
			delete(bootstraps, id)
		}
	}
	host := extmgr.New(extmgr.Options{
		Dir:                  dir,
		Store:                store,
		Config:               &extmgr.Config{Listen: ":18660", Token: rand.Text(), PublicURL: "http://hub.example:18660"},
		Modules:              moduleswitch.Off(assistant.ReadModuleSwitch(ctx, store, t.Logf)...),
		BuiltinBootstraps:    bootstraps,
		BuiltinModuleAliases: aliases,
	})
	service.SetExtensions(host)
	run, cancel := context.WithCancel(ctx)
	stopped := make(chan error, 1)
	go func() { stopped <- host.Run(run) }()
	t.Cleanup(func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	})
	select {
	case <-host.Started():
	case <-time.After(15 * time.Second):
		t.Fatal("extension host did not start")
	}
}
