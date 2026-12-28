package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Mock only the writeback protocol; target project ID and desk ID intentionally differ.
type writebackHub struct {
	*fixture
	native  kbProject
	gets    int
	docs    map[wire.KBDocID]wire.KBPutDocParams
	ignored string
}

func (f *writebackHub) KBList(context.Context, wire.KBListParams) (wire.KBListResult, error) {
	return wire.KBListResult{}, errors.New("不得枚举原生项目")
}
func (f *writebackHub) KBGet(_ context.Context, p wire.KBGetParams) (wire.KBGetResult, error) {
	f.gets++
	if p.Kind != "projects" || p.ID != "native" {
		return wire.KBGetResult{}, errors.New("非目标项目")
	}
	m := f.native
	m.Summary = ""
	return wire.KBGetResult{Detail: wire.KBDetail{Kind: p.Kind, ID: p.ID, Meta: json.RawMessage(toJSON(m)), Summary: f.native.Summary}}, nil
}
func (f *writebackHub) KBUpdate(_ context.Context, u wire.KBUpdateParams) (wire.KBUpdateResult, error) {
	if u.Kind != "projects" || u.ID != "native" {
		return wire.KBUpdateResult{}, errors.New("非目标项目")
	}
	f.updates = append(f.updates, u)
	r := wire.KBUpdateResult{ID: u.ID, Before: map[string]json.RawMessage{}}
	m := &f.native
	old := kbFields(m.kbValues)
	apply := func(k string) bool {
		if f.ignored == k {
			r.Ignored = append(r.Ignored, wire.KBIgnoredField{Field: k, Reason: "受保护"})
			return false
		}
		r.Before[k] = old[k]
		m.Provenance[k] = wire.KBProvenance{By: "ext:project-hub"}
		return true
	}
	if u.Goal != "" && apply("goal") {
		m.Goal = u.Goal
	}
	if u.Pinned != nil && apply("pinned") {
		m.Pinned = *u.Pinned
	}
	if u.Summary != "" && apply("summary") {
		m.Summary = u.Summary
	}
	if u.Log != "" {
		m.Log = u.Log
	}
	if len(u.Dirs) > 0 {
		m.Dirs = append(m.Dirs, u.Dirs...)
	}
	if len(u.People)+len(u.RemovePeople) > 0 && apply("people") {
		m.People = append(additions(m.People, u.RemovePeople), u.People...)
	}
	for _, k := range u.Unlock {
		delete(m.Provenance, k)
		if k == "pinned" {
			m.Pinned = ""
		}
	}
	return r, nil
}
func (f *writebackHub) KBPutDoc(_ context.Context, p wire.KBPutDocParams) (wire.KBPutDocResult, error) {
	if err := wire.Validate("KBPutDocParams", p); err != nil {
		return wire.KBPutDocResult{}, err
	}
	unchanged := toJSON(f.docs[p.ID]) == toJSON(p)
	f.docs[p.ID] = p
	return wire.KBPutDocResult{ID: p.ID, Unchanged: unchanged}, nil
}
func newWritebackDesk(t *testing.T) (*Desk, *writebackHub) {
	t.Helper()
	d, f := setup(t)
	for i := range 148 {
		f.entries["projects"] = append(f.entries["projects"], wire.KBEntry{Kind: "projects", ID: fmt.Sprint(i)})
	}
	m := kbProject{Name: "原生项目", Provenance: map[string]wire.KBProvenance{}, kbValues: kbValues{Goal: "旧目标", Summary: "旧摘要", People: []string{"原成员"}}}
	kb := &writebackHub{fixture: f, native: m, docs: map[wire.KBDocID]wire.KBPutDocParams{}}
	d.c.RPC = kb
	p := d.state.For("a")
	p.LinkedKBProjects = []string{"native", "other"}
	p.Settings.Redlines = "生产禁改"
	p.People = []string{"新成员"}
	return d, kb
}
func previewKB(t *testing.T, d *Desk, target string) writebackDiff {
	t.Helper()
	var out writebackDiff
	must(t, d.with(t.Context(), false, func(o *op) error {
		var e error
		out, e = o.writebackPreview(project{o.state.For("a")}, target)
		return e
	}))
	return out
}
func sendKB(t *testing.T, d *Desk, cmd string, a args) (string, error) {
	t.Helper()
	var id string
	err := d.with(t.Context(), true, func(o *op) error { var e error; id, e = o.writeback(project{o.state.For("a")}, cmd, a); return e })
	return id, err
}
func TestKBWritebackAndUndo(t *testing.T) {
	d, kb := newWritebackDesk(t)
	root := do(t, d, "create", args{"title": "准备材料"})
	do(t, d, "create", args{"title": "联调", "after": root})
	kb.list[0].Stage = "needs_you"
	old := do(t, d, "record", args{"column": "decisions", "title": "结论", "content": "过期内容"})
	do(t, d, "record", args{"column": "decisions", "title": "结论", "content": "按周汇总", "source_ref": "例会", "replace": old})
	do(t, d, "record", args{"column": "stage", "node": root, "title": "过程草稿", "content": "草拟阶段"})
	do(t, d, "record", args{"column": "facts", "title": "参考", "content": "噪音", "inject": "false"})
	for i, col := range []string{"facts", "metrics", "pinned"} {
		do(t, d, "record", args{"column": col, "title": "口径", "content": fmt.Sprintf("摘录%d", i)})
	}
	pre := previewKB(t, d, "native")
	if pre.Before.Goal != "旧目标" || pre.Before.Summary != "旧摘要" || !strings.Contains(pre.Notice, "只能追加") || len(kb.updates) != 0 {
		t.Fatal(pre)
	}
	if previewKB(t, d, "native").Revision != pre.Revision || kb.gets != 1 {
		t.Fatal("只读预览未复用单一目标")
	}
	a := args{"target": "native", "revision": pre.Revision, "fields": "pinned,goal,summary,dirs,people,log"}
	id, e := sendKB(t, d, "kb_writeback_apply", a)
	must(t, e)
	if len(kb.updates) != 1 || kb.gets != 2 || len(kb.entries["projects"]) != 150 {
		t.Fatal(kb.gets, kb.updates)
	}
	u := kb.updates[0]
	if u.Pinned == nil || u.Source != "project-hub" || u.Goal != "测试目标" || len(u.Dirs) != 1 || u.Log == "" || strings.Contains(u.Log, "\n") || !strings.Contains(u.Summary, "准备材料 0/2") || !strings.Contains(u.Summary, "当前卡点：准备材料") {
		t.Fatal(u)
	}
	for _, text := range []string{"按周汇总", "例会", "生产禁改", "摘录0", "摘录1", "摘录2"} {
		if !strings.Contains(*u.Pinned, text) {
			t.Fatal(text, *u.Pinned)
		}
	}
	for _, text := range []string{"过期内容", "草拟阶段", "噪音"} {
		if strings.Contains(*u.Pinned+u.Summary, text) {
			t.Fatal(text)
		}
	}
	saved, e := store.Load(d.dir)
	must(t, e)
	h := saved.For("a").KBSyncHistory[0]
	if h.ID != id || h.Target != "native" || string(h.Before["goal"]) != `"旧目标"` || h.Undone {
		t.Fatal(h)
	}
	if _, e = sendKB(t, d, "kb_writeback_apply", a); e == nil || len(kb.updates) != 1 {
		t.Fatal("重复使用旧预览")
	}
	kb.native.Goal = "后续变更"
	undo := args{"history": id, "mode": "restore"}
	if _, e = sendKB(t, d, "kb_writeback_undo", undo); e == nil || len(kb.updates) != 1 {
		t.Fatal("覆盖了后续原生修改")
	}
	kb.native.Goal = u.Goal
	_, e = sendKB(t, d, "kb_writeback_undo", undo)
	must(t, e)
	if kb.native.Goal != "旧目标" || kb.native.Summary != "旧摘要" || kb.native.Pinned != "" || !slices.Equal(kb.native.People, []string{"原成员"}) || !slices.Contains(kb.updates[1].Unlock, "pinned") || !d.state.For("a").KBSyncHistory[0].Undone {
		t.Fatal(kb.native, kb.updates)
	}
	if _, e = sendKB(t, d, "kb_writeback_undo", undo); e == nil {
		t.Fatal("重复撤回")
	}
	a["fields"] = "pinned,summary"
	a["revision"] = previewKB(t, d, "native").Revision
	id, e = sendKB(t, d, "kb_writeback_apply", a)
	must(t, e)
	_, e = sendKB(t, d, "kb_writeback_undo", args{"history": id, "mode": "unlock"})
	must(t, e)
	if kb.native.Pinned != "" || kb.native.Summary != u.Summary || !slices.Contains(kb.updates[3].Unlock, "summary") {
		t.Fatal(kb.updates)
	}
	before := kb.gets
	d.state.For("a").LinkedKBProjects = nil
	doc := previewKB(t, d, "")
	for range 2 {
		id, e = sendKB(t, d, "kb_put_doc", args{"revision": doc.Revision})
		must(t, e)
	}
	if id != "projecthub-a" || len(kb.docs) != 1 || kb.gets != before || !strings.Contains(kb.docs["projecthub-a"].Body, "按周汇总") || strings.Contains(kb.docs["projecthub-a"].Body, "过期内容") {
		t.Fatal(kb.docs)
	}
	t.Logf("150 个原生项目下，预览与重读合计两次目标查询；撤回与解锁成功，同一简报反复发布后文档数 %d", len(kb.docs))
}

func TestKBWritebackRestoreOwned(t *testing.T) {
	d, kb := newWritebackDesk(t)
	kb.native.Goal = ""
	kb.native.Pinned = "本扩展已有置顶"
	kb.native.Provenance["pinned"] = wire.KBProvenance{By: "ext:project-hub"}
	rev := previewKB(t, d, "native").Revision
	id, e := sendKB(t, d, "kb_writeback_apply", args{"target": "native", "revision": rev, "fields": "pinned,goal"})
	must(t, e)
	_, e = sendKB(t, d, "kb_writeback_undo", args{"history": id, "mode": "restore"})
	must(t, e)
	undo := kb.updates[1]
	if kb.native.Pinned != "本扩展已有置顶" || !slices.Equal(undo.Unlock, []string{"goal"}) || undo.Goal != "" {
		t.Fatal(undo)
	}
	doc := previewKB(t, d, "")
	d.state.For("a").Goal = "稿件发生变化"
	if _, e = sendKB(t, d, "kb_put_doc", args{"revision": doc.Revision}); e == nil || len(kb.docs) != 0 {
		t.Fatal("简报变更后仍发布")
	}
	doc = previewKB(t, d, "")
	_, e = sendKB(t, d, "kb_put_doc", args{"revision": doc.Revision})
	must(t, e)
	if !slices.Equal(kb.docs["projecthub-a"].Projects, []string{"native", "other"}) {
		t.Fatal(kb.docs)
	}
}

func TestKBWritebackGuards(t *testing.T) {
	d, kb := newWritebackDesk(t)
	kb.native.Provenance["summary"] = wire.KBProvenance{By: "ext:other"}
	kb.native.Pinned = "用户确认"
	kb.native.Locked = []string{"aliases"}
	pre := previewKB(t, d, "native")
	for _, k := range []string{"pinned", "aliases", "summary"} {
		if !slices.Contains(pre.Protected, k) {
			t.Fatal(k, pre.Protected)
		}
	}
	a := args{"revision": pre.Revision, "target": "native", "fields": "goal,summary"}
	if _, e := sendKB(t, d, "kb_writeback_apply", a); e == nil {
		t.Fatal("未阻止锁定字段")
	}
	a["fields"] = "goal"
	a["target"] = "unlinked"
	if _, e := sendKB(t, d, "kb_writeback_apply", a); e == nil {
		t.Fatal("未阻止跨项目反写")
	}
	a["target"] = "native"
	kb.native.Goal = "变化"
	if _, e := sendKB(t, d, "kb_writeback_apply", a); e == nil || len(kb.updates) != 0 {
		t.Fatal("未阻止旧版本")
	}
	kb.ignored = "people"
	a["fields"] = "goal,people"
	a["revision"] = previewKB(t, d, "native").Revision
	if _, e := sendKB(t, d, "kb_writeback_apply", a); e == nil {
		t.Fatal("部分成功未警告")
	}
	h := d.state.For("a").KBSyncHistory[0]
	if !slices.Equal(h.Fields, []string{"goal"}) || !slices.Equal(h.Ignored, []string{"people"}) {
		t.Fatal(h)
	}
}
