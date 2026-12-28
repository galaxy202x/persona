package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Serial workspace queueing and deterministic FIFO auto-start (#13142).
//
// When a task targeting an existing workspace opts into queueing (workspace.queue == true) or names the occupying
// task in its after prerequisites, occupancy at admission parks the task in a durable TaskQueue entry instead of
// failing into a start-error card. When the occupying task completes, is accepted/cancelled, or otherwise releases
// the workspace (and any after prerequisites are satisfied), the hub deterministically dequeues and starts the next
// FIFO waiter for that (machine, workspace) without timers or polling.

const workspaceQueueKey = "workspace_occupied"

// taskWorkspaceWait identifies the occupied (machine, path) a workspace-queued task waits on and the occupying task
// last observed holding it.
type taskWorkspaceWait struct {
	Machine    string `json:"machine"`
	Path       string `json:"path"`
	OwnerID    string `json:"owner_id,omitempty"`
	OwnerTitle string `json:"owner_title,omitempty"`
}

// workspaceBusyQueueError is returned by admitTaskWorkspace when an existing workspace is occupied by another open
// task and the caller opted into serial workspace queueing instead of failing immediately.
type workspaceBusyQueueError struct {
	machine    string
	path       string
	ownerID    string
	ownerTitle string
}

func (e *workspaceBusyQueueError) Error() string {
	return fmt.Sprintf("workspace %s on %s is occupied by task %s (%s); queued", e.path, e.machine, e.ownerID, e.ownerTitle)
}

// shouldQueueExistingWorkspace reports whether task t should enter the serial workspace queue rather than failing
// immediately when its existing workspace is occupied by owner.
func (s *Service) shouldQueueExistingWorkspace(t PlanTask, ownerID string) bool {
	if t.RequestGate != "" || t.Workspace == nil || t.Workspace.Mode != workspaceExisting {
		return false
	}
	if t.Workspace.Queue {
		return true
	}
	if t.WorkspaceInferred {
		return false
	}
	return s.taskWaitsAfter(t, ownerID)
}

// taskWaitsAfter reports whether task t (or its bound to-do) directly or transitively lists targetID in its after
// prerequisites.
func (s *Service) taskWaitsAfter(t PlanTask, targetID string) bool {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return false
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	queue := cleanIDs(t.After)
	if todoID := firstNonEmpty(t.TodoID, t.ReuseTodo); todoID != "" {
		if td := s.todos.todos[todoID]; td != nil {
			queue = cleanIDs(slices.Concat(queue, td.After))
		}
	}
	seen := map[string]bool{}
	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if id == targetID {
			return true
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if dep := s.todos.todos[id]; dep != nil {
			queue = append(queue, dep.After...)
		}
	}
	return false
}

func (s *Service) workspaceWaitReason(ctx context.Context, machine, cwd, ownerID, ownerTitle string) string {
	return i18n.T(s.lang(ctx), "assistant-tasks_workspace.queued", i18n.Args{
		"id":      ownerID,
		"title":   ownerTitle,
		"machine": machine,
		"path":    cwd,
	})
}

// workspaceQueueEntry builds a durable TaskQueue entry for a task waiting behind owner on (machine, cwd).
// If before is already a workspace queue entry, its original QueuedAt is preserved so FIFO order never resets.
func (s *Service) workspaceQueueEntry(ctx context.Context, machine, cwd, ownerID, ownerTitle string, retry bool, before *TaskQueue) TaskQueue {
	now := s.tasks.workspaces.QueueTime(time.Now())
	queuedAt, attempt := now, 1
	if before != nil && before.Key == workspaceQueueKey {
		queuedAt = before.QueuedAt
		attempt = before.Attempt + 1
		retry = before.Retry
	}

	return TaskQueue{
		Key:      workspaceQueueKey,
		Reason:   s.workspaceWaitReason(ctx, machine, cwd, ownerID, ownerTitle),
		Attempt:  attempt,
		QueuedAt: queuedAt,
		NextAt:   now,
		Retry:    retry,
		Workspace: &taskWorkspaceWait{
			Machine:    machine,
			Path:       cwd,
			OwnerID:    ownerID,
			OwnerTitle: ownerTitle,
		},
	}
}

// workspaceAfterWaitEntry builds a TaskQueue entry for a workspace-queued task whose target workspace is now free
// while one or more after prerequisites are still unsatisfied.
func (s *Service) workspaceAfterWaitEntry(ctx context.Context, machine, cwd string, blockers []string, before *TaskQueue) TaskQueue {
	now := s.tasks.workspaces.QueueTime(time.Now())
	queuedAt, attempt, retry := now, 1, false
	if before != nil && before.Key == workspaceQueueKey {
		queuedAt, attempt, retry = before.QueuedAt, max(1, before.Attempt), before.Retry
	}
	reason := i18n.T(s.lang(ctx), "assistant-tasks_workspace.queued_after", i18n.Args{
		"blockers": strings.Join(blockers, ", "),
		"machine":  machine,
		"path":     cwd,
	})
	return TaskQueue{
		Key:      workspaceQueueKey,
		Reason:   reason,
		Attempt:  attempt,
		QueuedAt: queuedAt,
		NextAt:   now,
		Retry:    retry,
		Blockers: blockers,
		Workspace: &taskWorkspaceWait{
			Machine: machine,
			Path:    cwd,
		},
	}
}

// workspaceQueuePending reports whether todo currently has a pending workspace-queued start in its bound plan.
func (s *Service) workspaceQueuePending(ctx context.Context, todo Todo) bool {
	plan, index, err := s.currentPlanAssignment(ctx, todo)
	return err == nil && plan.Tasks[index].Queue != nil && plan.Tasks[index].Queue.Key == workspaceQueueKey
}

// queueWorkspaceBusy parks task (planID, i) in the durable workspace queue when admission observes occupancy.
// After persisting, it immediately re-checks whether the workspace became free during the handoff so a concurrent
// completion of the occupying task can never be missed.
func (s *Service) queueWorkspaceBusy(planID string, i int, t PlanTask, busy *workspaceBusyQueueError, retry bool) {
	ctx, cancel := context.WithTimeout(context.Background(), taskFailTimeout)
	defer cancel()
	if todo, ok := s.todoNow(t.TodoID); !ok || todo.DoneAt != nil || todo.Cancelled() || todo.StartError != "" || (todo.SomedayUntil != nil && todo.SomedayUntil.After(time.Now())) {
		s.clearAdmissionQueue(ctx, planID, i, t.TodoID)
		return
	}
	if err := s.patchPlanTask(ctx, planID, i, func(pt *PlanTask) {
		if pt.TodoID != t.TodoID {
			return
		}
		q := s.workspaceQueueEntry(ctx, busy.machine, busy.path, busy.ownerID, busy.ownerTitle, retry, pt.Queue)
		pt.Queue = &q
		pt.Placement = queuedPlacement(t, &q)
		pt.Error, pt.ErrorCode, pt.ErrorArgs = "", "", nil
	}); err != nil {
		s.logf("task %s: workspace queue: persist: %v", t.TodoID, err)
		return
	}
	s.logf("task %s: queued for workspace %s on %s behind %s (%s)", t.TodoID, busy.path, busy.machine, busy.ownerID, busy.ownerTitle)
	// Re-check after persisting in case the occupying task finished between admission and persistence.
	if id, _, _ := s.WorkspaceOccupant(ctx, busy.machine, busy.path, "", false); id == "" {
		s.drainWorkspaceQueue(ctx, busy.machine, busy.path)
	}
}

// clearWorkspaceQueueEntry removes a workspace queue entry from a started plan task when its to-do has ended or
// been cancelled, removing the JSON key so TaskPlansQueued stops scanning the plan.
func (s *Service) clearWorkspaceQueueEntry(ctx context.Context, planID string, index int, todoID string) {
	if err := s.patchPlanTask(ctx, planID, index, func(pt *PlanTask) {
		if pt.TodoID == todoID && pt.Queue != nil && pt.Queue.Key == workspaceQueueKey {
			pt.Queue = nil
		}
	}); err != nil {
		s.logf("task %s: workspace queue: clear: %v", todoID, err)
	}
}

type workspaceQueueCandidate struct {
	s            *Service
	conversation string
	task         PlanTask
	todo         Todo
}

// drainWorkspaceQueue is called when the folder cwd on machine may have been let go. Occupancy is folder overlap
// (WorkspaceOccupant, #22426), so the waiters it may free are queued on cwd itself or on any folder inside or around
// it: each such queue key is drained (drainWorkspaceQueueKey), the exact one first.
func (s *Service) drainWorkspaceQueue(ctx context.Context, machine, cwd string) {
	if strings.TrimSpace(machine) == "" || strings.TrimSpace(cwd) == "" {
		return
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	effMachine := s.effectiveBoardMachine(machine)
	key, container := s.taskDirScope(dctx, machine)
	released := key(cwd)
	targets := []managedworkspace.Directory{managedworkspace.At(machine, cwd)}
	seen := map[string]bool{released: true}
	for _, p := range s.queueCandidatePlans(dctx) {
		if p.State != planStarted {
			continue
		}
		for _, pt := range p.Tasks {
			q := pt.Queue
			if q == nil || q.Key != workspaceQueueKey || q.Workspace == nil || s.effectiveBoardMachine(q.Workspace.Machine) != effMachine {
				continue
			}
			dir := key(q.Workspace.Path)
			if seen[dir] || !managedworkspace.DirsOverlap(dir, released, container) {
				continue
			}
			seen[dir] = true
			targets = append(targets, managedworkspace.At(q.Workspace.Machine, q.Workspace.Path))
		}
	}
	for _, target := range targets {
		machine, path := target.Location()
		s.drainWorkspaceQueueKey(dctx, machine, path)
	}
}

// drainWorkspaceQueueKey deterministically dequeues and auto-starts at most one eligible FIFO task queued on exactly
// (machine, cwd) once the workspace is free and that task's after prerequisites are satisfied.
func (s *Service) drainWorkspaceQueueKey(ctx context.Context, machine, cwd string) {
	if strings.TrimSpace(machine) == "" || strings.TrimSpace(cwd) == "" {
		return
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	if err := s.ensureTodosLoaded(dctx); err != nil {
		s.logf("workspace queue: load todos: %v", err)
		return
	}

	s.tasks.workspaces.Drain(dctx, s, machine, cwd)
}

func (s *Service) PrioritizeOwnerRequests(ctx context.Context) bool {
	return prioritizeOwnerRequestsOf(s.settings(ctx))
}

// WorkspaceWaiters reads live task bindings and clears obsolete queue rows.
func (s *Service) WorkspaceWaiters(dctx context.Context, machine, cwd string) (string, []managedworkspace.Waiter) {
	effMachine := s.effectiveBoardMachine(machine)
	dirKeyFn := s.taskDirKey(dctx, machine)
	targetDirKey := dirKeyFn(cwd)

	var waiters []managedworkspace.Waiter
	for _, p := range s.queueCandidatePlans(dctx) {
		if p.State != planStarted {
			continue
		}
		for i := range p.Tasks {
			pt := p.Tasks[i]
			q := pt.Queue
			if pt.TodoID == "" || pt.Error != "" || q == nil || q.Key != workspaceQueueKey || q.Workspace == nil {
				continue
			}
			if s.effectiveBoardMachine(q.Workspace.Machine) != effMachine ||
				s.taskDirKey(dctx, q.Workspace.Machine)(q.Workspace.Path) != targetDirKey {
				continue
			}
			todo, ok := s.todoNow(pt.TodoID)
			if !ok || todo.DoneAt != nil || todo.Cancelled() || todo.StartError != "" || pt.hasOtherAgent(todo) || (todo.SomedayUntil != nil && todo.SomedayUntil.After(time.Now())) {
				s.clearWorkspaceQueueEntry(dctx, p.ID, i, pt.TodoID)
				continue
			}
			if q.Claimed {
				if s.tasks.workspaces.Dispatching(pt.TodoID) {
					return effMachine, nil // an auto-start for this workspace is already in flight in this process
				}
				// Claimed by an earlier process before a crash or by a peer hub: never replay automatically.
				continue
			}
			pt.planID, pt.planIndex = p.ID, i
			job := &workspaceQueueCandidate{s: s, conversation: p.Conversation, task: pt, todo: todo}
			waiters = append(waiters, managedworkspace.WaitingTask(job, pt.TodoID, todo.Title, q.Workspace.Path).
				QueuedBehind(q.Workspace.OwnerID, q.Blockers, q.QueuedAt).
				InPlan(p.ID, p.CreatedAt, i).
				WithPriority(todo.Priority, todo.OwnerRequested, todo.OwnerPriorityOverride))
		}
	}
	return effMachine, waiters
}

func (w *workspaceQueueCandidate) Ready(ctx context.Context, machine string) bool {
	s, pt := w.s, w.task
	readiness, err := s.taskTodoReadiness(ctx, w.todo, pt)
	if err != nil {
		s.logf("task %s: workspace queue: read prerequisites: %v", pt.TodoID, err)
		return false
	}
	if readiness.ready() {
		return true
	}
	blockers := readiness.refs()
	if len(readiness.after) == 0 {
		q := s.blockerWaitQueue(ctx, blockers)
		q.Retry = pt.Queue.Retry
		s.replaceTaskQueue(ctx, pt, q, queueCAS)
	} else if pt.Queue.Workspace.OwnerID != "" || !slices.Equal(pt.Queue.Blockers, blockers) {
		updated := s.workspaceAfterWaitEntry(ctx, machine, pt.Queue.Workspace.Path, blockers, pt.Queue)
		s.replaceTaskQueue(ctx, pt, &updated, queueCAS)
	}
	return false
}

func (w *workspaceQueueCandidate) SaveClaim(ctx context.Context) bool {
	claimed := *w.task.Queue
	claimed.Claimed = true
	claimed.Blockers = nil
	claimed.NextAt = time.Now().UTC()
	if !w.s.replaceTaskQueue(ctx, w.task, &claimed, queueCAS) {
		return false
	}
	w.task.Queue = &claimed
	return true
}

func (w *workspaceQueueCandidate) ShowOwner(ctx context.Context, machine, id, title string) {
	q := w.task.Queue
	updated := w.s.workspaceQueueEntry(ctx, machine, q.Workspace.Path, id, title, q.Retry, q)
	updated.Attempt = q.Attempt // Display refresh is not a new refusal attempt.
	w.s.replaceTaskQueue(ctx, w.task, &updated, queueCAS)
}

func (w *workspaceQueueCandidate) Start(ctx context.Context, machine string, finished func()) {
	t := w.task
	w.s.logf("task %s: workspace %s on %s is free; dequeuing FIFO waiter", t.TodoID, t.Queue.Workspace.Path, machine)
	w.s.startPlanTaskAsync(t.planID, w.conversation, t.planIndex, t, t.Queue.Retry, finished)
}

// onTodoWorkspaceReleased handles a to-do that completed, was accepted/cancelled, failed, or was deleted:
//   - clears its own workspace queue entry if it was cancelled/closed before starting,
//   - drains the FIFO workspace queue for every workspace it occupied, and
//   - wakes any workspace-queued task waiting on it as an after prerequisite when maySatisfyAfter is true.
func (s *Service) onTodoWorkspaceReleased(ctx context.Context, before Todo, maySatisfyAfter bool) {
	if current, ok := s.todoNow(before.ID); ok && current.DoneAt != nil {
		s.todos.reclaimWake.Notify()
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()

	// Release any in-memory admission claim held by this task without re-entering drain.
	claimed := s.tasks.workspaces.Release(before.ID)
	s.retireStaleSupervisionForTodo(rctx, before.ID)

	plans := s.queueCandidatePlans(rctx)
	var hasWorkspaceQueue bool
	for _, p := range plans {
		if p.State != planStarted {
			continue
		}
		for i, pt := range p.Tasks {
			if pt.Queue == nil || pt.Queue.Key != workspaceQueueKey {
				continue
			}
			hasWorkspaceQueue = true
			if pt.TodoID == before.ID {
				s.clearWorkspaceQueueEntry(rctx, p.ID, i, before.ID)
			}
		}
	}
	if !hasWorkspaceQueue {
		return
	}

	seen := map[string]bool{}
	var targets []managedworkspace.Directory
	addTarget := func(machine, cwd string) {
		if strings.TrimSpace(machine) == "" || strings.TrimSpace(cwd) == "" {
			return
		}
		eff := s.effectiveBoardMachine(machine)
		key := eff + "\x00" + s.taskDirKey(rctx, machine)(cwd)
		if seen[key] {
			return
		}
		seen[key] = true
		targets = append(targets, managedworkspace.At(eff, cwd))
	}
	for _, a := range before.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			addTarget(a.MachineID, a.Cwd)
		}
	}
	for _, c := range claimed {
		addTarget(c.Location())
	}
	if maySatisfyAfter && before.ID != "" {
		for _, p := range plans {
			if p.State != planStarted {
				continue
			}
			for _, pt := range p.Tasks {
				if pt.Queue == nil || pt.Queue.Key != workspaceQueueKey || pt.Queue.Workspace == nil || pt.TodoID == before.ID {
					continue
				}
				after := cleanIDs(pt.After)
				if td, ok := s.todoNow(pt.TodoID); ok {
					after = cleanIDs(slices.Concat(after, td.After))
				}
				if slices.Contains(after, before.ID) {
					addTarget(pt.Queue.Workspace.Machine, pt.Queue.Workspace.Path)
				}
			}
		}
	}
	for _, target := range targets {
		machine, path := target.Location()
		s.drainWorkspaceQueue(rctx, machine, path)
	}
}

// drainWorkspaceQueuesForPrereq checks workspace-queued tasks whose after list names prereqID (e.g. after a
// prerequisite PR transitions to MERGED).
func (s *Service) drainWorkspaceQueuesForPrereq(ctx context.Context, prereqID string) {
	prereqID = strings.TrimSpace(prereqID)
	if prereqID == "" {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	seen := map[string]bool{}
	var targets []managedworkspace.Directory
	for _, p := range s.queueCandidatePlans(rctx) {
		if p.State != planStarted {
			continue
		}
		for _, pt := range p.Tasks {
			if pt.Queue == nil || pt.Queue.Key != workspaceQueueKey || pt.Queue.Workspace == nil || pt.TodoID == "" {
				continue
			}
			after := cleanIDs(pt.After)
			if td, ok := s.todoNow(pt.TodoID); ok {
				after = cleanIDs(slices.Concat(after, td.After))
			}
			if !slices.Contains(after, prereqID) {
				continue
			}
			eff := s.effectiveBoardMachine(pt.Queue.Workspace.Machine)
			key := eff + "\x00" + s.taskDirKey(rctx, pt.Queue.Workspace.Machine)(pt.Queue.Workspace.Path)
			if seen[key] {
				continue
			}
			seen[key] = true
			targets = append(targets, managedworkspace.At(eff, pt.Queue.Workspace.Path))
		}
	}
	for _, target := range targets {
		machine, path := target.Location()
		s.drainWorkspaceQueueKey(rctx, machine, path)
	}
}

// sweepWorkspaceQueues reconciles all persisted workspace-queued tasks (cleaning up cancelled/ended ones and
// starting ready FIFO waiters after a hub restart).
func (s *Service) sweepWorkspaceQueues(ctx context.Context) {
	seen := map[string]bool{}
	var targets []managedworkspace.Directory
	for _, p := range s.queueCandidatePlans(ctx) {
		if p.State != planStarted {
			continue
		}
		for i, pt := range p.Tasks {
			if pt.Queue == nil || pt.Queue.Key != workspaceQueueKey {
				continue
			}
			if pt.Queue.Workspace == nil {
				s.clearWorkspaceQueueEntry(ctx, p.ID, i, pt.TodoID)
				continue
			}
			eff := s.effectiveBoardMachine(pt.Queue.Workspace.Machine)
			key := eff + "\x00" + s.taskDirKey(ctx, pt.Queue.Workspace.Machine)(pt.Queue.Workspace.Path)
			if seen[key] {
				continue
			}
			seen[key] = true
			targets = append(targets, managedworkspace.At(eff, pt.Queue.Workspace.Path))
		}
	}
	for _, target := range targets {
		machine, path := target.Location()
		s.drainWorkspaceQueueKey(ctx, machine, path)
	}
}

// drainStoppedWorkspaceHolders runs on machine's session list: an Agent of an open to-do whose session has just ended
// (listed, and every row naming it stopped or archived) no longer holds its folder (taskAgentHoldsWorkspace), though
// its to-do stays open and nothing releases it. The waiters that folder blocked are drained on that transition only
// (the workspace owner remembers the previous list), so a list push costs no plan scan otherwise.
func (s *Service) drainStoppedWorkspaceHolders(ctx context.Context, machine string, list []proto.Session) {
	var ended []managedworkspace.StoppedHolder
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.DoneAt != nil || t.Cancelled() {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID != machine || a.Cwd == "" || a.ReleasedAt != nil || a.DismissedAt != nil || a.StartError != "" {
				continue
			}
			listed, live := false, false
			for _, c := range list {
				if sessionNamesID(c, a.SessionID) {
					listed = true
					live = live || !(c.Archived || switchStopped(c))
				}
			}
			if listed && !live {
				ended = append(ended, managedworkspace.Stopped(a.SessionID, a.Cwd))
			}
		}
	}
	s.todos.mu.RUnlock()
	drain := s.tasks.workspaces.NewlyStopped(machine, ended)
	if len(drain) == 0 {
		return
	}
	go func() {
		for _, cwd := range drain {
			s.drainWorkspaceQueue(context.WithoutCancel(ctx), machine, cwd)
		}
	}()
}
