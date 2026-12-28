package sessionops_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Closing a live agy pane runs the same terminal sequence as Claude: two Ctrl+C then tab.close.
func TestCloseAgyTerminalSequence(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "tab.close" {
			h.mu.Lock()
			h.agentLeft = true
			h.mu.Unlock()
		}
	})
	read(t, n.ask("session.close", agyRow, nil), delivered)
	want := []string{
		`pane.send_keys {"keys":["ctrl+c"],"pane_id":"` + pane + `"}`,
		`pane.send_keys {"keys":["ctrl+c"],"pane_id":"` + pane + `"}`,
		`tab.close {"tab_id":"w1:t1"}`,
	}
	if got := h.got(); !slices.Equal(got, want) {
		t.Errorf("terminal got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A forced close of an idle agy that is not waiting on the user is refused agent_busy and touches
// nothing.
func TestCloseAgyForceIdleRefused(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	read(t, n.ask("session.close", agyRow, map[string]any{"force": true}),
		notSent("agent_busy", "the Agent is no longer waiting for confirmation"))
	if got := h.got(); len(got) != 0 {
		t.Errorf("forced idle close touched the terminal: %v", got)
	}
}

// A forced close of a blocked (waiting) agy goes through the same sequence.
func TestCloseAgyForceBlocked(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusBlocked)
	read(t, n.ask("session.close", agyRow, map[string]any{"force": true}), delivered)
	want := []string{
		`pane.send_keys {"keys":["ctrl+c"],"pane_id":"` + pane + `"}`,
		`pane.send_keys {"keys":["ctrl+c"],"pane_id":"` + pane + `"}`,
		`tab.close {"tab_id":"w1:t1"}`,
	}
	if got := h.got(); !slices.Equal(got, want) {
		t.Errorf("terminal got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Closing by the correct terminal route is the same sequence.
func TestCloseAgyByTerminalRoute(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	params := map[string]any{"session_id": agyRow}
	for k, v := range agyRoute() {
		params[k] = v
	}
	read(t, n.call("session.close", params), delivered)
	if got := h.typedMethods("tab.close"); len(got) != 1 {
		t.Errorf("tab.close calls %v, want one", got)
	}
}

// A terminal route naming another pane is refused route_unavailable and nothing is sent.
func TestCloseAgyByAnotherPane(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	params := map[string]any{"session_id": agyRow}
	for k, v := range leased(proto.SessionRouteTerminal, "herdr:w9:p9") {
		params[k] = v
	}
	read(t, n.call("session.close", params), unavailable(proto.SessionRouteTerminal, "herdr:w9:p9"))
	if got := h.got(); len(got) != 0 {
		t.Errorf("real pane got %v", got)
	}
}

// The pane is gone before close: the close confirms the disappearance and answers success without
// keys or a tab close (the tail read is a pane.read and is not in the recorded typed calls).
func TestCloseAgyPaneGone(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	h.markGone()
	read(t, n.ask("session.close", agyRow, nil), delivered)
	if got := h.got(); len(got) != 0 {
		t.Errorf("gone pane got calls: %v", got)
	}
}

// Closing a session with no record and no terminal is refused close_not_in_terminal.
func TestCloseAgyUnknownSession(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id := "a5555555-5555-4555-8555-555555555555"
	if have := n.ask("session.close", id, nil); have.code != "close_not_in_terminal" {
		t.Fatalf("close unknown agy session: %+v", have)
	}
}

// session.retire with close_terminal closes the agy terminal and answers {"closed":true}.
func TestRetireAgyWithCloseTerminal(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "tab.close" {
			h.mu.Lock()
			h.agentLeft = true
			h.mu.Unlock()
		}
	})
	read(t, n.ask("session.retire", agyRow, map[string]any{"close_terminal": true}), reply{result: `{"closed":true}`})
	if got := h.typedMethods("tab.close"); len(got) != 1 {
		t.Errorf("tab.close calls %v, want one", got)
	}
}

// Closing the companion address agy-<uuid> while a terminal pane has the conversation open is
// refused agy_in_terminal: the close must target the pane-derived row, and nothing is sent.
func TestCloseAgyCompanionIDWhilePaneOpen(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	have := n.ask("session.close", "agy-"+agyConvID, nil)
	if have.code != "agy_in_terminal" || have.data != `{"delivered":"none"}` {
		t.Fatalf("companion-id close: %+v", have)
	}
	if got := h.got(); len(got) != 0 {
		t.Errorf("companion-id close touched the pane: %v", got)
	}
}

// A conversation a connected companion runtime owns is closed over the connection with
// source/reason, and the attached fake terminal receives no call.
func TestCloseAgyConnectionGoesToRuntime(t *testing.T) {
	n, h, c := agyRuntimeWithOtherPane(t, func(_ *pluginConn, _ string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	have := n.ask("session.close", "agy-"+agyConvID, nil)
	read(t, have, delivered)
	asked := c.asked("session.close")
	if len(asked) != 1 || !strings.Contains(asked[0], `"reason":"close"`) ||
		!strings.Contains(asked[0], `"source":"session_close"`) {
		t.Fatalf("runtime close params %v, want reason/source", asked)
	}
	if got := h.got(); len(got) != 0 {
		t.Errorf("the fake pane got %v, want no herdr call", got)
	}
}
