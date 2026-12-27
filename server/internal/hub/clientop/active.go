package clientop

import "sync"

// ActiveOps tracks operation IDs that currently have a live executor or an in-progress orphan takeover
// inside this Hub process. Its zero value is ready for use.
type ActiveOps struct {
	mu        sync.Mutex
	active    map[string]int
	admitting map[string]struct{}
}

// Acquire marks id as actively executing in this process and returns an idempotent release callback.
func (a *ActiveOps) Acquire(id string) func() {
	a.mu.Lock()
	if a.active == nil {
		a.active = map[string]int{}
	}
	a.active[id]++
	a.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() { a.release(id) })
	}
}

// EnterAdmit reserves id for a single in-process orphan-takeover check if no local executor or peer
// admission already owns id. On success, callers must call either promote (atomically transitioning
// from admitting to active with zero concurrency gap and returning an idempotent release callback)
// or abort (dropping the reservation when takeover did not occur).
func (a *ActiveOps) EnterAdmit(id string) (promote func() func(), abort func(), ok bool) {
	a.mu.Lock()
	if a.active[id] > 0 {
		a.mu.Unlock()
		return nil, nil, false
	}
	if _, busy := a.admitting[id]; busy {
		a.mu.Unlock()
		return nil, nil, false
	}
	if a.admitting == nil {
		a.admitting = map[string]struct{}{}
	}
	a.admitting[id] = struct{}{}
	a.mu.Unlock()

	var done sync.Once
	var relOnce sync.Once
	promoted := false
	promote = func() func() {
		done.Do(func() {
			a.mu.Lock()
			delete(a.admitting, id)
			if a.active == nil {
				a.active = map[string]int{}
			}
			a.active[id]++
			a.mu.Unlock()
			promoted = true
		})
		if !promoted {
			return func() {}
		}
		return func() {
			relOnce.Do(func() { a.release(id) })
		}
	}
	abort = func() {
		done.Do(func() {
			a.mu.Lock()
			delete(a.admitting, id)
			a.mu.Unlock()
		})
	}
	return promote, abort, true
}

func (a *ActiveOps) release(id string) {
	a.mu.Lock()
	if n := a.active[id]; n <= 1 {
		delete(a.active, id)
	} else {
		a.active[id] = n - 1
	}
	a.mu.Unlock()
}
