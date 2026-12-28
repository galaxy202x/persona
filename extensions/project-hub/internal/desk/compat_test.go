package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func renderBoard(t *testing.T, d *Desk, pg page) string {
	t.Helper()
	v, err := d.Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "board", State: ext.EncodeState(pg), UIVersion: 18}})
	must(t, err)
	raw := toJSON(v)
	must(t, exttest.CheckView([]byte(raw), false))
	return raw
}

func addPastProjects(d *Desk, f *fixture) {
	for _, status := range []string{"merged", "ignored"} {
		f.entries["projects"] = append(f.entries["projects"], wire.KBEntry{ID: status, Kind: "projects", Name: "旧项目"})
		f.kb["projects/"+status] = wire.KBDetail{ID: status, Kind: "projects", Meta: json.RawMessage(toJSON(args{"name": "旧项目", "status": status}))}

	}
}

func TestProjectDirectoryAndClosedHistory(t *testing.T) {
	d, f := setup(t)
	addPastProjects(d, f)
	f.entries["projects"] = append(f.entries["projects"], wire.KBEntry{ID: "missing", Name: "失效项目"}, wire.KBEntry{ID: "bad", Name: "坏项目"})
	f.kb["projects/bad"] = wire.KBDetail{Kind: "projects", ID: "bad", Meta: json.RawMessage(`{"name":42}`)}
	f.closedLimited = true
	d.state.NodeProject["parent"] = "a"
	d.state.NodeProject["recent"] = "a"
	for i := range 57 {
		d.state.NodeProject[fmt.Sprintf("t%d", i)] = "a"
		f.list = append(f.list, ext.Todo{ID: fmt.Sprintf("t%d", i), Title: "测试任务", Project: "a"})
	}
	f.list = append(f.list, ext.Todo{ID: "recent", Title: "近期已完成", Project: "a", DoneAt: &f.now}, ext.Todo{ID: "free", Title: "待归类", After: []string{"parent"}})
	f.history = map[string]ext.Todo{"parent": {ID: "parent", Title: "早期前驱", Project: "a", DoneAt: &f.now}}
	before := store.Hash(d.state)
	board := renderBoard(t, d, page{})
	if !strings.Contains(board, "2 个项目 · 0 项待确认") || !strings.Contains(board, "近期成果 1") || strings.Contains(board, "旧项目") || strings.Contains(board, "失效项目") || strings.Contains(board, "坏项目") {
		t.Fatal(board)
	}
	if count(f.calls, "GET todos") != 1 {
		t.Fatal(f.calls)
	}
	if preview := renderBoard(t, d, page{Tab: "preview"}); !strings.Contains(preview, "待归类") || strings.Contains(preview, "近期已完成") {
		t.Fatal(preview)
	}
	var rev string
	must(t, d.with(t.Context(), false, func(o *op) error {
		if err := o.all(); err != nil {
			return err
		}
		if len(o.profiles) != 2 || len(o.entries) != 2 {
			t.Fatal(o.profiles)
		}
		plan, hash, err := o.preview()
		if err != nil {
			return err
		}
		if len(plan) != 1 || !plan[0].Hard || plan[0].Project != "a" {
			t.Fatal(plan)
		}
		rev = hash
		return nil
	}))
	if before != store.Hash(d.state) {
		t.Fatal("只读加载改写本地状态")
	}
	must(t, d.with(t.Context(), true, func(o *op) error { return o.classify(rev, "") }))
	if d.state.NodeProject["free"] != "a" || f.list[len(f.list)-1].Project != "" {
		t.Fatal("历史截断时未完成收编")
	}
	do(t, d, "summary", nil)
	if s := d.state.For("a").Summary; !strings.Contains(s, "已完成（仅已加载）") || !strings.Contains(s, `"进行中":58`) {
		t.Fatal(s)
	}
}

func TestClosedPredecessorEditing(t *testing.T) {
	d, f := setup(t)
	f.closedLimited = true
	f.list = []ext.Todo{{ID: "current", Project: "a", Title: "进行中的节点", After: []string{"old"}}}
	f.history = map[string]ext.Todo{"old": {ID: "old", Project: "a", Title: "曾经的前驱", DoneAt: &f.now, PartOf: "root"}, "root": {ID: "root", Project: "a", Title: "早期根节点", DoneAt: &f.now}}
	p := d.state.For("a")
	p.Tracks = []store.Track{{ID: "chain", Name: "主线"}}
	for _, id := range []string{"current", "old", "root", "unlisted"} {
		p.Membership[id] = "chain"
		d.state.NodeProject[id] = "a"
	}
	before := store.Hash(p.Membership)
	if raw := renderBoard(t, d, page{Project: "a", Filter: "全部"}); !strings.Contains(raw, "曾经的前驱") || !strings.Contains(raw, `"from":"old"`) || !strings.Contains(raw, "仅显示已加载部分") {
		t.Fatal(raw)
	}
	if raw := renderBoard(t, d, page{Project: "a", Tab: "patch", Node: "old"}); !strings.Contains(raw, "曾经的前驱") {
		t.Fatal(raw)
	}
	do(t, d, "patch", args{"node": "current", "title": "新标题"})
	if f.list[0].Title != "新标题" || len(f.list[0].After) != 1 || f.list[0].After[0] != "old" {
		t.Fatal(f.list)
	}
	delete(f.history, "old")
	fail(t, d, "patch", args{"node": "current", "title": "不可写入"})
	fail(t, d, "remove", args{"node": "unlisted"})
	if before != store.Hash(d.state.For("a").Membership) || count(f.calls, "PATCH todos/current") != 1 || count(f.calls, "PATCH todos/unlisted") != 0 {
		t.Fatal("未读到的历史项被误改")
	}
}

type failingKB struct {
	hub.RPC
	err error
}

func (f failingKB) KBList(context.Context, wire.KBListParams) (wire.KBListResult, error) {
	return wire.KBListResult{}, f.err
}

func TestRenderSafeErrors(t *testing.T) {
	d, f := setup(t)
	check := func(pg page, want string) {
		t.Helper()
		raw := renderBoard(t, d, pg)
		if !strings.Contains(raw, want) || !strings.Contains(raw, "刷新") || strings.Contains(raw, "private.invalid") || strings.Contains(raw, "SECRET") || strings.Contains(raw, "请检查知识库、待办权限与项目状态") {
			t.Fatal(raw)
		}
	}
	addPastProjects(d, f)
	check(page{Project: "merged"}, "工作台项目不存在")
	f.partial = true
	check(page{}, "开放待办未完整返回")
	f.deny = "GET todos"
	check(page{}, "待办访问未获授权")
	f.partial = false
	f.deny = ""
	d.c.RPC = failingKB{f, &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "Bearer SECRET https://private.invalid"}}
	if strings.Contains(renderBoard(t, d, page{}), "暂时无法加载") {
		t.Fatal("首页仍依赖 KB")
	}
	d.c.RPC = failingKB{f, errors.New("SECRET")}
	if strings.Contains(renderBoard(t, d, page{Tab: "preview"}), "暂时无法加载") {
		t.Fatal("预览仍依赖 KB")
	}
}
