package livesnapshot

import (
	"cmp"
	"maps"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/prompts"
)

// AskRotation orders an asker's source checks by last offer. This is delivery
// state only: an offer never counts as a check. A restart may repeat a batch.
type AskRotation struct {
	mu      sync.Mutex
	turn    uint64
	offered map[string]uint64
}

// AskedIDs names every question the full cache owns, including the ones
// outside this turn's bounded window.
func AskedIDs(all []prompts.SnapshotAsked) map[string]bool {
	ids := make(map[string]bool, len(all))
	for _, a := range all {
		ids[a.TodoID] = true
	}
	return ids
}

// Retain runs on the complete cache read, before any viewer filters it.
func (r *AskRotation) Retain(all []prompts.SnapshotAsked) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.offered) == 0 {
		return
	}
	live := AskedIDs(all)
	maps.DeleteFunc(r.offered, func(id string, _ uint64) bool { return !live[id] })
}

// Select runs after privacy filtering, before truncation.
func (r *AskRotation) Select(s *prompts.Snapshot, machine, self string, limit int, outward bool) {
	r.SelectForRound(s, machine, self, limit, outward, nil)
}

// SelectForRound shares the existing budget with verified predecessor checks.
// They never become Mine: reply routing and closing rights stay with the asker.
func (r *AskRotation) SelectForRound(s *prompts.Snapshot, machine, self string, limit int, outward bool, inherited map[string]bool) {
	lines := MarkAskedBy(s.Asked, machine, self)
	var due []int
	for i, a := range lines {
		if !outward && a.NeedsRecheck && (a.Mine || inherited[a.TodoID]) {
			due = append(due, i)
		}
		lines[i].NeedsRecheck = false
	}
	if limit <= 0 {
		limit = len(lines)
	}
	if len(due) > 0 {
		r.offer(lines, due, limit)
	}
	s.Asked, s.AskedTotal = prompts.SelectSnapshotAsked(lines, limit)
}

func (r *AskRotation) offer(lines []prompts.SnapshotAsked, due []int, limit int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.offered == nil {
		r.offered = map[string]uint64{}
	}
	r.turn++
	// Newly due questions join behind those still waiting for their first
	// slot, even when new questions arrive faster than the asker checks them.
	for _, i := range due {
		id := lines[i].TodoID
		if _, ok := r.offered[id]; !ok {
			r.offered[id] = r.turn
		}
	}
	slices.SortStableFunc(due, func(i, j int) int {
		a, b := lines[i], lines[j]
		return cmp.Or(cmp.Compare(r.offered[a.TodoID], r.offered[b.TodoID]), a.At.Compare(b.At), cmp.Compare(a.TodoID, b.TodoID))
	})
	r.turn++
	for _, i := range due[:min(prompts.AskRecheckSlots, limit, len(due))] {
		lines[i].NeedsRecheck = true
		r.offered[lines[i].TodoID] = r.turn
	}
}
