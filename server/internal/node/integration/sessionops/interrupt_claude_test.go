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

// Interrupting a working Claude with an open turn presses exactly one Esc and answers ok. The transcript carries an
// open turn with assistant progress so escStops does not take the idle guard.
func TestInterruptClaudeWorkingPressesEsc(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusWorking)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeProgressLines(cwd)...)
	read(t, n.ask("session.interrupt", claudeID, nil), reply{result: `{"ok":true}`})
	want := `{"keys":["esc"],"pane_id":"` + pane + `"}`
	if got := h.typedMethods("pane.send_keys"); !slices.Equal(got, []string{want}) {
		t.Errorf("send_keys %v, want one esc %s", got, want)
	}
}

// An idle Claude whose transcript has a closed turn gets no Esc: the node answers settled/not_running and presses
// nothing. This is the #10827 guard fixed from the management entry.
func TestInterruptClaudeIdlePressesNothing(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, finishedClaudeLines(cwd)...)
	have := n.ask("session.interrupt", claudeID, nil)
	var settled struct {
		OK         bool `json:"ok"`
		Settled    bool `json:"settled"`
		NotRunning bool `json:"not_running"`
	}
	if json.Unmarshal([]byte(have.result), &settled) != nil || !settled.OK || !settled.Settled || !settled.NotRunning {
		t.Fatalf("interrupt idle: %+v", have)
	}
	if got := h.typedMethods("pane.send_keys"); len(got) != 0 {
		t.Errorf("idle interrupt pressed keys: %v", got)
	}
}

// A blocked (waiting on the user) Claude still receives Esc even with no open transcript turn.
func TestInterruptClaudeBlockedPressesEsc(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusBlocked)
	read(t, n.ask("session.interrupt", claudeID, nil), reply{result: `{"ok":true}`})
	if got := h.typedMethods("pane.send_keys"); len(got) != 1 || !strings.Contains(got[0], `"esc"`) {
		t.Errorf("blocked interrupt keys: %v", got)
	}
}

// An idle host but a dialog on screen still gets Esc (the dialog would otherwise answer the next message).
func TestInterruptClaudeIdleWithDialogPressesEsc(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, finishedClaudeLines(cwd)...)
	h.setScreen(claudeScreenFixture(t, "claude-2.1.316-danger-rm-120.txt"),
		claudeScreenFixture(t, "claude-2.1.316-danger-rm-120.txt"))
	read(t, n.ask("session.interrupt", claudeID, nil), reply{result: `{"ok":true}`})
	if got := h.typedMethods("pane.send_keys"); len(got) != 1 || !strings.Contains(got[0], `"esc"`) {
		t.Errorf("dialog interrupt keys: %v", got)
	}
}

// The pane is gone: the node still knows it as the session's, so it tries one Esc, herdr refuses it, and the interrupt
// answers that error.
func TestInterruptClaudePaneGone(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusWorking)
	h.markGone()
	have := n.ask("session.interrupt", claudeID, nil)
	if !strings.Contains(have.message, "pane not found") {
		t.Fatalf("gone pane interrupt answered %+v, want herdr's refusal", have)
	}
	want := `pane.send_keys {"keys":["esc"],"pane_id":"w1:p1"}`
	if got := h.got(); !slices.Equal(got, []string{want}) {
		t.Errorf("gone pane got %v, want the one refused Esc", got)
	}
}

// A session with no live agent, no pane and no record is answered with a plain "not running" error (the pane lookup
// fails); this pins the current behavior from the management entry.
func TestInterruptClaudeNotRunningErrors(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id := "c4444444-4444-4444-5555-666666666666"
	have := n.ask("session.interrupt", id, nil)
	if have.message == "" || have.result != "" {
		t.Fatalf("interrupt missing session: %+v", have)
	}
}

// The owner-named interrupt method is rewritten to session.interrupt with the owner marker; for a terminal Claude the
// key behavior is identical.
func TestInterruptClaudeOwnerEntrySameKey(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusWorking)
	writeClaudeTranscript(t, os.Getenv("HOME"), cwd, claudeID, claudeProgressLines(cwd)...)
	read(t, n.ask("session.owner_interrupt", claudeID, nil), reply{result: `{"ok":true}`})
	if got := h.typedMethods("pane.send_keys"); len(got) != 1 || !strings.Contains(got[0], `"esc"`) {
		t.Errorf("owner interrupt keys: %v", got)
	}
}

// A terminal route naming another pane is refused route_unavailable for interrupt (the route check happens before the
// key). Nothing is pressed on the real pane.
func TestInterruptClaudeByAnotherPane(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusWorking)
	params := map[string]any{"session_id": claudeID}
	for k, v := range leased(proto.SessionRouteTerminal, "herdr:w9:p9") {
		params[k] = v
	}
	read(t, n.call("session.interrupt", params), unavailable(proto.SessionRouteTerminal, "herdr:w9:p9"))
	if got := h.got(); len(got) != 0 {
		t.Errorf("real pane got %v", got)
	}
}

// finishedClaudeLines is a completed turn (user + assistant + turn_duration), so the transcript says the turn is closed.
func finishedClaudeLines(cwd string) []string {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cwdJSON, _ := json.Marshal(cwd)
	return []string{
		`{"type":"user","uuid":"u1","timestamp":"` + now + `","cwd":` + string(cwdJSON) + `,"message":{"role":"user","content":"hi"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"` + now + `","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","durationMs":1000}`,
	}
}
