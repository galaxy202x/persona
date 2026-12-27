package node

import (
	"context"
	"errors"
	"os"
	"slices"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// A turn whose end the node never saw (#14351). A conversation's row says working while its process works
// (assistantSessions: busy, or a round's process that has not settled), and everything that waits for the
// conversation reads that row: the manager holds the messages other conversations send it until the row stops saying
// working (assistant/conversations.go drainRelays), and a deployment waits for the main conversation to be idle. The
// stream's lines are what clear it (readAssistant: the turn's result; commandLifecycle), and a line that never comes or
// comes in an order the node does not expect leaves working behind for good: the main conversation once said working
// for hours with no turn running, and its next turn's result was what ended it.
//
// So the row is checked against what runs, where it is computed, rather than by everyone who reads it. A Claude Code
// process that has said it works and then printed nothing for DefaultStaleTurnQuiet is looked at, at most every
// DefaultStaleTurnRecheck: when Claude Code's own record of the process (sessions/<pid>.json, which it rewrites as each
// turn starts and ends) has said idle for as long, and the transcript's last message ends a turn (an assistant line
// that stopped for anything but a tool call), the turn is over: busy is cleared, and so are the messages it still
// seemed to hold, as an idle Claude Code takes every message it queued at once. Both have to say so: a tool that runs
// for an hour prints nothing either, but its transcript ends on the tool call. Nothing is changed while it has
// background tasks, a compaction, or a model recovery in flight: those keep their own ends.

// claudeSessionFileTurn reads p's sessions/<pid>.json in the config directories Claude Code writes to (claudebg.go),
// the one of this process only (sameProcess: a pid can be reused).
func (n *Node) claudeSessionFileTurn(p *assistantProc) (string, time.Time, bool) {
	return nodeassistant.ClaudeSessionFileTurn(w12ClaudeFileDeps{n: n, p: p})
}

// staleWorkingLocked: p says it works only for a turn or a held message, nothing that ends on its own line (p.mu held).
func (p *assistantProc) staleWorkingLocked() bool {
	return nodeassistant.StaleWorking(p.busy, slices.ContainsFunc(p.written, p.holdsLocked), p.compacting, p.manual, len(p.tasks))
}

// reconcileStaleTurn ends p's turn when the node missed its end (see above): true when it did.
func (n *Node) reconcileStaleTurn(p *assistantProc) bool {
	return n.reconcileStaleTurnWith(p, nodeassistant.DefaultStaleTurnTiming(), (*Node).claudeSessionFileTurn)
}

func (n *Node) reconcileStaleTurnWith(p *assistantProc, timing nodeassistant.StaleTurnTiming, claudeTurn func(*Node, *assistantProc) (string, time.Time, bool)) bool {
	if p == nil || !p.alive() {
		return false
	}
	if p.agent == "codex" && p.cx != nil {
		n.maybeProbeStaleCodexTurn(p, timing)
		return false
	}
	if p.agent != "claude" {
		return false
	}
	n.mu.Lock()
	_, recovering := n.recoveryReg().Get(p.id)
	n.mu.Unlock()
	now := time.Now()
	p.mu.Lock()
	anyWorking, staleWorking := p.workingLocked(), p.staleWorkingLocked()
	quiet := p.quiet()
	reason := nodeassistant.StaleProbeRejection(
		anyWorking, staleWorking, recovering, len(p.tasks), quiet, now, p.staleLooked, timing,
	)
	if reason == nodeassistant.StaleAllowed {
		p.staleLooked = now
	}
	out := p.lastOut.Load()
	p.mu.Unlock()
	if reason != nodeassistant.StaleAllowed {
		nodeassistant.LogStaleRejection(p.id, reason, quiet, n.logf)
		return false
	}
	status, since, ok := claudeTurn(n, p)
	if reason := nodeassistant.ClaudeEvidenceRejection(status, since, now, ok, timing, p.id, n.transcriptPath); reason != nodeassistant.StaleAllowed {
		nodeassistant.LogStaleRejection(p.id, reason, quiet, n.logf)
		return false
	}
	p.mu.Lock()
	if !p.alive() || p.lastOut.Load() != out || p.reading.Load() > 0 || !p.staleWorkingLocked() {
		p.mu.Unlock() // it printed meanwhile, or something of its own began
		nodeassistant.LogStaleRejection(p.id, nodeassistant.StaleStateChanged, quiet, n.logf)
		return false
	}
	busy, held := p.busy, len(p.written)
	p.busy, p.written = false, nil
	quiet = p.quiet()
	p.mu.Unlock()
	n.logf("assistant %s: working (busy %v, %d messages held) with nothing printed for %s, but Claude Code says %s since %s and the transcript's turn ended: the turn is over",
		short(p.id), busy, held, quiet.Round(time.Second), status, since.UTC().Format(time.RFC3339))
	return true
}

type staleCodexTurn struct {
	id  string
	out int64
}

// maybeProbeStaleCodexTurn schedules read-only reconciliation. A separate
// recovery step can recycle a timed-out process once its inventory is known empty.
func (n *Node) maybeProbeStaleCodexTurn(p *assistantProc, timing nodeassistant.StaleTurnTiming) {
	n.mu.Lock()
	p.mu.Lock()
	p.cx.mu.Lock()
	now := time.Now()
	due := nodeassistant.StaleCheckDue(n.canReconcileCodexTurnLocked(p) && !p.staleProbing && n.execution().Input().Idle(p.id, 0), p.quiet(), now, p.staleLooked, timing)
	turn := staleCodexTurn{id: p.cx.turnID, out: p.lastOut.Load()}
	if due {
		p.staleLooked = now
		p.staleProbing = true
	}
	p.cx.mu.Unlock()
	p.mu.Unlock()
	n.mu.Unlock()
	if due {
		go n.probeStaleCodexTurnWith(p, turn, timing)
	}
}

func (n *Node) canReconcileCodexTurnLocked(p *assistantProc) bool {
	return nodeassistant.CanReconcileCodexTurn(
		n.processes.Session(p.id) == p,
		n.recoveryReg().Lookup(p.id) != nil,
		p.alive(),
		p.stopped.Load(),
		p.busy,
		p.compacting,
		p.manual,
		len(p.cx.asks),
		int(p.reading.Load()),
		slices.ContainsFunc(p.written, p.holdsLocked),
	)
}

func (n *Node) probeStaleCodexTurn(p *assistantProc, turn staleCodexTurn) {
	n.probeStaleCodexTurnWith(p, turn, nodeassistant.DefaultStaleTurnTiming())
}

func (n *Node) probeStaleCodexTurnWith(p *assistantProc, turn staleCodexTurn, timing nodeassistant.StaleTurnTiming) {
	defer func() {
		p.mu.Lock()
		p.staleProbing = false
		p.mu.Unlock()
	}()
	probeCtx, cancel := context.WithTimeout(context.Background(), timing.ProbeTimeout())
	var (
		inProgress bool
		err        error
	)
	if p == nil || p.cx == nil {
		err = errors.New("no codex connection")
	} else {
		inProgress, err = nodeassistant.CodexThreadInProgress(w12CodexThreadDeps{c: p.cx}, probeCtx)
	}
	cancel()

	decision := nodeassistant.ClassifyCodexProbeOutcome(inProgress, err, p.quiet(), timing)
	switch {
	case decision.Reconcile():
		n.reconcileQuietCodexTurnWith(p, turn, timing)
	case decision.Recycle():
		n.recycleQuietCodexTurnWith(p, turn, timing)
	case decision.LogError():
		n.logf("assistant codex %s: thread/read failed during stale-turn probe: %s", short(p.id), redactCheck(err.Error()))
	}
}

func (n *Node) reconcileQuietCodexTurn(p *assistantProc, turn staleCodexTurn) {
	n.reconcileQuietCodexTurnWith(p, turn, nodeassistant.DefaultStaleTurnTiming())
}

func (n *Node) reconcileQuietCodexTurnWith(p *assistantProc, turn staleCodexTurn, timing nodeassistant.StaleTurnTiming) {
	unlock, ok := n.execution().Writes().TryTake(p.id)
	if !ok {
		return
	}
	defer unlock()
	if !n.withQuietCodexTurn(p, turn, timing, func() bool {
		p.finishQuietCodexTurnLocked()
		return true
	}) {
		return
	}
	p.cx.requestTaskSync()
	n.logf("assistant codex %s: thread/read confirmed the quiet turn ended", short(p.id))
	n.emitDelta(p.id, "")
	n.notifySessions()
}

func (n *Node) recycleQuietCodexTurn(p *assistantProc, turn staleCodexTurn) {
	n.recycleQuietCodexTurnWith(p, turn, nodeassistant.DefaultStaleTurnTiming())
}

func (n *Node) recycleQuietCodexTurnWith(p *assistantProc, turn staleCodexTurn, timing nodeassistant.StaleTurnTiming) {
	const timeoutText = "Codex turn timed out after inactivity"
	ctx, cancel := context.WithTimeout(context.Background(), timing.ProbeTimeout())
	defer cancel()
	if !p.cx.syncTasks(ctx) {
		return
	}
	unlock, ok := n.execution().Writes().TryTake(p.id)
	if !ok {
		return
	}
	defer unlock()
	if !n.withQuietCodexTurn(p, turn, timing, func() bool {
		if p.quiet() < timing.CodexTimeout() || !p.tasksEmptyLocked() {
			return false
		}
		p.finishQuietCodexTurnLocked()
		p.invalidateUpdateTasksLocked()
		n.takeAssistantLocked(p.id)
		return true
	}) {
		return
	}
	n.retireAuthority(true, p, false) // withQuietCodexTurn released n and p; k alone is lock-order safe (#33387)
	p.stop()
	n.rememberAssistantExitError(p.id, timeoutText, proto.TurnErrorTransient, nil)
	n.clearTasks(p.id)
	n.logf("assistant codex %s: thread/read timed out after %s of inactivity; recycled process with empty background inventory",
		short(p.id), p.quiet().Round(time.Second))
	n.emitDelta(p.id, "")
	n.notifySessions()
}

func (n *Node) withQuietCodexTurn(p *assistantProc, turn staleCodexTurn, timing nodeassistant.StaleTurnTiming, commit func() bool) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cx.mu.Lock()
	defer p.cx.mu.Unlock()
	return n.canReconcileCodexTurnLocked(p) && p.cx.turnID == turn.id && p.lastOut.Load() == turn.out &&
		p.quiet() >= timing.Quiet() && n.execution().Input().CommitIdle(p.id, commit)
}

func (p *assistantProc) finishQuietCodexTurnLocked() {
	if p.cx.turnID != "" {
		p.cx.endedTurnID = p.cx.turnID
		p.cx.turnID = ""
	}
	p.busy, p.written = false, nil
	p.partial.Reset()
	p.lastActive = time.Now()
}

// ---- W12-2 adapters merged from assistant_w12_2_stale_forward.go ----

// Wave 12-2 adapters for the stale-turn cores moved into
// internal/node/assistant. The codexConn mutex/call transport and the Node
// config/file parsers stay in the root; these adapters expose them through
// the narrow CodexThreadDeps and ClaudeSessionFileDeps ports.

type w12CodexThreadDeps struct{ c *codexConn }

func (d w12CodexThreadDeps) ConnLock()   { d.c.mu.Lock() }
func (d w12CodexThreadDeps) ConnUnlock() { d.c.mu.Unlock() }

func (d w12CodexThreadDeps) ThreadAndTurn() (thread, turnID string) {
	return d.c.threadID, d.c.turnID
}

func (d w12CodexThreadDeps) Call(ctx context.Context, method string, params any, out any) error {
	return d.c.call(ctx, method, params, out)
}

type w12ClaudeFileDeps struct {
	n *Node
	p *assistantProc
}

func (d w12ClaudeFileDeps) ProcessPID() int {
	d.p.mu.Lock()
	defer d.p.mu.Unlock()
	if d.p.cmd != nil && d.p.cmd.Process != nil {
		return d.p.cmd.Process.Pid
	}
	return 0
}

func (d w12ClaudeFileDeps) ClaudeConfigDirs() []string {
	return d.n.claudeConfigDirs()
}

func (d w12ClaudeFileDeps) ParseSessionFile(path string, info os.FileInfo) (status, procStart string, updatedAt int64, ok bool) {
	c, parsed := d.n.cfiles.parse(path, info)
	if !parsed {
		return "", "", 0, false
	}
	return c.Status, c.ProcStart, c.StatusUpdatedAt, true
}

func (d w12ClaudeFileDeps) SameClaudeProcess(pid int, procStart string) bool {
	return sameProcess(pid, claudeFileStart(procStart))
}

var _ nodeassistant.CodexThreadDeps = w12CodexThreadDeps{}
var _ nodeassistant.ClaudeSessionFileDeps = w12ClaudeFileDeps{}
