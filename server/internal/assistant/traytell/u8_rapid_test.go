package traytell_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection/needsyoutest"
	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// TestU8RapidCountsViewGenerationFencing checks the counts view's generation fence over randomized out-of-order
// generation sequences: the kept generation only advances, stale writes never overwrite newer counts, Stale is
// strict, and the to-dos count stays unknown (absent) until supplied.
func TestU8RapidCountsViewGenerationFencing(t *testing.T) {
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		seqLen := rapid.IntRange(1, 16).Draw(rt, "sequence")
		seq := make([]int, seqLen)
		for i := range seq {
			seq[i] = rapid.IntRange(0, 6).Draw(rt, "gen")
		}
		var tracker traytell.CountsTracker
		if !tracker.Kept().IsNone() {
			rt.Fatal("fresh tracker has a kept count")
		}
		keptGen := -1
		keptCount := 0
		for step, gen := range seq {
			genHits[u8RapidGenKey(gen)]++
			counts := assistantwire.TodoCounts{NeedsYou: gen + 1 + step}
			accepted := tracker.Accept(uint64(gen), counts, nil)
			shouldAccept := gen >= keptGen
			if accepted != shouldAccept {
				rt.Fatalf("step %d gen %d: Accept = %v, want %v (kept gen %d)", step, gen, accepted, shouldAccept, keptGen)
			}
			if accepted {
				switch {
				case keptGen < 0:
					genHits["accept:first"]++
				case gen == keptGen:
					genHits["accept:equal"]++
				default:
					genHits["accept:newer"]++
				}
			} else {
				genHits["accept:stale_rejected"]++
			}
			if accepted {
				if gen < keptGen {
					rt.Fatalf("accepted gen %d below kept gen %d", gen, keptGen)
				}
				keptGen, keptCount = gen, counts.NeedsYou
			}
			kept, ok := u8Kept(tracker.Kept())
			if keptGen >= 0 {
				if !ok || kept.NeedsYou != keptCount {
					rt.Fatalf("step %d: kept = %+v (%v), want NeedsYou=%d", step, kept, ok, keptCount)
				}
			} else if ok {
				rt.Fatalf("step %d: kept count before any acceptance: %+v", step, kept)
			}
			for g := 0; g <= 7; g++ {
				wantStale := keptGen >= 0 && g < keptGen
				if got := tracker.Stale(uint64(g)); got != wantStale {
					rt.Fatalf("step %d: Stale(%d) = %v, want %v (kept gen %d)", step, g, got, wantStale, keptGen)
				}
			}
			// A fenced-out write is refused whatever its generation.
			before, beforeOK := u8Kept(tracker.Kept())
			if tracker.AcceptFenced(uint64(gen+1), assistantwire.TodoCounts{NeedsYou: 999}, nil, func(commit func(bool)) { commit(false) }) {
				rt.Fatalf("step %d: fenced-out write was accepted", step)
			}
			genHits["fenced:rejected"]++
			after, afterOK := u8Kept(tracker.Kept())
			if beforeOK != afterOK || before.NeedsYou != after.NeedsYou {
				rt.Fatalf("step %d: fenced-out write changed kept counts from %+v to %+v", step, before, after)
			}
		}
		// Fresh fenced write at a generation not below the kept one is accepted.
		next := keptGen + 1
		if !tracker.AcceptFenced(uint64(next), assistantwire.TodoCounts{NeedsYou: 7}, nil, func(commit func(bool)) { commit(true) }) {
			rt.Fatalf("fresh fenced write at gen %d was rejected (kept gen %d)", next, keptGen)
		}
		genHits["fenced:accepted"]++
		if kept, ok := u8Kept(tracker.Kept()); !ok || kept.NeedsYou != 7 {
			rt.Fatalf("kept after fresh fenced write = %+v (%v), want NeedsYou=7", kept, ok)
		}
	})
	needsyoutest.RequireBranchHits(t, genHits, []string{
		"accept:first", "accept:newer", "accept:equal", "accept:stale_rejected",
		"fenced:rejected", "fenced:accepted",
		"gen:0", "gen:1", "gen:2", "gen:3", "gen:4", "gen:5", "gen:6",
	})
}

// u8RapidGenKey is the branch label for a generated counts-view generation (0..6).
func u8RapidGenKey(gen int) string {
	return []string{"gen:0", "gen:1", "gen:2", "gen:3", "gen:4", "gen:5", "gen:6"}[gen]
}
