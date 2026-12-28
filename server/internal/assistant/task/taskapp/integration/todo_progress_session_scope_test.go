package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTodoProgressUnlinkScopeAndCompletedRetention(t *testing.T) {
	store := newDispositionTestStore()
	hub := &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		items:          map[string][]proto.Item{},
	}
	now := time.Now().UTC().Truncate(time.Second)
	hub.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	)
	hub.setSessions("box",
		proto.Session{MachineID: "box", SessionID: "s1", Title: "Worker 1", Cwd: "/code/app", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, StateSince: now, UpdatedAt: now},
		proto.Session{MachineID: "box", SessionID: "s2", Title: "Worker 2", Cwd: "/code/app", Agent: "claude", Status: proto.StatusWorking, State: proto.StateWorking, StateSince: now, UpdatedAt: now},
	)
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	svc := newService(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  func(string, ...any) {},
	})

	createTodo := func(title string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos", strings.NewReader(`{"title":"`+title+`"}`)))
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/todos: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Todo struct {
				ID string `json:"id"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Todo.ID
	}

	mustReq := func(method, path, body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		var reader *strings.Reader
		if body != "" {
			reader = strings.NewReader(body)
			svc.ServeHTTP(rec, httptest.NewRequest(method, path, reader))
		} else {
			svc.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
	}

	readProgressText := func(id string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/todos?all=1", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos: %d %s", rec.Code, rec.Body.String())
		}
		var listed struct {
			Todos []struct {
				ID          string `json:"id"`
				Supervision *struct {
					Progress *struct {
						Text string `json:"text"`
					} `json:"progress"`
				} `json:"supervision"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
			t.Fatal(err)
		}
		for _, td := range listed.Todos {
			if td.ID == id {
				if td.Supervision != nil && td.Supervision.Progress != nil {
					return td.Supervision.Progress.Text
				}
				return ""
			}
		}
		t.Fatalf("todo %s not found in GET /api/v1/todos", id)
		return ""
	}

	t.Run("open_unlink_clears_only_matching_session_progress", func(t *testing.T) {
		id := createTodo("Open unlink scope")
		mustReq(http.MethodPut, "/api/v1/todos/"+id+"/agents/box/s1", "")
		mustReq(http.MethodPut, "/api/v1/todos/"+id+"/agents/box/s2", "")

		res := callAgentTool(t, svc, "box", "s2", "report_to_supervisor", json.RawMessage(`{"kind":"progress","text":"worker 2 running checks"}`))
		if res.IsError {
			t.Fatalf("report_to_supervisor s2: %+v", res)
		}
		if got := readProgressText(id); got != "worker 2 running checks" {
			t.Fatalf("progress after s2 report = %q, want %q", got, "worker 2 running checks")
		}

		// Unlinking s1 must keep s2's active progress intact.
		mustReq(http.MethodDelete, "/api/v1/todos/"+id+"/agents/box/s1", "")
		if got := readProgressText(id); got != "worker 2 running checks" {
			t.Fatalf("progress after unlinking s1 = %q, want %q", got, "worker 2 running checks")
		}

		// Unlinking s2 must clear s2's progress on the open task.
		mustReq(http.MethodDelete, "/api/v1/todos/"+id+"/agents/box/s2", "")
		if got := readProgressText(id); got != "" {
			t.Fatalf("progress after unlinking s2 = %q, want empty", got)
		}
	})

	t.Run("completed_unlink_preserves_completion_summary", func(t *testing.T) {
		id := createTodo("Completed unlink keeps summary")
		mustReq(http.MethodPut, "/api/v1/todos/"+id+"/agents/box/s1", "")

		res := callAgentTool(t, svc, "box", "s1", "report_to_supervisor", json.RawMessage(`{"kind":"progress","text":"verified final migration summary"}`))
		if res.IsError {
			t.Fatalf("report_to_supervisor s1: %+v", res)
		}
		if got := readProgressText(id); got != "verified final migration summary" {
			t.Fatalf("progress before done = %q, want %q", got, "verified final migration summary")
		}

		mustReq(http.MethodPatch, "/api/v1/todos/"+id, `{"done":true}`)
		mustReq(http.MethodDelete, "/api/v1/todos/"+id+"/agents/box/s1", "")
		if got := readProgressText(id); got != "verified final migration summary" {
			t.Fatalf("progress after unlinking completed todo = %q, want %q", got, "verified final migration summary")
		}
	})
}
