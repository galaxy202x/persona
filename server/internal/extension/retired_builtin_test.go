package extension

import (
	"encoding/json"
	"testing"

	"pgregory.net/rapid"
)

func setRetiredBuiltinsForTest(in map[string]json.RawMessage) {
	SetRetiredBuiltinManifests(in)
}

// TestRetiredBackfillDecisionTable pins every acceptance stop condition for the
// one-time backfill. The decision is the single predicate the database step
// evaluates inside its transaction; the registry only adds build presence.
func TestRetiredBackfillDecisionTable(t *testing.T) {
	clear := RetiredBackfillFacts{evidence: true}
	cases := []struct {
		name string
		f    RetiredBackfillFacts
		want bool
	}{
		{"old server with evidence and no blocker", clear, true},
		{"no evidence (new server or older release)", RetiredBackfillFacts{}, false},
		{"evidence false", RetiredBackfillFacts{evidence: false, occupied: false}, false},
		{"switch off", RetiredBackfillFacts{evidence: true, switchOff: true}, false},
		{"module off", RetiredBackfillFacts{evidence: true, moduleOff: true}, false},
		{"slot occupied by a row", RetiredBackfillFacts{evidence: true, occupied: true}, false},
		{"uninstalled generation retained settings", RetiredBackfillFacts{evidence: true, retained: true}, false},
		{"explicit uninstall stop shell", RetiredBackfillFacts{evidence: true, stopShell: true}, false},
		{"every blocker together", RetiredBackfillFacts{evidence: true, switchOff: true, moduleOff: true, occupied: true, retained: true, stopShell: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RetiredBackfillShouldWrite(tc.f); got != tc.want {
				t.Fatalf("RetiredBackfillShouldWrite(%+v) = %v, want %v", tc.f, got, tc.want)
			}
		})
	}
}

// TestRetiredBackfillDecisionRapid checks the decision against its spec
// conjunction over arbitrary fact combinations and the monotonic rule that
// adding a blocker can never turn a skip into a write.
func TestRetiredBackfillDecisionRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		f := RetiredBackfillFacts{
			evidence:  rapid.Bool().Draw(t, "evidence"),
			switchOff: rapid.Bool().Draw(t, "switchOff"),
			moduleOff: rapid.Bool().Draw(t, "moduleOff"),
			occupied:  rapid.Bool().Draw(t, "occupied"),
			retained:  rapid.Bool().Draw(t, "retained"),
			stopShell: rapid.Bool().Draw(t, "stopShell"),
		}
		want := f.evidence && !f.switchOff && !f.moduleOff && !f.occupied && !f.retained && !f.stopShell
		if got := RetiredBackfillShouldWrite(f); got != want {
			t.Fatalf("decision = %v, want spec conjunction %v for %+v", got, want, f)
		}
		// The all-clear evidence case writes, and turning on any single blocker
		// (or dropping evidence) always stops it.
		clear := RetiredBackfillFacts{evidence: true}
		if !RetiredBackfillShouldWrite(clear) {
			t.Fatal("all-clear evidence must write")
		}
		for _, blocker := range []RetiredBackfillFacts{
			{evidence: true, switchOff: true},
			{evidence: true, moduleOff: true},
			{evidence: true, occupied: true},
			{evidence: true, retained: true},
			{evidence: true, stopShell: true},
			{evidence: false},
		} {
			if RetiredBackfillShouldWrite(blocker) {
				t.Fatalf("blocker facts %+v must not write", blocker)
			}
		}
	})
}

// TestRetiredBuiltinManifestsAccess checks the composition list hands back a
// copy the caller cannot mutate and that a later set replaces the list.
func TestRetiredBuiltinManifestsAccess(t *testing.T) {
	old := retiredBuiltins
	t.Cleanup(func() { setRetiredBuiltinsForTest(old) })

	SetRetiredBuiltinManifests(map[string]json.RawMessage{
		"alpha": []byte(`{"id":"alpha","version":"1.0.0"}`),
		"beta":  []byte(`{"id":"beta","version":"2.0.0"}`),
	})
	ids := RetiredBuiltinIDs()
	if len(ids) != 2 || ids[0] != "alpha" || ids[1] != "beta" {
		t.Fatalf("ids = %v, want sorted [alpha beta]", ids)
	}
	alpha, ok := RetiredBuiltinManifest("alpha")
	if !ok || string(alpha) != `{"id":"alpha","version":"1.0.0"}` {
		t.Fatalf("alpha manifest = %q ok=%v", alpha, ok)
	}
	alpha[0] = 'X'
	if again, _ := RetiredBuiltinManifest("alpha"); again[0] == 'X' {
		t.Fatal("RetiredBuiltinManifest returned mutable backing storage")
	}

	SetRetiredBuiltinManifests(map[string]json.RawMessage{
		"alpha": []byte(`{"id":"alpha","version":"1.0.1"}`),
	})
	if ids := RetiredBuiltinIDs(); len(ids) != 1 || ids[0] != "alpha" {
		t.Fatalf("replacement ids = %v, want only alpha", ids)
	}
	if alpha, _ := RetiredBuiltinManifest("alpha"); string(alpha) != `{"id":"alpha","version":"1.0.1"}` {
		t.Fatalf("alpha not replaced: %s", alpha)
	}
}
