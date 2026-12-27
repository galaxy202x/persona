package ext

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestListTasksOwnerRowsHeaderAndFilters(t *testing.T) {
	tests := []struct {
		name           string
		opts           ListTasksOptions
		headerVal      string
		body           string
		wantQuery      string
		wantOwnerRows  bool
		wantFirstTitle string
	}{
		{
			name:          "owner_rows honored when header is 1",
			opts:          ListTasksOptions{Filter: TaskListFilterActive, OwnerRows: true, Limit: 25},
			headerVal:     "1",
			body:          `{"tasks":[{"id":"task_one","title":"Active task","phase":"in_progress","updated_at":"2026-12-26T10:00:00Z"}],"counts":{"open":1,"closed":0,"needs_you":0}}`,
			wantQuery:     "filter=active&include=owner_rows&limit=25",
			wantOwnerRows: true,
		},
		{
			name:          "owner_rows false when header missing even if json tries to set field",
			opts:          ListTasksOptions{Filter: TaskListFilterClosed, OwnerRows: true},
			headerVal:     "",
			body:          `{"tasks":[],"counts":{"open":0,"closed":2,"needs_you":0},"owner_rows_included":true}`,
			wantQuery:     "filter=closed&include=owner_rows",
			wantOwnerRows: false,
		},
		{
			name:          "owner_rows false when header is not 1",
			opts:          ListTasksOptions{OwnerRows: true},
			headerVal:     "true",
			body:          `{"tasks":[],"counts":{}}`,
			wantQuery:     "include=owner_rows",
			wantOwnerRows: false,
		},
		{
			name:          "all filter omitted from query",
			opts:          ListTasksOptions{Filter: TaskListFilterAll, Query: "ship", Cursor: "cursor_nine"},
			headerVal:     "0",
			body:          `{"tasks":[],"counts":{},"next_cursor":"cursor_ten"}`,
			wantQuery:     "cursor=cursor_nine&q=ship",
			wantOwnerRows: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotQuery string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/tasks" {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				gotQuery = r.URL.RawQuery
				if tc.headerVal != "" {
					w.Header().Set(TaskOwnerRowsHeader, tc.headerVal)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
			if err != nil {
				t.Fatal(err)
			}
			res, err := c.ListTasks(context.Background(), tc.opts)
			if err != nil {
				t.Fatalf("ListTasks: %v", err)
			}
			if gotQuery != tc.wantQuery {
				t.Fatalf("query = %q, want %q", gotQuery, tc.wantQuery)
			}
			if res.OwnerRowsIncluded != tc.wantOwnerRows {
				t.Fatalf("OwnerRowsIncluded = %v, want %v", res.OwnerRowsIncluded, tc.wantOwnerRows)
			}
		})
	}
}

func TestListTasksErrorPropagation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":"boom","code":"internal"}`)
	}))
	defer srv.Close()

	c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ListTasks(context.Background(), ListTasksOptions{Limit: 10})
	var httpErr *HubHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusInternalServerError || httpErr.Code != "internal" {
		t.Fatalf("err = %#v, want 500 internal", err)
	}
}

func TestUpdateTaskRequestMarshalJSONBoundaries(t *testing.T) {
	emptyStr := ""
	emptyAfter := []string{}
	afterDeps := []string{"task_one", "task_two"}
	title := "Renamed"
	doneFalse := false
	resp := &wire.TodoEventResponsible{Kind: "person", Name: "Alice"}

	tests := []struct {
		name    string
		req     UpdateTaskRequest
		want    string
		wantErr bool
	}{
		{
			name: "empty request omits all fields",
			req:  UpdateTaskRequest{},
			want: `{}`,
		},
		{
			name: "explicit empty strings and empty slice clear fields",
			req: UpdateTaskRequest{
				Title:       &title,
				Notes:       &emptyStr,
				Done:        &doneFalse,
				Project:     &emptyStr,
				PartOf:      &emptyStr,
				After:       &emptyAfter,
				DueAt:       &emptyStr,
				Priority:    &emptyStr,
				Audience:    &emptyStr,
				DirectionID: &emptyStr,
			},
			want: `{"title":"Renamed","notes":"","done":false,"project":"","part_of":"","after":[],"due_at":"","priority":"","audience":"","direction_id":""}`,
		},
		{
			name: "responsible set encodes object",
			req:  UpdateTaskRequest{After: &afterDeps, Responsible: resp},
			want: `{"after":["task_one","task_two"],"responsible":{"kind":"person","name":"Alice"}}`,
		},
		{
			name: "clear responsible emits null alongside other fields",
			req:  UpdateTaskRequest{Title: &title, ClearResponsible: true},
			want: `{"title":"Renamed","responsible":null}`,
		},
		{
			name:    "both responsible and clear responsible rejected",
			req:     UpdateTaskRequest{Responsible: resp, ClearResponsible: true},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.req)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %s", raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("MarshalJSON: %v", err)
			}
			assertJSONRawEqual(t, raw, tc.want)
		})
	}
}

func TestTaskMethodsValidateIDAndEscapePath(t *testing.T) {
	badIDs := []string{"", "   ", ".", ".."}
	calls := []struct {
		name string
		fn   func(c *HubHTTPClient, id string) error
	}{
		{"GetTask", func(c *HubHTTPClient, id string) error { _, err := c.GetTask(context.Background(), id); return err }},
		{"UpdateTask", func(c *HubHTTPClient, id string) error {
			_, err := c.UpdateTask(context.Background(), id, UpdateTaskRequest{})
			return err
		}},
		{"RecordTaskOutcome", func(c *HubHTTPClient, id string) error {
			_, err := c.RecordTaskOutcome(context.Background(), id, TaskOutcomeRequest{Question: "q", Choice: "c"})
			return err
		}},
		{"SetTaskExternalRun", func(c *HubHTTPClient, id string) error {
			_, err := c.SetTaskExternalRun(context.Background(), id, wire.TodoEventExternalRun{Source: "s", RunID: "r"})
			return err
		}},
		{"ClearTaskExternalRun", func(c *HubHTTPClient, id string) error {
			_, err := c.ClearTaskExternalRun(context.Background(), id)
			return err
		}},
	}

	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
	if err != nil {
		t.Fatal(err)
	}

	for _, call := range calls {
		for _, id := range badIDs {
			if err := call.fn(c, id); err == nil {
				t.Errorf("%s(%q) succeeded, want validation error", call.name, id)
			}
		}
	}
	if requests != 0 {
		t.Fatalf("invalid task IDs triggered %d HTTP requests, want 0", requests)
	}

	// Verify special characters in task ID are path-escaped.
	var gotEscapedPath string
	escSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEscapedPath = r.URL.EscapedPath()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"task":{"id":"task/1 2","title":"Escaped"}}`)
	}))
	defer escSrv.Close()
	escClient, _ := NewHubHTTPClient(escSrv.URL, "pext_fixture")
	got, err := escClient.GetTask(context.Background(), "task/1 2")
	if err != nil {
		t.Fatalf("GetTask escaped: %v", err)
	}
	if gotEscapedPath != "/api/v1/tasks/task%2F1%202" || got.ID != "task/1 2" {
		t.Fatalf("escaped path = %q, task = %+v", gotEscapedPath, got)
	}
}

func TestTaskMethodsMissingTaskEnvelopeAndHTTPErrors(t *testing.T) {
	t.Run("missing task envelope rejected across get create update", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		}))
		defer srv.Close()
		c, _ := NewHubHTTPClient(srv.URL, "pext_fixture")

		for _, tc := range []struct {
			name string
			fn   func() error
		}{
			{"GetTask", func() error { _, err := c.GetTask(context.Background(), "task_one"); return err }},
			{"CreateTask", func() error { _, err := c.CreateTask(context.Background(), CreateTaskRequest{Title: "x"}); return err }},
			{"UpdateTask", func() error {
				_, err := c.UpdateTask(context.Background(), "task_one", UpdateTaskRequest{})
				return err
			}},
		} {
			err := tc.fn()
			if err == nil || !strings.Contains(err.Error(), "missing task") {
				t.Errorf("%s error = %v, want missing task", tc.name, err)
			}
		}
	})

	t.Run("http errors propagate across all mutation methods", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"denied","code":"permission_denied"}`)
		}))
		defer srv.Close()
		c, _ := NewHubHTTPClient(srv.URL, "pext_fixture")

		for _, tc := range []struct {
			name string
			fn   func() error
		}{
			{"GetTask", func() error { _, err := c.GetTask(context.Background(), "task_one"); return err }},
			{"CreateTask", func() error { _, err := c.CreateTask(context.Background(), CreateTaskRequest{Title: "x"}); return err }},
			{"UpdateTask", func() error {
				_, err := c.UpdateTask(context.Background(), "task_one", UpdateTaskRequest{})
				return err
			}},
			{"RecordTaskOutcome", func() error {
				_, err := c.RecordTaskOutcome(context.Background(), "task_one", TaskOutcomeRequest{Question: "q", Choice: "c"})
				return err
			}},
			{"SetTaskExternalRun", func() error {
				_, err := c.SetTaskExternalRun(context.Background(), "task_one", wire.TodoEventExternalRun{Source: "ci", RunID: "run_one"})
				return err
			}},
			{"ClearTaskExternalRun", func() error { _, err := c.ClearTaskExternalRun(context.Background(), "task_one"); return err }},
		} {
			err := tc.fn()
			var httpErr *HubHTTPError
			if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusForbidden || httpErr.Code != "permission_denied" {
				t.Errorf("%s error = %#v, want 403 permission_denied", tc.name, err)
			}
		}
	})
}

func TestCreateTaskAndOutcomeOmitemptyAndFullDecode(t *testing.T) {
	due := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	reopened := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	seen := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	proj := "sdk"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tasks":
			assertJSONRequestBody(t, r, `{"title":"Full task","notes":"n","project":"sdk","kind":"coding","due_at":"2026-12-27T15:00:00Z","priority":"high","audience":"owner","direction_id":"direction_one","responsible":{"kind":"person","name":"Bob"}}`)
			_, _ = io.WriteString(w, `{"task":{
				"id":"task_full","manager":"assistant","title":"Full task","phase":"open",
				"updated_at":"2026-12-26T12:00:00Z","wait":{"kind":"user"},"idle":{"since":"2026-12-26T11:00:00Z"},
				"notes":"n","cancelled_reason":"none","reopened_at":"2026-12-26T11:00:00Z",
				"seen_at":"2026-12-26T12:00:00Z","start_error":"retry"
			}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tasks/task_full/decisions":
			// Reason and Ref are omitted when empty, while source is always "outcome".
			assertJSONRequestBody(t, r, `{"question":"Ship?","choice":"Yes","source":"outcome"}`)
			_, _ = io.WriteString(w, `{"decision":{
				"id":"decision_cur","todo_id":"task_full","question":"Ship?","choice":"Yes","reason":"",
				"source":"outcome","source_machine":"host_example","source_session":"session_one","source_message":"message_one",
				"supersedes_id":"decision_prev","superseded_by":"","created_at":"2026-12-26T12:00:00Z"
			},"inserted":true}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/tasks/task_full/external-run":
			assertJSONRequestBody(t, r, "")
			_, _ = io.WriteString(w, `{"task":{"id":"task_full","title":"Full task"},"changed":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
	if err != nil {
		t.Fatal(err)
	}

	created, err := c.CreateTask(context.Background(), CreateTaskRequest{
		Title:       "Full task",
		Notes:       "n",
		Project:     &proj,
		Kind:        "coding",
		DueAt:       &due,
		Priority:    "high",
		Audience:    "owner",
		DirectionID: "direction_one",
		Responsible: &wire.TodoEventResponsible{Kind: "person", Name: "Bob"},
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if created.ID != "task_full" || created.StartError != "retry" || created.CancelledReason != "none" {
		t.Fatalf("created = %+v", created)
	}
	if created.ReopenedAt == nil || !created.ReopenedAt.Equal(reopened) || created.SeenAt == nil || !created.SeenAt.Equal(seen) {
		t.Fatalf("timestamps = reopened:%v seen:%v", created.ReopenedAt, created.SeenAt)
	}
	if string(created.Wait) != `{"kind":"user"}` || string(created.Idle) != `{"since":"2026-12-26T11:00:00Z"}` {
		t.Fatalf("raw fields = wait:%s idle:%s", created.Wait, created.Idle)
	}

	out, err := c.RecordTaskOutcome(context.Background(), "task_full", TaskOutcomeRequest{Question: "Ship?", Choice: "Yes"})
	if err != nil {
		t.Fatalf("RecordTaskOutcome: %v", err)
	}
	if !out.Inserted || out.Decision.SourceMachine != "host_example" || out.Decision.SupersedesID != "decision_prev" || !out.Decision.CreatedAt.Equal(seen) {
		t.Fatalf("outcome = %+v", out)
	}

	cleared, err := c.ClearTaskExternalRun(context.Background(), "task_full")
	if err != nil {
		t.Fatalf("ClearTaskExternalRun: %v", err)
	}
	if cleared.Changed || cleared.Task.ID != "task_full" {
		t.Fatalf("cleared = %+v", cleared)
	}
}

func TestTaskClientConcurrentRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/tasks" {
			w.Header().Set(TaskOwnerRowsHeader, "1")
			_, _ = io.WriteString(w, `{"tasks":[{"id":"task_one","title":"One"}],"counts":{"open":1}}`)
			return
		}
		_, _ = io.WriteString(w, `{"task":{"id":"task_one","title":"One"}}`)
	}))
	defer srv.Close()

	c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := range 20 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				res, err := c.ListTasks(context.Background(), ListTasksOptions{OwnerRows: true})
				if err == nil && (!res.OwnerRowsIncluded || len(res.Tasks) != 1) {
					err = errors.New("unexpected list result")
				}
				errs <- err
				return
			}
			task, err := c.GetTask(context.Background(), "task_one")
			if err == nil && task.ID != "task_one" {
				err = errors.New("unexpected task id")
			}
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent task call failed: %v", err)
		}
	}
}
