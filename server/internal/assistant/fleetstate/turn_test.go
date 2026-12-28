package fleetstate

import (
	"strings"
	"testing"
	"testing/synctest"
)

// One holder at a time, the zero Turn is free, and a holder that gives the turn back and takes it again goes after
// everyone who waited meanwhile, in the order they came.
func TestTurnGoesToThoseWhoWaitedInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var turn Turn
		var order []string
		release := turn.Take()
		done := make(chan struct{}, 2)
		for _, name := range []string{"first waiter", "second waiter"} {
			go func() {
				defer turn.Take()()
				order = append(order, name)
				done <- struct{}{}
			}()
			synctest.Wait() // it waits for the turn before the next one comes
		}
		if len(order) != 0 {
			t.Fatalf("%v went ahead while the turn was held", order)
		}
		order = append(order, "holder")
		release()
		again := turn.Take() // after both waiters
		order = append(order, "holder again")
		again()
		<-done
		<-done
		if got, want := strings.Join(order, ", "), "holder, first waiter, second waiter, holder again"; got != want {
			t.Errorf("the turn went %q, want %q", got, want)
		}
	})
}
