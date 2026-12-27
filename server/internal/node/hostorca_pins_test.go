//go:build !node_shard || node_host

package node

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// #19323: a worktree pinned in Orca (worktree.ps's isPinned, Orca's own Pin) is a native pin of the catalog, as Paseo's
// pinned workspaces are: pinned local worktrees get pin_order in the order worktree.ps lists them, an unpinned one, an
// older Orca's row without the field and an SSH target's worktree (no space of this computer's, #17050) get none, and
// unpinning in Orca shows at the next read. Reading never writes Orca's pin back (no worktree.set) and every request
// passes the fake's schema checks.
func TestOrcaPinnedWorktreesAreNativePins(t *testing.T) {
	n, _, o, _, _ := orcaNode(t)
	tree := func(id string, pinned any, fields ...string) map[string]any {
		w := orcarttest.Worktree("repo::/code/"+id, "/code/"+id, "refs/heads/"+id)
		w["hostId"] = "local"
		if pinned != nil {
			w["isPinned"] = pinned
		}
		for i := 0; i+1 < len(fields); i += 2 {
			w[fields[i]] = fields[i+1]
		}
		return w
	}
	list := func(trees ...map[string]any) map[string]int {
		t.Helper()
		o.SetWorktrees(trees...)
		got := map[string]int{}
		for id, w := range catalog(t, n) {
			if w.Source != "orca" || w.PinnedAt != "" {
				t.Fatalf("row %s: source %q, pin time %q (Orca keeps none)", id, w.Source, w.PinnedAt)
			}
			got[id] = w.PinOrder
		}
		return got
	}
	// worktree.ps lists Orca's pinned worktrees first, in Orca's own order; the catalog keeps that order among them.
	got := list(tree("second", true), tree("first", true), tree("main", false),
		tree("legacy", nil), tree("remote", true, "hostId", "ssh:build-box"))
	want := map[string]int{"repo::/code/second": 1, "repo::/code/first": 2, "repo::/code/main": 0, "repo::/code/legacy": 0}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pin order %v, want %v", got, want)
	}
	got = list(tree("first", true), tree("second", false), tree("main", false), tree("legacy", nil))
	want = map[string]int{"repo::/code/first": 1, "repo::/code/second": 0, "repo::/code/main": 0, "repo::/code/legacy": 0}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after unpinning in Orca: pin order %v, want %v", got, want)
	}
	got = list(tree("first", false), tree("second", false))
	if !reflect.DeepEqual(got, map[string]int{"repo::/code/first": 0, "repo::/code/second": 0}) {
		t.Fatalf("all unpinned: %v", got)
	}
	if c := o.Count("worktree.set"); c != 0 {
		t.Fatalf("reading the catalog wrote Orca's pin %d times: %v", c, o.Trace("worktree.set"))
	}
	if bad := o.Invalid(); len(bad) > 0 {
		t.Fatalf("requests the fake's schema refused: %v", bad)
	}
}
