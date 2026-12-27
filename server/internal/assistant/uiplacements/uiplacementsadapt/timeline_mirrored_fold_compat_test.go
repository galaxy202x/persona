package uiplacementsadapt_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

func requireMirroredFoldRaw(t *testing.T, raw json.RawMessage, want bool) {
	t.Helper()
	var row struct {
		Timeline struct {
			MirroredFold *bool `json:"mirrored_fold"`
		} `json:"timeline"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	if row.Timeline.MirroredFold == nil || *row.Timeline.MirroredFold != want {
		t.Fatalf("timeline.mirrored_fold = %v, want %t in %s", row.Timeline.MirroredFold, want, raw)
	}
}

func requireNoMirroredFoldInWire(t *testing.T, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "mirrored_fold") {
		t.Fatalf("wire response leaked mirrored_fold: %s", raw)
	}
}

// oldServerStoredTimeline models the exact pre-Slice-4 storedTimelineSection (without MirroredFold)
// to keep an executable CI proof that an older server preserves mirrored_fold as an unknown member.
type oldServerStoredTimeline struct {
	Adopted   bool                           `json:"adopted,omitempty"`
	Baseline  []settingshape.Preserving[any] `json:"baseline"`
	Overrides []settingshape.Preserving[any] `json:"overrides"`
}

type oldServerStoredLayout struct {
	Owner     settingshape.Preserving[assistantwire.UIPlacementOwnerRef] `json:"owner"`
	Revision  assistantwire.UIPlacementRevision                          `json:"revision"`
	Baseline  []settingshape.Preserving[any]                             `json:"baseline"`
	Overrides []settingshape.Preserving[any]                             `json:"overrides"`
	Timeline  *settingshape.Preserving[oldServerStoredTimeline]          `json:"timeline,omitempty"`
}

func simulateOldServerTimelineWrite(t *testing.T, raw json.RawMessage, nextRev assistantwire.UIPlacementRevision) json.RawMessage {
	t.Helper()
	var row settingshape.Preserving[oldServerStoredLayout]
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatalf("old server decode: %v", err)
	}
	val := row.Value()
	val.Revision = nextRev
	if val.Timeline != nil {
		sec := val.Timeline.Value()
		updated := val.Timeline.With(sec)
		val.Timeline = &updated
	}
	out, err := json.Marshal(row.With(val))
	if err != nil {
		t.Fatalf("old server encode: %v", err)
	}
	return out
}

func fullTimelineRecommendation() assistantwire.UIPlacementRecommendation {
	rec := mixedTimelineRecommendation()
	classes := assistantwire.UIPlacementTimelineClassIDs
	catalog := make([]assistantwire.UIPlacementTimelineCatalogEntry, 0, len(classes))
	entries := make([]assistantwire.UIPlacementTimelineEntry, 0, len(classes))
	for _, id := range classes {
		pos := assistantwire.UIPlacementTimelinePositionOutside
		switch id {
		case assistantwire.UIPlacementTimelineClassIDSupervision,
			assistantwire.UIPlacementTimelineClassIDConversationRelay,
			assistantwire.UIPlacementTimelineClassIDPatrolFollowup,
			assistantwire.UIPlacementTimelineClassIDScheduledTask,
			assistantwire.UIPlacementTimelineClassIDSettledApproval,
			assistantwire.UIPlacementTimelineClassIDExtensionInfo,
			assistantwire.UIPlacementTimelineClassIDTaskDoneNotice:
			pos = assistantwire.UIPlacementTimelinePositionInside
		}
		catalog = append(catalog, assistantwire.UIPlacementTimelineCatalogEntry{ClassID: id, Hosts: []string{"web"}, DefaultPosition: pos})
		entries = append(entries, assistantwire.UIPlacementTimelineEntry{ClassID: id, Position: pos})
	}
	rec.Timeline = &assistantwire.UIPlacementTimelineRecommendation{
		Catalog: catalog,
		Baseline: []assistantwire.UIPlacementTimelineBucket{{
			Scope: "global", Entries: entries,
			InitialDisclosure: "collapsed", Grouping: "adjacent", Style: "compact",
		}},
		Disclosures: assistantwire.UIPlacementTimelineDisclosures,
		Groupings:   assistantwire.UIPlacementTimelineGroupings,
		Styles:      assistantwire.UIPlacementTimelineStyles,
	}
	return rec
}

func TestMirroredFoldPreservedAcrossOldServerAndNeverLeaks(t *testing.T) {
	rec := fullTimelineRecommendation()
	row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, presentationOwner(), "r1", mixedComposerBaseline())
	if err != nil {
		t.Fatal(err)
	}
	row.EntryPresentation = true

	// Take over with fold=false so mirrored_fold=false is written.
	taken, err := uiplacementsadapt.TakeOverTimeline(row, rec, presentationOwner(), "r1", rec.Digest, false, false, nil, "r2")
	if err != nil || taken.Rejection != nil {
		t.Fatalf("TakeOverTimeline: err=%v rejection=%+v", err, taken.Rejection)
	}
	requireMirroredFoldRaw(t, taken.Stored, false)
	requireNoMirroredFoldInWire(t, taken.Receipt)

	// Simulate rolling back to the old server and doing an edit: old server keeps mirrored_fold=false verbatim.
	afterOld := simulateOldServerTimelineWrite(t, taken.Stored, "r3")
	requireMirroredFoldRaw(t, afterOld, false)

	// Re-upgrade: read must not leak mirrored_fold.
	readRec := uiplacementsadapt.Record{Stored: afterOld, EntryPresentation: true, IncludeTimeline: true}
	state, err := uiplacementsadapt.Read(readRec, rec)
	if err != nil {
		t.Fatal(err)
	}
	requireNoMirroredFoldInWire(t, state)
}

func TestTakeOverUndoRestoresOriginalFoldAndSubsequentUndoRederives(t *testing.T) {
	rec := fullTimelineRecommendation()
	row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, presentationOwner(), "r1", mixedComposerBaseline())
	if err != nil {
		t.Fatal(err)
	}
	row.EntryPresentation = true

	// Pre-takeover fold is false; takeover + trailing edit moves supervision inside so derived fold becomes true.
	taken, err := uiplacementsadapt.TakeOverTimeline(row, rec, presentationOwner(), "r1", rec.Digest, false, false,
		[]assistantwire.UIPlacementOp{mixedPosition("global", "supervision", "inside")}, "r2")
	if err != nil || taken.Rejection != nil {
		t.Fatalf("TakeOverTimeline: err=%v rejection=%+v", err, taken.Rejection)
	}
	if taken.TargetFold == nil || !*taken.TargetFold {
		t.Fatalf("takeover derived fold = %v, want true", taken.TargetFold)
	}
	requireMirroredFoldRaw(t, taken.Stored, true)

	// Undo first takeover -> restores unadopted row AND reports TargetFold=false (original pre-takeover fold).
	undone, err := uiplacementsadapt.Patch(taken, rec, assistantwire.UIPlacementPatch{
		Owner: presentationOwner(), Revision: "r2",
		Operations: []assistantwire.UIPlacementOp{{Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: "r2"}},
	}, "r3")
	if err != nil || undone.Rejection != nil {
		t.Fatalf("undo first takeover: err=%v rejection=%+v", err, undone.Rejection)
	}
	if undone.TimelineAdopted {
		t.Fatal("undo first takeover left timeline adopted")
	}
	if undone.TargetFold == nil || *undone.TargetFold != false {
		t.Fatalf("undo first takeover TargetFold = %v, want false", undone.TargetFold)
	}

	// Take over again with fold=false (all 7 outside -> derived=false), then re-adopt recommendation (seeds inside -> derived=true),
	// then undo re-adoption -> restores adopted timeline with derived=false!
	taken2, err := uiplacementsadapt.TakeOverTimeline(undone, rec, presentationOwner(), "r3", rec.Digest, false, false, nil, "r4")
	if err != nil || taken2.Rejection != nil {
		t.Fatalf("TakeOverTimeline 2: err=%v rejection=%+v", err, taken2.Rejection)
	}
	if taken2.TargetFold == nil || *taken2.TargetFold != false {
		t.Fatalf("taken2 TargetFold = %v, want false", taken2.TargetFold)
	}
	readopted, err := uiplacementsadapt.Patch(taken2, rec, assistantwire.UIPlacementPatch{
		Owner: presentationOwner(), Revision: "r4",
		Operations: []assistantwire.UIPlacementOp{mixedTimelineAdoption("r4")},
	}, "r5")
	if err != nil || readopted.Rejection != nil {
		t.Fatalf("readopt: err=%v rejection=%+v", err, readopted.Rejection)
	}
	if readopted.TargetFold == nil || !*readopted.TargetFold {
		t.Fatalf("readopt TargetFold = %v, want true", readopted.TargetFold)
	}
	undone2, err := uiplacementsadapt.Patch(readopted, rec, assistantwire.UIPlacementPatch{
		Owner: presentationOwner(), Revision: "r5",
		Operations: []assistantwire.UIPlacementOp{{Op: assistantwire.UIPlacementOpUndoGroupedAdoption, Revision: "r5"}},
	}, "r6")
	if err != nil || undone2.Rejection != nil {
		t.Fatalf("undo readopt: err=%v rejection=%+v", err, undone2.Rejection)
	}
	if !undone2.TimelineAdopted || undone2.TargetFold == nil || *undone2.TargetFold != false {
		t.Fatalf("undo readopt adopted=%v TargetFold=%v, want adopted=true TargetFold=false", undone2.TimelineAdopted, undone2.TargetFold)
	}
	requireMirroredFoldRaw(t, undone2.Stored, false)
}

func TestRollbackOldSwitchToggleAndReupgradeReconciliation(t *testing.T) {
	rec := fullTimelineRecommendation()
	row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, presentationOwner(), "r1", mixedComposerBaseline())
	if err != nil {
		t.Fatal(err)
	}
	row.EntryPresentation = true

	// Take over with fold=true, customize supervision=outside globally and patrol_followup=outside at web:regular.
	taken, err := uiplacementsadapt.TakeOverTimeline(row, rec, presentationOwner(), "r1", rec.Digest, false, true, []assistantwire.UIPlacementOp{
		mixedPosition("global", "supervision", "outside"),
		mixedPosition("web:regular", "patrol_followup", "outside"),
		mixedPosition("global", "mode_change", "inside"),
	}, "r2")
	if err != nil || taken.Rejection != nil {
		t.Fatalf("takeover: err=%v rejection=%+v", err, taken.Rejection)
	}
	requireMirroredFoldRaw(t, taken.Stored, true)

	// Roll back to old server: old server writes a layout edit without touching mirrored_fold.
	afterRollback := simulateOldServerTimelineWrite(t, taken.Stored, "r3")
	requireMirroredFoldRaw(t, afterRollback, true)

	// Subcase A: User did NOT flip old switch (profileFold is still true) -> fine-grained choices preserved!
	noFlip, err := uiplacementsadapt.ReconcileTimelineFold(uiplacementsadapt.Record{Stored: afterRollback, EntryPresentation: true, IncludeTimeline: true}, rec, true)
	if err != nil {
		t.Fatal(err)
	}
	if noFlip.TimelineDiverged || noFlip.TargetFold == nil || !*noFlip.TargetFold {
		t.Fatalf("no-flip reconcile diverged=%v fold=%v", noFlip.TimelineDiverged, noFlip.TargetFold)
	}
	stateNoFlip, err := uiplacementsadapt.Read(noFlip, rec)
	if err != nil {
		t.Fatal(err)
	}
	if pos := effectiveTimelinePosition(stateNoFlip, "global", "supervision"); pos != "outside" {
		t.Fatalf("no-flip lost fine-grained supervision=outside: got %q", pos)
	}

	// Subcase B: User flipped old switch to false during rollback -> ReconcileTimelineFold detects mismatch and moves all 7 global classes outside, keeping mode_change and narrow scope!
	flipped, err := uiplacementsadapt.ReconcileTimelineFold(uiplacementsadapt.Record{Stored: afterRollback, EntryPresentation: true, IncludeTimeline: true}, rec, false)
	if err != nil {
		t.Fatal(err)
	}
	if !flipped.TimelineDiverged || flipped.TargetFold == nil || *flipped.TargetFold != false {
		t.Fatalf("flipped reconcile diverged=%v fold=%v", flipped.TimelineDiverged, flipped.TargetFold)
	}
	stateFlipped, err := uiplacementsadapt.Read(flipped, rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, class := range []assistantwire.UIPlacementTimelineClassID{
		"supervision", "conversation_relay", "patrol_followup", "scheduled_task", "settled_approval", "extension_info", "task_done_notice",
	} {
		if pos := effectiveTimelinePosition(stateFlipped, "global", class); pos != "outside" {
			t.Fatalf("after rollback toggle off, global %s = %q, want outside", class, pos)
		}
	}
	if pos := effectiveTimelinePosition(stateFlipped, "global", "mode_change"); pos != "inside" {
		t.Fatalf("non-legacy class mode_change changed to %q", pos)
	}

	// Next write solidifies mirrored_fold=false.
	solidified, err := uiplacementsadapt.ApplyLegacyFold(uiplacementsadapt.Record{Stored: afterRollback, EntryPresentation: true, IncludeTimeline: true}, rec, false, false, "r4")
	if err != nil {
		t.Fatal(err)
	}
	if !solidified.TimelineChanged {
		t.Fatal("expected rollback divergence to solidify on next write")
	}
	requireMirroredFoldRaw(t, solidified.Stored, false)
}

// TestLegacyAdoptedTimelineWithoutMirroredFoldPreservesTimelineOnFirstUpgrade pins the intentional
// first-upgrade contract for rows adopted under pre-Slice-4 timeline_v1 (where mirrored_fold did not
// exist and the legacy boolean was independent of the timeline): missing mirrored_fold treats the
// stored timeline as authoritative instead of overwriting it from profileFold, and the first write
// backfills mirrored_fold.
func TestLegacyAdoptedTimelineWithoutMirroredFoldPreservesTimelineOnFirstUpgrade(t *testing.T) {
	rec := fullTimelineRecommendation()
	stripMirroredFold := func(t *testing.T, raw json.RawMessage) json.RawMessage {
		t.Helper()
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		var tl map[string]json.RawMessage
		if err := json.Unmarshal(doc["timeline"], &tl); err != nil {
			t.Fatal(err)
		}
		delete(tl, "mirrored_fold")
		tlBytes, err := json.Marshal(tl)
		if err != nil {
			t.Fatal(err)
		}
		doc["timeline"] = tlBytes
		out, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), "mirrored_fold") {
			t.Fatalf("failed to strip mirrored_fold: %s", out)
		}
		return out
	}

	t.Run("derived_true_preserved_when_profile_false", func(t *testing.T) {
		row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, presentationOwner(), "r1", mixedComposerBaseline())
		if err != nil {
			t.Fatal(err)
		}
		row.EntryPresentation = true
		taken, err := uiplacementsadapt.TakeOverTimeline(row, rec, presentationOwner(), "r1", rec.Digest, false, true, []assistantwire.UIPlacementOp{
			mixedPosition("global", "supervision", "outside"),
			mixedPosition("global", "patrol_followup", "outside"),
			mixedPosition("global", "mode_change", "inside"),
		}, "r2")
		if err != nil || taken.Rejection != nil {
			t.Fatalf("TakeOverTimeline: err=%v rejection=%+v", err, taken.Rejection)
		}
		legacyRaw := stripMirroredFold(t, taken.Stored)

		reconciled, err := uiplacementsadapt.ReconcileTimelineFold(
			uiplacementsadapt.Record{Stored: legacyRaw, EntryPresentation: true, IncludeTimeline: true},
			rec, false,
		)
		if err != nil {
			t.Fatal(err)
		}
		if !reconciled.TimelineAdopted || reconciled.TimelineDiverged {
			t.Fatalf("reconciled adopted=%v diverged=%v, want adopted=true diverged=false", reconciled.TimelineAdopted, reconciled.TimelineDiverged)
		}
		if reconciled.TargetFold == nil || !*reconciled.TargetFold {
			t.Fatalf("reconciled TargetFold = %v, want true (derived from timeline)", reconciled.TargetFold)
		}
		state, err := uiplacementsadapt.Read(reconciled, rec)
		if err != nil {
			t.Fatal(err)
		}
		if pos := effectiveTimelinePosition(state, "global", "supervision"); pos != "outside" {
			t.Fatalf("global supervision = %q, want outside", pos)
		}
		if pos := effectiveTimelinePosition(state, "global", "patrol_followup"); pos != "outside" {
			t.Fatalf("global patrol_followup = %q, want outside", pos)
		}
		if pos := effectiveTimelinePosition(state, "global", "scheduled_task"); pos != "inside" {
			t.Fatalf("global scheduled_task = %q, want inside", pos)
		}
		if pos := effectiveTimelinePosition(state, "global", "mode_change"); pos != "inside" {
			t.Fatalf("global mode_change = %q, want inside", pos)
		}

		// First subsequent timeline write backfills mirrored_fold.
		patched, err := uiplacementsadapt.Patch(
			uiplacementsadapt.Record{Stored: legacyRaw, EntryPresentation: true, IncludeTimeline: true},
			rec,
			assistantwire.UIPlacementPatch{
				Owner: presentationOwner(), Revision: "r2",
				Operations: []assistantwire.UIPlacementOp{mixedPosition("global", "mode_change", "outside")},
			},
			"r3",
		)
		if err != nil || patched.Rejection != nil {
			t.Fatalf("Patch backfill: err=%v rejection=%+v", err, patched.Rejection)
		}
		requireMirroredFoldRaw(t, patched.Stored, true)
	})

	t.Run("derived_false_preserved_when_profile_true", func(t *testing.T) {
		row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, presentationOwner(), "r1", mixedComposerBaseline())
		if err != nil {
			t.Fatal(err)
		}
		row.EntryPresentation = true
		taken, err := uiplacementsadapt.TakeOverTimeline(row, rec, presentationOwner(), "r1", rec.Digest, false, false, nil, "r2")
		if err != nil || taken.Rejection != nil {
			t.Fatalf("TakeOverTimeline: err=%v rejection=%+v", err, taken.Rejection)
		}
		legacyRaw := stripMirroredFold(t, taken.Stored)

		reconciled, err := uiplacementsadapt.ReconcileTimelineFold(
			uiplacementsadapt.Record{Stored: legacyRaw, EntryPresentation: true, IncludeTimeline: true},
			rec, true,
		)
		if err != nil {
			t.Fatal(err)
		}
		if !reconciled.TimelineAdopted || reconciled.TimelineDiverged {
			t.Fatalf("reconciled adopted=%v diverged=%v, want adopted=true diverged=false", reconciled.TimelineAdopted, reconciled.TimelineDiverged)
		}
		if reconciled.TargetFold == nil || *reconciled.TargetFold {
			t.Fatalf("reconciled TargetFold = %v, want false (derived from timeline)", reconciled.TargetFold)
		}
		state, err := uiplacementsadapt.Read(reconciled, rec)
		if err != nil {
			t.Fatal(err)
		}
		for _, class := range []assistantwire.UIPlacementTimelineClassID{
			"supervision", "conversation_relay", "patrol_followup", "scheduled_task", "settled_approval", "extension_info", "task_done_notice",
		} {
			if pos := effectiveTimelinePosition(state, "global", class); pos != "outside" {
				t.Fatalf("global %s = %q, want outside", class, pos)
			}
		}
	})
}

func effectiveTimelinePosition(state assistantwire.UIPlacementState, scope assistantwire.UIPlacementScope, class assistantwire.UIPlacementTimelineClassID) assistantwire.UIPlacementTimelinePosition {
	for _, b := range state.EffectiveTimeline {
		if b.Scope != scope {
			continue
		}
		for _, e := range b.Entries {
			if e.ClassID == class {
				return e.Position
			}
		}
	}
	return ""
}
