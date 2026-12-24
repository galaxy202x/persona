package projecttodo

// Regression tests of the routes: snapshots, adjudication, follow-ups and recovery. Synthetic data.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
)

func (e ptEnv) r2(t *testing.T, op, n, title string) (string, string) {
	t.Helper()
	code, out := e.do(t, &e.writer, "POST", "/todos", map[string]any{"op_id": op, "generation": e.scope.Generation, "source_type": "ledger-issue",
		"source_id": n, "origin_ref": db.Sha256Hex([]byte("biz-" + n)), "title": title})
	if code != 200 || dig(out, "op", "outcome") != "created" {
		t.Fatalf("create %s: %d %v", n, code, out)
	}
	return dig(out, "op", "result", "todo_id").(string), dig(out, "op", "result", "instance_ref").(string)
}

func (e ptEnv) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.d.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The list holds the writer and binds every member to its memory snapshot: a hidden one is left out, a memory row that
// is not the stored row fails the list (503 snapshot_moved), never a list mixing the two.
func TestProjectTodoListsBoundToMemory(t *testing.T) {
	e := ptSetup(t)
	a, _ := e.r2(t, "00000000-0000-4000-8000-000000000101", "41", "forty-one")
	b, _ := e.r2(t, "00000000-0000-4000-8000-000000000102", "42", "forty-two")
	if code, out := e.do(t, &e.reader, "GET", "/todos", nil); code != 200 || out["count"].(float64) != 2 {
		t.Fatalf("list: %d %v", code, out)
	}
	e.h.hidden = map[string]bool{b: true}
	code, out := e.do(t, &e.reader, "GET", "/todos", nil)
	if code != 200 || out["count"].(float64) != 1 || dig(out["members"].([]any)[0].(map[string]any), "todo_id") != a {
		t.Fatalf("list with a hidden member: %d %v", code, out)
	}
	e.h.mu.Lock()
	r := e.h.rows[a]
	r.Title = "memory moved on"
	e.h.rows[a] = r
	e.h.mu.Unlock()
	if code, out = e.do(t, &e.reader, "GET", "/todos", nil); code != 503 || dig(out, "error", "code") != "snapshot_moved" {
		t.Fatalf("list with a stale memory row: %d %v", code, out)
	}
}

// A replay of a hidden target is source_key_unavailable, and no replay carries the current status.
func TestProjectTodoHiddenReplay(t *testing.T) {
	e := ptSetup(t)
	id, _ := e.r2(t, "00000000-0000-4000-8000-000000000111", "51", "fifty-one")
	body := map[string]any{"op_id": "00000000-0000-4000-8000-000000000112", "generation": e.scope.Generation, "source_type": "ledger-issue",
		"source_id": "51", "origin_ref": db.Sha256Hex([]byte("biz-51")), "title": "fifty-one"}
	code, out := e.do(t, &e.writer, "POST", "/todos", body)
	if code != 200 || dig(out, "op", "outcome") != "replayed" || dig(out, "op", "result", "status") != nil {
		t.Fatalf("replay: %d %v", code, out)
	}
	e.h.hidden = map[string]bool{id: true}
	body["op_id"] = "00000000-0000-4000-8000-000000000113"
	code, out = e.do(t, &e.writer, "POST", "/todos", body)
	if code != 409 || dig(out, "op", "outcome") != "source_key_unavailable" || out["current"] != nil || dig(out, "op", "result", "status") != nil {
		t.Fatalf("hidden replay: %d %v", code, out)
	}
}

// A done naming another project's to-do (with work the mainline would hold) under this scope's key is a target error
// with no terminal: nothing is decided, or disclosed, from that to-do's state.
func TestProjectTodoAdjudicationOfAnotherTodo(t *testing.T) {
	e := ptSetup(t)
	_, inst := e.r2(t, "00000000-0000-4000-8000-000000000121", "61", "sixty-one")
	now := time.Now().UTC()
	other := db.TodoRow{ID: "todo-other-project", Title: "someone else's", Project: "proj-other", CreatedAt: now, UpdatedAt: now}
	if err := e.d.CreateTodo(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	e.h.AddRow(context.Background(), other)
	e.h.held = true
	const op = "00000000-0000-4000-8000-000000000122"
	code, out := e.do(t, &e.writer, "PATCH", "/todos/todo-other-project", map[string]any{"op_id": op, "generation": e.scope.Generation,
		"source_key": "ledger-issue:61", "instance_id": inst, "base_version": 1, "set": map[string]any{"status": "done"}})
	if code != 404 || dig(out, "attempt", "code") != "source_mismatch" || out["op"] != nil {
		t.Fatalf("other to-do: %d %v", code, out)
	}
	if n := e.count(t, `SELECT count(*) FROM project_todo_ops WHERE op_id = $1`, op); n != 0 {
		t.Fatalf("terminal written: %d", n)
	}
}

// An integration completion is recorded as the integration's, and a follow-up is fulfilled only when it was observed
// done (a push that could not be sent stays manual, as does the asynchronous outcome record).
func TestProjectTodoCompletionIdentityAndFollowups(t *testing.T) {
	e := ptSetup(t)
	id, inst := e.r2(t, "00000000-0000-4000-8000-000000000131", "71", "seventy-one")
	e.h.noPush = true
	code, out := e.do(t, &e.writer, "PATCH", "/todos/"+id, map[string]any{"op_id": "00000000-0000-4000-8000-000000000132", "generation": e.scope.Generation,
		"source_key": "ledger-issue:71", "instance_id": inst, "base_version": 1, "set": map[string]any{"status": "done"}})
	if code != 200 || dig(out, "op", "result", "status") != "done" {
		t.Fatalf("done: %d %v", code, out)
	}
	row, err := e.d.GetTodo(context.Background(), id)
	if err != nil || row.DoneAt == nil || row.DoneReason != "project_todo:"+e.writer.BindingID {
		t.Fatalf("completion identity: %+v %v", row, err)
	}
	items, _ := e.d.ProjectTodoIntegrity(context.Background(), e.scope.ID)
	manual := map[string]bool{}
	for _, it := range items {
		if it.State == "pending" {
			t.Fatalf("pending follow-up: %+v", it)
		}
		manual[it.Kind] = it.State == "manual"
	}
	if !manual["push_over"] || !manual["task_outcome"] || manual["todo_row_set"] || manual["category_refresh"] {
		t.Fatalf("follow-up states: %+v", items)
	}
}

// A success the operation query confirms is projected in this process by its operation key (here: memory lost the row
// and the registry is back at pending, as after a commit_unknown that did commit).
func TestProjectTodoRecoverByOpKey(t *testing.T) {
	e := ptSetup(t)
	const op = "00000000-0000-4000-8000-000000000141"
	id, _ := e.r2(t, op, "81", "eighty-one")
	e.h.mu.Lock()
	delete(e.h.rows, id)
	e.h.mu.Unlock()
	if err := e.d.Transaction(context.Background(), func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `UPDATE project_todo_projections SET state = 'pending' WHERE todo_id = $1`, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var identity string
	if err := e.d.QueryRow(context.Background(), `SELECT op_identity FROM project_todo_ops WHERE op_id = $1`, op).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	if code, out := e.do(t, &e.writer, "GET", "/ops/"+op+"?identity="+identity, nil); code != 200 || out["outcome"] != "created" {
		t.Fatalf("op query: %d %v", code, out)
	}
	if _, ok := e.h.row(id); !ok {
		t.Fatal("the op query did not project the confirmed success")
	}
	if n := e.count(t, `SELECT count(*) FROM project_todo_projections WHERE todo_id = $1 AND state = 'refresh_scheduled'`, id); n != 1 {
		t.Fatalf("registry not completed: %d", n)
	}
	// Idempotent: a second query changes nothing.
	if code, _ := e.do(t, &e.writer, "GET", "/ops/"+op+"?identity="+identity, nil); code != 200 {
		t.Fatal("second op query")
	}
}
