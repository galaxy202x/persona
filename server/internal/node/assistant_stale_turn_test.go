//go:build !node_shard || node_assistant

package node

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// A turn whose end the node missed (#14351, assistant_stale_turn.go): the row is checked against Claude Code's own
// record and the transcript where it is computed (assistantSessions), so every reader of it (the relay drain, a
// deployment waiting for the main conversation) sees the turn over.

const staleTurnID = "14351000-aaaa-4bbb-8ccc-000000014351"

func writeStaleSessionRecord(t *testing.T, claudeDir, status string, since time.Time) {
	t.Helper()
	if status == "" {
		return
	}
	body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"kind":"interactive","entrypoint":"sdk-cli","status":%q,"statusUpdatedAt":%d}`,
		os.Getpid(), staleTurnID, status, since.Truncate(time.Millisecond).UnixMilli())
	writeFile(t, filepath.Join(claudeDir, "sessions", fmt.Sprintf("%d.json", os.Getpid())), body)
}

// staleTurnNodeWithSince is a node with conversation staleTurnID running in p, said busy and quiet for longer than
// DefaultStaleTurnQuiet, its transcript ending on the lines given, and Claude Code's sessions/<pid>.json saying status
// since the supplied timestamp.
func staleTurnNodeWithSince(t *testing.T, status string, since time.Time, lines ...string) (*Node, *assistantProc) {
	t.Helper()
	n := assistantNode(t)
	claudeDir := filepath.Join(n.home, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	writeFile(t, writeAssistantTranscript(t, n.home, staleTurnID), strings.Join(lines, "\n")+"\n")
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	p := &assistantProc{id: staleTurnID, agent: "claude", cmd: &exec.Cmd{Process: self}, exited: make(chan struct{}), busy: true,
		born: time.Now().Add(-time.Hour)}
	p.lastOut.Store(int64(10 * time.Minute)) // its last line 50 minutes ago
	n.processes.Register(staleTurnID, "", p)
	if since.IsZero() {
		since = p.born.Add(time.Duration(p.lastOut.Load()))
	}
	writeStaleSessionRecord(t, claudeDir, status, since)
	return n, p
}

func staleTurnNode(t *testing.T, status string, lines ...string) (*Node, *assistantProc) {
	t.Helper()
	return staleTurnNodeWithSince(t, status, time.Time{}, lines...)
}

const (
	staleUser     = `{"type":"user","uuid":"u1","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`
	staleEnded    = `{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`
	staleToolCall = `{"type":"assistant","uuid":"a2","parentUuid":"u1","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1"}]}}`
	staleTrailer  = `{"type":"system","subtype":"stop_hook_summary"}` + "\n" + `{"type":"last-prompt"}` + "\n" + `{"type":"cost-state"}`
)

func rowStatus(t *testing.T, n *Node, id string) string {
	t.Helper()
	for _, s := range n.assistantSessions() {
		if s.SessionID == id {
			return s.Status
		}
	}
	t.Fatalf("no row for %s", id)
	return ""
}

// The main conversation's turn ended (its transcript ends on the answer, then Claude Code's bookkeeping lines) and Claude
// Code says idle, but the node never saw the turn's end: the row says done, and the process is no longer busy.
func TestAStaleTurnIsOverWhenClaudeCodeSaysIdle(t *testing.T) {
	n, p := staleTurnNode(t, "idle", staleUser, staleEnded, staleTrailer)
	if got := rowStatus(t, n, staleTurnID); got != proto.StatusDone {
		t.Fatalf("status %q, want done: the turn ended", got)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.busy {
		t.Fatal("the process is still busy")
	}
}

func TestANewClaudeTurnGetsItsOwnStaleWindow(t *testing.T) {
	cwd := t.TempDir()
	n, p := staleTurnNode(t, "idle", fmt.Sprintf(`{"type":"system","cwd":%q}`, cwd), staleUser, staleEnded)
	// Keep profile selection inside the fixture so the send can reuse the process without probing a launcher.
	n.sessionScope = &nodeSessionScope{dir: cwd, claude: filepath.Join(n.home, ".claude")}
	p.busy = false
	p.cwd, p.launcher, p.mode = cwd, "claude", proto.ModeDefault
	p.model.ConfigDir = n.sessionScope.claude
	p.fingerprint = n.executionFingerprint(p.launcher, p.model)
	n.state.put(p.id, sessionState{Launcher: p.launcher, Cwd: cwd})
	stdin := &fakeClaudeIn{p: p}
	p.stdin = stdin

	const message = "a new question"
	if _, err := n.assistantSend(t.Context(), p.id, cwd, p.launcher, message, nil, p.mode, ""); err != nil {
		t.Fatal(err)
	}
	if lines := stdin.userLines(); len(lines) != 1 || lines[0].text != message {
		t.Fatalf("stdin got %+v, want one message %q", lines, message)
	}
	if got := rowStatus(t, n, p.id); got != proto.StatusWorking || len(p.written) != 1 {
		t.Fatalf("just sent: status %q, %d messages held, want working with one message held", got, len(p.written))
	}

	// Advance the silence interval without producing output or waiting on the wall clock.
	p.lastOut.Add(-int64(nodeassistant.DefaultStaleTurnQuiet))
	if got := rowStatus(t, n, p.id); got != proto.StatusDone || len(p.written) != 0 {
		t.Fatalf("after the stale window: status %q, %d messages held, want done with no messages held", got, len(p.written))
	}
}

// A message Claude Code said it queued and then said nothing more of keeps a round's process from settling (workingLocked):
// an idle Claude Code holds no queued message, so the row settles too.
func TestAStaleHeldMessageIsDroppedWhenClaudeCodeSaysIdle(t *testing.T) {
	n, p := staleTurnNode(t, "idle", staleUser, staleEnded)
	p.mu.Lock()
	p.busy, p.round, p.lifecycle = false, true, true
	p.written = []assistantInput{{id: "w1", text: "relayed", queued: true, at: time.Now().Add(-time.Hour)}}
	p.mu.Unlock()
	if got := rowStatus(t, n, staleTurnID); got != proto.StatusDone {
		t.Fatalf("status %q, want done", got)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.written) != 0 || p.workingLocked() {
		t.Fatalf("still holds %+v", p.written)
	}
}

// What keeps the turn: a tool that runs long prints nothing either (its transcript ends on the call), Claude Code saying
// busy, no record of the process, a recent idle, background tasks, a compaction, a model recovery, output meanwhile.
func TestAQuietTurnStaysWorkingUnlessItEnded(t *testing.T) {
	cases := []struct {
		name, status string
		lines        []string
		setup        func(n *Node, p *assistantProc)
	}{
		{"tool call running", "idle", []string{staleUser, staleToolCall}, nil},
		{"prompt not answered", "idle", []string{staleEnded, staleUser}, nil},
		{"claude code busy", "busy", []string{staleUser, staleEnded}, nil},
		{"claude code waiting", "waiting", []string{staleUser, staleEnded}, nil},
		{"no record", "", []string{staleUser, staleEnded}, nil},
		{"no message line", "idle", []string{staleTrailer}, nil},
		{"printed recently", "idle", []string{staleUser, staleEnded}, func(_ *Node, p *assistantProc) { p.printed() }},
		{"background tasks", "idle", []string{staleUser, staleEnded}, func(_ *Node, p *assistantProc) { p.tasks = []string{"a monitor"} }},
		{"compacting", "idle", []string{staleUser, staleEnded}, func(_ *Node, p *assistantProc) { p.compacting = true }},
		{"model recovery", "idle", []string{staleUser, staleEnded}, func(n *Node, p *assistantProc) { n.recoveryReg().Set(p.id, &assistantTurnRecovery{}) }},
		{"exited", "idle", []string{staleUser, staleEnded}, func(_ *Node, p *assistantProc) { close(p.exited) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n, p := staleTurnNode(t, c.status, c.lines...)
			if c.setup != nil {
				c.setup(n, p)
			}
			if n.reconcileStaleTurn(p) {
				t.Fatal("the turn was taken for over")
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if !p.busy {
				t.Fatal("busy was cleared")
			}
		})
	}
}

// Claude Code's idle has to have lasted: one written a moment ago may be a turn's end whose result is still in the pipe.
func TestARecentIdleKeepsTheTurn(t *testing.T) {
	n, p := staleTurnNodeWithSince(t, "idle", time.Now(), staleUser, staleEnded)
	if n.reconcileStaleTurn(p) {
		t.Fatal("a fresh idle ended the turn")
	}
}

// A process is looked at once per DefaultStaleTurnRecheck, not on every list (the list is built every second).
func TestAStaleTurnIsLookedAtOncePerRecheck(t *testing.T) {
	n, p := staleTurnNode(t, "busy", staleUser, staleEnded)
	looks := 0
	check := func(*Node, *assistantProc) (string, time.Time, bool) {
		looks++
		return "busy", time.Now().Add(-time.Hour), true
	}
	for range 5 {
		n.reconcileStaleTurnWith(p, nodeassistant.DefaultStaleTurnTiming(), check)
	}
	if looks != 1 {
		t.Fatalf("looked %d times, want once", looks)
	}
}

// Claude Code's record of the process is its own sessions/<pid>.json, with the status and when it was written.
func TestClaudeSessionFileTurnReadsTheProcessRecord(t *testing.T) {
	n, p := staleTurnNode(t, "")
	if _, _, ok := n.claudeSessionFileTurn(p); ok {
		t.Fatal("a record with no file")
	}
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	writeStaleSessionRecord(t, filepath.Join(n.home, ".claude"), "idle", at)
	status, since, ok := n.claudeSessionFileTurn(p)
	if !ok || status != "idle" || !since.Equal(at) {
		t.Fatalf("got %q %v %v, want idle since %v", status, since, ok, at)
	}
	if _, _, ok := n.claudeSessionFileTurn(&assistantProc{cmd: &exec.Cmd{}}); ok {
		t.Fatal("a process with no pid has a record")
	}
}

func TestStaleTurnRejectionLogs(t *testing.T) {
	n := assistantNode(t)
	var logs strings.Builder
	n.logger.SetOutput(&logs)
	p := &assistantProc{id: newUUID(), agent: "claude", born: time.Now().Add(-time.Hour)}
	path := writeAssistantTranscript(t, n.home, p.id)
	writeFile(t, path, staleEnded)
	n.setPath(p.id, path)
	check := func(want string) {
		t.Helper()
		logs.Reset()
		ended := n.reconcileStaleTurnWith(p, nodeassistant.DefaultStaleTurnTiming(), func(*Node, *assistantProc) (string, time.Time, bool) {
			p.printed()
			return "idle", p.born, true
		})
		if ended || (want == "" && logs.Len() != 0) || (want != "" && !strings.Contains(logs.String(), "reason="+want+" ")) {
			t.Fatalf("ended=%v, logs=%q, want %q", ended, logs.String(), want)
		}
	}
	check("") // idle
	p.busy, p.born = true, time.Now()
	check("") // healthy turn
	p.born = p.born.Add(-time.Hour)
	n.recoveryReg().Set(p.id, &assistantTurnRecovery{})
	check("recovering")
	n.recoveryReg().Delete(p.id)
	check("state_changed")
	p.lastOut.Store(0)
	check("") // recheck cooldown
}
