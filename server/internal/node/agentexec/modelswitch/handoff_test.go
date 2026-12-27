package modelswitch

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func testHandoffUser(seq int, text string) proto.Item {
	return proto.Item{ID: "u", Seq: seq, Role: "user", Kind: proto.KindText, Text: text}
}

func testHandoffTool(seq int, id, name, input string) proto.Item {
	return proto.Item{
		ID:        "c",
		Seq:       seq,
		Role:      "assistant",
		Kind:      proto.KindToolUse,
		ToolUseID: id,
		ToolName:  name,
		ToolInput: json.RawMessage(input),
	}
}

func testHandoffResult(seq int, id, text string, failed bool, exitCode int) proto.Item {
	status := proto.OutcomeOK
	if exitCode != 0 || failed {
		status = proto.OutcomeFailed
	}
	return proto.Item{
		ID:        "r",
		Seq:       seq,
		Role:      "user",
		Kind:      proto.KindToolResult,
		ToolUseID: id,
		Text:      text,
		IsError:   failed,
		Outcome:   &proto.ToolOutcome{Status: status, ExitCode: &exitCode},
	}
}

func testHandoffLedgerSection(text string) string {
	_, rest, ok := strings.Cut(text, "== Work ledger (auto-extracted) ==\n")
	if !ok {
		return ""
	}
	if i := strings.Index(rest, "\n\n=="); i >= 0 {
		return rest[:i]
	}
	return rest
}

func TestBuildHandoffWorkLedgerMultiEngineToolsAndKeys(t *testing.T) {
	items := []proto.Item{
		testHandoffUser(1, "update handler and run tests"),
		// Antigravity native tools with PascalCase keys and default_api: prefix.
		testHandoffTool(2, "ag1", "write_to_file", `{"TargetFile":"/repo/a.go","CodeContent":"package a"}`),
		testHandoffTool(3, "ag2", "default_api:replace_file_content", `{"TargetFile":"/repo/b.go","TargetContent":"x","ReplacementContent":"y"}`),
		testHandoffTool(4, "ag3", "write_file", `{"AbsolutePath":"/repo/c.go","Content":"ok"}`),
		testHandoffTool(5, "ag4", "edit_file", `{"Path":"/repo/d.go","Target":"old","Replacement":"new"}`),
		testHandoffTool(6, "ag5", "notebook_edit", `{"NotebookPath":"/repo/exp.ipynb"}`),
		testHandoffTool(7, "ag6", "default_api:run_command", `{"CommandLine":"go test ./internal/node/..."}`),
		testHandoffResult(7, "ag6", "FAIL\tgithub.com/nwverse/persona/server/internal/node\nexit code 1", true, 1),
		// Cursor / OpenCode / Pi lowercase and camelCase keys.
		testHandoffTool(8, "cu1", "edit", `{"filePath":"/repo/e.go"}`),
		testHandoffTool(9, "cu2", "write", `{"FilePath":"/repo/f.go"}`),
		testHandoffTool(10, "cu3", "MultiEdit", `{"files":[{"path":"/repo/g.go"},{"filePath":"/repo/a.go"}]}`),
		testHandoffTool(11, "cu4", "bash", `{"command_line":"npm run check"}`),
		testHandoffResult(11, "cu4", "ok", false, 0),
		testHandoffTool(12, "cu5", "execute_command", `{"commandLine":"make vet"}`),
		testHandoffResult(12, "cu5", "ok", false, 0),
		testHandoffTool(13, "cu6", "shell_command", `{"cmd":"git status"}`),
		testHandoffResult(13, "cu6", "clean", false, 0),
		// Codex structured apply_patch changes array.
		testHandoffTool(14, "cx1", "apply_patch", `{"changes":[{"path":"/repo/h.go","diff":"@@ -1 +1 @@"}]}`),
		// Non-write / read-only tools must stay excluded from the ledger.
		testHandoffTool(15, "rd1", "view_file", `{"AbsolutePath":"/repo/read_only.go"}`),
		testHandoffTool(16, "rd2", "default_api:read_file", `{"Path":"/repo/read_only2.go"}`),
		testHandoffTool(17, "rd3", "grep_search", `{"SearchPath":"/repo/search.go","Query":"foo"}`),
	}

	note := BuildHandoff(HandoffNote{Items: items, From: "antigravity", To: "claude"})
	ledger := testHandoffLedgerSection(note)
	want := `Files changed:
- /repo/a.go
- /repo/b.go
- /repo/c.go
- /repo/d.go
- /repo/exp.ipynb
- /repo/e.go
- /repo/f.go
- /repo/g.go
- /repo/h.go
Commands (most recent):
- go test ./internal/node/... → exit 1
- npm run check → exit 0
- make vet → exit 0
- git status → exit 0
Failed attempts:
- github.com/nwverse/persona/server/internal/node`
	if ledger != want {
		t.Fatalf("ledger mismatch:\ngot:\n%s\n\nwant:\n%s", ledger, want)
	}
}
