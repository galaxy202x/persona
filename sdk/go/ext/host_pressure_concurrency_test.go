package ext

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// A canceled HostPressure call returns L0 with context.Canceled; a late reply
// for that call is ignored and a following call succeeds normally.
func TestHubHostPressureCancellationAndLateReply(t *testing.T) {
	h, hub := startWithHub(t, Program{ID: "example", Version: "1.0.0"})
	type result struct {
		p   Pressure
		err error
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan result, 1)
	go func() {
		p, err := hub.HostPressure(ctx)
		first <- result{p, err}
	}()
	f := h.next()
	if f.Method != MethodHostPressure || string(f.Params) != "{}" {
		t.Fatalf("HostPressure request = %+v", f)
	}
	cancel()
	got := awaitTestValue(t, first, "canceled HostPressure")
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("canceled HostPressure err = %v, want context.Canceled", got.err)
	}
	if got.p.Tier != PressureL0 || got.p.Reasons == nil || len(got.p.Reasons) != 0 {
		t.Fatalf("canceled HostPressure pressure = %+v", got.p)
	}

	h.send(`{"id":"` + f.ID + `","result":{"tier":"L2","reasons":["load"],"retry_after_ms":9000}}`)
	second := make(chan result, 1)
	go func() {
		p, err := hub.HostPressure(context.Background())
		second <- result{p, err}
	}()
	f2 := h.next()
	if f2.Method != MethodHostPressure {
		t.Fatalf("second HostPressure request = %+v", f2)
	}
	h.send(`{"id":"` + f2.ID + `","result":{"tier":"L1","reasons":["io_psi"],"retry_after_ms":2000}}`)
	got2 := awaitTestValue(t, second, "second HostPressure")
	if got2.err != nil || got2.p.Tier != PressureL1 || got2.p.RetryAfterMS != 2000 ||
		len(got2.p.Reasons) != 1 || got2.p.Reasons[0] != "io_psi" {
		t.Fatalf("second HostPressure = %+v, %v", got2.p, got2.err)
	}
}

// Concurrent HostPressure calls share one hub without mixing results.
func TestHubHostPressureConcurrentCalls(t *testing.T) {
	calls := 0
	h := scriptedHub(t, func(method string, _ json.RawMessage) (any, *Error) {
		if method != MethodHostPressure {
			return nil, &Error{Code: wire.ErrorCodeUnknownMethod, Message: "unexpected " + method}
		}
		calls++
		if calls%2 == 0 {
			return json.RawMessage(`{"tier":"L2","reasons":["load"],"retry_after_ms":9000}`), nil
		}
		return json.RawMessage(`{"tier":"L1","reasons":["io_psi"],"retry_after_ms":2000}`), nil
	})
	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	var mu sync.Mutex
	l1, l2 := 0, 0
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := h.HostPressure(context.Background())
			if err != nil {
				errs <- err
				return
			}
			mu.Lock()
			defer mu.Unlock()
			switch p.Tier {
			case PressureL1:
				l1++
				if p.RetryAfterMS != 2000 || len(p.Reasons) != 1 || p.Reasons[0] != "io_psi" {
					errs <- errors.New("L1 result fields do not match reply")
				}
			case PressureL2:
				l2++
				if p.RetryAfterMS != 9000 || len(p.Reasons) != 1 || p.Reasons[0] != "load" {
					errs <- errors.New("L2 result fields do not match reply")
				}
			default:
				errs <- errors.New("unexpected tier " + string(p.Tier))
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if l1 == 0 || l2 == 0 {
		t.Fatalf("expected both tiers, got L1=%d L2=%d", l1, l2)
	}
}
