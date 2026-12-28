package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSessionPathsAndNoRedirect(t *testing.T) {
	for _, id := range []string{"", "..", ".", "x/y", "a\\b", "x\n"} {
		if _, e := Path(id); e == nil {
			t.Fatal(id)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/sessions" {
			t.Error("跟随了重定向")
		}
		http.Redirect(w, r, "/unexpected", 302)
	}))
	defer srv.Close()
	c, e := New(nil, srv.URL, "synthetic")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = c.Sessions(t.Context(), "lab"); e == nil {
		t.Fatal("未拒绝跳转")
	}
	if _, e = c.Launch(t.Context(), Start{Machine: "lab", Cwd: "/tmp", Prompt: "sample", Mode: "unrestricted"}); e == nil {
		t.Fatal("错误权限模式")
	}
}

type pages struct {
	RPC
	loop bool
}

func (p pages) KBList(ctx context.Context, q wire.KBListParams) (wire.KBListResult, error) {
	i := 1
	if q.Offset == 0 || p.loop {
		return wire.KBListResult{Items: []wire.KBEntry{{ID: "a"}}, NextOffset: &i}, nil
	}
	return wire.KBListResult{Items: []wire.KBEntry{{ID: "a"}, {ID: "b"}}}, nil
}
func TestKBPages(t *testing.T) {
	c := &Client{RPC: pages{}}
	items, e := c.List(t.Context(), "projects", "")
	if e != nil || len(items) != 2 {
		t.Fatal(items, e)
	}
	c.RPC = pages{loop: true}
	if _, e = c.List(t.Context(), "projects", ""); e == nil {
		t.Fatal("游标停滞")
	}
}

func TestExplicitSessionHistory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		fmt.Fprintf(w, `{"sessions":[{"machine_id":"m","session_id":"s%d"}],"has_more":%t,"next_cursor":"%d"}`, page, page < 6, page+1)
	}))
	defer srv.Close()
	c, err := New(nil, srv.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.AllSessions(t.Context())
	if err != nil || len(got) != 7 || got[6].ID != "s6" {
		t.Fatal(err, got)
	}
}

func TestPinAssistantConversationAndTranscript(t *testing.T) {
	var pinnedPath string
	denyPin := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations/conv-1/pin":
			if denyPin {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			pinnedPath = r.URL.Path
			w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/lab/conv-1/items":
			if r.URL.Query().Get("turns") != "6" {
				t.Errorf("turns 参数不符：%s", r.URL.RawQuery)
			}
			w.Write([]byte(`{"items":[
				{"role":"user","kind":"text","text":"请汇报当前进度","created_at":"2026-12-28T09:00:00Z"},
				{"role":"assistant","kind":"tool_use","text":"ignored"},
				{"role":"assistant","kind":"text","text":"已完成 5 项改造","at":"2026-12-28T09:01:00Z"}
			]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := New(nil, srv.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.PinAssistantConversation(t.Context(), "conv-1"); err != nil || pinnedPath != "/api/v1/assistant/conversations/conv-1/pin" {
		t.Fatalf("PinAssistantConversation 失败: err=%v path=%s", err, pinnedPath)
	}
	denyPin = true
	err = c.PinAssistantConversation(t.Context(), "conv-1")
	var httpErr *ext.HubHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusForbidden {
		t.Fatalf("期望返回 403 HubHTTPError，实际 %v", err)
	}
	items, err := c.Transcript(t.Context(), "lab", "conv-1", 6)
	if err != nil || len(items) != 2 || items[0].Role != "user" || items[1].Role != "assistant" || items[1].Text != "已完成 5 项改造" {
		t.Fatalf("Transcript 解析异常: err=%v items=%+v", err, items)
	}
}
