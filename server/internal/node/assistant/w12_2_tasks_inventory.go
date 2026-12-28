// Wave 12-2 task inventory core: background-task bookkeeping for headless
// assistant processes and Codex connections. The node root keeps the
// assistantProc/codexConn types, their mutexes and the owner/keeper lock
// ordering; this package holds the inventory state machine behind the
// TaskInventoryDeps port. Every method is implemented by the node root
// adapter in assistant_w12_2_tasks_forward.go.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
)

// TaskSyncTimeout bounds one Codex background-terminal list read.
const TaskSyncTimeout = 5 * time.Second

// ClaudeTasksSnapshotWait bounds the wait for the task list that follows a
// repeated initialize's success.
const ClaudeTasksSnapshotWait = 2 * time.Second

// TaskInventoryDeps is the node process/connection state the task inventory
// core reads and mutates. Lock methods map to assistantProc.mu; callers that
// already hold the lock invoke the *Locked cores directly.
type TaskInventoryDeps interface {
	ProcLock()
	ProcUnlock()

	// Inventory fields, accessed with ProcLock held unless noted.
	Tasks() []string
	SetTasks(tasks []string)
	TaskDetails() []proto.BackgroundTask
	SetTaskDetails(details []proto.BackgroundTask)
	Tracker() *subagentlife.Tracker
	TasksObserved() bool
	SetTasksObserved(observed bool)
	TasksRevision() uint64
	BumpTasksRevision()
	SetLastActive(at time.Time)
	TasksCleaning() int

	// Sync worker bookkeeping.
	TasksSyncDone() chan struct{}
	SetTasksSyncDone(done chan struct{})
	TasksSyncAgain() bool
	SetTasksSyncAgain(again bool)

	// Lock-free lifecycle flags.
	Stopped() bool
	TaskStopPending() bool
	Retiring() bool
	Busy() bool
	Compacting() bool
	Manual() bool
	Alive() bool
	HasCodexConn() bool
	HasStdin() bool

	// Codex connection operations.
	ReadBackgroundTasks(ctx context.Context) ([]string, error)
	ConnWaitTaskSync(ctx context.Context, done <-chan struct{}) bool
	ConnSyncTasks(ctx context.Context) bool
	// RunTaskSync starts the worker loop; the adapter calls the root conn
	// method so runtime stack traces keep the node frame.
	RunTaskSync()
	// CommitTasks applies o once under the root owner/keeper/p proc locks
	// (TaskObservation.CommitLocked) and records the list when o says so.
	CommitTasks(o TaskObservation)
	ControlInitialize(ctx context.Context) error

	// Owner side effects for a committed inventory change.
	ShortID() string
	OwnerLogf(format string, args ...any)
	NotifySessionsSoon()
	SettleSoon()
}

// TaskObservation is what a process or its connection just learned about its
// background tasks: a completed read, a reported list or a stream event.
type TaskObservation interface {
	// CommitLocked applies it to the inventory and reports whether the
	// conversation's record takes the list. current: the process is its
	// conversation's; kept: it waits for the next connection. Proc lock held.
	CommitLocked(d TaskInventoryDeps, current, kept bool) (save bool)
}

// ForgetTaskInventory clears the recorded task inventory and its tracker.
func ForgetTaskInventory(d TaskInventoryDeps) {
	d.ProcLock()
	defer d.ProcUnlock()
	ForgetTaskInventoryLocked(d)
}

// ForgetTaskInventoryLocked clears the inventory while the caller holds
// proc lock.
func ForgetTaskInventoryLocked(d TaskInventoryDeps) {
	d.SetTasks(nil)
	d.SetTaskDetails(nil)
	d.Tracker().Reset()
	InvalidateUpdateTasksLocked(d)
}

// InvalidateUpdateTasks forces the next inventory read even when none was
// observed.
func InvalidateUpdateTasks(d TaskInventoryDeps) {
	d.ProcLock()
	defer d.ProcUnlock()
	InvalidateUpdateTasksLocked(d)
}

// InvalidateUpdateTasksLocked invalidates while the caller holds proc lock.
func InvalidateUpdateTasksLocked(d TaskInventoryDeps) {
	d.SetTasksObserved(false)
	d.BumpTasksRevision()
}

// TasksEmptyLocked reports an explicitly observed, empty inventory with no
// sync worker in flight. Caller holds proc lock.
func TasksEmptyLocked(d TaskInventoryDeps) bool {
	return d.TasksObserved() && len(d.Tasks()) == 0 && d.TasksSyncDone() == nil
}

// ObservedUpdateTasks returns the recorded tasks and revision once an
// inventory was explicitly observed.
func ObservedUpdateTasks(d TaskInventoryDeps) ([]string, uint64, error) {
	d.ProcLock()
	defer d.ProcUnlock()
	if !d.TasksObserved() {
		return nil, d.TasksRevision(), errors.New("runtime background inventory has not been explicitly observed")
	}
	return slices.Clone(d.Tasks()), d.TasksRevision(), nil
}

// BackgroundTaskDetailsLocked returns live task details synchronized with
// the task descriptions (including tests that seed tasks directly). Caller
// holds proc lock.
func BackgroundTaskDetailsLocked(d TaskInventoryDeps) []proto.BackgroundTask {
	tasks := d.Tasks()
	if len(tasks) == 0 {
		return nil
	}
	details := d.TaskDetails()
	if len(details) == len(tasks) {
		same := true
		for i, desc := range tasks {
			if details[i].Description != desc {
				same = false
				break
			}
		}
		if same {
			return slices.Clone(details)
		}
	}
	out := make([]proto.BackgroundTask, len(tasks))
	for i, desc := range tasks {
		out[i] = proto.BackgroundTask{
			Kind:        proto.BackgroundTaskKindShell,
			Description: desc,
		}
	}
	return out
}

// RequestTaskSync schedules one reader and coalesces triggers into a trailing
// read. The shared completion closes once the worker has drained them.
func RequestTaskSync(d TaskInventoryDeps) <-chan struct{} {
	return ScheduleTaskSync(d, true)
}

// ScheduleTaskSync schedules the sync worker. Supersede bumps the revision so
// an in-flight read can be discarded.
func ScheduleTaskSync(d TaskInventoryDeps, supersede bool) <-chan struct{} {
	d.ProcLock()
	defer d.ProcUnlock()
	if d.Stopped() {
		return nil
	}
	if d.TasksSyncDone() == nil {
		done := make(chan struct{})
		d.SetTasksSyncDone(done)
		go d.RunTaskSync()
	} else {
		d.SetTasksSyncAgain(true)
		if supersede {
			d.BumpTasksRevision()
		}
	}
	return d.TasksSyncDone()
}

// SyncTasks reports whether the inventory was observed and no sync worker
// was in flight when it checked. Callers deciding whether they can stop the
// process must recheck tasksObserved, tasksSyncDone and len(tasks) under the
// proc lock.
func SyncTasks(d TaskInventoryDeps, ctx context.Context) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return false
	}
	return WaitTaskSync(d, ctx, RequestTaskSync(d))
}

// WaitTaskSync waits for a scheduled sync completion and rechecks the
// observation state under proc lock.
func WaitTaskSync(d TaskInventoryDeps, ctx context.Context, done <-chan struct{}) bool {
	if done == nil {
		return false
	}
	select {
	case <-done:
		d.ProcLock()
		defer d.ProcUnlock()
		return ctx.Err() == nil && d.TasksObserved() && d.TasksSyncDone() == nil
	case <-ctx.Done():
		return false
	}
}

// RefreshCodexTasksForRetire refreshes an idle Codex inventory before a
// segment retire decision.
func RefreshCodexTasksForRetire(d TaskInventoryDeps, ctx context.Context) {
	d.ProcLock()
	done := d.TasksSyncDone()
	refresh := d.HasCodexConn() && d.Alive() && !d.Busy() && !d.Compacting() && !d.Manual() && !TasksEmptyLocked(d)
	d.ProcUnlock()
	if !refresh {
		return
	}
	if done != nil {
		d.ConnWaitTaskSync(ctx, done)
	} else {
		d.ConnSyncTasks(ctx)
	}
}

// RunTaskSync drains coalesced reads until no trigger remains.
func RunTaskSync(d TaskInventoryDeps) {
	d.ProcLock()
	for !d.Stopped() {
		revision := d.TasksRevision()
		d.SetTasksSyncAgain(false)
		d.ProcUnlock()
		ctx, cancel := context.WithTimeout(context.Background(), TaskSyncTimeout)
		tasks, err := d.ReadBackgroundTasks(ctx)
		cancel()
		CommitTaskSync(d, revision, tasks, err)
		d.ProcLock()
		if !d.TasksSyncAgain() {
			break
		}
	}
	done := d.TasksSyncDone()
	close(done)
	d.SetTasksSyncDone(nil)
	d.SetTasksSyncAgain(false)
	d.ProcUnlock()
}

// taskListRead is a completed background-terminal read asked for at revision.
type taskListRead struct {
	revision           uint64
	tasks              []string
	err                error
	committed, changed bool
}

func (r *taskListRead) CommitLocked(d TaskInventoryDeps, current, kept bool) bool {
	if !(current || kept) || d.Stopped() || d.TasksRevision() != r.revision || d.TasksCleaning() != 0 || d.TaskStopPending() {
		return false
	}
	r.committed = true
	d.SetTasksObserved(r.err == nil)
	d.BumpTasksRevision()
	if r.err == nil {
		r.changed = !slices.Equal(d.Tasks(), r.tasks)
		d.SetTasks(r.tasks)
		d.SetTaskDetails(subagentlife.MergeDetails(d.TaskDetails(), r.tasks, time.Now().UTC()))
	}
	return current && r.err == nil
}

// CommitTaskSync applies one completed background-terminal read through the
// root owner/keeper locking protocol.
func CommitTaskSync(d TaskInventoryDeps, revision uint64, tasks []string, err error) {
	read := taskListRead{revision: revision, tasks: tasks, err: err}
	d.CommitTasks(&read)
	if read.committed && err != nil && !errors.Is(err, context.Canceled) {
		d.OwnerLogf("assistant codex %s: list background terminals: %v", d.ShortID(), err)
	}
	if read.changed {
		d.NotifySessionsSoon()
	}
	if d.Retiring() {
		d.SettleSoon()
	}
}

// taskSnapshot is the list a background_tasks_changed event carried.
type taskSnapshot struct {
	raw     json.RawMessage
	now     time.Time
	tasks   []string
	changed bool
	err     error
}

func (s *taskSnapshot) CommitLocked(d TaskInventoryDeps, current, _ bool) bool {
	var incoming []proto.BackgroundTask
	s.tasks, incoming, s.err = d.Tracker().ApplySnapshot(s.raw, d.TaskDetails(), s.now)
	if s.err != nil {
		InvalidateUpdateTasksLocked(d)
		return false
	}
	s.changed = !slices.Equal(d.Tasks(), s.tasks)
	d.SetTasks(s.tasks)
	d.SetTaskDetails(incoming)
	d.SetTasksObserved(true)
	d.BumpTasksRevision()
	d.SetLastActive(s.now)
	return current
}

// RecordBackgroundTasksChanged applies a snapshot and reports whether the
// task descriptions changed. It preserves the difference between an explicit
// empty runtime event and an absent, null or malformed list. Unknown evidence
// keeps existing task descriptions, so it cannot erase visible active work.
// The process takes the list even when its conversation has gone on without
// it; only the current process's list is recorded.
func RecordBackgroundTasksChanged(d TaskInventoryDeps, raw json.RawMessage) (tasks []string, changed bool, err error) {
	s := taskSnapshot{raw: raw, now: time.Now().UTC()}
	d.CommitTasks(&s)
	return s.tasks, s.changed, s.err
}

// taskEvent is one task_started, task_updated or task_notification line.
type taskEvent struct {
	subtype          string
	line             []byte
	now              time.Time
	handled, changed bool
}

func (e *taskEvent) CommitLocked(d TaskInventoryDeps, current, _ bool) bool {
	var tasks []string
	var details []proto.BackgroundTask
	tasks, details, e.handled, e.changed = d.Tracker().ApplyStreamEvent(e.subtype, e.line, BackgroundTaskDetailsLocked(d), e.now)
	if !e.handled {
		return false
	}
	d.SetTasks(tasks)
	d.SetTaskDetails(details)
	d.BumpTasksRevision()
	d.SetLastActive(e.now)
	return current
}

// RecordStreamTaskEvent updates live background-task tracking from
// task_started, task_updated and task_notification stream events (#29494),
// under the same ownership rule as RecordBackgroundTasksChanged.
func RecordStreamTaskEvent(d TaskInventoryDeps, subtype string, line []byte) (handled, changed bool) {
	e := taskEvent{subtype: subtype, line: line, now: time.Now().UTC()}
	d.CommitTasks(&e)
	return e.handled, e.changed
}

// SyncClaudeTasks asks a running Claude process for its background tasks when
// it has reported none (#3495). Claude Code sends background_tasks_changed only
// when the set changes, never at start, and answers a repeated initialize
// control request with the current set right behind its success, an empty one
// included (its schema; 2.1.311). The node sends no initialize of its own, so
// the first one here is not a repeat: it asks twice. A CLI that predates the
// snapshot sends nothing, which leaves the set unknown.
func SyncClaudeTasks(d TaskInventoryDeps, ctx context.Context) {
	if !d.HasStdin() || !d.Alive() {
		return // no process to ask
	}
	for range 2 {
		d.ProcLock()
		observed, revision := d.TasksObserved(), d.TasksRevision()
		d.ProcUnlock()
		if observed {
			return
		}
		if err := d.ControlInitialize(ctx); err != nil {
			return
		}
		deadline := time.Now().Add(ClaudeTasksSnapshotWait)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			d.ProcLock()
			changed := d.TasksRevision() != revision
			d.ProcUnlock()
			if changed {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// RefreshClaudeTaskInventory forces a fresh inventory from a running Claude
// process even when an earlier, possibly stale, non-empty list was observed. It
// is the #20009 escape for an idle resident whose task list lingers after its
// tasks finished (the clearing background_tasks_changed event was missed in a
// long-lived conversation): the initialize control makes Claude report the
// current set, an empty list included. A control failure or a CLI that cannot
// answer leaves the recorded list untouched, so callers conservatively keep
// protecting it. Returns the number of tasks recorded after the refresh.
func RefreshClaudeTaskInventory(d TaskInventoryDeps, ctx context.Context) int {
	if !d.HasStdin() || !d.Alive() {
		d.ProcLock()
		defer d.ProcUnlock()
		return len(d.Tasks())
	}
	for range 2 {
		d.ProcLock()
		revision := d.TasksRevision()
		d.ProcUnlock()
		if err := d.ControlInitialize(ctx); err != nil {
			break
		}
		deadline := time.Now().Add(ClaudeTasksSnapshotWait)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			d.ProcLock()
			changed := d.TasksRevision() != revision
			d.ProcUnlock()
			if changed {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	d.ProcLock()
	defer d.ProcUnlock()
	return len(d.Tasks())
}

// MergeLiveBackgroundTasks adds running tasks reported by the live assistant
// process to the session row when not already listed from the transcript.
func MergeLiveBackgroundTasks(s *proto.Session, live []proto.BackgroundTask) {
	subagentlife.MergeLive(s, live, subagentlife.BlockingDescRunes)
}
