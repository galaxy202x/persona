package serve

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/x/internal/connector"
)

// watchEvents returns immediately so watch reaches its backoff wait.
type watchEvents struct {
	runs atomic.Int32
}

func (e *watchEvents) Watch(context.Context, func(connector.Scope)) error {
	e.runs.Add(1)
	return nil
}

// TestWatchStopsTimerOnCancel ensures the backoff timer is stopped when the
// server context ends while the watch loop is waiting.
func TestWatchStopsTimerOnCancel(t *testing.T) {
	oldFirst, oldLast := watchFirst, watchLast
	watchFirst = time.Hour
	watchLast = time.Hour
	t.Cleanup(func() {
		watchFirst, watchLast = oldFirst, oldLast
	})

	ctx, cancel := context.WithCancel(context.Background())
	s := &server{ctx: ctx}
	events := &watchEvents{}
	done := make(chan struct{})
	go func() {
		s.watch(events)
		close(done)
	}()

	time.Sleep(20 * time.Millisecond)
	if events.runs.Load() == 0 {
		t.Fatal("Watch was not invoked before cancellation")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not return promptly after context cancel")
	}
}
