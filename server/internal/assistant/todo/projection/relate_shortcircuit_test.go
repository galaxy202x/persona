package projection

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Materialize rows only for fixtures that inspect a related slice directly.
func relate(list []Facts) []Facts {
	rows := relateAt(list, time.Time{})
	out := make([]Facts, len(list))
	for i := range list {
		out[i] = *rows.at(i)
	}
	return out
}

func TestRelateAtShortCircuitMatchesFullSemantics(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	doneAt := now.Add(-30 * 24 * time.Hour)
	list := make([]Facts, 100)
	for i := range list {
		list[i] = Facts{
			ID:        "todo_" + string(rune('a'+i%26)) + "_" + time.Duration(i).String(),
			Title:     "Closed task",
			CreatedAt: doneAt.Add(-time.Hour),
			UpdatedAt: doneAt,
			DoneAt:    &doneAt,
		}
	}
	// No failed starts, no PartOf, no parked interactions: relateAt returns without unnecessary work.
	related := relateAt(list, now)
	if len(related.list) != len(list) || len(related.changed) != 0 {
		t.Fatalf("got %d rows and %d edits, want %d unchanged rows", len(related.list), len(related.changed), len(list))
	}
	if targets := SupersededTargetsAt(list, now); len(targets) != 0 {
		t.Fatalf("SupersededTargetsAt = %v, want empty", targets)
	}
	var visited int
	VisitReadRows(list, now, false, func(i int, view assistantwire.TodoSummary, _ *assistantwire.TodoWait, _ string, _ assistantwire.TodoBlockerID) {
		if view.Phase != assistantwire.TodoPhaseDone {
			t.Fatalf("row %d phase = %q, want done", i, view.Phase)
		}
		visited++
	}, nil)
	if visited != len(list) {
		t.Fatalf("visited = %d, want %d", visited, len(list))
	}

	// With a failed start + replacement + child step, full relation still resolves both.
	parent := Facts{ID: "parent", Title: "Parent task", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour)}
	child := Facts{ID: "child", Title: "Child step", PartOf: "parent", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Minute), DoneAt: &doneAt}
	failed := Facts{ID: "failed", Title: "Deploy release #4242", StartError: "boom", CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)}
	cover := Facts{ID: "cover", Title: "Deploy release #4242", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Hour)}
	rel := relateAt([]Facts{parent, child, failed, cover}, now)
	if steps := rel.at(0).Steps; len(steps) != 1 || steps[0].ID != "child" {
		t.Fatalf("parent steps = %+v, want [child]", steps)
	}
	if f := rel.at(2); !f.Superseded || f.SupersededBy != "cover" {
		t.Fatalf("failed start not superseded: %+v", f)
	}
}

func TestRelateAtSparseNestedSteps(t *testing.T) {
	fixture := func() []Facts {
		return []Facts{
			{ID: "root", Steps: []Facts{{ID: "stale"}}},
			{ID: "middle", PartOf: "root", Canonical: idleRecord()},
			{ID: "failed", PartOf: "middle", Title: "Deploy build #4242", StartError: "failed"},
			{ID: "cover", Title: "Retry build #4242"},
			{ID: "again", PartOf: "root", Superseded: true, SupersededBy: "old", SupersededByTitle: "Old",
				Agents: []Agent{{SessionID: "prior"}}},
			{ID: "todo_od_external", PartOf: "root"},
			{ID: "unrelated", Steps: []Facts{{ID: "existing"}}},
			{ID: "leaf", PartOf: "again"},
		}
	}
	list, want := fixture(), fixture()
	want[2].Superseded, want[2].SupersededBy, want[2].SupersededByTitle = true, "cover", want[3].Title
	want[4].Superseded, want[4].SupersededBy, want[4].SupersededByTitle = false, "", ""
	want[1].Steps = []Facts{want[2]}
	want[0].Steps = []Facts{want[4], want[1]}
	// The retry also gains steps, but as a non-canonical child it carries none.
	want[4].Steps = []Facts{want[7]}
	rows := relateAt(list, testNow)
	for i := range want {
		if !reflect.DeepEqual(*rows.at(i), want[i]) {
			t.Errorf("row %s = %+v, want %+v", list[i].ID, rows.at(i), want[i])
		}
	}
	if len(rows.changed) != 4 || rows.at(6) != &list[6] {
		t.Error("expected copies only for the three parents and failed start")
	}
	rows.at(0).Steps[1].Steps[0].Title = "changed"
	if rows.at(1).Steps[0].Title != list[2].Title {
		t.Error("nested steps shared between roots")
	}
	ViewsAndWaits(list, testNow)
	if !reflect.DeepEqual(list, fixture()) {
		t.Error("projection mutated caller facts")
	}
}
