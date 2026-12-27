package uiplacementshttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

func (f *atomicFixture) getPath(t *testing.T, path string) assistantwire.UIPlacementState {
	t.Helper()
	return response[assistantwire.UIPlacementState](t,
		uiPlacementRequest(f.mux, http.MethodGet, path, f.owner.HubScope, "full", nil), http.StatusOK)
}

func (f *atomicFixture) patchPath(t *testing.T, path string, revision assistantwire.UIPlacementRevision, ops ...assistantwire.UIPlacementOp) *http.Response {
	t.Helper()
	body := encode(t, assistantwire.UIPlacementPatch{Owner: f.owner, Revision: revision, Operations: ops})
	return uiPlacementRequest(f.mux, http.MethodPatch, path, f.owner.HubScope, "full", body).Result()
}

func (f *atomicFixture) patchPathRec(t *testing.T, path string, revision assistantwire.UIPlacementRevision, ops ...assistantwire.UIPlacementOp) assistantwire.UIPlacementReceipt {
	t.Helper()
	body := encode(t, assistantwire.UIPlacementPatch{Owner: f.owner, Revision: revision, Operations: ops})
	return response[assistantwire.UIPlacementReceipt](t,
		uiPlacementRequest(f.mux, http.MethodPatch, path, f.owner.HubScope, "full", body), http.StatusOK)
}

func takeOverOp(state assistantwire.UIPlacementState, keepInactive bool) assistantwire.UIPlacementOp {
	return assistantwire.UIPlacementOp{
		Op:                   assistantwire.UIPlacementOpTakeOverTimeline,
		Revision:             state.Layout.Revision,
		RecommendationDigest: state.Recommendation.Digest,
		KeepInactiveChoices:  keepInactive,
	}
}

func requireTimelineClassPos(t *testing.T, state assistantwire.UIPlacementState, scope assistantwire.UIPlacementScope, class assistantwire.UIPlacementTimelineClassID, want assistantwire.UIPlacementTimelinePosition) {
	t.Helper()
	bucket := effectiveTimelineBucket(t, state, scope)
	for _, entry := range bucket.Entries {
		if entry.ClassID == class {
			if entry.Position != want {
				t.Fatalf("%s/%s = %q, want %q", scope, class, entry.Position, want)
			}
			return
		}
	}
	t.Fatalf("%s missing class %s", scope, class)
}

func TestHTTPTakeOverTimelineAtomicKeepDiscardAndUndo(t *testing.T) {
	const timelinePath = assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"

	t.Run("takeover seeds from fold=false, keeps inactive choices, applies trailing edit, and undo restores both", func(t *testing.T) {
		st := &platformtest.MemStore{}
		seedProfile(t, st, `{"main_background_folded":false,"sibling":"keep"}`)
		f := newMemAtomicFixture(t, st)
		initial := f.getPath(t, timelinePath)
		if initial.Layout.Timeline.Adopted {
			t.Fatal("initial layout must be unadopted")
		}
		if got := effectiveBackgroundVisibility(initial, "global"); got != pinned {
			t.Fatalf("pre-takeover background visibility = %q, want pinned", got)
		}

		// Write an inactive override before takeover.
		pre := f.patchPathRec(t, timelinePath, initial.Layout.Revision,
			timelinePositionOp("web:regular", "mode_change", "inside"),
		)
		preState := f.getPath(t, timelinePath)
		if preState.Layout.Timeline.Adopted {
			t.Fatal("pre-takeover override must not adopt timeline")
		}
		if pre.Layout.Revision != preState.Layout.Revision {
			t.Fatalf("revision mismatch: %s vs %s", pre.Layout.Revision, preState.Layout.Revision)
		}
		revsBefore := f.revisions(t)

		// Take over keeping inactive choices + trailing edit moving supervision inside (flipping derived fold false -> true).
		taken := f.patchPathRec(t, timelinePath, preState.Layout.Revision,
			takeOverOp(preState, true),
			timelinePositionOp("global", "supervision", "inside"),
		)
		if taken.Layout.Timeline == nil || !taken.Layout.Timeline.Adopted {
			t.Fatalf("takeover did not adopt timeline: %+v", taken.Layout.Timeline)
		}
		if taken.ProtectedUndo == nil {
			t.Fatal("takeover did not expose protected_undo")
		}
		revsAfter := f.revisions(t)
		if revsAfter[settingKey(f.owner)] != revsBefore[settingKey(f.owner)]+1 ||
			revsAfter[backgroundActivityProfileKey] != revsBefore[backgroundActivityProfileKey]+1 {
			t.Fatalf("revisions did not advance atomically: before=%v after=%v", revsBefore, revsAfter)
		}
		if !BackgroundFoldedFromProfileJSON(f.raw(t, backgroundActivityProfileKey)) {
			t.Fatal("profile main_background_folded did not derive true after takeover+edit")
		}

		afterTakeover := f.getPath(t, timelinePath)
		requireTimelineClassPos(t, afterTakeover, "global", "supervision", "inside")
		requireTimelineClassPos(t, afterTakeover, "global", "patrol_followup", "outside")
		requireTimelineClassPos(t, afterTakeover, "web:regular", "mode_change", "inside")
		if got := effectiveBackgroundVisibility(afterTakeover, "global"); got != hidden {
			t.Fatalf("derived background leaf = %q, want hidden", got)
		}

		// Second takeover on an already-adopted layout returns 409 revision_conflict with reread=true.
		dupBody := encode(t, assistantwire.UIPlacementPatch{
			Owner: f.owner, Revision: afterTakeover.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{takeOverOp(afterTakeover, false)},
		})
		dupRec := uiPlacementRequest(f.mux, http.MethodPatch, timelinePath, f.owner.HubScope, "full", dupBody)
		rej := response[assistantwire.UIPlacementRejection](t, dupRec, http.StatusConflict)
		if rej.Code != assistantwire.UIPlacementRejectCodeRevisionConflict || !rej.Reread {
			t.Fatalf("already-adopted takeover rejection = %+v, want revision_conflict with reread", rej)
		}

		// Protected undo restores unadopted row (with pre-takeover inactive choice) AND original fold=false atomically.
		revsBeforeUndo := f.revisions(t)
		undone := f.patchPathRec(t, timelinePath, taken.Layout.Revision, assistantwire.UIPlacementOp{
			Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: taken.Layout.Revision,
		})
		if undone.Layout.Timeline == nil || undone.Layout.Timeline.Adopted {
			t.Fatalf("undo did not restore unadopted timeline: %+v", undone.Layout.Timeline)
		}
		revsAfterUndo := f.revisions(t)
		if revsAfterUndo[settingKey(f.owner)] != revsBeforeUndo[settingKey(f.owner)]+1 ||
			revsAfterUndo[backgroundActivityProfileKey] != revsBeforeUndo[backgroundActivityProfileKey]+1 {
			t.Fatalf("undo revisions did not advance atomically: before=%v after=%v", revsBeforeUndo, revsAfterUndo)
		}
		if BackgroundFoldedFromProfileJSON(f.raw(t, backgroundActivityProfileKey)) {
			t.Fatal("undo did not restore original pre-takeover main_background_folded=false")
		}
		afterUndo := f.getPath(t, timelinePath)
		if got := effectiveBackgroundVisibility(afterUndo, "global"); got != pinned {
			t.Fatalf("post-undo background leaf = %q, want pinned", got)
		}
		requireTimelineClassPos(t, afterUndo, "web:regular", "mode_change", "inside")
	})

	t.Run("takeover with keep_inactive_choices=false drops inactive choices", func(t *testing.T) {
		st := &platformtest.MemStore{}
		seedProfile(t, st, `{"main_background_folded":false}`)
		f := newMemAtomicFixture(t, st)
		initial := f.getPath(t, timelinePath)
		f.patchPathRec(t, timelinePath, initial.Layout.Revision,
			timelinePositionOp("web:regular", "mode_change", "inside"),
		)
		pre := f.getPath(t, timelinePath)
		f.patchPathRec(t, timelinePath, pre.Layout.Revision, takeOverOp(pre, false))
		after := f.getPath(t, timelinePath)
		requireTimelineClassPos(t, after, "web:regular", "mode_change", "outside")
		requireTimelineClassPos(t, after, "global", "supervision", "outside")
	})

	t.Run("takeover profile commit failure rolls back layout too", func(t *testing.T) {
		st := &failingFoldCommitStore{MemStore: &platformtest.MemStore{}, failProfile: true}
		seedProfile(t, st.MemStore, `{"main_background_folded":false}`)
		f := newAtomicFixture(t, st, st)
		initial := f.getPath(t, timelinePath)
		layoutBefore := append(json.RawMessage(nil), f.raw(t, settingKey(f.owner))...)
		profileBefore := append(json.RawMessage(nil), f.raw(t, backgroundActivityProfileKey)...)

		body := encode(t, assistantwire.UIPlacementPatch{
			Owner: f.owner, Revision: initial.Layout.Revision,
			Operations: []assistantwire.UIPlacementOp{
				takeOverOp(initial, false),
				timelinePositionOp("global", "supervision", "inside"),
			},
		})
		w := uiPlacementRequest(f.mux, http.MethodPatch, timelinePath, f.owner.HubScope, "full", body)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503: %s", w.Code, w.Body)
		}
		if !bytes.Equal(f.raw(t, settingKey(f.owner)), layoutBefore) {
			t.Fatal("layout row changed after failed atomic takeover commit")
		}
		if !bytes.Equal(f.raw(t, backgroundActivityProfileKey), profileBefore) {
			t.Fatal("profile row changed after failed atomic takeover commit")
		}
	})
}

func TestHTTPLegacyLeafAndRollbackReupgradeLifecycle(t *testing.T) {
	const timelinePath = assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"
	st := &platformtest.MemStore{}
	seedProfile(t, st, `{"main_background_folded":true}`)
	f := newMemAtomicFixture(t, st)
	initial := f.getPath(t, timelinePath)

	// Take over with fold=true, then customize: supervision=outside globally, patrol_followup=outside at web:regular,
	// mode_change=inside globally.
	f.patchPathRec(t, timelinePath, initial.Layout.Revision,
		takeOverOp(initial, false),
		timelinePositionOp("global", "supervision", "outside"),
		timelinePositionOp("web:regular", "patrol_followup", "outside"),
		timelinePositionOp("global", "mode_change", "inside"),
	)
	state := f.getPath(t, timelinePath)
	// Derived fold is still true (6 of 7 global legacy classes inside).
	// Legacy layout PATCH setting hidden (same value as derived true) must NOT alter fine-grained supervision=outside!
	f.patchPathRec(t, timelinePath, state.Layout.Revision, backgroundOp(hidden))
	afterSame := f.getPath(t, timelinePath)
	requireTimelineClassPos(t, afterSame, "global", "supervision", "outside")
	requireTimelineClassPos(t, afterSame, "global", "patrol_followup", "inside")

	// Legacy layout PATCH setting pinned (different from derived true) moves all 7 global legacy classes outside,
	// preserving mode_change=inside and web:regular patrol_followup=outside!
	f.patchPathRec(t, timelinePath, afterSame.Layout.Revision, backgroundOp(pinned))
	afterFlip := f.getPath(t, timelinePath)
	for _, class := range []assistantwire.UIPlacementTimelineClassID{
		"supervision", "conversation_relay", "patrol_followup", "scheduled_task", "settled_approval", "extension_info", "task_done_notice",
	} {
		requireTimelineClassPos(t, afterFlip, "global", class, "outside")
	}
	requireTimelineClassPos(t, afterFlip, "global", "mode_change", "inside")
	if BackgroundFoldedFromProfileJSON(f.raw(t, backgroundActivityProfileKey)) {
		t.Fatal("profile main_background_folded did not flip to false")
	}

	// Now flip back to hidden (true) -> all 7 global legacy classes move inside, while web:regular patrol_followup stays outside!
	f.patchPathRec(t, timelinePath, afterFlip.Layout.Revision, backgroundOp(hidden))
	afterRefold := f.getPath(t, timelinePath)
	requireTimelineClassPos(t, afterRefold, "global", "patrol_followup", "inside")
	requireTimelineClassPos(t, afterRefold, "web:regular", "patrol_followup", "outside")
	if !BackgroundFoldedFromProfileJSON(f.raw(t, backgroundActivityProfileKey)) {
		t.Fatal("profile main_background_folded did not flip back to true")
	}

	// Simulate rollback to old server:
	// 1. Old server performs a layout write preserving unknown mirrored_fold=true.
	// 2. Old server user toggles main_background_folded to false on the profile row.
	var oldRow settingshape.Preserving[map[string]json.RawMessage]
	if err := json.Unmarshal(f.raw(t, settingKey(f.owner)), &oldRow); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(f.raw(t, settingKey(f.owner))), `"mirrored_fold":true`) {
		t.Fatalf("expected mirrored_fold=true before rollback: %s", f.raw(t, settingKey(f.owner)))
	}
	seedProfile(t, st, `{"main_background_folded":false}`)

	// Re-upgrade: GET must detect mirrored_fold(true) != profileFold(false) and project all 7 global classes outside,
	// while keeping mode_change=inside and never leaking mirrored_fold in the response body!
	rec := uiPlacementRequest(f.mux, http.MethodGet, timelinePath, f.owner.HubScope, "full", nil)
	if strings.Contains(rec.Body.String(), "mirrored_fold") {
		t.Fatalf("GET leaked mirrored_fold: %s", rec.Body.String())
	}
	reupgraded := response[assistantwire.UIPlacementState](t, rec, http.StatusOK)
	for _, class := range []assistantwire.UIPlacementTimelineClassID{
		"supervision", "conversation_relay", "patrol_followup", "scheduled_task", "settled_approval", "extension_info", "task_done_notice",
	} {
		requireTimelineClassPos(t, reupgraded, "global", class, "outside")
	}
	requireTimelineClassPos(t, reupgraded, "global", "mode_change", "inside")
	if got := effectiveBackgroundVisibility(reupgraded, "global"); got != pinned {
		t.Fatalf("re-upgraded background leaf = %q, want pinned", got)
	}

	// Next write solidifies mirrored_fold=false in storage.
	f.patchPathRec(t, timelinePath, reupgraded.Layout.Revision, setLimit(ConversationHeader, 3))
	if !strings.Contains(string(f.raw(t, settingKey(f.owner))), `"mirrored_fold":false`) {
		t.Fatalf("next write did not solidify mirrored_fold=false: %s", f.raw(t, settingKey(f.owner)))
	}
}

func TestUnifiedLegacyFoldHelpersForProfileToolAndNonPublicOwner(t *testing.T) {
	ctx := t.Context()
	st := &platformtest.MemStore{}
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "hub-1", ManagerID: "public-mgr"}
	hello := assistantwire.Hello{UIPlacementsOwner: owner}
	seedProfile(t, st, `{"main_background_folded":true}`)

	// Seed an adopted timeline with supervision=outside, patrol_followup=inside (derived=true) and narrow web:regular patrol_followup=outside.
	f := newAtomicFixture(t, st, st)
	f.owner = owner
	mux := http.NewServeMux()
	bridge := NewStoreBackgroundActivityBridge(func() Store { return st }, func(context.Context) {})
	Routes(muxBinder(mux), "public-mgr", func() Store { return st }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil, WithBackgroundActivityBridge(bridge))
	const path = assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"
	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, owner.HubScope, "full", nil), http.StatusOK)
	patch := encode(t, assistantwire.UIPlacementPatch{
		Owner: owner, Revision: state.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{
			takeOverOp(state, false),
			timelinePositionOp("global", "supervision", "outside"),
			timelinePositionOp("web:regular", "patrol_followup", "outside"),
		},
	})
	response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, path, owner.HubScope, "full", patch), http.StatusOK)
	layoutKey := SettingKey(owner)

	// 1. Non-public owner only saves its own bool and never touches public layout.
	var otherPtr *bool
	wantFalse := false
	pubOther, err := ApplyProfileLegacyFold(ctx, hello, "other-mgr", nil, nil, nil, &otherPtr, &wantFalse)
	if err != nil || pubOther != nil || otherPtr == nil || *otherPtr != false {
		t.Fatalf("non-public owner: ptr=%v pub=%t err=%v", otherPtr, pubOther != nil, err)
	}

	// 2. Public owner same-value write (true) leaves fine-grained supervision=outside untouched and stages nothing.
	var curTrue = true
	curPtr := &curTrue
	wantTrue := true
	staged := map[string]any{}
	pubSame, err := ApplyProfileLegacyFold(ctx, hello, "public-mgr",
		func(ctx context.Context, key string, out any) error { _, err := st.Setting(ctx, key, out); return err },
		func(key string, val any) { staged[key] = val },
		func(context.Context, assistantwire.UIPlacementInvalidation) {},
		&curPtr, &wantTrue,
	)
	if err != nil || pubSame != nil || len(staged) != 0 {
		t.Fatalf("same-value profile fold unexpectedly staged layout: staged=%v pub=%t err=%v", staged, pubSame != nil, err)
	}

	// 3. Public owner different-value write (false) stages updated layout moving all 7 global classes outside while keeping narrow.
	pubDiff, err := ApplyProfileLegacyFold(ctx, hello, "public-mgr",
		func(ctx context.Context, key string, out any) error { _, err := st.Setting(ctx, key, out); return err },
		func(key string, val any) { staged[key] = val },
		func(context.Context, assistantwire.UIPlacementInvalidation) {},
		&curPtr, &wantFalse,
	)
	if err != nil || pubDiff == nil || curPtr == nil || *curPtr != false {
		t.Fatalf("different-value profile fold: ptr=%v pub=%t err=%v", curPtr, pubDiff != nil, err)
	}
	nextRaw, ok := staged[layoutKey].(json.RawMessage)
	if !ok || len(nextRaw) == 0 {
		t.Fatalf("expected staged layout under %s", layoutKey)
	}
	st.SetRaw(layoutKey, nextRaw)
	seedProfile(t, st, `{"main_background_folded":false}`)
	if ResolveLegacyFold(ctx, st, layoutKey, false) != false {
		t.Fatal("ResolveLegacyFold did not derive false after unified profile write")
	}

	// 4. persona_settings PrepareLegacyFoldTool: same value (false) is unchanged; different value (true) stages layout.
	toolSame, _, err := LoadAndPrepareLegacyFoldTool(ctx, hello, "public-mgr", st, func(string) json.RawMessage { return nil }, false, json.RawMessage(`false`), true)
	if err != nil || !toolSame.Adopted() || !toolSame.Unchanged() {
		t.Fatalf("tool same-value = %+v, err=%v", toolSame, err)
	}
	toolFlip, _, err := LoadAndPrepareLegacyFoldTool(ctx, hello, "public-mgr", st, func(string) json.RawMessage { return nil }, false, json.RawMessage(`true`), true)
	if err != nil || !toolFlip.Adopted() || toolFlip.Unchanged() || !toolFlip.Layout().Changed() || !toolFlip.After() {
		t.Fatalf("tool flip = %+v, err=%v", toolFlip, err)
	}
	// Verify web:regular patrol_followup stayed outside after refolding globally to inside!
	afterToolState, err := uiplacementsadapt.Read(uiplacementsadapt.Record{Stored: toolFlip.Layout().Stored(), EntryPresentation: true, ComposerSlots: true, IncludeTimeline: true}, PublicTimelineRecommendation())
	if err != nil {
		t.Fatal(err)
	}
	requireTimelineClassPos(t, afterToolState, "global", "patrol_followup", "inside")
	requireTimelineClassPos(t, afterToolState, "web:regular", "patrol_followup", "outside")
}

func TestTimelineCompatFixtureMatchesServerTakeOverSemantics(t *testing.T) {
	fixturePath := filepath.Join("..", "..", "..", "..", "..", "spec", "fixtures", "ui-placements", "timeline-compat.json")
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture struct {
		Cases []struct {
			Name  string `json:"name"`
			Input struct {
				Layout assistantwire.UIPlacementLayout `json:"layout"`
				Patch  assistantwire.UIPlacementPatch  `json:"patch"`
			} `json:"input"`
			Expected struct {
				AlreadyAdoptedRejection assistantwire.UIPlacementRejection `json:"already_adopted_rejection"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("timeline-compat.json has no cases")
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			rec := PublicTimelineRecommendation()
			rec.Digest = tc.Input.Patch.Operations[0].RecommendationDigest
			stored, err := json.Marshal(tc.Input.Layout)
			if err != nil {
				t.Fatal(err)
			}
			fold := true
			first, err := uiplacementsadapt.Patch(
				uiplacementsadapt.Record{Stored: stored, EntryPresentation: true, ComposerSlots: true, IncludeTimeline: true, TimelineFold: &fold},
				rec, tc.Input.Patch, "r2",
			)
			if err != nil || first.Rejection != nil {
				t.Fatalf("first takeover failed: err=%v rej=%+v", err, first.Rejection)
			}
			// Replaying takeover against the now-adopted layout must return the exact fixture rejection.
			secondPatch := tc.Input.Patch
			secondPatch.Revision = "r2"
			secondPatch.Operations = append([]assistantwire.UIPlacementOp(nil), tc.Input.Patch.Operations...)
			secondPatch.Operations[0].Revision = "r2"
			second, err := uiplacementsadapt.Patch(first, rec, secondPatch, "r3")
			if err != nil {
				t.Fatal(err)
			}
			if second.Rejection == nil || *second.Rejection != tc.Expected.AlreadyAdoptedRejection {
				t.Fatalf("already-adopted rejection = %+v, want %+v", second.Rejection, tc.Expected.AlreadyAdoptedRejection)
			}
		})
	}
}

func TestSettingUIPlacementsAdoptedLegacyLeafAtomicAndRestore(t *testing.T) {
	ctx := t.Context()
	st := &platformtest.MemStore{}
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "hub-setting", ManagerID: "layouts"}
	seedProfile(t, st, `{"main_background_folded":true}`)

	// Take over timeline with supervision=outside (6 of 7 global inside -> derived=true) and narrow web:regular patrol_followup=outside.
	mux := http.NewServeMux()
	bridge := NewStoreBackgroundActivityBridge(func() Store { return st }, func(context.Context) {})
	Routes(muxBinder(mux), "layouts", func() Store { return st }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil, WithBackgroundActivityBridge(bridge))
	const path = assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"
	state := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, owner.HubScope, "full", nil), http.StatusOK)
	patch := encode(t, assistantwire.UIPlacementPatch{
		Owner: owner, Revision: state.Layout.Revision,
		Operations: []assistantwire.UIPlacementOp{
			takeOverOp(state, false),
			timelinePositionOp("global", "supervision", "outside"),
			timelinePositionOp("web:regular", "patrol_followup", "outside"),
		},
	})
	response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, path, owner.HubScope, "full", patch), http.StatusOK)

	setting := NewSetting("layouts", func(context.Context) assistantwire.Hello { return assistantwire.Hello{UIPlacementsOwner: owner} },
		func() Store { return st }, func(context.Context, assistantwire.UIPlacementInvalidation) {}).
		WithBackgroundActivityBridge(bridge)

	// Same value (hidden == derived true) produces no diff (fine-grained supervision=outside untouched).
	const hideVal = `{"operations":[{"op":"set_visibility","target":{"scope":"global","region_id":"core/message.process-blocks","id":"core/message.background-activity"},"visibility":"hidden"}]}`
	noop, err := setting.Prepare(ctx, "set", json.RawMessage(hideVal))
	if err != nil || noop != nil {
		t.Fatalf("same-value Prepare = (%v, %v), want (nil, nil)", noop, err)
	}

	// Different value (pinned == expanded false) moves all 7 global classes outside and commits both rows atomically.
	pin, err := setting.Prepare(ctx, "set", json.RawMessage(bgSettingPinValue))
	if err != nil || pin == nil {
		t.Fatalf("Prepare pin = (%v, %v)", pin, err)
	}
	if _, err := pin.Apply(ctx); err != nil {
		t.Fatalf("Apply pin: %v", err)
	}
	if BackgroundFoldedFromProfileJSON(func() json.RawMessage { raw, _ := st.Raw(backgroundActivityProfileKey); return raw }()) {
		t.Fatal("Apply pin did not update main_background_folded to false")
	}
	afterPin := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, owner.HubScope, "full", nil), http.StatusOK)
	requireTimelineClassPos(t, afterPin, "global", "patrol_followup", "outside")

	// Restore via audit undo brings back the fine-grained adopted timeline AND main_background_folded=true atomically!
	_, _, undo := pin.Audit()
	restored, err := setting.PrepareRestore(ctx, undo)
	if err != nil || restored == nil {
		t.Fatalf("PrepareRestore = (%v, %v)", restored, err)
	}
	if _, err := restored.Apply(ctx); err != nil {
		t.Fatalf("Apply restore: %v", err)
	}
	if !BackgroundFoldedFromProfileJSON(func() json.RawMessage { raw, _ := st.Raw(backgroundActivityProfileKey); return raw }()) {
		t.Fatal("Restore did not restore main_background_folded=true")
	}
	afterRestore := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, owner.HubScope, "full", nil), http.StatusOK)
	requireTimelineClassPos(t, afterRestore, "global", "supervision", "outside")
	requireTimelineClassPos(t, afterRestore, "global", "patrol_followup", "inside")
	requireTimelineClassPos(t, afterRestore, "web:regular", "patrol_followup", "outside")
}

type failingReadStore struct {
	*platformtest.MemStore
	failKey string
	readErr error
	puts    int
}

func (s *failingReadStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == s.failKey {
		return false, s.readErr
	}
	return s.MemStore.Setting(ctx, key, out)
}

func (s *failingReadStore) PutSetting(ctx context.Context, key string, val any) error {
	s.puts++
	return s.MemStore.PutSetting(ctx, key, val)
}

func (s *failingReadStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	s.puts++
	return s.MemStore.CompareSettingsRevisions(ctx, expected, values)
}

func TestLegacyFoldToolReadFailureReturnsErrorWithoutWriting(t *testing.T) {
	ctx := t.Context()
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "hub-err", ManagerID: "public-mgr"}
	hello := assistantwire.Hello{UIPlacementsOwner: owner}
	layoutKey := SettingKey(owner)

	type testProfile struct {
		MainBackgroundFolded *bool `json:"main_background_folded,omitempty"`
	}

	t.Run("store_read_error", func(t *testing.T) {
		injected := errors.New("layout storage read failed")
		st := &failingReadStore{MemStore: &platformtest.MemStore{}, failKey: layoutKey, readErr: injected}
		seedProfile(t, st.MemStore, `{"main_background_folded":true}`)

		if _, _, err := LoadAndPrepareLegacyFoldTool(ctx, hello, "public-mgr", st, func(string) json.RawMessage { return nil }, true, json.RawMessage(`false`), false); !errors.Is(err, injected) {
			t.Fatalf("LoadAndPrepareLegacyFoldTool err = %v, want %v", err, injected)
		}
		writes := 0
		_, _, err := settings.PrepareBackgroundFoldSetting[testProfile, testProfile](
			ctx, json.RawMessage(`false`), false, false,
			func(context.Context) bool { return true }, json.RawMessage(`true`),
			func(p testProfile) json.RawMessage { return settings.SettingJSON(p.MainBackgroundFolded) },
			func(p *testProfile, on bool) { p.MainBackgroundFolded = &on },
			func(context.Context, testProfile) bool { return false },
			func() bool { return true },
			BackgroundFoldLoader(hello, "public-mgr", st, nil, true, json.RawMessage(`false`), false, settings.NewAdoptedFoldInput),
			func(context.Context, func(*testProfile, settings.ProfileEdit) error, func(testProfile) error) error {
				writes++
				return nil
			},
			func(ctx context.Context, v *testProfile, w settings.ProfileEdit, target *bool, expectedRaw json.RawMessage, fixedRev string, staleErr error) (func(context.Context), error) {
				writes++
				return ApplyProfileLegacyFoldWithRevision(ctx, hello, "public-mgr", settings.GuardedReader(w), w.Stage, func(context.Context, assistantwire.UIPlacementInvalidation) {}, &v.MainBackgroundFolded, target, expectedRaw, fixedRev, staleErr)
			},
			func(context.Context) {},
		)
		if !errors.Is(err, injected) {
			t.Fatalf("PrepareBackgroundFoldSetting err = %v, want %v", err, injected)
		}
		if writes != 0 || st.puts != 0 {
			t.Fatalf("read failure must not write: writes=%d puts=%d", writes, st.puts)
		}
		if !BackgroundFoldedFromProfileJSON(func() json.RawMessage { raw, _ := st.Raw(backgroundActivityProfileKey); return raw }()) {
			t.Fatal("profile fold unexpectedly changed after read error")
		}
	})

	t.Run("corrupt_adopted_layout_row", func(t *testing.T) {
		st := &failingReadStore{MemStore: &platformtest.MemStore{}}
		seedProfile(t, st.MemStore, `{"main_background_folded":true}`)
		// Corrupt adopted timeline bucket (missing scope) triggers ReconcileTimelineFold error.
		st.SetRaw(layoutKey, json.RawMessage(`{"owner":{"kind":"hub_public","hub_scope":"hub-err","manager_id":"public-mgr"},"revision":"r1","baseline":[],"overrides":[],"timeline":{"adopted":true,"baseline":[{"scope":""}],"overrides":[]}}`))

		if _, err := PrepareLegacyFoldTool(func() json.RawMessage { raw, _ := st.Raw(layoutKey); return raw }(), owner, true, json.RawMessage(`false`), false); err == nil {
			t.Fatal("PrepareLegacyFoldTool succeeded on corrupt adopted row, want error")
		}
		writes := 0
		_, _, err := settings.PrepareBackgroundFoldSetting[testProfile, testProfile](
			ctx, json.RawMessage(`false`), false, false,
			func(context.Context) bool { return true }, json.RawMessage(`true`),
			func(p testProfile) json.RawMessage { return settings.SettingJSON(p.MainBackgroundFolded) },
			func(p *testProfile, on bool) { p.MainBackgroundFolded = &on },
			func(context.Context, testProfile) bool { return false },
			func() bool { return true },
			BackgroundFoldLoader(hello, "public-mgr", st, nil, true, json.RawMessage(`false`), false, settings.NewAdoptedFoldInput),
			func(context.Context, func(*testProfile, settings.ProfileEdit) error, func(testProfile) error) error {
				writes++
				return nil
			},
			func(ctx context.Context, v *testProfile, w settings.ProfileEdit, target *bool, expectedRaw json.RawMessage, fixedRev string, staleErr error) (func(context.Context), error) {
				writes++
				return ApplyProfileLegacyFoldWithRevision(ctx, hello, "public-mgr", settings.GuardedReader(w), w.Stage, func(context.Context, assistantwire.UIPlacementInvalidation) {}, &v.MainBackgroundFolded, target, expectedRaw, fixedRev, staleErr)
			},
			func(context.Context) {},
		)
		if err == nil {
			t.Fatal("PrepareBackgroundFoldSetting succeeded on corrupt adopted row, want error")
		}
		if writes != 0 || st.puts != 0 {
			t.Fatalf("corrupt row must not write: writes=%d puts=%d", writes, st.puts)
		}
	})
}

func TestBackgroundFoldSettingPreparedUnadoptedThenTakenOverBeforeCommit(t *testing.T) {
	ctx := t.Context()
	type testProfile struct {
		MainBackgroundFolded *bool  `json:"main_background_folded,omitempty"`
		Sibling              string `json:"sibling,omitempty"`
	}

	for _, mode := range []string{"confirmation_apply", "auto_reversible_custom_save", "batch_profile_edit"} {
		t.Run(mode, func(t *testing.T) {
			st := &platformtest.MemStore{}
			owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "hub-mid", ManagerID: "public-mgr"}
			hello := assistantwire.Hello{UIPlacementsOwner: owner}
			layoutKey := SettingKey(owner)
			seedProfile(t, st, `{"main_background_folded":true,"sibling":"keep"}`)

			mux := http.NewServeMux()
			published := 0
			bridge := NewStoreBackgroundActivityBridge(func() Store { return st }, func(context.Context) {})
			Routes(muxBinder(mux), "public-mgr", func() Store { return st }, func(context.Context, assistantwire.UIPlacementInvalidation) {}, nil, WithBackgroundActivityBridge(bridge))
			const path = assistantwire.UIPlacementsPath + "?view=" + assistantwire.CapabilityUIPlacementsEntryPresentationV1 + "&timeline=1"
			initial := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, owner.HubScope, "full", nil), http.StatusOK)
			if initial.Layout.Timeline == nil || initial.Layout.Timeline.Adopted {
				t.Fatalf("expected unadopted initial layout: %+v", initial.Layout.Timeline)
			}

			applyFold := func(ctx context.Context, v *testProfile, w settings.ProfileEdit, target *bool, expectedRaw json.RawMessage, fixedRev string, staleErr error) (func(context.Context), error) {
				return ApplyProfileLegacyFoldWithRevision(ctx, hello, "public-mgr", settings.GuardedReader(w), w.Stage,
					func(context.Context, assistantwire.UIPlacementInvalidation) { published++ }, &v.MainBackgroundFolded, target, expectedRaw, fixedRev, staleErr)
			}
			updateProfile := func(ctx context.Context, fn func(*testProfile, settings.ProfileEdit) error, check func(testProfile) error) error {
				var cur testProfile
				w, _, err := settings.ReadForEdit(ctx, st, &cur)
				if err != nil {
					return err
				}
				if check != nil {
					if err := check(cur); err != nil {
						return err
					}
				}
				if err := fn(&cur, w); err != nil {
					return err
				}
				raw, err := json.Marshal(cur)
				if err != nil {
					return err
				}
				return w.Put(ctx, map[string]any{settings.ProfileKey: json.RawMessage(raw)})
			}

			// 1. Prepare while timeline is still unadopted.
			prep, batchEdit, err := settings.PrepareBackgroundFoldSetting[testProfile, testProfile](
				ctx, json.RawMessage(`false`), mode == "auto_reversible_custom_save", false,
				func(context.Context) bool { return true }, json.RawMessage(`true`),
				func(p testProfile) json.RawMessage { return settings.SettingJSON(p.MainBackgroundFolded) },
				func(p *testProfile, on bool) { p.MainBackgroundFolded = &on },
				func(context.Context, testProfile) bool { return true },
				func() bool { return true },
				BackgroundFoldLoader(hello, "public-mgr", st, func(context.Context, assistantwire.UIPlacementInvalidation) { published++ }, true, json.RawMessage(`false`), mode == "auto_reversible_custom_save", settings.NewAdoptedFoldInput),
				updateProfile, applyFold, func(context.Context) {},
			)
			if err != nil || prep.ApplyFunc() == nil || batchEdit == nil {
				t.Fatalf("PrepareBackgroundFoldSetting = (%+v, batchEdit=%t, err=%v)", prep, batchEdit != nil, err)
			}

			// 2. Takeover happens while the prepared card/change is waiting to commit, adding a narrow scope override.
			takeoverPatch := encode(t, assistantwire.UIPlacementPatch{
				Owner: owner, Revision: initial.Layout.Revision,
				Operations: []assistantwire.UIPlacementOp{
					takeOverOp(initial, false),
					timelinePositionOp("web:regular", "patrol_followup", "inside"),
				},
			})
			response[assistantwire.UIPlacementReceipt](t, uiPlacementRequest(mux, http.MethodPatch, path, owner.HubScope, "full", takeoverPatch), http.StatusOK)

			// 3. Commit the prepared change: every mode must run through applyFold and update both timeline & profile atomically.
			switch mode {
			case "auto_reversible_custom_save":
				if prep.ReversibleImage() == nil || prep.ReversibleImage().CustomSave() == nil {
					t.Fatal("expected customSave on reversible image even when prepared while unadopted")
				}
				if _, err := prep.ReversibleImage().CustomSave()(ctx); err != nil {
					t.Fatalf("CustomSave after mid-flight takeover: %v", err)
				}
			case "batch_profile_edit":
				req, ok, err := settings.ParseBatchRequest(json.RawMessage(`{"changes":[{"action":"set","key":"assistant.main_background_folded","value":false}]}`))
				if err != nil || !ok {
					t.Fatalf("ParseBatchRequest: ok=%t err=%v", ok, err)
				}
				bCtx, err := settings.BeginBatch[testProfile, testProfile](ctx, req, st, map[string]any{}, func(context.Context) string { return layoutKey }, nil, func(_ map[string]any, write func() error) error { return write() })
				if err != nil {
					t.Fatalf("BeginBatch: %v", err)
				}
				b := settings.BatchFrom[testProfile, testProfile](bCtx)
				b.StageProfileEdit("assistant.main_background_folded", "saved", batchEdit)
				commit, err := b.Prepare(nil, func(ctx context.Context) error {
					var cur testProfile
					w, _, err := settings.ReadForEdit(ctx, st, &cur)
					if err != nil {
						return err
					}
					if err := b.AssignWithEdit(ctx, &cur, w); err != nil {
						return err
					}
					return b.Save(ctx, w, cur)
				}, func(context.Context) {})
				if err != nil {
					t.Fatalf("Batch.Prepare: %v", err)
				}
				if _, err := commit(ctx); err != nil {
					t.Fatalf("Batch commit after mid-flight takeover: %v", err)
				}
			default:
				if _, err := prep.ApplyFunc()(ctx); err != nil {
					t.Fatalf("Apply after mid-flight takeover: %v", err)
				}
			}

			if published == 0 {
				t.Fatal("expected placement invalidation after mid-flight takeover commit")
			}
			profileRaw, _ := st.Raw(backgroundActivityProfileKey)
			if BackgroundFoldedFromProfileJSON(profileRaw) {
				t.Fatalf("profile main_background_folded stayed true: %s", profileRaw)
			}
			if !strings.Contains(string(profileRaw), `"sibling":"keep"`) {
				t.Fatalf("profile sibling lost: %s", profileRaw)
			}
			after := response[assistantwire.UIPlacementState](t, uiPlacementRequest(mux, http.MethodGet, path, owner.HubScope, "full", nil), http.StatusOK)
			// All 7 historical global fold classes moved outside; narrow web:regular override stayed intact.
			for _, classID := range []assistantwire.UIPlacementTimelineClassID{"supervision", "conversation_relay", "patrol_followup", "scheduled_task", "settled_approval", "extension_info", "task_done_notice"} {
				requireTimelineClassPos(t, after, "global", classID, "outside")
			}
			requireTimelineClassPos(t, after, "web:regular", "patrol_followup", "inside")
			rawLayout, _ := st.Raw(layoutKey)
			if !bytes.Contains(rawLayout, []byte(`"mirrored_fold":false`)) {
				t.Fatalf("mirrored_fold not updated to false: %s", rawLayout)
			}
		})
	}
}

func TestAdoptedRowParseFailureStopsWriteWithoutLegacyFallback(t *testing.T) {
	ctx := t.Context()
	owner := assistantwire.UIPlacementOwnerRef{Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: "hub-corrupt", ManagerID: "layouts"}
	layoutKey := SettingKey(owner)
	baseRow, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, "r1", publicRecommendation().Baseline)
	if err != nil {
		t.Fatal(err)
	}
	var rowMap map[string]json.RawMessage
	if err := json.Unmarshal(baseRow.Stored, &rowMap); err != nil {
		t.Fatal(err)
	}
	rowMap["timeline"] = json.RawMessage(`{"adopted":true,"baseline":[{"scope":""}],"overrides":[]}`)
	corruptRow, err := json.Marshal(rowMap)
	if err != nil {
		t.Fatal(err)
	}

	// 1. uiplacementsadapt.Patch on a non-timeline batch must return an error when an adopted timeline fails to parse.
	nonTimelinePatch := assistantwire.UIPlacementPatch{
		Owner: owner, Revision: "r1",
		Operations: []assistantwire.UIPlacementOp{{
			Op:         assistantwire.UIPlacementOpSetVisibility,
			Target:     &assistantwire.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: messageBackgroundActivity},
			Visibility: pinned,
		}},
	}
	if rec, err := uiplacementsadapt.Patch(
		uiplacementsadapt.Record{Stored: corruptRow, EntryPresentation: true, ComposerSlots: true},
		presentationRecommendation(publicRecommendation(), true),
		nonTimelinePatch, "r2",
	); err == nil {
		t.Fatalf("uiplacementsadapt.Patch silently fell back to legacy on corrupt adopted timeline: rec=%+v", rec)
	}

	// 2. Setting.Prepare (read) must return an error on a corrupt adopted row and not write.
	st := &failingReadStore{MemStore: &platformtest.MemStore{}}
	st.SetRaw(layoutKey, corruptRow)
	seedProfile(t, st.MemStore, `{"main_background_folded":true}`)
	bridge := NewStoreBackgroundActivityBridge(func() Store { return st }, func(context.Context) {})
	setting := NewSetting("layouts", func(context.Context) assistantwire.Hello { return assistantwire.Hello{UIPlacementsOwner: owner} },
		func() Store { return st }, func(context.Context, assistantwire.UIPlacementInvalidation) {}).
		WithBackgroundActivityBridge(bridge)

	if _, err := setting.Prepare(ctx, "set", json.RawMessage(bgSettingPinValue)); err == nil {
		t.Fatal("Setting.Prepare succeeded on corrupt adopted row, want error")
	}
	if st.puts != 0 {
		t.Fatalf("Setting.Prepare wrote %d times on corrupt row", st.puts)
	}

	// 3. Setting.PrepareRestore must return an error when the restore pre-image has a corrupt adopted timeline.
	cleanRow, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, "r-live", UpgradeBaseline())
	if err != nil {
		t.Fatal(err)
	}
	undo := undoLayout{Nonce: "n1", Scopes: []assistantwire.UIPlacementScope{"global"}, Previous: corruptRow}
	reboundClean, err := uiplacementsadapt.RebindRevision(cleanRow, undo.revision())
	if err != nil {
		t.Fatal(err)
	}
	st.SetRaw(layoutKey, reboundClean.Stored)
	undoArgs, _ := json.Marshal(map[string]any{"action": "set", "key": "appearance.ui_placements", "value": map[string]any{"restore": undo}})
	if _, err := setting.PrepareRestore(ctx, undoArgs); err == nil {
		t.Fatal("Setting.PrepareRestore succeeded on corrupt adopted pre-image, want error")
	}
	if st.puts != 0 {
		t.Fatalf("Setting.PrepareRestore wrote %d times on corrupt pre-image", st.puts)
	}
}
