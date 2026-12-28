package desk

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func TestKBLogRoundTrip(t *testing.T) {
	d, f := setup(t)
	native := f.kb["projects/a"]
	native.Summary = "原生背景"
	d.state.For("a").Note = "背景版本二"
	native.Log = []string{"- 日期 · project-hub · 上次同步", "- 日期 · 归档 · 事实"}
	f.kb["projects/a"] = native
	do(t, d, "import", nil)
	do(t, d, "import", nil)
	p := d.state.For("a")
	if len(p.Records) != 1 || p.Records[0].Inject || p.Records[0].SourceType != "kb" {
		t.Fatal(p.Records)
	}
	do(t, d, "sync", nil)
	if len(f.updates) != 1 || !strings.Contains(f.updates[0].Log, "背景版本二") || f.updates[0].Summary != "" {
		t.Fatal(f.updates)
	}
	do(t, d, "record", args{"column": "facts", "title": "新版本", "content": "新增信息，触发非重复同步"})
	err := d.with(t.Context(), true, func(o *op) error {
		p, e := o.profile("a")
		if e != nil {
			return e
		}
		delete(f.kb, "projects/a")
		return o.sync(p)
	})
	if err == nil || len(f.updates) != 1 {
		t.Fatal("已消失的项目不应被补建")
	}
}

func TestColdStartChainAndRemoved(t *testing.T) {
	d, f := setup(t)
	f.list = []ext.Todo{{ID: "tip", Title: "星云", After: []string{"middle"}}, {ID: "middle", Title: "接力", After: []string{"root"}}, {ID: "root", Title: "开始", Project: "a"}, {ID: "group", Title: "群聊", Thread: &wire.TodoEventThread{Channel: "feishu", ChatID: "group-ref"}}}
	must(t, d.with(t.Context(), true, func(o *op) error {
		_, rev, err := o.preview()
		if err != nil {
			return err
		}
		return o.classify(rev, "")
	}))
	for _, node := range f.list {
		if d.state.NodeProject[node.ID] != "a" {
			t.Fatal(node)
		}
	}
	do(t, d, "remove", args{"node": "group"})
	event(t, d, "todo.changed", wire.TodoChangedEvent{ID: "group", What: "updated"})
	if f.list[3].Project != "" || d.state.NodeProject["group"] != "" {
		t.Fatal("移出后被自动收回")
	}
}

func TestAcceptanceAndTrackPolicy(t *testing.T) {
	d, f := setup(t)
	d.state.NodeProject = map[string]string{"a1": "a", "a2": "a"}
	when := f.now
	f.list = []ext.Todo{{ID: "a1", Project: "a", Title: "验证", DoneAt: &when, DoneBy: "auto"}, {ID: "a2", Project: "a", Title: "测试验证", After: []string{"a1"}, RequireAcceptedAfter: true}}
	event(t, d, "todo.changed", wire.TodoChangedEvent{ID: "a1", Done: true})
	if len(f.starts) != 0 {
		t.Fatal("未验收推进")
	}
	f.list[0].DoneBy = "review"
	later := when.Add(time.Minute)
	f.list[0].DoneAt = &later
	p := d.state.For("a")
	p.Tracks[0].Policy = "red"
	event(t, d, "todo.changed", wire.TodoChangedEvent{ID: "a1", Done: true})
	p = d.state.For("a")
	if len(f.starts) != 0 || len(p.Pending) != 1 || p.Pending[0].Kind != "red" {
		t.Fatal("主线红灯未拦截")
	}
	fail(t, d, "approve", args{"proposal": p.Pending[0].ID})
}

func TestWrongChatAndDuplicateScope(t *testing.T) {
	d, f := setup(t)
	f.messages = []wire.KBDayMessage{{N: 1, Text: "10:29 协作方: 请测试验证"}}
	original := f.kb["chats/room"]
	for _, kind := range []string{"mail", "dm"} {
		x := original
		x.Meta = json.RawMessage(fmt.Sprintf(`{"kind":%q,"source":"lark"}`, kind))
		f.kb["chats/room"] = x
		event(t, d, "lark.messages", args{})
	}
	f.kb["chats/room"] = original
	b := f.kb["projects/b"]
	b.Meta = json.RawMessage(`{"name":"星云","chats":["room"]}`)
	f.kb["projects/b"] = b
	d.state.For("b").Chats = []string{"room"}
	d.state.For("b").Settings = d.state.For("a").Settings
	event(t, d, "lark.messages", args{})
	if len(f.starts)+len(f.list) != 0 {
		t.Fatal("模糊来源接活")
	}
}

func TestSideRunReconciliation(t *testing.T) {
	d, f := setup(t)
	id := do(t, d, "job", args{"kind": "agent", "task": "只读巡检", "rule": "20m", "title": "构建检查"})
	do(t, d, "run", args{"job": id})
	fail(t, d, "run", args{"job": id})
	f.now = f.now.Add(time.Minute)
	must(t, d.Schedule(t.Context(), wire.ScheduleRunParams{Contribution: "pulse", Run: "reconcile"}))
	p := d.state.For("a")
	if len(f.list) != 1 || len(p.Runs) != 1 || p.Runs[0].State != "异常" || p.Runs[0].Millis != 60000 {
		t.Fatal(p.Runs)
	}
	event(t, d, "agent.finished", args{"machine_id": "lab", "session_id": "session1"})
	if len(f.list) != 1 {
		t.Fatal("迟到事件重复建单")
	}
}

func TestUIOperationsAndLargeData(t *testing.T) {
	d, f := setup(t)
	apply := func(pg page, cmd string, a args) {
		t.Helper()
		r, e := d.Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "board", State: ext.EncodeState(pg), Action: cmd, Values: a, UIVersion: 18}})
		must(t, e)
		if r.View == nil {
			t.Fatalf("%s: %s", cmd, r.Toast)
		}
		must(t, exttest.CheckView([]byte(toJSON(r.View)), false))
	}
	apply(page{Project: "a", Tab: "create"}, "create", args{"title": "一"})
	apply(page{Project: "a", Tab: "create", Node: "node1"}, "create", args{"title": "二"})
	apply(page{Project: "a", Tab: "node", Node: "node1"}, "record", args{"title": "草图", "content": "示例"})
	p := d.state.For("a")
	if len(p.Tracks) != 1 || p.Records[0].Node != "node1" {
		t.Fatal(p)
	}
	d.cache.clear()
	for i := range 500 {
		d.state.NodeProject[fmt.Sprintf("extra%d", i)] = "a"
		f.list = append(f.list, ext.Todo{ID: fmt.Sprintf("extra%d", i), Title: fmt.Sprint(i), Project: "a"})
	}
	for _, pg := range []page{{Project: "a"}, {Project: "a", Tab: "pool", Offset: 455}} {
		for _, version := range []int{9, 10, 18} {
			v, e := d.Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "board", State: ext.EncodeState(pg), UIVersion: version}})
			must(t, e)
			raw := toJSON(v)
			must(t, exttest.CheckView([]byte(raw), false))
			if version < 10 && strings.Contains(raw, `"type":"graph"`) {
				t.Fatal("低版本未降级")
			}
			if pg.Offset > 0 && !strings.Contains(raw, "extra499") {
				t.Fatal("遗漏末页")
			}
		}
	}
}

func TestNoWriteDuringPreviewAndDescribe(t *testing.T) {
	d, f := setup(t)
	a := []byte(`{"contribution":"projecthub_record","args":{"project":"a","title":"测试内容"}}`)
	if _, e := d.Tool(t.Context(), "describe", a); e != nil {
		t.Fatal(e)
	}
	if len(f.calls) > 0 {
		t.Fatal("授权前有网络操作")
	}
	before := store.Hash(d.state)
	if _, e := d.Tool(t.Context(), "call", []byte(`{"contribution":"projecthub_overview"}`)); e != nil {
		t.Fatal(e)
	}
	if store.Hash(d.state) != before {
		t.Fatal("预览污染数据")
	}
}
