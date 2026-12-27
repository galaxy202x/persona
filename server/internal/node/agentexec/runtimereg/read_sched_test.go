package runtimereg

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReadGateSerializesBackfillAndYieldsToForeground(t *testing.T) {
	var g ReadGate
	ctx := t.Context()

	// Acquire first backfill slot (limit 1); second must wait.
	rel1, err := g.AcquireBackfill(ctx, RuntimeBackfillLimit)
	if err != nil {
		t.Fatalf("bg1 acquire: %v", err)
	}
	bg2Acquired := make(chan func(), 1)
	go func() {
		rel, err := g.AcquireBackfill(ctx, RuntimeBackfillLimit)
		if err != nil {
			t.Errorf("bg2 acquire: %v", err)
			return
		}
		bg2Acquired <- rel
	}()

	// Foreground enters while bg1 holds slot; releasing bg1 must NOT let bg2 in while fg is active.
	relFG := g.EnterForeground()
	rel1()
	// Double release must be idempotent and not underflow bg count.
	rel1()
	select {
	case rel := <-bg2Acquired:
		rel()
		t.Fatal("bg2 acquired while foreground was active")
	case <-time.After(40 * time.Millisecond):
	}

	// Releasing foreground wakes bg2 immediately.
	relFG()
	relFG() // idempotent
	select {
	case rel2 := <-bg2Acquired:
		rel2()
	case <-time.After(2 * time.Second):
		t.Fatal("bg2 did not unblock after foreground ended")
	}
}

func TestAcquireBackfillPairedAvoidsHoldingLocalWhileGlobalBlocked(t *testing.T) {
	var localA, localB, global ReadGate
	ctx := t.Context()

	// Saturate global gate (limit 1) via localB.
	relB, err := AcquireBackfillPaired(ctx, &localB, 1, &global, 1)
	if err != nil {
		t.Fatalf("localB paired acquire: %v", err)
	}

	// Attempt paired acquire on localA: must block on global WITHOUT holding localA.
	waitCtx, cancelWait := context.WithCancel(ctx)
	waitErr := make(chan error, 1)
	go func() {
		rel, err := AcquireBackfillPaired(waitCtx, &localA, 1, &global, 1)
		if rel != nil {
			rel()
		}
		waitErr <- err
	}()

	// If localA were leaked while waiting on global, a direct acquire on localA would hang.
	directCtx, cancelDirect := context.WithTimeout(ctx, 2*time.Second)
	defer cancelDirect()
	relDirect, err := localA.AcquireBackfill(directCtx, 1)
	if err != nil {
		t.Fatalf("localA stayed locked while waiter blocked on global: %v", err)
	}
	relDirect()

	cancelWait()
	if err := <-waitErr; err == nil {
		t.Fatal("cancelled paired acquire succeeded")
	}
	relB()

	// Nil global falls back to local gate only.
	relNil, err := AcquireBackfillPaired(ctx, &localA, 1, nil, NodeBackfillLimit)
	if err != nil {
		t.Fatalf("nil global acquire: %v", err)
	}
	relNil()
}

func TestAcquireBackfillPairedConcurrencyBound(t *testing.T) {
	var localA, localB, localC, global ReadGate
	gates := []*ReadGate{&localA, &localB, &localC}
	var active, peak atomic.Int32
	var wg sync.WaitGroup
	for i := range 9 {
		local := gates[i%len(gates)]
		wg.Go(func() {
			rel, err := AcquireBackfillPaired(t.Context(), local, RuntimeBackfillLimit, &global, NodeBackfillLimit)
			if err != nil {
				t.Errorf("paired acquire: %v", err)
				return
			}
			cur := active.Add(1)
			for {
				prev := peak.Load()
				if cur <= prev || peak.CompareAndSwap(prev, cur) {
					break
				}
			}
			active.Add(-1)
			rel()
		})
	}
	wg.Wait()
	if got := peak.Load(); got > NodeBackfillLimit {
		t.Fatalf("peak paired concurrency = %d, want <= %d", got, NodeBackfillLimit)
	}
}

func TestBackfillAndGenerationProbePredicates(t *testing.T) {
	zero := 0
	ten := 10
	if !IsBackfillItems(&zero, 50, 0, 0, 0, false, false, false) {
		t.Fatal("after_seq=0 should be backfill")
	}
	if !IsBackfillItems(&ten, 200, 0, 0, 0, false, false, false) {
		t.Fatal("after_seq>0 with limit>=200 should be backfill")
	}
	if IsBackfillItems(&ten, 50, 0, 0, 0, false, false, false) {
		t.Fatal("small incremental after_seq>0 is not bulk backfill")
	}
	if IsBackfillItems(&zero, 500, 15, 0, 0, false, false, false) {
		t.Fatal("turns>0 must not be backfill")
	}
	if IsBackfillItems(&zero, 500, 0, 0, 0, true, false, false) ||
		IsBackfillItems(&zero, 500, 0, 0, 0, false, true, false) ||
		IsBackfillItems(&zero, 500, 0, 0, 0, false, false, true) {
		t.Fatal("foldWork/userInputs/strictRead must not be backfill")
	}
	if IsBackfillItems(nil, 500, 0, 0, 0, false, false, false) {
		t.Fatal("nil after_seq must not be backfill")
	}

	if !IsGenerationProbe(nil, 1, 0, 1, 0) {
		t.Fatal("before_seq=1, limit=1 should be generation probe")
	}
	if IsGenerationProbe(&zero, 1, 0, 1, 0) || IsGenerationProbe(nil, 2, 0, 1, 0) || IsGenerationProbe(nil, 1, 1, 1, 0) {
		t.Fatal("non-probe shape misclassified as generation probe")
	}
}

func TestAcquireBackfillPairedSameGateAndNilLocal(t *testing.T) {
	t.Run("same gate limit 1 does not livelock", func(t *testing.T) {
		var gate ReadGate
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()

		rel, err := AcquireBackfillPaired(ctx, &gate, 1, &gate, 1)
		if err != nil {
			t.Fatalf("AcquireBackfillPaired(same gate, 1, 1) = %v, want nil", err)
		}

		// A second caller must still observe the single held slot.
		ctx2, cancel2 := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel2()
		if rel2, err := AcquireBackfillPaired(ctx2, &gate, 1, &gate, 1); err == nil {
			rel2()
			t.Fatal("second acquire succeeded while limit=1 slot was held")
		}
		rel()
	})

	t.Run("same gate uses min normalized limit without double counting", func(t *testing.T) {
		var gate ReadGate
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()

		rel1, err := AcquireBackfillPaired(ctx, &gate, 3, &gate, 2)
		if err != nil {
			t.Fatalf("first acquire: %v", err)
		}
		defer rel1()

		rel2, err := AcquireBackfillPaired(ctx, &gate, 3, &gate, 2)
		if err != nil {
			t.Fatalf("second acquire should fit in min(3,2)=2 without double counting: %v", err)
		}
		defer rel2()

		ctx3, cancel3 := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel3()
		if rel3, err := AcquireBackfillPaired(ctx3, &gate, 3, &gate, 2); err == nil {
			rel3()
			t.Fatal("third acquire exceeded min(3,2)=2 limit")
		}
	})

	t.Run("nil local falls back to global or no-op", func(t *testing.T) {
		var global ReadGate
		rel, err := AcquireBackfillPaired(t.Context(), nil, 1, &global, 1)
		if err != nil {
			t.Fatalf("nil local with global: %v", err)
		}
		ctx2, cancel2 := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel2()
		if rel2, err := global.AcquireBackfill(ctx2, 1); err == nil {
			rel2()
			t.Fatal("global slot was not held when local was nil")
		}
		rel()

		relBothNil, err := AcquireBackfillPaired(t.Context(), nil, 1, nil, 1)
		if err != nil {
			t.Fatalf("both nil gates: %v", err)
		}
		relBothNil()

		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		if rel, err := AcquireBackfillPaired(canceledCtx, nil, 1, nil, 1); err == nil {
			rel()
			t.Fatal("canceled ctx with nil gates succeeded")
		}
	})

	t.Run("nil gate and nil context degrade safely", func(t *testing.T) {
		var nilGate *ReadGate
		nilGate.EnterForeground()()
		rel, err := nilGate.AcquireBackfill(t.Context(), 1)
		if err != nil {
			t.Fatalf("nil gate AcquireBackfill: %v", err)
		}
		rel()
		rel, err = nilGate.AcquireBackfill(nil, 1)
		if err != nil {
			t.Fatalf("nil gate nil ctx AcquireBackfill: %v", err)
		}
		rel()

		var gate ReadGate
		rel, err = gate.AcquireBackfill(nil, 1)
		if err != nil {
			t.Fatalf("gate nil ctx AcquireBackfill: %v", err)
		}
		rel()
		rel, err = AcquireBackfillPaired(nil, &gate, 1, nil, 1)
		if err != nil {
			t.Fatalf("AcquireBackfillPaired(nil ctx): %v", err)
		}
		rel()
	})
}
