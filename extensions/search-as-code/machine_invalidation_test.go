package main

import (
	"fmt"
	"testing"
	"time"
)

func machineRuns(n int) []MachineRun {
	machines := make([]MachineRun, n)
	for i := range machines {
		id := fmt.Sprintf("m-%03d", i)
		machines[i] = MachineRun{ID: id, Name: id, Key: id, Status: machineOnline}
	}
	return machines
}

func TestRecordRunDropsLastRunWhenMachinesExceedBound(t *testing.T) {
	machines := machineRuns(maxPersistedMachines + 1)
	lastID := machines[len(machines)-1].ID
	res := &ExecutionResult{
		Program: SearchProgram{
			Title: "run", Query: "alpha", RecipeID: "recipe-1", Scope: "conversation",
			CodeListing: `scan_sessions(query="alpha")`,
		},
		StepTraces:      []StepTrace{{Index: 1, Op: "scan_sessions"}, {Index: 2, Op: "limit"}},
		Machines:        machines,
		Hits:            []*SearchHit{{ID: "session:s1", SessionID: "s1", SourceKind: "session", Machine: lastID, MachineName: lastID, Title: "hit"}},
		TotalMatches:    1,
		TotalDurationMs: 42,
		RanAt:           t0,
	}
	st := &State{Recipes: []*Recipe{}}
	st.recordRun(res, t0)
	if st.LastRun != nil {
		t.Fatalf("LastRun with %d machines was persisted: %+v", len(machines), st.LastRun)
	}
	if len(st.History) != 1 {
		t.Fatalf("history entries = %d, want 1", len(st.History))
	}
	sum := st.History[0]
	if sum.Title != "run" || sum.Query != "alpha" || sum.RecipeID != "recipe-1" || sum.Scope != "conversation" ||
		sum.Code != `scan_sessions(query="alpha")` || sum.TotalMatches != 1 || sum.StepCount != 2 || sum.TotalDurationMs != 42 || !sum.RanAt.Equal(t0) {
		t.Fatalf("history summary after dropping LastRun = %+v", sum)
	}
	if len(res.Machines) != maxPersistedMachines+1 || len(res.Hits) != 1 || res.Hits[0].Machine != lastID {
		t.Fatalf("recordRun mutated the caller's result: %+v", res)
	}

	// The state saves and loads cleanly without the dropped LastRun.
	dir := t.TempDir()
	s := newStore(dir)
	if err := s.update(func(st *State, now time.Time) error {
		st.recordRun(res, now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := newStore(dir).read(func(st *State) {
		if st.LastRun != nil || len(st.History) != 1 || st.History[0].Title != "run" {
			t.Fatalf("persisted state after dropping LastRun: last=%v history=%+v", st.LastRun, st.History)
		}
	}); err != nil {
		t.Fatal(err)
	}

	// Exactly maxPersistedMachines still persists the LastRun.
	ok := *res
	ok.Machines = machines[:maxPersistedMachines]
	st2 := &State{Recipes: []*Recipe{}}
	st2.recordRun(&ok, t0)
	if st2.LastRun == nil || len(st2.LastRun.Machines) != maxPersistedMachines {
		t.Fatalf("LastRun at the machine bound = %+v", st2.LastRun)
	}
}

func TestPruneIndexesClearsLastRunByHitMachine(t *testing.T) {
	s := newStore(t.TempDir())
	selected := []string{"m-keep"}

	// A machine named only by a hit is still recognized when deselected.
	st := &State{
		Recipes: []*Recipe{},
		LastRun: &ExecutionResult{
			Machines: []MachineRun{{ID: "m-keep", Name: "keep", Key: "keep", Status: machineOnline}},
			Hits: []*SearchHit{
				nil,
				{ID: "session:local", SessionID: "local", SourceKind: "session", Machine: ""},
				{ID: "session:remote", SessionID: "remote", SourceKind: "session", Machine: "m-drop"},
			},
		},
	}
	if err := s.pruneIndexes(st, selected, false); err != nil {
		t.Fatal(err)
	}
	if st.LastRun != nil {
		t.Fatalf("LastRun with deselected hit machine was kept: %+v", st.LastRun)
	}

	// Selected hit machines keep the LastRun.
	st2 := &State{
		Recipes: []*Recipe{},
		LastRun: &ExecutionResult{
			Machines: []MachineRun{{ID: "m-keep", Name: "keep", Key: "keep", Status: machineOnline}},
			Hits:     []*SearchHit{{ID: "session:remote", SessionID: "remote", SourceKind: "session", Machine: "m-keep"}},
		},
	}
	if err := s.pruneIndexes(st2, selected, false); err != nil {
		t.Fatal(err)
	}
	if st2.LastRun == nil {
		t.Fatal("LastRun with selected hit machines was dropped")
	}

	// Nil hits and local hits (empty machine) do not clear LastRun.
	st3 := &State{
		Recipes: []*Recipe{},
		LastRun: &ExecutionResult{
			Machines: []MachineRun{{ID: "m-keep", Name: "keep", Key: "keep", Status: machineOnline}},
			Hits:     []*SearchHit{nil, {ID: "session:local", SessionID: "local", SourceKind: "session"}},
		},
	}
	if err := s.pruneIndexes(st3, selected, false); err != nil {
		t.Fatal(err)
	}
	if st3.LastRun == nil {
		t.Fatal("nil or local hits cleared LastRun")
	}

	// More than the machine bound is dropped before pruneIndexes runs; deselecting any machine stays safe.
	machines := machineRuns(maxPersistedMachines + 1)
	big := &State{Recipes: []*Recipe{}}
	big.recordRun(&ExecutionResult{
		Program:  SearchProgram{Title: "run", Scope: "conversation"},
		Machines: machines,
		Hits:     []*SearchHit{{ID: "session:last", SessionID: "last", SourceKind: "session", Machine: machines[len(machines)-1].ID}},
		RanAt:    t0,
	}, t0)
	if big.LastRun != nil {
		t.Fatalf("oversized machine result kept LastRun: %+v", big.LastRun)
	}
	selectedFirst := make([]string, maxPersistedMachines)
	for i := range selectedFirst {
		selectedFirst[i] = machines[i].ID
	}
	if err := s.pruneIndexes(big, selectedFirst, false); err != nil {
		t.Fatal(err)
	}
	if big.LastRun != nil {
		t.Fatalf("LastRun after pruning first %d machines: %+v", maxPersistedMachines, big.LastRun)
	}
}
