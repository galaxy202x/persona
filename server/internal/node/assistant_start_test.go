//go:build !node_shard || node_assistant

package node

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// A launcher that exits before reading the message (its node socket gone: "no persona node") lost it: the send says
// so with what it printed, instead of answering ok and leaving the message at "Delivering" for good.
func TestAssistantSendFailsWhenTheLauncherDoesNotStart(t *testing.T) {
	fakeClaudeHome(t, "printf '\\033[31mERROR\\033[0m: gitstatus failed\\n\\n' >&2\necho 'personad launch opus: no persona node: dial unix node.sock: connect: connection refused' >&2\nexit 1\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	_, err := n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "", "")
	if err == nil {
		t.Fatal("a launcher that did not start answered ok")
	}
	if msg := err.Error(); !strings.Contains(msg, "没有启动起来") || !strings.Contains(msg, "no persona node") || strings.Contains(msg, "\x1b") {
		t.Fatalf("error: %q", msg)
	}
	n.mu.Lock()
	left := n.processes.Count()
	n.mu.Unlock()
	w63Check(t, left == 0, "the dead process is still kept")
}

// One that starts answers as before, as soon as its first line comes out.
func TestAssistantSendReturnsOnceTheProcessStarted(t *testing.T) {
	fakeClaudeHome(t, `case " $* " in *" auth status "*) echo '{"loggedIn":true}'; exit 0 ;; esac
read line
echo '{"type":"system","subtype":"init"}'
sleep 30
`)
	n := codexTestNode(t)
	withFakeHub(t, n)
	start := time.Now()
	id, err := n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "", "")
	mustErr(t, err)
	if time.Since(start) >= assistantStartWait {
		t.Fatalf("waited the whole start wait (%v) for a process that started", time.Since(start))
	}
	n.stopAssistant(id)
}

// A conversation freezes its opening instructions at creation: updating prepared instructions or CLAUDE.md
// never restarts the open process until context compaction completes, after which it adopts the current version.
func TestAssistantSendKeepsFrozenInstructionsUntilCompaction(t *testing.T) {
	fakeClaudeHome(t, "echo '{\"type\":\"system\",\"subtype\":\"init\"}'\nwhile read line; do echo '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"ok\"}'; done\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	cwd := t.TempDir()
	mustErr(t, nodeassistant.WriteAssistantInstructionFiles(cwd, "stacked_bar", "stacked_bar"))
	ctx := context.Background()
	id, err := n.assistantSend(ctx, "", cwd, "claude", "hello", nil, "", "")
	mustErr(t, err)
	defer func() { n.stopAssistant(id) }()
	f := &cliFixture{n: n}
	first := f.proc(id)
	waitFor(t, "the turn to end", func() bool { return f.turnOver(id) })
	mustErr(t, nodeassistant.WriteAssistantInstructionFiles(cwd, "ring", "ring"))
	_, err = n.assistantSend(ctx, id, "", "", "before compaction", nil, "", "")
	mustErr(t, err)
	w63Check(t, f.proc(id) == first && first.model.FixedInstructions == "stacked_bar", "restarted or altered frozen instructions before compaction")
	waitFor(t, "the turn to end", func() bool { return f.turnOver(id) })
	n.contextCompacted(id)
	_, err = n.assistantSend(ctx, id, "", "", "after compaction", nil, "", "")
	mustErr(t, err)
	p := f.proc(id)
	w63Check(t, p != first && p != nil && p.model.FixedInstructions == "ring", "did not adopt updated instructions after compaction")
}

// A process that exited while another took its conversation leaves the tables and the new answer alone; the last one clears its own.
func TestReplacedProcessLeavesItsSuccessorAlone(t *testing.T) {
	n, p, q := assistantNode(t), fakeAssistantProc("conv", 1, "", false, false), fakeAssistantProc("conv", 2, "", false, false)
	n.keeperState = newAssistantKeeper()
	p.cleaned, q.cleaned, q.exitDone = make(chan struct{}), make(chan struct{}), make(chan struct{})
	p.partial.WriteString("old answer")
	q.partial.WriteString("new answer")
	n.watchClaudeExit(p, &exec.Cmd{}, nil, func() {}, func() {}, func() { // p's cleanup is still running
		n.publishSession(q)
		n.flushPartial(q)
	})
	n.flushPartial(p)
	n.publishSession(p)
	shown := n.execution().Output().Delta("conv")
	w63Check(t, shown == "new answer" && n.processes.Session("conv") == q && n.keeperState.sessions.Has("conv", q), "the exited process took over: "+shown)
	p.stopped.Store(true)
	p.manual, q.manual, q.stdin = true, true, &stdinBuf{}
	n.exitErrors = map[string]assistantExitError{"conv": {text: "a later failure"}}
	mustErr(t, n.compactAssistantProc(context.Background(), q, time.Now()))
	n.readAssistant(p, strings.NewReader(`{"type":"result","subtype":"success"}`))
	st, _ := n.state.get("conv")
	w63Check(t, st.Compaction.Running() && n.exitErrors["conv"].text != "", "the replaced process's late result ended its successor's compaction or cleared its error")
	n.watchCodexExit(q, &codexConn{}, "", func() error { return nil }, func() {})
	w63Check(t, n.execution().Output().Delta("conv") == "" && !n.keeperState.sessions.Present("conv"), "the last process left something behind")
}
