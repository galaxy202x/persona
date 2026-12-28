package panes

import (
	"maps"
	"slices"
	"testing"
	"time"
)

var testBegan = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func testWait(id, pane string, manual bool) *Wait {
	return NewWait(id, pane, "/work", testBegan, manual, "")
}

// paneGrantLog keeps one grant per pane, as the node's registry does, and what the book said to it, with the session the
// pane was bound to at that moment.
type paneGrantLog struct {
	book *PaneBook
	held map[string]string // pane → the session its grant is for
	log  []string
}

func (g *paneGrantLog) note(what, pane string) {
	g.log = append(g.log, what+" "+pane+" of "+g.book.Session(pane))
}

func (g *paneGrantLog) Bind(token, pane, session string, waiting bool) bool {
	if token == "" || token == "rejected" {
		return false
	}
	if waiting {
		token += " waiting"
	}
	g.note("bind "+token, pane)
	g.held[pane] = session
	return true
}

func (g *paneGrantLog) RebindPane(pane, from, to string) {
	g.note("rebind "+from+" "+to, pane)
	if g.held[pane] == from {
		g.held[pane] = to
	}
}

func (g *paneGrantLog) RevokePane(pane string) {
	g.note("revoke", pane)
	delete(g.held, pane)
}

// sweep is what a scan does before it lets go of the lock: it ends the grants whose session is not the pane's any more.
func (g *paneGrantLog) sweep() {
	maps.DeleteFunc(g.held, func(pane, session string) bool { return g.book.Session(pane) != session })
}

func TestPaneBookOperations(t *testing.T) {
	for _, tc := range []struct {
		name  string
		do    func(b *PaneBook, g PaneGrants)
		panes map[string]string
		log   []string
	}{
		{"first binding", func(b *PaneBook, g PaneGrants) { b.Bind(g, "p3", "c") }, map[string]string{"p1": "a", "p2": "b", "p3": "c"}, []string{"revoke p3 of "}},
		{"repeated binding", func(b *PaneBook, g PaneGrants) { b.Bind(g, "p1", "a") }, map[string]string{"p1": "a", "p2": "b"}, nil},
		{"another session takes the pane", func(b *PaneBook, g PaneGrants) { b.Bind(g, "p1", "c") }, map[string]string{"p1": "c", "p2": "b"}, []string{"revoke p1 of a"}},
		{"the session moves", func(b *PaneBook, g PaneGrants) { b.Bind(g, "p3", "a") }, map[string]string{"p2": "b", "p3": "a"}, []string{"revoke p3 of ", "revoke p1 of "}},
		{"the session moves onto another", func(b *PaneBook, g PaneGrants) { b.Bind(g, "p2", "a") }, map[string]string{"p2": "a"}, []string{"revoke p2 of b", "revoke p1 of "}},
		{"waiting row", func(b *PaneBook, g PaneGrants) { b.AddWait(g, testWait("w", "p1", false), "tok") }, map[string]string{"p1": "w", "p2": "b"}, []string{"bind tok waiting p1 of w"}},
		{"waiting row moves", func(b *PaneBook, g PaneGrants) { b.AddWait(g, testWait("b", "p1", false), "tok") }, map[string]string{"p1": "b"}, []string{"revoke p2 of ", "bind tok waiting p1 of b"}},
		{"waiting row of a Codex the user opened", func(b *PaneBook, _ PaneGrants) { b.AddManualWait(testWait("w", "p3", true)) }, map[string]string{"p1": "a", "p2": "b", "p3": "w"}, nil},
		{"promotion", func(b *PaneBook, g PaneGrants) {
			w := testWait("w", "p1", false)
			b.AddWait(g, w, "tok")
			b.Promote(g, w, "c", "", testBegan)
		}, map[string]string{"p1": "c", "p2": "b"}, []string{"bind tok waiting p1 of w", "rebind w c p1 of c"}},
		{"waiting row that goes", func(b *PaneBook, g PaneGrants) {
			w := testWait("w", "p1", false)
			b.AddWait(g, w, "tok")
			b.DropWait(g, w)
		}, map[string]string{"p2": "b"}, []string{"bind tok waiting p1 of w", "revoke p1 of "}},
		{"waiting row that goes after its pane moved on", func(b *PaneBook, g PaneGrants) { b.DropWait(g, testWait("w", "p1", false)) }, map[string]string{"p1": "a", "p2": "b"}, nil},
		{"waiting row that goes after another took its pane's binding", func(b *PaneBook, g PaneGrants) {
			w := testWait("w", "p3", true)
			b.AddManualWait(w)
			b.Bind(g, "p3", "c")
			b.DropWait(g, w)
		}, map[string]string{"p1": "a", "p2": "b", "p3": "c"}, []string{"revoke p3 of w"}},
		{"grant", func(b *PaneBook, g PaneGrants) { b.BindGrant(g, "tok", "p1", "a") }, map[string]string{"p1": "a", "p2": "b"}, []string{"bind tok p1 of a"}},
		{"grant after the pane moved on", func(b *PaneBook, g PaneGrants) { b.BindGrant(g, "tok", "p1", "b") }, map[string]string{"p1": "a", "p2": "b"}, nil},
		{"no grant to give", func(b *PaneBook, g PaneGrants) {
			b.BindGrant(g, "", "p1", "a")
			b.BindGrant(g, "tok", "p3", "")
		}, map[string]string{"p1": "a", "p2": "b"}, nil},
		{"scan", func(b *PaneBook, g PaneGrants) { relabelForTest(b, g, "p1", "b") }, map[string]string{"p1": "b", "p2": "b"}, nil},
		{"forget", func(b *PaneBook, g PaneGrants) { b.Forget(g, "p1") }, map[string]string{"p2": "b"}, []string{"revoke p1 of "}},
		{"eviction", func(b *PaneBook, g PaneGrants) {
			b.AddWait(g, testWait("w", "p1", false), "tok")
			b.Evict(g, "p1")
		}, map[string]string{"p2": "b"}, []string{"bind tok waiting p1 of w", "revoke p1 of "}},
		{"release", func(b *PaneBook, g PaneGrants) { b.ReleaseIf(g, "p1", "a") }, map[string]string{"p2": "b"}, []string{"revoke p1 of "}},
		{"release after the pane moved on", func(b *PaneBook, g PaneGrants) { b.ReleaseIf(g, "p1", "b") }, map[string]string{"p1": "a", "p2": "b"}, nil},
		{"clear", func(b *PaneBook, g PaneGrants) { b.ClearPane(g, "p1", "a") }, map[string]string{"p2": "b"}, []string{"revoke p1 of "}},
		{"clear after the pane moved on", func(b *PaneBook, g PaneGrants) { b.ClearPane(g, "p1", "b") }, map[string]string{"p1": "a", "p2": "b"}, []string{"revoke p1 of a"}},
		{"restore", func(b *PaneBook, _ PaneGrants) { b.RestoreMissing(map[string]string{"p1": "old", "p3": "c"}) }, map[string]string{"p1": "a", "p2": "b", "p3": "c"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b PaneBook
			b.RestoreMissing(map[string]string{"p1": "a", "p2": "b"})
			g := &paneGrantLog{book: &b, held: map[string]string{}}
			tc.do(&b, g)
			if got := maps.Collect(b.All()); !maps.Equal(got, tc.panes) || !slices.Equal(g.log, tc.log) {
				t.Fatalf("panes %v, want %v; grants %q, want %q", got, tc.panes, g.log, tc.log)
			}
		})
	}
	for _, tc := range []struct{ name, token string }{
		{"waiting row without a token", ""},
		{"waiting row with a rejected token", "rejected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b PaneBook
			b.RestoreMissing(map[string]string{"p1": "a"})
			g := &paneGrantLog{book: &b, held: map[string]string{"p1": "a"}}
			b.AddWait(g, testWait("w", "p1", false), tc.token)
			if _, held := g.held["p1"]; held || !slices.Equal(g.log, []string{"revoke p1 of w"}) {
				t.Fatalf("held %v, calls %q", g.held, g.log)
			}
		})
	}
	t.Run("waiting row moves from another waiting pane", func(t *testing.T) {
		var b PaneBook
		g := &paneGrantLog{book: &b, held: map[string]string{}}
		old := testWait("w", "p2", false)
		b.AddWait(g, old, "tok1")
		moved := testWait("w", "p1", false)
		if prev := b.AddWait(g, moved, ""); prev != nil {
			t.Fatalf("previous %p, want nil", prev)
		}
		if b.Session("p2") != "" || b.Wait("p2") != nil || b.Session("p1") != "w" || b.Wait("p1") != moved || b.WaitByID("w") != moved {
			t.Fatalf("state after move: p2=(%q,%p) p1=(%q,%p) byID=%p", b.Session("p2"), b.Wait("p2"), b.Session("p1"), b.Wait("p1"), b.WaitByID("w"))
		}
		if len(g.held) != 0 {
			t.Fatalf("grants after move with empty token: %v", g.held)
		}
	})
}

func TestPaneBookPaneOf(t *testing.T) {
	for range 20 { // a map's order
		var b PaneBook
		b.RestoreMissing(map[string]string{"p1": "a", "p2": "b", "p3": "b", "p4": "b"})
		for q, want := range map[[2]string]string{{"a", "p1"}: "p1", {"a", "p2"}: "p1", {"b", "p3"}: "p3", {"b", "p4"}: "p4", {"b", "p1"}: "p2", {"b", ""}: "p2", {"c", "p1"}: "", {"", "p9"}: ""} {
			if got := b.PaneOf(q[0], q[1]); got != want {
				t.Fatalf("PaneOf(%q) = %q, want %q", q, got, want)
			}
		}
	}
}

func TestPaneBookReturnsThePreviousSession(t *testing.T) {
	var b PaneBook
	g := &paneGrantLog{book: &b, held: map[string]string{}}
	got := []string{b.Bind(g, "p", "a"), b.Bind(g, "p", "a"), relabelForTest(&b, g, "p", "b"), b.Bind(g, "p", "c")}
	if want := []string{"", "a", "a", "b"}; !slices.Equal(got, want) {
		t.Fatalf("previous sessions %q, want %q", got, want)
	}
}

func relabelForTest(b *PaneBook, g PaneGrants, pane, id string) string {
	prev := b.Session(pane)
	b.CommitScan(g, ScanPlan{agents: b.agents, onList: b.onList, relabels: []CommitRelabel{{pane: pane, newID: id}}})
	return prev
}
