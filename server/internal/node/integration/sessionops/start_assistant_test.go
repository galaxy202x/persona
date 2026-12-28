package sessionops_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// This file fixes the management-entry behavior of assistant conversations that are started lazily by
// assistant.send: the four carriers' empty start and first message, the standalone node restart/reconnect
// resend for the hosted Claude and plugin carriers, warm-spare behavior, the fact that session.start does
// not start an assistant process, the origin-before-spawn ordering, and start-failure cleanup. Codex rollout
// source verification is covered by TestOfflineCodexAssistantOldManagerStoredDirectories and
// TestOfflineCodexAssistantRejectsUnprovenOwnership in the node root package; resident connection handover is
// covered by TestResidentNodeKeepsConversations in assistant_keep_test.go.

// startClaudeScript logs every stdin line to $HOME/stdin. It answers set_permission_mode controls so an explicit
// mode start completes, and replies to a user message with a result line.
const startClaudeScript = fakeClaudeStart + `
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$HOME/stdin"
  case "$line" in
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$id\"}}" ;;
    *'"type":"user"'*)
      echo '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]},"session_id":"x"}'
      echo '{"type":"result","subtype":"success","result":"ok"}' ;;
  esac
done
`

// startClaudeGatedScript is startClaudeScript that stops before printing init until $HOME/start-released
// exists. It makes the origin-before-first-output ordering deterministic.
const startClaudeGatedScript = fakeClaudeStart + `
echo launched > "$HOME/start-launched"
while [ ! -f "$HOME/start-released" ]; do sleep 0.02; done
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$HOME/stdin"
  case "$line" in
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$id\"}}" ;;
  esac
done
`

const startClaudeBadInitScript = fakeClaudeStart + `
echo 'Error: something refused init' >&2
exit 1
`

// startSystemPATH adds the system shell tools the node needs. startNode gives the test process a PATH
// holding only a temp directory; the fake agent lives under HOME's .local/bin.
func startSystemPATH(t *testing.T) {
	t.Helper()
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
}

// startBashOnlyPATH builds a PATH with bash and the system coreutils but no zsh, matching a CI machine that
// has bash while zsh is not installed. Every executable under /usr/bin and /bin except zsh and the real
// agents is linked into one directory, so the login shell still has the tools it may start with.
func startBashOnlyPATH(t *testing.T) {
	t.Helper()
	bin := filepath.Join(os.Getenv("HOME"), "bash-bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/usr/bin", "/bin"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if strings.Contains(name, "zsh") || name == "claude" || name == "codex" {
				continue
			}
			src := filepath.Join(dir, name)
			if info, err := os.Stat(src); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
				continue
			}
			dst := filepath.Join(bin, name)
			if _, err := os.Lstat(dst); os.IsNotExist(err) {
				_ = os.Symlink(src, dst)
			}
		}
	}
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv("PATH", bin)
	if _, err := exec.LookPath("zsh"); err == nil {
		t.Fatalf("test PATH still contains zsh: %s", os.Getenv("PATH"))
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Fatalf("bash is missing from the test PATH: %v", err)
	}
}

func installStartClaude(t *testing.T, script string) {
	t.Helper()
	home := os.Getenv("HOME")
	startSystemPATH(t)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeexe.WriteMode(t, filepath.Join(bin, "claude"), script, 0o700)
}

// startAssistantDir is the node's built-in assistant working directory under the test home.
func startAssistantDir() string {
	return filepath.Join(os.Getenv("HOME"), ".persona", "assistant")
}

// startRawStarts returns every launch record (the last, still-open record is excluded, as in starts).
func startRawStarts(t *testing.T) []string {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), "starts"))
	all := strings.Split(string(raw), "\n==\n")
	if len(all) == 0 {
		return nil
	}
	return all[:len(all)-1]
}

// startUserWrites counts stdin lines that are user messages (control requests are not model input).
func startUserWrites(t *testing.T) int {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), "stdin"))
	n := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, `"type":"user"`) {
			n++
		}
	}
	return n
}

func startModeControls(t *testing.T) []string {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), "stdin"))
	var modes []string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, `"subtype":"set_permission_mode"`) {
			var req struct {
				Request struct {
					Mode string `json:"mode"`
				} `json:"request"`
			}
			if json.Unmarshal([]byte(line), &req) == nil {
				modes = append(modes, req.Request.Mode)
			}
		}
	}
	return modes
}

// startFlagValue extracts the value following a `[--flag] [value]` pair in a launch record.
func startFlagValue(entry, flag string) string {
	marker := "[" + flag + "] ["
	i := strings.Index(entry, marker)
	if i < 0 {
		return ""
	}
	rest := entry[i+len(marker):]
	if end := strings.Index(rest, "]"); end >= 0 {
		return rest[:end]
	}
	return ""
}

// startAssistantReply is the subset of assistant.send's reply the manager reads.
type startAssistantReply struct {
	SessionID      string `json:"session_id"`
	PermissionMode string `json:"permission_mode"`
	Queued         bool   `json:"queued"`
}

func startAssistantReplyOf(t *testing.T, got reply) startAssistantReply {
	t.Helper()
	if got.code != "" || got.message != "" || got.result == "" {
		t.Fatalf("assistant.send failed: %+v", got)
	}
	var out startAssistantReply
	if err := json.Unmarshal([]byte(got.result), &out); err != nil {
		t.Fatalf("reply %s is not JSON: %v", got.result, err)
	}
	if out.SessionID == "" {
		t.Fatalf("reply has no session_id: %s", got.result)
	}
	return out
}

func startListCount(t *testing.T, n *testNode) int {
	t.Helper()
	got := n.call("sessions.list", map[string]any{})
	var list struct {
		Sessions []struct {
			SessionID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(got.result), &list); err != nil {
		t.Fatalf("sessions.list: %+v", got)
	}
	return len(list.Sessions)
}

// TestStartAssistantClaudeEmptyStart pins the empty assistant start on the local Claude process carrier: one process
// launched under the reserved id with --session-id (never --resume), the permission mode confirmed through a
// control request, and no model input written. The reply only proves the session binding.
func TestStartAssistantClaudeEmptyStart(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeScript)
	got := n.call("assistant.send", map[string]any{
		"launcher": "claude", "cwd": startAssistantDir(),
		"permission_mode": proto.ModePlan, "permission_mode_explicit": true,
	})
	out := startAssistantReplyOf(t, got)
	if out.PermissionMode != proto.ModePlan || out.Queued {
		t.Errorf("empty start reply %+v, want plan mode and not queued", out)
	}
	// The start reply proves only the binding: it must not claim delivery of a message.
	var rawReply map[string]any
	if err := json.Unmarshal([]byte(got.result), &rawReply); err != nil {
		t.Fatal(err)
	}
	if len(rawReply) != 3 {
		t.Errorf("start reply fields %v, want exactly session_id, permission_mode, queued", rawReply)
	}
	entries := starts(out.SessionID)
	if len(entries) != 1 {
		t.Fatalf("claude started %d times for one empty start: %v", len(entries), entries)
	}
	if !strings.Contains(entries[0], "[--session-id] ["+out.SessionID+"]") || strings.Contains(entries[0], "[--resume]") {
		t.Errorf("empty start must use --session-id, got\n%s", entries[0])
	}
	n.until("the mode control is written", func() bool { return len(startModeControls(t)) == 1 })
	if modes := startModeControls(t); modes[0] != proto.ModePlan {
		t.Errorf("mode controls = %v, want one plan", modes)
	}
	if writes := startUserWrites(t); writes != 0 {
		t.Errorf("empty start wrote %d user messages", writes)
	}
	n.until("the empty start is listed", func() bool { return startListCount(t, n) == 1 })
	n.untilRow("the empty start's session row", out.SessionID, func(row proto.Session) bool {
		return row.SessionID == out.SessionID && row.PermissionMode == proto.ModePlan
	})
}

// The first real message writes exactly one user message into the started process, and the reply carries the
// same session id and effective mode.
func TestStartAssistantClaudeFirstMessage(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeScript)
	got := n.call("assistant.send", map[string]any{
		"launcher": "claude", "cwd": startAssistantDir(), "text": "hello", "client_msg_id": "m-1",
		"permission_mode": proto.ModePlan, "permission_mode_explicit": true,
	})
	out := startAssistantReplyOf(t, got)
	if out.PermissionMode != proto.ModePlan {
		t.Errorf("reply mode = %q, want plan", out.PermissionMode)
	}
	entries := starts(out.SessionID)
	if len(entries) != 1 {
		t.Fatalf("claude started %d times for one message: %v", len(entries), entries)
	}
	n.until("the first user write is consumed by the fake CLI", func() bool { return startUserWrites(t) == 1 })
	if writes := startUserWrites(t); writes != 1 {
		t.Fatalf("user writes = %d, want exactly one", writes)
	}
	raw, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), "stdin"))
	if !strings.Contains(string(raw), `"text":"hello"`) {
		t.Errorf("the first write does not carry the message text:\n%s", raw)
	}
}

// After the manager connection drops and a new node serves the same home, sending again resumes the
// conversation with --resume under the same id and writes exactly one new user message. The transcript is the
// one Claude Code itself would have written after the first turn.
func TestStartAssistantClaudeReconnectResend(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeScript)
	dir := startAssistantDir()
	first := n.call("assistant.send", map[string]any{
		"launcher": "claude", "cwd": dir, "text": "hello", "client_msg_id": "m-1",
		"permission_mode": proto.ModePlan, "permission_mode_explicit": true,
	})
	out := startAssistantReplyOf(t, first)
	writeClaudeTranscript(t, os.Getenv("HOME"), dir, out.SessionID, claudeUserLine(dir, "hello"))
	beforeEntries := len(starts(out.SessionID))
	beforeWrites := startUserWrites(t)

	n.restart(func(map[string]any) {})
	n.configure()

	again := n.call("session.send", map[string]any{
		"session_id": out.SessionID, "text": "second", "client_msg_id": "m-2",
	})
	if again.code != "" || again.message != "" {
		t.Fatalf("resend after restart: %+v", again)
	}
	n.until("the resumed Claude process", func() bool { return len(starts(out.SessionID)) > beforeEntries })
	entries := starts(out.SessionID)
	last := entries[len(entries)-1]
	if !strings.Contains(last, "[--resume] ["+out.SessionID+"]") || strings.Contains(last, "[--session-id]") {
		t.Errorf("restart must resume the same id, got\n%s", last)
	}
	n.until("the resumed message is written", func() bool { return startUserWrites(t)-beforeWrites == 1 })
	if writes := startUserWrites(t); writes-beforeWrites != 1 {
		t.Errorf("new user writes after reconnect = %d, want one", writes-beforeWrites)
	}
}

// assistant.warm starts one spare process only: it sends no input and the spare has no session row.
func TestStartAssistantWarmSpareIsSilentAndHidden(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeScript)
	got := n.call("assistant.warm", map[string]any{"launcher": "claude", "cwd": startAssistantDir()})
	if got.code != "" || got.result != `{"ok":true}` {
		t.Fatalf("assistant.warm: %+v", got)
	}
	n.until("the spare starts", func() bool { return len(startRawStarts(t)) == 1 })
	if total := startListCount(t, n); total != 0 {
		t.Errorf("warm spare appeared in sessions.list: total %d", total)
	}
	<-time.After(500 * time.Millisecond) // input sent as it started would have been read by now
	if raw, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), "stdin")); len(raw) != 0 {
		t.Errorf("warm spare received input: %s", raw)
	}
	if spares := startRawStarts(t); len(spares) != 1 {
		t.Errorf("one warm started %d processes", len(spares))
	}
}

// A Claude spare started without a permission mode must not be adopted by a bypass request: bypass cannot be
// switched on later, so the conversation cold-starts with --permission-mode bypassPermissions.
func TestStartAssistantWarmSpareNotAdoptedForBypass(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeScript)
	if got := n.call("assistant.warm", map[string]any{"launcher": "claude", "cwd": startAssistantDir()}); got.code != "" {
		t.Fatalf("warm: %+v", got)
	}
	n.until("the spare starts", func() bool { return len(startRawStarts(t)) == 1 })
	got := n.call("assistant.send", map[string]any{
		"launcher": "claude", "cwd": startAssistantDir(), "text": "",
		"permission_mode": proto.ModeBypass, "permission_mode_explicit": true,
	})
	out := startAssistantReplyOf(t, got)
	if out.PermissionMode != proto.ModeBypass {
		t.Errorf("reply mode = %q, want bypassPermissions", out.PermissionMode)
	}
	n.until("a second process for the bypass start", func() bool { return len(startRawStarts(t)) == 2 })
	entries := startRawStarts(t)
	spareID := startFlagValue(entries[0], "--session-id")
	if spareID == "" {
		t.Fatalf("the warm spare was launched without a session id:\n%s", entries[0])
	}
	// A bypass request must not take the spare's preallocated identity: it cold-starts under a new id.
	if out.SessionID == spareID {
		t.Errorf("bypass start adopted the permission-less spare id %s", spareID)
	}
	if strings.Contains(entries[0], "[--permission-mode]") {
		t.Errorf("the warm spare must start without a permission mode:\n%s", entries[0])
	}
	last := entries[len(entries)-1]
	if !strings.Contains(last, "[--permission-mode] [bypassPermissions]") ||
		!strings.Contains(last, "[--session-id] ["+out.SessionID+"]") {
		t.Errorf("bypass conversation must cold-start with its mode and id:\n%s", last)
	}
}

// session.start on an assistant conversation in the assistant workspace is refused by the workspace guard
// before any agent process is created; the existing assistant process is left alone.
func TestSessionStartDoesNotStartAssistantProcess(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeScript)
	first := n.call("assistant.send", map[string]any{
		"launcher": "claude", "cwd": startAssistantDir(), "text": "hello", "client_msg_id": "m-1",
		"permission_mode": proto.ModePlan, "permission_mode_explicit": true,
	})
	id := startAssistantReplyOf(t, first).SessionID
	before := len(startRawStarts(t))
	got := n.call("session.start", map[string]any{
		"session_id": id, "launcher": "claude", "cwd": startAssistantDir(),
	})
	if got.code != "agent_assistant_workspace" ||
		!strings.Contains(got.message, "助手工作区") || got.data != `{"delivered":"none"}` {
		t.Fatalf("session.start on the assistant session: %+v", got)
	}
	if len(startRawStarts(t)) != before {
		t.Errorf("session.start spawned another process: %d starts", len(startRawStarts(t)))
	}
}

// A plugin runtime that declares start is asked once to create an empty assistant conversation and is never
// sent a message for it; the manager reads the session id and mode the plugin accepted.
func TestStartAssistantPluginEmpty(t *testing.T) {
	eachMode(t, func(t *testing.T, n *testNode) {
		p := plugin{id: "acme", caps: map[string]bool{"start": true, "send": true, "assistant": true}}
		p.answer = func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
			if method == "session.start" {
				return map[string]any{"session": map[string]any{
					"session_id": "session-a1", "cwd": startAssistantDir(),
					"status": proto.StatusIdle, "permission_mode": proto.ModePlan,
				}}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		acme := n.connect(p)
		got := n.call("assistant.send", map[string]any{
			"launcher": "acme", "cwd": startAssistantDir(),
			"permission_mode": proto.ModePlan, "permission_mode_explicit": true,
		})
		out := startAssistantReplyOf(t, got)
		if out.SessionID != "session-a1" || out.PermissionMode != proto.ModePlan {
			t.Errorf("reply %+v, want session-a1 in plan", out)
		}
		if starts := acme.asked("session.start"); len(starts) != 1 {
			t.Fatalf("session.start asked %d times: %v", len(starts), starts)
		} else {
			var params map[string]any
			if err := json.Unmarshal([]byte(starts[0]), &params); err != nil {
				t.Fatal(err)
			}
			// What is left of the start's five minutes by then.
			if left, _ := params["timeout_ms"].(float64); left <= 0 || left > 300_000 {
				t.Errorf("session.start timeout_ms = %v, want within five minutes", params["timeout_ms"])
			}
			delete(params, "timeout_ms")
			rest, _ := json.Marshal(params)
			sentFields(t, string(rest), map[string]any{"assistant": true, "cwd": own, "permission_mode": proto.ModePlan})
		}
		if sends := acme.asked("session.send"); len(sends) != 0 {
			t.Errorf("empty start sent %d messages: %v", len(sends), sends)
		}
	})
}

// After a node restart the plugin reconnects and lists the conversation, and the next message goes to the
// plugin once under the same session id.
func TestStartAssistantPluginReconnectResend(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	p := plugin{id: "acme", caps: map[string]bool{"start": true, "send": true, "assistant": true}}
	p.answer = func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{
				"session_id": "session-a1", "cwd": startAssistantDir(), "status": proto.StatusIdle,
			}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	_ = n.connect(p)
	first := n.call("assistant.send", map[string]any{
		"launcher": "acme", "cwd": startAssistantDir(), "text": "hello", "client_msg_id": "m-1",
	})
	if first.code != "" {
		t.Fatalf("first plugin start: %+v", first)
	}
	n.restart(func(map[string]any) {})
	n.configure()
	back := n.connect(p)
	back.list("session-a1")
	again := n.call("session.send", map[string]any{
		"session_id": "session-a1", "text": "again", "client_msg_id": "m-2",
	})
	if again.code != "" || again.message != "" {
		t.Fatalf("resend after restart: %+v", again)
	}
	sends := back.asked("session.send")
	if len(sends) != 1 {
		t.Fatalf("plugin received %d sends after reconnect: %v", len(sends), sends)
	}
	var params struct {
		SessionID string `json:"session_id"`
		Text      string `json:"text"`
	}
	if err := json.Unmarshal([]byte(sends[0]), &params); err != nil {
		t.Fatal(err)
	}
	if params.SessionID != "session-a1" || params.Text != "again" {
		t.Errorf("reconnect send %+v, want session-a1/again", params)
	}
}

// Cursor ACP is a resident-only runtime carrier: its empty start is a session.start with no message, and
// the accepted session id and mode come back in the reply.
func TestStartAssistantCursorEmpty(t *testing.T) {
	drivers := &agentexec.Registry{}
	if err := agentexec.RegisterBuiltins(drivers); err != nil {
		t.Fatal(err)
	}
	n := startNode(t, drivers)
	n.configure()
	p := takes("cursor-acp", nil)
	p.caps["start"] = true
	p.answer = func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{
				"session_id": "cursor-1", "cwd": startAssistantDir(),
				"status": proto.StatusIdle, "permission_mode": proto.ModePlan,
			}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	acp := n.connect(p)
	got := n.call("assistant.send", map[string]any{
		"launcher": "cursor", "cwd": startAssistantDir(),
		"permission_mode": proto.ModePlan, "permission_mode_explicit": true,
	})
	out := startAssistantReplyOf(t, got)
	if out.SessionID != "cursor-1" || out.PermissionMode != proto.ModePlan {
		t.Errorf("reply %+v, want cursor-1/plan", out)
	}
	starts := acp.asked("session.start")
	if len(starts) != 1 {
		t.Fatalf("session.start asked %d times: %v", len(starts), starts)
	}
	var startParams struct {
		BindSelf       bool   `json:"assistant_bind_self"`
		Cwd            string `json:"cwd"`
		PermissionMode string `json:"permission_mode"`
	}
	if err := json.Unmarshal([]byte(starts[0]), &startParams); err != nil {
		t.Fatal(err)
	}
	if !startParams.BindSelf || startParams.Cwd != startAssistantDir() || startParams.PermissionMode != proto.ModePlan {
		t.Errorf("cursor start params %+v", startParams)
	}
	if sends := acp.asked("session.send"); len(sends) != 0 {
		t.Errorf("cursor empty start sent %d messages: %v", len(sends), sends)
	}
}

// The origin is persisted before the agent process is allowed to print its init line, so the first request
// the agent makes is already classified as this conversation. The gated fake holds at the launch boundary;
// the test releases it only after the origin-bearing state.put event has reached the manager.
func TestStartAssistantOriginPersistedBeforeProcessReady(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeGatedScript)
	dir := startAssistantDir()
	reply := make(chan reply, 1)
	go func() {
		reply <- n.call("assistant.send", map[string]any{
			"launcher": "claude", "cwd": dir, "text": "",
			"origin": "inbox", "origin_known": true,
			"permission_mode": proto.ModePlan, "permission_mode_explicit": true,
		})
	}()
	launched := filepath.Join(os.Getenv("HOME"), "start-launched")
	n.until("the process launched", func() bool { _, err := os.Stat(launched); return err == nil })
	var id string
	n.until("the origin state is persisted", func() bool {
		for _, raw := range n.events("state.put") {
			var one struct {
				SessionID string `json:"session_id"`
				State     struct {
					Origin string `json:"origin"`
				} `json:"state"`
			}
			if json.Unmarshal([]byte(raw), &one) == nil && one.State.Origin == "inbox" {
				id = one.SessionID
				return true
			}
		}
		return false
	})
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "start-released"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := <-reply
	out := startAssistantReplyOf(t, got)
	if id == "" || out.SessionID != id {
		t.Errorf("reply id %q does not match the pre-start origin record %q", out.SessionID, id)
	}
}

// A missing launcher fails with the stable code and the shell's command-not-found text, publishes no session
// row, leaves no runner socket/metadata behind, and the record does not come back after a node restart. The
// current implementation still leaves the per-run .ended/.gate marker files and the generated launcher
// settings file; those leftovers are asserted as current behavior. The PATH deliberately contains bash but
// no zsh (the CI image): the shell text then uses bash's format, and both zsh and bash formats are accepted.
func TestStartAssistantMissingCommandCleansUp(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	startBashOnlyPATH(t) // no fake claude is installed: the launcher probe must report it missing
	dir := startAssistantDir()
	got := n.call("assistant.send", map[string]any{
		"launcher": "claude", "cwd": dir, "text": "hi", "client_msg_id": "m-1",
		"origin": "inbox", "origin_known": true,
	})
	msg := got.message
	if got.code != "claude_missing" ||
		!strings.HasPrefix(msg, "claude 没有启动起来") ||
		!(strings.Contains(msg, "command not found: claude") || strings.Contains(msg, "claude: command not found")) ||
		got.data != `{"delivered":"none","launcher":"claude"}` {
		t.Fatalf("missing command reply: %+v", got)
	}
	if total := startListCount(t, n); total != 0 {
		t.Errorf("failed start left %d session rows", total)
	}
	n.untilRunnersCleared()
	settings, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".persona", "launcher-settings", "assistant-compact-*.json"))
	if len(settings) != 1 {
		t.Errorf("launcher-settings files after failure = %v, want exactly the one generated for the start", settings)
	}
	n.restart(func(map[string]any) {})
	n.configure()
	if total := startListCount(t, n); total != 0 {
		t.Errorf("failed start record resurrected after restart: total %d", total)
	}
}

// An agent that exits during initialization carries its stderr reason in the error text; the reply has no
// error code (current behavior), no session row is published, and no runner metadata remains.
func TestStartAssistantInitRejectedCleansUp(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeBadInitScript)
	dir := startAssistantDir()
	got := n.call("assistant.send", map[string]any{
		"launcher": "claude", "cwd": dir, "text": "hi", "client_msg_id": "m-1",
		"origin": "inbox", "origin_known": true,
	})
	if got.code != "" || !strings.HasPrefix(got.message, "claude 没有启动起来") ||
		!strings.Contains(got.message, "Error: something refused init") || got.data != "" {
		t.Fatalf("init rejection reply: %+v", got)
	}
	if total := startListCount(t, n); total != 0 {
		t.Errorf("failed init left %d session rows", total)
	}
	n.untilRunnersCleared()
}

// untilRunnersCleared waits until a failed start's runner has removed its socket, metadata and events, which it does
// after the node has answered. Its .ended and .gate markers stay until a later reclaim.
func (n *testNode) untilRunnersCleared() {
	n.t.Helper()
	n.until("the failed start's runner cleared its files", func() bool {
		left, _ := filepath.Glob(filepath.Join(n.runners(), "*"))
		for _, name := range left {
			if ext := filepath.Ext(name); ext != ".ended" && ext != ".gate" {
				return false
			}
		}
		return len(left) > 0
	})
}
