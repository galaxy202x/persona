package fleetinventory_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestChangedMachines(t *testing.T) {
	base := assistantwire.SessionView{MachineID: "mac", SessionID: "chat"}
	old := map[string]assistantwire.SessionView{base.SessionID: base}
	for _, tc := range []struct {
		name   string
		change func(*assistantwire.SessionView)
	}{
		{"title", func(v *assistantwire.SessionView) { v.Title = "Renamed" }},
		{"archive", func(v *assistantwire.SessionView) { v.Archived = true }},
		{"tags", func(v *assistantwire.SessionView) { v.Tags = []string{"work"} }},
		{"origin", func(v *assistantwire.SessionView) { v.Origin = "inbox" }},
		{"origin reference", func(v *assistantwire.SessionView) { v.OriginRef = "mail:1" }},
		{"opener", func(v *assistantwire.SessionView) { v.OpenedBy = "calendar" }},
		{"queued", func(v *assistantwire.SessionView) { v.Queued = []string{"relay"} }},
		{"supervising", func(v *assistantwire.SessionView) { v.Supervising = true }},
		{"model pick", func(v *assistantwire.SessionView) { v.ModelPick = &proto.ModelPick{Launcher: "claude"} }},
		{"undelivered", func(v *assistantwire.SessionView) { v.Undelivered = []proto.UndeliveredMessage{{ID: "msg-1"}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := base
			tc.change(&view)
			if got := fleetinventory.ChangedMachines(old, map[string]assistantwire.SessionView{view.SessionID: view}); !slices.Equal(got, []string{"mac"}) {
				t.Fatalf("changed machines = %v, want [mac]", got)
			}
		})
	}
	moved := base
	moved.MachineID = "server"
	if got := fleetinventory.ChangedMachines(old, map[string]assistantwire.SessionView{moved.SessionID: moved}); !slices.Equal(got, []string{"server", "mac"}) {
		t.Fatalf("changed machines after a move = %v, want [server mac]", got)
	}
	if got := fleetinventory.ChangedMachines(old, nil); !slices.Equal(got, []string{"mac"}) {
		t.Fatalf("changed machines after removal = %v, want [mac]", got)
	}
	if got := fleetinventory.ChangedMachines(old, old); len(got) != 0 {
		t.Fatalf("unchanged views refreshed machines %v", got)
	}
}

func TestSameListViewUndelivered(t *testing.T) {
	next := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	view := func(at time.Time) assistantwire.SessionView {
		return assistantwire.SessionView{
			MachineID: "mac", SessionID: "chat", ModelPick: &proto.ModelPick{Launcher: "claude"},
			Undelivered: []proto.UndeliveredMessage{{ID: "msg-1", State: proto.UndeliveredWaiting, NextAt: &at,
				BackgroundTasks: []proto.BlockingBackgroundTask{{Description: "monitor", StartedAt: at}}}},
		}
	}
	old := view(next)
	if !fleetinventory.SameListView(old, view(next.In(time.FixedZone("east", 3600)))) {
		t.Fatal("equal retry and task times or model picks changed the list view")
	}
	for _, tc := range []struct {
		name   string
		change func(*proto.UndeliveredMessage)
	}{
		{"state", func(m *proto.UndeliveredMessage) { m.State = proto.UndeliveredFailed }},
		{"retry timestamp", func(m *proto.UndeliveredMessage) { later := next.Add(time.Second); m.NextAt = &later }},
		{"retry cleared", func(m *proto.UndeliveredMessage) { m.NextAt = nil }},
		{"background task", func(m *proto.UndeliveredMessage) { m.BackgroundTasks[0].Description = "backup" }},
		{"background task time", func(m *proto.UndeliveredMessage) { m.BackgroundTasks[0].StartedAt = next.Add(time.Second) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := view(next)
			tc.change(&changed.Undelivered[0])
			if fleetinventory.SameListView(old, changed) {
				t.Fatal("a changed undelivered message left the list view equal")
			}
		})
	}
}

func TestWithProvisionalKeepsUnseededViewsAndPrefersTheSeed(t *testing.T) {
	seeded := map[string]assistantwire.SessionView{"chat": {MachineID: "mac", SessionID: "chat", Title: "Saved title"}}
	cached := map[string]assistantwire.SessionView{
		"chat":        {MachineID: "mac", SessionID: "chat", Title: "Earlier seed"},
		"provisional": {MachineID: "mac", SessionID: "provisional"},
	}
	got := fleetinventory.WithProvisional(seeded, cached)
	if len(got) != 2 || got["chat"].Title != "Saved title" || got["provisional"].SessionID != "provisional" {
		t.Fatalf("merged views: %+v", got)
	}
	if empty := fleetinventory.WithProvisional(map[string]assistantwire.SessionView{}, nil); len(empty) != 0 {
		t.Fatalf("an empty seed with no cache: %+v", empty)
	}
}

func TestSeedTodoLinksSeedsOnceAndPreservesExistingSnapshot(t *testing.T) {
	report := &assistantwire.TodoReport{
		Links:     []assistantwire.TodoLink{{MachineID: "box", SessionID: "s1", TodoID: "t1", Title: "Open task"}},
		Completed: []assistantwire.TodoLink{{MachineID: "box", SessionID: "s2", TodoID: "t2", Title: "Closed task"}},
		Quiet:     []assistantwire.SessionRef{{MachineID: "box", SessionID: "s1"}},
		Origins:   map[string]proto.WorkState{"conv": {Running: 1}},
	}
	links, completed, quiet, origins, seeded := fleetinventory.SeedTodoLinks(report, nil, nil, nil, nil)
	if !seeded {
		t.Fatal("expected SeedTodoLinks to seed empty maps")
	}
	if got := links[[2]string{"box", "s1"}]; got.TodoID != "t1" || got.Title != "Open task" {
		t.Fatalf("seeded active link = %+v, want t1", got)
	}
	if got := completed[[2]string{"box", "s2"}]; got.TodoID != "t2" || got.Title != "Closed task" {
		t.Fatalf("seeded completed link = %+v, want t2", got)
	}
	if !quiet[[2]string{"box", "s1"}] {
		t.Fatal("seeded quiet mark missing")
	}
	if origins["conv"].Running != 1 {
		t.Fatalf("seeded origins = %+v", origins)
	}

	// Once populated, a later seed must not overwrite existing snapshot data.
	later := &assistantwire.TodoReport{
		Links: []assistantwire.TodoLink{{MachineID: "box", SessionID: "s3", TodoID: "t3", Title: "Other"}},
	}
	links2, completed2, quiet2, origins2, seeded2 := fleetinventory.SeedTodoLinks(later, links, completed, quiet, origins)
	if seeded2 {
		t.Fatal("expected SeedTodoLinks to be a no-op when maps are already populated")
	}
	if len(links2) != 1 || links2[[2]string{"box", "s1"}].TodoID != "t1" || len(completed2) != 1 || len(quiet2) != 1 || origins2["conv"].Running != 1 {
		t.Fatalf("existing snapshot maps altered: links=%+v completed=%+v", links2, completed2)
	}
}
