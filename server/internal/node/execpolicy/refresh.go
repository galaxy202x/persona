package execpolicy

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type refreshClockEntry struct {
	fn func() time.Time
}

type refreshObserverEntry struct {
	onWaiter     func(waiters int)
	onDetach     func()
	onWorkerExit func(committed, aborted bool)
}

var (
	refreshClockOverride    atomic.Pointer[refreshClockEntry]
	refreshObserverOverride atomic.Pointer[refreshObserverEntry]
)

func refreshNow() time.Time {
	return refreshNowWith(testing.Testing())
}

func refreshNowWith(inTest bool) time.Time {
	if inTest {
		if entry := refreshClockOverride.Load(); entry != nil && entry.fn != nil {
			return entry.fn()
		}
	}
	return time.Now()
}

// SetRefreshClockForTest replaces the clock used by policy refresh freshness
// checks and snapshot timestamps for the duration of a test, returning a
// restore function. It has no effect outside go test binaries and is not safe
// for parallel tests.
func SetRefreshClockForTest(fn func() time.Time) func() {
	return setRefreshClockForTest(testing.Testing(), fn)
}

func setRefreshClockForTest(inTest bool, fn func() time.Time) func() {
	if !inTest {
		return func() {}
	}
	next := &refreshClockEntry{fn: fn}
	prev := refreshClockOverride.Swap(next)
	var once sync.Once
	return func() {
		once.Do(func() {
			refreshClockOverride.CompareAndSwap(next, prev)
		})
	}
}

// SetRefreshObserverForTest installs callbacks invoked outside PolicyStore's
// mutex when waiters attach to a flight, when all waiters detach an in-flight
// refresh, and when a flight worker exits. It has no effect outside go test
// binaries and is not safe for parallel tests.
func SetRefreshObserverForTest(onWaiter func(waiters int), onDetach func(), onWorkerExit func(committed, aborted bool)) func() {
	return setRefreshObserverForTest(testing.Testing(), onWaiter, onDetach, onWorkerExit)
}

func setRefreshObserverForTest(inTest bool, onWaiter func(waiters int), onDetach func(), onWorkerExit func(committed, aborted bool)) func() {
	if !inTest {
		return func() {}
	}
	next := &refreshObserverEntry{
		onWaiter:     onWaiter,
		onDetach:     onDetach,
		onWorkerExit: onWorkerExit,
	}
	prev := refreshObserverOverride.Swap(next)
	var once sync.Once
	return func() {
		once.Do(func() {
			refreshObserverOverride.CompareAndSwap(next, prev)
		})
	}
}

func notifyRefreshWaiter(waiters int) {
	if testing.Testing() {
		if entry := refreshObserverOverride.Load(); entry != nil && entry.onWaiter != nil {
			entry.onWaiter(waiters)
		}
	}
}

func notifyRefreshDetach() {
	if testing.Testing() {
		if entry := refreshObserverOverride.Load(); entry != nil && entry.onDetach != nil {
			entry.onDetach()
		}
	}
}

func notifyRefreshWorkerExit(committed, aborted bool) {
	if testing.Testing() {
		if entry := refreshObserverOverride.Load(); entry != nil && entry.onWorkerExit != nil {
			entry.onWorkerExit(committed, aborted)
		}
	}
}

type refreshKey struct {
	conn       any
	epoch      uint64
	live       bool
	generation uint64
	sequence   int64
}

type refreshFlight struct {
	done      chan struct{}
	cancel    context.CancelFunc
	waiters   int
	finished  bool
	aborted   bool
	snap      Snapshot
	committed bool
	retryable bool
	err       error
	logOnce   sync.Once
}

// Refresh coalesces concurrent policy pulls that share the same connection,
// transport state, and policy snapshot (generation and sequence).
//
// When maxAge > 0, Refresh returns the current snapshot without launching a
// fetch if a verified snapshot fresher than maxAge is already committed.
//
// Each caller enforces its own context and timeout budget, while the shared
// fetch runs on a detached context bounded by timeout so one caller cancelling
// does not interrupt remaining waiters. When all waiters leave, the shared
// fetch is cancelled and detached immediately. Failed pulls are never cached
// and never poison subsequent refreshes.
//
// At most one retry is permitted within the caller's budget when an
// invalidation or transport change advances the policy generation during the
// first attempt.
func Refresh[C comparable](
	ctx context.Context,
	s *PolicyStore,
	timeout time.Duration,
	maxAge time.Duration,
	conn func() (C, uint64, bool, bool),
	fetch func(context.Context, C) (proto.AssistantLark, error),
	afterFetch func(),
	onCommit func(snap Snapshot, profileChanged bool),
	onErr func(error),
) Snapshot {
	if s == nil {
		return Snapshot{}
	}
	if conn == nil || fetch == nil {
		return s.Snapshot()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	for attempt := 0; attempt < 2; attempt++ {
		c, epoch, live, ok := conn()
		if !ok {
			return s.Snapshot()
		}

		s.mu.Lock()
		before := s.current
		if before.Fresh(maxAge) {
			s.mu.Unlock()
			return before
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			if afterFetch != nil {
				afterFetch()
			}
			if onErr != nil {
				onErr(err)
			}
			return s.Snapshot()
		}
		key := refreshKey{
			conn:       c,
			epoch:      epoch,
			live:       live,
			generation: before.generation,
			sequence:   before.sequence,
		}
		f := s.flights[key]
		var waiters int
		if f != nil {
			f.waiters++
			waiters = f.waiters
			s.mu.Unlock()
		} else {
			flightParent := context.WithoutCancel(ctx)
			var flightCtx context.Context
			var flightCancel context.CancelFunc
			if timeout > 0 {
				flightCtx, flightCancel = context.WithTimeout(flightParent, timeout)
			} else {
				flightCtx, flightCancel = context.WithCancel(flightParent)
			}
			f = &refreshFlight{
				done:    make(chan struct{}),
				cancel:  flightCancel,
				waiters: 1,
			}
			waiters = 1
			if s.flights == nil {
				s.flights = make(map[refreshKey]*refreshFlight)
			}
			s.flights[key] = f
			s.mu.Unlock()

			go runRefreshFlight(s, flightCtx, flightCancel, key, f, before, c, fetch, afterFetch, onCommit)
		}
		notifyRefreshWaiter(waiters)

		select {
		case <-f.done:
			if f.committed {
				return f.snap
			}
			if attempt == 0 && f.retryable {
				if ctx.Err() == nil {
					continue
				}
				if afterFetch != nil {
					afterFetch()
				}
				if onErr != nil {
					onErr(ctx.Err())
				}
				return s.Snapshot()
			}
			if f.err != nil && onErr != nil {
				f.logOnce.Do(func() { onErr(f.err) })
			}
			return s.Snapshot()
		case <-ctx.Done():
			var cancelFlight context.CancelFunc
			detached := false
			s.mu.Lock()
			f.waiters--
			if f.waiters == 0 && !f.finished {
				f.aborted = true
				detached = true
				if s.flights[key] == f {
					delete(s.flights, key)
				}
				cancelFlight = f.cancel
			}
			s.mu.Unlock()
			if cancelFlight != nil {
				cancelFlight()
			}
			if detached {
				notifyRefreshDetach()
			}
			if afterFetch != nil {
				afterFetch()
			}
			if onErr != nil {
				onErr(ctx.Err())
			}
			return s.Snapshot()
		}
	}
	return s.Snapshot()
}

func runRefreshFlight[C comparable](
	s *PolicyStore,
	flightCtx context.Context,
	flightCancel context.CancelFunc,
	key refreshKey,
	f *refreshFlight,
	before Snapshot,
	c C,
	fetch func(context.Context, C) (proto.AssistantLark, error),
	afterFetch func(),
	onCommit func(snap Snapshot, profileChanged bool),
) {
	var (
		snap      Snapshot
		committed bool
		retryable bool
		err       error
	)
	defer func() {
		s.mu.Lock()
		f.finished = true
		aborted := f.aborted
		if s.flights[key] == f {
			delete(s.flights, key)
		}
		f.snap = snap
		f.committed = committed
		f.retryable = retryable
		f.err = err
		close(f.done)
		s.mu.Unlock()
		flightCancel()
		notifyRefreshWorkerExit(committed, aborted)
	}()

	cfg, fetchErr := fetch(flightCtx, c)
	if afterFetch != nil {
		afterFetch()
	}
	if fetchErr != nil {
		current := s.Snapshot()
		snap = current
		err = fetchErr
		retryable = current.Generation() != before.Generation()
		return
	}
	if ctxErr := flightCtx.Err(); ctxErr != nil {
		current := s.Snapshot()
		snap = current
		err = ctxErr
		retryable = current.Generation() != before.Generation()
		return
	}
	published, changed, ok, aborted := s.publishFlight(f, before, cfg, refreshNow())
	if aborted {
		snap = published
		err = context.Canceled
		return
	}
	if !ok {
		snap = published
		retryable = true
		return
	}
	if onCommit != nil {
		onCommit(published, changed)
	}
	snap = published
	committed = true
}

func (s *PolicyStore) publishFlight(f *refreshFlight, before Snapshot, cfg proto.AssistantLark, now time.Time) (Snapshot, bool, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f.aborted {
		return s.current, false, false, true
	}
	next, changed, ok := s.publishLocked(before, cfg, now)
	return next, changed, ok, false
}
