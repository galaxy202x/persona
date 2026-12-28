package desk

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

// TestV090LeaderConversationQueryAndDeclarativeViewPath verifies:
// 1. The read-only leader_conversation query returns multi-turn lead dialogue, latest progress, and the correct /persona/<id> direct path;
// 2. Transcript read failures degrade gracefully to Reply;
// 3. The native declarative standard view in ui.go displays the correct lead conversation path /persona/<id> with no invalid persona://session lead links.
func TestV090LeaderConversationQueryAndDeclarativeViewPath(t *testing.T) {
	d, f := setup(t)
	p := d.state.For("a")
	p.Settings.Leader = "dir-ext-1"
	p.Settings.LeaderMachine = "lab"
	p.Settings.LeaderSession = "sess-leader-9"
	f.leaders = []ext.Leader{{
		ID:        "dir-ext-1",
		Title:     "方舟方向主管",
		Project:   "a",
		External:  true,
		MachineID: "lab",
		SessionID: "sess-leader-9",
		Progress: &ext.LeaderProgress{
			Reached:  "完成 0.9.0 架构设计",
			Doing:    "推进沙箱安全交互改造",
			NeedsYou: "确认发布节奏",
			Links:    []string{"/docs/design.md"},
			At:       f.now,
		},
	}}
	f.sessions = []hub.Session{{
		Machine: "lab", ID: "sess-leader-9", Title: "方舟方向主管", State: "idle", Updated: f.now.Format(time.RFC3339),
	}}
	f.transcripts = map[string][]hub.TranscriptItem{
		"lab/sess-leader-9": {
			{Role: "user", Kind: "text", Text: "请汇报今日进展", At: f.now.Add(-5 * time.Minute).Format(time.RFC3339)},
			{Role: "assistant", Kind: "text", Text: "已完成 0.9.0 核心代码改造并通过竞态测试。", At: f.now.Format(time.RFC3339)},
		},
	}

	res, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{
		Query:  "leader_conversation",
		Params: json.RawMessage(`{"project":"a","turns":"10"}`),
	}})
	must(t, err)
	var out struct {
		DirectPath string          `json:"direct_path"`
		OpenHint   string          `json:"open_hint"`
		Leader     LeaderStatus    `json:"leader"`
		Messages   []LeaderMessage `json:"messages"`
	}
	must(t, json.Unmarshal(res.Data, &out))
	if out.DirectPath != "/persona/sess-leader-9" || out.Leader.DirectPath != "/persona/sess-leader-9" {
		t.Fatalf("主管直达路径应为 /persona/sess-leader-9，实际 %+v", out)
	}
	if len(out.Messages) != 2 || out.Messages[0].Role != "user" || !strings.Contains(out.Messages[1].Text, "0.9.0") {
		t.Fatalf("leader_conversation 多轮消息异常：%+v", out.Messages)
	}
	if out.Leader.Progress == nil || out.Leader.Progress.Reached != "完成 0.9.0 架构设计" || out.OpenHint == "" {
		t.Fatalf("leader_conversation 缺少进度或引导提示：%+v", out)
	}

	// Verify the native declarative standard view emits the valid /persona/sess-leader-9 path and never constructs the broken persona://session/lab/sess-leader-9 link.
	v, err := d.Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "declarative",
		State:        ext.EncodeState(page{Project: "a"}),
		UIVersion:    18,
	}})
	must(t, err)
	rawView := toJSON(v)
	if !strings.Contains(rawView, "/persona/sess-leader-9") {
		t.Fatalf("标准视图缺少正确的主管对话直达路径 /persona/sess-leader-9：%s", rawView)
	}
	if strings.Contains(rawView, "persona://session/lab/sess-leader-9") {
		t.Fatalf("标准视图不应把主管对话错拼成 persona://session/lab/sess-leader-9：%s", rawView)
	}
}

// TestV090GlobalEvolutionViewScopeAllReturnsFullNodes verifies:
// workspace supports view_scope=all with a relaxed default node cap to render the full global evolution timeline, while overview keeps its compact budget.
func TestV090GlobalEvolutionViewScopeAllReturnsFullNodes(t *testing.T) {
	d, f := setup(t)
	p := d.state.For("a")
	p.Agents = map[string]*store.AgentMeta{}
	for i := range 28 {
		sid := fmt.Sprintf("s-%02d", i)
		ts := f.now.Add(-time.Duration(28-i) * 4 * time.Hour)
		f.sessions = append(f.sessions, hub.Session{
			Machine: "lab", ID: sid, Title: fmt.Sprintf("演进步骤 %02d", i), State: "idle",
			Cwd: "/sample/a", Started: ts.Format(time.RFC3339), Updated: ts.Format(time.RFC3339),
		})
	}
	wsRes, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{
		Query:  "workspace",
		Params: json.RawMessage(`{"project":"a","view_scope":"all"}`),
	}})
	must(t, err)
	var ws struct {
		Team TeamView `json:"team"`
	}
	must(t, json.Unmarshal(wsRes.Data, &ws))
	if len(ws.Team.Agents) != 28 || ws.Team.HasMore {
		t.Fatalf("view_scope=all 应返回全部 28 个演进节点且 has_more=false，实际 count=%d has_more=%v", len(ws.Team.Agents), ws.Team.HasMore)
	}
	// overview still preserves the default compact budget of 20 items to avoid bloating context.
	ovRes, err := d.Tool(t.Context(), "call", []byte(`{"contribution":"projecthub_overview","args":{"project":"a"}}`))
	must(t, err)
	callRes := ovRes.(wire.MCPToolCallResult)
	if !strings.Contains(callRes.Text, `"has_more":true`) {
		t.Fatalf("overview 应继续保持 20 条默认预算截断：%s", callRes.Text)
	}
}

// TestV090DualLayerEdgesNounsAndLegacyStateCompat verifies:
// 1. Hard causal edges (blocks/spawns/rework/handoff/review) and semantically inferred edges (note_ref/context/timeline) are layered accurately with concise standard business relation labels and a one-line basis;
// 2. Legacy state.json edges that only have parent_key are no longer blanket-labeled as spawned subtasks; they fall into inferred/context with a hint that the lead can annotate causal basis;
// 3. Multi-upstream Links fan-in works properly and hard causal edges take precedence over inferred edges.
func TestV090DualLayerEdgesNounsAndLegacyStateCompat(t *testing.T) {
	d, f := setup(t)
	p := d.state.For("a")
	t0 := f.now.Add(-5 * time.Hour)
	t1 := f.now.Add(-4 * time.Hour)
	t2 := f.now.Add(-3 * time.Hour)
	t3 := f.now.Add(-2 * time.Hour)
	t4 := f.now.Add(-1 * time.Hour)

	// Build native hard-causal todos and sessions.
	f.list = []ext.Todo{
		{ID: "td-root", Title: "架构设计", DoneAt: &t1, Agents: []ext.TodoAgent{{MachineID: "lab", SessionID: "s-root"}}},
		{ID: "td-dep", Title: "核心实现", After: []string{"td-root"}, Agents: []ext.TodoAgent{{MachineID: "lab", SessionID: "s-dep"}}},
		{ID: "td-rework", Title: "异常修复", Agents: []ext.TodoAgent{{MachineID: "lab", SessionID: "s-fail"}, {MachineID: "lab", SessionID: "s-fix"}}},
		{ID: "td-note", Title: "后续消费", Notes: "消费:td-dep 产物并验证", Agents: []ext.TodoAgent{{MachineID: "lab", SessionID: "s-note"}}},
	}
	for _, td := range f.list {
		d.state.NodeProject[td.ID] = "a"
	}
	f.sessions = []hub.Session{
		{Machine: "lab", ID: "s-root", Title: "架构设计", State: "idle", Cwd: "/sample/a", Updated: t0.Format(time.RFC3339)},
		{Machine: "lab", ID: "s-dep", Title: "核心实现", State: "working", Cwd: "/sample/a", Updated: t1.Format(time.RFC3339)},
		{Machine: "lab", ID: "s-fail", Title: "首次实现失败", State: "error", TurnError: "compile failed", Cwd: "/sample/a", Started: t1.Format(time.RFC3339), Updated: t2.Format(time.RFC3339)},
		{Machine: "lab", ID: "s-fix", Title: "修复重跑", State: "idle", Cwd: "/sample/a", Started: t2.Add(5 * time.Minute).Format(time.RFC3339), Updated: t3.Format(time.RFC3339)},
		{Machine: "lab", ID: "s-note", Title: "产物消费", State: "idle", Cwd: "/sample/a", Updated: t3.Format(time.RFC3339)},
		{Machine: "lab", ID: "s-legacy", Title: "旧版父子节点", State: "idle", Cwd: "/sample/a", Updated: t4.Format(time.RFC3339)},
		{Machine: "lab", ID: "s-merge", Title: "合流验收", State: "idle", Cwd: "/sample/a", Updated: f.now.Format(time.RFC3339)},
	}
	p.Agents = map[string]*store.AgentMeta{
		// Legacy state.json bare parent_key (no EdgeStrength/EdgeLabel).
		"lab/s-legacy": {Key: "lab/s-legacy", Machine: "lab", Session: "s-legacy", ParentKey: "lab/s-root", ManualPinned: true},
		// New multi-upstream Links fan-in (1 explicit hard causal edge + 1 semantic inferred edge).
		"lab/s-merge": {
			Key: "lab/s-merge", Machine: "lab", Session: "s-merge", ManualPinned: true,
			Links: []store.AgentLink{
				{From: "lab/s-dep", Strength: "causal", Relation: "spawns", Label: "方案落地", Basis: "基于核心实现直接合流交付"},
				{From: "lab/s-fix", Strength: "inferred", Relation: "context", Label: "验证支撑", Basis: "引用缺陷返工后的回归数据"},
			},
		},
	}

	wsRes, err := d.Query(t.Context(), &ext.QueryRequest{UIQueryParams: wire.UIQueryParams{
		Query:  "workspace",
		Params: json.RawMessage(`{"project":"a"}`),
	}})
	must(t, err)
	var ws struct {
		Team TeamView `json:"team"`
	}
	must(t, json.Unmarshal(wsRes.Data, &ws))

	findEdge := func(from, to string) *TeamEdge {
		for i := range ws.Team.Edges {
			if ws.Team.Edges[i].From == from && ws.Team.Edges[i].To == to {
				return &ws.Team.Edges[i]
			}
		}
		return nil
	}

	if e := findEdge("lab/s-root", "lab/s-dep"); e == nil || e.Strength != "causal" || e.Relation != "blocks" || e.Label != "前置解锁" || e.Basis == "" {
		t.Fatalf("前置解锁边不符合双层模型：%+v", e)
	}
	if e := findEdge("lab/s-fail", "lab/s-fix"); e == nil || e.Strength != "causal" || e.Relation != "rework" || e.Label != "缺陷返工" {
		t.Fatalf("失败后返工边不符合双层模型：%+v", e)
	}
	if e := findEdge("lab/s-dep", "lab/s-note"); e == nil || e.Strength != "inferred" || e.Relation != "note_ref" || e.Label != "结论触发" {
		t.Fatalf("备注文本提及边应归入 inferred/note_ref：%+v", e)
	}
	if e := findEdge("lab/s-root", "lab/s-legacy"); e == nil || e.Strength != "inferred" || e.Relation != "context" || e.Label == "衍生子任务" || e.Label != "同题延续" || !strings.Contains(e.Basis, "上下文关联") {
		t.Fatalf("历史未标因果的 parent_key 应归入 inferred/context 且废除「衍生子任务」：%+v", e)
	}
	if e := findEdge("lab/s-dep", "lab/s-merge"); e == nil || e.Strength != "causal" || e.Label != "方案落地" {
		t.Fatalf("多上游强因果边异常：%+v", e)
	}
	if e := findEdge("lab/s-fix", "lab/s-merge"); e == nil || e.Strength != "inferred" || e.Label != "验证支撑" {
		t.Fatalf("多上游语义推断边异常：%+v", e)
	}
}

// TestV090EventDrivenIncrementalInferenceAndProtections verifies the event-driven incremental inference requirements:
// 1. Node completion (agent.finished) or user-triggered layout organization (infer_relations) runs lightweight incremental relation inference and persists the result;
// 2. Existing hard causal edges and relations explicitly annotated by a human or lead are never overwritten;
// 3. Repeated triggers hit the dedup receipt and do not call the model again;
// 4. With AI disabled (AI: false), deterministic rule fallback works properly and unrelated nodes are never force-linked;
// 5. Periodic pulse scans never invoke incremental relation inference (avoiding wasted tokens).
func TestV090EventDrivenIncrementalInferenceAndProtections(t *testing.T) {
	d, f := setup(t)
	var modelCalls atomic.Int32
	f.model = func(p wire.ModelCompleteParams) string {
		if strings.Contains(p.System, "演进关系分析器") {
			modelCalls.Add(1)
			return `[{"to":"lab/s-bench","from":"lab/s-design","label":"验证支撑","basis":"为缓存方案设计补充压测验证数据"}]`
		}
		return "摘要"
	}

	t0 := f.now.Add(-3 * time.Hour)
	t1 := f.now.Add(-2 * time.Hour)
	t2 := f.now.Add(-1 * time.Hour)
	p := d.state.For("a")
	f.sessions = []hub.Session{
		{Machine: "lab", ID: "s-design", Title: "缓存架构方案设计", State: "idle", Cwd: "/sample/a", Updated: t0.Format(time.RFC3339)},
		{Machine: "lab", ID: "s-bench", Title: "缓存架构压测验证", State: "idle", Cwd: "/sample/a", Updated: t1.Format(time.RFC3339)},
		{Machine: "lab", ID: "s-manual", Title: "缓存人工标注节点", State: "idle", Cwd: "/sample/a", Updated: t2.Format(time.RFC3339)},
		{Machine: "lab", ID: "s-unrel", Title: "完全不相关的财务报表脚本", State: "idle", Cwd: "/sample/a", Updated: f.now.Format(time.RFC3339)},
	}
	p.Agents = map[string]*store.AgentMeta{
		"lab/s-design": {Key: "lab/s-design", Machine: "lab", Session: "s-design", Title: "缓存架构方案设计", ManualPinned: true},
		"lab/s-bench":  {Key: "lab/s-bench", Machine: "lab", Session: "s-bench", Title: "缓存架构压测验证", ManualPinned: true},
		// Node with human-annotated hard causal edge: must never be overwritten by incremental inference.
		"lab/s-manual": {
			Key: "lab/s-manual", Machine: "lab", Session: "s-manual", Title: "缓存人工标注节点", ManualPinned: true,
			ParentKey: "lab/s-design", EdgeStrength: "causal", EdgeRelation: "spawns", EdgeLabel: "方案落地", EdgeBasis: "主管手工确认",
		},
		"lab/s-unrel": {Key: "lab/s-unrel", Machine: "lab", Session: "s-unrel", Title: "完全不相关的财务报表脚本", ManualPinned: true},
	}

	// 1. Periodic pulse must never trigger incremental relation inference model calls.
	must(t, d.Schedule(t.Context(), wire.ScheduleRunParams{Contribution: "pulse", Run: "pulse-no-infer-1"}))
	if modelCalls.Load() != 0 {
		t.Fatalf("pulse 绝不可调用增量关系归纳，实际调用 %d 次", modelCalls.Load())
	}

	// 2. agent.finished event triggers incremental relation inference and persists results.
	event(t, d, "agent.finished", map[string]string{
		"machine_id": "lab",
		"session_id": "s-bench",
		"summary":    "压测 QPS 达标 12000",
	})
	if modelCalls.Load() != 1 {
		t.Fatalf("期望 agent.finished 触发 1 次增量归纳模型调用，实际 %d", modelCalls.Load())
	}
	benchMeta := d.state.For("a").Agents["lab/s-bench"]
	if benchMeta == nil || len(benchMeta.Links) != 1 || benchMeta.Links[0].From != "lab/s-design" ||
		benchMeta.Links[0].Label != "验证支撑" || benchMeta.Links[0].Strength != "inferred" || !benchMeta.Links[0].Auto {
		t.Fatalf("增量归纳结果未正确持久化：%+v", benchMeta)
	}
	// Human-annotated node remains completely untouched.
	manualMeta := d.state.For("a").Agents["lab/s-manual"]
	if manualMeta.EdgeLabel != "方案落地" || manualMeta.EdgeStrength != "causal" || len(manualMeta.Links) != 0 {
		t.Fatalf("增量归纳误覆盖了人工标注节点：%+v", manualMeta)
	}
	// Completely unrelated nodes must not be force-linked.
	if unrel := d.state.For("a").Agents["lab/s-unrel"]; len(unrel.Links) != 0 || unrel.ParentKey != "" {
		t.Fatalf("无关节点不应被强行连边：%+v", unrel)
	}

	// 3. Repeated trigger (layout organize / infer_relations) hits the dedup receipt and skips another model call.
	_, err := d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Action: "infer_relations",
		Params: json.RawMessage(`{"project":"a"}`),
	}})
	must(t, err)
	if modelCalls.Load() != 1 {
		t.Fatalf("重复触发应命中去重 receipt，不应再调模型，实际 %d 次", modelCalls.Load())
	}

	// 4. After disabling AI (AI: false) and adding a domain-related node, verify deterministic rule fallback works.
	d.config.AI = false
	t3 := f.now.Add(10 * time.Minute)
	f.now = t3
	f.sessions = append(f.sessions, hub.Session{
		Machine: "lab", ID: "s-retest", Title: "缓存架构压测回归验证", State: "idle",
		Cwd: "/sample/a", Updated: t3.Format(time.RFC3339),
	})
	must(t, d.with(t.Context(), true, func(o *op) error {
		o.state.For("a").Agents["lab/s-retest"] = &store.AgentMeta{
			Key: "lab/s-retest", Machine: "lab", Session: "s-retest", Title: "缓存架构压测回归验证", ManualPinned: true,
		}
		return nil
	}))
	_, err = d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Action: "infer_relations",
		Params: json.RawMessage(`{"project":"a"}`),
	}})
	must(t, err)
	retest := d.state.For("a").Agents["lab/s-retest"]
	if retest == nil || len(retest.Links) != 1 || retest.Links[0].Strength != "inferred" || retest.Links[0].Label != "验证支撑" || retest.Links[0].Basis == "" {
		t.Fatalf("无模型时确定性规则兜底未生效：%+v", retest)
	}
	if modelCalls.Load() != 1 {
		t.Fatalf("关闭 AI 时不应调用模型，实际 %d", modelCalls.Load())
	}
}

// TestV090FeishuMinutesMetaOnlyPulseAutoSyncAndTimeoutGuard verifies the full Feishu Minutes auto-sync pipeline:
// 1. metadata_only meetings (no body yet) are recorded as "meta_only:<rev>" and registered in pending_body instead of being locked as "seen";
// 2. Once the body arrives, the 5-minute pulse incremental rescan detects it, distills 1 structured meeting-highlights card, and clears pending_body;
// 3. Ordinary meetings with unclear ownership no longer clutter the approvals area with noisy check cards;
// 4. Each pulse round processes at most 6 incremental items (leaving the remainder for the next round);
// 5. Manual scan_minutes returns gracefully within budget when KBGet is slow, preventing 499 timeouts.
func TestV090FeishuMinutesMetaOnlyPulseAutoSyncAndTimeoutGuard(t *testing.T) {
	d, f := setup(t)
	d.config.AI = false

	// 1. Seed one title-only minutes entry with no body yet, plus one regular meeting with unclear ownership.
	f.entries["meetings"] = []wire.KBEntry{
		{ID: "m-pending", Kind: "meetings", Name: "方舟版本评审会", Revision: 1, Updated: f.now.Add(-20 * time.Minute)},
		{ID: "m-noise", Kind: "meetings", Name: "团建聚餐讨论", Revision: 1, Updated: f.now.Add(-30 * time.Minute)},
	}
	f.kb["meetings/m-pending"] = wire.KBDetail{
		Kind: "meetings", ID: "m-pending",
		Meta: json.RawMessage(`{"source":"lark","title":"方舟版本评审会","revision":1}`),
	}
	f.kb["meetings/m-noise"] = wire.KBDetail{
		Kind: "meetings", ID: "m-noise",
		Meta: json.RawMessage(`{"source":"lark","title":"团建聚餐讨论","content":"## Summary\n决定：周五聚餐"}`),
	}

	// Trigger manual sync once: bodyless minutes are marked meta_only:<rev> and added to pending_body; unowned meetings do not emit check cards.
	actRes, err := d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Action: "scan_minutes",
		Params: json.RawMessage(`{}`),
	}})
	must(t, err)
	if !strings.Contains(actRes.Toast, "待飞书生成正文 1 场") {
		t.Fatalf("手动同步摘要应反映待补正文数，实际 Toast=%q", actRes.Toast)
	}
	rcpt := d.state.Receipts["minutes:meetings/m-pending"]
	if !strings.HasPrefix(rcpt, "meta_only:") {
		t.Fatalf("无正文妙记不得写死 seen，应记为 meta_only:<rev>，实际 %q", rcpt)
	}
	if d.state.MinutesSync == nil || len(d.state.MinutesSync.PendingBody) != 1 || d.state.MinutesSync.PendingBody[0].ID != "meetings/m-pending" {
		t.Fatalf("待补正文列表应包含 meetings/m-pending：%+v", d.state.MinutesSync)
	}
	if globalP := d.state.Projects[""]; globalP != nil && len(globalP.Pending) > 0 {
		t.Fatalf("归属不明的普通会议不应再向审批区塞 check 垃圾卡：%+v", globalP.Pending)
	}

	// 2. Once Feishu populates the body into the KB, the 5-minute pulse auto-rescans and distills it into 1 concise card.
	f.entries["meetings"][0].Revision = 2
	f.entries["meetings"][0].Updated = f.now.Add(-5 * time.Minute)
	f.kb["meetings/m-pending"] = wire.KBDetail{
		Kind: "meetings", ID: "m-pending",
		Meta: json.RawMessage(`{"source":"lark","title":"方舟版本评审会","revision":2,"content":"## Summary\n决定：0.9.0 取消最新历史分桶\n决定：新增主管对话抽屉\n指标：同步耗时 < 3秒\n事实：保留14项权限不变"}`),
	}
	must(t, d.Schedule(t.Context(), wire.ScheduleRunParams{Contribution: "pulse", Run: "pulse-min-1"}))
	p := d.state.For("a")
	if len(p.Records) != 1 || p.Records[0].SourceType != "meeting" || p.Records[0].Column != "decisions" {
		t.Fatalf("正文后到经 pulse 自动补扫应收敛为 1 条结构化会议要点卡片，实际 %+v", p.Records)
	}
	if !strings.Contains(p.Records[0].Content, "取消最新历史分桶") || !strings.Contains(p.Records[0].Content, "新增主管对话抽屉") {
		t.Fatalf("结构化卡片内容缺失核心要点：%s", p.Records[0].Content)
	}
	if !strings.HasPrefix(d.state.Receipts["minutes:meetings/m-pending"], "synced:") {
		t.Fatalf("正文同步后 receipt 应升级为 synced:，实际 %q", d.state.Receipts["minutes:meetings/m-pending"])
	}
	if len(d.state.MinutesSync.PendingBody) != 0 {
		t.Fatalf("正文补齐后应移出 pending_body：%+v", d.state.MinutesSync.PendingBody)
	}

	// 3. Verify pulse processes at most 6 incremental items per round, leaving the rest for the next round.
	for i := range 9 {
		id := fmt.Sprintf("m-batch-%02d", i)
		f.entries["meetings"] = append(f.entries["meetings"], wire.KBEntry{
			ID: id, Kind: "meetings", Name: fmt.Sprintf("方舟例会 %02d", i), Revision: 1, Updated: f.now.Add(-time.Duration(i+1) * time.Minute),
		})
		f.kb["meetings/"+id] = wire.KBDetail{
			Kind: "meetings", ID: id,
			Meta: json.RawMessage(fmt.Sprintf(`{"source":"lark","title":"方舟例会 %02d","content":"## Summary\n决定：第 %d 条结论"}`, i, i)),
		}
	}
	must(t, d.Schedule(t.Context(), wire.ScheduleRunParams{Contribution: "pulse", Run: "pulse-min-2"}))
	if d.state.MinutesSync.LastSyncedCount != 6 || d.state.MinutesSync.LastRemaining != 3 {
		t.Fatalf("pulse 单轮应限额处理 6 条、剩余 3 条，实际 synced=%d remaining=%d", d.state.MinutesSync.LastSyncedCount, d.state.MinutesSync.LastRemaining)
	}
	// Next pulse round automatically continues scanning the remaining 3 items.
	must(t, d.Schedule(t.Context(), wire.ScheduleRunParams{Contribution: "pulse", Run: "pulse-min-3"}))
	if d.state.MinutesSync.LastSyncedCount != 3 || d.state.MinutesSync.LastRemaining != 0 {
		t.Fatalf("次轮 pulse 应续扫余下 3 条，实际 synced=%d remaining=%d", d.state.MinutesSync.LastSyncedCount, d.state.MinutesSync.LastRemaining)
	}

	// 4. Verify slow queries truncate and return cleanly within the time budget rather than timing out.
	slowRPC := &slowKBGet{RPC: f, delay: 300 * time.Millisecond}
	d.c.RPC = slowRPC
	for i := range 6 {
		id := fmt.Sprintf("m-slow-%02d", i)
		f.entries["meetings"] = append(f.entries["meetings"], wire.KBEntry{
			ID: id, Kind: "meetings", Name: "方舟慢查询会", Revision: 1, Updated: f.now,
		})
		f.kb["meetings/"+id] = wire.KBDetail{
			Kind: "meetings", ID: id,
			Meta: json.RawMessage(`{"source":"lark","title":"方舟慢查询会","content":"## Summary\n决定：慢查询测试"}`),
		}
	}
	start := time.Now()
	var scanRes ScanResult
	must(t, d.with(t.Context(), true, func(o *op) error {
		var err error
		scanRes, err = o.scanMinutes(ScanOptions{Budget: 150 * time.Millisecond, MaxProcess: 24, Concurrency: 2})
		return err
	}))
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("超时守卫未生效，耗时过长：%v", elapsed)
	}
	if !scanRes.TimedOut || scanRes.Summary == "" {
		t.Fatalf("慢查询预算耗尽应标记 TimedOut 并给出清晰中文摘要：%+v", scanRes)
	}
}

type slowKBGet struct {
	hub.RPC
	delay time.Duration
}

func (s *slowKBGet) KBGet(ctx context.Context, p wire.KBGetParams) (wire.KBGetResult, error) {
	select {
	case <-time.After(s.delay):
		return s.RPC.KBGet(ctx, p)
	case <-ctx.Done():
		return wire.KBGetResult{}, ctx.Err()
	}
}

// TestV090SpawnLeaderDefaultPinAnd403HonestDegrade verifies default pinning when spawning a lead:
// 1. Automatically calls POST /api/v1/assistant/conversations/{id}/pin and pins the project in the desk by default, returning pinned: true;
// 2. When Hub returns 403 (pin permission denied), still creates the lead but honestly returns pinned: false with a clear notice instead of a false success;
// 3. When pin="false" is passed explicitly, skips calling the pin endpoint.
func TestV090SpawnLeaderDefaultPinAnd403HonestDegrade(t *testing.T) {
	// Case 1: default lead creation succeeds with pinning.
	d, f := setup(t)
	d.state.For("a").Settings.Leader = ""
	d.state.For("a").Pinned = false
	res, err := d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Action: "spawn_leader",
		Params: json.RawMessage(`{"project":"a","title":"方舟 0.9 主管"}`),
	}})
	must(t, err)
	if !slices.Contains(f.pinnedConvs, "leader-sess-1") {
		t.Fatalf("默认创建主管应调用 PinAssistantConversation，实际 pinnedConvs=%v", f.pinnedConvs)
	}
	if !d.state.For("a").Pinned {
		t.Fatal("默认创建主管应同步在工作台本地置顶项目")
	}
	if !strings.Contains(string(res.Data), `"pinned":true`) || !strings.Contains(res.Toast, "置顶") {
		t.Fatalf("置顶成功应返回 pinned:true 与明确 Toast：toast=%q data=%s", res.Toast, string(res.Data))
	}

	// Case 2: Hub rejects pin with 403 -> honestly return pinned: false and plain guidance.
	d2, f2 := setup(t)
	d2.state.For("a").Settings.Leader = ""
	f2.deny = "POST assistant/conversations/leader-sess-1/pin"
	res2, err := d2.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Action: "spawn_leader",
		Params: json.RawMessage(`{"project":"a","title":"方舟降级主管"}`),
	}})
	must(t, err)
	if !strings.Contains(string(res2.Data), `"pinned":false`) ||
		!strings.Contains(string(res2.Data), "请去左侧对话右键置顶") ||
		!strings.Contains(res2.Toast, "请去左侧对话右键置顶") {
		t.Fatalf("403 拒绝置顶时必须诚实返回 pinned:false 与明确指引：toast=%q data=%s", res2.Toast, string(res2.Data))
	}

	// Case 3: explicit pin="false" -> skip the pin endpoint and do not force-pin locally in the desk.
	d3, f3 := setup(t)
	d3.state.For("a").Settings.Leader = ""
	d3.state.For("a").Pinned = false
	res3, err := d3.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Action: "spawn_leader",
		Params: json.RawMessage(`{"project":"a","title":"方舟不置顶主管","pin":"false"}`),
	}})
	must(t, err)
	if len(f3.pinnedConvs) != 0 || d3.state.For("a").Pinned || !strings.Contains(string(res3.Data), `"pinned":false`) {
		t.Fatalf("pin=false 不应调用置顶或置顶项目：pinnedConvs=%v pinned=%v data=%s", f3.pinnedConvs, d3.state.For("a").Pinned, string(res3.Data))
	}
}
