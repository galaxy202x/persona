package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func init() {
	nodeRPC(assistantwire.DeviceAssistantStopBackgroundTasks, (*Node).assistantStopBackgroundTasksRPC)
}

type stoppedBackgroundTasksKey struct{}

// withStoppedBackgroundTasks attaches the background task descriptions explicitly stopped by the owner
// so assistantSend delivers the stopped-tasks notice into the agent's next message.
func withStoppedBackgroundTasks(ctx context.Context, tasks []string) context.Context {
	if len(tasks) == 0 {
		return ctx
	}
	return context.WithValue(ctx, stoppedBackgroundTasksKey{}, slices.Clone(tasks))
}

func stoppedBackgroundTasksFrom(ctx context.Context) []string {
	tasks, _ := ctx.Value(stoppedBackgroundTasksKey{}).([]string)
	return tasks
}

// clearTasks empties a conversation's remembered list once its process was stopped on purpose.
func (n *Node) clearTasks(id string) {
	n.mu.Lock()
	process := n.processes.Session(id)
	n.mu.Unlock()
	n.state.setAssistantTasks(process.launch(id), nil)
}

// launch is what conversation id's process p was started with; a nil p names nothing.
func (p *assistantProc) launch(id string) assistantLaunch {
	if p == nil {
		return assistantLaunch{id: id}
	}
	return assistantLaunch{id: id, cwd: p.cwd, launcher: p.launcher}
}

func (p *assistantProc) forgetTaskInventory() {
	nodeassistant.ForgetTaskInventory(w12ProcDeps(p))
}

func (p *assistantProc) forgetTaskInventoryLocked() {
	nodeassistant.ForgetTaskInventoryLocked(w12ProcDeps(p))
}

// taskCommit is one thing a process learned about its background tasks: a list read, a list or an event it reported, how
// a Stop ended, or what it knew when a connection took it over. commitLocked applies it once and says whether p's list
// goes to its conversation's record (commitAssistantTasks). Node.mu, keeper.mu and p.mu are held.
type taskCommit interface {
	commitLocked(p *assistantProc, at taskHolder) bool
}

// taskHolder is who has p's conversation as a commit applies: n is the connection p is on, current whether p is the
// conversation's process there, kept whether p waits in the keeper for the next connection.
type taskHolder struct {
	n             *Node
	current, kept bool
	recorded      bool // the conversation has a record on n
}

// applyTaskCommit applies commit to p on n, unless p moved to another connection meanwhile (false: nothing was done).
// It locks Node.mu, keeper.mu, then assistantProc.mu; none is held when it returns.
func (n *Node) applyTaskCommit(p *assistantProc, from *Node, commit taskCommit, recorded bool) (tasks []string, save, here bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	at := taskHolder{n: n, current: n.processes.Session(p.id) == p, recorded: recorded}
	if keeper := n.keeper(); keeper != nil {
		keeper.mu.Lock()
		defer keeper.mu.Unlock()
		at.kept = !at.current && keeper.sessions.Has(p.id, p)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ownerOr(from) != n {
		return nil, false, false
	}
	save = commit.commitLocked(p, at)
	return p.tasks, save, true
}

// observedTasks is what p's lines or its connection told (nodeassistant.TaskObservation).
type observedTasks struct{ nodeassistant.TaskObservation }

func (c observedTasks) commitLocked(p *assistantProc, at taskHolder) bool {
	return c.CommitLocked(w12ProcDeps(p), at.current, at.kept)
}

// adoptedTasks is what a process taken over by n had learned. One that reported no list yet is left out: nil says nothing
// about what the record still has to tell the conversation.
type adoptedTasks struct{ n *Node }

func (c adoptedTasks) commitLocked(p *assistantProc, at taskHolder) (save bool) {
	return at.current && at.n == c.n && !p.stopped.Load() && !p.taskStopPending.Load() &&
		(p.tasksObserved || p.tasks != nil || p.turnInterrupted)
}

// interruptedTurn is the end of a Codex Stop; failed: its thread did not take it, so the process is let go.
type interruptedTurn struct{ failed bool }

func (c interruptedTurn) commitLocked(p *assistantProc, at taskHolder) (save bool) {
	n := at.n
	p.taskStopPending.Store(false)
	if !at.current && !at.kept && (n.processes.Session(p.id) != nil || n.assistantState.recoveryClosed) {
		return false
	}
	p.turnInterrupted = true
	p.forgetTaskInventoryLocked()
	if c.failed {
		if at.kept {
			keepLaunch(&n.keeper().launches, p) // for its replacement
			n.keeper().sessions.Delete(p.id)
		} else if at.current {
			n.takeAssistantLocked(p.id)
		}
	}
	if n.keeper() != nil && (at.kept || !at.recorded) {
		n.keeper().rememberTaskStopLocked(p)
	}
	return !at.kept || c.failed
}

// requestTaskSync schedules one reader and coalesces triggers into a trailing
// read. The shared completion closes once the worker has drained those triggers.
func (c *codexConn) requestTaskSync() <-chan struct{} {
	return nodeassistant.RequestTaskSync(w12ConnDeps(c))
}

// syncTasks reports whether the inventory was observed and no sync worker was in flight when it checked.
// Callers deciding whether they can stop the process must recheck tasksObserved, tasksSyncDone and len(p.tasks) under p.mu.
func (c *codexConn) syncTasks(ctx context.Context) bool {
	return nodeassistant.SyncTasks(w12ConnDeps(c), ctx)
}

func (c *codexConn) waitTaskSync(ctx context.Context, done <-chan struct{}) bool {
	return nodeassistant.WaitTaskSync(w12ConnDeps(c), ctx, done)
}

func (c *codexConn) runTaskSync() {
	nodeassistant.RunTaskSync(w12ConnDeps(c))
}

// recordBackgroundTasksChanged preserves the difference between an explicit empty
// runtime event and an absent, null or malformed list. Unknown evidence keeps
// existing task descriptions, so it cannot erase visible active work.
func (p *assistantProc) recordBackgroundTasksChanged(n *Node, raw json.RawMessage) ([]string, bool, error) {
	return nodeassistant.RecordBackgroundTasksChanged(w12TasksDeps{p: p, n: n}, raw)
}

// recordStreamTaskEvent updates live background-task tracking from Claude Code's
// task_started, task_updated, and task_notification stream events (#29494).
func (p *assistantProc) recordStreamTaskEvent(n *Node, subtype string, line []byte) (handled, changed bool) {
	return nodeassistant.RecordStreamTaskEvent(w12TasksDeps{p: p, n: n}, subtype, line)
}

// backgroundTaskDetailsLocked returns live task details synchronized with p.tasks (including tests that seed p.tasks directly).
// Caller holds p.mu.
func (p *assistantProc) backgroundTaskDetailsLocked() []proto.BackgroundTask {
	return nodeassistant.BackgroundTaskDetailsLocked(w12ProcDeps(p))
}

// foregroundLocked reports what holds p besides background tasks: busy for a turn, a pending ask or held input, and
// compacting for a compaction. Caller holds p.mu.
func (p *assistantProc) foregroundLocked() (busy, compacting bool) {
	busy = p.busy || slices.ContainsFunc(p.written, p.holdsLocked)
	if p.cx != nil {
		p.cx.mu.Lock()
		busy = busy || p.cx.turnID != "" || len(p.cx.asks) > 0
		p.cx.mu.Unlock()
	}
	return busy, p.compacting || p.manual || p.releaseCompaction
}

// busyRefusal builds a CodeConversationBusy refusal carrying a structured reason distinguishing
// background-task-only blocking from a running turn or compaction.
func (p *assistantProc) busyRefusal(ctx context.Context, msgKey, bgKey string) error {
	lang := i18n.From(ctx)
	p.mu.Lock()
	busy, compacting := p.foregroundLocked()
	details := p.backgroundTaskDetailsLocked()
	p.mu.Unlock()

	if len(details) > 0 && !busy && !compacting {
		return backgroundBusyRefusal(lang, bgKey, details)
	}
	reason := assistantwire.BusyReasonTurn
	if compacting && !busy {
		reason = assistantwire.BusyReasonCompacting
	}
	return refusal(assistantwire.CodeConversationBusy, i18n.T(lang, msgKey), map[string]any{
		"reason": reason,
	})
}

// backgroundBusyRefusal refuses a message that only running background tasks hold back, listing them (reason
// background_tasks): the hub keeps the message, sends it once they end, and offers to stop them and send it.
func backgroundBusyRefusal(lang i18n.Lang, key string, details []proto.BackgroundTask) error {
	msg, blocking := subagentlife.Blocking(lang, key, details)
	return refusal(assistantwire.CodeConversationBusy, msg, map[string]any{"reason": assistantwire.BusyReasonBackgroundTasks,
		"background_tasks": blocking, "background_tasks_count": len(details)})
}

// runtimeBackgroundRefusal words a runtime's refusal of a message that cannot join the request its background work
// holds open (an Antigravity conversation whose model, mode or rules differ, #32474) as busyRefusal does for Claude,
// with the session's background tasks. Any other error is returned as it came.
func (n *Node) runtimeBackgroundRefusal(ctx context.Context, id string, err error) error {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeConversationBusy || !subagentlife.HeldByBackground(re.Data) {
		return err
	}
	row, _, _ := n.runtimes.rowOf(id)
	key := "rpc-errors.runtime_background_work" // agy holds the request, its tasks are not listed yet
	if len(row.Background) > 0 {
		key = "rpc-errors.runtime_background_tasks"
	}
	return backgroundBusyRefusal(i18n.From(ctx), key, row.Background)
}

func (n *Node) assistantStopBackgroundTasksRPC(ctx context.Context, p assistantwire.StopBackgroundTasksParams) (assistantwire.StopBackgroundTasksResult, error) {
	if p.Lang != "" {
		ctx = i18n.With(ctx, i18n.Lang(p.Lang))
	}
	stopped, err := n.assistantStopBackgroundTasks(ctx, string(p.Session))
	if err != nil {
		return assistantwire.StopBackgroundTasksResult{}, err
	}
	return assistantwire.StopBackgroundTasksResult{StoppedTasks: stopped}, nil
}

// assistantStopBackgroundTasks stops running background tasks/monitors of conversation id when the owner explicitly
// chooses "stop background tasks and send". It refuses if a foreground turn, compaction, pending ask, or held input
// is active so foreground work is never interrupted silently.
func (n *Node) assistantStopBackgroundTasks(ctx context.Context, id string) ([]string, error) {
	if id == "" {
		return nil, errors.New("session_id is required")
	}
	defer n.execution().Writes().Take(id)()
	defer n.assistantExec().Life().Take(id)()
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil || !p.alive() {
		if row, h, ok := n.runtimes.rowOf(id); ok && h != nil && h.agent() == agyAgent {
			return n.stopAgyBackground(ctx, h, id, row)
		}
		n.clearTasks(id)
		n.notifySessionsSoon()
		return nil, nil
	}
	p.mu.Lock()
	busy, compacting := p.foregroundLocked()
	stopped := p.backgroundTaskDetailsLocked()
	isCodex := p.cx != nil
	p.mu.Unlock()
	if busy || compacting {
		reason := assistantwire.BusyReasonTurn
		if compacting && !busy {
			reason = assistantwire.BusyReasonCompacting
		}
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_stop_background_busy"), map[string]any{
			"reason": reason,
		})
	}
	if isCodex {
		_ = p.cx.cleanBackgroundTerminals(context.WithoutCancel(ctx))
	}
	n.cancelAssistantRecovery(id)
	n.stopAssistantProcessAndForgetTasks(id)
	stopAndWait([]*assistantProc{p})
	n.notifySessionsSoon()
	return subagentlife.Names(i18n.From(ctx), stopped), nil
}

// stopAgyBackground ends the request background work holds open (#32474/#32423): agy stops those commands and the
// runtime keeps its FIFO queue, admitting the head as a new turn. A live foreground turn or owner question is refused; only a background-held Working projection passes the turnfsm StopGate.
func (n *Node) stopAgyBackground(ctx context.Context, h *runtimeConn, id string, row proto.Session) ([]string, error) {
	if !steerrest.AgyStopAllow(row, n.runtimes.agyTurnActive(h, id)) {
		return nil, refusal(assistantwire.CodeConversationBusy, i18n.T(i18n.From(ctx), "rpc-errors.assistant_stop_background_busy"), map[string]any{"reason": assistantwire.BusyReasonTurn})
	}
	params, _ := json.Marshal(map[string]any{"session_id": id, "stop_background": true, "source": "send_now_stop_background", "reason": "stop_background"})
	if _, err, _ := n.runtimeHandle(ctx, h, "session.queue.send_now", params); err != nil {
		return nil, err
	}
	return subagentlife.Names(i18n.From(ctx), row.Background), nil
}

// hasRunningSubagent reports whether conversation id has any unfinished, non-stale native subagent on disk
// whose completion has not yet been recorded in the parent transcript. Caller must not hold n.mu or p.mu.
func (n *Node) hasRunningSubagent(id string) bool {
	if n == nil || id == "" {
		return false
	}
	path := n.transcriptPath(id)
	if path == "" {
		return false
	}
	sc := n.backgroundScan(path)
	var ended func(agentID, toolUseID string) bool
	if sc != nil {
		ended = func(agentID, toolUseID string) bool {
			sc.mu.Lock()
			defer sc.mu.Unlock()
			return !sc.pending && sc.meta.SubagentEnded(agentID, toolUseID)
		}
	}
	return subagentlife.HasRunningSubagentOnDisk(subagentDirectory(path), time.Now(), ended)
}

func (n *Node) runningSubagentSet(ids []string) map[string]bool {
	var out map[string]bool
	for _, id := range ids {
		if n.hasRunningSubagent(id) {
			if out == nil {
				out = map[string]bool{}
			}
			out[id] = true
		}
	}
	return out
}

func (p *assistantProc) invalidateUpdateTasks() {
	nodeassistant.InvalidateUpdateTasks(w12ProcDeps(p))
}

func (p *assistantProc) invalidateUpdateTasksLocked() {
	nodeassistant.InvalidateUpdateTasksLocked(w12ProcDeps(p))
}

func (p *assistantProc) tasksEmptyLocked() bool {
	return nodeassistant.TasksEmptyLocked(w12ProcDeps(p))
}

// categoriesIdleRecycleAllowed reports whether a categories-stale resident process has no turn/compaction/queued
// input running and its explicitly reported background-task inventory is now empty after a fresh sync, so replacing
// it with a process that carries the new PERSONA_CATEGORIES loses no active work (#20009). It must be called outside
// p.mu (the inventory refresh performs control RPCs and takes p.mu itself). A task list that was never explicitly
// observed (or is empty) is left to the ordinary active decision: the #13246 guard seeds task fields directly in
// tests and must not trigger a probe or recycle.
func (n *Node) categoriesIdleRecycleAllowed(ctx context.Context, p *assistantProc) bool {
	p.mu.Lock()
	idle := !p.busy && !p.compacting && !p.manual && !slices.ContainsFunc(p.written, p.holdsLocked)
	agent := p.agent
	observed := p.tasksObserved
	hasTasks := len(p.tasks) > 0
	p.mu.Unlock()
	if !idle || agent != "claude" || !hasTasks || !observed || n.hasRunningSubagent(p.id) {
		return false
	}
	return nodeassistant.RefreshClaudeTaskInventory(w12ProcDeps(p), ctx) == 0 && !n.hasRunningSubagent(p.id)
}

// ---- W12-2 adapters merged from assistant_w12_2_tasks_forward.go ----

// Wave 12-2 adapters for the task inventory state machine now owned by
// internal/node/assistant. The root assistantProc/codexConn types, their
// mutexes and the Node/keeper lock-ordered applyTaskCommit stay here;
// this adapter only exposes their state through the narrow
// TaskInventoryDeps port.

type w12TasksDeps struct {
	p *assistantProc
	c *codexConn
	n *Node // the owner while p has none bound
}

func w12ProcDeps(p *assistantProc) w12TasksDeps {
	return w12TasksDeps{p: p}
}

func w12ConnDeps(c *codexConn) w12TasksDeps {
	return w12TasksDeps{p: c.p, c: c, n: c.n}
}

func (d w12TasksDeps) ProcLock()   { d.p.mu.Lock() }
func (d w12TasksDeps) ProcUnlock() { d.p.mu.Unlock() }

func (d w12TasksDeps) Tasks() []string { return d.p.tasks }
func (d w12TasksDeps) SetTasks(tasks []string) {
	d.p.tasks = tasks
}
func (d w12TasksDeps) TaskDetails() []proto.BackgroundTask { return d.p.taskDetails }
func (d w12TasksDeps) SetTaskDetails(details []proto.BackgroundTask) {
	d.p.taskDetails = details
}
func (d w12TasksDeps) Tracker() *subagentlife.Tracker { return &d.p.taskTracker }

func (d w12TasksDeps) TasksObserved() bool { return d.p.tasksObserved }
func (d w12TasksDeps) SetTasksObserved(observed bool) {
	d.p.tasksObserved = observed
}
func (d w12TasksDeps) TasksRevision() uint64 { return d.p.tasksRevision }
func (d w12TasksDeps) BumpTasksRevision()    { d.p.tasksRevision++ }
func (d w12TasksDeps) SetLastActive(at time.Time) {
	d.p.lastActive = at
}
func (d w12TasksDeps) TasksCleaning() int { return d.p.tasksCleaning }

func (d w12TasksDeps) TasksSyncDone() chan struct{} { return d.p.tasksSyncDone }
func (d w12TasksDeps) SetTasksSyncDone(done chan struct{}) {
	d.p.tasksSyncDone = done
}
func (d w12TasksDeps) TasksSyncAgain() bool { return d.p.tasksSyncAgain }
func (d w12TasksDeps) SetTasksSyncAgain(again bool) {
	d.p.tasksSyncAgain = again
}

func (d w12TasksDeps) Stopped() bool         { return d.p.stopped.Load() }
func (d w12TasksDeps) TaskStopPending() bool { return d.p.taskStopPending.Load() }
func (d w12TasksDeps) Retiring() bool        { return d.p.retiring.Load() }
func (d w12TasksDeps) Busy() bool            { return d.p.busy }
func (d w12TasksDeps) Compacting() bool      { return d.p.compacting }
func (d w12TasksDeps) Manual() bool          { return d.p.manual }
func (d w12TasksDeps) Alive() bool           { return d.p.alive() }
func (d w12TasksDeps) HasCodexConn() bool    { return d.p.cx != nil }
func (d w12TasksDeps) HasStdin() bool        { return d.p.stdin != nil }

func (d w12TasksDeps) ReadBackgroundTasks(ctx context.Context) ([]string, error) {
	return d.c.readBackgroundTasks(ctx)
}

func (d w12TasksDeps) ConnWaitTaskSync(ctx context.Context, done <-chan struct{}) bool {
	return d.p.cx.waitTaskSync(ctx, done)
}

func (d w12TasksDeps) ConnSyncTasks(ctx context.Context) bool {
	return d.p.cx.syncTasks(ctx)
}

func (d w12TasksDeps) RunTaskSync() {
	d.c.runTaskSync()
}

func (d w12TasksDeps) CommitTasks(o nodeassistant.TaskObservation) {
	d.n.commitAssistantTasks(d.p, observedTasks{o})
}

func (d w12TasksDeps) ControlInitialize(ctx context.Context) error {
	return d.p.control(ctx, map[string]any{"subtype": "initialize"})
}

func (d w12TasksDeps) ShortID() string { return short(d.p.id) }

func (d w12TasksDeps) owner() *Node {
	return d.p.ownerOr(d.n)
}

func (d w12TasksDeps) OwnerLogf(format string, args ...any) {
	d.owner().logger.Printf(format, args...)
}

func (d w12TasksDeps) NotifySessionsSoon() {
	d.owner().notifySessionsSoon()
}

func (d w12TasksDeps) SettleSoon() {
	d.owner().settleSoon(d.p)
}
