package uiplacementshttp

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// retiredTimelineCatalogClasses are the two timeline classes the server no longer offers as foldable options. Neither
// enters the timeline grouping path today, so offering the choice was misleading. Their enum/wire values and every
// stored value remain valid for old layouts and other interfaces.
var retiredTimelineCatalogClasses = []assistantwire.UIPlacementTimelineClassID{
	assistantwire.UIPlacementTimelineClassIDModeChange,
	assistantwire.UIPlacementTimelineClassIDCompactionRecap,
}

// offeredTimelineCatalogClasses returns the contract class order with the retired options removed.
func offeredTimelineCatalogClasses() []assistantwire.UIPlacementTimelineClassID {
	out := make([]assistantwire.UIPlacementTimelineClassID, 0, len(assistantwire.UIPlacementTimelineClassIDs)-len(retiredTimelineCatalogClasses))
	for _, id := range assistantwire.UIPlacementTimelineClassIDs {
		if !slices.Contains(retiredTimelineCatalogClasses, id) {
			out = append(out, id)
		}
	}
	return out
}

func TestTimelineCatalogOmitsRetiredUnfoldableClasses(t *testing.T) {
	f := newTimelineFixture(t)
	state := f.get(t, "?timeline=1")
	tl := state.Recommendation.Timeline
	if tl == nil {
		t.Fatal("timeline recommendation missing")
	}

	wantCatalog := offeredTimelineCatalogClasses()
	if len(tl.Catalog) != len(wantCatalog) {
		t.Fatalf("catalog has %d entries, want %d: %+v", len(tl.Catalog), len(wantCatalog), tl.Catalog)
	}
	gotCatalog := make([]assistantwire.UIPlacementTimelineClassID, 0, len(tl.Catalog))
	for _, entry := range tl.Catalog {
		gotCatalog = append(gotCatalog, entry.ClassID)
		if slices.Contains(retiredTimelineCatalogClasses, entry.ClassID) {
			t.Fatalf("catalog still offers retired class %q", entry.ClassID)
		}
		if !slices.Equal(entry.Hosts, timelineCatalogHosts) {
			t.Fatalf("class %q hosts=%v, want %v", entry.ClassID, entry.Hosts, timelineCatalogHosts)
		}
	}
	if !slices.Equal(gotCatalog, wantCatalog) {
		t.Fatalf("catalog order/classes=%v, want %v", gotCatalog, wantCatalog)
	}

	// The baseline keeps the complete default sheet. It is the sheet adoption/takeover materializes and the plan diff
	// targets; dropping the retired classes there would change saved/old-client behavior, so they stay with their
	// historical default outside. The catalog is the selectable options list and is the only place that retires them.
	if len(tl.Baseline) != 1 {
		t.Fatalf("baseline buckets=%d, want 1", len(tl.Baseline))
	}
	entries := tl.Baseline[0].Entries
	if len(entries) != len(assistantwire.UIPlacementTimelineClassIDs) {
		t.Fatalf("baseline entries=%d, want full %d", len(entries), len(assistantwire.UIPlacementTimelineClassIDs))
	}
	for _, retired := range retiredTimelineCatalogClasses {
		var found bool
		for _, entry := range entries {
			if entry.ClassID != retired {
				continue
			}
			found = true
			if entry.Position != assistantwire.UIPlacementTimelinePositionOutside {
				t.Fatalf("baseline %s position=%q, want outside", retired, entry.Position)
			}
		}
		if !found {
			t.Fatalf("baseline must retain retired class %s for compatibility", retired)
		}
	}
}

func layoutTimelinePosition(t *testing.T, section *assistantwire.UIPlacementTimelineSection, scope assistantwire.UIPlacementScope, class assistantwire.UIPlacementTimelineClassID) assistantwire.UIPlacementTimelinePosition {
	t.Helper()
	if section == nil {
		return ""
	}
	for _, bucket := range append(append([]assistantwire.UIPlacementTimelineBucket{}, section.Baseline...), section.Overrides...) {
		if bucket.Scope != scope {
			continue
		}
		for _, entry := range bucket.Entries {
			if entry.ClassID == class {
				return entry.Position
			}
		}
	}
	return ""
}

// TestTimelineRetiredClassPositionsSurviveOtherEdits proves saved values for the retired classes are neither lost on
// read nor rewritten when the user edits a different class. Direct writes for these classes stay accepted.
func TestTimelineRetiredClassPositionsSurviveOtherEdits(t *testing.T) {
	f := newTimelineFixture(t)
	first := f.get(t, "?timeline=1")

	save := timelinePatch(first,
		timelinePositionOp("global", assistantwire.UIPlacementTimelineClassIDModeChange, assistantwire.UIPlacementTimelinePositionInside),
		timelinePositionOp("global", assistantwire.UIPlacementTimelineClassIDCompactionRecap, assistantwire.UIPlacementTimelinePositionInside),
	)
	response[assistantwire.UIPlacementReceipt](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath+"?timeline=1", save), http.StatusOK)

	afterSave := f.get(t, "?timeline=1")
	if got := layoutTimelinePosition(t, afterSave.Layout.Timeline, "global", assistantwire.UIPlacementTimelineClassIDModeChange); got != "inside" {
		t.Fatalf("saved mode_change position=%q, want inside", got)
	}
	if got := layoutTimelinePosition(t, afterSave.Layout.Timeline, "global", assistantwire.UIPlacementTimelineClassIDCompactionRecap); got != "inside" {
		t.Fatalf("saved compaction_recap position=%q, want inside", got)
	}

	// Edit a different, still-offered class in the same scope.
	edit := timelinePatch(afterSave,
		timelinePositionOp("global", assistantwire.UIPlacementTimelineClassIDSupervision, assistantwire.UIPlacementTimelinePositionOutside),
	)
	response[assistantwire.UIPlacementReceipt](t,
		f.request(t, http.MethodPatch, assistantwire.UIPlacementsPath+"?timeline=1", edit), http.StatusOK)

	afterEdit := f.get(t, "?timeline=1")
	if got := layoutTimelinePosition(t, afterEdit.Layout.Timeline, "global", assistantwire.UIPlacementTimelineClassIDModeChange); got != "inside" {
		t.Fatalf("mode_change lost after editing another class: got %q, want inside", got)
	}
	if got := layoutTimelinePosition(t, afterEdit.Layout.Timeline, "global", assistantwire.UIPlacementTimelineClassIDCompactionRecap); got != "inside" {
		t.Fatalf("compaction_recap lost after editing another class: got %q, want inside", got)
	}
	if got := layoutTimelinePosition(t, afterEdit.Layout.Timeline, "global", assistantwire.UIPlacementTimelineClassIDSupervision); got != "outside" {
		t.Fatalf("supervision edit not persisted: got %q, want outside", got)
	}
}

// TestTimelineCatalogRetirementAddsNoRecommendationPlanChanges verifies the catalog reduction alone does not create a
// recommendation update for an aligned adopted layout, and that the offered classes keep their projected positions.
func TestTimelineCatalogRetirementAddsNoRecommendationPlanChanges(t *testing.T) {
	store := &platformtest.MemStore{}
	bridge := &timelineBridgeCounter{}
	bridge.folded.Store(true)
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
		UpgradeBaseline,
		WithReleasedCatalog(uiplacementscatalog.DefaultReleasedSource()),
		WithBackgroundActivityBridge(bridge.bridge()),
	)

	const timelineQuery = "view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&timeline=1"
	placementsURL := assistantwire.UIPlacementsPath + "?" + timelineQuery
	initial := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, placementsURL, "home-hub", "full", nil), http.StatusOK)
	response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, placementsURL, "home-hub", "full",
		encode(t, timelinePatch(initial, timelineAdoptionOp(initial)))), http.StatusOK)

	planURL := assistantwire.UIPlacementsPlanPath + "?scope=web:regular&source=recommendation&" + timelineQuery
	plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
	if len(plan.TimelineChanges) != 0 {
		t.Fatalf("aligned adopted layout must produce no timeline recommendation changes after catalog retirement: %+v", plan.TimelineChanges)
	}

	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, placementsURL, "home-hub", "full", nil), http.StatusOK)
	for _, class := range offeredTimelineCatalogClasses() {
		want := defaultTimelinePosition(class)
		if got := effectiveTimelinePosition(state.EffectiveTimeline, "web:regular", class); got != want {
			t.Fatalf("offered class %s effective position=%q, want default %q", class, got, want)
		}
	}
}
