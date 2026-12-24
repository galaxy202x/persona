package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type offlineBoxHub struct {
	*readonlyFollowupHub
	boxOffline atomic.Bool
}

func (h *offlineBoxHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Device == "box" && call.Method == assistantwire.DeviceSessionsList && h.boxOffline.Load() {
		return nil, errors.New("computer offline")
	}
	return h.readonlyFollowupHub.DeviceCall(ctx, call)
}

// TestManualAgentLinkCopiesStartErrorWhenMachineGoesOffline verifies that manually linking a failed session via
// PUT /api/v1/todos/{id}/agents/{mid}/{sid} copies Session.StartError onto the stored agent link so the task still
// projects as a failed start (rather than a prior completed round) after that computer goes offline.
func TestManualAgentLinkCopiesStartErrorWhenMachineGoesOffline(t *testing.T) {
	store := newDispositionTestStore()
	hub := &offlineBoxHub{
		readonlyFollowupHub: &readonlyFollowupHub{
			cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
			items:          map[string][]proto.Item{},
		},
	}
	now := time.Now().UTC().Truncate(time.Second)
	hub.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	)
	hub.setSessions("box",
		proto.Session{
			MachineID:  "box",
			SessionID:  "s_fail",
			Title:      "Failed launch",
			Cwd:        "/code/app",
			Agent:      "claude",
			Status:     proto.StatusIdle,
			State:      proto.StateIdle,
			StartError: "launcher missing",
			StateSince: now,
			UpdatedAt:  now,
		},
	)
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	newSvc := func() *assistant.Service {
		return newService(assistant.Options{
			Hub:   hub,
			Store: func() assistant.Store { return store },
			Logf:  func(string, ...any) {},
		})
	}

	svc := newSvc()
	createRec := httptest.NewRecorder()
	svc.ServeHTTP(createRec, httptest.NewRequest(http.MethodPost, "/api/v1/todos", strings.NewReader(`{"title":"Launch worker"}`)))
	if createRec.Code != http.StatusCreated && createRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/todos: %d %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Todo struct {
			ID string `json:"id"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Todo.ID

	linkRec := httptest.NewRecorder()
	svc.ServeHTTP(linkRec, httptest.NewRequest(http.MethodPut, "/api/v1/todos/"+id+"/agents/box/s_fail", nil))
	if linkRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/todos/%s/agents/box/s_fail: %d %s", id, linkRec.Code, linkRec.Body.String())
	}

	// Mark the to-do itself as failed to start, take box offline, and reload from storage so projection has no live
	// session for box/s_fail and relies on the persisted agent link's start_error.
	failedAt := now.Add(time.Second)
	store.mu.Lock()
	row := store.todos[id]
	row.DoneAt = &failedAt
	row.StartError = "launcher missing"
	row.UpdatedAt = failedAt
	store.todos[id] = row
	store.mu.Unlock()

	hub.boxOffline.Store(true)
	hub.setSessions("box")

	reloaded := newSvc()
	listRec := httptest.NewRecorder()
	reloaded.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos: %d %s", listRec.Code, listRec.Body.String())
	}
	var listed struct {
		Todos []struct {
			ID     string `json:"id"`
			Agents []struct {
				MachineID  string `json:"machine_id"`
				SessionID  string `json:"session_id"`
				StartError string `json:"start_error"`
			} `json:"agents"`
			View *assistantwire.TodoSummary `json:"view"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	for _, td := range listed.Todos {
		if td.ID != id {
			continue
		}
		if len(td.Agents) != 1 || td.Agents[0].StartError != "launcher missing" {
			t.Errorf("persisted agent link = %+v, want start_error=%q", td.Agents, "launcher missing")
		}
		if td.View == nil || td.View.Phase != assistantwire.TodoPhaseNeedsYou ||
			td.View.Section != assistantwire.TodoListSectionNeedsYou ||
			td.View.Reason != assistantwire.TodoReasonFailedStart {
			t.Fatalf("offline failed start view = %+v, want needs_you/needs_you/failed_start", td.View)
		}
		return
	}
	t.Fatalf("todo %s missing from GET /api/v1/todos", id)
}
