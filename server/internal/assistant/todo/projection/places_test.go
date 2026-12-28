package projection

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPlacesStepCounts(t *testing.T) {
	for _, canonicalLast := range []bool{false, true} {
		list := []Facts{
			{ID: "p", Project: "z"}, {ID: "p", Project: "z"},
			{ID: "child", PartOf: "p", Project: "a"},
			{ID: "quiet", Quiet: true, Project: "a"},
			{ID: "missing", PartOf: "absent", Project: "z"},
			{ID: "closed", Project: "gone"},
			{ID: "orphan", PartOf: "closed", Project: "a"},
			{ID: "todo_od_choice", PartOf: "p", Project: "a"},
			{ID: "self", PartOf: "self", Project: "z"},
			{ID: "working", PartOf: "p", Project: "gone"},
		}
		list[0].Canonical = &assistantwire.TodoDisplayState{}
		extra := 0
		if canonicalLast {
			list[0], list[1] = list[1], list[0]
			extra = 1
		}
		views := make([]assistantwire.TodoSummary, len(list))
		for i := range views {
			views[i].Section = assistantwire.TodoListSectionNeedsYou
		}
		views[0].Section = assistantwire.TodoListSectionWorking
		views[1].Section = assistantwire.TodoListSectionWaiting
		views[5].Phase = assistantwire.TodoPhaseDone
		views[5].Section = assistantwire.TodoListSectionDone
		views[9].Section = assistantwire.TodoListSectionWorking
		counts := assistantwire.TodoCounts{Open: 7 + extra, NeedsYou: 4 + extra, InProgress: 2}
		counts.Sections.Add(assistantwire.TodoListSectionWorking, 1)
		counts.Sections.Add(assistantwire.TodoListSectionWaiting, 1)
		counts.Sections.Add(assistantwire.TodoListSectionDone, 1)
		counts.Sections.Add(assistantwire.TodoListSectionNeedsYou, 5+extra)
		want := assistantwire.TodoPlaces{Counts: counts, Places: []assistantwire.TodoPlace{
			{ID: "all", Kind: assistantwire.TodoPlaceKindAll, NeedsYou: 4 + extra},
			{ID: "today", Kind: assistantwire.TodoPlaceKindToday},
			{ID: "upcoming", Kind: assistantwire.TodoPlaceKindUpcoming},
			{ID: "project:a", Kind: assistantwire.TodoPlaceKindProject, Project: "a", Title: "Alpha", NeedsYou: 2 + extra},
			{ID: "project:z", Kind: assistantwire.TodoPlaceKindProject, Project: "z", Title: "z", NeedsYou: 2},
		}}
		got := Places(list, views, map[string]string{"a": "Alpha"})
		if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(Counts(list, views), counts) {
			t.Fatalf("canonical last %t: got %+v, want %+v", canonicalLast, got, want)
		}
	}
}

func BenchmarkPlacesSteps(b *testing.B) {
	for _, steps := range []bool{false, true} {
		b.Run(fmt.Sprintf("steps=%t", steps), func(b *testing.B) {
			list := make([]Facts, 512)
			views := make([]assistantwire.TodoSummary, len(list))
			for i := range list {
				list[i].ID = fmt.Sprint(i)
				list[i].Project = "project"
				views[i].Section = assistantwire.TodoListSectionWorking
				if steps && i%2 != 0 {
					list[i].PartOf = list[i-1].ID
				}
			}
			want := len(list)
			if steps {
				want /= 2
			}
			b.ReportAllocs()
			for b.Loop() {
				if Places(list, views, nil).Counts.Open != want {
					b.Fatal("wrong open count")
				}
			}
		})
	}
}
