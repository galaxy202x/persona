package ext

import (
	"sync"
	"testing"
	"time"
)

// awaitTestTimeout bounds how long a test waits for a channel signal before failing.
// The tests themselves synchronize with channels and barriers, never with sleeps.
const awaitTestTimeout = 5 * time.Second

// awaitTestValue receives one value from ch or fails the test if none arrives in time.
func awaitTestValue[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(awaitTestTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
	var zero T
	return zero
}

// awaitTestClosed waits until ch is closed or fails the test if it stays open.
func awaitTestClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(awaitTestTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// onceClose returns an idempotent close function for a barrier channel. Tests pass it
// to t.Cleanup so a failure before the explicit release cannot leave a goroutine blocked.
func onceClose(ch chan struct{}) func() {
	return sync.OnceFunc(func() { close(ch) })
}
