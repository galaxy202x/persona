package hubapi

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"
)

func TestSessionSourcesMergeIntoUniqueListedRoot(t *testing.T) {
	start := time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
	root := Session{Machine: "home", ID: "root", Started: start.Add(2 * time.Hour), Updated: start.Add(3 * time.Hour), ExecutionMachine: "worker"}
	otherRoot := root
	otherRoot.Machine = "other"
	historical := Session{Machine: "worker", ID: "historical", Started: start.Add(time.Hour), Updated: start.Add(4 * time.Hour), Manager: "runtime"}
	remembered := Session{Machine: "worker", ID: "remembered", Started: start, Updated: start.Add(time.Hour)}
	historyRow := SessionSource{Session: historical, Listed: true}
	rememberedRow := SessionSource{Session: remembered}
	merged := root
	merged.Started = remembered.Started
	merged.Updated = historical.Updated
	mergedAliases := map[string]bool{historical.Ref(): true, remembered.Ref(): true}
	h := &HTTP{LookupRoots: func(context.Context, []string) (map[string]string, error) {
		return map[string]string{"historical": "root", "remembered": "root", "root": "root"}, nil
	}}

	for _, tc := range []struct {
		name        string
		live        []Session
		history     []Session
		wantRows    []SessionSource
		wantAliases map[string]bool
	}{
		{
			name:     "missing root",
			wantRows: []SessionSource{historyRow, rememberedRow},
		},
		{
			name:    "duplicate bare root ID",
			live:    []Session{root},
			history: []Session{otherRoot},
			wantRows: []SessionSource{
				{Session: root, Listed: true, Live: true},
				{Session: otherRoot, Listed: true},
				historyRow,
				rememberedRow,
			},
		},
		{
			name:        "unique live root",
			live:        []Session{root},
			history:     []Session{root},
			wantRows:    []SessionSource{{Session: merged, Listed: true, Live: true}},
			wantAliases: mergedAliases,
		},
		{
			name:        "unique historical root",
			history:     []Session{root},
			wantRows:    []SessionSource{{Session: merged, Listed: true}},
			wantAliases: mergedAliases,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := append(slices.Clone(tc.history), historical)
			rows, aliases := SessionSources(context.Background(), h, tc.live, history, []Session{remembered})
			if !slices.Equal(rows, tc.wantRows) {
				t.Errorf("rows = %+v, want %+v", rows, tc.wantRows)
			}
			if !maps.Equal(aliases, tc.wantAliases) {
				t.Errorf("aliases = %v, want %v", aliases, tc.wantAliases)
			}
		})
	}
}
