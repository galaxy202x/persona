package ext

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The new task read rows carry the provenance and revision fields the Linear sync needs from the Core task routes.
func TestTaskReadRowsCarryProvenance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/tasks":
			_, _ = io.WriteString(w, `{"tasks":[{"id":"todo_1","manager":"assistant","title":"Ship","phase":"idle","updated_at":"2026-12-28T00:00:00Z","state_revision":3,"direction_id":"dir-a","owner_requested":true,"kind":"","inbox_item":"inbox_1","split_from":"todo_src12345678","merged_into":"todo_dst12345678","effective_direction_id":""}],"counts":{"open":1,"closed":0,"needs_you":0}}`)
		case "/api/v1/tasks/todo_1":
			_, _ = io.WriteString(w, `{"task":{"id":"todo_1","manager":"assistant","title":"Ship","phase":"idle","updated_at":"2026-12-28T00:00:00Z","state_revision":3,"direction_id":"dir-a","owner_requested":true,"inbox_item":"inbox_1","split_from":"todo_src12345678","merged_into":"todo_dst12345678"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
	if err != nil {
		t.Fatal(err)
	}
	list, err := c.ListTasks(context.Background(), ListTasksOptions{})
	if err != nil {
		t.Fatal(err)
	}
	row := list.Tasks[0]
	if row.StateRevision != 3 || row.DirectionID != "dir-a" || !row.OwnerRequested ||
		row.InboxItem != "inbox_1" || row.SplitFrom != "todo_src12345678" ||
		row.MergedInto != "todo_dst12345678" {
		t.Fatalf("list row missing fields: %+v", row)
	}
	detail, err := c.GetTask(context.Background(), "todo_1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.StateRevision != 3 || detail.DirectionID != "dir-a" || !detail.OwnerRequested ||
		detail.SplitFrom != row.SplitFrom || detail.MergedInto != row.MergedInto {
		t.Fatalf("detail missing fields: %+v", detail.TaskSummary)
	}
}

// UpdateTask sends the CAS version and personal classification the shared PATCH handler accepts.
func TestUpdateTaskSendsExpectedVersionAndItemType(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/v1/tasks/todo_1" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"task":{"id":"todo_1","manager":"assistant","title":"Ship","phase":"idle","updated_at":"2026-12-28T00:00:00Z","state_revision":4}}`)
	}))
	defer srv.Close()
	c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
	if err != nil {
		t.Fatal(err)
	}
	rev := int64(3)
	itemType := "personal"
	updated, err := c.UpdateTask(context.Background(), "todo_1", UpdateTaskRequest{
		DirectionID:     ptrString("dir-a"),
		ItemType:        &itemType,
		ExpectedVersion: &rev,
	})
	if err != nil {
		t.Fatal(err)
	}
	if body["expected_version"] != float64(3) || body["item_type"] != "personal" ||
		body["direction_id"] != "dir-a" {
		t.Fatalf("PATCH body = %v", body)
	}
	if updated.StateRevision != 4 {
		t.Fatalf("receipt revision = %d", updated.StateRevision)
	}
}

func TestPersonalTodoListCarriesProvenance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[{"id":"todo_p","title":"Milk","created_at":"2026-12-28T00:00:00Z","updated_at":"2026-12-28T00:00:00Z","state_revision":2,"direction_id":"dir-p","owner_requested":true,"inbox_item":"inbox_2","split_from":"todo_src12345678","merged_into":"todo_dst12345678","kind":""}]}`)
	}))
	defer srv.Close()
	c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
	if err != nil {
		t.Fatal(err)
	}
	list, err := c.ListPersonalTodoItems(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	item := list.Items[0]
	if item.StateRevision != 2 || item.DirectionID != "dir-p" || !item.OwnerRequested ||
		item.InboxItem != "inbox_2" || item.SplitFrom != "todo_src12345678" ||
		item.MergedInto != "todo_dst12345678" {
		t.Fatalf("personal item missing fields: %+v", item)
	}
}

func ptrString(v string) *string { return &v }
