package rolepipeline

import (
	"context"
	"sync"
	"time"
)

// PollGate is the across-tick in-flight fence for periodic reconciliation. The
// manager's Book implements it, so a reconciliation that is still running when
// the next tick starts is never started a second time for the same key.
type PollGate interface {
	TryPoll(key string) bool
	EndPoll(key string)
}

const (
	// pollItemConcurrency bounds how many outstanding pipelines one poll pass
	// reconciles at the same time.
	pollItemConcurrency = 4
	// pollItemTimeout bounds one pipeline's delivery/recovery pass. A launcher
	// that never answers then cannot hold every other pipeline hostage, nor keep
	// a tick's batch alive beyond this bound. It is above the longest bounded RPC
	// the reconciliation performs and below the five-minute delivery wait.
	pollItemTimeout = 60 * time.Second
)

// Gate key prefixes keep a top-level poll name and a pipeline id in one fence
// map without ever colliding.
const (
	pollRunKeyPrefix      = "run:"
	pollPipelineKeyPrefix = "pipeline:"
)

// TryPoll claims the fence slot for key. It reports false when that key is
// already in flight. A nil gate always grants the slot.
func TryPoll(gate PollGate, key string) bool {
	return gate == nil || gate.TryPoll(key)
}

// EndPoll releases a slot claimed with TryPoll.
func EndPoll(gate PollGate, key string) {
	if gate != nil {
		gate.EndPoll(key)
	}
}

// StartPoll runs run in its own goroutine unless key is already in flight. The
// caller does not wait, so several polls launched on one tick run concurrently
// and a slow poll neither blocks its siblings nor the ticker. The returned
// channel closes once run returns; a skipped run closes it immediately. The
// work inherits ctx, so shutdown cancels it.
func StartPoll(ctx context.Context, gate PollGate, key string, run func(context.Context)) <-chan struct{} {
	done := make(chan struct{})
	if !TryPoll(gate, key) {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		defer EndPoll(gate, key)
		run(ctx)
	}()
	return done
}

// Go starts run in its own goroutine without a whole-pass fence. The delivery
// poll uses this: it is partitioned by pipeline id and fences each id inside the
// batch, so overlapping ticks still reconcile every healthy pipeline while a
// busy one is skipped. The caller does not wait and the work inherits ctx.
func Go(ctx context.Context, run func(context.Context)) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	return done
}

// pollBatch fans independent per-item jobs out over a bounded worker set.
type pollBatch struct {
	gate        PollGate
	concurrency int
	timeout     time.Duration
	sem         chan struct{}
}

func newPollBatch(gate PollGate, concurrency int, timeout time.Duration) *pollBatch {
	if concurrency <= 0 {
		concurrency = pollItemConcurrency
	}
	return &pollBatch{
		gate:        gate,
		concurrency: concurrency,
		timeout:     timeout,
		sem:         make(chan struct{}, concurrency),
	}
}

// run starts every job in the batch, skipping a key that is already in flight,
// and waits until every started job has returned. Each job receives a context
// scoped to the batch context and to timeout, so one stuck pipeline cannot
// consume the pass forever. The fence slot is released when the job returns,
// even if it stopped because the context ended.
func (b *pollBatch) run(ctx context.Context, jobs map[string]func(context.Context)) {
	var wg sync.WaitGroup
loop:
	for key, job := range jobs {
		if ctx.Err() != nil {
			break loop
		}
		if !TryPoll(b.gate, key) {
			continue
		}
		select {
		case b.sem <- struct{}{}:
		case <-ctx.Done():
			EndPoll(b.gate, key)
			break loop
		}
		wg.Add(1)
		go func(key string, job func(context.Context)) {
			defer wg.Done()
			defer func() {
				<-b.sem
				EndPoll(b.gate, key)
			}()
			itemCtx := ctx
			if b.timeout > 0 {
				var cancel context.CancelFunc
				itemCtx, cancel = context.WithTimeout(ctx, b.timeout)
				defer cancel()
			}
			job(itemCtx)
		}(key, job)
	}
	wg.Wait()
}

// PollPipelineKey is the fence key for one pipeline's delivery/recovery pass.
func PollPipelineKey(todoID string) string {
	return pollPipelineKeyPrefix + todoID
}

// PollRunKey is the fence key for one named top-level periodic poll.
func PollRunKey(name string) string {
	return pollRunKeyPrefix + name
}

// TryPoll implements PollGate on Book.
func (b *Book) TryPoll(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.polling == nil {
		b.polling = map[string]struct{}{}
	}
	if _, busy := b.polling[key]; busy {
		return false
	}
	b.polling[key] = struct{}{}
	return true
}

// EndPoll implements PollGate on Book.
func (b *Book) EndPoll(key string) {
	b.mu.Lock()
	delete(b.polling, key)
	b.mu.Unlock()
}
