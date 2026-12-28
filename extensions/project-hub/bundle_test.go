package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestManifestWebBundleFilesMatchDisk(t *testing.T) {
	var m wire.Manifest
	if e := json.Unmarshal(manifest, &m); e != nil {
		t.Fatal(e)
	}
	if m.Version != "0.9.0" || len(m.Contributes.Schedules) != 1 || m.Contributes.Schedules[0].ID != "pulse" {
		t.Fatal("版本或调度不符")
	}
	if !slices.Equal(m.Permissions.Hub, strings.Fields("kb.read kb.write todos.read todos.write leaders.read leaders.write assistant.ask agents.read agents.control machines.read launchers.read notify models lark.messages.read")) {
		t.Fatalf("权限发生变化: %v", m.Permissions.Hub)
	}
	// 0.8.0 two-tier permission contract: contributes.mcp_servers strictly exposes only 5 local-only, reversible, non-destructive tools.
	var rawManifest struct {
		Contributes struct {
			MCPServers []struct {
				ID       string   `json:"id"`
				Command  string   `json:"command"`
				Env      string   `json:"env"`
				Args     []string `json:"args"`
				Requires []string `json:"requires"`
				Allow    []string `json:"allow"`
				Deny     []string `json:"deny"`
			} `json:"mcp_servers"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &rawManifest); err != nil {
		t.Fatal(err)
	}
	if len(rawManifest.Contributes.MCPServers) != 1 {
		t.Fatalf("期望 1 个 mcp_servers 声明，实际 %d", len(rawManifest.Contributes.MCPServers))
	}
	srv := rawManifest.Contributes.MCPServers[0]
	wantAllow := []string{"canvas_link", "local_project", "local_record", "local_target", "local_prefs"}
	if srv.ID != "projecthub" || srv.Command != "project-hub" || srv.Env != "PERSONA_PROJECT_HUB_BIN" ||
		!slices.Equal(srv.Args, []string{"mcp"}) || !slices.Equal(srv.Requires, []string{"mcp"}) ||
		!slices.Equal(srv.Allow, wantAllow) || len(srv.Deny) != 0 {
		t.Fatalf("mcp_servers 配置不符预期：%+v", srv)
	}
	if len(m.Contributes.McpTools) != 7 {
		t.Fatalf("期望 7 个 MCP 工具，实际 %d", len(m.Contributes.McpTools))
	}
	for _, tool := range m.Contributes.McpTools {
		wantSens := wire.MCPToolSensitivityNormal
		if !slices.Contains(strings.Fields("projecthub_overview projecthub_project projecthub_record projecthub_team projecthub_autopilot projecthub_kb_preview projecthub_kb_sync"), string(tool.ID)) {
			t.Fatal(tool.ID)
		}
		if (tool.Access == "read") != (tool.ID == "projecthub_overview" || tool.ID == "projecthub_kb_preview") {
			t.Fatal(tool.ID)
		}
		if tool.ID == "projecthub_kb_sync" {
			wantSens = wire.MCPToolSensitivityHigh
		}
		if tool.Sensitivity != wantSens {
			t.Fatalf("工具 %s sensitivity=%s，期望 %s", tool.ID, tool.Sensitivity, wantSens)
		}
	}
	for _, reqID := range []wire.MCPToolName{"projecthub_project", "projecthub_record", "projecthub_autopilot", "projecthub_team"} {
		if !slices.ContainsFunc(m.Contributes.McpTools, func(tool wire.MCPToolItem) bool {
			return tool.ID == reqID && tool.Access == "write" && tool.Sensitivity == "normal" && tool.Audience == "owner_internal"
		}) {
			t.Fatalf("缺少团队编排工具 %s", reqID)
		}
	}
	ui := m.Contributes.UI
	board := ui[0]
	b := board.WebBundle
	if board.ID != "board" || board.FallbackUI != "declarative" || ui[1].ID != board.FallbackUI || ui[1].Placement != "extension_page" || b == nil || b.Tier != wire.WebBundleTierPrivileged || b.Entry != "index.html" {
		t.Fatal("缺少独立回退页或特权页面")
	}
	dir := "web/privileged/board"
	files, e := os.ReadDir(dir)
	if e != nil || len(files) != len(b.Files) {
		t.Fatal("封包清单不完整", e)
	}
	var total int64
	entry := false
	forbidden := regexp.MustCompile(`(?i)(https?:|(?:src|href)\s*=\s*['"]//|href\s*=\s*['"]persona:|localStorage|sessionStorage|\bfetch\s*\(|XMLHttpRequest|WebSocket)`)
	for i, f := range files {
		v := b.Files[i]
		if !f.Type().IsRegular() || v.Path != f.Name() {
			t.Fatalf("文件顺序或类型不符：%s", f.Name())
		}
		raw, e := os.ReadFile(filepath.Join(dir, f.Name()))
		if e != nil {
			t.Fatal(e)
		}
		if v.Bytes != int64(len(raw)) || v.Sha256 != fmt.Sprintf("%x", sha256.Sum256(raw)) {
			t.Fatal("封包指纹不符", v.Path)
		}
		if hit := forbidden.Find(raw); hit != nil {
			t.Fatal("发现外链、沙箱违禁导航、网络访问或浏览器持久化", v.Path, string(hit))
		}
		total += v.Bytes
		entry = entry || f.Name() == b.Entry
	}
	if !entry || total > 2<<20 {
		t.Fatal("入口缺失或超过 2 MiB")
	}
	if !slices.Equal(b.AllowedQueries, strings.Fields("agent_evidence catalog context home kb_projects kb_writeback_preview leader_conversation node_evidence preview queue unassigned usage_stats workspace")) {
		t.Fatal(b.AllowedQueries)
	}
	if !slices.Equal(b.AllowedActions, strings.Fields("accept_agent add_agent_node add_record approve archive_project clear_usage_stats create_project delete_job delete_target dismiss halt_agent infer_relations kb_put_doc kb_writeback_apply kb_writeback_undo launch_team_agent nudge_leader pin_project promote_record refresh_summary reject_agent remove_agent_node resolve_interaction run_job run_verify save_agent_wait save_charter save_job save_target save_ui_prefs scan_minutes send_team_agent spawn_leader sync_leader_progress toggle_inject toggle_job track_usage update_project")) {
		t.Fatal(b.AllowedActions)
	}
	if len(b.ActionMetadata) != 12 {
		t.Fatal(b.ActionMetadata)
	}
	if _, has := b.ActionMetadata["track_usage"]; has {
		t.Fatal("track_usage 不得触发宿主确认弹窗")
	}
	if _, has := b.ActionMetadata["save_ui_prefs"]; has {
		t.Fatal("save_ui_prefs 不得触发宿主确认弹窗")
	}
	for _, name := range strings.Fields("archive_project clear_usage_stats delete_job halt_agent kb_put_doc kb_writeback_apply kb_writeback_undo launch_team_agent remove_agent_node spawn_leader run_verify delete_target") {
		meta := b.ActionMetadata[name]
		if !meta.Confirm || meta.Destructive != slices.Contains(strings.Fields("archive_project clear_usage_stats delete_job halt_agent kb_writeback_apply kb_writeback_undo remove_agent_node delete_target"), name) {
			t.Fatal("确认权限不符", name)
		}
	}
	for _, q := range b.AllowedQueries {
		if slices.Contains(b.AllowedActions, q) {
			t.Fatalf("读写同名：%s", q)
		}
	}
	t.Logf("%d 个封包文件，共 %d 字节，%d 个查询、%d 个动作", len(files), total, len(b.AllowedQueries), len(b.AllowedActions))
}

func TestWebBundleProtocol(t *testing.T) {
	exe := os.Getenv("PROJECT_HUB_TEST_BINARY")
	if exe == "" {
		exe = filepath.Join(t.TempDir(), "project-hub")
		if b, e := exec.Command("go", "build", "-trimpath", "-o", exe, ".").CombinedOutput(); e != nil {
			t.Fatalf("%v: %s", e, b)
		}
	}
	var mu sync.Mutex
	todos := []ext.Todo{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" || r.URL.Path != "/api/v1/todos" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" {
			var req ext.CreateTodoRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Project != nil {
				t.Error("原生项目不可写", err)
			}
			todo := ext.Todo{ID: "node-x", Title: req.Title}
			todos = append(todos, todo)
			json.NewEncoder(w).Encode(map[string]any{"todo": todo})
			return
		}
		json.NewEncoder(w).Encode(ext.TodoListResult{Todos: todos})
	}))
	defer server.Close()
	h := exttest.StartWith(t, manifest, exttest.Program(t, exe), func(i *wire.InitializeParams) { i.Hub.URL = server.URL; i.Hub.Token = filepath.Base(t.TempDir()) })
	type fields = map[string]string
	marshal := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	goal, summary, pinned := "原目标", "旧摘要", ""
	changes := 0
	h.Answer("kb.owner", func(json.RawMessage) (any, error) {
		return wire.KBOwner{Name: "本人", Aliases: []string{}, Handles: []wire.KBHandle{}}, nil
	})
	h.Answer("kb.list", func(json.RawMessage) (any, error) {
		t.Error("会议事件不应触发列表请求")
		return wire.KBListResult{Items: []wire.KBEntry{}}, nil
	})
	h.Answer("kb.get", func(raw json.RawMessage) (any, error) {
		var r wire.KBGetParams
		if e := json.Unmarshal(raw, &r); e != nil {
			return nil, e
		}
		if r.Kind == "meetings" && r.ID == "minutes-x" {
			meta := fields{"source": "lark", "title": "独立项目例会", "content": "## Summary\n决定：补充离线验收"}
			return wire.KBGetResult{Detail: wire.KBDetail{Kind: r.Kind, ID: r.ID, Meta: marshal(meta)}}, nil
		}
		if r.Kind != "projects" || r.ID != "native" {
			return nil, fmt.Errorf("越界读取：%s", r.Kind)
		}
		mu.Lock()
		defer mu.Unlock()
		meta := map[string]any{"name": "原生项目", "goal": goal, "pinned": pinned}
		if changes > 0 {
			meta["provenance"] = map[string]any{"pinned": fields{"by": "ext:project-hub"}, "goal": fields{"by": "ext:project-hub"}, "summary": fields{"by": "ext:project-hub"}}
		}
		return wire.KBGetResult{Detail: wire.KBDetail{Kind: r.Kind, ID: r.ID, Meta: marshal(meta), Summary: summary}}, nil
	})
	h.Answer("kb.update", func(raw json.RawMessage) (any, error) {
		var u wire.KBUpdateParams
		if e := json.Unmarshal(raw, &u); e != nil || u.ID != "native" || u.Pinned == nil && !slices.Contains(u.Unlock, "pinned") || u.Summary == "" || u.Goal == "" {
			return nil, fmt.Errorf("写入参数错误：%s", raw)
		}
		mu.Lock()
		defer mu.Unlock()
		before := map[string]json.RawMessage{"goal": marshal(goal), "pinned": marshal(pinned), "summary": marshal(summary)}
		goal, summary = u.Goal, u.Summary
		if u.Pinned != nil {
			pinned = *u.Pinned
		} else {
			pinned = ""
		}
		changes++
		return wire.KBUpdateResult{ID: u.ID, Before: before}, nil
	})
	checkKB := func(n int) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if changes != n || n == 1 && (pinned == "" || goal != "新目标" || summary == "旧摘要") || n != 1 && (pinned != "" || goal != "原目标" || summary != "旧摘要") {
			t.Fatal(changes, goal, pinned, summary)
		}
	}
	query := func(name string, a fields) json.RawMessage {
		t.Helper()
		var r wire.UIQueryResult
		if e := h.Call("ui.query", wire.UIQueryParams{Contribution: "board", Query: name, Params: marshal(a), Placement: "nav_page", Size: "full", UIVersion: 18, Platform: "ios"}, &r); e != nil {
			t.Fatal(name, e)
		}
		if !json.Valid(r.Data) || len(r.Data) >= 512<<10 {
			t.Fatal("查询响应错误", name)
		}
		return r.Data
	}
	action := func(name string, a fields) string {
		t.Helper()
		var r wire.UIBundleActionResult
		if e := h.Call("ui.action", wire.UIParams{Contribution: "board", Action: name, Params: marshal(a), Placement: "nav_page", Size: "full", UIVersion: 18, Platform: "web"}, &r); e != nil {
			t.Fatal(name, e)
		}
		var out fields
		if e := json.Unmarshal(r.Data, &out); e != nil {
			t.Fatal(name, e)
		}
		return out["id"]
	}
	if !strings.Contains(string(query("home", fields{})), `"projects":[]`) {
		t.Fatal("工作台被原生项目污染")
	}
	id := action("create_project", fields{"name": "独立项目", "goal": "新目标", "linked_kb_projects": "native"})
	target := action("save_target", fields{"project": id, "name": "耗时", "target": "200", "unit": "ms"})
	if id == "" || target == "" {
		t.Fatal(id, target)
	}
	action("save_charter", fields{"project": id, "north_star": "docs/star.md"})
	action("add_record", fields{"project": id, "title": "会议确认", "content": "按天统计", "column": "decisions"})
	ws := string(query("workspace", fields{"project": id}))
	for _, want := range []string{"独立项目", target, "按天统计", "docs/star.md", `"digest":`, `"routine_presets":`, `"targets":`, `"ui_prefs":`} {
		if !strings.Contains(ws, want) {
			t.Fatal(want, ws)
		}
	}
	// Verify round-trip protocol for local-only telemetry and view preferences (silent save + stats read + clear).
	action("save_ui_prefs", fields{"last_subview": "charter", "topology_mode": "list", "canvas_zoom": "1.15"})
	if ws2 := string(query("workspace", fields{"project": id})); !strings.Contains(ws2, `"last_subview":"charter"`) || !strings.Contains(ws2, `"topology_mode":"list"`) {
		t.Fatal("视图偏好未持久化", ws2)
	}
	action("track_usage", fields{"events": `[{"kind":"view_enter","target":"topology","session_start":true},{"kind":"action_click","target":"canvas_focus_latest"}]`})
	if st := string(query("usage_stats", fields{})); !strings.Contains(st, `"canvas_focus_latest"`) || !strings.Contains(st, `"sessions":1`) {
		t.Fatal("埋点统计未生效", st)
	}
	action("clear_usage_stats", fields{})
	if st := string(query("usage_stats", fields{})); !strings.Contains(st, `"total_events":0`) || !strings.Contains(st, `"last_subview":"charter"`) {
		t.Fatal("清空统计异常或误删视图偏好", st)
	}
	var diff struct{ Revision string }
	if e := json.Unmarshal(query("kb_writeback_preview", fields{"project": id, "target": "native"}), &diff); e != nil || diff.Revision == "" {
		t.Fatal("无预览版本", e)
	}
	checkKB(0)
	hist := action("kb_writeback_apply", fields{"project": id, "target": "native", "fields": "goal,pinned,summary", "revision": diff.Revision})
	checkKB(1)
	action("kb_writeback_undo", fields{"project": id, "history": hist, "mode": "restore"})
	checkKB(2)
	// The SDK delivers events asynchronously; wait for a new snapshot to publish instead of assuming the next query sees it.
	if e := h.Hear("event.kb.changed", wire.KBChangedEvent{Kind: "meetings", ID: "minutes-x", What: "updated"}); e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(string(query("workspace", fields{"project": id})), "补充离线验收") {
		if time.Now().After(deadline) {
			t.Fatal("实际进程未处理入库事件")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var raw json.RawMessage
	if e := h.Call("ui.render", wire.UIParams{Contribution: "declarative", Placement: "extension_page", Size: "full", UIVersion: 18}, &raw); e != nil {
		t.Fatal(e)
	}
	if e := exttest.CheckView(raw, false); e != nil || !strings.Contains(string(raw), "独立项目") || !strings.Contains(string(raw), "stat_grid") {
		t.Fatal(e, string(raw))
	}
}
