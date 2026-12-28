package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// startClaudeTerminal starts a node with the fake herdr and the empty Claude composer screen, and makes the fake
// report the started Claude as idle as soon as the start's source line is typed. The start command lives in an
// agent-start-*.sh script the fake captures before the shell removes it. cwdName is a directory under the node's
// temporary HOME (created for the start).
func startClaudeTerminal(t *testing.T, id, cwdName string, more map[string]any) (*testNode, *terminal, string, reply) {
	t.Helper()
	n := startNode(t, nil)
	n.t.Setenv("SHELL", "/bin/sh")
	n.t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
	h := n.listenTerminal()
	cwd := filepath.Join(os.Getenv("HOME"), cwdName)
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	h.setScreen(claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"),
		claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi"))
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "pane.send_input" {
			h.configureClaude(id, proto.StatusIdle, cwd)
		}
	})
	n.configure()
	params := map[string]any{"launcher": "claude", "cwd": cwd, "session_id": id}
	for k, v := range more {
		params[k] = v
	}
	got := n.call("session.start", params)
	return n, h, cwd, got
}

// startScriptClaudeLine returns the claude invocation from the captured start script (the line containing the
// HERDR_AGENT=claude environment prefix).
func startScriptClaudeLine(script string) string {
	for _, line := range strings.Split(script, "\n") {
		if strings.Contains(line, "HERDR_AGENT=claude") {
			return line
		}
	}
	return ""
}

// A new Claude start builds the command line with --session-id (not --resume), the requested permission mode, effort
// and model, plus Persona's settings/MCP/allowed-tools flags. The exact line is fixed from the management entry.
func TestStartClaudeNewCommandLine(t *testing.T) {
	id := "c6666666-6666-4666-5666-666666666666"
	_, h, _, got := startClaudeTerminal(t, id, "start-proj", map[string]any{
		"permission_mode": proto.ModePlan, "model": "m-1", "effort": "low",
	})
	if got.code != "" || got.result == "" {
		t.Fatalf("session.start: %+v", got)
	}
	line := startScriptClaudeLine(h.startScript())
	for _, want := range []string{
		"HERDR_AGENT=claude claude --session-id " + id,
		"--permission-mode plan",
		"--effort low",
		"--model m-1",
		"--settings ",
		"--mcp-config ",
		"--allowedTools ",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("start line missing %q\nline: %s", want, line)
		}
	}
	if strings.Contains(line, "--resume") {
		t.Errorf("a new start must use --session-id, got --resume: %s", line)
	}
	if created := h.created; len(created) != 1 || !strings.HasPrefix(created[0], "workspace.create ") {
		t.Errorf("workspace.create calls %v, want one", created)
	}
}

// A resume of a session this machine has a transcript for uses --resume <id> instead of --session-id, and keeps the
// requested mode/effort/model flags.
func TestStartClaudeResumeCommandLine(t *testing.T) {
	id := "c7777777-7777-4777-5777-777777777777"
	_, h, _, got := resumeClaudeTerminal(t, id, "resume-proj", map[string]any{
		"resume_session_id": id, "permission_mode": "acceptEdits", "model": "m-2", "effort": "high",
	})
	if got.code != "" || got.result == "" {
		t.Fatalf("session.start resume: %+v", got)
	}
	line := startScriptClaudeLine(h.startScript())
	for _, want := range []string{
		"claude --resume " + id,
		"--permission-mode acceptEdits",
		"--effort high",
		"--model m-2",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("resume line missing %q\nline: %s", want, line)
		}
	}
	if strings.Contains(line, "--session-id") {
		t.Errorf("a resume must use --resume, got --session-id: %s", line)
	}
}

// resumeClaudeTerminal is startClaudeTerminal with a transcript already written for the resume id before the call.
func resumeClaudeTerminal(t *testing.T, id, cwdName string, more map[string]any) (*testNode, *terminal, string, reply) {
	t.Helper()
	n := startNode(t, nil)
	n.t.Setenv("SHELL", "/bin/sh")
	n.t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
	h := n.listenTerminal()
	cwd := filepath.Join(os.Getenv("HOME"), cwdName)
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, id, claudeUserLine(cwd, "old turn"))
	h.setScreen(claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"),
		claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi"))
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "pane.send_input" {
			h.configureClaude(id, proto.StatusIdle, cwd)
		}
	})
	n.configure()
	params := map[string]any{"launcher": "claude", "cwd": cwd, "session_id": id}
	for k, v := range more {
		params[k] = v
	}
	got := n.call("session.start", params)
	return n, h, cwd, got
}

// A resume of an id this machine has no transcript, record or start of is refused resume_unknown before any tab or
// command is created.
func TestStartClaudeResumeUnknown(t *testing.T) {
	n := startNode(t, nil)
	n.t.Setenv("SHELL", "/bin/sh")
	n.t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
	h := n.listenTerminal()
	cwd := filepath.Join(os.Getenv("HOME"), "unknown-proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	n.configure()
	id := "c8888888-8888-4888-5888-888888888888"
	got := n.call("session.start", map[string]any{
		"launcher": "claude", "cwd": cwd, "resume_session_id": id,
	})
	if got.code != proto.CodeResumeUnknown {
		t.Fatalf("resume unknown: %+v", got)
	}
	if len(h.created) != 0 || len(h.got()) != 0 {
		t.Errorf("unknown resume touched the terminal: created=%v typed=%v", h.created, h.got())
	}
}

// An enforce_readonly start adds the dispatch-readonly environment marker and a generated readonly settings file
// carrying the PreToolUse deny hook. The command is forced to default permission mode as well. The mutation that drops
// the readonly restrictions must fail this case.
func TestStartClaudeReadonlyAddsRestrictions(t *testing.T) {
	id := "c9999999-9999-4999-6999-999999999999"
	_, h, _, got := startClaudeTerminal(t, id, "ro-proj", map[string]any{
		"permission_mode": proto.ModePlan, "enforce_readonly": true,
	})
	if got.code != "" || got.result == "" {
		t.Fatalf("readonly start: %+v", got)
	}
	line := startScriptClaudeLine(h.startScript())
	if !strings.Contains(line, "PERSONA_DISPATCH_READONLY=1") {
		t.Errorf("readonly start missing PERSONA_DISPATCH_READONLY=1\nline: %s", line)
	}
	// Enforced readonly maps the CLI mode to default (the persisted state keeps plan for rollback).
	if !strings.Contains(line, "--permission-mode default") {
		t.Errorf("readonly start must run default mode, got\n%s", line)
	}
	settingsPath := flagValue(line, "--settings")
	if settingsPath == "" || !strings.Contains(settingsPath, "readonly-") {
		t.Fatalf("readonly start settings path %q is not the generated readonly file\nline: %s", settingsPath, line)
	}
	b, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read readonly settings %s: %v", settingsPath, err)
	}
	settings := string(b)
	if !strings.Contains(settings, "PreToolUse") || !strings.Contains(settings, "hook") {
		t.Errorf("readonly settings lack the PreToolUse deny hook:\n%s", settings)
	}
}

// flagValue returns the value following flag in a shell command line (single-quoted or bare).
func flagValue(line, flag string) string {
	i := strings.Index(line, flag+" ")
	if i < 0 {
		return ""
	}
	rest := strings.TrimLeft(line[i+len(flag)+1:], " ")
	if strings.HasPrefix(rest, "'") {
		if end := strings.Index(rest[1:], "'"); end >= 0 {
			return rest[1 : end+1]
		}
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// A visitor start is forced to default mode and carries the visitor restrictions: empty setting sources, an empty
// tool list, the strict MCP config, and the visitor environment.
func TestStartClaudeVisitorRestrictions(t *testing.T) {
	id := "caaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	n := startNode(t, nil)
	n.t.Setenv("SHELL", "/bin/sh")
	n.t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
	h := n.listenTerminal()
	cwd := filepath.Join(os.Getenv("HOME"), "visitor-proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	h.setScreen(claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"),
		claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi"))
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "pane.send_input" {
			h.configureClaude(id, proto.StatusIdle, cwd)
		}
	})
	n.configure()
	got := n.call("session.start", map[string]any{
		"launcher": "claude", "cwd": cwd, "session_id": id, "visitor": true,
		"permission_mode": proto.ModeBypass, "model": "m-1",
	})
	if got.code != "" || got.result == "" {
		t.Fatalf("visitor start: %+v", got)
	}
	line := startScriptClaudeLine(h.startScript())
	for _, want := range []string{
		"--permission-mode default",
		`--setting-sources ` + shellQuoteEmpty(),
		`--tools ` + shellQuoteEmpty(),
		"--strict-mcp-config",
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("visitor line missing %q\nline: %s", want, line)
		}
	}
	if strings.Contains(line, "--permission-mode bypassPermissions") {
		t.Errorf("visitor start must not keep the requested bypass mode: %s", line)
	}
}

// shellQuoteEmpty is the shell quoting of an empty argument on the test platform's POSIX shell.
func shellQuoteEmpty() string { return "''" }

// A start whose pane shows a fatal Claude startup line fails fast with that reason instead of waiting out the ready
// window: StartupError classifies "No conversation found" / model / effort lines before the agent is identified. The
// tab is closed by the failure path and the management call gets a non-empty error. The long "agent started but never
// showed its box" stall (agent_start_stalled) is pinned at the root package with shortened waits.
func TestStartClaudeStartupErrorFailsFast(t *testing.T) {
	id := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	n := startNode(t, nil)
	n.t.Setenv("SHELL", "/bin/sh")
	n.t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
	h := n.listenTerminal()
	cwd := filepath.Join(os.Getenv("HOME"), "bad-start-proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	bad := "Error: No conversation found with session ID " + id + "\n"
	h.setScreen(bad, bad)
	n.configure()
	got := n.call("session.start", map[string]any{
		"launcher": "claude", "cwd": cwd, "session_id": id,
	})
	if got.message == "" && got.code == "" {
		t.Fatalf("a fatal startup screen answered success: %+v", got)
	}
	if !strings.Contains(got.message, "No conversation found") {
		t.Errorf("start error %q does not carry the Claude startup reason", got.message)
	}
}

// A start carrying a first message delivers it after readiness as one agent.prompt with the escaped text, and the
// start reply still returns the idle session.
func TestStartClaudeFirstPromptDelivered(t *testing.T) {
	id := "cbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	n, h, _, got := startClaudeTerminal(t, id, "first-proj", map[string]any{"prompt": "hello from start"})
	if got.code != "" || got.result == "" {
		t.Fatalf("start with prompt: %+v", got)
	}
	// The first prompt is typed after waitReady; wait for the agent.prompt call rather than a fixed sleep.
	n.until("the first prompt to be typed", func() bool {
		return len(h.typedMethods("agent.prompt")) == 1
	})
	prompts := h.typedMethods("agent.prompt")
	want := `{"target":"` + pane + `","text":"hello from start"}`
	if prompts[0] != want {
		t.Errorf("first prompt params %s, want %s", prompts[0], want)
	}
}
