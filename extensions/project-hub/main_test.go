package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/mcpserver"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func TestManifestConfig020Compatibility(t *testing.T) {
	// Hub rejects saved config keys not declared in the manifest before starting the extension.
	var m struct {
		Configuration struct {
			Properties map[string]struct {
				Type    string
				Default bool
			}
		}
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	props := m.Configuration.Properties
	for _, key := range []string{"scan_minutes", "use_model", "lark_intake", "classify"} {
		if props[key].Type != "boolean" {
			t.Errorf("0.2.0 配置键 %s 缺失或不再是布尔类型", key)
		}
	}
	if _, duplicate := props["meeting_events"]; duplicate || !props["scan_minutes"].Default {
		t.Error("会议事件只能使用默认开启的 scan_minutes 开关")
	}
}

func TestBinary(t *testing.T) {
	if e := wire.ValidateJSON("Manifest", authorManifest); e != nil {
		t.Fatal(e)
	}
	if e := wire.ValidateJSON("Manifest", manifest); e != nil {
		t.Fatal(e)
	}
	path := os.Getenv("PROJECT_HUB_TEST_BINARY")
	if path == "" {
		path = filepath.Join(t.TempDir(), "project-hub")
		cmd := exec.Command("go", "build", "-trimpath", "-o", path, ".")
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%v: %s", e, b)
		}
	}
	init := exttest.Check(t, manifest, exttest.Program(t, path))
	t.Logf("进程握手 %s %s protocol=%d", init.ID, init.Version, init.Protocol)
	exttest.CheckMCPTools(t, manifest, exttest.Program(t, path))
}

func TestProtocol(t *testing.T) {
	var writes, models, logs atomic.Int32
	var paged atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/api/v1/todos" {
			switch r.URL.Path {
			case "/api/v1/machines":
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"machines":[{"id":"lab","name":"Lab GPU","online":true,"os":"linux"}]}`))
				return
			case "/api/v1/launchers":
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"launchers":[{"name":"claude-main","display_name":"Claude 主力","agent":"claude","model":"claude-opus-5-5","machines":["lab"]}]}`))
				return
			case "/api/v1/sessions":
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"sessions":[]}`))
				return
			case "/api/v1/interactions":
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"interactions":[]}`))
				return
			case "/api/v1/assistant/leaders":
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"leaders":[]}`))
				return
			case "/api/v1/assistant":
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"machine_id":"lab","main":"main-chat"}`))
				return
			}
			t.Error(r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" {
			writes.Add(1)
			w.Write([]byte(`{"todo":{"id":"t1","title":"测试验证","project":"demo"}}`))
			return
		}
		if r.URL.Query().Get("limit") != "200" {
			t.Error("未使用分页请求")
		}
		if paged.Load() {
			switch r.URL.Query().Get("cursor") {
			case "":
				w.Write([]byte(`{"todos":[{"id":"t1","title":"测试验证","project":"demo"}],"has_more":true,"next_cursor":"next"}`))
			case "next":
				w.Write([]byte(`{"todos":[{"id":"t1","title":"测试验证","project":"demo"},{"id":"t2","title":"第二页","project":"demo","after":["t1"]},{"id":"free","title":"未归属"}]}`))
			default:
				t.Error("无效游标")
			}
			return
		}
		w.Write([]byte(`{"todos":[{"id":"t1","title":"测试验证","project":"demo"},{"id":"old","title":"近期关闭","project":"demo","done_at":"2025-01-01T00:00:00Z"},{"id":"free","title":"未归属"}],"partial":true,"closed_has_more":true,"closed_next_cursor":"history"}`))
	}))
	defer server.Close()
	var run exttest.Run
	if path := os.Getenv("PROJECT_HUB_TEST_BINARY"); path != "" {
		run = exttest.Program(t, path)
	} else {
		run = exttest.Serve(t, program())
	}
	host := exttest.StartWith(t, manifest, run, func(i *wire.InitializeParams) {
		i.Hub.URL = server.URL
		i.Hub.Token = filepath.Base(t.TempDir())
		i.Config = json.RawMessage(`{"scan_minutes":false,"use_model":true}`)
	})
	projects := []wire.KBEntry{{Kind: "projects", ID: "gone", Name: "合并旧项"}, {Kind: "projects", ID: "demo", Name: "示例"}, {Kind: "projects", ID: "skip", Name: "忽略旧项"}}
	host.Answer("kb.list", func(raw json.RawMessage) (any, error) {
		var p wire.KBListParams
		if err := json.Unmarshal(raw, &p); err != nil || p.Kind != "projects" {
			return wire.KBListResult{Items: []wire.KBEntry{}}, err
		}
		return wire.KBListResult{Items: projects, Total: len(projects)}, nil
	})
	host.Answer("kb.get", func(raw json.RawMessage) (any, error) {
		var p wire.KBGetParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		status := map[string]string{"gone": "merged", "skip": "ignored", "demo": "active"}[p.ID]
		meta, _ := json.Marshal(map[string]string{"name": "示例", "status": status})
		return wire.KBGetResult{Detail: wire.KBDetail{Kind: "projects", ID: p.ID, Meta: meta}}, nil
	})
	host.Answer("model.complete", func(raw json.RawMessage) (any, error) {
		models.Add(1)
		return wire.ModelCompleteResult{Model: "sample", Text: "合成摘要", StopReason: "end_turn", Usage: wire.ModelUsage{Requests: 1}}, nil
	})
	host.Answer("kb.update", func(raw json.RawMessage) (any, error) {
		var u wire.KBUpdateParams
		if e := json.Unmarshal(raw, &u); e != nil || u.Log != "合成摘要" || u.Kind != "projects" || u.ID != "demo" {
			t.Error("原生项目日志参数不符")
		}
		logs.Add(1)
		return wire.KBUpdateResult{ID: "demo"}, nil
	})
	var created wire.MCPToolCallResult
	projectArgs := wire.MCPToolArguments(`{"action":"create","name":"示例","project":"demo","linked_kb_projects":"demo","product_doc":"docs/PRODUCT.md","targets":[{"id":"perf","name":"构建耗时","target":"5","unit":"min"},{"name":"首屏耗时","target":"500"}]}`)
	if err := host.Call("mcp_tools.do", wire.MCPToolDoParams{Contribution: "projecthub_project", Args: projectArgs, RequestID: "create-demo"}, &created); err != nil || created.Text != "demo" {
		t.Fatal(err, created)
	}
	for _, slot := range []string{"board", "overview", "panel"} {
		var raw json.RawMessage
		placement := map[string]string{"board": "nav_page", "overview": "overview_card", "panel": "side_panel"}[slot]
		size := "full"
		if slot == "overview" {
			size = "compact"
		}
		params := wire.UIParams{Contribution: slot, UIVersion: 18, Placement: placement, Size: size, Platform: "web"}
		if e := host.Call("ui.render", params, &raw); e != nil {
			t.Fatal(e)
		}
		if e := exttest.CheckView(raw, slot == "overview"); e != nil {
			t.Fatal(e)
		}
		var v wire.View
		_ = json.Unmarshal(raw, &v)
		if len(v.Sections) < 2 || !strings.Contains(string(raw), "1 个项目") || strings.Contains(string(raw), "旧项") {
			t.Fatalf("%s 未加载数据：%s", slot, raw)
		}
	}
	for _, platform := range []string{"ios", "android", "mac", "web"} {
		params := wire.UIParams{Contribution: "declarative", UIVersion: 18, Placement: "extension_page", Size: "full", Platform: platform, State: `{"project":"demo"}`}
		var raw json.RawMessage
		if e := host.Call("ui.render", params, &raw); e != nil {
			t.Fatal(e)
		}
		if e := exttest.CheckView(raw, false); e != nil {
			t.Fatal(e)
		}
		params.Action = "summary"
		if platform == "web" {
			params.Action = "sync"
			params.Values = map[string]string{"linked": "demo"}
		}
		var res wire.ActionResult
		if e := host.Call("ui.action", params, &res); e != nil || res.View == nil {
			t.Fatalf("%s action: %s %v", platform, res.Toast, e)
		}
	}
	if models.Load() != 4 || logs.Load() != 1 {
		t.Fatal("双向 RPC 次数异常", models.Load(), logs.Load())
	}
	var result wire.MCPToolCallResult
	args := wire.MCPToolArguments(`{"project":"demo","title":"测试验证","column":"explainers","content":"分页验证证据"}`)
	req := wire.MCPToolCallParams{Contribution: "projecthub_record", Args: args}
	var card wire.MCPToolDescribeResult
	if err := host.Call("mcp_tools.describe", req, &card); err != nil || card.Summary == "" {
		t.Fatal(err)
	}
	if err := host.Call("mcp_tools.call", req, &result); err == nil || writes.Load() != 0 {
		t.Fatal("绕过确认")
	}
	for range 2 {
		if e := host.Call("mcp_tools.do", wire.MCPToolDoParams{Contribution: req.Contribution, Args: args, RequestID: "sample-request"}, &result); e != nil {
			t.Fatal(e)
		}
	}
	if writes.Load() != 0 {
		t.Fatal(writes.Load())
	}
	call := func(tool wire.MCPToolName, args string) string {
		t.Helper()
		var res wire.MCPToolCallResult
		if e := host.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: tool, Args: wire.MCPToolArguments(args)}, &res); e != nil {
			t.Fatal(e)
		}
		return res.Text
	}
	if entries := call("projecthub_overview", `{}`); !strings.Contains(entries, "示例") || strings.Contains(entries, "旧项") {
		t.Fatal(entries)
	}
	for _, usePages := range []bool{false, true} {
		paged.Store(usePages)
		if usePages {
			var res wire.MCPToolCallResult
			if e := host.Call("mcp_tools.do", wire.MCPToolDoParams{Contribution: "projecthub_project", Args: wire.MCPToolArguments(`{"action":"update","project":"demo","note":"分页测试"}`), RequestID: "refresh"}, &res); e != nil {
				t.Fatal(e)
			}
		}
		var preview wire.UIQueryResult
		if err := host.Call("ui.query", wire.UIQueryParams{Contribution: "board", Query: "preview", Params: json.RawMessage(`{}`), Placement: "nav_page", Size: "full", UIVersion: 18, Platform: "web"}, &preview); err != nil {
			t.Fatal(err)
		}
		plan := string(preview.Data)
		if !strings.Contains(plan, "未归属") || strings.Contains(plan, "近期关闭") || strings.Contains(plan, "第二页") != usePages {
			t.Fatal(plan)
		}
		text := call("projecthub_overview", `{"project":"demo","include_catalog":"true"}`)
		if !strings.Contains(text, "构建耗时") || !strings.Contains(text, "首屏耗时") || strings.Count(text, "分页验证证据") != 1 || strings.Contains(text, `"catalog":`) || strings.Contains(text, `"todos":`) || !strings.Contains(text, `"digest":`) {
			t.Fatal(text)
		}
	}
	for _, name := range strings.Fields("queue preview context apply organize track node dispatch blueprint") {
		if e := host.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: wire.MCPToolName("projecthub_" + name), Args: wire.MCPToolArguments(`{}`)}, &result); e == nil {
			t.Fatal("旧工具仍可调用", name)
		}
	}
	if e := host.Call("schedule.run", map[string]any{"contribution": "pulse", "run": "sample-run", "attempt": 1, "due": "2026-01-01T00:00:00Z", "time_zone": "UTC", "language": "zh-Hans"}, &wire.ScheduleRunResult{}); e != nil {
		t.Fatal(e)
	}
}

// TestBinaryMCPServer verifies that the compiled binary satisfies Persona assistant_mcp.go's --help / requires / allow rules and full stdio flow.
func TestBinaryMCPServer(t *testing.T) {
	path := os.Getenv("PROJECT_HUB_TEST_BINARY")
	if path == "" {
		path = filepath.Join(t.TempDir(), "project-hub")
		cmd := exec.Command("go", "build", "-trimpath", "-o", path, ".")
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%v: %s", e, b)
		}
	}

	// 1. Parse manifest contributes.mcp_servers and verify requires and allow expansion per Persona assistant_mcp.go rules.
	var m struct {
		Version     string `json:"version"`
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
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != mcpserver.ServerVersion || len(m.Contributes.MCPServers) != 1 {
		t.Fatalf("manifest 版本或 mcp_servers 数量不符：ver=%s servers=%+v", m.Version, m.Contributes.MCPServers)
	}
	srv := m.Contributes.MCPServers[0]
	// Verify binary --help / help / -h all exit 0 and include every token in requires (matching assistant_mcp.go:mcpHasRequired).
	for _, flag := range []string{"--help", "-h", "help"} {
		out, err := exec.Command(path, flag).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s failed: %v (%s)", path, flag, err, out)
		}
		for _, word := range srv.Requires {
			if !strings.Contains(string(out), word) {
				t.Fatalf("%s %s 缺少 requires 词项 %q：%s", path, flag, word, out)
			}
		}
	}
	// Verify allow short names match mcpserver.ToolNames() 1:1 and simulate assistant_mcp.go expansion to mcp__<id>__<tool>.
	if !slices.Equal(srv.Allow, mcpserver.ToolNames()) {
		t.Fatalf("manifest allow 与 mcpserver 工具集不一致：manifest=%v server=%v", srv.Allow, mcpserver.ToolNames())
	}
	var expanded []string
	for _, name := range srv.Allow {
		if strings.Contains(name, "__") {
			t.Fatalf("manifest allow 必须使用短名，不应预带 mcp__ 前缀：%q", name)
		}
		expanded = append(expanded, "mcp__"+srv.ID+"__"+name)
	}
	wantExpanded := []string{
		"mcp__projecthub__canvas_link",
		"mcp__projecthub__local_project",
		"mcp__projecthub__local_record",
		"mcp__projecthub__local_target",
		"mcp__projecthub__local_prefs",
	}
	if !slices.Equal(expanded, wantExpanded) {
		t.Fatalf("展开工具规则不符：got=%v want=%v", expanded, wantExpanded)
	}

	// 2. Launch the real binary `project-hub mcp --data <dir>` to verify the end-to-end stdio JSON-RPC 2.0 flow (including high-risk rejection).
	dataDir := t.TempDir()
	script := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"local_project","arguments":{"action":"create","project":"e2e","name":"端到端项目","dirs":"lab:/repo/e2e"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"canvas_link","arguments":{"project":"e2e","items":[{"machine":"lab","session":"p1","title":"上游"},{"machine":"lab","session":"c1","parent_key":"lab/p1","title":"下游"}]}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"local_record","arguments":{"project":"e2e","column":"facts","title":"结论","content":"免审批直写生效"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"local_target","arguments":{"project":"e2e","name":"响应延迟","target":"200","unit":"ms"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"local_prefs","arguments":{"last_subview":"topology","topology_mode":"canvas","canvas_zoom":1.1}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"local_project","arguments":{"action":"archive","project":"e2e"}}}`,
	}, "\n") + "\n"

	cmd := exec.Command(path, "mcp", "--data", dataDir)
	cmd.Stdin = strings.NewReader(script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("project-hub mcp failed: %v\nstderr: %s", err, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 8 {
		t.Fatalf("期望 8 行 JSON-RPC 响应（通知无回复），实际 %d：\n%s", len(lines), stdout.String())
	}
	// The final archive call must return isError=true.
	var last struct {
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[7]), &last); err != nil || !last.Result.IsError {
		t.Fatalf("archive 破坏性操作未被二进制拒止：%s", lines[7])
	}
	st, err := store.Load(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	p := st.Projects["e2e"]
	if p == nil || p.Status != "active" || p.Agents["lab/c1"] == nil || p.Agents["lab/c1"].ParentKey != "lab/p1" || len(p.Records) != 1 || len(p.Targets) != 1 {
		t.Fatalf("二进制 mcp 落盘状态不符：%+v", p)
	}
	if gotPrefs := store.NewUsageStore(dataDir).UIPrefs(); gotPrefs.CanvasZoom != 1.1 {
		t.Fatalf("二进制 local_prefs 未写入 usage.json：%+v", gotPrefs)
	}
}
