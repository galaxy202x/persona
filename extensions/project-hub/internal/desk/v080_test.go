package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/mcpserver"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

// TestV080OfflineNodeTitleFallbackNoRawUUID fixes bug 1: when backfilling edges on offline historical nodes without a title, fall back to the linked todo title, snapshot/note, or short ID rather than displaying a raw UUID.
func TestV080OfflineNodeTitleFallbackNoRawUUID(t *testing.T) {
	d, f := setup(t)
	p := d.state.For("a")
	p.Settings.Leader = "lead-1"

	uuidTodo := "00001111-2222-3333-4444-555566667777"
	uuidSnap := "11112222-3333-4444-5555-666677778888"
	uuidBare := "9999aaaa-bbbb-cccc-dddd-eeeeffff0001"
	uuidCustom := "abcd1234-5678-90ab-cdef-1234567890ab"

	linkedAt := f.now.Add(-48 * time.Hour)
	f.list = []ext.Todo{
		{
			ID: "td-vec", Title: "训练通用语义检索向量", DirectionID: "lead-1",
			Agents: []ext.TodoAgent{{MachineID: "worker-1", SessionID: uuidTodo, LinkedAt: linkedAt}},
		},
		{
			ID: "td-snap", Title: uuidSnap, DirectionID: "lead-1", // The todo title itself is a raw UUID, so fall back to the TodoAgent.Title snapshot.
			Agents: []ext.TodoAgent{{MachineID: "worker-1", SessionID: uuidSnap, Title: "历史快照特征回溯", LinkedAt: linkedAt}},
		},
	}

	// Backfill parent-child links via bind_agents without passing title (except explicitly for uuidCustom), while all sessions are offline and absent from f.sessions.
	rawItems := toJSON([]map[string]string{
		{"machine": "worker-1", "session": uuidCustom, "title": "显式命名上游任务"},
		{"machine": "worker-1", "session": uuidTodo, "parent_key": "worker-1/" + uuidCustom},
		{"machine": "worker-1", "session": uuidSnap, "parent_key": "worker-1/" + uuidTodo},
		{"machine": "worker-1", "session": uuidBare, "parent_key": "worker-1/" + uuidSnap},
	})
	_, err := d.Tool(t.Context(), "do", []byte(toJSON(dto{
		"contribution": "projecthub_team",
		"request_id":   "req-offline-titles",
		"args":         args{"action": "bind_agents", "project": "a", "items": rawItems},
	})))
	must(t, err)

	var ws struct {
		Team TeamView `json:"team"`
	}
	must(t, json.Unmarshal([]byte(queryJSON(t, d, "workspace", args{"project": "a"})), &ws))

	byKey := map[string]TeamAgentNode{}
	for _, n := range ws.Team.Agents {
		byKey[n.Key] = n
	}
	if got := byKey["worker-1/"+uuidCustom].Title; got != "显式命名上游任务" {
		t.Fatalf("显式标题应保留，实际 %q", got)
	}
	if got := byKey["worker-1/"+uuidTodo].Title; got != "训练通用语义检索向量" {
		t.Fatalf("离线无 title 节点应优先回退关联待办中文标题，实际 %q", got)
	}
	if got := byKey["worker-1/"+uuidSnap].Title; got != "历史快照特征回溯" {
		t.Fatalf("待办标题为裸 UUID 时应回退 TodoAgent 历史快照标题，实际 %q", got)
	}
	if got := byKey["worker-1/"+uuidBare].Title; got == uuidBare || !strings.Contains(got, "9999aaaa") {
		t.Fatalf("全无标题信息的离线 UUID 节点应兜底短 ID 而非完整裸 UUID，实际 %q", got)
	}
}

// TestV080CanvasLinkDoesNotPolluteUpdatedAtOrOutcomesOrder fixes bug 2: backfilling links must never overwrite business UpdatedAt, so old tasks do not float to the top of digest.outcomes.
func TestV080CanvasLinkDoesNotPolluteUpdatedAtOrOutcomesOrder(t *testing.T) {
	d, f := setup(t)
	p := d.state.For("a")
	p.Settings.Leader = "lead-1"

	oldDone := f.now.Add(-10 * 24 * time.Hour) // Old task from 10 days ago.
	newDone := f.now.Add(-20 * time.Minute)    // New task completed 20 minutes ago.
	oldLinked := f.now.Add(-11 * 24 * time.Hour)
	newLinked := f.now.Add(-2 * time.Hour)

	f.list = []ext.Todo{
		{
			ID: "td-old", Title: "十天前历史老任务", DirectionID: "lead-1",
			DoneAt: &oldDone, DoneReason: "十天前交付", UpdatedAt: oldDone,
			Agents: []ext.TodoAgent{{MachineID: "gpu-1", SessionID: "s-old", LinkedAt: oldLinked, ReleasedAt: &oldDone}},
		},
		{
			ID: "td-new", Title: "刚刚完成的最新成果", DirectionID: "lead-1",
			DoneAt: &newDone, DoneReason: "刚刚交付", UpdatedAt: newDone,
			Agents: []ext.TodoAgent{{MachineID: "gpu-1", SessionID: "s-new", LinkedAt: newLinked, ReleasedAt: &newDone}},
		},
	}
	f.sessions = []hub.Session{
		{Machine: "gpu-1", ID: "s-new", Title: "刚刚完成的最新成果", State: "idle", Updated: newDone.Format(time.RFC3339)},
	}
	// s-old is offline and initially unpinned; backfill its parent-child link now via pinSession / bind_agents.
	_, err := d.Tool(t.Context(), "do", []byte(toJSON(dto{
		"contribution": "projecthub_team",
		"request_id":   "req-pin-old",
		"args": args{
			"action":  "bind_agents",
			"project": "a",
			"items":   `[{"machine":"gpu-1","session":"s-old","parent_key":"gpu-1/s-root"}]`,
		},
	})))
	must(t, err)

	// Verify AgentMeta.UpdatedAt is not overwritten with now and only LayoutUpdatedAt is updated.
	metaOld := d.state.For("a").Agents["gpu-1/s-old"]
	if !metaOld.UpdatedAt.IsZero() || !metaOld.CreatedAt.IsZero() || metaOld.LayoutUpdatedAt.IsZero() {
		t.Fatalf("pinSession 不应硬填业务 UpdatedAt/CreatedAt，只应写 LayoutUpdatedAt：%+v", metaOld)
	}

	var ws struct {
		Digest DigestView `json:"digest"`
		Team   TeamView   `json:"team"`
	}
	must(t, json.Unmarshal([]byte(queryJSON(t, d, "workspace", args{"project": "a"})), &ws))

	if len(ws.Digest.Outcomes) < 2 {
		t.Fatalf("期望至少 2 条成果，实际 %+v", ws.Digest.Outcomes)
	}
	if ws.Digest.Outcomes[0].Agent != "gpu-1/s-new" {
		t.Fatalf("最新成果应稳居 digest.outcomes 第 1 位，老任务补线不应抢占前排：%+v", ws.Digest.Outcomes)
	}
	if ws.Digest.Outcomes[1].Agent != "gpu-1/s-old" {
		t.Fatalf("历史老任务应排在后面：%+v", ws.Digest.Outcomes)
	}
}

// TestV080LinkedAtHandoffOrderAndFullCausalEdges fixes bug 3: order multi-session handoffs for the same todo by ascending linked_at to prevent inversion, and wire all genuine structured causal edges (zero false edges / zero lead edges).
func TestV080LinkedAtHandoffOrderAndFullCausalEdges(t *testing.T) {
	d, f := setup(t)
	f.leaders = []ext.Leader{
		{ID: "lead-1", Title: "方向总控主管", Project: "a", MachineID: "gpu-1", SessionID: "sess-lead"},
	}
	p := d.state.For("a")
	p.Dirs = []string{"gpu-1:/repo/proj"}
	p.Settings.Leader = "lead-1"
	p.Settings.LeaderMachine = "gpu-1"
	p.Settings.LeaderSession = "sess-lead"

	t10 := f.now.Add(-6 * time.Hour)
	t11 := f.now.Add(-5 * time.Hour)
	t12 := f.now.Add(-4 * time.Hour)
	t14 := f.now.Add(-1 * time.Hour) // Earlier-linked s-first actually has a later updated_at.

	// Build realistic raw Hub /api/v1/todos JSON containing linked_at, released_at, continues, lineage, after, part_of, split_from, merged_into, and consume/rework markers with full-width colons.
	rawTodo := func(v map[string]any) json.RawMessage {
		b, err := json.Marshal(v)
		must(t, err)
		return b
	}
	f.rawTodos = []json.RawMessage{
		rawTodo(map[string]any{
			"id": "td-multi", "title": "多段续接任务", "direction_id": "lead-1",
			"agents": []map[string]any{
				// Intentionally place entries in reverse order in JSON and give s-first a later session.updated_at than s-second to verify ordering still strictly follows linked_at (s-first -> s-second).
				{"machine_id": "gpu-1", "session_id": "s-second", "linked_at": t11.Format(time.RFC3339)},
				{"machine_id": "gpu-1", "session_id": "s-first", "linked_at": t10.Format(time.RFC3339), "released_at": t11.Format(time.RFC3339)},
			},
		}),
		rawTodo(map[string]any{
			"id": "td-cont", "title": "通过 continues 续接的新待办", "direction_id": "lead-1",
			"continues": "td-multi",
			"agents":    []map[string]any{{"machine_id": "gpu-1", "session_id": "s-cont", "linked_at": t12.Format(time.RFC3339)}},
		}),
		rawTodo(map[string]any{
			"id": "td-lineage", "title": "通过 lineage 续接的新待办", "direction_id": "lead-1",
			"lineage": []map[string]any{
				{"todo_id": "td-cont", "superseded_by": "td-lineage"},
				{"todo_id": "td-lineage", "continues": "td-cont"},
			},
			"agents": []map[string]any{{"machine_id": "gpu-1", "session_id": "s-lin", "linked_at": t14.Format(time.RFC3339)}},
		}),
		rawTodo(map[string]any{
			"id": "td-merged", "title": "被归并的分支待办", "direction_id": "lead-1",
			"merged_into": "td-lineage",
			"agents":      []map[string]any{{"machine_id": "gpu-1", "session_id": "s-merged", "linked_at": t11.Format(time.RFC3339)}},
		}),
		rawTodo(map[string]any{
			"id": "td-cn-ref", "title": "消费上游产物的下游任务", "direction_id": "lead-1",
			"notes":  "本步直接 消费：td-cont 并汇总结果",
			"agents": []map[string]any{{"machine_id": "gpu-1", "session_id": "s-consume", "linked_at": t14.Format(time.RFC3339)}},
		}),
	}

	f.sessions = []hub.Session{
		{Machine: "gpu-1", ID: "sess-lead", Title: "方向总控主管", State: "working", Cwd: "/repo/proj", Updated: t14.Format(time.RFC3339)},
		// s-first has updated_at=t14 (later than s-second's t12), but linked_at=t10 < t11.
		{Machine: "gpu-1", ID: "s-first", Title: "第一段执行", State: "idle", Cwd: "/repo/proj", Updated: t14.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-second", Title: "第二段续接", State: "working", Cwd: "/repo/proj", Updated: t12.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-cont", Title: "续接新待办会话", State: "idle", Cwd: "/repo/proj", Updated: t12.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-lin", Title: "Lineage 续接会话", State: "working", Cwd: "/repo/proj", Updated: t14.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-merged", Title: "归并来源会话", State: "idle", Cwd: "/repo/proj", Updated: t11.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-consume", Title: "消费产物会话", State: "working", Cwd: "/repo/proj", Updated: t14.Format(time.RFC3339)},
		// Native session parent_session_id derivation (non-lead -> auto-connect derive edge; pointing to lead -> never connect).
		{Machine: "gpu-1", ID: "s-sub", Title: "子代理派生会话", ParentSessionID: "s-second", State: "working", Cwd: "/repo/proj", Updated: t14.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-from-lead", Title: "主管直开会话", ParentSessionID: "sess-lead", State: "working", Cwd: "/repo/proj", Updated: t14.Format(time.RFC3339)},
		// Independent parallel tasks in the same directory -> must never generate a false edge.
		{Machine: "gpu-1", ID: "s-indep-x", Title: "独立并行X", State: "idle", Cwd: "/repo/proj", Updated: t10.Format(time.RFC3339)},
		{Machine: "gpu-1", ID: "s-indep-y", Title: "独立并行Y", State: "working", Cwd: "/repo/proj", Updated: t12.Format(time.RFC3339)},
	}

	var ws struct {
		Team TeamView `json:"team"`
	}
	must(t, json.Unmarshal([]byte(queryJSON(t, d, "workspace", args{"project": "a"})), &ws))

	hasEdge := func(from, to, kind string) bool {
		return slices.ContainsFunc(ws.Team.Edges, func(e TeamEdge) bool {
			return e.From == from && e.To == to && e.Kind == kind
		})
	}
	// 1. Multi-session ordering within the same todo by ascending linked_at: s-first -> s-second (must never invert to s-second -> s-first).
	if !hasEdge("gpu-1/s-first", "gpu-1/s-second", "handoff") {
		t.Fatalf("同待办多会话应按 linked_at 升序连 s-first -> s-second：%v", ws.Team.Edges)
	}
	if hasEdge("gpu-1/s-second", "gpu-1/s-first", "handoff") {
		t.Fatalf("同待办多会话续接箭头发生倒置：%v", ws.Team.Edges)
	}
	// 2. continues, lineage, merged_into, full-width-colon consume markers, and non-lead parent_session_id are all auto-linked.
	if !hasEdge("gpu-1/s-second", "gpu-1/s-cont", "handoff") {
		t.Fatalf("缺少 continues 自动续接边：%v", ws.Team.Edges)
	}
	if !hasEdge("gpu-1/s-cont", "gpu-1/s-lin", "handoff") {
		t.Fatalf("缺少 lineage 自动续接边：%v", ws.Team.Edges)
	}
	if !hasEdge("gpu-1/s-merged", "gpu-1/s-lin", "handoff") {
		t.Fatalf("缺少 merged_into 合并归并边：%v", ws.Team.Edges)
	}
	if !hasEdge("gpu-1/s-cont", "gpu-1/s-consume", "handoff") {
		t.Fatalf("缺少中文冒号「消费：」自动边：%v", ws.Team.Edges)
	}
	if !hasEdge("gpu-1/s-second", "gpu-1/s-sub", "derive") {
		t.Fatalf("缺少原生 parent_session_id 派生子会话边：%v", ws.Team.Edges)
	}
	// 3. Enforce subtraction guardrails: lead never enters the graph or gets edges, and independent same-directory sessions get zero false edges.
	for _, e := range ws.Team.Edges {
		if e.From == "gpu-1/sess-lead" || e.To == "gpu-1/sess-lead" {
			t.Fatalf("方向主管绝不应出现连线（含 parent_session_id 指向主管）：%+v", e)
		}
		if (e.From == "gpu-1/s-indep-x" && e.To == "gpu-1/s-indep-y") || (e.From == "gpu-1/s-indep-y" && e.To == "gpu-1/s-indep-x") {
			t.Fatalf("同目录独立会话绝不应生成假边：%+v", e)
		}
	}
}

// TestV080ExternalMCPWriteHotReloadAndInvalidate verifies that external writes from project-hub mcp are immediately visible to Desk reads and trigger Invalidate via CheckExternalChanges.
func TestV080ExternalMCPWriteHotReloadAndInvalidate(t *testing.T) {
	d, f := setup(t)
	var invalidations atomic.Int32
	d.invalidate = func() { invalidations.Add(1) }

	// Flush state.json once so Desk holds an explicit baseline stamp.
	do(t, d, "record", args{"column": "facts", "title": "初始事实", "content": "基准落盘"})
	invalidations.Store(0)

	// External project-hub mcp process invokes canvas_link and local_prefs on the same d.dir (bypassing Desk memory).
	var in, out bytes.Buffer
	in.WriteString(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"canvas_link","arguments":{"project":"a","items":[{"machine":"lab","session":"ext-p","title":"外部父节点"},{"machine":"lab","session":"ext-c","title":"外部子节点","parent_key":"lab/ext-p"}]}}}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"local_prefs","arguments":{"last_subview":"knowledge","topology_mode":"list"}}}` + "\n")
	must(t, mcpserver.Serve(context.Background(), &in, &out, d.dir, func() time.Time { return f.now }))

	// 1. Without restarting Desk, querying workspace immediately reflects the externally written links, titles, and preferences.
	var ws struct {
		Team    TeamView      `json:"team"`
		UIPrefs store.UIPrefs `json:"ui_prefs"`
	}
	must(t, json.Unmarshal([]byte(queryJSON(t, d, "workspace", args{"project": "a"})), &ws))
	if !slices.ContainsFunc(ws.Team.Edges, func(e TeamEdge) bool {
		return e.From == "lab/ext-p" && e.To == "lab/ext-c" && e.Kind == "derive"
	}) {
		t.Fatalf("Desk 未热重载外部 project-hub mcp 写入的画布连线：%v", ws.Team.Edges)
	}
	if ws.UIPrefs.LastSubview != "knowledge" || ws.UIPrefs.TopologyMode != "list" {
		t.Fatalf("Desk 未热重载外部 local_prefs 写入的偏好：%+v", ws.UIPrefs)
	}

	// 2. Periodic CheckExternalChanges detects the external change, triggers one UI Invalidate, and then stays quiet.
	if !d.CheckExternalChanges() || invalidations.Load() != 1 {
		t.Fatalf("CheckExternalChanges 未触发外部变更 Invalidate：count=%d", invalidations.Load())
	}
	if d.CheckExternalChanges() || invalidations.Load() != 1 {
		t.Fatalf("无新外部写入时不应重复触发 Invalidate：count=%d", invalidations.Load())
	}
}
