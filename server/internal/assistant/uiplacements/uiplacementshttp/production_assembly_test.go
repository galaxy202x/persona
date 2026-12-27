package uiplacementshttp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementshttp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type releasedWithoutPlanCatalog struct{}

func (releasedWithoutPlanCatalog) ReleasedForHost(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementResolvedBucket {
	return uiplacementscatalog.ReleasedForHost(host)
}

func (releasedWithoutPlanCatalog) OrderGroups() map[assistantwire.UIPlacementRegionID][][]assistantwire.UIPlacementID {
	return uiplacementscatalog.OrderGroups()
}

// TestProductionAssemblyUIPlacementPlanCapabilityMatchesCatalog guards the production Manager assembly:
//   - Production assistant.New(...) injects uiplacementscatalog.DefaultReleasedSource() once via
//     WithReleasedCatalog, satisfying both ReleasedSource and PlanCatalogSource, and serving both
//     ?resolved=<host> and GET /plan end-to-end.
//   - All five hosts have non-empty released buckets, and VisibilityLockedEntries, LegacyFoldTarget, and
//     PresetGlobalTargets(compact_focus) are non-empty and consistent with uiplacementscatalog.
//   - WithCapabilities announces ui_placements_plan_v1 only when both store and a PlanCatalogSource-capable
//     ReleasedSource are wired.
func TestProductionAssemblyUIPlacementPlanCapabilityMatchesCatalog(t *testing.T) {
	store := &platformtest.MemStore{}
	svc := assistant.New(assistant.Options{
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
	})

	// 1. Production ServeHTTP serves ?resolved=web and GET /plan using the single injected real catalog.
	resolvedReq := httptest.NewRequest(http.MethodGet,
		assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1+"&composer_slots=1&resolved=web", nil)
	resolvedReq.Header.Set(assistantwire.UIPlacementHubHeader, "example-hub")
	resolvedW := httptest.NewRecorder()
	svc.ServeHTTP(resolvedW, resolvedReq)
	if resolvedW.Code != http.StatusOK {
		t.Fatalf("production GET ?resolved=web: status=%d body=%s", resolvedW.Code, resolvedW.Body.String())
	}
	var state assistantwire.UIPlacementState
	if err := json.Unmarshal(resolvedW.Body.Bytes(), &state); err != nil {
		t.Fatalf("decode resolved state: %v", err)
	}
	if len(state.Resolved) == 0 {
		t.Fatalf("production GET ?resolved=web returned empty resolved buckets")
	}

	planReq := httptest.NewRequest(http.MethodGet,
		assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=recommendation&view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1+"&composer_slots=1", nil)
	planReq.Header.Set(assistantwire.UIPlacementHubHeader, "example-hub")
	planW := httptest.NewRecorder()
	svc.ServeHTTP(planW, planReq)
	if planW.Code != http.StatusOK {
		t.Fatalf("production GET /plan: status=%d body=%s", planW.Code, planW.Body.String())
	}
	var plan assistantwire.UIPlacementPlan
	if err := json.Unmarshal(planW.Body.Bytes(), &plan); err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	if plan.PlanDigest == "" {
		t.Fatalf("production GET /plan returned empty plan_digest")
	}

	// 2. Verify the real catalog wired in production has non-empty host released data and plan metadata.
	catalog := uiplacementscatalog.DefaultReleasedSource()
	for _, host := range assistantwire.UIPlacementHosts {
		if len(catalog.ReleasedForHost(host)) == 0 {
			t.Fatalf("real catalog ReleasedForHost(%q) is empty", host)
		}
	}
	if len(catalog.VisibilityLockedEntries()) == 0 {
		t.Fatalf("real catalog VisibilityLockedEntries is empty")
	}
	if catalog.LegacyFoldTarget() == nil {
		t.Fatalf("real catalog LegacyFoldTarget is nil")
	}
	if len(catalog.PresetGlobalTargets(uiplacementscatalog.CompactFocusPresetID)) == 0 {
		t.Fatalf("real catalog PresetGlobalTargets(compact_focus) is empty")
	}

	// 3. Capability announcement gating: ui_placements_plan_v1 is advertised only when real catalog is injected.
	withCatalog := uiplacementshttp.WithCapabilities(nil, store, catalog)
	if !slices.Contains(withCatalog, assistantwire.CapabilityUIPlacementsResolvedV1) ||
		!slices.Contains(withCatalog, assistantwire.CapabilityUIPlacementsPlanV1) {
		t.Fatalf("WithCapabilities with real catalog = %v, want resolved_v1 and plan_v1", withCatalog)
	}
	withoutCatalog := uiplacementshttp.WithCapabilities(nil, store, nil)
	if slices.Contains(withoutCatalog, assistantwire.CapabilityUIPlacementsResolvedV1) ||
		slices.Contains(withoutCatalog, assistantwire.CapabilityUIPlacementsPlanV1) {
		t.Fatalf("WithCapabilities with nil catalog = %v, must not announce resolved_v1 or plan_v1", withoutCatalog)
	}
	releasedOnly := uiplacementshttp.WithCapabilities(nil, store, releasedWithoutPlanCatalog{})
	if !slices.Contains(releasedOnly, assistantwire.CapabilityUIPlacementsResolvedV1) ||
		slices.Contains(releasedOnly, assistantwire.CapabilityUIPlacementsPlanV1) {
		t.Fatalf("WithCapabilities with released-only source = %v, want resolved_v1 only", releasedOnly)
	}
	withoutStore := uiplacementshttp.WithCapabilities(nil, nil, catalog)
	if len(withoutStore) != 0 {
		t.Fatalf("WithCapabilities with nil store = %v, want empty", withoutStore)
	}
}
