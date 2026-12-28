package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type spyHubNotifier struct {
	mu    sync.Mutex
	pages []string
}

func (s *spyHubNotifier) Invalidate(page string) error {
	s.mu.Lock()
	s.pages = append(s.pages, page)
	s.mu.Unlock()
	return nil
}

func (s *spyHubNotifier) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pages)
}

func TestMemosActionsDetachedFromLeaderCancel(t *testing.T) {
	for _, tc := range []struct {
		name            string
		action          string
		raw             string
		cancelOnGet     bool
		wantText        string
		wantWriteMethod string
	}{
		{
			name:            "create_cancel_mid_write",
			action:          "memos_create",
			raw:             `{"content":"hello detached"}`,
			wantText:        "Created private Memos note memos/42",
			wantWriteMethod: http.MethodPost,
		},
		{
			name:            "update_cancel_mid_preflight",
			action:          "memos_update",
			raw:             `{"memo_id":"42","content":"updated text"}`,
			cancelOnGet:     true,
			wantText:        "Updated Memos note 42",
			wantWriteMethod: http.MethodPatch,
		},
		{
			name:            "update_cancel_mid_write",
			action:          "memos_update",
			raw:             `{"memo_id":"42","content":"updated text"}`,
			wantText:        "Updated Memos note 42",
			wantWriteMethod: http.MethodPatch,
		},
		{
			name:            "toggle_pin_cancel_mid_write",
			action:          "memos_toggle_pin",
			raw:             `{"memo_id":"42","pinned":true}`,
			wantText:        "Set pinned=true for Memos note 42",
			wantWriteMethod: http.MethodPatch,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			var startOnce sync.Once
			var writeCount atomic.Int32
			var serverSawCancel atomic.Bool

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					if tc.cancelOnGet {
						startOnce.Do(func() { close(started) })
						select {
						case <-release:
						case <-r.Context().Done():
							serverSawCancel.Store(true)
							return
						}
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"name":"memos/42","creator":"users/alice","content":"old","visibility":"PRIVATE"}`))
					return
				}
				if r.Method != tc.wantWriteMethod {
					http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
					return
				}
				writeCount.Add(1)
				if !tc.cancelOnGet {
					startOnce.Do(func() { close(started) })
					select {
					case <-release:
					case <-r.Context().Done():
						serverSawCancel.Store(true)
						return
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"name":"memos/42","creator":"users/alice","content":"updated","visibility":"PRIVATE"}`))
			}))
			defer srv.Close()
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()

			store, err := openWriteStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			hub := &spyHubNotifier{}
			a := &app{
				client:   newClient(srv.URL+"/api/v1", "memos-token"),
				username: "alice",
				creator:  "users/alice",
				hub:      hub,
				receipts: store,
				gen:      1,
			}

			reqID := "req-" + tc.name
			leaderCtx, leaderCancel := context.WithCancel(context.Background())
			defer leaderCancel()

			type res struct {
				text string
				err  error
			}
			leaderCh := make(chan res, 1)
			go func() {
				txt, err := a.doActionText(leaderCtx, reqID, tc.action, json.RawMessage(tc.raw))
				leaderCh <- res{text: txt, err: err}
			}()
			<-started

			waiterCh := make(chan res, 1)
			go func() {
				txt, err := a.doActionText(context.Background(), reqID, tc.action, json.RawMessage(tc.raw))
				waiterCh <- res{text: txt, err: err}
			}()

			// Wait briefly for waiter to enter commit (coalescing on s.inflight[reqID]).
			// Even if waiter arrives after cancel, it still coalesces on the in-flight write.
			runtime.Gosched()

			leaderCancel()

			select {
			case lr := <-leaderCh:
				if !errors.Is(lr.err, context.Canceled) {
					t.Fatalf("canceled leader err = %v, want context.Canceled", lr.err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("canceled leader stayed blocked behind in-flight Memos write")
			}

			close(release)

			wr := <-waiterCh
			if wr.err != nil {
				t.Fatalf("live waiter failed after leader cancel: %v", wr.err)
			}
			if wr.text != tc.wantText {
				t.Fatalf("waiter text = %q, want %q", wr.text, tc.wantText)
			}
			if serverSawCancel.Load() {
				t.Fatal("Memos HTTP request was canceled by leader cancellation")
			}
			if got := writeCount.Load(); got != 1 {
				t.Fatalf("Memos write HTTP count = %d, want 1", got)
			}
			if got := hub.count(); got != 1 {
				t.Fatalf("hub.Invalidate count = %d, want 1", got)
			}

			// Replay must return the persisted done receipt without re-issuing write.
			replay, err := a.doActionText(context.Background(), reqID, tc.action, json.RawMessage(tc.raw))
			if err != nil || replay != tc.wantText {
				t.Fatalf("replay = (%q, %v), want (%q, nil)", replay, err, tc.wantText)
			}
			if got := writeCount.Load(); got != 1 {
				t.Fatalf("replay re-executed write: count = %d", got)
			}
		})
	}
}

func TestMemosDetachedWriteStoreProperty(t *testing.T) {
	const (
		outcomeOK = iota
		outcomePreflightErr
		outcomeFnErr
	)

	rapid.Check(t, func(rt *rapid.T) {
		cancelLeader := rapid.Bool().Draw(rt, "cancel_leader")
		numWaiters := rapid.IntRange(1, 3).Draw(rt, "num_waiters")
		withPreflight := rapid.Bool().Draw(rt, "with_preflight")
		outcome := rapid.IntRange(outcomeOK, outcomeFnErr).Draw(rt, "outcome")
		if outcome == outcomePreflightErr && !withPreflight {
			withPreflight = true
		}

		cancelWaiter := make([]bool, numWaiters)
		for i := range numWaiters {
			cancelWaiter[i] = rapid.Bool().Draw(rt, fmt.Sprintf("cancel_waiter_%d", i))
		}

		store := newWriteStore("")
		started := make(chan struct{})
		release := make(chan struct{})
		var startOnce sync.Once
		var fnExecs atomic.Int32
		preflightErr := errors.New("owner mismatch")

		var preflight func() error
		if withPreflight {
			preflight = func() error {
				if outcome == outcomePreflightErr {
					startOnce.Do(func() { close(started) })
					<-release
					return preflightErr
				}
				return nil
			}
		}

		leaderCtx, leaderCancel := context.WithCancel(context.Background())
		defer leaderCancel()

		type res struct {
			text     string
			replayed bool
			err      error
		}
		leaderCh := make(chan res, 1)
		go func() {
			text, rep, err := store.commit(leaderCtx, "req-prop", "key-prop", preflight, func() (string, error) {
				fnExecs.Add(1)
				startOnce.Do(func() { close(started) })
				<-release
				if outcome == outcomeFnErr {
					return "", errors.New("upstream 502")
				}
				return "Created private Memos note memos/9", nil
			})
			leaderCh <- res{text: text, replayed: rep, err: err}
		}()
		<-started

		waiterChs := make([]chan res, numWaiters)
		waiterCancels := make([]context.CancelFunc, numWaiters)
		for i := range numWaiters {
			wctx, wcancel := context.WithCancel(context.Background())
			waiterCancels[i] = wcancel
			waiterChs[i] = make(chan res, 1)
			go func(idx int, ctx context.Context) {
				text, rep, err := store.commit(ctx, "req-prop", "key-prop", preflight, func() (string, error) {
					fnExecs.Add(1)
					return "duplicate", nil
				})
				waiterChs[idx] <- res{text: text, replayed: rep, err: err}
			}(i, wctx)
		}

		if cancelLeader {
			leaderCancel()
			select {
			case lr := <-leaderCh:
				if !errors.Is(lr.err, context.Canceled) {
					close(release)
					rt.Fatalf("canceled leader err = %v, want context.Canceled", lr.err)
				}
			case <-time.After(time.Second):
				close(release)
				rt.Fatal("canceled leader stayed blocked before release")
			}
		}

		for i := range numWaiters {
			if cancelWaiter[i] {
				waiterCancels[i]()
				select {
				case wr := <-waiterChs[i]:
					if !errors.Is(wr.err, context.Canceled) {
						close(release)
						rt.Fatalf("canceled waiter %d err = %v, want context.Canceled", i, wr.err)
					}
				case <-time.After(time.Second):
					close(release)
					rt.Fatalf("canceled waiter %d stayed blocked", i)
				}
			}
		}

		close(release)

		checkOutcome := func(who string, r res, wantReplayed bool) {
			switch outcome {
			case outcomeOK:
				if r.err != nil || r.text != "Created private Memos note memos/9" || r.replayed != wantReplayed {
					rt.Fatalf("%s ok mismatch: %+v (want replayed=%v)", who, r, wantReplayed)
				}
			case outcomePreflightErr:
				if !errors.Is(r.err, preflightErr) {
					rt.Fatalf("%s preflight err = %v, want %v", who, r.err, preflightErr)
				}
			case outcomeFnErr:
				if r.err == nil || errors.Is(r.err, context.Canceled) {
					rt.Fatalf("%s fn err = %v", who, r.err)
				}
			}
		}

		if !cancelLeader {
			checkOutcome("live leader", <-leaderCh, false)
		}
		for i := range numWaiters {
			if !cancelWaiter[i] {
				checkOutcome(fmt.Sprintf("live waiter %d", i), <-waiterChs[i], true)
			}
			waiterCancels[i]()
		}

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			store.mu.Lock()
			_, active := store.inflight["req-prop"]
			store.mu.Unlock()
			if !active {
				break
			}
			runtime.Gosched()
		}

		wantExecs := int32(1)
		if outcome == outcomePreflightErr {
			wantExecs = 0
		}
		if got := fnExecs.Load(); got != wantExecs {
			rt.Fatalf("fnExecs = %d, want %d", got, wantExecs)
		}

		switch outcome {
		case outcomeOK:
			txt, rep, err := store.commit(context.Background(), "req-prop", "key-prop", nil, func() (string, error) {
				fnExecs.Add(1)
				return "rerun", nil
			})
			if err != nil || !rep || txt != "Created private Memos note memos/9" || fnExecs.Load() != 1 {
				rt.Fatalf("ok replay mismatch: txt=%q rep=%v err=%v execs=%d", txt, rep, err, fnExecs.Load())
			}
		case outcomePreflightErr:
			txt, rep, err := store.commit(context.Background(), "req-prop", "key-prop", nil, func() (string, error) {
				fnExecs.Add(1)
				return "retried-ok", nil
			})
			if err != nil || rep || txt != "retried-ok" || fnExecs.Load() != 1 {
				rt.Fatalf("retry after preflight err mismatch: txt=%q rep=%v err=%v execs=%d", txt, rep, err, fnExecs.Load())
			}
		case outcomeFnErr:
			if _, _, err := store.commit(context.Background(), "req-prop", "key-prop", nil, func() (string, error) {
				fnExecs.Add(1)
				return "rerun", nil
			}); err == nil || fnExecs.Load() != 1 {
				rt.Fatalf("fnErr replay allowed rerun: err=%v execs=%d", err, fnExecs.Load())
			}
		}
	})
}
