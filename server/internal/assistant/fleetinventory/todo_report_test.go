package fleetinventory_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTodoReportBuilder(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	link := func(machine, session, id string) assistantwire.TodoLink {
		return assistantwire.TodoLink{MachineID: machine, SessionID: session, TodoID: id}
	}
	var none fleetinventory.TodoReportBuilder
	if r := none.Report(nil, nil); r.Links == nil || len(r.Links)+len(r.Completed)+len(r.Quiet) != 0 {
		t.Fatalf("no to-do: %+v", r)
	}
	var b fleetinventory.TodoReportBuilder
	b.Open(link("mini", "s1", "t1"))
	b.Open(link("box", "s2", "t2"))
	b.Closed(link("box", "s9", "t3"), at)
	b.Closed(link("box", "s9", "t4"), at.Add(time.Hour)) // closed later
	b.Closed(link("box", "s9", "t5"), at)
	b.Closed(link("box", "s1", "t7"), at)
	b.Closed(link("box", "s1", "t8"), at) // at the same time: the greater id, whichever comes first
	b.Closed(link("box", "s1", "t6"), at)
	origins := map[string]proto.WorkState{"chat": {Running: 1}}
	r := b.Report(origins, map[[2]string]bool{{"mini", "q"}: true, {"box", "q"}: true})
	want := &assistantwire.TodoReport{
		Links:     []assistantwire.TodoLink{link("box", "s2", "t2"), link("mini", "s1", "t1")},
		Completed: []assistantwire.TodoLink{link("box", "s1", "t8"), link("box", "s9", "t4")},
		Quiet:     []assistantwire.SessionRef{{MachineID: "box", SessionID: "q"}, {MachineID: "mini", SessionID: "q"}},
		Origins:   origins,
	}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("report\n got %+v\nwant %+v", r, want)
	}
	made := at.Add(time.Minute + time.Nanosecond)
	for _, c := range []struct {
		on   []time.Time
		made time.Time
		want time.Time
	}{{[]time.Time{at, at.Add(time.Second), at}, made, at.Add(time.Second)}, {nil, made, made}, {nil, time.Time{}, time.Time{}}} {
		if got := fleetinventory.LinkedAt(slices.Values(c.on), c.made); !got.Equal(c.want) {
			t.Errorf("linked at %v made %v: %v, want %v", c.on, c.made, got, c.want)
		}
	}
	rows := fleetinventory.BySession([]proto.Session{{MachineID: "box", SessionID: "s1", Title: "one"}})
	if fleetinventory.BySession(nil) != nil || rows[[2]string{"box", "s1"}].Title != "one" {
		t.Errorf("sessions by computer and id: %v", rows)
	}
}

func TestTaskSpaceRootsAndReportSessions(t *testing.T) {
	for _, only := range []string{"", "worker"} {
		roots := fleetinventory.NewTaskSpaceRoots("box", only)
		roots.Record("box", "worker", "worker", "child", "old", true)
		roots.Record("box", "worker", "worker", "child", "open", false)
		roots.Record("box", "worker", "leader", "closed", "", true)
		roots.Record("other", "worker", "leader", "foreign", "", false)
		roots.Record("box", "worker", "review", "review", "", false)
		roots.Record("box", "leader", "leader", "closed", "", true)
		if got := roots.Root("worker"); got != "open" {
			t.Fatalf("worker root = %q", got)
		}
		if (roots.Root("leader") == "closed") != (only == "") {
			t.Fatalf("unexpected resume scope for %q", only)
		}
	}
	rows := fleetinventory.IndexReportSessions(map[string][]proto.Session{
		"left":  {{SessionID: "same", Title: "first"}},
		"right": {{SessionID: "same", Title: "second"}},
	})
	if row, ok := rows.Lookup("right", "same"); !ok || row.Title != "second" || row.MachineID != "right" {
		t.Fatal("report lookup crossed machine boundaries")
	}
	if _, ok := rows.Lookup("unknown", "same"); ok {
		t.Fatal("unknown machine matched")
	}
}
