package needsyoutest

import (
	"slices"
	"testing"
)

func TestU8CorpusShapeAndServerKnownDifferences(t *testing.T) {
	doc := readCorpus(t, "../../../../../../spec/fixtures/needs-you/u8/cases.json")
	if doc.Version != 1 {
		t.Fatalf("corpus version = %d, want 1", doc.Version)
	}
	if len(doc.Cases) != len(requiredCases) {
		t.Fatalf("corpus has %d cases, want %d", len(doc.Cases), len(requiredCases))
	}
	var names []string
	serverMarks := map[string][]string{}
	for _, c := range doc.Cases {
		names = append(names, c.Name)
		for _, mark := range c.KnownDifferences {
			if mark.Client == "server" {
				serverMarks[c.Name] = append(serverMarks[c.Name], mark.Decision)
			}
		}
	}
	slices.Sort(names)
	want := slices.Clone(requiredCases)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("corpus scenario names = %v, want %v", names, want)
	}
	// Only the server's own known_differences are pinned here: client marks may be retired by later client PRs
	// without touching the server contract.
	serverMarkCount := 0
	for _, decisions := range serverMarks {
		serverMarkCount += len(decisions)
	}
	if serverMarkCount != 3 {
		t.Fatalf("server known_differences marks = %d (%v), want 3", serverMarkCount, serverMarks)
	}
	if len(serverMarks) != len(serverKnownDifferences) {
		t.Fatalf("server known_differences cases = %v, want exactly %v", serverMarks, serverKnownDifferences)
	}
	for name, decisions := range serverKnownDifferences {
		got := serverMarks[name]
		if !slices.Equal(got, decisions) {
			t.Errorf("%s: server known_differences = %v, want %v", name, got, decisions)
		}
	}
	for name, decisions := range serverMarks {
		if wantDecisions, ok := serverKnownDifferences[name]; !ok || !slices.Equal(decisions, wantDecisions) {
			t.Errorf("%s: unexpected server known_differences %v", name, decisions)
		}
	}
}
