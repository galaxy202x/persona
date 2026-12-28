package execpolicy

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func testGateConfig(path, action string) proto.AssistantLark {
	return proto.AssistantLark{
		Gates: []proto.CommandGate{{
			Command: "ex",
			BaseEnv: "EX_BASE",
			Env:     map[string]string{"EX_BASE": "http://api.example.test"},
			Auth:    &proto.GateAuth{Header: "Authorization", Value: "Bearer tok"},
			Rules: []proto.LarkRule{
				{Method: "POST", Path: path, Action: action},
				{Method: "*", Path: "**", Action: "confirm"},
			},
		}},
	}
}

func activeFlightCount(s *PolicyStore) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.flights)
}

func activeFlightFor(s *PolicyStore, key refreshKey) *refreshFlight {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flights[key]
}

func activeWaitersFor(s *PolicyStore, key refreshKey) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.flights[key]; f != nil {
		return f.waiters
	}
	return 0
}

// latchAfterFirstErrContext stays live through its first Err() check (entry
// into Refresh) and cancels itself with cause on the second Err() check
// (immediately after select observes <-f.done). This exercises the reachable
// retryable-plus-budget-exhausted early return deterministically while
// preserving the context.Context contract (Done closes before non-nil Err).
type latchAfterFirstErrContext struct {
	context.Context
	cancel    context.CancelCauseFunc
	cause     error
	onTrigger func()
	calls     atomic.Int32
}

func newLatchAfterFirstErrContext(cause error, onTrigger func()) *latchAfterFirstErrContext {
	ctx, cancel := context.WithCancelCause(context.Background())
	return &latchAfterFirstErrContext{
		Context:   ctx,
		cancel:    cancel,
		cause:     cause,
		onTrigger: onTrigger,
	}
}

func (c *latchAfterFirstErrContext) Err() error {
	if c.calls.Add(1) == 2 {
		if c.onTrigger != nil {
			c.onTrigger()
		}
		c.cancel(c.cause)
	}
	if err := c.Context.Err(); err != nil {
		if cause := context.Cause(c.Context); cause != nil {
			return cause
		}
		return err
	}
	return nil
}

func TestRefreshCoalescesEightConcurrentExpiredPulls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store PolicyStore
		oldSnap, _, ok := store.Publish(store.Snapshot(), testGateConfig("/old", "allow"), time.Now().Add(-2*time.Minute))
		if !ok {
			t.Fatal("initial publish failed")
		}

		started := make(chan struct{})
		release := make(chan struct{})
		var fetchCalls atomic.Int32
		var commitCalls atomic.Int32
		var errCalls atomic.Int32

		const callers = 8
		results := make([]Snapshot, callers)
		var wg sync.WaitGroup
		wg.Add(callers)
		for i := range callers {
			go func(idx int) {
				defer wg.Done()
				results[idx] = Refresh(
					context.Background(),
					&store,
					10*time.Second,
					time.Minute,
					func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
					func(callCtx context.Context, _ string) (proto.AssistantLark, error) {
						if fetchCalls.Add(1) == 1 {
							close(started)
						}
						select {
						case <-release:
							return testGateConfig("/new", "allow"), nil
						case <-callCtx.Done():
							return proto.AssistantLark{}, callCtx.Err()
						}
					},
					nil,
					func(Snapshot, bool) { commitCalls.Add(1) },
					func(error) { errCalls.Add(1) },
				)
			}(i)
		}

		<-started
		synctest.Wait()

		key := refreshKey{
			conn:       "conn-1",
			epoch:      1,
			live:       true,
			generation: oldSnap.Generation(),
			sequence:   oldSnap.Sequence(),
		}
		if got := fetchCalls.Load(); got != 1 {
			t.Fatalf("in-flight fetch calls = %d, want 1", got)
		}
		if got := activeWaitersFor(&store, key); got != callers {
			t.Fatalf("active waiters = %d, want %d", got, callers)
		}

		close(release)
		wg.Wait()

		if got := fetchCalls.Load(); got != 1 {
			t.Fatalf("total fetch calls = %d, want 1", got)
		}
		if got := commitCalls.Load(); got != 1 {
			t.Fatalf("commit callbacks = %d, want 1", got)
		}
		if got := errCalls.Load(); got != 0 {
			t.Fatalf("error callbacks = %d, want 0", got)
		}
		if got := activeFlightCount(&store); got != 0 {
			t.Fatalf("remaining flights = %d, want 0", got)
		}
		for i, snap := range results {
			cfg := snap.Config()
			if !snap.Verified() || len(cfg.Gates) != 1 || cfg.Gates[0].Rules[0].Path != "/new" {
				t.Fatalf("caller %d snapshot = verified:%v cfg:%+v, want verified /new", i, snap.Verified(), cfg)
			}
		}
	})
}

func TestRefreshSingleCancelKeepsFlightAliveAndAllCancelAborts(t *testing.T) {
	t.Run("single cancel preserves flight for remaining waiters", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var store PolicyStore
			oldSnap, _, ok := store.Publish(store.Snapshot(), testGateConfig("/old", "allow"), time.Now().Add(-2*time.Minute))
			if !ok {
				t.Fatal("initial publish failed")
			}

			started := make(chan struct{})
			release := make(chan struct{})
			flightCanceled := make(chan struct{})
			var fetchCalls atomic.Int32
			var errCalls atomic.Int32

			ctx1, cancel1 := context.WithCancel(context.Background())
			defer cancel1()
			ctx2, cancel2 := context.WithCancel(context.Background())
			defer cancel2()
			ctx3, cancel3 := context.WithCancel(context.Background())
			defer cancel3()

			ctxs := []context.Context{ctx1, ctx2, ctx3}
			results := make([]Snapshot, len(ctxs))
			done := make([]chan struct{}, len(ctxs))
			var wg sync.WaitGroup
			wg.Add(len(ctxs))
			for i, c := range ctxs {
				done[i] = make(chan struct{})
				go func(idx int, callCtx context.Context) {
					defer wg.Done()
					defer close(done[idx])
					results[idx] = Refresh(
						callCtx,
						&store,
						10*time.Second,
						time.Minute,
						func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
						func(fctx context.Context, _ string) (proto.AssistantLark, error) {
							if fetchCalls.Add(1) == 1 {
								close(started)
							}
							select {
							case <-release:
								return testGateConfig("/fresh", "allow"), nil
							case <-fctx.Done():
								close(flightCanceled)
								return proto.AssistantLark{}, fctx.Err()
							}
						},
						nil,
						nil,
						func(error) { errCalls.Add(1) },
					)
				}(i, c)
			}

			<-started
			synctest.Wait()

			key := refreshKey{
				conn:       "conn-1",
				epoch:      1,
				live:       true,
				generation: oldSnap.Generation(),
				sequence:   oldSnap.Sequence(),
			}
			if got := activeWaitersFor(&store, key); got != 3 {
				t.Fatalf("waiters before cancel = %d, want 3", got)
			}

			cancel1()
			<-done[0]
			synctest.Wait()

			select {
			case <-flightCanceled:
				t.Fatal("shared flight cancelled while two waiters remained")
			default:
			}
			if got := activeWaitersFor(&store, key); got != 2 {
				t.Fatalf("waiters after first cancel = %d, want 2", got)
			}
			if got := results[0].Config().Gates[0].Rules[0].Path; got != "/old" {
				t.Fatalf("cancelled caller snapshot path = %q, want /old", got)
			}

			close(release)
			wg.Wait()

			if got := fetchCalls.Load(); got != 1 {
				t.Fatalf("fetch calls = %d, want 1", got)
			}
			if got := errCalls.Load(); got != 1 {
				t.Fatalf("error callbacks = %d, want 1 for cancelled caller", got)
			}
			for _, idx := range []int{1, 2} {
				if got := results[idx].Config().Gates[0].Rules[0].Path; got != "/fresh" {
					t.Fatalf("live caller %d path = %q, want /fresh", idx, got)
				}
			}
		})
	})

	t.Run("all callers cancel aborts immediately and blocks late publish", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var store PolicyStore
			staleAt := time.Now().Add(-2 * time.Minute)
			oldSnap, _, ok := store.Publish(store.Snapshot(), testGateConfig("/old", "allow"), staleAt)
			if !ok {
				t.Fatal("initial publish failed")
			}

			started := make(chan struct{})
			flightCanceled := make(chan struct{})
			allowLateReturn := make(chan struct{})
			var fetchCalls atomic.Int32
			var fetchCtxErr atomic.Value

			ctx1, cancel1 := context.WithCancel(context.Background())
			ctx2, cancel2 := context.WithCancel(context.Background())
			defer cancel1()
			defer cancel2()

			var wg sync.WaitGroup
			wg.Add(2)
			for _, c := range []context.Context{ctx1, ctx2} {
				go func(callCtx context.Context) {
					defer wg.Done()
					_ = Refresh(
						callCtx,
						&store,
						10*time.Second,
						time.Minute,
						func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
						func(fctx context.Context, _ string) (proto.AssistantLark, error) {
							call := fetchCalls.Add(1)
							if call == 1 {
								close(started)
								<-fctx.Done()
								fetchCtxErr.Store(fctx.Err())
								close(flightCanceled)
								<-allowLateReturn
								// Even if a worker returns nil error after cancel, aborted flight must not publish.
								return testGateConfig("/late-aborted", "allow"), nil
							}
							return testGateConfig("/recovered", "allow"), nil
						},
						nil,
						nil,
						nil,
					)
				}(c)
			}

			<-started
			synctest.Wait()

			key := refreshKey{
				conn:       "conn-1",
				epoch:      1,
				live:       true,
				generation: oldSnap.Generation(),
				sequence:   oldSnap.Sequence(),
			}
			flight := activeFlightFor(&store, key)
			if flight == nil {
				t.Fatal("expected active flight before cancellations")
			}

			cancel1()
			synctest.Wait()
			select {
			case <-flightCanceled:
				t.Fatal("flight aborted while second waiter was still active")
			default:
			}

			cancelAt := time.Now()
			cancel2()
			synctest.Wait()

			// Non-blocking check at fake-clock quiescence proves active cancel rather than 10s timeout.
			select {
			case <-flightCanceled:
			default:
				t.Fatal("all-cancel did not immediately cancel shared flight")
			}
			if elapsed := time.Since(cancelAt); elapsed != 0 {
				t.Fatalf("all-cancel waited %v of fake time, want immediate 0s", elapsed)
			}
			if err, _ := fetchCtxErr.Load().(error); !errors.Is(err, context.Canceled) {
				t.Fatalf("flight context err = %v, want context.Canceled", err)
			}
			wg.Wait()

			if got := activeFlightCount(&store); got != 0 {
				t.Fatalf("active flights after all-cancel = %d, want 0", got)
			}

			// Wait for the flight worker itself (including publish and defer cleanup) to exit completely.
			close(allowLateReturn)
			<-flight.done
			synctest.Wait()

			if got := store.Snapshot().Config().Gates[0].Rules[0].Path; got != "/old" {
				t.Fatalf("aborted flight mutated store to %q, want /old", got)
			}
			if !store.Snapshot().FetchedAt().Equal(staleAt) {
				t.Fatalf("aborted flight altered FetchedAt from %v to %v", staleAt, store.Snapshot().FetchedAt())
			}

			// Verify publishFlight itself rejects an aborted flight even if called directly.
			abortedFlight := &refreshFlight{aborted: true}
			pubSnap, _, committed, aborted := store.publishFlight(abortedFlight, store.Snapshot(), testGateConfig("/direct-aborted", "allow"), time.Now())
			if !aborted || committed || pubSnap.Config().Gates[0].Rules[0].Path != "/old" {
				t.Fatalf("publishFlight on aborted flight = (committed:%v aborted:%v path:%q), want (false, true, /old)",
					committed, aborted, pubSnap.Config().Gates[0].Rules[0].Path)
			}

			recovered := Refresh(
				context.Background(),
				&store,
				10*time.Second,
				time.Minute,
				func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
				func(context.Context, string) (proto.AssistantLark, error) {
					fetchCalls.Add(1)
					return testGateConfig("/recovered", "allow"), nil
				},
				nil,
				nil,
				nil,
			)
			if got := recovered.Config().Gates[0].Rules[0].Path; got != "/recovered" {
				t.Fatalf("follow-up pull after all-cancel = %q, want /recovered", got)
			}
			if got := fetchCalls.Load(); got != 2 {
				t.Fatalf("fetch calls = %d, want 2", got)
			}
		})
	})
}

func TestRefreshRetryableBudgetExhaustedRunsAfterFetchAndFailsClosed(t *testing.T) {
	cases := []struct {
		name      string
		fetchErr  error
		wantCalls int32
	}{
		{name: "retryable publish mismatch with exhausted budget", fetchErr: nil, wantCalls: 2},
		{name: "retryable fetch error with exhausted budget", fetchErr: errors.New("stale transport error"), wantCalls: 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var store PolicyStore
				_, _, ok := store.Publish(store.Snapshot(), testGateConfig("/old", "allow"), time.Now().Add(-2*time.Minute))
				if !ok {
					t.Fatal("initial publish failed")
				}

				var (
					mu         sync.Mutex
					epoch      uint64 = 1
					live              = true
					seen              = true
					lastEpoch  uint64 = 1
					lastLive          = true
					afterCount atomic.Int32
					fetchCalls atomic.Int32
					gotErr     atomic.Value
				)
				observeTransport := func() {
					afterCount.Add(1)
					mu.Lock()
					changed := seen && (lastEpoch != epoch || lastLive != live)
					lastEpoch = epoch
					lastLive = live
					seen = true
					mu.Unlock()
					if changed {
						store.Invalidate()
					}
				}
				switchTransport := func(nextEpoch uint64) {
					mu.Lock()
					epoch = nextEpoch
					mu.Unlock()
				}

				flightAStarted := make(chan struct{})
				releaseFlightA := make(chan struct{})

				// When caller A wakes from <-f.done with retryable=true, simulate transport switch
				// and caller budget exhaustion before the retry check runs.
				ctxA := newLatchAfterFirstErrContext(context.DeadlineExceeded, func() {
					switchTransport(2)
				})
				defer ctxA.cancel(nil)

				var snapA Snapshot
				doneA := make(chan struct{})
				go func() {
					defer close(doneA)
					snapA = Refresh(
						ctxA,
						&store,
						0,
						time.Minute,
						func() (string, uint64, bool, bool) {
							mu.Lock()
							ep, lv := epoch, live
							mu.Unlock()
							return "conn-1", ep, lv, true
						},
						func(context.Context, string) (proto.AssistantLark, error) {
							fetchCalls.Add(1)
							close(flightAStarted)
							<-releaseFlightA
							if tc.fetchErr != nil {
								return proto.AssistantLark{}, tc.fetchErr
							}
							return testGateConfig("/stale-a", "allow"), nil
						},
						observeTransport,
						nil,
						func(err error) { gotErr.Store(err) },
					)
				}()

				<-flightAStarted
				synctest.Wait()

				// Mid-flight invalidation followed by flight B committing a verified allow on epoch 1.
				store.Invalidate()
				snapB := Refresh(
					context.Background(),
					&store,
					10*time.Second,
					time.Minute,
					func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
					func(context.Context, string) (proto.AssistantLark, error) {
						fetchCalls.Add(1)
						return testGateConfig("/flight-b", "allow"), nil
					},
					observeTransport,
					nil,
					nil,
				)
				if !snapB.Verified() || snapB.Config().Gates[0].Rules[0].Action != "allow" {
					close(releaseFlightA)
					<-doneA
					t.Fatalf("flight B snapshot = verified:%v cfg:%+v, want verified allow", snapB.Verified(), snapB.Config())
				}

				// Flight A now completes on epoch 1, observes generation mismatch (retryable=true),
				// then caller A's budget expires simultaneously with transport switch to epoch 2.
				close(releaseFlightA)
				<-doneA

				if got := fetchCalls.Load(); got != tc.wantCalls {
					t.Fatalf("fetch calls = %d, want %d (flight A + flight B, no retry after budget exhausted)", got, tc.wantCalls)
				}
				if err, _ := gotErr.Load().(error); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("caller A error = %v, want DeadlineExceeded", err)
				}
				if snapA.Verified() || !snapA.Invalid() {
					t.Fatalf("caller A snapshot = verified:%v invalid:%v, want unverified invalid after transport switch", snapA.Verified(), snapA.Invalid())
				}
				if got := snapA.Config().Gates[0].Rules[0].Action; got != "deny" {
					t.Fatalf("caller A returned rule action %q from old transport, want deny", got)
				}
				if got := store.Snapshot().Config().Gates[0].Rules[0].Action; got != "deny" {
					t.Fatalf("store retained old transport allow %q, want deny", got)
				}
				// Flight B afterFetch (1) + Flight A worker afterFetch (1) + early-return afterFetch (1) = 3.
				if got := afterCount.Load(); got != 3 {
					t.Fatalf("afterFetch calls = %d, want 3", got)
				}
			})
		})
	}
}

func TestRefreshFailureDoesNotExtendTTLOrPoisonFollowUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store PolicyStore
		staleAt := time.Now().Add(-2 * time.Minute)
		_, _, ok := store.Publish(store.Snapshot(), testGateConfig("/old", "allow"), staleAt)
		if !ok {
			t.Fatal("initial publish failed")
		}

		started := make(chan struct{})
		release := make(chan struct{})
		var fetchCalls atomic.Int32
		var errCalls atomic.Int32
		var fail atomic.Bool
		fail.Store(true)

		const callers = 4
		results := make([]Snapshot, callers)
		var wg sync.WaitGroup
		wg.Add(callers)
		for i := range callers {
			go func(idx int) {
				defer wg.Done()
				results[idx] = Refresh(
					context.Background(),
					&store,
					10*time.Second,
					time.Minute,
					func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
					func(context.Context, string) (proto.AssistantLark, error) {
						if fetchCalls.Add(1) == 1 {
							close(started)
							<-release
						}
						if fail.Load() {
							return proto.AssistantLark{}, errors.New("hub unavailable")
						}
						return testGateConfig("/fresh", "allow"), nil
					},
					nil,
					nil,
					func(error) { errCalls.Add(1) },
				)
			}(i)
		}

		<-started
		synctest.Wait()
		close(release)
		wg.Wait()

		if got := fetchCalls.Load(); got != 1 {
			t.Fatalf("failed burst fetch calls = %d, want 1", got)
		}
		if got := errCalls.Load(); got != 1 {
			t.Fatalf("failed burst error log count = %d, want 1", got)
		}
		for i, snap := range results {
			if !snap.FetchedAt().Equal(staleAt) {
				t.Fatalf("caller %d FetchedAt = %v, want unchanged %v", i, snap.FetchedAt(), staleAt)
			}
			if got := snap.Config().Gates[0].Rules[0].Path; got != "/old" {
				t.Fatalf("caller %d path = %q, want /old", i, got)
			}
		}

		fail.Store(false)
		next := Refresh(
			context.Background(),
			&store,
			10*time.Second,
			time.Minute,
			func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
			func(context.Context, string) (proto.AssistantLark, error) {
				fetchCalls.Add(1)
				return testGateConfig("/fresh", "allow"), nil
			},
			nil,
			nil,
			func(error) { errCalls.Add(1) },
		)
		if got := fetchCalls.Load(); got != 2 {
			t.Fatalf("total fetch calls after recovery = %d, want 2", got)
		}
		if !next.Verified() || next.Config().Gates[0].Rules[0].Path != "/fresh" {
			t.Fatalf("recovered snapshot = verified:%v cfg:%+v, want /fresh", next.Verified(), next.Config())
		}
	})
}

func TestRefreshMidFlightInvalidationCoalescesSingleRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store PolicyStore
		_, _, ok := store.Publish(store.Snapshot(), testGateConfig("/old", "allow"), time.Now().Add(-2*time.Minute))
		if !ok {
			t.Fatal("initial publish failed")
		}

		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		secondStarted := make(chan struct{})
		releaseSecond := make(chan struct{})
		var fetchCalls atomic.Int32
		var commitCalls atomic.Int32

		const callers = 8
		results := make([]Snapshot, callers)
		var wg sync.WaitGroup
		wg.Add(callers)
		for i := range callers {
			go func(idx int) {
				defer wg.Done()
				results[idx] = Refresh(
					context.Background(),
					&store,
					10*time.Second,
					time.Minute,
					func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
					func(callCtx context.Context, _ string) (proto.AssistantLark, error) {
						call := fetchCalls.Add(1)
						if call == 1 {
							close(firstStarted)
							select {
							case <-releaseFirst:
								return testGateConfig("/old", "allow"), nil
							case <-callCtx.Done():
								return proto.AssistantLark{}, callCtx.Err()
							}
						}
						if call == 2 {
							close(secondStarted)
							select {
							case <-releaseSecond:
								return testGateConfig("/new", "deny"), nil
							case <-callCtx.Done():
								return proto.AssistantLark{}, callCtx.Err()
							}
						}
						return testGateConfig("/unexpected", "allow"), nil
					},
					nil,
					func(Snapshot, bool) { commitCalls.Add(1) },
					nil,
				)
			}(i)
		}

		<-firstStarted
		synctest.Wait()

		store.Invalidate()
		invSnap := store.Snapshot()
		if !invSnap.Invalid() || invSnap.Config().Gates[0].Rules[0].Action != "deny" {
			t.Fatalf("invalidated snapshot retained allow: %+v", invSnap.Config())
		}

		close(releaseFirst)
		<-secondStarted
		synctest.Wait()

		retryKey := refreshKey{
			conn:       "conn-1",
			epoch:      1,
			live:       true,
			generation: invSnap.Generation(),
			sequence:   invSnap.Sequence(),
		}
		if got := fetchCalls.Load(); got != 2 {
			t.Fatalf("fetch calls during retry = %d, want 2", got)
		}
		if got := activeWaitersFor(&store, retryKey); got != callers {
			t.Fatalf("retry waiters = %d, want %d", got, callers)
		}

		close(releaseSecond)
		wg.Wait()

		if got := fetchCalls.Load(); got != 2 {
			t.Fatalf("total fetch calls = %d, want 2 (1 stale + 1 coalesced retry)", got)
		}
		if got := commitCalls.Load(); got != 1 {
			t.Fatalf("commit count = %d, want 1", got)
		}
		for i, snap := range results {
			rule := snap.Config().Gates[0].Rules[0]
			if !snap.Verified() || rule.Path != "/new" || rule.Action != "deny" {
				t.Fatalf("caller %d got verified=%v rule=%+v, want verified /new deny", i, snap.Verified(), rule)
			}
		}
	})
}

func TestRefreshMidFlightTransportChangeRetriesOnNewEpoch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store PolicyStore
		_, _, ok := store.Publish(store.Snapshot(), testGateConfig("/old", "allow"), time.Now().Add(-2*time.Minute))
		if !ok {
			t.Fatal("initial publish failed")
		}

		var (
			mu        sync.Mutex
			connName         = "conn-1"
			epoch     uint64 = 1
			live             = true
			seen             = true
			lastEpoch uint64 = 1
			lastLive         = true
		)
		observeTransport := func() {
			mu.Lock()
			changed := seen && (lastEpoch != epoch || lastLive != live)
			lastEpoch = epoch
			lastLive = live
			seen = true
			mu.Unlock()
			if changed {
				store.Invalidate()
			}
		}

		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		secondStarted := make(chan struct{})
		releaseSecond := make(chan struct{})
		var fetchCalls atomic.Int32
		var commitCalls atomic.Int32
		var secondConn atomic.Value

		const callers = 4
		results := make([]Snapshot, callers)
		var wg sync.WaitGroup
		wg.Add(callers)
		for i := range callers {
			go func(idx int) {
				defer wg.Done()
				results[idx] = Refresh(
					context.Background(),
					&store,
					10*time.Second,
					time.Minute,
					func() (string, uint64, bool, bool) {
						observeTransport()
						mu.Lock()
						c, ep, lv := connName, epoch, live
						mu.Unlock()
						return c, ep, lv, true
					},
					func(callCtx context.Context, c string) (proto.AssistantLark, error) {
						call := fetchCalls.Add(1)
						if call == 1 {
							close(firstStarted)
							select {
							case <-releaseFirst:
								return testGateConfig("/old-transport", "allow"), nil
							case <-callCtx.Done():
								return proto.AssistantLark{}, callCtx.Err()
							}
						}
						if call == 2 {
							secondConn.Store(c)
							close(secondStarted)
							select {
							case <-releaseSecond:
								return testGateConfig("/new-transport", "deny"), nil
							case <-callCtx.Done():
								return proto.AssistantLark{}, callCtx.Err()
							}
						}
						return testGateConfig("/unexpected", "allow"), nil
					},
					observeTransport,
					func(Snapshot, bool) { commitCalls.Add(1) },
					nil,
				)
			}(i)
		}

		<-firstStarted
		synctest.Wait()

		// Switch transport and connection mid-flight before flight 1 completes.
		mu.Lock()
		connName = "conn-2"
		epoch = 2
		mu.Unlock()

		close(releaseFirst)
		<-secondStarted
		synctest.Wait()

		if got, _ := secondConn.Load().(string); got != "conn-2" {
			close(releaseSecond)
			wg.Wait()
			t.Fatalf("retry connection = %q, want conn-2", got)
		}
		invSnap := store.Snapshot()
		retryKey := refreshKey{
			conn:       "conn-2",
			epoch:      2,
			live:       true,
			generation: invSnap.Generation(),
			sequence:   invSnap.Sequence(),
		}
		if got := activeWaitersFor(&store, retryKey); got != callers {
			close(releaseSecond)
			wg.Wait()
			t.Fatalf("retry waiters on conn-2 = %d, want %d", got, callers)
		}

		close(releaseSecond)
		wg.Wait()

		if got := fetchCalls.Load(); got != 2 {
			t.Fatalf("total fetch calls = %d, want 2", got)
		}
		if got := commitCalls.Load(); got != 1 {
			t.Fatalf("commit count = %d, want 1", got)
		}
		for i, snap := range results {
			rule := snap.Config().Gates[0].Rules[0]
			if !snap.Verified() || rule.Path != "/new-transport" || rule.Action != "deny" {
				t.Fatalf("caller %d got verified=%v rule=%+v, want verified /new-transport deny", i, snap.Verified(), rule)
			}
		}
	})
}

func TestRefreshIsolatesDistinctConnectionsTransportAndGenerations(t *testing.T) {
	cases := []struct {
		name  string
		connA string
		epA   uint64
		liveA bool
		connB string
		epB   uint64
		liveB bool
		inv   bool
	}{
		{name: "different connection", connA: "conn-a", epA: 1, liveA: true, connB: "conn-b", epB: 1, liveB: true},
		{name: "different transport epoch", connA: "conn-a", epA: 1, liveA: true, connB: "conn-a", epB: 2, liveB: true},
		{name: "different liveness", connA: "conn-a", epA: 1, liveA: true, connB: "conn-a", epB: 1, liveB: false},
		{name: "different generation after invalidate", connA: "conn-a", epA: 1, liveA: true, connB: "conn-a", epB: 1, liveB: true, inv: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var store PolicyStore
				_, _, ok := store.Publish(store.Snapshot(), testGateConfig("/old", "allow"), time.Now().Add(-2*time.Minute))
				if !ok {
					t.Fatal("initial publish failed")
				}

				firstStarted := make(chan struct{})
				secondStarted := make(chan struct{})
				releaseA := make(chan struct{})
				releaseB := make(chan struct{})
				var fetchCalls atomic.Int32

				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					_ = Refresh(
						context.Background(),
						&store,
						10*time.Second,
						time.Minute,
						func() (string, uint64, bool, bool) { return tc.connA, tc.epA, tc.liveA, true },
						func(context.Context, string) (proto.AssistantLark, error) {
							if fetchCalls.Add(1) == 1 {
								close(firstStarted)
								<-releaseA
							}
							return testGateConfig("/from-a", "allow"), nil
						},
						nil,
						nil,
						nil,
					)
				}()

				<-firstStarted
				synctest.Wait()

				if tc.inv {
					store.Invalidate()
				}

				var snapB Snapshot
				go func() {
					defer wg.Done()
					snapB = Refresh(
						context.Background(),
						&store,
						10*time.Second,
						time.Minute,
						func() (string, uint64, bool, bool) { return tc.connB, tc.epB, tc.liveB, true },
						func(context.Context, string) (proto.AssistantLark, error) {
							if fetchCalls.Add(1) == 2 {
								close(secondStarted)
								<-releaseB
							}
							return testGateConfig("/from-b", "deny"), nil
						},
						nil,
						nil,
						nil,
					)
				}()

				<-secondStarted
				synctest.Wait()

				if got := fetchCalls.Load(); got != 2 {
					t.Fatalf("distinct-key fetch calls = %d, want 2 (must not coalesce)", got)
				}

				close(releaseB)
				synctest.Wait()
				close(releaseA)
				wg.Wait()

				if tc.inv {
					rule := snapB.Config().Gates[0].Rules[0]
					if !snapB.Verified() || rule.Path != "/from-b" || rule.Action != "deny" {
						t.Fatalf("post-invalidation pull = verified:%v rule:%+v, want /from-b deny", snapB.Verified(), rule)
					}
					if cur := store.Snapshot().Config().Gates[0].Rules[0]; cur.Path != "/from-b" || cur.Action != "deny" {
						t.Fatalf("stale pre-invalidation pull overwrote store: %+v", cur)
					}
				}
			})
		})
	}
}

func TestRefreshTimeoutBudgetAndPreCanceledContext(t *testing.T) {
	t.Run("short caller deadline leaves shared flight alive for peer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var store PolicyStore
			_, _, ok := store.Publish(store.Snapshot(), testGateConfig("/old", "allow"), time.Now().Add(-2*time.Minute))
			if !ok {
				t.Fatal("initial publish failed")
			}

			started := make(chan struct{})
			release := make(chan struct{})
			var fetchCalls atomic.Int32
			errCh := make(chan error, 4)

			shortCtx, shortCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer shortCancel()

			var snapShort, snapLong Snapshot
			shortDone := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				defer close(shortDone)
				snapShort = Refresh(
					shortCtx,
					&store,
					10*time.Second,
					time.Minute,
					func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
					func(fctx context.Context, _ string) (proto.AssistantLark, error) {
						if fetchCalls.Add(1) == 1 {
							close(started)
						}
						select {
						case <-release:
							return testGateConfig("/fresh", "allow"), nil
						case <-fctx.Done():
							return proto.AssistantLark{}, fctx.Err()
						}
					},
					nil,
					nil,
					func(err error) { errCh <- err },
				)
			}()

			<-started
			synctest.Wait()

			go func() {
				defer wg.Done()
				snapLong = Refresh(
					context.Background(),
					&store,
					10*time.Second,
					time.Minute,
					func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
					func(context.Context, string) (proto.AssistantLark, error) {
						fetchCalls.Add(1)
						return testGateConfig("/unexpected", "allow"), nil
					},
					nil,
					nil,
					func(err error) { errCh <- err },
				)
			}()

			synctest.Wait()
			<-time.After(50 * time.Millisecond)
			<-shortDone
			synctest.Wait()

			if got := snapShort.Config().Gates[0].Rules[0].Path; got != "/old" {
				t.Fatalf("short-deadline caller got %q, want /old", got)
			}
			select {
			case err := <-errCh:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("short caller error = %v, want DeadlineExceeded", err)
				}
			default:
				t.Fatal("short caller did not report DeadlineExceeded")
			}

			close(release)
			wg.Wait()

			if got := fetchCalls.Load(); got != 1 {
				t.Fatalf("fetch calls = %d, want 1", got)
			}
			if got := snapLong.Config().Gates[0].Rules[0].Path; got != "/fresh" {
				t.Fatalf("long caller got %q, want /fresh", got)
			}
		})
	})

	t.Run("shared ten-second flight deadline bounds late waiter independently", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var store PolicyStore
			staleAt := time.Now().Add(-2 * time.Minute)
			oldSnap, _, ok := store.Publish(store.Snapshot(), testGateConfig("/old", "allow"), staleAt)
			if !ok {
				t.Fatal("initial publish failed")
			}

			started := make(chan struct{})
			var fetchCalls atomic.Int32
			errCh := make(chan error, 4)

			var (
				snapFirst, snapLate       Snapshot
				elapsedFirst, elapsedLate time.Duration
				wg                        sync.WaitGroup
			)
			wg.Add(2)

			startFirst := time.Now()
			go func() {
				defer wg.Done()
				snapFirst = Refresh(
					context.Background(),
					&store,
					10*time.Second,
					time.Minute,
					func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
					func(fctx context.Context, _ string) (proto.AssistantLark, error) {
						if fetchCalls.Add(1) == 1 {
							close(started)
						}
						<-fctx.Done()
						return proto.AssistantLark{}, fctx.Err()
					},
					nil,
					nil,
					func(err error) { errCh <- err },
				)
				elapsedFirst = time.Since(startFirst)
			}()

			<-started
			synctest.Wait()

			// Join 4s after flight start: waiter 2's own 10s budget expires at t=14s,
			// so finishing at t=10s (elapsed 6s) independently proves the shared flight deadline.
			<-time.After(4 * time.Second)
			startLate := time.Now()
			go func() {
				defer wg.Done()
				snapLate = Refresh(
					context.Background(),
					&store,
					10*time.Second,
					time.Minute,
					func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
					func(context.Context, string) (proto.AssistantLark, error) {
						fetchCalls.Add(1)
						return testGateConfig("/unexpected", "allow"), nil
					},
					nil,
					nil,
					func(err error) { errCh <- err },
				)
				elapsedLate = time.Since(startLate)
			}()

			synctest.Wait()
			key := refreshKey{
				conn:       "conn-1",
				epoch:      1,
				live:       true,
				generation: oldSnap.Generation(),
				sequence:   oldSnap.Sequence(),
			}
			if got := activeWaitersFor(&store, key); got != 2 {
				t.Fatalf("active waiters with late joiner = %d, want 2", got)
			}

			wg.Wait()

			if got := fetchCalls.Load(); got != 1 {
				t.Fatalf("fetch calls = %d, want 1", got)
			}
			if elapsedFirst != 10*time.Second {
				t.Fatalf("first waiter elapsed = %v, want 10s", elapsedFirst)
			}
			if elapsedLate != 6*time.Second {
				t.Fatalf("late waiter elapsed = %v, want 6s (bounded by shared flight deadline)", elapsedLate)
			}
			select {
			case err := <-errCh:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("timeout err = %v, want DeadlineExceeded", err)
				}
			default:
				t.Fatal("expected DeadlineExceeded error callback")
			}
			for _, snap := range []Snapshot{snapFirst, snapLate} {
				if !snap.FetchedAt().Equal(staleAt) {
					t.Fatalf("timed-out pull changed FetchedAt from %v to %v", staleAt, snap.FetchedAt())
				}
			}
		})
	})

	t.Run("pre-canceled context skips expired fetch and preserves fresh fast-path", func(t *testing.T) {
		var store PolicyStore
		staleAt := time.Now().Add(-2 * time.Minute)
		_, _, ok := store.Publish(store.Snapshot(), testGateConfig("/old", "allow"), staleAt)
		if !ok {
			t.Fatal("initial publish failed")
		}

		canceled, cancel := context.WithCancel(context.Background())
		cancel()

		var fetchCalls atomic.Int32
		var errCalls atomic.Int32
		snap := Refresh(
			canceled,
			&store,
			10*time.Second,
			time.Minute,
			func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
			func(context.Context, string) (proto.AssistantLark, error) {
				fetchCalls.Add(1)
				return testGateConfig("/never", "allow"), nil
			},
			nil,
			nil,
			func(error) { errCalls.Add(1) },
		)
		if got := fetchCalls.Load(); got != 0 {
			t.Fatalf("pre-canceled fetch calls = %d, want 0", got)
		}
		if got := errCalls.Load(); got != 1 {
			t.Fatalf("pre-canceled error calls = %d, want 1", got)
		}
		if got := snap.Config().Gates[0].Rules[0].Path; got != "/old" {
			t.Fatalf("pre-canceled snapshot path = %q, want /old", got)
		}

		_, _, ok = store.Publish(store.Snapshot(), testGateConfig("/fresh", "allow"), time.Now())
		if !ok {
			t.Fatal("fresh publish failed")
		}
		snap = Refresh(
			canceled,
			&store,
			10*time.Second,
			time.Minute,
			func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
			func(context.Context, string) (proto.AssistantLark, error) {
				fetchCalls.Add(1)
				return testGateConfig("/never", "allow"), nil
			},
			nil,
			nil,
			func(error) { errCalls.Add(1) },
		)
		if got := fetchCalls.Load(); got != 0 {
			t.Fatalf("fresh fast-path fetch calls = %d, want 0", got)
		}
		if got := errCalls.Load(); got != 1 {
			t.Fatalf("fresh fast-path error calls = %d, want unchanged 1", got)
		}
		if got := snap.Config().Gates[0].Rules[0].Path; got != "/fresh" {
			t.Fatalf("fresh fast-path snapshot path = %q, want /fresh", got)
		}
	})
}

func TestRefreshFreshHitsDoNotExtendOriginalTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store PolicyStore
		t0 := time.Now()
		_, _, ok := store.Publish(store.Snapshot(), testGateConfig("/v1", "allow"), t0)
		if !ok {
			t.Fatal("initial publish failed")
		}

		var fetchCalls atomic.Int32
		var failNext atomic.Bool
		pull := func(nextPath string) Snapshot {
			return Refresh(
				context.Background(),
				&store,
				10*time.Second,
				time.Minute,
				func() (string, uint64, bool, bool) { return "conn-1", 1, true, true },
				func(context.Context, string) (proto.AssistantLark, error) {
					fetchCalls.Add(1)
					if failNext.Load() {
						return proto.AssistantLark{}, errors.New("temporary error")
					}
					return testGateConfig(nextPath, "allow"), nil
				},
				nil,
				nil,
				nil,
			)
		}

		// Repeated fresh hits up to t0+59s must never fetch or shift FetchedAt.
		for _, delta := range []time.Duration{15 * time.Second, 15 * time.Second, 15 * time.Second, 14 * time.Second} {
			<-time.After(delta)
			snap := pull("/should-not-fetch")
			if got := fetchCalls.Load(); got != 0 {
				t.Fatalf("fresh hit at +%v triggered fetch (%d)", time.Since(t0), got)
			}
			if !snap.FetchedAt().Equal(t0) || snap.Config().Gates[0].Rules[0].Path != "/v1" {
				t.Fatalf("fresh hit mutated snapshot: at=%v path=%q", snap.FetchedAt(), snap.Config().Gates[0].Rules[0].Path)
			}
		}

		// At exact t0+60s, a failed refresh leaves FetchedAt at t0 (no TTL extension).
		<-time.After(time.Second)
		failNext.Store(true)
		snapFail := pull("/failed")
		if got := fetchCalls.Load(); got != 1 {
			t.Fatalf("fetch calls at exact 60s expiry = %d, want 1", got)
		}
		if !snapFail.FetchedAt().Equal(t0) {
			t.Fatalf("failed refresh shifted FetchedAt from %v to %v", t0, snapFail.FetchedAt())
		}

		// Immediate follow-up at t0+60s still sees expiry and commits /v2 at t1=t0+60s.
		failNext.Store(false)
		t1 := time.Now()
		snapV2 := pull("/v2")
		if got := fetchCalls.Load(); got != 2 {
			t.Fatalf("follow-up fetch calls at 60s = %d, want 2", got)
		}
		if !snapV2.FetchedAt().Equal(t1) || snapV2.Config().Gates[0].Rules[0].Path != "/v2" {
			t.Fatalf("refreshed snapshot = at:%v path:%q, want at:%v path:/v2", snapV2.FetchedAt(), snapV2.Config().Gates[0].Rules[0].Path, t1)
		}

		// Fresh hits again until t1+59s, then exact expiry at t1+60s.
		<-time.After(59 * time.Second)
		_ = pull("/should-not-fetch-2")
		if got := fetchCalls.Load(); got != 2 {
			t.Fatalf("fresh hit at t1+59s triggered fetch (%d)", got)
		}
		<-time.After(time.Second)
		snapV3 := pull("/v3")
		if got := fetchCalls.Load(); got != 3 {
			t.Fatalf("fetch calls at t1+60s = %d, want 3", got)
		}
		if snapV3.Config().Gates[0].Rules[0].Path != "/v3" {
			t.Fatalf("second expiry snapshot path = %q, want /v3", snapV3.Config().Gates[0].Rules[0].Path)
		}
	})
}

func TestRefreshTestSeamsIgnoredOutsideTests(t *testing.T) {
	restoreClock := setRefreshClockForTest(false, func() time.Time { return time.Unix(0, 0) })
	defer restoreClock()
	if got := refreshNowWith(false); got.IsZero() {
		t.Fatal("non-test refreshNowWith returned zero time")
	}
	var called atomic.Bool
	restoreObs := setRefreshObserverForTest(false, func(int) { called.Store(true) }, func() { called.Store(true) }, func(bool, bool) { called.Store(true) })
	defer restoreObs()
	notifyRefreshWaiter(1)
	if called.Load() {
		t.Fatal("observer installed with inTest=false fired")
	}
}

type refreshStepSpec struct {
	kind       int // 0=coalesced success, 1=coalesced error, 2=single cancel, 3=all cancel, 4=mid-flight invalidate, 5=distinct keys, 6=transport switch retry
	callers    int
	stale      bool
	force      bool
	invalidate bool
	epoch      uint64
	live       bool
	pathIdx    int
	deny       bool
}

func runRefreshStateMachinePlan(t *testing.T, plan []refreshStepSpec) error {
	t.Helper()
	var failErr error
	synctest.Test(t, func(_ *testing.T) {
		failErr = execRefreshStateMachinePlan(plan)
	})
	return failErr
}

func execRefreshStateMachinePlan(plan []refreshStepSpec) error {
	var store PolicyStore
	_, _, ok := store.Publish(store.Snapshot(), testGateConfig("/init", "allow"), time.Now().Add(-2*time.Minute))
	if !ok {
		return errors.New("initial publish failed")
	}

	for stepIdx, sp := range plan {
		if sp.invalidate {
			store.Invalidate()
		} else if sp.stale {
			cur := store.Snapshot()
			if !cur.Invalid() {
				_, _, _ = store.Publish(cur, cur.Config(), time.Now().Add(-2*time.Minute))
			}
		}
		before := store.Snapshot()
		maxAge := time.Minute
		if sp.force {
			maxAge = 0
		}
		needsFetch := maxAge == 0 || !before.Verified() || time.Since(before.FetchedAt()) >= maxAge
		action := "allow"
		if sp.deny {
			action = "deny"
		}
		targetPath := fmt.Sprintf("/s%d-%d", stepIdx, sp.pathIdx)

		if err := execRefreshStep(&store, stepIdx, sp, before, maxAge, needsFetch, targetPath, action); err != nil {
			return err
		}
		if got := activeFlightCount(&store); got != 0 {
			return fmt.Errorf("step %d left %d active flights, want 0", stepIdx, got)
		}
	}
	return nil
}

func execRefreshStep(store *PolicyStore, stepIdx int, sp refreshStepSpec, before Snapshot, maxAge time.Duration, needsFetch bool, targetPath, action string) error {
	switch sp.kind {
	case 0: // coalesced success
		started := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		var calls atomic.Int32
		var commits atomic.Int32
		out := make([]Snapshot, sp.callers)
		var wg sync.WaitGroup
		defer func() {
			unblock()
			wg.Wait()
		}()
		wg.Add(sp.callers)
		for i := range sp.callers {
			go func(idx int) {
				defer wg.Done()
				out[idx] = Refresh(
					context.Background(),
					store,
					10*time.Second,
					maxAge,
					func() (string, uint64, bool, bool) { return "c1", sp.epoch, sp.live, true },
					func(context.Context, string) (proto.AssistantLark, error) {
						if calls.Add(1) == 1 {
							close(started)
							<-release
						}
						return testGateConfig(targetPath, action), nil
					},
					nil,
					func(Snapshot, bool) { commits.Add(1) },
					nil,
				)
			}(i)
		}
		if needsFetch {
			<-started
			synctest.Wait()
			unblock()
		}
		wg.Wait()
		wantCalls := int32(0)
		if needsFetch {
			wantCalls = 1
		}
		if calls.Load() != wantCalls {
			return fmt.Errorf("step %d: calls = %d, want %d", stepIdx, calls.Load(), wantCalls)
		}
		if commits.Load() != wantCalls {
			return fmt.Errorf("step %d: commits = %d, want %d", stepIdx, commits.Load(), wantCalls)
		}
		if needsFetch {
			for i, s := range out {
				if !s.Verified() || s.Config().Gates[0].Rules[0].Path != targetPath {
					return fmt.Errorf("step %d caller %d got %+v, want %s", stepIdx, i, s.Config(), targetPath)
				}
			}
		}

	case 1: // coalesced error never extends TTL or clears invalidation
		if !needsFetch {
			return nil
		}
		started := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		var calls atomic.Int32
		var errs atomic.Int32
		out := make([]Snapshot, sp.callers)
		var wg sync.WaitGroup
		defer func() {
			unblock()
			wg.Wait()
		}()
		wg.Add(sp.callers)
		for i := range sp.callers {
			go func(idx int) {
				defer wg.Done()
				out[idx] = Refresh(
					context.Background(),
					store,
					10*time.Second,
					maxAge,
					func() (string, uint64, bool, bool) { return "c1", sp.epoch, sp.live, true },
					func(context.Context, string) (proto.AssistantLark, error) {
						if calls.Add(1) == 1 {
							close(started)
							<-release
						}
						return proto.AssistantLark{}, errors.New("boom")
					},
					nil,
					nil,
					func(error) { errs.Add(1) },
				)
			}(i)
		}
		<-started
		synctest.Wait()
		unblock()
		wg.Wait()
		if calls.Load() != 1 || errs.Load() != 1 {
			return fmt.Errorf("step %d error burst: calls=%d errs=%d, want 1/1", stepIdx, calls.Load(), errs.Load())
		}
		after := store.Snapshot()
		if !after.FetchedAt().Equal(before.FetchedAt()) || after.Invalid() != before.Invalid() {
			return fmt.Errorf("step %d error mutated store: before=(%v,%v) after=(%v,%v)",
				stepIdx, before.FetchedAt(), before.Invalid(), after.FetchedAt(), after.Invalid())
		}
		if before.Invalid() {
			for i, s := range out {
				if s.Verified() || s.Config().Gates[0].Rules[0].Action != "deny" {
					return fmt.Errorf("step %d invalidated caller %d failed open: %+v", stepIdx, i, s.Config())
				}
			}
		}

	case 2: // cancel first waiter, remaining waiters still receive fresh snapshot
		if !needsFetch {
			return nil
		}
		started := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		var calls atomic.Int32
		var aborted atomic.Bool
		ctx0, cancel0 := context.WithCancel(context.Background())
		out := make([]Snapshot, sp.callers)
		done0 := make(chan struct{})
		var wg sync.WaitGroup
		defer func() {
			cancel0()
			unblock()
			wg.Wait()
		}()
		wg.Add(sp.callers)
		for i := range sp.callers {
			c := context.Background()
			if i == 0 {
				c = ctx0
			}
			go func(idx int, callCtx context.Context) {
				defer wg.Done()
				if idx == 0 {
					defer close(done0)
				}
				out[idx] = Refresh(
					callCtx,
					store,
					10*time.Second,
					maxAge,
					func() (string, uint64, bool, bool) { return "c1", sp.epoch, sp.live, true },
					func(fctx context.Context, _ string) (proto.AssistantLark, error) {
						if calls.Add(1) == 1 {
							close(started)
						}
						select {
						case <-release:
							return testGateConfig(targetPath, action), nil
						case <-fctx.Done():
							aborted.Store(true)
							return proto.AssistantLark{}, fctx.Err()
						}
					},
					nil,
					nil,
					nil,
				)
			}(i, c)
		}
		<-started
		synctest.Wait()
		cancel0()
		<-done0
		synctest.Wait()
		if aborted.Load() {
			return fmt.Errorf("step %d: cancelling one of %d waiters aborted flight", stepIdx, sp.callers)
		}
		unblock()
		wg.Wait()
		if calls.Load() != 1 {
			return fmt.Errorf("step %d single-cancel calls = %d, want 1", stepIdx, calls.Load())
		}
		for i := 1; i < sp.callers; i++ {
			if !out[i].Verified() || out[i].Config().Gates[0].Rules[0].Path != targetPath {
				return fmt.Errorf("step %d live waiter %d got %+v, want %s", stepIdx, i, out[i].Config(), targetPath)
			}
		}

	case 3: // cancel all waiters aborts flight immediately and leaves snapshot unchanged
		if !needsFetch {
			return nil
		}
		started := make(chan struct{})
		canceled := make(chan struct{})
		var calls atomic.Int32
		cancels := make([]context.CancelFunc, sp.callers)
		var wg sync.WaitGroup
		defer func() {
			for _, cancel := range cancels {
				if cancel != nil {
					cancel()
				}
			}
			wg.Wait()
		}()
		wg.Add(sp.callers)
		for i := range sp.callers {
			c, cancel := context.WithCancel(context.Background())
			cancels[i] = cancel
			go func(callCtx context.Context) {
				defer wg.Done()
				_ = Refresh(
					callCtx,
					store,
					10*time.Second,
					maxAge,
					func() (string, uint64, bool, bool) { return "c1", sp.epoch, sp.live, true },
					func(fctx context.Context, _ string) (proto.AssistantLark, error) {
						if calls.Add(1) == 1 {
							close(started)
						}
						<-fctx.Done()
						close(canceled)
						return proto.AssistantLark{}, fctx.Err()
					},
					nil,
					nil,
					nil,
				)
			}(c)
		}
		<-started
		synctest.Wait()
		key := refreshKey{
			conn:       "c1",
			epoch:      sp.epoch,
			live:       sp.live,
			generation: before.Generation(),
			sequence:   before.Sequence(),
		}
		flight := activeFlightFor(store, key)
		cancelAt := time.Now()
		for _, cancel := range cancels {
			cancel()
		}
		synctest.Wait()
		select {
		case <-canceled:
		default:
			return fmt.Errorf("step %d: all-cancel did not immediately abort flight", stepIdx)
		}
		if elapsed := time.Since(cancelAt); elapsed != 0 {
			return fmt.Errorf("step %d: all-cancel elapsed %v, want 0s", stepIdx, elapsed)
		}
		wg.Wait()
		if flight != nil {
			<-flight.done
			synctest.Wait()
		}
		if calls.Load() != 1 {
			return fmt.Errorf("step %d all-cancel calls = %d, want 1", stepIdx, calls.Load())
		}
		if !store.Snapshot().FetchedAt().Equal(before.FetchedAt()) {
			return fmt.Errorf("step %d all-cancel changed FetchedAt", stepIdx)
		}

	case 4: // mid-flight invalidation discards stale allow and coalesces single retry
		if !needsFetch {
			return nil
		}
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		secondStarted := make(chan struct{})
		releaseSecond := make(chan struct{})
		var rel1Once, rel2Once sync.Once
		unblock1 := func() { rel1Once.Do(func() { close(releaseFirst) }) }
		unblock2 := func() { rel2Once.Do(func() { close(releaseSecond) }) }
		var calls atomic.Int32
		out := make([]Snapshot, sp.callers)
		var wg sync.WaitGroup
		defer func() {
			unblock1()
			unblock2()
			wg.Wait()
		}()
		wg.Add(sp.callers)
		for i := range sp.callers {
			go func(idx int) {
				defer wg.Done()
				out[idx] = Refresh(
					context.Background(),
					store,
					10*time.Second,
					maxAge,
					func() (string, uint64, bool, bool) { return "c1", sp.epoch, sp.live, true },
					func(context.Context, string) (proto.AssistantLark, error) {
						n := calls.Add(1)
						if n == 1 {
							close(firstStarted)
							<-releaseFirst
							return testGateConfig("/stale", "allow"), nil
						}
						if n == 2 {
							close(secondStarted)
							<-releaseSecond
						}
						return testGateConfig(targetPath, "deny"), nil
					},
					nil,
					nil,
					nil,
				)
			}(i)
		}
		<-firstStarted
		synctest.Wait()
		store.Invalidate()
		unblock1()
		<-secondStarted
		synctest.Wait()
		unblock2()
		wg.Wait()
		if calls.Load() != 2 {
			return fmt.Errorf("step %d invalidation calls = %d, want 2", stepIdx, calls.Load())
		}
		for i, s := range out {
			r := s.Config().Gates[0].Rules[0]
			if !s.Verified() || r.Path != targetPath || r.Action != "deny" {
				return fmt.Errorf("step %d caller %d after invalidation got %+v, want %s deny", stepIdx, i, r, targetPath)
			}
		}

	case 5: // distinct connections never coalesce
		if !needsFetch {
			return nil
		}
		s1 := make(chan struct{})
		s2 := make(chan struct{})
		rel := make(chan struct{})
		var relOnce sync.Once
		unblock := func() { relOnce.Do(func() { close(rel) }) }
		var calls atomic.Int32
		var wg sync.WaitGroup
		defer func() {
			unblock()
			wg.Wait()
		}()
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = Refresh(
				context.Background(),
				store,
				10*time.Second,
				maxAge,
				func() (string, uint64, bool, bool) { return "c1", sp.epoch, sp.live, true },
				func(context.Context, string) (proto.AssistantLark, error) {
					if calls.Add(1) == 1 {
						close(s1)
						<-rel
					}
					return testGateConfig(targetPath, action), nil
				},
				nil,
				nil,
				nil,
			)
		}()
		<-s1
		synctest.Wait()
		go func() {
			defer wg.Done()
			_ = Refresh(
				context.Background(),
				store,
				10*time.Second,
				maxAge,
				func() (string, uint64, bool, bool) { return "c2", sp.epoch, sp.live, true },
				func(context.Context, string) (proto.AssistantLark, error) {
					if calls.Add(1) == 2 {
						close(s2)
						<-rel
					}
					return testGateConfig(targetPath, action), nil
				},
				nil,
				nil,
				nil,
			)
		}()
		<-s2
		synctest.Wait()
		if calls.Load() != 2 {
			return fmt.Errorf("step %d distinct-conn calls = %d, want 2", stepIdx, calls.Load())
		}
		unblock()
		wg.Wait()

	case 6: // mid-flight transport epoch change retries on new epoch
		if !needsFetch {
			return nil
		}
		var (
			mu        sync.Mutex
			curConn   = "c1"
			curEpoch  = sp.epoch
			lastEpoch = sp.epoch
		)
		observe := func() {
			mu.Lock()
			changed := curEpoch != lastEpoch
			lastEpoch = curEpoch
			mu.Unlock()
			if changed {
				store.Invalidate()
			}
		}
		s1 := make(chan struct{})
		rel1 := make(chan struct{})
		s2 := make(chan struct{})
		rel2 := make(chan struct{})
		var r1Once, r2Once sync.Once
		unblock1 := func() { r1Once.Do(func() { close(rel1) }) }
		unblock2 := func() { r2Once.Do(func() { close(rel2) }) }
		var calls atomic.Int32
		out := make([]Snapshot, sp.callers)
		var wg sync.WaitGroup
		defer func() {
			unblock1()
			unblock2()
			wg.Wait()
		}()
		wg.Add(sp.callers)
		for i := range sp.callers {
			go func(idx int) {
				defer wg.Done()
				out[idx] = Refresh(
					context.Background(),
					store,
					10*time.Second,
					maxAge,
					func() (string, uint64, bool, bool) {
						observe()
						mu.Lock()
						c, ep := curConn, curEpoch
						mu.Unlock()
						return c, ep, sp.live, true
					},
					func(context.Context, string) (proto.AssistantLark, error) {
						n := calls.Add(1)
						if n == 1 {
							close(s1)
							<-rel1
							return testGateConfig("/stale-epoch", "allow"), nil
						}
						if n == 2 {
							close(s2)
							<-rel2
						}
						return testGateConfig(targetPath, "deny"), nil
					},
					observe,
					nil,
					nil,
				)
			}(i)
		}
		<-s1
		synctest.Wait()
		mu.Lock()
		curConn = "c2"
		curEpoch = sp.epoch + 1
		mu.Unlock()
		unblock1()
		<-s2
		synctest.Wait()
		unblock2()
		wg.Wait()
		if calls.Load() != 2 {
			return fmt.Errorf("step %d transport-change calls = %d, want 2", stepIdx, calls.Load())
		}
		for i, s := range out {
			r := s.Config().Gates[0].Rules[0]
			if !s.Verified() || r.Path != targetPath || r.Action != "deny" {
				return fmt.Errorf("step %d caller %d after transport change got %+v, want %s deny", stepIdx, i, r, targetPath)
			}
		}
	}
	return nil
}

// TestRefreshCoalescingFixedTrace executes every state-machine transition with
// a fixed deterministic trace so short runs with -rapid.checks=1 still verify
// all coalescing invariants.
func TestRefreshCoalescingFixedTrace(t *testing.T) {
	fixedPlan := []refreshStepSpec{
		{kind: 0, callers: 8, stale: true, epoch: 1, live: true, pathIdx: 1, deny: false},
		{kind: 1, callers: 4, stale: true, epoch: 1, live: true, pathIdx: 2, deny: true},
		{kind: 2, callers: 5, stale: true, epoch: 1, live: true, pathIdx: 3, deny: false},
		{kind: 3, callers: 4, stale: true, epoch: 1, live: true, pathIdx: 4, deny: true},
		{kind: 4, callers: 8, stale: true, epoch: 1, live: true, pathIdx: 5, deny: true},
		{kind: 5, callers: 2, force: true, epoch: 2, live: true, pathIdx: 6, deny: false},
		{kind: 6, callers: 4, stale: true, epoch: 2, live: true, pathIdx: 7, deny: true},
		{kind: 1, callers: 3, invalidate: true, epoch: 3, live: false, pathIdx: 8, deny: true},
		{kind: 0, callers: 6, epoch: 3, live: true, pathIdx: 9, deny: false},
	}
	if err := runRefreshStateMachinePlan(t, fixedPlan); err != nil {
		t.Fatal(err)
	}
}

func TestRapidRefreshCoalescingStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		steps := rapid.IntRange(1, 10).Draw(rt, "steps")
		plan := make([]refreshStepSpec, steps)
		for i := range steps {
			plan[i] = refreshStepSpec{
				kind:       rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("kind_%d", i)),
				callers:    rapid.IntRange(2, 8).Draw(rt, fmt.Sprintf("callers_%d", i)),
				stale:      rapid.Bool().Draw(rt, fmt.Sprintf("stale_%d", i)),
				force:      rapid.Bool().Draw(rt, fmt.Sprintf("force_%d", i)),
				invalidate: rapid.Bool().Draw(rt, fmt.Sprintf("inv_%d", i)),
				epoch:      uint64(rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("epoch_%d", i))),
				live:       rapid.Bool().Draw(rt, fmt.Sprintf("live_%d", i)),
				pathIdx:    rapid.IntRange(1, 99).Draw(rt, fmt.Sprintf("path_%d", i)),
				deny:       rapid.Bool().Draw(rt, fmt.Sprintf("deny_%d", i)),
			}
		}
		if err := runRefreshStateMachinePlan(t, plan); err != nil {
			rt.Fatal(err)
		}
	})
}
