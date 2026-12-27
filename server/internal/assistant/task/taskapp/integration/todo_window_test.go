package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
)

func TestTodoWindowHistoricalAccess(t *testing.T) {
	ctx := t.Context()
	old := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Microsecond)
	svc, _ := newToldManager(t, func(d *db.DB) {
		for _, id := range []string{"todo_public", "todo_private", "todo_peer"} {
			mustSeedSetting(t, d.CreateTodo(ctx, db.TodoRow{ID: id, Origin: apartChat, Title: "Historical example", Notes: "Stored note " + id, ItemType: db.ItemTypeTask, CreatedAt: old, UpdatedAt: old, DoneAt: &old, DoneBy: db.DoneByReview}))
			mustSeedSetting(t, d.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: apartChat, DoneWhen: []string{"Read the report"}, State: "accepted", Reviews: []byte(`[{"verdict":"accepted"}]`), UpdatedAt: old}))
			_, err := d.SeeTodo(ctx, id, &old)
			mustSeedSetting(t, err)
		}
		var id string
		mustSeedSetting(t, d.QueryRow(ctx, `INSERT INTO todo_agents(todo_id,machine_id,session_id,linked_at,released_at,cwd) VALUES ('todo_private','box','worker',$1,$1,$2) RETURNING todo_id`, old, identity.HealthDir("/example/home")).Scan(&id))
		_, err := d.CreateTaskBrief(ctx, db.TaskBriefRow{ID: "shared", Brief: []byte(`{"goal":"Shared report","started_by":"leader"}`), CreatedAt: old, UpdatedAt: old})
		mustSeedSetting(t, err)
		for _, id := range []string{"todo_private", "todo_peer"} {
			_, err := d.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{BriefID: "shared", TodoID: id, LinkedAt: old})
			mustSeedSetting(t, err)
		}
	})
	get := func(path, role string, want int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set(assistant.RoleHeader, role)
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: %d %.200s", role, path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	for _, role := range []string{"full", "extension"} {
		body := get("/api/v1/tasks?include=owner_rows&limit=1", role, 200)
		var list assistantwire.TaskList
		if err := json.Unmarshal([]byte(body), &list); err != nil {
			t.Fatal(err)
		}
		want := 3
		if role == "extension" {
			want = 1
		}
		if len(list.Tasks) != 1 || list.Counts.Closed != want {
			t.Fatalf("%s counts %+v", role, list.Counts)
		}
	}
	body := get("/api/v1/todos", "extension", 200)
	if !strings.Contains(body, "todo_public") || strings.Contains(body, "todo_private") || strings.Contains(body, "todo_peer") {
		t.Fatal("extension history scope changed")
	}
	for _, id := range []string{"todo_private", "todo_peer"} {
		get("/api/v1/todos/"+id, "extension", 404)
		if !strings.Contains(get("/api/v1/todos/"+id, "full", 200), "Stored note "+id) {
			t.Fatal("missing owner detail")
		}
	}
}

func TestTodoWindowPageReadsOnlySelectedDetails(t *testing.T) {
	var read atomic.Int32
	do := closedTasksHub(t, 0, 5, 128, func(ids []string) { read.Add(int32(len(ids))) })
	body := do(http.MethodGet, "/api/v1/todos?limit=1", "").Body
	var page struct {
		Todos []struct {
			ID, Notes string
			Brief     *struct{ Goal string }
		}
	}
	if err := json.Unmarshal(body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if n := read.Load(); n != 1 || len(page.Todos) != 1 || len(page.Todos[0].Notes) != 128 || page.Todos[0].Brief == nil {
		t.Fatalf("detail reads %d, rows %+v", n, page.Todos)
	}
}
