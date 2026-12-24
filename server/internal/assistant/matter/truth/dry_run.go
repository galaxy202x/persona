package truth

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
)

// dryRunEvery is how often DryRun counts.
const dryRunEvery = 10 * time.Minute

// The classes DryRun counts by: why the task of a signal held back waits. A tree of tasks counts by the first of these
// that one of its tasks is in.
var classes = []string{"waits_for_owner_agent_closed", "waits_for_owner", "agent_closed", "parked", "other"}

// classOf is the class of a task by its supervision state, whether it waits for the owner, and whether nobody works on
// it any more. One with a question or a card of its own that is open counts as attended and is not asked about.
func classOf(state string, waits, gone bool) string {
	owner := waits || state == ownerwait.StateNeedsUser || state == ownerwait.StateUserCheck
	switch {
	case state == ownerwait.VerdictParked:
		return "parked"
	case owner && gone:
		return "waits_for_owner_agent_closed"
	case owner:
		return "waits_for_owner"
	case gone:
		return "agent_closed"
	}
	return "other"
}

// DryRun counts the Matters that a sweep takes for attended only because a signal was held back, and that would be told
// of as unattended without it. It logs the counts by class and tells nobody. The zero DryRun is ready to use.
type DryRun struct {
	next time.Time
	last []string
}

// Log counts after s was applied, once in ten minutes, and first ten minutes after the start, when the manager knows
// which Agents are gone. task tells of a to-do what classOf asks.
func (r *DryRun) Log(ctx context.Context, s *Sweep, st any, logf func(string, ...any), task func(id string) (state string, waits, gone bool)) {
	reader, ok := st.(interface {
		UnattendedMatters(ctx context.Context, seen, live []string) ([]string, error)
	})
	if r.next.IsZero() {
		r.next = s.now.Add(dryRunEvery)
	}
	if !ok || !s.complete || s.now.Before(r.next) {
		return
	}
	r.next = s.now.Add(dryRunEvery)
	roots, err := reader.UnattendedMatters(ctx, s.seen, s.busy)
	if err != nil {
		logf("INFO unattended tasks, dry run: not counted: %v", err)
		return
	}
	first := map[string]int{} // by root, the place of its class
	for id := range s.heldBack {
		at := slices.Index(classes, classOf(task(id)))
		if was, ok := first[s.roots[id]]; !ok || at < was {
			first[s.roots[id]] = at
		}
	}
	counts, fresh := make([]int, len(classes)), 0
	for _, root := range roots {
		at, held := first[root]
		if !held {
			at = len(classes) - 1
		}
		counts[at]++
		if !slices.Contains(r.last, root) {
			fresh++
		}
	}
	r.last = roots
	line := fmt.Sprintf("%d would be told of, %d of them not at the last count:", len(roots), fresh)
	for i, class := range classes {
		line += fmt.Sprintf(" %s=%d", class, counts[i])
	}
	logf("INFO unattended tasks, dry run, nothing sent: %s", line)
}
