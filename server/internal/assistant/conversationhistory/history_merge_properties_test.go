package conversationhistory

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"pgregory.net/rapid"
)

// Run's merge of live and scanned history is checked against an independent model: live rows win by canonical
// key, history rows obey the deletion/guest/visibility/archive walls, archived marks overlay history rows only,
// and Page's since filter plus stable newest-first sort apply to the merged list.
func TestRunMergeProperties(t *testing.T) {
	base := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	liveTitles := []string{"", "Live title", "Claude Code", "\u5b9e\u65f6\u5bf9\u8bdd \U0001f4dd"}
	diskTitles := []string{"", "Disk title", "\u78c1\u76d8\u8bb0\u5f55"}
	origins := []string{"", "user", "task", "spawned"}
	sawLiveWins, sawAdded, sawSubagent, sawDeleted, sawGuest, sawHidden, sawArchiveOverlay, sawSinceFiltered := false, false, false, false, false, false, false, false

	rapid.Check(t, func(rt *rapid.T) {
		machineCount := rapid.IntRange(1, 3).Draw(rt, "machine_count")
		machines := make([]string, machineCount)
		for i := range machines {
			machines[i] = fmt.Sprintf("m%d", i+1)
		}
		n := rapid.IntRange(8, 14).Draw(rt, "sessions")
		type spec struct {
			id, machine string
			live, disk  bool
			liveRow     proto.Session
			diskRow     historywire.Row
		}
		specs := make([]spec, n)
		for i := range specs {
			id := fmt.Sprintf("s-%02d", i)
			machine := machines[rapid.IntRange(0, machineCount-1).Draw(rt, "machine")]
			specs[i] = spec{id: id, machine: machine}
			forced := i == 0
			fixed := i >= 1 && i <= 7
			wantLive := false
			wantDisk := false
			switch {
			case i == 4:
				wantLive, wantDisk = true, true
			case fixed:
				wantDisk = true
			case !forced:
				wantLive = rapid.Bool().Draw(rt, "live")
				wantDisk = rapid.Bool().Draw(rt, "disk")
			default:
				wantDisk = true
			}
			if wantLive {
				specs[i].live = true
				specs[i].liveRow = proto.Session{
					MachineID: machine,
					SessionID: id,
					Title:     rapid.SampledFrom(liveTitles).Draw(rt, "live_title"),
					Origin:    rapid.SampledFrom(origins).Draw(rt, "live_origin"),
					Archived:  rapid.Bool().Draw(rt, "live_archived"),
					UpdatedAt: base.Add(-time.Duration(rapid.IntRange(0, 5).Draw(rt, "dur1")) * time.Minute),
				}
			}
			if wantDisk {
				specs[i].disk = true
				ts := base.Add(-time.Duration(rapid.IntRange(0, 5).Draw(rt, "dur2")) * time.Minute)
				if i == 6 {
					ts = base.Add(-10 * time.Minute)
				} else if i == 7 {
					ts = base
				}
				row := testRow(id, ts, func(r *historywire.Row) {
					r.Session.Title = rapid.SampledFrom(diskTitles).Draw(rt, "disk_title")
					r.Session.Origin = rapid.SampledFrom(origins).Draw(rt, "disk_origin")
					if !forced && !fixed {
						r.Session.Archived = rapid.Bool().Draw(rt, "disk_archived")
					}
				})
				if i == 5 {
					row.Session.IsSubagent = true
				} else if !forced && !fixed {
					if rapid.Bool().Draw(rt, "disk_subagent") {
						row.Session.IsSubagent = true
					}
					if rapid.Bool().Draw(rt, "disk_deleted") {
						row.Session.SetDeleted(true)
					}
				}
				specs[i].diskRow = row
			}
		}
		deletedSet := map[string]bool{}
		guestSet := map[string]bool{}
		hiddenSet := map[string]bool{}
		archivedSet := map[string]bool{}
		for i, s := range specs {
			switch i {
			case 0:
				archivedSet[s.id] = true
				continue
			case 1:
				deletedSet[s.id] = true
				continue
			case 2:
				guestSet[s.id] = true
				continue
			case 3:
				hiddenSet[s.id] = true
				continue
			case 4, 5, 6, 7:
				continue
			}
			if rapid.IntRange(0, 3).Draw(rt, "deleted_ledger") == 0 {
				deletedSet[s.id] = true
			}
			if rapid.IntRange(0, 3).Draw(rt, "guest_ledger") == 0 {
				guestSet[s.id] = true
			}
			if rapid.IntRange(0, 3).Draw(rt, "hidden_ledger") == 0 {
				hiddenSet[s.id] = true
			}
			if rapid.IntRange(0, 3).Draw(rt, "archived_ledger") != 0 {
				archivedSet[s.id] = true
			}
		}

		var live []proto.Session
		rowsByMachine := map[string][]historywire.Row{}
		for _, s := range specs {
			if s.live {
				live = append(live, s.liveRow)
			}
			if s.disk {
				rowsByMachine[s.machine] = append(rowsByMachine[s.machine], s.diskRow)
			}
		}
		now := base.Add(time.Hour)
		since := base.Add(-time.Duration(rapid.IntRange(0, 6).Draw(rt, "dur3")) * time.Minute)
		opts := NewOptions(true, machines, func(m string) string { return m }, func(_ context.Context, machine, method string, params, out any) error {
			if method != "sessions.history" {
				rt.Fatalf("unexpected method %s", method)
			}
			ans := out.(*historywire.Answer)
			ans.Rows = append([]historywire.Row(nil), rowsByMachine[machine]...)
			return nil
		}, func() time.Time { return now }).
			Ledgers(
				func(_ context.Context, _, id string) bool { return guestSet[id] },
				func(_ context.Context, c proto.Session) bool { return hiddenSet[c.SessionID] },
				func(id string) bool { return archivedSet[id] },
				func(_ context.Context, _, id string) bool { return deletedSet[id] },
			).
			Read(since, time.Time{}, 64, 0, "")

		liveSnapshot := slices.Clone(live)
		res := Run(context.Background(), opts, live)

		var merged []proto.Session
		seen := map[string]bool{}
		for _, row := range live {
			key := row.MachineID + "\x00" + row.SessionID
			seen[key] = true
			merged = append(merged, row)
		}
		for _, machine := range machines {
			for _, r := range rowsByMachine[machine] {
				c := r.Session
				c.MachineID = machine
				if c.IsDeleted() || c.IsAssistantSubagent() {
					sawDeleted = sawDeleted || c.IsDeleted()
					sawSubagent = sawSubagent || c.IsAssistantSubagent()
					continue
				}
				if deletedSet[c.SessionID] {
					sawDeleted = true
					continue
				}
				if guestSet[c.SessionID] {
					sawGuest = true
					continue
				}
				if hiddenSet[c.SessionID] {
					sawHidden = true
					continue
				}
				if archivedSet[c.SessionID] && !c.Archived {
					sawArchiveOverlay = true
				}
				if !c.Archived && archivedSet[c.SessionID] {
					c.Archived = true
				}
				key := machine + "\x00" + c.SessionID
				if seen[key] {
					sawLiveWins = true
					continue
				}
				seen[key] = true
				merged = append(merged, c)
				sawAdded = true
			}
		}

		expected := make([]proto.Session, 0, len(merged))
		for _, c := range merged {
			if c.UpdatedAt.Before(since) {
				sawSinceFiltered = true
				continue
			}
			expected = append(expected, c)
		}
		slices.SortStableFunc(expected, func(a, b proto.Session) int {
			return b.UpdatedAt.Compare(a.UpdatedAt)
		})
		wantItems := make([]assistantwire.AssistantConversation, 0, len(expected))
		for _, c := range expected {
			wantItems = append(wantItems, expectedPageItem(opts, c))
		}
		if len(res.Items) != len(wantItems) || res.Total != len(wantItems) {
			rt.Fatalf("items=%d total=%d, want %d", len(res.Items), res.Total, len(wantItems))
		}
		for i := range wantItems {
			if !reflect.DeepEqual(res.Items[i], wantItems[i]) {
				rt.Fatalf("item %d = %+v, want %+v", i, res.Items[i], wantItems[i])
			}
		}
		if !reflect.DeepEqual(liveSnapshot, live) {
			rt.Fatalf("Run mutated the live slice")
		}
	})
	if !sawLiveWins || !sawAdded || !sawSubagent || !sawDeleted || !sawGuest || !sawHidden || !sawArchiveOverlay || !sawSinceFiltered {
		t.Fatalf("merge coverage missing: liveWins=%v added=%v subagent=%v deleted=%v guest=%v hidden=%v overlay=%v since=%v",
			sawLiveWins, sawAdded, sawSubagent, sawDeleted, sawGuest, sawHidden, sawArchiveOverlay, sawSinceFiltered)
	}
}

// A recent, non-archived read stays on the live inventory: the node history scan is never called and the result
// equals Page over the live rows.
func TestRunSkipsScanWithinLiveWindowProperties(t *testing.T) {
	base := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	sawNonEmpty := false
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 8).Draw(rt, "sessions")
		live := make([]proto.Session, n)
		for i := range live {
			live[i] = proto.Session{
				MachineID: "m1",
				SessionID: fmt.Sprintf("live-%d", i),
				Title:     rapid.SampledFrom([]string{"", "Live", "\u6807\u9898"}).Draw(rt, "title"),
				UpdatedAt: base.Add(-time.Duration(rapid.IntRange(0, 240).Draw(rt, "dur4")) * time.Minute),
			}
		}
		called := false
		now := base
		opts := NewOptions(false, []string{"m1"}, func(m string) string { return m },
			func(context.Context, string, string, any, any) error {
				called = true
				return nil
			}, func() time.Time { return now }).
			Read(now.Add(-LiveWindow+time.Hour), time.Time{}, 64, 0, "")
		res := Run(context.Background(), opts, live)
		if called {
			rt.Fatalf("history scan ran for a recent non-archived window")
		}
		want := Page(opts, live)
		if !reflect.DeepEqual(res, want) {
			rt.Fatalf("Run = %+v, want Page = %+v", res, want)
		}
		if len(live) > 0 {
			sawNonEmpty = true
		}
	})
	if !sawNonEmpty {
		t.Fatal("property never drew a non-empty live list")
	}
}

// Private logical segments never appear as conversations; their newer activity folds onto the public root, and
// the root's timestamp is the maximum across the logical index, the root row and every allowed segment.
func TestRunLogicalFoldingProperties(t *testing.T) {
	base := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	now := base.Add(time.Hour)
	sawLiveRoot, sawHistoryRoot, sawSegmentWins, sawNoRoot := false, false, false, false
	{
		runScenario := func(rootLive, rootHistory bool, rootLiveAt, rootHistoryAt, segAt time.Time) []assistantwire.AssistantConversation {
			root := logicalFixtureConversation("m1", "root", base, false)
			index := &logicalIndexFixture{convs: map[[2]string]*db.LogicalConversation{
				{"m1", "root"}:  root,
				{"m1", "seg-0"}: root,
			}}
			var live []proto.Session
			if rootLive {
				live = append(live, proto.Session{MachineID: "m1", SessionID: "root", Title: "Live root", UpdatedAt: rootLiveAt})
			}
			var rows []historywire.Row
			if rootHistory {
				rows = append(rows, testRow("root", rootHistoryAt, func(r *historywire.Row) {
					r.Session.MachineID = "m1"
					r.Session.Title = "History root"
				}))
			}
			live = append(live, proto.Session{MachineID: "m1", SessionID: "seg-0", UpdatedAt: segAt})
			opts := NewOptions(true, []string{"m1"}, func(m string) string { return m }, historyCallFor(rows), func() time.Time { return base.Add(time.Hour) }).
				Logical(index.lookup, func(a, b string) bool { return a == b }).
				Read(time.Time{}, time.Time{}, 64, 0, "")
			return Run(context.Background(), opts, live).Items
		}
		items := runScenario(true, false, base, time.Time{}, base.Add(-time.Minute))
		if len(items) != 1 || items[0].ID != "root" || items[0].Title != "Live root" {
			t.Fatalf("live-root scenario = %+v", items)
		}
		sawLiveRoot = true
		items = runScenario(false, true, time.Time{}, base, base.Add(-time.Minute))
		if len(items) != 1 || items[0].ID != "root" || items[0].Title != "History root" {
			t.Fatalf("history-root scenario = %+v", items)
		}
		sawHistoryRoot = true
		items = runScenario(true, true, base, base, base.Add(time.Minute))
		if len(items) != 1 || !items[0].Updated.Equal(base.Add(time.Minute)) {
			t.Fatalf("segment-wins scenario = %+v", items)
		}
		sawSegmentWins = true
		if items = runScenario(false, false, time.Time{}, time.Time{}, base); len(items) != 0 {
			t.Fatalf("no-root scenario = %+v", items)
		}
		sawNoRoot = true
	}

	rapid.Check(t, func(rt *rapid.T) {
		segments := rapid.IntRange(1, 4).Draw(rt, "segments")
		logicalAt := base.Add(-time.Duration(rapid.IntRange(0, 6).Draw(rt, "dur5")) * time.Minute)
		root := logicalFixtureConversation("m1", "root", logicalAt, false)
		index := &logicalIndexFixture{convs: map[[2]string]*db.LogicalConversation{
			{"m1", "root"}: root,
		}}
		for i := range segments {
			index.convs[[2]string{"m1", fmt.Sprintf("seg-%d", i)}] = root
		}

		rootLive := rapid.Bool().Draw(rt, "root_live")
		rootHistory := rapid.Bool().Draw(rt, "root_history")
		rootLiveAt := base.Add(-time.Duration(rapid.IntRange(0, 6).Draw(rt, "dur6")) * time.Minute)
		rootHistoryAt := base.Add(-time.Duration(rapid.IntRange(0, 6).Draw(rt, "dur7")) * time.Minute)

		var live []proto.Session
		if rootLive {
			live = append(live, proto.Session{MachineID: "m1", SessionID: "root", Title: "Live root", UpdatedAt: rootLiveAt})
		}
		var rows []historywire.Row
		if rootHistory {
			rows = append(rows, testRow("root", rootHistoryAt, func(r *historywire.Row) {
				r.Session.MachineID = "m1"
				r.Session.Title = "History root"
			}))
		}
		maxAt := logicalAt
		if rootLive && rootLiveAt.After(maxAt) {
			maxAt = rootLiveAt
		}
		if rootHistory && rootHistoryAt.After(maxAt) {
			maxAt = rootHistoryAt
		}
		for i := range segments {
			id := fmt.Sprintf("seg-%d", i)
			at := base.Add(-time.Duration(rapid.IntRange(0, 6).Draw(rt, "dur8")) * time.Minute)
			if rapid.Bool().Draw(rt, "seg_live") {
				live = append(live, proto.Session{MachineID: "m1", SessionID: id, UpdatedAt: at})
				if at.After(maxAt) {
					maxAt = at
				}
			}
			if rapid.Bool().Draw(rt, "seg_history") {
				rows = append(rows, testRow(id, at, func(r *historywire.Row) { r.Session.MachineID = "m1" }))
				if at.After(maxAt) {
					maxAt = at
				}
			}
		}
		// Shuffle the live list so a private segment can arrive before its root.
		if len(live) > 1 {
			for i := len(live) - 1; i > 0; i-- {
				j := rapid.IntRange(0, i).Draw(rt, "shuffle")
				live[i], live[j] = live[j], live[i]
			}
		}

		opts := NewOptions(true, []string{"m1"}, func(m string) string { return m },
			historyCallFor(rows), func() time.Time { return now }).
			Logical(index.lookup, func(a, b string) bool { return a == b }).
			Read(time.Time{}, time.Time{}, 64, 0, "")
		res := Run(context.Background(), opts, live)
		rootPresent := rootLive || rootHistory
		if !rootPresent {
			sawNoRoot = true
			if res.Total != 0 || len(res.Items) != 0 {
				rt.Fatalf("private segments emitted without a root: %+v", res.Items)
			}
			return
		}
		if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != "root" {
			rt.Fatalf("result = %+v, want only root", res.Items)
		}
		item := res.Items[0]
		if !item.Updated.Equal(maxAt) {
			rt.Fatalf("root updated = %v, want max %v", item.Updated, maxAt)
		}
		wantTitle := ""
		if rootLive {
			sawLiveRoot = true
			wantTitle = "Live root"
		} else {
			sawHistoryRoot = true
			wantTitle = "History root"
		}
		if item.Title != wantTitle {
			rt.Fatalf("root title = %q, want %q", item.Title, wantTitle)
		}
		if maxAt.After(logicalAt) {
			sawSegmentWins = true
		}
	})
	if !sawLiveRoot || !sawHistoryRoot || !sawSegmentWins || !sawNoRoot {
		t.Fatalf("logical coverage missing: liveRoot=%v historyRoot=%v segmentWins=%v noRoot=%v",
			sawLiveRoot, sawHistoryRoot, sawSegmentWins, sawNoRoot)
	}
}

// Concurrent Run/Page readers share one Options and live slice; every reader must observe the same result and
// the shared inputs must stay untouched under the race detector.
func TestRunAndPageConcurrentReadsAreRaceFree(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	rowsByMachine := map[string][]historywire.Row{
		"m1": {
			testRow("shared", now.Add(-30*24*time.Hour), func(r *historywire.Row) { r.Session.Title = "Disk shared" }),
			testRow("disk-only", now.Add(-25*24*time.Hour), func(r *historywire.Row) { r.Session.Title = "Disk only" }),
		},
		"m2": {
			testRow("m2-chat", now.Add(-20*24*time.Hour), func(r *historywire.Row) { r.Session.Title = "M2" }),
		},
	}
	live := []proto.Session{
		{MachineID: "m1", SessionID: "shared", Title: "Live shared", UpdatedAt: now.Add(-26 * 24 * time.Hour)},
		{MachineID: "m1", SessionID: "live-only", Title: "Live only", UpdatedAt: now.Add(-27 * 24 * time.Hour)},
	}
	liveSnapshot := slices.Clone(live)
	opts := NewOptions(true, []string{"m1", "m2"}, func(m string) string { return m },
		func(_ context.Context, machine, method string, params, out any) error {
			if method != "sessions.history" {
				t.Errorf("unexpected method %q", method)
			}
			ans := out.(*historywire.Answer)
			ans.Rows = append([]historywire.Row(nil), rowsByMachine[machine]...)
			return nil
		}, func() time.Time { return now }).
		Read(now.Add(-40*24*time.Hour), time.Time{}, 64, 0, "")
	want := Run(ctx, opts, live)
	if want.Total != 4 || len(want.Items) != 4 {
		t.Fatalf("baseline Run = %+v", want)
	}
	wantPage := Page(opts, live)

	const readers = 8
	const iterations = 20
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan string, readers*iterations)
	for r := range readers {
		wg.Add(1)
		go func(r int) {
			defer wg.Done()
			<-start
			for i := range iterations {
				if r%2 == 0 {
					got := Run(ctx, opts, live)
					if !reflect.DeepEqual(got, want) {
						errs <- fmt.Sprintf("reader %d iter %d Run mismatch: %+v", r, i, got)
						return
					}
				} else {
					got := Page(opts, live)
					if !reflect.DeepEqual(got, wantPage) {
						errs <- fmt.Sprintf("reader %d iter %d Page mismatch: %+v", r, i, got)
						return
					}
				}
			}
		}(r)
	}
	close(start)
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
	if !reflect.DeepEqual(liveSnapshot, live) {
		t.Fatalf("concurrent readers mutated live: %+v", live)
	}
}
