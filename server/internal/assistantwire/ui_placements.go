package assistantwire

import (
	"net/url"
	"slices"
)

const (
	// CapabilityUIPlacementsV1 is a live Manager read/write capability. The Hub publishes it for the public owner.
	CapabilityUIPlacementsV1    = "ui_placements_v1"
	UIPlacementsPath            = "/api/v1/navigation/placements"
	PrivateUIPlacementsPath     = "/api/v1/managers/{id}/navigation/placements"
	RouteUIPlacementsGet        = "GET " + UIPlacementsPath
	RouteUIPlacementsPatch      = "PATCH " + UIPlacementsPath
	RoutePrivatePlacementsGet   = "GET " + PrivateUIPlacementsPath
	RoutePrivatePlacementsPatch = "PATCH " + PrivateUIPlacementsPath
	UIPlacementBodyMax          = 64 << 10

	// After hello advertises both placement capabilities, send ?view=ui_placements_entry_presentation_v1
	// on every public GET and PATCH. Omission selects the original two regions. Use the selected view's
	// recommendation digest for adoption; revisions and invalidations are shared across views.
	CapabilityUIPlacementsEntryPresentationV1 = "ui_placements_entry_presentation_v1"

	// CapabilityUIPlacementsTimelineV1 advertises the optional timeline section and its named write operations.
	// Clients send ?timeline=1 on public GET/PATCH after hello declares it; omission keeps the old wire body.
	CapabilityUIPlacementsTimelineV1 = "ui_placements_timeline_v1"
	UIPlacementTimelineQuery         = "timeline"

	// CapabilityUIPlacementsComposerSlotsV1 advertises the left/right composer slots under the entry-presentation
	// view. Clients send ?view=ui_placements_entry_presentation_v1&composer_slots=1 on public GET/PATCH after hello
	// declares it; omission keeps the legacy in-composer response while the stored row stays canonical.
	CapabilityUIPlacementsComposerSlotsV1 = "ui_placements_composer_slots_v1"
	UIPlacementComposerSlotsQuery         = "composer_slots"

	// CapabilityUIPlacementsResolvedV1 advertises server-resolved effective layouts (?resolved=<host> paired with
	// ?view=ui_placements_entry_presentation_v1). Published only by the public layout owner when its catalog is wired.
	CapabilityUIPlacementsResolvedV1 = "ui_placements_resolved_v1"
	UIPlacementResolvedQuery         = "resolved"

	// CapabilityUIPlacementsPlanV1 advertises stateless server diff plans (GET /api/v1/navigation/placements/plan)
	// and the batch-exclusive apply_plan PATCH operation. Published only by the public layout owner when its catalog is wired.
	CapabilityUIPlacementsPlanV1 = "ui_placements_plan_v1"
	UIPlacementsPlanPath         = "/api/v1/navigation/placements/plan"
	RouteUIPlacementsPlanGet     = "GET " + UIPlacementsPlanPath
	UIPlacementPlanScopeQuery    = "scope"
	UIPlacementPlanSourceQuery   = "source"
	UIPlacementPlanPresetQuery   = "preset"

	// CapabilityUIPlacementsTimelineV2 advertises public timeline takeover (take_over_timeline) and bridged legacy
	// fold compatibility. Defined in the wire contract ahead of server activation.
	CapabilityUIPlacementsTimelineV2 = "ui_placements_timeline_v2"

	// CapabilityUIPlacementsTemplatesV1 advertises the built-in Web templates: the batch-exclusive switch_template write
	// and ?templates=1|layouts on an entry-presentation GET, which adds web_template to the answer. layouts also
	// returns the effective Web layout of both templates. Omission keeps the old response.
	CapabilityUIPlacementsTemplatesV1 = "ui_placements_templates_v1"
	UIPlacementTemplatesQuery         = "templates"
	UIPlacementTemplatesLayouts       = "layouts"

	// UIPlacementHubHeader is stamped by the Hub on placement requests forwarded over the Manager bus.
	UIPlacementHubHeader        = "X-Persona-Placement-Hub"
	UIPlacementChangedType      = "ui_placements_changed"
	CodeUIPlacementsUnavailable = "ui_placements_unavailable"
)

// UIPlacementCapabilities returns the public capability list supported by a live Manager connection.
func UIPlacementCapabilities(present []string) []string {
	capabilities := []string{CapabilityUIPlacementsV1}
	for _, capability := range []string{CapabilityUIPlacementsEntryPresentationV1, CapabilityUIPlacementsTimelineV1, CapabilityUIPlacementsTimelineV2, CapabilityUIPlacementsComposerSlotsV1, CapabilityUIPlacementsResolvedV1, CapabilityUIPlacementsPlanV1, CapabilityUIPlacementsTemplatesV1, CapabilityUIPlacementsUsageV1} {
		if slices.Contains(present, capability) {
			capabilities = append(capabilities, capability)
		}
	}
	return capabilities
}

// IsUIPlacementCapability reports whether a feature flag is reserved for Hub negotiation of the public placement owner.
func IsUIPlacementCapability(feature string) bool {
	switch feature {
	case CapabilityUIPlacementsV1,
		CapabilityUIPlacementsEntryPresentationV1,
		CapabilityUIPlacementsTimelineV1,
		CapabilityUIPlacementsTimelineV2,
		CapabilityUIPlacementsComposerSlotsV1,
		CapabilityUIPlacementsResolvedV1,
		CapabilityUIPlacementsPlanV1,
		CapabilityUIPlacementsTemplatesV1,
		CapabilityUIPlacementsUsageV1:
		return true
	default:
		return false
	}
}

// IsUIPlacementRoute reports whether an HTTP route pattern belongs to the UI placements resource family.
func IsUIPlacementRoute(pattern string) bool {
	return IsUIPlacementUsageRoute(pattern) ||
		pattern == RouteUIPlacementsGet ||
		pattern == RouteUIPlacementsPatch ||
		pattern == RouteUIPlacementsPlanGet ||
		pattern == RoutePrivatePlacementsGet ||
		pattern == RoutePrivatePlacementsPatch
}

// UIPlacementCapabilitiesMet reports whether a placement Manager's advertised capabilities satisfy the route and query.
func UIPlacementCapabilitiesMet(pattern string, query url.Values, capabilities []string) bool {
	if IsUIPlacementUsageRoute(pattern) && !slices.Contains(capabilities, CapabilityUIPlacementsUsageV1) {
		return false
	}
	if pattern == RouteUIPlacementsPlanGet && !slices.Contains(capabilities, CapabilityUIPlacementsPlanV1) {
		return false
	}
	return UIPlacementQueriesSupported(query, capabilities)
}

// ValidUIPlacementTimelineQuery accepts omission or exactly ?timeline=1.
func ValidUIPlacementTimelineQuery(query url.Values) bool {
	return validOptionalOneQuery(query, UIPlacementTimelineQuery)
}

// ValidUIPlacementComposerSlotsQuery accepts omission or exactly ?composer_slots=1.
func ValidUIPlacementComposerSlotsQuery(query url.Values) bool {
	return validOptionalOneQuery(query, UIPlacementComposerSlotsQuery)
}

// ValidUIPlacementResolvedQuery accepts omission or a single supported host (?resolved=web|ios|macos|android|harmony).
func ValidUIPlacementResolvedQuery(query url.Values) bool {
	values, requested := query[UIPlacementResolvedQuery]
	return !requested || len(values) == 1 && UIPlacementHost(values[0]).Valid()
}

// ValidUIPlacementTemplatesQuery accepts omission, ?templates=1 or ?templates=layouts.
func ValidUIPlacementTemplatesQuery(query url.Values) bool {
	return validOptionalOneQuery(query, UIPlacementTemplatesQuery) ||
		slices.Equal(query[UIPlacementTemplatesQuery], []string{UIPlacementTemplatesLayouts})
}

// ValidUIPlacementQueries validates every optional query parameter on the placement routes.
func ValidUIPlacementQueries(query url.Values) bool {
	return ValidUIPlacementTimelineQuery(query) && ValidUIPlacementComposerSlotsQuery(query) && ValidUIPlacementResolvedQuery(query) && ValidUIPlacementTemplatesQuery(query)
}

// UIPlacementQueriesSupported reports whether capabilities cover every optional query parameter in query.
func UIPlacementQueriesSupported(query url.Values, capabilities []string) bool {
	return (!query.Has("view") || slices.Contains(capabilities, CapabilityUIPlacementsEntryPresentationV1)) &&
		(!query.Has(UIPlacementTimelineQuery) || slices.Contains(capabilities, CapabilityUIPlacementsTimelineV1)) &&
		(!query.Has(UIPlacementComposerSlotsQuery) || slices.Contains(capabilities, CapabilityUIPlacementsComposerSlotsV1)) &&
		(!query.Has(UIPlacementResolvedQuery) || slices.Contains(capabilities, CapabilityUIPlacementsResolvedV1)) &&
		(!query.Has(UIPlacementTemplatesQuery) || slices.Contains(capabilities, CapabilityUIPlacementsTemplatesV1))
}

func validOptionalOneQuery(query url.Values, key string) bool {
	values, requested := query[key]
	return !requested || len(values) == 1 && values[0] == "1"
}

func init() {
	Routes = append(Routes, RouteUIPlacementsGet, RouteUIPlacementsPatch, RouteUIPlacementsPlanGet, RoutePrivatePlacementsGet, RoutePrivatePlacementsPatch)
}

// UIPlacementChangedEvent invalidates one owner's state. Clients reread the owner named in the event.
type UIPlacementChangedEvent struct {
	Type UIPlacementEventType `json:"type"`
	UIPlacementInvalidation
}

// UIPlacementEventType identifies the placement invalidation envelope on the WebSocket.
type UIPlacementEventType string

// UIPlacementState contains the accepted layout, the previewable recommendation and the effective
// Manager projections for the shared scopes and any projectable scopes named in the layout or recommendation.
// ProtectedUndo is present only while the current revision still matches the latest grouped adoption commit.
type UIPlacementState struct {
	Layout         UIPlacementLayout         `json:"layout"`
	Recommendation UIPlacementRecommendation `json:"recommendation"`
	Effective      []UIPlacementBucket       `json:"effective"`
	// EffectiveTimeline is the core-computed timeline projection for each projectable scope. It is present only on a
	// timeline-negotiated read (?timeline=1); older clients omit it. The wire type is the existing timeline bucket.
	EffectiveTimeline []UIPlacementTimelineBucket `json:"effective_timeline,omitempty"`
	ProtectedUndo     *UIPlacementProtectedUndo   `json:"protected_undo,omitempty"`
	// Resolved holds the server-computed effective layout for all form factors of the requested host when negotiated
	// with ?resolved=<host>&view=ui_placements_entry_presentation_v1. Omitted on legacy requests.
	Resolved []UIPlacementResolvedBucket `json:"resolved,omitempty"`
	// WebTemplate tells which Web arrangement is in effect when negotiated with ?templates=. Omitted otherwise.
	WebTemplate *UIPlacementTemplateState `json:"web_template,omitempty"`
}
