package graph

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

var owners = map[string]string{"a": "p", "b": "p", "c": "p", "d": "p", "f": "q", "y": "p"}

func TestForkJoinAndCycle(t *testing.T) {
	ts := []ext.Todo{{ID: "a", Project: "p"}, {ID: "b", Project: "p", After: []string{"a"}}, {ID: "c", Project: "p", PartOf: "a"}, {ID: "d", Project: "p", After: []string{"b", "c"}}, {ID: "f", Project: "q"}}
	if e := NewIndex(ts).Check(owners, "p", ts[3]); e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{"a", "b", "c", "d", "f", "absent"} {
		if NewIndex(ts).Check(owners, "p", ext.Todo{ID: "a", Project: "p", After: []string{id}}) == nil {
			t.Error("非法边", id)
		}
	}
}

func TestIndependentTracks(t *testing.T) {
	p := (&store.State{Projects: map[string]*store.Project{}}).For("p")
	p.Tracks = []store.Track{{ID: "one"}, {ID: "two"}}
	p.Membership = map[string]string{"a": "one", "b": "two"}
	ts := []ext.Todo{{ID: "a", Project: "p"}, {ID: "b", Project: "p"}}
	if _, _, e := Plan(p, owners, ext.Todo{ID: "c", Project: "p", After: []string{"a", "b"}}, ts, "", false); e == nil {
		t.Fatal("跨主线依赖")
	}
	if _, _, e := Plan(p, owners, ts[1], ts, "one", true); e != nil {
		t.Fatal(e)
	}
}

func TestSharedDelivery(t *testing.T) {
	for _, key := range []string{"branch: feature/demo", "https://example.org/review/1", "产物：bundle"} {
		t.Run(key, func(t *testing.T) {
			p := (&store.State{Projects: map[string]*store.Project{}}).For("p")
			tr, ids, e := Plan(p, owners, ext.Todo{ID: "x", Project: "p", Notes: key}, []ext.Todo{{ID: "y", Project: "p", Title: key}}, "", false)
			if e != nil || tr == nil || len(ids) != 2 {
				t.Fatal(tr, ids, e)
			}
		})
	}
}
