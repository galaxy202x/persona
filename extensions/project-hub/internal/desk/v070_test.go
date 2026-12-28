package desk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func TestV070CausalTopologyZeroCoordinatorAndNoFakeEdges(t *testing.T) {
	d, f := setup(t)
	f.machines = []hub.Machine{
		{ID: "gpu-1", Name: "GPU-1", Online: true},
	}
	f.leaders = []ext.Leader{
		{ID: "lead-1", Title: "方向总控主管", Project: "a", MachineID: "gpu-1", SessionID: "sess-lead"},
	}
	p := d.state.For("a")
	p.Dirs = []string{"gpu-1:/repo/proj"}
	p.Settings.Leader = "lead-1"
	p.Settings.LeaderMachine = "gpu-1"
	p.Settings.LeaderSession = "sess-lead"

	doneAt := f.now.Add(-30 * time.Minute)
	t1 := f.now.Add(-4 * time.Hour)
	t2 := f.now.Add(-2 * time.Hour)
	t3 := f.now.Add(-15 * time.Minute)
	t4 := f.now.Add(-5 * time.Minute)

	// Cover all real causal and status relations:
	// - td-done (completed, with session s-done) -> td-unlocked (no session, After: [td-done], should materialize a read-only planned node)
	// - td-active (in progress, with two sessions s-run-1 -> s-run-2 continuing the same task) -> td-waiting (no session, After: [td-active], should generate a waiting_dep node)
	// - td-parent (in progress, with session s-parent) -> td-child (no session, PartOf: td-parent, should generate a read-only node + part_of edge)
	// - td-split (with session s-split, SplitFrom: td-done -> derive edge)
	// - td-orphan (no session and no causal edges -> must never enter the canvas)
	f.list = []ext.Todo{
		{
			ID: "td-done", Title: "上游实证评测", DirectionID: "lead-1", DoneAt: &doneAt, DoneReason: "实证通过",
			Agents: []ext.TodoAgent{{MachineID: "gpu-1", SessionID: "s-done"}},
		},
		{
			ID: "td-unlocked", Title: "下游放量灰度", DirectionID: "lead-1", After: []string{"td-done"},
			UpdatedAt: t4,
		},
		{
			ID: "td-active", Title: "核心接口重构", DirectionID: "lead-1",
			Agents: []ext.TodoAgent{{MachineID: "gpu-1", SessionID: "s-run-1"}, {MachineID: "gpu-1", SessionID: "s-run-2"}},
		},
		{
			ID: "td-waiting", Title: "端到端回归验收", DirectionID: "lead-1", After: []string{"td-active"},
			UpdatedAt: t4,
		},
		{
			ID: "td-parent", Title: "存储层升级母任务", DirectionID: "lead-1",
			Agents: []ext.TodoAgent{{MachineID: "gpu-1", SessionID: "s-parent"}},
		},
		{
			ID: "td-child", Title: "索引迁移子任务", DirectionID: "lead-1", PartOf: "td-parent",
			UpdatedAt: t4,
		},
		{
			ID: "td-split", Title: "拆分出的专项优化", DirectionID: "lead-1", SplitFrom: "td-done",
			Agents: []ext.TodoAgent{{MachineID: "gpu-1", SessionID: "s-split"}},
		},
		{
			ID: "td-orphan", Title: "孤立无因果纯待办", DirectionID: "lead-1",
		},
	}

	// Also add two completely independent parallel sessions s-indep-1 / s-indep-2 on the same machine and directory 2 hours apart to verify no false same-directory continuation edge is generated.
	f.sessions = []hub.Session{
		{Machine: "gpu-1", ID: "sess-lead", Title: "方向总控主管", State: "working", Cwd: "/repo/proj", Updated: t4.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-done", Title: "上游实证评测会话", State: "idle", Cwd: "/repo/proj", Updated: t1.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-run-1", Title: "接口重构首轮", State: "idle", Cwd: "/repo/proj", Updated: t2.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-run-2", Title: "接口重构续接", State: "working", Cwd: "/repo/proj", Updated: t4.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-parent", Title: "存储层升级执行", State: "working", Cwd: "/repo/proj", Updated: t3.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-split", Title: "拆分专项优化", State: "working", Cwd: "/repo/proj", Updated: t4.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-rev", Title: "独立互查复核", State: "unread", Cwd: "/repo/proj", Updated: t4.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-indep-1", Title: "独立并行任务甲", State: "idle", Cwd: "/repo/proj", Updated: t1.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-indep-2", Title: "独立并行任务乙", State: "working", Cwd: "/repo/proj", Updated: t3.Format(time.RFC3339)},
	}
	p.Agents = map[string]*store.AgentMeta{
		"gpu-1/s-rev":     {Key: "gpu-1/s-rev", Machine: "gpu-1", Session: "s-rev", Role: "reviewer", ReviewOf: "gpu-1/s-run-2", ReviewVerdict: "passed", CreatedAt: t4, UpdatedAt: t4},
		"gpu-1/s-indep-1": {Key: "gpu-1/s-indep-1", Machine: "gpu-1", Session: "s-indep-1", Role: "worker", Topic: "同主题并行", CreatedAt: t1, UpdatedAt: t1},
		"gpu-1/s-indep-2": {Key: "gpu-1/s-indep-2", Machine: "gpu-1", Session: "s-indep-2", Role: "worker", Topic: "同主题并行", ParentKey: "gpu-1/sess-lead", CreatedAt: t3, UpdatedAt: t3},
	}
	// Even if legacy data still has a relay edge originating from a lead, 0.7.0 must filter it out from the graph edge set while preserving explicit task-to-task relays.
	p.Relays = []store.RelayEdge{
		{ID: "rel-bad", From: "gpu-1/sess-lead", To: "gpu-1/s-indep-1", Kind: "relay", Status: "armed", CreatedAt: t1},
		{ID: "rel-good", From: "gpu-1/s-parent", To: "gpu-1/s-split", Kind: "relay", Status: "fired", CreatedAt: t3},
	}

	raw := queryJSON(t, d, "workspace", args{"project": "a"})
	var ws struct {
		Team TeamView `json:"team"`
	}
	must(t, json.Unmarshal([]byte(raw), &ws))

	// 1. Place the direction lead exclusively in Team.Coordinator, never in Team.Agents.
	if ws.Team.Coordinator == nil || ws.Team.Coordinator.Key != "gpu-1/sess-lead" {
		t.Fatalf("期望方向主管在 Team.Coordinator，实际 %+v", ws.Team.Coordinator)
	}
	byKey := map[string]TeamAgentNode{}
	for _, n := range ws.Team.Agents {
		byKey[n.Key] = n
		if n.Key == "gpu-1/sess-lead" || n.Role == "coordinator" {
			t.Fatalf("方向主管不应进入画布节点集合：%s", n.Key)
		}
		if n.Key == "todo/td-orphan" {
			t.Fatalf("孤立无因果待办不应进入画布：%s", n.Key)
		}
	}

	// 2. Verify that the 3 unstarted todos with causal links auto-generate read-only nodes with accurate statuses.
	waitNode, ok := byKey["todo/td-waiting"]
	if !ok || !waitNode.ReadOnly || waitNode.Role != "todo_wait" || waitNode.State != "waiting_dep" || len(waitNode.BlockedBy) != 1 {
		t.Fatalf("等待前置下游待办节点不符：%+v", waitNode)
	}
	unlockNode, ok := byKey["todo/td-unlocked"]
	if !ok || !unlockNode.ReadOnly || unlockNode.Role != "todo_wait" || unlockNode.State != "planned" || len(unlockNode.BlockedBy) != 0 {
		t.Fatalf("前置已完成的下游待办应为 planned（已解锁）：%+v", unlockNode)
	}
	childNode, ok := byKey["todo/td-child"]
	if !ok || !childNode.ReadOnly || childNode.Role != "todo_wait" {
		t.Fatalf("PartOf 子待办只读节点缺失：%+v", childNode)
	}

	// 3. Verify zero lead edges, zero dispatch/queue synthetic edges, and zero false same-directory time-gap edges.
	hasEdge := func(from, to, kind, status string) bool {
		return slices.ContainsFunc(ws.Team.Edges, func(e TeamEdge) bool {
			return e.From == from && e.To == to && e.Kind == kind && (status == "" || e.Status == status)
		})
	}
	for _, e := range ws.Team.Edges {
		if e.From == "gpu-1/sess-lead" || e.To == "gpu-1/sess-lead" {
			t.Fatalf("发现禁止的方向主管连线：%+v", e)
		}
		if e.Kind == "dispatch" || e.Kind == "queue" || strings.Contains(e.Label, "同目录") || strings.Contains(e.Label, "主管调度") {
			t.Fatalf("发现禁止的伪造/兜底边：%+v", e)
		}
		if (e.From == "gpu-1/s-indep-1" && e.To == "gpu-1/s-indep-2") || (e.From == "gpu-1/s-indep-2" && e.To == "gpu-1/s-indep-1") {
			t.Fatalf("同目录独立并行任务之间绝不应生成假边：%+v", e)
		}
	}

	// 4. Verify that all genuine causal and state-association edges are present.
	if !hasEdge("gpu-1/s-done", "todo/td-unlocked", "depends", "unlocked") {
		t.Fatalf("缺少前置完成已解锁边：%+v", ws.Team.Edges)
	}
	if !hasEdge("gpu-1/s-run-2", "todo/td-waiting", "depends", "blocking") {
		t.Fatalf("缺少阻塞等待依赖边：%+v", ws.Team.Edges)
	}
	if !hasEdge("gpu-1/s-parent", "todo/td-child", "part_of", "") {
		t.Fatalf("缺少 PartOf 父子拆解边：%+v", ws.Team.Edges)
	}
	if !hasEdge("gpu-1/s-done", "gpu-1/s-split", "derive", "") {
		t.Fatalf("缺少 SplitFrom 衍生边：%+v", ws.Team.Edges)
	}
	if !hasEdge("gpu-1/s-run-1", "gpu-1/s-run-2", "handoff", "") {
		t.Fatalf("缺少同任务续接边：%+v", ws.Team.Edges)
	}
	if !hasEdge("gpu-1/s-parent", "gpu-1/s-split", "relay", "fired") {
		t.Fatalf("缺少显式 relay 边：%+v", ws.Team.Edges)
	}
	if !hasEdge("gpu-1/s-run-2", "gpu-1/s-rev", "review", "passed") {
		t.Fatalf("缺少独立互查复核边：%+v", ws.Team.Edges)
	}
}

func TestV070LocalUsageTelemetryAndUIPrefs(t *testing.T) {
	d, f := setup(t)
	var invalidations atomic.Int32
	d.invalidate = func() { invalidations.Add(1) }

	// 1. Record the initial state.json hash and ensure telemetry/preferences never write state.json or trigger UI invalidate.
	stateBefore := store.Hash(d.state)
	statePath := filepath.Join(d.dir, "state.json")
	stateInfoBefore, _ := os.Stat(statePath)

	// 2. Strict allowlist rejection tests: unknown categories, unregistered targets, free-text extra fields, negative dwell durations, and invalid dwell events must all be rejected.
	badPayloads := []args{
		{"events": `[{"kind":"free_text","target":"topology"}]`},
		{"events": `[{"kind":"action_click","target":"/etc/passwd"}]`},
		{"events": `[{"kind":"action_click","target":"canvas_focus_latest","prompt":"不要记正文"}]`},
		{"events": `[{"kind":"view_enter","target":"topology","dwell_ms":1000}]`},
		{"events": `[{"kind":"view_leave","target":"topology","dwell_ms":-5}]`},
		{"events": `[{"kind":"project_switch","target":"secret-project-name"}]`},
		{"events": `[]`},
	}
	for _, a := range badPayloads {
		if _, err := boardAction(t, d, "track_usage", a); err == nil {
			t.Fatalf("非法埋点参数应被白名单拦截：%v", a)
		}
	}
	for _, badPref := range []args{
		{"last_subview": "evil"},
		{"topology_mode": "3d"},
		{"canvas_filter": "drop_table"},
		{"canvas_zoom": "-1"},
		{"unknown_key": "1"},
	} {
		if _, err := boardAction(t, d, "save_ui_prefs", badPref); err == nil {
			t.Fatalf("非法视图偏好应被拦截：%v", badPref)
		}
	}

	// 3. Valid telemetry writes + long idle dwell clamping (5 hours must be clamped to 30 minutes = 1,800,000 ms).
	res, err := d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "board",
		Action:       "track_usage",
		Params:       json.RawMessage(`{"events":"[{\"kind\":\"view_enter\",\"target\":\"topology\",\"session_start\":true},{\"kind\":\"canvas_interact\",\"target\":\"canvas_focus_latest\",\"count\":3},{\"kind\":\"view_leave\",\"target\":\"topology\",\"dwell_ms\":18000000,\"bounced\":false},{\"kind\":\"view_enter\",\"target\":\"routines\"},{\"kind\":\"view_leave\",\"target\":\"routines\",\"dwell_ms\":2000,\"bounced\":true}]"}`),
	}})
	must(t, err)
	if res.Toast != "" {
		t.Fatalf("后台静默埋点不应弹出 Toast，实际：%q", res.Toast)
	}

	// 4. Concurrent write and read race test.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "board",
				Action:       "track_usage",
				Params:       json.RawMessage(`{"events":"[{\"kind\":\"cmdk_use\",\"target\":\"cmdk_open\"}]"}`),
			}})
			_, _ = d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Contribution: "board", Query: "usage_stats"}})
		}()
	}
	wg.Wait()

	// 5. Verify stats aggregation (session count, dwell clamping, bounce rate, high-frequency top items, zero-click cold list).
	var stats store.UsageStatsSummary
	must(t, json.Unmarshal([]byte(queryJSON(t, d, "usage_stats", args{})), &stats))
	if stats.RetentionDays != 30 || stats.Last7d.Sessions != 1 || stats.Last7d.CmdKUses != 8 || stats.Last7d.BounceTotal != 1 {
		t.Fatalf("近 7 天统计聚合异常：%+v", stats.Last7d)
	}
	topoStat := stats.Last7d.Views[0]
	if topoStat.View != "topology" || topoStat.DwellMS != store.UsageMaxDwellMS {
		t.Fatalf("期望 topology 停留被钳制到 %d ms，实际 %+v", store.UsageMaxDwellMS, topoStat)
	}
	if len(stats.Last7d.TopFeatures) < 2 || stats.Last7d.TopFeatures[0].ID != "cmdk_open" || len(stats.Last7d.UnusedFeatures) == 0 {
		t.Fatalf("高频/冷门功能聚合不符：top=%+v unused=%d", stats.Last7d.TopFeatures, len(stats.Last7d.UnusedFeatures))
	}

	// 6. Verify 30-day rolling retention: after writing an old bucket from 35 days ago and a valid bucket from 5 days ago, the 35-day-old data is auto-pruned.
	f.now = f.now.AddDate(0, 0, -35)
	_, err = boardAction(t, d, "track_usage", args{"events": `[{"kind":"action_click","target":"theme_toggle"}]`})
	must(t, err)
	f.now = f.now.AddDate(0, 0, 35)
	var afterPrune store.UsageStatsSummary
	must(t, json.Unmarshal([]byte(queryJSON(t, d, "usage_stats", args{})), &afterPrune))
	if slices.ContainsFunc(afterPrune.Last30d.TopFeatures, func(x store.UsageFeatureStat) bool { return x.ID == "theme_toggle" }) {
		t.Fatalf("35 天前的旧埋点应已被 30 天滚动窗口清理：%+v", afterPrune.Last30d.TopFeatures)
	}

	// 7. Verify view preference persistence + reload + clearing telemetry without losing view preferences.
	prefRes, err := d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "board",
		Action:       "save_ui_prefs",
		Params:       json.RawMessage(`{"last_subview":"charter","topology_mode":"list","canvas_filter":"active","canvas_zoom":"1.25"}`),
	}})
	must(t, err)
	if prefRes.Toast != "" {
		t.Fatalf("静默保存视图偏好不应弹出 Toast：%q", prefRes.Toast)
	}
	reloaded := store.NewUsageStore(d.dir)
	gotPrefs := reloaded.UIPrefs()
	if gotPrefs.LastSubview != "charter" || gotPrefs.TopologyMode != "list" || gotPrefs.CanvasFilter != "active" || gotPrefs.CanvasZoom != 1.25 {
		t.Fatalf("重载后视图偏好丢失：%+v", gotPrefs)
	}

	clearRes, err := d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "board", Action: "clear_usage_stats"}})
	must(t, err)
	if clearRes.Toast == "" {
		t.Fatal("清空统计应给出反馈 Toast")
	}
	var cleared store.UsageStatsSummary
	must(t, json.Unmarshal([]byte(queryJSON(t, d, "usage_stats", args{})), &cleared))
	if cleared.Last30d.TotalEvents != 0 || cleared.UIPrefs.LastSubview != "charter" {
		t.Fatalf("清空统计后应归零且保留视图偏好：%+v", cleared)
	}

	// 8. Re-verify zero pollution of state.json and invalidate throughout.
	if store.Hash(d.state) != stateBefore || invalidations.Load() != 0 {
		t.Fatalf("埋点或偏好写入污染了 state 或触发了 invalidate：inval=%d", invalidations.Load())
	}
	if infoAfter, err := os.Stat(statePath); err == nil && stateInfoBefore != nil && !infoAfter.ModTime().Equal(stateInfoBefore.ModTime()) {
		t.Fatal("埋点写入意外重写了 state.json")
	}
	if _, err := os.Stat(filepath.Join(d.dir, "usage.json")); err != nil {
		t.Fatalf("独立 usage.json 未落盘：%v", err)
	}
}

func TestV070FakeApprovalSubtractionAndDigestFilter(t *testing.T) {
	d, f := setup(t)
	p := d.state.For("a")
	p.Settings.Autonomous = true
	p.Settings.Leader = "lead-a"
	p.Settings.LeaderMachine = "lab"
	p.Settings.LeaderSession = "sess-leader"
	p.Dirs = []string{"lab:/sample/a"}
	f.leaders = []ext.Leader{
		{ID: "lead-a", Title: "项目方向主管", Project: "a", MachineID: "lab", SessionID: "sess-leader"},
	}

	doneAt := f.now.Add(-10 * time.Minute)
	cancelAt := f.now.Add(-5 * time.Minute)
	// Build native todos: completed, canceled, Q&A todo (todo_ask_*), and weakly matched todo.
	f.list = []ext.Todo{
		{ID: "td-closed", Title: "原生已完成待办", DirectionID: "lead-a", DoneAt: &doneAt, DoneReason: "已实证验收", Agents: []ext.TodoAgent{{MachineID: "lab", SessionID: "sess-closed"}}},
		{ID: "td-cancelled", Title: "原生已取消待办", DirectionID: "lead-a", CancelledAt: &cancelAt, Agents: []ext.TodoAgent{{MachineID: "lab", SessionID: "sess-cancelled"}}},
		{ID: "td-open", Title: "未验收执行任务", DirectionID: "lead-a", Agents: []ext.TodoAgent{{MachineID: "lab", SessionID: "sess-open-done"}}},
		{ID: "todo_ask_99", Title: "系统问答待办", Kind: "question"},
		{ID: "td-weak", Title: "无硬信号弱匹配杂项"},
	}
	d.state.NodeProject["td-open"] = "a"

	f.sessions = []hub.Session{
		// The direction lead itself has unread + last_reply; verify it never enters Outcomes or ready_to_accept.
		{Machine: "lab", ID: "sess-leader", Title: "项目方向主管", State: "unread", Cwd: "/sample/a", Updated: f.now.Format(time.RFC3339)},
		// Sessions linked to completed or canceled native todos must not enter ready_to_accept even when unread.
		{Machine: "lab", ID: "sess-closed", Title: "已完成待办会话", State: "unread", Cwd: "/sample/a", Updated: f.now.Format(time.RFC3339)},
		{Machine: "lab", ID: "sess-cancelled", Title: "已取消待办会话", State: "unread", Cwd: "/sample/a", Updated: f.now.Format(time.RFC3339)},
		// Newly finished session not yet natively accepted -> allowed to enter ready_to_accept.
		{Machine: "lab", ID: "sess-open-done", Title: "待验收真实完工会话", State: "unread", Cwd: "/sample/a", Updated: f.now.Format(time.RFC3339)},
	}
	// Attach a genuine high-risk permission interaction card to the direction lead -> must enter high_risk_permissions.
	f.interactions = []hub.Interaction{
		{ID: "int-coord-perm", MachineID: "lab", SessionID: "sess-leader", Kind: "permission", ToolName: "Bash", Summary: "主管请求高危权限"},
	}

	// 1. Root-cause suppression test: triggering todo.decision / leader.report / agent.finished / classify (weak match or Q&A) must never create spurious approval items.
	event(t, d, "todo.decision", wire.TodoDecisionEvent{ID: "td-open", Decision: wire.TodoEventDecision{ID: "dec-1", Question: "发布策略", Choice: "正式发布上线"}})
	event(t, d, "leader.report", wire.LeaderReportEvent{Leader: "lead-a", ID: "rep-1", Text: "里程碑发布完成，对外发送报告", Kind: "reached"})
	p.Bindings = append(p.Bindings, store.Binding{Node: "td-open", Machine: "lab", Session: "sess-open-done"})
	event(t, d, "agent.finished", agentEvent{Machine: "lab", Session: "sess-open-done", Summary: "已完成生产发布检查"})
	must(t, d.with(t.Context(), true, func(o *op) error {
		_, rev, err := o.preview()
		if err != nil {
			return err
		}
		return o.classify(rev, "")
	}))
	if len(d.state.For("a").Pending) != 0 || len(d.state.For("").Pending) != 0 {
		t.Fatalf("源头止血失败，仍产生了假审批：a=%+v root=%+v", d.state.For("a").Pending, d.state.For("").Pending)
	}

	// 2. Inject legacy noisy proposals (simulating a pre-upgrade 0.6.0 state.json) plus 1 valid draft suggestion.
	p = d.state.For("a")
	p.Pending = []*store.Proposal{
		{ID: "noise-check", Kind: "check", Title: "里程碑交付", Text: "旧关键词扫描假审批", Status: "pending"},
		{ID: "noise-next", Kind: "next", Title: "只读核对 xxx 的验收结果", Text: "虚线建议 · 不会自动执行", Status: "pending"},
		{ID: "noise-cls-closed", Kind: "classify", Node: "td-closed", Title: "已关闭待办归属", Status: "pending"},
		{ID: "noise-cls-ask", Kind: "classify", Node: "todo_ask_99", Title: "问答待办归属", Status: "pending"},
		{ID: "noise-cls-assigned", Kind: "classify", Node: "td-open", Title: "已归属待办", Status: "pending"},
		{ID: "noise-cls-missing", Kind: "classify", Node: "td-gone", Title: "已删待办", Status: "pending"},
		{ID: "real-draft", Kind: "draft", Title: "真实人工回复草稿", Text: "请确认发送内容", Status: "pending"},
	}

	raw := queryJSON(t, d, "workspace", args{"project": "a"})
	var ws struct {
		Digest DigestView `json:"digest"`
	}
	must(t, json.Unmarshal([]byte(raw), &ws))

	// Verify that only the direction lead's high-risk permission card enters Permissions, not Outcomes or Ready.
	if len(ws.Digest.Decisions.Permissions) != 1 || ws.Digest.Decisions.Permissions[0].ID != "int-coord-perm" {
		t.Fatalf("方向主管真实高危权限卡应进入 Permissions：%+v", ws.Digest.Decisions.Permissions)
	}
	for _, out := range ws.Digest.Outcomes {
		if out.Agent == "lab/sess-leader" {
			t.Fatalf("方向主管绝不应进入 Outcomes：%+v", out)
		}
	}
	// Verify that sessions of completed/canceled native todos never enter ready_to_accept, and only the genuinely unaccepted sess-open-done enters.
	if len(ws.Digest.Decisions.Ready) != 1 || ws.Digest.Decisions.Ready[0].Agent != "lab/sess-open-done" {
		t.Fatalf("ready_to_accept 过滤不准确，期望仅 sess-open-done，实际 %+v", ws.Digest.Decisions.Ready)
	}
	// Verify that legacy noisy check / next / stale classify entries are all filtered out, leaving only the real draft.
	if len(ws.Digest.Decisions.Proposals) != 1 || ws.Digest.Decisions.Proposals[0].ID != "real-draft" {
		t.Fatalf("存量假审批未过滤干净：%+v", ws.Digest.Decisions.Proposals)
	}

	// 3. Verify that periodic pulse maintenance auto-cleans stale noise to dismissed while preserving the real draft.
	must(t, d.Schedule(t.Context(), wire.ScheduleRunParams{Contribution: "pulse", Run: "v070-prune-run"}))
	for _, q := range d.state.For("a").Pending {
		if q.ID == "real-draft" && q.Status != "pending" {
			t.Fatalf("有效 draft 不应被误清：%+v", q)
		}
		if strings.HasPrefix(q.ID, "noise-") && q.Status != "dismissed" {
			t.Fatalf("存量噪音 %s 应被 pulse 清理为 dismissed，实际 %s", q.ID, q.Status)
		}
	}
}

func TestV070OverviewBudgetAndOptionalIncludeUsage(t *testing.T) {
	d, f := setup(t)
	p := d.state.For("a")
	p.Dirs = []string{"lab:/sample/a"}
	for i := range 30 {
		f.sessions = append(f.sessions, hub.Session{Machine: "lab", ID: "s-" + string(rune('a'+i%26)) + string(rune('0'+i/10)), State: "offline", Title: "历史任务", Cwd: "/sample/a", Updated: f.now.Add(-time.Duration(i+1) * time.Hour).Format(time.RFC3339)})
	}
	_, err := boardAction(t, d, "track_usage", args{"events": `[{"kind":"view_enter","target":"topology","session_start":true},{"kind":"action_click","target":"canvas_focus_latest"}]`})
	must(t, err)

	// Default invocation omits usage and stays strictly under 16 KiB.
	defProj := tool(t, d, "overview", args{"project": "a"}, "")
	if len(defProj) >= 16384 || strings.Contains(defProj, `"usage":`) {
		t.Fatalf("默认 projecthub_overview 超预算或意外包含 usage：len=%d", len(defProj))
	}
	defHome := tool(t, d, "overview", args{}, "")
	if len(defHome) >= 16384 || strings.Contains(defHome, `"usage":`) {
		t.Fatalf("默认全局 overview 超预算或意外包含 usage：len=%d", len(defHome))
	}

	// Passing include_usage=true explicitly returns strictly local sanitized usage stats.
	withUsageHome := tool(t, d, "overview", args{"include_usage": "true"}, "")
	if !strings.Contains(withUsageHome, `"usage":`) || !strings.Contains(withUsageHome, `"canvas_focus_latest"`) {
		t.Fatalf("全局 overview(include_usage=true) 未返回 usage：%s", withUsageHome)
	}
	withUsageProj := tool(t, d, "overview", args{"project": "a", "include_usage": "true"}, "")
	if !strings.Contains(withUsageProj, `"usage":`) || !strings.Contains(withUsageProj, `"retention_days":30`) {
		t.Fatalf("项目 overview(include_usage=true) 未返回 usage：%s", withUsageProj)
	}

	// Invalid arguments are rejected.
	if _, err := d.Tool(t.Context(), "call", []byte(`{"contribution":"projecthub_overview","args":{"include_usage":"maybe"}}`)); err == nil {
		t.Fatal("非法 include_usage 值应被拒绝")
	}
}

func TestV070LegacyV2StateCompat(t *testing.T) {
	dir := t.TempDir()
	// Simulate a legacy 0.2.x / 0.5.1 v2 state.json (no charter/targets/usage.json, with residual check/next entries).
	legacy := `{
  "Version": 2,
  "NodeProject": {},
  "Projects": {
    "legacy": {
      "ID": "legacy",
      "Name": "旧版工作台项目",
      "Goal": "保持无损兼容",
      "Status": "active",
      "LinkedKBProjects": [],
      "ExternalRefs": [],
      "Settings": {"Policy": "yellow"},
      "Membership": {},
      "Pending": [
        {"ID": "old-next", "Kind": "next", "Title": "旧虚线建议", "Status": "pending"}
      ]
    }
  },
  "Receipts": {},
  "Faults": {}
}`
	must(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(legacy), 0600))
	d, f := setup(t)
	d2, err := New(d.c, dir, "UTC", d.config, nil)
	must(t, err)
	d2.now = func() time.Time { return f.now }

	var home homeData
	must(t, json.Unmarshal([]byte(queryJSON(t, d2, "home", args{})), &home))
	if len(home.Projects) != 1 || home.Projects[0].Name != "旧版工作台项目" {
		t.Fatalf("旧版 v2 state.json 项目未加载：%+v", home.Projects)
	}
	if home.UIPrefs.LastSubview != "topology" || home.UIPrefs.TopologyMode != "canvas" {
		t.Fatalf("无 usage.json 时应默认回落 topology/canvas 偏好：%+v", home.UIPrefs)
	}
	if home.Projects[0].NeedsDecision != 0 || home.Pending != 0 {
		t.Fatalf("旧版残留 next 假审批应自动过滤归零：%+v", home)
	}
}
