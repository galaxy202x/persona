package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// An idle agy pane receives one agent.prompt carrying the raw text (agy has no Claude-style "!"
// escaping), no extra keys, and the reply is ok once the native transcript shows the input.
func TestSendAgyIdleTypesPrompt(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	path := writeAgyTranscript(t, os.Getenv("HOME"), agyConvID)
	confirmAgyPrompt(h, t, path, "fix the flaky test")
	more := message("m-1")
	more["text"] = "fix the flaky test"
	read(t, n.ask(send, agyRow, more), delivered)
	want := `{"target":"` + pane + `","text":"fix the flaky test"}`
	if got := h.typedMethods("agent.prompt"); !slices.Equal(got, []string{want}) {
		t.Errorf("agent.prompt params %v, want %v", got, want)
	}
	if keys := h.typedMethods("pane.send_keys"); len(keys) != 0 {
		t.Errorf("idle agy send pressed keys: %v", keys)
	}
}

// A leading "!" is typed verbatim for agy (the Claude escape is Claude-specific).
func TestSendAgyBangIsNotEscaped(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	path := writeAgyTranscript(t, os.Getenv("HOME"), agyConvID)
	confirmAgyPrompt(h, t, path, "!ls")
	read(t, n.ask(send, agyRow, map[string]any{"text": "!ls", "client_msg_id": "m-1"}), delivered)
	want := `{"target":"` + pane + `","text":"!ls"}`
	if got := h.typedMethods("agent.prompt"); !slices.Equal(got, []string{want}) {
		t.Errorf("agent.prompt params %v, want %v", got, want)
	}
}

// While agy works the follow-up is still typed into its TUI (agy buffers it in memory and shows
// the "(alt+m to send immediately)" preview); the node reports queued:true when the screen shows
// that preview. Exactly one prompt is sent and no key is pressed by the queue path.
func TestSendAgyBusyQueuesOnScreen(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusWorking)
	screen := "Working on it...\nkeep going... (alt+m to send immediately)\n"
	h.setScreen(screen, screen)
	read(t, n.ask(send, agyRow, map[string]any{"text": "keep going", "client_msg_id": "m-1"}), queued)
	want := `{"target":"` + pane + `","text":"keep going"}`
	if got := h.typedMethods("agent.prompt"); !slices.Equal(got, []string{want}) {
		t.Errorf("agent.prompt params %v, want %v", got, want)
	}
	if keys := h.typedMethods("pane.send_keys"); len(keys) != 0 {
		t.Errorf("queued agy send pressed keys: %v", keys)
	}
}

// An explicit steer on a working agy presses Escape once before the prompt.
func TestSendAgySteerPressesEscapeThenTypes(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusWorking)
	path := writeAgyTranscript(t, os.Getenv("HOME"), agyConvID)
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "pane.send_keys" {
			h.mu.Lock()
			h.agentStatus = proto.StatusIdle
			h.mu.Unlock()
		}
		if method == "agent.prompt" {
			if err := appendAgyUserInputE(path, "interject now"); err != nil {
				t.Errorf("append agy transcript: %v", err)
			}
		}
	})
	read(t, n.ask(send, agyRow, map[string]any{"text": "interject now", "client_msg_id": "m-1", "steer": true}), delivered)
	keys := h.typedMethods("pane.send_keys")
	if len(keys) != 1 || !strings.Contains(keys[0], `"esc"`) {
		t.Fatalf("send_keys %v, want exactly one esc", keys)
	}
	prompts := h.typedMethods("agent.prompt")
	if len(prompts) != 1 {
		t.Fatalf("agent.prompt %v, want exactly one", prompts)
	}
	calls := h.got()
	escAt, promptAt := -1, -1
	for i, call := range calls {
		if strings.HasPrefix(call, "pane.send_keys ") && strings.Contains(call, `"esc"`) && escAt < 0 {
			escAt = i
		}
		if strings.HasPrefix(call, "agent.prompt ") && promptAt < 0 {
			promptAt = i
		}
	}
	if escAt < 0 || promptAt < 0 || escAt > promptAt {
		t.Fatalf("calls %v: want Esc before agent.prompt", calls)
	}
}

// A blocked (waiting on the user) agy still accepts the typed follow-up: one prompt, no keys.
func TestSendAgyBlockedTypesPrompt(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusBlocked)
	path := writeAgyTranscript(t, os.Getenv("HOME"), agyConvID)
	confirmAgyPrompt(h, t, path, "answer now")
	read(t, n.ask(send, agyRow, map[string]any{"text": "answer now", "client_msg_id": "m-1"}), delivered)
	if got := h.typedMethods("agent.prompt"); len(got) != 1 {
		t.Errorf("blocked agy agent.prompt calls %v, want one", got)
	}
	if keys := h.typedMethods("pane.send_keys"); len(keys) != 0 {
		t.Errorf("blocked send pressed keys: %v", keys)
	}
}

// A picture is saved under uploads and the prompt carries the <attached_images> block with the
// paired path, as for the other terminal CLIs.
func TestSendAgyWithPicture(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	path := writeAgyTranscript(t, os.Getenv("HOME"), agyConvID)
	confirmAgyPrompt(h, t, path, "look at this")
	read(t, n.ask(send, agyRow, map[string]any{
		"text": "look at this", "client_msg_id": "m-1",
		"images": []proto.Image{{Mime: "image/png", Data: "aW1n"}},
	}), delivered)
	prompts := h.typedMethods("agent.prompt")
	if len(prompts) != 1 {
		t.Fatalf("agent.prompt calls %v", prompts)
	}
	var params struct {
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(prompts[0]), &params) != nil {
		t.Fatal(prompts[0])
	}
	if !strings.Contains(params.Text, "look at this") || !strings.Contains(params.Text, "<attached_images>") ||
		!regexp.MustCompile(`[^\s<>]+\.png`).MatchString(params.Text) {
		t.Errorf("typed text lacks the image block/path: %q", params.Text)
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(n.socket), "uploads", "*", "*.png"))
	if len(files) != 1 {
		t.Fatalf("uploaded files: %v", files)
	}
	if b, _ := os.ReadFile(files[0]); string(b) != "img" {
		t.Errorf("uploaded bytes %q", b)
	}
}

// A terminal route naming another pane is refused route_unavailable before anything is typed.
func TestSendAgyByAnotherPane(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	params := message("m-1")
	for k, v := range leased(proto.SessionRouteTerminal, "herdr:w9:p9") {
		params[k] = v
	}
	read(t, n.call(send, params), unavailable(proto.SessionRouteTerminal, "herdr:w9:p9"))
	if got := h.got(); len(got) != 0 {
		t.Errorf("the real pane got %v", got)
	}
}

// A correct terminal route reaches the same prompt path.
func TestSendAgyByTerminalRoute(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	path := writeAgyTranscript(t, os.Getenv("HOME"), agyConvID)
	confirmAgyPrompt(h, t, path, "routed hi")
	params := map[string]any{"session_id": agyRow, "text": "routed hi", "client_msg_id": "m-1"}
	for k, v := range agyRoute() {
		params[k] = v
	}
	read(t, n.call(send, params), delivered)
	if got := h.typedMethods("agent.prompt"); len(got) != 1 {
		t.Errorf("routed agent.prompt calls %v, want one", got)
	}
}

// The pane is gone: the prompt call is recorded by the fake before it refuses with pane_not_found,
// and the node answers a definite not-delivered terminal_finished refusal.
func TestSendAgyPaneGone(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	h.markGone()
	have := n.ask(send, agyRow, message("m-1"))
	want := reply{code: "not_delivered", data: `{"delivered":"none","reason":"terminal_finished"}`}
	have.message = ""
	read(t, have, want)
	if got := h.typedMethods("agent.prompt"); len(got) != 1 {
		t.Errorf("gone pane agent.prompt calls %v, want the one refused attempt", got)
	}
}

// A session the node has no agent, record or terminal for is refused agent_stopped, not started.
func TestSendAgySessionStopped(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id := "a3333333-3333-4333-8333-333333333333"
	read(t, n.ask(send, id, message("m-1")), notSent("agent_stopped", "这个 Agent 已经停了：对话和终端还在，它不再收消息，这次没有发送。要它接着做，在它的终端页点「恢复」。"))
}

// A generic host error on a routed send is unknown: the message may have been typed, so the same
// client id replays the receipt and the prompt is attempted only once.
func TestSendAgyRoutedUnknownNoResend(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	h.setError("agent.prompt", "terminal_busy", "the terminal is busy")
	params := map[string]any{"session_id": agyRow, "text": "unknown me", "client_msg_id": "m-1"}
	for k, v := range agyRoute() {
		params[k] = v
	}
	first := n.call(send, params)
	if !strings.Contains(first.data, `"delivered":"unknown"`) {
		t.Fatalf("first routed send: %+v, want delivered unknown", first)
	}
	second := n.call(send, params)
	if second.code != first.code || second.data != first.data {
		t.Fatalf("retry %+v, want replay of %+v", second, first)
	}
	if got := h.typedMethods("agent.prompt"); len(got) != 1 {
		t.Errorf("agent.prompt called %d times, want 1: %v", len(got), got)
	}
}

// A routed send dedupes the same client message id through the outer delivery receipt.
func TestSendAgyRoutedSameMessageIDTypesOnce(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	path := writeAgyTranscript(t, os.Getenv("HOME"), agyConvID)
	confirmAgyPrompt(h, t, path, "once only")
	params := map[string]any{"session_id": agyRow, "text": "once only", "client_msg_id": "m-1"}
	for k, v := range agyRoute() {
		params[k] = v
	}
	read(t, n.call(send, params), delivered)
	read(t, n.call(send, params), delivered)
	if got := h.typedMethods("agent.prompt"); len(got) != 1 {
		t.Errorf("agent.prompt called %d times, want 1", len(got))
	}
}

// Without a leased route the pane path (workAgentCalls) dedupes through the echo record, not the
// outer OnceReplacing receipt. Today a second RPC carrying the same client id types the prompt
// again. This pins the current behavior; the checklist records it as a dedup gap to revisit.
func TestSendAgyUnroutedSameMessageIDRetries(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	path := writeAgyTranscript(t, os.Getenv("HOME"), agyConvID)
	confirmAgyPrompt(h, t, path, "retry me")
	more := map[string]any{"text": "retry me", "client_msg_id": "m-1"}
	read(t, n.ask(send, agyRow, more), delivered)
	read(t, n.ask(send, agyRow, more), delivered)
	if got := h.typedMethods("agent.prompt"); len(got) != 2 {
		t.Errorf("unrouted same-id sends: %v, want the current two attempts", got)
	}
}

// A conversation a connected Antigravity companion runtime owns is driven over the connection,
// not typed into the fake pane: the node sends session.send to the runtime and the attached fake
// terminal (which reports a different conversation) receives no call.
func TestSendAgyConnectionGoesToRuntime(t *testing.T) {
	var gotParams []json.RawMessage
	n, h, c := agyRuntimeWithOtherPane(t, func(_ *pluginConn, method string, params json.RawMessage) (any, error) {
		if method == send {
			gotParams = append(gotParams, params)
		}
		return map[string]any{"ok": true}, nil
	})
	have := n.ask(send, "agy-"+agyConvID, map[string]any{"text": "via connection", "client_msg_id": "m-1"})
	read(t, have, delivered)
	if len(c.asked(send)) != 1 {
		t.Fatalf("runtime session.send calls %v, want one", c.asked(send))
	}
	if got := h.got(); len(got) != 0 {
		t.Errorf("the fake pane got %v, want no herdr call", got)
	}
	var sent struct {
		SessionID string `json:"session_id"`
		Text      string `json:"text"`
	}
	if json.Unmarshal(gotParams[0], &sent) != nil || sent.SessionID != "agy-"+agyConvID || sent.Text != "via connection" {
		t.Fatalf("runtime send params %s", gotParams[0])
	}
}

// The companion address agy-<uuid> with no lease resolves to the live pane and is typed there.
func TestSendAgyCompanionAddressGoesToPane(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	path := writeAgyTranscript(t, os.Getenv("HOME"), agyConvID)
	confirmAgyPrompt(h, t, path, "alias to pane")
	read(t, n.ask(send, "agy-"+agyConvID, map[string]any{"text": "alias to pane", "client_msg_id": "m-1"}), delivered)
	if got := h.typedMethods("agent.prompt"); len(got) != 1 {
		t.Errorf("companion address prompts %v, want one on the pane", got)
	}
}

// The same companion address together with a terminal route naming that very pane is refused
// route_unavailable: paneForRoute only looks up the pane-derived row id, not the agy-<uuid> alias.
// Pinned as current behavior; the checklist records the entry and code location.
func TestSendAgyCompanionIDWithTerminalRouteRefused(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	params := map[string]any{"session_id": "agy-" + agyConvID, "text": "routed alias", "client_msg_id": "m-1"}
	for k, v := range agyRoute() {
		params[k] = v
	}
	read(t, n.call(send, params), unavailable(proto.SessionRouteTerminal, "herdr:w1:p1"))
	if got := h.got(); len(got) != 0 {
		t.Errorf("the pane got %v, want no call", got)
	}
}
