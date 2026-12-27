package sessioncache

import (
	"context"
	"sync"
	"time"
)

// DefaultWatchRetryDelays bounds background session.watch recovery attempts
// after a transient RPC failure while subscribers remain attached.
var DefaultWatchRetryDelays = []time.Duration{
	500 * time.Millisecond,
	1500 * time.Millisecond,
	3500 * time.Millisecond,
}

type watchRetryEntry struct {
	cancel context.CancelFunc
}

// WatchRetry deduplicates bounded background recovery loops per session ID so a
// transient session.watch RPC failure does not leave active subscribers without
// live updates. Its zero value is ready to use.
type WatchRetry struct {
	mu     sync.Mutex
	active map[string]*watchRetryEntry
	delays []time.Duration
	wait   func(context.Context, <-chan struct{}, time.Duration) error
}

// Configure overrides retry delays and wait behavior for deterministic tests.
func (r *WatchRetry) Configure(delays []time.Duration, wait func(context.Context, <-chan struct{}, time.Duration) error) {
	r.mu.Lock()
	r.delays = delays
	r.wait = wait
	r.mu.Unlock()
}

// Schedule starts at most one bounded background retry loop for session id.
// attempt runs after each backoff step and returns true once the watch has
// recovered or is no longer needed (for example, no subscribers remain or the
// machine went offline). Cancelling parent, calling Cancel/CancelAll, or
// closing done stops pending waits and cancels the attempt context immediately.
func (r *WatchRetry) Schedule(parent context.Context, id string, done <-chan struct{}, attempt func(context.Context) bool) bool {
	if r == nil || id == "" || attempt == nil {
		return false
	}
	if parent == nil {
		parent = context.Background()
	}
	if parent.Err() != nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
	}
	r.mu.Lock()
	if r.active == nil {
		r.active = map[string]*watchRetryEntry{}
	}
	if _, exists := r.active[id]; exists {
		r.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(parent)
	entry := &watchRetryEntry{cancel: cancel}
	r.active[id] = entry
	delays := r.delays
	if delays == nil {
		delays = DefaultWatchRetryDelays
	}
	wait := r.wait
	if wait == nil {
		wait = waitDone
	}
	r.mu.Unlock()

	if done != nil {
		go func() {
			select {
			case <-done:
				cancel()
			case <-ctx.Done():
			}
		}()
	}

	go func() {
		defer func() {
			cancel()
			r.mu.Lock()
			if r.active[id] == entry {
				delete(r.active, id)
			}
			r.mu.Unlock()
		}()
		for _, d := range delays {
			if wait(ctx, done, d) != nil {
				return
			}
			if ctx.Err() != nil {
				return
			}
			select {
			case <-done:
				return
			default:
			}
			if attempt(ctx) {
				return
			}
		}
	}()
	return true
}

// Cancel stops any active retry loop for session id and releases its slot immediately.
func (r *WatchRetry) Cancel(id string) {
	if r == nil || id == "" {
		return
	}
	r.mu.Lock()
	entry := r.active[id]
	delete(r.active, id)
	r.mu.Unlock()
	if entry != nil {
		entry.cancel()
	}
}

// CancelAll stops every active retry loop and releases all slots immediately.
func (r *WatchRetry) CancelAll() {
	if r == nil {
		return
	}
	r.mu.Lock()
	entries := r.active
	r.active = nil
	r.mu.Unlock()
	for _, entry := range entries {
		entry.cancel()
	}
}

func waitContext(ctx context.Context, d time.Duration) error {
	return waitDone(ctx, nil, d)
}

func waitDone(ctx context.Context, done <-chan struct{}, d time.Duration) error {
	if d <= 0 {
		select {
		case <-done:
			return context.Canceled
		default:
			return ctx.Err()
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return context.Canceled
	case <-t.C:
		return nil
	}
}
