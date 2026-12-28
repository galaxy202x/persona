package desk

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestKBToolConfirmAndReplay(t *testing.T) {
	d, kb := newWritebackDesk(t)
	var diff writebackDiff
	must(t, json.Unmarshal([]byte(tool(t, d, "kb_preview", args{"project": "a", "target": "native"}, "")), &diff))
	a := args{"project": "a", "target": "native", "action": "apply", "revision": diff.Revision, "fields": "summary,goal"}
	id := tool(t, d, "kb_sync", a, "apply-once")
	if id == "" || tool(t, d, "kb_sync", a, "apply-once") != id || len(kb.updates) != 1 || kb.updates[0].Pinned != nil {
		t.Fatal("确认回放重复反写或超出所选字段")
	}
	tool(t, d, "kb_sync", args{"action": "undo", "project": "a", "history": id, "mode": "restore"}, "undo-once")
	if kb.native.Summary != "旧摘要" || kb.native.Goal != "旧目标" {
		t.Fatal(kb.native)
	}
	must(t, json.Unmarshal([]byte(tool(t, d, "kb_preview", args{"project": "a"}, "")), &diff))
	tool(t, d, "kb_sync", args{"action": "put_doc", "project": "a", "revision": diff.Revision}, "doc-once")
	if len(kb.docs) != 1 || len(kb.updates) != 2 {
		t.Fatal("简报不应修改原生项目")
	}
}

func TestWebBundleBoundaries(t *testing.T) {
	d, f := setup(t)
	query := func(name string, a args) json.RawMessage {
		t.Helper()
		r, e := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: name, Params: json.RawMessage(toJSON(a))}})
		must(t, e)
		return r.Data
	}
	var ws struct{ Revision string }
	must(t, json.Unmarshal(query("workspace", args{"project": "a"}), &ws))
	action := func(name string, a args) error {
		_, e := d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: name, Params: json.RawMessage(toJSON(a))}})
		return e
	}
	before := store.Hash(d.state)
	for _, name := range []string{"create_node", "kb_writeback_apply", "kb_writeback_undo", "kb_put_doc", "archive_project", "delete_job"} {
		if _, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: name}}); err == nil {
			t.Fatal("可通过查询触发动作", name)
		}
	}
	if action("create_project", args{"name": "新建", "note": strings.Repeat("a", 16<<10)}) == nil || store.Hash(d.state) != before {
		t.Fatal("未拒绝过长的参数或查询产生副作用")
	}
	for _, raw := range []string{`{"action":null}`, `{"name":"项目","action":"create","unknown":"x"}`, `{"name":"项目","action":"create","chats":["group"]}`, `{"name":"项目","action":"create","goal":"` + strings.Repeat("字", 1950) + `"}`} {
		if _, e := d.Tool(t.Context(), "describe", []byte(`{"contribution":"projecthub_project","args":`+raw+`}`)); e == nil {
			t.Fatal("非法确认卡")
		}
	}
	for _, status := range []string{"archived", " archived "} {
		if action("update_project", args{"project": "a", "revision": ws.Revision, "status": status}) == nil {
			t.Fatal("绕过归档确认")
		}
	}
	patch := args{"project": "a", "revision": ws.Revision, "name": "新名称", "aliases": "甲,乙\n甲"}
	must(t, action("update_project", patch))
	if action("update_project", patch) == nil {
		t.Fatal("旧表单生效")
	}
	p := d.state.Projects["a"]
	if !slices.Equal(p.Aliases, []string{"甲", "乙"}) || p.Name != "新名称" || len(f.updates) > 0 {
		t.Fatal(p)
	}
	must(t, action("archive_project", args{"project": "a"}))
	if d.state.Projects["a"].Status != "archived" {
		t.Fatal("未归档")
	}
	if strings.Contains(string(query("home", args{})), "旧项目") {
		t.Fatal("原生项目进入首页")
	}
	if !strings.Contains(string(query("kb_projects", args{"search": "方舟"})), "方舟") {
		t.Fatal("按需搜索未命中")
	}
}

func TestQueryPageBoundedAndVersioned(t *testing.T) {
	data := args{"text": strings.Repeat("交接\n\"材料\"", 80000)}
	var combined strings.Builder
	a := args{}
	for {
		r, e := queryPage(data, a)
		must(t, e)
		if len(toJSON(r)) >= 512<<10 {
			t.Fatal("查询超出上限")
		}
		var part args
		must(t, json.Unmarshal(r.Data, &part))
		combined.WriteString(part["chunk"])
		if part["next"] == "" {
			break
		}
		a = args{"cursor": part["next"], "version": part["version"]}
	}
	if combined.String() != toJSON(data) {
		t.Fatal("分片损坏")
	}
	if _, e := queryPage(args{"text": "新版本"}, a); e == nil {
		t.Fatal("跨版本拼接")
	}
}

func TestCacheInvalidationInFlight(t *testing.T) {
	var c cache[string]
	entered, release := make(chan struct{}), make(chan struct{})
	result := make(chan string, 1)
	go func() {
		v, _ := c.get(t.Context(), "key", func(context.Context) (string, error) { close(entered); <-release; return "旧值", nil })
		result <- v
	}()
	<-entered
	c.clear()
	fresh, e := c.get(t.Context(), "key", func(context.Context) (string, error) { return "新值", nil })
	close(release)
	if <-result != "旧值" || e != nil || fresh != "新值" {
		t.Fatal(fresh, e)
	}
	get := func() (string, error) {
		return c.get(t.Context(), "key", func(context.Context) (string, error) { return "更新", nil })
	}
	if v, _ := get(); v != "新值" {
		t.Fatal("旧请求回填缓存")
	}
	c.mu.Lock()
	c.entries["key"].until = time.Now().Add(-time.Second)
	c.mu.Unlock()
	if v, _ := get(); v != "更新" {
		t.Fatal("缓存未过期")
	}
}
