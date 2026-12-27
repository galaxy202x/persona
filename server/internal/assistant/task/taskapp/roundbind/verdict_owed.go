package roundbind

import (
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// VerdictOvertaken reports that nothing follows any more from the verdict kept at judged, though what follows it was
// not done yet: the task is not open under a supervisor for this work any more (open: not closed, held or opened again
// since), new work began (sameWork), its ledger has another verdict (sameVerdict), another run began (was, now), or
// something came later, a review or a judgment (newer).
func VerdictOvertaken(judged time.Time, open, sameWork, sameVerdict bool, was, now *db.TodoRun, newer ...time.Time) bool {
	if !open || !sameWork || !sameVerdict || was != nil && (now == nil || *now != *was) {
		return true
	}
	for _, at := range newer {
		if at.After(judged) {
			return true
		}
	}
	return false
}
