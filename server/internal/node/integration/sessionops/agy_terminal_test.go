package sessionops_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Agy pane fixtures. An agy session in a herdr pane is keyed by the pane-derived row id
// "agy-<pane>" (light.OtherSessionID); the conversation UUID is reported in agent_session with
// the herdr antigravity_cli source. The companion/runtime address is "agy-<conversation-uuid>".
const (
	agyConvID = "11111111-2222-4333-8444-555555555555"
	agyRow    = "agy-w1-p1"
)

// agyTerminal starts a node with the fake herdr reporting one agy pane bound to agyConvID.
func agyTerminal(t *testing.T, status string) (*testNode, *terminal, string) {
	t.Helper()
	n := startNodeWith(t, nil, nil)
	// Do not let an ambient Antigravity config dir redirect the transcript root.
	n.t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	h := n.listenTerminal()
	home := os.Getenv("HOME")
	cwd := filepath.Join(home, "agy-proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	h.configureAgy(agyConvID, status, cwd)
	n.configure()
	n.untilRow("the agy pane row", agyRow, func(row proto.Session) bool {
		return row.PaneID == pane && row.Agent == "agy"
	})
	return n, h, cwd
}

// agyTranscriptPath is the brain transcript the node watches for agy delivery confirmation.
func agyTranscriptPath(home, conv string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli", "brain", conv,
		".system_generated", "logs", "transcript.jsonl")
}

// writeAgyTranscript seeds one old USER_INPUT line so the watch starts at end-of-file.
func writeAgyTranscript(t *testing.T, home, conv string) string {
	t.Helper()
	p := agyTranscriptPath(home, conv)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"<USER_REQUEST>\nearlier\n</USER_REQUEST>"}` + "\n"
	if err := os.WriteFile(p, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// appendAgyUserInputE appends a native USER_INPUT line carrying text with the current timestamp.
// It is safe to call from the fake server's goroutine.
func appendAgyUserInputE(path, text string) error {
	line := fmt.Sprintf(`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\n%s\n</USER_REQUEST>"}`+"\n",
		time.Now().UTC().Format(time.RFC3339Nano), text)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(line)
	return err
}

// confirmAgyPrompt appends the matching USER_INPUT when the fake receives agent.prompt, so the
// send's transcript watch confirms delivery.
func confirmAgyPrompt(h *terminal, t *testing.T, path, text string) {
	t.Helper()
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "agent.prompt" {
			if err := appendAgyUserInputE(path, text); err != nil {
				t.Errorf("append agy transcript: %v", err)
			}
		}
	})
}

// agyRoute is the manager's terminal route to the fake pane.
func agyRoute() map[string]any { return claudeRoute() }

// connectAgyRuntime connects a fake Antigravity companion runtime and lists the companion
// address agy-<conv> as an idle session. It returns the connection the node sends calls to.
func connectAgyRuntime(t *testing.T, n *testNode, conv string, answer func(*pluginConn, string, json.RawMessage) (any, error)) *pluginConn {
	t.Helper()
	id := "agy-" + conv
	c := n.connect(plugin{id: "agy", caps: map[string]bool{"send": true, "interrupt": true, "close": true}, answer: answer})
	c.lists(id, proto.StatusIdle, 1)
	return c
}

// agyOtherConvID is a conversation different from the runtime-owned agyConvID, used so a live
// pane reporting it does not claim the runtime session and reroute its calls to herdr.
const agyOtherConvID = "33333333-3333-4333-8333-333333333333"

// agyRuntimeWithOtherPane attaches the fake herdr (reporting a different agy conversation on its
// pane) and then connects the companion runtime owning agyConvID. The terminal stays observable so
// a "nothing reached the pane" assertion is not vacuous.
func agyRuntimeWithOtherPane(t *testing.T, answer func(*pluginConn, string, json.RawMessage) (any, error)) (*testNode, *terminal, *pluginConn) {
	t.Helper()
	n := startNodeWith(t, nil, nil)
	n.t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	h := n.listenTerminal()
	cwd := filepath.Join(os.Getenv("HOME"), "agy-other")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	h.configureAgy(agyOtherConvID, proto.StatusIdle, cwd)
	n.configure()
	n.untilRow("the other agy pane", agyRow, func(row proto.Session) bool {
		return row.PaneID == pane && row.Agent == "agy"
	})
	c := connectAgyRuntime(t, n, agyConvID, answer)
	return n, h, c
}
