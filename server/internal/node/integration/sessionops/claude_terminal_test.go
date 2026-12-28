package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// claudeID is the session id the fake Claude Code agent reports.
const claudeID = "c2222222-3333-4444-5555-666666666666"

// claudeScreenFixture reads one of the repository's Claude Code screen fixtures.
func claudeScreenFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "screen", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// claudeProjectDir is the <home>/.claude/projects/<slug(cwd)> directory Claude writes transcripts to.
func claudeProjectDir(home, cwd string) string {
	var b strings.Builder
	for _, r := range cwd {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return filepath.Join(home, ".claude", "projects", b.String())
}

// writeClaudeTranscript writes lines to the session's Claude transcript, creating the project directory.
func writeClaudeTranscript(t *testing.T, home, cwd, id string, lines ...string) {
	t.Helper()
	writeClaudeTranscriptAt(t, home, cwd, id, time.Now(), lines...)
}

// writeClaudeTranscriptAt writes lines and sets the file mtime to at.
func writeClaudeTranscriptAt(t *testing.T, home, cwd, id string, at time.Time, lines ...string) {
	t.Helper()
	dir := claudeProjectDir(home, cwd)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

// appendClaudeTranscript appends lines to the session's Claude transcript.
func appendClaudeTranscript(t *testing.T, home, cwd, id string, lines ...string) {
	t.Helper()
	if err := appendClaudeTranscriptE(home, cwd, id, lines...); err != nil {
		t.Fatal(err)
	}
}

// appendClaudeTranscriptE is appendClaudeTranscript without t.Fatal, so a hook running on the fake server's goroutine
// can report the failure with t.Errorf instead of calling FailNow off the test goroutine.
func appendClaudeTranscriptE(home, cwd, id string, lines ...string) error {
	dir := claudeProjectDir(home, cwd)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(strings.Join(lines, "\n") + "\n")
	return err
}

// claudeUserLine is a transcript user line carrying text, as Claude Code writes it.
func claudeUserLine(cwd, text string) string {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cwdJSON, _ := json.Marshal(cwd)
	textJSON, _ := json.Marshal(text)
	return `{"type":"user","timestamp":"` + now + `","cwd":` + string(cwdJSON) +
		`,"message":{"role":"user","content":` + string(textJSON) + `}}`
}

// claudeEnqueueLine is a queue-operation enqueue line Claude writes when a message joins its own queue.
func claudeEnqueueLine(id, text string) string {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	textJSON, _ := json.Marshal(text)
	return `{"type":"queue-operation","operation":"enqueue","timestamp":"` + now + `","sessionId":"` + id +
		`","content":` + string(textJSON) + `}`
}

// claudeProgressLines is an open turn with assistant progress, so a steer is allowed.
func claudeProgressLines(cwd string) []string {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cwdJSON, _ := json.Marshal(cwd)
	return []string{
		`{"type":"user","uuid":"u1","timestamp":"` + now + `","cwd":` + string(cwdJSON) + `,"message":{"role":"user","content":"work"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"` + now + `","message":{"role":"assistant","content":[{"type":"text","text":"working on it"}]}}`,
	}
}

// claudeTerminal starts a fake herdr pane reporting one Claude Code session, with the empty composer screen.
func claudeTerminal(t *testing.T, status string) (*testNode, *terminal, string) {
	t.Helper()
	return claudeTerminalWithState(t, status, nil)
}

// claudeTerminalWithState is claudeTerminal with manager-saved session state.
func claudeTerminalWithState(t *testing.T, status string, saved map[string]any) (*testNode, *terminal, string) {
	t.Helper()
	n := startNodeWith(t, nil, saved)
	h := n.listenTerminal()
	home := os.Getenv("HOME")
	cwd := filepath.Join(home, "proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	h.setScreen(claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"),
		claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi"))
	h.configureClaude(claudeID, status, cwd)
	n.configure()
	n.untilRow("the Claude session in its pane", claudeID, func(row proto.Session) bool {
		return row.PaneID == pane && row.Agent == "claude"
	})
	return n, h, cwd
}

// claudeRoute is the manager's terminal route to the fake pane.
func claudeRoute() map[string]any { return leased(proto.SessionRouteTerminal, "herdr:"+pane) }

// typedMethods returns the recorded herdr requests of the named methods.
func (h *terminal) typedMethods(method string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	prefix := method + " "
	for _, call := range h.typed {
		if strings.HasPrefix(call, prefix) {
			out = append(out, strings.TrimPrefix(call, prefix))
		}
	}
	return out
}
