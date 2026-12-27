package uiplacementshttp

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func readProfileFoldFromStore(t *testing.T, store Store) bool {
	t.Helper()
	var raw json.RawMessage
	if _, err := store.Setting(context.Background(), backgroundActivityProfileKey, &raw); err != nil {
		t.Fatalf("read profile setting: %v", err)
	}
	return BackgroundFoldedFromProfileJSON(raw)
}

func writeProfileFoldToStore(t *testing.T, store Store, folded bool) {
	t.Helper()
	var raw json.RawMessage
	_, _ = store.Setting(context.Background(), backgroundActivityProfileKey, &raw)
	next, err := mergeBackgroundActivityFold(raw, folded)
	if err != nil {
		t.Fatalf("merge profile fold: %v", err)
	}
	if _, err := store.UpdateSetting(context.Background(), backgroundActivityProfileKey, func(json.RawMessage) (json.RawMessage, error) {
		return next, nil
	}); err != nil {
		t.Fatalf("write profile setting: %v", err)
	}
}

// TestApplyPlanBackgroundFoldDivergedFromLayoutRestoresBothOnUndo pins #42223's P2 review finding:
// when the stored layout row already has core/message.background-activity=hidden (matching compact_focus's target)
// while profile.main_background_folded was changed outside layouts to false (expanded), applying compact_focus
// writes main_background_folded=true, and undoing via undo_grouped_adoption must restore BOTH the layout row and
// main_background_folded=false in the same atomic commit.
func TestApplyPlanBackgroundFoldDivergedFromLayoutRestoresBothOnUndo(t *testing.T) {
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

	viewQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	initial := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPath+viewQuery, "home-hub", "full", nil), http.StatusOK)

	// Layout row starts unadopted with baseline core/message.background-activity=hidden (matching compact_focus).
	// Flip profile.main_background_folded outside layouts to false (opposite of stored layout visibility).
	writeProfileFoldToStore(t, store, false)
	if got := readProfileFoldFromStore(t, store); got {
		t.Fatalf("seeded profile fold = %v, want false", got)
	}

	planURL := assistantwire.UIPlacementsPlanPath +
		"?scope=web:regular&source=preset&preset=" + string(CompactFocusPresetID) +
		"&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet,
		planURL, "home-hub", "full", nil), http.StatusOK)

	const bgKey = string(messageProcessBlocks) + ":" + string(messageBackgroundActivity) + ":visibility"
	var foundBG bool
	selected := []string{bgKey}
	for _, change := range plan.Changes {
		if change.Key == bgKey {
			foundBG = true
			if change.Current == nil || change.Current.Visibility != pinned || change.Target.Visibility != hidden {
				t.Fatalf("unexpected background-activity plan change: %+v", change)
			}
			continue
		}
		if len(selected) == 1 {
			selected = append(selected, change.Key)
		}
	}
	if !foundBG {
		t.Fatalf("expected %s in compact_focus plan when profile fold is false, got %+v", bgKey, plan.Changes)
	}

	applyBody, err := json.Marshal(assistantwire.UIPlacementPatch{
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
	applied := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
		assistantwire.UIPlacementsPath+viewQuery, "home-hub", "full", applyBody), http.StatusOK)
	if applied.ProtectedUndo == nil || applied.ProtectedUndo.PresetID != CompactFocusPresetID {
		t.Fatalf("expected compact_focus protected_undo after apply_plan, got %+v", applied.ProtectedUndo)
	}
	if got := readProfileFoldFromStore(t, store); !got {
		t.Fatalf("profile fold after apply_plan = %v, want true", got)
	}

	undoBody, err := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: applied.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:       assistantwire.UIPlacementOpUndoGroupedAdoption,
			Revision: applied.Layout.Revision,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	undone := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
		assistantwire.UIPlacementsPath+viewQuery, "home-hub", "full", undoBody), http.StatusOK)
	if undone.ProtectedUndo != nil {
		t.Fatalf("expected protected_undo cleared after undo, got %+v", undone.ProtectedUndo)
	}
	if !reflect.DeepEqual(undone.Layout.Overrides, initial.Layout.Overrides) {
		t.Fatalf("layout overrides after undo = %+v, want %+v", undone.Layout.Overrides, initial.Layout.Overrides)
	}
	if got := readProfileFoldFromStore(t, store); got {
		t.Fatalf("profile fold after undo_grouped_adoption = %v, want false (pre-apply value)", got)
	}
}

func TestApplyPlanWithoutFoldChangeDoesNotRecordPreviousFoldOrClobberOutOfBandFold(t *testing.T) {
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

	viewQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	initial := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
		assistantwire.UIPlacementsPath+viewQuery, "home-hub", "full", nil), http.StatusOK)
	writeProfileFoldToStore(t, store, true)

	planURL := assistantwire.UIPlacementsPlanPath +
		"?scope=web:regular&source=preset&preset=" + string(CompactFocusPresetID) +
		"&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet,
		planURL, "home-hub", "full", nil), http.StatusOK)

	const bgKey = string(messageProcessBlocks) + ":" + string(messageBackgroundActivity) + ":visibility"
	var nonBGKey string
	for _, change := range plan.Changes {
		if change.Key != bgKey {
			nonBGKey = change.Key
			break
		}
	}
	if nonBGKey == "" {
		t.Fatalf("expected a non-background-activity change in compact_focus plan, got %+v", plan.Changes)
	}

	applyBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: plan.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpApplyPlan,
			Revision:   plan.Revision,
			PlanDigest: plan.PlanDigest,
			Scope:      plan.Scope,
			Source:     &plan.Source,
			Selected:   []string{nonBGKey},
		}},
	})
	applied := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
		assistantwire.UIPlacementsPath+viewQuery, "home-hub", "full", applyBody), http.StatusOK)

	var storedRow struct {
		ProtectedUndo map[string]json.RawMessage `json:"protected_undo"`
	}
	var rawRow json.RawMessage
	if found, err := store.Setting(context.Background(), settingKey(initial.Layout.Owner), &rawRow); err != nil || !found {
		t.Fatalf("read stored layout row: found=%v err=%v", found, err)
	}
	if err := json.Unmarshal(rawRow, &storedRow); err != nil {
		t.Fatal(err)
	}
	if _, hasPrevFold := storedRow.ProtectedUndo["previous_fold"]; hasPrevFold {
		t.Fatalf("plan that did not write fold must omit protected_undo.previous_fold, got %s", rawRow)
	}

	// Out-of-band profile fold flip before undo must survive when the plan did not touch fold.
	writeProfileFoldToStore(t, store, false)
	undoBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
		Owner:    plan.Owner,
		Revision: applied.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{{
			Op:       assistantwire.UIPlacementOpUndoGroupedAdoption,
			Revision: applied.Layout.Revision,
		}},
	})
	_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
		assistantwire.UIPlacementsPath+viewQuery, "home-hub", "full", undoBody), http.StatusOK)
	if got := readProfileFoldFromStore(t, store); got {
		t.Fatalf("undo of non-fold plan clobbered out-of-band profile fold: got %v, want false", got)
	}
}

func TestApplyPlanAdoptedTimelineObeysUnifiedLegacyFoldAndMirroredFold(t *testing.T) {
	setupAdoptedExpanded := func(t *testing.T) (*platformtest.MemStore, *http.ServeMux, assistantwire.UIPlacementState) {
		t.Helper()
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
		writeProfileFoldToStore(t, store, false)
		timelineQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&timeline=1"
		initState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPath+timelineQuery, "home-hub", "full", nil), http.StatusOK)

		// Take over timeline while profile fold is false (all 7 global legacy classes start outside),
		// and add a narrower web:compact override for supervision=inside.
		takeOverBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
			Owner:    initState.Layout.Owner,
			Revision: initState.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{
				{
					Op:                   assistantwire.UIPlacementOpTakeOverTimeline,
					Revision:             initState.Layout.Revision,
					RecommendationDigest: initState.Recommendation.Digest,
				},
				{
					Op:       assistantwire.UIPlacementOpSetTimelinePosition,
					Scope:    "web:compact",
					ClassID:  assistantwire.UIPlacementTimelineClassIDSupervision,
					Position: assistantwire.UIPlacementTimelinePositionInside,
				},
			},
		})
		_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
			assistantwire.UIPlacementsPath+timelineQuery, "home-hub", "full", takeOverBody), http.StatusOK)
		adoptedState := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPath+timelineQuery, "home-hub", "full", nil), http.StatusOK)
		return store, mux, adoptedState
	}

	t.Run("non_timeline_apply_plan_legacy_leaf_moves_all_7_global_classes_and_preserves_narrow_scope", func(t *testing.T) {
		store, mux, adoptedState := setupAdoptedExpanded(t)
		legacyViewQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
		timelineQuery := legacyViewQuery + "&timeline=1"

		planURL := assistantwire.UIPlacementsPlanPath +
			"?scope=web:regular&source=preset&preset=" + string(CompactFocusPresetID) +
			"&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
		plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet,
			planURL, "home-hub", "full", nil), http.StatusOK)

		const bgKey = string(messageProcessBlocks) + ":" + string(messageBackgroundActivity) + ":visibility"
		applyBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
			Owner:    plan.Owner,
			Revision: plan.Revision,
			Operations: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpApplyPlan,
				Revision:   plan.Revision,
				PlanDigest: plan.PlanDigest,
				Scope:      plan.Scope,
				Source:     &plan.Source,
				Selected:   []string{bgKey},
			}},
		})
		applied := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
			assistantwire.UIPlacementsPath+legacyViewQuery, "home-hub", "full", applyBody), http.StatusOK)

		if got := readProfileFoldFromStore(t, store); !got {
			t.Fatalf("profile fold after adopted legacy-leaf apply_plan = %v, want true", got)
		}
		after := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet,
			assistantwire.UIPlacementsPath+timelineQuery, "home-hub", "full", nil), http.StatusOK)
		for _, classID := range []assistantwire.UIPlacementTimelineClassID{
			assistantwire.UIPlacementTimelineClassIDSupervision,
			assistantwire.UIPlacementTimelineClassIDConversationRelay,
			assistantwire.UIPlacementTimelineClassIDPatrolFollowup,
			assistantwire.UIPlacementTimelineClassIDScheduledTask,
			assistantwire.UIPlacementTimelineClassIDSettledApproval,
			assistantwire.UIPlacementTimelineClassIDExtensionInfo,
			assistantwire.UIPlacementTimelineClassIDTaskDoneNotice,
		} {
			if pos := effectiveTimelinePosition(after.EffectiveTimeline, "global", classID); pos != assistantwire.UIPlacementTimelinePositionInside {
				t.Fatalf("global %s after adopted apply_plan = %q, want inside", classID, pos)
			}
		}
		// Narrower web:compact override must remain untouched.
		if !hasTimelineOverrideEntry(after.Layout.Timeline, "web:compact", assistantwire.UIPlacementTimelineClassIDSupervision, assistantwire.UIPlacementTimelinePositionInside) {
			t.Fatalf("narrow web:compact override was lost: %+v", after.Layout.Timeline.Overrides)
		}
		if mirrored := readStoredMirroredFold(t, store, settingKey(adoptedState.Layout.Owner)); mirrored == nil || !*mirrored {
			t.Fatalf("mirrored_fold = %v, want true", mirrored)
		}

		// Undo restores both the adopted timeline (all 7 global outside) and profile fold=false atomically.
		undoBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
			Owner:    plan.Owner,
			Revision: applied.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{{
				Op:       assistantwire.UIPlacementOpUndoGroupedAdoption,
				Revision: applied.Layout.Revision,
			}},
		})
		_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
			assistantwire.UIPlacementsPath+timelineQuery, "home-hub", "full", undoBody), http.StatusOK)
		if got := readProfileFoldFromStore(t, store); got {
			t.Fatalf("profile fold after undo of adopted apply_plan = %v, want false", got)
		}
		if mirrored := readStoredMirroredFold(t, store, settingKey(adoptedState.Layout.Owner)); mirrored == nil || *mirrored {
			t.Fatalf("mirrored_fold after undo = %v, want false", mirrored)
		}
	})

	t.Run("timeline_apply_plan_updates_mirrored_fold_and_profile_atomically", func(t *testing.T) {
		store, mux, adoptedState := setupAdoptedExpanded(t)
		timelineQuery := "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&timeline=1"

		planURL := assistantwire.UIPlacementsPlanPath +
			"?scope=web:regular&source=preset&preset=" + string(CompactFocusPresetID) +
			"&view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&timeline=1"
		plan := response[assistantwire.UIPlacementPlan](t, uiPlacementRequest(mux, http.MethodGet,
			planURL, "home-hub", "full", nil), http.StatusOK)
		var supKey string
		for _, tc := range plan.TimelineChanges {
			if tc.ClassID == assistantwire.UIPlacementTimelineClassIDSupervision {
				supKey = tc.Key
				break
			}
		}
		if supKey == "" {
			t.Fatalf("expected supervision in timeline_changes, got %+v", plan.TimelineChanges)
		}

		applyBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
			Owner:    plan.Owner,
			Revision: plan.Revision,
			Operations: []assistantwire.UIPlacementOp{{
				Op:         assistantwire.UIPlacementOpApplyPlan,
				Revision:   plan.Revision,
				PlanDigest: plan.PlanDigest,
				Scope:      plan.Scope,
				Source:     &plan.Source,
				Selected:   []string{supKey},
			}},
		})
		applied := response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
			assistantwire.UIPlacementsPath+timelineQuery, "home-hub", "full", applyBody), http.StatusOK)
		if got := readProfileFoldFromStore(t, store); !got {
			t.Fatalf("profile fold after timeline apply_plan = %v, want true (derived from supervision=inside)", got)
		}
		if mirrored := readStoredMirroredFold(t, store, settingKey(adoptedState.Layout.Owner)); mirrored == nil || !*mirrored {
			t.Fatalf("mirrored_fold after timeline apply_plan = %v, want true", mirrored)
		}

		undoBody, _ := json.Marshal(assistantwire.UIPlacementPatch{
			Owner:    plan.Owner,
			Revision: applied.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{{
				Op:       assistantwire.UIPlacementOpUndoGroupedAdoption,
				Revision: applied.Layout.Revision,
			}},
		})
		_ = response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch,
			assistantwire.UIPlacementsPath+timelineQuery, "home-hub", "full", undoBody), http.StatusOK)
		if got := readProfileFoldFromStore(t, store); got {
			t.Fatalf("profile fold after undo of timeline apply_plan = %v, want false", got)
		}
		if mirrored := readStoredMirroredFold(t, store, settingKey(adoptedState.Layout.Owner)); mirrored == nil || *mirrored {
			t.Fatalf("mirrored_fold after undo = %v, want false", mirrored)
		}
	})
}

func effectiveTimelinePosition(buckets []assistantwire.UIPlacementTimelineBucket, scope assistantwire.UIPlacementScope, classID assistantwire.UIPlacementTimelineClassID) assistantwire.UIPlacementTimelinePosition {
	for _, bucket := range buckets {
		if bucket.Scope != scope {
			continue
		}
		for _, entry := range bucket.Entries {
			if entry.ClassID == classID {
				return entry.Position
			}
		}
	}
	return ""
}

func hasTimelineOverrideEntry(section *assistantwire.UIPlacementTimelineSection, scope assistantwire.UIPlacementScope, classID assistantwire.UIPlacementTimelineClassID, want assistantwire.UIPlacementTimelinePosition) bool {
	if section == nil {
		return false
	}
	for _, bucket := range section.Overrides {
		if bucket.Scope != scope {
			continue
		}
		for _, entry := range bucket.Entries {
			if entry.ClassID == classID && entry.Position == want {
				return true
			}
		}
	}
	return false
}

func readStoredMirroredFold(t *testing.T, store Store, key string) *bool {
	t.Helper()
	var raw json.RawMessage
	if found, err := store.Setting(context.Background(), key, &raw); err != nil || !found {
		t.Fatalf("read stored layout %s: found=%v err=%v", key, found, err)
	}
	var doc struct {
		Timeline struct {
			MirroredFold *bool `json:"mirrored_fold"`
		} `json:"timeline"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal stored layout: %v", err)
	}
	return doc.Timeline.MirroredFold
}
