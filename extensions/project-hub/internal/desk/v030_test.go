package desk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func TestCatalogMachinesLaunchersAndDegrade(t *testing.T) {
	d, f := setup(t)
	f.machines = []hub.Machine{
		{ID: "gpu-b", Name: "GPU B", Online: true, OS: "linux", Kind: "ssh"},
		{ID: "gpu-a", Name: "GPU A", Online: true, OS: "linux", Kind: "ssh"},
		{ID: "mac-off", Name: "Mac Offline", Online: false, OS: "darwin", Kind: "link"},
	}
	f.launchers = []hub.Launcher{
		{Name: "claude-opus", DisplayName: "Claude Opus", Agent: "claude", Model: "claude-opus-5-5", Machines: []string{"gpu-a", "gpu-b"}},
		{Name: "codex-fast", DisplayName: "Codex Fast", Agent: "codex", Model: "gpt-5", Machines: []string{"gpu-b"}},
		{Name: "hidden-one", Hidden: true},
	}
	// Normal workspace and catalog queries return online machines, launchers, and direction leaders.
	r, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: "catalog"}})
	must(t, err)
	var cat Catalog
	must(t, json.Unmarshal(r.Data, &cat))
	if len(cat.Machines) < 3 || !cat.Machines[0].Online || len(cat.Leaders) != 1 {
		t.Fatalf("catalog 机器/主管不完整: %+v", cat)
	}
	var gpuB *MachineOption
	for i := range cat.Machines {
		if cat.Machines[i].ID == "gpu-b" {
			gpuB = &cat.Machines[i]
		}
	}
	if gpuB == nil || len(gpuB.Launchers) != 2 {
		t.Fatalf("gpu-b 联动启动器缺失: %+v", gpuB)
	}

	// Simulate a legacy Hub rejecting GET /api/v1/launchers: degrade gracefully to per-machine probing and session/saved configs without failing.
	d.cache.clear()
	f.deny = "GET launchers"
	f.machineLaunch = map[string][]hub.Launcher{
		"gpu-a": {{Name: "fallback-cli", DisplayName: "Fallback CLI", Agent: "claude"}},
	}
	r2, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: "catalog"}})
	must(t, err)
	var cat2 Catalog
	must(t, json.Unmarshal(r2.Data, &cat2))
	hasFallback := slices.ContainsFunc(cat2.Launchers, func(l LauncherOption) bool { return l.Name == "fallback-cli" })
	if !hasFallback {
		t.Fatalf("降级按机探测启动器未生效: %+v", cat2.Launchers)
	}

	// Even if machines also fails, infer machines from project configs and sessions without erroring.
	d.cache.clear()
	f.deny = "GET machines"
	r3, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: "catalog"}})
	must(t, err)
	var cat3 Catalog
	must(t, json.Unmarshal(r3.Data, &cat3))
	if !slices.ContainsFunc(cat3.Machines, func(m MachineOption) bool { return m.ID == "lab" }) {
		t.Fatalf("machines 拒绝后未从项目/会话降级补全: %+v", cat3.Machines)
	}
}

func TestCanvasLayoutLinkUnlinkAndCycleGuard(t *testing.T) {
	d, f := setup(t)
	n1 := do(t, d, "create", args{"title": "节点甲"})
	n2 := do(t, d, "create", args{"title": "节点乙"})
	n3 := do(t, d, "create", args{"title": "节点丙"})

	action := func(name string, a args) error {
		fn := map[string]func(*op, project, args) (string, error){"save_layout": (*op).saveLayout, "link_nodes": (*op).linkNodes, "unlink_nodes": (*op).unlinkNodes}[name]
		_, err := legacyOperation(t, d, fn, a)
		return err
	}

	// 1. Drag nodes freely and persist custom coordinates.
	must(t, action("save_layout", args{"project": "a", "positions": `{"` + n1 + `":{"x":123.4,"y":88.6}}`}))
	if pt := d.state.For("a").Layout[n1]; pt.X != 123 || pt.Y != 89 {
		t.Fatalf("节点坐标未正确取整保存: %+v", pt)
	}
	// 2. Wire dependencies n1 -> n2 -> n3 via ports and auto-promote to a track.
	must(t, action("link_nodes", args{"project": "a", "from": n1, "to": n2}))
	must(t, action("link_nodes", args{"project": "a", "from": n2, "to": n3}))
	if !slices.Contains(f.list[1].After, n1) || !slices.Contains(f.list[2].After, n2) {
		t.Fatalf("原生 after 依赖未写入: %+v", f.list)
	}
	if d.state.For("a").Membership[n1] == "" || d.state.For("a").Membership[n1] != d.state.For("a").Membership[n3] {
		t.Fatalf("自由拉线未自动归线: %+v", d.state.For("a").Membership)
	}
	// 3. Reject cycles strictly (n3 -> n1 forms a cycle).
	if err := action("link_nodes", args{"project": "a", "from": n3, "to": n1}); err == nil {
		t.Fatal("成环依赖未被拦截")
	}
	// 4. Select and remove the edge n2 -> n3.
	must(t, action("unlink_nodes", args{"project": "a", "from": n2, "to": n3, "kind": "after"}))
	if slices.Contains(f.list[2].After, n2) {
		t.Fatalf("依赖未成功断开: %+v", f.list[2].After)
	}
	// 5. Reset layout to clear custom coordinates.
	must(t, action("save_layout", args{"project": "a", "reset": "true"}))
	if len(d.state.For("a").Layout) != 0 {
		t.Fatal("reset 未清空坐标")
	}
}

// Keep internal regression coverage for existing data without driving it through retired protocol endpoints.
func legacyOperation(t *testing.T, d *Desk, fn func(*op, project, args) (string, error), a args) (string, error) {
	t.Helper()
	var result string
	err := d.with(t.Context(), true, func(o *op) error { var err error; result, err = fn(o, project{o.state.For("a")}, a); return err })
	return result, err
}
func legacyDispatch(t *testing.T, d *Desk, a args) string {
	t.Helper()
	var result string
	must(t, d.with(t.Context(), true, func(o *op) error { var err error; result, err = o.dispatchTool(a); return err }))
	return result
}
func legacyAdvance(t *testing.T, d *Desk, yellow bool) string {
	t.Helper()
	var report advanceReport
	must(t, d.with(t.Context(), true, func(o *op) error {
		var err error
		report, err = o.advanceReady(project{o.state.For("a")}, yellow, "auto", "", "")
		return err
	}))
	return toJSON(report)
}
func TestLegacyFleetAndAutopilot(t *testing.T) {
	d, f := setup(t)
	f.machines = []hub.Machine{
		{ID: "busy-m", Name: "Busy", Online: true},
		{ID: "lab", Name: "Lab Idle", Online: true},
	}

	// 1. projecthub_blueprint: submit an entire DAG subgraph in one call (cycle check + topological creation + dependency wiring + auto layout + auto_launch).
	planJSON := `[{"key":"spec","title":"只读查数确认基线"},{"key":"impl","title":"开发新接口","after":["spec"]},{"key":"qa","title":"运行单测","after":["impl"]}]`
	bpArgs := args{"project": "a", "track_name": "军团冲刺主线", "plan": planJSON, "auto_launch": "true", "machine": "auto"}
	// Verify describe generates a valid summary.
	var res1 string
	must(t, d.with(t.Context(), true, func(o *op) error { var err error; res1, err = o.blueprintTool(bpArgs); return err }))
	var bpOut struct {
		Track    string            `json:"track"`
		Created  map[string]string `json:"created"`
		Launched []map[string]any  `json:"launched"`
	}
	must(t, json.Unmarshal([]byte(res1), &bpOut))
	if len(bpOut.Created) != 3 || bpOut.Track == "" || len(bpOut.Launched) != 1 {
		t.Fatalf("blueprint 返回异常: %s", res1)
	}
	if len(d.state.For("a").Layout) != 3 {
		t.Fatalf("blueprint 未自动写入初始画布坐标: %+v", d.state.For("a").Layout)
	}
	// Cyclic blueprints must be rejected before creating any nodes.
	badPlan := `[{"key":"x","title":"甲","after":["y"]},{"key":"y","title":"乙","after":["x"]}]`
	if err := checkBlueprintArgs(args{"project": "a", "plan": badPlan}); err == nil {
		t.Fatal("成环蓝图未被预检拒绝")
	}

	// 2. projecthub_dispatch: send a follow-up instruction to a running Agent + red-light interception + relay trigger on completion.
	specID := bpOut.Created["spec"]
	sendRes := legacyDispatch(t, d, args{"action": "send", "project": "a", "node": specID, "text": "优先核对近七天指标口径"})
	if !strings.Contains(sendRes, `"sent":true`) || len(f.sent) != 1 {
		t.Fatalf("dispatch send 失败: %s %+v", sendRes, f.sent)
	}
	// Red-light instructions must be intercepted.
	if err := d.with(t.Context(), true, func(o *op) error {
		_, err := o.dispatchTool(args{"action": "send", "project": "a", "node": specID, "text": "直接删除线上生产表"})
		return err
	}); err == nil {
		t.Fatal("红灯指令未被拦截")
	}

	// Once spec completes, impl becomes ready; call projecthub_autopilot(advance) to verify yellow-light write tasks queue automatically or launch via explicit launch_yellow.
	legacyDispatch(t, d, args{"action": "done", "project": "a", "node": specID})
	advRes := legacyAdvance(t, d, true)
	if !strings.Contains(advRes, bpOut.Created["impl"]) {
		t.Fatalf("autopilot advance 未推进就绪后继: %s", advRes)
	}

	// 3. projecthub_autopilot: configure autonomy policy and periodic sweep jobs.
	cfgRes := tool(t, d, "autopilot", args{"action": "configure", "project": "a", "policy": "yellow", "autonomous": "true"}, "ap-cfg-1")
	if !strings.Contains(cfgRes, `"policy":"yellow"`) {
		t.Fatalf("autopilot configure 未生效: %s", cfgRes)
	}
	jobRes := tool(t, d, "autopilot", args{"action": "save_job", "project": "a", "title": "只读巡检测试", "rule": "1h", "kind": "agent", "task": "只读检查构建状态"}, "ap-job-1")
	if !strings.Contains(jobRes, `"job":`) {
		t.Fatalf("autopilot save_job 失败: %s", jobRes)
	}

	// Single-project queries omit the catalog.
	ov := tool(t, d, "overview", args{"project": "a"}, "")
	if strings.Contains(ov, `"catalog":`) || !strings.Contains(ov, `"routines":`) {
		t.Fatal(ov)
	}
	ovAll := tool(t, d, "overview", args{"include_catalog": "true"}, "")
	if !strings.Contains(ovAll, `"catalog":`) || !strings.Contains(ovAll, `"projects":`) {
		t.Fatalf("projecthub_overview(include_catalog=true) 异常: %s", ovAll)
	}
}

func TestState021BackwardCompatibility(t *testing.T) {
	dir := t.TempDir()
	// Construct a 0.2.1 state.json without the 0.3.0 Layout field.
	legacy := `{
		"Version": 2,
		"NodeProject": {"t1": "p1"},
		"Projects": {
			"p1": {
				"ID": "p1", "Name": "遗留021项目", "Status": "active",
				"Settings": {"Machine": "lab", "Launcher": "run", "Policy": "yellow"},
				"Tracks": [{"ID": "tr1", "Name": "主线"}],
				"Membership": {"t1": "tr1"}
			}
		},
		"Receipts": {},
		"Faults": {}
	}`
	must(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(legacy), 0600))
	st, err := store.Load(dir)
	must(t, err)
	if st.Projects["p1"] == nil || st.Projects["p1"].Name != "遗留021项目" || st.Projects["p1"].Layout != nil {
		t.Fatalf("0.2.1 状态加载异常: %+v", st.Projects["p1"])
	}
	// Saving and reloading preserves Version=2 losslessly.
	st.Projects["p1"].Layout = map[string]store.Point{"t1": {X: 100, Y: 200}}
	must(t, st.Save(dir))
	st2, err := store.Load(dir)
	must(t, err)
	if st2.Projects["p1"].Layout["t1"].X != 100 {
		t.Fatalf("0.3.0 Layout 持久化失败: %+v", st2.Projects["p1"].Layout)
	}
}

func TestNativeLeaderCommanderLifecycle(t *testing.T) {
	d, f := setup(t)
	// Clear any preset leader first to test one-click creation of a project-dedicated native Persona direction leader from scratch.
	d.state.For("a").Settings.Leader = ""
	n1 := do(t, d, "create", args{"title": "只读查数确认指标"})

	// 1. Create a dedicated native direction leader via MCP projecthub_autopilot(spawn_leader) and verify idempotent replay.
	spawnArgs := args{"action": "spawn_leader", "project": "a", "title": "方舟原生督办主管", "prompt": "盯紧本轮压测交付"}
	res1 := tool(t, d, "autopilot", spawnArgs, "spawn-ld-1")
	res2 := tool(t, d, "autopilot", spawnArgs, "spawn-ld-1")
	if res1 != res2 || len(f.assistantConv) != 1 || !f.assistantConv[0].ReportTasks {
		t.Fatalf("spawn_leader 未生效或未幂等: %s vs %s, conv=%+v", res1, res2, f.assistantConv)
	}
	p := d.state.For("a")
	if p.Settings.Leader == "" || p.Settings.LeaderSession == "" || !p.Settings.LeaderAutoSupervise {
		t.Fatalf("项目方向主管绑定状态未落盘: %+v", p.Settings)
	}

	// 2. Verify workspace query returns complete leader_status (can_nudge=true).
	wsRes, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: "workspace", Params: json.RawMessage(`{"project":"a"}`)}})
	must(t, err)
	if !strings.Contains(string(wsRes.Data), `"can_nudge":true`) || !strings.Contains(string(wsRes.Data), `"auto_supervise":true`) {
		t.Fatalf("workspace 缺少 leader_status: %s", string(wsRes.Data))
	}

	// 3. Manually wake the direction leader via MCP nudge_leader and verify red-light keyword blocking.
	nudgeRes := tool(t, d, "autopilot", args{"action": "nudge_leader", "project": "a", "prompt": "核查就绪节点并按负载派发"}, "nudge-ld-1")
	if !strings.Contains(nudgeRes, `"nudged":true`) || len(f.sent) != 1 || !strings.Contains(f.sent[0]["text"], "核查就绪节点") {
		t.Fatalf("nudge_leader 失败: %s sent=%+v", nudgeRes, f.sent)
	}
	if _, err := d.Tool(t.Context(), "do", []byte(`{"contribution":"projecthub_autopilot","request_id":"nudge-red","args":`+toJSON(args{"action": "nudge_leader", "project": "a", "prompt": "立刻删除线上数据并切流"})+`}`)); err == nil {
		t.Fatal("nudge_leader 红灯指令未被拦截")
	}

	// 4. A stuck node Agent (agent.needs_you) triggers a cooldown-gated wake of the native direction leader without spamming within 10 minutes.
	sid := do(t, d, "launch", args{"node": n1})
	sentBefore := len(f.sent)
	event(t, d, "agent.needs_you", map[string]string{"machine_id": "lab", "session_id": sid, "summary": "测试环境缺参数"})
	event(t, d, "agent.needs_you", map[string]string{"machine_id": "lab", "session_id": sid, "summary": "再次需要协助"})
	if len(f.sent) != sentBefore+1 {
		t.Fatalf("事件自动督办应恰好冷却唤醒一次，实际新增 %d 次", len(f.sent)-sentBefore)
	}

	// 5. Sync workbench progress back to the native Persona direction leader progress card.
	syncRes := tool(t, d, "autopilot", args{"action": "sync_leader", "project": "a"}, "sync-ld-1")
	if !strings.Contains(syncRes, `"progress":`) || len(f.leaderProg) != 1 || !strings.Contains(f.leaderProg[0].Doing, "只读查数确认指标") {
		t.Fatalf("sync_leader 失败: %s prog=%+v", syncRes, f.leaderProg)
	}
}

func TestWaitGateReviewAndWarRoom040(t *testing.T) {
	d, f := setup(t)
	// Bind a chat-capable native direction leader and enable event-driven oversight first.
	d.state.For("a").Settings.Leader = ""
	tool(t, d, "autopilot", args{"action": "spawn_leader", "project": "a", "title": "方舟督办主管"}, "w-spawn-1")

	n1 := do(t, d, "create", args{"title": "只读查数灰度指标"})
	n2 := do(t, d, "create", args{"title": "只读核对全量结论", "after": n1})

	// 1. Set a 72h WaitGate on n1 and verify it is excluded from ready auto-dispatch.
	waitRes := legacyDispatch(t, d, args{"action": "wait", "project": "a", "node": n1, "kind": "time", "until": "72h", "waiting_on": "72h灰度观察", "note": "核对失败率"})
	if !strings.Contains(waitRes, `"action":"wait"`) {
		t.Fatalf("set wait 失败: %s", waitRes)
	}
	advBefore := legacyAdvance(t, d, false)
	if strings.Contains(advBefore, n1) || len(f.starts) != 0 {
		t.Fatalf("Wait 节点不应被自动派发: %s starts=%+v", advBefore, f.starts)
	}

	// 2. Advance time by 73 hours and run one tick: WaitGate expires, enters the review queue, and wakes the native direction leader exactly once.
	f.now = f.now.Add(73 * time.Hour)
	sentBefore := len(f.sent)
	must(t, d.Schedule(t.Context(), wire.ScheduleRunParams{Contribution: "pulse", Run: "tick-wait-1"}))
	if len(f.sent) != sentBefore+1 || !strings.Contains(f.sent[len(f.sent)-1]["text"], "等待门禁到期") {
		t.Fatalf("WaitGate 到期未唤醒方向主管: sent=%+v", f.sent)
	}
	must(t, d.Schedule(t.Context(), wire.ScheduleRunParams{Contribution: "pulse", Run: "tick-wait-2"}))
	if len(f.sent) != sentBefore+1 {
		t.Fatal("已唤醒的 WaitGate 重复触发了唤醒")
	}

	// 3. Query 5-second delivery evidence + reject with a note (routed to the project direction leader when no active Agent exists) + accept and auto-relay downstream n2.
	evRes, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: "node_evidence", Params: json.RawMessage(`{"project":"a","node":"` + n1 + `"}`)}})
	must(t, err)
	if !strings.Contains(string(evRes.Data), `"node":"`+n1+`"`) || !strings.Contains(string(evRes.Data), `"expired":true`) {
		t.Fatalf("node_evidence 缺少等待到期证据: %s", string(evRes.Data))
	}

	rejRes := legacyDispatch(t, d, args{"action": "reject", "project": "a", "node": n1, "feedback": "补全按业务线分桶的失败率对比表"})
	if !strings.Contains(rejRes, `"rejected":true`) || !strings.Contains(rejRes, `"routed_to":"leader:`) {
		t.Fatalf("reject_node 未正确路由至方向主管: %s", rejRes)
	}
	// Red-light rejection notes must be intercepted.
	if err := d.with(t.Context(), true, func(o *op) error {
		_, err := o.dispatchTool(args{"action": "reject", "project": "a", "node": n1, "feedback": "直接删除生产数据重跑"})
		return err
	}); err == nil {
		t.Fatal("红灯打回批注未被拦截")
	}

	// Accepting n1 completes n1, clears Wait, launches ready downstream n2, and syncs progress to the native direction leader.
	accRes := legacyDispatch(t, d, args{"action": "accept", "project": "a", "node": n1, "note": "指标达标，放行下游"})
	if !strings.Contains(accRes, `"accepted":true`) || !strings.Contains(accRes, n2) || len(f.starts) != 1 {
		t.Fatalf("accept_node 未验收并接力下游: %s starts=%+v", accRes, f.starts)
	}

	// 4. Verify War Room pin toggling and cross-project urgent_reviews on the home view.
	_, err = d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: "pin_project", Params: json.RawMessage(`{"project":"a","pinned":"true","category":"warroom"}`)}})
	must(t, err)
	homeRes, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{Query: "home"}})
	must(t, err)
	if !strings.Contains(string(homeRes.Data), `"pinned":true`) || !strings.Contains(string(homeRes.Data), `"category":"warroom"`) {
		t.Fatalf("home 未下发 War Room 置顶字段: %s", string(homeRes.Data))
	}
}
