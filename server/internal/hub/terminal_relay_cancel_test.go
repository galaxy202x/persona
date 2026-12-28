package hub

import (
	"context"
	"testing"
)

func TestTerminalLeaveCancelsHangingWatchAndUnblocksResubscribe(t *testing.T) {
	h, m := termMachine()
	watch, asked := hangingWatch(t)
	old, _ := termConn(t, watch)
	m.swapPeerForTest(old)

	a := &client{out: make(chan []byte, 64)}
	h.terminalSubscribe(context.Background(), a, "m1", "pane:w1:p3", "", 0, &termCtl{44, 30}, false)
	awaitWatch(t, asked)

	key := [2]string{"m1", "pane:w1:p3"}
	h.terms.mu.Lock()
	life := h.terms.relays[key].life
	h.terms.mu.Unlock()

	fresh, _ := termConn(t, nil)
	m.swapPeerForTest(fresh)

	h.terminalUnsubscribe(a, "m1", "pane:w1:p3")
	if err := life.Err(); err == nil {
		t.Fatal("last subscriber leave did not cancel the deleted relay's life context")
	}

	h.terminalSubscribe(context.Background(), a, "m1", "pane:w1:p3", "", 0, &termCtl{44, 30}, false)
	awaitStates(t, a, "active")
}

func TestTerminalEndedCancelsHangingWatchAndUnblocksResubscribe(t *testing.T) {
	h, m := termMachine()
	watch, asked := hangingWatch(t)
	old, _ := termConn(t, watch)
	m.swapPeerForTest(old)

	a := &client{out: make(chan []byte, 64)}
	h.terminalSubscribe(context.Background(), a, "m1", "pane:w1:p3", "", 0, &termCtl{44, 30}, false)
	awaitWatch(t, asked)

	key := [2]string{"m1", "pane:w1:p3"}
	h.terms.mu.Lock()
	life := h.terms.relays[key].life
	h.terms.mu.Unlock()

	fresh, _ := termConn(t, nil)
	m.swapPeerForTest(fresh)

	h.terminalEnded("m1", "pane:w1:p3", "stream ended", nil)
	if why := awaitTerminalError(t, a); why != "stream ended" {
		t.Fatalf("terminalEnded error = %q, want %q", why, "stream ended")
	}
	if err := life.Err(); err == nil {
		t.Fatal("terminalEnded did not cancel the deleted relay's life context")
	}

	h.terminalSubscribe(context.Background(), a, "m1", "pane:w1:p3", "", 0, &termCtl{44, 30}, false)
	awaitStates(t, a, "active")
}
