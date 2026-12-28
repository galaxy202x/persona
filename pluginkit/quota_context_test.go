package pluginkit

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

// TestQuotaQuerySendPreCanceledContext fails fast with context.Canceled before
// any hub frame is written, and the error is not turned into a coded hub
// error.
func TestQuotaQuerySendPreCanceledContext(t *testing.T) {
	var hub *Hub
	h := startRPCHarness(t, Plugin{
		ID:   "quota-precancel",
		Init: func(_ InitParams, hb *Hub) error { hub = hb; return nil },
	}, func(method string, _ json.RawMessage) (any, *Error) {
		if method != "quota.http" {
			return nil, &Error{Code: CodeUnknownMethod, Message: method}
		}
		return Response{Status: 200, Body: `{}`}, nil
	})
	if resp := h.call("initialize", map[string]any{"protocol": Protocol}); resp.Error != nil {
		t.Fatalf("initialize: %+v", resp.Error)
	}
	if hub == nil {
		t.Fatal("Init did not receive hub")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := QuotaQuery{QueryID: "q-pre"}.Send(ctx, hub, "GET", "/status", nil, "")
	if err == nil {
		t.Fatal("Send with already-canceled context succeeded")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	var coded *Error
	if errors.As(err, &coded) {
		t.Fatalf("context cancellation must not become a coded hub error: %+v", coded)
	}
}

// TestQuotaQuerySendInFlightCancel unblocks a pending hub call through context
// cancellation, then proves the same hub session still serves a fresh call.
func TestQuotaQuerySendInFlightCancel(t *testing.T) {
	var hub *Hub
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	// Always unblock the host handler, even if an earlier Fatal returns first.
	t.Cleanup(releaseFn)

	h := startRPCHarness(t, Plugin{
		ID:   "quota-inflight",
		Init: func(_ InitParams, hb *Hub) error { hub = hb; return nil },
	}, func(method string, params json.RawMessage) (any, *Error) {
		if method != "quota.http" {
			return nil, &Error{Code: CodeUnknownMethod, Message: method}
		}
		var p struct {
			QueryID string `json:"query_id"`
		}
		_ = json.Unmarshal(params, &p)
		if p.QueryID == "block" {
			entered <- struct{}{}
			<-release
		}
		return Response{Status: 200, Body: `{"ok":true}`}, nil
	})
	if resp := h.call("initialize", map[string]any{"protocol": Protocol}); resp.Error != nil {
		t.Fatalf("initialize: %+v", resp.Error)
	}
	if hub == nil {
		t.Fatal("Init did not receive hub")
	}

	ctx, cancel := context.WithCancel(context.Background())
	resultCh := make(chan error, 1)
	go func() {
		var out Response
		resultCh <- hub.Call(ctx, "quota.http", map[string]any{"query_id": "block"}, &out)
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the blocking hub call never reached the host handler")
	}

	// The host call is genuinely in flight; cancelling must unwind it.
	cancel()
	select {
	case err := <-resultCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("in-flight call err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending hub call did not return after context cancellation")
	}
	releaseFn()

	// The canceled request must not wedge the shared hub/session.
	var fresh Response
	if err := hub.Call(context.Background(), "quota.http", map[string]any{"query_id": "fresh"}, &fresh); err != nil {
		t.Fatalf("hub unusable after cancellation: %v", err)
	}
	if fresh.Status != 200 {
		t.Fatalf("fresh call status = %d, want 200", fresh.Status)
	}
}
