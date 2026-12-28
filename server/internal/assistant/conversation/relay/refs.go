package relay

import (
	"slices"
	"sync"
)

// RefCounts are in-memory reservation counts a feature keeps beside the queues, keyed by receiver. The counts live in
// the relay book until the state itself moves here; these operations own the increment, decrement and clear rule so a
// feature does not edit the map directly. The locking methods take mu; the *Locked methods are for a caller that already
// holds mu (a compound critical section that also moves queues or routes).
type RefCounts struct {
	mu     sync.Locker
	counts *map[string]int
}

// NewRefCounts lends the map at counts, which mu guards, to the operations. A nil map is initialized on first use and
// written back through the pointer.
func NewRefCounts(mu sync.Locker, counts *map[string]int) RefCounts {
	return RefCounts{mu: mu, counts: counts}
}

func (r RefCounts) mapLocked() map[string]int {
	if *r.counts == nil {
		*r.counts = map[string]int{}
	}
	return *r.counts
}

// Acquire takes one reference for key and returns a once-guarded release that decrements or deletes at zero.
func (r RefCounts) Acquire(key string) func() {
	r.mu.Lock()
	r.AddLocked(key)
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() { r.Release(key) })
	}
}

// AddLocked takes one reference; the caller holds mu.
func (r RefCounts) AddLocked(key string) { r.mapLocked()[key]++ }

// Release drops one reference, deleting the key at zero.
func (r RefCounts) Release(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ReleaseLocked(key)
}

// ReleaseLocked drops one reference, deleting the key at zero; the caller holds mu.
func (r RefCounts) ReleaseLocked(key string) {
	m := r.mapLocked()
	if m[key] > 1 {
		m[key]--
	} else {
		delete(m, key)
	}
}

// SetLocked records exactly n references; n <= 0 clears the key; the caller holds mu.
func (r RefCounts) SetLocked(key string, n int) {
	if n <= 0 {
		delete(r.mapLocked(), key)
		return
	}
	r.mapLocked()[key] = n
}

// ClearLocked removes key; the caller holds mu.
func (r RefCounts) ClearLocked(key string) { delete(r.mapLocked(), key) }

// KeysLocked returns the positive keys, sorted; the caller holds mu.
func (r RefCounts) KeysLocked() []string {
	if *r.counts == nil {
		return nil
	}
	keys := make([]string, 0, len(*r.counts))
	for key, n := range *r.counts {
		if n > 0 {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}
