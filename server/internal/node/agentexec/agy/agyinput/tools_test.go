package agyinput

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func tool(name string, raw json.RawMessage, truncated ...bool) (string, json.RawMessage) {
	return ToolInput(name, raw, len(truncated) > 0 && truncated[0])
}

func TestAgyToolArrayArgsAreClipped(t *testing.T) {
	big := `["` + strings.Repeat("x", 1<<20) + `"]`
	_, input := tool("view_file", json.RawMessage(big))
	if len(input) >= len(big) {
		t.Fatalf("array input not clipped: %d bytes", len(input))
	}
	if _, small := tool("view_file", json.RawMessage(`[1,2]`)); string(small) != `[1,2]` {
		t.Fatalf("small array changed: %s", small)
	}
}

func TestAgytool(t *testing.T) {
	const path = "/example/file.go"
	const content = "line1\nline2\nline3\n"
	encode := func(value string) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	written := func(path, content string) map[string]string {
		return map[string]string{"TargetFile": path, "CodeContent": content}
	}
	wantWrite := func(path, content string) map[string]string {
		return map[string]string{"file_path": path, "content": content}
	}
	for _, tc := range []struct {
		name, tool, wantTool string
		args, want           map[string]string
		truncated            bool
	}{
		{"encoded write", "write_to_file", "Write", written(encode(path), encode(content)), wantWrite(path, content), false},
		{"plain quoted query", "grep_search", "Grep", map[string]string{"Query": `"exact phrase"`, "SearchPath": "/example"},
			map[string]string{"pattern": `"exact phrase"`, "path": "/example"}, false},
		{"plain JSON file", "write_to_file", "Write", written("/example/file.json", `"hello"`), wantWrite("/example/file.json", `"hello"`), false},
		{"encoded tail cut", "write_to_file", "Write", written(encode(path), "\"line1\\nline2\\nli\n<truncated 41 bytes>"),
			wantWrite(path, "line1\nline2\nli"+transcript.ApproximateClipNote(55)), true},
		{"middle cut", "write_to_file", "Write", written(path, "HEAD-PART\n<truncated 40 bytes>\nTAIL-PART"),
			wantWrite(path, "HEAD-PART"+transcript.ClipNote(58)), true},
		{"encoded middle cut", "write_to_file", "Write", written(encode(path), "\"head\\n\n<truncated 10 bytes>\ntail\""),
			wantWrite(path, "head\n"+transcript.ApproximateClipNote(20)), true},
		{"tail cut after dangling backslash", "write_to_file", "Write", written(encode(path), "\"line1\\n\\\n<truncated 8 bytes>"),
			wantWrite(path, "line1\n"+transcript.ApproximateClipNote(14)), true},
		{"tail cut inside Unicode escape", "write_to_file", "Write", written(encode(path), "\"line1\\n\\u00\n<truncated 8 bytes>"),
			wantWrite(path, "line1\n"+transcript.ApproximateClipNote(14)), true},
		{"tail cut after escaped backslash", "write_to_file", "Write", written(encode(path), "\"line1\\n\\\\\n<truncated 8 bytes>"),
			wantWrite(path, "line1\n\\"+transcript.ApproximateClipNote(15)), true},
		{"encoded read", "read_file", "Read", map[string]string{"Path": encode(path)},
			map[string]string{"file_path": path}, false},
		{"encoded command", "run_command", "Bash", map[string]string{"CommandLine": encode("go test ./..."), "toolSummary": encode("Run tests")},
			map[string]string{"command": "go test ./...", "description": "Run tests", "toolSummary": "Run tests"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			tool, input := tool(tc.tool, raw, tc.truncated)
			if tool != tc.wantTool || string(input) != string(want) {
				t.Fatalf("tool input = %s %s, want %s %s", tool, input, tc.wantTool, want)
			}
		})
	}
}

func TestAgyToolInputRetainsActivityDetails(t *testing.T) {
	for _, tc := range []struct{ test, tool, raw, name, want string }{
		{"encoded command", "run_command", `{"CommandLine":"\"gh issue list\"","Cwd":"\"/project\"","toolSummary":"\"List open issues\"","WaitMsBeforeAsync":"250","IsDaemon":"false"}`,
			"Bash", `{"IsDaemon":false,"WaitMsBeforeAsync":250,"command":"gh issue list","cwd":"/project","description":"List open issues","toolSummary":"List open issues"}`},
		{"command with legacy cwd description", "run_command", `{"CommandLine":"pwd","Cwd":"/project"}`,
			"Bash", `{"command":"pwd","cwd":"/project","description":"/project"}`},
		{"subagent", "invoke_subagent", `{"Role":"research","Subagents":[{"Prompt":"Find examples"}],"toolSummary":"Gather references"}`,
			"Agent", `{"Role":"research","description":"Gather references","prompt":"[{\"Prompt\":\"Find examples\"}]","toolSummary":"Gather references"}`},
		{"source search", "grep_search", `{"Query":"ready","SearchPath":"/project","MatchPerLine":true,"toolSummary":"Find readiness checks"}`,
			"Grep", `{"MatchPerLine":true,"path":"/project","pattern":"ready","toolSummary":"Find readiness checks"}`},
		{"MCP lookup", "mcp__example__lookup", `{"query":"example","toolSummary":"Find examples"}`,
			"mcp__example__lookup", `{"query":"example","toolSummary":"Find examples"}`},
		{"numeric line bounds", "read_file", `{"Path":"\"/example/file.go\"","StartLine":"1","EndLine":"260"}`,
			"Read", `{"EndLine":260,"StartLine":1,"file_path":"/example/file.go"}`},
		{"default_api run_command", "default_api:run_command", `{"CommandLine":"go test ./..."}`,
			"Bash", `{"command":"go test ./...","description":""}`},
		{"default_api view_file", "default_api:view_file", `{"AbsolutePath":"/repo/a.go"}`,
			"Read", `{"file_path":"/repo/a.go"}`},
		{"multi_replace_file_content", "multi_replace_file_content", `{"TargetFile":"/repo/a.go","ReplacementChunks":[{"TargetContent":"a","ReplacementContent":"b","StartLine":1}]}`,
			"MultiEdit", `{"edits":[{"new_string":"b","old_string":"a"}],"file_path":"/repo/a.go"}`},
		{"default_api multi_replace_file_content", "default_api:multi_replace_file_content", `{"Path":"/repo/b.go"}`,
			"MultiEdit", `{"file_path":"/repo/b.go"}`},
		{"edit_file single stays Edit", "edit_file", `{"Path":"/repo/a.go","Target":"old","Replacement":"new"}`,
			"Edit", `{"file_path":"/repo/a.go","new_string":"new","old_string":"old"}`},
		{"edit_file batch Edits becomes MultiEdit", "edit_file", `{"Path":"/repo/a.go","Edits":[{"Target":"old1","Replacement":"new1"},{"Target":"old2","Replacement":""}]}`,
			"MultiEdit", `{"edits":[{"new_string":"new1","old_string":"old1"},{"new_string":"","old_string":"old2"}],"file_path":"/repo/a.go"}`},
		{"edit_file batch Edits with null Target/Replacement", "edit_file", `{"Path":"/repo/a.go","Target":null,"Replacement":null,"Edits":[{"Target":"old1","Replacement":"new1"}]}`,
			"MultiEdit", `{"edits":[{"new_string":"new1","old_string":"old1"}],"file_path":"/repo/a.go"}`},
		{"default_api edit_file batch Edits stringified", "default_api:edit_file", `{"Path":"/repo/a.go","Edits":"[{\"Target\":\"x\",\"Replacement\":\"y\"}]"}`,
			"MultiEdit", `{"edits":[{"new_string":"y","old_string":"x"}],"file_path":"/repo/a.go"}`},
		{"multi_replace_file_content JSON-stringified chunks", "multi_replace_file_content", `{"TargetFile":"/repo/a.go","ReplacementChunks":"[{\"TargetContent\":\"old\",\"ReplacementContent\":\"new\"}]"}`,
			"MultiEdit", `{"edits":[{"new_string":"new","old_string":"old"}],"file_path":"/repo/a.go"}`},
		{"multi_replace_file_content compact-encoded chunks", "multi_replace_file_content", `{"TargetFile":"\"/repo/a.go\"","ReplacementChunks":"[{\"TargetContent\":\"old\",\"ReplacementContent\":\"new\"}]"}`,
			"MultiEdit", `{"edits":[{"new_string":"new","old_string":"old"}],"file_path":"/repo/a.go"}`},
		{"multi_replace_file_content empty chunks", "multi_replace_file_content", `{"TargetFile":"/repo/a.go","ReplacementChunks":[]}`,
			"MultiEdit", `{"edits":[],"file_path":"/repo/a.go"}`},
		{"multi_replace_file_content preserves unknown chunk shape", "multi_replace_file_content", `{"TargetFile":"/repo/a.go","ReplacementChunks":[{"unknown":1}]}`,
			"MultiEdit", `{"ReplacementChunks":[{"unknown":1}],"file_path":"/repo/a.go"}`},
		{"notebook_edit NotebookPath", "notebook_edit", `{"NotebookPath":"/repo/a.ipynb","new_source":"print(1)"}`,
			"NotebookEdit", `{"new_source":"print(1)","notebook_path":"/repo/a.ipynb"}`},
		{"notebook_edit TargetFile", "default_api:notebook_edit", `{"TargetFile":"/repo/b.ipynb"}`,
			"NotebookEdit", `{"notebook_path":"/repo/b.ipynb"}`},
		{"subagent Role fallback", "invoke_subagent", `{"Role":"Survey Worker","Prompt":"Summarize."}`,
			"Agent", `{"Role":"Survey Worker","description":"Survey Worker","prompt":"Summarize."}`},
		{"subagent TypeName fallback", "default_api:invoke_subagent", `{"TypeName":"research","Prompt":"Check."}`,
			"Agent", `{"TypeName":"research","description":"research","prompt":"Check."}`},
		{"unmapped default_api tool stays intact", "default_api:custom_tool", `{"x":1}`,
			"default_api:custom_tool", `{"x":1}`},
		{"mcp_persona tool normalizes", "mcp_persona_notify_user", `{"title":"Hi"}`,
			"mcp__persona__notify_user", `{"title":"Hi"}`},
		{"default_api mcp_persona tool normalizes", "default_api:mcp_persona_notify_user", `{"title":"Hi"}`,
			"mcp__persona__notify_user", `{"title":"Hi"}`},
		{"default_api hashed mcp_persona normalizes", "default_api:mcp_persona_19d68ad7_supervision_finish", `{"visibility":"silent"}`,
			"mcp__persona__supervision_finish", `{"visibility":"silent"}`},
		{"default_api call-style mcp(persona/...) normalizes", "default_api:mcp(persona_19d68ad7/task_create)", `{"title":"Fix"}`,
			"mcp__persona__task_create", `{"title":"Fix"}`},
		{"hashed persona a2a_send normalizes", "mcp_persona_19d68ad7_a2a_send", `{"to":"worker-1"}`,
			"mcp__persona__a2a_send", `{"to":"worker-1"}`},
		{"separate persona_a2a server stays intact", "mcp_persona_a2a_19d68ad7_a2a_send", `{"to":"worker-1"}`,
			"mcp_persona_a2a_19d68ad7_a2a_send", `{"to":"worker-1"}`},
		{"Run spoof under default_api stays intact", "default_api:Run mcp_persona_todo_decisions", `{"x":1}`,
			"default_api:Run mcp_persona_todo_decisions", `{"x":1}`},
		{"default_api mcp_persona_persona_call unfolds", "default_api:mcp_persona_persona_call", `{"name":"kb_get","arguments":{"id":"doc-9"}}`,
			"mcp__persona__kb_get", `{"id":"doc-9"}`},
		{"call_mcp_tool persona unwraps", "call_mcp_tool", `{"ServerName":"persona","ToolName":"notify_user","Arguments":{"title":"Ready"}}`,
			"mcp__persona__notify_user", `{"title":"Ready"}`},
		{"default_api call_mcp_tool hashed persona unwraps folded persona_tool_call", "default_api:call_mcp_tool", `{"ServerName":"persona_19d68ad7","ToolName":"persona_tool_call","Arguments":{"name":"supervision_finish","arguments":{"visibility":"silent"}}}`,
			"mcp__persona__supervision_finish", `{"visibility":"silent"}`},
		{"call_mcp_tool compact-encoded Arguments unwraps", "default_api:call_mcp_tool", `{"ServerName":"\"persona\"","ToolName":"\"task_list\"","Arguments":"{\"status\":\"open\"}"}`,
			"mcp__persona__task_list", `{"status":"open"}`},
		{"call_mcp_tool null Arguments unwraps to empty object", "call_mcp_tool", `{"ServerName":"persona","ToolName":"todo_list","Arguments":null}`,
			"mcp__persona__todo_list", `{}`},
		{"call_mcp_tool external server stays intact", "default_api:call_mcp_tool", `{"ServerName":"github","ToolName":"list_issues","Arguments":{"state":"open"}}`,
			"default_api:call_mcp_tool", `{"Arguments":{"state":"open"},"ServerName":"github","ToolName":"list_issues"}`},
		{"call_mcp_tool persona_a2a server stays intact", "call_mcp_tool", `{"ServerName":"persona_a2a","ToolName":"a2a_send","Arguments":{"to":"w1"}}`,
			"call_mcp_tool", `{"Arguments":{"to":"w1"},"ServerName":"persona_a2a","ToolName":"a2a_send"}`},
	} {
		t.Run(tc.test, func(t *testing.T) {
			name, input := tool(tc.tool, json.RawMessage(tc.raw))
			if name != tc.name || string(input) != tc.want {
				t.Fatalf("tool input = %s %s, want %s %s", name, input, tc.name, tc.want)
			}
		})
	}
	t.Run("truncated fold call keeps meta tool name intact", func(t *testing.T) {
		name, _ := ToolInput("default_api:mcp_persona_persona_tool_call", json.RawMessage(`{"name":"notify_user","arguments":{"body":"ok"}}`), true)
		if name != "mcp__persona__persona_tool_call" {
			t.Fatalf("truncated fold tool name = %q, want mcp__persona__persona_tool_call", name)
		}
	})
}

func TestAgyMultiEditFoldChangesAndTruncation(t *testing.T) {
	foldChange := func(toolName string, raw string, truncated bool) proto.FoldChange {
		t.Helper()
		name, input := ToolInput(toolName, json.RawMessage(raw), truncated)
		items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "edit"},
			{ID: "c0u#0", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c0", ToolName: "Read", ToolInput: json.RawMessage(`{"file_path":"/repo/a.go"}`)},
			{ID: "c0r#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c0", Text: "ok"},
			{ID: "c1u#0", Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: name, ToolInput: input},
			{ID: "c1r#0", Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"},
			{ID: "a1#0", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "done"},
		}
		folded := transcript.FoldWork(items)
		for _, it := range folded {
			if it.Kind == proto.KindFold && it.Fold != nil && len(it.Fold.Changes) == 1 {
				return it.Fold.Changes[0]
			}
		}
		t.Fatalf("no folded change produced for %s %s (got %+v)", name, input, folded)
		return proto.FoldChange{}
	}

	gotMulti := foldChange(
		"multi_replace_file_content",
		`{"TargetFile":"/repo/a.go","ReplacementChunks":[{"TargetContent":"old1","ReplacementContent":"new1\nnew2"},{"TargetContent":"","ReplacementContent":"added"}]}`,
		false,
	)
	if gotMulti != (proto.FoldChange{Path: "/repo/a.go", Add: 3, Del: 1, Exact: true}) {
		t.Fatalf("multi_replace_file_content fold change = %+v, want {Path:/repo/a.go Add:3 Del:1 Exact:true}", gotMulti)
	}

	gotBatchEdit := foldChange(
		"edit_file",
		`{"Path":"/repo/b.go","Edits":[{"Target":"a","Replacement":"b\nc"}]}`,
		false,
	)
	if gotBatchEdit != (proto.FoldChange{Path: "/repo/b.go", Add: 2, Del: 1, Exact: true}) {
		t.Fatalf("edit_file Edits fold change = %+v, want {Path:/repo/b.go Add:2 Del:1 Exact:true}", gotBatchEdit)
	}

	gotTruncStr := foldChange(
		"multi_replace_file_content",
		`{"TargetFile":"/repo/c.go","ReplacementChunks":"[{\"TargetContent\":\"old\",\"ReplacementContent\":\"long\n<truncated 20 bytes>"}`,
		true,
	)
	if gotTruncStr.Path != "/repo/c.go" || gotTruncStr.Exact {
		t.Fatalf("truncated string ReplacementChunks fold change = %+v, want Path=/repo/c.go Exact=false", gotTruncStr)
	}

	gotTruncItem := foldChange(
		"multi_replace_file_content",
		`{"TargetFile":"/repo/d.go","ReplacementChunks":[{"TargetContent":"old","ReplacementContent":"head\n<truncated 10 bytes>"}]}`,
		true,
	)
	if gotTruncItem.Path != "/repo/d.go" || gotTruncItem.Exact || gotTruncItem.Add == 0 || gotTruncItem.Del == 0 {
		t.Fatalf("truncated element ReplacementChunks fold change = %+v, want Path=/repo/d.go non-zero counts Exact=false", gotTruncItem)
	}
}

func TestAgyToolInputCanonicalizesManagedBrainPaths(t *testing.T) {
	const (
		profileImg   = "/home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/sid/scratch/preview.png"
		sharedImg    = "/home/demo/.gemini/antigravity-cli/brain/sid/scratch/preview.png"
		profilePlan  = "/home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/sid/plan.md"
		sharedPlan   = "/home/demo/.gemini/antigravity-cli/brain/sid/plan.md"
		profileToken = "/home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/antigravity-oauth-token-unified"
		traversal    = "/home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/../antigravity-oauth-token-unified"
	)

	cases := []struct {
		name, call, raw, wantTool, wantField, wantPath string
	}{
		{"read_file brain", "read_file", `{"Path":"` + profileImg + `"}`, "Read", "file_path", sharedImg},
		{"write_file brain", "write_file", `{"Path":"` + profileImg + `","Content":"x"}`, "Write", "file_path", sharedImg},
		{"edit_file brain", "edit_file", `{"Path":"` + profilePlan + `","Target":"a","Replacement":"b"}`, "Edit", "file_path", sharedPlan},
		{"grep_search brain", "grep_search", `{"Query":"q","SearchPath":"/home/demo/.persona/agy-profiles/oauth/home/.gemini/antigravity-cli/brain/sid"}`, "Grep", "path", "/home/demo/.gemini/antigravity-cli/brain/sid"},
		{"plan artifact brain", "write_file", `{"Path":"` + profilePlan + `","Content":"# Plan","ArtifactMetadata":{"RequestFeedback":true}}`, "ExitPlanMode", "file_path", sharedPlan},
		{"profile token untouched", "read_file", `{"Path":"` + profileToken + `"}`, "Read", "file_path", profileToken},
		{"brain traversal untouched", "read_file", `{"Path":"` + traversal + `"}`, "Read", "file_path", traversal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotTool, gotInput := tool(tc.call, json.RawMessage(tc.raw))
			if gotTool != tc.wantTool {
				t.Fatalf("tool = %q, want %q", gotTool, tc.wantTool)
			}
			var decoded map[string]any
			if err := json.Unmarshal(gotInput, &decoded); err != nil {
				t.Fatalf("unmarshal %s: %v", gotInput, err)
			}
			if got := decoded[tc.wantField]; got != tc.wantPath {
				t.Fatalf("%s = %q, want %q", tc.wantField, got, tc.wantPath)
			}
		})
	}
}
