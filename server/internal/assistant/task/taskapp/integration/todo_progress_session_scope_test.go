package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTodoProgressUnlinkScopeAndCompletedRetention(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	st := newMemFollowUpStore(t)
	hub := newFollowUpTestHub()
	svc := newTestFollowUpService(t, hub, st)

	hub.setHostSessions(
		proto.Session{SessionID: "worker-s1", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now},
		proto.Session{SessionID: "worker-s2", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now},
	)

	readProgressText := func(id string) string {
		t.Helper()
		listed := httpJSON[struct {
			Todos []struct {
				ID          string `json:"id"`
				Supervision *struct {
					Progress *struct {
						Text string `json:"text"`
					} `json:"progress"`
				} `json:"supervision"`
			} `json:"todos"`
		}](t, svc, http.MethodGet, "/api/v1/todos?all=1", nil, http.StatusOK)
		for _, td := range listed.Todos {
			if td.ID == id {
				if td.Supervision != nil && td.Supervision.Progress != nil {
					return td.Supervision.Progress.Text
				}
				return ""
			}
		}
		t.Fatalf("todo %s not found in GET /api/v1/todos?all=1", id)
		return ""
	}

	t.Run("open_unlink_clears_only_matching_session_progress", func(t *testing.T) {
		id := createTestTask(t, svc, "Open unlink scope")
		bindTestWorker(t, svc, id, "worker-s1")
		bindTestWorker(t, svc, id, "worker-s2")

		res := callAgentTool(t, svc, testFollowMachine, "worker-s2", "report_to_supervisor",
			json.RawMessage(`{"kind":"progress","text":"worker 2 running checks"}`))
		if res.IsError {
			t.Fatalf("report_to_supervisor s2: %+v", res)
		}
		if got := readProgressText(id); got != "worker 2 running checks" {
			t.Fatalf("progress after s2 report = %q, want %q", got, "worker 2 running checks")
		}

		// Unlinking s1 must keep s2's active progress intact.
		_ = httpJSON[map[string]any](t, svc, http.MethodDelete,
			"/api/v1/todos/"+id+"/agents/"+testFollowMachine+"/worker-s1", nil, http.StatusOK)
		if got := readProgressText(id); got != "worker 2 running checks" {
			t.Fatalf("progress after unlinking s1 = %q, want %q", got, "worker 2 running checks")
		}

		// Unlinking s2 must clear s2's progress on the open task.
		_ = httpJSON[map[string]any](t, svc, http.MethodDelete,
			"/api/v1/todos/"+id+"/agents/"+testFollowMachine+"/worker-s2", nil, http.StatusOK)
		if got := readProgressText(id); got != "" {
			t.Fatalf("progress after unlinking s2 = %q, want empty", got)
		}
	})

	t.Run("completed_unlink_preserves_completion_summary", func(t *testing.T) {
		id := createTestTask(t, svc, "Completed unlink keeps summary")
		bindTestWorker(t, svc, id, "worker-s1")

		res := callAgentTool(t, svc, testFollowMachine, "worker-s1", "report_to_supervisor",
			json.RawMessage(`{"kind":"progress","text":"verified final migration summary"}`))
		if res.IsError {
			t.Fatalf("report_to_supervisor s1: %+v", res)
		}
		if got := readProgressText(id); got != "verified final migration summary" {
			t.Fatalf("progress before done = %q, want %q", got, "verified final migration summary")
		}

		_ = httpJSON[map[string]any](t, svc, http.MethodPatch, "/api/v1/todos/"+id, map[string]any{"done": true}, http.StatusOK)
		_ = httpJSON[map[string]any](t, svc, http.MethodDelete,
			"/api/v1/todos/"+id+"/agents/"+testFollowMachine+"/worker-s1", nil, http.StatusOK)
		if got := readProgressText(id); got != "verified final migration summary" {
			t.Fatalf("progress after unlinking completed todo = %q, want %q", got, "verified final migration summary")
		}
	})
}
