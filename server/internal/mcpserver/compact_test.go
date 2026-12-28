package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/foldadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestSOTAProxyHarness(t *testing.T) {
	if os.Getenv("PERSONA_TEST_SOTA_PROXY_CHILD") != "1" {
		return
	}
	lang := os.Getenv("PERSONA_TEST_SOTA_PROXY_LANGUAGE")
	scene, ok := toolfold.ParseScene(os.Getenv("PERSONA_TEST_SOTA_PROXY_SCENE"))
	if !ok {
		t.Fatal("fixture requires a scene")
	}
	names := append(slices.DeleteFunc(toolfold.SOTACoreForScene(scene), func(name string) bool { return name == toolfold.DispatchTool }),
		"task_plan", "schedule_routine", "conversation_new")
	base := prompts.LocalizeWireTools(prompts.WireTools(names, true), lang)
	var tools []foldNodeTool
	for _, tool := range foldadapt.Surface(scene, base, lang) {
		tools = append(tools, foldNodeTool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema, DeferLoading: tool.DeferLoading})
	}
	var loading []assistantwire.SOTALoadingHint
	if os.Getenv("PERSONA_TEST_SOTA_OVERSIZED_PIN") == "1" {
		tools = append(tools, foldNodeTool{Name: "fixture_oversized_pin", Description: strings.Repeat("Detailed fixture declaration. ", 1_000),
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), DeferLoading: true})
		loading = []assistantwire.SOTALoadingHint{{Name: "fixture_oversized_pin", Requested: assistantwire.CapabilityPinned}}
	}
	reply := map[string]any{"folding": true, "sota_surface": true, "sota_scene": scene.Name(), "sota_loading": loading,
		"tools": tools, "tool_language": lang, "session": scene.Name()}
	encoded, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	dialNode = func(_ context.Context, req any) ([]byte, error) {
		m := req.(map[string]any)
		switch m["kind"] {
		case "mcp.tools":
			if m["with_sota_surface"] != true || m["with_sota_surface_scene"] != true {
				return nil, errors.New("missing SOTA opts from the MCP server")
			}
			if client, ok := m["sota_client"].(*assistantwire.SOTAClientBudget); !ok || client.Client != assistantwire.CapabilityBudgetAntigravity || client.BudgetBytes != 26_000 {
				return nil, errors.New("missing the proxy-negotiated Antigravity budget")
			}
			return encoded, nil
		case "mcp.call":
			if m["name"] != "task_plan" {
				return nil, fmt.Errorf("unexpected node call %v", m["name"])
			}
			want := assistantwire.MCPCallVia("") // Antigravity is never advertised a promotion (#36669)
			if string(m["args"].(json.RawMessage)) == `{"wait_seconds":1}` {
				want = assistantwire.MCPCallViaFold
			}
			got, _ := m["via"].(string)
			if got != string(want) {
				return nil, fmt.Errorf("task_plan call via %q, want %q", got, want)
			}
			return []byte(`{"content":[{"type":"text","text":"native task plan reached the node"}]}`), nil
		default:
			return nil, fmt.Errorf("unexpected request %v", m["kind"])
		}
	}
	if err := Serve(context.Background(), "test", os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0) // stdout is the child's real MCP transport.
}

type sotaListedTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type sotaMCPReply struct {
	ID     int
	Method string
	Error  json.RawMessage
	Result struct {
		Tools   []sotaListedTool
		Meta    map[string]bool `json:"_meta"`
		Content []struct{ Text string }
	}
}

func TestSOTAThroughAntigravityProxy(t *testing.T) {
	for _, scene := range []toolfold.Scene{toolfold.SceneMain, toolfold.SceneLeader} {
		for _, lang := range []string{"en", "zh-Hans", "ja"} {
			t.Run(scene.Name()+"/"+lang, func(t *testing.T) { testSOTAThroughAntigravityProxy(t, scene, lang, false) })
		}
	}
	t.Run("oversized manual pin", func(t *testing.T) { testSOTAThroughAntigravityProxy(t, toolfold.SceneMain, "en", true) })
}

func testSOTAThroughAntigravityProxy(t *testing.T, scene toolfold.Scene, lang string, oversizedPin bool) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for the Antigravity proxy")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := filepath.Abs("../../../integrations/antigravity/mcp-proxy.mjs")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, proxy, "--agent", self, "-test.run=^TestSOTAProxyHarness$")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_SOTA_PROXY_CHILD=1", "PERSONA_TEST_SOTA_PROXY_LANGUAGE="+lang,
		"PERSONA_TEST_SOTA_PROXY_SCENE="+scene.Name(), "PERSONA_ASSISTANT=1")
	if oversizedPin {
		cmd.Env = append(cmd.Env, "PERSONA_TEST_SOTA_OVERSIZED_PIN=1")
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); cancel(); _ = cmd.Wait() })
	reader := bufio.NewReader(stdout)
	send := func(raw string) {
		t.Helper()
		if _, err := fmt.Fprintln(stdin, raw); err != nil {
			t.Fatal(err)
		}
	}
	read := func() sotaMCPReply {
		t.Helper()
		raw, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read proxy reply: %v", err)
		}
		var reply sotaMCPReply
		if err := json.Unmarshal(raw, &reply); err != nil || len(reply.Error) != 0 {
			t.Fatalf("unexpected proxy reply %s: %v", raw, err)
		}
		return reply
	}
	send(`{"jsonrpc":"2.0","method":"initialize","id":1,"params":{"clientInfo":{"name":"antigravity"}}}`)
	if read().ID != 1 {
		t.Fatal("initialize did not complete")
	}
	send(`{"jsonrpc":"2.0","method":"tools/list","id":2}`)
	list := read()
	var total int
	names := make([]string, 0, len(list.Result.Tools))
	for _, tool := range list.Result.Tools {
		// Marshal the same three fields used by the JavaScript proxy.
		data, err := json.Marshal(tool)
		if err != nil {
			t.Fatal(err)
		}
		total += len(data) + toolfold.DeclarationOverhead
		names = append(names, tool.Name)
	}
	core := toolfold.SOTACoreForScene(scene)
	slices.Sort(core)
	wantNames := append(slices.Clone(core), "persona_tools_search", "persona_tool_call")
	if total > toolfold.MainSOTABudget || !list.Result.Meta["persona/toolBudgetApplied"] || slices.Contains(names, "task_plan") ||
		!slices.Equal(names, wantNames) {
		t.Fatalf("initial budget/list: %d B, got %v, want %v", total, names, wantNames)
	}
	for _, name := range core {
		if !slices.Contains(names, name) {
			t.Fatalf("proxy lost core declaration %q", name)
		}
	}
	for _, name := range []string{"conversation_new"} {
		if slices.Contains(names, name) {
			t.Fatalf("default list eagerly loaded %q", name)
		}
	}
	t.Logf("Antigravity startup %d weighted B, %d core + 2 meta", total, len(core))
	if oversizedPin {
		send(`{"jsonrpc":"2.0","method":"tools/call","id":9,"params":{"name":"persona_tools_search","arguments":{"names":["fixture_oversized_pin"],"compact":true}}}`)
		result := read()
		var hit struct {
			Tools []sotaListedTool
		}
		if result.ID != 9 || len(result.Result.Content) != 1 || json.Unmarshal([]byte(result.Result.Content[0].Text), &hit) != nil ||
			len(hit.Tools) != 1 || hit.Tools[0].Name != "fixture_oversized_pin" ||
			strings.Contains(result.Result.Content[0].Text, `"promoted"`) {
			t.Fatalf("the oversized manual pin did not stay discoverable and folded: %+v", result)
		}
	}
	send(`{"jsonrpc":"2.0","method":"tools/call","id":3,"params":{"name":"persona_tools_search","arguments":{"names":["task_plan"]}}}`)
	search := read()
	if search.ID != 3 || len(search.Result.Content) != 1 {
		t.Fatalf("unexpected search %+v", search)
	}
	var hit struct {
		Tools []sotaListedTool
	}
	if err := json.Unmarshal([]byte(search.Result.Content[0].Text), &hit); err != nil ||
		strings.Contains(search.Result.Content[0].Text, `"promoted"`) ||
		len(hit.Tools) != 1 || hit.Tools[0].Name != "task_plan" {
		t.Fatalf("search did not return task_plan unpromoted: %s (%v)", search.Result.Content[0].Text, err)
	}
	var typed, expected map[string]any
	_ = json.Unmarshal(hit.Tools[0].InputSchema, &typed)
	_ = json.Unmarshal(toolschema.Portable(prompts.RoleDispatchTool("task_plan", lang).InputSchema), &expected)
	taskFields := typed["properties"].(map[string]any)["tasks"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	fields := len(taskFields) + len(typed["properties"].(map[string]any))
	// Count both agent_notes in each task and preview_parents at the top level, plus role_pipeline, read_scopes
	// and runtime (#35061) and boundary_constraints (#41147) in each task (the role-dispatch schema renders with
	// collaboration roles on and execution pools off).
	if !reflect.DeepEqual(typed, expected) || fields != 55 {
		t.Fatalf("the proxy did not preserve the 55-field typed schema (got %d fields)", fields)
	}
	// No tools/list_changed follows the search: the next line is this call's reply (#36669).
	send(`{"jsonrpc":"2.0","method":"tools/call","id":8,"params":{"name":"task_plan","arguments":{"wait_seconds":0}}}`)
	if result := read(); result.ID != 8 || len(result.Result.Content) != 1 || result.Result.Content[0].Text != "native task plan reached the node" {
		t.Fatalf("a direct call after the search: %+v", result)
	}
	send(`{"jsonrpc":"2.0","method":"tools/list","id":4}`)
	if after := read(); after.ID != 4 || !reflect.DeepEqual(after.Result, list.Result) {
		t.Fatalf("the search changed tools/list: %+v", after.Result.Tools)
	}
	t.Logf("Antigravity list unchanged after the search, %d weighted B", total)
	send(`{"jsonrpc":"2.0","method":"tools/call","id":5,"params":{"name":"persona_tool_call","arguments":{"name":"task_plan","arguments":{"wait_seconds":1}}}}`)
	if result := read(); len(result.Result.Content) != 1 || result.Result.Content[0].Text != "native task plan reached the node" {
		t.Fatalf("persona_tool_call did not reach task_plan: %+v", result)
	}
}

func TestSOTAClaudeInitializationSharesLanguageGuidanceOnce(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	installFoldRecorder(t, []byte(`{"folding":true,"sota_surface":true,"tool_language":"en","tools":[]}`), nil)
	state := &atomic.Pointer[string]{}
	ctx := context.WithValue(context.Background(), mcpLanguageKey{}, state)
	got := initializeInstructions(ctx, "", "claude-code")
	if n := strings.Count(got, prompts.MCPLanguageGuidance("en")); n != 1 {
		t.Fatalf("English language guidance appeared %d times: %q", n, got)
	}
}

// Searching folded tools returns matches but never expands the advertised surface for any client (#41245):
// the reply carries no promoted names, no tools/list_changed is emitted, and the list bytes stay identical.
func TestSOTASearchNeverExpandsListAtUnitLevel(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	oldDial := dialNode
	t.Cleanup(func() { dialNode = oldDial })
	dialNode = func(context.Context, any) ([]byte, error) { return sotaSessionCatalog("rev", "main"), nil }
	state := &sotaConnection{}
	ctx := context.WithValue(t.Context(), sotaConnectionKey{}, state)
	first, err := listToolsOnce(ctx, toolSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	wantStartup := []string{"ask_user", "persona_tools_search", "persona_tool_call"}
	var firstNames []string
	for _, tool := range first.Tools {
		firstNames = append(firstNames, tool["name"].(string))
	}
	if !slices.Equal(firstNames, wantStartup) {
		t.Fatalf("startup list = %v, want %v", firstNames, wantStartup)
	}
	result := foldSearchRoute(ctx, json.RawMessage(`{"names":["task_plan"]}`), false)
	if result.rpcErr != nil || result.answer == nil {
		t.Fatalf("search route: %+v", result)
	}
	text, isError := foldResultText(t, result.answer)
	if isError || !strings.Contains(text, `"task_plan"`) {
		t.Fatalf("search did not return task_plan: isError=%v text=%q", isError, text)
	}
	if strings.Contains(text, `"promoted"`) {
		t.Fatalf("search reply still promotes tools: %s", text)
	}
	if got := state.current(); len(got.Tools) != len(first.Tools) || got.Tools[0]["name"] != "ask_user" {
		t.Fatalf("search mutated the advertised list: %+v", got.Tools)
	}
}

func TestSOTAClientBudgetReportsOnlyTheLastAdvertisedDirectory(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	installFoldRecorder(t, sotaSessionCatalog("rev-1", "main"), nil)
	state := &sotaConnection{}
	state.initializeBudget("codex", 26_000)
	ctx := context.WithValue(t.Context(), sotaConnectionKey{}, state)
	initial, err := listToolsOnce(ctx, toolSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	if ad := state.clientBudget().Advertised; ad != nil {
		t.Fatalf("an unwritten list was reported as advertised: %+v", ad)
	}
	// A search never expands the list, so the measured advertisement stays the startup list.
	if result := foldSearchRoute(ctx, json.RawMessage(`{"names":["task_plan"]}`), false); result.answer == nil {
		t.Fatalf("search route returned no answer: %+v", result)
	}
	if ad := state.clientBudget().Advertised; ad != nil {
		t.Fatalf("a search before tools/list was recorded as advertised: %+v", ad)
	}
	state.rememberAdvertisement(initial)
	latest := state.current()
	state.rememberAdvertisement(latest)
	var weighted int
	for _, tool := range latest.Tools {
		weighted += definitionSize(tool)
	}
	if ad := state.clientBudget().Advertised; ad == nil || ad.Session != "main" || ad.Revision != "rev-1" || ad.UsedBytes != weighted {
		t.Fatalf("unexpected measured budget: %+v, want %d bytes", ad, weighted)
	}
	state.initializeBudget("claude-code", 0)
	if next := state.clientBudget(); next.Advertised != nil || next.BudgetBytes != 40_000 || next.Client != assistantwire.CapabilityBudgetClaudeCode {
		t.Fatalf("a different negotiated budget inherited stale measurements: %+v", next)
	}
}

func TestSOTACatalogChargesAndAdvertisesOneDefinitionPerName(t *testing.T) {
	definition := func(description string) map[string]any {
		return map[string]any{"name": "ask_user", "description": description, "inputSchema": json.RawMessage(`{"type":"object"}`)}
	}
	first, duplicate := definition("permitted definition"), definition(strings.Repeat("x", toolfold.MainSOTABudget))
	snap := sotaCatalog(t.Context(), toolSnapshot{}, toolfold.SceneMain, []map[string]any{first, duplicate}, nil)
	if len(snap.Tools) != 3 || snap.Tools[0]["description"] != first["description"] || !snap.Fold.core["ask_user"] {
		t.Fatalf("expected the first definition and two meta-tools, got %d: %v", len(snap.Tools), snap.Fold.core)
	}
	var total int
	for _, tool := range snap.Tools {
		total += definitionSize(tool)
	}
	if total > toolfold.MainSOTABudget {
		t.Fatalf("duplicate exceeded the declaration budget: %d", total)
	}
}

// Exercise the lookup from the actual turn, not a separate example request.
func reviewLookup(t *testing.T, mine bool) json.RawMessage {
	t.Helper()
	s := prompts.Snapshot{Asked: []prompts.SnapshotAsked{{TodoID: "todo_fixture", Mine: mine, NeedsRecheck: true}}}
	var text string
	if mine {
		text = prompts.RenderSnapshot(s)
	} else {
		text = prompts.RenderSnapshotDirect(s, "English")
	}
	_, after, ok := strings.Cut(text, "persona_tools_search with ")
	var query json.RawMessage
	if !ok || !strings.Contains(after, "persona_tool_call") || json.NewDecoder(strings.NewReader(after)).Decode(&query) != nil {
		t.Fatalf("missing question tool lookup in %q", text)
	}
	return query
}

func TestSOTAFoldedTodoReview(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	for _, scene := range []toolfold.Scene{toolfold.SceneMain, toolfold.SceneLeader} {
		for _, restricted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restricted=%t", scene.Name(), restricted), func(t *testing.T) {
				names := []string{"task_get", "task_update", "todo_list", "todo_create", "todo_update"}
				var denied []string
				if restricted {
					denied = []string{"todo_update"} // todo_get is absent from the authorized catalog.
				} else {
					names = append(names, "todo_get")
				}
				tools := foldadapt.Surface(scene, prompts.WireTools(names, true), "en", denied...)
				body, err := json.Marshal(map[string]any{"folding": true, "sota_surface": true, "sota_scene": scene.Name(), "tools": tools})
				if err != nil {
					t.Fatal(err)
				}
				node := installFoldRecorder(t, body, nil)
				ctx := context.WithValue(t.Context(), sotaConnectionKey{}, &sotaConnection{})
				snap, err := listToolsOnce(ctx, toolSnapshot{})
				if err != nil || snap.SOTA == nil || snap.Fold == nil {
					t.Fatalf("compact catalog: %v", err)
				}
				for _, name := range []string{"todo_get", "todo_update", "todo_list", "todo_create"} {
					if hasAdvertisedTool(snap.Tools, name) {
						t.Fatalf("startup advertised %s", name)
					}
				}
				for _, query := range []json.RawMessage{
					json.RawMessage(`{"names":["todo_get","todo_update","todo_list","todo_create"]}`),
					reviewLookup(t, true), reviewLookup(t, false),
				} {
					search := foldSearchRoute(ctx, query, false)
					text, failed := foldResultText(t, search.answer)
					var result struct{ Tools []foldNodeTool }
					if failed || json.Unmarshal([]byte(text), &result) != nil {
						t.Fatalf("review discovery: %s", text)
					}
					if restricted {
						if len(result.Tools) != 0 {
							t.Fatalf("unexpected tools: %s", text)
						}
					} else if len(result.Tools) != 2 || result.Tools[0].Name != "todo_get" || result.Tools[1].Name != "todo_update" ||
						!strings.Contains(text, `"ask_valid"`) || !strings.Contains(text, `"ask_unknown"`) || !strings.Contains(text, `"ask_superseded"`) {
						t.Errorf("missing review tools or arguments: %s", text)
					}
				}
				for _, name := range []string{"todo_get", "todo_update"} {
					args := map[string]string{"id": "todo_fixture"}
					if name == "todo_update" {
						args["ask_valid"] = "verified"
					}
					res, rpcErr := handle(ctx, "test", foldCallRequest(t, foldCallTool, map[string]any{"name": name, "arguments": args}))
					if rpcErr != nil {
						t.Fatalf("%s: %+v", name, rpcErr)
					}
					if text, failed := foldResultText(t, res); failed != restricted {
						t.Errorf("%s: %s", name, text)
					}
				}
				calls := node.callRequests()
				if restricted {
					if len(calls) != 0 {
						t.Fatal("forwarded a withheld or denied operation")
					}
				} else if len(calls) != 2 || calls[0]["name"] != "todo_get" || calls[1]["name"] != "todo_update" ||
					!strings.Contains(string(calls[1]["args"].(json.RawMessage)), `"ask_valid":"verified"`) {
					t.Fatalf("review calls: %v", calls)
				}
			})
		}
	}
}

func TestSOTAFoldFallbackUsesTheDiscoveredCallShape(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	node := installFoldRecorder(t, []byte(`{"folding":true,"sota_surface":true,"tools":[{"name":"schedule_followup"}]}`),
		[]byte(`{"content":[{"type":"text","text":"forwarded"}]}`))
	state := &sotaConnection{}
	meta := sotaMetaTools("")
	state.initializeBudget("fixture", definitionSize(meta[0])+definitionSize(meta[1]))
	ctx := context.WithValue(t.Context(), sotaConnectionKey{}, state)
	call := func(args map[string]any) (string, bool) {
		t.Helper()
		res, err := handle(ctx, "test", foldCallRequest(t, foldCallTool, map[string]any{
			"name": "schedule_followup", "arguments": args,
		}))
		if err != nil {
			t.Fatalf("fold fallback: %+v", err)
		}
		return foldResultText(t, res)
	}
	if text, refused := call(map[string]any{"prompt": "Check", "every": "1h"}); !refused || !strings.Contains(text, "schedule_routine") {
		t.Fatalf("folded one-shot accepted recurrence: %q (refused %v)", text, refused)
	}
	if text, refused := call(map[string]any{"prompt": "Check", "at": "1h"}); refused || text != "forwarded" {
		t.Fatalf("folded one-shot was refused: %q (refused %v)", text, refused)
	}
	if calls := node.callRequests(); len(calls) != 1 || calls[0]["compact_schedule_once"] != true {
		t.Fatalf("node did not receive the folded one-shot contract: %v", calls)
	}
}

func TestSOTAHotSwitchKeepsLastAdvertisedCallShape(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	legacy := []byte(`{"revision":"legacy","tools":[{"name":"agent_send"}]}`)
	compact := []byte(`{"revision":"compact","folding":true,"sota_surface":true,"tools":[{"name":"agent_send"},{"name":"schedule_followup"}]}`)
	rolledBack := []byte(`{"revision":"rollback","tools":[{"name":"agent_send"}]}`)
	enabled, disabled := make(chan struct{}), make(chan struct{})
	var phase atomic.Int32
	oldDial := dialNode
	t.Cleanup(func() { dialNode = oldDial })
	dialNode = func(ctx context.Context, req any) ([]byte, error) {
		params := req.(map[string]any)
		if params["kind"] == "mcp.call" {
			if params["compact_schedule_once"] == true {
				return []byte(`{"content":[{"type":"text","text":"forwarded once"}]}`), nil
			}
			return []byte(`{"content":[{"type":"text","text":"forwarded"}]}`), nil
		}
		switch params["input"].(map[string]string)["revision"] {
		case "legacy":
			select {
			case <-enabled:
				return compact, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case "compact":
			select {
			case <-disabled:
				return rolledBack, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case "rollback":
			<-ctx.Done()
			return nil, ctx.Err()
		}
		switch phase.Load() {
		case 1:
			return compact, nil
		case 2:
			return rolledBack, nil
		default:
			return legacy, nil
		}
	}
	client := newSOTATestClient(t)
	call := func(id int, args, want string) {
		t.Helper()
		if got := client.request(id, "tools/call", args); len(got.Result.Content) != 1 || !strings.Contains(got.Result.Content[0].Text, want) {
			t.Fatalf("call %d: got %+v, want %q", id, got.Result.Content, want)
		}
	}
	const advancedSend = `{"name":"agent_send","arguments":{"machine":"local","session_id":"agent","text":"Check","wait_seconds":5}}`
	const followup = `{"name":"schedule_followup","arguments":{"at":"1h","prompt":"Check"}}`
	client.request(1, "tools/list", `{}`)
	phase.Store(1)
	close(enabled)
	client.listChanged()
	call(2, advancedSend, "forwarded")
	client.request(3, "tools/list", `{}`)
	call(4, advancedSend, "Discover agent_send_advanced")
	call(5, followup, "forwarded once")
	phase.Store(2)
	close(disabled)
	client.listChanged()
	call(6, followup, "forwarded once")
	client.request(7, "tools/list", `{}`)
	call(8, advancedSend, "forwarded")
}

type sotaTestClient struct {
	t      *testing.T
	conn   net.Conn
	reader *json.Decoder
}

func newSOTATestClient(t *testing.T) sotaTestClient {
	t.Helper()
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer server.Close()
		_ = Serve(t.Context(), "test", server, server)
	}()
	t.Cleanup(func() {
		_ = client.Close()
		<-done
	})
	if err := client.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return sotaTestClient{t: t, conn: client, reader: json.NewDecoder(client)}
}

func (c sotaTestClient) send(line string) {
	c.t.Helper()
	if _, err := fmt.Fprintln(c.conn, line); err != nil {
		c.t.Fatal(err)
	}
}

func (c sotaTestClient) read() sotaMCPReply {
	c.t.Helper()
	var reply sotaMCPReply
	if err := c.reader.Decode(&reply); err != nil || len(reply.Error) != 0 {
		c.t.Fatalf("unexpected protocol reply %+v (%v)", reply, err)
	}
	return reply
}

func (c sotaTestClient) request(id int, method, args string) sotaMCPReply {
	c.t.Helper()
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, id, method, args))
	got := c.read()
	if got.ID != id {
		c.t.Fatalf("reply to %d: %+v", id, got)
	}
	return got
}

func (c sotaTestClient) listChanged() {
	c.t.Helper()
	if msg := c.read(); msg.Method != "notifications/tools/list_changed" {
		c.t.Fatalf("expected tools/list_changed: %+v", msg)
	}
}

const sotaTaskPlanSearch = `{"name":"persona_tools_search","arguments":{"names":["task_plan"]}}`

func sotaSessionCatalog(revision, session string) []byte {
	return []byte(fmt.Sprintf(`{"revision":%q,"session":%q,"folding":true,"sota_surface":true,"tools":[{"name":"ask_user"},{"name":"task_plan","defer_loading":true}]}`, revision, session))
}

func (c sotaTestClient) hasTaskPlan(id int, want bool) {
	c.t.Helper()
	reply := c.request(id, "tools/list", `{}`)
	if got := slices.ContainsFunc(reply.Result.Tools, func(tool sotaListedTool) bool { return tool.Name == "task_plan" }); got != want {
		c.t.Fatalf("task_plan promoted: got %v, want %v in reply %d", got, want, id)
	}
}

func TestSOTAListStaysStaticAcrossResolvedSession(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	oldDial := dialNode
	t.Cleanup(func() { dialNode = oldDial })
	initial := sotaSessionCatalog("first", "main-1")
	rebound := sotaSessionCatalog("second", "main-2")
	moved := make(chan struct{})
	dialNode = func(ctx context.Context, req any) ([]byte, error) {
		switch req.(map[string]any)["input"].(map[string]string)["revision"] {
		case "first":
			select {
			case <-moved:
				return rebound, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case "second":
			<-ctx.Done()
			return nil, ctx.Err()
		}
		select {
		case <-moved:
			return rebound, nil
		default:
			return initial, nil
		}
	}
	c := newSOTATestClient(t)
	before := c.rawList(1)
	c.request(2, "tools/call", sotaTaskPlanSearch)
	// No list_changed notification: the search cannot expand the list.
	afterSearch := c.rawList(3)
	if string(afterSearch) != string(before) {
		t.Fatalf("tools/list changed after search:\nbefore %s\nafter  %s", before, afterSearch)
	}
	close(moved)
	// The watcher observes the rebound session; the advertised surface is unchanged, so no notification either.
	afterRebind := c.rawList(4)
	if string(afterRebind) != string(before) {
		t.Fatalf("tools/list changed after session rebind:\nbefore %s\nafter  %s", before, afterRebind)
	}
}

// rawList returns the exact tools/list result bytes the client receives.
func (c sotaTestClient) rawList(id int) []byte {
	c.t.Helper()
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/list","params":{}}`, id))
	var reply struct {
		ID     int
		Method string
		Result json.RawMessage
	}
	if err := c.reader.Decode(&reply); err != nil || reply.ID != id || len(reply.Result) == 0 {
		c.t.Fatalf("reply to tools/list %d: %+v (%v)", id, reply, err)
	}
	return reply.Result
}

// Every client search answers with the matches but keeps tools/list byte for byte, so the session reuses its cached
// prompt prefix (#41245, generalizing the former Antigravity-only #36669 invariant).
func TestSOTASearchNeverPromotesForAnyClient(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	for _, client := range []string{"antigravity", "antigravity-client", "claude-code", "codex", ""} {
		t.Run("client="+client, func(t *testing.T) {
			oldDial := dialNode
			t.Cleanup(func() { dialNode = oldDial })
			dialNode = func(context.Context, any) ([]byte, error) { return sotaSessionCatalog("", "main"), nil }
			c := newSOTATestClient(t)
			c.request(1, "initialize", fmt.Sprintf(`{"clientInfo":{"name":%q}}`, client))
			before := c.rawList(2)
			search := c.request(3, "tools/call", sotaTaskPlanSearch)
			var hit struct {
				Tools []sotaListedTool
			}
			if len(search.Result.Content) != 1 || json.Unmarshal([]byte(search.Result.Content[0].Text), &hit) != nil ||
				len(hit.Tools) != 1 || hit.Tools[0].Name != "task_plan" || len(hit.Tools[0].InputSchema) == 0 {
				t.Fatalf("search did not return task_plan with its schema: %+v", search.Result.Content)
			}
			if strings.Contains(search.Result.Content[0].Text, `"promoted"`) {
				t.Fatalf("search reply carries a promoted field: %s", search.Result.Content[0].Text)
			}
			// A list_changed would be written right after the search reply, ahead of this reply.
			after := c.rawList(4)
			if string(after) != string(before) {
				t.Fatalf("tools/list changed after a search:\nbefore %s\nafter  %s", before, after)
			}
			t.Logf("tools/list %d bytes before and after the search, identical", len(before))
		})
	}
}
