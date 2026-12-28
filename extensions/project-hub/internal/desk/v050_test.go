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

func TestV050AgentFirstDiscoveryTopologyAndTimeline(t *testing.T) {
	d, f := setup(t)
	f.machines = []hub.Machine{
		{ID: "gpu-188", Name: "GPU-188", Online: true, OS: "linux"},
		{ID: "devbox-sg", Name: "DevBox-SG", Online: true, OS: "linux"},
	}
	f.leaders = []ext.Leader{
		{ID: "lead-coord", Title: "项目总协调主管", Project: "a", MachineID: "gpu-188", SessionID: "lead-coord"},
	}
	p := d.state.For("a")
	p.Dirs = []string{"gpu-188:/workspace/hub", "devbox-sg:/workspace/hub"}
	p.Settings.Leader = "lead-coord"
	p.Settings.LeaderMachine = "gpu-188"
	p.Settings.LeaderSession = "lead-coord"

	// Linked native todo (shown only as a lightweight badge on the Agent card, never as an independent node in team.Agents).
	f.list = []ext.Todo{
		{
			ID: "td-1", Title: "性能优化原待办", DirectionID: "lead-coord", PRURL: "https://example.invalid/pr/1",
			Agents: []ext.TodoAgent{{MachineID: "gpu-188", SessionID: "s-hist-1"}, {MachineID: "gpu-188", SessionID: "s-live-1"}},
		},
		{
			ID: "td-orphan", Title: "无会话纯待办不应入画布", DirectionID: "lead-coord",
		},
	}

	tOld := f.now.Add(-48 * time.Hour)
	tRecent := f.now.Add(-4 * time.Hour)
	tNow := f.now.Add(-2 * time.Minute)
	f.sessions = []hub.Session{
		{Machine: "gpu-188", ID: "lead-coord", Title: "项目总协调主管", State: "idle", Cwd: "/workspace/hub", Updated: tNow.Format(time.RFC3339)},
		{Machine: "gpu-188", ID: "s-hist-1", Title: "历史架构调研", State: "idle", Cwd: "/workspace/hub", Updated: tOld.Format(time.RFC3339)},
		{Machine: "gpu-188", ID: "s-recent-1", Title: "初版协议联调", State: "idle", Cwd: "/workspace/hub", Updated: tRecent.Format(time.RFC3339)},
		{Machine: "gpu-188", ID: "s-live-1", Title: "并发调度重构", State: "working", Cwd: "/workspace/hub", Updated: tNow.Format(time.RFC3339)},
		{Machine: "devbox-sg", ID: "s-live-2", Title: "前端无限画布", State: "unread", Cwd: "/workspace/hub/web", Updated: tNow.Format(time.RFC3339)},
		{Machine: "devbox-sg", ID: "s-other-proj", Title: "其他无关项目", State: "working", Cwd: "/workspace/unrelated", Updated: tNow.Format(time.RFC3339)},
	}
	// Add sibling metadata for two same-batch exploration queue items to verify batch exploration edge handling.
	p.Agents = map[string]*store.AgentMeta{
		"devbox-sg/s-live-2": {Key: "devbox-sg/s-live-2", Machine: "devbox-sg", Session: "s-live-2", Role: "worker", Topic: "画布演进", CreatedAt: tNow, UpdatedAt: tNow},
	}

	raw, err := d.Query(t.Context(), &ext.QueryRequest{
		UIQueryParams: wire.UIQueryParams{Contribution: "board", Query: "workspace", Params: json.RawMessage(`{"project":"a"}`)},
	})
	must(t, err)
	var ws struct {
		Team TeamView `json:"team"`
	}
	must(t, json.Unmarshal(raw.Data, &ws))

	// 1. Direction leader goes into team.Coordinator and out of team.Agents (canvas includes only 4 execution task nodes, excluding unrelated dirs and causally unlinked todos).
	if ws.Team.Coordinator == nil || ws.Team.Coordinator.Key != "gpu-188/lead-coord" || ws.Team.CoordinatorKey != "gpu-188/lead-coord" {
		t.Fatalf("方向主管应独立进入 Team.Coordinator，实际 %+v", ws.Team.Coordinator)
	}
	if len(ws.Team.Agents) != 4 {
		t.Fatalf("期望 4 个非主管任务节点，实际 %d: %+v", len(ws.Team.Agents), ws.Team.Agents)
	}
	byKey := map[string]TeamAgentNode{}
	for _, a := range ws.Team.Agents {
		byKey[a.Key] = a
		if a.Key == "devbox-sg/s-other-proj" || a.Key == "td-orphan" || a.Role == "coordinator" {
			t.Fatalf("不应收录无关会话、无因果纯待办或方向主管：%s (%s)", a.Key, a.Role)
		}
	}
	// 2. Verify ascending time ordering and latest active batch tagging.
	if byKey["gpu-188/s-hist-1"].RecencyTier != "archive" {
		t.Fatalf("历史节点应标 archive，实际 %s", byKey["gpu-188/s-hist-1"].RecencyTier)
	}
	if byKey["gpu-188/s-live-1"].RecencyTier != "latest" || byKey["devbox-sg/s-live-2"].RecencyTier != "latest" {
		t.Fatalf("最新活跃节点应标 latest")
	}
	// 3. Verify the lightweight todo badge is attached to the linked Agent.
	if byKey["gpu-188/s-live-1"].TodoBadge == nil || byKey["gpu-188/s-live-1"].TodoBadge.ID != "td-1" {
		t.Fatalf("关联待办的 Agent 应携带轻量 TodoBadge，实际 %+v", byKey["gpu-188/s-live-1"].TodoBadge)
	}
	// 4. 0.7.0 contract: keep only the real same-task continuation edge (s-hist-1 -> s-live-1), with no leader hub edges, Topic pseudo-edges, or same-dir time-gap fake edges.
	if len(ws.Team.Edges) != 1 || ws.Team.Edges[0].From != "gpu-188/s-hist-1" || ws.Team.Edges[0].To != "gpu-188/s-live-1" || ws.Team.Edges[0].Kind != "handoff" {
		t.Fatalf("期望仅有一条同任务续接真实边，实际 %+v", ws.Team.Edges)
	}
}

func TestV050CrossMachineRelayAndReviewGate(t *testing.T) {
	d, f := setup(t)
	f.trackLaunched = true
	f.machines = []hub.Machine{
		{ID: "gpu-188", Name: "GPU-188", Online: true},
		{ID: "devbox-sg", Name: "DevBox-SG", Online: true},
	}
	p := d.state.For("a")
	p.Dirs = []string{"gpu-188:/workspace/a", "devbox-sg:/workspace/a"}
	p.Settings.Autonomous = true
	p.Settings.Policy = "green"
	f.sessions = []hub.Session{
		{Machine: "gpu-188", ID: "worker-a", Title: "后端重构", State: "working", Cwd: "/workspace/a", Updated: f.now.Format(time.RFC3339)},
		{Machine: "devbox-sg", ID: "worker-b", Title: "跨机下游联调", State: "idle", Cwd: "/workspace/a", Updated: f.now.Format(time.RFC3339)},
	}
	f.replies = map[string]string{
		"gpu-188/worker-a": "已完成全部 API 改造，单测 100% 通过。",
	}

	// 1. Create an explicit cross-machine relay edge: gpu-188/worker-a -> devbox-sg/worker-b.
	_, err := legacyOperation(t, d, (*op).linkAgents, args{"project": "a", "from": "gpu-188/worker-a", "to": "devbox-sg/worker-b", "instruction": "基于新 API 跑前端联调"})
	must(t, err)
	// Cycle check: reverse wiring must be rejected.
	if _, err := legacyOperation(t, d, (*op).linkAgents, args{"project": "a", "from": "devbox-sg/worker-b", "to": "gpu-188/worker-a"}); err == nil {
		t.Fatal("循环接力边应当被拒绝")
	}

	// 2. Attach an independent peer-review Reviewer planned node to worker-a in one click.
	revRes, err := legacyOperation(t, d, (*op).attachReviewer, args{"project": "a", "agent": "gpu-188/worker-a", "machine": "devbox-sg"})
	must(t, err)
	if !strings.Contains(string(revRes), "plan/rev-") {
		t.Fatalf("应返回预设 Reviewer Key：%s", revRes)
	}

	// 3. Upstream worker-a finishes and emits agent.finished -> auto-messages cross-machine worker-b and launches the independent Reviewer in plan mode.
	event(t, d, "agent.finished", args{"machine_id": "gpu-188", "session_id": "worker-a"})
	if len(f.sent) != 1 || f.sent[0]["machine"] != "devbox-sg" || f.sent[0]["session"] != "worker-b" || !strings.Contains(f.sent[0]["text"], "单测 100% 通过") {
		t.Fatalf("未向跨机下游投喂末轮结论：%+v", f.sent)
	}
	if len(f.starts) != 1 || f.starts[0].Machine != "devbox-sg" || f.starts[0].Mode != "plan" {
		t.Fatalf("未自动以 plan 模式拉起独立 Reviewer：%+v", f.starts)
	}

	// 4. Reviewer finishes with REVIEW: CONFLICT -> writes the conflict flag back to the reviewed Worker and queues a red-light proposal for review.
	reviewerSess := "session1"
	f.replies["devbox-sg/"+reviewerSess] = "REVIEW: CONFLICT\n发现并发边界缺少锁保护，请指挥官拍板。"
	event(t, d, "agent.finished", args{"machine_id": "devbox-sg", "session_id": reviewerSess})

	workerMeta := d.state.For("a").Agents["gpu-188/worker-a"]
	if workerMeta == nil || workerMeta.ReviewVerdict != "conflict" {
		t.Fatalf("互查分歧未回写到 Worker：%+v", workerMeta)
	}
	hasRed := slices.ContainsFunc(d.state.For("a").Pending, func(q *store.Proposal) bool {
		return q.Kind == "red" && strings.Contains(q.Title, "互查发现分歧")
	})
	if !hasRed {
		t.Fatalf("互查分歧未进入红灯批奏折：%+v", d.state.For("a").Pending)
	}
}

func TestV050SharedWorkQueueAndATCSlotConcurrency(t *testing.T) {
	d, f := setup(t)
	f.trackLaunched = true
	f.machines = []hub.Machine{{ID: "gpu-188", Name: "188 重型实验机", Online: true}}
	p := d.state.For("a")
	p.Dirs = []string{"gpu-188:/workspace/exp"}
	p.Settings.Autonomous = true
	p.Settings.Policy = "green"

	// 1. Set ATC concurrency slot limit: max 1 concurrent task on gpu-188.
	_, err := legacyOperation(t, d, (*op).saveATCSlot, args{"project": "a", "id": "gpu-188", "name": "188 重型实验槽位", "kind": "machine", "machine": "gpu-188", "max_slots": "1"})
	must(t, err)

	// 2. Batch-enqueue 3 sub-tasks into the shared work queue (first two do not conflict; the 3rd edits the same file as the 1st).
	itemsJSON := `[
		{"topic":"消融实验","title":"实验A：路由调度","target_files":["internal/router/"]},
		{"topic":"消融实验","title":"实验B：缓存策略","target_files":["internal/cache/"]},
		{"topic":"消融实验","title":"实验C：路由冲突修改","target_files":["internal/router/pool.go"]}
	]`
	_, err = legacyOperation(t, d, (*op).queueAdd, args{"project": "a", "items": itemsJSON})
	must(t, err)

	// 3. One-click batch claim with batch=3:
	//    - Experiment A takes the 1/1 slot and launches immediately;
	//    - Experiment B enters the ATC queue (queued_slot) because gpu-188 slots are full, avoiding overload;
	//    - Experiment C is skipped automatically because its target_files conflict with claimed Experiment A.
	claimRes, err := legacyOperation(t, d, (*op).queueClaim, args{"project": "a", "batch": "3"})
	must(t, err)
	if len(f.starts) != 1 {
		t.Fatalf("ATC 上限 1 时只能启动 1 个，实际启动 %d（响应 %s）", len(f.starts), claimRes)
	}
	if len(d.state.For("a").ATCQueue) != 1 {
		t.Fatalf("实验B 应进入 ATC 排队队列，实际长度 %d", len(d.state.For("a").ATCQueue))
	}
	// Verify Experiment C was not launched and remains open.
	var stByTitle = map[string]string{}
	for _, q := range d.state.For("a").WorkQueue {
		stByTitle[q.Title] = q.Status
	}
	if stByTitle["实验A：路由调度"] != "claimed" || stByTitle["实验B：缓存策略"] != "queued_slot" || stByTitle["实验C：路由冲突修改"] != "open" {
		t.Fatalf("队列状态不符合预期：%+v", stByTitle)
	}

	// 4. Experiment A finishes -> auto-writes back output, marks done, frees the ATC slot, and dequeues Experiment B.
	f.mu.Lock()
	f.sessions[0].State = "idle"
	f.replies = map[string]string{"gpu-188/session1": "实验A 加速 1.9x 达成。"}
	f.mu.Unlock()
	event(t, d, "agent.finished", args{"machine_id": "gpu-188", "session_id": "session1"})

	if len(f.starts) != 2 {
		t.Fatalf("槽位释放后应自动出队启动实验B，实际总启动 %d", len(f.starts))
	}
	if len(d.state.For("a").ATCQueue) != 0 {
		t.Fatalf("ATC 排队应已清空，实际剩 %d", len(d.state.For("a").ATCQueue))
	}
	for _, q := range d.state.For("a").WorkQueue {
		if q.Title == "实验A：路由调度" && (q.Status != "done" || !strings.Contains(q.Output, "1.9x")) {
			t.Fatalf("实验A 产出未回写：%+v", q)
		}
	}
}

func TestV050AntiBureaucracyHaltAndInteractionsGuard(t *testing.T) {
	d, f := setup(t)
	p := d.state.For("a")
	p.Dirs = []string{"lab:/workspace/a"}
	f.sessions = []hub.Session{
		{Machine: "lab", ID: "churn-1", Title: "疑似空转审批会话", State: "needs_you", Cwd: "/workspace/a", PendingInteractions: 2, Updated: f.now.Add(-90 * time.Minute).Format(time.RFC3339)},
	}
	f.interactions = []hub.Interaction{
		{ID: "int-perm", MachineID: "lab", SessionID: "churn-1", Kind: "permission", ToolName: "Bash", Summary: "执行高危生产命令"},
		{ID: "int-q", MachineID: "lab", SessionID: "churn-1", Kind: "question", Summary: "是否按增量模式构建？"},
	}

	// 1. Three consecutive agent.needs_you events -> trigger an anti-bureaucracy churn alert proposal.
	for range 3 {
		event(t, d, "agent.needs_you", args{"machine_id": "lab", "session_id": "churn-1"})
	}
	hasChurnAlarm := slices.ContainsFunc(d.state.For("a").Pending, func(q *store.Proposal) bool {
		return q.Kind == "alarm" && strings.Contains(q.Title, "空转告警")
	})
	if !hasChurnAlarm {
		t.Fatal("连续 3 次 needs_you 应触发反官僚空转告警")
	}

	// 2. Hard-block high-risk permission interaction cards (never approve on behalf); allow safely answering normal question cards.
	if _, err := d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "board", Action: "resolve_interaction",
		Params: json.RawMessage(`{"project":"a","interaction":"int-perm","approve":"true"}`),
	}}); err == nil || !strings.Contains(err.Error(), "原生安全界面") {
		t.Fatalf("permission 权限卡必须硬拦截，实际 err=%v", err)
	}
	_, err := d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "board", Action: "resolve_interaction",
		Params: json.RawMessage(`{"project":"a","interaction":"int-q","feedback":"按增量模式构建"}`),
	}})
	must(t, err)
	if len(f.resolved) != 1 || f.resolved[0]["id"] != "int-q" {
		t.Fatalf("question 交互卡应成功回写：%+v", f.resolved)
	}

	// 3. One-click circuit breaker -> call Hub /interrupt and mark halted.
	_, err = d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "board", Action: "halt_agent",
		Params: json.RawMessage(`{"project":"a","agent":"lab/churn-1"}`),
	}})
	must(t, err)
	if !slices.Contains(f.interrupted, "lab/churn-1") || d.state.For("a").Agents["lab/churn-1"].State != "halted" {
		t.Fatalf("一键熔断未中断会话或未标 halted：interrupted=%+v meta=%+v", f.interrupted, d.state.For("a").Agents["lab/churn-1"])
	}

	// 4. Confirm closeout in 5-second quick review -> increment real delivery output DeliveredCount.
	_, err = d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "board", Action: "accept_agent",
		Params: json.RawMessage(`{"project":"a","agent":"lab/churn-1","note":"确认收口归档"}`),
	}})
	must(t, err)
	raw, err := d.Query(t.Context(), &ext.QueryRequest{
		UIQueryParams: wire.UIQueryParams{Contribution: "board", Query: "workspace", Params: json.RawMessage(`{"project":"a"}`)},
	})
	must(t, err)
	var ws struct {
		Team TeamView `json:"team"`
	}
	must(t, json.Unmarshal(raw.Data, &ws))
	if ws.Team.Metrics.DeliveredCount < 1 {
		t.Fatalf("确认收口后真实交付数应 >= 1，实际 %+v", ws.Team.Metrics)
	}
}

func TestV050MCPToolsAndV040StateCompat(t *testing.T) {
	// 1. Verify lossless auto-loading of 0.4.0 state.json (missing agents/relays/work_queue/atc_slots fields).
	dir := t.TempDir()
	v040State := `{
		"Version": 2,
		"NodeProject": {"n1": "legacy"},
		"Projects": {
			"legacy": {
				"ID": "legacy", "Name": "存量0.4项目", "Status": "active", "Category": "warroom", "Pinned": true,
				"Dirs": ["lab:/repo/legacy"], "LinkedKBProjects": [], "ExternalRefs": [],
				"Settings": {"Policy": "yellow", "Autonomous": true, "Machine": "lab"},
				"Tracks": [{"ID": "tr1", "Name": "旧主线"}],
				"Membership": {"n1": "tr1"},
				"Layout": {"n1": {"x": 120, "y": 80}},
				"Waits": {"n1": {"kind": "time", "waiting_on": "72h灰度"}}
			}
		},
		"Receipts": {},
		"Faults": {}
	}`
	must(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(v040State), 0600))
	st, err := store.Load(dir)
	must(t, err)
	if st.Projects["legacy"] == nil || st.Projects["legacy"].Name != "存量0.4项目" || st.Projects["legacy"].Waits["n1"].WaitingOn != "72h灰度" {
		t.Fatalf("0.4.0 state.json 兼容加载失败：%+v", st.Projects["legacy"])
	}

	d, _ := setup(t)
	for _, action := range strings.Fields("add_agent attach_reviewer link_relay unlink_relay queue_add queue_batch_add queue_claim queue_complete queue_delete save_slot delete_slot drain_atc") {
		if _, err := d.Tool(t.Context(), "describe", []byte(toJSON(dto{"contribution": "projecthub_team", "args": args{"project": "a", "action": action}}))); err == nil {
			t.Fatal("仍可描述", action)
		}
	}
}
