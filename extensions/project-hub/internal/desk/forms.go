package desk

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func (v *view) sessionAction(cmd, title, m, s string, stop bool) item {
	confirm := "确认" + title + "？"
	if stop {
		confirm = "这将中断原会话再解绑，确认？"
	}
	x := button(cmd+"-"+v.id(), title, confirm, false)
	x.Action.Values = map[string]string{"machine": m, "session": s}
	return x
}

func (o *op) nodePage(v *view, p project) error {
	if e := o.load(); e != nil {
		return e
	}
	pg := v.page
	tracks := []string{"-", "零散或按依赖自动升格"}
	for _, tr := range p.Tracks {
		tracks = append(tracks, tr.ID, tr.Name)
	}
	if v.Tab == "adopt" {
		pairs := []string{}
		for _, t := range o.ts {
			if o.state.NodeProject[t.ID] == "" && graph.State(t) != "已完成" {
				pairs = append(pairs, t.ID, t.Title)
			}
		}
		if len(pairs) == 0 {
			return nil
		}
		v.add("未归属待办", choose("node", "原生待办", pairs[0], pairs...), choose("track", "主线", "-", tracks...), button("adopt", "收编", "仅记录工作台归属，不改原生项目。确认收编？", true))
		return nil
	}
	if v.Tab == "patch" || v.Tab == "create" {
		var title, notes, after, parent, due, dueAt string
		status := "进行中"
		track := v.Track
		if v.Tab == "patch" {
			t, e := o.node(p, v.Node)
			if e != nil {
				return e
			}
			title, notes, after, parent, due, track = t.Title, t.Notes, strings.Join(t.After, ","), t.PartOf, t.DueDate, p.Membership[t.ID]
			v.Revision = store.Hash(t, track)
			status, notes = graph.Mark(notes)
			if t.DueAt != nil {
				dueAt = t.DueAt.Format(time.RFC3339)
			}
			if len([]rune(notes)) > 2000 || len([]rune(after)) > 2000 {
				return errors.New("说明超过表单上限，请在原生待办编辑")
			}
		}
		v.add(
			"节点 · 依赖可多选（逗号分隔）",
			field("title", "标题", title),
			multi("notes", "说明", notes),
			choose("status", "人工状态（阻塞与待拍板会在说明首行标识）", status, "进行中", "进行中", "已阻塞", "已阻塞", "等你拍板", "等你拍板"),
			field("after", "前驱 ID（挂后继时自动追加当前点）", after),
			field("parent", "父待办 ID", parent),
			field("due", "截止日 YYYY-MM-DD", due),
			field("due_at", "或截止时间 RFC3339（与日期二选一）", dueAt),
			choose("track", "主线", first(track, "-"), tracks...),
			button(v.Tab, "保存节点", "确认更新原生待办？", true),
		)
		return nil
	}
	t, e := o.node(p, pg.Node)
	if e != nil {
		return e
	}
	if v.Tab == "sessions" {
		sessions, e := o.c.Sessions(o, "")
		if e != nil {
			return e
		}
		slices.SortStableFunc(sessions, func(a, b hub.Session) int { return strings.Compare(b.Updated, a.Updated) })
		a, b := v.rangeOf(len(sessions), 35)
		for _, s := range sessions[a:b] {
			if s.Machine == "" || s.ID == "" {
				continue
			}
			v.add(
				first(s.Title, s.ID),
				text(s.Machine+" · "+s.State+" · "+s.Updated),
				v.jump("查看现场", "session", s.Machine, s.ID),
				v.sessionAction("bind", "挂接会话", s.Machine, s.ID, false),
			)
		}
		return nil
	}
	v.Title = clip(t.Title, 80)
	goTo := func(tab, title string) item { to := pg; to.Tab = tab; return v.link(title, "", to) }
	due := t.DueDate
	if t.DueAt != nil {
		due = t.DueAt.In(o.zone).Format(time.DateTime)
	}
	v.add(
		graph.State(*t)+" · "+t.ID,
		text(t.Notes),
		text("截止："+first(due, "未设日期")+" · 前驱："+strings.Join(t.After, "、")+" · 父项："+t.PartOf),
		v.jump("打开原生待办", "task", t.ID),
		goTo("patch", "编辑节点与依赖"),
		goTo("create", "挂接后继"),
	)
	if t.DoneAt == nil {
		v.add("", button("done", "完成并归档", "原生完成可能触发后继，确认？", false))
	} else {
		v.add("结论", text(t.DoneReason), button("reopen", "重新打开", "确认重开原生待办？", false))
	}
	v.add("", button("remove", "移出项目", "将移除归属及本项目中相连的边，不删除待办。确认？", false))
	if graph.State(*t) != "已完成" {
		cat := o.catalog()
		v.add(
			"新开 Agent",
			o.machineChoice(cat, "机器", p.Settings.Machine, true),
			o.launcherChoice(cat, "启动器", p.Settings.Launcher),
			choose("mode", "权限模式", "plan", "plan", "规划 · 默认", "default", "标准 · 按需确认"),
			button("launch", "打包上下文并启动", "确认发送项目资料给所选机器并启动？", true),
			goTo("sessions", "挂载已有会话"),
		)
	}
	for _, a := range t.Agents {
		items := []item{v.jump("直达会话", "session", a.MachineID, a.SessionID)}
		if bound(*t, a.MachineID, a.SessionID) {
			items = append(items, v.sessionAction("unbind", "仅解绑", a.MachineID, a.SessionID, false), v.sessionAction("stop", "中断并解绑", a.MachineID, a.SessionID, true))
		}
		v.add(first(a.Title, a.SessionID), items...)
	}
	for _, b := range p.Bindings {
		if b.Node == t.ID {
			v.add(b.At.Format(time.DateTime)+" · "+b.State, v.jump("历史会话", "session", b.Machine, b.Session))
		}
	}
	if graph.State(*t) != "已完成" {
		v.add("阶段材料", field("title", "材料标题", ""), multi("content", "内容或链接", ""), field("source_ref", "来源", ""), button("record", "添加阶段材料", "", true))
	}
	for _, r := range p.Records {
		if r.Node == t.ID {
			v.add("", recordLink(v, r))
		}
	}
	return nil
}

func (o *op) jobs(v *view, p project) error {
	switch v.Tab {
	case "jobs":
		v.add("周期工作", v.tab("新增定时项", "job"), v.tab("运行历史", "runs"))
		for _, j := range p.Jobs {
			v.add(
				"",
				v.link(j.Title, fmt.Sprintf("%s · %s · %s", j.Rule, map[bool]string{true: "启用", false: "暂停"}[j.Enabled], j.Next.Format(time.DateTime)), page{Project: p.ID, Tab: "job", ID: j.ID}),
			)
		}
	case "job":
		j := &store.Job{Rule: "30m", Kind: "summary"}
		if v.ID != "" {
			idx := slices.IndexFunc(p.Jobs, func(x *store.Job) bool { return x.ID == v.ID })
			if idx < 0 {
				return errors.New("找不到定时项")
			}
			j = p.Jobs[idx]
		}
		cat := o.catalog()
		v.add(
			"定时设置",
			field("title", "标题", j.Title),
			field("rule", "间隔（30m / 2h）或五段 Cron", j.Rule),
			choose("kind", "执行方式", j.Kind, "summary", "巡检与摘要", "agent", "开发机 Agent · 规划模式"),
			field("task", "Agent 任务，例如：只读检查构建状态", j.Task),
			o.machineChoice(cat, "机器", j.Machine, true),
			o.launcherChoice(cat, "启动器", j.Launcher),
			field("alert", "异常关键词", j.Alert),
			button("job", "保存定时项", "新增后自动启用；周期启动可能产生费用。确认？", true),
		)
		if j.ID != "" {
			v.add(
				"运行控制",
				button("toggle", map[bool]string{true: "暂停", false: "启用"}[j.Enabled], "确认切换？", false),
				button("run", "立即执行", "确认立即执行已保存的配置？", false),
				button("delete", "删除定时项", "保留历史和已启动会话，确认删除配置？", false),
			)
		}
	case "runs":
		a, b := v.rangeOf(len(p.Runs), 50)
		for i := len(p.Runs) - 1 - a; i >= len(p.Runs)-b; i-- {
			r := p.Runs[i]
			rows := []item{text(fmt.Sprintf("%s · %d ms · %s\n%s", r.State, r.Millis, r.ID, r.Text))}
			if r.Session != "" {
				rows = append(rows, v.jump("会话现场", "session", r.Machine, r.Session))
			}
			v.add(r.Started.Format(time.DateTime)+" · "+r.Title, rows...)
		}
	}
	return nil
}

func (o *op) queue(v *view, p project) error {
	labels := map[string]string{"draft": "待确认回复 · 不自动发送", "action": "行动项", "next": "建议后继 ┄", "red": "等你拍板", "check": "待核实", "classify": "归属建议", "replace": "待替代", "bind": "会话挂接", "repair": "补写依赖", "launch": "待启动", "alarm": "巡检异常"}
	var list []*store.Proposal
	for _, q := range p.Pending {
		if q.Status != "pending" && !(q.Kind == "draft" && q.Status == "confirmed") {
			continue
		}
		if v.Tab == "queue" {
			list = append(list, q)
			continue
		}
		if v.ID != q.ID {
			continue
		}
		if q.Status == "confirmed" {
			v.add("已确认 · 未外发", text(q.Title), text(q.Text))
			if v.version >= 18 {
				v.add("", item{Type: "button", Title: "复制已确认文案", Action: &wire.Action{ID: v.id(), Copy: &wire.CopyAction{Text: q.Text, Sensitive: true, Toast: "已复制，未发送"}}})
			}
			continue
		}
		v.add(first(labels[q.Kind], q.Kind), text(q.Title), text(q.Text), text("来源："+first(q.Source, q.Ref)))
		if q.Node != "" && v.Project != "" {
			v.add("", v.jump("核对原生待办", "task", q.Node))
		}
		if q.Kind == "classify" && v.Project == "" {
			if err := o.all(); err != nil {
				return err
			}
			var pairs []string
			for _, x := range o.profiles {
				pairs = append(pairs, x.ID, x.Name)
			}
			if len(pairs) == 0 {
				v.add("", v.link("新建工作台项目", "", page{Tab: "new_project"}))
				continue
			}
			v.add("", choose("target", "归属到工作台项目", pairs[0], pairs...))
		}
		if q.Kind != "red" && q.Kind != "check" {
			title := "确认执行"
			if q.Kind == "draft" {
				title = "确认文案（不发送）"
				v.add("", multi("draft", "修改回复草稿", q.Text))
			}
			if q.Kind == "action" || q.Kind == "next" {
				title = "创建并启动规划会话"
			}
			if q.Kind == "launch" {
				title = "启动规划会话"
			}
			v.add("", button("approve", title, "确认此项操作？", q.Kind == "classify" || q.Kind == "draft"))
		}
		v.add("", button("dismiss", "忽略", "确认从待确认区移除？", false))
	}
	slices.Reverse(list)
	a, b := v.rangeOf(len(list), 60)
	for _, q := range list[a:b] {
		label := first(labels[q.Kind], q.Kind)
		if q.Status == "confirmed" {
			label = "已确认 · 未外发"
		}
		v.add("", v.link(q.Title, label+" · "+clip(q.Text, 80), page{Project: v.Project, Tab: "proposal", ID: q.ID}))
	}
	return nil
}
