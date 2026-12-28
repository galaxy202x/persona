package desk

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Only these eight fields may be sent to kb.update through writeback; lists preview merged values while only the delta is actually appended.
type kbValues struct {
	Goal    string   `json:"goal"`
	Pinned  string   `json:"pinned"`
	Summary string   `json:"summary"`
	Log     string   `json:"log"`
	Dirs    []string `json:"dirs"`
	Chats   []string `json:"chats"`
	People  []string `json:"people"`
	Aliases []string `json:"aliases"`
}

func responseKBValues(v kbValues) kbValues {
	v.Dirs, v.Chats = nonNil(v.Dirs), nonNil(v.Chats)
	v.People, v.Aliases = nonNil(v.People), nonNil(v.Aliases)
	return v
}

type kbProject struct {
	kbValues
	Name, Status string
	Locked       []string                     `json:"locked_fields"`
	Provenance   map[string]wire.KBProvenance `json:"provenance"`
}
type writebackDiff struct {
	Before    kbValues             `json:"before"`
	After     kbValues             `json:"after"`
	Fields    []string             `json:"fields"`
	Protected []string             `json:"protected"`
	Revision  string               `json:"revision"`
	Notice    string               `json:"notice"`
	Document  *wire.KBPutDocParams `json:"document,omitempty"`
	held      []string
}

func (o *op) nativeProject(p project, target string, fresh bool) (kbProject, error) {
	var m kbProject
	if target == "" || !slices.Contains(p.LinkedKBProjects, target) {
		return m, errors.New("请先在档案中关联指定的原生项目")
	}
	params := wire.KBGetParams{Kind: "projects", ID: target}
	var d wire.KBDetail
	if fresh {
		result, e := o.c.KBGet(o, params)
		if e != nil {
			return m, fmt.Errorf("%w: %w", errKBRead, e)
		}
		d = result.Detail
	} else {
		var e error
		d, e = o.detail(o, params)
		if e != nil {
			return m, e
		}
	}
	if d.ID != target || d.Kind != "projects" || json.Unmarshal(d.Meta, &m) != nil || m.Name == "" || m.Status == "merged" || m.Status == "ignored" || d.ProjectMode != "" && d.ProjectMode != "full" {
		return m, errors.New("关联原生项目不存在或不可写")
	}
	m.Summary = d.Summary
	if len(d.Log) > 0 {
		m.Log = d.Log[len(d.Log)-1]
	}
	return m, nil
}

func (m kbProject) protected(key string) bool {
	if prov, ok := m.Provenance[key]; ok {
		return prov.By != "ext:project-hub"
	}
	// Locks without a source and pre-existing pinned content are treated as user-owned.
	return slices.Contains(m.Locked, key) || key == "pinned" && m.Pinned != ""
}

func singleLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Do not reuse potentially stale model summaries, and do not read pending confirmations, drafts, session bodies, or stage materials.
func (o *op) curated(p project) kbValues {
	goal := "目标：" + singleLine(first(p.Goal, p.Name))
	fixed := []string{goal}
	if p.Settings.Redlines != "" {
		fixed = append(fixed, "口径红线："+singleLine(p.Settings.Redlines))
	}
	var decisions []string
	for _, col := range columns {
		var rows []string
		for i := len(p.Records) - 1; i >= 0 && len(rows) < 8; i-- {
			r := p.Records[i]
			if r.Column != col || r.Node != "" || r.Status != "active" || r.SupersededBy != "" || r.SourceType == "draft" || strings.HasPrefix(r.Title, "草稿") || (col == "facts" || col == "pinned") && !r.Inject {
				continue
			}
			source := clip(singleLine(first(r.SourceRef, r.SourceType, r.ID)), 72)
			row := fmt.Sprintf("- %s：%s（%s · %s）", clip(singleLine(r.Title), 60), clip(singleLine(r.Content), 160), r.RecordedAt.Format(time.DateOnly), source)
			rows = append(rows, row)
		}
		if len(rows) == 0 {
			continue
		}
		fixed = append(fixed, "\n## "+names[col], strings.Join(rows, "\n"))
		if col == "decisions" {
			decisions = rows[:min(len(rows), 3)]
		}
	}
	type progress struct{ done, total int }
	tracks := map[string]progress{}
	var blockers []string
	for _, t := range o.ts {
		if o.state.NodeProject[t.ID] != p.ID {
			continue
		}
		id := p.Membership[t.ID]
		v := tracks[id]
		v.total++
		switch graph.State(t) {
		case "已完成":
			v.done++
		case "已阻塞", "等你拍板":
			blockers = append(blockers, clip(singleLine(t.Title), 100))
		}
		tracks[id] = v
	}
	var lines []string
	for _, tr := range p.Tracks {
		v := tracks[tr.ID]
		lines = append(lines, fmt.Sprintf("%s %d/%d", clip(singleLine(tr.Name), 64), v.done, v.total))
	}
	if v := tracks[""]; v.total > 0 {
		lines = append(lines, fmt.Sprintf("单点 %d/%d", v.done, v.total))
	}
	status := "主线进度：" + first(strings.Join(lines, "；"), "暂无节点")
	if o.closedLimited {
		status += "（仅已加载历史）"
	}
	summary := []string{goal, status}
	if len(decisions) > 0 {
		summary = append(summary, "有效拍板：", strings.Join(decisions, "\n"))
	}
	switch len(blockers) {
	case 0:
		summary = append(summary, "当前无已知卡点")
	case 1:
		summary = append(summary, "当前卡点："+blockers[0])
	default:
		summary = append(summary, fmt.Sprintf("有 %d 个卡点，需确认优先级", len(blockers)))
	}
	return kbValues{Goal: p.Goal, Pinned: strings.Join(fixed, "\n"), Summary: strings.Join(summary, "\n"), Log: clip(singleLine(p.Name+" · "+status), 400), Dirs: p.Dirs, Chats: p.Chats, People: p.People, Aliases: p.Aliases}
}

func additions(values, old []string) []string {
	var out []string
	for _, s := range values {
		if !slices.Contains(old, s) {
			out = append(out, s)
		}
	}
	return out
}
func merged(old, values []string) []string {
	return append(slices.Clone(old), additions(values, old)...)
}

func (o *op) writebackPreview(p project, target string) (writebackDiff, error) {
	var diff writebackDiff
	if err := o.load(); err != nil {
		return diff, err
	}
	next := o.curated(p)
	diff.After = next
	if target == "" {
		id := "projecthub-" + p.ID
		if !slug.MatchString(p.ID) || strings.HasSuffix(id, "-") || strings.HasSuffix(id, "_") {
			// Newly created desk IDs disallow dots to avoid fallback namespace collisions.
			id = "projecthub-legacy." + store.Hash(p.ID)
		}
		doc := wire.KBPutDocParams{ID: wire.KBDocID(id), Title: clip(p.Name+" · 项目简报", 200), Summary: clip(next.Summary, 1000), Body: "# " + singleLine(p.Name) + "\n\n" + next.Summary + "\n\n## 项目基线\n" + next.Pinned, Projects: p.LinkedKBProjects}
		if len(doc.Body) > 512<<10 {
			return diff, errors.New("简报超过知识库限制，请精简项目档案")
		}
		diff.Document = &doc
		diff.Revision = store.Hash("doc", doc)
		diff.Notice = "发布或更新本扩展的独立简报，不覆盖原生项目。"
		return diff, nil
	}
	// Update parameters do not support project-level conditional writes, so bypass the short cache and re-verify before committing.
	m, e := o.nativeProject(p, target, o.write)
	if e != nil {
		return diff, e
	}
	diff.Before = m.kbValues
	diff.After.Dirs = merged(m.Dirs, next.Dirs)
	diff.After.Chats = merged(m.Chats, next.Chats)
	diff.After.People = merged(m.People, next.People)
	diff.After.Aliases = merged(m.Aliases, next.Aliases)
	diff.Fields = []string{}
	diff.Protected = []string{}
	for _, k := range []string{"pinned", "goal", "summary", "dirs", "chats", "people", "aliases", "log"} {
		if m.protected(k) {
			diff.Protected = append(diff.Protected, k)
			continue
		}
		if m.Provenance[k].By == "ext:project-hub" {
			diff.held = append(diff.held, k)
		}
		switch k {
		case "goal":
			if next.Goal == "" {
				continue
			}
		case "dirs":
			if len(diff.After.Dirs) == len(m.Dirs) {
				continue
			}
		case "people":
			if len(diff.After.People) == len(m.People) {
				continue
			}
		case "chats":
			if len(diff.After.Chats) == len(m.Chats) {
				continue
			}
		case "aliases":
			if len(diff.After.Aliases) == len(m.Aliases) {
				continue
			}
		}
		diff.Fields = append(diff.Fields, k)
	}
	diff.Notice = "目录和日志只能追加，撤回不移除。旧目标或摘要为空时只能解锁，不能清空。解锁置顶会清空置顶内容。受保护字段不能写入。"
	diff.Revision = store.Hash(p.ID, target, m, diff.After, len(p.KBSyncHistory))
	return diff, nil
}

func (o *op) writeback(p project, cmd string, a args) (string, error) {
	if !o.write {
		return "", errors.New("反写需用户明确授权")
	}
	if cmd == "kb_writeback_undo" {
		return o.undoKB(p, a["history"], a["mode"])
	}
	target := a["target"]
	if cmd != "kb_writeback_apply" && cmd != "kb_put_doc" || (cmd == "kb_put_doc") != (target == "") || a["revision"] == "" {
		return "", errors.New("请先预览并确认反写目标")
	}
	diff, e := o.writebackPreview(p, target)
	if e != nil {
		return "", e
	}
	if diff.Revision != a["revision"] {
		return "", errors.New("工作台或原生内容已变更，请重新预览")
	}
	if cmd == "kb_put_doc" {
		r, err := o.c.KBPutDoc(o, *diff.Document)
		if err != nil {
			return "", err
		}
		if r.ID != diff.Document.ID {
			return "", errors.New("简报回执不匹配，请检查知识库")
		}
		return r.ID.String(), nil
	}
	fields := split(a["fields"])
	if len(fields) == 0 {
		return "", errors.New("请明确勾选反写字段")
	}
	u := wire.KBUpdateParams{Kind: "projects", ID: target, Source: "project-hub"}
	old, next := diff.Before, diff.After
	for _, key := range fields {
		if !slices.Contains(diff.Fields, key) {
			return "", errors.New("字段不受支持、已受保护或无可写入内容")
		}
		switch key {
		case "goal":
			u.Goal = next.Goal
		case "pinned":
			u.Pinned = &next.Pinned
		case "summary":
			u.Summary = next.Summary
		case "log":
			u.Log = next.Log
		case "dirs":
			u.Dirs = additions(next.Dirs, old.Dirs)
		case "people":
			u.People = additions(next.People, old.People)
		case "chats":
			u.Chats = additions(next.Chats, old.Chats)
		case "aliases":
			u.Aliases = additions(next.Aliases, old.Aliases)
		}
	}
	r, e := o.c.KBUpdate(o, u)
	if e != nil {
		return "", e
	}
	if r.ID != target {
		return "", errors.New("反写回执不匹配，请核实原生项目")
	}
	h := store.KBSync{ID: store.ID(), At: o.nowAt, Target: target, Before: r.Before, After: map[string]json.RawMessage{}}
	for _, ignored := range r.Ignored {
		h.Ignored = append(h.Ignored, ignored.Field)
	}
	after := kbFields(next)
	for _, k := range fields {
		if slices.Contains(h.Ignored, k) {
			continue
		}
		h.Fields = append(h.Fields, k)
		h.After[k] = after[k]
		if slices.Contains(diff.held, k) {
			h.Held = append(h.Held, k)
		}
	}
	p.KBSyncHistory = append(p.KBSyncHistory, h)
	if len(r.Ignored) != 0 {
		return h.ID, errors.New("知识库忽略了部分字段，已记录回执，请核实后再操作")
	}
	return h.ID, nil
}

func kbFields(v kbValues) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal([]byte(toJSON(v)), &fields)
	return fields
}

func (o *op) undoKB(p project, id, mode string) (string, error) {
	if mode != "restore" && mode != "unlock" {
		return "", errors.New("请选择恢复原值或释放锁定")
	}
	i := slices.IndexFunc(p.KBSyncHistory, func(h store.KBSync) bool { return h.ID == id })
	if i < 0 || id == "" {
		return "", errors.New("找不到此次反写记录")
	}
	h := &p.KBSyncHistory[i]
	if h.Undone {
		return "", errors.New("已撤回或解锁，请勿重复操作")
	}
	for _, newer := range p.KBSyncHistory[i+1:] {
		if newer.Target == h.Target && !newer.Undone && slices.ContainsFunc(newer.Fields, func(k string) bool { return k != "log" && k != "dirs" && slices.Contains(h.Fields, k) }) {
			return "", errors.New("同字段已有更新，请先撤回较新的记录")
		}
	}
	m, e := o.nativeProject(p, h.Target, true)
	if e != nil {
		return "", e
	}
	current := kbFields(m.kbValues)
	u := wire.KBUpdateParams{Kind: "projects", ID: h.Target, Source: "project-hub"}
	changed := false
	for _, k := range h.Fields {
		if k == "log" || k == "dirs" && mode == "restore" {
			continue
		}
		if m.protected(k) || string(current[k]) != string(h.After[k]) {
			return "", errors.New("原生字段有后续变更或受保护，拒绝覆盖")
		}
		if mode == "unlock" {
			if m.Provenance[k].By == "ext:project-hub" {
				u.Unlock = append(u.Unlock, k)
				changed = true
			}
			continue
		}
		// Use only prior values genuinely present in the Hub receipt, including explicit null; never infer missing fields as empty.
		var value string
		var list []string
		switch k {
		case "goal", "summary", "pinned":
			if json.Unmarshal(h.Before[k], &value) != nil {
				return "", errors.New("缺少有效旧值，无法恢复；可改为解锁")
			}
			switch k {
			case "goal":
				u.Goal = value
			case "summary":
				u.Summary = value
			case "pinned":
				if value != "" {
					u.Pinned = &value
				}
			}
		case "chats", "people", "aliases":
			if json.Unmarshal(h.Before[k], &list) != nil {
				return "", errors.New("旧关联列表不完整，无法恢复")
			}
			switch k {
			case "chats":
				u.RemoveChats = additions(m.Chats, list)
			case "people":
				u.RemovePeople = additions(m.People, list)
			case "aliases":
				u.RemoveAliases = additions(m.Aliases, list)
			}
		default:
			return "", errors.New("未知反写字段")
		}
		if !slices.Contains(h.Held, k) || (k == "pinned" || k == "goal" || k == "summary") && value == "" {
			u.Unlock = append(u.Unlock, k)
		}
		changed = true
	}
	if !changed {
		return "", errors.New("没有可恢复或可释放的字段，目录与日志只能追加")
	}
	r, e := o.c.KBUpdate(o, u)
	if e != nil {
		return "", e
	}
	if r.ID != h.Target || len(r.Ignored) > 0 {
		return "", errors.New("知识库未完整恢复，请核实目标项目")
	}
	h.Undone = true
	h.UndoMode = mode
	h.UndoneAt = o.nowAt
	return h.ID, nil
}
