package runtimeextras

import (
	"fmt"
	"testing"
	"time"
	"unsafe"
)

func TestTurnTTFTTrackerEvictionDeterministicOnTiedTimestamps(t *testing.T) {
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	for run := range 32 {
		var tr TurnTTFTTracker
		for i := range ttftMaxSessions {
			id := fmt.Sprintf("sess-%03d", i)
			tr.Arm(id, t0, "p1")
		}
		// Adding one more session at the same timestamp must deterministically evict sess-000.
		tr.Arm("sess-new", t0, "p1")
		tr.mu.Lock()
		_, hasZero := tr.sessions["sess-000"]
		_, hasLast := tr.sessions[fmt.Sprintf("sess-%03d", ttftMaxSessions-1)]
		tr.mu.Unlock()
		if hasZero {
			t.Fatalf("run %d: expected sess-000 to be evicted deterministically on tied touchedAt", run)
		}
		if !hasLast {
			t.Fatalf("run %d: expected sess-%03d to remain retained", run, ttftMaxSessions-1)
		}
	}
}

func TestTurnTTFTTrackerBindOrderShiftsInPlaceWithoutBackingDrift(t *testing.T) {
	var st ttftSessionState
	for i := range ttftMaxItemsPerSession {
		st.bindLocked(fmt.Sprintf("item-%03d", i), int64(i))
	}
	basePtr := unsafe.SliceData(st.boundOrder)
	for i := ttftMaxItemsPerSession; i < ttftMaxItemsPerSession*4; i++ {
		st.bindLocked(fmt.Sprintf("item-%03d", i), int64(i))
	}
	if gotPtr := unsafe.SliceData(st.boundOrder); gotPtr != basePtr {
		t.Fatalf("boundOrder backing array shifted/reallocated across evictions: %p != %p", gotPtr, basePtr)
	}
	if len(st.boundOrder) != ttftMaxItemsPerSession || len(st.bound) != ttftMaxItemsPerSession {
		t.Fatalf("len(boundOrder)=%d len(bound)=%d, want %d", len(st.boundOrder), len(st.bound), ttftMaxItemsPerSession)
	}
	if _, ok := st.bound["item-000"]; ok {
		t.Fatal("evicted item-000 still in bound map")
	}
	lastKey := fmt.Sprintf("item-%03d", ttftMaxItemsPerSession*4-1)
	if _, ok := st.bound[lastKey]; !ok {
		t.Fatalf("newest item %s missing from bound map", lastKey)
	}
}
