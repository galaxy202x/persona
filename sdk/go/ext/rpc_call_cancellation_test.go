package ext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

// Canceling some concurrent Hub.Call contexts returns context.Canceled only to
// those callers; sibling calls still complete in any reply order, late replies
// for canceled ids are ignored, and the pending table is empty afterwards.
func TestHubCallCancellationIsolationAndCleanup(t *testing.T) {
	h, hub := startWithHub(t, Program{ID: "example", Version: "1.0.0"})

	type outcome struct {
		out struct {
			N int `json:"n"`
		}
		err error
	}
	results := map[int]chan outcome{}
	ctxs := map[int]context.Context{}
	cancels := map[int]context.CancelFunc{}
	for i := range 4 {
		ctx, cancel := context.WithCancel(context.Background())
		cancels[i] = cancel
		ctxs[i] = ctx
		results[i] = make(chan outcome, 1)
	}
	defer func() {
		for _, cancel := range cancels {
			cancel()
		}
	}()
	for i := range 4 {
		go func(i int) {
			var out struct {
				N int `json:"n"`
			}
			err := hub.Call(ctxs[i], "test.op", map[string]int{"n": i}, &out)
			results[i] <- outcome{out, err}
		}(i)
	}

	idToN := map[string]int{}
	nToID := map[int]string{}
	for range 4 {
		f := h.next()
		if f.Method != "test.op" {
			t.Fatalf("unexpected call frame %+v", f)
		}
		var params struct {
			N int `json:"n"`
		}
		if err := json.Unmarshal(f.Params, &params); err != nil {
			t.Fatalf("call params %s: %v", f.Params, err)
		}
		idToN[f.ID] = params.N
		nToID[params.N] = f.ID
	}
	if len(idToN) != 4 {
		t.Fatalf("request ids collided: %v", idToN)
	}

	cancels[0]()
	cancels[2]()
	for _, n := range []int{0, 2} {
		got := awaitTestValue(t, results[n], fmt.Sprintf("canceled call %d", n))
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("call %d err = %v, want context.Canceled", n, got.err)
		}
		if got.out.N != 0 {
			t.Fatalf("canceled call %d decoded %+v", n, got.out)
		}
	}

	// Answer the siblings in reverse request order.
	h.send(fmt.Sprintf(`{"id":"%s","result":{"n":3}}`, nToID[3]))
	got3 := awaitTestValue(t, results[3], "sibling call 3")
	if got3.err != nil || got3.out.N != 3 {
		t.Fatalf("call 3 = %+v, %v", got3.out, got3.err)
	}
	h.send(fmt.Sprintf(`{"id":"%s","result":{"n":1}}`, nToID[1]))
	got1 := awaitTestValue(t, results[1], "sibling call 1")
	if got1.err != nil || got1.out.N != 1 {
		t.Fatalf("call 1 = %+v, %v", got1.out, got1.err)
	}

	// Late replies for canceled calls must be dropped without affecting new calls.
	h.send(
		fmt.Sprintf(`{"id":"%s","result":{"n":90}}`, nToID[0]),
		fmt.Sprintf(`{"id":"%s","result":{"n":92}}`, nToID[2]),
	)
	probe := make(chan outcome, 1)
	go func() {
		var out struct {
			N int `json:"n"`
		}
		err := hub.Call(context.Background(), "test.probe", nil, &out)
		probe <- outcome{out, err}
	}()
	f := h.next()
	if f.Method != "test.probe" {
		t.Fatalf("probe frame = %+v", f)
	}
	h.send(fmt.Sprintf(`{"id":"%s","result":{"n":5}}`, f.ID))
	gotProbe := awaitTestValue(t, probe, "probe call after late replies")
	if gotProbe.err != nil || gotProbe.out.N != 5 {
		t.Fatalf("probe = %+v, %v", gotProbe.out, gotProbe.err)
	}

	hub.p.mu.Lock()
	pending := len(hub.p.pending)
	hub.p.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending calls left after completion and cancellation: %d", pending)
	}
}

// rpc.cancel cancels the incoming handler context, which propagates into a nested
// Hub.Call made by that handler and releases the pending entry.
func TestCancelPropagatesToNestedHubCall(t *testing.T) {
	var hub *Hub
	nestedErr := make(chan error, 1)
	h := startRaw(t, Program{
		ID: "example", Version: "1.0.0",
		Init: func(_ context.Context, _ *Init, hb *Hub) (map[string]any, error) {
			hub = hb
			return nil, nil
		},
		Namespaces: map[string]Handler{
			"demo": func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
				var out map[string]any
				err := hub.Call(ctx, "nested.op", struct{}{}, &out)
				nestedErr <- err
				return nil, err
			},
		},
	})
	h.send(initLine)
	if f := h.answers(1)["i"]; f.Error != nil {
		t.Fatalf("initialize: %+v", f.Error)
	}
	h.send(`{"id":"demo-1","method":"demo.read"}`)
	request := h.next()
	if request.Method != "nested.op" || request.ID == "" {
		t.Fatalf("nested call frame = %+v", request)
	}
	h.send(`{"event":"rpc.cancel","params":{"id":"demo-1"}}`)
	if err := awaitTestValue(t, nestedErr, "nested call cancellation"); !errors.Is(err, context.Canceled) {
		t.Fatalf("nested Hub.Call err = %v, want context.Canceled", err)
	}
	reply := h.next()
	if reply.ID != "demo-1" || reply.Error == nil {
		t.Fatalf("canceled handler reply = %+v, want error reply", reply)
	}

	hub.p.mu.Lock()
	pending := len(hub.p.pending)
	hub.p.mu.Unlock()
	if pending != 0 {
		t.Fatalf("nested call pending entry leaked: %d", pending)
	}
}
