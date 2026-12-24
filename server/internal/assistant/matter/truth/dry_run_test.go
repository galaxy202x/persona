package truth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
)

// trees is a database that says which trees the check would newly find with nothing live: one it found so already, at the
// last ReconcileMatters, is not new. A to-do that roots does not name is a tree of its own.
type trees struct {
	capture
	roots map[string]string
	fail  error
	reads int
}

func (r *trees) UnattendedMatters(_ context.Context, seen, live []string) ([]string, error) {
	r.reads++
	kept, attended := map[string]bool{}, map[string]bool{}
	for _, id := range seen {
		root := cmp.Or(r.roots[id], id)
		kept[root], attended[root] = kept[root] || slices.Contains(live, id), attended[root] || slices.Contains(r.live, id)
	}
	return slices.DeleteFunc(slices.Sorted(maps.Keys(kept)), func(root string) bool { return kept[root] || !attended[root] }), r.fail
}

// A signal held back keeps its task attended, as one that waits does. The dry run counts the tasks that nothing else
// keeps so, by why they wait, once in ten minutes, and says how many of them it had not counted before.
func TestDryRunCountsWhatASignalHeldBackHides(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	type task struct {
		state       string
		waits, gone bool
	}
	tasks := map[string]task{
		"checked": {state: ownerwait.StateUserCheck, gone: true}, "decides": {state: ownerwait.StateNeedsUser}, "asked": {waits: true, gone: true},
		"closed": {gone: true}, "parked": {state: ownerwait.VerdictParked, gone: true}, "spoken to": {}, "works": {gone: true},
	}
	partOf := map[string]string{}
	var lines []string
	var run DryRun
	pass := func(db *trees, at time.Time, held ...string) {
		t.Helper()
		back, roots := map[string]bool{}, map[string]string{}
		for id := range tasks {
			roots[id] = cmp.Or(partOf[id], id)
		}
		for _, id := range held {
			back[id] = true
		}
		s := NewSweep(Read(t.Context(), scan(func(*Projection) {})), at).WithMatterRoots(roots).WithHeldBack(back)
		for id := range tasks {
			s.Observe(id, id == "works", time.Time{}, nil)
		}
		if err := s.Apply(t.Context(), db, "main", func(id, kind, _, _ string) { t.Errorf("told of %s: %s", id, kind) }); err != nil {
			t.Fatal(err)
		}
		if slices.Sort(db.live); !slices.Equal(db.live, slices.Compact(slices.Sorted(slices.Values(append(held, "works"))))) {
			t.Errorf("live %q with %q held back", db.live, held)
		}
		run.Log(t.Context(), s, db, func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }, func(id string) (string, bool, bool) {
			return tasks[id].state, tasks[id].waits, tasks[id].gone
		})
	}
	all := []string{"asked", "checked", "closed", "decides", "parked", "spoken to", "works"}
	early := &trees{}
	pass(early, now, all...)
	pass(early, now.Add(10*time.Minute-time.Second), all...)
	pass(&trees{}, now.Add(10*time.Minute), all...)
	pass(early, now.Add(20*time.Minute-time.Second), all...)
	if early.reads != 0 {
		t.Error("counted before its time")
	}
	pass(&trees{fail: errors.New("unavailable")}, now.Add(20*time.Minute), all...)
	partOf["asked"] = "tree" // two tasks of one tree, one that waits for the owner with its Agent gone and one spoken to
	tasks = map[string]task{"asked": tasks["asked"], "tree": {}, "new": {}, "works": {}}
	pass(&trees{roots: partOf}, now.Add(30*time.Minute), "asked", "tree", "new")
	want := []string{
		"INFO unattended tasks, dry run, nothing sent: 6 would be told of, 6 of them not at the last count: waits_for_owner_agent_closed=2 waits_for_owner=1 agent_closed=1 parked=1 other=1",
		"INFO unattended tasks, dry run: not counted: unavailable",
		"INFO unattended tasks, dry run, nothing sent: 2 would be told of, 2 of them not at the last count: waits_for_owner_agent_closed=1 waits_for_owner=0 agent_closed=0 parked=0 other=1",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("lines\n%q\nwant\n%q", lines, want)
	}
}

// Whatever works, waits and is held back, and however the tasks hang together: a task counts as attended if it works or a
// signal of it was held back, and the dry run counts each tree that only a signal held back keeps attended, once.
func TestDryRunCountsEachTreeOnlyASignalKeepsOnce(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	states := []string{"", ownerwait.StateNeedsUser, ownerwait.StateUserCheck, ownerwait.StatePendingReview, ownerwait.VerdictParked}
	rapid.Check(t, func(r *rapid.T) {
		roots, back, works := map[string]string{}, map[string]bool{}, map[string]bool{}
		treeWorks, treeBack := map[string]bool{}, map[string]bool{}
		state, waits, gone := map[string]string{}, map[string]bool{}, map[string]bool{}
		for i := range rapid.IntRange(0, 12).Draw(r, "tasks") {
			id := fmt.Sprintf("task_%02d", i)
			roots[id] = fmt.Sprintf("task_%02d", rapid.IntRange(0, i).Draw(r, "tree"))
			if root := roots[roots[id]]; root != "" {
				roots[id] = root
			}
			works[id], back[id] = rapid.Bool().Draw(r, "works"), rapid.Bool().Draw(r, "held back")
			state[id], waits[id], gone[id] = rapid.SampledFrom(states).Draw(r, "state"), rapid.Bool().Draw(r, "waits"), rapid.Bool().Draw(r, "gone")
			treeWorks[roots[id]], treeBack[roots[id]] = treeWorks[roots[id]] || works[id], treeBack[roots[id]] || back[id]
		}
		s := NewSweep(Read(t.Context(), scan(func(*Projection) {})), now).WithMatterRoots(roots).WithHeldBack(back)
		var attended []string
		for id := range roots {
			s.Observe(id, works[id], time.Time{}, nil)
			if works[id] || back[id] {
				attended = append(attended, id)
			}
		}
		db := &trees{roots: roots}
		if err := s.Apply(t.Context(), db, "main", func(string, string, string, string) {}); err != nil {
			r.Fatal(err)
		}
		slices.Sort(attended)
		if live := slices.Sorted(slices.Values(db.live)); !slices.Equal(live, attended) {
			r.Fatalf("live %q, want %q", live, attended)
		}
		var line string
		run := DryRun{next: now}
		run.Log(t.Context(), s, db, func(format string, args ...any) { line = fmt.Sprintf(format, args...) }, func(id string) (string, bool, bool) {
			return state[id], waits[id], gone[id]
		})
		var told, fresh, sum int
		n := make([]int, len(classes))
		if _, err := fmt.Sscanf(line, "INFO unattended tasks, dry run, nothing sent: %d would be told of, %d of them not at the last count: "+
			"waits_for_owner_agent_closed=%d waits_for_owner=%d agent_closed=%d parked=%d other=%d", &told, &fresh, &n[0], &n[1], &n[2], &n[3], &n[4]); err != nil {
			r.Fatalf("%q: %v", line, err)
		}
		for _, c := range n {
			sum += c
		}
		want := 0
		for root := range treeBack {
			if treeBack[root] && !treeWorks[root] {
				want++
			}
		}
		if told != want || sum != want || fresh != want {
			r.Fatalf("%q: want %d trees", line, want)
		}
	})
}
