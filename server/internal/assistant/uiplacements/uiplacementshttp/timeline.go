package uiplacementshttp

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// PublicTimelineRecommendation returns the public entry-presentation recommendation with the timeline catalog attached.
// The assistant composition root shares this with the HTTP and settings tool paths so derived fold evaluation uses one catalog.
func PublicTimelineRecommendation() assistantwire.UIPlacementRecommendation {
	return timelineRecommendation(presentationRecommendation(publicRecommendation(), true))
}

// SettingKey returns the settings row key for one placement owner.
func SettingKey(owner assistantwire.UIPlacementOwnerRef) string {
	return settingKey(owner)
}

// timelineCatalogHosts lists every host that supports public timeline placement settings.
var timelineCatalogHosts = []string{"web", "ios", "macos", "android", "harmony"}

// timelineRetiredCatalogClasses are classes the settings catalog no longer offers because neither can actually enter
// the timeline grouping path (mode changes are a separate transcript source; compaction recaps are standalone markers).
// The wire vocabulary and the baseline sheet still carry them so saved values, old clients and plan/apply behavior
// keep working; only the selectable catalog list retires them.
var timelineRetiredCatalogClasses = map[assistantwire.UIPlacementTimelineClassID]struct{}{
	assistantwire.UIPlacementTimelineClassIDModeChange:      {},
	assistantwire.UIPlacementTimelineClassIDCompactionRecap: {},
}

// timelineCatalogClassIDs returns the contract class order offered by the settings catalog.
func timelineCatalogClassIDs() []assistantwire.UIPlacementTimelineClassID {
	ids := make([]assistantwire.UIPlacementTimelineClassID, 0, len(assistantwire.UIPlacementTimelineClassIDs)-len(timelineRetiredCatalogClasses))
	for _, class := range assistantwire.UIPlacementTimelineClassIDs {
		if _, retired := timelineRetiredCatalogClasses[class]; retired {
			continue
		}
		ids = append(ids, class)
	}
	return ids
}

// timelineRecommendation adds the negotiated timeline catalog and baseline to a copy of the selected legacy
// recommendation. The digest is then recomputed over the complete payload; old requests never receive this copy.
func timelineRecommendation(base assistantwire.UIPlacementRecommendation) assistantwire.UIPlacementRecommendation {
	rec := base
	entries := make([]assistantwire.UIPlacementTimelineEntry, 0, len(assistantwire.UIPlacementTimelineClassIDs))
	for _, class := range assistantwire.UIPlacementTimelineClassIDs {
		position := defaultTimelinePosition(class)
		entries = append(entries, assistantwire.UIPlacementTimelineEntry{ClassID: class, Position: position})
	}
	catalogClasses := timelineCatalogClassIDs()
	catalog := make([]assistantwire.UIPlacementTimelineCatalogEntry, 0, len(catalogClasses))
	for _, class := range catalogClasses {
		catalog = append(catalog, assistantwire.UIPlacementTimelineCatalogEntry{
			ClassID: class, Hosts: slices.Clone(timelineCatalogHosts), DefaultPosition: defaultTimelinePosition(class),
		})
	}
	rec.Timeline = &assistantwire.UIPlacementTimelineRecommendation{
		Catalog: catalog,
		Baseline: []assistantwire.UIPlacementTimelineBucket{{
			Scope:             "global",
			Entries:           entries,
			InitialDisclosure: assistantwire.UIPlacementTimelineDisclosureCollapsed,
			Grouping:          assistantwire.UIPlacementTimelineGroupingAdjacent,
			Style:             assistantwire.UIPlacementTimelineStyleCompact,
		}},
		Disclosures: assistantwire.UIPlacementTimelineDisclosures,
		Groupings:   assistantwire.UIPlacementTimelineGroupings,
		Styles:      assistantwire.UIPlacementTimelineStyles,
	}
	rec.Digest = ""
	return withDigest(rec)
}

// The seven classes already produced by the legacy background fold start inside the group. Newer cards, receipts,
// briefings and records start as separate timeline entries; an explicit adoption or edit can change every position.
func defaultTimelinePosition(class assistantwire.UIPlacementTimelineClassID) assistantwire.UIPlacementTimelinePosition {
	switch class {
	case assistantwire.UIPlacementTimelineClassIDSupervision,
		assistantwire.UIPlacementTimelineClassIDConversationRelay,
		assistantwire.UIPlacementTimelineClassIDPatrolFollowup,
		assistantwire.UIPlacementTimelineClassIDScheduledTask,
		assistantwire.UIPlacementTimelineClassIDSettledApproval,
		assistantwire.UIPlacementTimelineClassIDExtensionInfo,
		assistantwire.UIPlacementTimelineClassIDTaskDoneNotice:
		return assistantwire.UIPlacementTimelinePositionInside
	default:
		return assistantwire.UIPlacementTimelinePositionOutside
	}
}

func hasTimelineOperations(operations []assistantwire.UIPlacementOp) bool {
	for _, op := range operations {
		switch op.Op {
		case assistantwire.UIPlacementOpAdoptTimelineBaseline,
			assistantwire.UIPlacementOpTakeOverTimeline,
			assistantwire.UIPlacementOpSetTimelinePosition,
			assistantwire.UIPlacementOpSetTimelineScene,
			assistantwire.UIPlacementOpClearTimelineOverride:
			return true
		}
	}
	return false
}

func hasTimelineAdoption(operations []assistantwire.UIPlacementOp) bool {
	for _, op := range operations {
		if op.Op == assistantwire.UIPlacementOpAdoptTimelineBaseline || op.Op == assistantwire.UIPlacementOpTakeOverTimeline {
			return true
		}
	}
	return false
}

// timelineAdoptionPending inspects only the stored adoption marker. A missing section is the unadopted zero value;
// malformed JSON reports false so the normal row decode rejects the request before any profile read.
func timelineAdoptionPending(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var row struct {
		Timeline json.RawMessage `json:"timeline"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return false
	}
	if len(row.Timeline) == 0 || string(row.Timeline) == "null" {
		return true
	}
	var section struct {
		Adopted bool `json:"adopted"`
	}
	if err := json.Unmarshal(row.Timeline, &section); err != nil {
		return false
	}
	return !section.Adopted
}

// readTimelineFold performs the one authoritative legacy read needed by a first adoption. Later adoptions and every
// other timeline edit leave fold nil and therefore never touch the profile store.
func (h handler) readTimelineFold(ctx context.Context, raw json.RawMessage, fold *bool) (*bool, error) {
	if fold != nil || h.backgroundActivity == nil || !timelineAdoptionPending(raw) {
		return fold, nil
	}
	value, err := h.backgroundActivity.Folded(ctx)
	if err != nil {
		return nil, err
	}
	return &value, nil
}

func timelineRecommendationForView(view placementView) assistantwire.UIPlacementRecommendation {
	if view.timeline && view.recommendation.Timeline != nil {
		return view.recommendation
	}
	return timelineRecommendation(view.recommendation)
}

// timelineIsAdopted reports whether raw carries a valid timeline section with adopted=true.
func timelineIsAdopted(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var row struct {
		Timeline struct {
			Adopted bool `json:"adopted"`
		} `json:"timeline"`
	}
	return json.Unmarshal(raw, &row) == nil && row.Timeline.Adopted
}

// recommendationWithTimeline attaches the timeline catalog/baseline to a copy of view.recommendation when attach is
// true and the view did not negotiate timeline=1, preserving view.recommendation.Digest so legacy adoption/plan digests
// keep matching while adopted timeline evaluation still sees the full timeline catalog.
func recommendationWithTimeline(view placementView, attach bool) assistantwire.UIPlacementRecommendation {
	rec := view.recommendation
	if attach && rec.Timeline == nil {
		rec.Timeline = timelineRecommendationForView(view).Timeline
	}
	return rec
}

// reconcileReadWithFold resolves adopted timeline rollback divergence (mirrored_fold != profileFold) and returns
// the read record to project plus the effective fold boolean (derived from timeline once adopted, or profileFold before).
func reconcileReadWithFold(raw json.RawMessage, view placementView, profileFold bool) (uiplacementsadapt.Record, bool, bool, error) {
	record := view.record(raw)
	reconciled, err := uiplacementsadapt.ReconcileTimelineFold(record, timelineRecommendationForView(view), profileFold)
	if err != nil {
		return record, profileFold, false, err
	}
	effectiveFold := profileFold
	if reconciled.TargetFold != nil {
		effectiveFold = *reconciled.TargetFold
	}
	return reconciled, effectiveFold, reconciled.TimelineAdopted, nil
}
