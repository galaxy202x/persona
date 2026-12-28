package agentdelivery

import (
	"context"
	"maps"
	"reflect"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const (
	workBatchSize  = 32
	workBatchDelay = 500 * time.Millisecond
	workQueueSize  = 256
)

type eventStore interface {
	AddWorkEvent(context.Context, db.WorkEvent) error
}

type batchStore interface {
	AddWorkEvents(context.Context, []db.WorkEvent) error
}

type queuedEvent struct {
	store  eventStore
	event  db.WorkEvent
	queued time.Time
}

// WorkEventQueue owns one worker while observations are pending. Database
// calls never hold the admission lock. A full queue drops the newest event.
type WorkEventQueue struct {
	mu      sync.Mutex
	jobs    chan queuedEvent
	done    chan struct{}
	cancel  context.CancelFunc
	started bool
	stopped bool
}

func (q *WorkEventQueue) Start() {
	q.mu.Lock()
	for q.stopped && q.jobs != nil {
		done := q.done
		q.mu.Unlock()
		<-done
		q.mu.Lock()
	}
	q.started, q.stopped = true, false
	q.mu.Unlock()
}

func (q *WorkEventQueue) Enqueue(ctx context.Context, st eventStore, e db.WorkEvent, writes *sync.WaitGroup, logf func(string, ...any)) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped || ctx.Err() != nil || st == nil || (reflect.ValueOf(st).Kind() == reflect.Pointer && reflect.ValueOf(st).IsNil()) {
		return false
	}
	if q.jobs == nil {
		q.jobs = make(chan queuedEvent, workQueueSize)
		q.done = make(chan struct{})
		worker, cancel := context.WithCancel(db.Background(context.Background()))
		q.cancel = cancel
		go q.run(worker, q.jobs, writes, logf)
	}
	e.Detail = maps.Clone(e.Detail)
	writes.Add(1)
	select {
	case q.jobs <- queuedEvent{st, e, time.Now()}:
		return true
	default:
		writes.Done()
		return false
	}
}

// Drain closes admission before waking a partial batch and joins the last write.
// The shutdown deadline also cancels a write already in progress. Capture
// this worker's cancellation handle so a late drain cannot stop a new run.
func (q *WorkEventQueue) Drain(ctx context.Context) {
	q.mu.Lock()
	if q.jobs == nil {
		q.stopped = true
		q.mu.Unlock()
		return
	}
	done, cancel := q.done, q.cancel
	if ctx.Err() != nil {
		cancel()
	}
	if !q.stopped {
		q.stopped = true
		close(q.jobs)
	}
	q.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		cancel()
		<-done
	}
}

func (q *WorkEventQueue) finishLocked() {
	q.cancel()
	q.cancel, q.jobs = nil, nil
	close(q.done)
}

func (q *WorkEventQueue) run(ctx context.Context, jobs <-chan queuedEvent, writes *sync.WaitGroup, logf func(string, ...any)) {
	for first := range jobs {
		batch := make([]queuedEvent, 1, workBatchSize)
		batch[0] = first
		if _, ok := first.store.(batchStore); ok {
			timer := time.NewTimer(time.Until(first.queued.Add(workBatchDelay)))
		collect:
			for len(batch) < workBatchSize {
				select {
				case next, ok := <-jobs:
					if !ok {
						break collect
					}
					batch = append(batch, next)
				case <-timer.C:
					// After a slow write, take the backlog in full batches.
					for len(batch) < workBatchSize && len(jobs) > 0 {
						batch = append(batch, <-jobs)
					}
					break collect
				}
			}
			timer.Stop()
		}
		for len(batch) > 0 {
			if ctx.Err() != nil {
				// Admission is closed. Settle both the local batch and every queued item.
				writes.Add(-len(batch))
				for range jobs {
					writes.Done()
				}
				break
			}
			n, err := writeEvents(ctx, batch)
			if err != nil && ctx.Err() == nil && logf != nil {
				logf("work: event: %v", err)
			}
			writes.Add(-n)
			batch = batch[n:]
		}
		q.mu.Lock()
		// A standalone service may accept events without a Run lifecycle.
		if !q.started && len(jobs) == 0 {
			q.finishLocked()
			q.mu.Unlock()
			return
		}
		q.mu.Unlock()
	}
	q.mu.Lock()
	q.finishLocked()
	q.mu.Unlock()
}

func writeEvents(ctx context.Context, batch []queuedEvent) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, db.BackgroundWriteTimeout)
	defer cancel()
	first := batch[0]
	st, ok := first.store.(batchStore)
	if !ok {
		return 1, first.store.AddWorkEvent(ctx, first.event)
	}
	// A store swap must not redirect an already accepted observation.
	events := make([]db.WorkEvent, 1, len(batch))
	events[0] = first.event
	if reflect.ValueOf(st).Comparable() {
		for _, next := range batch[1:] {
			if next.store != first.store {
				break
			}
			events = append(events, next.event)
		}
	}
	return len(events), st.AddWorkEvents(ctx, events)
}
