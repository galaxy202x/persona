package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type preflightCancelHub struct {
	calls atomic.Int32
}

func (h *preflightCancelHub) Invalidate(string) error {
	h.calls.Add(1)
	return nil
}

func TestWriteStorePreflightLeaderCancelDoesNotPoisonLiveWaiter(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	joined := make(chan struct{}, 1)
	store.onWait = func(string) { joined <- struct{}{} }

	var preflightCalls atomic.Int32
	var mutateCalls atomic.Int32

	preflight := func(ctx context.Context) error {
		if preflightCalls.Add(1) == 1 {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	mutate := func(context.Context) (string, error) {
		mutateCalls.Add(1)
		return "created-once", nil
	}

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	leaderErr := make(chan error, 1)
	go func() {
		_, _, err := store.commit(leaderCtx, "req-pre-cancel", "k-same", "", preflight, mutate)
		leaderErr <- err
	}()
	<-entered

	type result struct {
		text     string
		executed bool
		err      error
	}
	waiterRes := make(chan result, 1)
	go func() {
		text, executed, err := store.commit(t.Context(), "req-pre-cancel", "k-same", "", preflight, mutate)
		waiterRes <- result{text: text, executed: executed, err: err}
	}()
	<-joined
	cancelLeader()

	select {
	case err := <-leaderErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not finish")
	}

	select {
	case res := <-waiterRes:
		if res.err != nil {
			t.Fatalf("live waiter poisoned by canceled leader preflight: %v", res.err)
		}
		if res.text != "created-once" || !res.executed {
			t.Fatalf("waiter got (%q, executed=%v), want (\"created-once\", true)", res.text, res.executed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not finish")
	}
	if got := mutateCalls.Load(); got != 1 {
		t.Fatalf("mutate calls = %d, want 1", got)
	}
}

func TestWriteStoreMultipleWaitersSurvivePreflightLeaderCancel(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	const waiters = 4
	entered := make(chan struct{})
	joined := make(chan struct{}, waiters)
	store.onWait = func(string) { joined <- struct{}{} }

	var preflightCalls atomic.Int32
	var mutateCalls atomic.Int32

	preflight := func(ctx context.Context) error {
		if preflightCalls.Add(1) == 1 {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	mutate := func(context.Context) (string, error) {
		mutateCalls.Add(1)
		return "shared-created", nil
	}

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	leaderErr := make(chan error, 1)
	go func() {
		_, _, err := store.commit(leaderCtx, "req-multi-cancel", "k-multi", "", preflight, mutate)
		leaderErr <- err
	}()
	<-entered

	var executedCount atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, waiters)
	for range waiters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			text, executed, err := store.commit(t.Context(), "req-multi-cancel", "k-multi", "", preflight, mutate)
			if err != nil {
				errs <- err
				return
			}
			if text != "shared-created" {
				errs <- errors.New("unexpected receipt text: " + text)
				return
			}
			if executed {
				executedCount.Add(1)
			}
		}()
	}
	for range waiters {
		<-joined
	}
	cancelLeader()
	wg.Wait()
	close(errs)

	if err := <-leaderErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}
	for err := range errs {
		t.Fatalf("waiter failed after leader preflight cancel: %v", err)
	}
	if got := mutateCalls.Load(); got != 1 {
		t.Fatalf("mutate calls = %d, want 1", got)
	}
	if got := executedCount.Load(); got != 1 {
		t.Fatalf("executed count = %d, want 1", got)
	}
}

func TestDoActionUpdatePageWaiterSurvivesLeaderPreflightCancel(t *testing.T) {
	var pageHits atomic.Int32
	var updateHits atomic.Int32
	firstPageEntered := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/pages/42":
			if pageHits.Add(1) == 1 {
				close(firstPageEntered)
				<-r.Context().Done()
				return
			}
			_ = json.NewEncoder(w).Encode(samplePage())
		case r.Method == http.MethodPut && r.URL.Path == "/api/pages/42":
			updateHits.Add(1)
			_ = json.NewEncoder(w).Encode(samplePage())
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hub := &preflightCancelHub{}
	a := &app{client: newClient(srv.URL, testTokenID, testTokenSecret), receipts: store, hub: hub}

	joined := make(chan struct{}, 1)
	store.onWait = func(string) { joined <- struct{}{} }

	raw := []byte(`{"page_id":42,"markdown":"# Updated\n\nFresh content."}`)
	ctx1, cancel1 := context.WithCancel(t.Context())
	res1 := make(chan error, 1)
	go func() {
		_, err := a.doAction(ctx1, "action-pre-cancel-1", "bookstack_update_page", raw)
		res1 <- err
	}()
	<-firstPageEntered

	type actionOut struct {
		text string
		err  error
	}
	res2 := make(chan actionOut, 1)
	go func() {
		out, err := a.doAction(t.Context(), "action-pre-cancel-1", "bookstack_update_page", raw)
		res2 <- actionOut{text: out.Text, err: err}
	}()
	<-joined
	cancel1()

	if err := <-res1; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}
	out2 := <-res2
	if out2.err != nil {
		t.Fatalf("live waiter doAction failed after leader preflight cancel: %v", out2.err)
	}
	if !strings.Contains(out2.text, "#42") {
		t.Fatalf("unexpected waiter text: %q", out2.text)
	}
	if got := updateHits.Load(); got != 1 {
		t.Fatalf("PUT /api/pages/42 hits = %d, want 1", got)
	}
	if got := hub.calls.Load(); got != 1 {
		t.Fatalf("hub invalidations = %d, want 1", got)
	}
}

func TestWriteStorePreflightCancellationRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			rt.Fatal(err)
		}

		canceledCount := rapid.IntRange(1, 4).Draw(rt, "canceled")
		liveCount := rapid.IntRange(1, 4).Draw(rt, "live")
		preflightReject := rapid.Bool().Draw(rt, "preflight_reject")

		var mutateCalls atomic.Int32
		var executedCount atomic.Int32
		total := canceledCount + liveCount
		reqID := fmt.Sprintf("rapid-bs-%d-%d", canceledCount, liveCount)

		type outcome struct {
			live     bool
			text     string
			executed bool
			err      error
		}
		outcomes := make([]outcome, total)

		firstEntered := make(chan struct{})
		var firstOnce sync.Once
		joined := make(chan struct{}, total*4)
		store.onWait = func(string) {
			select {
			case joined <- struct{}{}:
			default:
			}
		}

		var wg sync.WaitGroup
		ctxs := make([]context.Context, total)
		cancels := make([]context.CancelFunc, total)
		for i := range total {
			ctxs[i], cancels[i] = context.WithCancel(t.Context())
			defer cancels[i]()
		}

		runCaller := func(idx int, isLive bool) {
			defer wg.Done()
			preflight := func(ctx context.Context) error {
				if idx < canceledCount {
					firstOnce.Do(func() { close(firstEntered) })
					<-ctx.Done()
					return ctx.Err()
				}
				if preflightReject {
					return errors.New("business preflight rejected")
				}
				return nil
			}
			mutate := func(context.Context) (string, error) {
				mutateCalls.Add(1)
				return "done-" + reqID, nil
			}
			text, executed, err := store.commit(ctxs[idx], reqID, "k-"+reqID, "", preflight, mutate)
			if executed {
				executedCount.Add(1)
			}
			outcomes[idx] = outcome{live: isLive, text: text, executed: executed, err: err}
		}

		wg.Add(1)
		go runCaller(0, false)
		<-firstEntered

		for i := 1; i < total; i++ {
			wg.Add(1)
			go runCaller(i, i >= canceledCount)
		}
		for range total - 1 {
			<-joined
		}
		// Cancel non-leader waiters before canceling leader 0 so their contexts are
		// already canceled before leader 0 wakes the singleflight cohort.
		for i := canceledCount - 1; i >= 0; i-- {
			cancels[i]()
		}
		wg.Wait()

		for i, out := range outcomes {
			if !out.live {
				if !errors.Is(out.err, context.Canceled) {
					rt.Fatalf("canceled caller %d got err=%v, want context.Canceled", i, out.err)
				}
				continue
			}
			if preflightReject {
				if out.err == nil || errors.Is(out.err, context.Canceled) {
					rt.Fatalf("live caller %d under business rejection got err=%v", i, out.err)
				}
			} else {
				if out.err != nil || out.text != "done-"+reqID {
					rt.Fatalf("live caller %d got (%q, %v), want (%q, nil)", i, out.text, out.err, "done-"+reqID)
				}
			}
		}

		if preflightReject {
			if mutateCalls.Load() != 0 || executedCount.Load() != 0 {
				rt.Fatalf("rejected preflight mutated=%d executed=%d", mutateCalls.Load(), executedCount.Load())
			}
		} else {
			if mutateCalls.Load() != 1 || executedCount.Load() != 1 {
				rt.Fatalf("live success mutated=%d executed=%d, want 1 and 1", mutateCalls.Load(), executedCount.Load())
			}
		}
		if len(store.inflight) != 0 {
			rt.Fatalf("leaked inflight entries: %d", len(store.inflight))
		}
	})
}
