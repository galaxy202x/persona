package records

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestInventoryLoadSharesFailureAndAllowsFreshRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate InventoryLoad
		var calls int
		loaded := false
		ready := func() bool { return loaded }
		blocked := make(chan struct{})
		failure := errors.New("stage read failed")
		load := func(context.Context) error { calls++; <-blocked; return failure }
		results := make(chan error, 10)
		for range 10 {
			go func() { _, err := LoadOnce(t.Context(), &gate, ready, load); results <- err }()
		}
		synctest.Wait()
		close(blocked)
		for range 10 {
			if err := <-results; !errors.Is(err, failure) {
				t.Fatal(err)
			}
		}
		if calls != 1 {
			t.Fatalf("one failed startup was repeated %d times", calls)
		}
		failedAt := time.Now()
		ok, err := LoadOnce(t.Context(), &gate, ready, func(context.Context) error { loaded = true; return nil })
		if !ok || err != nil || time.Since(failedAt) < loadRetryDelay {
			t.Fatalf("retry: %v %v", ok, err)
		}
	})
}

func TestInventoryLoadCanceledWaiterLeavesBeforeLeader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate InventoryLoad
		ready := func() bool { return false }
		blocked := make(chan struct{})
		defer close(blocked)
		go LoadOnce(t.Context(), &gate, ready, func(context.Context) error { <-blocked; return errors.New("offline") })
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := LoadOnce(ctx, &gate, ready, func(context.Context) error { t.Error("canceled waiter retried"); return nil })
			done <- err
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		default:
			t.Error("canceled request still waiting on inventory")
		}
	})
}

func TestInventoryLoadOptionalProjectionDoesNotQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate InventoryLoad
		ready := func() bool { return false }
		release := make(chan struct{})
		defer close(release)
		go LoadOnce(t.Context(), &gate, ready, func(context.Context) error { <-release; return errors.New("unavailable") })
		synctest.Wait()
		leader, err := LoadOnce(OptionalInventory(t.Context()), &gate, ready, func(context.Context) error { t.Fatal("duplicate inventory read"); return nil })
		if leader || !errors.Is(err, ErrInventoryBusy) {
			t.Fatalf("optional read = %v, %v", leader, err)
		}
	})
}

type stageReader struct {
	settings
	read func(context.Context, *map[string]string) error
}

func (s stageReader) Setting(ctx context.Context, key string, out any) (bool, error) {
	return true, s.read(ctx, out.(*map[string]string))
}

func TestStageLoadTimeoutCancelAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate InventoryLoad
		var mu sync.Mutex
		var stages map[string]string
		var loaded bool
		calls := 0
		reader := stageReader{read: func(ctx context.Context, out *map[string]string) error {
			calls++
			if calls == 1 {
				*out = map[string]string{"partial": "unsafe"}
				<-ctx.Done()
				return ctx.Err()
			}
			*out = map[string]string{"task": "review"}
			return nil
		}}
		read := func(ctx context.Context) bool {
			mu.Lock()
			defer mu.Unlock()
			return LoadStagesLocked(ctx, &gate, &mu, &loaded, &stages, reader, t.Logf)
		}
		ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
		defer stop()
		done := make(chan bool, 16)
		go func() { done <- read(ctx) }()
		synctest.Wait()
		for range 15 {
			go func() { done <- read(t.Context()) }()
		}
		waiter, cancel := context.WithCancel(t.Context())
		canceled := make(chan bool, 1)
		go func() { canceled <- read(waiter) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case ok := <-canceled:
			if ok || ctx.Err() != nil {
				t.Fatal("cancellation did not leave the leader running")
			}
		default:
			t.Fatal("canceled stage waiter was blocked")
		}
		for range 16 {
			if <-done {
				t.Fatal("published a failed stage read")
			}
		}
		if read(t.Context()) || loaded || stages != nil || calls != 1 {
			t.Fatalf("timeout published or retried: loaded=%v stages=%v calls=%d", loaded, stages, calls)
		}
		<-time.After(loadRetryDelay)
		for range 16 {
			go func() { done <- read(t.Context()) }()
		}
		for range 16 {
			if !<-done {
				t.Fatal("recovery failed")
			}
		}
		if calls != 2 || len(stages) != 1 || stages["task"] != "review" {
			t.Fatalf("recovery: calls=%d stages=%v", calls, stages)
		}
	})
}
