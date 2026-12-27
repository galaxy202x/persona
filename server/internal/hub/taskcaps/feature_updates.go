package taskcaps

import (
	"cmp"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// FeaturesChanged is the event that replaces the features of a client's hello. A client that declares it, in
// ?features= or client_hello, is sent it when a manager connects, leaves or changes what it offers.
const FeaturesChanged = "features_changed"

// featuresDelay merges changes that come close together, such as a manager's hello and its extension report.
const featuresDelay = 250 * time.Millisecond

// featuresRetry is how many delays (3 s) pass before a push that could not read the state is tried again.
const featuresRetry = 12

// ToldFeatures is what one connection was last told of the hub's features. The zero value was told nothing.
type ToldFeatures struct {
	features []string
	owner    assistantwire.UIPlacementOwnerRef
}

// Update records what the connection should know now, and returns the event that tells it: nil when it knows already.
func (t *ToldFeatures) Update(features []string, owner assistantwire.UIPlacementOwnerRef) []byte {
	if t.owner == owner && slices.Equal(t.features, features) {
		return nil
	}
	t.features, t.owner = features, owner
	b, _ := json.Marshal(struct { // strings only: it cannot fail
		Type     string                            `json:"type"`
		Features []string                          `json:"features"`
		Owner    assistantwire.UIPlacementOwnerRef `json:"ui_placements_owner,omitzero"`
	}{FeaturesChanged, features, owner})
	return b
}

// FeatureNotifier merges changes into one push. Its zero value is ready to use.
type FeatureNotifier struct {
	mu    sync.Mutex
	delay time.Duration
	busy  bool // a push is due or running
	again bool // something changed since the state was last read
}

// SetDelay overrides featuresDelay (tests).
func (n *FeatureNotifier) SetDelay(d time.Duration) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.delay = d
}

// Changed runs push once the delay is over, for this change and those that follow within it. Pushes never overlap, and
// a change made while one runs gets another, so the last push always sees the last state. A push that says false could
// not read it and is tried again until it can; at most one is ever due.
func (n *FeatureNotifier) Changed(push func() bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.again = true
	if !n.busy {
		n.busy = true
		n.scheduleLocked(push, 1)
	}
}

func (n *FeatureNotifier) scheduleLocked(push func() bool, delays time.Duration) {
	time.AfterFunc(delays*cmp.Or(n.delay, featuresDelay), func() {
		n.mu.Lock()
		n.again = false // before push reads the state
		n.mu.Unlock()
		pushed := push()
		n.mu.Lock()
		defer n.mu.Unlock()
		switch {
		case n.again:
			n.scheduleLocked(push, 1)
		case !pushed:
			n.scheduleLocked(push, featuresRetry)
		default:
			n.busy = false
		}
	})
}
