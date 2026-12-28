package serve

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

	"pgregory.net/rapid"
)

func TestActionsDoLeaderCancelPreservesWaiterAndReceipt(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	c := &actionConn{
		doFn: func(ctx context.Context, name string, args json.RawMessage) (string, error) {
			if calls.Add(1) == 1 {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
					return "", ctx.Err()
				}
			}
			return "sent-tg", nil
		},
	}
	s := &server{c: c}
	params := json.RawMessage(`{"name":"example_send","args":{},"request_id":"req-tg-detach"}`)

	leaderCtx, leaderCancel := context.WithCancel(context.Background())
	defer leaderCancel()
	leaderErr := make(chan error, 1)
	go func() {
		_, err := s.handle(leaderCtx, MDo, params)
		leaderErr <- err
	}()
	<-started

	type out struct {
		val any
		err error
	}
	waiterCh := make(chan out, 1)
	go func() {
		v, err := s.handle(context.Background(), MDo, params)
		waiterCh <- out{v, err}
	}()
	for {
		s.once.mu.Lock()
		cur := s.once.running["req-tg-detach"]
		attached := cur != nil && cur.waiters == 1
		s.once.mu.Unlock()
		if attached {
			break
		}
		runtime.Gosched()
	}

	leaderCancel()
	select {
	case err := <-leaderErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not return promptly after cancellation")
	}

	close(release)
	select {
	case got := <-waiterCh:
		if got.err != nil {
			t.Fatalf("coalesced live waiter failed after leader cancel: %v", got.err)
		}
		if cr, ok := got.val.(CallResult); !ok || cr.Text != "sent-tg" {
			t.Fatalf("waiter got %+v, want CallResult{Text: sent-tg}", got.val)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("coalesced waiter timed out")
	}

	replayed, err := s.handle(context.Background(), MDo, params)
	if err != nil {
		t.Fatalf("retry returned poisoned error: %v", err)
	}
	if cr, ok := replayed.(CallResult); !ok || cr.Text != "sent-tg" {
		t.Fatalf("replayed = %+v, want sent-tg", replayed)
	}
	if calls.Load() != 1 {
		t.Fatalf("Do called %d times, want 1", calls.Load())
	}
}

func TestActionsDoPreCanceledDoesNotExecute(t *testing.T) {
	var calls atomic.Int32
	c := &actionConn{
		doFn: func(context.Context, string, json.RawMessage) (string, error) {
			calls.Add(1)
			return "unexpected", nil
		},
	}
	s := &server{c: c}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	params := json.RawMessage(`{"name":"example_send","args":{},"request_id":"req-precanceled"}`)
	if _, err := s.handle(ctx, MDo, params); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled err = %v, want context.Canceled", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("pre-canceled call executed Do %d times, want 0", calls.Load())
	}
}

func TestActionsDoDetachedProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nReq := rapid.IntRange(1, 5).Draw(rt, "nReq")
		for i := range nReq {
			rid := fmt.Sprintf("tg-prop-%d", i)
			cancelLeader := rapid.Bool().Draw(rt, fmt.Sprintf("cancelLeader_%d", i))
			nWaiters := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("nWaiters_%d", i))
			outcome := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("outcome_%d", i))

			started := make(chan struct{})
			release := make(chan struct{})
			var runs atomic.Int32
			c := &actionConn{
				doFn: func(ctx context.Context, _ string, _ json.RawMessage) (string, error) {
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
						return "", errors.New("tg-fail")
					default:
						panic("tg-panic")
					}
				},
			}
			s := &server{c: c}
			params := json.RawMessage(fmt.Sprintf(`{"name":"example_send","args":{},"request_id":%q}`, rid))

			leaderCtx, leaderCancel := context.WithCancel(context.Background())
			defer leaderCancel()
			leaderDone := make(chan error, 1)
			go func() {
				_, err := s.handle(leaderCtx, MDo, params)
				leaderDone <- err
			}()
			<-started

			var wg sync.WaitGroup
			waiterVals := make([]any, nWaiters)
			waiterErrs := make([]error, nWaiters)
			for j := range nWaiters {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					waiterVals[idx], waiterErrs[idx] = s.handle(context.Background(), MDo, params)
				}(j)
			}
			for {
				s.once.mu.Lock()
				cur := s.once.running[rid]
				ready := cur != nil && cur.waiters == nWaiters
				s.once.mu.Unlock()
				if ready {
					break
				}
				runtime.Gosched()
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
			}

			if got := runs.Load(); got != 1 {
				rt.Fatalf("rid %s executed %d times, want 1", rid, got)
			}
			for j := range nWaiters {
				switch outcome {
				case 0:
					if waiterErrs[j] != nil || waiterVals[j].(CallResult).Text != "ok-"+rid {
						rt.Fatalf("waiter %d got (%v, %v), want ok-%s", j, waiterVals[j], waiterErrs[j], rid)
					}
				case 1:
					if waiterErrs[j] == nil || waiterErrs[j].Error() != "tg-fail" {
						rt.Fatalf("waiter %d err = %v, want tg-fail", j, waiterErrs[j])
					}
				case 2:
					if waiterErrs[j] == nil {
						rt.Fatalf("waiter %d succeeded after panic", j)
					}
				}
			}
		}
	})
}
