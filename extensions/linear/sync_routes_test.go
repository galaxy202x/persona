package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The split domains replace the mixed /api/v1/todos ledger on a hub that projects versions.
func TestHubReadsTaskAndPersonalDomains(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, true)
	w.todo("todo_p", "Buy milk", nil)
	w.todo("todo_t", "An Agent's task", map[string]any{"item_type": "task", "origin": "conv", "owner_requested": false})
	w.mustRun()

	if got := w.readsContaining("/api/v1/todos"); len(got) != 0 {
		t.Fatalf("the legacy ledger was read: %v", got)
	}
	if got := w.readsContaining("/api/v1/tasks"); len(got) == 0 {
		t.Fatal("the Core task list was not read")
	}
	if got := w.readsContaining("/personal-todos/items"); len(got) == 0 {
		t.Fatal("the personal collection was not read")
	}
	for _, write := range w.hubWrites {
		if strings.HasPrefix(write, "PATCH /api/v1/todos/") || strings.HasPrefix(write, "POST /api/v1/todos/") {
			t.Fatalf("a write went to the legacy ledger: %s", write)
		}
	}
	if n := w.count("SyncCreate"); n != 1 {
		t.Fatalf("want exactly the personal idea to create one issue, got %d", n)
	}
}

// A schedule-only entry in the personal collection is the task's calendar row, not a checklist item.
func TestHubScheduleOnlyPersonalRowIsATask(t *testing.T) {
	w := newSyncWorld(t)
	w.todo("todo_s", "Schedule only", map[string]any{"schedule_only": true})
	rows, _, err := w.a.sync.hub.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var row todoRow
	for _, r := range rows {
		if r.ID == "todo_s" {
			row = r
		}
	}
	if row.ID == "" {
		t.Fatalf("schedule-only row missing from merged list: %+v", rows)
	}
	if row.personal() {
		t.Fatalf("schedule-only row classified as personal: %+v", row)
	}
}

func TestHubGetAcrossTheTwoDomains(t *testing.T) {
	w := newSyncWorld(t)
	w.todo("todo_task", "Work", map[string]any{"item_type": "task", "origin": "conv"})
	w.todo("todo_personal", "Milk", nil)
	w.mustRun()

	ctx := t.Context()
	task, err := w.a.sync.hub.Get(ctx, "todo_task")
	if err != nil || task.source != sourceTask {
		t.Fatalf("task detail: %+v %v", task, err)
	}
	personal, err := w.a.sync.hub.Get(ctx, "todo_personal")
	if err != nil || personal.source != sourcePersonal {
		t.Fatalf("personal item from collection: %+v %v", personal, err)
	}
	if _, err := w.a.sync.hub.Get(ctx, "todo_missing"); !errors.Is(err, errTodoGone) {
		t.Fatalf("missing on both sides: %v", err)
	}
}

// Filing under a direction edits the Core task route with the CAS version and keeps the row
// explicitly personal so the direction lead does not pull it for Agent work.
func TestHubFileGoesToTasksRouteWithPersonalType(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Milk", nil)
	w.mustRun()

	ctx := t.Context()
	row, err := w.a.sync.hub.Get(ctx, "todo_1")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.a.sync.hub.File(ctx, row, "dir-a"); err != nil {
		t.Fatal(err)
	}
	path := w.hubWrites[len(w.hubWrites)-1]
	if path != "PATCH /api/v1/tasks/todo_1" {
		t.Fatalf("file path = %q", path)
	}
	body := w.lastWriteBody()
	if body["direction_id"] != "dir-a" || body["item_type"] != "personal" {
		t.Fatalf("body = %v", body)
	}
	if v, _ := body["expected_version"].(float64); int64(v) != row.StateRevision {
		t.Fatalf("expected_version = %v, want %d", body["expected_version"], row.StateRevision)
	}
}

func TestHubTaskRouteConflictIsChanged(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Milk", nil)
	w.mustRun()
	row, err := w.a.sync.hub.Get(t.Context(), "todo_1")
	if err != nil {
		t.Fatal(err)
	}
	w.set("todo_1", "state_revision", 7.0)
	err = w.a.sync.hub.File(t.Context(), row, "dir-a")
	if !errors.Is(err, errTodoChanged) {
		t.Fatalf("conflict mapped to %v", err)
	}
	if path := w.hubWrites[len(w.hubWrites)-1]; path != "PATCH /api/v1/tasks/todo_1" {
		t.Fatalf("write path = %q", path)
	}
}

func TestHubNoteLinkUsesTaskDecisionsRoute(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Same title", nil)
	w.issue("issue-1", "Same title", "st-todo")
	w.mustRun()
	var decisions []string
	for _, p := range w.hubWrites {
		if strings.HasSuffix(p, "/decisions") {
			decisions = append(decisions, p)
		}
	}
	if len(decisions) != 1 || !strings.Contains(decisions[0], "/api/v1/tasks/todo_1/decisions") {
		t.Fatalf("decisions writes = %v", decisions)
	}
}

// A hub without the task twin falls back to the legacy ledger, and the rest of the run stays there.
func TestHubFallsBackOnceWhenTasksRouteAbsent(t *testing.T) {
	w := newSyncWorld(t)
	w.oldTasks = true
	w.todo("todo_1", "Milk", nil)
	h := w.a.sync.hub

	if _, _, err := h.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := w.readsContaining("/api/v1/tasks"); len(got) != 1 {
		t.Fatalf("task probes = %v", got)
	}
	if got := w.readsContaining("/api/v1/todos"); len(got) != 1 {
		t.Fatalf("legacy reads = %v", got)
	}
	if _, err := h.Get(t.Context(), "todo_1"); err != nil {
		t.Fatal(err)
	}
	if got := w.readsContaining("/api/v1/tasks"); len(got) != 1 {
		t.Fatalf("probed the absent twin again: %v", got)
	}
	if got := w.readsContaining("/api/v1/todos/"); len(got) != 1 {
		t.Fatalf("Get did not use the legacy route: %v", got)
	}
}

// New routes but no state revision anywhere means the whole read/write generation is legacy.
func TestHubFallsBackWhenVersionsMissing(t *testing.T) {
	w := newSyncWorld(t)
	w.versionless = true
	w.todo("todo_1", "Milk", nil)
	w.todo("todo_t", "Task", map[string]any{"item_type": "task", "origin": "conv"})
	if _, _, err := w.a.sync.hub.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := w.readsContaining("/api/v1/todos"); len(got) != 1 {
		t.Fatalf("legacy fallback reads = %v", got)
	}
	if got := w.readsContaining("/api/v1/tasks"); len(got) == 0 {
		t.Fatal("the new route should still have been probed")
	}
}

// Task rows omit revision zero, so a hub whose tasks were never edited looks like one that sends no
// revision. That must neither last past the run nor fail once the hub has no ledger.
func TestHubUneditedTasksDoNotPinTheLedger(t *testing.T) {
	w := newSyncWorld(t)
	task := map[string]any{"item_type": "task", "origin": "conv", "state_revision": 0.0}
	w.todo("todo_t", "Task", task)
	h := w.a.sync.hub
	list := func() {
		t.Helper()
		rows, partial, err := h.List(t.Context())
		if err != nil || partial || len(rows) != 1 || rows[0].ID != "todo_t" {
			t.Fatalf("rows %+v, partial %t, err %v", rows, partial, err)
		}
	}
	list()
	if got := w.readsContaining("/api/v1/todos"); len(got) != 1 {
		t.Fatalf("ambiguous list: ledger reads = %v", got)
	}
	w.set("todo_t", "state_revision", 1.0)
	list()
	if _, err := h.Get(t.Context(), "todo_t"); err != nil {
		t.Fatal(err)
	}
	if got := w.readsContaining("/api/v1/todos"); len(got) != 1 {
		t.Fatalf("an edited task still went to the ledger: %v", got)
	}

	w.set("todo_t", "state_revision", 0.0)
	w.edit(func() { w.noLedger = true })
	list()
	row, err := h.Get(t.Context(), "todo_t")
	if err != nil || row.source != sourceTask {
		t.Fatalf("without the ledger: %+v, %v", row, err)
	}
}

// While the tasks cannot be told, an older hub's checklist must not be read without its marks: an
// entry made from someone else's words would look like the owner's own.
func TestHubUntoldTasksKeepAnOlderHubOnTheLedger(t *testing.T) {
	for _, older := range []bool{false, true} {
		w := newSyncWorld(t)
		w.versionless = older
		w.todo("todo_t", "Task", map[string]any{"item_type": "task", "origin": "conv"})
		w.todo("todo_p", "Milk", map[string]any{"inbox_item": "inbox_1"})
		w.edit(func() { w.untold["todo_t"] = true })
		rows, partial, err := w.a.sync.hub.List(t.Context())
		if err != nil || !partial || len(rows) != 1 || rows[0].ID != "todo_p" {
			t.Fatalf("older %t: rows %+v, partial %t, err %v", older, rows, partial, err)
		}
		if legacy := rows[0].source == sourceLegacy; legacy != older {
			t.Fatalf("older %t: read from %s", older, rows[0].source)
		}
	}
}

// Business, permission and transport errors never trigger the legacy fallback.
func TestHubDoesNotFallBackOnBusinessOrTransportErrors(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			w := newSyncWorld(t)
			w.tasksFail = status
			if _, _, err := w.a.sync.hub.List(t.Context()); err == nil {
				t.Fatal("want an error")
			}
			if got := w.readsContaining("/api/v1/todos"); len(got) != 0 {
				t.Fatalf("fell back on HTTP %d: %v", status, got)
			}
		})
	}

	srv := newClosedHub(t)
	h, err := newHubTodos(srv.URL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.List(context.Background()); !errors.Is(err, errTodoLater) {
		t.Fatalf("transport failure = %v", err)
	}
}

// An unreadable personal side is incomplete, never proof the entry was deleted.
func TestHubPersonalFailureIsPartialAndNotGone(t *testing.T) {
	w := newSyncWorld(t)
	w.personalFail = http.StatusInternalServerError
	w.todo("todo_task", "Work", map[string]any{"item_type": "task", "origin": "conv"})
	w.todo("todo_p", "Milk", nil)
	rows, partial, err := w.a.sync.hub.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !partial {
		t.Fatal("the personal side failure must mark the list partial")
	}
	if len(rows) != 1 || rows[0].ID != "todo_task" {
		t.Fatalf("task rows = %+v", rows)
	}
	if _, err := w.a.sync.hub.Get(t.Context(), "todo_p"); !errors.Is(err, errTodoLater) {
		t.Fatalf("an unreadable personal side must not be gone: %v", err)
	}
}

func newClosedHub(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	srv.Close()
	return srv
}
