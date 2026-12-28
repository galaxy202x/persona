package sessionops_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A message to a TRAE CLI goes into its pane once: through the host's prompt, or as a paste and one Enter when the host
// calls the agent blocked over an input box that is free. It counts as sent only once the box let go of it.
func TestSendTraexInItsPane(t *testing.T) {
	const id = "d4444444-3333-4444-5555-666666666666"
	const typed = `agent.prompt {"target":"` + pane + `","text":"hi"}`
	box := func(draft string) string { return "\n› " + draft + "\n\n  gpt-5 high · ~/w\n" }
	for _, c := range []struct {
		name    string
		blocked bool
		submit  string // the call after which the box still shows the message for two looks
		want    []string
	}{
		{"the host's prompt", false, "agent.prompt", []string{typed}},
		{"the host calls it blocked", true, "pane.send_keys", []string{typed,
			`pane.send_text {"pane_id":"` + pane + `","text":"\u001b[200~hi\u001b[201~"}`,
			`pane.send_keys {"keys":["enter"],"pane_id":"` + pane + `"}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := startNode(t, nil)
			h := n.listenTerminal()
			h.configureTraex(id)
			n.configure()
			n.untilRow("the TRAE CLI in its pane", id, func(row proto.Session) bool { return row.PaneID == pane })
			if c.blocked {
				h.setError("agent.prompt", "agent_blocked", "agent is waiting for user input")
			}
			looks := -1 // since the message was submitted
			h.setBeforeAnswer(func(method string, _ json.RawMessage) {
				h.mu.Lock()
				defer h.mu.Unlock()
				switch {
				case method == "pane.send_text":
					h.screen = box("hi")
				case method == c.submit:
					h.screen, looks = box("hi"), 0
				case method == "pane.read" && looks >= 0:
					if looks++; looks == 2 {
						h.screen = box("")
					}
				}
			})
			read(t, n.ask(send, id, message("m-1")), delivered)
			if got := h.got(); !slices.Equal(got, c.want) {
				t.Errorf("the pane got %s, want %s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if looks < 3 {
				t.Errorf("answered after %d looks at the box, want it seen empty", looks)
			}
		})
	}
}
