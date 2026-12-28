package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
	"pgregory.net/rapid"
)

func TestDoActionLeaderCancelDoesNotPoisonWaiterOrRetry(t *testing.T) {
	var runs atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once

	h := newFakeHubHarness(t, hubConfig{Machines: []string{"m1"}}, func(ctx context.Context, call adbwire.Call) any {
		runs.Add(1)
		startOnce.Do(func() { close(started) })
		<-release
		return adbwire.Result{OK: true, Stdout: "tap-ok"}
	})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	raw := json.RawMessage(`{"name":"personaadb_tap","request_id":"req-leader-cancel","args":{"serial":"s1","x":12,"y":34}}`)

	leaderCtx, leaderCancel := context.WithCancel(context.Background())
	defer leaderCancel()

	type callRes struct {
		res any
		err error
	}
	leaderCh := make(chan callRes, 1)
	go func() {
		r, err := h.app.handleConnector(leaderCtx, "actions.do", raw)
		leaderCh <- callRes{res: r, err: err}
	}()

	<-started

	waiterCh := make(chan callRes, 1)
	go func() {
		r, err := h.app.handleConnector(context.Background(), "actions.do", raw)
		waiterCh <- callRes{res: r, err: err}
	}()

	// Let the waiter coalesce on the in-flight request before canceling leader.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.app.writeLedger().mu.Lock()
		_, exists := h.app.writeLedger().runs["req-leader-cancel"]
		h.app.writeLedger().mu.Unlock()
		if exists {
			break
		}
		runtime.Gosched()
	}

	leaderCancel()

	// Leader must unblock promptly with context.Canceled while the node call is still gated.
	select {
	case lr := <-leaderCh:
		if !errors.Is(lr.err, context.Canceled) {
			t.Fatalf("canceled leader err = %v, want context.Canceled", lr.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled leader remained blocked behind in-flight write")
	}

	// Live waiter must not fail prematurely with leader's context.Canceled.
	select {
	case wr := <-waiterCh:
		t.Fatalf("live waiter terminated prematurely before node completed: res=%+v err=%v", wr.res, wr.err)
	case <-time.After(30 * time.Millisecond):
	}

	close(release)

	wr := <-waiterCh
	if wr.err != nil {
		t.Fatalf("live waiter failed after leader cancel: %v", wr.err)
	}
	wOut, ok := wr.res.(doActionResult)
	if !ok || wOut.RequestID != "req-leader-cancel" || wOut.Text == "" {
		t.Fatalf("unexpected waiter result: %#v", wr.res)
	}

	// Subsequent retry with the same request_id must observe the real result without re-executing.
	retryRes, retryErr := h.app.handleConnector(context.Background(), "actions.do", raw)
	if retryErr != nil {
		t.Fatalf("retry after leader cancel failed: %v", retryErr)
	}
	if retryOut, ok := retryRes.(doActionResult); !ok || retryOut != wOut {
		t.Fatalf("retry result = %#v, want %#v", retryRes, wOut)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("ADB write executed %d times, want 1", got)
	}
}

func TestDoActionLeaderCancelThenSequentialRetryGetsRealOutcome(t *testing.T) {
	var runs atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once

	h := newFakeHubHarness(t, hubConfig{Machines: []string{"m1"}}, func(ctx context.Context, call adbwire.Call) any {
		runs.Add(1)
		startOnce.Do(func() { close(started) })
		<-release
		return adbwire.Result{OK: true, Stdout: "seq-ok"}
	})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	raw := json.RawMessage(`{"name":"personaadb_tap","request_id":"req-seq-retry","args":{"serial":"s1","x":5,"y":6}}`)
	leaderCtx, leaderCancel := context.WithCancel(context.Background())
	defer leaderCancel()

	leaderErr := make(chan error, 1)
	go func() {
		_, err := h.app.handleConnector(leaderCtx, "actions.do", raw)
		leaderErr <- err
	}()
	<-started
	leaderCancel()

	select {
	case err := <-leaderErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not unblock on cancel")
	}

	close(release)

	retryRes, retryErr := h.app.handleConnector(context.Background(), "actions.do", raw)
	if retryErr != nil {
		t.Fatalf("sequential retry after leader cancel failed: %v", retryErr)
	}
	out, ok := retryRes.(doActionResult)
	if !ok || out.RequestID != "req-seq-retry" || out.Text == "" {
		t.Fatalf("unexpected retry result: %#v", retryRes)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("ADB write executed %d times, want 1", got)
	}
}

func TestWriteLedgerDetachedPanicBehavior(t *testing.T) {
	t.Run("live_leader_repanics_and_waiter_receives_aborted_error", func(t *testing.T) {
		w := newWriteLedger(8)
		started := make(chan struct{})
		release := make(chan struct{})

		leaderPanicked := make(chan any, 1)
		go func() {
			defer func() {
				leaderPanicked <- recover()
			}()
			_, _ = w.do(context.Background(), "req-panic-1", "fp-1", func() (string, error) {
				close(started)
				<-release
				panic("boom")
			})
		}()
		<-started

		waiterErr := make(chan error, 1)
		go func() {
			_, err := w.do(context.Background(), "req-panic-1", "fp-1", func() (string, error) {
				return "never", nil
			})
			waiterErr <- err
		}()

		close(release)

		if pv := <-leaderPanicked; pv != "boom" {
			t.Fatalf("live leader panic = %v, want boom", pv)
		}
		if err := <-waiterErr; err == nil {
			t.Fatal("waiter got nil error after leader panic, want aborted error")
		}
	})
}

func TestWriteLedgerDetachedLeaderCancelProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		capSize := rapid.IntRange(2, 6).Draw(rt, "cap")
		cancelLeader := rapid.Bool().Draw(rt, "cancel_leader")
		numWaiters := rapid.IntRange(1, 3).Draw(rt, "num_waiters")
		failWrite := rapid.Bool().Draw(rt, "fail_write")

		cancelWaiter := make([]bool, numWaiters)
		for i := range numWaiters {
			cancelWaiter[i] = rapid.Bool().Draw(rt, fmt.Sprintf("cancel_waiter_%d", i))
		}

		w := newWriteLedger(capSize)
		reqID := "req-prop"
		fp := "fp-prop"
		wantText := "ok-result"
		var wantErr error
		if failWrite {
			wantText = ""
			wantErr = errors.New("node write failed")
		}

		started := make(chan struct{})
		release := make(chan struct{})
		var execs atomic.Int32

		leaderCtx, leaderCancel := context.WithCancel(context.Background())
		defer leaderCancel()

		type res struct {
			text string
			err  error
		}
		leaderCh := make(chan res, 1)
		go func() {
			text, err := w.do(leaderCtx, reqID, fp, func() (string, error) {
				execs.Add(1)
				close(started)
				<-release
				return wantText, wantErr
			})
			leaderCh <- res{text: text, err: err}
		}()
		<-started

		waiterChs := make([]chan res, numWaiters)
		waiterCancels := make([]context.CancelFunc, numWaiters)
		for i := range numWaiters {
			wctx, wcancel := context.WithCancel(context.Background())
			waiterCancels[i] = wcancel
			waiterChs[i] = make(chan res, 1)
			go func(idx int, ctx context.Context) {
				text, err := w.do(ctx, reqID, fp, func() (string, error) {
					execs.Add(1)
					return "duplicate", nil
				})
				waiterChs[idx] <- res{text: text, err: err}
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
				rt.Fatal("canceled leader did not return before release")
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
					rt.Fatalf("canceled waiter %d did not return before release", i)
				}
			}
		}

		close(release)

		if !cancelLeader {
			lr := <-leaderCh
			if lr.text != wantText || lr.err != wantErr {
				rt.Fatalf("live leader got (%q, %v), want (%q, %v)", lr.text, lr.err, wantText, wantErr)
			}
		}
		for i := range numWaiters {
			if !cancelWaiter[i] {
				wr := <-waiterChs[i]
				if wr.text != wantText || wr.err != wantErr {
					waiterCancels[i]()
					rt.Fatalf("live waiter %d got (%q, %v), want (%q, %v)", i, wr.text, wr.err, wantText, wantErr)
				}
			}
			waiterCancels[i]()
		}

		// Replay after completion must always return the recorded outcome without re-executing.
		rText, rErr := w.do(context.Background(), reqID, fp, func() (string, error) {
			execs.Add(1)
			return "replayed", nil
		})
		if rText != wantText || rErr != wantErr {
			rt.Fatalf("replay got (%q, %v), want (%q, %v)", rText, rErr, wantText, wantErr)
		}

		// Mismatched fingerprint replay must fail closed.
		if _, err := w.do(context.Background(), reqID, fp+"-other", func() (string, error) {
			execs.Add(1)
			return "tampered", nil
		}); !errors.Is(err, errWriteRequestMismatch) {
			rt.Fatalf("mismatched replay err = %v, want errWriteRequestMismatch", err)
		}

		if got := execs.Load(); got != 1 {
			rt.Fatalf("execs = %d, want 1", got)
		}
	})
}
