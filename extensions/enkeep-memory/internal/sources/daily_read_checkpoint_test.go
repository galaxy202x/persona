package sources

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestDailyReadStateRoundTripAndEndCommit(t *testing.T) {
	const day = "2026-12-24"
	st := &store.State{}
	first := &Source{}
	first.Begin(st, day)
	first.pending[entry.SrcAbout] = "7|2026-12-24"
	first.status[entry.SrcAbout+"/about"] = &entry.SourceStatus{
		Code: entry.SrcAbout, Name: "About Me", Units: 2, Lines: 3,
	}
	const sessionID = "agent-synthetic-session"
	first.listed[sessionID] = store.SeenSession{Last: day, ItemsRead: 2}
	first.hist = &store.HistoryRead{Offered: false, Gaps: []store.HistoryGap{{}}}

	raw, err := first.ExportDailyReadState()
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("export returned empty state")
	}

	resumed := &Source{}
	resumed.Begin(st, day)
	if err := resumed.ImportDailyReadState(raw); err != nil {
		t.Fatalf("import: %v", err)
	}
	resumed.End(st, day, 1)

	if got := st.Cursors[entry.SrcAbout]; got != "7|2026-12-24" {
		t.Fatalf("committed about cursor = %q, want exported value", got)
	}
	if !slices.Contains(st.ActiveDays, day) {
		t.Fatalf("active days = %v, want %s", st.ActiveDays, day)
	}
	if got := st.SeenSessions[sessionID]; got == nil || got.ItemsRead != 2 {
		t.Fatalf("seen session = %+v, want restored item count", got)
	}
	if got := st.Sources[entry.SrcAbout+"/about"]; got == nil || got.Units != 2 {
		t.Fatalf("source status = %+v, want restored units", got)
	}
	if got := st.SessionHistory[day]; got == nil || len(got.Gaps) != 1 {
		t.Fatalf("session history = %+v, want one restored gap", got)
	}
}

func TestDailyReadStateRewriteGenEpochIsolation(t *testing.T) {
	const (
		day       = "2026-11-04"
		cursorKey = entry.SrcAgent + "/m1/s1"
		cursorVal = "5|2026-11-04"
	)
	makeItems := func(n int, text string) []hubapi.Item {
		out := make([]hubapi.Item, 0, n)
		for i := 1; i <= n; i++ {
			out = append(out, hubapi.Item{Seq: i, At: at(4, 9), Kind: hubapi.KindUser, Text: text})
		}
		return out
	}

	t.Run("same_process_cache_epoch_commits_rewrite", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: makeItems(5, "v1")}, history: "v1"}
		cache := NewItemsCache()
		readCache(t, cache, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), Cursor: cursorVal})

		h.history = "v2"
		h.items = makeItems(5, "v2")
		rew := readCache(t, cache, h, ItemsRead{By: ReadDaily, Updated: at(4, 11), After: 0, CursorSeq: 5, Cursor: cursorVal})
		if !rew.Rewritten || rew.RewriteGen != 1 {
			t.Fatalf("initial rewrite = %+v, want rewritten gen=1", rew)
		}

		st := &store.State{}
		first := &Source{items: cache, reader: ReadDaily}
		first.Begin(st, day)
		first.pending[cursorKey] = cursorVal
		first.rewritten[cursorKey] = true
		first.rewriteGen[cursorKey] = rew.RewriteGen

		raw, err := first.ExportDailyReadState()
		if err != nil {
			t.Fatalf("export: %v", err)
		}

		resumed := &Source{items: cache, reader: ReadDaily}
		resumed.Begin(st, day)
		if err := resumed.ImportDailyReadState(raw); err != nil {
			t.Fatalf("import: %v", err)
		}
		resumed.End(st, day, 1)

		if got := st.Cursors[cursorKey]; got != cursorVal {
			t.Fatalf("committed cursor = %q, want %q", got, cursorVal)
		}
		next := readCache(t, cache, h, ItemsRead{By: ReadDaily, Updated: at(5, 9), After: 5, CursorSeq: 5, Cursor: cursorVal})
		if next.Rewritten || next.After != 5 {
			t.Fatalf("same-process resumed End did not commit rewrite: %+v", next)
		}
	})

	t.Run("cross_restart_new_cache_epoch_ignores_stale_gen", func(t *testing.T) {
		hOld := &versionedHub{hub: &hub{items: makeItems(5, "v1")}, history: "v1"}
		oldCache := NewItemsCache()
		readCache(t, oldCache, hOld, ItemsRead{By: ReadDaily, Updated: at(4, 10), Cursor: cursorVal})

		hOld.history = "v2"
		hOld.items = makeItems(5, "v2")
		oldRew := readCache(t, oldCache, hOld, ItemsRead{By: ReadDaily, Updated: at(4, 11), After: 0, CursorSeq: 5, Cursor: cursorVal})
		if !oldRew.Rewritten || oldRew.RewriteGen != 1 {
			t.Fatalf("old rewrite = %+v, want rewritten gen=1", oldRew)
		}

		stOld := &store.State{}
		first := &Source{items: oldCache, reader: ReadDaily}
		first.Begin(stOld, day)
		first.pending[cursorKey] = cursorVal
		first.rewritten[cursorKey] = true
		first.rewriteGen[cursorKey] = oldRew.RewriteGen

		raw, err := first.ExportDailyReadState()
		if err != nil {
			t.Fatalf("export: %v", err)
		}

		// Simulate a process restart with a fresh ItemsCache that experiences a new rewrite getting gen=1.
		hNew := &versionedHub{hub: &hub{items: makeItems(5, "v2")}, history: "v2"}
		newCache := NewItemsCache()
		readCache(t, newCache, hNew, ItemsRead{By: ReadDaily, Updated: at(4, 11), Cursor: cursorVal})

		hNew.history = "v3"
		hNew.items = makeItems(5, "v3")
		newRew := readCache(t, newCache, hNew, ItemsRead{By: ReadDaily, Updated: at(4, 12), After: 0, CursorSeq: 5, Cursor: cursorVal})
		if !newRew.Rewritten || newRew.RewriteGen != 1 {
			t.Fatalf("new rewrite = %+v, want rewritten gen=1", newRew)
		}

		stNew := &store.State{}
		resumed := &Source{items: newCache, reader: ReadDaily}
		resumed.Begin(stNew, day)
		if err := resumed.ImportDailyReadState(raw); err != nil {
			t.Fatalf("import: %v", err)
		}
		resumed.End(stNew, day, 1)

		if got := stNew.Cursors[cursorKey]; got != cursorVal {
			t.Fatalf("committed cursor = %q, want %q", got, cursorVal)
		}
		newCache.mu.Lock()
		cur := newCache.sessions["m1/s1"]
		committedDaily := cur.committed & maskDaily
		staleDaily := cur.staleCursors[cursorVal] & maskDaily
		newCache.mu.Unlock()
		if committedDaily != 0 || staleDaily == 0 {
			t.Fatalf("cross-restart checkpoint miscommitted new gen=1: committed=%#x stale=%#x", committedDaily, staleDaily)
		}

		after := readCache(t, newCache, hNew, ItemsRead{By: ReadDaily, Updated: at(5, 9), After: 5, CursorSeq: 5, Cursor: cursorVal})
		if !after.Rewritten || after.After != 0 || after.RewriteGen != newRew.RewriteGen {
			t.Fatalf("new rewrite after cross-restart checkpoint End = %+v, want rewritten gen=%d", after, newRew.RewriteGen)
		}
	})
}
