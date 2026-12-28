package desk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func organizeLocal(t *testing.T, d *Desk, a args) string {
	t.Helper()
	var result string
	must(t, d.with(t.Context(), true, func(o *op) error {
		if err := checkOrganize(a); err != nil {
			return err
		}
		var err error
		result, err = o.organize(a)
		return err
	}))
	return result
}
func TestOrganizeBatchAndReplay(t *testing.T) {
	d, f := setup(t)
	f.list = []ext.Todo{{ID: "x", Title: "原单点", Project: "native"}, {ID: "y", Title: "前驱"}, {ID: "z", Title: "后继", After: []string{"y"}}, {ID: "w", Title: "待确认"}}
	a := args{"action": "adopt", "project": "a", "node": "z, y, y", "track_name": "验收"}
	raw := []byte(toJSON(dto{"contribution": "projecthub_organize", "args": a}))
	if _, e := d.Tool(t.Context(), "do", raw); e == nil {
		t.Fatal("缺少请求标识")
	}
	if _, e := d.Tool(t.Context(), "describe", raw); e == nil {
		t.Fatal("旧工具仍可描述")
	}
	result := organizeLocal(t, d, a)
	p := d.state.For("a")
	tr := p.Membership["z"]
	if tr == "" || p.Membership["y"] != tr || len(p.Tracks) != 1 || !strings.Contains(result, tr) {
		t.Fatal(result)
	}
	organizeLocal(t, d, args{"action": "adopt", "project": "a", "node": "x"})
	move := args{"action": "move", "project": "a", "node": "x", "track_name": "验收", "after": "z", "parent": "y"}
	organizeLocal(t, d, move)
	if f.list[0].Project != "native" || !slices.Equal(f.list[0].After, []string{"z"}) || f.list[0].PartOf != "y" || count(f.calls, "PATCH todos/x") != 1 || len(d.state.For("a").Tracks) != 1 {
		t.Fatal(f.list, f.calls)
	}
	d.state.For("").Pending = []*store.Proposal{{ID: "q", Kind: "classify", Node: "w", Status: "pending"}}
	organizeLocal(t, d, args{"action": "approve", "project": "a", "proposal": "q", "track": tr})
	if d.state.For("").Pending[0].Status != "accepted" || d.state.For("a").Membership["w"] != tr {
		t.Fatal("未通过归类建议")
	}
	organizeLocal(t, d, args{"action": "move", "project": "a", "node": "z,x,y", "track_name": "第二阶段"})
	p = d.state.For("a")
	if p.Membership["x"] == tr || p.Membership["x"] != p.Membership["y"] || p.Membership["x"] != p.Membership["z"] || p.Membership["w"] != tr {
		t.Fatal(p.Membership)
	}
}

func TestOrganizeRejectBeforeCommit(t *testing.T) {
	d, f := setup(t)
	f.list = []ext.Todo{{ID: "x", Title: "待收编"}, {ID: "done", Title: "完成", DoneAt: &f.now}, {ID: "b", Title: "其他项目"}, {ID: "y", Title: "后继", After: []string{"x"}}}
	d.state.NodeProject["b"] = "b"
	d.state.For("a").Pending = []*store.Proposal{{Kind: "launch", ID: "bad", Status: "pending", Node: "x"}}
	for i, a := range []args{
		{"action": "approve", "proposal": "bad"},
		{"action": "adopt", "node": "x,done"},
		{"action": "adopt", "node": "x,b"},
		{"action": "adopt", "node": "x,y", "after": "y"},
		{"action": "adopt", "node": "x", "parent": "b"},
		{"action": "move", "node": "x"},
		{"action": "adopt", "node": "x", "track": "t"},
		{"action": "adopt", "node": "x", "notes": "不允许"},
	} {
		a["project"] = "a"
		a["track_name"] = "不能创建"
		err := d.with(t.Context(), true, func(o *op) error {
			if err := checkOrganize(a); err != nil {
				return err
			}
			_, err := o.organize(a)
			return err
		})
		if err == nil || len(d.state.For("a").Tracks) > 0 || d.state.NodeProject["x"] != "" || len(f.starts) != 0 || count(f.calls, "PATCH todos/x") != 0 {
			t.Fatalf("意外提交 %d: %v", i, err)
		}
	}
	a := args{"project": "a", "action": "update", "note": "abc"}
	tool(t, d, "project", a, "reuse")
	a["note"] = "def"
	if _, err := d.Tool(t.Context(), "do", []byte(toJSON(dto{"contribution": "projecthub_project", "request_id": "reuse", "args": a}))); err == nil {
		t.Fatal("接受了不同参数的回放")
	}
}

func TestClassifyUniqueTrackAndDependency(t *testing.T) {
	d, f := setup(t)
	tr := do(t, d, "track", args{"title": "看板 / 报表"})
	do(t, d, "track", args{"title": "采集"})
	f.list = []ext.Todo{{ID: "x", Title: "报表校验", Project: "a"}, {ID: "y", Title: "采集回归", After: []string{"x"}}, {ID: "z", Title: "采集看板", Project: "a"}, {ID: "weak", Title: "方舟报表"}}
	for _, todo := range f.list {
		event(t, d, "todo.changed", wire.TodoChangedEvent{ID: todo.ID})
	}
	m := d.state.For("a").Membership
	if m["x"] != tr || m["y"] != tr || m["z"] != "" || d.state.NodeProject["weak"] != "" {
		t.Fatal(m, d.state.NodeProject)
	}
}

func TestState020FollowAndSingle(t *testing.T) {
	d, f := setup(t)
	old := `{"Version":2,"Projects":{"a":{"ID":"a","Name":"旧档案","Status":"active","Goal":"交付","Note":"原背景","Aliases":["别名"],"ExternalRefs":[{"ID":"old"}],"LinkedKBProjects":["a"],"Settings":{"Locked":true,"Redlines":"只读","Policy":"yellow","Contacts":["旧联系人"]},"Membership":{},"Jobs":[{"ID":"j"}],"KBSyncHistory":[{"ID":"sync"}]}},"NodeProject":{"n":"a"},"Receipts":{"minutes:meetings/m":"old"},"Faults":{"n":2}}`
	must(t, os.WriteFile(filepath.Join(d.dir, "state.json"), []byte(old), 0600))
	var err error
	d.state, err = store.Load(d.dir)
	must(t, err)
	f.list = []ext.Todo{{ID: "n", Title: "新主线", Project: "native"}}
	act := func(name string, a args) error {
		if name == "patch_node" {
			return d.with(t.Context(), true, func(o *op) error { _, err := o.change(project{o.state.For("a")}, "patch", a); return err })
		}
		_, e := d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: name, Params: json.RawMessage(toJSON(a))}})
		return e
	}
	p := d.state.For("a")
	must(t, act("update_project", args{"project": "a", "revision": store.Hash(p.Profile, p.Settings), "policy": "green", "leader": "lead", "machine": "lab", "launcher": "run", "autonomous": "true"}))
	must(t, act("save_job", args{"project": "a", "title": "项目只读巡检", "kind": "agent", "task": "只读巡检项目待办进度和阻塞项", "rule": "0 9 * * *", "machine": "lab", "launcher": "run"}))
	a := args{"project": "a", "node": "n", "revision": "stale", "new_track": "新主线"}
	if act("patch_node", a) == nil || len(d.state.For("a").Tracks) != 0 {
		t.Fatal("过期编辑创建了主线")
	}
	a["revision"] = store.Hash(f.list[0], "")
	a["after"] = "n"
	if act("patch_node", a) == nil || len(d.state.For("a").Tracks) != 0 {
		t.Fatal("环路创建了主线")
	}
	delete(a, "after")
	must(t, act("patch_node", a))
	s, e := store.Load(d.dir)
	must(t, e)
	p = s.For("a")
	if s.Version != 2 || s.Receipts["minutes:meetings/m"] != "old" || s.Faults["n"] != 2 || p.KBSyncHistory[0].ID != "sync" || p.Goal != "交付" || p.Note != "原背景" || p.Aliases[0] != "别名" || p.ExternalRefs[0].ID != "old" || !p.Settings.Locked || p.Settings.Redlines != "只读" || p.Settings.Contacts[0] != "旧联系人" || !p.Settings.Autonomous || p.Settings.Launcher != "run" || len(p.Jobs) != 2 || !p.Jobs[1].Enabled || p.Membership["n"] == "" || count(f.calls, "PATCH todos/n") != 0 {
		t.Fatal(toJSON(s))
	}
}
