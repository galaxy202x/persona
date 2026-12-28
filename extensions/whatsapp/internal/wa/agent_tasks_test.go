package wa

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

type taskHubCall struct {
	method string
	path   string
	query  string
}

type taskHubFake struct {
	mu sync.Mutex

	calls []taskHubCall

	pages      []map[string]any
	marker     string
	listStatus int
	listBody   string

	details      map[string]map[string]any
	detailStatus map[string]int
	legacyTodos  []hubTodo
	legacyStatus int
}

func newTaskHubFake() *taskHubFake {
	return &taskHubFake{
		marker:       "1",
		details:      map[string]map[string]any{},
		detailStatus: map[string]int{},
	}
}

func (f *taskHubFake) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(srv.Close)
	return srv
}

func (f *taskHubFake) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, taskHubCall{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery})
	pages := f.pages
	marker := f.marker
	listStatus := f.listStatus
	listBody := f.listBody
	details := f.details
	detailStatus := f.detailStatus
	legacy := f.legacyTodos
	legacyStatus := f.legacyStatus
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tasks":
		if listStatus != 0 {
			w.WriteHeader(listStatus)
			_, _ = w.Write([]byte(listBody))
			return
		}
		if marker != "" {
			w.Header().Set(ext.TaskOwnerRowsHeader, marker)
		}
		page := map[string]any{"tasks": []any{}}
		if len(pages) > 0 {
			// Pages are addressed by the opaque cursor; the test keys the second page on "p2".
			idx := 0
			if r.URL.Query().Get("cursor") == "p2" {
				idx = 1
			}
			if idx < len(pages) {
				page = pages[idx]
			}
		}
		_ = json.NewEncoder(w).Encode(page)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/tasks/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/")
		if status := detailStatus[id]; status != 0 {
			w.WriteHeader(status)
			if status == http.StatusNotFound {
				_, _ = fmt.Fprint(w, `{"error":"task not found","code":"task_not_found"}`)
			} else {
				_, _ = fmt.Fprint(w, `{"error":"boom","code":"internal_error"}`)
			}
			return
		}
		detail, ok := details[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"error":"task not found","code":"task_not_found"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"task": detail})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/todos":
		if legacyStatus != 0 {
			w.WriteHeader(legacyStatus)
			_, _ = fmt.Fprint(w, `{"error":"not found"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"todos": legacy})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"error":"not found"}`)
	}
}

func (f *taskHubFake) paths(method, suffix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.method == method && strings.HasSuffix(c.path, suffix) {
			out = append(out, c.path)
		}
	}
	return out
}

func (f *taskHubFake) detailPaths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.method == http.MethodGet && strings.HasPrefix(c.path, "/api/v1/tasks/") {
			out = append(out, c.path)
		}
	}
	return out
}

func (f *taskHubFake) queries(method, path string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if c.method == method && c.path == path {
			out = append(out, c.query)
		}
	}
	return out
}

func testRunner(t *testing.T, f *taskHubFake) *agentRunner {
	t.Helper()
	srv := f.server(t)
	return &agentRunner{hub: newHubAPI(srv.URL, "test-token")}
}

func taskRow(id, origin, supervisor string, done, cancelled bool) map[string]any {
	row := map[string]any{"id": id, "origin": origin, "supervisor": supervisor}
	if done {
		row["done_at"] = time.Now().UTC().Format(time.RFC3339)
	}
	if cancelled {
		row["cancelled_at"] = time.Now().UTC().Format(time.RFC3339)
	}
	return row
}

func supervisionDetail(state string) map[string]any {
	if state == "" {
		return map[string]any{"supervision": nil}
	}
	return map[string]any{"supervision": map[string]any{"state": state, "supervisor": "sup"}}
}

func TestOpenTodoSessionsTasksDomain(t *testing.T) {
	f := newTaskHubFake()
	f.pages = []map[string]any{
		{
			"tasks": []any{
				taskRow("todo_1", "ses_o1", "ses_s1", false, false),
				taskRow("todo_2", "", "ses_s2", false, false),
				taskRow("todo_3", "", "ses_s3", false, false),
				taskRow("todo_4", "ses_o4", "ses_other", false, false),
				taskRow("todo_5", "ses_x", "ses_y", false, false),
				taskRow("todo_6", "ses_done", "ses_done_sup", true, false),
				taskRow("todo_7", "ses_cancel", "ses_cancel_sup", false, true),
				taskRow("todo_8", "", "ses_s8", false, false),
				// Its review timed out, so the session that started it settles although its supervisor is not involved.
				taskRow("todo_9", "ses_o9", "ses_other", false, false),
			},
			"next_cursor": "",
		},
	}
	f.details = map[string]map[string]any{
		"todo_1": supervisionDetail(""),
		"todo_2": supervisionDetail("accepted"),
		"todo_3": supervisionDetail("timed_out"),
		"todo_4": supervisionDetail(""),
		"todo_8": supervisionDetail(""),
		"todo_9": supervisionDetail("timed_out"),
	}
	a := testRunner(t, f)

	involved := map[string]bool{
		"ses_o1": true, "ses_s1": true, "ses_s2": true, "ses_s3": true,
		"ses_o4": true, "ses_s8": true, "ses_o9": true,
	}
	open, complete := a.openTodoSessions(context.Background(), involved)
	if !complete {
		t.Fatal("every relevant detail read should succeed")
	}
	want := map[string]bool{"ses_o1": true, "ses_s1": true, "ses_o4": true, "ses_s8": true}
	if len(open) != len(want) {
		t.Fatalf("open sessions = %v, want %v", open, want)
	}
	for id := range want {
		if !open[id] {
			t.Fatalf("missing %s in %v", id, open)
		}
	}
	for id := range open {
		if !want[id] {
			t.Fatalf("unexpected session %s in %v", id, open)
		}
	}

	details := f.detailPaths()
	if len(details) != 6 {
		t.Fatalf("detail paths = %v, want only the six supervised tasks of the involved sessions", details)
	}
	for _, id := range []string{"todo_1", "todo_2", "todo_3", "todo_4", "todo_8", "todo_9"} {
		found := false
		for _, p := range details {
			if strings.HasSuffix(p, id) {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing detail read for %s: %v", id, details)
		}
	}
	if legacy := f.paths(http.MethodGet, "/api/v1/todos"); len(legacy) != 0 {
		t.Fatalf("legacy /todos must not be called on the new server: %v", legacy)
	}
	queries := f.queries(http.MethodGet, "/api/v1/tasks")
	if len(queries) != 1 {
		t.Fatalf("task list calls = %d", len(queries))
	}
	for _, wantQuery := range []string{"filter=active", "include=owner_rows", "limit=200"} {
		if !strings.Contains(queries[0], wantQuery) {
			t.Fatalf("query %q does not contain %q", queries[0], wantQuery)
		}
	}
}

func TestOpenTodoSessionsPagesAllTasks(t *testing.T) {
	f := newTaskHubFake()
	f.pages = []map[string]any{
		{"tasks": []any{taskRow("todo_p1", "ses_p1", "", false, false)}, "next_cursor": "p2"},
		{"tasks": []any{taskRow("todo_p2", "ses_p2", "", false, false)}, "next_cursor": ""},
	}
	a := testRunner(t, f)
	open, complete := a.openTodoSessions(context.Background(), map[string]bool{"ses_p1": true, "ses_p2": true})
	if !complete {
		t.Fatal("complete expected")
	}
	if !open["ses_p1"] || !open["ses_p2"] {
		t.Fatalf("paged rows missing: %v", open)
	}
	if q := f.queries(http.MethodGet, "/api/v1/tasks"); len(q) != 2 || !strings.Contains(q[1], "cursor=p2") {
		t.Fatalf("pagination queries = %v", q)
	}
}

func TestOpenTodoSessionsMarkerMissingFallsBackOnce(t *testing.T) {
	f := newTaskHubFake()
	f.marker = ""
	f.legacyTodos = []hubTodo{{
		ID:     "todo_leg",
		Origin: "ses_leg",
		Supervision: &struct {
			Supervisor string `json:"supervisor"`
			State      string `json:"state"`
		}{Supervisor: "ses_leg_sup", State: "pending_review"},
	}}
	a := testRunner(t, f)
	open, complete := a.openTodoSessions(context.Background(), map[string]bool{"ses_leg": true, "ses_leg_sup": true})
	if !complete {
		t.Fatal("legacy read is complete")
	}
	if !open["ses_leg"] || !open["ses_leg_sup"] {
		t.Fatalf("legacy rows not mapped: %v", open)
	}
	if calls := f.paths(http.MethodGet, "/api/v1/todos"); len(calls) != 1 {
		t.Fatalf("legacy calls = %d, want exactly one", len(calls))
	}
}

func TestOpenTodoSessionsRouteAbsentFallsBackOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"plain 404", http.StatusNotFound, "404 page not found\n"},
		{"unregistered extension route 403", http.StatusForbidden,
			`{"error":"this extension was not granted this part of the hub's API","code":"permission_denied"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskHubFake()
			f.listStatus = tc.status
			f.listBody = tc.body
			f.legacyTodos = []hubTodo{{ID: "todo_x", Origin: "ses_x"}}
			a := testRunner(t, f)
			open, complete := a.openTodoSessions(context.Background(), map[string]bool{"ses_x": true})
			if !complete || !open["ses_x"] {
				t.Fatalf("absent route should use legacy ledger, got %v complete=%v", open, complete)
			}
			if calls := f.paths(http.MethodGet, "/api/v1/todos"); len(calls) != 1 {
				t.Fatalf("legacy calls = %d, want one", len(calls))
			}
		})
	}
}

func TestOpenTodoSessionsBusinessErrorsDoNotFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"business 404", http.StatusNotFound, `{"error":"task not found","code":"task_not_found"}`},
		{"server 500", http.StatusInternalServerError, `{"error":"boom","code":"internal_error"}`},
		{"scope denied 403", http.StatusForbidden, `{"error":"grant required","code":"permission_denied","scope":"todos.read"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskHubFake()
			f.listStatus = tc.status
			f.listBody = tc.body
			a := testRunner(t, f)
			open, complete := a.openTodoSessions(context.Background(), map[string]bool{"ses_x": true})
			if complete {
				t.Fatal("business error must be reported incomplete")
			}
			if open != nil {
				t.Fatalf("business error must not produce a map: %v", open)
			}
			if calls := f.paths(http.MethodGet, "/api/v1/todos"); len(calls) != 0 {
				t.Fatalf("business error must not replay legacy route: %v", calls)
			}
		})
	}
}

func TestOpenTodoSessionsDetailGoneTreatedEnded(t *testing.T) {
	f := newTaskHubFake()
	f.pages = []map[string]any{
		{"tasks": []any{taskRow("todo_gone", "ses_gone_o", "ses_gone_s", false, false)}, "next_cursor": ""},
	}
	f.detailStatus = map[string]int{"todo_gone": http.StatusNotFound}
	a := testRunner(t, f)
	open, complete := a.openTodoSessions(context.Background(), map[string]bool{"ses_gone_o": true, "ses_gone_s": true})
	if !complete {
		t.Fatal("404 detail is a definitive end, not a failure")
	}
	if len(open) != 0 {
		t.Fatalf("gone task must not mark sessions: %v", open)
	}
}

func TestOpenTodoSessionsDetailFailureFallsBackToSessionState(t *testing.T) {
	f := newTaskHubFake()
	f.pages = []map[string]any{
		{"tasks": []any{taskRow("todo_fail", "ses_fail_o", "ses_fail_s", false, false)}, "next_cursor": ""},
	}
	f.detailStatus = map[string]int{"todo_fail": http.StatusInternalServerError}
	a := testRunner(t, f)
	open, complete := a.openTodoSessions(context.Background(), map[string]bool{"ses_fail_o": true, "ses_fail_s": true})
	if complete {
		t.Fatal("failed detail must be reported incomplete so the run uses session state")
	}
	if !open["ses_fail_o"] {
		t.Fatalf("list-known origin stays open: %v", open)
	}
	if open["ses_fail_s"] {
		t.Fatalf("unverified supervisor must not be marked open: %v", open)
	}
	if calls := f.paths(http.MethodGet, "/api/v1/todos"); len(calls) != 0 {
		t.Fatalf("detail failure must not fall back to legacy: %v", calls)
	}
}

func TestOpenTodoSessionsEmptyInvolvedSkipsRequests(t *testing.T) {
	f := newTaskHubFake()
	a := testRunner(t, f)
	open, complete := a.openTodoSessions(context.Background(), nil)
	if !complete || len(open) != 0 {
		t.Fatalf("empty involved set: %v complete=%v", open, complete)
	}
	if len(f.calls) != 0 {
		t.Fatalf("no hub calls expected: %+v", f.calls)
	}
}

func TestLegacyOpenTodoSessionsSupervisionFilter(t *testing.T) {
	f := newTaskHubFake()
	f.marker = ""
	f.legacyTodos = []hubTodo{
		{ID: "todo_accepted", Supervision: &struct {
			Supervisor string `json:"supervisor"`
			State      string `json:"state"`
		}{Supervisor: "ses_accepted", State: "accepted"}},
		{ID: "todo_cancelled", Supervision: &struct {
			Supervisor string `json:"supervisor"`
			State      string `json:"state"`
		}{Supervisor: "ses_cancelled", State: "cancelled"}},
		{ID: "todo_open", Origin: "ses_origin", Supervision: &struct {
			Supervisor string `json:"supervisor"`
			State      string `json:"state"`
		}{Supervisor: "ses_sup", State: ""}},
		{ID: "todo_done", DoneAt: ptrTime(time.Now())},
	}
	a := testRunner(t, f)
	open := a.legacyOpenTodoSessions(context.Background())
	if !open["ses_origin"] || !open["ses_sup"] {
		t.Fatalf("expected open origin and active supervisor: %v", open)
	}
	if open["ses_accepted"] || open["ses_cancelled"] {
		t.Fatalf("terminal supervision must be excluded: %v", open)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
