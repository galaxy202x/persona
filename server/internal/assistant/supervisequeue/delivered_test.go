package supervisequeue

import (
	"maps"
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

// A failed checkpoint must be discardable. Replaying it after a newer signal
// arrived must not replace that signal or arm a second in-memory retry.
func TestDeferredCheckpoint(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var pending map[string]testSignal
		for step := range rapid.IntRange(1, 30).Draw(t, "steps") {
			g := testSignal{todo: rapid.SampledFrom([]string{"a", "b", "c"}).Draw(t, "todo"), kind: "review", key: strconv.Itoa(step)}
			if rapid.Bool().Draw(t, "ack") {
				delete(pending, g.id())
			}
			before := maps.Clone(pending)
			next, staged := WithDeferred(pending, []testSignal{g, g}, testSignal.id, func(newer, _ testSignal) testSignal { return newer })
			if !maps.Equal(before, pending) {
				t.Fatal("staging mutated the durable snapshot")
			}
			if _, found := before[g.id()]; found {
				if len(staged) != 0 || !maps.Equal(before, next) {
					t.Fatal("replay replaced pending work")
				}
			} else if len(staged) != 1 || staged[0] != g || next[g.id()] != g || len(next) != len(before)+1 {
				t.Fatal("missing or duplicate retry")
			}
			if rapid.Bool().Draw(t, "commit") {
				pending = next
			}
		}
	})
}

// The newer signal stays, and takes over what the deferred one leaves it.
func TestADeferredSignalIsTakenOver(t *testing.T) {
	newer, older := testSignal{todo: "a", kind: "review", key: "2"}, testSignal{todo: "a", kind: "review", key: "1"}
	next, staged := WithDeferred(map[string]testSignal{newer.id(): newer}, []testSignal{older}, testSignal.id, func(newer, older testSignal) testSignal {
		newer.key += " after " + older.key
		return newer
	})
	if len(staged) != 0 || len(next) != 1 || next[newer.id()].key != "2 after 1" {
		t.Fatalf("next %v, staged %v", next, staged)
	}
}
