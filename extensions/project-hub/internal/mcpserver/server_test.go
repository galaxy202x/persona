package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func sendRPC(t *testing.T, dir string, now time.Time, lines ...string) []map[string]any {
	t.Helper()
	var in bytes.Buffer
	for _, l := range lines {
		in.WriteString(l)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	if err := Serve(context.Background(), &in, &out, dir, func() time.Time { return now }); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}
	var res []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid json reply %q: %v", line, err)
		}
		res = append(res, m)
	}
	return res
}

func callToolJSON(t *testing.T, dir string, now time.Time, name string, arguments any) (bool, string) {
	t.Helper()
	req, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": arguments,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	replies := sendRPC(t, dir, now, string(req))
	if len(replies) != 1 {
		t.Fatalf("want 1 reply, got %d: %v", len(replies), replies)
	}
	if errObj, ok := replies[0]["error"]; ok && errObj != nil {
		b, _ := json.Marshal(errObj)
		return true, string(b)
	}
	result := replies[0]["result"].(map[string]any)
	isErr, _ := result["isError"].(bool)
	content := result["content"].([]any)
	text := content[0].(map[string]any)["text"].(string)
	return isErr, text
}

// TestPhysicalIsolationNoHubImports proves at the Go AST level that internal/mcpserver does not import Hub or networking packages.
func TestPhysicalIsolationNoHubImports(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{
		"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub",
		"github.com/nwverse/persona-extensions/extensions/project-hub/internal/desk",
		"github.com/nwverse/persona/sdk/go",
		"net/http",
		"net",
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				if path == bad || strings.HasPrefix(path, bad+"/") {
					t.Fatalf("安全红线违背：%s 导入了禁止包 %q", name, path)
				}
			}
		}
	}
}

func TestProtocolLifecycleAndErrors(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)

	replies := sendRPC(t, dir, now,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"p2","method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"unknown/method"}`,
		`{bad json`,
		`{"jsonrpc":"1.0","id":5,"method":"ping"}`,
	)
	// notifications/initialized produces no reply, so there should be 6 responses in total.
	if len(replies) != 6 {
		t.Fatalf("期望 6 条响应，实际 %d：%v", len(replies), replies)
	}
	initRes := replies[0]["result"].(map[string]any)
	info := initRes["serverInfo"].(map[string]any)
	if initRes["protocolVersion"] != ProtocolVersion || info["name"] != "projecthub" || info["version"] != "0.9.0" {
		t.Fatalf("initialize 返回不符：%+v", initRes)
	}
	if _, ok := replies[1]["result"]; !ok || replies[1]["id"] != "p2" {
		t.Fatalf("ping 返回不符：%+v", replies[1])
	}
	toolsRaw := replies[2]["result"].(map[string]any)["tools"].([]any)
	wantTools := []string{"canvas_link", "local_project", "local_record", "local_target", "local_prefs"}
	var gotTools []string
	for _, item := range toolsRaw {
		tm := item.(map[string]any)
		gotTools = append(gotTools, tm["name"].(string))
		ann := tm["annotations"].(map[string]any)
		if ann["destructiveHint"] != false {
			t.Fatalf("工具 %s 不得标记为 destructiveHint=true", tm["name"])
		}
		schema := tm["inputSchema"].(map[string]any)
		if schema["additionalProperties"] != false {
			t.Fatalf("工具 %s schema 必须设置 additionalProperties=false", tm["name"])
		}
	}
	if !slices.Equal(gotTools, wantTools) {
		t.Fatalf("工具清单不符：got=%v want=%v", gotTools, wantTools)
	}
	if int(replies[3]["error"].(map[string]any)["code"].(float64)) != codeMethodNotFound {
		t.Fatalf("未知方法错误码不符：%+v", replies[3])
	}
	if int(replies[4]["error"].(map[string]any)["code"].(float64)) != codeParse {
		t.Fatalf("语法错错误码不符：%+v", replies[4])
	}
	if int(replies[5]["error"].(map[string]any)["code"].(float64)) != codeInvalidRequest {
		t.Fatalf("非法版本错误码不符：%+v", replies[5])
	}
}

func TestFiveLocalToolsHappyPathAndReversibility(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

	// 1. local_project: create + update (including charter and array/string-compatible fields).
	isErr, text := callToolJSON(t, dir, now, "local_project", map[string]any{
		"action":             "create",
		"project":            "alpha",
		"name":               "阿尔法项目",
		"goal":               "降低审批打扰",
		"dirs":               []string{"gpu-1:/repo/alpha"},
		"keywords":           "权限, 拓扑",
		"linked_kb_projects": []string{"kb-alpha"},
		"people":             "张三,李四",
		"machine":            "gpu-1",
		"leader":             "lead-1",
		"policy":             "yellow",
		"redlines":           "禁止跳过单测",
		"charter": map[string]any{
			"product_doc":  "docs/PRODUCT.md",
			"security_doc": "docs/SECURITY.md",
		},
	})
	if isErr {
		t.Fatalf("local_project create failed: %s", text)
	}
	isErr, text = callToolJSON(t, dir, now.Add(time.Minute), "local_project", map[string]any{
		"action":       "update",
		"project":      "alpha",
		"status":       "paused",
		"verify_skill": ".claude/skills/verify/SKILL.md",
		"pinned":       true,
	})
	if isErr {
		t.Fatalf("local_project update failed: %s", text)
	}

	// 2. canvas_link: batch linking, title backfill, preserving existing business timestamps, and clearing links via parent_key="".
	oldBiz := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	_, _, err := store.Update(dir, func(s *store.State) error {
		p := s.Projects["alpha"]
		p.Agents = map[string]*store.AgentMeta{
			"gpu-1/s-old": {
				Key:       "gpu-1/s-old",
				Machine:   "gpu-1",
				Session:   "s-old",
				UpdatedAt: oldBiz,
				CreatedAt: oldBiz,
			},
		}
		s.NodeProject["td-stage"] = "alpha"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	isErr, text = callToolJSON(t, dir, now.Add(2*time.Minute), "canvas_link", map[string]any{
		"project": "alpha",
		"items": []map[string]any{
			{"machine": "gpu-1", "session": "s-root", "title": "上游基线评测"},
			{"machine": "gpu-1", "session": "s-old", "parent_key": "gpu-1/s-root", "title": "老任务补线"},
		},
	})
	if isErr {
		t.Fatalf("canvas_link failed: %s", text)
	}
	st, err := store.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := st.Projects["alpha"]
	if p.Agents["gpu-1/s-old"].ParentKey != "gpu-1/s-root" || !p.Agents["gpu-1/s-old"].UpdatedAt.Equal(oldBiz) {
		t.Fatalf("canvas_link 污染了业务 UpdatedAt 或未写入父子关系：%+v", p.Agents["gpu-1/s-old"])
	}
	if !p.Agents["gpu-1/s-root"].UpdatedAt.IsZero() || !p.Agents["gpu-1/s-root"].CreatedAt.IsZero() || p.Agents["gpu-1/s-root"].LayoutUpdatedAt.IsZero() {
		t.Fatalf("新建离线 pinned 节点不应硬填业务时间，应只写 LayoutUpdatedAt：%+v", p.Agents["gpu-1/s-root"])
	}
	if len(p.Relays) != 0 {
		t.Fatalf("canvas_link 绝不应创建 Relays")
	}

	// Clear a single parent_key (passing "") and accept items encoded as a JSON string.
	isErr, text = callToolJSON(t, dir, now.Add(3*time.Minute), "canvas_link", map[string]any{
		"project": "alpha",
		"items":   `[{"machine":"gpu-1","session":"s-old","parent_key":""}]`,
	})
	if isErr {
		t.Fatalf("canvas_link clear parent_key failed: %s", text)
	}
	st, _ = store.Load(dir)
	if st.Projects["alpha"].Agents["gpu-1/s-old"].ParentKey != "" {
		t.Fatalf("parent_key 未被清除：%+v", st.Projects["alpha"].Agents["gpu-1/s-old"])
	}

	// 3. local_record: add + reversible replace + stage node records.
	isErr, text = callToolJSON(t, dir, now.Add(4*time.Minute), "local_record", map[string]any{
		"project": "alpha",
		"column":  "decisions",
		"title":   "采用双层权限",
		"content": "非破坏性本地整理免审批",
	})
	if isErr {
		t.Fatalf("local_record failed: %s", text)
	}
	var rec1 struct{ ID string }
	_ = json.Unmarshal([]byte(text), &rec1)

	isErr, text = callToolJSON(t, dir, now.Add(5*time.Minute), "local_record", map[string]any{
		"project": "alpha",
		"column":  "decisions",
		"title":   "采用双层权限 v2",
		"content": "非破坏性本地整理免审批 + 高危强审批守底",
		"replace": rec1.ID,
	})
	if isErr {
		t.Fatalf("local_record replace failed: %s", text)
	}
	isErr, text = callToolJSON(t, dir, now.Add(5*time.Minute), "local_record", map[string]any{
		"project": "alpha",
		"column":  "stage",
		"node":    "td-stage",
		"title":   "阶段复盘",
		"content": "阶段材料不注入新会话",
		"inject":  true,
	})
	if isErr {
		t.Fatalf("local_record stage failed: %s", text)
	}
	st, _ = store.Load(dir)
	recs := st.Projects["alpha"].Records
	if len(recs) != 3 || recs[0].Status != "superseded" || recs[0].SupersededBy != recs[1].ID || recs[2].Inject {
		t.Fatalf("local_record 状态不符：%+v", recs)
	}

	// 4. local_target: single target creation + batch targets upsert preserving unlisted entries.
	isErr, text = callToolJSON(t, dir, now.Add(6*time.Minute), "local_target", map[string]any{
		"project":   "alpha",
		"target_id": "t-lat",
		"name":      "首屏耗时",
		"baseline":  "900",
		"current":   "450",
		"target":    "300",
		"unit":      "ms",
		"status":    "improving",
	})
	if isErr {
		t.Fatalf("local_target single failed: %s", text)
	}
	isErr, text = callToolJSON(t, dir, now.Add(7*time.Minute), "local_target", map[string]any{
		"project": "alpha",
		"targets": []map[string]any{
			{"id": "t-lat", "current": "280", "status": "achieved"},
			{"name": "单测覆盖", "target": "95", "unit": "%"},
		},
	})
	if isErr {
		t.Fatalf("local_target batch failed: %s", text)
	}
	st, _ = store.Load(dir)
	if len(st.Projects["alpha"].Targets) != 2 || st.Projects["alpha"].Targets[0].Status != "achieved" {
		t.Fatalf("local_target 结果不符：%+v", st.Projects["alpha"].Targets)
	}

	// 5. local_prefs: writes only to the separate usage.json and never touches state.json.
	stateBefore := store.StatFile(store.StatePath(dir))
	isErr, text = callToolJSON(t, dir, now.Add(8*time.Minute), "local_prefs", map[string]any{
		"last_subview":  "overview",
		"topology_mode": "list",
		"canvas_filter": "active",
		"canvas_zoom":   3.5, // Should clamp to 2.0.
	})
	if isErr {
		t.Fatalf("local_prefs failed: %s", text)
	}
	stateAfter := store.StatFile(store.StatePath(dir))
	if !stateBefore.Same(stateAfter) {
		t.Fatal("local_prefs 不应修改 state.json")
	}
	prefs := store.NewUsageStore(dir).UIPrefs()
	if prefs.LastSubview != "overview" || prefs.TopologyMode != "list" || prefs.CanvasFilter != "active" || prefs.CanvasZoom != 2.0 {
		t.Fatalf("local_prefs 未持久化或未钳制：%+v", prefs)
	}
}

func TestHighRiskAndDestructiveActionsPhysicallyRefused(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	// Prepare a locked project + existing node + existing target metric.
	_, _, err := store.Update(dir, func(s *store.State) error {
		p := s.For("lockproj")
		p.Name = "锁定项目"
		p.Goal = "原锁定目标"
		p.Settings.Redlines = "原锁定红线"
		p.Settings.Locked = true
		p.Agents = map[string]*store.AgentMeta{
			"m/p": {Key: "m/p", Machine: "m", Session: "p"},
			"m/c": {Key: "m/c", Machine: "m", Session: "c", ParentKey: "m/p"},
		}
		p.Targets = []store.MetricTarget{{ID: "k1", Name: "指标一", Target: "10", Status: "improving"}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	beforeHash := func() string {
		st, err := store.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		return store.Hash(st)
	}()

	// 1. Any high-risk or external tool name immediately returns JSON-RPC Unknown tool (-32602).
	for _, forbiddenTool := range []string{
		"launch_agent", "halt", "send", "remove_agent",
		"archive_project", "write_kb", "delete_target", "delete_job",
		"projecthub_kb_sync", "projecthub_team", "projecthub_autopilot",
	} {
		req, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 99, "method": "tools/call",
			"params": map[string]any{"name": forbiddenTool, "arguments": map[string]any{}},
		})
		replies := sendRPC(t, dir, now, string(req))
		errObj, ok := replies[0]["error"].(map[string]any)
		if !ok || int(errObj["code"].(float64)) != codeInvalidParams {
			t.Fatalf("禁止工具 %s 必须返回 -32602，实际 %+v", forbiddenTool, replies[0])
		}
	}

	// 2. Injecting destructive or unauthorized actions/parameters into the 5 local tools is physically rejected.
	cases := []struct {
		name string
		tool string
		args map[string]any
	}{
		{"local_project archive action", "local_project", map[string]any{"action": "archive", "project": "lockproj"}},
		{"local_project delete action", "local_project", map[string]any{"action": "delete", "project": "lockproj"}},
		{"local_project remove action", "local_project", map[string]any{"action": "remove", "project": "lockproj"}},
		{"local_project status archived", "local_project", map[string]any{"action": "update", "project": "lockproj", "status": "archived"}},
		{"local_project locked field", "local_project", map[string]any{"action": "update", "project": "lockproj", "locked": false}},
		{"local_project autonomous field", "local_project", map[string]any{"action": "update", "project": "lockproj", "autonomous": true}},
		{"local_project mutate locked goal", "local_project", map[string]any{"action": "update", "project": "lockproj", "goal": "篡改目标"}},
		{"local_project mutate locked redlines", "local_project", map[string]any{"action": "update", "project": "lockproj", "redlines": "篡改红线"}},
		{"local_record write_kb field", "local_record", map[string]any{"project": "lockproj", "column": "facts", "title": "t", "content": "c", "write_kb": true}},
		{"local_record delete field", "local_record", map[string]any{"project": "lockproj", "column": "facts", "title": "t", "content": "c", "delete": "r1"}},
		{"local_target delete action", "local_target", map[string]any{"project": "lockproj", "action": "delete_target", "target_id": "k1"}},
		{"local_target delete field", "local_target", map[string]any{"project": "lockproj", "delete": true, "target_id": "k1"}},
		{"canvas_link cycle", "canvas_link", map[string]any{"project": "lockproj", "items": []map[string]any{{"machine": "m", "session": "p", "parent_key": "m/c"}}}},
		{"canvas_link null parent_key", "canvas_link", map[string]any{"project": "lockproj", "items": []map[string]any{{"machine": "m", "session": "c", "parent_key": nil}}}},
		{"canvas_link launch_agent field", "canvas_link", map[string]any{"project": "lockproj", "items": []map[string]any{{"machine": "m", "session": "x", "action": "launch_agent"}}}},
		{"canvas_link planned key", "canvas_link", map[string]any{"project": "lockproj", "items": []map[string]any{{"machine": "plan", "session": "fake"}}}},
		{"local_prefs unknown field", "local_prefs", map[string]any{"last_subview": "topology", "evil": "1"}},
	}
	for _, tc := range cases {
		isErr, msg := callToolJSON(t, dir, now, tc.tool, tc.args)
		if !isErr {
			t.Fatalf("用例 %s 应被物理拒止，却成功返回：%s", tc.name, msg)
		}
	}

	afterSt, err := store.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if store.Hash(afterSt) != beforeHash {
		t.Fatal("所有高危拒止测试后 state.json 必须毫发未损")
	}
}

// TestCrossProcessConcurrentWritesNoLostUpdates spawns multiple real child processes writing concurrently to the same dataDir state.json to verify flock mutual exclusion with zero lost updates.
func TestCrossProcessConcurrentWritesNoLostUpdates(t *testing.T) {
	if os.Getenv("PROJECT_HUB_MCP_WORKER") == "1" {
		dir := os.Getenv("PROJECT_HUB_MCP_DIR")
		wid := os.Getenv("PROJECT_HUB_MCP_WID")
		now := time.Now().UTC()
		for i := range 5 {
			sess := fmt.Sprintf("w%s-s%d", wid, i)
			isErr, msg := callToolJSON(t, dir, now, "canvas_link", map[string]any{
				"project": "conc",
				"items": []map[string]any{
					{"machine": "gpu", "session": sess, "title": "并发节点-" + sess},
				},
			})
			if isErr {
				t.Fatalf("worker %s iter %d canvas_link failed: %s", wid, i, msg)
			}
			isErr, msg = callToolJSON(t, dir, now, "local_record", map[string]any{
				"project": "conc",
				"column":  "facts",
				"title":   "记录-" + sess,
				"content": "并发落盘内容",
			})
			if isErr {
				t.Fatalf("worker %s iter %d local_record failed: %s", wid, i, msg)
			}
		}
		return
	}

	dir := t.TempDir()
	_, _, err := store.Update(dir, func(s *store.State) error {
		s.For("conc").Name = "并发压测项目"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	const workers = 4
	cmds := make([]*exec.Cmd, workers)
	outs := make([]bytes.Buffer, workers)
	for i := range workers {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCrossProcessConcurrentWritesNoLostUpdates$")
		cmd.Env = append(os.Environ(),
			"PROJECT_HUB_MCP_WORKER=1",
			"PROJECT_HUB_MCP_DIR="+dir,
			fmt.Sprintf("PROJECT_HUB_MCP_WID=%d", i),
		)
		cmd.Stdout = &outs[i]
		cmd.Stderr = &outs[i]
		if err := cmd.Start(); err != nil {
			t.Fatalf("start worker %d: %v", i, err)
		}
		cmds[i] = cmd
	}
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("worker %d failed: %v\n%s", i, err, outs[i].String())
		}
	}

	st, err := store.Load(dir)
	if err != nil {
		t.Fatalf("load after concurrent cross-process writes: %v", err)
	}
	p := st.Projects["conc"]
	if len(p.Agents) != workers*5 {
		t.Fatalf("跨进程并发写入丢失节点：期望 %d，实际 %d", workers*5, len(p.Agents))
	}
	if len(p.Records) != workers*5 {
		t.Fatalf("跨进程并发写入丢失记录：期望 %d，实际 %d", workers*5, len(p.Records))
	}
}

func TestV090CanvasLinkStrengthNounsMultiLinksAndCycleGuard(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	oldBiz := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)

	_, _, err := store.Update(dir, func(s *store.State) error {
		p := s.For("v09")
		p.Name = "0.9.0 测试项目"
		p.Agents = map[string]*store.AgentMeta{
			"lab/a": {Key: "lab/a", Machine: "lab", Session: "a", Title: "方案设计", UpdatedAt: oldBiz},
			"lab/b": {Key: "lab/b", Machine: "lab", Session: "b", Title: "基准测试", UpdatedAt: oldBiz},
			"lab/c": {Key: "lab/c", Machine: "lab", Session: "c", Title: "合流验收", UpdatedAt: oldBiz},
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Support primary upstream strength/relation/label/basis and multi-upstream fan-in links without ever overwriting business UpdatedAt.
	isErr, text := callToolJSON(t, dir, now, "canvas_link", map[string]any{
		"project": "v09",
		"items": []map[string]any{
			{
				"machine":    "lab",
				"session":    "b",
				"parent_key": "lab/a",
				"strength":   "causal",
				"relation":   "spawns",
				"label":      "方案落地",
				"basis":      "按设计文档直接拆解落地基准测试",
			},
			{
				"machine": "lab",
				"session": "c",
				"links": []map[string]any{
					{"from": "lab/a", "strength": "causal", "relation": "blocks", "label": "前置解锁", "basis": "方案定稿后解锁合流验收"},
					{"from": "lab/b", "strength": "inferred", "relation": "context", "label": "验证支撑", "basis": "以基准测试结果作为验收支撑"},
				},
			},
		},
	})
	if isErr {
		t.Fatalf("canvas_link 0.9.0 扩展字段应成功，实际失败：%s", text)
	}

	st, err := store.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	pb := st.Projects["v09"].Agents["lab/b"]
	pc := st.Projects["v09"].Agents["lab/c"]
	if pb.EdgeStrength != "causal" || pb.EdgeRelation != "spawns" || pb.EdgeLabel != "方案落地" || !pb.UpdatedAt.Equal(oldBiz) {
		t.Fatalf("lab/b 关系字段或 UpdatedAt 异常：%+v", pb)
	}
	if len(pc.Links) != 2 || pc.Links[0].Label != "前置解锁" || pc.Links[1].Strength != "inferred" || pc.Links[1].Label != "验证支撑" || pc.Links[1].Auto {
		t.Fatalf("lab/c 多上游 links 异常：%+v", pc.Links)
	}

	// 2. Constructing an indirect cycle via links (lab/a -> lab/c loop) must reject the entire batch.
	isErr, _ = callToolJSON(t, dir, now, "canvas_link", map[string]any{
		"project": "v09",
		"items": []map[string]any{
			{
				"machine": "lab",
				"session": "a",
				"links":   []map[string]any{{"from": "lab/c", "strength": "inferred", "label": "同题延续"}},
			},
		},
	})
	if !isErr {
		t.Fatal("links 成环必须被整批拒绝")
	}

	// 3. Passing parent_key: "" and links: [] cleanly clears relation fields.
	isErr, text = callToolJSON(t, dir, now, "canvas_link", map[string]any{
		"project": "v09",
		"items": []map[string]any{
			{"machine": "lab", "session": "b", "parent_key": ""},
			{"machine": "lab", "session": "c", "links": []map[string]any{}},
		},
	})
	if isErr {
		t.Fatalf("清空连线失败：%s", text)
	}
	st, _ = store.Load(dir)
	if st.Projects["v09"].Agents["lab/b"].ParentKey != "" || st.Projects["v09"].Agents["lab/b"].EdgeLabel != "" || len(st.Projects["v09"].Agents["lab/c"].Links) != 0 {
		t.Fatalf("清空后残留旧关系：b=%+v c=%+v", st.Projects["v09"].Agents["lab/b"], st.Projects["v09"].Agents["lab/c"])
	}
}
