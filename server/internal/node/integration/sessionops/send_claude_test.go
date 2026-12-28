package sessionops_test

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The management entry fixes what is typed into an idle Claude Code pane: one agent.prompt carrying the escaped text,
// no extra keys, and success once the transcript shows the prompt. The transcript confirmation is what makes the
// answer {"ok":true} without waiting out the submit window.
func TestSendClaudeIdleTypesPrompt(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "earlier"))
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "agent.prompt" {
			if err := appendClaudeTranscriptE(os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "fix the flaky test")); err != nil {
				t.Errorf("append transcript: %v", err)
			}
		}
	})
	more := message("m-1")
	more["text"] = "fix the flaky test"
	read(t, n.ask(send, claudeID, more), delivered)
	want := `{"target":"` + pane + `","text":"fix the flaky test"}`
	if got := h.typedMethods("agent.prompt"); !slices.Equal(got, []string{want}) {
		t.Errorf("agent.prompt params %v, want %v", got, want)
	}
	if keys := h.typedMethods("pane.send_keys"); len(keys) != 0 {
		t.Errorf("idle send pressed keys: %v", keys)
	}
}

// A leading "!" is escaped with a space so Claude Code treats it as model input, not a shell command. The request
// carries the raw "!ls"; the pane must receive the escaped " !ls".
func TestSendClaudeEscapesShellBang(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "earlier"))
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "agent.prompt" {
			if err := appendClaudeTranscriptE(os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, " !ls")); err != nil {
				t.Errorf("append transcript: %v", err)
			}
		}
	})
	more := message("m-1")
	more["text"] = "!ls"
	read(t, n.ask(send, claudeID, more), delivered)
	want := `{"target":"` + pane + `","text":" !ls"}`
	if got := h.typedMethods("agent.prompt"); !slices.Equal(got, []string{want}) {
		t.Errorf("agent.prompt params %v, want %v", got, want)
	}
}

// While Claude works the message joins Claude's own input queue: the transcript's enqueue line confirms it at once,
// nothing is pressed, and the manager reads queued:true. The enqueue content must match the sent text for the watch.
func TestSendClaudeBusyQueuesInClaude(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusWorking)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeProgressLines(cwd)...)
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "agent.prompt" {
			if err := appendClaudeTranscriptE(os.Getenv("HOME"), cwd, claudeID, claudeEnqueueLine(claudeID, "keep going")); err != nil {
				t.Errorf("append transcript: %v", err)
			}
		}
	})
	more := message("m-1")
	more["text"] = "keep going"
	read(t, n.ask(send, claudeID, more), queued)
	want := `{"target":"` + pane + `","text":"keep going"}`
	if got := h.typedMethods("agent.prompt"); !slices.Equal(got, []string{want}) {
		t.Errorf("agent.prompt params %v, want %v", got, want)
	}
	if keys := h.typedMethods("pane.send_keys"); len(keys) != 0 {
		t.Errorf("queued send pressed keys: %v", keys)
	}
}

// An explicit steer on a working Claude with transcript progress presses Escape exactly once, records the interrupted
// turn in the transcript (the settlement evidence), then types the message. The key order is fixed: one Esc before the
// prompt.
func TestSendClaudeSteerPressesEscapeThenTypes(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusWorking)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeProgressLines(cwd)...)
	h.setBeforeAnswer(func(method string, params json.RawMessage) {
		if method == "pane.send_keys" && strings.Contains(string(params), `"esc"`) {
			h.configureClaude(claudeID, proto.StatusIdle, cwd)
			line := `{"type":"user","uuid":"u2","timestamp":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","message":{"role":"user","content":"[Request interrupted by user]"}}`
			if err := appendClaudeTranscriptE(os.Getenv("HOME"), cwd, claudeID, line); err != nil {
				t.Errorf("append transcript: %v", err)
			}
		}
		if method == "agent.prompt" {
			if err := appendClaudeTranscriptE(os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "interject now")); err != nil {
				t.Errorf("append transcript: %v", err)
			}
		}
	})
	more := message("m-1")
	more["text"] = "interject now"
	more["steer"] = true
	read(t, n.ask(send, claudeID, more), delivered)
	escCalls := h.typedMethods("pane.send_keys")
	if len(escCalls) != 1 || !strings.Contains(escCalls[0], `"esc"`) {
		t.Fatalf("send_keys calls %v, want exactly one esc", escCalls)
	}
	prompts := h.typedMethods("agent.prompt")
	if len(prompts) != 1 {
		t.Fatalf("agent.prompt calls %v, want exactly one", prompts)
	}
	calls := h.got()
	escAt, promptAt := -1, -1
	for i, call := range calls {
		if strings.HasPrefix(call, "pane.send_keys ") && strings.Contains(call, `"esc"`) {
			escAt = i
		}
		if strings.HasPrefix(call, "agent.prompt ") {
			promptAt = i
		}
	}
	if escAt < 0 || promptAt < 0 || escAt > promptAt {
		t.Fatalf("calls %v: want Esc before agent.prompt", calls)
	}
}

// A message with a picture saves the bytes under the node's uploads directory and appends the <attached_images> block
// with the paired path: line Claude Code needs; the typed text is byte-compared with the upload path normalized.
func TestSendClaudeWithPicture(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "earlier"))
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "agent.prompt" {
			if err := appendClaudeTranscriptE(os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "look at this")); err != nil {
				t.Errorf("append transcript: %v", err)
			}
		}
	})
	more := message("m-1")
	more["text"] = "look at this"
	more["images"] = []proto.Image{{Mime: "image/png", Data: "aW1n"}}
	read(t, n.ask(send, claudeID, more), delivered)
	got := h.typedMethods("agent.prompt")
	if len(got) != 1 {
		t.Fatalf("agent.prompt params %v", got)
	}
	var params struct {
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(got[0]), &params) != nil {
		t.Fatal(got[0])
	}
	if !strings.Contains(params.Text, "look at this") || !strings.Contains(params.Text, "<attached_images>") ||
		!regexp.MustCompile(`path:[^\n]*\.png`).MatchString(params.Text) {
		t.Errorf("typed text lacks the image block/path line: %q", params.Text)
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(n.socket), "uploads", "*", "*.png"))
	if len(files) != 1 {
		t.Fatalf("uploaded files: %v", files)
	}
	if b, _ := os.ReadFile(files[0]); string(b) != "img" {
		t.Errorf("uploaded bytes %q", b)
	}
}

// /exit is handled by the node's own exit path, not typed: it saves the stop cause and quits the agent with the first
// Ctrl+C pair (two presses, 200ms apart). The fake agent leaves after the second press, so quitAgent's first round
// stops there and the tab is not closed by this path (the shell stays). Nothing reaches agent.prompt.
func TestSendClaudeExitQuitsWithoutTyping(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusIdle)
	h.setBeforeAnswer(func(method string, params json.RawMessage) {
		if method == "pane.send_keys" && strings.Contains(string(params), `"ctrl+c"`) {
			h.mu.Lock()
			h.ctrlCs++
			if h.ctrlCs >= 2 {
				h.agentLeft = true
			}
			h.mu.Unlock()
		}
	})
	read(t, n.ask(send, claudeID, map[string]any{"text": "/exit", "client_msg_id": "m-1"}), delivered)
	if prompts := h.typedMethods("agent.prompt"); len(prompts) != 0 {
		t.Errorf("/exit was typed: %v", prompts)
	}
	keys := h.typedMethods("pane.send_keys")
	if len(keys) < 2 || !strings.Contains(keys[0], "ctrl+c") || !strings.Contains(keys[1], "ctrl+c") {
		t.Errorf("want the first two ctrl+c presses, got %v", keys)
	}
}

// A pending launcher switch the user picked is carried by the next message. With a saved pick pointing at a launcher
// this fake machine cannot probe, the switch path leaves the message on the Claude pane (the switch is dropped or
// waits per the launcher rules); the message is still typed once and confirmed. The successful switch handoff and key
// ordering are covered at the root package (TestEngineSwitchToCodexOnTheUsersNextMessage and launcher_switch tests).
func TestSendClaudePendingSwitchStillTypesOnPane(t *testing.T) {
	saved := map[string]any{claudeID: map[string]any{
		"launcher":       "claude",
		"pending_switch": map[string]any{"launcher": "claude2", "at": time.Now().Add(time.Hour).Format(time.RFC3339)},
	}}
	n, h, cwd := claudeTerminalWithState(t, proto.StatusIdle, saved)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "earlier"))
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "agent.prompt" {
			if err := appendClaudeTranscriptE(os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "after switch")); err != nil {
				t.Errorf("append transcript: %v", err)
			}
		}
	})
	read(t, n.ask(send, claudeID, map[string]any{"text": "after switch", "client_msg_id": "m-1"}), delivered)
	if got := h.typedMethods("agent.prompt"); len(got) != 1 {
		t.Errorf("agent.prompt calls %v, want exactly one", got)
	}
}

// A terminal route naming another pane is refused route_unavailable: the route check happens before any resume or new
// terminal, so the message is not typed and the manager reads route_unavailable.
func TestSendClaudeByAnotherPane(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusIdle)
	other := leased(proto.SessionRouteTerminal, "herdr:w9:p9")
	params := message("m-1")
	for k, v := range other {
		params[k] = v
	}
	read(t, n.call("session.send", params), unavailable(proto.SessionRouteTerminal, "herdr:w9:p9"))
	if got := h.got(); len(got) != 0 {
		t.Errorf("the real pane got %v", got)
	}
}

// The pane disappears before the prompt: the pre-typing screen read gets pane_not_found and the send is refused as a
// definite not-delivered terminal-finished refusal; agent.prompt is never reached.
func TestSendClaudePaneGone(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusIdle)
	h.markGone()
	have := n.ask(send, claudeID, message("m-1"))
	want := reply{code: "not_delivered", data: `{"delivered":"none","reason":"terminal_finished"}`}
	have.message = ""
	read(t, have, want)
	if prompts := h.typedMethods("agent.prompt"); len(prompts) != 0 {
		t.Errorf("agent.prompt calls %v, want none", prompts)
	}
}

// A session the node has no live agent for and no transcript/record is not started by a plain session.send: it is
// refused as stopped rather than forking a new Claude.
func TestSendClaudeSessionStopped(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id := "c3333333-3333-4444-5555-666666666666"
	read(t, n.ask(send, id, message("m-1")), notSent("agent_stopped", "这个 Agent 已经停了：对话和终端还在，它不再收消息，这次没有发送。要它接着做，在它的终端页点「恢复」。"))
}

// The host refuses agent.prompt with agent_blocked: nothing was typed, so the manager reads dialog_open/delivered none.
func TestSendClaudeBlockedPromptIsNotDelivered(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusBlocked)
	h.setError("agent.prompt", "agent_blocked", "agent is waiting for user input")
	have := n.ask(send, claudeID, message("m-1"))
	if have.code != "dialog_open" || have.data != `{"delivered":"none"}` {
		t.Fatalf("blocked prompt: %+v", have)
	}
}

// The host calls the agent blocked and a dialog shows on the screen read before the next try: the send is refused as
// that dialog, typed once. The node's log has the one refusal line, with none of what the dialog asks about.
func TestSendClaudeDialogBehindABlockedPromptIsNotLogged(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusIdle)
	const dialog = "Do you want to run this command?\n  secret-command --token abc\n❯ 1. Yes\n  2. No\n"
	h.setError("agent.prompt", "agent_blocked", "agent is waiting for user input")
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "agent.prompt" {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.screen, h.screenANSI = dialog, dialog
		}
	})
	var logged lockedLog
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	have := n.ask(send, claudeID, message("m-1"))
	if have.code != "dialog_open" || !strings.Contains(have.data, `"delivered":"none"`) || !strings.Contains(have.data, `"dialog":`) {
		t.Fatalf("send over a dialog: %+v", have)
	}
	if got := h.typedMethods("agent.prompt"); len(got) != 1 {
		t.Errorf("agent.prompt called %d times, want 1: %v", len(got), got)
	}
	if out := logged.String(); strings.Count(out, "the host refused it, nothing typed") != 1 || strings.Contains(out, "secret-command") {
		t.Errorf("log %q, want one refusal line without the screen", out)
	}
}

// lockedLog collects what the node logs from its own goroutines.
type lockedLog struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// A generic host error on the prompt call is not a definite refusal: the message may have been typed, so the manager
// reads delivered unknown. The same message id replays that result and the prompt is attempted only once.
func TestSendClaudePromptErrorUnknownAndNoResend(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "earlier"))
	h.setError("agent.prompt", "terminal_busy", "the terminal is busy")
	have := n.ask(send, claudeID, message("m-1"))
	if !strings.Contains(have.data, `"delivered":"unknown"`) {
		t.Fatalf("prompt error: %+v", have)
	}
	read(t, n.ask(send, claudeID, message("m-1")), have)
	if got := h.typedMethods("agent.prompt"); len(got) != 1 {
		t.Errorf("agent.prompt called %d times, want 1: %v", len(got), got)
	}
}

// The same client message id sent twice types the prompt only once: the second call replays the first receipt.
func TestSendClaudeSameMessageIDTypesOnce(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "earlier"))
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "agent.prompt" {
			if err := appendClaudeTranscriptE(os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "hi")); err != nil {
				t.Errorf("append transcript: %v", err)
			}
		}
	})
	read(t, n.ask(send, claudeID, message("m-1")), delivered)
	read(t, n.ask(send, claudeID, message("m-1")), delivered)
	if got := h.typedMethods("agent.prompt"); len(got) != 1 {
		t.Errorf("agent.prompt called %d times, want 1", len(got))
	}
}
