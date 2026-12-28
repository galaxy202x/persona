package fleetstate

import "sync"

// Turn is whose turn it is at the stored rows of a manager's native Codex questions: the first save of the cards a
// listing just brought, or a pass that ends the cards whose session is over. The two take turns because the end is
// stored as cancelled with no answer, and saving a card reopens such a row of the same occurrence, as it must for a
// card its node lists again after a restart: an end that fell between a save's check that the card is still
// pending and its write would be undone in the store. A pass reads what it knows of the sessions once it has its
// turn, not before: a session can be restored while the pass waits. The turn is not the manager's card lock, which
// the save never holds.
//
// The zero Turn is free. Those who wait get the turn in the order they came, so a taker that gives it back and
// takes it again goes after everyone who waited meanwhile. It is a channel and not a mutex so that a pass waiting
// for its turn is blocked as testing/synctest sees it: the session-over check places an end exactly there.
type Turn struct {
	once sync.Once
	held chan struct{}
}

// Take waits for the turn and returns what gives it back.
func (t *Turn) Take() (release func()) {
	t.once.Do(func() { t.held = make(chan struct{}, 1) })
	t.held <- struct{}{}
	return func() { <-t.held }
}
