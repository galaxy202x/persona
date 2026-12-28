package cardpolicy

import "time"

// CardWakeKeep is how long a card wake stays eligible for reconciliation after its message was sent.
const CardWakeKeep = 24 * time.Hour

// RoutedWakeAt is the occurrence time a routed wake is bound to: a routed card binds the held rung time, an ordinary
// one binds the routed-at time.
func RoutedWakeAt(cardRouted bool, routedAt, held time.Time) time.Time {
	if cardRouted {
		return held
	}
	return routedAt
}

// RoutedWakeRetires reports whether a stored wake is the exact occurrence the reviewer just released: not already
// done, not an owner answer, for the same chat and card, and bound to the route occurrence time.
func RoutedWakeRetires(done, owner bool, wakeTo, wakeCard string, wakeAt time.Time, to, card string, wantAt time.Time) bool {
	return !done && !owner && wakeTo == to && wakeCard == card && wakeAt.Equal(wantAt)
}

// WakeRecoverable reports whether an undone wake for this chat is still within the reconciliation window.
func WakeRecoverable(done bool, wakeTo, to string, at, now time.Time) bool {
	return !done && wakeTo == to && now.Sub(at) < CardWakeKeep
}
