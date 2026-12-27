package notifylog

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestCardPushesHandover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pushes CardPushes
		first, second := make(chan struct{}), make(chan struct{})
		pushes.Go(func() { <-first })
		drained := make(chan bool, 1)
		go func() { drained <- pushes.Drain(t.Context(), false) }()
		synctest.Wait()
		pushes.Go(func() { <-second })
		close(first)
		synctest.Wait()
		select {
		case <-drained:
			t.Error("handover missed a concurrent delivery")
		default:
		}
		close(second)
		if !<-drained {
			t.Fatal("handover did not drain")
		}
		var delivered atomic.Bool
		pushes.Go(func() { delivered.Store(true) })
		if !pushes.Drain(t.Context(), false) || !delivered.Load() {
			t.Fatal("handover prevented the next delivery")
		}
	})
}

func TestCardPushesSealOnTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pushes CardPushes
		release := make(chan struct{})
		pushes.Go(func() { <-release })
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if pushes.Drain(ctx, true) {
			t.Error("reported idle with a delivery in flight")
		}
		var late atomic.Int32
		for range 32 {
			go pushes.Go(func() { late.Add(1) })
		}
		synctest.Wait()
		close(release)
		if !pushes.Drain(t.Context(), true) {
			t.Fatal("could not join the accepted delivery")
		}
		pushes.Go(func() { late.Add(1) })
		synctest.Wait()
		if got := late.Load(); got != 0 {
			t.Fatalf("%d late deliveries started after shutdown", got)
		}
	})
}
