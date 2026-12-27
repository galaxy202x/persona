package uiplacementsadapt

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// protectedUndoKey is the row member holding the single latest grouped-adoption restore record.
const protectedUndoKey = "protected_undo"

// ProtectedUndoProjection exposes the availability summary for a marker bound to the current revision. The large
// previous image is never projected. A marker whose committed revision no longer equals the current revision is stale
// and is hidden, which is exactly the fail-closed availability rule.
func ProtectedUndoProjection(row storedLayout) *assistantwire.UIPlacementProtectedUndo {
	marker := row.ProtectedUndo
	if marker == nil || marker.CommittedRevision == "" || marker.CommittedRevision != row.Revision {
		return nil
	}
	return &assistantwire.UIPlacementProtectedUndo{
		Revision: marker.CommittedRevision,
		PresetID: marker.PresetID,
		Scopes:   slices.Clone(marker.Scopes),
	}
}

// OperationScopes collects the scopes a batch changes. Adoption confirms name their own targets; every other op names
// its target. A target-less op (the protected undo itself) contributes nothing here; its broadcast scopes come from
// the consumed marker.
func OperationScopes(operations []assistantwire.UIPlacementOp) []assistantwire.UIPlacementScope {
	var scopes []assistantwire.UIPlacementScope
	add := func(scope assistantwire.UIPlacementScope) {
		if scope == "" || slices.Contains(scopes, scope) {
			return
		}
		scopes = append(scopes, scope)
	}
	for _, op := range operations {
		if op.Op == assistantwire.UIPlacementOpAdoptRecommendation {
			for _, confirmation := range op.Confirmed {
				add(confirmation.Target.Scope)
			}
			continue
		}
		if op.Op == assistantwire.UIPlacementOpAdoptTimelineBaseline || op.Op == assistantwire.UIPlacementOpTakeOverTimeline {
			// The recommendation baseline can name every inherited layer; invalidate all shared projections.
			add("global")
			add("compact")
			add("regular")
			continue
		}
		switch op.Op {
		case assistantwire.UIPlacementOpSetTimelinePosition,
			assistantwire.UIPlacementOpSetTimelineScene,
			assistantwire.UIPlacementOpClearTimelineOverride:
			add(op.Scope)
			continue
		}
		if op.Target != nil {
			add(op.Target.Scope)
		}
	}
	return scopes
}

// hasGroupedAdoption reports whether the batch carries an explicit recommendation, timeline baseline adoption, or takeover.
func hasGroupedAdoption(operations []assistantwire.UIPlacementOp) bool {
	return slices.ContainsFunc(operations, func(op assistantwire.UIPlacementOp) bool {
		return op.Op == assistantwire.UIPlacementOpAdoptRecommendation ||
			op.Op == assistantwire.UIPlacementOpAdoptTimelineBaseline ||
			op.Op == assistantwire.UIPlacementOpTakeOverTimeline
	})
}

// RebindRevision returns the prior row image under a fresh revision, preserving every other member verbatim. It is the
// shared previous-image/revision-binding helper for the audit restore in uiplacementshttp and the protected undo. It
// moves the row through Record, the adapter's allowed carrier, rather than handing a raw persistence type across.
func RebindRevision(previous Record, next assistantwire.UIPlacementRevision) (Record, error) {
	raw, err := rebindRow(previous.Stored, next, false)
	if err != nil {
		return Record{}, err
	}
	return Record{EntryPresentation: previous.EntryPresentation, Stored: raw}, nil
}

// rebindRow rewrites only the revision member of a stored row image, optionally dropping the consumed protected-undo
// slot. Every other member, including unknown ones, survives as its original JSON value.
func rebindRow(previous json.RawMessage, next assistantwire.UIPlacementRevision, clearProtected bool) (json.RawMessage, error) {
	var row map[string]json.RawMessage
	if err := json.Unmarshal(previous, &row); err != nil {
		return nil, err
	}
	revision, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	row["revision"] = revision
	if clearProtected {
		delete(row, protectedUndoKey)
	}
	return json.Marshal(row)
}

// restoreProtectedImage rebuilds the exact pre-adoption row image under a fresh revision and drops the consumed
// protected-undo slot, so the record cannot be replayed and no older marker is resurrected.
func restoreProtectedImage(previous json.RawMessage, next assistantwire.UIPlacementRevision) (json.RawMessage, error) {
	return rebindRow(previous, next, true)
}

// stripProtectedUndo removes only the top-level protected-undo member from a row image. When a new grouped adoption
// captures the current row as its pre-image, that row already holds the marker for the previous adoption; storing it
// verbatim would nest every earlier snapshot inside the next `previous` and grow the record recursively until it
// breached the 256 KiB limit. The replaced marker is discarded from the image, while every other member (including
// unknown fields and the full layout) survives untouched as its original JSON value.
func stripProtectedUndo(previous json.RawMessage) (json.RawMessage, error) {
	var row map[string]json.RawMessage
	if err := json.Unmarshal(previous, &row); err != nil {
		return nil, err
	}
	delete(row, protectedUndoKey)
	return json.Marshal(row)
}

// recordPlanProtectedUndo binds the single-slot protected undo marker for an apply_plan commit using only the scopes
// actually written. A no-op plan (no actual layout change or empty written scopes) does not occupy the undo slot.
// When an unadopted plan actually wrote the legacy fold boolean, previousFold preserves the pre-write fold value so
// undo_grouped_adoption restores it atomically even when stored layout visibility matched the plan target.
func recordPlanProtectedUndo(
	stored *storedLayout,
	previous json.RawMessage,
	actualScopes []assistantwire.UIPlacementScope,
	presetID assistantwire.UIPlacementPresetID,
	timelineOnly bool,
	layoutChanged bool,
	next assistantwire.UIPlacementRevision,
	previousFold *bool,
) error {
	if !layoutChanged || len(actualScopes) == 0 {
		return nil
	}
	image, err := stripProtectedUndo(previous)
	if err != nil {
		return err
	}
	stored.ProtectedUndo = &storedProtectedUndo{
		CommittedRevision: next,
		PresetID:          presetID,
		Scopes:            slices.Clone(actualScopes),
		Previous:          image,
		TimelineOnly:      timelineOnly && previousFold == nil,
		PreviousFold:      previousFold,
	}
	return nil
}

// patchProtectedUndo validates the revision-bound restore inside the caller's locked transaction. Every mismatch is a
// reread conflict that changes nothing; only the exact matching commit restores the pre-image and consumes the record.
func patchProtectedUndo(current Record, row settingshape.Preserving[storedLayout], recommendation assistantwire.UIPlacementRecommendation, rec uiplacements.Recommendation, request assistantwire.UIPlacementPatch, op assistantwire.UIPlacementOp, next assistantwire.UIPlacementRevision) (Record, error) {
	currentRow := row.Value()
	conflict := func() Record {
		return Record{Rejection: &assistantwire.UIPlacementRejection{
			Code: assistantwire.UIPlacementRejectCodeRevisionConflict, Reread: true,
		}}
	}
	if request.Owner != currentRow.Owner.Value() {
		return Record{Rejection: &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeOwnerMismatch}}, nil
	}
	marker := currentRow.ProtectedUndo
	if marker == nil || len(marker.Previous) == 0 {
		return conflict(), nil
	}
	// The patch top-level revision is the base revision the client read and is part of the batch contract; the
	// singleton-undo branch bypasses decoder/Decide, so validate it here exactly as Decide does. It must be present and
	// equal the current layout revision, or the request is stale and must reread without touching the record.
	if request.Revision == "" || request.Revision != currentRow.Revision {
		return conflict(), nil
	}
	// The op must carry the revision the client saw, and the row must still be the exact commit the marker binds.
	if op.Revision == "" || op.Revision != currentRow.Revision {
		return conflict(), nil
	}
	if currentRow.Revision != marker.CommittedRevision {
		return conflict(), nil
	}
	restored, err := restoreProtectedImage(marker.Previous, next)
	if err != nil {
		return Record{}, err
	}
	var restoredRow settingshape.Preserving[storedLayout]
	if err := json.Unmarshal(restored, &restoredRow); err != nil {
		return Record{}, err
	}
	if restoredRow.Value().Owner.Value() != currentRow.Owner.Value() {
		return conflict(), nil
	}
	beforeFoldKnown := false
	beforeDerivedFold := false
	if currentRow.Timeline != nil && currentRow.Timeline.Value().Adopted {
		currentTimeline, timelineErr := restoreStoredTimeline(currentRow.Timeline.Value())
		if timelineErr != nil {
			return Record{}, timelineErr
		}
		currentLayout, layoutErr := restore(currentRow.layout(current.EntryPresentation))
		if layoutErr != nil {
			return Record{}, layoutErr
		}
		derived, derivedErr := derivedLegacyFoldBool(currentLayout.WithTimeline(currentTimeline), rec)
		if derivedErr != nil {
			return Record{}, derivedErr
		}
		beforeFoldKnown = true
		beforeDerivedFold = derived
	}
	timelineOnly := marker.TimelineOnly
	var targetFold *bool
	timelineAdopted := false
	if restoredRow.Value().Timeline != nil && restoredRow.Value().Timeline.Value().Adopted {
		timelineAdopted = true
		timelineOnly = false
		restoredTimeline, timelineErr := restoreStoredTimeline(restoredRow.Value().Timeline.Value())
		if timelineErr != nil {
			return Record{}, timelineErr
		}
		restoredLayout, layoutErr := restore(restoredRow.Value().layout(current.EntryPresentation))
		if layoutErr != nil {
			return Record{}, layoutErr
		}
		restoredLayout = restoredLayout.WithTimeline(restoredTimeline)
		derived, derivedErr := derivedLegacyFoldBool(restoredLayout, rec)
		if derivedErr != nil {
			return Record{}, derivedErr
		}
		targetFold = &derived
		storedVal := restoredRow.Value()
		if storedVal.Timeline.Value().MirroredFold == nil || *storedVal.Timeline.Value().MirroredFold != derived {
			section := storedVal.Timeline.Value()
			section.MirroredFold = &derived
			updated := storedVal.Timeline.With(section)
			storedVal.Timeline = &updated
			restored, err = json.Marshal(restoredRow.With(storedVal))
			if err != nil {
				return Record{}, err
			}
			if err := json.Unmarshal(restored, &restoredRow); err != nil {
				return Record{}, err
			}
		}
	} else if marker.PreviousFold != nil {
		// Undoing the first timeline takeover or an unadopted apply_plan that wrote the legacy fold boolean
		// restores the pre-write legacy fold boolean alongside the unadopted row.
		fold := *marker.PreviousFold
		targetFold = &fold
		timelineOnly = false
	}
	visible, err := shownReceipt(current, recommendation, restoredRow)
	if err != nil {
		return Record{}, err
	}
	receipt := &assistantwire.UIPlacementReceipt{Layout: visible}
	projectTimelineMembership(&receipt.Layout, current.IncludeTimeline)
	foldChanged := targetFold != nil && (!beforeFoldKnown || *targetFold != beforeDerivedFold)
	return Record{
		EntryPresentation: current.EntryPresentation,
		Stored:            restored,
		Receipt:           receipt,
		Scopes:            slices.Clone(marker.Scopes),
		TimelineOnly:      timelineOnly,
		TargetFold:        targetFold,
		TimelineAdopted:   timelineAdopted,
		FoldChanged:       foldChanged,
	}, nil
}
