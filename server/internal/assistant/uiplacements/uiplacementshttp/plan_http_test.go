package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// releasedOnlySource implements only ReleasedSource (not PlanCatalogSource) to test fail-closed partial wiring.
type releasedOnlySource struct{}

func (releasedOnlySource) ReleasedForHost(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementResolvedBucket {
	return uiplacementscatalog.ReleasedForHost(host)
}

func (releasedOnlySource) OrderGroups() map[assistantwire.UIPlacementRegionID][][]assistantwire.UIPlacementID {
	return uiplacementscatalog.OrderGroups()
}

func TestPlanUnavailableWithoutCatalogSource(t *testing.T) {
	store := &platformtest.MemStore{}
	published := 0
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {
		published++
	}, UpgradeBaseline)

	// GET /plan must fail closed with 503 ui_placements_unavailable when no real catalog is injected.
	planResp := uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=recommendation", "home-hub", "full", nil)
	if planResp.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /plan without catalog status = %d, want 503 (body: %s)", planResp.Code, planResp.Body.String())
	}
	var errBody struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(planResp.Body.Bytes(), &errBody); err != nil || errBody.Code != assistantwire.CodeUIPlacementsUnavailable {
		t.Fatalf("GET /plan without catalog body = %s, want %q", planResp.Body.String(), assistantwire.CodeUIPlacementsUnavailable)
	}

	// PATCH apply_plan must also fail closed with 503 ui_placements_unavailable.
	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, "home-hub", "full", nil), http.StatusOK)
	body, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    state.Layout.Owner,
		Revision: state.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   state.Layout.Revision,
			PlanDigest: "digest-1",
			Scope:      "web:regular",
			Source:     &assistantwire.UIPlacementPlanSource{Kind: assistantwire.UIPlacementPlanSourceKindRecommendation},
			Selected:   []string{"core/conversation.header:core/conversation.tasks:visibility"},
		}},
	})
	patchResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", body)
	if patchResp.Code != http.StatusServiceUnavailable {
		t.Fatalf("PATCH apply_plan without catalog status = %d, want 503 (body: %s)", patchResp.Code, patchResp.Body.String())
	}
	if err := json.Unmarshal(patchResp.Body.Bytes(), &errBody); err != nil || errBody.Code != assistantwire.CodeUIPlacementsUnavailable {
		t.Fatalf("PATCH apply_plan without catalog body = %s, want %q", patchResp.Body.String(), assistantwire.CodeUIPlacementsUnavailable)
	}
	if published != 0 {
		t.Fatalf("unavailable apply_plan published %d invalidations", published)
	}

	// Partial wiring (only ReleasedCatalog or only PlanCatalogSource) must also fail closed with 503.
	for _, tc := range []struct {
		name string
		opt  RouteOption
	}{
		{name: "released-only", opt: WithReleasedCatalog(releasedOnlySource{})},
		{name: "plan-only", opt: WithPlanCatalogSource(uiplacementscatalog.DefaultReleasedSource())},
	} {
		partialMux := http.NewServeMux()
		Routes(muxBinder(partialMux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {
			published++
		}, UpgradeBaseline, tc.opt)
		partialPlan := uiPlacementRequest(partialMux, http.MethodGet,
			assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=recommendation", "home-hub", "full", nil)
		if partialPlan.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s GET /plan status = %d, want 503", tc.name, partialPlan.Code)
		}
		partialPatch := uiPlacementRequest(partialMux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", body)
		if partialPatch.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s PATCH apply_plan status = %d, want 503", tc.name, partialPatch.Code)
		}
	}
	if published != 0 {
		t.Fatalf("partial-wired apply_plan published %d invalidations", published)
	}
}

func TestPlanFailsClosedOnBackgroundFoldReadError(t *testing.T) {
	store := &platformtest.MemStore{}
	bridge := NewBackgroundActivityBridge(
		func(context.Context) (bool, error) { return false, errors.New("profile read failed") },
		func(context.Context, bool) error { return nil },
	)
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
		UpgradeBaseline, WithReleasedCatalog(uiplacementscatalog.DefaultReleasedSource()), WithBackgroundActivityBridge(bridge))

	// GET /plan must fail closed with 503 rather than computing a plan missing the legacy fold input.
	planResp := uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=preset&preset=compact_focus", "home-hub", "full", nil)
	if planResp.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /plan on Folded error status = %d, want 503 (body: %s)", planResp.Code, planResp.Body.String())
	}
	var errBody struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(planResp.Body.Bytes(), &errBody); err != nil || errBody.Code != assistantwire.CodeUIPlacementsUnavailable {
		t.Fatalf("GET /plan on Folded error body = %s, want %q", planResp.Body.String(), assistantwire.CodeUIPlacementsUnavailable)
	}

	// PATCH apply_plan must equally fail closed with 503 on Folded error.
	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath, "home-hub", "full", nil), http.StatusOK)
	body, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    state.Layout.Owner,
		Revision: state.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   state.Layout.Revision,
			PlanDigest: "digest-1",
			Scope:      "web:regular",
			Source:     &assistantwire.UIPlacementPlanSource{Kind: assistantwire.UIPlacementPlanSourceKindPreset, PresetID: CompactFocusPresetID},
			Selected:   []string{"core/conversation.header::limit"},
		}},
	})
	patchResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", body)
	if patchResp.Code != http.StatusServiceUnavailable {
		t.Fatalf("PATCH apply_plan on Folded error status = %d, want 503 (body: %s)", patchResp.Code, patchResp.Body.String())
	}
}

func TestPlanGetAndApplyPlanRecommendationFullCatalogCapacity(t *testing.T) {
	store := &platformtest.MemStore{}
	var events []assistantwire.UIPlacementInvalidation
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(_ context.Context, ev assistantwire.UIPlacementInvalidation) {
		events = append(events, ev)
	}, UpgradeBaseline, WithReleasedCatalog(uiplacementscatalog.DefaultReleasedSource()))

	query := "?scope=web:regular&source=recommendation&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	planResp := uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPlanPath+query, "home-hub", "full", nil)
	plan := response[assistantwire.UIPlacementPlan](t, planResp, http.StatusOK)
	if plan.PlanDigest == "" || len(plan.Changes) == 0 {
		t.Fatalf("expected non-empty plan against real UpgradeBaseline catalog, got digest=%q changes=%d", plan.PlanDigest, len(plan.Changes))
	}

	selected := make([]string, 0, len(plan.Changes))
	for _, change := range plan.Changes {
		selected = append(selected, change.Key)
	}
	patch := assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   selected,
		}},
	}
	body, err := json.Marshal(patch)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) >= assistantwire.UIPlacementBodyMax {
		t.Fatalf("full catalog apply_plan body = %d bytes, exceeds 64 KiB cap", len(body))
	}

	patchQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	applyResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", body)
	receipt := response[assistantwire.UIPlacementReceipt](t, applyResp, http.StatusOK)
	if receipt.ProtectedUndo == nil || receipt.ProtectedUndo.Revision != receipt.Layout.Revision {
		t.Fatalf("expected protected undo bound to new revision, got %+v", receipt.ProtectedUndo)
	}
	if !slices.Equal(receipt.ProtectedUndo.Scopes, []assistantwire.UIPlacementScope{"web:regular"}) {
		t.Fatalf("protected undo scopes = %v, want [web:regular]", receipt.ProtectedUndo.Scopes)
	}
	if len(events) != 1 || !slices.Equal(events[0].Scopes, []assistantwire.UIPlacementScope{"web:regular"}) {
		t.Fatalf("expected single invalidation for [web:regular], got %+v", events)
	}

	// Verify stored record size including protected_undo stays well under 256 KiB.
	var stored json.RawMessage
	found, err := store.Setting(context.Background(), settingKey(plan.Owner), &stored)
	if err != nil || !found {
		t.Fatalf("read stored layout: found=%v err=%v", found, err)
	}
	if len(stored) >= maxRecordBytes {
		t.Fatalf("stored full catalog record with protected_undo = %d bytes, exceeds 256 KiB", len(stored))
	}

	// Re-plan after applying all changes must converge to zero non-order changes.
	afterPlanResp := uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPlanPath+query, "home-hub", "full", nil)
	afterPlan := response[assistantwire.UIPlacementPlan](t, afterPlanResp, http.StatusOK)
	for _, change := range afterPlan.Changes {
		if change.Leaf != assistantwire.UIPlacementLeafOrder {
			t.Fatalf("unexpected non-order change remained after full apply: %+v", change)
		}
	}

	// Single-slot undo restores the exact pre-plan revision content and clears protected_undo.
	undoBody, err := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: receipt.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:       assistantwire.UIPlacementOpUndoGroupedAdoption,
			Revision: receipt.Layout.Revision,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	undoResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", undoBody)
	undoReceipt := response[assistantwire.UIPlacementReceipt](t, undoResp, http.StatusOK)
	if undoReceipt.ProtectedUndo != nil {
		t.Fatalf("expected protected_undo cleared after undo, got %+v", undoReceipt.ProtectedUndo)
	}
	if len(events) != 2 || !slices.Equal(events[1].Scopes, []assistantwire.UIPlacementScope{"web:regular"}) {
		t.Fatalf("expected undo invalidation for [web:regular], got %+v", events)
	}
}

func TestPlanCompactFocusWithBackgroundBridgeAndOutOfBandConflict(t *testing.T) {
	store := &platformtest.MemStore{}
	folded := false // expanded out-of-band so compact_focus must propose hidden at global
	bridge := NewBackgroundActivityBridge(
		func(context.Context) (bool, error) { return folded, nil },
		func(_ context.Context, next bool) error { folded = next; return nil },
	)
	var events []assistantwire.UIPlacementInvalidation
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(_ context.Context, ev assistantwire.UIPlacementInvalidation) {
		events = append(events, ev)
	}, nil, WithReleasedCatalog(uiplacementscatalog.DefaultReleasedSource()), WithBackgroundActivityBridge(bridge))

	planURL := assistantwire.UIPlacementsPlanPath + "?scope=web:regular&source=preset&preset=compact_focus"
	planResp := uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil)
	plan := response[assistantwire.UIPlacementPlan](t, planResp, http.StatusOK)

	var localKey, globalKey string
	for _, change := range plan.Changes {
		if change.WriteScope == "global" && change.ID == messageBackgroundActivity {
			globalKey = change.Key
			if change.Current == nil || change.Current.Visibility != pinned || change.Target.Visibility != hidden {
				t.Fatalf("unexpected background-activity change: %+v", change)
			}
		} else if change.WriteScope == "web:regular" && localKey == "" {
			localKey = change.Key
		}
	}
	if localKey == "" || globalKey == "" {
		t.Fatalf("expected both local and global changes in compact_focus plan, got local=%q global=%q", localKey, globalKey)
	}

	// Out-of-band flip of legacy fold invalidates the previewed plan_digest -> 409 plan_conflict.
	folded = true
	staleBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   []string{localKey, globalKey},
		}},
	})
	conflictResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", staleBody)
	rej := response[assistantwire.UIPlacementRejection](t, conflictResp, http.StatusConflict)
	if rej.Code != assistantwire.UIPlacementRejectCodePlanConflict || !rej.Reread {
		t.Fatalf("expected plan_conflict with reread on legacy fold drift, got %+v", rej)
	}
	if len(events) != 0 {
		t.Fatalf("rejected apply_plan must publish no invalidations")
	}

	// Restore folded=false and apply ONLY localKey -> only [web:regular] invalidated, folded stays false.
	folded = false
	localBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   []string{localKey},
		}},
	})
	localResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", localBody)
	localReceipt := response[assistantwire.UIPlacementReceipt](t, localResp, http.StatusOK)
	if folded {
		t.Fatalf("selecting only web:regular key must not flip global background fold")
	}
	if len(events) != 1 || !slices.Equal(events[0].Scopes, []assistantwire.UIPlacementScope{"web:regular"}) {
		t.Fatalf("expected [web:regular] invalidation only, got %+v", events)
	}
	if localReceipt.ProtectedUndo == nil || localReceipt.ProtectedUndo.PresetID != CompactFocusPresetID {
		t.Fatalf("expected preset protected undo, got %+v", localReceipt.ProtectedUndo)
	}

	// Re-plan and apply the global background-activity change -> folded becomes true and [global] invalidated.
	plan2 := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
	globalBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan2.Owner,
		Revision: plan2.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan2.Revision,
			PlanDigest: plan2.PlanDigest,
			Scope:      plan2.Scope,
			Source:     &plan2.Source,
			Selected:   []string{globalKey},
		}},
	})
	globalResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath, "home-hub", "full", globalBody)
	_ = response[assistantwire.UIPlacementReceipt](t, globalResp, http.StatusOK)
	if !folded {
		t.Fatalf("applying global compact_focus background-activity change must set folded=true")
	}
	if len(events) != 2 || !slices.Equal(events[1].Scopes, []assistantwire.UIPlacementScope{"global"}) {
		t.Fatalf("expected [global] invalidation, got %+v", events)
	}
}

func TestPlanHTTPNegotiatedViewIsolationAndRejections(t *testing.T) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
		UpgradeBaseline, WithReleasedCatalog(uiplacementscatalog.DefaultReleasedSource()))

	// Answer-only role is forbidden.
	forbidden := uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=recommendation", "home-hub", "answer-only", nil)
	if forbidden.Code != http.StatusForbidden {
		t.Fatalf("answer-only GET /plan status = %d, want 403", forbidden.Code)
	}

	// Malformed queries return 400.
	for _, badQuery := range []string{
		"",
		"?scope=web:regular",
		"?source=recommendation",
		"?scope=web:regular&source=recommendation&preset=compact_focus",
		"?scope=web:regular&source=preset",
		"?scope=web:regular&source=preset&preset=unknown_preset",
		"?scope=bad:scope:extra&source=recommendation",
		"?scope=global&source=recommendation",
		"?scope=compact&source=recommendation",
		"?scope=regular&source=recommendation",
		"?scope=desktop:regular&source=recommendation",
		"?scope=web:regular&source=recommendation&composer_slots=1",
		"?scope=web:regular&source=recommendation&resolved=web",
	} {
		w := uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPlanPath+badQuery, "home-hub", "full", nil)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("GET /plan%s status = %d, want 400", badQuery, w.Code)
		}
	}

	// Fetch plan under entry_presentation (without composer_slots), then try to apply it under composer_slots -> 409 plan_conflict.
	presURL := assistantwire.UIPlacementsPlanPath + "?scope=web:regular&source=recommendation&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1
	plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, presURL, "home-hub", "full", nil), http.StatusOK)
	body, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   []string{plan.Changes[0].Key},
		}},
	})
	crossViewURL := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	crossResp := uiPlacementRequest(mux, http.MethodPatch, crossViewURL, "home-hub", "full", body)
	crossRej := response[assistantwire.UIPlacementRejection](t, crossResp, http.StatusConflict)
	if crossRej.Code != assistantwire.UIPlacementRejectCodePlanConflict || !crossRej.Reread {
		t.Fatalf("cross-view apply_plan rejection = %+v, want plan_conflict+reread", crossRej)
	}

	// Mixing apply_plan with another operation is rejected with 400 invalid_operation.
	limit := 2
	mixedBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{
			{
				Op:     assistantwire.UIPlacementOpSetLimit,
				Target: &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader},
				Limit:  &limit,
			},
			{
				Op:         assistantwire.UIPlacementOpApplyPlan,
				Revision:   plan.Revision,
				PlanDigest: plan.PlanDigest,
				Scope:      plan.Scope,
				Source:     &plan.Source,
				Selected:   []string{plan.Changes[0].Key},
			},
		},
	})
	mixedResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1, "home-hub", "full", mixedBody)
	mixedRej := response[assistantwire.UIPlacementRejection](t, mixedResp, http.StatusBadRequest)
	if mixedRej.Code != assistantwire.UIPlacementRejectCodeInvalidOperation || mixedRej.Reread {
		t.Fatalf("mixed apply_plan rejection = %+v, want invalid_operation without reread", mixedRej)
	}

	// Owner mismatch -> 403.
	wrongOwnerPatch := assistantwire.UIPlacementPatch{
		Owner: assistantwire.UIPlacementOwnerRef{
			Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "other-hub", ManagerID: "carrier",
		},
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   []string{plan.Changes[0].Key},
		}},
	}
	wrongOwnerBody, _ := json.Marshal(wrongOwnerPatch)
	ownerResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1, "home-hub", "full", wrongOwnerBody)
	ownerRej := response[assistantwire.UIPlacementRejection](t, ownerResp, http.StatusForbidden)
	if ownerRej.Code != assistantwire.UIPlacementRejectCodeOwnerMismatch {
		t.Fatalf("wrong owner rejection = %+v", ownerRej)
	}

	// Oversized stored record (> 256 KiB with protected_undo) returns 413 and leaves stored row untouched.
	var stored map[string]any
	key := settingKey(plan.Owner)
	var rawBefore json.RawMessage
	if found, err := store.Setting(context.Background(), key, &rawBefore); err != nil || !found {
		t.Fatalf("read row: found=%v err=%v", found, err)
	}
	if err := json.Unmarshal(rawBefore, &stored); err != nil {
		t.Fatal(err)
	}
	stored["future_padding"] = strings.Repeat("x", 140<<10)
	paddedBytes, _ := json.Marshal(stored)
	_, err := store.UpdateSetting(context.Background(), key, func(json.RawMessage) (json.RawMessage, error) {
		return paddedBytes, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	planPadded := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, presURL, "home-hub", "full", nil), http.StatusOK)
	paddedPatch, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    planPadded.Owner,
		Revision: planPadded.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   planPadded.Revision,
			PlanDigest: planPadded.PlanDigest,
			Scope:      planPadded.Scope,
			Source:     &planPadded.Source,
			Selected:   []string{planPadded.Changes[0].Key},
		}},
	})
	tooLargeResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1, "home-hub", "full", paddedPatch)
	if tooLargeResp.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized record status = %d, want 413", tooLargeResp.Code)
	}
	var rawAfter json.RawMessage
	_, _ = store.Setting(context.Background(), key, &rawAfter)
	if string(rawAfter) != string(paddedBytes) {
		t.Fatalf("413 must leave original stored record untouched")
	}
}

func TestPlanHTTPCompactFocusPostTakeoverTimelineChangesAndUndo(t *testing.T) {
	store := &platformtest.MemStore{}
	bridgeWriteCalls := 0
	// Five of the seven historical fold classes remain inside in the seeded adopted timeline below,
	// so the derived mirrored fold is true.
	bridge := NewBackgroundActivityBridge(
		func(context.Context) (bool, error) { return true, nil },
		func(context.Context, bool) error { bridgeWriteCalls++; return nil },
	)
	var events []assistantwire.UIPlacementInvalidation
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(_ context.Context, ev assistantwire.UIPlacementInvalidation) {
		events = append(events, ev)
	}, UpgradeBaseline, WithReleasedCatalog(uiplacementscatalog.DefaultReleasedSource()), WithBackgroundActivityBridge(bridge))

	// Initialize public row, then adopt timeline via stored layout update with global override setting
	// supervision and patrol_followup to outside (while other legacy fold classes default to inside).
	query := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"
	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath+query, "home-hub", "full", nil), http.StatusOK)
	key := settingKey(state.Layout.Owner)
	var raw map[string]any
	var rawBytes json.RawMessage
	if found, err := store.Setting(context.Background(), key, &rawBytes); err != nil || !found {
		t.Fatalf("read stored row: found=%v err=%v", found, err)
	}
	if err := json.Unmarshal(rawBytes, &raw); err != nil {
		t.Fatal(err)
	}
	raw["timeline"] = map[string]any{
		"adopted":  true,
		"baseline": []any{},
		"overrides": []any{
			map[string]any{
				"scope": "global",
				"entries": []any{
					map[string]any{"class_id": "supervision", "position": "outside"},
					map[string]any{"class_id": "patrol_followup", "position": "outside"},
				},
			},
		},
	}
	updatedBytes, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateSetting(context.Background(), key, func(json.RawMessage) (json.RawMessage, error) {
		return updatedBytes, nil
	}); err != nil {
		t.Fatal(err)
	}

	planURL := assistantwire.UIPlacementsPlanPath + "?scope=web:regular&source=preset&preset=compact_focus&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"
	plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
	for _, change := range plan.Changes {
		if change.ID == messageBackgroundActivity {
			t.Fatalf("post-takeover compact_focus must not emit legacy background-activity in changes: %+v", change)
		}
	}
	if len(plan.TimelineChanges) == 0 {
		t.Fatalf("expected non-empty timeline_changes after timeline adoption")
	}
	var supKey string
	for _, tc := range plan.TimelineChanges {
		if tc.ClassID == assistantwire.UIPlacementTimelineClassIDSupervision {
			supKey = tc.Key
			if tc.WriteScope != "global" || tc.Current != assistantwire.UIPlacementTimelinePositionOutside || tc.Target != assistantwire.UIPlacementTimelinePositionInside || tc.State != assistantwire.UIPlacementPlanChangeStateOverrides {
				t.Fatalf("unexpected supervision timeline change: %+v", tc)
			}
		}
	}
	if supKey == "" || len(plan.Changes) == 0 {
		t.Fatalf("expected both region changes and supervision timeline change, got supKey=%q changes=%d", supKey, len(plan.Changes))
	}

	// Apply one region change and one timeline change atomically in a single apply_plan PATCH.
	patchBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   []string{plan.Changes[0].Key, supKey},
		}},
	})
	receipt := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+query, "home-hub", "full", patchBody), http.StatusOK)
	if bridgeWriteCalls != 0 {
		t.Fatalf("post-takeover timeline_changes apply_plan must not invoke legacy backgroundActivity bridge, got %d calls", bridgeWriteCalls)
	}
	if receipt.ProtectedUndo == nil || receipt.ProtectedUndo.PresetID != CompactFocusPresetID {
		t.Fatalf("expected compact_focus protected_undo, got %+v", receipt.ProtectedUndo)
	}
	if len(events) != 1 || !slices.Contains(events[0].Scopes, "global") || !slices.Contains(events[0].Scopes, "web:regular") {
		t.Fatalf("expected single invalidation covering global and web:regular, got %+v", events)
	}

	// Verify supervision is now inside at global on re-read, and re-plan no longer proposes supervision.
	afterPlan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
	for _, tc := range afterPlan.TimelineChanges {
		if tc.ClassID == assistantwire.UIPlacementTimelineClassIDSupervision {
			t.Fatalf("supervision should be converged to inside after apply_plan, still got %+v", tc)
		}
	}

	// Single-slot undo restores both region layout and timeline overrides atomically.
	undoBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: receipt.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:       assistantwire.UIPlacementOpUndoGroupedAdoption,
			Revision: receipt.Layout.Revision,
		}},
	})
	undoReceipt := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+query, "home-hub", "full", undoBody), http.StatusOK)
	if undoReceipt.ProtectedUndo != nil {
		t.Fatalf("expected protected_undo cleared after undo, got %+v", undoReceipt.ProtectedUndo)
	}
	revertedPlan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
	foundSupervisionAgain := false
	for _, tc := range revertedPlan.TimelineChanges {
		if tc.ClassID == assistantwire.UIPlacementTimelineClassIDSupervision && tc.Current == assistantwire.UIPlacementTimelinePositionOutside {
			foundSupervisionAgain = true
		}
	}
	if !foundSupervisionAgain {
		t.Fatalf("undo_grouped_adoption must restore pre-plan timeline override for supervision, got %+v", revertedPlan.TimelineChanges)
	}
}

func TestPlanEndToEndRealCatalogAllHostsAndPresets(t *testing.T) {
	catalog := uiplacementscatalog.DefaultReleasedSource()
	protectedSet := make(map[string]bool)
	for _, target := range catalog.ProtectedEntries() {
		protectedSet[string(target.RegionID)+":"+string(target.ID)] = true
	}
	lockedSet := make(map[string]bool)
	for _, target := range catalog.VisibilityLockedEntries() {
		lockedSet[string(target.RegionID)+":"+string(target.ID)] = true
	}

	hostScopes := []struct {
		host   assistantwire.UIPlacementHost
		scopes []assistantwire.UIPlacementScope
	}{
		{host: assistantwire.UIPlacementHostWeb, scopes: []assistantwire.UIPlacementScope{"web:compact", "web:regular"}},
		{host: assistantwire.UIPlacementHostIos, scopes: []assistantwire.UIPlacementScope{"ios:compact", "ios:regular"}},
		{host: assistantwire.UIPlacementHostMacos, scopes: []assistantwire.UIPlacementScope{"macos:regular"}},
		{host: assistantwire.UIPlacementHostAndroid, scopes: []assistantwire.UIPlacementScope{"android:compact", "android:regular"}},
		{host: assistantwire.UIPlacementHostHarmony, scopes: []assistantwire.UIPlacementScope{"harmony:compact", "harmony:regular"}},
	}

	emptyBaseline := func() []assistantwire.UIPlacementBucket { return nil }
	viewQuery := "&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	patchQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"

	var maxPlanBytes, maxReqBytes, maxStoredBytes int
	var maxPlanScope string
	var maxPlanDur, maxApplyDur time.Duration

	// 1. All 5 hosts x recommendation + every curated preset on a fresh unadopted layout:
	//    - Current values equal released values (and match ?resolved=<host>).
	//    - Protected entries never appear; visibility-locked entries never get visibility changes.
	//    - Full apply converges to an empty plan and stays under 64 KiB request / 256 KiB stored record.
	for _, hs := range hostScopes {
		for _, scope := range hs.scopes {
			t.Run("recommendation/"+string(scope), func(t *testing.T) {
				store := &platformtest.MemStore{}
				mux := http.NewServeMux()
				Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
					emptyBaseline, WithReleasedCatalog(catalog))

				// Read server-resolved effective buckets for this host on the fresh layout.
				resolvedResp := uiPlacementRequest(mux, http.MethodGet,
					assistantwire.UIPlacementsPath+patchQuery+"&resolved="+string(hs.host), "home-hub", "full", nil)
				state := response[assistantwire.UIPlacementState](t, resolvedResp, http.StatusOK)

				// Build canonical released lookup matching defaultReleasedRegion (unmounted, else desktop/first mount).
				canonicalResolved := make(map[assistantwire.UIPlacementRegionID]assistantwire.UIPlacementResolvedBucket)
				for _, b := range state.Resolved {
					if b.Scope != scope {
						continue
					}
					if b.Mount == "" {
						canonicalResolved[b.RegionID] = b
						continue
					}
					prev, exists := canonicalResolved[b.RegionID]
					if !exists || (prev.Mount != "" && b.Mount == "desktop") {
						canonicalResolved[b.RegionID] = b
					}
				}

				planURL := assistantwire.UIPlacementsPlanPath + "?scope=" + string(scope) + "&source=recommendation" + viewQuery
				startPlan := time.Now()
				planResp := uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil)
				planDur := time.Since(startPlan)
				plan := response[assistantwire.UIPlacementPlan](t, planResp, http.StatusOK)
				if planResp.Body.Len() > maxPlanBytes {
					maxPlanBytes = planResp.Body.Len()
					maxPlanScope = "recommendation/" + string(scope)
				}
				if planDur > maxPlanDur {
					maxPlanDur = planDur
				}
				if plan.PlanDigest == "" {
					t.Fatalf("empty plan_digest for %s", scope)
				}

				selected := make([]string, 0, len(plan.Changes)+len(plan.TimelineChanges))
				seenKeys := make(map[string]bool, len(plan.Changes)+len(plan.TimelineChanges))
				for _, ch := range plan.Changes {
					if seenKeys[ch.Key] {
						t.Fatalf("duplicate plan key %q in %s", ch.Key, scope)
					}
					seenKeys[ch.Key] = true
					selected = append(selected, ch.Key)

					// Protected and visibility-locked guards.
					if ch.ID != "" {
						pair := string(ch.RegionID) + ":" + string(ch.ID)
						if protectedSet[pair] {
							t.Fatalf("protected entry %s appeared in recommendation plan for %s: %+v", pair, scope, ch)
						}
						if lockedSet[pair] && ch.Leaf == assistantwire.UIPlacementLeafVisibility {
							t.Fatalf("visibility-locked entry %s received visibility change for %s: %+v", pair, scope, ch)
						}
					}

					// On a fresh unadopted layout, every change's current value must match the released/resolved value.
					if resBucket, ok := canonicalResolved[ch.RegionID]; ok {
						switch ch.Leaf {
						case assistantwire.UIPlacementLeafLimit:
							if resBucket.Limit == nil && ch.Current != nil && ch.Current.Limit != nil {
								t.Fatalf("%s %s limit current = %v, want nil (released has no limit)", scope, ch.RegionID, *ch.Current.Limit)
							}
							if resBucket.Limit != nil && (ch.Current == nil || ch.Current.Limit == nil || *ch.Current.Limit != *resBucket.Limit) {
								t.Fatalf("%s %s limit current = %+v, want released %d", scope, ch.RegionID, ch.Current, *resBucket.Limit)
							}
						case assistantwire.UIPlacementLeafVariant:
							if resBucket.Variant == "" && ch.Current != nil && ch.Current.Variant != "" {
								t.Fatalf("%s %s variant current = %q, want empty", scope, ch.RegionID, ch.Current.Variant)
							}
							if resBucket.Variant != "" && (ch.Current == nil || ch.Current.Variant != resBucket.Variant) {
								t.Fatalf("%s %s variant current = %+v, want released %q", scope, ch.RegionID, ch.Current, resBucket.Variant)
							}
						case assistantwire.UIPlacementLeafBinding, assistantwire.UIPlacementLeafVisibility, assistantwire.UIPlacementLeafSlot, assistantwire.UIPlacementLeafEntryVariant:
							for _, re := range resBucket.Entries {
								if re.ID != ch.ID {
									continue
								}
								if re.Source != assistantwire.UIPlacementResolvedSourceReleased {
									t.Fatalf("%s %s:%s source=%q, want released on fresh layout", scope, ch.RegionID, ch.ID, re.Source)
								}
								if ch.Leaf == assistantwire.UIPlacementLeafVisibility && (ch.Current == nil || ch.Current.Visibility != re.Visibility) {
									t.Fatalf("%s %s:%s current visibility = %+v, want released %q", scope, ch.RegionID, ch.ID, ch.Current, re.Visibility)
								}
								if ch.Leaf == assistantwire.UIPlacementLeafBinding {
									if ch.Current == nil || ch.Current.Visibility != re.Visibility || ch.Current.Slot != re.Slot || ch.Current.EntryVariant != re.Variant {
										t.Fatalf("%s %s:%s binding current = %+v, want released (%q,%q,%q)", scope, ch.RegionID, ch.ID, ch.Current, re.Visibility, re.Slot, re.Variant)
									}
								}
							}
						}
					}
				}
				for _, tc := range plan.TimelineChanges {
					if seenKeys[tc.Key] {
						t.Fatalf("duplicate timeline key %q in %s", tc.Key, scope)
					}
					seenKeys[tc.Key] = true
					selected = append(selected, tc.Key)
				}

				if len(selected) == 0 {
					return
				}
				body, err := json.Marshal(assistantwire.UIPlacementPatch{
					Owner:    plan.Owner,
					Revision: plan.Revision,
					Operations: []assistantwire.UIPlacementOp{{
						Op:         assistantwire.UIPlacementOpApplyPlan,
						Revision:   plan.Revision,
						PlanDigest: plan.PlanDigest,
						Scope:      plan.Scope,
						Source:     &plan.Source,
						Selected:   selected,
					}},
				})
				if err != nil {
					t.Fatal(err)
				}
				if len(body) >= assistantwire.UIPlacementBodyMax {
					t.Fatalf("%s recommendation apply_plan body = %d bytes, exceeds 64 KiB cap", scope, len(body))
				}
				if len(body) > maxReqBytes {
					maxReqBytes = len(body)
				}
				startApply := time.Now()
				applyResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", body)
				applyDur := time.Since(startApply)
				_ = response[assistantwire.UIPlacementReceipt](t, applyResp, http.StatusOK)
				if applyDur > maxApplyDur {
					maxApplyDur = applyDur
				}

				var stored json.RawMessage
				if found, err := store.Setting(context.Background(), settingKey(plan.Owner), &stored); err != nil || !found {
					t.Fatalf("read stored row: found=%v err=%v", found, err)
				}
				if len(stored) >= maxRecordBytes {
					t.Fatalf("%s stored record with protected_undo = %d bytes, exceeds 256 KiB cap", scope, len(stored))
				}
				if len(stored) > maxStoredBytes {
					maxStoredBytes = len(stored)
				}

				// Re-planning immediately after full apply must return an empty plan.
				afterPlan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
				if len(afterPlan.Changes) != 0 || len(afterPlan.TimelineChanges) != 0 {
					t.Fatalf("%s recommendation plan not empty after full apply: changes=%+v timeline=%+v", scope, afterPlan.Changes, afterPlan.TimelineChanges)
				}
			})

			for _, preset := range uiplacementscatalog.PublicPresets() {
				t.Run("preset/"+string(preset.ID)+"/"+string(scope), func(t *testing.T) {
					store := &platformtest.MemStore{}
					folded := false
					bridge := NewBackgroundActivityBridge(
						func(context.Context) (bool, error) { return folded, nil },
						func(_ context.Context, next bool) error { folded = next; return nil },
					)
					mux := http.NewServeMux()
					Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
						emptyBaseline, WithReleasedCatalog(catalog), WithBackgroundActivityBridge(bridge))

					planURL := assistantwire.UIPlacementsPlanPath + "?scope=" + string(scope) + "&source=preset&preset=" + string(preset.ID) + viewQuery
					startPlan := time.Now()
					planResp := uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil)
					planDur := time.Since(startPlan)
					plan := response[assistantwire.UIPlacementPlan](t, planResp, http.StatusOK)
					if planResp.Body.Len() > maxPlanBytes {
						maxPlanBytes = planResp.Body.Len()
						maxPlanScope = "preset/" + string(preset.ID) + "/" + string(scope)
					}
					if planDur > maxPlanDur {
						maxPlanDur = planDur
					}
					if plan.PlanDigest == "" {
						t.Fatalf("empty plan_digest for preset %s on %s", preset.ID, scope)
					}
					selected := make([]string, 0, len(plan.Changes)+len(plan.TimelineChanges))
					for _, ch := range plan.Changes {
						if ch.ID != "" {
							pair := string(ch.RegionID) + ":" + string(ch.ID)
							if protectedSet[pair] {
								t.Fatalf("protected entry %s appeared in preset %s for %s", pair, preset.ID, scope)
							}
							if lockedSet[pair] && ch.Leaf == assistantwire.UIPlacementLeafVisibility {
								t.Fatalf("visibility-locked entry %s received visibility change in preset %s for %s", pair, preset.ID, scope)
							}
						}
						selected = append(selected, ch.Key)
					}
					for _, tc := range plan.TimelineChanges {
						selected = append(selected, tc.Key)
					}
					if len(selected) == 0 {
						return
					}

					body, err := json.Marshal(assistantwire.UIPlacementPatch{
						Owner:    plan.Owner,
						Revision: plan.Revision,
						Operations: []assistantwire.UIPlacementOp{{
							Op:         assistantwire.UIPlacementOpApplyPlan,
							Revision:   plan.Revision,
							PlanDigest: plan.PlanDigest,
							Scope:      plan.Scope,
							Source:     &plan.Source,
							Selected:   selected,
						}},
					})
					if err != nil {
						t.Fatal(err)
					}
					if len(body) >= assistantwire.UIPlacementBodyMax {
						t.Fatalf("preset %s on %s apply_plan body = %d bytes, exceeds 64 KiB cap", preset.ID, scope, len(body))
					}
					if len(body) > maxReqBytes {
						maxReqBytes = len(body)
					}
					startApply := time.Now()
					applyResp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", body)
					applyDur := time.Since(startApply)
					_ = response[assistantwire.UIPlacementReceipt](t, applyResp, http.StatusOK)
					if applyDur > maxApplyDur {
						maxApplyDur = applyDur
					}

					var stored json.RawMessage
					if found, err := store.Setting(context.Background(), settingKey(plan.Owner), &stored); err != nil || !found {
						t.Fatalf("read stored row: found=%v err=%v", found, err)
					}
					if len(stored) >= maxRecordBytes {
						t.Fatalf("preset %s on %s stored record = %d bytes, exceeds 256 KiB cap", preset.ID, scope, len(stored))
					}
					if len(stored) > maxStoredBytes {
						maxStoredBytes = len(stored)
					}

					afterPlan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
					if len(afterPlan.Changes) != 0 || len(afterPlan.TimelineChanges) != 0 {
						t.Fatalf("preset %s on %s plan not empty after full apply: changes=%+v timeline=%+v", preset.ID, scope, afterPlan.Changes, afterPlan.TimelineChanges)
					}
				})
			}
		}
	}

	// 2. Unbound legacy override on real catalog: marked state="dormant" (default-unchecked) while current matches released.
	t.Run("dormant_unbound_override", func(t *testing.T) {
		store := &platformtest.MemStore{}
		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
			emptyBaseline, WithReleasedCatalog(catalog))

		initState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath+patchQuery+"&resolved=web", "home-hub", "full", nil), http.StatusOK)
		key := settingKey(initState.Layout.Owner)
		var raw map[string]any
		var rawBytes json.RawMessage
		if found, err := store.Setting(context.Background(), key, &rawBytes); err != nil || !found {
			t.Fatalf("read row: found=%v err=%v", found, err)
		}
		if err := json.Unmarshal(rawBytes, &raw); err != nil {
			t.Fatal(err)
		}
		// Seed a dormant override on an unadopted entry (core/conversation.tasks has no baseline binding yet).
		raw["overrides"] = []any{
			map[string]any{
				"scope":     "web:regular",
				"region_id": string(ConversationHeader),
				"entries": []any{
					map[string]any{"id": string(ConversationTasks), "visibility": string(hidden)},
				},
			},
		}
		seeded, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateSetting(context.Background(), key, func(json.RawMessage) (json.RawMessage, error) {
			return seeded, nil
		}); err != nil {
			t.Fatal(err)
		}

		// Verify ?resolved=web still reports released (pinned) despite the unbound dormant override.
		resolvedState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, assistantwire.UIPlacementsPath+patchQuery+"&resolved=web", "home-hub", "full", nil), http.StatusOK)
		var resolvedVis assistantwire.UIPlacementVisibility
		for _, b := range resolvedState.Resolved {
			if b.Scope == "web:regular" && b.RegionID == ConversationHeader {
				for _, e := range b.Entries {
					if e.ID == ConversationTasks {
						resolvedVis = e.Visibility
					}
				}
			}
		}
		if resolvedVis == "" || resolvedVis == hidden {
			t.Fatalf("unbound override must remain inactive in ?resolved=web, got %q", resolvedVis)
		}

		plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPlanPath+"?scope=web:regular&source=recommendation"+viewQuery, "home-hub", "full", nil), http.StatusOK)
		foundDormant := false
		for _, ch := range plan.Changes {
			if ch.RegionID == ConversationHeader && ch.ID == ConversationTasks {
				foundDormant = true
				if ch.State != assistantwire.UIPlacementPlanChangeStateDormant {
					t.Fatalf("unbound override state = %q, want dormant", ch.State)
				}
				if ch.Current == nil || ch.Current.Visibility != resolvedVis {
					t.Fatalf("dormant change current = %+v, want released/resolved %q", ch.Current, resolvedVis)
				}
			}
		}
		if !foundDormant {
			t.Fatalf("expected dormant change for unbound override on %s:%s", ConversationHeader, ConversationTasks)
		}
	})

	t.Logf("real-catalog metrics: max_plan_response=%d bytes (%s), max_apply_request=%d bytes (cap %d), max_stored_record=%d bytes (cap %d), max_plan_dur=%s, max_apply_dur=%s",
		maxPlanBytes, maxPlanScope, maxReqBytes, assistantwire.UIPlacementBodyMax, maxStoredBytes, maxRecordBytes, maxPlanDur, maxApplyDur)
}

func TestPlanHTTPAndroidBotsDefaultPreviewAndNonPersistence(t *testing.T) {
	catalog := uiplacementscatalog.DefaultReleasedSource()
	viewQuery := "&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	patchQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	emptyBaseline := func() []assistantwire.UIPlacementBucket { return []assistantwire.UIPlacementBucket{} }

	findBots := func(t *testing.T, buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope) assistantwire.UIPlacementResolvedEntry {
		t.Helper()
		for _, b := range buckets {
			if b.Scope == scope && b.RegionID == agentsDirectory && b.Mount == "" {
				for _, e := range b.Entries {
					if e.ID == agentsBots {
						return e
					}
				}
			}
		}
		t.Fatalf("missing %s in %s resolved buckets", agentsBots, scope)
		return assistantwire.UIPlacementResolvedEntry{}
	}

	t.Run("recommendation_never_hides_or_persists_transient_bots_default", func(t *testing.T) {
		store := &platformtest.MemStore{}
		botsListed := true
		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
			emptyBaseline, WithBots(func() bool { return botsListed }), WithReleasedCatalog(catalog))

		before := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPath+patchQuery+"&resolved=android", "home-hub", "full", nil), http.StatusOK)
		if got := findBots(t, before.Resolved, "android:compact"); got.Visibility != pinned || got.Source != assistantwire.UIPlacementResolvedSourceReleased {
			t.Fatalf("before resolved directory-bots = %+v, want pinned/released", got)
		}

		planURL := assistantwire.UIPlacementsPlanPath + "?scope=android:compact&source=recommendation" + viewQuery
		plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
		var selected []string
		for _, ch := range plan.Changes {
			if ch.ID == agentsBots {
				t.Fatalf("recommendation plan unexpectedly emitted a change for transient bots default: %+v", ch)
			}
			selected = append(selected, ch.Key)
		}
		if len(selected) > 0 {
			body, err := json.Marshal(assistantwire.UIPlacementPatch{
				Owner:    plan.Owner,
				Revision: plan.Revision,
				Operations: []assistantwire.UIPlacementOp{{
					Op:         assistantwire.UIPlacementOpApplyPlan,
					Revision:   plan.Revision,
					PlanDigest: plan.PlanDigest,
					Scope:      plan.Scope,
					Source:     &plan.Source,
					Selected:   selected,
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", body), http.StatusOK)
		}

		// Stored layout must NOT contain directory-bots=pinned anywhere.
		var raw json.RawMessage
		if found, err := store.Setting(context.Background(), settingKey(plan.Owner), &raw); err != nil || !found {
			t.Fatalf("read stored layout: found=%v err=%v", found, err)
		}
		var saved assistantwire.UIPlacementLayout
		if err := json.Unmarshal(raw, &saved); err != nil {
			t.Fatal(err)
		}
		for _, sheet := range [][]assistantwire.UIPlacementBucket{saved.Baseline, saved.Overrides} {
			for _, b := range sheet {
				for _, e := range b.Entries {
					if e.ID == agentsBots && e.Visibility == pinned {
						t.Fatalf("apply_plan persisted transient bots default into stored layout: %+v", b)
					}
				}
			}
		}

		// While bots remain listed, resolved keeps pinned/released; when bots vanish, resolved returns to hidden/released.
		afterWithBots := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPath+patchQuery+"&resolved=android", "home-hub", "full", nil), http.StatusOK)
		if got := findBots(t, afterWithBots.Resolved, "android:compact"); got.Visibility != pinned || got.Source != assistantwire.UIPlacementResolvedSourceReleased {
			t.Fatalf("after apply with bots directory-bots = %+v, want pinned/released", got)
		}
		botsListed = false
		afterNoBots := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPath+patchQuery+"&resolved=android", "home-hub", "full", nil), http.StatusOK)
		if got := findBots(t, afterNoBots.Resolved, "android:compact"); got.Visibility != hidden || got.Source != assistantwire.UIPlacementResolvedSourceReleased {
			t.Fatalf("after bots vanish directory-bots = %+v, want hidden/released", got)
		}
	})

	t.Run("wider_scope_user_hide_respected_in_plan_and_resolved", func(t *testing.T) {
		store := &platformtest.MemStore{}
		botsListed := true
		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
			emptyBaseline, WithBots(func() bool { return botsListed }), WithReleasedCatalog(catalog))

		initState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPath+patchQuery+"&resolved=android", "home-hub", "full", nil), http.StatusOK)
		// User explicitly hides Bots at global scope (#42575).
		target := &assistantwire.UIPlacementTarget{Scope: "global", RegionID: agentsDirectory, ID: agentsBots}
		patchBody, err := json.Marshal(assistantwire.UIPlacementPatch{
			Owner:    initState.Layout.Owner,
			Revision: initState.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{
				{
					Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
					Revision:             initState.Layout.Revision,
					RecommendationDigest: initState.Recommendation.Digest,
					Confirmed:            []assistantwire.UIPlacementConfirmation{{Target: *target, Leaf: assistantwire.UIPlacementLeafBinding}},
				},
				{Op: assistantwire.UIPlacementOpSetVisibility, Target: target, Visibility: hidden},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", patchBody), http.StatusOK)

		afterHide := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPath+patchQuery+"&resolved=android", "home-hub", "full", nil), http.StatusOK)
		for _, scope := range []assistantwire.UIPlacementScope{"android:compact", "android:regular"} {
			if got := findBots(t, afterHide.Resolved, scope); got.Visibility != hidden || got.Source != assistantwire.UIPlacementResolvedSourceOverride {
				t.Fatalf("scope=%s after global hide = %+v, want hidden/override", scope, got)
			}
		}

		plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPlanPath+"?scope=android:compact&source=recommendation"+viewQuery, "home-hub", "full", nil), http.StatusOK)
		for _, ch := range plan.Changes {
			if ch.ID == agentsBots {
				t.Fatalf("plan unexpectedly proposed changing globally hidden directory-bots: %+v", ch)
			}
		}
	})
}

func TestPlanHTTPComposerPartialStatusBarRealCatalog(t *testing.T) {
	catalog := uiplacementscatalog.DefaultReleasedSource()
	viewQuery := "&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	patchQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	emptyBaseline := func() []assistantwire.UIPlacementBucket { return []assistantwire.UIPlacementBucket{} }

	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
		emptyBaseline, WithReleasedCatalog(catalog))

	// Initial state: zero status-bar entries active -> resolved=web returns composer.actions and composer.status-bar separately.
	initState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPath+patchQuery+"&resolved=web", "home-hub", "full", nil), http.StatusOK)
	hasStatusBar := slices.ContainsFunc(initState.Resolved, func(b assistantwire.UIPlacementResolvedBucket) bool {
		return b.Scope == "web:regular" && b.RegionID == "core/composer.status-bar"
	})
	if !hasStatusBar {
		t.Fatalf("expected separate core/composer.status-bar in initial resolved=web")
	}

	// Adopt only one status-bar entry (core/composer.status-source) in web:regular and reverse two action entries in global.
	patchBody, err := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    initState.Layout.Owner,
		Revision: initState.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{
			{
				Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
				Revision:             initState.Layout.Revision,
				RecommendationDigest: initState.Recommendation.Digest,
				Confirmed: []assistantwire.UIPlacementConfirmation{
					{Target: assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: "core/composer.actions", ID: "core/composer.status-source"}, Leaf: assistantwire.UIPlacementLeafBinding},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", patchBody), http.StatusOK)

	// Now resolved=web must omit core/composer.status-bar for web:regular and merge all status entries into core/composer.actions.
	midState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPath+patchQuery+"&resolved=web", "home-hub", "full", nil), http.StatusOK)
	if slices.ContainsFunc(midState.Resolved, func(b assistantwire.UIPlacementResolvedBucket) bool {
		return b.Scope == "web:regular" && b.RegionID == "core/composer.status-bar"
	}) {
		t.Fatalf("expected core/composer.status-bar omitted in web:regular after adopting one status-bar entry")
	}

	// Plan on web:regular must match resolved=web before and after apply_plan.
	planURL := assistantwire.UIPlacementsPlanPath + "?scope=web:regular&source=recommendation" + viewQuery
	plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "home-hub", "full", nil), http.StatusOK)
	for _, ch := range plan.Changes {
		if ch.RegionID == "core/composer.actions" && (ch.ID == "core/composer.status-source" || ch.ID == "core/composer.status-workspace" || ch.ID == "core/composer.status-quota") {
			t.Fatalf("unexpected spurious recommendation diff on matching status-bar entry %s: %+v", ch.ID, ch)
		}
	}
}

func TestPlanHTTPRealCatalogRegionsMatchResolvedAllHosts(t *testing.T) {
	catalog := uiplacementscatalog.DefaultReleasedSource()
	viewQuery := "&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	patchQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	emptyBaseline := func() []assistantwire.UIPlacementBucket { return []assistantwire.UIPlacementBucket{} }

	type scopeCase struct {
		host  assistantwire.UIPlacementHost
		scope assistantwire.UIPlacementScope
	}
	allScopes := []scopeCase{
		{assistantwire.UIPlacementHostWeb, "web:compact"},
		{assistantwire.UIPlacementHostWeb, "web:regular"},
		{assistantwire.UIPlacementHostIos, "ios:compact"},
		{assistantwire.UIPlacementHostIos, "ios:regular"},
		{assistantwire.UIPlacementHostMacos, "macos:regular"},
		{assistantwire.UIPlacementHostAndroid, "android:compact"},
		{assistantwire.UIPlacementHostAndroid, "android:regular"},
		{assistantwire.UIPlacementHostHarmony, "harmony:compact"},
		{assistantwire.UIPlacementHostHarmony, "harmony:regular"},
	}

	mobileTabBarScopes := map[assistantwire.UIPlacementScope]bool{
		"ios:compact": true,
		"web:compact": true,
		"web:regular": true,
	}

	resolvedRegionSet := func(buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope) map[assistantwire.UIPlacementRegionID]bool {
		out := make(map[assistantwire.UIPlacementRegionID]bool)
		for _, b := range buckets {
			if b.Scope != scope {
				continue
			}
			rid := b.RegionID
			if rid == "core/composer.status-bar" {
				rid = "core/composer.actions"
			}
			out[rid] = true
		}
		return out
	}

	checkPlanRegions := func(t *testing.T, mux *http.ServeMux, sc scopeCase, sourceQuery string, wantMobileTabLimit bool) {
		t.Helper()
		state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPath+patchQuery+"&resolved="+string(sc.host), "home-hub", "full", nil), http.StatusOK)
		allowed := resolvedRegionSet(state.Resolved, sc.scope)

		plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPlanPath+"?scope="+string(sc.scope)+"&"+sourceQuery+viewQuery, "home-hub", "full", nil), http.StatusOK)

		hasMobileTabLimit := false
		for _, ch := range plan.Changes {
			if !allowed[ch.RegionID] {
				t.Fatalf("scope=%s %s emitted change %s for region %s absent from resolved regions %v",
					sc.scope, sourceQuery, ch.Key, ch.RegionID, allowed)
			}
			if ch.RegionID == "core/navigation.mobile-tab-bar" && ch.Leaf == assistantwire.UIPlacementLeafLimit {
				hasMobileTabLimit = true
			}
		}
		if wantMobileTabLimit && !hasMobileTabLimit {
			t.Fatalf("scope=%s %s missing expected core/navigation.mobile-tab-bar::limit", sc.scope, sourceQuery)
		}
		if !wantMobileTabLimit && hasMobileTabLimit {
			t.Fatalf("scope=%s %s unexpectedly emitted core/navigation.mobile-tab-bar::limit", sc.scope, sourceQuery)
		}
	}

	for _, sc := range allScopes {
		t.Run("recommendation/"+string(sc.scope), func(t *testing.T) {
			store := &platformtest.MemStore{}
			mux := http.NewServeMux()
			Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
				emptyBaseline, WithReleasedCatalog(catalog))
			checkPlanRegions(t, mux, sc, "source=recommendation", mobileTabBarScopes[sc.scope])
		})

		for _, preset := range uiplacementscatalog.PublicPresets() {
			t.Run("preset/"+string(preset.ID)+"/"+string(sc.scope), func(t *testing.T) {
				store := &platformtest.MemStore{}
				mux := http.NewServeMux()
				Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
					emptyBaseline, WithReleasedCatalog(catalog))
				checkPlanRegions(t, mux, sc, "source=preset&preset="+string(preset.ID), false)
			})
		}
	}

	// Verify Web composer.actions is never skipped in either unmerged (0 status active) or merged (>=1 status active) state.
	for _, sc := range []scopeCase{{assistantwire.UIPlacementHostWeb, "web:compact"}, {assistantwire.UIPlacementHostWeb, "web:regular"}} {
		t.Run("composer_unmerged_and_merged/"+string(sc.scope), func(t *testing.T) {
			store := &platformtest.MemStore{}
			mux := http.NewServeMux()
			Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
				emptyBaseline, WithReleasedCatalog(catalog))

			// Adopt one composer action and override its visibility so recommendation has a genuine diff in core/composer.actions
			// while zero status-bar entries are adopted (separate core/composer.actions and core/composer.status-bar).
			initState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
				assistantwire.UIPlacementsPath+patchQuery+"&resolved=web", "home-hub", "full", nil), http.StatusOK)
			actionTarget := assistantwire.UIPlacementTarget{Scope: sc.scope, RegionID: "core/composer.actions", ID: "core/composer.open-attachments"}
			overrideBody, err := json.Marshal(assistantwire.UIPlacementPatch{
				Owner:    initState.Layout.Owner,
				Revision: initState.Layout.Revision,
				Operations: []assistantwire.UIPlacementOp{
					{
						Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
						Revision:             initState.Layout.Revision,
						RecommendationDigest: initState.Recommendation.Digest,
						Confirmed:            []assistantwire.UIPlacementConfirmation{{Target: actionTarget, Leaf: assistantwire.UIPlacementLeafBinding}},
					},
					{Op: assistantwire.UIPlacementOpSetVisibility, Target: &actionTarget, Visibility: hidden},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			afterOverride := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
				assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", overrideBody), http.StatusOK)

			// 1. Unmerged state (zero status-bar entries adopted): resolved keeps status-bar separate and plan still emits core/composer.actions diff.
			unmergedState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
				assistantwire.UIPlacementsPath+patchQuery+"&resolved=web", "home-hub", "full", nil), http.StatusOK)
			if !slices.ContainsFunc(unmergedState.Resolved, func(b assistantwire.UIPlacementResolvedBucket) bool {
				return b.Scope == sc.scope && b.RegionID == "core/composer.status-bar"
			}) {
				t.Fatalf("scope=%s expected separate core/composer.status-bar before status adoption", sc.scope)
			}
			checkPlanRegions(t, mux, sc, "source=recommendation", true)
			unmergedPlan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet,
				assistantwire.UIPlacementsPlanPath+"?scope="+string(sc.scope)+"&source=recommendation"+viewQuery, "home-hub", "full", nil), http.StatusOK)
			if !slices.ContainsFunc(unmergedPlan.Changes, func(ch assistantwire.UIPlacementPlanChange) bool {
				return ch.RegionID == "core/composer.actions" && ch.ID == "core/composer.open-attachments"
			}) {
				t.Fatalf("scope=%s unmerged composer skipped core/composer.actions change: %+v", sc.scope, unmergedPlan.Changes)
			}

			// 2. Merged state (one status-bar entry adopted): resolved omits status-bar and plan still emits core/composer.actions diff.
			patchBody, err := json.Marshal(assistantwire.UIPlacementPatch{
				Owner:    afterOverride.Layout.Owner,
				Revision: afterOverride.Layout.Revision,
				Operations: []assistantwire.UIPlacementOp{{
					Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
					Revision:             afterOverride.Layout.Revision,
					RecommendationDigest: initState.Recommendation.Digest,
					Confirmed: []assistantwire.UIPlacementConfirmation{{
						Target: assistantwire.UIPlacementTarget{Scope: sc.scope, RegionID: "core/composer.actions", ID: "core/composer.status-source"},
						Leaf:   assistantwire.UIPlacementLeafBinding,
					}},
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
				assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", patchBody), http.StatusOK)

			mergedState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
				assistantwire.UIPlacementsPath+patchQuery+"&resolved=web", "home-hub", "full", nil), http.StatusOK)
			if slices.ContainsFunc(mergedState.Resolved, func(b assistantwire.UIPlacementResolvedBucket) bool {
				return b.Scope == sc.scope && b.RegionID == "core/composer.status-bar"
			}) {
				t.Fatalf("scope=%s expected merged core/composer.actions without separate status-bar", sc.scope)
			}
			checkPlanRegions(t, mux, sc, "source=recommendation", true)
			mergedPlan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet,
				assistantwire.UIPlacementsPlanPath+"?scope="+string(sc.scope)+"&source=recommendation"+viewQuery, "home-hub", "full", nil), http.StatusOK)
			if !slices.ContainsFunc(mergedPlan.Changes, func(ch assistantwire.UIPlacementPlanChange) bool {
				return ch.RegionID == "core/composer.actions" && ch.ID == "core/composer.open-attachments"
			}) {
				t.Fatalf("scope=%s merged composer skipped core/composer.actions change: %+v", sc.scope, mergedPlan.Changes)
			}
		})
	}
}

func TestRapidPlanRealCatalogOrderGroupsAllThreeRegions(t *testing.T) {
	catalog := uiplacementscatalog.DefaultReleasedSource()
	orderGroups := catalog.OrderGroups()
	viewQuery := "&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	patchQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	emptyBaseline := func() []assistantwire.UIPlacementBucket { return []assistantwire.UIPlacementBucket{} }

	type regionSpec struct {
		host   assistantwire.UIPlacementHost
		scope  assistantwire.UIPlacementScope
		region assistantwire.UIPlacementRegionID
	}
	specs := []regionSpec{
		{assistantwire.UIPlacementHostWeb, "web:regular", "core/navigation.sidebar-conversations"},
		{assistantwire.UIPlacementHostWeb, "web:regular", "core/navigation.sidebar-hover-card"},
		{assistantwire.UIPlacementHostWeb, "web:regular", "core/message.process-blocks"},
		{assistantwire.UIPlacementHostIos, "ios:regular", "core/message.process-blocks"},
	}

	findResolved := func(buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID) assistantwire.UIPlacementResolvedBucket {
		for _, b := range buckets {
			if b.Scope == scope && b.RegionID == region && b.Mount == "" {
				return b
			}
		}
		return assistantwire.UIPlacementResolvedBucket{}
	}

	for _, sp := range specs {
		t.Run(string(sp.scope)+"/"+string(sp.region), func(t *testing.T) {
			groups := orderGroups[sp.region]
			if len(groups) == 0 {
				t.Fatalf("expected declared order groups for %s", sp.region)
			}
			groupedSet := make(map[assistantwire.UIPlacementID]bool)
			for _, g := range groups {
				for _, id := range g {
					groupedSet[id] = true
				}
			}

			releasedBucket := findResolved(catalog.ReleasedForHost(sp.host), sp.scope, sp.region)
			if len(releasedBucket.Entries) == 0 {
				t.Fatalf("missing released bucket for %s %s", sp.scope, sp.region)
			}
			releasedIndex := make(map[assistantwire.UIPlacementID]int, len(releasedBucket.Entries))
			var allIDs []assistantwire.UIPlacementID
			var ungroupedIDs []assistantwire.UIPlacementID
			for idx, e := range releasedBucket.Entries {
				releasedIndex[e.ID] = idx
				allIDs = append(allIDs, e.ID)
				if !groupedSet[e.ID] {
					ungroupedIDs = append(ungroupedIDs, e.ID)
				}
			}
			if len(ungroupedIDs) == 0 {
				t.Fatalf("expected at least one ungrouped entry in %s", sp.region)
			}

			rapid.Check(t, func(rt *rapid.T) {
				store := &platformtest.MemStore{}
				mux := http.NewServeMux()
				Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
					emptyBaseline, WithReleasedCatalog(catalog))

				initState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
					assistantwire.UIPlacementsPath+patchQuery+"&resolved="+string(sp.host), "home-hub", "full", nil), http.StatusOK)

				// Adopt a random subset covering both grouped and ungrouped entries at global and/or exact scope.
				var globalConfirm, exactConfirm []assistantwire.UIPlacementConfirmation
				for _, id := range allIDs {
					mode := rapid.IntRange(0, 3).Draw(rt, "adopt:"+string(id))
					switch mode {
					case 0:
						globalConfirm = append(globalConfirm, assistantwire.UIPlacementConfirmation{
							Target: assistantwire.UIPlacementTarget{Scope: "global", RegionID: sp.region, ID: id},
							Leaf:   assistantwire.UIPlacementLeafBinding,
						})
					case 1:
						exactConfirm = append(exactConfirm, assistantwire.UIPlacementConfirmation{
							Target: assistantwire.UIPlacementTarget{Scope: sp.scope, RegionID: sp.region, ID: id},
							Leaf:   assistantwire.UIPlacementLeafBinding,
						})
					}
				}
				// Ensure at least two grouped entries (supported by this host) and one ungrouped entry are adopted so order planning is exercised.
				for _, g := range groups {
					added := 0
					for _, id := range g {
						if added >= 2 {
							break
						}
						if !slices.Contains(allIDs, id) {
							continue
						}
						added++
						if !slices.ContainsFunc(globalConfirm, func(c assistantwire.UIPlacementConfirmation) bool { return c.Target.ID == id }) &&
							!slices.ContainsFunc(exactConfirm, func(c assistantwire.UIPlacementConfirmation) bool { return c.Target.ID == id }) {
							exactConfirm = append(exactConfirm, assistantwire.UIPlacementConfirmation{
								Target: assistantwire.UIPlacementTarget{Scope: sp.scope, RegionID: sp.region, ID: id},
								Leaf:   assistantwire.UIPlacementLeafBinding,
							})
						}
					}
				}
				uPick := ungroupedIDs[rapid.IntRange(0, len(ungroupedIDs)-1).Draw(rt, "ungroupedPick")]
				if !slices.ContainsFunc(globalConfirm, func(c assistantwire.UIPlacementConfirmation) bool { return c.Target.ID == uPick }) &&
					!slices.ContainsFunc(exactConfirm, func(c assistantwire.UIPlacementConfirmation) bool { return c.Target.ID == uPick }) {
					exactConfirm = append(exactConfirm, assistantwire.UIPlacementConfirmation{
						Target: assistantwire.UIPlacementTarget{Scope: sp.scope, RegionID: sp.region, ID: uPick},
						Leaf:   assistantwire.UIPlacementLeafBinding,
					})
				}

				rev := initState.Layout.Revision
				var adoptOps []assistantwire.UIPlacementOp
				if len(globalConfirm) > 0 {
					adoptOps = append(adoptOps, assistantwire.UIPlacementOp{
						Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
						Revision:             rev,
						RecommendationDigest: initState.Recommendation.Digest,
						Confirmed:            globalConfirm,
					})
				}
				if len(exactConfirm) > 0 {
					adoptOps = append(adoptOps, assistantwire.UIPlacementOp{
						Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
						Revision:             rev,
						RecommendationDigest: initState.Recommendation.Digest,
						Confirmed:            exactConfirm,
					})
				}
				adoptBody, err := json.Marshal(assistantwire.UIPlacementPatch{
					Owner:      initState.Layout.Owner,
					Revision:   rev,
					Operations: adoptOps,
				})
				if err != nil {
					rt.Fatal(err)
				}
				rec1 := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
					assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", adoptBody), http.StatusOK)
				rev = rec1.Layout.Revision

				// Perform 1-3 random move_before drags (within-group and cross-group / involving ungrouped entries)
				// on global or exact scope.
				drags := rapid.IntRange(1, 3).Draw(rt, "drags")
				for d := 0; d < drags; d++ {
					curState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
						assistantwire.UIPlacementsPath+patchQuery+"&resolved="+string(sp.host), "home-hub", "full", nil), http.StatusOK)
					curBucket := findResolved(curState.Resolved, sp.scope, sp.region)
					var active []assistantwire.UIPlacementID
					for _, e := range curBucket.Entries {
						if e.Source != assistantwire.UIPlacementResolvedSourceReleased {
							active = append(active, e.ID)
						}
					}
					if len(active) < 2 {
						break
					}
					fromIdx := rapid.IntRange(0, len(active)-1).Draw(rt, "dragFrom")
					toIdx := rapid.IntRange(0, len(active)-1).Draw(rt, "dragTo")
					if fromIdx == toIdx {
						continue
					}
					dragScope := sp.scope
					if rapid.Bool().Draw(rt, "dragGlobal") {
						dragScope = "global"
					}
					moveBody, err := json.Marshal(assistantwire.UIPlacementPatch{
						Owner:    initState.Layout.Owner,
						Revision: rev,
						Operations: []assistantwire.UIPlacementOp{{
							Op:       assistantwire.UIPlacementOpMoveBefore,
							Target:   &assistantwire.UIPlacementTarget{Scope: dragScope, RegionID: sp.region, ID: active[fromIdx]},
							BeforeID: active[toIdx],
						}},
					})
					if err != nil {
						rt.Fatal(err)
					}
					resp := uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", moveBody)
					if resp.Code == http.StatusOK {
						var r assistantwire.UIPlacementReceipt
						if err := json.Unmarshal(resp.Body.Bytes(), &r); err != nil {
							rt.Fatal(err)
						}
						rev = r.Layout.Revision
					}
				}

				beforeState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
					assistantwire.UIPlacementsPath+patchQuery+"&resolved="+string(sp.host), "home-hub", "full", nil), http.StatusOK)
				beforeBucket := findResolved(beforeState.Resolved, sp.scope, sp.region)
				var beforeActive []assistantwire.UIPlacementID
				for idx, e := range beforeBucket.Entries {
					if !groupedSet[e.ID] && releasedIndex[e.ID] != idx {
						rt.Fatalf("ungrouped entry %s moved before apply: idx=%d want=%d", e.ID, idx, releasedIndex[e.ID])
					}
					if e.Source != assistantwire.UIPlacementResolvedSourceReleased {
						beforeActive = append(beforeActive, e.ID)
					}
				}

				plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet,
					assistantwire.UIPlacementsPlanPath+"?scope="+string(sp.scope)+"&source=recommendation"+viewQuery, "home-hub", "full", nil), http.StatusOK)

				var orderChange *assistantwire.UIPlacementPlanChange
				for i := range plan.Changes {
					if plan.Changes[i].RegionID == sp.region && plan.Changes[i].Leaf == assistantwire.UIPlacementLeafOrder {
						orderChange = &plan.Changes[i]
						break
					}
				}
				if orderChange == nil {
					return
				}

				// 1. Plan before order MUST match resolved active order.
				if orderChange.Current == nil || !slices.Equal(orderChange.Current.Order, beforeActive) {
					rt.Fatalf("plan current.order=%+v != before resolved active=%v", orderChange.Current, beforeActive)
				}
				// 2. Ungrouped entries MUST keep their exact index between plan current.order and target.order.
				for i, id := range orderChange.Current.Order {
					if !groupedSet[id] && orderChange.Target.Order[i] != id {
						rt.Fatalf("plan order change moved ungrouped entry %s from index %d (before=%v after=%v)",
							id, i, orderChange.Current.Order, orderChange.Target.Order)
					}
				}

				// 3. Apply the order change and verify post-apply resolved matches target.order and fixes all ungrouped entries.
				applyBody, err := json.Marshal(assistantwire.UIPlacementPatch{
					Owner:    plan.Owner,
					Revision: plan.Revision,
					Operations: []assistantwire.UIPlacementOp{{
						Op:         assistantwire.UIPlacementOpApplyPlan,
						Revision:   plan.Revision,
						PlanDigest: plan.PlanDigest,
						Scope:      plan.Scope,
						Source:     &plan.Source,
						Selected:   []string{orderChange.Key},
					}},
				})
				if err != nil {
					rt.Fatal(err)
				}
				_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
					assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", applyBody), http.StatusOK)

				afterState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
					assistantwire.UIPlacementsPath+patchQuery+"&resolved="+string(sp.host), "home-hub", "full", nil), http.StatusOK)
				afterBucket := findResolved(afterState.Resolved, sp.scope, sp.region)
				var afterActive []assistantwire.UIPlacementID
				for idx, e := range afterBucket.Entries {
					if !groupedSet[e.ID] && releasedIndex[e.ID] != idx {
						rt.Fatalf("ungrouped entry %s moved after apply: idx=%d want=%d", e.ID, idx, releasedIndex[e.ID])
					}
					if e.Source != assistantwire.UIPlacementResolvedSourceReleased {
						afterActive = append(afterActive, e.ID)
					}
				}
				if !slices.Equal(afterActive, orderChange.Target.Order) {
					rt.Fatalf("post-apply resolved active order=%v != plan target.order=%v", afterActive, orderChange.Target.Order)
				}
			})
		})
	}
}

// TestPlanKeepsShippedControlsVisibleWhenAdoptingRecommendation verifies the server plan never turns
// released controls that are still visible into "new hidden" adoption changes for the real catalog.
// Governance markers (pre_adoption/fixed) are the primary set; the unmarked multi-mount message.more
// entries are covered as well (decision in #45619). After applying every offered change the controls
// must still be resolvable with their released visibility.
func TestPlanKeepsShippedControlsVisibleWhenAdoptingRecommendation(t *testing.T) {
	catalog := uiplacementscatalog.DefaultReleasedSource()
	emptyBaseline := func() []assistantwire.UIPlacementBucket { return nil }
	viewQuery := "&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	patchQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"

	type control struct {
		region assistantwire.UIPlacementRegionID
		id     assistantwire.UIPlacementID
	}
	targets := map[assistantwire.UIPlacementScope][]control{
		"web:compact": {
			{"core/tasks.detail-toolbar", "core/tasks.split"},
			{"core/conversation.header-actions", "core/conversation.team"},
			{"core/message.more", "core/message.send-to-parent"},
			{"core/message.more", "core/message.promote-side-question"},
			{"core/message.more", "core/message.read-side-threads"},
			{"core/message.more", "core/message.publish-review"},
		},
		"web:regular": {
			{"core/tasks.detail-toolbar", "core/tasks.split"},
			{"core/conversation.header-actions", "core/conversation.team"},
			{"core/message.more", "core/message.send-to-parent"},
			{"core/message.more", "core/message.promote-side-question"},
			{"core/message.more", "core/message.read-side-threads"},
			{"core/message.more", "core/message.publish-review"},
		},
		"android:compact": {{"core/agents.row-menu", "core/agents.row-share"}},
		"android:regular": {{"core/agents.row-menu", "core/agents.row-share"}},
		"ios:compact":     {{"core/composer.actions", "core/composer.camera"}},
		"ios:regular":     {{"core/composer.actions", "core/composer.camera"}},
		"harmony:compact": {{"core/composer.actions", "core/composer.mention"}},
		"harmony:regular": {{"core/composer.actions", "core/composer.mention"}},
	}

	for scope, controls := range targets {
		host := assistantwire.UIPlacementHost(strings.Split(string(scope), ":")[0])
		t.Run(string(scope), func(t *testing.T) {
			store := &platformtest.MemStore{}
			mux := http.NewServeMux()
			Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {},
				emptyBaseline, WithReleasedCatalog(catalog))

			plan := response[assistantwire.UIPlacementPlan](t,
				uiPlacementRequest(mux, http.MethodGet,
					assistantwire.UIPlacementsPlanPath+"?scope="+string(scope)+"&source=recommendation"+viewQuery,
					"home-hub", "full", nil), http.StatusOK)

			for _, ch := range plan.Changes {
				for _, c := range controls {
					if ch.ID == c.id {
						t.Fatalf("shipped control %s emitted change %s in %s: %+v", c.id, ch.Key, scope, ch)
					}
				}
			}

			selected := make([]string, 0, len(plan.Changes)+len(plan.TimelineChanges))
			for _, ch := range plan.Changes {
				selected = append(selected, ch.Key)
			}
			for _, tc := range plan.TimelineChanges {
				selected = append(selected, tc.Key)
			}
			body, err := json.Marshal(assistantwire.UIPlacementPatch{
				Owner:      plan.Owner,
				Revision:   plan.Revision,
				Operations: []assistantwire.UIPlacementOp{{Op: assistantwire.UIPlacementOpApplyPlan, Revision: plan.Revision, PlanDigest: plan.PlanDigest, Scope: plan.Scope, Source: &plan.Source, Selected: selected}},
			})
			if err != nil {
				t.Fatal(err)
			}
			_ = response[assistantwire.UIPlacementReceipt](t,
				uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+patchQuery, "home-hub", "full", body), http.StatusOK)

			state := response[assistantwire.UIPlacementState](t,
				uiPlacementRequest(mux, http.MethodGet,
					assistantwire.UIPlacementsPath+patchQuery+"&resolved="+string(host), "home-hub", "full", nil), http.StatusOK)

			// Canonical bucket per region: unmounted first, desktop mount as fallback, matching planning.
			canonical := make(map[assistantwire.UIPlacementRegionID]assistantwire.UIPlacementResolvedBucket)
			for _, b := range state.Resolved {
				if b.Scope != scope {
					continue
				}
				prev, exists := canonical[b.RegionID]
				if !exists || (prev.Mount != "" && b.Mount == "desktop") {
					canonical[b.RegionID] = b
				}
			}
			for _, c := range controls {
				bucket, ok := canonical[c.region]
				if !ok {
					t.Fatalf("resolved bucket missing for %s in %s", c.region, scope)
				}
				var entry *assistantwire.UIPlacementResolvedEntry
				for i := range bucket.Entries {
					if bucket.Entries[i].ID == c.id {
						entry = &bucket.Entries[i]
						break
					}
				}
				if entry == nil {
					t.Fatalf("shipped control %s missing after full adoption in %s", c.id, scope)
				}
				if entry.Visibility == "" || entry.Visibility == assistantwire.UIPlacementVisibilityHidden {
					t.Fatalf("shipped control %s hidden after full adoption in %s: %+v", c.id, scope, entry)
				}
			}
		})
	}
}
