package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

type slowKB struct {
	hub.RPC
	lists, gets, running, peak atomic.Int32
}

func (s *slowKB) KBList(ctx context.Context, p wire.KBListParams) (wire.KBListResult, error) {
	s.lists.Add(1)
	return s.RPC.KBList(ctx, p)
}
func (s *slowKB) KBGet(ctx context.Context, p wire.KBGetParams) (wire.KBGetResult, error) {
	s.gets.Add(1)
	n := s.running.Add(1)
	defer s.running.Add(-1)
	for old := s.peak.Load(); old < n && !s.peak.CompareAndSwap(old, n); old = s.peak.Load() {
	}
	select {
	case <-time.After(50 * time.Millisecond):
		return s.RPC.KBGet(ctx, p)
	case <-ctx.Done():
		return wire.KBGetResult{}, ctx.Err()
	}
}

func tool(t *testing.T, d *Desk, name string, a args, request string) string {
	t.Helper()
	raw := json.RawMessage(toJSON(map[string]any{"contribution": "projecthub_" + name, "request_id": request, "args": a}))
	method := "call"
	if request != "" {
		card, e := d.Tool(t.Context(), "describe", raw)
		must(t, e)
		if !strings.Contains(card.(wire.MCPToolDescribeResult).Summary, toJSON(a)) {
			t.Fatal(card)
		}
		if _, e = d.Tool(t.Context(), "call", raw); e == nil {
			t.Fatal("绕过写确认")
		}
		method = "do"
	}
	res, e := d.Tool(t.Context(), method, raw)
	must(t, e)
	return res.(wire.MCPToolCallResult).Text
}
func queryJSON(t *testing.T, d *Desk, name string, a args) string {
	t.Helper()
	r, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: name, Params: json.RawMessage(toJSON(a))}})
	must(t, err)
	return string(r.Data)
}
func TestSlowKBZeroProjects(t *testing.T) {
	d, f := setup(t)
	clear(d.state.Projects)
	f.list = []ext.Todo{{ID: "x", Title: "任务", Project: "ai-fragment", Thread: &wire.TodoEventThread{Channel: "feishu", ChatID: "group-ref"}}, {ID: "done", Title: "关闭", DoneAt: &f.now}}
	for i := range 148 {
		id := fmt.Sprint(i)
		f.entries["projects"] = append(f.entries["projects"], wire.KBEntry{ID: id, Kind: "projects", Name: id})
		f.kb["projects/"+id] = wire.KBDetail{Kind: "projects", ID: id, Meta: json.RawMessage(`{"name":"碎片"}`)}
	}
	rpc := &slowKB{RPC: f}
	d.c.RPC = rpc
	start := time.Now()
	for _, r := range []wire.UIParams{{Contribution: "board"}, {Contribution: "overview"}, {Contribution: "board", State: ext.EncodeState(page{Tab: "preview"})}} {
		v, e := d.Render(t.Context(), &ext.UIRequest{UIParams: r})
		must(t, e)
		raw := toJSON(v)
		if !strings.Contains(raw, "先建工作台项目再归类") || !strings.Contains(raw, "新建工作台项目") || strings.Contains(raw, "碎片") {
			t.Fatal(raw)
		}
		must(t, exttest.CheckView([]byte(raw), r.Contribution == "overview"))
	}
	if tool(t, d, "overview", args{}, "") != "[]" || !strings.Contains(queryJSON(t, d, "preview", args{}), `"open":1`) {
		t.Fatal("空工作区统计错误")
	}
	elapsed := time.Since(start)
	t.Logf("原生项目 %d，KBList=%d KBGet=%d，总耗时 %v", len(f.entries["projects"]), rpc.lists.Load(), rpc.gets.Load(), elapsed)
	if elapsed >= 200*time.Millisecond || rpc.lists.Load() != 0 || rpc.gets.Load() != 0 {
		t.Fatal("不应遍历原生项目")
	}
	tool(t, d, "project", args{"action": "create", "project": "local", "name": "本地", "linked_kb_projects": "a"}, "new")
	renderBoard(t, d, page{Project: "local"})
	renderBoard(t, d, page{})
	queryJSON(t, d, "preview", args{})
	if rpc.gets.Load()+rpc.lists.Load() != 0 {
		t.Fatal("挂载后页面不应读取原生项目")
	}
}

func TestConcurrentRenderSingleFlight(t *testing.T) {
	d, f := setup(t)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.onList = func(ctx context.Context) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				v, e := d.Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "board"}})
				if e != nil || !strings.Contains(toJSON(v), "方舟") {
					t.Errorf("渲染失败 %v", e)
				}
			} else if _, e := d.Tool(t.Context(), "call", []byte(`{"contribution":"projecthub_overview","args":{"project":"a"}}`)); e != nil {
				t.Error(e)
			}
		}()
	}
	<-started
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err := d.Tool(ctx, "call", []byte(`{"contribution":"projecthub_overview"}`))
	close(release)
	wg.Wait()
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("请求超时应只取消当前等待者：%v", err)
	}
	renderBoard(t, d, page{})
	t.Logf("32 个并发读请求及刷新：ListTodos=%d", count(f.calls, "GET todos"))
	if count(f.calls, "GET todos") != 1 {
		t.Fatal(f.calls)
	}
	event(t, d, "todo.changed", wire.TodoChangedEvent{ID: "gone", What: "deleted"})
	renderBoard(t, d, page{})
	if count(f.calls, "GET todos") != 2 {
		t.Fatal("事件未失效")
	}
	do(t, d, "track", args{"title": "主线"})
	renderBoard(t, d, page{})
	if count(f.calls, "GET todos") != 3 {
		t.Fatal("写入未失效")
	}
}

func TestSlowWriterDoesNotBlockRender(t *testing.T) {
	d, f := setup(t)
	started, release := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	f.onList = func(ctx context.Context) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	go func() {
		finished <- d.with(t.Context(), true, func(o *op) error { o.state.For("a").Name = "未提交"; return o.load() })
	}()
	<-started
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	v, e := d.Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Contribution: "board", State: ext.EncodeState(page{Project: "a", Tab: "settings"})}})
	close(release)
	must(t, <-finished)
	must(t, e)
	if !strings.Contains(toJSON(v), "方舟") || strings.Contains(toJSON(v), "未提交") {
		t.Fatal(toJSON(v))
	}
	if !strings.Contains(renderBoard(t, d, page{Project: "a", Tab: "settings"}), "未提交") {
		t.Fatal("写入未发布")
	}
}

func TestChatPoolAndCache(t *testing.T) {
	d, f := setup(t)
	rpc := &slowKB{RPC: f}
	d.c.RPC = rpc
	f.list = []ext.Todo{{ID: "x", Title: "测试", Thread: &wire.TodoEventThread{Channel: "feishu", ChatID: "group-ref"}}}
	for i := range 11 {
		id := fmt.Sprint(i)
		d.state.For("a").Chats = append(d.state.For("a").Chats, id)
		f.kb["chats/"+id] = wire.KBDetail{ID: id, Kind: "chats", Meta: json.RawMessage(`{"kind":"group","source":"lark"}`)}
	}
	d.state.For("b").Chats = []string{"room"}
	for range 2 {
		if !strings.Contains(queryJSON(t, d, "preview", args{}), "多项目冲突") {
			t.Fatal("重复群映射未拦截")
		}
	}
	if rpc.gets.Load() != 12 || rpc.peak.Load() > 6 || rpc.peak.Load() < 2 {
		t.Fatal(rpc.gets.Load(), rpc.peak.Load())
	}
	d.cache.clear()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
	defer cancel()
	e := d.with(ctx, false, func(o *op) error { _, _, err := o.preview(); return err })
	if !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
}

func TestWarningRecovery(t *testing.T) {
	d, f := setup(t)
	d.state.LastWarning = "过去告警"
	d.state.WarningAt = f.now.Add(-time.Hour)
	if strings.Contains(renderBoard(t, d, page{}), "过去告警") {
		t.Fatal("过期告警仍展示")
	}
	must(t, d.Schedule(t.Context(), wire.ScheduleRunParams{Contribution: "pulse", Run: "recover"}))
	s, e := store.Load(d.dir)
	must(t, e)
	if s.LastWarning != "" || !s.WarningAt.IsZero() {
		t.Fatal(s.LastWarning)
	}
	if d.Event(t.Context(), "todo.changed", []byte(`{`)) == nil || !strings.Contains(renderBoard(t, d, page{}), "自动处理未完成") {
		t.Fatal("缺少新告警")
	}
	do(t, d, "track", args{"title": "恢复"})
	if d.state.LastWarning != "" {
		t.Fatal("未清除")
	}
}

func TestWorkspaceLifecycle(t *testing.T) {
	base, f := setup(t)
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"Version":1,"Projects":{},"LastWarning":"过期"}`), 0600))
	d, e := New(base.c, dir, "UTC", Config{Classify: true}, nil)
	must(t, e)
	if d.state.Version != 2 || d.state.LastWarning != "" {
		t.Fatal("迁移异常")
	}
	f.list = []ext.Todo{{ID: "child", Title: "原生子节点", PartOf: "root"}, {ID: "root", Title: "开发计划", Project: "ai-wrong", Agents: []ext.TodoAgent{{MachineID: "lab", Cwd: "/src/foo/pkg"}}}, {ID: "weak", Title: "关键术语"}, {ID: "conflict", Title: "repo-B", Project: "kb-a"}, {ID: "manual", Title: "手动收编", Project: "misc"}, {ID: "closed", Title: "已结束", DoneAt: &f.now}}
	action := func(pg page, cmd string, a args) *wire.View {
		t.Helper()
		r, e := d.Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "board", UIVersion: 18, State: ext.EncodeState(pg), Action: cmd, Values: a}})
		must(t, e)
		if r.View == nil {
			t.Fatal(cmd, r.Toast)
		}
		must(t, exttest.CheckView([]byte(toJSON(r.View)), false))
		return r.View
	}
	renderBoard(t, d, page{Tab: "new_project"})
	v := action(page{Tab: "new_project"}, "project_create", args{"name": "项目甲", "dirs": "lab:/src/foo", "linked_kb_projects": "kb-a", "keywords": "关键术语", "external_refs": "tracker|42|https://example.org/42|外部任务"})
	var pg page
	must(t, json.Unmarshal([]byte(v.State), &pg))
	id := pg.Project
	if id == "" || len(d.state.For(id).ExternalRefs) != 1 {
		t.Fatal(pg)
	}
	bArgs := args{"action": "create", "name": "项目乙", "repos": "repo-B"}
	b := tool(t, d, "project", bArgs, "create-b")
	if b != tool(t, d, "project", bArgs, "create-b") || len(d.state.Projects) != 2 {
		t.Fatal("重复建项")
	}
	tool(t, d, "project", args{"action": "archive", "project": b}, "archive")
	if strings.Contains(renderBoard(t, d, page{}), "项目乙") || !strings.Contains(renderBoard(t, d, page{Tab: "archived"}), "项目乙") {
		t.Fatal("归档未折叠")
	}
	tool(t, d, "project", args{"action": "update", "project": b, "status": "active", "aliases": "乙一,乙二"}, "restore")
	var plan struct {
		Revision string
		Plan     []policy.Match
	}
	must(t, json.Unmarshal([]byte(queryJSON(t, d, "preview", args{})), &plan))
	if len(plan.Plan) != 5 || !plan.Plan[0].Hard || !plan.Plan[1].Hard || plan.Plan[2].Hard || plan.Plan[3].Reason != "多项目冲突" || len(d.state.NodeProject) != 0 {
		t.Fatal(plan)
	}
	must(t, d.with(t.Context(), true, func(o *op) error { return o.classify(plan.Revision, "") }))
	p := d.state.For(id)
	if d.state.NodeProject["child"] != id || d.state.NodeProject["root"] != id || p.Membership["child"] == "" || p.Membership["root"] != p.Membership["child"] || f.list[1].Project != "ai-wrong" || count(f.calls, "PATCH todos/root") != 0 {
		t.Fatal(p)
	}
	// 0.7.0 subtraction: unique hard signals auto-adopt, while weak matches and multi-project conflicts no longer inject noisy classify approvals into pending suggestions.
	if len(p.Pending) != 0 || len(d.state.For("").Pending) != 0 {
		t.Fatalf("弱匹配待办不应生成 classify 假审批：%v %v", p.Pending, d.state.For("").Pending)
	}
	action(page{Project: id, Tab: "adopt"}, "adopt", args{"node": "manual"})
	action(page{Project: id, Tab: "create"}, "create", args{"title": "新节点", "after": "child"})
	node := f.list[6].ID
	if f.list[6].Project != "" || f.list[4].Project != "misc" || len(f.list[6].After) != 1 || d.state.For(id).Membership[node] != p.Membership["root"] {
		t.Fatal(f.list)
	}
	action(page{Project: id}, "record", args{"column": "facts", "title": "测试证据", "content": "实测内容"})
	if raw := tool(t, d, "overview", args{"project": id}, ""); !strings.Contains(raw, "实测内容") || strings.Contains(raw, `"nodes":`) {
		t.Fatal(raw)
	}
	for _, name := range []string{"workspace", "context"} {
		raw := queryJSON(t, d, name, args{"project": id, "node": node})
		if !strings.Contains(raw, "实测内容") || !strings.Contains(raw, "新节点") {
			t.Fatal(raw)
		}
	}
	if strings.Contains(queryJSON(t, d, "queue", args{}), "关键术语") {
		t.Fatal("已确认建议未清除")
	}
	action(page{Project: id, Node: "root"}, "remove", args{})
	event(t, d, "todo.changed", wire.TodoChangedEvent{ID: "root"})
	saved, e := store.Load(dir)
	must(t, e)
	if f.list[0].PartOf != "" || f.list[1].Project != "ai-wrong" || saved.NodeProject["root"] != "" || saved.For(id).Membership["root"] != "" || saved.Receipts["removed:root"] != id || len(f.updates) > 0 || strings.Contains(tool(t, d, "overview", args{"project": id}, ""), "开发计划\",\"notes") {
		t.Fatal(saved)
	}
}
