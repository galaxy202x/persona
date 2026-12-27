//go:build !windows

package openingfreezetest_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestMain(tests *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		if err := noderunner.Command(context.Background(), os.Args[2:], "fixture"); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) > 2 && os.Args[1] == "mcp-list" {
		os.Exit(listToolsOverMCP(os.Args[2]))
	}
	if len(os.Args) > 2 && os.Args[1] == "relay" {
		os.Exit(relay(os.Args[2:]))
	}
	os.Exit(tests.Run())
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", desc)
		case <-t.Context().Done():
			t.Fatalf("context cancelled waiting for %s: %v", desc, t.Context().Err())
		case <-ticker.C:
			if cond() {
				return
			}
		}
	}
}

// hubStore simulates the hub's Postgres node_sessions table across node restarts.
type hubStore struct {
	mu          sync.Mutex
	states      map[string]json.RawMessage
	modelReply  map[string]any
	modelGate   <-chan struct{}
	contextText string
	tools       []proto.Tool // the manager's catalog; none answers an empty, unfolded one
	probesFail  bool         // a catalog check (catalog_only) gets an error
	failed      int          // the checks that did
}

func newHubStore() *hubStore {
	return &hubStore{
		states:      map[string]json.RawMessage{},
		contextText: "snapshot",
	}
}

func (h *hubStore) setState(id string, raw json.RawMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.states[id] = asJSONB(raw)
}

func (h *hubStore) getState(id string) json.RawMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append(json.RawMessage(nil), h.states[id]...)
}

func (h *hubStore) setModelReply(m map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.modelReply = m
}

type nodeHarness struct {
	t      *testing.T
	store  *hubStore
	cfg    node.LocalConfig
	peer   *rpc.Peer
	conn   net.Conn
	remote net.Conn
	cancel context.CancelFunc
	done   chan struct{}
	closed bool
}

func startNodeHarness(t *testing.T, store *hubStore, withRuntimeHost bool, configure map[string]any) *nodeHarness {
	t.Helper()
	n, err := node.New("fixture")
	if err != nil {
		t.Fatal(err)
	}
	cfg := node.DefaultLocalConfig()
	conn, remote := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	nodeDone, hubDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(nodeDone)
		if withRuntimeHost {
			_ = node.ServeStandalone(ctx, n, cfg, conn, conn)
		} else {
			_ = n.Serve(ctx, conn, conn, nil)
		}
	}()
	peer := rpc.New("hub", remote)
	peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		store.mu.Lock()
		defer store.mu.Unlock()
		switch method {
		case "state.load":
			cp := make(map[string]json.RawMessage, len(store.states))
			for k, v := range store.states {
				cp[k] = append(json.RawMessage(nil), v...)
			}
			return map[string]any{"sessions": cp}, nil
		case "assistant.context":
			return map[string]any{"text": store.contextText}, nil
		case "assistant.model":
			gate := store.modelGate
			reply := store.modelReply
			store.mu.Unlock()
			if gate != nil {
				select {
				case <-gate:
				case <-ctx.Done():
					store.mu.Lock()
					return nil, ctx.Err()
				}
			}
			store.mu.Lock()
			if reply != nil {
				return reply, nil
			}
			return nil, fmt.Errorf("unknown method %s", method)
		case "mcp.tools":
			return store.discoveryLocked(params)
		default:
			return map[string]any{}, nil
		}
	}
	peer.OnEvent = func(event string, params json.RawMessage) {
		if event != "state.put" {
			return
		}
		var payload struct {
			SessionID string          `json:"session_id"`
			State     json.RawMessage `json:"state"`
		}
		if json.Unmarshal(params, &payload) == nil && payload.SessionID != "" && len(payload.State) > 0 {
			store.setState(payload.SessionID, payload.State)
		}
	}
	go func() {
		defer close(hubDone)
		_ = peer.Serve(ctx, remote)
	}()

	h := &nodeHarness{
		t:      t,
		store:  store,
		cfg:    cfg,
		peer:   peer,
		conn:   conn,
		remote: remote,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go func() {
		<-nodeDone
		<-hubDone
		close(h.done)
	}()
	t.Cleanup(h.stop)

	waitUntil(t, 5*time.Second, "node.info ready", func() bool {
		return h.call("node.info", struct{}{}, nil) == nil
	})
	cfgParams := map[string]any{
		"machine_id":        "box",
		"manager_id":        "assistant",
		"herdr_autostart":   false,
		"herdr_autoinstall": false,
		"codex":             map[string]any{"discovery": false},
	}
	for k, v := range configure {
		cfgParams[k] = v
	}
	if err := h.call("node.configure", cfgParams, nil); err != nil {
		t.Fatalf("node.configure: %v", err)
	}
	if err := h.call("engine.use", map[string]any{"hosts": []string{}, "default": ""}, nil); err != nil {
		t.Fatalf("engine.use: %v", err)
	}
	return h
}

func (h *nodeHarness) stop() {
	if h.closed {
		return
	}
	h.closed = true
	h.cancel()
	_ = h.remote.Close()
	_ = h.conn.Close()
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		h.t.Error("nodeHarness did not stop")
	}
}

func (h *nodeHarness) call(method string, params, out any) error {
	ctx, cancel := context.WithTimeout(h.t.Context(), 30*time.Second)
	defer cancel()
	return h.peer.Call(ctx, method, params, out)
}

func (h *nodeHarness) mustCall(method string, params, out any) {
	h.t.Helper()
	if err := h.call(method, params, out); err != nil {
		h.t.Fatalf("%s: %v", method, err)
	}
}

func (h *nodeHarness) waitIdle(id string) {
	h.t.Helper()
	waitUntil(h.t, 15*time.Second, "session "+id+" idle", func() bool {
		var reply struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := h.call("sessions.list", struct{}{}, &reply); err != nil {
			return false
		}
		for _, s := range reply.Sessions {
			if s.SessionID == id {
				return (s.Status == proto.StatusIdle || s.Status == proto.StatusDone) && !s.Compaction.Running()
			}
		}
		return false
	})
}

// mustSendSettled sends an assistant message and retries with a bounded deadline ONLY on the
// explicit transient busy/compacting refusals (CodeConversationBusy / CodeConversationCompacting).
// After a turn or compaction reports idle via sessions.list, a black-box RPC client cannot observe
// the internal p.reading atomic held until the Codex/Claude notification handler returns or the
// final compaction-settlement lock release; in production the Hub queues and retries both codes.
// Any other error fails immediately.
func (h *nodeHarness) mustSendSettled(params map[string]any, out any) {
	h.t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := h.call("assistant.send", params, out)
		if err == nil {
			return
		}
		var re *rpc.Error
		if !errors.As(err, &re) || (re.Code != assistantwire.CodeConversationBusy && re.Code != assistantwire.CodeConversationCompacting) {
			h.t.Fatalf("assistant.send: %v", err)
		}
		select {
		case <-deadline.C:
			h.t.Fatalf("assistant.send still refused with %q after settle window: %v", re.Code, err)
		case <-h.t.Context().Done():
			h.t.Fatalf("assistant.send cancelled while waiting to settle (%s): %v", re.Code, h.t.Context().Err())
		case <-ticker.C:
		}
	}
}

func setupIsolatedEnv(t *testing.T, home string) {
	t.Helper()
	for k, v := range map[string]string{
		"HOME":                      home,
		"ZDOTDIR":                   home,
		"SHELL":                     "/bin/sh",
		"XDG_CONFIG_HOME":           filepath.Join(home, ".config"),
		"XDG_DATA_HOME":             filepath.Join(home, ".local", "share"),
		"XDG_CACHE_HOME":            filepath.Join(home, ".cache"),
		"PERSONA_HOME":              filepath.Join(home, ".persona"),
		"PERSONA_AGENT":             "",
		"PERSONA_ASSISTANT":         "",
		"PERSONA_CURSOR_HOME":       "",
		"PERSONA_CONFIG":            "",
		"PERSONA_SKILLS_DIR":        filepath.Join(home, "skills"),
		"PERSONA_PLUGIN_SKILLS_DIR": filepath.Join(home, "plugin-skills"),
		"HERDR_SOCKET_PATH":         filepath.Join(home, "herdr.sock"),
		"HERDR_SESSION":             "",
		"CLAUDE_CONFIG_DIR":         "",
		"CODEX_HOME":                filepath.Join(home, ".codex"),
		"PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES": "1",
		"PERSONA_AGENT_SANDBOX":                   "off",
	} {
		t.Setenv(k, v)
		if strings.HasPrefix(k, "PERSONA_") {
			_, legacy := compat.EnvNames(k)
			t.Setenv(legacy, v)
		}
	}
}

func assertSharedStubOnly(t *testing.T, cwd string) {
	t.Helper()
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		b, err := os.ReadFile(filepath.Join(cwd, name))
		if err != nil {
			t.Fatalf("read shared %s: %v", name, err)
		}
		if string(b) != nodeassistant.SharedAssistantStub {
			t.Fatalf("shared %s = %q, want constant stub %q", name, string(b), nodeassistant.SharedAssistantStub)
		}
	}
	for _, sub := range []string{".claude/rules", ".agents/rules"} {
		matches, _ := filepath.Glob(filepath.Join(cwd, sub, "persona-assistant-*.md"))
		if len(matches) != 0 {
			t.Fatalf("unexpected Persona-generated rule files in %s: %v", sub, matches)
		}
	}
}

// fakeClaude records its system prompt and pid, lists the tools through the node like a real one when MCP_LIST names
// this test binary, and compacts when asked.
const fakeClaude = `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "--version" ] || [ "$arg" = "-v" ]; then
    printf '2.1.0 (Claude Code)\n'
    exit 0
  fi
done
sid=""
sys=""
sysfile=""
prev=""
for arg in "$@"; do
  case "$prev" in
    --session-id|--resume) sid="$arg"; prev="" ;;
    --append-system-prompt) sys="$arg"; prev="" ;;
    --append-system-prompt-file) sysfile="$arg"; prev="" ;;
    *)
      case "$arg" in
        --session-id|--resume|--append-system-prompt|--append-system-prompt-file) prev="$arg" ;;
      esac ;;
  esac
done
if [ -z "$sid" ]; then
  exit 0
fi
seq=$(date +%s%N)-$$
printf '%s\t%s\n' "$sid" "$$" > "$CAPTURE_DIR/$seq.meta"
if [ -n "$sysfile" ] && [ -f "$sysfile" ]; then
  cp "$sysfile" "$CAPTURE_DIR/$seq.sys"
else
  printf '%s' "$sys" > "$CAPTURE_DIR/$seq.sys"
fi
printf '{"type":"system","subtype":"init","session_id":"%s","model":"claude-test"}\n' "$sid"
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$req_id"
      ;;
    *'/compact'*|*'TRIGGER_COMPACT'*)
      [ -n "$MCP_LIST" ] && [ -z "$listed" ] && listed=1 && PERSONA_ASSISTANT=1 PERSONA_SESSION_ID="$sid" "$MCP_LIST" mcp-list "$CAPTURE_DIR/$sid.tools"
      printf '{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual","post_tokens":500}}\n'
      printf '{"type":"result","subtype":"success","session_id":"%s","result":"compacted"}\n' "$sid"
      ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CAPTURE_DIR/$sid.said"
      [ -n "$MCP_LIST" ] && [ -z "$listed" ] && listed=1 && PERSONA_ASSISTANT=1 PERSONA_SESSION_ID="$sid" "$MCP_LIST" mcp-list "$CAPTURE_DIR/$sid.tools"
      printf '{"type":"result","subtype":"success","session_id":"%s","result":"ok"}\n' "$sid"
      ;;
  esac
done
`

// claudeCapture represents one fake claude process spawn's exact system prompt bytes and PID.
type claudeCapture struct {
	SessionID string
	PID       int
	System    string
}

func readClaudeCaptures(t *testing.T, captureDir string) []claudeCapture {
	t.Helper()
	entries, err := os.ReadDir(captureDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []claudeCapture
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".meta") {
			continue
		}
		meta, err := os.ReadFile(filepath.Join(captureDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.SplitN(strings.TrimSpace(string(meta)), "\t", 2)
		if len(parts) != 2 {
			t.Fatalf("bad meta %q", string(meta))
		}
		pid, _ := strconv.Atoi(parts[1])
		sysBytes, err := os.ReadFile(filepath.Join(captureDir, strings.TrimSuffix(e.Name(), ".meta")+".sys"))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, claudeCapture{SessionID: parts[0], PID: pid, System: string(sysBytes)})
	}
	return out
}

func capturesForSession(all []claudeCapture, sid string) []claudeCapture {
	var out []claudeCapture
	for _, c := range all {
		if c.SessionID == sid {
			out = append(out, c)
		}
	}
	return out
}

// TestClaudeOpeningFrozenAcrossChangesAndRestarts verifies end-to-end through the real Node RPC
// boundary that Claude's opening instructions stay byte-for-byte identical across prompt updates,
// device add/remove, connector sign-in changes, tone card and direction-note edits, first
// supervision, process eviction, and a full Node restart — and refresh only after compaction.
func TestClaudeOpeningFrozenAcrossChangesAndRestarts(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "of-claude-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	setupIsolatedEnv(t, home)

	binDir := filepath.Join(home, "bin")
	captureDir := filepath.Join(home, "captures")
	cwd := identity.AssistantDir(home)
	for _, d := range []string{binDir, captureDir, cwd} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	t.Setenv("CAPTURE_DIR", captureDir)

	// Fake claude records exact --append-system-prompt / --append-system-prompt-file bytes and PID,
	// handles stream-json input/output, and emits compact_boundary when asked to compact.
	fakeexe.Write(t, filepath.Join(binDir, "claude"), fakeClaude)

	store := newHubStore()
	h := startNodeHarness(t, store, false, map[string]any{"codex": map[string]any{"discovery": false, "homes": []string{home}}})

	promptV1 := "# Assistant Prompt v1\nDevices: laptop-alpha\nConnector-Calendar: signed-out\nPhone-Tools: none\n"
	promptV2 := "# Assistant Prompt v2\nDevices: laptop-beta, phone-gamma\nConnector-Calendar: signed-in\nPhone-Tools: sms,contacts\n"
	safetyV1 := "FIXED_SIDE_SAFETY_V1\nDirection notes v1: keep concise."
	safetyV2 := "REVISED_SUPERVISION_V2\nDirection notes v2: verbose audit."
	styleV1 := "TONE_CARD_V1: warm"
	styleV2 := "TONE_CARD_V2: crisp"

	h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": promptV1}, nil)
	assertSharedStubOnly(t, cwd)

	// 1. Create conversation A with v1 prompt + side safety + tone card v1.
	var startA struct {
		SessionID string `json:"session_id"`
	}
	h.mustCall("assistant.send", map[string]any{
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "hello v1",
		"supervision_instructions": safetyV1,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV1,
	}, &startA)
	if startA.SessionID == "" {
		t.Fatal("empty session_id for conversation A")
	}
	h.waitIdle(startA.SessionID)

	// Capture expected bytes directly from the real Claude spawn (independent oracle).
	capsA := capturesForSession(readClaudeCaptures(t, captureDir), startA.SessionID)
	if len(capsA) != 1 {
		t.Fatalf("expected 1 creation spawn for A, got %d", len(capsA))
	}
	wantA := capsA[0].System
	firstPID := capsA[0].PID
	if !strings.Contains(wantA, promptV1) || !strings.Contains(wantA, safetyV1) || !strings.Contains(wantA, styleV1) {
		t.Fatalf("creation system prompt missing expected v1 components: %q", wantA)
	}

	// 2. Mutate EVERYTHING: prompt v2 (devices added/removed, connector login changed, phone tools),
	// supervision/first-supervision change, tone card v2.
	h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": promptV2}, nil)
	assertSharedStubOnly(t, cwd)

	h.mustCall("assistant.send", map[string]any{
		"session_id":               startA.SessionID,
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "follow up after env change",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleLeader),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(startA.SessionID)

	// No instruction-change restart: still the exact same single spawn and PID!
	capsA = capturesForSession(readClaudeCaptures(t, captureDir), startA.SessionID)
	if len(capsA) != 1 || capsA[0].PID != firstPID {
		t.Fatalf("frozen conversation restarted on env/instruction change: spawns=%d", len(capsA))
	}

	// 3. Evict / stop process and perform a FULL Node restart (reloading state from hubStore).
	h.mustCall("session.close", map[string]any{"session_id": startA.SessionID}, nil)
	h.stop()

	// Verify persisted hub state carries opening_freeze.
	waitUntil(t, 3*time.Second, "hub state has opening_freeze", func() bool {
		return strings.Contains(string(store.getState(startA.SessionID)), `"opening_freeze"`)
	})

	h = startNodeHarness(t, store, false, map[string]any{"codex": map[string]any{"discovery": false, "homes": []string{home}}})
	// Even with v2 prepared on disk and v2 supervision/style sent by hub, resumed A MUST restore wantA byte-for-byte!
	h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": promptV2}, nil)
	h.mustCall("assistant.send", map[string]any{
		"session_id":               startA.SessionID,
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "after full node restart",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleLeader),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(startA.SessionID)

	capsA = capturesForSession(readClaudeCaptures(t, captureDir), startA.SessionID)
	if len(capsA) != 2 {
		t.Fatalf("expected 2nd spawn after eviction+restart, got %d", len(capsA))
	}
	if capsA[1].System != wantA {
		t.Fatalf("Claude opening drifted after changes + node restart:\ngot:  %q\nwant: %q", capsA[1].System, wantA)
	}

	// 4. A brand-new conversation B gets the current v2 version immediately.
	var startB struct {
		SessionID string `json:"session_id"`
	}
	h.mustCall("assistant.send", map[string]any{
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "hello new conv B",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV2,
	}, &startB)
	h.waitIdle(startB.SessionID)
	capsB := capturesForSession(readClaudeCaptures(t, captureDir), startB.SessionID)
	if len(capsB) != 1 || !strings.Contains(capsB[0].System, promptV2) || !strings.Contains(capsB[0].System, safetyV2) || !strings.Contains(capsB[0].System, styleV2) {
		t.Fatalf("new conversation B did not receive v2 opening: %+v", capsB)
	}
	wantV2 := capsB[0].System
	if wantV2 == wantA {
		t.Fatal("v2 opening unexpectedly equals v1 opening")
	}

	// 5. Trigger context compaction on A; after compaction completes, the next send replaces A's frozen opening with v2.
	h.mustCall("assistant.send", map[string]any{
		"session_id":               startA.SessionID,
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "TRIGGER_COMPACT",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(startA.SessionID)
	waitUntil(t, 5*time.Second, "needs_refresh persisted after compaction", func() bool {
		return strings.Contains(string(store.getState(startA.SessionID)), `"needs_refresh":true`)
	})
	h.waitIdle(startA.SessionID)

	h.mustSendSettled(map[string]any{
		"session_id":               startA.SessionID,
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "after compaction adopt v2",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(startA.SessionID)
	capsA = capturesForSession(readClaudeCaptures(t, captureDir), startA.SessionID)
	if len(capsA) < 3 {
		t.Fatalf("expected respawn after compaction refresh, got %d spawns", len(capsA))
	}
	if capsA[len(capsA)-1].System != wantV2 {
		t.Fatalf("post-compaction Claude opening mismatch:\ngot:  %q\nwant: %q", capsA[len(capsA)-1].System, wantV2)
	}

	// 6. Guest and visitor isolation: receive ZERO owner fixed instructions, supervision, or tone card,
	// and never persist opening_freeze.
	guestDir := filepath.Join(home, "guest-room")
	if err := os.MkdirAll(guestDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, iso := range []struct {
		name   string
		params map[string]any
	}{
		{
			name: "guest",
			params: map[string]any{
				"cwd":                      guestDir,
				"launcher":                 "claude",
				"text":                     "guest hi",
				"guest":                    map[string]any{"tools": []string{"web_search"}},
				"supervision_instructions": safetyV2,
				"style_instructions":       styleV2,
			},
		},
		{
			name: "visitor",
			params: map[string]any{
				"cwd":                      cwd,
				"launcher":                 "claude",
				"text":                     "visitor hi",
				"visitor":                  true,
				"supervision_instructions": safetyV2,
				"style_instructions":       styleV2,
			},
		},
	} {
		var res struct {
			SessionID string `json:"session_id"`
		}
		h.mustCall("assistant.send", iso.params, &res)
		h.waitIdle(res.SessionID)
		caps := capturesForSession(readClaudeCaptures(t, captureDir), res.SessionID)
		if len(caps) != 1 {
			t.Fatalf("%s spawns = %d, want 1", iso.name, len(caps))
		}
		if strings.Contains(caps[0].System, promptV2) || strings.Contains(caps[0].System, safetyV2) || strings.Contains(caps[0].System, styleV2) {
			t.Fatalf("%s leaked owner opening content: %q", iso.name, caps[0].System)
		}
		if strings.Contains(string(store.getState(res.SessionID)), `"opening_freeze"`) {
			t.Fatalf("%s persisted opening_freeze: %s", iso.name, store.getState(res.SessionID))
		}
	}

	// 7. Legacy conversation (no opening_freeze in hub state): works before compaction and adopts record on first compaction.
	const legacyID = "11111111-2222-4333-8444-555555555599"
	store.setState(legacyID, json.RawMessage(`{"launcher":"claude","cwd":`+strconv.Quote(cwd)+`,"origin_known":true,"started_at":"2026-12-01T00:00:00Z"}`))
	h.stop()
	h = startNodeHarness(t, store, false, map[string]any{"codex": map[string]any{"discovery": false, "homes": []string{home}}})
	h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": promptV2}, nil)
	h.mustCall("assistant.send", map[string]any{
		"session_id":               legacyID,
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "legacy pre-compaction",
		"supervision_instructions": safetyV1,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV1,
	}, nil)
	h.waitIdle(legacyID)
	if strings.Contains(string(store.getState(legacyID)), `"opening_freeze"`) {
		t.Fatalf("legacy session unexpectedly created opening_freeze before compaction: %s", store.getState(legacyID))
	}
	// Compact legacy session -> adopts record on next send, then stays frozen across promptV3.
	h.mustCall("assistant.send", map[string]any{
		"session_id":               legacyID,
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "TRIGGER_COMPACT",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(legacyID)
	waitUntil(t, 5*time.Second, "legacy session marked needs_refresh", func() bool {
		return strings.Contains(string(store.getState(legacyID)), `"needs_refresh":true`)
	})
	h.waitIdle(legacyID)
	h.mustSendSettled(map[string]any{
		"session_id":               legacyID,
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "legacy adopts v2",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(legacyID)
	capsLeg := capturesForSession(readClaudeCaptures(t, captureDir), legacyID)
	adopted := capsLeg[len(capsLeg)-1].System

	promptV3 := "# Assistant Prompt v3\nDevices: laptop-omega\n"
	h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": promptV3}, nil)
	h.mustCall("session.close", map[string]any{"session_id": legacyID}, nil)
	h.mustCall("assistant.send", map[string]any{
		"session_id":               legacyID,
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "legacy stays frozen on v2",
		"supervision_instructions": "POLICY_V3",
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       "STYLE_V3",
	}, nil)
	h.waitIdle(legacyID)
	capsLeg = capturesForSession(readClaudeCaptures(t, captureDir), legacyID)
	if got := capsLeg[len(capsLeg)-1].System; got != adopted {
		t.Fatalf("legacy session failed to stay frozen after adopting post-compaction record:\ngot:  %q\nwant: %q", got, adopted)
	}
}

const codexRawThreadA = "019a0000-3000-7000-8000-444444444401"
const codexRawThreadB = "019a0000-3000-7000-8000-444444444402"

// TestFakeCodexOpeningServer is invoked as a subprocess by TestCodexOpeningFrozenAcrossChangesAndRestarts.
func TestFakeCodexOpeningServer(t *testing.T) {
	if os.Getenv("PERSONA_FAKE_CODEX_OPENING") == "" {
		return
	}
	traceDir := os.Getenv("PERSONA_FAKE_CODEX_TRACE")
	codexHome := os.Getenv("CODEX_HOME")
	rawThread := codexRawThreadA
	if b, err := os.ReadFile(filepath.Join(traceDir, "next-thread")); err == nil && strings.TrimSpace(string(b)) != "" {
		rawThread = strings.TrimSpace(string(b))
	}

	listed := false
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	for sc.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil || len(m.ID) == 0 || m.Method == "" {
			continue
		}
		var result any = map[string]any{}
		switch m.Method {
		case "initialize":
			result = map[string]any{"codexHome": codexHome}
		case "thread/start", "thread/resume":
			var p struct {
				ThreadID              string `json:"threadId"`
				Cwd                   string `json:"cwd"`
				DeveloperInstructions string `json:"developerInstructions"`
			}
			_ = json.Unmarshal(m.Params, &p)
			threadID := rawThread
			if m.Method == "thread/resume" && p.ThreadID != "" {
				threadID = p.ThreadID
			}
			rec, _ := json.Marshal(map[string]any{
				"method":                m.Method,
				"pid":                   os.Getpid(),
				"thread_id":             threadID,
				"developerInstructions": p.DeveloperInstructions,
			})
			if f, err := os.OpenFile(filepath.Join(traceDir, "dev-instructions.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
				_, _ = f.Write(append(rec, '\n'))
				_ = f.Close()
			}
			rollout := filepath.Join(codexHome, "sessions", "2026", "12", "26", "rollout-2026-12-26T00-00-00-"+threadID+".jsonl")
			if m.Method == "thread/start" {
				_ = os.MkdirAll(filepath.Dir(rollout), 0o700)
				hdr, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": threadID, "cwd": p.Cwd}})
				_ = os.WriteFile(rollout, append(hdr, '\n'), 0o600)
			}
			result = map[string]any{"thread": map[string]any{"id": threadID, "path": rollout}}
		case "turn/start":
			if !listed && os.Getenv("MCP_LIST") != "" {
				listed = true
				list := exec.Command(os.Getenv("MCP_LIST"), "mcp-list", filepath.Join(traceDir, "tools"))
				list.Env = append(os.Environ(), "PERSONA_ASSISTANT=1", "PERSONA_SESSION_ID="+rawThread)
				_ = list.Run()
			}
			result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
		case "mcpServerStatus/list":
			result = map[string]any{"data": []any{map[string]any{"name": "persona", "tools": map[string]any{"kb_search": 1}}}}
		case "thread/backgroundTerminals/list":
			result = map[string]any{"data": []any{}}
		}
		reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
		fmt.Println(string(reply))
		if m.Method == "turn/start" {
			var p struct {
				ThreadID string `json:"threadId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			tid := p.ThreadID
			if tid == "" {
				tid = rawThread
			}
			if strings.Contains(string(m.Params), "TRIGGER_COMPACT") {
				cmpNotif, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"method":  "thread/compacted",
					"params":  map[string]any{"threadId": tid},
				})
				fmt.Println(string(cmpNotif))
			}
			done, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"method":  "turn/completed",
				"params":  map[string]any{"threadId": tid, "turn": map[string]any{"id": "turn-1", "status": "completed"}},
			})
			fmt.Println(string(done))
		}
	}
	os.Exit(0)
}

type codexDevCapture struct {
	Method                string `json:"method"`
	PID                   int    `json:"pid"`
	ThreadID              string `json:"thread_id"`
	DeveloperInstructions string `json:"developerInstructions"`
}

func readCodexDevCaptures(t *testing.T, traceDir string) []codexDevCapture {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(traceDir, "dev-instructions.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []codexDevCapture
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var rec codexDevCapture
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal codex capture %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

// TestCodexOpeningFrozenAcrossChangesAndRestarts verifies byte-for-byte stability of Codex
// developerInstructions across prompt/device/connector updates, first supervision, tone card
// changes, process eviction, and full Node restart, updating only after compaction.
func TestCodexOpeningFrozenAcrossChangesAndRestarts(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "of-codex-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	setupIsolatedEnv(t, home)

	binDir := filepath.Join(home, "bin")
	traceDir := filepath.Join(home, "trace")
	cwd := identity.AssistantDir(home)
	codexHome := filepath.Join(home, ".codex")
	for _, d := range []string{binDir, traceDir, cwd, codexHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	t.Setenv("PERSONA_FAKE_CODEX_OPENING", "1")
	t.Setenv("PERSONA_FAKE_CODEX_TRACE", traceDir)
	t.Setenv("PERSONA_FAKE_CODEX_ADDRESS", filepath.Join(home, "codex-addr"))
	t.Setenv("PERSONA_FAKE_CODEX_COMPLETE", "1")
	t.Setenv("PERSONA_FAKE_CODEX_LAZY", "1")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec '" + strings.ReplaceAll(exe, "'", "'\\''") + "' -test.run='^TestFakeCodexOpeningServer$'\n"
	fakeexe.Write(t, filepath.Join(binDir, "codex"), script)

	store := newHubStore()
	h := startNodeHarness(t, store, false, map[string]any{"codex": map[string]any{"discovery": false, "homes": []string{home}}})

	promptV1 := "# Codex Prompt v1\nDevices: studio-mac\nConnector-Mail: signed-out\n"
	promptV2 := "# Codex Prompt v2\nDevices: studio-mac, linux-box\nConnector-Mail: signed-in\n"
	safetyV1 := "CODEX_SIDE_SAFETY_V1"
	safetyV2 := "CODEX_SUPERVISION_V2"
	styleV1 := "CODEX_STYLE_V1"
	styleV2 := "CODEX_STYLE_V2"

	h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": promptV1}, nil)
	assertSharedStubOnly(t, cwd)

	// 1. Start Codex conversation A.
	var startA struct {
		SessionID string `json:"session_id"`
	}
	h.mustCall("assistant.send", map[string]any{
		"cwd":                      cwd,
		"launcher":                 "codex",
		"text":                     "codex hello v1",
		"supervision_instructions": safetyV1,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV1,
	}, &startA)
	if startA.SessionID == "" {
		t.Fatal("empty Codex session_id")
	}
	h.waitIdle(startA.SessionID)

	// Persist rollout file so resume across eviction/restart finds the thread.
	rolloutA := filepath.Join(codexHome, "sessions", "2026", "12", "26", "rollout-2026-12-26T00-00-00-"+codexRawThreadA+".jsonl")
	if err := os.MkdirAll(filepath.Dir(rolloutA), 0o700); err != nil {
		t.Fatal(err)
	}
	headerA, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": codexRawThreadA, "cwd": cwd}})
	if err := os.WriteFile(rolloutA, append(headerA, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_FAKE_CODEX_LOOKUP_HOME", "1")

	caps := readCodexDevCaptures(t, traceDir)
	if len(caps) != 1 || caps[0].Method != "thread/start" {
		t.Fatalf("expected 1 thread/start capture, got %+v", caps)
	}
	wantA := caps[0].DeveloperInstructions
	firstPID := caps[0].PID
	if !strings.Contains(wantA, promptV1) || !strings.Contains(wantA, safetyV1) || !strings.Contains(wantA, styleV1) {
		t.Fatalf("Codex creation developerInstructions missing v1 parts: %q", wantA)
	}

	// 2. Change prepared instructions, devices, connector, supervision role, and tone card -> NO restart.
	h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": promptV2}, nil)
	assertSharedStubOnly(t, cwd)
	h.mustCall("assistant.send", map[string]any{
		"session_id":               startA.SessionID,
		"cwd":                      cwd,
		"launcher":                 "codex",
		"text":                     "codex follow up",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleLeader),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(startA.SessionID)
	caps = readCodexDevCaptures(t, traceDir)
	if len(caps) != 1 || caps[0].PID != firstPID {
		t.Fatalf("Codex restarted on env/instruction change: %+v", caps)
	}

	// 3. Evict process + full Node restart -> thread/resume MUST receive exact wantA bytes.
	h.mustCall("session.close", map[string]any{"session_id": startA.SessionID}, nil)
	h.stop()

	h = startNodeHarness(t, store, false, map[string]any{"codex": map[string]any{"discovery": false, "homes": []string{home}}})
	h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": promptV2}, nil)
	h.mustCall("assistant.send", map[string]any{
		"session_id":               startA.SessionID,
		"cwd":                      cwd,
		"launcher":                 "codex",
		"text":                     "codex after node restart",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleLeader),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(startA.SessionID)
	caps = readCodexDevCaptures(t, traceDir)
	if len(caps) != 2 || caps[1].Method != "thread/resume" {
		t.Fatalf("expected thread/resume capture after restart, got %+v", caps)
	}
	if caps[1].DeveloperInstructions != wantA {
		t.Fatalf("Codex developerInstructions drifted after changes + node restart:\ngot:  %q\nwant: %q", caps[1].DeveloperInstructions, wantA)
	}

	// 4. New conversation B gets v2 immediately.
	if err := os.WriteFile(filepath.Join(traceDir, "next-thread"), []byte(codexRawThreadB), 0o600); err != nil {
		t.Fatal(err)
	}
	var startB struct {
		SessionID string `json:"session_id"`
	}
	h.mustCall("assistant.send", map[string]any{
		"cwd":                      cwd,
		"launcher":                 "codex",
		"text":                     "codex new conv B",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV2,
	}, &startB)
	h.waitIdle(startB.SessionID)
	caps = readCodexDevCaptures(t, traceDir)
	wantV2 := caps[len(caps)-1].DeveloperInstructions
	if !strings.Contains(wantV2, promptV2) || !strings.Contains(wantV2, safetyV2) || !strings.Contains(wantV2, styleV2) {
		t.Fatalf("Codex new conv B missing v2 parts: %q", wantV2)
	}

	// 5. Trigger Codex compaction on A -> next send adopts v2.
	if err := os.WriteFile(filepath.Join(traceDir, "next-thread"), []byte(codexRawThreadA), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustCall("assistant.send", map[string]any{
		"session_id":               startA.SessionID,
		"cwd":                      cwd,
		"launcher":                 "codex",
		"text":                     "TRIGGER_COMPACT",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(startA.SessionID)
	waitUntil(t, 5*time.Second, "codex needs_refresh persisted", func() bool {
		return strings.Contains(string(store.getState(startA.SessionID)), `"needs_refresh":true`)
	})
	h.waitIdle(startA.SessionID)

	h.mustSendSettled(map[string]any{
		"session_id":               startA.SessionID,
		"cwd":                      cwd,
		"launcher":                 "codex",
		"text":                     "codex post compaction",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(startA.SessionID)
	caps = readCodexDevCaptures(t, traceDir)
	if got := caps[len(caps)-1].DeveloperInstructions; got != wantV2 {
		t.Fatalf("Codex post-compaction developerInstructions mismatch:\ngot:  %q\nwant: %q", got, wantV2)
	}
}

// agyFixture is a fake agy behind the real companion, for conversations in dir's assistant directory. start runs a
// companion on a node and returns its stop.
type agyFixture struct {
	agyDir, captureLog string
	start              func(*nodeHarness) func()
}

func newAgyFixture(t *testing.T, dir string) agyFixture {
	t.Helper()
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for Antigravity runtime integration tests")
	}
	// Require Node >= 22 (node:sqlite).
	if out, err := exec.Command(nodeBin, "-e", "import('node:sqlite').then(()=>process.exit(0),()=>process.exit(1))").CombinedOutput(); err != nil {
		t.Skipf("Node.js without node:sqlite (%s): %v", strings.TrimSpace(string(out)), err)
	}
	runtimeMod, err := filepath.Abs("../../../../integrations/antigravity/lib/runtime.js")
	if err != nil {
		t.Fatal(err)
	}
	policyMod, err := filepath.Abs("../../../../integrations/antigravity/lib/policy.js")
	if err != nil {
		t.Fatal(err)
	}

	agyDir := filepath.Join(dir, "agy")
	cwd := identity.AssistantDir(dir)
	captureLog := filepath.Join(dir, "agy-captures.jsonl")
	for _, p := range []string{filepath.Join(agyDir, "cache"), filepath.Join(agyDir, "brain"), cwd} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", agyDir)

	runtimeURL := (&url.URL{Scheme: "file", Path: runtimeMod}).String()
	policyURL := (&url.URL{Scheme: "file", Path: policyMod}).String()
	fixtureScript := filepath.Join(dir, "fixture.mjs")
	scriptBody := `import { appendFileSync, existsSync, mkdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { execFileSync } from 'node:child_process'

const mode = process.argv[2]
const agyDir = process.env.FIXTURE_AGY_DIR
const captureLog = process.env.FIXTURE_CAPTURE_LOG

if (mode === 'runtime') {
  const { createAgyRuntime } = await import(process.env.FIXTURE_RUNTIME_URL)
  const runtime = createAgyRuntime({
    runtime: 'fixture-agy',
    launcher: 'fixture-agy',
    prefix: 'fixture-agy-',
    home: process.env.FIXTURE_HOME,
    agyDir,
    agyBin: process.env.FIXTURE_FAKE_BIN,
    socketPath: process.argv[3],
    exportPollMs: 25,
    quietSettleMs: 600_000,
    promptInactivityMs: 0,
    transient401RetryDelayMs: 20,
    retryMs: 50,
  })
  runtime.start()
  const shutdown = async () => { try { await runtime.stop() } catch {} process.exit(0) }
  process.on('SIGINT', shutdown)
  process.on('SIGTERM', shutdown)
} else if (process.argv.includes('models')) {
  console.log('agy-test-model\tAgy Test Model')
} else if (process.argv.includes('acp')) {
  const { readPolicy } = await import(process.env.FIXTURE_POLICY_URL)
  const policyRoot = join(agyDir, 'persona-supervision')
  const send = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\n')
  let seq = 0
  const ids = [
    'aaaaaaaa-1111-4111-8111-111111111111',
    'bbbbbbbb-2222-4222-8222-222222222222',
  ]
  const nextNewId = () => {
    for (const id of ids) {
      if (!existsSync(join(agyDir, 'brain', id))) return id
    }
    return 'cccccccc-3333-4333-8333-' + String(++seq).padStart(12, '0')
  }
  const writeStep = (rawId, s) => {
    const logs = join(agyDir, 'brain', rawId, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const file = join(logs, 'transcript_full.jsonl')
    let idx = 0
    if (existsSync(file)) {
      const existing = readFileSync(file, 'utf8').trim()
      if (existing) idx = existing.split('\n').length
    }
    appendFileSync(file, JSON.stringify({ step_index: idx, created_at: new Date().toISOString(), ...s }) + '\n')
  }
  // A loaded session starts its MCP servers, which list the tools; the first prompt of an unloaded one does.
  const listed = new Set()
  const listTools = (rawId) => {
    if (!process.env.MCP_LIST) return
    listed.add(rawId)
    execFileSync(process.env.MCP_LIST, ['mcp-list', join(process.env.CAPTURE_DIR, 'fixture-agy-' + rawId + '.tools')], {
      env: { ...process.env, PERSONA_ASSISTANT: '1', PERSONA_SESSION_ID: 'fixture-agy-' + rawId } })
  }
  const recordPolicy = (method, rawId, extra) => {
    const text = readPolicy(policyRoot, rawId)
    appendFileSync(captureLog, JSON.stringify({ method, rawId, text, extra }) + '\n')
  }
  createInterface({ input: process.stdin }).on('line', (line) => {
    if (!line.trim()) return
    const msg = JSON.parse(line)
    if (msg.method === 'initialize') return send({ id: msg.id, result: { protocolVersion: 1, agentCapabilities: { sessionCapabilities: { additionalDirectories: true } } } })
    if (msg.method === 'session/new') {
      const rawId = nextNewId()
      recordPolicy('session/new', rawId, msg.params?._meta?.additionalDirectories || [])
      return send({ id: msg.id, result: { sessionId: rawId, currentModeId: 'bypassPermissions' } })
    }
    if (msg.method === 'session/load' || msg.method === 'session/resume') {
      const rawId = msg.params?.sessionId || ''
      recordPolicy(msg.method, rawId, msg.params?.additionalDirectories || [])
      listTools(rawId)
      return send({ id: msg.id, result: { currentModeId: 'bypassPermissions' } })
    }
    if (msg.method === 'session/prompt') {
      const rawId = msg.params?.sessionId || ''
      const text = (msg.params?.prompt || []).filter((b) => b.type === 'text').map((b) => b.text || '').join('\n').trim()
      recordPolicy('session/prompt', rawId, text)
      if (!listed.has(rawId)) listTools(rawId)
      if (text.startsWith('/compact')) {
        writeStep(rawId, { type: 'CHECKPOINT', source: 'SYSTEM', status: 'DONE', content: '# Compacted', input_tokens: 1000, cache_read_tokens: 500, output_tokens: 100 })
        writeStep(rawId, { type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Compacted.' })
        send({ method: 'session/update', params: { sessionId: rawId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Compacted.' } } } })
        return send({ id: msg.id, result: { stopReason: 'end_turn' } })
      }
      writeStep(rawId, { type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: '<USER_REQUEST>\n' + text + '\n</USER_REQUEST>' })
      writeStep(rawId, { type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'ok' })
      send({ method: 'session/update', params: { sessionId: rawId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'ok' } } } })
      return send({ id: msg.id, result: { stopReason: 'end_turn' } })
    }
    send({ id: msg.id, result: {} })
  })
}
`
	if err := os.WriteFile(fixtureScript, []byte(scriptBody), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(dir, "fake-agy")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexec \""+nodeBin+"\" \""+fixtureScript+"\" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	baseEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"FIXTURE_HOME=" + dir,
		"FIXTURE_AGY_DIR=" + agyDir,
		"FIXTURE_CAPTURE_LOG=" + captureLog,
		"FIXTURE_RUNTIME_URL=" + runtimeURL,
		"FIXTURE_POLICY_URL=" + policyURL,
		"FIXTURE_FAKE_BIN=" + fakeBin,
		"PERSONA_HOME=" + os.Getenv("PERSONA_HOME"),
		"MCP_LIST=" + os.Getenv("MCP_LIST"),
		"CAPTURE_DIR=" + os.Getenv("CAPTURE_DIR"),
	}

	startAgyRuntime := func(h *nodeHarness) func() {
		var rtLog bytes.Buffer
		cmd := exec.Command(nodeBin, fixtureScript, "runtime", h.cfg.RuntimePath)
		cmd.Env = baseEnv
		cmd.Stdout = &rtLog
		cmd.Stderr = &rtLog
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		var once sync.Once
		stop := func() {
			once.Do(func() {
				_ = cmd.Process.Signal(syscall.SIGINT)
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					_ = cmd.Process.Kill()
					<-done
				}
				if t.Failed() {
					t.Logf("agy runtime log:\n%s", rtLog.String())
				}
			})
		}
		waitUntil(t, 10*time.Second, "agy runtime registered", func() bool {
			var rows struct {
				Launchers []proto.Launcher `json:"launchers"`
			}
			if err := h.call("launchers.list", struct{}{}, &rows); err != nil {
				return false
			}
			for _, l := range rows.Launchers {
				if l.Name == "fixture-agy" && l.Assistant {
					return true
				}
			}
			return false
		})
		t.Cleanup(stop)
		return stop
	}
	return agyFixture{agyDir: agyDir, captureLog: captureLog, start: startAgyRuntime}
}

// TestAntigravityOpeningFrozenAcrossChangesAndRestarts runs the real integrations/antigravity/lib/runtime.js
// against a real Node and proves that:
//   - Opening instructions > 48KB are split across multi-part policy directories (each file <= 24,000 bytes).
//   - Policy files and additionalDirectories stay byte-for-byte identical across prompt/device/connector
//     updates, first supervision, tone card edits, and a full Node restart.
//   - Shared AGENTS.md stays constant SharedAssistantStub and .agents/rules/persona-assistant-*.md is absent.
//   - New conversations receive v2; compaction refreshes the existing conversation to v2.
func TestAntigravityOpeningFrozenAcrossChangesAndRestarts(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "of-agy-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	setupIsolatedEnv(t, dir)

	fixture := newAgyFixture(t, dir)
	agyDir, captureLog, startAgyRuntime, cwd := fixture.agyDir, fixture.captureLog, fixture.start, identity.AssistantDir(dir)

	type agyCapture struct {
		Method string `json:"method"`
		RawID  string `json:"rawId"`
		Text   string `json:"text"`
	}
	readAgyCaptures := func(rawID, method string) []agyCapture {
		b, err := os.ReadFile(captureLog)
		if err != nil {
			return nil
		}
		var out []agyCapture
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if line == "" {
				continue
			}
			var c agyCapture
			if json.Unmarshal([]byte(line), &c) == nil && c.RawID == rawID && (method == "" || c.Method == method) {
				out = append(out, c)
			}
		}
		return out
	}

	store := newHubStore()
	h := startNodeHarness(t, store, true, map[string]any{
		"codex": map[string]any{"discovery": false, "homes": []string{dir}},
	})
	stopRT := startAgyRuntime(h)
	t.Cleanup(stopRT)

	// Build a > 48KB v1 prompt to prove multi-part policy dir splitting works end-to-end as well!
	bigPaddingV1 := strings.Repeat("device-alpha-rule-line-0123456789abcdef\n", 1400) // ~56 KB
	promptV1 := "# Agy Prompt v1\nDevices: agy-mac-1\nConnector: off\n" + bigPaddingV1
	promptV2 := "# Agy Prompt v2\nDevices: agy-mac-2, agy-linux-3\nConnector: on\n" + strings.Repeat("v2-body-line\n", 100)
	safetyV1 := "AGY_SIDE_SAFETY_V1"
	safetyV2 := "AGY_SUPERVISION_V2"
	styleV1 := "AGY_STYLE_V1"
	styleV2 := "AGY_STYLE_V2"

	h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": promptV1}, nil)
	assertSharedStubOnly(t, cwd)

	// 1. Start Agy conversation A with > 48KB v1 payload.
	var startA struct {
		SessionID string `json:"session_id"`
	}
	h.mustCall("assistant.send", map[string]any{
		"cwd":                      cwd,
		"launcher":                 "fixture-agy",
		"text":                     "agy hello v1",
		"supervision_instructions": safetyV1,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV1,
	}, &startA)
	if !strings.HasPrefix(startA.SessionID, "fixture-agy-") {
		t.Fatalf("unexpected agy session id: %q", startA.SessionID)
	}
	rawA := strings.TrimPrefix(startA.SessionID, "fixture-agy-")
	h.waitIdle(startA.SessionID)

	// Verify multi-part split on disk (p2 exists and every policy file is <= 24,000 bytes).
	pDirA := filepath.Join(agyDir, "persona-supervision", rawA)
	if _, err := os.Stat(filepath.Join(pDirA, "p2", "AGENTS.md")); err != nil {
		t.Fatalf("expected >48KB policy to overflow into p2/AGENTS.md: %v", err)
	}
	for _, rel := range []string{"AGENTS.md", "GEMINI.md", "p2/AGENTS.md", "p2/GEMINI.md"} {
		if st, err := os.Stat(filepath.Join(pDirA, rel)); err == nil && st.Size() > 24000 {
			t.Fatalf("policy file %s exceeded 24,000 bytes: %d", rel, st.Size())
		}
	}

	// Capture expected bytes directly from creation turn.
	promptsA := readAgyCaptures(rawA, "session/prompt")
	if len(promptsA) != 1 {
		t.Fatalf("expected 1 creation prompt capture for A, got %d", len(promptsA))
	}
	wantA := promptsA[0].Text
	if !strings.Contains(wantA, "# Agy Prompt v1") || !strings.Contains(wantA, safetyV1) || !strings.Contains(wantA, styleV1) {
		t.Fatalf("Agy creation policy missing v1 components (len=%d)", len(wantA))
	}

	// 2. Mutate prompt, devices, connector, supervision, tone card -> send to A -> exact byte match!
	h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": promptV2}, nil)
	assertSharedStubOnly(t, cwd)
	h.mustCall("assistant.send", map[string]any{
		"session_id":               startA.SessionID,
		"cwd":                      cwd,
		"launcher":                 "fixture-agy",
		"text":                     "agy follow up after change",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleLeader),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(startA.SessionID)
	promptsA = readAgyCaptures(rawA, "session/prompt")
	if len(promptsA) != 2 {
		t.Fatalf("expected 2 prompt captures for A, got %d", len(promptsA))
	}
	if promptsA[1].Text != wantA {
		t.Fatalf("Agy policy drifted after env change (got len=%d want len=%d)", len(promptsA[1].Text), len(wantA))
	}

	// 3. Full Node + Agy runtime restart -> send to A -> STILL exact byte match!
	stopRT()
	h.stop()

	h = startNodeHarness(t, store, true, map[string]any{
		"codex": map[string]any{"discovery": false, "homes": []string{dir}},
	})
	stopRT2 := startAgyRuntime(h)
	t.Cleanup(stopRT2)
	h.mustCall("assistant.prepare", map[string]any{"dir": ".persona/assistant", "claude_md": promptV2}, nil)
	h.mustCall("assistant.send", map[string]any{
		"session_id":               startA.SessionID,
		"cwd":                      cwd,
		"launcher":                 "fixture-agy",
		"text":                     "agy after full node restart",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleLeader),
		"style_instructions":       styleV2,
	}, nil)
	h.waitIdle(startA.SessionID)
	promptsA = readAgyCaptures(rawA, "session/prompt")
	if got := promptsA[len(promptsA)-1].Text; got != wantA {
		t.Fatalf("Agy policy drifted after full node+runtime restart (got len=%d want len=%d)", len(got), len(wantA))
	}

	// 4. New conversation B gets v2 immediately.
	var startB struct {
		SessionID string `json:"session_id"`
	}
	h.mustCall("assistant.send", map[string]any{
		"cwd":                      cwd,
		"launcher":                 "fixture-agy",
		"text":                     "agy new conv B",
		"supervision_instructions": safetyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleSide),
		"style_instructions":       styleV2,
	}, &startB)
	h.waitIdle(startB.SessionID)
	rawB := strings.TrimPrefix(startB.SessionID, "fixture-agy-")
	promptsB := readAgyCaptures(rawB, "session/prompt")
	if len(promptsB) != 1 || !strings.Contains(promptsB[0].Text, "# Agy Prompt v2") || !strings.Contains(promptsB[0].Text, safetyV2) || !strings.Contains(promptsB[0].Text, styleV2) {
		t.Fatalf("Agy new conv B did not receive v2: %+v", promptsB)
	}
	wantV2 := promptsB[0].Text

	// 5. Compact conversation A -> wait for compaction turn to go idle -> next send refreshes A to v2 (and cleans up stale p2 dir!).
	h.mustCall("assistant.compact", map[string]any{"session_id": startA.SessionID}, nil)
	waitUntil(t, 10*time.Second, "agy needs_refresh persisted after compact", func() bool {
		return strings.Contains(string(store.getState(startA.SessionID)), `"needs_refresh":true`)
	})
	h.waitIdle(startA.SessionID)
	got := afterCompaction(t, store, startA.SessionID, wantA, func() string {
		h.mustSendSettled(map[string]any{
			"session_id":               startA.SessionID,
			"cwd":                      cwd,
			"launcher":                 "fixture-agy",
			"text":                     "agy post compaction",
			"supervision_instructions": safetyV2,
			"supervision_role":         string(assistantwire.SupervisionRoleSide),
			"style_instructions":       styleV2,
		}, nil)
		h.waitIdle(startA.SessionID)
		promptsA = readAgyCaptures(rawA, "session/prompt")
		return promptsA[len(promptsA)-1].Text
	})
	if got != wantV2 {
		t.Fatalf("Agy post-compaction policy mismatch (got len=%d want len=%d)", len(got), len(wantV2))
	}
	if _, err := os.Stat(filepath.Join(pDirA, "p2")); !os.IsNotExist(err) {
		t.Fatalf("expected stale overflow p2 dir to be removed after shrinking to v2, err=%v", err)
	}
}

// TestGuidedSlimMainReferenceSurvivesSlimOffPrepareAndRestart verifies P1 (#42159 follow-up):
// a guided slim main conversation freezes the short pointer to .persona-supervision.md, and
// turning slim instructions off, re-preparing (with either "standard" profile + updated
// reference or an older hub omitting supervision_reference), and restarting the node keeps
// .persona-supervision.md readable on disk while preserving the frozen opening bytes and giving
// newly created main conversations the full inline policy.
func TestGuidedSlimMainReferenceSurvivesSlimOffPrepareAndRestart(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "of-guided-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	setupIsolatedEnv(t, home)

	binDir := filepath.Join(home, "bin")
	captureDir := filepath.Join(home, "captures")
	cwd := identity.AssistantDir(home)
	for _, d := range []string{binDir, captureDir, cwd} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	t.Setenv("CAPTURE_DIR", captureDir)
	fakeexe.Write(t, filepath.Join(binDir, "claude"), `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "--version" ] || [ "$arg" = "-v" ]; then
    printf '2.1.0 (Claude Code)\n'
    exit 0
  fi
done
sid=""
sys=""
sysfile=""
prev=""
for arg in "$@"; do
  case "$prev" in
    --session-id|--resume) sid="$arg"; prev="" ;;
    --append-system-prompt) sys="$arg"; prev="" ;;
    --append-system-prompt-file) sysfile="$arg"; prev="" ;;
    *)
      case "$arg" in
        --session-id|--resume|--append-system-prompt|--append-system-prompt-file) prev="$arg" ;;
      esac ;;
  esac
done
if [ -z "$sid" ]; then
  exit 0
fi
seq=$(date +%s%N)-$$
printf '%s\t%s\n' "$sid" "$$" > "$CAPTURE_DIR/$seq.meta"
if [ -n "$sysfile" ] && [ -f "$sysfile" ]; then
  cp "$sysfile" "$CAPTURE_DIR/$seq.sys"
else
  printf '%s' "$sys" > "$CAPTURE_DIR/$seq.sys"
fi
printf '{"type":"system","subtype":"init","session_id":"%s","model":"claude-test"}\n' "$sid"
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$req_id"
      ;;
    *'"type":"user"'*)
      printf '{"type":"result","subtype":"success","session_id":"%s","result":"ok"}\n' "$sid"
      ;;
  esac
done
`)

	store := newHubStore()
	h := startNodeHarness(t, store, false, map[string]any{"codex": map[string]any{"discovery": false, "homes": []string{home}}})

	promptV1 := "# Assistant Prompt v1\nGuided slim instructions.\n"
	promptV2 := "# Assistant Prompt v2\nStandard full instructions.\n"
	fullPolicyV1 := "<!-- persona-supervision-policy: v1 -->\n## Full Main Policy V1\nCheck all task evidence.\n"
	fullPolicyV2 := "<!-- persona-supervision-policy: v2 -->\n## Full Main Policy V2\nCheck all task evidence with updated rules.\n"

	// 1. Prepare under guided slim (prompt_profile omitted, supervision_reference populated).
	h.mustCall("assistant.prepare", map[string]any{
		"dir":                   ".persona/assistant",
		"claude_md":             promptV1,
		"supervision_reference": fullPolicyV1,
	}, nil)
	refPath := filepath.Join(cwd, prompts.SupervisionReferenceFile)
	if got, err := os.ReadFile(refPath); err != nil || string(got) != fullPolicyV1 {
		t.Fatalf("initial reference file = %q err=%v, want fullPolicyV1", string(got), err)
	}

	// 2. Start main conversation A while guided slim is ON; capture its frozen opening.
	var startA struct {
		SessionID string `json:"session_id"`
	}
	h.mustCall("assistant.send", map[string]any{
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "hello main A",
		"is_main":                  true,
		"supervision_instructions": fullPolicyV1,
		"supervision_role":         string(assistantwire.SupervisionRoleMain),
	}, &startA)
	h.waitIdle(startA.SessionID)
	capturesA := capturesForSession(readClaudeCaptures(t, captureDir), startA.SessionID)
	if len(capturesA) != 1 {
		t.Fatalf("expected 1 Claude capture for main A, got %d", len(capturesA))
	}
	wantA := capturesA[0].System
	if !strings.Contains(wantA, prompts.SupervisionReferenceFile) || strings.Contains(wantA, "Full Main Policy V1") {
		t.Fatalf("guided slim main A did not freeze the short pointer: %q", wantA)
	}

	// 3. Turn slim instructions OFF: hub sends prompt_profile="standard" with current reference.
	h.mustCall("assistant.prepare", map[string]any{
		"dir":                   ".persona/assistant",
		"claude_md":             promptV2,
		"prompt_profile":        "standard",
		"supervision_reference": fullPolicyV2,
	}, nil)
	if got, err := os.ReadFile(refPath); err != nil || string(got) != fullPolicyV2 {
		t.Fatalf("after turning slim off (standard profile), %s = %q err=%v, want fullPolicyV2", prompts.SupervisionReferenceFile, string(got), err)
	}

	// 4. An older hub omitting supervision_reference must also leave .persona-supervision.md readable.
	h.mustCall("assistant.prepare", map[string]any{
		"dir":       ".persona/assistant",
		"claude_md": promptV2,
	}, nil)
	if got, err := os.ReadFile(refPath); err != nil || string(got) != fullPolicyV2 {
		t.Fatalf("after prepare without supervision_reference, %s = %q err=%v, want fullPolicyV2 preserved", prompts.SupervisionReferenceFile, string(got), err)
	}

	// 5. Full node restart -> prepare again with slim OFF -> send to frozen A and new main B.
	h.stop()
	h = startNodeHarness(t, store, false, map[string]any{"codex": map[string]any{"discovery": false, "homes": []string{home}}})
	h.mustCall("assistant.prepare", map[string]any{
		"dir":                   ".persona/assistant",
		"claude_md":             promptV2,
		"prompt_profile":        "standard",
		"supervision_reference": fullPolicyV2,
	}, nil)
	if got, err := os.ReadFile(refPath); err != nil || string(got) != fullPolicyV2 {
		t.Fatalf("after restart + slim-off prepare, %s = %q err=%v, want fullPolicyV2", prompts.SupervisionReferenceFile, string(got), err)
	}

	h.mustSendSettled(map[string]any{
		"session_id":               startA.SessionID,
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "after slim off and restart",
		"is_main":                  true,
		"supervision_instructions": fullPolicyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleMain),
	}, nil)
	h.waitIdle(startA.SessionID)
	capturesA = capturesForSession(readClaudeCaptures(t, captureDir), startA.SessionID)
	if len(capturesA) < 2 {
		t.Fatalf("expected >= 2 Claude captures for main A after restart, got %d", len(capturesA))
	}
	if got := capturesA[len(capturesA)-1].System; got != wantA {
		t.Fatalf("frozen main A opening drifted after slim-off + restart:\ngot:\n%s\nwant:\n%s", got, wantA)
	}
	if got, err := os.ReadFile(refPath); err != nil || string(got) != fullPolicyV2 {
		t.Fatalf("reference file unreadable after sending to frozen A: %q err=%v", string(got), err)
	}

	// 6. A new main conversation B created while slim is OFF gets fullPolicyV2 inline (not the pointer).
	var startB struct {
		SessionID string `json:"session_id"`
	}
	h.mustCall("assistant.send", map[string]any{
		"cwd":                      cwd,
		"launcher":                 "claude",
		"text":                     "hello new main B",
		"is_main":                  true,
		"supervision_instructions": fullPolicyV2,
		"supervision_role":         string(assistantwire.SupervisionRoleMain),
	}, &startB)
	h.waitIdle(startB.SessionID)
	capturesB := capturesForSession(readClaudeCaptures(t, captureDir), startB.SessionID)
	if len(capturesB) != 1 {
		t.Fatalf("expected 1 Claude capture for new main B, got %d", len(capturesB))
	}
	if !strings.Contains(capturesB[0].System, fullPolicyV2) || strings.Contains(capturesB[0].System, prompts.SupervisionReferenceFile) {
		t.Fatalf("new main B with slim OFF should receive full inline policy, got:\n%s", capturesB[0].System)
	}
}
