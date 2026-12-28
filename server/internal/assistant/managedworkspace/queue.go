package managedworkspace

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
)

// QueueTime orders admissions at database precision, including a frozen clock.
func (b *Occupancy) QueueTime(now time.Time) time.Time {
	now = now.UTC().Truncate(time.Microsecond)
	b.mu.Lock()
	defer b.mu.Unlock()
	if !now.After(b.lastQueued) {
		now = b.lastQueued.Add(time.Microsecond)
	}
	b.lastQueued = now
	return now
}

func (b *Occupancy) Dispatching(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dispatching[id]
}

// Queue reads the current plan bindings after a release. An already
// dispatching task prevents another start on the same directory.
type Queue interface {
	WorkspaceLookup
	WorkspaceWaiters(ctx context.Context, machine, cwd string) (effective string, waiters []Waiter)
	PrioritizeOwnerRequests(context.Context) bool
}

// QueuedTask binds one plan slot to its prerequisite check, durable writes
// and the asynchronous launch. SaveClaim compares the original queue entry.
type QueuedTask interface {
	Ready(ctx context.Context, machine string) bool
	SaveClaim(context.Context) bool
	ShowOwner(ctx context.Context, machine, id, title string)
	Start(ctx context.Context, machine string, finished func())
}

type Waiter struct {
	task                QueuedTask
	id, title, path     string
	requested, override bool
	priority            string
	queued, created     time.Time
	plan                string
	index               int
	owner               string
	blocked             bool
}

func WaitingTask(task QueuedTask, id, title, path string) Waiter {
	return Waiter{task: task, id: id, title: title, path: path}
}

func (w Waiter) QueuedBehind(owner string, blockers []string, at time.Time) Waiter {
	w.owner, w.blocked, w.queued = owner, len(blockers) > 0, at
	return w
}

func (w Waiter) InPlan(id string, created time.Time, index int) Waiter {
	w.plan, w.created, w.index = id, created, index
	return w
}

func (w Waiter) WithPriority(priority string, requested, override bool) Waiter {
	w.priority, w.requested, w.override = priority, requested, override
	return w
}

// Drain starts at most one eligible waiter. Read the plan again under dequeue,
// recheck the directory under admission and publish only a successful claim.
func (b *Occupancy) Drain(ctx context.Context, queue Queue, machine, cwd string) {
	b.dequeue.Lock()
	defer b.dequeue.Unlock()
	machine, waiters := queue.WorkspaceWaiters(ctx, machine, cwd)
	if len(waiters) == 0 {
		return
	}
	if owner, title, _ := queue.WorkspaceOccupant(ctx, machine, cwd, "", false); owner != "" {
		for _, w := range waiters {
			if w.owner != owner || w.blocked {
				w.task.ShowOwner(ctx, machine, owner, title)
			}
		}
		return
	}
	boost := queue.PrioritizeOwnerRequests(ctx)
	slices.SortFunc(waiters, func(a, b Waiter) int {
		return autonomy.CompareAdmissionQueueEntry(boost,
			a.requested, a.override, a.priority, a.queued, a.created, a.plan, a.index, a.id,
			b.requested, b.override, b.priority, b.queued, b.created, b.plan, b.index, b.id)
	})
	for i, w := range waiters {
		if !w.task.Ready(ctx, machine) {
			continue
		}
		if owner, _, _ := b.Reserve(ctx, queue, machine, w.path, w.id, false); owner != "" {
			return
		}
		if !w.task.SaveClaim(ctx) {
			b.Release(w.id)
			return
		}
		b.mu.Lock()
		b.dispatching[w.id] = true
		b.mu.Unlock()
		for _, next := range waiters[i+1:] {
			next.task.ShowOwner(ctx, machine, w.id, w.title)
		}
		w.task.Start(ctx, machine, func() {
			b.mu.Lock()
			delete(b.dispatching, w.id)
			b.mu.Unlock()
		})
		return
	}
}
