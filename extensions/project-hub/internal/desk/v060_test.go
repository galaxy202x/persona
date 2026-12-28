package desk

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func boardAction(t *testing.T, d *Desk, action string, a args) (string, error) {
	t.Helper()
	r, err := d.BundleAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "board", Action: action, Params: json.RawMessage(toJSON(a))}})
	if err != nil {
		return "", err
	}
	var data args
	must(t, json.Unmarshal(r.Data, &data))
	return data["id"], nil
}

func TestOverviewBudget(t *testing.T) {
	d, f := setup(t)
	p := d.state.For("a")
	p.Dirs = nil
	d.state.For("b").Dirs = nil
	p.Settings.Machine = "m0"
	p.Settings.Leader = ""
	for i := range 6 {
		id := fmt.Sprintf("m%d", i)
		p.Dirs = append(p.Dirs, id+":/projects/a")
		f.machines = append(f.machines, hub.Machine{ID: id, Name: "构建机" + id, Online: true, DefaultLauncher: fmt.Sprintf("launcher-%d-0", i)})
		for j := range 14 {
			f.launchers = append(f.launchers, hub.Launcher{Name: fmt.Sprintf("launcher-%d-%d", i, j), Agent: "claude", DisplayName: "长启动器配置", Model: "test", Machines: []string{id}})
		}
	}
	for i := range 250 {
		f.sessions = append(f.sessions, hub.Session{Machine: fmt.Sprintf("m%d", i%6), ID: fmt.Sprintf("session-%03d", i), State: "offline", Title: fmt.Sprintf("第 %d 个历史会话", i), Cwd: "/projects/a", Updated: f.now.Add(-time.Duration(i+1) * time.Hour).Format(time.RFC3339)})
	}
	f.sessions = append(f.sessions, hub.Session{Machine: "m0", ID: "live", State: "working", Title: "推进中", Cwd: "/projects/a", Updated: f.now.Format(time.RFC3339)})
	for i := range 50 {
		id := fmt.Sprintf("todo-%d", i)
		d.state.NodeProject[id] = p.ID
		at := f.now.Add(-time.Duration(i) * time.Hour)
		f.list = append(f.list, ext.Todo{ID: id, Title: "验收成果" + id, DoneAt: &at, DoneReason: strings.Repeat("结论与依据\n", 90), Notes: strings.Repeat("不应返回的待办详情", 100)})
	}
	for i := range 20 {
		p.Records = append(p.Records, &store.Record{ID: fmt.Sprintf("r%d", i), Status: "active", Column: "explainers", Title: "实验结论", Content: strings.Repeat("测试证据", 500)})
	}
	p.Jobs = []*store.Job{{ID: "verify", Title: "检查", Enabled: true, Preset: "verify"}}
	for i := range 40 {
		p.Runs = append(p.Runs, &store.Run{ID: fmt.Sprint(i), Job: "verify", Started: f.now.Add(time.Duration(i) * time.Minute), Text: strings.Repeat("旧运行正文", 100), State: "完成"})
	}
	p.Runs[39].Text = "末次检查"
	p.Runs[39].State = "异常"
	before := store.Hash(d.state)
	for _, a := range []args{{"include_catalog": "true"}, {"project": "a"}} {
		start := time.Now()
		raw := tool(t, d, "overview", a, "")
		t.Logf("%v: %d bytes，耗时 %s", a, len(raw), time.Since(start))
		if len(raw) >= 16384 || strings.Contains(raw, "旧运行正文") || strings.Contains(raw, "不应返回的待办详情") {
			t.Fatal("总览超过预算或未裁剪", len(raw))
		}
		var out struct {
			Catalog  *Catalog
			Team     TeamView
			Digest   DigestView
			Projects []projectCard
			Records  []struct{ Truncated bool }
			Routines []dto
		}
		must(t, json.Unmarshal([]byte(raw), &out))
		if a["project"] == "" {
			if out.Catalog == nil || len(out.Catalog.Machines) != 6 || out.Catalog.Machines[0].DefaultLauncher == "" || len(out.Catalog.Sessions) != 30 || out.Catalog.Sessions[0].Session != "live" || strings.Contains(raw, `"launchers":`) || len(out.Projects) != 2 {
				t.Fatal(raw)
			}
			continue
		}
		if out.Catalog != nil || len(out.Records) != 20 || !out.Records[0].Truncated || !out.Team.HasMore || out.Team.ArchivedCount != 231 || len(out.Team.Agents) != 20 || len(out.Digest.ActiveThreads) != 1 || len(out.Digest.Outcomes) == 0 || len(out.Digest.Outcomes) > 12 || len(out.Routines) != 1 || !strings.Contains(raw, "末次检查") {
			t.Fatalf("裁剪错误: %+v", out.Team.Metrics)
		}
		for _, e := range out.Team.Edges {
			for _, k := range []string{e.From, e.To} {
				if !slices.ContainsFunc(out.Team.Agents, func(n TeamAgentNode) bool { return n.Key == k }) {
					t.Fatal("悬空边", e)
				}
			}
		}
		for _, row := range out.Digest.Outcomes {
			if strings.Contains(row.Summary, "\n") || utf8.RuneCountInString(row.Summary) > 220 {
				t.Fatal(row)
			}
		}
	}
	var all struct{ Team TeamView }
	must(t, json.Unmarshal([]byte(tool(t, d, "overview", args{"project": "a", "include_history": "true", "include_catalog": "true"}, "")), &all))
	if len(all.Team.Agents) != 251 || all.Team.HasMore || all.Team.ArchivedCount != 0 {
		t.Fatal(len(all.Team.Agents))
	}
	var cat Catalog
	must(t, json.Unmarshal([]byte(queryJSON(t, d, "catalog", args{})), &cat))
	if len(cat.Sessions) != 73 || len(cat.Machines[0].Launchers) != 14 {
		t.Fatal(len(cat.Sessions), len(cat.Machines[0].Launchers))
	}
	var h homeData
	must(t, json.Unmarshal([]byte(queryJSON(t, d, "home", args{})), &h))
	if h.RecentOutcomesTotal != 12 || h.RoutinesEnabledTotal != 1 || h.RoutinesFailingTotal != 1 {
		t.Fatal(h)
	}
	if before != store.Hash(d.state) {
		t.Fatal("只读摘要更改了状态")
	}
}

func TestCharterSafetyAndVerify(t *testing.T) {
	d, f := setup(t)
	dir := t.TempDir()
	outside := t.TempDir()
	p := d.state.For("a")
	p.Dirs = []string{"remote:/missing", "lab:" + dir}
	write := func(path, body string) {
		t.Helper()
		must(t, os.MkdirAll(filepath.Dir(path), 0700))
		must(t, os.WriteFile(path, []byte(body), 0600))
	}
	for _, path := range []string{"docs/PRODUCT.md", "docs/DESIGN.md", "docs/SECURITY.md", verifyPath, "star.txt"} {
		write(filepath.Join(dir, path), "# 标题\n正文内容"+strings.Repeat("测", 6000))
	}
	for _, path := range []string{".env.md", "secRet.txt", "token.md", "cred.md", "key.md", "data.json"} {
		write(filepath.Join(dir, path), "不应读取")
	}
	write(filepath.Join(outside, "escape.md"), "不应读取")
	must(t, os.Symlink(outside, filepath.Join(dir, "link")))
	must(t, os.Symlink("cred.md", filepath.Join(dir, "alias.md")))
	for _, path := range []string{"../.env", "../escape.md", "docs/../star.txt", ".env.md", "secRet.txt", "token.md", "cred.md", "key.md", "data.json", "alias.md", "link/escape.md", filepath.Join(outside, "escape.md"), "missing.md"} {
		if got := readDocument(dir, path, true); got.Exists || got.Readable || got.Body != nil {
			t.Fatal(path, got)
		}
	}
	_, err := boardAction(t, d, "save_charter", args{"project": "a", "north_star": "star.txt"})
	must(t, err)
	raw := tool(t, d, "overview", args{"project": "a"}, "")
	if strings.Contains(raw, `"body":`) || strings.Contains(raw, "正文内容") {
		t.Fatal("默认泄露正文")
	}
	for _, raw := range []string{queryJSON(t, d, "workspace", args{"project": "a"}), tool(t, d, "overview", args{"project": "a", "include_charter_body": "true"}, "")} {
		var ws struct{ Charter CharterView }
		must(t, json.Unmarshal([]byte(raw), &ws))
		if ws.Charter.ReadyCount != 5 || ws.Charter.TotalCount != 5 {
			t.Fatal(ws.Charter)
		}
		for _, doc := range ws.Charter.Docs {
			if doc.Body == nil || len(*doc.Body) > 16384 || !strings.Contains(*doc.Body, "正文内容") || doc.Summary != "标题" || doc.UpdatedAt == "" {
				t.Fatal(doc.Kind)
			}
		}
	}
	key, err := boardAction(t, d, "run_verify", args{"project": "a"})
	must(t, err)
	if key != "lab/session1" || len(f.starts) != 1 || f.starts[0].Cwd != dir || !strings.Contains(f.starts[0].Prompt, verifyPath) || strings.Contains(f.starts[0].Prompt, "正文内容") {
		t.Fatal(key, f.starts)
	}
	job, err := boardAction(t, d, "save_job", args{"project": "a", "preset": "verify"})
	must(t, err)
	_, err = boardAction(t, d, "run_job", args{"project": "a", "job": job})
	must(t, err)
	if len(f.starts) != 2 || !strings.Contains(f.starts[1].Prompt, verifyPath) || d.state.For("a").Runs[0].Session != "session2" {
		t.Fatal("例行自验未按项目技能执行")
	}
	tool(t, d, "project", args{"action": "update", "project": "a", "verify_skill": "link/escape.md"}, "bad-path")
	if _, err = boardAction(t, d, "run_verify", args{"project": "a"}); err == nil || len(f.starts) != 2 {
		t.Fatal("不安全的自验文档启动了会话")
	}
}

func TestTargetsRecordsAndRoutines(t *testing.T) {
	d, f := setup(t)
	id := tool(t, d, "project", args{"action": "save_target", "project": "a", "name": "延时", "baseline": "900", "current": "600", "target": "500", "unit": "ms", "command": "测量命令仅记录"}, "target")
	got, err := boardAction(t, d, "save_target", args{"project": "a", "target_id": id, "current": "480", "status": "achieved"})
	must(t, err)
	if got != id || len(f.starts) > 0 {
		t.Fatal(got)
	}
	tool(t, d, "record", args{"project": "a", "column": "explainers", "title": "取舍", "content": "缓存前后对照"}, "explainer")
	for _, preset := range RoutinePresets() {
		a := args{"project": "a", "action": "save_job", "preset": preset.ID}
		raw := []byte(toJSON(dto{"contribution": "projecthub_autopilot", "request_id": "job-" + preset.ID, "args": a}))
		if _, err = d.Tool(t.Context(), "describe", raw); err != nil {
			t.Fatal(err)
		}
		if _, err = d.Tool(t.Context(), "do", raw); err != nil {
			t.Fatal(err)
		}
	}
	var ws struct {
		Targets []store.MetricTarget
		Records []store.Record
		Jobs    []store.Job
		Presets []RoutinePreset `json:"routine_presets"`
	}
	must(t, json.Unmarshal([]byte(queryJSON(t, d, "workspace", args{"project": "a"})), &ws))
	if len(ws.Targets) != 1 || ws.Targets[0].Baseline != "900" || ws.Targets[0].Current != "480" || ws.Targets[0].Status != "achieved" || len(ws.Records) != 1 || ws.Records[0].Column != "explainers" || len(ws.Presets) != 6 || len(ws.Jobs) != 6 {
		t.Fatal(ws)
	}
	for i, j := range ws.Jobs {
		if j.Preset != ws.Presets[i].ID || !j.Enabled || j.Task == "" {
			t.Fatal(j)
		}
	}
	if _, err = boardAction(t, d, "save_target", args{"project": "a", "target_id": id, "status": "done"}); err == nil {
		t.Fatal("接受了无效状态")
	}
	if _, err = boardAction(t, d, "delete_target", args{"project": "b", "target_id": id}); err == nil {
		t.Fatal("跨项目移除")
	}
	tool(t, d, "project", args{"project": "a", "action": "delete_target", "target_id": id}, "remove")
	if len(d.state.For("a").Targets) != 0 {
		t.Fatal("指标未移除")
	}
	for _, task := range []string{"发布线上版本", "运行单测并发送邮件", "测试验证新增需求", "清理死代码 sudo", "删除用户数据", "调整目标", "测试验证付费"} {
		if _, err := boardAction(t, d, "save_job", args{"project": "a", "preset": "verify", "task": task}); err == nil {
			t.Fatal(task)
		}
	}
	if _, err = boardAction(t, d, "save_job", args{"project": "a", "preset": "invalid"}); err == nil {
		t.Fatal("未知预设")
	}
	if len(d.state.For("a").Jobs) != 6 || len(f.starts) != 0 {
		t.Fatal("不安全任务已生效")
	}
}

func TestDigestRiskAndFailClosed(t *testing.T) {
	d, f := setup(t)
	p := d.state.For("a")
	p.Pending = []*store.Proposal{{ID: "prop", Kind: "draft", Status: "pending"}}
	for i, state := range []string{"needs_you", "working", "unread", "error"} {
		f.sessions = append(f.sessions, hub.Session{Machine: "lab", ID: fmt.Sprint(i), State: state, Cwd: "/sample/a", Updated: f.now.Format(time.RFC3339)})
	}
	for _, kind := range []string{"permission", "Approval", "danger_confirm", "question"} {
		f.interactions = append(f.interactions, hub.Interaction{ID: kind, Kind: kind, MachineID: "lab", SessionID: "0"})
	}
	var ws struct{ Digest DigestView }
	raw := queryJSON(t, d, "workspace", args{"project": "a"})
	must(t, json.Unmarshal([]byte(raw), &ws))
	dec := ws.Digest.Decisions
	if len(dec.Permissions) != 3 || len(dec.Blockers) != 3 || len(dec.Ready) != 1 || len(dec.Proposals) != 1 || len(ws.Digest.ActiveThreads) != 1 || len(ws.Digest.Outcomes) != 1 {
		t.Fatalf("分组错误：%+v", ws.Digest)
	}
	for _, card := range dec.Permissions {
		if !card.NativeOnly || card.Session != "0" || card.Machine != "lab" {
			t.Fatal(card)
		}
	}
	for _, id := range []string{"permission", "Approval", "danger_confirm", "missing", "question"} {
		if id == "question" {
			f.deny = "GET interactions"
		}
		raw := toJSON(dto{"contribution": "projecthub_team", "request_id": "replay-" + id, "args": args{"action": "resolve_interaction", "project": "a", "interaction": id, "kind": "question", "approve": "true"}})
		if _, err := d.Tool(t.Context(), "do", []byte(raw)); err == nil || len(f.resolved) > 0 {
			t.Fatal("未阻止代批", id)
		}
	}
}

func TestLinkedKBDiscoveryReadOnly(t *testing.T) {
	d, f := setup(t)
	p := d.state.For("a")
	p.LinkedKBProjects = []string{"native", "docs"}
	p.Settings.Leader = ""
	p.Dirs = nil
	f.list = []ext.Todo{
		{ID: "linked", Project: "native", Title: "本项目", Agents: []ext.TodoAgent{{MachineID: "m", SessionID: "live"}, {MachineID: "m", SessionID: "old"}, {MachineID: "m", SessionID: "dismissed", DismissedAt: &f.now}}},
		{ID: "closed", Project: "docs", Title: "完成项", DoneAt: &f.now, DoneReason: "通过自验"},
		{ID: "waiting", Project: "native", Title: "需要选择", Stage: "needs_you"},
		{ID: "unrelated", Project: "different", Title: "不应出现", Stage: "needs_you", Agents: []ext.TodoAgent{{MachineID: "m", SessionID: "other"}}},
		{ID: "empty", Title: "不应出现", DoneAt: &f.now},
	}
	for _, id := range []string{"live", "dismissed", "other"} {
		f.sessions = append(f.sessions, hub.Session{Machine: "m", ID: id, State: "working", Updated: f.now.Format(time.RFC3339)})
	}
	before := store.Hash(d.state)
	if !strings.Contains(queryJSON(t, d, "agent_evidence", args{"project": "a", "agent": "m/live"}), "linked") {
		t.Fatal("无法查询自动收录的会话证据")
	}
	for _, raw := range []string{tool(t, d, "overview", args{"project": "a"}, ""), queryJSON(t, d, "workspace", args{"project": "a"})} {
		var out struct {
			Team   TeamView
			Digest DigestView
		}
		must(t, json.Unmarshal([]byte(raw), &out))
		if len(out.Team.Agents) != 2 || !slices.ContainsFunc(out.Team.Agents, func(n TeamAgentNode) bool { return n.Key == "m/old" }) || len(out.Digest.ActiveThreads) != 1 || out.Digest.ActiveThreads[0]["agent"] != "m/live" || len(out.Digest.Outcomes) != 1 || out.Digest.Outcomes[0].Summary != "通过自验" || len(out.Digest.Decisions.Blockers) != 1 || out.Digest.Decisions.Blockers[0].Node != "waiting" {
			t.Fatal(out)
		}
	}
	if before != store.Hash(d.state) || len(p.Agents)+len(p.Bindings)+len(d.state.NodeProject) != 0 {
		t.Fatal("自动发现写回了项目")
	}
	for _, call := range f.calls {
		if !strings.HasPrefix(call, "GET ") {
			t.Fatal(call)
		}
	}
}

func TestBatchTargetsOneApproval(t *testing.T) {
	d, f := setup(t)
	request := func(method, request, action string, targets any) (any, error) {
		raw := toJSON(dto{"contribution": "projecthub_project", "request_id": request, "args": dto{"action": action, "project": "perf", "name": "性能项目", "product_doc": "guide.md", "targets": targets}})
		return d.Tool(t.Context(), method, []byte(raw))
	}
	rows := []args{}
	for i := range 16 {
		rows = append(rows, args{"id": fmt.Sprintf("metric-%d", i), "name": fmt.Sprintf("指标%d", i), "target": "20", "baseline": "42", "unit": "ms", "current": "30", "status": "improving", "command": "go test ./..."})
	}
	card, err := request("describe", "", "create", rows)
	must(t, err)
	if !strings.Contains(card.(wire.MCPToolDescribeResult).Summary, "go test ./...") || !strings.Contains(card.(wire.MCPToolDescribeResult).Summary, "指标15") || d.state.Projects["perf"] != nil || len(f.calls) != 0 {
		t.Fatal(card)
	}
	if _, err = request("call", "", "create", rows); err == nil {
		t.Fatal("绕过审批")
	}
	for range 2 {
		_, err = request("do", "create-perf", "create", rows)
		must(t, err)
	}
	p := d.state.For("perf")
	if len(p.Targets) != 16 || p.Charter.ProductDoc != "guide.md" || p.Targets[15].Status != "improving" {
		t.Fatal(p)
	}
	patch := []args{{"id": "metric-1", "current": "18", "status": "achieved"}, {"name": "指标2", "target": "19"}, {"name": "新增", "target": "30"}}
	_, err = request("do", "update-perf", "update", toJSON(patch))
	must(t, err)
	p = d.state.For("perf")
	if len(p.Targets) != 17 || p.Targets[1].Current != "18" || p.Targets[1].Status != "achieved" || p.Targets[1].Baseline != "42" || p.Targets[2].Target != "19" || p.Targets[16].ID == "" {
		t.Fatal(p.Targets)
	}
	before := store.Hash(p)
	for i, bad := range []any{append(rows, args{"name": "越界", "target": "1"}), "{}", "null", []args{{"status": "broken"}}, []args{{"id": "metric-1", "current": "0"}, {"id": "metric-1", "current": "1"}}, []args{{"id": "metric-1", "current": "0"}, {"id": "missing", "current": "2"}}} {
		raw := toJSON(dto{"contribution": "projecthub_project", "request_id": fmt.Sprint(i), "args": dto{"action": "update", "project": "perf", "name": "不可部分提交", "product_doc": "bad.md", "targets": bad}})
		if _, err := d.Tool(t.Context(), "do", []byte(raw)); err == nil || store.Hash(d.state.For("perf")) != before {
			t.Fatalf("第 %d 组出现部分更新", i)
		}
	}
	saved, err := store.Load(d.dir)
	must(t, err)
	if store.Hash(saved.For("perf")) != before || len(f.starts) != 0 {
		t.Fatal("落盘不一致或执行了指标命令")
	}
}

func TestRemovedEntrypoints(t *testing.T) {
	d, f := setup(t)
	for _, action := range strings.Fields("attach_reviewer link_agents unlink_agents queue_add queue_claim queue_complete queue_delete save_atc_slot delete_atc_slot release_atc_waiter create_node create_track patch_node link_nodes advance_ready apply_preview") {
		if _, err := boardAction(t, d, action, args{"project": "a"}); err == nil {
			t.Fatal(action)
		}
	}
	if _, err := d.Tool(t.Context(), "describe", []byte(`{"contribution":"projecthub_autopilot","args":{"action":"advance","project":"a"}}`)); err == nil || len(f.calls) > 0 {
		t.Fatal("旧推进动作仍可用")
	}
}
