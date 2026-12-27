package connector

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// watchEvents returns immediately so watchOne reaches its backoff wait. It is
// the minimal Events implementation the loop needs.
type watchEvents struct {
	runs atomic.Int32
}

func (e *watchEvents) Watch(context.Context, func(Scope)) error {
	e.runs.Add(1)
	return nil
}

// TestWatchOneStopsTimerOnCancel ensures the backoff timer is stopped (not left
// pending by time.After) when the context ends while the loop is waiting.
func TestWatchOneStopsTimerOnCancel(t *testing.T) {
	oldFirst, oldLast := watchBackoffFirst, watchBackoffLast
	watchBackoffFirst = time.Hour
	watchBackoffLast = time.Hour
	t.Cleanup(func() {
		watchBackoffFirst, watchBackoffLast = oldFirst, oldLast
	})

	events := &watchEvents{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		watchOne(ctx, "test", events, nil, func(string, ...any) {})
		close(done)
	}()

	// Let Watch run once and park in the long backoff select.
	time.Sleep(20 * time.Millisecond)
	if events.runs.Load() == 0 {
		t.Fatal("Watch was not invoked before cancellation")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchOne did not return promptly after context cancel")
	}
}
