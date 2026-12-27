package uiplacementscatalog

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// templateValue is one leaf of the reviewed list: what Web released before templates, and what each template shows.
type templateValue[T comparable] struct {
	Released T `json:"released"`
	Standard T `json:"standard"`
	Compact  T `json:"compact"`
}

type templateValues struct {
	Scopes map[assistantwire.UIPlacementScope]struct {
		Entries []struct {
			RegionID   assistantwire.UIPlacementRegionID                       `json:"region_id"`
			ID         assistantwire.UIPlacementID                             `json:"id"`
			Visibility *templateValue[assistantwire.UIPlacementVisibility]     `json:"visibility"`
			Slot       *templateValue[assistantwire.UIPlacementSlotID]         `json:"slot"`
			Variant    *templateValue[assistantwire.UIPlacementEntryVariantID] `json:"variant"`
		} `json:"entries"`
		Regions map[assistantwire.UIPlacementRegionID]struct {
			Limit   *templateValue[int]                                `json:"limit"`
			Variant *templateValue[assistantwire.UIPlacementVariantID] `json:"variant"`
		} `json:"regions"`
	} `json:"scopes"`
}

type leafKey struct {
	scope  assistantwire.UIPlacementScope
	region assistantwire.UIPlacementRegionID
	id     assistantwire.UIPlacementID
	leaf   string
}

func readTemplateValues(t *testing.T) templateValues {
	t.Helper()
	raw, err := os.ReadFile("testdata/template_values.json")
	if err != nil {
		t.Fatal(err)
	}
	var values templateValues
	if err := json.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if len(values.Scopes) != 2 {
		t.Fatalf("scopes = %d, want both Web widths", len(values.Scopes))
	}
	return values
}

// Compact is stored as its difference from Standard, so the sheet holds exactly the reviewed leaves that differ.
func TestCompactSheetHoldsExactlyTheReviewedDifferences(t *testing.T) {
	want := map[leafKey]any{}
	for scope, values := range readTemplateValues(t).Scopes {
		for _, entry := range values.Entries {
			if v := entry.Visibility; v != nil && v.Standard != v.Compact {
				want[leafKey{scope, entry.RegionID, entry.ID, "visibility"}] = v.Compact
			}
			if v := entry.Slot; v != nil && v.Standard != v.Compact {
				want[leafKey{scope, entry.RegionID, entry.ID, "slot"}] = v.Compact
			}
			if v := entry.Variant; v != nil && v.Standard != v.Compact {
				want[leafKey{scope, entry.RegionID, entry.ID, "entry_variant"}] = v.Compact
			}
		}
		for region, values := range values.Regions {
			if v := values.Limit; v != nil && v.Standard != v.Compact {
				want[leafKey{scope, region, "", "limit"}] = v.Compact
			}
			if v := values.Variant; v != nil && v.Standard != v.Compact {
				want[leafKey{scope, region, "", "variant"}] = v.Compact
			}
		}
	}
	got := map[leafKey]any{}
	for _, bucket := range DefaultReleasedSource().WebTemplate(assistantwire.UIPlacementTemplateCompact) {
		if len(bucket.Order) != 0 || bucket.Indent != nil {
			t.Errorf("%s %s sets an order or an indent, which the reviewed list has no value for", bucket.Scope, bucket.RegionID)
		}
		if bucket.Limit != nil {
			got[leafKey{bucket.Scope, bucket.RegionID, "", "limit"}] = *bucket.Limit
		}
		if bucket.Variant != "" {
			got[leafKey{bucket.Scope, bucket.RegionID, "", "variant"}] = bucket.Variant
		}
		for _, entry := range bucket.Entries {
			if entry.Visibility != "" {
				got[leafKey{bucket.Scope, bucket.RegionID, entry.ID, "visibility"}] = entry.Visibility
			}
			if entry.Slot != "" {
				got[leafKey{bucket.Scope, bucket.RegionID, entry.ID, "slot"}] = entry.Slot
			}
			if entry.Variant != "" {
				got[leafKey{bucket.Scope, bucket.RegionID, entry.ID, "entry_variant"}] = entry.Variant
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		for key, value := range want {
			if got[key] != value {
				t.Errorf("%+v = %v, want %v", key, got[key], value)
			}
		}
		for key, value := range got {
			if _, ok := want[key]; !ok {
				t.Errorf("%+v = %v is not in the reviewed list", key, value)
			}
		}
	}
	if sheet := DefaultReleasedSource().WebTemplate(assistantwire.UIPlacementTemplateStandard); sheet != nil {
		t.Errorf("Standard sets %+v, want nothing on top of the released values", sheet)
	}
}

// The reviewed list names no entry with a released mount: those keep the value each surface released.
func TestTemplatesLeaveMountedEntriesAlone(t *testing.T) {
	catalog := PublicCatalog()
	for scope, values := range readTemplateValues(t).Scopes {
		for _, value := range values.Entries {
			region, ok := catalog.Region(value.RegionID)
			if !ok {
				t.Fatalf("unknown region %s", value.RegionID)
			}
			found := false
			for _, entry := range region.Entries() {
				if entry.ID() != value.ID {
					continue
				}
				state, offered := entry.Scope(scope)
				found = offered
				if names := state.Released().MountNames(); len(names) != 0 {
					t.Errorf("%s %s has released mounts %v", scope, value.ID, names)
				}
			}
			if !found {
				t.Errorf("%s does not offer %s", scope, value.ID)
			}
		}
	}
}
