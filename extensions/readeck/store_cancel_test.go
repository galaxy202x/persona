package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestCommitCtxPreCanceledContextDoesNotPersistPendingOrRun(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var calls atomic.Int32
	_, err = store.commitCtx(ctx, "req-precancel", "k1", func() (string, error) {
		calls.Add(1)
		return "ok", nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("fn ran %d times on pre-canceled context, want 0", calls.Load())
	}

	// A subsequent retry with a live context must succeed instead of hitting errOutcomeUnknown.
	text, err := store.commitCtx(context.Background(), "req-precancel", "k1", func() (string, error) {
		calls.Add(1)
		return "saved", nil
	})
	if err != nil || text != "saved" || calls.Load() != 1 {
		t.Fatalf("retry after pre-cancel: text=%q err=%v calls=%d", text, err, calls.Load())
	}
}

func TestCommitCtxLeaderCancelUnblocksWhileWaiterReceivesSharedResult(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	joined := make(chan struct{})
	store.onWait = func() { close(joined) }

	var calls atomic.Int32
	fn := func() (string, error) {
		calls.Add(1)
		close(entered)
		<-release
		return "done-text", nil
	}

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := store.commitCtx(leaderCtx, "req-leader-cancel", "k1", fn)
		leaderErr <- err
	}()
	<-entered

	waiterRes := make(chan struct {
		text string
		err  error
	}, 1)
	go func() {
		text, err := store.commitCtx(context.Background(), "req-leader-cancel", "k1", fn)
		waiterRes <- struct {
			text string
			err  error
		}{text, err}
	}()
	<-joined

	cancelLeader()
	select {
	case err := <-leaderErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("leader did not unblock when its context was canceled")
	}

	close(release)
	res := <-waiterRes
	if res.err != nil || res.text != "done-text" {
		t.Fatalf("waiter got text=%q err=%v, want done-text", res.text, res.err)
	}
	if calls.Load() != 1 {
		t.Fatalf("fn ran %d times, want 1", calls.Load())
	}
}
