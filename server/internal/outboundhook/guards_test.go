package outboundhook_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/outboundhook"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
)

func TestNilDispatcherSafe(t *testing.T) {
	var d *outboundhook.Dispatcher
	d.Register(healthyProvider("a", nil))
	if got := d.Providers(); len(got) != 0 {
		t.Fatalf("nil Dispatcher.Providers() = %v, want empty", got)
	}
	if got := d.Prepare(context.Background(), sampleRequest()); len(got) != 0 {
		t.Fatalf("nil Dispatcher.Prepare() = %v, want empty", got)
	}
	if got := d.PrepareWithTimeout(context.Background(), sampleRequest(), time.Second); len(got) != 0 {
		t.Fatalf("nil Dispatcher.PrepareWithTimeout() = %v, want empty", got)
	}
	if got := d.PrepareShadow(context.Background(), sampleRequest()); len(got) != 0 {
		t.Fatalf("nil Dispatcher.PrepareShadow() = %v, want empty", got)
	}
	d.Observe(context.Background(), outboundhookwire.ObserveEvent{Kind: outboundhookwire.ObserveSent})
}

func TestZeroValueDispatcherSafe(t *testing.T) {
	var d outboundhook.Dispatcher
	obsDone := make(chan struct{}, 1)
	d.Register(&panicProvider{id: "panicker"})
	d.Register(&scriptedProvider{
		id: "err",
		prepareFn: func(context.Context, outboundhookwire.PrepareRequest) (outboundhookwire.PrepareResult, error) {
			return outboundhookwire.PrepareResult{}, errors.New("boom")
		},
		observeFn: func(context.Context, outboundhookwire.ObserveEvent) error {
			return errors.New("obs boom")
		},
	})
	d.Register(&scriptedProvider{
		id: "good",
		prepareFn: func(ctx context.Context, _ outboundhookwire.PrepareRequest) (outboundhookwire.PrepareResult, error) {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) < 100*time.Millisecond {
				return outboundhookwire.PrepareResult{}, errors.New("missing default budget")
			}
			return outboundhookwire.PrepareResult{Text: "ok"}, nil
		},
		observeSeen: obsDone,
	})

	if got := d.Prepare(context.Background(), sampleRequest()); len(got) != 1 || got[0].Text != "ok" {
		t.Fatalf("zero-value Prepare = %+v, want [ok]", got)
	}
	if got := d.PrepareShadow(context.Background(), sampleRequest()); len(got) != 1 || got[0].Text != "ok" {
		t.Fatalf("zero-value PrepareShadow = %+v, want [ok]", got)
	}
	if got := d.PrepareWithTimeout(context.Background(), sampleRequest(), 0); len(got) != 1 || got[0].Text != "ok" {
		t.Fatalf("zero-value PrepareWithTimeout(0) = %+v, want [ok]", got)
	}
	d.Observe(context.Background(), outboundhookwire.ObserveEvent{Kind: outboundhookwire.ObserveSent})
	select {
	case <-obsDone:
	case <-time.After(2 * time.Second):
		t.Fatal("zero-value Observe did not deliver to healthy provider")
	}
}

func TestNonPositiveTimeoutOptionsFallbackToDefaults(t *testing.T) {
	obsBudgetOK := make(chan bool, 1)
	d, _ := newDispatcher(t,
		outboundhook.WithEnforceTimeout(0),
		outboundhook.WithShadowTimeout(-time.Second),
		outboundhook.WithObserveTimeout(0),
	)
	d.Register(&scriptedProvider{
		id: "check-budget",
		prepareFn: func(ctx context.Context, _ outboundhookwire.PrepareRequest) (outboundhookwire.PrepareResult, error) {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) < 100*time.Millisecond {
				return outboundhookwire.PrepareResult{}, errors.New("expired budget")
			}
			return outboundhookwire.PrepareResult{Text: "budget-ok"}, nil
		},
		observeFn: func(ctx context.Context, _ outboundhookwire.ObserveEvent) error {
			deadline, ok := ctx.Deadline()
			obsBudgetOK <- ok && time.Until(deadline) >= 100*time.Millisecond
			return nil
		},
	})

	if got := d.Prepare(context.Background(), sampleRequest()); len(got) != 1 || got[0].Text != "budget-ok" {
		t.Fatalf("Prepare with WithEnforceTimeout(0) = %+v, want [budget-ok]", got)
	}
	if got := d.PrepareShadow(context.Background(), sampleRequest()); len(got) != 1 || got[0].Text != "budget-ok" {
		t.Fatalf("PrepareShadow with WithShadowTimeout(-1s) = %+v, want [budget-ok]", got)
	}
	if got := d.PrepareWithTimeout(context.Background(), sampleRequest(), -time.Second); len(got) != 1 || got[0].Text != "budget-ok" {
		t.Fatalf("PrepareWithTimeout(-1s) = %+v, want [budget-ok]", got)
	}
	d.Observe(context.Background(), outboundhookwire.ObserveEvent{Kind: outboundhookwire.ObserveSent})
	select {
	case ok := <-obsBudgetOK:
		if !ok {
			t.Fatal("Observe with WithObserveTimeout(0) used expired budget")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Observe with WithObserveTimeout(0) did not run")
	}
}
