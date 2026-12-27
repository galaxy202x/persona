package traytell_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

// TestU8CountsViewGenerationFencing exercises the counts view's generation fence (CountsTracker) over out-of-order and
// stale generations. The direction tree's own fence is TestU8DirectionTreeGenerationFencing, in the assistant package.
func TestU8CountsViewGenerationFencing(t *testing.T) {
	var tracker traytell.CountsTracker
	if !tracker.Kept().IsNone() {
		t.Fatal("fresh tracker has a kept count")
	}
	gen0 := assistantwire.TodoCounts{NeedsYou: 1}
	gen1 := assistantwire.TodoCounts{NeedsYou: 2}
	gen2 := assistantwire.TodoCounts{NeedsYou: 3}
	if !tracker.Accept(1, gen1, func() []assistantwire.TrayTodo { return nil }) {
		t.Fatal("generation 1 was not accepted")
	}
	// Out-of-order older generation must not overwrite the newer snapshot.
	if tracker.Accept(0, gen0, nil) {
		t.Fatal("stale generation 0 overwrote generation 1")
	}
	if kept, ok := u8Kept(tracker.Kept()); !ok || kept.NeedsYou != 2 {
		t.Fatalf("kept after stale accept = %+v (%v), want NeedsYou=2", kept, ok)
	}
	if !tracker.Stale(0) || tracker.Stale(1) || tracker.Stale(2) {
		t.Fatal("Stale() must be strictly gen < kept generation")
	}
	// Equal generation is accepted (fresh read of the same revision); higher advances.
	if !tracker.Accept(1, assistantwire.TodoCounts{NeedsYou: 4}, nil) {
		t.Fatal("equal generation 1 must be accepted")
	}
	if !tracker.Accept(2, gen2, nil) {
		t.Fatal("generation 2 was not accepted")
	}
	if tracker.Accept(1, gen1, nil) {
		t.Fatal("stale generation 1 overwrote generation 2")
	}
	if kept, ok := u8Kept(tracker.Kept()); !ok || kept.NeedsYou != 3 {
		t.Fatalf("kept after out-of-order accepts = %+v (%v), want NeedsYou=3", kept, ok)
	}
	// The write fence refuses a stale commit even when the generation itself is not older.
	if tracker.AcceptFenced(3, assistantwire.TodoCounts{NeedsYou: 9}, nil, func(commit func(bool)) { commit(false) }) {
		t.Fatal("a fenced-out write was accepted")
	}
	if kept, ok := u8Kept(tracker.Kept()); !ok || kept.NeedsYou != 3 {
		t.Fatalf("fenced-out write changed kept counts: %+v (%v)", kept, ok)
	}
	if !tracker.AcceptFenced(3, assistantwire.TodoCounts{NeedsYou: 5}, nil, func(commit func(bool)) { commit(true) }) {
		t.Fatal("fresh fenced write was rejected")
	}
}

func u8Kept(o opt.Option[assistantwire.TodoCounts]) (assistantwire.TodoCounts, bool) {
	var out assistantwire.TodoCounts
	ok := false
	o.Match(func(v assistantwire.TodoCounts) { out, ok = v, true }, func() {})
	return out, ok
}
