package agentdelivery

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type eventRecorder struct {
	t       *testing.T
	batches [][]db.WorkEvent
	block   <-chan struct{}
}

func (s *eventRecorder) AddWorkEvent(context.Context, db.WorkEvent) error {
	s.t.Error("unexpected single event write")
	return nil
}

func (s *eventRecorder) AddWorkEvents(ctx context.Context, events []db.WorkEvent) error {
	if db.PoolRoleFromContext(ctx) != db.PoolBackground {
		s.t.Error("foreground event write")
	}
	s.batches = append(s.batches, events)
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestWorkEventBatchDelayAndDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q WorkEventQueue
		q.Start()
		var writes sync.WaitGroup
		st := &eventRecorder{t: t}
		send := func(kind string) bool {
			return q.Enqueue(t.Context(), st, db.WorkEvent{Kind: kind}, &writes, t.Errorf)
		}
		send("first")
		<-time.After(499 * time.Millisecond)
		send("second")
		synctest.Wait()
		if len(st.batches) != 0 {
			t.Fatal("early partial batch")
		}
		<-time.After(time.Millisecond)
		synctest.Wait()
		if len(st.batches) != 1 || len(st.batches[0]) != 2 || st.batches[0][1].Kind != "second" {
			t.Fatalf("timed batch: %v", st.batches)
		}
		send("last")
		before := time.Now()
		q.Drain(t.Context())
		q.Drain(t.Context())
		writes.Wait()
		if send("late") || len(st.batches) != 2 || st.batches[1][0].Kind != "last" || time.Since(before) != 0 {
			t.Fatal("drain did not flush immediately and stop admission")
		}
		q.Start()
		if !send("restarted") {
			t.Fatal("restarted service rejected an event")
		}
		q.Drain(t.Context())
	})
}

func TestWorkEventFullBatchAndOverflow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q WorkEventQueue
		q.Start()
		var writes sync.WaitGroup
		release := make(chan struct{})
		st := &eventRecorder{t: t, block: release}
		send := func() bool { return q.Enqueue(t.Context(), st, db.WorkEvent{Kind: "observed"}, &writes, t.Errorf) }
		for range 32 {
			if !send() {
				t.Fatal("first batch rejected")
			}
		}
		synctest.Wait()
		if len(st.batches) != 1 || len(st.batches[0]) != 32 {
			t.Fatal("full batch waited for timer")
		}
		for range workQueueSize {
			if !send() {
				t.Fatal("premature overflow")
			}
		}
		if send() {
			t.Fatal("overflow was accepted")
		}
		done := make(chan struct{})
		go func() { q.Drain(t.Context()); close(done) }()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("drain skipped active write")
		default:
		}
		close(release)
		<-done
		writes.Wait()
		count := 0
		for _, b := range st.batches {
			if len(b) > 32 {
				t.Fatal("oversized batch")
			}
			count += len(b)
		}
		if count != workQueueSize+32 {
			t.Fatalf("drained %d events", count)
		}
	})
}

func TestWorkEventDrainBudgetCancelsStalledBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q WorkEventQueue
		q.Start()
		var writes sync.WaitGroup
		st := &eventRecorder{t: t, block: make(chan struct{})}
		enqueue := func(store eventStore) bool {
			return q.Enqueue(t.Context(), store, db.WorkEvent{Kind: "observed"}, &writes, t.Errorf)
		}
		if enqueue(nil) || enqueue((*eventRecorder)(nil)) {
			t.Fatal("accepted a missing store")
		}
		for range workBatchSize {
			if !enqueue(st) {
				t.Fatal("rejected first batch")
			}
		}
		synctest.Wait()
		if len(st.batches) != 1 {
			t.Fatal("first batch did not start")
		}
		for range workQueueSize {
			if !enqueue(st) {
				t.Fatal("premature overflow")
			}
		}

		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		<-time.After(1500 * time.Millisecond) // Other shutdown work consumes part of the budget.
		start := time.Now()
		q.Drain(ctx)
		writes.Wait()
		if elapsed := time.Since(start); elapsed != 500*time.Millisecond || len(st.batches) != 1 {
			t.Fatalf("drain took %v and attempted %d batches", elapsed, len(st.batches))
		}
		if q.jobs != nil || enqueue(st) {
			t.Fatal("worker or admission still active")
		}
		q.Start()
		st.block = nil
		if !enqueue(st) {
			t.Fatal("restart rejected a new event")
		}
		q.Drain(t.Context())
		writes.Wait()
		if len(st.batches) != 2 || len(st.batches[1]) != 1 {
			t.Fatal("restart replayed discarded events")
		}
	})
}

func TestWorkEventDrainAlreadyCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q WorkEventQueue
		var writes sync.WaitGroup
		st := &eventRecorder{t: t}
		q.Enqueue(t.Context(), st, db.WorkEvent{Kind: "pending"}, &writes, t.Errorf)
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		q.Drain(ctx)
		writes.Wait()
		if len(st.batches) != 0 {
			t.Fatal("canceled shutdown started a new write")
		}
	})
}
