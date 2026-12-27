package admissionline

import (
	"sync"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

func TestReleaseOnceInvokesSlotExactlyOnceAndClears(t *testing.T) {
	calls := 0
	slot := func() { calls++ }
	guard := NewReleaseOnce(&slot)

	guard.Release()
	guard.Release()
	guard.Release()

	if calls != 1 {
		t.Fatalf("release calls = %d, want 1", calls)
	}
	if slot != nil {
		t.Fatal("slot must be cleared after release")
	}
}

func TestReleaseOnceCoversClaimAcquiredAfterInstall(t *testing.T) {
	var slot func()
	guard := NewReleaseOnce(&slot)

	calls := 0
	slot = func() { calls++ } // claim acquired after the guard was installed
	guard.Release()
	guard.Release()

	if calls != 1 {
		t.Fatalf("release calls = %d, want 1", calls)
	}
	if slot != nil {
		t.Fatal("slot must be cleared after release")
	}
}

func TestReleaseOnceNilSlotIsSafe(t *testing.T) {
	var slot func()
	guard := NewReleaseOnce(&slot)
	guard.Release() // must not panic
	if slot != nil {
		t.Fatal("nil slot must stay nil")
	}
}

// TestReleaseOnceKeepsClaimBalanced models a start's exit paths: the entry
// defer and the terminal closure may each release the claim in any order and
// any number of times. The underlying machine/direction claim must be counted
// down exactly once and never go negative.
func TestReleaseOnceKeepsClaimBalancedUnderExitSequences(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		acquired := rapid.Bool().Draw(rt, "acquired")
		acquireLate := rapid.Bool().Draw(rt, "acquire_late")
		handlers := rapid.IntRange(1, 6).Draw(rt, "exit_handlers")

		var slot func()
		machineClaims := 0
		released := 0
		if acquired && !acquireLate {
			machineClaims = 1
			slot = func() {
				released++
				if machineClaims > 0 {
					machineClaims--
				}
			}
		}
		guard := NewReleaseOnce(&slot)
		if acquired && acquireLate {
			machineClaims = 1
			slot = func() {
				released++
				if machineClaims > 0 {
					machineClaims--
				}
			}
		}

		// Arbitrary early exits before the function-end defer.
		for i := 0; i < handlers; i++ {
			if rapid.Bool().Draw(rt, "call_release") {
				guard.Release()
			}
		}
		guard.Release() // the entry defer always runs
		guard.Release() // a later owner's duplicate call must not double-release

		if acquired {
			if released != 1 {
				rt.Fatalf("release calls = %d, want exactly 1", released)
			}
			if machineClaims != 0 {
				rt.Fatalf("machine claims = %d, want 0", machineClaims)
			}
		} else if released != 0 {
			rt.Fatalf("release calls = %d without a claim, want 0", released)
		}
	})
}

// TestReleaseOnceEmptySlotReleaseDoesNotConsumeGuard covers the ordering gap:
// an exit path may run before the claim is installed. That empty-slot release
// must leave the guard usable for the claim acquired later.
func TestReleaseOnceEmptySlotReleaseDoesNotConsumeGuard(t *testing.T) {
	var slot func()
	guard := NewReleaseOnce(&slot)

	guard.Release()
	guard.Release() // empty slot: neither call may spend the guard

	calls := 0
	slot = func() { calls++ } // claim installed after the early releases
	guard.Release()
	guard.Release()

	if calls != 1 {
		t.Fatalf("release calls = %d, want exactly 1 after late claim", calls)
	}
	if slot != nil {
		t.Fatal("slot must be cleared after the claim release")
	}
}

// TestReleaseOnceConcurrentReleasesInvokeSlotOnce runs Release from many
// goroutines at once; exactly one takes the claim and it is cleared first.
func TestReleaseOnceConcurrentReleasesInvokeSlotOnce(t *testing.T) {
	var calls int32
	slot := func() { atomic.AddInt32(&calls, 1) }
	guard := NewReleaseOnce(&slot)

	const n = 64
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			guard.Release()
		}()
	}
	wg.Wait()

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("release calls = %d under concurrent Release, want 1", got)
	}
	if slot != nil {
		t.Fatal("slot must be cleared after concurrent release")
	}
}

// TestReleaseOnceEarlyEmptyReleasesThenConcurrentReleaseProperty draws the
// number of early empty-slot releases and later repeated/concurrent releases:
// the early calls never consume the guard, and the installed claim is released
// exactly once however the later calls interleave.
func TestReleaseOnceEarlyEmptyReleasesThenConcurrentReleaseProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		earlyCalls := rapid.IntRange(0, 5).Draw(rt, "early_empty_releases")
		lateCalls := rapid.IntRange(1, 8).Draw(rt, "late_releases")
		concurrentCalls := rapid.IntRange(1, 32).Draw(rt, "concurrent_releases")

		var slot func()
		guard := NewReleaseOnce(&slot)

		for i := 0; i < earlyCalls; i++ {
			guard.Release() // slot still empty
		}

		calls := int32(0)
		claims := 1
		slot = func() {
			atomic.AddInt32(&calls, 1)
			claims--
		}

		for i := 0; i < lateCalls; i++ {
			guard.Release()
		}
		if got := atomic.LoadInt32(&calls); got != 1 {
			rt.Fatalf("sequential release calls = %d, want 1", got)
		}

		var wg sync.WaitGroup
		for i := 0; i < concurrentCalls; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				guard.Release()
			}()
		}
		wg.Wait()

		if got := atomic.LoadInt32(&calls); got != 1 {
			rt.Fatalf("total release calls = %d after concurrent wave, want 1", got)
		}
		if claims != 0 {
			rt.Fatalf("unreleased claims = %d, want 0", claims)
		}
		if slot != nil {
			rt.Fatal("slot must be cleared")
		}
	})
}
