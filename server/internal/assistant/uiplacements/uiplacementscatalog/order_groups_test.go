package uiplacementscatalog

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestRegionDeclOrderGroupsValidationPanics(t *testing.T) {
	baseEntries := []entryDecl{
		webEntry("core/demo.a", pinned),
		webEntry("core/demo.b", pinned),
		webEntry("core/demo.c", pinned),
	}

	cases := []struct {
		name        string
		orderGroups [][]assistantwire.UIPlacementID
	}{
		{
			name:        "unknown_entry_id",
			orderGroups: [][]assistantwire.UIPlacementID{{"core/demo.a", "core/demo.missing"}},
		},
		{
			name: "duplicate_entry_across_groups",
			orderGroups: [][]assistantwire.UIPlacementID{
				{"core/demo.a", "core/demo.b"},
				{"core/demo.b", "core/demo.c"},
			},
		},
		{
			name:        "duplicate_entry_within_group",
			orderGroups: [][]assistantwire.UIPlacementID{{"core/demo.a", "core/demo.a"}},
		},
		{
			name:        "empty_group",
			orderGroups: [][]assistantwire.UIPlacementID{{}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r == nil {
					t.Fatalf("expected panic for invalid orderGroups %+v", tc.orderGroups)
				}
			}()
			decl := regionDecl{
				id:          "core/demo.region",
				domain:      "demo",
				countRule:   CountRuleNone,
				entries:     baseEntries,
				orderGroups: tc.orderGroups,
			}
			_ = decl.resolveRegion()
		})
	}
}
