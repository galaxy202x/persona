package sessioncache

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestWatchRetryRecoversAfterTransientFailureAndDeduplicates(t *testing.T) {
	var r WatchRetry
	gate := make(chan struct{}, 4)
	r.Configure(
		[]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
		func(ctx context.Context, done <-chan struct{}, _ time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-done:
				return context.Canceled
			case <-gate:
				return nil
			}
		},
	)

	var attempts atomic.Int32
	recovered := make(chan struct{})
	if !r.Schedule(context.Background(), "conv-watch-1", nil, func(_ context.Context) bool {
		if attempts.Add(1) < 2 {
			return false
		}
		close(recovered)
		return true
	}) {
		t.Fatal("first Schedule must start retry loop")
	}

	// Duplicate schedule for the same session must be deduplicated while active.
	if r.Schedule(context.Background(), "conv-watch-1", nil, func(_ context.Context) bool { return true }) {
		t.Fatal("duplicate Schedule must return false while retry is active")
	}

	gate <- struct{}{}
	gate <- struct{}{}

	select {
	case <-recovered:
	case <-time.After(5 * time.Second):
		t.Fatal("watch retry did not recover")
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}

	// Once recovered, the session slot is released so a future failure can schedule again.
	done := make(chan struct{})
	secondRun := make(chan struct{})
	for {
		if r.Schedule(context.Background(), "conv-watch-1", done, func(_ context.Context) bool {
			close(secondRun)
			return true
		}) {
			break
		}
		select {
		case <-time.After(5 * time.Second):
			t.Fatal("active slot was never released after recovery")
		default:
			runtime.Gosched()
		}
	}
	gate <- struct{}{}
	select {
	case <-secondRun:
	case <-time.After(5 * time.Second):
		t.Fatal("second retry cycle did not run")
	}
}

func TestWatchRetryCancelsImmediatelyWhenDoneCloses(t *testing.T) {
	var r WatchRetry
	enteredWait := make(chan struct{})
	r.Configure(
		[]time.Duration{time.Hour},
		func(ctx context.Context, done <-chan struct{}, _ time.Duration) error {
			close(enteredWait)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-done:
				return context.Canceled
			}
		},
	)

	done := make(chan struct{})
	var called atomic.Int32
	if !r.Schedule(context.Background(), "conv-watch-cancel", done, func(_ context.Context) bool {
		called.Add(1)
		return true
	}) {
		t.Fatal("Schedule must return true")
	}

	select {
	case <-enteredWait:
	case <-time.After(5 * time.Second):
		t.Fatal("retry loop did not enter wait")
	}
	close(done)

	// Confirm the goroutine exits cleanly and frees the session key without running attempt.
	restarted := make(chan struct{})
	r.Configure([]time.Duration{0}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error { return nil })
	deadline := time.After(5 * time.Second)
	for {
		if r.Schedule(context.Background(), "conv-watch-cancel", nil, func(_ context.Context) bool {
			close(restarted)
			return true
		}) {
			break
		}
		select {
		case <-deadline:
			t.Fatal("cancelled retry did not release session slot")
		default:
			runtime.Gosched()
		}
	}
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("restarted retry did not finish")
	}
	if got := called.Load(); got != 0 {
		t.Fatalf("cancelled retry ran attempt %d times, want 0", got)
	}
}

func TestWatchRetryStopsAfterBoundedExhaustion(t *testing.T) {
	var r WatchRetry
	r.Configure(
		[]time.Duration{0, 0, 0},
		func(_ context.Context, _ <-chan struct{}, _ time.Duration) error { return nil },
	)

	var attempts atomic.Int32
	allTried := make(chan struct{})
	if !r.Schedule(context.Background(), "conv-watch-exhaust", nil, func(_ context.Context) bool {
		if attempts.Add(1) == 3 {
			close(allTried)
		}
		return false
	}) {
		t.Fatal("Schedule must return true")
	}

	select {
	case <-allTried:
	case <-time.After(5 * time.Second):
		t.Fatal("bounded retry did not reach attempt 3")
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
	// Verify the active slot is cleaned up after exhaustion.
	reused := make(chan struct{})
	deadline := time.After(5 * time.Second)
	for {
		if r.Schedule(context.Background(), "conv-watch-exhaust", nil, func(_ context.Context) bool {
			close(reused)
			return true
		}) {
			break
		}
		select {
		case <-deadline:
			t.Fatal("exhausted retry did not release session slot")
		default:
			runtime.Gosched()
		}
	}
	select {
	case <-reused:
	case <-time.After(5 * time.Second):
		t.Fatal("post-exhaustion retry did not run")
	}
}

func TestWatchRetryCancelCancelAllAndParentContext(t *testing.T) {
	t.Run("cancel_releases_slot_and_cancels_inflight_attempt", func(t *testing.T) {
		var r WatchRetry
		r.Configure([]time.Duration{0}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error { return nil })
		inAttempt := make(chan struct{})
		attemptCanceled := make(chan struct{})
		if !r.Schedule(context.Background(), "conv-cancel-1", nil, func(ctx context.Context) bool {
			close(inAttempt)
			<-ctx.Done()
			close(attemptCanceled)
			return true
		}) {
			t.Fatal("Schedule must return true")
		}
		select {
		case <-inAttempt:
		case <-time.After(5 * time.Second):
			t.Fatal("attempt did not start")
		}
		r.Cancel("conv-cancel-1")
		select {
		case <-attemptCanceled:
		case <-time.After(5 * time.Second):
			t.Fatal("Cancel did not cancel in-flight attempt context")
		}
		// Immediate re-schedule after Cancel must succeed without racing old goroutine cleanup.
		restarted := make(chan struct{})
		if !r.Schedule(context.Background(), "conv-cancel-1", nil, func(_ context.Context) bool {
			close(restarted)
			return true
		}) {
			t.Fatal("Schedule immediately after Cancel must succeed")
		}
		select {
		case <-restarted:
		case <-time.After(5 * time.Second):
			t.Fatal("rescheduled attempt did not run")
		}
	})

	t.Run("cancel_all_stops_all_active_sessions", func(t *testing.T) {
		var r WatchRetry
		entered := make(chan string, 2)
		r.Configure([]time.Duration{time.Hour}, func(ctx context.Context, _ <-chan struct{}, _ time.Duration) error {
			entered <- "wait"
			<-ctx.Done()
			return ctx.Err()
		})
		var called atomic.Int32
		for _, id := range []string{"s-a", "s-b"} {
			if !r.Schedule(context.Background(), id, nil, func(_ context.Context) bool {
				called.Add(1)
				return true
			}) {
				t.Fatalf("Schedule(%s) failed", id)
			}
		}
		for range 2 {
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("retry did not enter wait")
			}
		}
		r.CancelAll()
		r.Configure([]time.Duration{0}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error { return nil })
		for _, id := range []string{"s-a", "s-b"} {
			done := make(chan struct{})
			if !r.Schedule(context.Background(), id, nil, func(_ context.Context) bool {
				close(done)
				return true
			}) {
				t.Fatalf("Schedule(%s) after CancelAll must succeed immediately", id)
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("restarted %s did not finish", id)
			}
		}
		if got := called.Load(); got != 0 {
			t.Fatalf("cancelled loops ran attempt %d times, want 0", got)
		}
	})

	t.Run("parent_context_cancellation_stops_and_refuses_schedule", func(t *testing.T) {
		var r WatchRetry
		parent, cancelParent := context.WithCancel(context.Background())
		entered := make(chan struct{})
		r.Configure([]time.Duration{time.Hour}, func(ctx context.Context, _ <-chan struct{}, _ time.Duration) error {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		})
		var called atomic.Int32
		if !r.Schedule(parent, "s-parent", nil, func(_ context.Context) bool {
			called.Add(1)
			return true
		}) {
			t.Fatal("Schedule failed")
		}
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("did not enter wait")
		}
		cancelParent()
		if r.Schedule(parent, "s-after-cancel", nil, func(_ context.Context) bool { return true }) {
			t.Fatal("Schedule with already-cancelled parent context must return false")
		}
		if got := called.Load(); got != 0 {
			t.Fatalf("parent-cancelled retry ran attempt %d times, want 0", got)
		}
	})
}

func TestWatchRetryDoneCancelsInFlightAttempt(t *testing.T) {
	var r WatchRetry
	defer r.CancelAll()
	r.Configure(
		[]time.Duration{0, 0},
		func(_ context.Context, _ <-chan struct{}, _ time.Duration) error { return nil },
	)

	done := make(chan struct{})
	inAttempt := make(chan struct{})
	attemptCanceled := make(chan struct{})
	if !r.Schedule(context.Background(), "conv-inflight-done", done, func(ctx context.Context) bool {
		close(inAttempt)
		<-ctx.Done()
		close(attemptCanceled)
		return false
	}) {
		t.Fatal("Schedule must return true")
	}

	select {
	case <-inAttempt:
	case <-time.After(2 * time.Second):
		t.Fatal("retry loop did not enter attempt")
	}

	close(done)

	select {
	case <-attemptCanceled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("closing done did not cancel in-flight attempt context")
	}

	// Verify the session slot is released promptly once the aborted attempt returns.
	restarted := make(chan struct{})
	deadline := time.After(2 * time.Second)
	for {
		if r.Schedule(context.Background(), "conv-inflight-done", nil, func(_ context.Context) bool {
			close(restarted)
			return true
		}) {
			break
		}
		select {
		case <-deadline:
			t.Fatal("aborted retry did not release session slot")
		default:
			runtime.Gosched()
		}
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatal("restarted retry did not run")
	}
}
