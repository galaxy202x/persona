package hubapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

// The transcript's version comes back with the items; pages that disagree have none.
func TestItemsPagedHistory(t *testing.T) {
	for _, tc := range []struct{ first, second, want string }{
		{"v1", "v1", "v1"}, {"v1", "v2", ""}, {"", "v1", ""}, {"v1", "", ""}, {"", "", ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seq, more, history := 1, true, tc.first
			if r.URL.Query().Get("after_seq") == "1" {
				seq, more, history = 2, false, tc.second
			}
			_, _ = fmt.Fprintf(w, `{"items":[{"id":"n","seq":%d,"ts":"2026-08-15T09:00:00Z","role":"user","kind":"text","text":"x"}],"more_after":%t,"history":%q}`, seq, more, history)
		}))
		h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
		p, err := h.ItemsPaged(context.Background(), "m1", "s1", ItemsQuery{Fold: true})
		srv.Close()
		if err != nil || len(p.Items) != 2 || p.History != tc.want {
			t.Errorf("pages %q, %q: history %q, %d items, %v; want %q", tc.first, tc.second, p.History, len(p.Items), err, tc.want)
		}
	}
}

// Split ends the open stretch of work at a seq, and JoinFolds gives the whole stretch back.
func TestItemsPagedSplitAndJoin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"history":"v1","items":[
			{"id":"a","seq":1,"ts":"2026-08-15T09:00:01Z","role":"assistant","kind":"tool_use","tool_name":"Edit","tool_use_id":"c1","tool_input":{"file_path":"/r/a.go"}},
			{"id":"b","seq":2,"ts":"2026-08-15T09:00:02Z","role":"user","kind":"tool_result","tool_use_id":"c1","is_error":true},
			{"id":"c","seq":3,"ts":"2026-08-15T09:00:03Z","role":"assistant","kind":"tool_use","tool_name":"Edit","tool_use_id":"c2","tool_input":{"file_path":"/r/a.go"}},
			{"id":"d","seq":4,"ts":"2026-08-15T09:00:04Z","role":"assistant","kind":"tool_use","tool_name":"Bash","tool_use_id":"c3","tool_input":{}}]}`))
	}))
	defer srv.Close()
	h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
	whole, err := h.ItemsPaged(context.Background(), "m1", "s1", ItemsQuery{Fold: true})
	if err != nil || len(whole.Items) != 1 {
		t.Fatalf("whole: %+v, %v", whole.Items, err)
	}
	parts, err := h.ItemsPaged(context.Background(), "m1", "s1", ItemsQuery{Fold: true, Split: 2})
	if err != nil || len(parts.Items) != 2 {
		t.Fatalf("split: %+v, %v", parts.Items, err)
	}
	a, b := parts.Items[0], parts.Items[1]
	if a.Fold.To != 2 || b.Seq != 3 || !b.At.Equal(time.Date(2026, 8, 15, 9, 0, 3, 0, time.UTC)) {
		t.Fatalf("split at the wrong seq: %+v %+v", a, b)
	}
	if got := JoinFolds(a, b); !reflect.DeepEqual(got, whole.Items[0]) {
		t.Fatalf("joined %+v %+v, want %+v", got, got.Fold, whole.Items[0].Fold)
	}
	if a.Fold.To != 2 || a.Fold.Calls != 1 {
		t.Fatalf("JoinFolds changed its input: %+v", a.Fold)
	}
}

// Without a Split, work that starts at seq 0 is one stretch.
func TestItemsPagedNoSplitAtSeqZero(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"history":"v1","items":[
			{"id":"a","seq":0,"ts":"2026-08-15T09:00:00Z","role":"assistant","kind":"tool_use","tool_name":"Bash","tool_use_id":"c1","tool_input":{}},
			{"id":"b","seq":1,"ts":"2026-08-15T09:00:01Z","role":"user","kind":"tool_result","tool_use_id":"c1"}]}`))
	}))
	defer srv.Close()
	h := &HTTP{Base: srv.URL, Token: "tok-placeholder", Client: srv.Client()}
	p, err := h.ItemsPaged(context.Background(), "m1", "s1", ItemsQuery{Fold: true})
	if err != nil || len(p.Items) != 1 {
		t.Fatalf("items %+v, %v", p.Items, err)
	}
	if f := p.Items[0].Fold; f == nil || f.From != 0 || f.To != 1 || f.Calls != 1 {
		t.Fatalf("fold %+v", f)
	}
}
