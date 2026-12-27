package runtimereg

import (
	"context"
	"sync"
	"testing"
	"time"
)

type fakeHubHost struct {
	mu   sync.Mutex
	cur  string
	gate HubGate
}

func (h *fakeHubHost) down(at time.Time) {
	h.mu.Lock()
	h.cur = ""
	h.gate.Down(at)
	h.mu.Unlock()
}

func (h *fakeHubHost) up(ep string) {
	h.mu.Lock()
	h.cur = ep
	h.gate.Up()
	h.mu.Unlock()
}

func (h *fakeHubHost) await(ctx context.Context) (string, bool) {
	return AwaitHub(ctx, func() (string, bool, <-chan struct{}, time.Duration) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.cur != "" {
			return h.cur, true, nil, 0
		}
		back, left := h.gate.WaitState(time.Now())
		return "", false, back, left
	}, func() (string, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.cur, h.cur != ""
	})
}

func (h *fakeHubHost) awaitAsync(ctx context.Context) <-chan string {
	got := make(chan string, 1)
	go func() {
		ep, _ := h.await(ctx)
		got <- ep
	}()
	return got
}

// Moved from server/internal/node/runtimehost_hubwait_test.go: pure HubGate,
// AwaitHub and MCPOpID whitebox behavior without *Node or RPC wiring.

func TestAwaitHubWithoutAnyHubFailsAtOnce(t *testing.T) {
	h := &fakeHubHost{}
	start := time.Now()
	if ep, ok := h.await(t.Context()); ok || ep != "" || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("a node that never had a hub: %q (%v) after %s, want empty at once", ep, ok, time.Since(start))
	}
}

func TestAwaitHubLongGoneFailsAtOnce(t *testing.T) {
	h := &fakeHubHost{}
	h.down(time.Now().Add(-defaultHubSwitchWindow - time.Second))
	start := time.Now()
	if ep, ok := h.await(t.Context()); ok || ep != "" || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("a hub gone past the window: %q (%v) after %s, want empty at once", ep, ok, time.Since(start))
	}
}

func TestAwaitHubWaitsOutASwitch(t *testing.T) {
	h := &fakeHubHost{}
	h.up("first")
	if ep, ok := h.await(t.Context()); !ok || ep != "first" {
		t.Fatalf("a connected hub: %q (%v), want first", ep, ok)
	}
	h.down(time.Now())
	got := h.awaitAsync(t.Context())
	select {
	case ep := <-got:
		t.Fatalf("returned %q while the hub was switching, want it to wait", ep)
	case <-time.After(150 * time.Millisecond):
	}
	h.up("next")
	select {
	case ep := <-got:
		if ep != "next" {
			t.Fatalf("after the switch: %q, want next", ep)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("still waiting after the hub came back")
	}
}

// A second loss before the first wait ends keeps the first loss's deadline:
// the window counts from when the hub went away, not from the latest flap.
func TestAwaitHubKeepsTheFirstLossAcrossAFlap(t *testing.T) {
	h := &fakeHubHost{}
	h.gate.SetWindow(250 * time.Millisecond)
	h.down(time.Now())
	h.down(time.Now().Add(time.Hour)) // still down: not a new loss
	start := time.Now()
	if ep, ok := h.await(t.Context()); ok || ep != "" {
		t.Fatalf("got %q (%v), want empty once the window is over", ep, ok)
	}
	if took := time.Since(start); took < 200*time.Millisecond || took > 2*time.Second {
		t.Fatalf("waited %s, want about the 250 ms window", took)
	}
}

func TestAwaitHubEndsWithItsContext(t *testing.T) {
	h := &fakeHubHost{}
	h.down(time.Now())
	ctx, cancel := context.WithCancel(t.Context())
	got := h.awaitAsync(ctx)
	cancel()
	select {
	case ep := <-got:
		if ep != "" {
			t.Fatalf("got %q after the caller gave up", ep)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("still waiting after the caller gave up")
	}
}

func TestMCPOpIDKeepsTheCallersOrMakesOne(t *testing.T) {
	if got := MCPOpID(" call-1 "); got != "call-1" {
		t.Fatalf("caller's id: %q", got)
	}
	a, b := MCPOpID(""), MCPOpID("")
	if len(a) != 36 || a == b {
		t.Fatalf("made ids %q, %q: want two different UUIDs", a, b)
	}
}

func TestHubGateWaitStateBackwardClockStep(t *testing.T) {
	lost := time.Unix(1_700_000_000, 0).UTC()
	var g HubGate
	g.SetWindow(5 * time.Second)
	g.Down(lost)

	back, left := g.WaitState(lost.Add(-time.Hour))
	if back == nil {
		t.Fatal("expected non-nil wait channel while hub is down")
	}
	if left > 0 {
		t.Fatalf("WaitState on backward clock step = %v, want <= 0", left)
	}

	// Verify AwaitHub fails fast instead of waiting across the backward clock offset.
	start := time.Now()
	ep, ok := AwaitHub(t.Context(), func() (string, bool, <-chan struct{}, time.Duration) {
		ch, rem := g.WaitState(lost.Add(-time.Hour))
		return "", false, ch, rem
	}, func() (string, bool) {
		return "", false
	})
	if ok || ep != "" || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("AwaitHub on backward clock = (%q, %v) after %s, want immediate failure", ep, ok, time.Since(start))
	}
}

func TestHubGateAndAwaitHubNilGuards(t *testing.T) {
	var nilGate *HubGate
	nilGate.SetWindow(time.Second)
	nilGate.Down(time.Now())
	if ch, left := nilGate.WaitState(time.Now()); ch != nil || left != 0 {
		t.Fatalf("nil HubGate.WaitState = (%v, %v), want (nil, 0)", ch, left)
	}
	nilGate.Up()

	if ep, ok := AwaitHub[string](t.Context(), nil, nil); ok || ep != "" {
		t.Fatalf("AwaitHub(nil probe) = (%q, %v), want empty/false", ep, ok)
	}
	ch := make(chan struct{})
	if ep, ok := AwaitHub[string](nil, func() (string, bool, <-chan struct{}, time.Duration) {
		return "", false, ch, 10 * time.Millisecond
	}, nil); ok || ep != "" {
		t.Fatalf("AwaitHub(nil ctx, nil current) = (%q, %v), want empty/false", ep, ok)
	}
}
