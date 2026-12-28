package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type spyHub struct {
	mu    sync.Mutex
	pages []string
}

func (s *spyHub) Invalidate(page string) error {
	s.mu.Lock()
	s.pages = append(s.pages, page)
	s.mu.Unlock()
	return nil
}

func (s *spyHub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pages)
}

func TestBitbucketApproveAndUnapproveDetachedFromLeaderCancel(t *testing.T) {
	for _, tc := range []struct {
		action string
		method string
		want   string
	}{
		{action: "bitbucket_approve", method: http.MethodPost, want: "Approved PR #42"},
		{action: "bitbucket_unapprove", method: http.MethodDelete, want: "Removed approval from PR #42"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			var startOnce sync.Once
			var reqCount atomic.Int32
			var serverSawCancel atomic.Bool

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method {
					http.Error(w, "bad method", http.StatusMethodNotAllowed)
					return
				}
				reqCount.Add(1)
				startOnce.Do(func() { close(started) })
				select {
				case <-release:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{}`))
				case <-r.Context().Done():
					serverSawCancel.Store(true)
				}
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
			waiterJoined := make(chan struct{}, 1)
			store.onWait = func() {
				select {
				case waiterJoined <- struct{}{}:
				default:
				}
			}
			hub := &spyHub{}
			a := &app{
				client:   newClient(srv.URL+"/rest/api/1.0", "bb-token"),
				hub:      hub,
				receipts: store,
			}

			raw := json.RawMessage(`{"project":"ENG","repo":"reader","id":42}`)
			reqID := "req-" + tc.action

			leaderCtx, leaderCancel := context.WithCancel(context.Background())
			defer leaderCancel()

			type res struct {
				out actionDoResult
				err error
			}
			leaderCh := make(chan res, 1)
			go func() {
				out, err := a.doAction(leaderCtx, reqID, tc.action, raw)
				leaderCh <- res{out: out, err: err}
			}()
			<-started

			waiterCh := make(chan res, 1)
			go func() {
				out, err := a.doAction(context.Background(), reqID, tc.action, raw)
				waiterCh <- res{out: out, err: err}
			}()
			<-waiterJoined

			leaderCancel()

			select {
			case lr := <-leaderCh:
				if !errors.Is(lr.err, context.Canceled) {
					t.Fatalf("canceled leader err = %v, want context.Canceled", lr.err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("canceled leader stayed blocked behind in-flight Bitbucket write")
			}

			close(release)

			wr := <-waiterCh
			if wr.err != nil {
				t.Fatalf("live waiter failed after leader cancel: %v", wr.err)
			}
			if wr.out.Text != tc.want {
				t.Fatalf("waiter text = %q, want %q", wr.out.Text, tc.want)
			}
			if serverSawCancel.Load() {
				t.Fatal("Bitbucket HTTP write was canceled by leader cancellation")
			}
			if got := reqCount.Load(); got != 1 {
				t.Fatalf("Bitbucket HTTP write ran %d times, want 1", got)
			}
			if got := hub.count(); got != 1 {
				t.Fatalf("hub.Invalidate count = %d, want 1 even after leader canceled", got)
			}

			// Replay must return the persisted done receipt without re-issuing HTTP call.
			replay, err := a.doAction(context.Background(), reqID, tc.action, raw)
			if err != nil || replay.Text != tc.want {
				t.Fatalf("replay = (%+v, %v), want (%q, nil)", replay, err, tc.want)
			}
			if got := reqCount.Load(); got != 1 {
				t.Fatalf("replay re-executed HTTP write: count = %d", got)
			}
		})
	}
}

func TestBitbucketStaleClientErrorFencedAfterReinit(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	a := newApp()
	in1 := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv.URL)),
			Secrets: map[string]string{"access_token": "old-tok"},
		},
	}
	if _, err := a.init(context.Background(), in1, nil); err != nil {
		t.Fatal(err)
	}

	errCh := make(chan error, 1)
	go func() {
		_, err := a.callTool(context.Background(), "bitbucket_prs", json.RawMessage(`{"project":"ENG","repo":"reader"}`))
		errCh <- err
	}()
	<-started

	// Re-init with a new token while the old client's request is still in flight.
	in2 := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srv.URL)),
			Secrets: map[string]string{"access_token": "new-tok"},
		},
	}
	if _, err := a.init(context.Background(), in2, nil); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	<-errCh

	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("stale error from superseded client poisoned status: %+v", st)
	}
}

func TestBitbucketDetachedWriteStoreProperty(t *testing.T) {
	const (
		outcomeOK = iota
		outcomeDefiniteReject
		outcomeUnknownErr
	)

	rapid.Check(t, func(rt *rapid.T) {
		cancelLeader := rapid.Bool().Draw(rt, "cancel_leader")
		numWaiters := rapid.IntRange(1, 3).Draw(rt, "num_waiters")
		outcome := rapid.IntRange(outcomeOK, outcomeUnknownErr).Draw(rt, "outcome")

		cancelWaiter := make([]bool, numWaiters)
		for i := range numWaiters {
			cancelWaiter[i] = rapid.Bool().Draw(rt, fmt.Sprintf("cancel_waiter_%d", i))
		}

		store := newWriteStore("")
		started := make(chan struct{})
		release := make(chan struct{})
		var execs atomic.Int32

		leaderCtx, leaderCancel := context.WithCancel(context.Background())
		defer leaderCancel()

		type res struct {
			text     string
			replayed bool
			err      error
		}
		leaderCh := make(chan res, 1)
		go func() {
			text, rep, err := store.commitCtx(leaderCtx, "req-prop", "key-prop", func() (string, error) {
				execs.Add(1)
				close(started)
				<-release
				switch outcome {
				case outcomeOK:
					return "Approved PR #9", nil
				case outcomeDefiniteReject:
					return "", errNotFound
				default:
					return "", errors.New("network reset")
				}
			})
			leaderCh <- res{text: text, replayed: rep, err: err}
		}()
		<-started

		waiterJoined := make(chan struct{}, numWaiters)
		store.mu.Lock()
		store.onWait = func() { waiterJoined <- struct{}{} }
		store.mu.Unlock()

		waiterChs := make([]chan res, numWaiters)
		waiterCancels := make([]context.CancelFunc, numWaiters)
		for i := range numWaiters {
			wctx, wcancel := context.WithCancel(context.Background())
			waiterCancels[i] = wcancel
			waiterChs[i] = make(chan res, 1)
			go func(idx int, ctx context.Context) {
				text, rep, err := store.commitCtx(ctx, "req-prop", "key-prop", func() (string, error) {
					execs.Add(1)
					return "duplicate", nil
				})
				waiterChs[idx] <- res{text: text, replayed: rep, err: err}
			}(i, wctx)
			<-waiterJoined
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
				if r.err != nil || r.text != "Approved PR #9" || r.replayed != wantReplayed {
					rt.Fatalf("%s ok mismatch: %+v (want replayed=%v)", who, r, wantReplayed)
				}
			case outcomeDefiniteReject:
				if !errors.Is(r.err, errNotFound) {
					rt.Fatalf("%s definite reject err = %v, want errNotFound", who, r.err)
				}
			case outcomeUnknownErr:
				if r.err == nil || errors.Is(r.err, context.Canceled) {
					rt.Fatalf("%s unknown err = %v", who, r.err)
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

		// Wait until background write completes if all callers canceled.
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			store.mu.Lock()
			_, active := store.inflight["req-prop"]
			store.mu.Unlock()
			if !active {
				break
			}
		}

		if got := execs.Load(); got != 1 {
			rt.Fatalf("execs = %d, want 1", got)
		}

		// Post-completion replay checks.
		switch outcome {
		case outcomeOK:
			txt, rep, err := store.commitCtx(context.Background(), "req-prop", "key-prop", func() (string, error) {
				execs.Add(1)
				return "rerun", nil
			})
			if err != nil || !rep || txt != "Approved PR #9" || execs.Load() != 1 {
				rt.Fatalf("ok replay mismatch: txt=%q rep=%v err=%v execs=%d", txt, rep, err, execs.Load())
			}
		case outcomeDefiniteReject:
			txt, rep, err := store.commitCtx(context.Background(), "req-prop", "key-prop", func() (string, error) {
				execs.Add(1)
				return "Approved after retry", nil
			})
			if err != nil || rep || txt != "Approved after retry" || execs.Load() != 2 {
				rt.Fatalf("retry after definite reject mismatch: txt=%q rep=%v err=%v execs=%d", txt, rep, err, execs.Load())
			}
		case outcomeUnknownErr:
			if _, _, err := store.commitCtx(context.Background(), "req-prop", "key-prop", func() (string, error) {
				execs.Add(1)
				return "rerun", nil
			}); err == nil || execs.Load() != 1 {
				rt.Fatalf("unknown outcome replay allowed rerun: err=%v execs=%d", err, execs.Load())
			}
		}
	})
}
