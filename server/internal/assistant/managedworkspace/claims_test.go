package managedworkspace

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestStoppedHoldersAreEdgesPerMachine(t *testing.T) {
	b := NewOccupancy()
	ended := []StoppedHolder{Stopped("writer", "/work"), Stopped("writer", "/docs")}
	want := []string{"/work", "/docs"}
	const n = 8
	changes := make(chan []string, n)
	for range n {
		go func() { changes <- b.NewlyStopped("one", ended) }()
	}
	var paths []string
	for range n {
		paths = append(paths, (<-changes)...)
	}
	if !slices.Equal(paths, want) {
		t.Fatalf("simultaneous pushes drained %v", paths)
	}
	if got := b.NewlyStopped("two", ended); !slices.Equal(got, want) {
		t.Fatalf("same session on another machine drained %v", got)
	}
	b.NewlyStopped("one", nil)
	if got := b.NewlyStopped("two", ended); len(got) != 0 {
		t.Fatalf("another machine's live list reset the stop: %v", got)
	}
	if got := b.NewlyStopped("one", ended); !slices.Equal(got, want) {
		t.Fatalf("missed the next stop: %v", got)
	}
}

func TestQueueTimeSurvivesClockReversal(t *testing.T) {
	b := NewOccupancy()
	t0 := time.Now().UTC().Truncate(time.Microsecond)
	for i, now := range []time.Time{t0.Add(time.Nanosecond), t0, t0.Add(-time.Minute)} {
		if got := b.QueueTime(now); got != t0.Add(time.Duration(i)*time.Microsecond) {
			t.Fatalf("queue position %d = %v", i, got)
		}
	}
}

type checkoutQueue struct {
	book            *Occupancy
	job             *waitingCheckout
	lookups         int
	occupiedAtClaim bool
}

func (q *checkoutQueue) WorkspaceWaiters(ctx context.Context, machine, cwd string) (string, []Waiter) {
	return machine, []Waiter{WaitingTask(q.job, "next", "Title", cwd)}
}

func (q *checkoutQueue) PrioritizeOwnerRequests(context.Context) bool { return false }
func (q *checkoutQueue) WorkspaceDirectory(_ context.Context, m, path string) Directory {
	return At(m, path)
}
func (q *checkoutQueue) WorkspaceOccupant(_ context.Context, machine, path, except string, isolated bool) (string, string, string) {
	q.lookups++
	if q.occupiedAtClaim && q.lookups == 2 {
		return "concurrent", "Concurrent", path
	}
	id, dir := q.book.Claimant(At(machine, path), path, except, func(string) bool { return false })
	return id, "", dir
}

type waitingCheckout struct {
	saved, started int
	conflict       bool
	finish         func()
}

func (*waitingCheckout) Ready(context.Context, string) bool                { return true }
func (*waitingCheckout) ShowOwner(context.Context, string, string, string) {}
func (w *waitingCheckout) SaveClaim(context.Context) bool {
	w.saved++
	return !w.conflict
}
func (w *waitingCheckout) Start(_ context.Context, _ string, done func()) {
	w.started++
	w.finish = done
}

func TestWorkspaceDispatchRechecksThenReleasesFailedClaim(t *testing.T) {
	b := NewOccupancy()
	job := &waitingCheckout{}
	q := &checkoutQueue{book: &b, job: job, occupiedAtClaim: true}
	drain := func() { b.Drain(t.Context(), q, "box", "/work") }
	drain()
	if job.saved != 0 || job.started != 0 || b.Dispatching("next") {
		t.Fatal("a writer appeared during selection but the waiter claimed its directory")
	}
	job.conflict = true
	drain()
	if job.saved != 1 || job.started != 0 || b.Owns(At("box", "/work"), "next") || b.Dispatching("next") {
		t.Fatal("failed queue comparison leaked a claim or launched a task")
	}
	job.conflict = false
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(drain)
	}
	wg.Wait()
	if job.saved != 2 || job.started != 1 || !b.Owns(At("box", "/work"), "next") || !b.Dispatching("next") {
		t.Fatalf("successful saves=%d launches=%d dispatching=%v", job.saved-1, job.started, b.Dispatching("next"))
	}
	job.finish()
	if b.Dispatching("next") {
		t.Fatal("finished launch still dispatching")
	}
}
