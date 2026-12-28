package sessionops_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A working agy pane is interrupted with exactly one Escape through herdr and answers ok.
func TestInterruptAgyWorkingPressesEsc(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusWorking)
	read(t, n.ask("session.interrupt", agyRow, nil), reply{result: `{"ok":true}`})
	want := `{"keys":["escape"],"pane_id":"` + pane + `"}`
	if got := h.typedMethods("pane.send_keys"); !slices.Equal(got, []string{want}) {
		t.Errorf("send_keys %v, want one escape %s", got, want)
	}
}

// Unlike Claude Code, the agy pane path has no idle guard: an idle agy still receives one Escape.
// This pins the current behavior from the management entry.
func TestInterruptAgyIdleStillPressesEsc(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	read(t, n.ask("session.interrupt", agyRow, nil), reply{result: `{"ok":true}`})
	if got := h.typedMethods("pane.send_keys"); len(got) != 1 || !strings.Contains(got[0], `"escape"`) {
		t.Errorf("idle agy interrupt keys: %v, want one escape", got)
	}
}

// A blocked (waiting on the user) agy also gets one Escape.
func TestInterruptAgyBlockedPressesEsc(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusBlocked)
	read(t, n.ask("session.interrupt", agyRow, nil), reply{result: `{"ok":true}`})
	if got := h.typedMethods("pane.send_keys"); len(got) != 1 || !strings.Contains(got[0], `"escape"`) {
		t.Errorf("blocked agy interrupt keys: %v", got)
	}
}

// The pane is gone: the fake records the Escape before refusing with pane_not_found, and the
// interrupt answers that herdr error rather than a settled result.
func TestInterruptAgyPaneGone(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusWorking)
	h.markGone()
	have := n.ask("session.interrupt", agyRow, nil)
	if !strings.Contains(have.message, "pane not found") {
		t.Fatalf("gone pane interrupt answered %+v, want herdr refusal", have)
	}
	want := `pane.send_keys {"keys":["escape"],"pane_id":"w1:p1"}`
	if got := h.got(); !slices.Equal(got, []string{want}) {
		t.Errorf("gone pane got %v, want the one refused Escape", got)
	}
}

// A session with no agent, pane or record is a plain "not running" error, not settled.
func TestInterruptAgyNotRunningErrors(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id := "a4444444-4444-4444-8444-444444444444"
	have := n.ask("session.interrupt", id, nil)
	if have.message == "" || have.result != "" {
		t.Fatalf("interrupt missing session: %+v", have)
	}
}

// A terminal route naming another pane is refused route_unavailable and nothing is pressed.
func TestInterruptAgyByAnotherPane(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusWorking)
	params := map[string]any{"session_id": agyRow}
	for k, v := range leased(proto.SessionRouteTerminal, "herdr:w9:p9") {
		params[k] = v
	}
	read(t, n.call("session.interrupt", params), unavailable(proto.SessionRouteTerminal, "herdr:w9:p9"))
	if got := h.got(); len(got) != 0 {
		t.Errorf("real pane got %v", got)
	}
}

// The owner-named entry is rewritten to session.interrupt; for an agy pane the key is identical.
func TestInterruptAgyOwnerEntrySameKey(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusWorking)
	read(t, n.ask("session.owner_interrupt", agyRow, nil), reply{result: `{"ok":true}`})
	if got := h.typedMethods("pane.send_keys"); len(got) != 1 || !strings.Contains(got[0], `"escape"`) {
		t.Errorf("owner interrupt keys: %v", got)
	}
}

// A conversation a connected companion runtime owns is interrupted over the connection (the node
// sends session.interrupt with source/reason), and the attached fake terminal gets no Escape.
func TestInterruptAgyConnectionGoesToRuntime(t *testing.T) {
	n, h, c := agyRuntimeWithOtherPane(t, func(_ *pluginConn, _ string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	have := n.ask("session.interrupt", "agy-"+agyConvID, nil)
	if have.code != "" {
		t.Fatalf("connection interrupt: %+v", have)
	}
	asked := c.asked("session.interrupt")
	if len(asked) != 1 || !strings.Contains(asked[0], `"reason":"interrupt"`) ||
		!strings.Contains(asked[0], `"source":"rpc_interrupt"`) {
		t.Fatalf("runtime interrupt params %v, want reason/source", asked)
	}
	if got := h.got(); len(got) != 0 {
		t.Errorf("the fake pane got %v, want no herdr call", got)
	}
}

// The companion address agy-<uuid> resolves to the live pane for interrupt and presses Escape.
func TestInterruptAgyCompanionAddressGoesToPane(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusWorking)
	read(t, n.ask("session.interrupt", "agy-"+agyConvID, nil), reply{result: `{"ok":true}`})
	if got := h.typedMethods("pane.send_keys"); len(got) != 1 || !strings.Contains(got[0], `"escape"`) {
		t.Errorf("companion-address interrupt keys: %v", got)
	}
}
