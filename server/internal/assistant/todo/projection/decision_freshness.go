package projection

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A decision due for recheck stays in its section. A separate live request, delivery
// approval or carried step still alerts the owner.
func (f *Facts) needsAttention(view assistantwire.TodoSummary) bool {
	if f.Quiet || view.Section != assistantwire.TodoListSectionNeedsYou {
		return false
	}
	if f.Freshness != assistantwire.TodoFreshnessRecheck || (view.Reason != assistantwire.TodoReasonOwnerDecides && view.Reason != assistantwire.TodoReasonCanWait) ||
		(f.Ask == nil && (f.Supervision == nil || f.Supervision.State != reviewNeedsUser)) || (f.Delivery != nil && f.Delivery.Owner) {
		return true
	}
	for _, ask := range view.Asks {
		if ask.Kind != assistantwire.OwnerAskKindDecision || ask.Home != assistantwire.OwnerAskHomeTodo {
			return true
		}
	}
	return false
}

// DecisionWaitingSince is when a row's owner wait began: the open ask's asked_at, the latest
// supervision review, else creation for a question-to-do. ok=false when the row does not wait on
// an owner decision.
func DecisionWaitingSince(f *Facts) (time.Time, bool) {
	if f.Ask != nil && !f.Ask.AskedAt.IsZero() {
		return f.Ask.AskedAt, true
	}
	if f.Supervision != nil {
		for i := len(f.Supervision.Reviews) - 1; i >= 0; i-- {
			if at := f.Supervision.Reviews[i].At; !at.IsZero() {
				return at, true
			}
		}
	}
	if f.AskTodo {
		return f.CreatedAt, true
	}
	return time.Time{}, false
}

func (f *Facts) SourceCheck() assistantwire.DecisionCheck {
	if f.Ask == nil {
		return assistantwire.DecisionCheck{}
	}
	return f.Ask.SourceCheck
}

// DecisionFreshnessAt is the shared DecisionFreshness over facts at now for an open owner decision.
// ok=false for a closed row or one that is not waiting on the owner.
func DecisionFreshnessAt(f *Facts, now time.Time) (assistantwire.TodoFreshnessGroup, string, bool) {
	if f.DoneAt != nil {
		return "", "", false
	}
	since, waiting := DecisionWaitingSince(f)
	if !waiting {
		return "", "", false
	}
	group, reason := f.SourceCheck().DecisionFreshness(f.LifecycleState, f.ExpiresAt, since, true, now)
	return group, reason, true
}

// DecisionFreshnessNextChange is the earliest future time the decision freshness group or reason can
// change for f, or zero when it cannot.
func DecisionFreshnessNextChange(f *Facts, now time.Time) time.Time {
	if f.DoneAt != nil {
		return time.Time{}
	}
	since, waiting := DecisionWaitingSince(f)
	return f.SourceCheck().DecisionFreshnessNextChange(f.LifecycleState, f.ExpiresAt, since, now, waiting)
}

// NextChangeBoundary combines the view's next change with the decision freshness boundary for task
// revisions: a revision is stale when either boundary passes.
func NextChangeBoundary(viewNext time.Time, f *Facts, now time.Time) time.Time {
	fresh := DecisionFreshnessNextChange(f, now)
	if viewNext.IsZero() {
		return fresh
	}
	if fresh.IsZero() || viewNext.Before(fresh) {
		return viewNext
	}
	return fresh
}
