package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	leaseTTL             = 90 * time.Second
	defaultLeaseRenew    = 30 * time.Second
	maxCompletedWriteIDs = 256
)

// leaseTable is an in-process per-serial exclusion lock. It prevents two
// agent calls in this hub process from driving the same phone concurrently.
// Lock discipline: mu is never held while invoking cancel callbacks.
type leaseTable struct {
	mu    sync.Mutex
	holds map[string]lease
	seq   uint64
	now   func() time.Time
	ttl   time.Duration
}

type lease struct {
	owner    string
	acquired time.Time
	expires  time.Time
	cancel   context.CancelFunc
}

func newLeaseTable() *leaseTable {
	return &leaseTable{
		holds: map[string]lease{},
		now:   time.Now,
		ttl:   leaseTTL,
	}
}

func (l *leaseTable) nowTime() time.Time {
	if l != nil && l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l *leaseTable) leaseDuration() time.Duration {
	if l != nil && l.ttl > 0 {
		return l.ttl
	}
	return leaseTTL
}

// nextOwner returns a process-unique monotonic owner token so concurrent
// callers in the same clock tick can never collide.
func (l *leaseTable) nextOwner() string {
	l.mu.Lock()
	l.seq++
	id := l.seq
	l.mu.Unlock()
	return fmt.Sprintf("call-%d", id)
}

// acquire tries to take the serial lease without a cancellation hook.
func (l *leaseTable) acquire(serial, owner string) bool {
	return l.acquireWithCancel(serial, owner, nil)
}

// acquireWithCancel tries to take the serial lease. Any live lease (even with
// the same owner string) returns false; expired leases are pruned and their
// cancel hooks are invoked outside l.mu.
func (l *leaseTable) acquireWithCancel(serial, owner string, cancel context.CancelFunc) bool {
	if serial == "" || owner == "" {
		return false
	}
	var staleCancels []context.CancelFunc
	l.mu.Lock()
	if l.holds == nil {
		l.holds = map[string]lease{}
	}
	now := l.nowTime()
	staleCancels = l.pruneExpiredLocked(now)
	if cur, ok := l.holds[serial]; ok && cur.expires.After(now) {
		l.mu.Unlock()
		invokeCancels(staleCancels)
		return false
	}
	l.holds[serial] = lease{
		owner:    owner,
		acquired: now,
		expires:  now.Add(l.leaseDuration()),
		cancel:   cancel,
	}
	l.mu.Unlock()
	invokeCancels(staleCancels)
	return true
}

// renew extends the lease only if it is still live and held by owner. Expired,
// stolen, or revoked leases are never resurrected.
func (l *leaseTable) renew(serial, owner string) bool {
	if serial == "" || owner == "" {
		return false
	}
	var staleCancel context.CancelFunc
	l.mu.Lock()
	now := l.nowTime()
	cur, ok := l.holds[serial]
	if !ok || cur.owner != owner {
		l.mu.Unlock()
		return false
	}
	if !cur.expires.After(now) {
		delete(l.holds, serial)
		staleCancel = cur.cancel
		l.mu.Unlock()
		if staleCancel != nil {
			staleCancel()
		}
		return false
	}
	cur.expires = now.Add(l.leaseDuration())
	l.holds[serial] = cur
	l.mu.Unlock()
	return true
}

// release drops the lease if held by owner and reports whether it was released.
func (l *leaseTable) release(serial, owner string) bool {
	if serial == "" || owner == "" {
		return false
	}
	l.mu.Lock()
	cur, ok := l.holds[serial]
	if ok && cur.owner == owner {
		delete(l.holds, serial)
		l.mu.Unlock()
		return true
	}
	l.mu.Unlock()
	return false
}

// revoke drops the lease for one serial and cancels its in-flight operation.
func (l *leaseTable) revoke(serial string) int {
	if serial == "" {
		return 0
	}
	l.mu.Lock()
	cur, ok := l.holds[serial]
	if ok {
		delete(l.holds, serial)
	}
	l.mu.Unlock()
	if !ok {
		return 0
	}
	if cur.cancel != nil {
		cur.cancel()
	}
	return 1
}

// revokeAll drops every active lease and cancels all in-flight operations.
func (l *leaseTable) revokeAll() int {
	l.mu.Lock()
	n := len(l.holds)
	var cancels []context.CancelFunc
	for k, v := range l.holds {
		if v.cancel != nil {
			cancels = append(cancels, v.cancel)
		}
		delete(l.holds, k)
	}
	l.mu.Unlock()
	invokeCancels(cancels)
	return n
}

func (l *leaseTable) pruneExpiredLocked(now time.Time) []context.CancelFunc {
	var stale []context.CancelFunc
	for k, v := range l.holds {
		if !v.expires.After(now) {
			if v.cancel != nil {
				stale = append(stale, v.cancel)
			}
			delete(l.holds, k)
		}
	}
	return stale
}

func invokeCancels(cancels []context.CancelFunc) {
	for _, fn := range cancels {
		if fn != nil {
			fn()
		}
	}
}

// startLeaseKeeper renews an active lease periodically until stop is called,
// ctx ends, or renewal fails (e.g. lease revoked by disconnect). Calling stop
// waits synchronously for the goroutine to exit, preventing goroutine leaks.
func (l *leaseTable) startLeaseKeeper(ctx context.Context, serial, owner string, interval time.Duration, cancel context.CancelFunc) func() {
	if interval <= 0 {
		interval = defaultLeaseRenew
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !l.renew(serial, owner) {
					if cancel != nil {
						cancel()
					}
					return
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stopCh)
			<-doneCh
		})
	}
}

// writeLedger deduplicates approved actions.do writes by request_id. Active
// writes wait for completion (honoring caller cancellation); completed writes
// return their recorded result without re-executing the phone action. A
// request_id reused with a different action/argument fingerprint fails closed.
type writeLedger struct {
	mu    sync.Mutex
	max   int
	runs  map[string]*writeRun
	order []string
}

type writeRun struct {
	done        chan struct{}
	fingerprint string
	text        string
	err         error
	panicked    bool
	panicVal    any
}

func newWriteLedger(maxCompleted int) *writeLedger {
	if maxCompleted <= 0 {
		maxCompleted = maxCompletedWriteIDs
	}
	return &writeLedger{
		max:  maxCompleted,
		runs: map[string]*writeRun{},
	}
}

var errWriteRequestMismatch = errors.New("request_id already used for a different action or arguments")

func (w *writeLedger) do(ctx context.Context, requestID, fingerprint string, fn func() (string, error)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	w.mu.Lock()
	if prev, ok := w.runs[requestID]; ok {
		if prev.fingerprint != fingerprint {
			w.mu.Unlock()
			return "", errWriteRequestMismatch
		}
		w.mu.Unlock()
		select {
		case <-prev.done:
			return prev.text, prev.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if w.runs == nil {
		w.runs = map[string]*writeRun{}
	}
	cur := &writeRun{
		done:        make(chan struct{}),
		fingerprint: fingerprint,
	}
	w.runs[requestID] = cur
	w.mu.Unlock()

	go w.run(requestID, cur, fn)

	select {
	case <-cur.done:
		if cur.panicked {
			panic(cur.panicVal)
		}
		return cur.text, cur.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (w *writeLedger) run(requestID string, cur *writeRun, fn func() (string, error)) {
	finished := false
	defer func() {
		if !finished {
			cur.panicVal = recover()
			cur.panicked = true
			cur.err = errors.New("write action aborted")
		}
		w.recordDone(requestID)
		close(cur.done)
	}()
	cur.text, cur.err = fn()
	finished = true
}

func (w *writeLedger) recordDone(requestID string) {
	w.mu.Lock()
	w.order = append(w.order, requestID)
	limit := w.max
	if limit <= 0 {
		limit = maxCompletedWriteIDs
	}
	for len(w.order) > limit {
		oldest := w.order[0]
		w.order = w.order[1:]
		delete(w.runs, oldest)
	}
	w.mu.Unlock()
}
