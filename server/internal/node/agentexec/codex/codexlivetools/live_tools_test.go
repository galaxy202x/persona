package codexlivetools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestCodexLiveToolRollout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	add := func(lines ...string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		for _, ln := range lines {
			if _, err := f.WriteString(ln); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	line := func(kind string, payload map[string]any) string {
		b, err := json.Marshal(map[string]any{"type": kind, "payload": payload})
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	turn := func(kind, id string) string { return line("event_msg", map[string]any{"type": kind, "turn_id": id}) }
	call := func(kind, id, ns, name string) string {
		return line("response_item", map[string]any{"type": kind, "id": "wire-" + id, "call_id": id, "namespace": ns, "name": name, "status": "completed", "input": "arbitrary private JS", "arguments": "{}"})
	}
	output := func(kind, id string) string {
		return line("response_item", map[string]any{"type": kind, "call_id": id, "output": ""})
	}
	item := func(event, kind, id, status string) string {
		return line("event_msg", map[string]any{"type": event, "item": map[string]any{"type": kind, "id": id, "status": status, "command": []string{"irrelevant command"}}})
	}
	wrapper := proto.LiveTool{ID: "outer", Name: "exec"}
	cua := proto.LiveTool{ID: "cua", Name: "mcp__cua_repl.js"}
	shell := proto.LiveTool{ID: "shell", Name: "Bash"}
	var reader Reader
	check := func(r *Reader, want ...proto.LiveTool) {
		t.Helper()
		got, err := r.Read(path)
		if err != nil || len(got.Tools) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got.Tools, want)) {
			t.Fatalf("read = %+v, %v; want %+v", got, err, want)
		}
	}
	add(turn("task_started", "old"), call("custom_tool_call", "old", "", "exec"), turn("turn_aborted", "old"), turn("task_started", "current"),
		call("custom_tool_call", "outer", "", "exec"), call("function_call", "cua", "mcp__cua_repl", "js"))
	check(&reader, wrapper, cua)
	add(item("item_completed", "CommandExecution", "child", "completed"), call("custom_tool_call", "outer", "", "exec"), turn("task_complete", "old"))
	check(&reader, wrapper, cua)
	add(item("item_completed", "McpToolCall", "cua", "completed"), output("function_call_output", "cua"), output("function_call_output", ""))
	check(&reader, wrapper)
	add(item("item_started", "CommandExecution", "shell", "inProgress"), item("item_completed", "CommandExecution", "shell", "backgrounded"))
	check(&reader, wrapper, shell)
	end := output("custom_tool_call_output", "outer")
	add(end[:len(end)/2])
	check(&reader, wrapper, shell)
	add(end[len(end)/2:])
	check(&reader, shell)
	add(item("item_completed", "CommandExecution", "shell", "failed"), call("custom_tool_call", "again", "", "exec"))
	check(&reader, proto.LiveTool{ID: "again", Name: "exec"})
	add(turn("task_complete", "current"), call("custom_tool_call", "after", "", "exec"))
	check(&reader)
	check(&Reader{})
	add(turn("task_started", "next"), call("function_call", "nextcall", "functions", "exec_command"))
	check(&reader, proto.LiveTool{ID: "nextcall", Name: "functions.exec_command"})
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	add(turn("task_started", "replacement"), call("function_call", "other", "", "Read"))
	check(&reader, proto.LiveTool{ID: "other", Name: "Read"})
	// Same inode truncated and regrown past its previous end between polls.
	s := turn("task_started", "rewritten") + call("function_call", "new", "", "Write") + strings.Repeat(" \n", 200)
	if err := os.WriteFile(path, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
	check(&reader, proto.LiveTool{ID: "new", Name: "Write"})
}

func TestCodexLiveThinkingAndHeading(t *testing.T) {
	var r Reader
	line := func(src string) { r.Apply([]byte(src)) }
	line(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"one"}}`)
	if !r.Snapshot().Active || r.Snapshot().Thinking {
		t.Fatal("starting a turn is not evidence of reasoning")
	}
	line(`{"type":"response_item","payload":{"type":"reasoning","encrypted_content":"unavailable"}}`)
	line(`{"type":"event_msg","payload":{"type":"item_completed","item":{"id":"r","type":"Reasoning"}}}`)
	if r.Snapshot().Thinking {
		t.Fatal("completed reasoning was shown as running")
	}
	line(`{"type":"event_msg","payload":{"type":"item_started","item":{"id":"r2","type":"Reasoning"}}}`)
	line(`{"type":"event_msg","payload":{"type":"item_completed","item":{"id":"r1","type":"Reasoning"}}}`)
	if !r.Snapshot().Thinking {
		t.Fatal("lost an active reasoning item")
	}
	line(`{"type":"event_msg","payload":{"type":"item_completed","item":{"id":"r2","type":"Reasoning"}}}`)
	if r.Snapshot().Thinking {
		t.Fatal("reasoning did not end")
	}
	line(`{"type":"event_msg","payload":{"type":"agent_reasoning_delta","delta":"private"}}`)
	if !r.Snapshot().Thinking {
		t.Fatal("explicit reasoning delta missed")
	}
	line(`{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"batch","input":"private program"}}`)
	if r.Snapshot().Thinking {
		t.Fatal("tool execution should end reasoning")
	}
	heading := `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"inner","server":"codex_app","tool":"update_running_summary","arguments":{"labels":["Checking","Checked","checkout totals"]},"status":"completed","result":{"isError":false}}}}`
	line(strings.Replace(heading, `"isError":false`, `"isError":true`, 1))
	if r.Snapshot().Summary != "" {
		t.Fatal("failed summary was displayed")
	}
	line(heading)
	if v := r.Snapshot(); v.Summary != "Checking checkout totals" || len(v.Tools) != 1 || v.Tools[0].ID != "batch" {
		t.Fatalf("summary bound to wrong tool: %+v", v)
	}
	line(`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"batch","output":""}}`)
	if v := r.Snapshot(); v.Summary != "" || len(v.Tools) != 0 || v.Thinking || !v.Active {
		t.Fatalf("stale heading: %+v", v)
	}
	line(heading)
	if r.Snapshot().Summary != "" {
		t.Fatal("late receipt reintroduced a heading")
	}
	line(`{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"one"}}`)
	if r.Snapshot().Active || r.Snapshot().Thinking {
		t.Fatal("turn still active")
	}
	for _, s := range []struct {
		labels []string
		want   string
	}{
		{[]string{"正在核对", "已核对", "手机日志"}, "正在核对手机日志"},
		{[]string{"核对手机版式", "验证会话回放"}, "核对手机版式"},
		{[]string{"Read the code", "Check spacing", "Replay history"}, "Read the code"},
		{[]string{strings.Repeat("界", 161)}, ""},
		{[]string{"name\nvalue"}, ""},
	} {
		if got := Title(s.labels); got != s.want {
			t.Errorf("title = %q, want %q", got, s.want)
		}
	}
}

func TestCodexLiveCompactionLifecycle(t *testing.T) {
	var r Reader
	apply := func(line string) { r.Apply([]byte(line)) }
	start := `{"type":"event_msg","payload":{"type":"item_started","turn_id":"one","item":{"id":"compact","type":"ContextCompaction"}}}`
	end := `{"type":"event_msg","payload":{"type":"item_completed","item":{"id":"compact","type":"ContextCompaction"}}}`
	open := `{"type":"event_msg","payload":{"type":"task_started","turn_id":"one"}}`
	apply(start)
	if r.Snapshot().Compacting {
		t.Fatal("compacting outside open turn")
	}
	apply(open)
	apply(end)
	if r.Snapshot().Compacting {
		t.Fatal("completed historical item started an indicator")
	}
	apply(strings.Replace(start, "one", "other", 1))
	if r.Snapshot().Compacting {
		t.Fatal("started compaction from another turn")
	}
	apply(start)
	apply(strings.Replace(end, `"id":"compact"`, `"id":"older"`, 1))
	if !r.Snapshot().Compacting {
		t.Fatal("unrelated completion cleared current compaction")
	}
	apply(end)
	if r.Snapshot().Compacting {
		t.Fatal("compaction did not clear upon completion")
	}
	apply(start)
	apply(`{"type":"compacted","payload":{"message":"","replacement_history":[]}}`)
	if r.Snapshot().Compacting || !r.Snapshot().Active {
		t.Fatal("replacement history did not end compaction within the open turn")
	}
	apply(start)
	apply(`{"type":"history_mutation","payload":{"display_completions":[{"item":{"id":"compact","type":"contextCompaction"}}]}}`)
	if r.Snapshot().Compacting {
		t.Fatal("mirrored completed item did not clear")
	}
	apply(start)
	apply(`{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"one"}}`)
	if r.Snapshot().Compacting || r.Snapshot().Active {
		t.Fatal("aborted turn left compaction running")
	}
}

func TestCodexLiveYieldedShellSurvivesWrapper(t *testing.T) {
	var r Reader
	apply := func(record string) { r.Apply([]byte(record)) }
	start := `{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"wrapper","name":"exec"}}`
	output := `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"wrapper","output":[{"type":"input_text","text":"Script completed"},{"type":"input_text","text":"{\"status\":\"fulfilled\",\"value\":{\"chunk_id\":\"c0ffee\",\"session_id\":24948,\"wall_time_seconds\":0.3,\"output\":\"\"}}"}]}}`
	end := `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"command","process_id":"24948","status":"failed"}}}`
	apply(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"first"}}`)
	apply(start)
	apply(output)
	if got := r.Snapshot().Tools; len(got) != 1 || got[0] != (proto.LiveTool{ID: "terminal-session:24948", Name: "Bash"}) {
		t.Fatalf("after return: %v", got)
	}
	apply(end)
	apply(start)
	apply(output)
	if got := r.Snapshot().Tools; len(got) != 0 {
		t.Fatalf("late receipt revived a finished command: %v", got)
	}
	apply(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"second"}}`)
	apply(start)
	apply(output)
	apply(`{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"second"}}`)
	if got := r.Snapshot().Tools; len(got) != 0 {
		t.Fatalf("stale terminal after interrupt: %v", got)
	}
}

func TestCodexLiveFoldedFunctionCallsCanonicalize(t *testing.T) {
	envelopeJSON, err := json.Marshal(map[string]any{
		"name":      "mail_send",
		"arguments": map[string]any{"subject": "hello"},
	})
	if err != nil {
		t.Fatal(err)
	}
	envelopeStr := string(envelopeJSON)

	cases := []struct {
		name     string
		records  []string
		wantName string
	}{
		{
			name: "function_call with JSON-string arguments under mcp__persona__",
			records: []string{
				mustJSONLine(t, "response_item", map[string]any{
					"type":      "function_call",
					"call_id":   "c1",
					"name":      "mcp__persona__" + compat.FoldCallTool,
					"arguments": envelopeStr,
				}),
			},
			wantName: "mcp__persona__mail_send",
		},
		{
			name: "function_call with JSON-object arguments under persona namespace",
			records: []string{
				mustJSONLine(t, "response_item", map[string]any{
					"type":      "function_call",
					"call_id":   "c1",
					"namespace": "persona",
					"name":      compat.FoldCallTool,
					"arguments": json.RawMessage(envelopeJSON),
				}),
			},
			wantName: "persona.mail_send",
		},
		{
			name: "function_call with mcp__persona namespace and legacy alias",
			records: []string{
				mustJSONLine(t, "response_item", map[string]any{
					"type":      "function_call",
					"call_id":   "c1",
					"namespace": "mcp__persona",
					"name":      compat.FoldCallAlias,
					"arguments": envelopeStr,
				}),
			},
			wantName: "mcp__persona.mail_send",
		},
		{
			name: "custom_tool_call with JSON-string input",
			records: []string{
				mustJSONLine(t, "response_item", map[string]any{
					"type":    "custom_tool_call",
					"call_id": "c1",
					"name":    "mcp__persona__" + compat.FoldCallTool,
					"input":   envelopeStr,
				}),
			},
			wantName: "mcp__persona__mail_send",
		},
		{
			name: "item_started upgrades fold meta-call when initial function_call omitted arguments",
			records: []string{
				mustJSONLine(t, "response_item", map[string]any{
					"type":      "function_call",
					"call_id":   "c1",
					"name":      "mcp__persona__" + compat.FoldCallTool,
					"arguments": "",
				}),
				mustJSONLine(t, "event_msg", map[string]any{
					"type":    "item_started",
					"turn_id": "t1",
					"item": map[string]any{
						"type":      "McpToolCall",
						"id":        "c1",
						"server":    "persona",
						"tool":      compat.FoldCallTool,
						"arguments": json.RawMessage(envelopeJSON),
					},
				}),
			},
			wantName: "mcp__persona__mail_send",
		},
		{
			name: "item_started upgrades namespaced mcp__persona.fold call when initial function_call omitted arguments",
			records: []string{
				mustJSONLine(t, "response_item", map[string]any{
					"type":      "function_call",
					"call_id":   "c1",
					"namespace": "mcp__persona",
					"name":      compat.FoldCallTool,
					"arguments": "",
				}),
				mustJSONLine(t, "event_msg", map[string]any{
					"type":    "item_started",
					"turn_id": "t1",
					"item": map[string]any{
						"type":      "McpToolCall",
						"id":        "c1",
						"server":    "persona",
						"tool":      compat.FoldCallTool,
						"arguments": json.RawMessage(envelopeJSON),
					},
				}),
			},
			wantName: "mcp__persona__mail_send",
		},
		{
			name: "malformed fold arguments stay on outer meta-tool name",
			records: []string{
				mustJSONLine(t, "response_item", map[string]any{
					"type":      "function_call",
					"call_id":   "c1",
					"name":      "mcp__persona__" + compat.FoldCallTool,
					"arguments": `{"name":"mail_send","arguments":"not-an-object"}`,
				}),
			},
			wantName: "mcp__persona__" + compat.FoldCallTool,
		},
		{
			name: "control-character inner name falls back to outer meta-tool name",
			records: []string{
				mustJSONLine(t, "response_item", map[string]any{
					"type":      "function_call",
					"call_id":   "c1",
					"name":      "mcp__persona__" + compat.FoldCallTool,
					"arguments": `{"name":"mail\nsend","arguments":{}}`,
				}),
			},
			wantName: "mcp__persona__" + compat.FoldCallTool,
		},
		{
			name: "oversized inner name falls back to outer meta-tool name",
			records: []string{
				mustJSONLine(t, "response_item", map[string]any{
					"type":      "function_call",
					"call_id":   "c1",
					"name":      "mcp__persona__" + compat.FoldCallTool,
					"arguments": `{"name":"` + strings.Repeat("x", 260) + `","arguments":{}}`,
				}),
			},
			wantName: "mcp__persona__" + compat.FoldCallTool,
		},
		{
			name: "McpToolCall control-character inner name falls back to outer meta-tool name",
			records: []string{
				mustJSONLine(t, "event_msg", map[string]any{
					"type":    "item_started",
					"turn_id": "t1",
					"item": map[string]any{
						"type":      "McpToolCall",
						"id":        "c1",
						"server":    "persona",
						"tool":      compat.FoldCallTool,
						"arguments": json.RawMessage(`{"name":"mail\nsend","arguments":{}}`),
					},
				}),
			},
			wantName: "mcp__persona__" + compat.FoldCallTool,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var r Reader
			r.Apply([]byte(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`))
			r.Apply([]byte(`{"type":"event_msg","payload":{"type":"agent_reasoning_delta","turn_id":"t1","delta":"thinking"}}`))
			for _, rec := range tc.records {
				r.Apply([]byte(rec))
			}
			snap := r.Snapshot()
			if snap.Thinking {
				t.Fatalf("expected Thinking=false after tool start, got %+v", snap)
			}
			got := snap.Tools
			if len(got) != 1 || got[0] != (proto.LiveTool{ID: "c1", Name: tc.wantName}) {
				t.Fatalf("Tools = %+v, want [{ID:c1 Name:%s}]", got, tc.wantName)
			}
		})
	}
}

func TestCodexLiveStaleTurnEventsIgnoredAndMessageDeltaClearsThinking(t *testing.T) {
	var r Reader
	apply := func(s string) { r.Apply([]byte(s)) }

	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:00Z","payload":{"type":"task_started","turn_id":"cur"}}`)
	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:01Z","payload":{"type":"item_started","turn_id":"cur","item":{"id":"r-cur","type":"Reasoning"}}}`)
	if !r.Snapshot().Thinking {
		t.Fatal("expected Thinking=true after current turn Reasoning start")
	}

	// Stale turn events must not clear Thinking, inject tools, toggle Compacting, or advance LastModelActivity.
	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:02Z","payload":{"type":"agent_message_delta","turn_id":"old","delta":"stale"}}`)
	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:03Z","payload":{"type":"item_started","turn_id":"old","item":{"id":"msg-old","type":"AgentMessage"}}}`)
	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:04Z","payload":{"type":"item_completed","turn_id":"old","item":{"id":"msg-old","type":"AgentMessage"}}}`)
	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:05Z","payload":{"type":"item_started","turn_id":"old","item":{"id":"cmd-old","type":"CommandExecution","status":"inProgress"}}}`)
	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:06Z","payload":{"type":"item_completed","turn_id":"old","item":{"id":"cmd-bg","type":"CommandExecution","status":"backgrounded"}}}`)

	snap := r.Snapshot()
	if !snap.Thinking {
		t.Fatal("stale turn events cleared current turn Thinking")
	}
	if len(snap.Tools) != 0 {
		t.Fatalf("stale turn events injected tools: %+v", snap.Tools)
	}
	if got := r.LastModelActivity().UTC().Format(time.RFC3339); got != "2026-12-27T01:00:01Z" {
		t.Fatalf("stale turn events advanced LastModelActivity to %s, want 2026-12-27T01:00:01Z", got)
	}

	// Current turn agent_message_delta clears Thinking and advances LastModelActivity.
	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:07Z","payload":{"type":"agent_message_delta","turn_id":"cur","delta":"hello"}}`)
	if r.Snapshot().Thinking {
		t.Fatal("agent_message_delta did not clear Thinking")
	}
	if got := r.LastModelActivity().UTC().Format(time.RFC3339); got != "2026-12-27T01:00:07Z" {
		t.Fatalf("LastModelActivity = %s, want 2026-12-27T01:00:07Z", got)
	}

	// Stale turn reasoning delta and item_started Reasoning must not re-enable Thinking.
	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:08Z","payload":{"type":"agent_reasoning_delta","turn_id":"old","delta":"stale"}}`)
	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:09Z","payload":{"type":"item_started","turn_id":"old","item":{"id":"r-old","type":"Reasoning"}}}`)
	if r.Snapshot().Thinking {
		t.Fatal("stale turn reasoning event re-enabled Thinking")
	}

	// Stale turn item_completed ContextCompaction must not clear current compaction (even with empty id).
	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:10Z","payload":{"type":"item_started","turn_id":"cur","item":{"id":"c-cur","type":"ContextCompaction"}}}`)
	apply(`{"type":"event_msg","timestamp":"2026-12-27T01:00:11Z","payload":{"type":"item_completed","turn_id":"old","item":{"id":"c-cur","type":"ContextCompaction"}}}`)
	if !r.Snapshot().Compacting {
		t.Fatal("stale turn ContextCompaction completion cleared active compaction")
	}
}

func TestCodexLiveReadEmptyOrTruncatedTurnDoesNotOpenPrematurely(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	// File with no task_started leaves Active=false.
	if err := os.WriteFile(path, []byte(`{"type":"event_msg","payload":{"type":"agent_reasoning_delta","delta":"x"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var r Reader
	got, err := r.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Active || got.Thinking {
		t.Fatalf("expected inactive state without task_started, got %+v", got)
	}
}

func TestCodexLiveToolsRapidInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var r Reader
		turns := []string{"t1", "t2", "t3"}
		steps := rapid.IntRange(1, 60).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			kind := rapid.IntRange(0, 8).Draw(rt, "kind")
			turnID := rapid.SampledFrom(turns).Draw(rt, "turn")
			switch kind {
			case 0:
				r.Apply([]byte(mustJSONLine(t, "event_msg", map[string]any{"type": "task_started", "turn_id": turnID})))
			case 1:
				r.Apply([]byte(mustJSONLine(t, "event_msg", map[string]any{"type": "task_complete", "turn_id": turnID})))
			case 2:
				r.Apply([]byte(mustJSONLine(t, "event_msg", map[string]any{"type": "agent_reasoning_delta", "turn_id": turnID})))
			case 3:
				before := r.Snapshot()
				prevTurn := r.Turn()
				r.Apply([]byte(mustJSONLine(t, "event_msg", map[string]any{"type": "agent_message_delta", "turn_id": turnID})))
				if prevTurn != "" && turnID != prevTurn {
					if r.Snapshot().Thinking != before.Thinking {
						rt.Fatalf("stale turn %q changed Thinking from %v to %v while in turn %q", turnID, before.Thinking, r.Snapshot().Thinking, prevTurn)
					}
				} else {
					if r.Snapshot().Thinking {
						rt.Fatalf("matching agent_message_delta left Thinking=true")
					}
				}
			case 4:
				before := r.Snapshot()
				prevTurn := r.Turn()
				callID := rapid.SampledFrom([]string{"a", "b", "c"}).Draw(rt, "callID")
				r.Apply([]byte(mustJSONLine(t, "event_msg", map[string]any{
					"type":    "item_started",
					"turn_id": turnID,
					"item":    map[string]any{"type": "CommandExecution", "id": callID, "status": "inProgress"},
				})))
				if prevTurn != "" && turnID != prevTurn {
					if len(r.Snapshot().Tools) != len(before.Tools) {
						rt.Fatalf("stale turn %q mutated tools from %+v to %+v", turnID, before.Tools, r.Snapshot().Tools)
					}
				}
			case 5:
				callID := rapid.SampledFrom([]string{"a", "b", "c"}).Draw(rt, "callID")
				r.Apply([]byte(mustJSONLine(t, "event_msg", map[string]any{
					"type":    "item_completed",
					"turn_id": turnID,
					"item":    map[string]any{"type": "CommandExecution", "id": callID, "status": "completed"},
				})))
			case 6:
				callID := rapid.SampledFrom([]string{"a", "b", "c"}).Draw(rt, "callID")
				inner := rapid.SampledFrom([]string{"mail_send", "todo_list", "kb_search"}).Draw(rt, "inner")
				env, _ := json.Marshal(map[string]any{"name": inner, "arguments": map[string]any{}})
				r.Apply([]byte(mustJSONLine(t, "response_item", map[string]any{
					"type":      "function_call",
					"call_id":   callID,
					"name":      "mcp__persona__" + compat.FoldCallTool,
					"arguments": string(env),
				})))
				for _, tool := range r.Snapshot().Tools {
					if tool.ID == callID && compat.IsFoldMetaTool(tool.Name) {
						rt.Fatalf("folded function_call kept meta name %q", tool.Name)
					}
				}
			case 7:
				callID := rapid.SampledFrom([]string{"a", "b", "c"}).Draw(rt, "callID")
				r.Apply([]byte(mustJSONLine(t, "response_item", map[string]any{
					"type":    "function_call_output",
					"call_id": callID,
					"output":  "",
				})))
			case 8:
				r.Apply([]byte(mustJSONLine(t, "event_msg", map[string]any{
					"type":    "item_started",
					"turn_id": turnID,
					"item":    map[string]any{"type": "ContextCompaction", "id": "cmp"},
				})))
			}
			snap := r.Snapshot()
			if len(snap.Tools) > 128 {
				rt.Fatalf("active tools exceeded bound: %d", len(snap.Tools))
			}
			seen := make(map[string]bool, len(snap.Tools))
			for _, tool := range snap.Tools {
				if seen[tool.ID] {
					rt.Fatalf("duplicate tool id %q in %+v", tool.ID, snap.Tools)
				}
				seen[tool.ID] = true
			}
			if !snap.Active && (len(snap.Tools) > 0 || snap.Thinking || snap.Compacting || snap.Summary != "") {
				rt.Fatalf("inactive snapshot retained live state: %+v", snap)
			}
		}
	})
}

func mustJSONLine(t *testing.T, typ string, payload map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": typ, "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
