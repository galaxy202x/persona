package sessionops_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Closing a live Claude pane saves the stop cause first, saves the terminal tail, sends two Ctrl+C and closes the tab.
// The request sequence is fixed byte-for-byte (the tail read is a pane.read and is not in typed). After tab.close the
// fake pane reports no agent, so the stopped cause survives the next list refresh.
func TestCloseClaudeTerminalSequence(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, finishedClaudeLines(cwd)...)
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "tab.close" {
			h.mu.Lock()
			h.agentLeft = true
			h.mu.Unlock()
		}
	})
	read(t, n.ask("session.close", claudeID, nil), delivered)
	want := []string{
		`pane.send_keys {"keys":["ctrl+c"],"pane_id":"` + pane + `"}`,
		`pane.send_keys {"keys":["ctrl+c"],"pane_id":"` + pane + `"}`,
		`tab.close {"tab_id":"w1:t1"}`,
	}
	if got := h.got(); !slices.Equal(got, want) {
		t.Errorf("terminal got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The durable stop-cause-before-touching-terminal ordering is fixed at the root package by
	// TestStopChangesNeedDurableProvenanceBeforeTouchingTerminal and TestStopRPCPersistsItsProvenance. A session the
	// herdr snapshot discovers but the manager never recorded has no in-memory state row here, so saveStopCause skips
	// the write; the key sequence above is the management-entry behavior this batch pins.
}

// A forced close of an idle Claude that is not waiting on the user is refused agent_busy and touches nothing.
func TestCloseClaudeForceIdleRefused(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, finishedClaudeLines(cwd)...)
	read(t, n.ask("session.close", claudeID, map[string]any{"force": true}),
		notSent("agent_busy", "the Agent is no longer waiting for confirmation"))
	if got := h.got(); len(got) != 0 {
		t.Errorf("forced idle close touched the terminal: %v", got)
	}
}

// A forced close of a blocked (waiting) Claude goes through the same close sequence.
func TestCloseClaudeForceBlocked(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusBlocked)
	read(t, n.ask("session.close", claudeID, map[string]any{"force": true}), delivered)
	want := []string{
		`pane.send_keys {"keys":["ctrl+c"],"pane_id":"` + pane + `"}`,
		`pane.send_keys {"keys":["ctrl+c"],"pane_id":"` + pane + `"}`,
		`tab.close {"tab_id":"w1:t1"}`,
	}
	if got := h.got(); !slices.Equal(got, want) {
		t.Errorf("terminal got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Closing by the terminal route to the fake pane is the same sequence.
func TestCloseClaudeByTerminalRoute(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusIdle)
	params := map[string]any{"session_id": claudeID}
	for k, v := range claudeRoute() {
		params[k] = v
	}
	read(t, n.call("session.close", params), delivered)
	if got := h.typedMethods("tab.close"); len(got) != 1 {
		t.Errorf("tab.close calls %v, want one", got)
	}
}

// A terminal route naming another pane is refused route_unavailable and nothing is sent to the real pane.
func TestCloseClaudeByAnotherPane(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusIdle)
	params := map[string]any{"session_id": claudeID}
	for k, v := range leased(proto.SessionRouteTerminal, "herdr:w9:p9") {
		params[k] = v
	}
	read(t, n.call("session.close", params), unavailable(proto.SessionRouteTerminal, "herdr:w9:p9"))
	if got := h.got(); len(got) != 0 {
		t.Errorf("real pane got %v", got)
	}
}

// The pane is gone: the close confirms the disappearance and answers success; no keys or tab close are sent.
func TestCloseClaudePaneGone(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusIdle)
	h.markGone()
	read(t, n.ask("session.close", claudeID, nil), delivered)
	if got := h.got(); len(got) != 0 {
		t.Errorf("gone pane got calls: %v", got)
	}
}

// Closing a session the node has no record of and no terminal for is refused close_not_in_terminal (the current
// behavior from the management entry).
func TestCloseClaudeUnknownSession(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id := "c5555555-5555-4555-6555-777777777777"
	have := n.ask("session.close", id, nil)
	if have.code != "close_not_in_terminal" {
		t.Fatalf("close unknown session: %+v", have)
	}
}

// session.retire with close_terminal closes the Claude terminal through the same path and answers {"closed":true}.
func TestRetireClaudeWithCloseTerminal(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, finishedClaudeLines(cwd)...)
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "tab.close" {
			h.mu.Lock()
			h.agentLeft = true
			h.mu.Unlock()
		}
	})
	read(t, n.ask("session.retire", claudeID, map[string]any{"close_terminal": true}), reply{result: `{"closed":true}`})
	if got := h.typedMethods("tab.close"); len(got) != 1 {
		t.Errorf("tab.close calls %v, want one", got)
	}
}

// An idle-reclaim retire_guarded requires close_terminal; without it the terminal path refuses not_retirable and
// touches nothing.
func TestRetireGuardedClaudeRequiresCloseTerminal(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	old := time.Now().Add(-time.Hour)
	writeClaudeTranscriptAt(t, os.Getenv("HOME"), cwd, claudeID, old, finishedClaudeLines(cwd)...)
	read(t, n.ask("session.retire_guarded", claudeID, map[string]any{
		"runtime_only": false, "has_expected_rev": false, "stop_cause": proto.StopIdle,
	}), notSent("not_retirable", "guarded retire requires close_terminal"))
	if got := h.got(); len(got) != 0 {
		t.Errorf("guarded retire without close_terminal touched the terminal: %v", got)
	}
}

// A close requested while a send's agent.prompt is still in flight both succeed, and the terminal records the prompt
// before the close's first Ctrl+C. This case pins the observable call order in that interleaving. It does not prove the
// close waited on the send's input lock: while blocked on that lock the node makes no terminal or manager call, so the
// black-box entry has no signal for "the close is queued". The lock mutual exclusion itself is pinned deterministically
// at the root package by TestCloseWaitsForTheSendsWriteLock (sessionexec queue tail), which also fails when close stops
// taking the write lock.
func TestCloseClaudeAfterInFlightSend(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, finishedClaudeLines(cwd)...)
	entered := make(chan struct{})
	release := make(chan struct{})
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "agent.prompt" {
			close(entered)
			<-release
			if err := appendClaudeTranscriptE(os.Getenv("HOME"), cwd, claudeID, claudeUserLine(cwd, "race message")); err != nil {
				t.Errorf("append transcript: %v", err)
			}
		}
	})
	sent := make(chan reply, 1)
	go func() { sent <- n.ask(send, claudeID, map[string]any{"text": "race message", "client_msg_id": "m-1"}) }()
	<-entered
	closed := make(chan reply, 1)
	go func() { closed <- n.ask("session.close", claudeID, nil) }()
	// The prompt hook is still held, so the send has not released its input turn. Release it once the close request
	// has been issued; this case only asserts the terminal order that results.
	close(release)
	read(t, <-sent, delivered)
	read(t, <-closed, delivered)
	calls := h.got()
	promptAt, closeAt := -1, -1
	for i, c := range calls {
		if strings.HasPrefix(c, "agent.prompt ") {
			promptAt = i
		}
		if strings.Contains(c, `"ctrl+c"`) && closeAt < 0 {
			closeAt = i
		}
	}
	if promptAt < 0 || closeAt < 0 || promptAt > closeAt {
		t.Fatalf("calls %v: want prompt before close keys", calls)
	}
}
