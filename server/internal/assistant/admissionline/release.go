package admissionline

import "sync"

// ReleaseOnce releases the admission claim currently held in a start's
// release slot. The slot is read under mu at release time, so a claim acquired
// after the guard is installed is still covered. A call while the slot is empty
// does not spend the guard: it leaves the slot ready for a claim installed
// later. Concurrent and repeated calls take the slot atomically, so the held
// claim release runs at most once, and the release func runs outside the lock.
type ReleaseOnce struct {
	mu   sync.Mutex
	slot *func()
}

// NewReleaseOnce guards the release func stored at slot.
func NewReleaseOnce(slot *func()) *ReleaseOnce {
	return &ReleaseOnce{slot: slot}
}

// Release takes and clears the current slot when it holds a claim. Releasing
// while the slot is empty is a no-op that does not consume the guard.
func (g *ReleaseOnce) Release() {
	if g == nil || g.slot == nil {
		return
	}
	g.mu.Lock()
	release := *g.slot
	if release == nil {
		g.mu.Unlock()
		return
	}
	*g.slot = nil
	g.mu.Unlock()
	release()
}
