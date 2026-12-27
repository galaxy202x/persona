package knowledge

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
)

// The existing archive lane tries failed pulls at the next eligible round.
// Retry state is local: the first round after a restart already polls every source.
type pullRetry struct {
	after time.Time
	delay time.Duration
}

func (r pullRetry) ready(now time.Time) bool { return !now.Before(r.after) }

func (r pullRetry) failed() pullRetry {
	delay := min(8*time.Minute, max(kbChangedFloor, 2*r.delay))
	return pullRetry{after: time.Now().Add(delay), delay: delay}
}

type pullFailures map[string]pullRetry

func (f *pullFailures) fail(id string) {
	if *f == nil {
		*f = make(pullFailures)
	}
	(*f)[id] = (*f)[id].failed()
}

func (f pullFailures) due(now time.Time) bool {
	for _, retry := range f {
		if retry.ready(now) {
			return true
		}
	}
	return false
}

// Only a normal poll or a change kick should bring healthy sources forward.
// A retry still enumerates the current sources: a disabled one is never read.
func (s *Component) collectDueItems(ctx context.Context, e *kb.Engine, r *Rounds) {
	now := time.Now()
	if r.itemListing.ready(now) {
		full := s.kbItemsDue(r.items)
		if full || r.itemFailures.due(now) {
			s.collectItems(ctx, e, r, full)
			return
		}
	}
	if r.tagMore {
		r.tagMore = s.kbTagItems(ctx, e, r.tagMore)
	}
}
