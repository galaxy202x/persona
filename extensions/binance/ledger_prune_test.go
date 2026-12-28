package main

import (
	"fmt"
	"math"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestLedgerPruneRetainsOpenOrdersAndOvernightCarry(t *testing.T) {
	l, err := openLedger("")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	openOrder := placedOrder{
		Market:    marketSpot,
		Symbol:    "BTCUSDT",
		OrderID:   1,
		ClientID:  "p-open-1",
		Side:      "BUY",
		Type:      "LIMIT",
		Notional:  500,
		Counts:    true,
		Status:    "NEW",
		At:        now.Add(-4 * time.Hour),
		RequestID: "req-open-1",
	}
	pendingOrder := placedOrder{
		Market:    marketSpot,
		Symbol:    "ETHUSDT",
		OrderID:   0,
		ClientID:  "p-pending-2",
		Side:      "BUY",
		Type:      "LIMIT",
		Notional:  250,
		Counts:    true,
		Status:    "PENDING_SUBMIT",
		At:        now.Add(-2 * time.Minute),
		RequestID: "req-pending-2",
	}
	recentAbsent := placedOrder{
		Market:    marketSpot,
		Symbol:    "SOLUSDT",
		OrderID:   0,
		ClientID:  "p-absent-3",
		Side:      "BUY",
		Type:      "LIMIT",
		Notional:  100,
		Counts:    false,
		Status:    "NOT_FOUND",
		At:        now.Add(-3 * time.Minute),
		RequestID: "req-absent-3",
	}

	if err := l.update(func(s *ledgerState) error {
		l.roll("2026-06-01")
		s.Placed = append(s.Placed, openOrder, pendingOrder, recentAbsent)
		s.Notified[openOrder.key()] = "NEW"
		s.Notified["spot:BTCUSDT:999999"] = "FILLED"
		for i := range 350 {
			o := placedOrder{
				Market:    marketSpot,
				Symbol:    "BTCUSDT",
				OrderID:   int64(100 + i),
				ClientID:  fmt.Sprintf("p-closed-%d", i),
				Side:      "BUY",
				Type:      "MARKET",
				Notional:  10,
				Counts:    true,
				Status:    "FILLED",
				At:        now.Add(-time.Hour + time.Duration(i)*time.Second),
				RequestID: fmt.Sprintf("req-closed-%d", i),
			}
			s.Placed = append(s.Placed, o)
			s.Notified[o.key()] = "FILLED"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, ok := l.placedByRequest("req-open-1"); !ok {
		t.Fatal("open order was evicted by prune")
	}
	if _, ok := l.placedByRequest("req-pending-2"); !ok {
		t.Fatal("PENDING_SUBMIT order was evicted by prune (breaks in-flight recovery)")
	}
	if _, ok := l.placedByRequest("req-absent-3"); !ok {
		t.Fatal("recent NOT_FOUND order was evicted during late-observation window")
	}
	if used, _ := l.usage("2026-06-02"); math.Abs(used-750) > 1e-6 {
		t.Fatalf("overnight allowance carry = %v, want 750 (500 open + 250 pending)", used)
	}

	snap := l.snapshot()
	if len(snap.Placed) != 300 {
		t.Fatalf("len(Placed) = %d, want 300", len(snap.Placed))
	}
	if _, stale := snap.Notified["spot:BTCUSDT:999999"]; stale {
		t.Fatal("stale Notified entry was not pruned")
	}
	if _, kept := snap.Notified[openOrder.key()]; !kept {
		t.Fatal("retained open order Notified entry was lost")
	}
	if len(snap.Notified) > len(snap.Placed) {
		t.Fatalf("len(Notified) = %d exceeds len(Placed) = %d", len(snap.Notified), len(snap.Placed))
	}
}

func TestLedgerPrunePreservesOpenOrdersProperty(t *testing.T) {
	statuses := []string{
		"NEW", "PARTIALLY_FILLED", "PENDING_SUBMIT", "UNKNOWN",
		"FILLED", "CANCELED", "REJECTED", "EXPIRED", "NOT_FOUND",
	}
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Now().UTC()
		nOrders := rapid.IntRange(1, 420).Draw(rt, "nOrders")

		l, err := openLedger("")
		if err != nil {
			rt.Fatal(err)
		}
		l.st.Day = "2026-06-01"

		wantPinned := map[string]bool{}
		wantCarry := 0.0
		for i := range nOrders {
			status := statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, fmt.Sprintf("status_%d", i))]
			algo := rapid.Bool().Draw(rt, fmt.Sprintf("algo_%d", i))
			counts := rapid.Bool().Draw(rt, fmt.Sprintf("counts_%d", i))
			notional := float64(rapid.IntRange(1, 500).Draw(rt, fmt.Sprintf("notional_%d", i)))
			ageMin := rapid.IntRange(0, 60).Draw(rt, fmt.Sprintf("ageMin_%d", i))
			reqID := fmt.Sprintf("req-%d", i)
			o := placedOrder{
				Market:    marketSpot,
				Symbol:    "BTCUSDT",
				OrderID:   int64(i + 1),
				AlgoID:    int64(i + 1),
				Algo:      algo,
				ClientID:  fmt.Sprintf("cid-%d", i),
				Notional:  notional,
				Counts:    counts,
				Status:    status,
				At:        now.Add(-time.Duration(ageMin) * time.Minute),
				RequestID: reqID,
			}
			l.st.Placed = append(l.st.Placed, o)
			l.st.Notified[o.key()] = status

			isPinned := o.open() || (o.Status == "NOT_FOUND" && now.Sub(o.At) < 10*time.Minute)
			if isPinned {
				wantPinned[reqID] = true
			}
			if o.Counts && !o.Algo && o.open() {
				wantCarry += o.Notional
			}
		}
		l.st.Notified["spot:STALE:999999"] = "FILLED"

		l.prune(now)

		retainedReqs := map[string]bool{}
		retainedKeys := map[string]bool{}
		prevID := int64(0)
		for _, o := range l.st.Placed {
			if o.OrderID <= prevID {
				rt.Fatalf("chronological order violated: %d after %d", o.OrderID, prevID)
			}
			prevID = o.OrderID
			retainedReqs[o.RequestID] = true
			retainedKeys[o.key()] = true
		}

		for reqID := range wantPinned {
			if !retainedReqs[reqID] {
				rt.Fatalf("pinned order %s was evicted by prune", reqID)
			}
		}

		wantCap := max(300, len(wantPinned))
		if len(l.st.Placed) > wantCap {
			rt.Fatalf("len(Placed)=%d exceeds cap=%d (pinned=%d)", len(l.st.Placed), wantCap, len(wantPinned))
		}

		for k := range l.st.Notified {
			if !retainedKeys[k] {
				rt.Fatalf("stale Notified key %q survived prune", k)
			}
		}

		l.roll("2026-06-02")
		if math.Abs(l.st.UsedUSDT-wantCarry) > 1e-6 {
			rt.Fatalf("overnight carry=%v, want %v", l.st.UsedUSDT, wantCarry)
		}
	})
}
