package node

import (
	"cmp"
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

const (
	codexTaskSyncTimeout     = nodeassistant.TaskSyncTimeout
	maxBlockingTaskDescRunes = subagentlife.BlockingDescRunes
)

// assistantBackgroundTask records live metadata for a running background task or monitor reported by the runtime.
type assistantBackgroundTask = proto.BackgroundTask

// clearTasks empties a conversation's remembered list once its process was stopped on purpose.
func (n *Node) clearTasks(id string) {
	n.mu.Lock()
	process := n.processes.Session(id)
	n.mu.Unlock()
	n.state.update(id, backgroundTaskState(process, nil))
}

func backgroundTaskState(process *assistantProc, tasks []string) func(*sessionState) bool {
	return func(st *sessionState) bool {
		cwd, launcher := st.Cwd, st.Launcher
		if process != nil {
			st.Cwd = cmp.Or(st.Cwd, process.cwd)
			st.Launcher = cmp.Or(st.Launcher, process.launcher)
		}
		if slices.Equal(st.Tasks, tasks) && st.Cwd == cwd && st.Launcher == launcher {
			return false
		}
		st.Tasks = tasks
		return true
	}
}

func (p *assistantProc) forgetTaskInventory() {
	nodeassistant.ForgetTaskInventory(w12ProcDeps(p))
}

func (p *assistantProc) forgetTaskInventoryLocked() {
	nodeassistant.ForgetTaskInventoryLocked(w12ProcDeps(p))
}

// commitTasks is the only way a process's list reaches its record. It locks persistMu, Node.mu, keeper.mu, then assistantProc.mu.
// change runs once, with p's owner (from when none is bound) and whether p is its conversation's current process or kept
// for the next connection; true writes p's list to the owner's record.
func (p *assistantProc) commitTasks(from *Node, change func(owner *Node, current, kept bool) bool) {
	for {
		n := p.ownerOr(from)
		n.state.persistMu.Lock()
		n.mu.Lock()
		current := n.processes.Session(p.id) == p
		keeper := n.keeper()
		if keeper != nil {
			keeper.mu.Lock()
		}
		p.mu.Lock()
		sameOwner := p.ownerOr(from) == n
		kept := !current && keeper != nil && keeper.sessions.Has(p.id, p)
		save := sameOwner && change(n, current, kept)
		tasks := p.tasks
		p.mu.Unlock()
		if keeper != nil {
			keeper.mu.Unlock()
		}
		n.mu.Unlock()
		if save {
			n.state.updatePersistLocked(p.id, backgroundTaskState(p, tasks))
		}
		n.state.persistMu.Unlock()
		if sameOwner {
			return
		}
	}
}

// requestTaskSync schedules one reader and coalesces triggers into a trailing
// read. The shared completion closes once the worker has drained those triggers.
func (c *codexConn) requestTaskSync() <-chan struct{} {
	return nodeassistant.RequestTaskSync(w12ConnDeps(c))
}

func (c *codexConn) scheduleTaskSync(supersede bool) <-chan struct{} {
	return nodeassistant.ScheduleTaskSync(w12ConnDeps(c), supersede)
}

// syncTasks reports whether the inventory was observed and no sync worker was in flight when it checked.
// Callers deciding whether they can stop the process must recheck tasksObserved, tasksSyncDone and len(p.tasks) under p.mu.
func (c *codexConn) syncTasks(ctx context.Context) bool {
	return nodeassistant.SyncTasks(w12ConnDeps(c), ctx)
}

func (c *codexConn) waitTaskSync(ctx context.Context, done <-chan struct{}) bool {
	return nodeassistant.WaitTaskSync(w12ConnDeps(c), ctx, done)
}

func (p *assistantProc) refreshCodexTasksForRetire(ctx context.Context) {
	nodeassistant.RefreshCodexTasksForRetire(w12ProcDeps(p), ctx)
}

func (c *codexConn) runTaskSync() {
	nodeassistant.RunTaskSync(w12ConnDeps(c))
}

func (c *codexConn) commitTaskSync(revision uint64, tasks []string, err error) {
	nodeassistant.CommitTaskSync(w12ConnDeps(c), revision, tasks, err)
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
func (p *assistantProc) backgroundTaskDetailsLocked() []assistantBackgroundTask {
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
func backgroundBusyRefusal(lang i18n.Lang, key string, details []assistantBackgroundTask) error {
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

// mergeLiveBackgroundTasks adds running tasks reported by the live assistant process (e.g. background_tasks_changed
// or Codex background terminals) to s.Background when not already listed from the transcript, so the session row
// never omits active background work.
func mergeLiveBackgroundTasks(s *proto.Session, live []assistantBackgroundTask) {
	nodeassistant.MergeLiveBackgroundTasks(s, live)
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

func (p *assistantProc) observedUpdateTasks() ([]string, uint64, error) {
	return nodeassistant.ObservedUpdateTasks(w12ProcDeps(p))
}

// claudeTasksSnapshotWait bounds the wait for the task list that follows a repeated initialize's success.
const claudeTasksSnapshotWait = nodeassistant.ClaudeTasksSnapshotWait

// syncClaudeTasks asks a running Claude process for its background tasks when it has reported none (#3495). Claude
// Code sends background_tasks_changed only when the set changes, never at start, and answers a repeated initialize
// control request with the current set right behind its success, an empty one included (its schema; 2.1.311). The
// node sends no initialize of its own, so the first one here is not a repeat: it asks twice. A CLI that predates the
// snapshot sends nothing, which leaves the set unknown.
func (p *assistantProc) syncClaudeTasks(ctx context.Context) {
	nodeassistant.SyncClaudeTasks(w12ProcDeps(p), ctx)
}

// refreshClaudeTaskInventory forces a fresh background-task inventory from a running Claude process even when an
// earlier (possibly stale) non-empty list was observed. It is the #20009 escape for an idle resident whose task list
// lingers after its tasks finished (the clearing background_tasks_changed event was missed in a long-lived
// conversation): the initialize control makes Claude report the current set, an empty list included. A control
// failure or a CLI that cannot answer leaves the recorded list untouched, so callers conservatively keep protecting
// it. Returns the number of tasks recorded after the refresh.
func (p *assistantProc) refreshClaudeTaskInventory(ctx context.Context) int {
	return nodeassistant.RefreshClaudeTaskInventory(w12ProcDeps(p), ctx)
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
	return p.refreshClaudeTaskInventory(ctx) == 0 && !n.hasRunningSubagent(p.id)
}

// ---- W12-2 adapters merged from assistant_w12_2_tasks_forward.go ----

// Wave 12-2 adapters for the task inventory state machine now owned by
// internal/node/assistant. The root assistantProc/codexConn types, their
// mutexes and the Node/keeper lock-ordered commitTasks stay here;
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

func (d w12TasksDeps) UpdateInventory(change func(current, kept bool) bool) {
	d.p.commitTasks(d.n, func(_ *Node, current, kept bool) bool {
		return change(current, kept)
	})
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
