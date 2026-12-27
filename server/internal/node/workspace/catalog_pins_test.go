package workspace

import (
	"maps"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The catalog numbers every native pin of the computer once: its default engine's first, then each other source's in
// catalog order; Paseo's (a time) newest first, Orca's (no time) in Orca's own order; an invalid time is no pin.
func TestRankNativePins(t *testing.T) {
	rows := func() []proto.Workspace {
		return []proto.Workspace{
			{Source: "codex_app", SourceID: "desktop"},
			{Source: "orca", SourceID: "orca-b"},
			{Source: "orca", SourceID: "orca-plain"},
			{Source: "orca", SourceID: "orca-a"},
			{Source: "paseo", SourceID: "paseo-old", PinnedAt: "2026-11-15T10:00:00Z"},
			{Source: "paseo", SourceID: "paseo-new", PinnedAt: "2026-11-16T11:00:00+01:00"},
			{Source: "paseo", SourceID: "paseo-newest", PinnedAt: "2026-11-16T10:30:00Z"},
			{Source: "paseo", SourceID: "paseo-invalid", PinnedAt: "not a time"},
			{Source: "paseo", SourceID: "paseo-plain", PinOrder: 7}, // a stale number from elsewhere is cleared
		}
	}
	untimed := map[int]bool{1: true, 3: true}
	order := func(first string) map[string]int {
		list := rows()
		RankNativePins(list, untimed, first)
		got := map[string]int{}
		for _, w := range list {
			if w.PinOrder != 0 {
				got[w.SourceID] = w.PinOrder
			}
		}
		return got
	}
	orcaFirst := map[string]int{"orca-b": 1, "orca-a": 2, "paseo-newest": 3, "paseo-new": 4, "paseo-old": 5}
	if got := order(proto.EngineOrca); !maps.Equal(got, orcaFirst) {
		t.Errorf("Orca the default engine: %v, want %v", got, orcaFirst)
	}
	paseoFirst := map[string]int{"paseo-newest": 1, "paseo-new": 2, "paseo-old": 3, "orca-b": 4, "orca-a": 5}
	if got := order(proto.EnginePaseo); !maps.Equal(got, paseoFirst) {
		t.Errorf("Paseo the default engine: %v, want %v", got, paseoFirst)
	}
	if got := order("herdr"); !maps.Equal(got, orcaFirst) {
		t.Errorf("another default engine keeps the catalog's source order: %v, want %v", got, orcaFirst)
	}
}
