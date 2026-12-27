package node

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// assistantIdleTimeout: how long an idle process is kept, unless the main conversation's release policy says otherwise
// (nodeassistant.ReleaseWindow).
const assistantIdleTimeout = nodeassistant.IdleTimeout

// assistantReleases returns the release policy of each managed conversation (the main conversation
// and a direction lead attested with is_leader) that has one, from the policy the manager last sent
// with its messages (kept on its record, so it outlives a node restart). An ordinary side
// conversation's record never applies one even if a caller supplied a policy. Read without n.mu
// held: the reaper takes n.mu and each process's lock afterwards.
func (n *Node) assistantReleases(ids []string) map[string]nodeassistant.ReleaseWindow {
	out := map[string]nodeassistant.ReleaseWindow{}
	for _, id := range ids {
		st, ok := n.state.get(id)
		if !ok || (!st.IsMain && !st.IsLeader) || st.IdleCompaction == nil {
			continue
		}
		if r := nodeassistant.ReleaseOf(st.IdleCompaction.Policy); r != (nodeassistant.ReleaseWindow{}) {
			out[id] = r
		}
	}
	return out
}

// A process with background tasks or monitors running is kept: they are its children, and their notifications are
// what wakes the conversation up again. Past this long without a turn it is let go anyway (a forgotten `tail -f`).
const assistantTaskMaxIdle = nodeassistant.TaskMaxIdle

// assistantInterrupt stops the current turn. claude -p has no interrupt over stdin, so the process is killed;
// the next message resumes the conversation from its transcript. Codex has turn/interrupt: the process stays.
func (n *Node) assistantInterrupt(id string) error {
	return n.assistantInterruptAt(id, time.Time{})
}

func (n *Node) assistantInterruptAt(id string, hubAt time.Time) error {
	at := cmp.Or(n.state.stopped(id, proto.StopUser), time.Now().UnixNano())
	if err := tuisubmit.StopInputsAtHub(n.tuiInputPath(id), time.Unix(0, at), hubAt); err != nil {
		return err
	}
	// An explicit Stop wins over any queued same-model or fallback continuation: cancelled before the session lock, a
	// recovery send that has not started gives up at once instead of holding Stop behind it (#3495).
	n.cancelExternalStartups(id)
	n.cancelAssistantRecovery(id)
	if n.stopAwaited(id) { // a message waits for the round's turn, holding the lock: it goes in now (assistant_round.go)
		n.clearTasks(id)
		return nil
	}
	defer n.execution().Writes().Take(id)()
	n.cancelAssistantRecovery(id)
	if n.runtimeAssistant(id) {
		return n.assistantInterruptRuntime(context.Background(), id, "user_interrupt", "assistant_stop")
	}
	n.mu.Lock()
	p := n.processes.Session(id)
	codexStop := p != nil && p.cx != nil
	if codexStop {
		p.taskStopPending.Store(true)
	}
	n.mu.Unlock()
	if codexStop {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		p.cx.finishInterrupt(p.cx.interrupt(ctx))
		return nil
	}
	n.stopAssistantProcessAndForgetTasks(id)
	return nil
}

func (c *codexConn) finishInterrupt(err error) {
	p := c.p
	p.commitTasks(c.n, func(n *Node, current, kept bool) bool {
		p.taskStopPending.Store(false)
		if !current && !kept && (n.processes.Session(p.id) != nil || n.assistantState.recoveryClosed) {
			return false
		}
		p.turnInterrupted = true
		p.forgetTaskInventoryLocked()
		if err != nil {
			if kept {
				keepLaunch(&n.keeper().launches, p) // for its replacement
				n.keeper().sessions.Delete(p.id)
			} else if current {
				n.takeAssistantLocked(p.id)
			}
		}
		if _, known := n.state.get(p.id); n.keeper() != nil && (kept || !known) {
			n.keeper().rememberTaskStopLocked(p)
		}
		return !kept || err != nil
	})
	if err != nil {
		p.ownerOr(c.n).retireAuthority(true, p, false) // inventory locks released; identity-gated forget (#33387)
		p.stop()
	}
}

// stopAssistant cancels recovery before replacing a process. Explicit user stops additionally hold the session send
// lock (assistantInterrupt and session.close); internal callers may already hold settings locks and must not take it.
func (n *Node) stopAssistant(id string) {
	n.forgetCacheWarm(id)
	n.cancelAssistantRecovery(id)
	n.stopAssistantProcess(id)
}

func (n *Node) stopAssistantProcess(id string) {
	if p := n.takeAssistant(id); p != nil {
		p.stop()
	}
}

func (n *Node) stopAssistantProcessAndForgetTasks(id string) {
	n.mu.Lock()
	p := n.takeAssistantLocked(id)
	n.retireAuthority(true, p, false)
	n.mu.Unlock()
	if p != nil {
		p.forgetTaskInventory()
		p.stop()
	}
	n.clearTasks(id)
}

// takeAssistant removes id's process from this Node's and returns it (nil for none).
func (n *Node) takeAssistant(id string) *assistantProc {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.takeAssistantLocked(id)
	n.retireAuthority(true, p, false)
	if p != nil && p.cx != nil {
		p.invalidateUpdateTasks()
	}
	return p
}

func (n *Node) takeAssistantLocked(id string) *assistantProc {
	p := n.processes.Session(id)
	if p != nil && p.runner != nil {
		p.runner.beginRetire()
	}
	keepLaunch(&n.policy, p) // for its replacement while there is no policy to go by
	var key string
	if p != nil && p.cx != nil {
		key = p.cx.key
	}
	n.processes.Forget(id, key, p)
	return p
}

func (n *Node) retireAuthority(ok bool, p *assistantProc, keepRecovery bool) { // keepRecovery only for a same-id restart replacement retaining its chain (#33387 P1); callers must not hold p.mu (n->k->p)
	if k := n.keeper(); ok && p != nil && k != nil {
		k.forget(p, keepRecovery)
	}
}

// stopAtConnectionEnd ends the conversations ids, the warm spare, and any already-retired assistant process owned by
// a node without a resident keeper, whose process exits once its connection has (`node --stdio`), and returns when
// they have exited (stopAndWait). Each process leads its own group, so nothing else takes them down with the node: a
// node the manager killed left them running beside the processes the next node started for the same conversations, the
// old ones refused the assistant's tools by that node (mcpSession) and their background tasks reported lost while
// still running (#4259). What they were running is still remembered (commitTasks), so the next node tells each
// conversation.
func (n *Node) stopAtConnectionEnd(ids []string, spare *assistantProc) {
	seen := map[*assistantProc]bool{}
	var procs []*assistantProc
	add := func(p *assistantProc) {
		if p == nil || seen[p] {
			return
		}
		seen[p] = true
		procs = append(procs, p)
	}
	for _, id := range ids {
		n.cancelAssistantRecovery(id)
		if p := n.takeAssistant(id); p != nil {
			p.stopOwned(true)
			add(p)
		}
	}
	add(spare)
	// Retired processes (timed-out startup attempts, interrupted turns, replaced spares) have already been removed
	// from the process directory / n.spare, but remain in liveAssistants until their process group has exited and been swept.
	liveAssistants.Range(func(k, _ any) bool {
		if p := k.(*assistantProc); p.owner.Load() == n {
			add(p)
		}
		return true
	})
	if left := stopAndWait(procs); left > 0 {
		n.logger.Printf("assistant: %d conversations still running after SIGKILL as the connection ended", left)
	}
}

// stopAllAssistants stops every conversation, warm spare, and retired assistant process owned by n, waiting until all
// have exited.
func (n *Node) stopAllAssistants() {
	n.mu.Lock()
	ids := make([]string, 0, n.processes.Count())
	for id := range n.processes.Active() {
		ids = append(ids, id)
	}
	spare := n.spare
	n.spare = nil
	n.mu.Unlock()
	n.stopAtConnectionEnd(ids, spare)
}

// reaperStopWait bounds how long Serve waits for reapAssistants to stop the conversations as the connection ends:
// stopAndWait's own bounds, and a margin.
func reaperStopWait() time.Duration { return keeperStopGrace + keeperKillWait + time.Second }

// inShellInit: this process was launched through an interactive shell (zsh -ic / bash -ic) that has not finished
// sourcing its rc files yet (no assistantShellReady line and no assistant JSON output). Interactive shells ignore
// SIGTERM, so sending SIGTERM to the group kills the current rc-file child and lets the shell continue into launching
// claude after stop() was called; there is no claude process yet to shut down gracefully.
func (p *assistantProc) inShellInit() bool {
	if p.agent != "claude" || p.ready == nil || p.tui || proto.IsExternalLauncher(p.launcher) {
		return false
	}
	if p.hasStarted() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shellReadyAt.IsZero()
}

func (p *assistantProc) stop() { p.stopOwned(false) }

// Only a shutdown that wins the stop race for a registered, busy process
// may leave restart evidence. Ordinary retirement and warm spares never do.
func (p *assistantProc) stopOwned(restart bool) {
	var trace *nodeassistant.RunnerTrace
	var pid int
	if p.runner != nil {
		trace, pid = &p.runner.trace, p.runner.childPID
	}
	id, _ := nodeassistant.ExitSnapshot(p)
	if !nodeassistant.BeginStop(&p.stopped, id, p.cmd, restart, trace, pid) {
		return
	}
	if n := p.owner.Load(); restart && n != nil && p.attributable() {
		id, busy := nodeassistant.ExitSnapshot(p)
		if st, ok := n.state.get(id); busy && ok && id != "" && st.StopCause == proto.StopUnknown {
			at := max(time.Now().UnixNano(), st.StopCauseAt+1)
			if err := nodeassistant.QueueRestart(n.dir, id, st.StartedAt, st.StopCauseAt, at); err != nil {
				n.logf("queue restart: %v", err)
			}
			n.state.update(id, func(now *sessionState) bool {
				if now.StopCause != proto.StopUnknown || now.StopCauseAt != st.StopCauseAt || !now.StartedAt.Equal(st.StartedAt) {
					return false
				}
				now.StopCause, now.StopCauseAt = proto.StopRestart, at
				return true
			})
		}
	}
	signal := func(force bool) { _ = p.runner.signal(force) }
	if p.runner == nil {
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
		if p.cmd == nil || p.cmd.Process == nil || !p.alive() {
			return
		}
		signal = func(force bool) { _ = osproc.StopGroup(p.cmd.Process.Pid, force) }
	}
	nodeassistant.SignalStop(p.inShellInit(), p.runner != nil, p.exited, signal)
}

func (p *assistantProc) waitExitDone() {
	if p == nil {
		return
	}
	if p.exitDone != nil {
		<-p.exitDone
		return
	}
	if p.exited != nil {
		<-p.exited
	}
}

// reapable: idle long enough to end, or no longer running; p.mu is held. Background tasks and monitors are children of the process
// (killed with it) and wake it when they report, so a process waiting on them stays (2026-10-30: a 23-minute
// background command was killed at minute 20 and the conversation never heard back).
func (p *assistantProc) reapable(now time.Time) bool {
	return p.reapableWith(now, false)
}

func (p *assistantProc) reapableWith(now time.Time, subagentActive bool) bool {
	return nodeassistant.ReapableWith(p, now, subagentActive, assistantIdleTimeout, assistantTaskMaxIdle, nodeassistant.InputKeep)
}

// idleCompactable: about to be let go with a context worth compacting first; p.mu is held. Threshold/role rules live
// in compactbeforeinput and are unit-tested there; the release token threshold replaces the window default.
func (p *assistantProc) idleCompactable() bool {
	return nodeassistant.IdleCompactable(p, assistantIdleCompact)
}

func (n *Node) idleReleaseCompactionSuppressed(id string) bool {
	return nodeassistant.IdleReleaseCompactionSuppressed(w122Deps{n: n}, id)
}

// compactIdle sends /compact to an idle process before releasing it and reports it as session maintenance.
func (n *Node) compactIdle(p *assistantProc) {
	nodeassistant.CompactIdle(w122Deps{n: n}, p)
}

// reapAssistants ends processes idle for a while; their conversations resume on the next message. When ctx ends (the
// connection did) a resident node hands its conversations over; any other node stops them and returns once they have
// exited (stopAtConnectionEnd).
func (n *Node) reapAssistants(ctx context.Context) {
	nodeassistant.ReapAssistants(w122Deps{n: n}, ctx)
}

// sweepAssistants is one look of reapAssistants: it compacts the idle processes worth compacting before they go
// (idleCompactable) and lets the other idle ones go (reapable).
func (n *Node) sweepAssistants() {
	nodeassistant.SweepAssistants(w122Deps{n: n})
}

// reapIdleProcess releases one reapable process if no operation holds assistantLife, p is still registered for id,
// and p has not become active again since sweepAssistants inspected it.
func (n *Node) reapIdleProcess(id string, p *assistantProc) {
	nodeassistant.ReapIdleProcess(w122Deps{n: n}, id, p)
}

func (n *Node) reapIdleHeld(id string, p *assistantProc, skipped bool) {
	nodeassistant.ReapIdleHeld(w122Deps{n: n}, id, p, skipped)
}

// ---- W12-2 adapters merged from assistant_w12_2_reap_forward.go ----

// Wave 12-2 root adapters for the idle-reap cluster. The accessors below are
// the narrow surface internal/node/assistant uses over assistantProc; they only
// read or write fields the moved decisions already touched, under the same
// locks the original methods held.

// ---- assistantProc port ----

func (p *assistantProc) W122ID() string                  { return p.id }
func (p *assistantProc) W122Agent() string               { return p.agent }
func (p *assistantProc) W122Alive() bool                 { return p.alive() }
func (p *assistantProc) W122Lock()                       { p.mu.Lock() }
func (p *assistantProc) W122Unlock()                     { p.mu.Unlock() }
func (p *assistantProc) W122WorkingLocked() bool         { return p.workingLocked() }
func (p *assistantProc) W122Busy() bool                  { return p.busy }
func (p *assistantProc) W122TurnError() string           { return p.turnError }
func (p *assistantProc) W122TurnErrorKind() string       { return p.turnErrorKind }
func (p *assistantProc) W122LastActive() time.Time       { return p.lastActive }
func (p *assistantProc) W122Compacting() bool            { return p.compacting }
func (p *assistantProc) W122Manual() bool                { return p.manual }
func (p *assistantProc) W122ControlsLen() int            { return len(p.controls) }
func (p *assistantProc) W122Lifecycle() bool             { return p.lifecycle }
func (p *assistantProc) W122TasksLen() int               { return len(p.tasks) }
func (p *assistantProc) W122ReleaseAfter() time.Duration { return p.release.After() }
func (p *assistantProc) W122CompactIdleAt() int          { return p.compactIdleAt }
func (p *assistantProc) W122ReleaseCompactAt() int       { return p.release.CompactAt() }
func (p *assistantProc) W122Round() bool                 { return p.round }
func (p *assistantProc) W122Compacted() bool             { return p.compacted }
func (p *assistantProc) W122ContextTokens() int          { return p.context }
func (p *assistantProc) W122HasCodex() bool              { return p.cx != nil }
func (p *assistantProc) W122Attributable() bool          { return p.attributable() }
func (p *assistantProc) W122CacheWarmTripped() bool      { return p.cacheWarmTripped() }

func (p *assistantProc) W122Written() []nodeassistant.WrittenInput {
	out := make([]nodeassistant.WrittenInput, 0, len(p.written))
	for _, w := range p.written {
		out = append(out, nodeassistant.NewWrittenInput(w.at, w.queued))
	}
	return out
}

func (p *assistantProc) W122CXBusy() bool {
	p.cx.mu.Lock()
	defer p.cx.mu.Unlock()
	return p.cx.turnID != "" || len(p.cx.asks) > 0
}

func (p *assistantProc) W122SetRelease(r nodeassistant.ReleaseWindow) {
	p.release = r
}

func (p *assistantProc) W122MarkManualTimeout() {
	p.manual, p.compacting = false, false
}

func (p *assistantProc) W122ReleaseCompaction() bool { return p.releaseCompaction }

func (p *assistantProc) W122SetReleaseCompaction(v bool) { p.releaseCompaction = v }

func (p *assistantProc) W122MarkCompacted() { p.compacted = true }

func (p *assistantProc) W122BeginCompaction(startedAt time.Time) {
	p.compacting, p.compacted = true, true
	p.releaseCompaction = true
	p.compactionStartedAt = startedAt
	p.compactLang, p.compactCanceled = "", false
	p.lastActive = startedAt
}

func (p *assistantProc) W122InvalidateUpdateTasks() { p.invalidateUpdateTasks() }

func (p *assistantProc) W122Write(line []byte) error { return p.write(line) }

func (p *assistantProc) W122Stop() { p.stop() }

// ---- Node reap port ----

func (d w122Deps) ActiveIDs() []string {
	ids := make([]string, 0, d.n.processes.Count())
	for id := range d.n.processes.Active() {
		ids = append(ids, id)
	}
	return ids
}

func (d w122Deps) ActiveProcesses() map[string]nodeassistant.Proc {
	out := make(map[string]nodeassistant.Proc, d.n.processes.Count())
	for id, p := range d.n.processes.Active() {
		out[id] = p
	}
	return out
}

func (d w122Deps) ProcessCount() int { return d.n.processes.Count() }

func (d w122Deps) TakeSpareLocked() nodeassistant.Proc {
	spare := d.n.spare
	d.n.spare = nil
	if spare == nil {
		return nil
	}
	return spare
}

func (d w122Deps) TakeStaleSpare(now time.Time) nodeassistant.Proc {
	if d.n.spare != nil && time.Since(d.n.spare.born) > assistantSpareMaxAge {
		stale := d.n.spare
		d.n.spare = nil
		return stale
	}
	return nil
}

func (d w122Deps) KeeperPresent() bool { return d.n.keeper() != nil }

func (d w122Deps) HandOverAssistants() { d.n.handOverAssistants() }

func (d w122Deps) CloseCacheWarmPool() { d.n.cacheWarmPool().close() }

func (d w122Deps) StopAtConnectionEnd(ids []string, spare nodeassistant.Proc) {
	var sp *assistantProc
	if spare != nil {
		sp = spare.(*assistantProc)
	}
	d.n.stopAtConnectionEnd(ids, sp)
	d.n.execution().Held().Wait()
}

func (d w122Deps) Dir() string { return d.n.dir }

func (d w122Deps) SweepCompactions() { d.n.sweepCompactions() }

func (d w122Deps) SweepAgyIdleCompactions(ctx context.Context, now time.Time) {
	d.n.sweepAgyIdleCompactions(ctx, now)
}

func (d w122Deps) AgyNow() time.Time { return d.n.agyNow() }

func (d w122Deps) Releases(ids []string) map[string]nodeassistant.ReleaseWindow {
	return d.n.assistantReleases(ids)
}

func (d w122Deps) RunningSubagentSet(ids []string) map[string]bool {
	return d.n.runningSubagentSet(ids)
}

func (d w122Deps) ReloadPreparing() bool { return d.n.reload.Preparing() }

func (d w122Deps) RecoveryLookup(id string) bool {
	return d.n.recoveryReg().Lookup(id) != nil
}

func (d w122Deps) HookFlightActive(id string) bool { return d.n.hookFlights.active(id) }

func (d w122Deps) CompactTimeout() time.Duration { return nodeassistant.CompactTimeout }

func (d w122Deps) LifeTryTake(id string) (func(), bool) {
	return d.n.assistantExec().Life().TryTake(id)
}

func (d w122Deps) StateGet(id string) nodeassistant.SessionState {
	st, ok := d.n.state.get(id)
	if !ok {
		return nodeassistant.NewSessionState(false, false, false, false, "", false, false, nil)
	}
	return nodeassistant.NewSessionState(
		true,
		st.SegmentRetired,
		st.IsMain,
		st.IsLeader,
		st.TaskID,
		st.CompactProfile.Known(),
		st.CompactProfile == compaction.Discussion(),
		st,
	)
}

func (d w122Deps) AgyMainLeadsOnly() bool {
	return d.n.agyIdleCompactionPolicy().AssistantMainLeadsOnly
}

func (d w122Deps) CaptureCompactEvidence(ctx context.Context, id string, st nodeassistant.SessionState) bool {
	raw := st.Raw()
	if raw == nil {
		return false
	}
	return d.n.captureCompactEvidence(ctx, id, raw.(sessionState))
}

func (d w122Deps) MarkCompactionStarted(id string, startedAt time.Time) {
	d.n.state.update(id, func(st *sessionState) bool {
		st.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: startedAt}
		if (st.IsMain || st.IsLeader) && st.IdleCompaction != nil && !st.IdleCompaction.Attempted {
			a := *st.IdleCompaction
			a.recordAttempt(startedAt)
			st.IdleCompaction = &a
		}
		return true
	})
}

func (d w122Deps) AssistantCompactCommand(id string) string {
	return d.n.assistantCompactCommand(id)
}

func (d w122Deps) BeginAutomaticCompact(id string) { d.n.beginAutomaticCompact(id) }
func (d w122Deps) NotifySessions()                 { d.n.notifySessions() }
func (d w122Deps) CompactionEnded(id, failure string) {
	d.n.compactionEnded(id, failure)
}
func (d w122Deps) StopAssistant(id string) { d.n.stopAssistant(id) }

func (d w122Deps) CancelAssistantRecovery(id string) { d.n.cancelAssistantRecovery(id) }
func (d w122Deps) ClearTasks(id string)              { d.n.clearTasks(id) }

func (d w122Deps) TakeAssistantLocked(id string) nodeassistant.Proc {
	p := d.n.takeAssistantLocked(id)
	if p == nil {
		return nil
	}
	return p
}

func (d w122Deps) RetireAuthority(ok bool, p nodeassistant.Proc, keepRecovery bool) {
	var rp *assistantProc
	if p != nil {
		rp = p.(*assistantProc)
	}
	d.n.retireAuthority(ok, rp, keepRecovery)
}

func (d w122Deps) LoggerPrintf(format string, args ...any) {
	d.n.logger.Printf(format, args...)
}

func (d w122Deps) IdleCompactDefault() int    { return assistantIdleCompact }
func (d w122Deps) InputKeep() time.Duration   { return nodeassistant.InputKeep }
func (d w122Deps) IdleTimeout() time.Duration { return assistantIdleTimeout }
func (d w122Deps) TaskMaxIdle() time.Duration { return assistantTaskMaxIdle }
