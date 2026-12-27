package clientop

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestActiveOpsEnterAdmitBlocksDuplicateAndActive(t *testing.T) {
	var ops ActiveOps
	const id = "11111111-1111-1111-1111-111111111111"

	// Acquire blocks EnterAdmit until released.
	rel := ops.Acquire(id)
	if _, _, ok := ops.EnterAdmit(id); ok {
		t.Fatal("EnterAdmit succeeded while id is active")
	}
	rel()
	rel() // idempotent

	// Only one concurrent EnterAdmit may win; promote transitions directly to active with zero gap.
	const workers = 16
	start := make(chan struct{})
	var wins atomic.Int32
	var promotedRelease func()
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			<-start
			promote, abort, ok := ops.EnterAdmit(id)
			if !ok {
				return
			}
			wins.Add(1)
			promotedRelease = promote()
			abort() // no-op after promote
		}()
	}
	close(start)
	wg.Wait()
	if got := wins.Load(); got != 1 {
		t.Fatalf("concurrent EnterAdmit wins = %d, want 1", got)
	}
	if _, _, ok := ops.EnterAdmit(id); ok {
		t.Fatal("EnterAdmit succeeded after promote while executor is active")
	}
	promotedRelease()
	promotedRelease() // idempotent

	// Abort frees the admitting slot when takeover fails.
	_, abort, ok := ops.EnterAdmit(id)
	if !ok {
		t.Fatal("EnterAdmit failed after release")
	}
	if _, _, dup := ops.EnterAdmit(id); dup {
		t.Fatal("EnterAdmit succeeded while peer admission is in flight")
	}
	abort()
	abort() // idempotent
	promote, _, ok := ops.EnterAdmit(id)
	if !ok {
		t.Fatal("EnterAdmit failed after abort")
	}
	promote()()
}

func TestActiveOpsPromoteAfterAbortDoesNotDecrementActive(t *testing.T) {
	var ops ActiveOps
	const id = "22222222-2222-2222-2222-222222222222"

	promote, abort, ok := ops.EnterAdmit(id)
	if !ok {
		t.Fatal("EnterAdmit failed")
	}
	abort()

	// Another holder legitimately acquires id after abort cleared the admission slot.
	holderRelease := ops.Acquire(id)
	defer holderRelease()

	// Calling promote() and its returned release callback after abort() must be a no-op
	// and must not decrement or clear the live holder's active reference.
	staleRelease := promote()
	staleRelease()

	if _, _, dup := ops.EnterAdmit(id); dup {
		t.Fatal("stale promote() release after abort() cleared live active holder")
	}
}
