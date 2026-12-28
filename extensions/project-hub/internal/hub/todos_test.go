package hub

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

// Ephemeral ports may receive anonymous root probes; do not count them as pagination requests or return synthetic data.
func todoServer(t *testing.T, handle http.HandlerFunc) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && r.Header.Get("Authorization") == "" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/api/v1/todos" || r.Method != "GET" || r.Header.Get("Authorization") == "" {
			t.Error("待办列表请求路径或授权错误")
			http.NotFound(w, r)
			return
		}
		handle(w, r)
	}))
}

func TestTodosPagesAndLegacy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy int
	}{
		{"分页去重", 0}, {"忽略分页参数", 1}, {"拒绝分页参数", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := todoServer(t, func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				q := r.URL.Query()
				if r.Method != "GET" || r.URL.Path != "/api/v1/todos" || q.Has("closed_limit") {
					t.Errorf("请求不符：%s", r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				if n == 1 && (q.Get("limit") != "200" || q.Has("cursor")) {
					t.Error("首页未请求分页")
				}
				if tc.legacy != 0 {
					if tc.legacy == 2 && n == 1 {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if n != int32(tc.legacy) || n == 2 && len(q) != 0 {
						t.Error("错误续取关闭游标或未无参回退")
					}
					fmt.Fprint(w, `{"todos":[{"id":"a"},{"id":"b"},{"id":"c","done_at":"2025-01-01T00:00:00Z"}],"counts":{"open":2},"partial":true,"closed_has_more":true,"closed_next_cursor":"history"}`)
					return
				}
				if n == 1 {
					fmt.Fprint(w, `{"todos":[{"id":"a"},{"id":"b"}],"counts":{"open":3},"has_more":true,"next_cursor":"p+2/=","partial":true}`)
					return
				}
				if n != 2 || q.Get("limit") != "200" || q.Get("cursor") != "p+2/=" {
					t.Error("游标或页大小不符")
				}
				fmt.Fprint(w, `{"todos":[{"id":"b"},{"id":"c"}]}`)
			})
			defer srv.Close()
			c, err := New(nil, srv.URL, "synthetic")
			if err != nil {
				t.Fatal(err)
			}
			got, err := c.Todos(t.Context())
			if err != nil || len(got) != 3 || got[0].ID != "a" || got[1].ID != "b" || got[2].ID != "c" {
				t.Fatalf("返回 %d 条，错误：%v", len(got), err)
			}
		})
	}
}

func TestSnapshotPageCapWithOnlyHistoryLeft(t *testing.T) {
	var calls atomic.Int32
	srv := todoServer(t, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			fmt.Fprint(w, `{"todos":[{"id":"active"},{"id":"later"}],"counts":{"open":1,"sections":{"someday":1}},"has_more":true,"next_cursor":"1"}`)
			return
		}
		fmt.Fprintf(w, `{"todos":[{"id":"old%d","done_at":"2025-01-01T00:00:00Z"}],"has_more":true,"next_cursor":"%d"}`, n, n)
	})
	defer srv.Close()
	c, err := New(nil, srv.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Snapshot(t.Context())
	if err != nil || !s.ClosedHasMore || len(s.Todos) != 51 || calls.Load() != 50 {
		t.Fatalf("请求 %d 次，返回 %d 条，历史截断 %v，错误：%v", calls.Load(), len(s.Todos), s.ClosedHasMore, err)
	}
}

func TestTodosRejectIncompleteOpenSet(t *testing.T) {
	for _, tc := range []struct {
		name  string
		last  string
		calls int32
		want  error
	}{
		{"缺少游标", `{"has_more":true}`, 1, ErrTodoCursor},
		{"游标重复", `{"has_more":true,"next_cursor":"1"}`, 2, ErrTodoCursor},
		{"游标回环", `{"has_more":true,"next_cursor":"1"}`, 3, ErrTodoCursor},
		{"页数超限", `{"has_more":true,"next_cursor":"50"}`, 50, ErrTodoPages},
		{"未知截断", `{"partial":true}`, 1, ErrTodoIncomplete},
		{"超限", `{"oversized":true}`, 1, ErrTodoIncomplete},
		{"开放项不足", `{"counts":{"open":2},"partial":true,"closed_has_more":true,"todos":[{"id":"a"},{"id":"a"}]}`, 1, ErrTodoIncomplete},
		{"末页中断", `{"partial":true}`, 2, ErrTodoIncomplete},
		{"首请求无权限", "", 1, nil},
		{"后续请求拒绝游标", "", 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := todoServer(t, func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if n < tc.calls {
					fmt.Fprintf(w, `{"has_more":true,"next_cursor":"%d","todos":[{"id":"row%d"}]}`, n, n)
				} else if tc.last != "" {
					fmt.Fprint(w, tc.last)
				} else if n == 1 {
					w.WriteHeader(http.StatusForbidden)
				} else {
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			defer srv.Close()
			c, err := New(nil, srv.URL, "synthetic")
			if err != nil {
				t.Fatal(err)
			}
			got, err := c.Todos(t.Context())
			var h *ext.HubHTTPError
			if got != nil || calls.Load() != tc.calls || (tc.want == nil && !errors.As(err, &h)) || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("请求 %d 次，返回 %d 条，错误：%v", calls.Load(), len(got), err)
			}
		})
	}
}

func TestSnapshotParsesCausalAndLinkedAt(t *testing.T) {
	srv := todoServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"todos":[{"id":"td2","title":"续接任务","continues":"td1","lineage":[{"todo_id":"td1","superseded_by":"td2"},{"todo_id":"td2","continues":"td1"}],"agents":[{"machine_id":"m1","session_id":"s1","linked_at":"2026-12-25T01:00:00Z","released_at":"2026-12-25T02:00:00Z","title":"首轮会话"}]}]}`)
	})
	defer srv.Close()
	c, err := New(nil, srv.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	snap, err := c.Snapshot(t.Context())
	if err != nil || len(snap.Todos) != 1 {
		t.Fatalf("Snapshot failed: err=%v len=%d", err, len(snap.Todos))
	}
	ag := snap.Todos[0].Agents[0]
	if ag.LinkedAt.IsZero() || ag.ReleasedAt == nil || ag.ReleasedAt.IsZero() {
		t.Fatalf("TodoAgent linked_at/released_at 未解析：%+v", ag)
	}
	causal := snap.Causal["td2"]
	if causal.Continues != "td1" || len(causal.Lineage) != 2 || len(causal.Agents) != 1 || causal.Agents[0].LinkedAt.IsZero() {
		t.Fatalf("TodoCausal 未完整解析：%+v", causal)
	}
}
