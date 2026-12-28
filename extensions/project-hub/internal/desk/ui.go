package desk

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

type page struct {
	Project  string `json:"project,omitempty"`
	Tab      string `json:"tab,omitempty"`
	Node     string `json:"node,omitempty"`
	Track    string `json:"track,omitempty"`
	ID       string `json:"id,omitempty"`
	Filter   string `json:"node_filter,omitempty"`
	Offset   int    `json:"offset,omitempty"`
	Revision string `json:"revision,omitempty"`
}

type item = wire.Component
type view struct {
	wire.View
	page
	seq, version int
}

func (v *view) add(title string, items ...item) {
	if len(items) > 0 {
		v.Sections = append(v.Sections, wire.Section{Title: clip(title, 160), Items: items})
	}
}

func (v *view) id() string { v.seq++; return fmt.Sprintf("link-%d", v.seq) }
func (v *view) link(title, sub string, to page) item {
	return item{Type: "row", Title: clip(first(title, "未命名"), 180), Subtitle: clip(sub, 500), Action: ext.Open(v.id(), "declarative", to, clip(title, 60))}
}

func (v *view) tab(name, tab string) item {
	return v.link(name, "", page{Tab: tab, Project: v.Project})
}

func (v *view) jump(title, kind string, ids ...string) item {
	for i, id := range ids {
		ids[i] = url.PathEscape(id)
	}
	target := "persona://" + kind + "/" + strings.Join(ids, "/")
	if wire.CheckExtensionOpen(target) != nil {
		return text(title + " · 链接不可用")
	}
	return item{Type: "button", Title: title, Action: &wire.Action{ID: v.id(), Open: target}}
}

func text(s string) item { return item{Type: "text", Text: clip(first(s, "暂无内容"), 1900)} }
func button(cmd, title, confirm string, submit bool) item {
	return item{Type: "button", Title: title, Action: &wire.Action{ID: cmd, Confirm: confirm, Submit: submit}}
}

func field(key, label, val string) item {
	return item{Type: "field", Name: key, Label: label, Kind: "text", Value: clip(val, 2000)}
}

func multi(key, label, val string) item { x := field(key, label, val); x.Kind = "multiline"; return x }
func choose(key, label, val string, pairs ...string) item {
	x := field(key, label, val)
	x.Kind = "choice"
	for i := 0; i+1 < len(pairs); i += 2 {
		x.Choices = append(x.Choices, wire.Choice{Value: pairs[i], Title: clip(pairs[i+1], 128)})
	}
	return x
}

func yes(key, label string, on bool) item {
	return choose(key, label, strconv.FormatBool(on), "false", "否", "true", "是")
}

func policyField(value string, inherit bool) item {
	pairs := []string{"yellow", "黄灯 · 待确认", "green", "绿灯 · 仅安全任务", "red", "红灯 · 停止启动"}
	if inherit {
		pairs = append([]string{"-", "跟随项目"}, pairs...)
	}
	return choose("policy", "推进策略", first(value, "-"), pairs...)
}

func (v *view) rangeOf(n, size int) (int, int) {
	start := min(max(0, v.Offset), n)
	end := min(n, start+size)
	if end < n {
		next := v.page
		next.Offset = end
		v.add("", v.link(fmt.Sprintf("下一页 · 还有 %d 条", n-end), "", next))
	}
	return start, end
}

func (v *view) finish() *wire.View {
	if len(v.Sections) == 0 {
		v.add("", text("这里还没有记录。"))
	}
	v.State = ext.EncodeState(v.page)
	return &v.View
}

func messages(message string) *wire.View {
	v := &view{View: wire.View{Title: "项目工作台", NoCache: true}}
	v.add("", text(message))
	return v.finish()
}

func (d *Desk) Render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	var pg page
	if err := r.DecodeState(&pg); err != nil {
		return nil, err
	}
	v := &view{page: pg, version: r.UIVersion, View: wire.View{Title: "项目工作台", NoCache: true}}
	err := d.with(ctx, false, func(o *op) error { return o.draw(v, r.Contribution) })
	if err != nil {
		return messages("暂时无法加载：" + publicError(err) + "。请核对后刷新。"), nil
	}
	return v.finish(), nil
}

func (d *Desk) Action(ctx context.Context, r *ext.UIRequest) (*ext.ActionResult, error) {
	var pg page
	if err := r.DecodeState(&pg); err != nil {
		return nil, err
	}
	a := args{}
	for k, val := range r.Values {
		a[k] = val
	}
	cmd := r.Action
	for _, key := range []string{"policy", "track", "replace", "machine", "launcher", "leader"} {
		if a[key] == "-" {
			a[key] = ""
		}
	}
	if pg.Tab == "settings" || pg.Tab == "patch" {
		a["revision"] = pg.Revision
	}
	if pg.Node != "" {
		a["node"] = pg.Node
	}
	if pg.ID != "" {
		for _, k := range []string{"record", "job", "proposal"} {
			a[k] = pg.ID
		}
	}
	if pg.Track != "" && cmd != "patch" {
		a["track"] = pg.Track
	}
	if cmd == "patch" {
		a["move"] = "true"
	}
	if cmd == "create" && pg.Node != "" {
		a["after"] = pg.Node + "," + a["after"]
		delete(a, "node")
	}
	if cmd == "record" && pg.Node != "" {
		a["column"] = "stage"
	}
	if strings.HasPrefix(cmd, "bind-") {
		cmd = "attach"
	} else if strings.HasPrefix(cmd, "unbind-") {
		cmd = "detach"
	} else if strings.HasPrefix(cmd, "stop-") {
		cmd = "interrupt"
	}
	var result string
	err := d.with(ctx, true, func(o *op) error {
		if cmd == "project_create" {
			a["action"] = "create"
			id, e := o.projectAction(a)
			if e == nil {
				pg = page{Project: id}
				result = id
			}
			return e
		}
		if cmd == "scan" {
			return o.scan()
		}
		if cmd == "apply" {
			return o.classify(pg.Revision, "")
		}
		var p project
		var e error
		if pg.Project == "" && (cmd == "approve" || cmd == "dismiss") {
			p.Project = o.state.For("")
		} else {
			p, e = o.profile(pg.Project)
			if e != nil {
				return e
			}
		}
		if cmd == "sync" || cmd == "import" {
			if len(p.LinkedKBProjects) != 1 || p.LinkedKBProjects[0] != a["linked"] {
				return errors.New("关联已变化，请刷新后确认目标")
			}
		}
		result, e = o.command(p, cmd, a)
		return e
	})
	if err != nil {
		return &ext.ActionResult{Toast: publicError(err)}, nil
	}
	if cmd == "apply" {
		pg = page{}
	} else if slices.Contains([]string{"create", "patch", "remove", "adopt", "done", "reopen", "launch", "attach", "record", "promote", "job", "delete", "track", "approve", "dismiss", "settings"}, cmd) {
		pg = page{Project: pg.Project}
	}
	r.State = ext.EncodeState(pg)
	out, e := d.Render(ctx, r)
	return &ext.ActionResult{View: out, Toast: clip("已处理 · "+first(result, "操作完成"), 160)}, e
}

func publicError(err error) string {
	var rpc *ext.Error
	var httpErr *ext.HubHTTPError
	var transport *url.Error
	// Include only error type and status code; never interpolate service responses, paths, or request parameters.
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "Hub 请求超时，请检查连接"
	case errors.Is(err, context.Canceled):
		return "请求已取消"
	case errors.Is(err, hub.ErrTodoCursor):
		return hub.ErrTodoCursor.Error()
	case errors.Is(err, hub.ErrTodoPages):
		return hub.ErrTodoPages.Error()
	case errors.Is(err, hub.ErrTodoIncomplete):
		return hub.ErrTodoIncomplete.Error()
	case errors.As(err, &httpErr):
		service := "Hub"
		if errors.Is(err, errTodoRead) {
			service = "待办"
		}
		if httpErr.StatusCode == 401 || httpErr.StatusCode == 403 {
			return service + "访问未获授权，请检查扩展权限"
		}
		return fmt.Sprintf("%s请求失败（HTTP %d）", service, httpErr.StatusCode)
	case errors.Is(err, errKBRead):
		if errors.As(err, &rpc) && rpc.Code == wire.ErrorCodePermissionDenied {
			return "知识库读取未获授权，请检查扩展权限"
		}
		return "知识库读取失败，请检查知识库服务与读取权限"
	case errors.Is(err, errTodoRead):
		return "待办读取失败，请检查 Hub 连接与返回数据"
	case errors.As(err, &rpc), errors.As(err, &transport):
		return "Hub 请求失败，请核对授权与原生记录"
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	if strings.ContainsAny(msg, "/\\\r\n") || strings.Contains(lower, "token") || strings.Contains(lower, "bearer") || strings.Contains(lower, "http") {
		return "Hub 未完成请求，请核对原生记录"
	}
	return clip(msg, 250)
}

func (v *view) home(h homeData, compact bool) {
	summary := fmt.Sprintf("%d 个项目 · %d 项待确认", len(h.Projects), h.NeedsDecisionTotal)
	active := 0
	for _, p := range h.Projects {
		active += p.ActiveAgents
	}
	stats := []wire.Stat{{Label: "近期成果", Value: strconv.Itoa(h.RecentOutcomesTotal)}, {Label: "等你拍板", Value: strconv.Itoa(h.NeedsDecisionTotal), Tone: "caution"}, {Label: "推进中", Value: strconv.Itoa(active)}, {Label: "例行维护", Value: strconv.Itoa(h.RoutinesEnabledTotal)}}
	visible := []projectCard{}
	archived, done, total := 0, 0, 0
	for _, x := range h.Projects {
		if x.Status == "archived" {
			archived++
		}
		if (x.Status == "archived") == (v.Tab == "archived") {
			visible = append(visible, x)
			done += x.Done
			total += x.Total
		}
	}
	ratio := float64(done) / float64(max(1, total))
	label := fmt.Sprintf("已完成 %d / %d", done, total)
	if h.Limited {
		label += "（仅已加载）"
	}
	v.add("", item{Type: "header", Title: "项目工作台", Subtitle: summary, Badges: []wire.Badge{{Text: fmt.Sprintf("%d 项未归属", h.Unassigned), Color: "blue"}}}, item{Type: "stat_grid", Stats: stats}, item{Type: "progress", Label: label, Ratio: &ratio})
	create := v.link("新建工作台项目", "", page{Tab: "new_project"})
	if !compact {
		if h.Warning != "" {
			v.add("提醒", text(h.Warning))
		}
		if len(visible) != 0 {
			v.add("", create)
		}
		v.add("项目总览", v.tab("未归属与建议立项", "queue"), v.tab("冷启动归类预览", "preview"), button("scan", "同步近期会议与妙记", "", false))
		if archived > 0 {
			if v.Tab == "archived" {
				v.add("", v.link("返回活跃项目", "", page{}))
			} else {
				v.add("", v.link(fmt.Sprintf("已归档（%d）", archived), "查看或恢复", page{Tab: "archived"}))
			}
		}
	}
	if len(visible) == 0 {
		detail := fmt.Sprintf("当前有 %d 项开放原生待办。先建工作台项目再归类，或恢复已归档项目。", h.Unassigned)
		v.add("开始使用", item{Type: "empty", Title: "建立你的项目空间", Detail: detail, Icon: "branch", Button: &wire.EmptyButton{Title: create.Title, Action: *create.Action}})
		return
	}
	start, end := 0, min(5, len(visible))
	if !compact {
		start, end = v.rangeOf(len(visible), 60)
	}
	var rows []item
	for _, x := range visible[start:end] {
		row := v.link(x.Name, fmt.Sprintf("近期成果 %d · 等你拍板 %d · 推进中 %d · 例行维护 %d　%s", x.RecentOutcomes, x.NeedsDecision, x.ActiveAgents, x.RoutinesEnabled, x.Goal), page{Project: x.ID})
		row.Value = fmt.Sprintf("%d / %d", x.Done, x.Total)
		row.Badge = &wire.Badge{Text: statusText[x.Status], Color: map[string]string{"active": "blue", "paused": "amber", "archived": "gray"}[x.Status]}
		if x.NeedsDecision > 0 {
			row.Badge = &wire.Badge{Text: fmt.Sprintf("%d 项待拍板", x.NeedsDecision), Color: "amber"}
		}
		rows = append(rows, row)
	}
	v.add("工作台项目", rows...)
}

func (o *op) draw(v *view, slot string) error {
	if v.Tab == "new_project" {
		return o.profileForm(v, project{(&store.State{Projects: map[string]*store.Project{}}).For("")})
	}
	if v.Tab == "preview" {
		ms, rev, e := o.preview()
		if e != nil {
			return e
		}
		v.add("原生待办", text(fmt.Sprintf("当前开放 %d 项", o.openCount())))
		if len(o.profiles) == 0 {
			v.add("开始使用", text("先建工作台项目再归类，或恢复活跃项目。"), v.link("新建工作台项目", "", page{Tab: "new_project"}))
			return nil
		}
		v.Revision = rev
		v.add("冷启动预览", text("仅硬信号唯一时收编；其余进待确认区。已有依赖只做主线编排，绝不创建项目。"))
		start, end := v.rangeOf(len(ms), 60)
		for _, m := range ms[start:end] {
			label := "待确认"
			if m.Hard {
				label = "自动归位"
			}
			v.add(m.Title, text(label+" · "+first(strings.Join(m.Candidates, "、"), "待核实")+" · "+m.Reason))
		}
		v.add("", button("apply", "应用整个预览", "确认按当前快照归类全部开放待办？", false))
		return nil
	}
	if v.Tab == "queue" || v.Tab == "proposal" {
		p := project{Project: o.state.Projects[v.Project]}
		if p.Project == nil {
			return nil
		}
		return o.queue(v, p)
	}
	if v.Project == "" || slot != "board" && slot != "declarative" {
		h, e := o.home(o.summaryCatalog())
		if e != nil {
			return e
		}
		v.home(h, slot == "overview")
		return nil
	}
	p, e := o.profile(v.Project)
	if e != nil {
		return e
	}
	v.Title = clip(p.Name, 100)
	switch v.Tab {
	case "settings":
		return o.profileForm(v, p)
	case "library", "entry", "record":
		return o.library(v, p)
	case "jobs", "job", "runs":
		return o.jobs(v, p)
	case "track":
		name, level := "", ""
		if tr := graph.Track(p.Project, v.Track); tr != nil {
			name, level = tr.Name, tr.Policy
		}
		v.add("主线", field("title", "主线名称", name), policyField(level, true), button("track", "保存主线", "确认主线及自动推进策略？", true))
		return nil
	case "node", "patch", "create", "sessions", "adopt":
		return o.nodePage(v, p)
	}
	if e = o.load(); e != nil {
		return e
	}
	if v.Tab == "" {
		v.add("", item{Type: "header", Title: p.Name, Subtitle: clip(p.Goal, 500), Badges: []wire.Badge{{Text: statusText[p.Status], Color: "blue"}}})
		v.add(
			map[string]string{"green": "绿灯", "yellow": "黄灯", "red": "红灯"}[first(p.Settings.Policy, "yellow")]+" · "+statusText[p.Status]+" · "+first(p.SummaryMode, "工作台项目"),
			text(first(p.Summary, p.Note, p.Goal, "暂无摘要")),
			button("summary", "刷新摘要", "按配置使用 Hub 模型或确定性摘要？", false),
		)
		cat := o.summaryCatalog()
		leaderStat := o.leaderStatus(p, cat)
		if leaderStat.Bound {
			var lItems []item
			stateLbl := first(leaderStat.SessionState, "已绑定")
			if leaderStat.Ended {
				stateLbl = "已结束"
			}
			summaryLine := fmt.Sprintf("%s（%s）", first(leaderStat.Title, leaderStat.ID), stateLbl)
			if leaderStat.Progress != nil && leaderStat.Progress.Reached != "" {
				summaryLine += "\n已达成：" + leaderStat.Progress.Reached
			}
			if leaderStat.DirectPath != "" {
				summaryLine += "\n主管对话直达地址：" + leaderStat.DirectPath
			}
			lItems = append(lItems, text(summaryLine))
			if leaderStat.DirectPath != "" && v.version >= 18 {
				lItems = append(lItems, item{
					Type:  "button",
					Title: "复制主管对话直达地址",
					Action: &wire.Action{
						ID:   v.id(),
						Copy: &wire.CopyAction{Text: leaderStat.DirectPath, Toast: "已复制主管对话地址：" + leaderStat.DirectPath},
					},
				})
			}
			v.add("方向主管", lItems...)
		}
		digest := o.digest(p, o.buildTeamView(p, cat))
		enabled, failing := routineCounts(p)
		v.add("近期成果", text(fmt.Sprintf("等你拍板 %d 项 · 推进中 %d 项 · 例行维护 %d 项（异常 %d）", digest.Metrics["needs_decision"], len(digest.ActiveThreads), enabled, failing)))
		for _, out := range digest.Outcomes[:min(3, len(digest.Outcomes))] {
			v.add(out.Title, text(out.Summary))
		}
		if len(p.LinkedKBProjects) == 1 {
			v.add("", linkedButton("sync", "同步到关联原生项目日志", p.LinkedKBProjects[0]))
		}
		v.add("工作区", v.tab("档案与主管", "settings"), v.tab("项目沉淀", "library"), v.tab("例行维护", "jobs"), v.tab("建议、拍板与回复草稿", "queue"))
		v.add("编排", v.tab("新增主线", "track"), v.tab("新建节点", "create"), v.tab("收编原生待办", "adopt"))
	}
	if o.closedLimited && (v.page.Filter == "全部" || v.page.Filter == "已完成") {
		o.includeParents(p.ID)
		v.add("", text("历史已关闭待办仅显示已加载部分，完整记录请查看原生待办。"))
	}
	return o.diagrams(v, p)
}

func (o *op) diagrams(v *view, p project) error {
	var filters []item
	for _, f := range []string{"开放", "进行中", "等你拍板", "已阻塞", "已完成", "全部"} {
		to := v.page
		to.Filter = f
		to.Offset = 0
		filters = append(filters, v.link(f, "", to))
	}
	v.add("筛选 · "+first(v.page.Filter, "开放"), filters...)
	tracks := slices.Clone(p.Tracks)
	if v.Tab == "pool" {
		tracks = []store.Track{{Name: "零散单点"}}
	} else if v.Track != "" {
		tracks = slices.DeleteFunc(tracks, func(t store.Track) bool { return t.ID != v.Track })
	} else {
		tracks = append(tracks, store.Track{Name: "零散单点"})
	}
	budget := 172
	start, end := 0, len(tracks)
	if v.Tab != "list" && v.Tab != "pool" {
		start, end = v.rangeOf(len(tracks), 18)
	}
	for _, tr := range tracks[start:end] {
		var items []item
		var nodes []wire.GraphNode
		var edges []wire.GraphEdge
		shown := map[string]bool{}
		var list []item
		if tr.ID != "" {
			items = append(items, v.link("主线详情", first(tr.Policy, "跟随项目"), page{Project: p.ID, Tab: "diagram", Track: tr.ID}), v.link("编辑主线", "", page{Project: p.ID, Tab: "track", Track: tr.ID}), v.link("添加起点", "", page{Project: p.ID, Tab: "create", Track: tr.ID}))
		}
		for _, t := range o.ts {
			if o.state.NodeProject[t.ID] != p.ID || p.Membership[t.ID] != tr.ID {
				continue
			}
			state := graph.State(t)
			for _, q := range p.Pending {
				if q.Status == "pending" && q.Node == t.ID && q.Kind == "red" && state != "已完成" {
					state = "等你拍板"
				}
			}
			if v.page.Filter == "" || v.page.Filter == "开放" {
				if state == "已完成" {
					continue
				}
			} else if v.page.Filter != "全部" && v.page.Filter != state {
				continue
			}
			tone := map[string]string{"已完成": "positive", "已阻塞": "danger", "等你拍板": "caution"}[state]
			sub := state + " " + t.DueDate
			to := page{Project: p.ID, Tab: "node", Node: t.ID}
			shown[t.ID] = true
			nodes = append(nodes, wire.GraphNode{ID: t.ID, Title: clip(t.Title, 160), Subtitle: sub, Tone: tone, Detail: clip(t.Notes, 500), Action: ext.Open(v.id(), "declarative", to, "节点详情")})
			list = append(list, v.link(t.Title, sub+" · 前驱 "+strings.Join(t.After, ","), to))
		}
		for _, t := range o.ts {
			if shown[t.ID] {
				for _, from := range t.After {
					if shown[from] {
						edges = append(edges, wire.GraphEdge{From: from, To: t.ID})
					}
				}
			}
		}
		if len(nodes) == 0 {
			items = append(items, text("当前筛选下暂无节点"))
		} else if len(nodes) > budget && v.Track == "" && v.Tab != "pool" {
			items = append(items, v.link(fmt.Sprintf("展开 %d 个节点", len(nodes)), "", page{Project: p.ID, Track: tr.ID, Tab: map[bool]string{true: "pool", false: "diagram"}[tr.ID == ""], Filter: v.page.Filter}))
		} else if tr.ID != "" && v.version >= 10 && len(nodes) <= budget && len(edges) <= 600 && v.Tab != "list" {
			chart := item{Type: "graph", Key: tr.ID, Nodes: nodes, Edges: edges, Layout: "layered", Direction: "down"}
			if wire.CheckGraph(&chart) == nil {
				items = append(items, chart, v.link("查看节点列表", "", page{Project: p.ID, Tab: "list", Track: tr.ID, Filter: v.page.Filter}))
				budget -= len(nodes)
			} else {
				items = append(items, text("依赖图有冲突，改用列表"))
				items = append(items, v.link("逐页浏览", "", page{Project: p.ID, Tab: "list", Track: tr.ID, Filter: v.page.Filter}))
			}
		} else {
			a, b := 0, min(65, len(list))
			if v.Tab == "list" || v.Tab == "pool" {
				a, b = v.rangeOf(len(list), 65)
			} else if b < len(list) {
				tab := "list"
				if tr.ID == "" {
					tab = "pool"
				}
				items = append(items, v.link("查看全部节点", "", page{Project: p.ID, Tab: tab, Track: tr.ID, Filter: v.page.Filter}))
			}
			items = append(items, list[a:b]...)
			budget -= b - a
		}
		v.add(tr.Name, items...)
	}
	return nil
}

var statusText = map[string]string{"active": "活跃", "paused": "暂停", "archived": "已归档"}

func linkedButton(cmd, title, id string) item {
	b := button(cmd, title, "确认"+title+"？目标："+id, false)
	b.Action.Values = map[string]string{"linked": id}
	return b
}
func (o *op) machineChoice(cat Catalog, label, val string, allowAuto bool) item {
	if len(cat.Machines) == 0 {
		return field("machine", label, val)
	}
	pairs := []string{"-", "沿用默认"}
	if allowAuto {
		pairs = append(pairs, "auto", "自动按负载选在线机器")
	}
	found := val == "" || val == "auto"
	for _, m := range cat.Machines {
		tag := "离线"
		if m.Online {
			tag = fmt.Sprintf("在线 · %d 在跑", m.ActiveSessions)
		}
		pairs = append(pairs, m.ID, fmt.Sprintf("%s (%s)", m.Name, tag))
		if m.ID == val {
			found = true
		}
	}
	if !found {
		pairs = append(pairs, val, val+" (已保存)")
	}
	return choose("machine", label, first(val, "-"), pairs...)
}

func (o *op) launcherChoice(cat Catalog, label, val string) item {
	if len(cat.Launchers) == 0 {
		return field("launcher", label, val)
	}
	pairs := []string{"-", "沿用默认"}
	found := val == ""
	for _, l := range cat.Launchers {
		title := first(l.DisplayName, l.Name)
		if l.Model != "" {
			title += " · " + l.Model
		}
		pairs = append(pairs, l.Name, title)
		if l.Name == val {
			found = true
		}
	}
	if !found {
		pairs = append(pairs, val, val+" (已保存)")
	}
	return choose("launcher", label, first(val, "-"), pairs...)
}

func (o *op) leaderChoice(cat Catalog, p project, label, val string) item {
	pairs := []string{"-", "不绑定方向主管"}
	found := val == ""
	for _, l := range cat.Leaders {
		if l.Project == "" || slices.Contains(p.LinkedKBProjects, l.Project) {
			pairs = append(pairs, l.ID, l.Title)
			if l.ID == val {
				found = true
			}
		}
	}
	if len(pairs) == 2 && val == "" {
		return field("leader", label, val)
	}
	if !found {
		pairs = append(pairs, val, val+" (已保存)")
	}
	return choose("leader", label, first(val, "-"), pairs...)
}

func (o *op) profileForm(v *view, p project) error {
	s := p.Settings
	cat := o.catalog()
	join := func(a []string) string { return strings.Join(a, "\n") }
	cmd, title := "settings", "保存档案"
	if p.ID == "" {
		cmd, title = "project_create", "新建工作台项目"
	} else {
		v.Revision = store.Hash(p.Profile, p.Settings)
		v.add("工作台项目", text("项目 ID："+p.ID))
	}
	for _, field := range []string{join(p.LinkedKBProjects), formatRefs(p.ExternalRefs), join(p.Aliases), join(p.Keywords), p.Note, p.Goal, join(p.Dirs), join(p.People), join(p.Chats), s.Redlines, join(s.Repos), join(s.Contacts)} {
		if len([]rune(field)) > 2000 {
			v.add("档案超出表单上限", text("为避免截断覆盖，请通过助手分字段精简。"))
			return nil
		}
	}
	v.add(
		"工作台档案 · 列表每行一项",
		field("name", "项目名称", p.Name), choose("status", "项目状态", p.Status, "active", "活跃（恢复）", "paused", "暂停", "archived", "归档"),
		multi("aliases", "别名", join(p.Aliases)), multi("keywords", "关键词", join(p.Keywords)),
		multi("linked_kb_projects", "关联原生项目 ID（可选）", join(p.LinkedKBProjects)),
		multi("external_refs", "外部引用：类型|ID|网址|标签（可选）", formatRefs(p.ExternalRefs)),
		multi("note", "背景", p.Note),
		multi("goal", "目标", p.Goal),
		multi("dirs", "代码目录（机器:路径）", join(p.Dirs)),
		multi("people", "关联人员 ID", join(p.People)),
		multi("chats", "飞书群的原生 KB 会话 ID", join(p.Chats)),
	)
	v.add(
		"执行边界",
		multi("redlines", "口径红线", s.Redlines),
		yes("locked", "锁定目标和红线", s.Locked),
		multi("repos", "仓库地址", join(s.Repos)),
		multi("contacts", "可接活的群成员归档显示名（精确匹配）", join(s.Contacts)),
		o.machineChoice(cat, "默认机器", s.Machine, true),
		o.launcherChoice(cat, "启动器", s.Launcher),
		o.leaderChoice(cat, p, "方向主管", s.Leader),
		policyField(s.Policy, false),
		yes("autonomous", "启用自治督办与符合条件的自动启动", s.Autonomous),
		button(cmd, title, "保存本地档案、状态和执行授权？不会修改原生项目。", true),
	)
	return nil
}

func recordLink(v *view, r *store.Record) item {
	return v.link(r.Title, r.Status+" · "+r.RecordedAt.Format(time.DateOnly)+" · "+clip(r.Content, 100), page{Project: v.Project, Tab: "entry", ID: r.ID})
}

func (o *op) library(v *view, p project) error {
	switch v.Tab {
	case "record":
		v.add(
			"记录材料",
			choose("column", "栏目", "facts", "decisions", names["decisions"], "metrics", names["metrics"], "facts", names["facts"], "pinned", names["pinned"], "explainers", names["explainers"]),
			field("title", "主题", ""),
			multi("content", "内容或链接", ""),
			field("source_ref", "来源锚点", ""),
			field("replace", "替代旧条目 ID（可选）", ""),
			yes("inject", "注入新 Agent", true),
			button("record", "保存沉淀", "确认写入或替代？", true),
		)
	case "entry":
		r := findRecord(p, v.ID)
		if r == nil {
			return errors.New("未找到条目")
		}
		v.add(r.Title, text(r.Content), text(r.SourceType+" · "+r.SourceRef), text(r.ID+" · "+r.Status+" · 注入："+strconv.FormatBool(r.Inject)))
		if n := findRecord(p, r.SupersededBy); n != nil {
			v.add("新版", recordLink(v, n))
		}
		if r.Column == "stage" && r.Status == "active" {
			v.add("升格", field("replace", "替代常驻材料 ID（可空）", ""), button("promote", "升为项目常驻", "确认升格并按指定 ID 替代？", true))
		}
	default:
		v.add("", v.tab("新增或替代条目", "record"))
		if len(p.LinkedKBProjects) == 1 {
			v.add("", linkedButton("import", "导入关联项目日志为不注入的事实", p.LinkedKBProjects[0]))
		}
		var all []*store.Record
		for _, r := range p.Records {
			if r.Node == "" {
				all = append(all, r)
			}
		}
		slices.Reverse(all)
		a, b := v.rangeOf(len(all), 70)
		for _, col := range columns {
			var rows []item
			for _, r := range all[a:b] {
				if r.Column == col {
					rows = append(rows, recordLink(v, r))
				}
			}
			if len(rows) == 0 {
				rows = []item{text("本页暂无记录")}
			}
			v.add(names[col], rows...)
		}
	}
	return nil
}
