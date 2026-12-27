package hubconn

import (
	"context"
	"testing"
	"time"
)

// TestWatchStopsTimerOnWakeAndCancel exercises the watch loop with a long poll
// interval: a wakeup must replace the pending timer and context cancellation
// must stop it and return promptly. The AST timer guard additionally requires
// every loop iteration to use NewTimer with an explicit Stop instead of
// time.After.
func TestWatchStopsTimerOnWakeAndCancel(t *testing.T) {
	oldPoll := watchPoll
	watchPoll = time.Hour
	t.Cleanup(func() { watchPoll = oldPoll })

	// No machine is configured, so the status is NotConfigured and Watch skips
	// the network look while still running its wait loop.
	c := New(Config{})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Watch(ctx)
		close(done)
	}()

	// Let the loop park in its long wait, then coalesce a wakeup.
	time.Sleep(20 * time.Millisecond)
	c.WakeWatch()
	time.Sleep(20 * time.Millisecond)

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not return promptly after context cancel")
	}
}
