package relay

import (
	"sync"
	"testing"
)

func TestRefCountsAcquireRelease(t *testing.T) {
	var mu sync.Mutex
	m := map[string]int{}
	r := NewRefCounts(&mu, &m)
	rel1 := r.Acquire("a")
	rel2 := r.Acquire("a")
	mu.Lock()
	if got := m["a"]; got != 2 {
		t.Fatalf("count=%d want 2", got)
	}
	mu.Unlock()
	rel1()
	mu.Lock()
	if got := m["a"]; got != 1 {
		t.Fatalf("count=%d want 1", got)
	}
	mu.Unlock()
	rel1() // once-guarded: a duplicate release does not drop below one
	mu.Lock()
	if got := m["a"]; got != 1 {
		t.Fatalf("duplicate release changed count to %d", got)
	}
	mu.Unlock()
	rel2()
	mu.Lock()
	if _, ok := m["a"]; ok {
		mu.Unlock()
		t.Fatal("the key was not deleted at zero")
	}
	mu.Unlock()
}

func TestRefCountsNilMapFirstUse(t *testing.T) {
	var mu sync.Mutex
	var m map[string]int
	r := NewRefCounts(&mu, &m)
	r.AddLocked("a")
	mu.Lock()
	defer mu.Unlock()
	if m == nil || m["a"] != 1 {
		t.Fatalf("nil map not initialized on first use: %#v", m)
	}
}

func TestRefCountsLockedVariants(t *testing.T) {
	var mu sync.Mutex
	m := map[string]int{}
	r := NewRefCounts(&mu, &m)
	mu.Lock()
	r.AddLocked("a")
	r.AddLocked("a")
	r.ReleaseLocked("a")
	r.SetLocked("b", 2)
	keys := r.KeysLocked()
	r.SetLocked("a", 0)
	r.ClearLocked("b")
	mu.Unlock()
	if m["a"] != 0 {
		t.Fatalf("a=%d want cleared", m["a"])
	}
	if _, ok := m["b"]; ok {
		t.Fatalf("b not cleared: %#v", m)
	}
	if len(keys) != 2 || keys[0] != "a" || keys[1] != "b" {
		t.Fatalf("keys=%v", keys)
	}
}

func TestRefCountsReleaseLockedDeletesAtZero(t *testing.T) {
	var mu sync.Mutex
	m := map[string]int{"a": 1}
	r := NewRefCounts(&mu, &m)
	mu.Lock()
	r.ReleaseLocked("a")
	_, present := m["a"]
	mu.Unlock()
	if present {
		t.Fatal("the key was not deleted at zero")
	}
}
