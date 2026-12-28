package kernel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// propJSON encodes a base in its canonical JSON form, for exact before/after comparisons.
func propJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return raw
}

// propNow is the fixed clock of the property tests.
var propNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// genValidFlow builds a flow that obeys every rule of checkFlow: 2..6 main-line stages with non-decreasing phases,
// optionally interleaved with 0..2 dropped stages, never starting with a dropped stage.
func genValidFlow(r *rand.Rand) []Stage {
	mainLen := 2 + r.IntN(5) // 2..6
	dropped := r.IntN(3)     // 0..2
	if mainLen+dropped > MaxStages {
		dropped = MaxStages - mainLen
	}
	phases := []Phase{Todo, Doing, Done}
	rank := 0
	var flow []Stage
	for i := 0; i < mainLen; i++ {
		if i > 0 && rank < 2 && r.IntN(2) == 0 {
			rank += 1 + r.IntN(2-rank)
		}
		flow = append(flow, Stage{Name: fmt.Sprintf("m%d", i), Phase: phases[rank]})
	}
	for d := 0; d < dropped; d++ {
		// Insert after the first stage and anywhere up to the end.
		at := 1 + r.IntN(len(flow))
		flow = slices.Insert(flow, at, Stage{Name: fmt.Sprintf("d%d", d), Phase: Dropped})
	}
	return flow
}

// flowModelChecks verifies the semantic invariants of Moves, Next and Position for one flow.
func flowModelChecks(t *testing.T, seed uint64, ty *Type, stats *flowPropertyStats) {
	t.Helper()
	main := ty.mainLine()
	if len(main) < 2 {
		t.Fatalf("seed %d: generated flow has %d main stages", seed, len(main))
	}
	flowPos := map[string]int{}
	dropped := map[string]bool{}
	for i, st := range ty.Flow {
		flowPos[st.Name] = i
		if st.Phase == Dropped {
			dropped[st.Name] = true
		}
	}
	mainIdx := map[string]int{}
	for i, st := range main {
		mainIdx[st.Name] = i
	}
	for _, st := range ty.Flow {
		got := ty.Moves(st.Name)
		stats.transitions += len(ty.Flow) - 1
		seen := map[string]bool{}
		prevPos := -1
		for _, name := range got {
			if name == st.Name {
				t.Fatalf("seed %d: Moves(%q) includes itself", seed, st.Name)
			}
			if seen[name] {
				t.Fatalf("seed %d: Moves(%q) repeats %q", seed, st.Name, name)
			}
			seen[name] = true
			if _, ok := ty.Stage(name); !ok {
				t.Fatalf("seed %d: Moves(%q) names unknown stage %q", seed, st.Name, name)
			}
			pos := flowPos[name]
			if pos <= prevPos {
				t.Fatalf("seed %d: Moves(%q) is not in flow order: %v", seed, st.Name, got)
			}
			prevPos = pos
		}
		want := map[string]bool{}
		if st.Phase == Dropped {
			for _, m := range main {
				want[m.Name] = true
			}
		} else {
			i := mainIdx[st.Name]
			if i > 0 {
				want[main[i-1].Name] = true
			}
			if i+1 < len(main) {
				want[main[i+1].Name] = true
			}
			for name := range dropped {
				want[name] = true
			}
		}
		for name := range want {
			if !seen[name] {
				t.Fatalf("seed %d: Moves(%q) is missing %q: got %v", seed, st.Name, name, got)
			}
		}
		for name := range seen {
			if !want[name] {
				t.Fatalf("seed %d: Moves(%q) allows unexpected %q: got %v", seed, st.Name, name, got)
			}
		}

		next, nextOK := ty.Next(st.Name)
		stats.nextChecks++
		if st.Phase == Dropped {
			if nextOK {
				t.Fatalf("seed %d: Next(%q) from a dropped stage = %q", seed, st.Name, next)
			}
			if _, ok := ty.Position(st.Name); ok {
				t.Fatalf("seed %d: Position(%q) is defined for a dropped stage", seed, st.Name)
			}
			continue
		}
		i := mainIdx[st.Name]
		if i+1 < len(main) {
			if !nextOK || next != main[i+1].Name {
				t.Fatalf("seed %d: Next(%q) = %q, %v; want %q", seed, st.Name, next, nextOK, main[i+1].Name)
			}
		} else if nextOK {
			t.Fatalf("seed %d: Next(%q) at the end of the main line = %q", seed, st.Name, next)
		}
		pos, ok := ty.Position(st.Name)
		stats.positionChecks++
		if !ok || pos != float64(i)/float64(len(main)-1) {
			t.Fatalf("seed %d: Position(%q) = %v, %v; want %v", seed, st.Name, pos, ok, float64(i)/float64(len(main)-1))
		}
	}
	for i := range ty.Flow {
		for j := i + 1; j < len(ty.Flow); j++ {
			a, b := ty.Flow[i], ty.Flow[j]
			ab := slices.Contains(ty.Moves(a.Name), b.Name)
			ba := slices.Contains(ty.Moves(b.Name), a.Name)
			if a.Phase == Dropped && b.Phase == Dropped {
				if ab || ba {
					t.Fatalf("seed %d: dropped stages %q and %q move to each other", seed, a.Name, b.Name)
				}
				continue
			}
			if ab != ba {
				t.Fatalf("seed %d: %q->%q is %v but %q->%q is %v", seed, a.Name, b.Name, ab, b.Name, a.Name, ba)
			}
		}
	}
}

type flowPropertyStats struct {
	transitions        int
	allowedMoves       int
	refusedMoves       int
	flowsWithDropped   int
	nextChecks         int
	positionChecks     int
	invalidFlowRefusal int
}

// TestFlowTransitionModelProperty checks generated valid flows against the transition model and verifies that
// PutEntity accepts a status change exactly when Moves allows it. Sixteen seeds keep the check deterministic and
// bounded; the final counters are an explicit anti-vacuity gate.
func TestFlowTransitionModelProperty(t *testing.T) {
	const seeds = 16
	var stats flowPropertyStats
	for seed := uint64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewPCG(seed, seed*31+5))
		flow := genValidFlow(r)
		ty := &Type{Key: "k", Name: "类型", Flow: flow}
		if err := ty.checkFlow(); err != nil {
			t.Fatalf("seed %d: generated flow is invalid: %v", seed, err)
		}
		hasDropped := false
		for _, st := range flow {
			if st.Phase == Dropped {
				hasDropped = true
			}
		}
		if hasDropped {
			stats.flowsWithDropped++
		}
		flowModelChecks(t, seed, ty, &stats)

		for _, from := range flow {
			for _, to := range flow {
				b := &Base{Format: 1, Seq: 1, Spaces: []*Space{{
					ID: "s", Name: "空间", Types: []*Type{ty},
					Entities: []*Entity{{ID: "e1", Type: "k", Title: "记录", Status: from.Name}},
				}}}
				if err := b.Check(); err != nil {
					t.Fatalf("seed %d: fixture from %q is invalid: %v", seed, from.Name, err)
				}
				before := propJSON(t, b)
				e, err := b.Spaces[0].PutEntity(b, EntityInput{ID: "e1", Status: strp(to.Name)}, propNow)
				legal := to.Name == from.Name || slices.Contains(ty.Moves(from.Name), to.Name)
				if legal != (err == nil) {
					t.Fatalf("seed %d: %q->%q legal=%v, PutEntity error=%v", seed, from.Name, to.Name, legal, err)
				}
				if legal {
					stats.allowedMoves++
					if e == nil || e.Status != to.Name {
						t.Fatalf("seed %d: %q->%q produced %+v", seed, from.Name, to.Name, e)
					}
					if err := b.Check(); err != nil {
						t.Fatalf("seed %d: %q->%q left an invalid base: %v", seed, from.Name, to.Name, err)
					}
					continue
				}
				stats.refusedMoves++
				if got := propJSON(t, b); !bytes.Equal(before, got) {
					t.Fatalf("seed %d: refused %q->%q changed the base", seed, from.Name, to.Name)
				}
			}
		}

		// A backward phase on the main line is refused.
		bad := &Type{Key: "k", Name: "类型", Flow: slices.Clone(flow)}
		first, last := bad.mainLine()[0].Name, bad.mainLine()[len(bad.mainLine())-1].Name
		for i := range bad.Flow {
			switch bad.Flow[i].Name {
			case first:
				bad.Flow[i].Phase = Done
			case last:
				bad.Flow[i].Phase = Todo
			}
		}
		if err := bad.checkFlow(); err == nil {
			t.Fatalf("seed %d: flow with Done before Todo was accepted: %+v", seed, bad.Flow)
		}
		stats.invalidFlowRefusal++
	}

	if stats.transitions < 300 || stats.allowedMoves < 100 || stats.refusedMoves < 60 ||
		stats.flowsWithDropped < 4 || stats.nextChecks < 32 || stats.positionChecks < 32 ||
		stats.invalidFlowRefusal != seeds {
		t.Fatalf("anti-vacuity gate failed: %+v", stats)
	}
}
