package memoryhost

import "testing"

func TestMarkChangedClassifiesAcceptedDuplicateAndStaleGenerations(t *testing.T) {
	tracker := &Tracker{generationOf: func(Runtime) uint64 { return 7 }}
	hp := &testRuntime{}
	keys := []memorySourceKey{{extension: "qa-memory", contribution: "memory"}}
	mark := func(gen uint64, ready bool) string {
		return tracker.markChanged(hp, 3, 7, keys, gen, func() bool { return ready })
	}
	if got := mark(5, true); got != memoryChangedAccepted {
		t.Fatalf("first generation = %q, want accepted", got)
	}
	if got := mark(5, true); got != memoryChangedDuplicate {
		t.Fatalf("same generation = %q, want duplicate", got)
	}
	if got := mark(4, true); got != memoryChangedStale {
		t.Fatalf("older generation = %q, want stale", got)
	}
	if got := mark(6, true); got != memoryChangedAccepted {
		t.Fatalf("newer generation = %q, want accepted", got)
	}
	if got := mark(7, false); got != memoryChangedStale {
		t.Fatalf("superseded runtime = %q, want stale", got)
	}
}
