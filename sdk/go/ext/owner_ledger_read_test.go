package ext

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestReadOwnerLedgerDualDomainPaginationAndMerge(t *testing.T) {
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	var gotOpts []ListTasksOptions
	personalCalls := 0
	todoCalls := 0

	src := OwnerLedgerSource{
		Tasks: func(_ context.Context, opts ListTasksOptions) (TaskListResult, error) {
			gotOpts = append(gotOpts, opts)
			switch opts.Cursor {
			case "":
				return TaskListResult{
					Tasks:             []TaskSummary{{ID: "task_one", Title: "Core 1", UpdatedAt: now}},
					NextCursor:        "cursor_one",
					OwnerRowsIncluded: true,
				}, nil
			case "cursor_one":
				return TaskListResult{
					Tasks:             []TaskSummary{{ID: "task_two", Title: "Core 2", UpdatedAt: now}},
					NextCursor:        "",
					OwnerRowsIncluded: true,
				}, nil
			default:
				return TaskListResult{}, errors.New("unexpected cursor")
			}
		},
		Personal: func(context.Context) (PersonalTodoListResult, error) {
			personalCalls++
			return PersonalTodoListResult{
				Items: []PersonalTodo{
					{ID: "task_one", Notes: "personal note", Section: "today"},
					{ID: "personal_one", Title: "Buy coffee", Section: "errands"},
				},
			}, nil
		},
		Todos: func(context.Context, ListTodosOptions) (TodoListResult, error) {
			todoCalls++
			return TodoListResult{}, nil
		},
	}

	res, err := ReadOwnerLedger(context.Background(), src, OwnerLedgerOptions{
		ActiveOnly: true,
		PageLimit:  0, // defaults to 200
	})
	if err != nil {
		t.Fatalf("ReadOwnerLedger: %v", err)
	}
	if !res.Dual || res.Legacy != nil {
		t.Fatalf("want Dual=true Legacy=nil, got Dual=%v Legacy=%+v", res.Dual, res.Legacy)
	}
	if personalCalls != 1 || todoCalls != 0 {
		t.Fatalf("personalCalls=%d todoCalls=%d, want 1 and 0", personalCalls, todoCalls)
	}
	if len(gotOpts) != 2 {
		t.Fatalf("pages = %d, want 2", len(gotOpts))
	}
	for i, opt := range gotOpts {
		if !opt.OwnerRows || opt.Filter != TaskListFilterActive || opt.Limit != 200 {
			t.Fatalf("page[%d] opts = %+v, want OwnerRows=true Filter=active Limit=200", i, opt)
		}
	}
	if gotOpts[0].Cursor != "" || gotOpts[1].Cursor != "cursor_one" {
		t.Fatalf("cursors = %q -> %q", gotOpts[0].Cursor, gotOpts[1].Cursor)
	}
	if len(res.Rows) != 3 || res.Rows[0].ID != "task_one" || res.Rows[0].Notes != "personal note" || res.Rows[1].ID != "task_two" || res.Rows[2].ID != "personal_one" {
		t.Fatalf("merged rows = %+v", res.Rows)
	}
}

func TestReadOwnerLedgerCustomPageLimitAndAllPhases(t *testing.T) {
	var got ListTasksOptions
	res, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
		Tasks: func(_ context.Context, opts ListTasksOptions) (TaskListResult, error) {
			got = opts
			return TaskListResult{OwnerRowsIncluded: true}, nil
		},
		Personal: func(context.Context) (PersonalTodoListResult, error) {
			return PersonalTodoListResult{}, nil
		},
	}, OwnerLedgerOptions{ActiveOnly: false, PageLimit: 42})
	if err != nil {
		t.Fatalf("ReadOwnerLedger: %v", err)
	}
	if !res.Dual || got.Filter != TaskListFilterAll || got.Limit != 42 || !got.OwnerRows {
		t.Fatalf("opts=%+v res=%+v", got, res)
	}
}

func TestReadOwnerLedgerRouteAbsenceAndFallbackMatrix(t *testing.T) {
	preHandlerAbsent := &HubHTTPError{
		StatusCode: http.StatusNotFound,
		Code:       "not_found",
		Message:    "Not Found",
		Body:       []byte(`{"error":"Not Found","code":"not_found"}`),
	}
	businessErr := &HubHTTPError{
		StatusCode: http.StatusInternalServerError,
		Code:       "internal",
		Message:    "boom",
	}
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	t.Run("tasks pre-handler absent with LegacyFallback=false reports Dual=false", func(t *testing.T) {
		todosCalled := false
		personalCalled := false
		res, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks: func(context.Context, ListTasksOptions) (TaskListResult, error) {
				return TaskListResult{}, preHandlerAbsent
			},
			Personal: func(context.Context) (PersonalTodoListResult, error) {
				personalCalled = true
				return PersonalTodoListResult{}, nil
			},
			Todos: func(context.Context, ListTodosOptions) (TodoListResult, error) {
				todosCalled = true
				return TodoListResult{}, nil
			},
		}, OwnerLedgerOptions{LegacyFallback: false})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Dual || res.Rows != nil || res.Legacy != nil || todosCalled || personalCalled {
			t.Fatalf("got res=%+v personal=%v todos=%v", res, personalCalled, todosCalled)
		}
	})

	t.Run("tasks pre-handler absent with LegacyFallback=true converts legacy todos", func(t *testing.T) {
		var gotClosedLimit int
		res, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks: func(context.Context, ListTasksOptions) (TaskListResult, error) {
				return TaskListResult{}, preHandlerAbsent
			},
			Todos: func(_ context.Context, opts ListTodosOptions) (TodoListResult, error) {
				gotClosedLimit = opts.ClosedLimit
				return TodoListResult{
					Todos: []Todo{
						{
							ID:                     "legacy_todo_one",
							Title:                  "Legacy open",
							Notes:                  "n",
							Project:                "core",
							EffectiveDirectionID:   "direction_one",
							EffectiveDirectionName: "Dir",
							CreatedAt:              now,
							UpdatedAt:              now,
							Ask:                    json.RawMessage(`{"question":"ok?"}`),
						},
						{
							ID:    "todo_ask_2",
							Title: "Ask row",
							Ask:   json.RawMessage(`null`),
						},
					},
					Partial: true,
				}, nil
			},
		}, OwnerLedgerOptions{LegacyFallback: true, LegacyClosedLimit: 7})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gotClosedLimit != 7 {
			t.Fatalf("closed_limit = %d, want 7", gotClosedLimit)
		}
		if res.Dual || res.Legacy == nil || !res.Legacy.Partial {
			t.Fatalf("unexpected legacy envelope: %+v", res)
		}
		if len(res.Rows) != 2 {
			t.Fatalf("rows = %+v", res.Rows)
		}
		if res.Rows[0].Domain != OwnerLedgerDomainLegacy || !res.Rows[0].AskPending || res.Rows[0].DirectionID != "direction_one" {
			t.Fatalf("row[0] = %+v", res.Rows[0])
		}
		if !res.Rows[1].AskPending {
			t.Fatalf("row[1] should mark AskPending from todo_ask_ prefix: %+v", res.Rows[1])
		}
	})

	t.Run("later page missing marker falls back cleanly", func(t *testing.T) {
		res, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks: func(_ context.Context, opts ListTasksOptions) (TaskListResult, error) {
				if opts.Cursor == "" {
					return TaskListResult{
						Tasks:             []TaskSummary{{ID: "task_one", Title: "Page 1"}},
						NextCursor:        "cursor_two",
						OwnerRowsIncluded: true,
					}, nil
				}
				return TaskListResult{
					Tasks:             []TaskSummary{{ID: "task_two", Title: "Page 2"}},
					OwnerRowsIncluded: false,
				}, nil
			},
			Todos: func(context.Context, ListTodosOptions) (TodoListResult, error) {
				return TodoListResult{Todos: []Todo{{ID: "legacy_two", Title: "Fallback"}}}, nil
			},
		}, OwnerLedgerOptions{LegacyFallback: true})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Dual || len(res.Rows) != 1 || res.Rows[0].ID != "legacy_two" {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("tasks non-route-absence error propagates without fallback", func(t *testing.T) {
		todosCalled := false
		_, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks: func(context.Context, ListTasksOptions) (TaskListResult, error) {
				return TaskListResult{}, businessErr
			},
			Todos: func(context.Context, ListTodosOptions) (TodoListResult, error) {
				todosCalled = true
				return TodoListResult{}, nil
			},
		}, OwnerLedgerOptions{LegacyFallback: true})
		if !errors.Is(err, businessErr) || todosCalled {
			t.Fatalf("err=%v todosCalled=%v", err, todosCalled)
		}
	})

	t.Run("personal pre-handler absent degrades to tasks-only Dual=true", func(t *testing.T) {
		res, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks: func(context.Context, ListTasksOptions) (TaskListResult, error) {
				return TaskListResult{
					Tasks:             []TaskSummary{{ID: "task_one", Title: "Only task"}},
					OwnerRowsIncluded: true,
				}, nil
			},
			Personal: func(context.Context) (PersonalTodoListResult, error) {
				return PersonalTodoListResult{}, preHandlerAbsent
			},
		}, OwnerLedgerOptions{LegacyFallback: true})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.Dual || res.Legacy != nil || len(res.Rows) != 1 || res.Rows[0].ID != "task_one" {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("personal non-route-absence error propagates", func(t *testing.T) {
		_, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks: func(context.Context, ListTasksOptions) (TaskListResult, error) {
				return TaskListResult{OwnerRowsIncluded: true}, nil
			},
			Personal: func(context.Context) (PersonalTodoListResult, error) {
				return PersonalTodoListResult{}, businessErr
			},
		}, OwnerLedgerOptions{LegacyFallback: true})
		if !errors.Is(err, businessErr) {
			t.Fatalf("err = %v, want %v", err, businessErr)
		}
	})

	t.Run("legacy todos error propagates", func(t *testing.T) {
		_, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks: func(context.Context, ListTasksOptions) (TaskListResult, error) {
				return TaskListResult{OwnerRowsIncluded: false}, nil
			},
			Todos: func(context.Context, ListTodosOptions) (TodoListResult, error) {
				return TodoListResult{}, businessErr
			},
		}, OwnerLedgerOptions{LegacyFallback: true})
		if !errors.Is(err, businessErr) {
			t.Fatalf("err = %v, want %v", err, businessErr)
		}
	})
}

func TestReadOwnerLedgerNilCallbacksNeverPanic(t *testing.T) {
	t.Run("nil Tasks callback returns error", func(t *testing.T) {
		_, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{}, OwnerLedgerOptions{})
		if err == nil {
			t.Fatal("expected error when Tasks callback is nil")
		}
	})

	t.Run("nil Personal callback degrades to tasks-only", func(t *testing.T) {
		res, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks: func(context.Context, ListTasksOptions) (TaskListResult, error) {
				return TaskListResult{
					Tasks:             []TaskSummary{{ID: "task_one", Title: "Core"}},
					OwnerRowsIncluded: true,
				}, nil
			},
		}, OwnerLedgerOptions{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.Dual || len(res.Rows) != 1 || res.Rows[0].ID != "task_one" {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("nil Todos callback when LegacyFallback requested returns error", func(t *testing.T) {
		_, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks: func(context.Context, ListTasksOptions) (TaskListResult, error) {
				return TaskListResult{OwnerRowsIncluded: false}, nil
			},
		}, OwnerLedgerOptions{LegacyFallback: true})
		if err == nil {
			t.Fatal("expected error when Todos callback is nil with LegacyFallback=true")
		}
	})
}

func TestReadOwnerLedgerWithHubHTTPClientConcurrent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/tasks":
			w.Header().Set(TaskOwnerRowsHeader, "1")
			if r.URL.Query().Get("cursor") == "" {
				_, _ = io.WriteString(w, `{"tasks":[{"id":"task_one","title":"One"}],"counts":{"open":2},"next_cursor":"page_two"}`)
				return
			}
			_, _ = io.WriteString(w, `{"tasks":[{"id":"task_two","title":"Two"}],"counts":{"open":2}}`)
		case "/api/v1/modules/personal-todos/items":
			_, _ = io.WriteString(w, `{"items":[{"id":"personal_one","title":"Milk"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
	if err != nil {
		t.Fatal(err)
	}
	src := OwnerLedgerSource{
		Tasks:    c.ListTasks,
		Personal: c.ListPersonalTodoItems,
		Todos:    c.ListTodos,
	}

	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := ReadOwnerLedger(context.Background(), src, OwnerLedgerOptions{LegacyFallback: true})
			if err == nil && (!res.Dual || len(res.Rows) != 3) {
				err = errors.New("unexpected merged ledger size")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent ReadOwnerLedger failed: %v", err)
		}
	}
}

func TestReadOwnerLedgerN1ExtensionRoute403FallbackAndDegradation(t *testing.T) {
	unregistered403Body := `{"error":"this extension was not granted this part of the hub's API","code":"permission_denied"}`
	missingScope403Body := `{"error":"this extension was not granted this part of the hub's API","code":"permission_denied","scope":"todos.read"}`

	t.Run("tasks unregistered 403 falls back to legacy todos", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/tasks":
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, unregistered403Body)
			case "/api/v1/todos":
				_, _ = io.WriteString(w, `{"todos":[{"id":"legacy_1","title":"From N-1 hub"}]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
		if err != nil {
			t.Fatal(err)
		}
		res, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks:    c.ListTasks,
			Personal: c.ListPersonalTodoItems,
			Todos:    c.ListTodos,
		}, OwnerLedgerOptions{LegacyFallback: true})
		if err != nil {
			t.Fatalf("ReadOwnerLedger on N-1 403 tasks route failed: %v", err)
		}
		if res.Dual || res.Legacy == nil || len(res.Rows) != 1 || res.Rows[0].ID != "legacy_1" {
			t.Fatalf("unexpected fallback result: %+v", res)
		}
	})

	t.Run("personal-todos unregistered 403 degrades to tasks-only", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/tasks":
				w.Header().Set(TaskOwnerRowsHeader, "1")
				_, _ = io.WriteString(w, `{"tasks":[{"id":"task_1","title":"Core task"}],"counts":{"open":1}}`)
			case "/api/v1/modules/personal-todos/items":
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, unregistered403Body)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
		if err != nil {
			t.Fatal(err)
		}
		res, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks:    c.ListTasks,
			Personal: c.ListPersonalTodoItems,
			Todos:    c.ListTodos,
		}, OwnerLedgerOptions{LegacyFallback: true})
		if err != nil {
			t.Fatalf("ReadOwnerLedger on N-1 403 personal route failed: %v", err)
		}
		if !res.Dual || res.Legacy != nil || len(res.Rows) != 1 || res.Rows[0].ID != "task_1" {
			t.Fatalf("unexpected tasks-only degradation result: %+v", res)
		}
	})

	t.Run("missing todos.read scope 403 does not fall back or degrade", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			failPath string
		}{
			{"tasks missing scope", "/api/v1/tasks"},
			{"personal missing scope", "/api/v1/modules/personal-todos/items"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				todosCalled := false
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == tc.failPath {
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, missingScope403Body)
						return
					}
					switch r.URL.Path {
					case "/api/v1/tasks":
						w.Header().Set(TaskOwnerRowsHeader, "1")
						_, _ = io.WriteString(w, `{"tasks":[{"id":"task_1","title":"Core task"}],"counts":{"open":1}}`)
					case "/api/v1/todos":
						todosCalled = true
						_, _ = io.WriteString(w, `{"todos":[]}`)
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()

				c, err := NewHubHTTPClient(srv.URL, "pext_fixture")
				if err != nil {
					t.Fatal(err)
				}
				_, err = ReadOwnerLedger(context.Background(), OwnerLedgerSource{
					Tasks:    c.ListTasks,
					Personal: c.ListPersonalTodoItems,
					Todos:    c.ListTodos,
				}, OwnerLedgerOptions{LegacyFallback: true})
				var httpErr *HubHTTPError
				if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusForbidden {
					t.Fatalf("expected 403 HubHTTPError, got %v", err)
				}
				if todosCalled {
					t.Fatal("missing-scope 403 must not fall back to /api/v1/todos")
				}
			})
		}
	})
}
