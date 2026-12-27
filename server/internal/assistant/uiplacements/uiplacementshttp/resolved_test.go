package uiplacementshttp

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type testReleasedCatalog map[assistantwire.UIPlacementHost][]assistantwire.UIPlacementResolvedBucket

func (c testReleasedCatalog) ReleasedForHost(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementResolvedBucket {
	return c[host]
}

func (c testReleasedCatalog) OrderGroups() map[assistantwire.UIPlacementRegionID][][]assistantwire.UIPlacementID {
	return nil
}

func TestResolvedReadHTTPValidationAndLiveEdits(t *testing.T) {
	store := &platformtest.MemStore{}
	limit3 := 3
	unadoptedEntry := assistantwire.UIPlacementID("core/conversation.unadopted-demo")
	catalog := testReleasedCatalog{
		assistantwire.UIPlacementHostWeb: {
			{
				Scope:     "web:regular",
				RegionID:  ConversationHeader,
				CountRule: assistantwire.UIPlacementCountRuleOverflow,
				Limit:     &limit3,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: ConversationTasks, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: unadoptedEntry, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
					{ID: conversationFiles, Visibility: assistantwire.UIPlacementVisibilityPinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
			{
				Scope:     "web:compact",
				RegionID:  ConversationHeader,
				CountRule: assistantwire.UIPlacementCountRuleNone,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: ConversationTasks, Visibility: assistantwire.UIPlacementVisibilityMore, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
		},
	}

	mux := http.NewServeMux()
	Routes(
		muxBinder(mux),
		"carrier",
		func() Store { return store },
		func(context.Context, assistantwire.UIPlacementInvalidation) {},
		nil,
		WithReleasedCatalog(catalog),
	)

	// Invalid requests must be rejected with 400 invalid_operation.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, assistantwire.UIPlacementsPath + "?resolved=web"},
		{http.MethodGet, assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=desktop"},
		{http.MethodGet, assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web&resolved=ios"},
		{http.MethodPatch, assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web"},
		{http.MethodGet, "/api/v1/managers/carrier/navigation/placements?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web"},
	} {
		w := uiPlacementRequest(mux, tc.method, tc.path, "home-hub", "full", nil)
		rej := response[assistantwire.UIPlacementRejection](t, w, http.StatusBadRequest)
		if rej.Code != assistantwire.UIPlacementRejectCodeInvalidOperation || rej.Reread {
			t.Fatalf("%s %s rejection = %+v, want invalid_operation", tc.method, tc.path, rej)
		}
	}

	// Legacy GET without resolved still omits the resolved field.
	legacyW := uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1,
		"home-hub", "full", nil)
	if legacyW.Code != http.StatusOK || bytes.Contains(legacyW.Body.Bytes(), []byte(`"resolved"`)) {
		t.Fatalf("legacy GET unexpected status=%d or included resolved", legacyW.Code)
	}

	// Valid resolved GET returns both web:regular and web:compact with unadopted entry kept as released.
	resolvedPath := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web"
	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, resolvedPath, "home-hub", "full", nil), http.StatusOK)
	if len(state.Resolved) != 2 {
		t.Fatalf("got %d resolved buckets, want 2: %+v", len(state.Resolved), state.Resolved)
	}
	reg := state.Resolved[0]
	if reg.Scope != "web:regular" || reg.CountRule != assistantwire.UIPlacementCountRuleOverflow {
		t.Fatalf("unexpected regular bucket: %+v", reg)
	}
	if got := state.Resolved[1]; got.Scope != "web:compact" || got.CountRule != assistantwire.UIPlacementCountRuleNone {
		t.Fatalf("unexpected compact bucket: %+v", got)
	}
	foundUnadopted := false
	for _, entry := range reg.Entries {
		if entry.ID == unadoptedEntry {
			foundUnadopted = true
			if entry.Visibility != assistantwire.UIPlacementVisibilityPinned || entry.Source != assistantwire.UIPlacementResolvedSourceReleased {
				t.Fatalf("unadopted entry = %+v, want pinned/released", entry)
			}
		}
	}
	if !foundUnadopted {
		t.Fatalf("unadopted entry %s missing from resolved: %+v", unadoptedEntry, reg.Entries)
	}

	// Apply an override (hide conversationFiles and move it before tasks) and verify resolved reflects
	// source="override" and keeps the unadopted entry at its original index.
	patch := encode(t, assistantwire.UIPlacementPatch{
		Owner:    state.Layout.Owner,
		Revision: state.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{
			{
				Op:         assistantwire.UIPlacementOpSetVisibility,
				Target:     &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader, ID: conversationFiles},
				Visibility: assistantwire.UIPlacementVisibilityHidden,
			},
			{
				Op:       assistantwire.UIPlacementOpMoveBefore,
				Target:   &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader, ID: conversationFiles},
				BeforeID: ConversationTasks,
			},
		},
	})
	_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
		assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1,
		"home-hub", "full", patch), http.StatusOK)

	after := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, resolvedPath, "home-hub", "full", nil), http.StatusOK)
	afterReg := after.Resolved[0]
	if len(afterReg.Entries) < 3 {
		t.Fatalf("unexpected resolved entries after edit: %+v", afterReg.Entries)
	}
	if afterReg.Entries[0].ID != conversationFiles || afterReg.Entries[0].Visibility != assistantwire.UIPlacementVisibilityHidden || afterReg.Entries[0].Source != assistantwire.UIPlacementResolvedSourceOverride {
		t.Fatalf("expected overridden files entry first, got %+v", afterReg.Entries[0])
	}
	if afterReg.Entries[1].ID != unadoptedEntry || afterReg.Entries[1].Source != assistantwire.UIPlacementResolvedSourceReleased {
		t.Fatalf("expected unadopted entry to stay fixed at index 1, got %+v", afterReg.Entries[1])
	}
	if afterReg.Entries[2].ID != ConversationTasks || afterReg.Entries[2].Source != assistantwire.UIPlacementResolvedSourceAdopted {
		t.Fatalf("expected adopted tasks entry at index 2, got %+v", afterReg.Entries[2])
	}

	// ui_placements_resolved_v1, ui_placements_plan_v1, and ui_placements_timeline_v2 are advertised when present; unknown flags stay off.
	caps := assistantwire.UIPlacementCapabilities([]string{
		assistantwire.CapabilityUIPlacementsEntryPresentationV1,
		assistantwire.CapabilityUIPlacementsResolvedV1,
		assistantwire.CapabilityUIPlacementsPlanV1,
		assistantwire.CapabilityUIPlacementsTimelineV2,
		"ui_placements_future_v99",
	})
	if !slices.Contains(caps, assistantwire.CapabilityUIPlacementsResolvedV1) ||
		!slices.Contains(caps, assistantwire.CapabilityUIPlacementsPlanV1) ||
		!slices.Contains(caps, assistantwire.CapabilityUIPlacementsTimelineV2) {
		t.Fatalf("expected resolved_v1, plan_v1, and timeline_v2 in %v", caps)
	}
	if slices.Contains(caps, "ui_placements_future_v99") {
		t.Fatalf("unknown future capability advertised in %v", caps)
	}
	// WithCapabilities advertises ui_placements_resolved_v1 only when store and a non-nil released catalog are wired.
	if got := WithCapabilities(nil, nil, uiplacementscatalog.DefaultReleasedSource()); len(got) != 0 {
		t.Fatalf("WithCapabilities(nil store) = %v, want empty", got)
	}
	if got := WithCapabilities(nil, store, nil); slices.Contains(got, assistantwire.CapabilityUIPlacementsResolvedV1) {
		t.Fatalf("WithCapabilities(nil released) unexpectedly advertised resolved: %v", got)
	}
	if got := WithCapabilities(nil, store, uiplacementscatalog.DefaultReleasedSource()); !slices.Contains(got, assistantwire.CapabilityUIPlacementsResolvedV1) {
		t.Fatalf("WithCapabilities(injected released) missing resolved: %v", got)
	}
}

func findEffectiveEntry(buckets []assistantwire.UIPlacementBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID, id assistantwire.UIPlacementID) (assistantwire.UIPlacementEntry, bool) {
	for _, b := range buckets {
		if b.Scope != scope || b.RegionID != region {
			continue
		}
		for _, e := range b.Entries {
			if e.ID == id {
				return e, true
			}
		}
	}
	return assistantwire.UIPlacementEntry{}, false
}

func findResolvedEntry(buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID, id assistantwire.UIPlacementID) (assistantwire.UIPlacementResolvedEntry, bool) {
	for _, b := range buckets {
		if b.Scope != scope || b.RegionID != region {
			continue
		}
		for _, e := range b.Entries {
			if e.ID == id {
				return e, true
			}
		}
	}
	return assistantwire.UIPlacementResolvedEntry{}, false
}

func TestResolvedBackgroundActivityReconciliation(t *testing.T) {
	catalog := testReleasedCatalog{
		assistantwire.UIPlacementHostWeb: {
			{
				Scope:     "web:regular",
				RegionID:  messageProcessBlocks,
				CountRule: assistantwire.UIPlacementCountRuleNone,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: messageBackgroundActivity, Visibility: hidden, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
			{
				Scope:     "web:compact",
				RegionID:  messageProcessBlocks,
				CountRule: assistantwire.UIPlacementCountRuleNone,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: messageBackgroundActivity, Visibility: hidden, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
		},
		assistantwire.UIPlacementHostIos: {
			{
				Scope:     "ios:compact",
				RegionID:  messageProcessBlocks,
				CountRule: assistantwire.UIPlacementCountRuleNone,
				Entries: []assistantwire.UIPlacementResolvedEntry{
					{ID: "core/message.other-block", Visibility: pinned, Source: assistantwire.UIPlacementResolvedSourceReleased},
				},
			},
		},
	}

	resolvedPath := func(host string) string {
		return assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=" + host
	}

	t.Run("unadopted_and_default_baseline_agree_when_switch_is_expanded", func(t *testing.T) {
		// 1) Unadopted layout (older baseline without core/message.background-activity) + expanded switch.
		folded := false
		storeUnadopted := &platformtest.MemStore{}
		muxUnadopted := http.NewServeMux()
		Routes(
			muxBinder(muxUnadopted),
			"carrier",
			func() Store { return storeUnadopted },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			func() []assistantwire.UIPlacementBucket { return []assistantwire.UIPlacementBucket{} },
			WithReleasedCatalog(catalog),
			WithBackgroundActivityBridge(NewBackgroundActivityBridge(
				func(context.Context) (bool, error) { return folded, nil },
				func(context.Context, bool) error { return nil },
			)),
		)

		unadopted := response[assistantwire.UIPlacementState](t, uiPlacementRequest(muxUnadopted, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(unadopted.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || got.Visibility != pinned || got.Source != assistantwire.UIPlacementResolvedSourceOverride {
				t.Fatalf("unadopted expanded resolved[%s] = (%+v, %v), want pinned/override", scope, got, ok)
			}
		}
		if ov, ok := findEffectiveEntry(unadopted.Layout.Overrides, "global", messageProcessBlocks, messageBackgroundActivity); !ok || ov.Visibility != pinned {
			t.Fatalf("expected synthesized global override pinned in layout.overrides, got (%+v, %v)", ov, ok)
		}

		// 2) Default fresh-Hub baseline (no user overrides) + expanded switch: effective and resolved both show pinned.
		storeDefault := &platformtest.MemStore{}
		muxDefault := http.NewServeMux()
		Routes(
			muxBinder(muxDefault),
			"carrier",
			func() Store { return storeDefault },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			nil,
			WithReleasedCatalog(catalog),
			WithBackgroundActivityBridge(NewBackgroundActivityBridge(
				func(context.Context) (bool, error) { return folded, nil },
				func(context.Context, bool) error { return nil },
			)),
		)

		state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(muxDefault, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		effGlobal, ok := findEffectiveEntry(state.Effective, "global", messageProcessBlocks, messageBackgroundActivity)
		if !ok || effGlobal.Visibility != pinned {
			t.Fatalf("effective[global] = (%+v, %v), want pinned", effGlobal, ok)
		}
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(state.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || got.Visibility != effGlobal.Visibility || got.Source != assistantwire.UIPlacementResolvedSourceOverride {
				t.Fatalf("resolved[%s] = (%+v, %v), want visibility=%s source=override", scope, got, ok, effGlobal.Visibility)
			}
		}

		// Absent entry in a host's resolved bucket (neither released nor adopted) must never be appended.
		iosState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(muxUnadopted, http.MethodGet, resolvedPath("ios"), "home-hub", "full", nil), http.StatusOK)
		if _, found := findResolvedEntry(iosState.Resolved, "ios:compact", messageProcessBlocks, messageBackgroundActivity); found {
			t.Fatalf("reconcile unexpectedly appended absent entry to ios resolved: %+v", iosState.Resolved)
		}
	})

	t.Run("folded_switch_leaves_unadopted_and_adopted_results_unchanged", func(t *testing.T) {
		storeNoBridge := &platformtest.MemStore{}
		muxNoBridge := http.NewServeMux()
		Routes(
			muxBinder(muxNoBridge),
			"carrier",
			func() Store { return storeNoBridge },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			func() []assistantwire.UIPlacementBucket { return []assistantwire.UIPlacementBucket{} },
			WithReleasedCatalog(catalog),
		)
		baselineResp := uiPlacementRequest(muxNoBridge, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil)
		baselineState := response[assistantwire.UIPlacementState](t, baselineResp, http.StatusOK)

		storeFolded := &platformtest.MemStore{}
		muxFolded := http.NewServeMux()
		Routes(
			muxBinder(muxFolded),
			"carrier",
			func() Store { return storeFolded },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			func() []assistantwire.UIPlacementBucket { return []assistantwire.UIPlacementBucket{} },
			WithReleasedCatalog(catalog),
			WithBackgroundActivityBridge(NewBackgroundActivityBridge(
				func(context.Context) (bool, error) { return true, nil },
				func(context.Context, bool) error { return nil },
			)),
		)
		foldedState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(muxFolded, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(foldedState.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			want, wantOK := findResolvedEntry(baselineState.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || !wantOK || got != want || got.Visibility != hidden || got.Source != assistantwire.UIPlacementResolvedSourceReleased {
				t.Fatalf("folded unadopted resolved[%s] = %+v, want unchanged %+v", scope, got, want)
			}
		}
		if len(foldedState.Layout.Overrides) != 0 {
			t.Fatalf("folded unadopted read unexpectedly added overrides: %+v", foldedState.Layout.Overrides)
		}

		// Adopted baseline with folded switch keeps visibility=hidden and source=adopted.
		storeAdopted := &platformtest.MemStore{}
		muxAdopted := http.NewServeMux()
		Routes(
			muxBinder(muxAdopted),
			"carrier",
			func() Store { return storeAdopted },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			nil,
			WithReleasedCatalog(catalog),
			WithBackgroundActivityBridge(NewBackgroundActivityBridge(
				func(context.Context) (bool, error) { return true, nil },
				func(context.Context, bool) error { return nil },
			)),
		)
		adoptedState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(muxAdopted, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(adoptedState.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || got.Visibility != hidden || got.Source != assistantwire.UIPlacementResolvedSourceAdopted {
				t.Fatalf("folded adopted resolved[%s] = (%+v, %v), want hidden/adopted", scope, got, ok)
			}
		}
	})

	t.Run("legacy_narrow_scope_override_disagreeing_with_switch_still_agrees", func(t *testing.T) {
		folded := false
		store := &platformtest.MemStore{}
		mux := http.NewServeMux()
		Routes(
			muxBinder(mux),
			"carrier",
			func() Store { return store },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			nil,
			WithReleasedCatalog(catalog),
			WithBackgroundActivityBridge(NewBackgroundActivityBridge(
				func(context.Context) (bool, error) { return folded, nil },
				func(_ context.Context, next bool) error {
					folded = next
					return nil
				},
			)),
		)

		// Write a narrow-scope web:regular=pinned override (legacy shape).
		initial := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		patch := encode(t, assistantwire.UIPlacementPatch{
			Owner:    initial.Layout.Owner,
			Revision: initial.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpSetVisibility,
				Target:     &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: messageProcessBlocks, ID: messageBackgroundActivity},
				Visibility: pinned,
			}},
		})
		_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
			assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1,
			"home-hub", "full", patch), http.StatusOK)

		// Case A: narrow override is pinned, canonical switch flips out-of-band to folded (hidden).
		folded = true
		afterFold := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		effReg, ok := findEffectiveEntry(afterFold.Effective, "web:regular", messageProcessBlocks, messageBackgroundActivity)
		if !ok || effReg.Visibility != hidden {
			t.Fatalf("effective[web:regular] after out-of-band fold = (%+v, %v), want hidden", effReg, ok)
		}
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(afterFold.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || got.Visibility != effReg.Visibility {
				t.Fatalf("resolved[%s] after out-of-band fold = (%+v, %v), want visibility=%s", scope, got, ok, effReg.Visibility)
			}
		}

		// Case B: write a narrow web:regular=hidden override, then flip canonical switch out-of-band to expanded (pinned).
		patchHide := encode(t, assistantwire.UIPlacementPatch{
			Owner:    afterFold.Layout.Owner,
			Revision: afterFold.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpSetVisibility,
				Target:     &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: messageProcessBlocks, ID: messageBackgroundActivity},
				Visibility: hidden,
			}},
		})
		_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
			assistantwire.UIPlacementsPath+"?view="+assistantwire.CapabilityUIPlacementsEntryPresentationV1,
			"home-hub", "full", patchHide), http.StatusOK)

		folded = false
		afterExpand := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, resolvedPath("web"), "home-hub", "full", nil), http.StatusOK)
		effRegExp, ok := findEffectiveEntry(afterExpand.Effective, "web:regular", messageProcessBlocks, messageBackgroundActivity)
		if !ok || effRegExp.Visibility != pinned {
			t.Fatalf("effective[web:regular] after out-of-band expand = (%+v, %v), want pinned", effRegExp, ok)
		}
		for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
			got, ok := findResolvedEntry(afterExpand.Resolved, scope, messageProcessBlocks, messageBackgroundActivity)
			if !ok || got.Visibility != effRegExp.Visibility || got.Source != assistantwire.UIPlacementResolvedSourceOverride {
				t.Fatalf("resolved[%s] after out-of-band expand = (%+v, %v), want visibility=%s source=override", scope, got, ok, effRegExp.Visibility)
			}
		}
	})
}

func TestResolvedRealCatalogEndToEndAllHosts(t *testing.T) {
	realSource := uiplacementscatalog.DefaultReleasedSource()

	t.Run("all_five_hosts_unadopted_match_released", func(t *testing.T) {
		store := &platformtest.MemStore{}
		mux := http.NewServeMux()
		Routes(
			muxBinder(mux),
			"carrier",
			func() Store { return store },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			func() []assistantwire.UIPlacementBucket { return []assistantwire.UIPlacementBucket{} },
			WithReleasedCatalog(realSource),
		)

		for _, host := range assistantwire.UIPlacementHosts {
			want := uiplacementscatalog.ReleasedForHost(host)
			if len(want) == 0 {
				t.Fatalf("real catalog returned no released buckets for host %s", host)
			}
			// Request with composer_slots=1 so canonical composer slots match ReleasedForHost directly.
			path := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=" + string(host)
			first := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil), http.StatusOK)
			second := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil), http.StatusOK)
			if !reflect.DeepEqual(first.Resolved, want) {
				t.Fatalf("host %s unadopted resolved != released catalog\ngot:  %+v\nwant: %+v", host, first.Resolved, want)
			}
			if !reflect.DeepEqual(second.Resolved, want) {
				t.Fatalf("host %s second read drifted from released catalog", host)
			}
		}
	})

	t.Run("all_five_hosts_production_fresh_hub_zero_edits_match_released", func(t *testing.T) {
		store := &platformtest.MemStore{}
		mux := http.NewServeMux()
		Routes(
			muxBinder(mux),
			"carrier",
			func() Store { return store },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			UpgradeBaseline,
			WithBackgroundActivityBridge(NewBackgroundActivityBridge(
				func(context.Context) (bool, error) { return true, nil },
				func(context.Context, bool) error { return nil },
			)),
			WithReleasedCatalog(realSource),
		)

		for _, host := range assistantwire.UIPlacementHosts {
			want := uiplacementscatalog.ReleasedForHost(host)
			path := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=" + string(host)
			got := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil), http.StatusOK)
			if len(got.Resolved) != len(want) {
				t.Fatalf("host %s fresh hub bucket count = %d, want %d", host, len(got.Resolved), len(want))
			}
			for i, wb := range want {
				gb := got.Resolved[i]
				if gb.Scope != wb.Scope || gb.RegionID != wb.RegionID || gb.Mount != wb.Mount ||
					gb.CountRule != wb.CountRule || gb.Variant != wb.Variant ||
					!reflect.DeepEqual(gb.Limit, wb.Limit) || !reflect.DeepEqual(gb.Indent, wb.Indent) {
					t.Errorf("host %s bucket[%d] (%s %s mount=%q) header mismatch:\ngot:  count_rule=%s limit=%v variant=%s indent=%+v\nwant: count_rule=%s limit=%v variant=%s indent=%+v",
						host, i, wb.Scope, wb.RegionID, wb.Mount,
						gb.CountRule, gb.Limit, gb.Variant, gb.Indent,
						wb.CountRule, wb.Limit, wb.Variant, wb.Indent)
					continue
				}
				if len(gb.Entries) != len(wb.Entries) {
					t.Errorf("host %s %s %s mount=%q entries len = %d, want %d", host, wb.Scope, wb.RegionID, wb.Mount, len(gb.Entries), len(wb.Entries))
					continue
				}
				for j, we := range wb.Entries {
					ge := gb.Entries[j]
					if ge.ID != we.ID || ge.Visibility != we.Visibility || ge.Slot != we.Slot || ge.Variant != we.Variant {
						t.Errorf("host %s %s %s mount=%q entry[%d] mismatch:\ngot:  id=%s vis=%s slot=%s variant=%s source=%s\nwant: id=%s vis=%s slot=%s variant=%s source=%s",
							host, wb.Scope, wb.RegionID, wb.Mount, j,
							ge.ID, ge.Visibility, ge.Slot, ge.Variant, ge.Source,
							we.ID, we.Visibility, we.Slot, we.Variant, we.Source)
					}
					wantSource := we.Source
					if host == assistantwire.UIPlacementHostWeb && wb.RegionID == ConversationHeader && ge.ID == ConversationTasks {
						wantSource = assistantwire.UIPlacementResolvedSourceAdopted
					}
					if ge.Source != wantSource {
						t.Errorf("host %s %s %s mount=%q entry %s source=%s, want %s", host, wb.Scope, wb.RegionID, wb.Mount, ge.ID, ge.Source, wantSource)
					}
				}
			}
		}

		// Spot-check #42310 audited released values directly through HTTP ?resolved=<host>.
		webPath := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=web"
		webState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, webPath, "home-hub", "full", nil), http.StatusOK)
		for _, scope := range []assistantwire.UIPlacementScope{"web:compact", "web:regular"} {
			for id, wantVis := range map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility{
				"core/files.publish-review":  pinned,
				"core/files.preview-reload":  hidden,
				"core/files.preview-history": hidden,
			} {
				got, ok := findResolvedEntry(webState.Resolved, scope, "core/files.preview-toolbar", id)
				if !ok || got.Visibility != wantVis || got.Source != assistantwire.UIPlacementResolvedSourceReleased {
					t.Errorf("%s core/files.preview-toolbar %s = (%+v, %v), want %s/released", scope, id, got, ok, wantVis)
				}
			}
			var foundLaunch bool
			for _, b := range webState.Resolved {
				if b.Scope == scope && b.RegionID == "core/agents.launch-bar" && b.Mount == "" {
					foundLaunch = true
					if b.CountRule != assistantwire.UIPlacementCountRuleOverflow {
						t.Errorf("%s core/agents.launch-bar count_rule = %s, want overflow", scope, b.CountRule)
					}
				}
			}
			if !foundLaunch {
				t.Errorf("%s missing core/agents.launch-bar bucket", scope)
			}
		}

		iosPath := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=ios"
		iosState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, iosPath, "home-hub", "full", nil), http.StatusOK)
		for _, scope := range []assistantwire.UIPlacementScope{"ios:compact", "ios:regular"} {
			got, ok := findResolvedEntry(iosState.Resolved, scope, "core/agents.directory-actions", "core/agents.directory-search")
			if !ok || got.Visibility != pinned || got.Source != assistantwire.UIPlacementResolvedSourceReleased {
				t.Errorf("%s core/agents.directory-actions directory-search = (%+v, %v), want pinned/released", scope, got, ok)
			}
		}

		bucketIDs := func(buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID) []assistantwire.UIPlacementID {
			for _, b := range buckets {
				if b.Scope == scope && b.RegionID == region && b.Mount == "" {
					ids := make([]assistantwire.UIPlacementID, len(b.Entries))
					for i, e := range b.Entries {
						ids[i] = e.ID
					}
					return ids
				}
			}
			return nil
		}

		androidPath := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=android"
		androidState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, androidPath, "home-hub", "full", nil), http.StatusOK)
		wantAndroidPreview := []assistantwire.UIPlacementID{"core/files.view-mode", "core/files.preview-share", "core/files.preview-reload"}
		for _, scope := range []assistantwire.UIPlacementScope{"android:compact", "android:regular"} {
			if got := bucketIDs(androidState.Resolved, scope, "core/files.preview-toolbar"); !slices.Equal(got, wantAndroidPreview) {
				t.Errorf("%s core/files.preview-toolbar order = %v, want %v", scope, got, wantAndroidPreview)
			}
		}

		harmonyPath := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=harmony"
		harmonyState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, harmonyPath, "home-hub", "full", nil), http.StatusOK)
		wantHarmonyInbox := []assistantwire.UIPlacementID{"core/inbox.detail-status", "core/inbox.hand-off", "core/inbox.create-todo", "core/inbox.reply-quote"}
		for _, scope := range []assistantwire.UIPlacementScope{"harmony:compact", "harmony:regular"} {
			if got := bucketIDs(harmonyState.Resolved, scope, "core/inbox.detail-toolbar"); !slices.Equal(got, wantHarmonyInbox) {
				t.Errorf("%s core/inbox.detail-toolbar order = %v, want %v", scope, got, wantHarmonyInbox)
			}
		}
	})

	t.Run("style_and_limit_only_old_layout_keeps_all_released_controls", func(t *testing.T) {
		store := &platformtest.MemStore{}
		owner := assistantwire.UIPlacementOwnerRef{
			Kind:      assistantwire.UIPlacementOwnerKindHubPublic,
			HubScope:  "home-hub",
			ManagerID: "carrier",
		}
		limit2 := 2
		hUnits, rUnits := 1, 2
		raw, err := json.Marshal(assistantwire.UIPlacementLayout{
			Owner:    owner,
			Revision: "r-old-style",
			Baseline: []assistantwire.UIPlacementBucket{},
			Overrides: []assistantwire.UIPlacementBucket{
				{
					Scope:    "web:regular",
					RegionID: ConversationHeader,
					Limit:    &limit2,
				},
				{
					Scope:    "web:regular",
					RegionID: assistantwire.UIPlacementRegionID("core/navigation.sidebar-conversations"),
					Limit:    &limit2,
					Indent: &assistantwire.UIPlacementIndent{
						HeadingUnits: &hUnits,
						RowUnits:     &rUnits,
						Anchor:       assistantwire.UIPlacementIndentAnchorDot,
					},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateSetting(context.Background(), settingKey(owner), func(json.RawMessage) (json.RawMessage, error) {
			return raw, nil
		}); err != nil {
			t.Fatal(err)
		}

		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil, WithReleasedCatalog(realSource))

		path := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=web"
		got := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil), http.StatusOK)
		wantReleased := uiplacementscatalog.ReleasedForHost(assistantwire.UIPlacementHostWeb)
		if len(got.Resolved) != len(wantReleased) {
			t.Fatalf("bucket count = %d, want %d", len(got.Resolved), len(wantReleased))
		}
		for i, wantBucket := range wantReleased {
			gotBucket := got.Resolved[i]
			if !reflect.DeepEqual(gotBucket.Entries, wantBucket.Entries) {
				t.Fatalf("bucket %s/%s (mount=%q) entries changed by style/limit-only override:\ngot:  %+v\nwant: %+v",
					wantBucket.Scope, wantBucket.RegionID, wantBucket.Mount, gotBucket.Entries, wantBucket.Entries)
			}
			if wantBucket.Scope == "web:regular" && wantBucket.RegionID == ConversationHeader {
				if gotBucket.Limit == nil || *gotBucket.Limit != 2 {
					t.Fatalf("expected overridden limit=2 on web:regular header, got %+v", gotBucket.Limit)
				}
			}
			if wantBucket.Scope == "web:regular" && wantBucket.RegionID == "core/navigation.sidebar-conversations" {
				if gotBucket.Limit == nil || *gotBucket.Limit != 2 || gotBucket.Indent == nil || gotBucket.Indent.Anchor != assistantwire.UIPlacementIndentAnchorDot {
					t.Fatalf("expected overridden limit+indent on sidebar-conversations, got limit=%v indent=%+v", gotBucket.Limit, gotBucket.Indent)
				}
			}
		}
	})

	t.Run("dormant_unbound_old_choices_do_not_change_real_catalog_resolved_results", func(t *testing.T) {
		store := &platformtest.MemStore{}
		owner := assistantwire.UIPlacementOwnerRef{
			Kind:      assistantwire.UIPlacementOwnerKindHubPublic,
			HubScope:  "home-hub",
			ManagerID: "carrier",
		}
		raw, err := json.Marshal(assistantwire.UIPlacementLayout{
			Owner:    owner,
			Revision: "r-dormant",
			// Adopt tasks only for ios so web has no valid binding; add unbound overrides for web controls.
			Baseline: []assistantwire.UIPlacementBucket{{
				Scope:    "global",
				RegionID: ConversationHeader,
				Entries: []assistantwire.UIPlacementEntry{{
					ID:         ConversationTasks,
					Binding:    &assistantwire.UIPlacementBinding{Group: "toolbar", Hosts: []string{"ios"}},
					Visibility: assistantwire.UIPlacementVisibilityHidden,
				}},
			}},
			Overrides: []assistantwire.UIPlacementBucket{{
				Scope:    "web:regular",
				RegionID: ConversationHeader,
				Entries: []assistantwire.UIPlacementEntry{
					{ID: ConversationTasks, Visibility: assistantwire.UIPlacementVisibilityHidden},
					{ID: conversationFiles, Visibility: assistantwire.UIPlacementVisibilityHidden},
					{ID: assistantwire.UIPlacementID("core/conversation.unknown-future"), Visibility: assistantwire.UIPlacementVisibilityPinned},
				},
				Order: []assistantwire.UIPlacementID{
					assistantwire.UIPlacementID("core/conversation.unknown-future"),
					conversationFiles,
					ConversationTasks,
				},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateSetting(context.Background(), settingKey(owner), func(json.RawMessage) (json.RawMessage, error) {
			return raw, nil
		}); err != nil {
			t.Fatal(err)
		}

		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil, WithReleasedCatalog(realSource))

		path := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=web"
		got := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil), http.StatusOK)
		wantReleased := uiplacementscatalog.ReleasedForHost(assistantwire.UIPlacementHostWeb)
		if !reflect.DeepEqual(got.Resolved, wantReleased) {
			t.Fatalf("dormant unbound choices changed web resolved result\ngot:  %+v\nwant: %+v", got.Resolved, wantReleased)
		}
	})

	t.Run("legacy_get_without_resolved_is_byte_identical_with_real_catalog_wired", func(t *testing.T) {
		storeWithout := &platformtest.MemStore{}
		storeWith := &platformtest.MemStore{}
		owner := assistantwire.UIPlacementOwnerRef{
			Kind:      assistantwire.UIPlacementOwnerKindHubPublic,
			HubScope:  "home-hub",
			ManagerID: "carrier",
		}
		seed, err := json.Marshal(assistantwire.UIPlacementLayout{
			Owner:    owner,
			Revision: "r-fixed-seed",
			Baseline: publicRecommendation().Baseline,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range []*platformtest.MemStore{storeWithout, storeWith} {
			if _, err := st.UpdateSetting(context.Background(), settingKey(owner), func(json.RawMessage) (json.RawMessage, error) {
				return seed, nil
			}); err != nil {
				t.Fatal(err)
			}
		}

		muxWithout := http.NewServeMux()
		Routes(muxBinder(muxWithout), "carrier", func() Store { return storeWithout }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil)
		muxWith := http.NewServeMux()
		Routes(muxBinder(muxWith), "carrier", func() Store { return storeWith }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil, WithReleasedCatalog(realSource))

		for _, path := range []string{
			assistantwire.UIPlacementsPath,
			assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1,
			assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&timeline=1",
		} {
			wWithout := uiPlacementRequest(muxWithout, http.MethodGet, path, "home-hub", "full", nil)
			wWith := uiPlacementRequest(muxWith, http.MethodGet, path, "home-hub", "full", nil)
			if wWithout.Code != http.StatusOK || wWith.Code != http.StatusOK {
				t.Fatalf("GET %s statuses = (%d, %d), want (200, 200)", path, wWithout.Code, wWith.Code)
			}
			if !bytes.Equal(wWithout.Body.Bytes(), wWith.Body.Bytes()) {
				t.Fatalf("GET %s response bytes changed when released catalog was wired", path)
			}
		}
	})
}

func TestResolvedRealCatalogComposerNormalization(t *testing.T) {
	realSource := uiplacementscatalog.DefaultReleasedSource()
	owner := assistantwire.UIPlacementOwnerRef{
		Kind:      assistantwire.UIPlacementOwnerKindHubPublic,
		HubScope:  "home-hub",
		ManagerID: "carrier",
	}
	const (
		actionsReg = assistantwire.UIPlacementRegionID("core/composer.actions")
		statusReg  = assistantwire.UIPlacementRegionID("core/composer.status-bar")
		srcID      = assistantwire.UIPlacementID("core/composer.status-source")
		wsID       = assistantwire.UIPlacementID("core/composer.status-workspace")
		quotaID    = assistantwire.UIPlacementID("core/composer.status-quota")
		attachID   = assistantwire.UIPlacementID("core/composer.open-attachments")
		modelID    = assistantwire.UIPlacementID("core/composer.model")
		meterID    = assistantwire.UIPlacementID("core/composer.context-meter")
	)
	statusSet := map[assistantwire.UIPlacementID]bool{srcID: true, wsID: true, quotaID: true}

	getState := func(t *testing.T, raw json.RawMessage, composerSlots bool) assistantwire.UIPlacementState {
		t.Helper()
		store := &platformtest.MemStore{}
		if len(raw) != 0 {
			if _, err := store.UpdateSetting(context.Background(), settingKey(owner), func(json.RawMessage) (json.RawMessage, error) {
				return raw, nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil, WithReleasedCatalog(realSource))
		path := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=web"
		if composerSlots {
			path += "&composer_slots=1"
		}
		return response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil), http.StatusOK)
	}

	findResolved := func(buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID) *assistantwire.UIPlacementResolvedBucket {
		for i := range buckets {
			if buckets[i].Scope == scope && buckets[i].RegionID == region && buckets[i].Mount == "" {
				return &buckets[i]
			}
		}
		return nil
	}

	findEntry := func(t *testing.T, bucket *assistantwire.UIPlacementResolvedBucket, id assistantwire.UIPlacementID) assistantwire.UIPlacementResolvedEntry {
		t.Helper()
		for _, e := range bucket.Entries {
			if e.ID == id {
				return e
			}
		}
		t.Fatalf("entry %q missing from %s/%s: %+v", id, bucket.Scope, bucket.RegionID, bucket.Entries)
		return assistantwire.UIPlacementResolvedEntry{}
	}

	activeIDs := func(bucket *assistantwire.UIPlacementResolvedBucket) []assistantwire.UIPlacementID {
		var out []assistantwire.UIPlacementID
		for _, e := range bucket.Entries {
			if e.Source != assistantwire.UIPlacementResolvedSourceReleased {
				out = append(out, e.ID)
			}
		}
		return out
	}

	effectiveWebIDs := func(buckets []assistantwire.UIPlacementBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID) []assistantwire.UIPlacementID {
		var out []assistantwire.UIPlacementID
		for _, b := range buckets {
			if b.Scope != scope || b.RegionID != region {
				continue
			}
			for _, e := range b.Entries {
				if e.Binding != nil && slices.Contains(e.Binding.Hosts, "web") {
					out = append(out, e.ID)
				}
			}
		}
		return out
	}

	t.Run("unadopted_zero_edit_both_scopes_and_composer_slots", func(t *testing.T) {
		seed, err := json.Marshal(assistantwire.UIPlacementLayout{
			Owner: owner, Revision: "r-empty", Baseline: []assistantwire.UIPlacementBucket{}, Overrides: []assistantwire.UIPlacementBucket{},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, composerSlots := range []bool{true, false} {
			state := getState(t, seed, composerSlots)
			for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
				act := findResolved(state.Resolved, scope, actionsReg)
				st := findResolved(state.Resolved, scope, statusReg)
				if act == nil || st == nil {
					t.Fatalf("composerSlots=%v scope=%s: actions=%v status=%v, want both separate", composerSlots, scope, act != nil, st != nil)
				}
				for _, e := range act.Entries {
					if statusSet[e.ID] {
						t.Fatalf("composerSlots=%v scope=%s: status %q leaked into actions", composerSlots, scope, e.ID)
					}
				}
				if composerSlots {
					if got := findEntry(t, act, attachID).Slot; got != "in-composer-left" {
						t.Fatalf("scope=%s open-attachments slot=%q, want in-composer-left", scope, got)
					}
				} else {
					if got := findEntry(t, act, attachID).Slot; got != "in-composer" {
						t.Fatalf("scope=%s open-attachments legacy slot=%q, want in-composer", scope, got)
					}
				}
			}
			if composerSlots {
				want := uiplacementscatalog.ReleasedForHost(assistantwire.UIPlacementHostWeb)
				if !reflect.DeepEqual(state.Resolved, want) {
					t.Fatalf("zero-edit composer_slots=1 diverged from ReleasedForHost")
				}
			}
		}
	})

	t.Run("full_adoption_and_quota_hide_reorder_repro", func(t *testing.T) {
		raw := json.RawMessage(`{
			"owner":{"kind":"hub_public","hub_scope":"home-hub","manager_id":"carrier"},"revision":"r-full",
			"baseline":[
				{"scope":"global","region_id":"core/composer.actions","entries":[
					{"id":"core/composer.open-attachments","binding":{"hosts":["web"]},"visibility":"pinned"},
					{"id":"core/composer.model","binding":{"hosts":["web"]},"visibility":"pinned"},
					{"id":"core/composer.context-meter","binding":{"hosts":["web"]},"visibility":"pinned"}]},
				{"scope":"global","region_id":"core/composer.status-bar","entries":[
					{"id":"core/composer.status-source","binding":{"hosts":["web"]},"visibility":"pinned"},
					{"id":"core/composer.status-workspace","binding":{"hosts":["web"]},"visibility":"pinned"},
					{"id":"core/composer.status-quota","binding":{"hosts":["web"]},"visibility":"pinned"}]}],
			"overrides":[
				{"scope":"web:regular","region_id":"core/composer.actions","limit":4},
				{"scope":"web:regular","region_id":"core/composer.status-bar","limit":2,
				 "entries":[{"id":"core/composer.status-quota","visibility":"hidden"}],
				 "order":["core/composer.status-quota","core/composer.status-source","core/composer.status-workspace"]}]}`)
		for _, composerSlots := range []bool{true, false} {
			state := getState(t, raw, composerSlots)
			for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
				if st := findResolved(state.Resolved, scope, statusReg); st != nil {
					t.Fatalf("composerSlots=%v scope=%s: status-bar must be omitted when merged, got %+v", composerSlots, scope, st)
				}
				act := findResolved(state.Resolved, scope, actionsReg)
				if act == nil {
					t.Fatalf("composerSlots=%v scope=%s: missing merged composer.actions", composerSlots, scope)
				}
				if got, want := activeIDs(act), effectiveWebIDs(state.Effective, scope, actionsReg); !slices.Equal(got, want) {
					t.Fatalf("composerSlots=%v scope=%s: active order=%v, want effective=%v", composerSlots, scope, got, want)
				}
			}
			reg := findResolved(state.Resolved, "web:regular", actionsReg)
			if reg.Limit == nil || *reg.Limit != 4 {
				t.Fatalf("web:regular limit = %v, want 4 from composer.actions", reg.Limit)
			}
			if reg.Entries[0].ID != quotaID || reg.Entries[0].Visibility != assistantwire.UIPlacementVisibilityHidden || reg.Entries[0].Source != assistantwire.UIPlacementResolvedSourceOverride {
				t.Fatalf("web:regular first entry = %+v, want quota/hidden/override", reg.Entries[0])
			}
			if reg.Entries[1].ID != srcID || reg.Entries[1].Source != assistantwire.UIPlacementResolvedSourceAdopted {
				t.Fatalf("web:regular second entry = %+v, want source/adopted", reg.Entries[1])
			}
			if reg.Entries[2].ID != wsID || reg.Entries[2].Source != assistantwire.UIPlacementResolvedSourceAdopted {
				t.Fatalf("web:regular third entry = %+v, want workspace/adopted", reg.Entries[2])
			}
			cmp := findResolved(state.Resolved, "web:compact", actionsReg)
			if cmp.Entries[0].ID != srcID || cmp.Entries[1].ID != wsID || cmp.Entries[2].ID != quotaID || cmp.Entries[2].Visibility != assistantwire.UIPlacementVisibilityPinned {
				t.Fatalf("web:compact leading entries = %+v, want [source, workspace, quota(pinned)]", cmp.Entries[:3])
			}
		}
	})

	t.Run("single_status_entry_adopted_keeps_unadopted_status_released", func(t *testing.T) {
		raw := json.RawMessage(`{
			"owner":{"kind":"hub_public","hub_scope":"home-hub","manager_id":"carrier"},"revision":"r-single",
			"baseline":[
				{"scope":"global","region_id":"core/composer.status-bar","entries":[
					{"id":"core/composer.status-source","binding":{"hosts":["web"]},"visibility":"hidden"}]}],
			"overrides":[]}`)
		for _, composerSlots := range []bool{true, false} {
			state := getState(t, raw, composerSlots)
			for _, scope := range []assistantwire.UIPlacementScope{"web:regular", "web:compact"} {
				if st := findResolved(state.Resolved, scope, statusReg); st != nil {
					t.Fatalf("composerSlots=%v scope=%s: status-bar must be omitted when merged", composerSlots, scope)
				}
				act := findResolved(state.Resolved, scope, actionsReg)
				if act == nil {
					t.Fatalf("composerSlots=%v scope=%s: missing merged composer.actions", composerSlots, scope)
				}
				if len(act.Entries) != 14 {
					t.Fatalf("composerSlots=%v scope=%s: got %d entries, want 14 (3 status + 11 actions)", composerSlots, scope, len(act.Entries))
				}
				if e := act.Entries[0]; e.ID != srcID || e.Visibility != assistantwire.UIPlacementVisibilityHidden || e.Source != assistantwire.UIPlacementResolvedSourceAdopted {
					t.Fatalf("scope=%s entries[0] = %+v, want status-source/hidden/adopted", scope, e)
				}
				if e := act.Entries[1]; e.ID != wsID || e.Visibility != assistantwire.UIPlacementVisibilityPinned || e.Source != assistantwire.UIPlacementResolvedSourceReleased {
					t.Fatalf("scope=%s entries[1] = %+v, want status-workspace/pinned/released", scope, e)
				}
				if e := act.Entries[2]; e.ID != quotaID || e.Visibility != assistantwire.UIPlacementVisibilityPinned || e.Source != assistantwire.UIPlacementResolvedSourceReleased {
					t.Fatalf("scope=%s entries[2] = %+v, want status-quota/pinned/released", scope, e)
				}
				if e := act.Entries[3]; e.ID != attachID || e.Source != assistantwire.UIPlacementResolvedSourceReleased {
					t.Fatalf("scope=%s entries[3] = %+v, want open-attachments/released", scope, e)
				}
			}
		}
	})

	t.Run("interleaved_status_positions_with_composer_slots_on_and_off", func(t *testing.T) {
		raw := json.RawMessage(`{
			"owner":{"kind":"hub_public","hub_scope":"home-hub","manager_id":"carrier"},"revision":"r-interleave",
			"baseline":[
				{"scope":"global","region_id":"core/composer.actions","entries":[{"id":"core/composer.context-meter","binding":{"hosts":["web"]},"visibility":"pinned"}]},
				{"scope":"global","region_id":"core/composer.status-bar","entries":[
					{"id":"core/composer.status-source","binding":{"hosts":["web"]},"visibility":"pinned"},
					{"id":"core/composer.status-workspace","binding":{"hosts":["web"]},"visibility":"pinned"},
					{"id":"core/composer.status-quota","binding":{"hosts":["web"]},"visibility":"pinned"}]}],
			"overrides":[
				{"scope":"web:regular","region_id":"core/composer.actions","composer_status_positions":[0,2,3],"order":["core/composer.context-meter"]},
				{"scope":"web:regular","region_id":"core/composer.status-bar",
				 "entries":[{"id":"core/composer.status-source","slot":"in-composer","variant":"icon","visibility":"hidden"}],
				 "order":["core/composer.status-source","core/composer.status-quota","core/composer.status-workspace"]}]}`)
		for _, composerSlots := range []bool{true, false} {
			state := getState(t, raw, composerSlots)
			if st := findResolved(state.Resolved, "web:regular", statusReg); st != nil {
				t.Fatalf("composerSlots=%v: web:regular status-bar must be omitted", composerSlots)
			}
			reg := findResolved(state.Resolved, "web:regular", actionsReg)
			wantActive := []assistantwire.UIPlacementID{srcID, meterID, quotaID, wsID}
			if got := activeIDs(reg); !slices.Equal(got, wantActive) {
				t.Fatalf("composerSlots=%v web:regular active order = %v, want %v", composerSlots, got, wantActive)
			}
			if got := effectiveWebIDs(state.Effective, "web:regular", actionsReg); !slices.Equal(got, wantActive) {
				t.Fatalf("composerSlots=%v web:regular effective order = %v, want %v", composerSlots, got, wantActive)
			}
			src := findEntry(t, reg, srcID)
			wantSlot := assistantwire.UIPlacementSlotID("in-composer-right")
			if !composerSlots {
				wantSlot = "in-composer"
			}
			if src.Visibility != assistantwire.UIPlacementVisibilityHidden || src.Slot != wantSlot || src.Variant != "icon" || src.Source != assistantwire.UIPlacementResolvedSourceOverride {
				t.Fatalf("composerSlots=%v status-source = %+v, want hidden/%s/icon/override", composerSlots, src, wantSlot)
			}
			cmp := findResolved(state.Resolved, "web:compact", actionsReg)
			wantCompact := []assistantwire.UIPlacementID{srcID, wsID, quotaID, meterID}
			if got := activeIDs(cmp); !slices.Equal(got, wantCompact) {
				t.Fatalf("composerSlots=%v web:compact active order = %v, want %v", composerSlots, got, wantCompact)
			}
		}
	})

	t.Run("global_actions_then_web_regular_status_adoption_only_merges_regular", func(t *testing.T) {
		raw := json.RawMessage(`{
			"owner":{"kind":"hub_public","hub_scope":"home-hub","manager_id":"carrier"},"revision":"r-narrow-status",
			"baseline":[
				{"scope":"global","region_id":"core/composer.actions","entries":[
					{"id":"core/composer.open-attachments","binding":{"hosts":["web"]},"visibility":"pinned"},
					{"id":"core/composer.model","binding":{"hosts":["web"]},"visibility":"pinned"}]},
				{"scope":"web:regular","region_id":"core/composer.status-bar","entries":[
					{"id":"core/composer.status-source","binding":{"hosts":["web"]},"visibility":"pinned"}]}],
			"overrides":[]}`)
		for _, composerSlots := range []bool{true, false} {
			state := getState(t, raw, composerSlots)
			// web:regular has an active status entry -> merged, arranged status-before-actions, unadopted entries stay in place.
			if st := findResolved(state.Resolved, "web:regular", statusReg); st != nil {
				t.Fatalf("composerSlots=%v web:regular: status-bar must be omitted", composerSlots)
			}
			reg := findResolved(state.Resolved, "web:regular", actionsReg)
			wantRegActive := []assistantwire.UIPlacementID{srcID, attachID, modelID}
			if got := activeIDs(reg); !slices.Equal(got, wantRegActive) {
				t.Fatalf("composerSlots=%v web:regular active order = %v, want %v", composerSlots, got, wantRegActive)
			}
			if got := effectiveWebIDs(state.Effective, "web:regular", actionsReg); !slices.Equal(got, wantRegActive) {
				t.Fatalf("composerSlots=%v web:regular effective order = %v, want %v", composerSlots, got, wantRegActive)
			}
			// Verify unadopted workspace & quota stay between status-source (index 0) and open-attachments (index 3).
			if reg.Entries[0].ID != srcID || reg.Entries[1].ID != wsID || reg.Entries[2].ID != quotaID || reg.Entries[3].ID != attachID || reg.Entries[4].ID != modelID {
				t.Fatalf("composerSlots=%v web:regular leading entries displaced unadopted controls: %+v", composerSlots, reg.Entries[:5])
			}
			// web:compact has NO active status entry -> separate regions, no status ID in actions.
			cmpAct := findResolved(state.Resolved, "web:compact", actionsReg)
			cmpSt := findResolved(state.Resolved, "web:compact", statusReg)
			if cmpAct == nil || cmpSt == nil {
				t.Fatalf("composerSlots=%v web:compact: actions=%v status=%v, want both separate", composerSlots, cmpAct != nil, cmpSt != nil)
			}
			for _, e := range cmpAct.Entries {
				if statusSet[e.ID] {
					t.Fatalf("composerSlots=%v web:compact: status entry %q leaked into actions", composerSlots, e.ID)
				}
			}
			for _, e := range cmpSt.Entries {
				if e.Source != assistantwire.UIPlacementResolvedSourceReleased {
					t.Fatalf("composerSlots=%v web:compact status entry = %+v, want released", composerSlots, e)
				}
			}
		}
	})

	t.Run("dormant_unbound_status_choice_does_not_merge_or_appear_in_actions", func(t *testing.T) {
		raw := json.RawMessage(`{
			"owner":{"kind":"hub_public","hub_scope":"home-hub","manager_id":"carrier"},"revision":"r-dormant-status",
			"baseline":[
				{"scope":"global","region_id":"core/composer.status-bar","entries":[
					{"id":"core/composer.status-quota","binding":{"hosts":["ios"]},"visibility":"hidden"}]}],
			"overrides":[
				{"scope":"web:regular","region_id":"core/composer.status-bar",
				 "entries":[{"id":"core/composer.status-source","visibility":"hidden"}],
				 "order":["core/composer.status-quota","core/composer.status-source"]}]}`)
		state := getState(t, raw, true)
		want := uiplacementscatalog.ReleasedForHost(assistantwire.UIPlacementHostWeb)
		if !reflect.DeepEqual(state.Resolved, want) {
			t.Fatalf("dormant status choice changed resolved output\ngot:  %+v\nwant: %+v", state.Resolved, want)
		}
	})
}

func TestResolvedNoDuplicateEntriesPerScopeMountAllHosts(t *testing.T) {
	realSource := uiplacementscatalog.DefaultReleasedSource()
	owner := assistantwire.UIPlacementOwnerRef{
		Kind:      assistantwire.UIPlacementOwnerKindHubPublic,
		HubScope:  "home-hub",
		ManagerID: "carrier",
	}
	hosts := []assistantwire.UIPlacementHost{
		assistantwire.UIPlacementHostWeb,
		assistantwire.UIPlacementHostIos,
		assistantwire.UIPlacementHostMacos,
		assistantwire.UIPlacementHostAndroid,
		assistantwire.UIPlacementHostHarmony,
	}

	fullAdoptedSeed, err := json.Marshal(assistantwire.UIPlacementLayout{
		Owner:    owner,
		Revision: "r-all-adopted",
		Baseline: publicRecommendation().Baseline,
		Overrides: []assistantwire.UIPlacementBucket{{
			Scope:    "web:regular",
			RegionID: "core/composer.status-bar",
			Entries:  []assistantwire.UIPlacementEntry{{ID: "core/composer.status-quota", Visibility: assistantwire.UIPlacementVisibilityHidden}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	assertUnique := func(t *testing.T, host assistantwire.UIPlacementHost, label string, buckets []assistantwire.UIPlacementResolvedBucket) {
		t.Helper()
		type scopeMount struct {
			scope assistantwire.UIPlacementScope
			mount assistantwire.UIPlacementMountID
		}
		seenInScopeMount := map[scopeMount]map[assistantwire.UIPlacementID]assistantwire.UIPlacementRegionID{}
		seenMountsInScope := map[assistantwire.UIPlacementScope]map[assistantwire.UIPlacementID][]assistantwire.UIPlacementMountID{}
		for _, b := range buckets {
			key := scopeMount{scope: b.Scope, mount: b.Mount}
			if seenInScopeMount[key] == nil {
				seenInScopeMount[key] = map[assistantwire.UIPlacementID]assistantwire.UIPlacementRegionID{}
			}
			if seenMountsInScope[b.Scope] == nil {
				seenMountsInScope[b.Scope] = map[assistantwire.UIPlacementID][]assistantwire.UIPlacementMountID{}
			}
			for _, e := range b.Entries {
				if prev, dup := seenInScopeMount[key][e.ID]; dup {
					t.Fatalf("host=%s (%s) scope=%s mount=%q: duplicate entry %q in %s and %s", host, label, b.Scope, b.Mount, e.ID, prev, b.RegionID)
				}
				seenInScopeMount[key][e.ID] = b.RegionID
				seenMountsInScope[b.Scope][e.ID] = append(seenMountsInScope[b.Scope][e.ID], b.Mount)
				// Only core/message.more legitimately repeats entry IDs across mounts (desktop, context, side).
				if len(seenMountsInScope[b.Scope][e.ID]) > 1 && b.RegionID != "core/message.more" {
					t.Fatalf("host=%s (%s) scope=%s: unexpected cross-mount repetition of %q in %s (%v)", host, label, b.Scope, e.ID, b.RegionID, seenMountsInScope[b.Scope][e.ID])
				}
			}
		}
	}

	for _, scenario := range []struct {
		name string
		seed json.RawMessage
	}{
		{name: "zero_edit", seed: nil},
		{name: "full_adopted", seed: fullAdoptedSeed},
	} {
		store := &platformtest.MemStore{}
		if len(scenario.seed) != 0 {
			if _, err := store.UpdateSetting(context.Background(), settingKey(owner), func(json.RawMessage) (json.RawMessage, error) {
				return scenario.seed, nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, UpgradeBaseline, WithReleasedCatalog(realSource))
		for _, host := range hosts {
			path := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=" + string(host)
			state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil), http.StatusOK)
			assertUnique(t, host, scenario.name, state.Resolved)
		}
	}
}

func TestResolvedAndroidBotsDefault(t *testing.T) {
	realSource := uiplacementscatalog.DefaultReleasedSource()
	owner := assistantwire.UIPlacementOwnerRef{
		Kind:      assistantwire.UIPlacementOwnerKindHubPublic,
		HubScope:  "home-hub",
		ManagerID: "carrier",
	}
	path := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=android"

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
		t.Fatalf("core/agents.directory-bots missing from %s resolved buckets", scope)
		return assistantwire.UIPlacementResolvedEntry{}
	}

	t.Run("bots_listed_and_no_user_choice_pins_with_released_source", func(t *testing.T) {
		store := &platformtest.MemStore{}
		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, UpgradeBaseline, WithBots(func() bool { return true }), WithReleasedCatalog(realSource))
		state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil), http.StatusOK)
		for _, scope := range []assistantwire.UIPlacementScope{"android:compact", "android:regular"} {
			got := findBots(t, state.Resolved, scope)
			if got.Visibility != assistantwire.UIPlacementVisibilityPinned || got.Source != assistantwire.UIPlacementResolvedSourceReleased {
				t.Fatalf("scope=%s directory-bots = %+v, want pinned/released", scope, got)
			}
		}
	})

	t.Run("bots_listed_but_user_explicitly_hid_keeps_hidden_override", func(t *testing.T) {
		store := &platformtest.MemStore{}
		raw, err := json.Marshal(assistantwire.UIPlacementLayout{
			Owner:    owner,
			Revision: "r-hide-bots",
			Baseline: []assistantwire.UIPlacementBucket{{
				Scope:    "global",
				RegionID: agentsDirectory,
				Entries: []assistantwire.UIPlacementEntry{{
					ID:         agentsBots,
					Binding:    &assistantwire.UIPlacementBinding{Hosts: []string{"android"}},
					Visibility: assistantwire.UIPlacementVisibilityHidden,
				}},
			}},
			Overrides: []assistantwire.UIPlacementBucket{{
				Scope:    "android:compact",
				RegionID: agentsDirectory,
				Entries:  []assistantwire.UIPlacementEntry{{ID: agentsBots, Visibility: assistantwire.UIPlacementVisibilityHidden}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateSetting(context.Background(), settingKey(owner), func(json.RawMessage) (json.RawMessage, error) {
			return raw, nil
		}); err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, UpgradeBaseline, WithBots(func() bool { return true }), WithReleasedCatalog(realSource))
		state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil), http.StatusOK)
		compact := findBots(t, state.Resolved, "android:compact")
		if compact.Visibility != assistantwire.UIPlacementVisibilityHidden || compact.Source != assistantwire.UIPlacementResolvedSourceOverride {
			t.Fatalf("android:compact directory-bots = %+v, want hidden/override", compact)
		}
		// android:regular had no override -> stays pinned with adopted source.
		regular := findBots(t, state.Resolved, "android:regular")
		if regular.Visibility != assistantwire.UIPlacementVisibilityPinned || regular.Source != assistantwire.UIPlacementResolvedSourceAdopted {
			t.Fatalf("android:regular directory-bots = %+v, want pinned/adopted", regular)
		}
	})

	t.Run("no_bots_keeps_released_hidden_unchanged", func(t *testing.T) {
		store := &platformtest.MemStore{}
		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, UpgradeBaseline, WithBots(func() bool { return false }), WithReleasedCatalog(realSource))
		state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil), http.StatusOK)
		want := uiplacementscatalog.ReleasedForHost(assistantwire.UIPlacementHostAndroid)
		if !reflect.DeepEqual(state.Resolved, want) {
			t.Fatalf("no-bots resolved=android diverged from ReleasedForHost")
		}
		for _, scope := range []assistantwire.UIPlacementScope{"android:compact", "android:regular"} {
			got := findBots(t, state.Resolved, scope)
			if got.Visibility != assistantwire.UIPlacementVisibilityHidden || got.Source != assistantwire.UIPlacementResolvedSourceReleased {
				t.Fatalf("scope=%s directory-bots = %+v, want hidden/released", scope, got)
			}
		}
	})
}

func TestResolvedRealCatalogOrderGroups(t *testing.T) {
	realSource := uiplacementscatalog.DefaultReleasedSource()
	owner := assistantwire.UIPlacementOwnerRef{
		Kind:      assistantwire.UIPlacementOwnerKindHubPublic,
		HubScope:  "home-hub",
		ManagerID: "carrier",
	}

	getHostState := func(t *testing.T, layout assistantwire.UIPlacementLayout, host assistantwire.UIPlacementHost) assistantwire.UIPlacementState {
		t.Helper()
		if layout.Baseline == nil {
			layout.Baseline = []assistantwire.UIPlacementBucket{}
		}
		if layout.Overrides == nil {
			layout.Overrides = []assistantwire.UIPlacementBucket{}
		}
		raw, err := json.Marshal(layout)
		if err != nil {
			t.Fatal(err)
		}
		store := &platformtest.MemStore{}
		if _, err := store.UpdateSetting(context.Background(), settingKey(owner), func(json.RawMessage) (json.RawMessage, error) {
			return raw, nil
		}); err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil, WithReleasedCatalog(realSource))
		path := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=" + string(host)
		return response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, "home-hub", "full", nil), http.StatusOK)
	}

	findBucket := func(t *testing.T, buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID) assistantwire.UIPlacementResolvedBucket {
		t.Helper()
		for _, b := range buckets {
			if b.Scope == scope && b.RegionID == region && b.Mount == "" {
				return b
			}
		}
		t.Fatalf("missing resolved bucket %s/%s", scope, region)
		return assistantwire.UIPlacementResolvedBucket{}
	}

	entryIDs := func(bucket assistantwire.UIPlacementResolvedBucket) []assistantwire.UIPlacementID {
		out := make([]assistantwire.UIPlacementID, 0, len(bucket.Entries))
		for _, e := range bucket.Entries {
			out = append(out, e.ID)
		}
		return out
	}

	t.Run("sidebar_conversations_sparse_cross_scope_p2", func(t *testing.T) {
		region := assistantwire.UIPlacementRegionID("core/navigation.sidebar-conversations")
		state := getHostState(t, assistantwire.UIPlacementLayout{
			Owner:    owner,
			Revision: "r-sidebar-p2",
			Baseline: []assistantwire.UIPlacementBucket{
				{
					Scope:    "global",
					RegionID: region,
					Entries: []assistantwire.UIPlacementEntry{
						{
							ID:         "core/navigation.conversation-pinned-section",
							Binding:    &assistantwire.UIPlacementBinding{Hosts: []string{"web"}},
							Visibility: assistantwire.UIPlacementVisibilityPinned,
						},
					},
				},
				{
					Scope:    "web:regular",
					RegionID: region,
					Entries: []assistantwire.UIPlacementEntry{
						{
							ID:         "core/navigation.conversation-display",
							Binding:    &assistantwire.UIPlacementBinding{Hosts: []string{"web"}},
							Visibility: assistantwire.UIPlacementVisibilityPinned,
						},
					},
				},
			},
		}, assistantwire.UIPlacementHostWeb)

		got := findBucket(t, state.Resolved, "web:regular", region)
		wantReleased := findBucket(t, uiplacementscatalog.ReleasedForHost(assistantwire.UIPlacementHostWeb), "web:regular", region)
		if !slices.Equal(entryIDs(got), entryIDs(wantReleased)) {
			t.Fatalf("web:regular sidebar-conversations order = %v, want released order %v", entryIDs(got), entryIDs(wantReleased))
		}
		if got.Entries[0].ID != "core/navigation.conversation-display" || got.Entries[0].Source != assistantwire.UIPlacementResolvedSourceAdopted {
			t.Fatalf("entries[0] = %+v, want conversation-display/adopted before unadopted conversation-create", got.Entries[0])
		}
		if got.Entries[1].ID != "core/navigation.conversation-create" || got.Entries[1].Source != assistantwire.UIPlacementResolvedSourceReleased {
			t.Fatalf("entries[1] = %+v, want conversation-create/released", got.Entries[1])
		}
		if got.Entries[5].ID != "core/navigation.conversation-pinned-section" || got.Entries[5].Source != assistantwire.UIPlacementResolvedSourceAdopted {
			t.Fatalf("entries[5] = %+v, want conversation-pinned-section/adopted", got.Entries[5])
		}
	})

	t.Run("sidebar_hover_card_details_group_isolated_from_preview_and_chips", func(t *testing.T) {
		region := assistantwire.UIPlacementRegionID("core/navigation.sidebar-hover-card")
		state := getHostState(t, assistantwire.UIPlacementLayout{
			Owner:    owner,
			Revision: "r-hover-card",
			Baseline: []assistantwire.UIPlacementBucket{
				{
					Scope:    "global",
					RegionID: region,
					Entries: []assistantwire.UIPlacementEntry{
						{
							ID:         "core/navigation.hover-todo",
							Binding:    &assistantwire.UIPlacementBinding{Hosts: []string{"web"}},
							Visibility: assistantwire.UIPlacementVisibilityPinned,
						},
					},
				},
				{
					Scope:    "web:regular",
					RegionID: region,
					Entries: []assistantwire.UIPlacementEntry{
						{
							ID:         "core/navigation.hover-preview",
							Binding:    &assistantwire.UIPlacementBinding{Hosts: []string{"web"}},
							Visibility: assistantwire.UIPlacementVisibilityPinned,
						},
					},
				},
			},
			Overrides: []assistantwire.UIPlacementBucket{
				{
					Scope:    "web:regular",
					RegionID: region,
					Order:    []assistantwire.UIPlacementID{"core/navigation.hover-todo", "core/navigation.hover-preview"},
				},
			},
		}, assistantwire.UIPlacementHostWeb)

		got := findBucket(t, state.Resolved, "web:regular", region)
		wantReleased := findBucket(t, uiplacementscatalog.ReleasedForHost(assistantwire.UIPlacementHostWeb), "web:regular", region)
		if !slices.Equal(entryIDs(got), entryIDs(wantReleased)) {
			t.Fatalf("web:regular sidebar-hover-card order = %v, want released order %v", entryIDs(got), entryIDs(wantReleased))
		}
		if got.Entries[0].ID != "core/navigation.hover-preview" || got.Entries[0].Source != assistantwire.UIPlacementResolvedSourceAdopted {
			t.Fatalf("entries[0] = %+v, want hover-preview/adopted fixed at slot 0", got.Entries[0])
		}
		if got.Entries[7].ID != "core/navigation.hover-todo" || got.Entries[7].Source != assistantwire.UIPlacementResolvedSourceAdopted {
			t.Fatalf("entries[7] = %+v, want hover-todo/adopted at slot 7", got.Entries[7])
		}
	})

	t.Run("message_process_blocks_background_activity_fixed_across_hosts", func(t *testing.T) {
		region := uiplacementscatalog.MessageProcessBlocks
		layout := assistantwire.UIPlacementLayout{
			Owner:    owner,
			Revision: "r-process-blocks",
			Baseline: []assistantwire.UIPlacementBucket{
				{
					Scope:    "global",
					RegionID: region,
					Entries: []assistantwire.UIPlacementEntry{
						{
							ID:         "core/message.work-steps",
							Binding:    &assistantwire.UIPlacementBinding{Hosts: []string{"web", "ios"}},
							Visibility: assistantwire.UIPlacementVisibilityPinned,
						},
						{
							ID:         "core/message.answer-body",
							Binding:    &assistantwire.UIPlacementBinding{Hosts: []string{"web", "ios", "macos"}},
							Visibility: assistantwire.UIPlacementVisibilityPinned,
						},
					},
				},
				{
					Scope:    "regular",
					RegionID: region,
					Entries: []assistantwire.UIPlacementEntry{
						{
							ID:         uiplacementscatalog.MessageBackgroundActivity,
							Binding:    &assistantwire.UIPlacementBinding{Hosts: []string{"web", "ios", "macos"}},
							Visibility: assistantwire.UIPlacementVisibilityHidden,
						},
					},
				},
			},
		}

		for _, tc := range []struct {
			host  assistantwire.UIPlacementHost
			scope assistantwire.UIPlacementScope
		}{
			{assistantwire.UIPlacementHostWeb, "web:regular"},
			{assistantwire.UIPlacementHostIos, "ios:regular"},
			{assistantwire.UIPlacementHostMacos, "macos:regular"},
		} {
			state := getHostState(t, layout, tc.host)
			got := findBucket(t, state.Resolved, tc.scope, region)
			wantReleased := findBucket(t, uiplacementscatalog.ReleasedForHost(tc.host), tc.scope, region)
			if !slices.Equal(entryIDs(got), entryIDs(wantReleased)) {
				t.Fatalf("%s message.process-blocks order = %v, want released order %v", tc.scope, entryIDs(got), entryIDs(wantReleased))
			}
			if got.Entries[0].ID != uiplacementscatalog.MessageBackgroundActivity || got.Entries[0].Source != assistantwire.UIPlacementResolvedSourceAdopted {
				t.Fatalf("%s entries[0] = %+v, want background-activity/adopted fixed at slot 0", tc.scope, got.Entries[0])
			}
		}
	})
}

func BenchmarkResolvedWebHTTP(b *testing.B) {
	store := &platformtest.MemStore{}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil, WithReleasedCatalog(uiplacementscatalog.DefaultReleasedSource()))

	resolvedPath := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=web"
	legacyPath := assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"

	// Warm up store row and process-once PublicCatalog().
	warm := uiPlacementRequest(mux, http.MethodGet, resolvedPath, "home-hub", "full", nil)
	if warm.Code != http.StatusOK {
		b.Fatalf("warmup status = %d", warm.Code)
	}
	rawBytes := warm.Body.Bytes()
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	if _, err := gz.Write(rawBytes); err != nil {
		b.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		b.Fatal(err)
	}
	var state assistantwire.UIPlacementState
	if err := json.Unmarshal(rawBytes, &state); err != nil {
		b.Fatal(err)
	}
	resolvedOnly, err := json.Marshal(state.Resolved)
	if err != nil {
		b.Fatal(err)
	}
	var gzResolved bytes.Buffer
	gzR := gzip.NewWriter(&gzResolved)
	if _, err := gzR.Write(resolvedOnly); err != nil {
		b.Fatal(err)
	}
	if err := gzR.Close(); err != nil {
		b.Fatal(err)
	}
	b.Logf("resolved=web full response: raw=%d bytes, gzip=%d bytes; resolved-only: raw=%d bytes, gzip=%d bytes; buckets=%d",
		len(rawBytes), gzBuf.Len(), len(resolvedOnly), gzResolved.Len(), len(state.Resolved))

	b.Run("resolved", func(b *testing.B) {
		for b.Loop() {
			w := uiPlacementRequest(mux, http.MethodGet, resolvedPath, "home-hub", "full", nil)
			if w.Code != http.StatusOK {
				b.Fatalf("status = %d", w.Code)
			}
		}
	})
	b.Run("legacy", func(b *testing.B) {
		for b.Loop() {
			w := uiPlacementRequest(mux, http.MethodGet, legacyPath, "home-hub", "full", nil)
			if w.Code != http.StatusOK {
				b.Fatalf("status = %d", w.Code)
			}
		}
	})
}
