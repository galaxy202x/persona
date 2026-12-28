package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestActionsDoLeaderCancelPreservesCoalescedWaiterAndReceipt(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	conn := &stubActionConn{
		onDo: func(ctx context.Context, name string, args json.RawMessage) (string, error) {
			if calls.Add(1) == 1 {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
					return "", ctx.Err()
				}
			}
			return "sent-ok", nil
		},
	}

	waiterQueued := make(chan struct{})
	var queueOnce sync.Once
	s := &server{
		c: conn,
		once: writes{
			onWait: func() {
				queueOnce.Do(func() { close(waiterQueued) })
			},
		},
	}

	raw := json.RawMessage(`{"name":"whatsapp_send","request_id":"req-detach-1","args":{"chat":"a@s.whatsapp.net","text":"hi"}}`)

	leaderCtx, leaderCancel := context.WithCancel(context.Background())
	defer leaderCancel()
	leaderErr := make(chan error, 1)
	go func() {
		_, err := s.handle(leaderCtx, MDo, raw)
		leaderErr <- err
	}()
	<-started

	type res struct {
		val any
		err error
	}
	waiterOut := make(chan res, 1)
	go func() {
		val, err := s.handle(context.Background(), MDo, raw)
		waiterOut <- res{val, err}
	}()
	<-waiterQueued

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
	case got := <-waiterOut:
		if got.err != nil {
			t.Fatalf("coalesced live waiter failed after leader cancel: %v", got.err)
		}
		cr, ok := got.val.(CallResult)
		if !ok || cr.Text != "sent-ok" {
			t.Fatalf("waiter got %+v, want CallResult{Text: sent-ok}", got.val)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("coalesced waiter timed out")
	}

	// Retry after leader cancel must replay the successful receipt, not a poisoned context.Canceled.
	replayed, err := s.handle(context.Background(), MDo, raw)
	if err != nil {
		t.Fatalf("retry returned error (poisoned receipt): %v", err)
	}
	if cr, ok := replayed.(CallResult); !ok || cr.Text != "sent-ok" {
		t.Fatalf("replayed = %+v, want CallResult{Text: sent-ok}", replayed)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("Do called %d times, want 1", got)
	}
}

func TestActionsDoDetachedPanicRecovery(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var shouldPanic atomic.Bool
	shouldPanic.Store(true)

	conn := &stubActionConn{
		onDo: func(ctx context.Context, name string, args json.RawMessage) (string, error) {
			if shouldPanic.Load() {
				close(started)
				<-release
				panic("boom")
			}
			return "recovered-ok", nil
		},
	}

	waiterQueued := make(chan struct{})
	var queueOnce sync.Once
	s := &server{
		c: conn,
		once: writes{
			onWait: func() {
				queueOnce.Do(func() { close(waiterQueued) })
			},
		},
	}
	raw := json.RawMessage(`{"name":"whatsapp_send","request_id":"req-panic-1","args":{"chat":"a@s.whatsapp.net","text":"hi"}}`)

	leaderErr := make(chan error, 1)
	go func() {
		_, err := s.handle(context.Background(), MDo, raw)
		leaderErr <- err
	}()
	<-started

	waiterErr := make(chan error, 1)
	go func() {
		_, err := s.handle(context.Background(), MDo, raw)
		waiterErr <- err
	}()
	<-waiterQueued
	close(release)

	for who, ch := range map[string]chan error{"leader": leaderErr, "waiter": waiterErr} {
		select {
		case err := <-ch:
			if !errors.Is(err, errWritePanicked) {
				t.Fatalf("%s err = %v, want errWritePanicked", who, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s deadlocked after write panic", who)
		}
	}

	shouldPanic.Store(false)
	out, err := s.handle(context.Background(), MDo, raw)
	if err != nil {
		t.Fatalf("retry after panic err = %v", err)
	}
	if cr, ok := out.(CallResult); !ok || cr.Text != "recovered-ok" {
		t.Fatalf("retry after panic got %+v, want recovered-ok", out)
	}
}

func TestActionsDoDetachedProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nReq := rapid.IntRange(1, 5).Draw(rt, "nReq")
		for i := range nReq {
			rid := fmt.Sprintf("prop-req-%d", i)
			cancelLeader := rapid.Bool().Draw(rt, fmt.Sprintf("cancelLeader_%d", i))
			nWaiters := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("nWaiters_%d", i))
			outcome := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("outcome_%d", i)) // 0=ok, 1=err, 2=panic

			started := make(chan struct{})
			release := make(chan struct{})
			var runs atomic.Int32
			conn := &stubActionConn{
				onDo: func(ctx context.Context, name string, args json.RawMessage) (string, error) {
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
						return "", errors.New("send-failed")
					default:
						panic("prop-panic")
					}
				},
			}
			waitCh := make(chan struct{}, nWaiters)
			s := &server{
				c:    conn,
				once: writes{onWait: func() { waitCh <- struct{}{} }},
			}
			raw := json.RawMessage(fmt.Sprintf(`{"name":"whatsapp_send","request_id":%q,"args":{"chat":"a@s.whatsapp.net","text":"hi"}}`, rid))

			leaderCtx, leaderCancel := context.WithCancel(context.Background())
			defer leaderCancel()
			leaderDone := make(chan error, 1)
			go func() {
				_, err := s.handle(leaderCtx, MDo, raw)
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
					waiterVals[idx], waiterErrs[idx] = s.handle(context.Background(), MDo, raw)
				}(j)
				<-waitCh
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
					if waiterErrs[j] == nil || waiterErrs[j].Error() != "send-failed" {
						rt.Fatalf("waiter %d err = %v, want send-failed", j, waiterErrs[j])
					}
				case 2:
					if !errors.Is(waiterErrs[j], errWritePanicked) {
						rt.Fatalf("waiter %d err = %v, want errWritePanicked", j, waiterErrs[j])
					}
				}
			}
		}
	})
}
