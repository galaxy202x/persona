package uiplacementshttp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var allLegacyTimelineClasses = []assistantwire.UIPlacementTimelineClassID{
	assistantwire.UIPlacementTimelineClassIDSupervision,
	assistantwire.UIPlacementTimelineClassIDConversationRelay,
	assistantwire.UIPlacementTimelineClassIDPatrolFollowup,
	assistantwire.UIPlacementTimelineClassIDScheduledTask,
	assistantwire.UIPlacementTimelineClassIDSettledApproval,
	assistantwire.UIPlacementTimelineClassIDExtensionInfo,
	assistantwire.UIPlacementTimelineClassIDTaskDoneNotice,
}

// nonCheckedMemStore implements only Store (NOT checkedSettingsStore) so tests exercise the non-checked routes.go
// and plan.go code paths.
type nonCheckedMemStore struct {
	inner *platformtest.MemStore
}

func (s *nonCheckedMemStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	return s.inner.Setting(ctx, key, out)
}

func (s *nonCheckedMemStore) UpdateSetting(ctx context.Context, key string, fn func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	return s.inner.UpdateSetting(ctx, key, fn)
}

func clearBackgroundOp(scope assistantwire.UIPlacementScope) assistantwire.UIPlacementOp {
	return assistantwire.UIPlacementOp{
		Op:     assistantwire.UIPlacementOpClearOverride,
		Target: &assistantwire.UIPlacementTarget{Scope: scope, RegionID: messageProcessBlocks, ID: messageBackgroundActivity},
		Leaf:   assistantwire.UIPlacementLeafVisibility,
	}
}

func adoptBackgroundOp(state assistantwire.UIPlacementState, scope assistantwire.UIPlacementScope) assistantwire.UIPlacementOp {
	return assistantwire.UIPlacementOp{
		Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
		Revision:             state.Layout.Revision,
		RecommendationDigest: state.Recommendation.Digest,
		Confirmed: []assistantwire.UIPlacementConfirmation{{
			Target: assistantwire.UIPlacementTarget{Scope: scope, RegionID: messageProcessBlocks, ID: messageBackgroundActivity},
			Leaf:   assistantwire.UIPlacementLeafVisibility,
		}},
	}
}

func assertLegacySevenGlobal(t *testing.T, state assistantwire.UIPlacementState, want map[assistantwire.UIPlacementTimelineClassID]assistantwire.UIPlacementTimelinePosition) {
	t.Helper()
	for _, cl := range allLegacyTimelineClasses {
		if got := effectiveTimelinePosition(state.EffectiveTimeline, "global", cl); got != want[cl] {
			t.Fatalf("global %s = %q, want %q", cl, got, want[cl])
		}
	}
}

func allSevenAt(pos assistantwire.UIPlacementTimelinePosition) map[assistantwire.UIPlacementTimelineClassID]assistantwire.UIPlacementTimelinePosition {
	m := make(map[assistantwire.UIPlacementTimelineClassID]assistantwire.UIPlacementTimelinePosition, len(allLegacyTimelineClasses))
	for _, cl := range allLegacyTimelineClasses {
		m[cl] = pos
	}
	return m
}

func assertMirroredFold(t *testing.T, store Store, owner assistantwire.UIPlacementOwnerRef, want bool) {
	t.Helper()
	got := readStoredMirroredFold(t, store, settingKey(owner))
	if got == nil || *got != want {
		t.Fatalf("mirrored_fold = %v, want %v", got, want)
	}
}

func assertReceiptTimelineMatchesReread(t *testing.T, receipt assistantwire.UIPlacementReceipt, reread assistantwire.UIPlacementState) {
	t.Helper()
	if !reflect.DeepEqual(receipt.Layout.Timeline, reread.Layout.Timeline) {
		t.Fatalf("receipt.Layout.Timeline != reread.Layout.Timeline:\nreceipt=%+v\nreread =%+v", receipt.Layout.Timeline, reread.Layout.Timeline)
	}
}

// TestAdoptedMixedFoldAndTimelineBatchesCheckedStore covers all sequential combinations of legacy background fold
// (set_visibility, clear_override, adopt_recommendation) and explicit timeline edits in one PATCH batch on the
// checked settings store, asserting per-class positions, main_background_folded, mirrored_fold, receipt == reread,
// narrow-scope preservation, and full protected-undo recovery.
func TestAdoptedMixedFoldAndTimelineBatchesCheckedStore(t *testing.T) {
	const path = assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"

	setup := func(t *testing.T, initFold bool) (*atomicFixture, *platformtest.MemStore, assistantwire.UIPlacementState) {
		t.Helper()
		st := &platformtest.MemStore{}
		if initFold {
			seedProfile(t, st, `{"main_background_folded":true}`)
		} else {
			seedProfile(t, st, `{"main_background_folded":false}`)
		}
		f := newMemAtomicFixture(t, st)
		first := f.getPath(t, path)
		// Take over timeline and add a narrow web:compact override that every global fold move must preserve.
		f.patchPathRec(t, path, first.Layout.Revision,
			takeOverOp(first, false),
			timelinePositionOp("web:compact", "patrol_followup", "outside"),
		)
		return f, st, f.getPath(t, path)
	}

	type mixedCase struct {
		name       string
		initFold   bool
		buildOps   func(state assistantwire.UIPlacementState) []assistantwire.UIPlacementOp
		wantGlobal map[assistantwire.UIPlacementTimelineClassID]assistantwire.UIPlacementTimelinePosition
		wantMode   assistantwire.UIPlacementTimelinePosition
		wantFold   bool
		wantNarrow assistantwire.UIPlacementTimelinePosition
		checkUndo  bool
	}

	outsideAll := allSevenAt("outside")
	insideAll := allSevenAt("inside")
	supInsideRestOutside := allSevenAt("outside")
	supInsideRestOutside["supervision"] = "inside"
	supOutsideRestInside := allSevenAt("inside")
	supOutsideRestInside["supervision"] = "outside"

	cases := []mixedCase{
		{
			name:     "timeline_then_fold",
			initFold: true,
			buildOps: func(assistantwire.UIPlacementState) []assistantwire.UIPlacementOp {
				return []assistantwire.UIPlacementOp{
					timelinePositionOp("global", "mode_change", "inside"),
					backgroundOp(pinned),
				}
			},
			wantGlobal: outsideAll,
			wantMode:   "inside",
			wantFold:   false,
			wantNarrow: "outside",
			checkUndo:  true,
		},
		{
			name:     "fold_then_timeline",
			initFold: true,
			buildOps: func(assistantwire.UIPlacementState) []assistantwire.UIPlacementOp {
				return []assistantwire.UIPlacementOp{
					backgroundOp(pinned),
					timelinePositionOp("global", "mode_change", "inside"),
				}
			},
			wantGlobal: outsideAll,
			wantMode:   "inside",
			wantFold:   false,
			wantNarrow: "outside",
			checkUndo:  true,
		},
		{
			name:     "fold_then_supervision_and_mode_change",
			initFold: true,
			buildOps: func(assistantwire.UIPlacementState) []assistantwire.UIPlacementOp {
				return []assistantwire.UIPlacementOp{
					backgroundOp(pinned),
					timelinePositionOp("global", "supervision", "inside"),
					timelinePositionOp("global", "mode_change", "inside"),
				}
			},
			wantGlobal: supInsideRestOutside,
			wantMode:   "inside",
			wantFold:   true,
			wantNarrow: "outside",
			checkUndo:  true,
		},
		{
			name:     "clear_override_then_timeline",
			initFold: false,
			buildOps: func(assistantwire.UIPlacementState) []assistantwire.UIPlacementOp {
				return []assistantwire.UIPlacementOp{
					clearBackgroundOp("global"),
					timelinePositionOp("global", "mode_change", "inside"),
				}
			},
			wantGlobal: insideAll,
			wantMode:   "inside",
			wantFold:   true,
			wantNarrow: "outside",
			checkUndo:  true,
		},
		{
			name:     "timeline_then_clear_override",
			initFold: false,
			buildOps: func(assistantwire.UIPlacementState) []assistantwire.UIPlacementOp {
				return []assistantwire.UIPlacementOp{
					timelinePositionOp("global", "mode_change", "inside"),
					clearBackgroundOp("global"),
				}
			},
			wantGlobal: insideAll,
			wantMode:   "inside",
			wantFold:   true,
			wantNarrow: "outside",
			checkUndo:  true,
		},
		{
			name:     "clear_override_then_supervision_outside",
			initFold: false,
			buildOps: func(assistantwire.UIPlacementState) []assistantwire.UIPlacementOp {
				return []assistantwire.UIPlacementOp{
					clearBackgroundOp("global"),
					timelinePositionOp("global", "supervision", "outside"),
					timelinePositionOp("global", "mode_change", "inside"),
				}
			},
			wantGlobal: supOutsideRestInside,
			wantMode:   "inside",
			wantFold:   true,
			wantNarrow: "outside",
			checkUndo:  true,
		},
		{
			name:     "adopt_recommendation_and_timeline",
			initFold: false,
			buildOps: func(s assistantwire.UIPlacementState) []assistantwire.UIPlacementOp {
				return []assistantwire.UIPlacementOp{
					timelinePositionOp("global", "mode_change", "inside"),
					adoptBackgroundOp(s, "global"),
				}
			},
			wantGlobal: insideAll,
			wantMode:   "inside",
			wantFold:   true,
			wantNarrow: "outside",
			checkUndo:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, st, before := setup(t, tc.initFold)
			ops := tc.buildOps(before)
			patch := assistantwire.UIPlacementPatch{
				Owner:      f.owner,
				Revision:   before.Layout.Revision,
				PresetID:   CompactFocusPresetID,
				Operations: ops,
			}
			// adopt_recommendation already creates protected_undo without PresetID; clear PresetID to test both paths.
			if tc.name == "adopt_recommendation_and_timeline" {
				patch.PresetID = ""
			}
			revsBefore := f.revisions(t)
			receipt := response[assistantwire.UIPlacementReceipt](t,
				uiPlacementRequest(f.mux, http.MethodPatch, path, f.owner.HubScope, "full", encode(t, patch)), http.StatusOK)
			revsAfter := f.revisions(t)
			if revsAfter[settingKey(f.owner)] != revsBefore[settingKey(f.owner)]+1 {
				t.Fatalf("layout revision did not advance by 1: before=%v after=%v", revsBefore, revsAfter)
			}

			after := f.getPath(t, path)
			assertReceiptTimelineMatchesReread(t, receipt, after)
			assertLegacySevenGlobal(t, after, tc.wantGlobal)
			if got := effectiveTimelinePosition(after.EffectiveTimeline, "global", "mode_change"); got != tc.wantMode {
				t.Fatalf("global mode_change = %q, want %q", got, tc.wantMode)
			}
			if got := effectiveTimelinePosition(after.EffectiveTimeline, "web:compact", "patrol_followup"); got != tc.wantNarrow {
				t.Fatalf("web:compact patrol_followup = %q, want %q", got, tc.wantNarrow)
			}
			if got := BackgroundFoldedFromProfileJSON(f.raw(t, backgroundActivityProfileKey)); got != tc.wantFold {
				t.Fatalf("main_background_folded = %v, want %v", got, tc.wantFold)
			}
			assertMirroredFold(t, st, f.owner, tc.wantFold)

			if tc.checkUndo {
				if receipt.ProtectedUndo == nil {
					t.Fatalf("expected protected_undo marker for %s", tc.name)
				}
				undoRec := f.patchPathRec(t, path, receipt.Layout.Revision, assistantwire.UIPlacementOp{
					Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: receipt.Layout.Revision,
				})
				undone := f.getPath(t, path)
				assertReceiptTimelineMatchesReread(t, undoRec, undone)
				if !reflect.DeepEqual(undone.Layout.Timeline, before.Layout.Timeline) {
					t.Fatalf("undo did not restore timeline:\ngot =%+v\nwant=%+v", undone.Layout.Timeline, before.Layout.Timeline)
				}
				if got := BackgroundFoldedFromProfileJSON(f.raw(t, backgroundActivityProfileKey)); got != tc.initFold {
					t.Fatalf("main_background_folded after undo = %v, want %v", got, tc.initFold)
				}
				assertMirroredFold(t, st, f.owner, tc.initFold)
			}
		})
	}
}

// TestAdoptedApplyPlanMixedFoldAndTimelineHTTP verifies that on an adopted timeline:
//  1. compact_focus with timeline=1 expands legacy fold into timeline_changes and omits background-activity from changes.
//  2. recommendation with timeline=1 can emit BOTH background-activity (when stored override differs from recommendation)
//     AND timeline_changes; selecting both executes fold first and timeline_changes second in one atomic commit,
//     with receipt == reread and full undo recovery.
func TestAdoptedApplyPlanMixedFoldAndTimelineHTTP(t *testing.T) {
	store := &platformtest.MemStore{}
	bridge := NewStoreBackgroundActivityBridge(func() Store { return store }, nil)
	mux := http.NewServeMux()
	Routes(
		muxBinder(mux),
		"carrier",
		func() Store { return store },
		func(context.Context, assistantwire.UIPlacementInvalidation) {},
		UpgradeBaseline,
		WithReleasedCatalog(uiplacementscatalog.DefaultReleasedSource()),
		WithBackgroundActivityBridge(bridge),
	)

	const timelineQuery = "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&timeline=1"
	const placementsURL = assistantwire.UIPlacementsPath + timelineQuery

	// Before takeover, adopt and expand background-activity via layout PATCH so stored overrides[global] has pinned
	// (opposite of recommendation's hidden), then take over timeline (all 7 global legacy classes start outside),
	// set mode_change=inside and narrow web:compact patrol_followup=inside.
	initState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, placementsURL, "home-hub", "full", nil), http.StatusOK)
	expanded := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, placementsURL, "home-hub", "full",
		encode(t, assistantwire.UIPlacementPatch{
			Owner:    initState.Layout.Owner,
			Revision: initState.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{
				{
					Op:                   assistantwire.UIPlacementOpAdoptRecommendation,
					Revision:             initState.Layout.Revision,
					RecommendationDigest: initState.Recommendation.Digest,
					Confirmed: []assistantwire.UIPlacementConfirmation{{
						Target: assistantwire.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: messageBackgroundActivity},
						Leaf:   assistantwire.UIPlacementLeafBinding,
					}},
				},
				backgroundOp(pinned),
			},
		})), http.StatusOK)
	preTakeover := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, placementsURL, "home-hub", "full", nil), http.StatusOK)
	if preTakeover.Layout.Revision != expanded.Layout.Revision {
		t.Fatalf("unexpected revision drift")
	}
	_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, placementsURL, "home-hub", "full",
		encode(t, assistantwire.UIPlacementPatch{
			Owner: preTakeover.Layout.Owner, Revision: preTakeover.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{
				takeOverOp(preTakeover, false),
				timelinePositionOp("global", "mode_change", "inside"),
				timelinePositionOp("web:compact", "patrol_followup", "inside"),
			},
		})), http.StatusOK)
	before := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, placementsURL, "home-hub", "full", nil), http.StatusOK)

	const bgKey = string(messageProcessBlocks) + ":" + string(messageBackgroundActivity) + ":visibility"
	const modeKey = "timeline:mode_change:position"

	// Confirm compact_focus with timeline=1 expands fold into timeline_changes and omits bgKey from changes.
	compactPlanURL := assistantwire.UIPlacementsPlanPath + "?scope=web:regular&source=preset&preset=" + string(CompactFocusPresetID) + "&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&timeline=1"
	compactPlan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, compactPlanURL, "home-hub", "full", nil), http.StatusOK)
	for _, ch := range compactPlan.Changes {
		if ch.Key == bgKey {
			t.Fatalf("adopted compact_focus with timeline=1 must not emit %s in changes", bgKey)
		}
	}
	if len(compactPlan.TimelineChanges) == 0 {
		t.Fatalf("expected adopted compact_focus with timeline=1 to emit timeline_changes")
	}

	// Recommendation with timeline=1 emits BOTH bgKey (stored pinned -> rec hidden) AND timeline_changes (mode_change inside -> outside).
	recPlanURL := assistantwire.UIPlacementsPlanPath + "?scope=web:regular&source=recommendation&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&timeline=1"
	recPlan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, recPlanURL, "home-hub", "full", nil), http.StatusOK)
	var hasBG, hasMode bool
	for _, ch := range recPlan.Changes {
		if ch.Key == bgKey {
			hasBG = true
		}
	}
	for _, tc := range recPlan.TimelineChanges {
		if tc.Key == modeKey {
			hasMode = true
		}
	}
	if !hasBG || !hasMode {
		t.Fatalf("expected recommendation plan to emit both %s (hasBG=%v) and %s (hasMode=%v)", bgKey, hasBG, modeKey, hasMode)
	}

	// Select BOTH bgKey (fold -> inside) and modeKey (mode_change -> outside) in ONE apply_plan.
	applied := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, placementsURL, "home-hub", "full",
		encode(t, assistantwire.UIPlacementPatch{
			Owner:    recPlan.Owner,
			Revision: recPlan.Revision,
			Operations: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpApplyPlan,
				Revision:   recPlan.Revision,
				PlanDigest: recPlan.PlanDigest,
				Scope:      recPlan.Scope,
				Source:     &recPlan.Source,
				Selected:   []string{bgKey, modeKey},
			}},
		})), http.StatusOK)

	after := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, placementsURL, "home-hub", "full", nil), http.StatusOK)
	assertReceiptTimelineMatchesReread(t, applied, after)
	assertLegacySevenGlobal(t, after, allSevenAt("inside"))
	if got := effectiveTimelinePosition(after.EffectiveTimeline, "web:regular", "mode_change"); got != "outside" {
		t.Fatalf("web:regular mode_change = %q, want outside (per-class timeline_change preserved)", got)
	}
	if got := effectiveTimelinePosition(after.EffectiveTimeline, "web:compact", "patrol_followup"); got != "inside" {
		t.Fatalf("web:compact patrol_followup = %q, want inside", got)
	}
	if got := readProfileFoldFromStore(t, store); !got {
		t.Fatalf("main_background_folded = %v, want true", got)
	}
	assertMirroredFold(t, store, before.Layout.Owner, true)

	// Undo restores the entire pre-plan timeline, mode_change=inside, all 7 outside, main_background_folded=false, mirrored_fold=false.
	undoRec := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, placementsURL, "home-hub", "full",
		encode(t, assistantwire.UIPlacementPatch{
			Owner:    recPlan.Owner,
			Revision: applied.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{{
				Op:       assistantwire.UIPlacementOpUndoGroupedAdoption,
				Revision: applied.Layout.Revision,
			}},
		})), http.StatusOK)
	undone := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, placementsURL, "home-hub", "full", nil), http.StatusOK)
	assertReceiptTimelineMatchesReread(t, undoRec, undone)
	if !reflect.DeepEqual(undone.Layout.Timeline, before.Layout.Timeline) {
		t.Fatalf("undo did not restore timeline:\ngot =%+v\nwant=%+v", undone.Layout.Timeline, before.Layout.Timeline)
	}
	if got := readProfileFoldFromStore(t, store); got {
		t.Fatalf("main_background_folded after undo = %v, want false", got)
	}
	assertMirroredFold(t, store, before.Layout.Owner, false)
}

// TestAdoptedMixedFoldAndTimelineNonCheckedStore exercises routes.go patch and plan.go patchApplyPlan on a Store
// that does NOT implement checkedSettingsStore.
func TestAdoptedMixedFoldAndTimelineNonCheckedStore(t *testing.T) {
	const timelinePath = assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&timeline=1"

	newNonChecked := func(t *testing.T, initFold bool, initialPublic func() []assistantwire.UIPlacementBucket) (*http.ServeMux, *nonCheckedMemStore, *atomic.Bool, assistantwire.UIPlacementState) {
		t.Helper()
		rawStore := &platformtest.MemStore{}
		st := &nonCheckedMemStore{inner: rawStore}
		folded := &atomic.Bool{}
		folded.Store(initFold)
		bridge := NewBackgroundActivityBridge(
			func(context.Context) (bool, error) { return folded.Load(), nil },
			func(_ context.Context, v bool) error { folded.Store(v); return nil },
		)
		mux := http.NewServeMux()
		Routes(
			muxBinder(mux),
			"carrier",
			func() Store { return st },
			func(context.Context, assistantwire.UIPlacementInvalidation) {},
			initialPublic,
			WithReleasedCatalog(uiplacementscatalog.DefaultReleasedSource()),
			WithBackgroundActivityBridge(bridge),
		)
		first := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, timelinePath, "non-checked-hub", "full", nil), http.StatusOK)
		_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, timelinePath, "non-checked-hub", "full",
			encode(t, assistantwire.UIPlacementPatch{
				Owner: first.Layout.Owner, Revision: first.Layout.Revision,
				Operations: []assistantwire.UIPlacementOp{
					takeOverOp(first, false),
					timelinePositionOp("web:compact", "patrol_followup", "outside"),
				},
			})), http.StatusOK)
		adopted := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, timelinePath, "non-checked-hub", "full", nil), http.StatusOK)
		return mux, st, folded, adopted
	}

	t.Run("mixed_patch_orders_and_undo", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			initFold bool
			ops      []assistantwire.UIPlacementOp
			wantSup  assistantwire.UIPlacementTimelinePosition
			wantPat  assistantwire.UIPlacementTimelinePosition
			wantMode assistantwire.UIPlacementTimelinePosition
			wantFold bool
		}{
			{
				name: "timeline_then_fold", initFold: true,
				ops:     []assistantwire.UIPlacementOp{timelinePositionOp("global", "mode_change", "inside"), backgroundOp(pinned)},
				wantSup: "outside", wantPat: "outside", wantMode: "inside", wantFold: false,
			},
			{
				name: "fold_then_timeline", initFold: true,
				ops:     []assistantwire.UIPlacementOp{backgroundOp(pinned), timelinePositionOp("global", "mode_change", "inside")},
				wantSup: "outside", wantPat: "outside", wantMode: "inside", wantFold: false,
			},
			{
				name: "fold_then_supervision_and_mode", initFold: true,
				ops:     []assistantwire.UIPlacementOp{backgroundOp(pinned), timelinePositionOp("global", "supervision", "inside"), timelinePositionOp("global", "mode_change", "inside")},
				wantSup: "inside", wantPat: "outside", wantMode: "inside", wantFold: true,
			},
			{
				name: "clear_override_and_timeline", initFold: false,
				ops:     []assistantwire.UIPlacementOp{clearBackgroundOp("global"), timelinePositionOp("global", "mode_change", "inside")},
				wantSup: "inside", wantPat: "inside", wantMode: "inside", wantFold: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mux, st, folded, before := newNonChecked(t, tc.initFold, nil)
				rec := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, timelinePath, "non-checked-hub", "full",
					encode(t, assistantwire.UIPlacementPatch{
						Owner: before.Layout.Owner, Revision: before.Layout.Revision,
						PresetID: CompactFocusPresetID, Operations: tc.ops,
					})), http.StatusOK)
				after := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, timelinePath, "non-checked-hub", "full", nil), http.StatusOK)
				assertReceiptTimelineMatchesReread(t, rec, after)
				if got := effectiveTimelinePosition(after.EffectiveTimeline, "global", "supervision"); got != tc.wantSup {
					t.Fatalf("supervision = %q, want %q", got, tc.wantSup)
				}
				if got := effectiveTimelinePosition(after.EffectiveTimeline, "global", "patrol_followup"); got != tc.wantPat {
					t.Fatalf("patrol_followup = %q, want %q", got, tc.wantPat)
				}
				if got := effectiveTimelinePosition(after.EffectiveTimeline, "global", "mode_change"); got != tc.wantMode {
					t.Fatalf("mode_change = %q, want %q", got, tc.wantMode)
				}
				if got := folded.Load(); got != tc.wantFold {
					t.Fatalf("bridge fold = %v, want %v", got, tc.wantFold)
				}
				assertMirroredFold(t, st, before.Layout.Owner, tc.wantFold)

				undoRec := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, timelinePath, "non-checked-hub", "full",
					encode(t, assistantwire.UIPlacementPatch{
						Owner: before.Layout.Owner, Revision: rec.Layout.Revision,
						Operations: []assistantwire.UIPlacementOp{{Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: rec.Layout.Revision}},
					})), http.StatusOK)
				undone := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, timelinePath, "non-checked-hub", "full", nil), http.StatusOK)
				assertReceiptTimelineMatchesReread(t, undoRec, undone)
				if !reflect.DeepEqual(undone.Layout.Timeline, before.Layout.Timeline) {
					t.Fatalf("non-checked undo did not restore timeline")
				}
				if got := folded.Load(); got != tc.initFold {
					t.Fatalf("non-checked bridge fold after undo = %v, want %v", got, tc.initFold)
				}
				assertMirroredFold(t, st, before.Layout.Owner, tc.initFold)
			})
		}
	})

	t.Run("non_checked_apply_plan_non_timeline_legacy_leaf_and_undo", func(t *testing.T) {
		mux, st, folded, before := newNonChecked(t, false, UpgradeBaseline)
		const legacyQuery = "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
		planURL := assistantwire.UIPlacementsPlanPath + "?scope=web:regular&source=preset&preset=" + string(CompactFocusPresetID) + "&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
		plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet, planURL, "non-checked-hub", "full", nil), http.StatusOK)
		const bgKey = string(messageProcessBlocks) + ":" + string(messageBackgroundActivity) + ":visibility"
		applied := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, assistantwire.UIPlacementsPath+legacyQuery, "non-checked-hub", "full",
			encode(t, assistantwire.UIPlacementPatch{
				Owner: plan.Owner, Revision: plan.Revision,
				Operations: []assistantwire.UIPlacementOp{{
					Op: assistantwire.UIPlacementOpApplyPlan, Revision: plan.Revision, PlanDigest: plan.PlanDigest,
					Scope: plan.Scope, Source: &plan.Source, Selected: []string{bgKey},
				}},
			})), http.StatusOK)
		if applied.Layout.Timeline != nil {
			t.Fatalf("non-timeline legacy apply_plan receipt must omit timeline, got %+v", applied.Layout.Timeline)
		}
		after := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, timelinePath, "non-checked-hub", "full", nil), http.StatusOK)
		assertLegacySevenGlobal(t, after, allSevenAt("inside"))
		if got := effectiveTimelinePosition(after.EffectiveTimeline, "web:compact", "patrol_followup"); got != "outside" {
			t.Fatalf("narrow web:compact patrol_followup = %q, want outside", got)
		}
		if !folded.Load() {
			t.Fatal("non-checked bridge fold = false, want true")
		}
		assertMirroredFold(t, st, before.Layout.Owner, true)

		_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, timelinePath, "non-checked-hub", "full",
			encode(t, assistantwire.UIPlacementPatch{
				Owner: plan.Owner, Revision: applied.Layout.Revision,
				Operations: []assistantwire.UIPlacementOp{{Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: applied.Layout.Revision}},
			})), http.StatusOK)
		if folded.Load() {
			t.Fatal("non-checked bridge fold after undo = true, want false")
		}
		assertMirroredFold(t, st, before.Layout.Owner, false)
	})
}

// TestSettingAdoptedMultiOpResetAndRestorePreservesTimeline exercises Setting.Prepare (persona_settings) on an
// adopted timeline with custom timeline positions, verifying multi-op set, reset, and PrepareRestore all keep
// non-legacy timeline choices intact while converging main_background_folded and mirrored_fold atomically.
func TestSettingAdoptedMultiOpResetAndRestorePreservesTimeline(t *testing.T) {
	ctx := t.Context()
	st := &platformtest.MemStore{}
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "hub-setting-mix", ManagerID: "layouts"}
	seedProfile(t, st, `{"main_background_folded":true}`)
	bridge := NewStoreBackgroundActivityBridge(func() Store { return st }, func(context.Context) {})
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "layouts", func() Store { return st }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil, WithBackgroundActivityBridge(bridge))
	const path = assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"

	initState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, owner.HubScope, "full", nil), http.StatusOK)
	_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, path, owner.HubScope, "full",
		encode(t, assistantwire.UIPlacementPatch{
			Owner: owner, Revision: initState.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{
				takeOverOp(initState, false),
				timelinePositionOp("global", "mode_change", "inside"),
				timelinePositionOp("web:compact", "patrol_followup", "outside"),
			},
		})), http.StatusOK)
	before := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, owner.HubScope, "full", nil), http.StatusOK)

	setting := NewSetting("layouts", func(context.Context) assistantwire.Hello { return assistantwire.Hello{UIPlacementsOwner: owner} },
		func() Store { return st }, func(context.Context, assistantwire.UIPlacementInvalidation) {}).
		WithBackgroundActivityBridge(bridge)

	// Multi-op set: toggle background-activity=pinned + thinking-block=hidden in one persona_settings call.
	const multiSet = `{"operations":[{"op":"set_visibility","target":{"scope":"global","region_id":"core/message.process-blocks","id":"core/message.thinking-block"},"visibility":"hidden"},{"op":"set_visibility","target":{"scope":"global","region_id":"core/message.process-blocks","id":"core/message.background-activity"},"visibility":"pinned"}]}`
	prop, err := setting.Prepare(ctx, "set", json.RawMessage(multiSet))
	if err != nil || prop == nil {
		t.Fatalf("Prepare multiSet: prop=%v err=%v", prop, err)
	}
	if _, err := prop.Apply(ctx); err != nil {
		t.Fatalf("Apply multiSet: %v", err)
	}
	afterSet := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, owner.HubScope, "full", nil), http.StatusOK)
	assertLegacySevenGlobal(t, afterSet, allSevenAt("outside"))
	if got := effectiveTimelinePosition(afterSet.EffectiveTimeline, "global", "mode_change"); got != "inside" {
		t.Fatalf("mode_change after multiSet = %q, want inside", got)
	}
	if got := effectiveTimelinePosition(afterSet.EffectiveTimeline, "web:compact", "patrol_followup"); got != "outside" {
		t.Fatalf("web:compact patrol_followup after multiSet = %q, want outside", got)
	}
	if got := readProfileFoldFromStore(t, st); got {
		t.Fatalf("main_background_folded after multiSet = %v, want false", got)
	}
	assertMirroredFold(t, st, owner, false)

	// Reset all overrides: restores background-activity to default folded (7 global classes inside) while keeping
	// mode_change=inside and narrow web:compact patrol_followup=outside.
	resetProp, err := setting.Prepare(ctx, "reset", json.RawMessage(`{"all":true}`))
	if err != nil || resetProp == nil {
		t.Fatalf("Prepare reset all: prop=%v err=%v", resetProp, err)
	}
	if _, err := resetProp.Apply(ctx); err != nil {
		t.Fatalf("Apply reset all: %v", err)
	}
	afterReset := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, owner.HubScope, "full", nil), http.StatusOK)
	assertLegacySevenGlobal(t, afterReset, allSevenAt("inside"))
	if got := effectiveTimelinePosition(afterReset.EffectiveTimeline, "global", "mode_change"); got != "inside" {
		t.Fatalf("mode_change after reset all = %q, want inside", got)
	}
	if got := effectiveTimelinePosition(afterReset.EffectiveTimeline, "web:compact", "patrol_followup"); got != "outside" {
		t.Fatalf("web:compact patrol_followup after reset all = %q, want outside", got)
	}
	if got := readProfileFoldFromStore(t, st); !got {
		t.Fatalf("main_background_folded after reset all = %v, want true", got)
	}
	assertMirroredFold(t, st, owner, true)

	// PrepareRestore undoes reset back to the expanded state, and restoring multiSet returns to initial.
	_, _, undoReset := resetProp.Audit()
	restoreReset, err := setting.PrepareRestore(ctx, undoReset)
	if err != nil || restoreReset == nil {
		t.Fatalf("PrepareRestore reset: prop=%v err=%v", restoreReset, err)
	}
	if _, err := restoreReset.Apply(ctx); err != nil {
		t.Fatalf("Apply restore reset: %v", err)
	}
	afterRestoreReset := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, owner.HubScope, "full", nil), http.StatusOK)
	assertLegacySevenGlobal(t, afterRestoreReset, allSevenAt("outside"))
	if got := readProfileFoldFromStore(t, st); got {
		t.Fatalf("main_background_folded after restore reset = %v, want false", got)
	}
	assertMirroredFold(t, st, owner, false)
	_ = before
}

// TestAdoptedFoldScopeAndValueAcceptanceMatchesPreTakeover verifies that set_visibility and clear_override on
// core/message.background-activity accept and reject the exact same scopes and values before and after timeline
// takeover, and that rejected requests leave both the layout row and profile row byte-for-byte unchanged.
func TestAdoptedFoldScopeAndValueAcceptanceMatchesPreTakeover(t *testing.T) {
	const path = assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"

	newFixture := func(t *testing.T, adopted bool) (*atomicFixture, assistantwire.UIPlacementState) {
		t.Helper()
		st := &platformtest.MemStore{}
		seedProfile(t, st, `{"main_background_folded":true}`)
		f := newMemAtomicFixture(t, st)
		first := f.getPath(t, path)
		if !adopted {
			return f, first
		}
		f.patchPathRec(t, path, first.Layout.Revision, takeOverOp(first, false))
		return f, f.getPath(t, path)
	}

	scopes := []string{"global", "regular", "web:regular", "ios:compact", "macos:compact", "foo:regular", "web:tiny", "WEB:regular", ""}
	for _, scope := range scopes {
		t.Run("scope="+scope, func(t *testing.T) {
			// set_visibility acceptance parity
			fPre, sPre := newFixture(t, false)
			setOp := backgroundOp(pinned)
			tg := *setOp.Target
			tg.Scope = assistantwire.UIPlacementScope(scope)
			setOp.Target = &tg
			preLayoutBefore := append(json.RawMessage(nil), fPre.raw(t, settingKey(fPre.owner))...)
			preProfileBefore := append(json.RawMessage(nil), fPre.raw(t, backgroundActivityProfileKey)...)
			preSetCode := fPre.patchPath(t, path, sPre.Layout.Revision, setOp).StatusCode

			fPost, sPost := newFixture(t, true)
			postLayoutBefore := append(json.RawMessage(nil), fPost.raw(t, settingKey(fPost.owner))...)
			postProfileBefore := append(json.RawMessage(nil), fPost.raw(t, backgroundActivityProfileKey)...)
			postSetCode := fPost.patchPath(t, path, sPost.Layout.Revision, setOp).StatusCode

			if postSetCode != preSetCode {
				t.Fatalf("set_visibility scope=%q status mismatch: pre=%d post=%d", scope, preSetCode, postSetCode)
			}
			if preSetCode != http.StatusOK {
				if !bytes.Equal(fPre.raw(t, settingKey(fPre.owner)), preLayoutBefore) ||
					!bytes.Equal(fPre.raw(t, backgroundActivityProfileKey), preProfileBefore) {
					t.Fatalf("rejected pre-takeover set_visibility scope=%q mutated storage", scope)
				}
				if !bytes.Equal(fPost.raw(t, settingKey(fPost.owner)), postLayoutBefore) ||
					!bytes.Equal(fPost.raw(t, backgroundActivityProfileKey), postProfileBefore) {
					t.Fatalf("rejected post-takeover set_visibility scope=%q mutated storage", scope)
				}
			}

			// clear_override acceptance parity
			fClearPre, sClearPre := newFixture(t, false)
			clearOp := clearBackgroundOp(assistantwire.UIPlacementScope(scope))
			clearPreLayoutBefore := append(json.RawMessage(nil), fClearPre.raw(t, settingKey(fClearPre.owner))...)
			clearPreProfileBefore := append(json.RawMessage(nil), fClearPre.raw(t, backgroundActivityProfileKey)...)
			preClearCode := fClearPre.patchPath(t, path, sClearPre.Layout.Revision, clearOp).StatusCode

			fClearPost, sClearPost := newFixture(t, true)
			clearPostLayoutBefore := append(json.RawMessage(nil), fClearPost.raw(t, settingKey(fClearPost.owner))...)
			clearPostProfileBefore := append(json.RawMessage(nil), fClearPost.raw(t, backgroundActivityProfileKey)...)
			postClearCode := fClearPost.patchPath(t, path, sClearPost.Layout.Revision, clearOp).StatusCode

			if postClearCode != preClearCode {
				t.Fatalf("clear_override scope=%q status mismatch: pre=%d post=%d", scope, preClearCode, postClearCode)
			}
			if preClearCode != http.StatusOK {
				if !bytes.Equal(fClearPre.raw(t, settingKey(fClearPre.owner)), clearPreLayoutBefore) ||
					!bytes.Equal(fClearPre.raw(t, backgroundActivityProfileKey), clearPreProfileBefore) {
					t.Fatalf("rejected pre-takeover clear_override scope=%q mutated storage", scope)
				}
				if !bytes.Equal(fClearPost.raw(t, settingKey(fClearPost.owner)), clearPostLayoutBefore) ||
					!bytes.Equal(fClearPost.raw(t, backgroundActivityProfileKey), clearPostProfileBefore) {
					t.Fatalf("rejected post-takeover clear_override scope=%q mutated storage", scope)
				}
			}
		})
	}

	// Unsupported visibility values must be rejected identically before and after takeover with zero storage mutation.
	for _, badVis := range []assistantwire.UIPlacementVisibility{"more", "bogus", ""} {
		t.Run("bad_visibility="+string(badVis), func(t *testing.T) {
			op := backgroundOp(badVis)
			fPre, sPre := newFixture(t, false)
			preLayoutBefore := append(json.RawMessage(nil), fPre.raw(t, settingKey(fPre.owner))...)
			preProfileBefore := append(json.RawMessage(nil), fPre.raw(t, backgroundActivityProfileKey)...)
			preCode := fPre.patchPath(t, path, sPre.Layout.Revision, op).StatusCode

			fPost, sPost := newFixture(t, true)
			postLayoutBefore := append(json.RawMessage(nil), fPost.raw(t, settingKey(fPost.owner))...)
			postProfileBefore := append(json.RawMessage(nil), fPost.raw(t, backgroundActivityProfileKey)...)
			postCode := fPost.patchPath(t, path, sPost.Layout.Revision, op).StatusCode

			if preCode != http.StatusBadRequest || postCode != preCode {
				t.Fatalf("visibility=%q status pre=%d post=%d, want 400/400", badVis, preCode, postCode)
			}
			if !bytes.Equal(fPre.raw(t, settingKey(fPre.owner)), preLayoutBefore) ||
				!bytes.Equal(fPre.raw(t, backgroundActivityProfileKey), preProfileBefore) {
				t.Fatalf("rejected pre-takeover visibility=%q mutated storage", badVis)
			}
			if !bytes.Equal(fPost.raw(t, settingKey(fPost.owner)), postLayoutBefore) ||
				!bytes.Equal(fPost.raw(t, backgroundActivityProfileKey), postProfileBefore) {
				t.Fatalf("rejected post-takeover visibility=%q mutated storage", badVis)
			}
		})
	}
}
