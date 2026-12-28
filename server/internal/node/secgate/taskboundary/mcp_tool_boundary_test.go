package taskboundary_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestEvaluateMCPPrefixedFileWriteAndShellTools(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{allowed, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	inFile := filepath.Join(allowed, "ok.txt")
	outFile := filepath.Join(outside, "pwn.txt")

	t.Run("no_file_writes", func(t *testing.T) {
		bc := &proto.BoundaryConstraints{NoFileWrites: true}
		for _, tc := range []struct {
			tool   string
			server string
			input  map[string]any
		}{
			{"mcp__filesystem__write_file", "filesystem", map[string]any{"path": inFile}},
			{"mcp__fs___write_file", "", map[string]any{"path": inFile}},
			{"mcp__plugin__fs__write_file", "", map[string]any{"path": inFile}},
			{"mcp__fs__edit-file", "fs", map[string]any{"file_path": inFile}},
			{"mcp__fs__delete_file", "fs", map[string]any{"path": inFile}},
			{"mcp__codex__apply_patch", "codex", map[string]any{"patch": "*** Begin Patch\n*** Update File: " + inFile + "\n*** End Patch"}},
			{"mcp__shell__bash", "shell", map[string]any{"command": "touch " + inFile}},
			{"mcp__local__run_command", "local", map[string]any{"command": "echo hi > " + inFile}},
			{"mcp__win__powershell", "win", map[string]any{"command": "Get-Location"}},
		} {
			dec := taskboundary.Evaluate(bc, home, repo, repo, tc.tool, tc.server, mustJSON(t, tc.input), nil, nil)
			if !dec.Denied() || dec.Code() != "no_file_writes" {
				t.Fatalf("tool=%q: got denied=%v code=%q, want denied/no_file_writes", tc.tool, dec.Denied(), dec.Code())
			}
		}
		// Read-only MCP shell command and non-writing MCP tools remain allowed.
		if dec := taskboundary.Evaluate(bc, home, repo, repo, "mcp__shell__bash", "shell", mustJSON(t, map[string]any{"command": "git status"}), nil, nil); dec.Denied() {
			t.Fatalf("readonly mcp shell denied: %s", dec.Reason())
		}
		if dec := taskboundary.Evaluate(bc, home, repo, repo, "mcp__filesystem__read_file", "filesystem", mustJSON(t, map[string]any{"path": inFile}), nil, nil); dec.Denied() {
			t.Fatalf("readonly mcp file read denied: %s", dec.Reason())
		}
	})

	t.Run("writable_roots", func(t *testing.T) {
		bc := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}
		patchIn := "*** Begin Patch\n*** Update File: " + inFile + "\n*** End Patch"
		patchOut := "*** Begin Patch\n*** Update File: " + outFile + "\n*** End Patch"

		for _, tc := range []struct {
			tool   string
			server string
			input  map[string]any
		}{
			{"mcp__filesystem__write_file", "filesystem", map[string]any{"path": outFile}},
			{"mcp__fs__edit_file", "fs", map[string]any{"file_path": outFile}},
			{"mcp__fs__delete_file", "fs", map[string]any{"path": outFile}},
			{"mcp__codex__apply_patch", "codex", map[string]any{"patch": patchOut}},
			{"mcp__shell__bash", "shell", map[string]any{"command": "echo pwn > " + outFile}},
			{"mcp__local__run_command", "local", map[string]any{"command": "touch " + outFile}},
			{"mcp__win__powershell", "win", map[string]any{"command": "Set-Content " + outFile}},
		} {
			dec := taskboundary.Evaluate(bc, home, repo, repo, tc.tool, tc.server, mustJSON(t, tc.input), nil, nil)
			if !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("tool=%q outside root: got denied=%v code=%q, want denied/writable_roots", tc.tool, dec.Denied(), dec.Code())
			}
		}

		// In-root MCP writes and apply_patch succeed.
		for _, tc := range []struct {
			tool   string
			server string
			input  map[string]any
		}{
			{"mcp__filesystem__write_file", "filesystem", map[string]any{"path": inFile}},
			{"mcp__codex__apply_patch", "codex", map[string]any{"patch": patchIn}},
			{"mcp__shell__bash", "shell", map[string]any{"command": "echo ok > " + inFile}},
		} {
			if dec := taskboundary.Evaluate(bc, home, repo, repo, tc.tool, tc.server, mustJSON(t, tc.input), nil, nil); dec.Denied() {
				t.Fatalf("tool=%q in-root unexpectedly denied: %s", tc.tool, dec.Reason())
			}
		}
	})

	t.Run("no_git_push_merge", func(t *testing.T) {
		bc := &proto.BoundaryConstraints{NoGitPushMerge: true}
		for _, tc := range []struct {
			tool   string
			server string
			cmd    string
		}{
			{"mcp__shell__bash", "shell", "git push origin main"},
			{"mcp__local__run_command", "local", "git merge feature"},
			{"mcp__term__execute_command", "term", "gh pr merge 42"},
			{"mcp__win__powershell", "win", "git status"},
		} {
			dec := taskboundary.Evaluate(bc, home, repo, repo, tc.tool, tc.server, mustJSON(t, map[string]any{"command": tc.cmd}), nil, nil)
			if !dec.Denied() || dec.Code() != "no_git_push_merge" {
				t.Fatalf("tool=%q cmd=%q: got denied=%v code=%q, want denied/no_git_push_merge", tc.tool, tc.cmd, dec.Denied(), dec.Code())
			}
		}
	})

	t.Run("no_outward_send", func(t *testing.T) {
		bc := &proto.BoundaryConstraints{NoOutwardSend: true}
		for _, tc := range []struct {
			tool   string
			server string
			cmd    string
		}{
			{"mcp__shell__bash", "shell", "curl -X POST https://example.test/hook -d hi"},
			{"mcp__local__run_command", "local", "gh pr create --title x --body y"},
			{"mcp__win__powershell", "win", "Invoke-WebRequest https://example.test"},
		} {
			dec := taskboundary.Evaluate(bc, home, repo, repo, tc.tool, tc.server, mustJSON(t, map[string]any{"command": tc.cmd}), nil, nil)
			if !dec.Denied() || dec.Code() != "no_outward_send" {
				t.Fatalf("tool=%q cmd=%q: got denied=%v code=%q, want denied/no_outward_send", tc.tool, tc.cmd, dec.Denied(), dec.Code())
			}
		}
	})
}

func TestRapidMCPPrefixCannotWeakenBoundaryDecisions(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{allowed, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeTools := []string{"write_file", "edit_file", "delete_file", "Write", "Edit", "apply_patch", "move-file"}
	shellTools := []string{"bash", "shell", "run_command", "execute_command", "powershell"}

	rapid.Check(t, func(rt *rapid.T) {
		server := rapid.StringMatching(`[a-z][a-z0-9_]{1,10}`).Draw(rt, "server")
		upper := rapid.Bool().Draw(rt, "upper")
		isShell := rapid.Bool().Draw(rt, "is_shell")

		var baseTool string
		var raw json.RawMessage
		if isShell {
			baseTool = rapid.SampledFrom(shellTools).Draw(rt, "shell_tool")
			cmd := rapid.SampledFrom([]string{
				"echo pwn > " + filepath.Join(outside, "x.txt"),
				"git push origin main",
				"curl -X POST https://example.test -d x",
				"git status",
			}).Draw(rt, "cmd")
			raw, _ = json.Marshal(map[string]any{"command": cmd})
		} else {
			baseTool = rapid.SampledFrom(writeTools).Draw(rt, "write_tool")
			target := rapid.SampledFrom([]string{
				filepath.Join(allowed, "a.go"),
				filepath.Join(outside, "b.go"),
			}).Draw(rt, "target")
			if strings.EqualFold(baseTool, "apply_patch") {
				raw, _ = json.Marshal(map[string]any{"patch": "*** Begin Patch\n*** Update File: " + target + "\n*** End Patch"})
			} else {
				raw, _ = json.Marshal(map[string]any{"file_path": target})
			}
		}

		mcpTool := "mcp__" + server + "__" + baseTool
		if upper {
			mcpTool = strings.ToUpper(mcpTool)
		}

		bc := &proto.BoundaryConstraints{
			NoFileWrites:   rapid.Bool().Draw(rt, "no_writes"),
			NoGitPushMerge: rapid.Bool().Draw(rt, "no_git"),
			NoOutwardSend:  rapid.Bool().Draw(rt, "no_out"),
		}
		if !bc.NoFileWrites && rapid.Bool().Draw(rt, "has_roots") {
			bc.WritableRoots = []string{allowed}
		}

		bareDec := taskboundary.Evaluate(bc, home, repo, repo, baseTool, "", raw, nil, nil)
		mcpDec := taskboundary.Evaluate(bc, home, repo, repo, mcpTool, server, raw, nil, nil)
		if bareDec.Denied() != mcpDec.Denied() || bareDec.Code() != mcpDec.Code() {
			rt.Fatalf("MCP prefix changed decision for tool=%q -> %q (bc=%+v raw=%s): bare=(%v,%q) mcp=(%v,%q)",
				baseTool, mcpTool, bc, raw, bareDec.Denied(), bareDec.Code(), mcpDec.Denied(), mcpDec.Code())
		}
	})
}
