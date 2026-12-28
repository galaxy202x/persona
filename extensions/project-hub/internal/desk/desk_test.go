package desk

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func TestKBProfileAndSummary(t *testing.T) {
	d, f := setup(t)
	a := args{"note": "样本背景", "dirs": "lab:/sample/a", "goal": "测试目标", "leader": "lead", "chats": "room", "machine": "lab", "policy": "yellow", "locked": "true", "redlines": "仅使用样本"}
	do(t, d, "settings", a)
	if len(f.updates) != 0 || d.state.For("a").Note != "样本背景" {
		t.Fatal(f.updates)
	}
	a["goal"] = "擅自改动"
	fail(t, d, "settings", a)
	if len(f.updates) != 0 {
		t.Fatal("锁定失效")
	}
	for _, col := range columns {
		do(t, d, "record", args{"column": col, "title": col, "content": "有效内容"})
	}
	do(t, d, "summary", nil)
	p := d.state.For("a")
	if !strings.Contains(p.Summary, "有效内容") || p.SummaryMode != "结构化" {
		t.Fatal(p.Summary)
	}
	f.model = func(wire.ModelCompleteParams) string { return "模型摘要" }
	do(t, d, "sync", nil)
	do(t, d, "sync", nil)
	if len(f.updates) != 1 || f.updates[0].Log != "模型摘要" {
		t.Fatal(f.updates)
	}
}

func TestGraphAgentAndMaterial(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "准备样本"})
	p := d.state.For("a")
	if len(p.Tracks) != 0 {
		t.Fatal("单点被提前编入主线")
	}
	next := do(t, d, "create", args{"title": "测试验证", "after": root})
	p = d.state.For("a")
	if len(p.Tracks) != 1 || p.Membership[root] != p.Membership[next] || p.Tracks[0].PromotedFrom != root {
		t.Fatal("自动升格失败")
	}
	fail(t, d, "patch", args{"node": root, "after": next})
	if len(f.list[0].After) != 0 {
		t.Fatal("成环")
	}
	do(t, d, "patch", args{"node": next, "title": "测试验证样本", "due": "2026-08-12"})
	if f.list[1].DueDate == "" {
		t.Fatal("截止日未更新")
	}
	fail(t, d, "launch", args{"node": next})
	do(t, d, "done", args{"node": root})
	f.list[0].DoneReason = "样本已签收"
	f.list[0].PRURL = "https://example.org/change"
	event(t, d, "todo.decision", wire.TodoDecisionEvent{ID: root, Decision: wire.TodoEventDecision{ID: "d1", Question: "口径", Choice: "按天汇总"}})
	old := do(t, d, "record", args{"column": "pinned", "title": "方案", "content": "淘汰文档"})
	stage := do(t, d, "record", args{"column": "stage", "node": root, "title": "方案", "content": "新文档"})
	latest := do(t, d, "promote", args{"record": stage, "replace": old})
	p = d.state.For("a")
	if p.Records[0].SupersededBy != latest || p.Records[0].Inject {
		t.Fatal("替代链错误")
	}
	fail(t, d, "record", args{"column": "pinned", "title": "方案", "content": "错误替代", "replace": old})
	fail(t, d, "record", args{"column": "facts", "title": "方案", "content": "错误替代", "replace": latest})
	do(t, d, "record", args{"column": "facts", "title": "限制", "content": "不要采集外部数据"})
	do(t, d, "record", args{"column": "stage", "node": root, "title": "草图", "content": "未定稿"})
	sid := do(t, d, "launch", args{"node": next})
	prompt := f.starts[0].Prompt
	for _, text := range []string{"新文档", "按天汇总", "不要采集外部数据", "样本已签收", "https://example.org/change", "测试目标"} {
		if !strings.Contains(prompt, text) {
			t.Errorf("未注入 %s", text)
		}
	}
	if strings.Contains(prompt, "淘汰文档") || strings.Contains(prompt, "未定稿") {
		t.Error("注入过期材料")
	}
	do(t, d, "attach", args{"node": next, "machine": "lab", "session": "existing"})
	do(t, d, "detach", args{"node": next, "machine": "lab", "session": "existing"})
	if count(f.calls, "POST sessions/lab/session1/interrupt") != 0 {
		t.Fatal("默认中断")
	}
	do(t, d, "interrupt", args{"node": next, "machine": "lab", "session": sid})
	p = d.state.For("a")
	if len(p.Bindings) != 4 || count(f.calls, "POST sessions/lab/session1/interrupt") != 1 {
		t.Fatal(p.Bindings)
	}
	do(t, d, "remove", args{"node": root})
	if f.list[0].Project != "" || len(f.list[1].After) != 0 || len(f.list) != 2 {
		t.Fatal(f.list)
	}
	do(t, d, "done", args{"node": next})
	if f.list[1].DoneAt == nil {
		t.Fatal("未归档")
	}
	do(t, d, "reopen", args{"node": next})
	if f.list[1].DoneAt != nil {
		t.Fatal("重开失败")
	}
}

func TestPartialFailuresAndRestart(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "起点"})
	f.deny = "PATCH todos/node2"
	fail(t, d, "create", args{"title": "测试验证", "after": root})
	p := d.state.For("a")
	if len(p.Pending) != 1 || len(p.Tracks) != 0 {
		t.Fatal(p.Pending)
	}
	f.deny = ""
	do(t, d, "approve", args{"proposal": p.Pending[0].ID})
	if len(f.list) != 2 || len(f.list[1].After) != 1 {
		t.Fatal("依赖修复失败")
	}
	f.deny = "PUT todos/node1/agents/lab/session1"
	fail(t, d, "launch", args{"node": root})
	s, e := store.Load(d.dir)
	must(t, e)
	d.state = s
	f.deny = ""
	do(t, d, "approve", args{"proposal": s.For("a").Pending[1].ID})
	if len(f.starts) != 1 || len(f.list[0].Agents) != 1 {
		t.Fatal("重复启动")
	}
	f.partial = true
	fail(t, d, "remove", args{"node": root})
}

func TestColdStartPreviewAndApply(t *testing.T) {
	d, f := setup(t)
	f.list = []ext.Todo{{ID: "x", Title: "星云", Thread: &wire.TodoEventThread{ChatID: "room"}}, {ID: "y", Title: "星云待办"}, {ID: "z", Title: "未定"}}
	var rev string
	must(t, d.with(t.Context(), false, func(o *op) error {
		m, hash, e := o.preview()
		rev = hash
		if len(m) != 3 || !m[0].Hard || m[0].Project != "a" || m[1].Hard {
			t.Fatal(m)
		}
		return e
	}))
	if f.list[0].Project != "" || len(f.updates) > 0 {
		t.Fatal("预览写入")
	}
	if d.with(t.Context(), true, func(o *op) error { return o.classify("stale", "") }) == nil {
		t.Fatal("过期快照生效")
	}
	must(t, d.with(t.Context(), true, func(o *op) error { return o.classify(rev, "") }))
	// 0.7.0 simplification: auto-adopt unique hard signal (x) into project a; stop injecting classify noise approvals into Pending for weak or unsignaled todos.
	if d.state.NodeProject["x"] != "a" || f.list[0].Project != "" || f.list[1].Project != "" || len(d.state.For("b").Pending) != 0 || len(d.state.For("").Pending) != 0 || len(f.updates) > 0 {
		t.Fatal(f.list, d.state.For("b").Pending, d.state.For("").Pending)
	}
}

func TestAdvanceAndGates(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "起点"})
	for _, title := range []string{"只读查数", "讨论范围", "测试验证并发送邮件"} {
		do(t, d, "create", args{"title": title, "after": root})
	}
	do(t, d, "done", args{"node": root})
	for range 2 {
		event(t, d, "todo.changed", wire.TodoChangedEvent{ID: root, Done: true})
	}
	p := d.state.For("a")
	if len(f.starts) != 1 || f.starts[0].Mode != "plan" || len(p.Pending) != 2 {
		t.Fatal(f.starts, p.Pending)
	}
	for _, q := range p.Pending {
		if q.Kind == "red" {
			fail(t, d, "approve", args{"proposal": q.ID})
		}
	}
	fail(t, d, "launch", args{"node": "node4", "mode": "default"})
	do(t, d, "done", args{"node": "node2"})
	beforePending := len(d.state.For("a").Pending)
	event(t, d, "todo.changed", wire.TodoChangedEvent{ID: "node2", Done: true})
	p = d.state.For("a")
	// 0.7.0 simplification: completing a task with no downstream no longer generates synthetic next dashed-suggestion approvals.
	if len(p.Pending) != beforePending {
		t.Fatalf("不应生成 next 虚线建议，实际 %+v", p.Pending)
	}
	n := count(f.calls, "POST notify")
	for i := range 4 {
		kind := "stuck"
		if i == 0 {
			kind = "progress"
		}
		event(t, d, "leader.report", wire.LeaderReportEvent{Leader: "lead", ID: fmt.Sprint(i), Text: "处理中", Kind: kind})
		if i < 3 && count(f.calls, "POST notify") != n {
			t.Fatal("非闸门进展产生推送")
		}
	}
	if count(f.calls, "POST notify") != n+1 {
		t.Fatal("缺少卡死提醒")
	}
	if len(d.state.For("a").Pending) != beforePending {
		t.Fatalf("leader.report 不应向 Pending 塞入 check 假审批，实际 %+v", d.state.For("a").Pending)
	}
}

func TestMeetingDistribution(t *testing.T) {
	d, f := setup(t)
	addPastProjects(d, f)
	f.closedLimited = true
	_ = do(t, d, "create", args{"title": "验证样本"})
	f.entries["events"] = []wire.KBEntry{{ID: "cal", Kind: "events", Name: "方舟、星云周会", Updated: f.now.Add(-2 * time.Hour)}}
	f.kb["events/cal"] = wire.KBDetail{Meta: json.RawMessage(`{}`)}
	f.entries["recordings"] = []wire.KBEntry{{ID: "rec", Kind: "recordings", Name: "周会录音", Updated: f.now.Add(-time.Hour)}}
	minutes := wire.KBRecordingMinutes{Points: []wire.KBMinutesPoint{{Text: "方舟指标：90%"}, {Text: "验证样本评审反馈：补充场景"}, {Text: "星云指标：80%"}}, Decisions: []wire.KBMinutesPoint{{Text: "星云决定：离线验证"}}, Actions: []wire.KBMinutesAction{{Who: "测试本人", What: "只读查数方舟"}, {Who: "测试本人", What: "方舟发送邮件"}, {Who: "其他角色", What: "测试验证星云"}}}
	f.kb["recordings/rec"] = wire.KBDetail{Meta: json.RawMessage(`{"meeting":{"kind":"events","id":"cal"}}`), Minutes: json.RawMessage(toJSON(minutes))}
	run := func() { must(t, d.with(t.Context(), true, func(o *op) error { return o.scan() })) }
	run()
	run()
	a, b := d.state.For("a"), d.state.For("b")
	// 0.9.0 distillation rule: collapse each meeting assigned to a project into 1 structured meeting-highlights card (no fragmented items; red-light actions still intercepted).
	if len(a.Records) != 1 || !strings.Contains(a.Records[0].Content, "方舟指标：90%") || !strings.Contains(a.Records[0].Content, "验证样本评审反馈") ||
		!strings.Contains(a.Records[0].SourceRef, "events/cal") ||
		len(b.Records) != 1 || b.Records[0].Column != "decisions" || !strings.Contains(b.Records[0].Content, "星云决定：离线验证") ||
		len(a.Pending) != 1 || a.Pending[0].Kind != "red" || len(f.list) != 2 || len(f.starts) != 0 {
		t.Fatalf("%s %s %v", toJSON(a), toJSON(b), f.list)
	}
	// After a meeting body updates: a list revision change triggers a rescan that replaces the old card automatically (old card superseded, no noisy approval, no duplicate todos).
	minutes.Points[0].Text = "方舟指标：95%"
	x := f.kb["recordings/rec"]
	x.Minutes = json.RawMessage(toJSON(minutes))
	f.kb["recordings/rec"] = x
	f.entries["recordings"][0].MinutesVersion++
	run()
	a = d.state.For("a")
	if len(a.Records) != 2 || a.Records[0].Status != "superseded" || a.Records[1].Status != "active" ||
		!strings.Contains(a.Records[1].Content, "方舟指标：95%") || len(a.Pending) != 1 || len(f.list) != 2 {
		t.Fatalf("正文更新未平滑替代新版卡片：%s", toJSON(a))
	}
}

func TestLarkNoSend(t *testing.T) {
	d, f := setup(t)
	addPastProjects(d, f)
	f.closedLimited = true
	for i, line := range []string{"协作方: 事实同步", "协作方: 请只读查数", "协作方: 新需求改方向", "未知: 请只读查数", "我: 请只读查数", "协作方: 请发送邮件"} {
		f.messages = append(f.messages, wire.KBDayMessage{N: i + 1, Text: "10:28 " + line})
	}
	for range 2 {
		event(t, d, "lark.messages", args{})
	}
	p := d.state.For("a")
	if len(p.Records) != 1 || len(p.Pending) != 3 || len(f.starts) != 1 || len(f.list) != 1 {
		t.Fatalf("%s %v", toJSON(p), f.starts)
	}
	event(t, d, "agent.finished", args{"machine_id": "lab", "session_id": "session1", "summary": "共三条"})
	p = d.state.For("a")
	q := p.Pending[0]
	if q.Kind != "draft" || !strings.Contains(q.Text, "共三条") {
		t.Fatal(q)
	}
	do(t, d, "approve", args{"proposal": q.ID})
	if d.state.For("a").Pending[0].Status != "confirmed" {
		t.Fatal(q)
	}
	fail(t, d, "approve", args{"proposal": q.ID})
}

func TestSideJobs(t *testing.T) {
	d, f := setup(t)
	id := do(t, d, "job", args{"kind": "agent", "title": "样本", "task": "只读检查构建", "rule": "*/5 * * * *"})
	do(t, d, "toggle", args{"job": id})
	pulse := func(key string) {
		must(t, d.Schedule(t.Context(), wire.ScheduleRunParams{Contribution: "pulse", Run: key}))
	}
	f.now = f.now.Add(5 * time.Minute)
	pulse("first")
	if len(f.starts) != 0 {
		t.Fatal("暂停无效")
	}
	do(t, d, "toggle", args{"job": id})
	f.now = f.now.Add(5 * time.Minute)
	pulse("second")
	pulse("second")
	p := d.state.For("a")
	if len(f.starts) != 1 || len(p.Runs) != 1 {
		t.Fatal(p.Runs)
	}
	f.now = f.now.Add(time.Second)
	event(t, d, "agent.finished", args{"machine_id": "lab", "session_id": "session1", "summary": "报警：超时"})
	p = d.state.For("a")
	if len(f.list) != 1 || p.Runs[0].Millis != 1000 || p.Runs[0].State != "异常" {
		t.Fatal(p.Runs[0])
	}
	do(t, d, "job", args{"job": id, "kind": "summary", "title": "汇总", "rule": "1h", "alert": "进展"})
	p = d.state.For("a")
	p.Settings.Policy = "yellow"
	do(t, d, "run", args{"job": id})
	p = d.state.For("a")
	if len(p.Pending) != 1 || p.Pending[0].Kind != "alarm" {
		t.Fatal("缺少黄灯建议")
	}
	do(t, d, "delete", args{"job": id})
	p = d.state.For("a")
	if len(p.Jobs) != 0 || len(p.Runs) != 2 {
		t.Fatal("删除配置误删历史")
	}
	fail(t, d, "job", args{"kind": "agent", "title": "危险", "task": "只读检查并上线", "rule": "5m"})
}

func TestViews(t *testing.T) {
	d, f := setup(t)
	root := do(t, d, "create", args{"title": "起点"})
	do(t, d, "create", args{"title": "汇合", "after": root})
	tr := do(t, d, "track", args{"title": "第二条主线"})
	do(t, d, "create", args{"title": "独立起点", "track": tr})
	do(t, d, "create", args{"title": "单点"})
	f.list = append(f.list, ext.Todo{ID: "loose", Title: "开放"})
	do(t, d, "launch", args{"node": root})
	entry := do(t, d, "record", args{"node": root, "title": "材料", "column": "stage", "content": "正文"})
	job := do(t, d, "job", args{"kind": "summary", "title": "巡检", "rule": "30m"})
	do(t, d, "run", args{"job": job})
	p := d.state.For("a")
	p.Pending = append(p.Pending, &store.Proposal{ID: "q", Kind: "draft", Status: "pending", Title: "建议", Text: "草稿"})
	for _, tab := range []string{"", "settings", "library", "entry", "record", "node", "patch", "create", "sessions", "track", "adopt", "jobs", "job", "runs", "preview", "queue", "proposal", "diagram"} {
		t.Run(first(tab, "board"), func(t *testing.T) {
			pg := page{Project: "a", Tab: tab}
			switch tab {
			case "node", "patch", "sessions":
				pg.Node = root
			case "job":
				pg.ID = job
			case "proposal":
				pg.ID = "q"
			case "entry":
				pg.ID = entry
			case "diagram":
				pg.Track = tr
			}
			v, e := d.Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "board", State: ext.EncodeState(pg), UIVersion: 18}})
			must(t, e)
			raw := []byte(toJSON(v))
			if strings.Contains(string(raw), "暂时无法加载") {
				t.Fatal(string(raw))
			}
			must(t, exttest.CheckView(raw, false))
			ids := []string{}
			graphs := 0
			for _, s := range v.Sections {
				for _, x := range s.Items {
					if x.Type == "graph" {
						graphs++
						if x.Layout != "layered" {
							t.Fatal(x.Layout)
						}
					}
					if x.Action != nil {
						if slices.Contains(ids, x.Action.ID) {
							t.Fatal("重复动作 ID", x.Action.ID)
						}
						ids = append(ids, x.Action.ID)
					}
				}
			}
			if tab == "" && graphs != 2 {
				t.Fatal(graphs, string(raw))
			}
		})
	}
}

func TestConcurrentReplays(t *testing.T) {
	d, f := setup(t)
	raw := []byte(`{"contribution":"projecthub_record","request_id":"retry","args":{"project":"a","title":"测试验证","column":"facts","content":"并发"}}`)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := d.Tool(t.Context(), "do", raw); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if len(f.list) != 0 || len(d.state.For("a").Records) != 1 {
		t.Fatal("并发回放")
	}
}
