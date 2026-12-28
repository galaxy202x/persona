package memsrc

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestCompileSelfCardSurface_O3_SelfCardAndAtlasWorkTierAndWireJSONUnchanged(t *testing.T) {
	slotIn := selfCardTestSlotInput("career.employer",
		selfCardTestCurrent("career.employer", "Storage Systems Lab", "current role", "2026-12", entry.ChannelTyped, true))
	surf := CompileSelfCardSurface(SurfaceCompileInput{
		AsOfDay:    "2026-12-27",
		Lang:       "en",
		SlotInputs: []SelfCardSlotInput{slotIn},
		Atlas: AtlasInput{
			Lang: "en",
			Timeline: []AtlasTimelineRow{
				{Year: "2026", RawCount: 5, RecordCount: 5, Handles: []string{"storage-engine"}},
			},
			Projects: []AtlasProjectRow{
				{Name: "alpha-service", Active: 3},
			},
		},
	})
	var selfCardCount, atlasCount int
	for _, e := range surf.Entries {
		if strings.HasPrefix(e.ID, "w2:atlas:") || strings.HasPrefix(e.ID, "w2:selfcard:") {
			if e.PrivacyTier != entry.PrivacyWorkOrGeneral {
				t.Errorf("surface entry %s PrivacyTier = %q, want %q", e.ID, e.PrivacyTier, entry.PrivacyWorkOrGeneral)
			}
			raw, err := json.Marshal(e)
			if err != nil {
				t.Fatalf("json.Marshal(%s): %v", e.ID, err)
			}
			if strings.Contains(string(raw), "privacy_tier") || strings.Contains(string(raw), "PrivacyTier") {
				t.Errorf("wire JSON for %s must omit PrivacyTier: %s", e.ID, string(raw))
			}
		}
		if strings.HasPrefix(e.ID, "w2:selfcard:") {
			selfCardCount++
		}
		if strings.HasPrefix(e.ID, "w2:atlas:") {
			atlasCount++
		}
	}
	if selfCardCount == 0 {
		t.Fatalf("expected at least one w2:selfcard:* entry in compiled surface")
	}
	if atlasCount == 0 {
		t.Fatalf("expected at least one w2:atlas:* entry in compiled surface")
	}
}
