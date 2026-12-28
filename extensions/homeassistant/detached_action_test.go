package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"pgregory.net/rapid"
)

func TestActionsLeaderCancelPreservesCoalescedWaiterAndReceipt(t *testing.T) {
	f := newFakeHA(t)
	a := newTestApp(t, f, Config{})

	var posts atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	f.more = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/api/services/light/toggle" {
			return false
		}
		if posts.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return true
			}
		}
		fmt.Fprint(w, `[]`)
		return true
	}

	raw, err := json.Marshal(map[string]any{
		"contribution": id,
		"name":         callAction,
		"args":         map[string]any{"entity_id": "light.living", "service": "toggle"},
		"request_id":   "req-leader-cancel",
	})
	if err != nil {
		t.Fatal(err)
	}

	type callRes struct {
		text string
		err  error
	}
	invoke := func(ctx context.Context) callRes {
		out, err := a.connector(ctx, "actions.do", raw)
		if err != nil {
			return callRes{err: err}
		}
		m, _ := out.(map[string]any)
		txt, _ := m["text"].(string)
		return callRes{text: txt}
	}

	leaderCtx, leaderCancel := context.WithCancel(context.Background())
	leaderCh := make(chan callRes, 1)
	go func() { leaderCh <- invoke(leaderCtx) }()
	<-started

	waiterCtx := &observedContext{Context: context.Background(), observed: make(chan struct{})}
	waiterCh := make(chan callRes, 1)
	go func() { waiterCh <- invoke(waiterCtx) }()
	<-waiterCtx.observed

	// Cancel the leader while the HA service call is in flight; the leader must return
	// context.Canceled promptly without aborting the shared HA call for the live waiter.
	leaderCancel()
	select {
	case lr := <-leaderCh:
		if !errors.Is(lr.err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", lr.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not unblock promptly after context cancel")
	}

	close(release)
	select {
	case wr := <-waiterCh:
		if wr.err != nil {
			t.Fatalf("coalesced live waiter failed after leader cancel: %v", wr.err)
		}
		if wr.text == "" {
			t.Fatal("coalesced live waiter received empty text")
		}
		// Retrying the same request_id must replay the recorded receipt without a second POST.
		retry := invoke(context.Background())
		if retry.err != nil || retry.text != wr.text {
			t.Fatalf("retry = %+v, want text %q", retry, wr.text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("coalesced waiter timed out")
	}
	if got := posts.Load(); got != 1 {
		t.Fatalf("HA service POST count = %d, want 1", got)
	}
}

func TestActionsPreCanceledDoesNotConsumePin(t *testing.T) {
	f := newFakeHA(t)
	a := newTestApp(t, f, Config{})
	if _, err := a.home(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	h, _, _ := a.client()
	h.mu.Lock()
	h.reg = &Registry{
		Entities: map[string]RegEntity{
			"light.living": {EntityID: "light.living"},
			"light.extra":  {EntityID: "light.extra"},
		},
		Devices:  map[string]RegDevice{},
		ByDevice: map[string][]string{},
	}
	h.regAt = time.Now()
	h.mu.Unlock()

	descRaw := json.RawMessage(`{"contribution":"homeassistant","name":"homeassistant_call","args":{"area":"客厅","domain":"light","service":"turn_off"}}`)
	if _, err := a.connector(context.Background(), "actions.describe", descRaw); err != nil {
		t.Fatalf("describe: %v", err)
	}

	// A pre-canceled actions.do must fail with context.Canceled without deleting the pin.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	doRaw := json.RawMessage(`{"contribution":"homeassistant","name":"homeassistant_call","request_id":"req-canceled-pin","args":{"area":"客厅","domain":"light","service":"turn_off"}}`)
	if _, err := a.connector(canceledCtx, "actions.do", doRaw); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled do err = %v, want context.Canceled", err)
	}

	// Mutate the area's entities before the real retry: the preserved pin must reject the stale card.
	h.mu.Lock()
	h.states = append(h.states, State{EntityID: "light.extra", State: "on"})
	for i := range h.areas {
		if h.areas[i].ID == "living" {
			h.areas[i].Entities = append(h.areas[i].Entities, "light.extra")
		}
	}
	h.mu.Unlock()

	_, err := a.connector(context.Background(), "actions.do", doRaw)
	var extErr *ext.Error
	if !errors.As(err, &extErr) || extErr.Code != "conflict" {
		t.Fatalf("retry after area mutation err = %v, want conflict (pin must survive pre-canceled call)", err)
	}
	if f.lastCall() != "" {
		t.Fatalf("service was called despite stale area pin: %s", f.lastCall())
	}
}

func TestActionsPanicUnblocksWaitersAndClearsRunning(t *testing.T) {
	a := newApp(t.Logf)
	started := make(chan struct{})
	release := make(chan struct{})
	panicking := actionWriteFunc(func(context.Context, *app) (string, error) {
		close(started)
		<-release
		panic("boom")
	})

	leaderCh := make(chan error, 1)
	go func() {
		_, err := a.do(context.Background(), "req-panic", panicking)
		leaderCh <- err
	}()
	<-started

	waiterCtx := &observedContext{Context: context.Background(), observed: make(chan struct{})}
	waiterCh := make(chan error, 1)
	go func() {
		_, err := a.do(waiterCtx, "req-panic", panicking)
		waiterCh <- err
	}()
	<-waiterCtx.observed
	close(release)

	for name, ch := range map[string]chan error{"leader": leaderCh, "waiter": waiterCh} {
		select {
		case err := <-ch:
			if err == nil || !strings.Contains(err.Error(), "panicked") {
				t.Fatalf("%s err = %v, want panic error", name, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s deadlocked after write panic", name)
		}
	}

	a.doneMu.Lock()
	_, stillRunning := a.running["req-panic"]
	_, cached := a.done["req-panic"]
	a.doneMu.Unlock()
	if stillRunning {
		t.Fatal("req-panic remained wedged in a.running after panic")
	}
	if cached {
		t.Fatal("panicked write must not be cached in a.done")
	}

	// A subsequent attempt with the same request_id must now execute normally.
	out, err := a.do(context.Background(), "req-panic", actionWriteFunc(func(context.Context, *app) (string, error) {
		return "recovered-ok", nil
	}))
	if err != nil || out.(map[string]any)["text"] != "recovered-ok" {
		t.Fatalf("retry after panic = %v, %v", out, err)
	}
}

func TestDoWithPrepDetachedExecutionProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		a := newApp(func(string, ...any) {})
		nReq := rapid.IntRange(1, 5).Draw(rt, "nReq")

		for i := range nReq {
			rid := fmt.Sprintf("prop-%d", i)
			cancelLeader := rapid.Bool().Draw(rt, fmt.Sprintf("cancelLeader_%d", i))
			nWaiters := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("nWaiters_%d", i))
			outcome := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("outcome_%d", i)) // 0=ok, 1=err, 2=panic

			var runs atomic.Int32
			started := make(chan struct{})
			release := make(chan struct{})
			w := actionWriteFunc(func(ctx context.Context, _ *app) (string, error) {
				if runs.Add(1) == 1 {
					close(started)
					<-release
				}
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				switch outcome {
				case 0:
					return "ok-" + rid, nil
				case 1:
					return "", errors.New("upstream-fail")
				default:
					panic("prop-panic")
				}
			})

			leaderCtx, leaderCancel := context.WithCancel(context.Background())
			defer leaderCancel()
			leaderDone := make(chan error, 1)
			go func() {
				_, err := a.do(leaderCtx, rid, w)
				leaderDone <- err
			}()
			<-started

			var wg sync.WaitGroup
			waiterErrs := make([]error, nWaiters)
			waiterTexts := make([]string, nWaiters)
			for j := range nWaiters {
				obs := &observedContext{Context: context.Background(), observed: make(chan struct{})}
				wg.Add(1)
				go func(idx int, c *observedContext) {
					defer wg.Done()
					out, err := a.do(c, rid, w)
					waiterErrs[idx] = err
					if err == nil {
						waiterTexts[idx] = out.(map[string]any)["text"].(string)
					}
				}(j, obs)
				<-obs.observed
			}

			if cancelLeader {
				leaderCancel()
				if err := <-leaderDone; !errors.Is(err, context.Canceled) {
					rt.Fatalf("canceled leader err = %v, want context.Canceled", err)
				}
			}

			close(release)
			wg.Wait()
			if !cancelLeader {
				<-leaderDone
				leaderCancel()
			}

			if got := runs.Load(); got != 1 {
				rt.Fatalf("request %s executed %d times, want 1", rid, got)
			}
			for j := range nWaiters {
				switch outcome {
				case 0:
					if waiterErrs[j] != nil || waiterTexts[j] != "ok-"+rid {
						rt.Fatalf("waiter %d got (%q, %v), want (%q, nil)", j, waiterTexts[j], waiterErrs[j], "ok-"+rid)
					}
				case 1:
					if waiterErrs[j] == nil || !strings.Contains(waiterErrs[j].Error(), "upstream-fail") {
						rt.Fatalf("waiter %d err = %v, want upstream-fail", j, waiterErrs[j])
					}
				case 2:
					if waiterErrs[j] == nil || !strings.Contains(waiterErrs[j].Error(), "panicked") {
						rt.Fatalf("waiter %d err = %v, want panic err", j, waiterErrs[j])
					}
				}
			}

			a.doneMu.Lock()
			_, running := a.running[rid]
			_, cached := a.done[rid]
			a.doneMu.Unlock()
			if running {
				rt.Fatalf("request %s left running", rid)
			}
			if (outcome == 0) != cached {
				rt.Fatalf("request %s cached=%v, want %v", rid, cached, outcome == 0)
			}
		}
	})
}
