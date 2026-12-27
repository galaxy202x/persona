package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// checkedSettingsStore is the manager database's revision-checked multi-row transaction. It is the same facility the
// approved settings batch uses: every expected row is compared and every value is written in one database transaction,
// so a conflict or an error rolls all of them back.
type checkedSettingsStore interface {
	SettingsWithRevisions(context.Context, map[string]any) (map[string]int64, error)
	CompareSettingsRevisions(context.Context, map[string]int64, map[string]any) (map[string]int64, bool, error)
}

// A definite compare conflict is replayed against a fresh snapshot. A layout change then fails the adapter's own
// revision check and becomes the usual 409; only an independent profile edit can let the same request commit.
const backgroundPatchAttempts = 8

// patchChecked commits the public layout row and, when the batch moves the managed fold leaf or changes an adopted
// timeline's derived fold (or undoes first takeover), the canonical profile field in one checked settings transaction.
// Notifications run only after that transaction commits.
func (h handler) patchChecked(w http.ResponseWriter, ctx context.Context, st checkedSettingsStore, owner assistantwire.UIPlacementOwnerRef,
	view placementView, req assistantwire.UIPlacementPatch) {
	layoutKey := settingKey(owner)
	for attempt := 1; ; attempt++ {
		var beforeRaw, profileRaw json.RawMessage
		readMap := map[string]any{layoutKey: &beforeRaw}
		if h.backgroundActivity != nil {
			readMap[backgroundActivityProfileKey] = &profileRaw
		}
		revisions, err := st.SettingsWithRevisions(ctx, readMap)
		if err != nil {
			unavailable(w)
			return
		}
		switch {
		case req.Owner != owner:
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeOwnerMismatch})
			return
		case !validBatchSize(req.Operations):
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
			return
		case len(beforeRaw) == 0:
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeRevisionConflict, Reread: true})
			return
		}

		profileFold := BackgroundFoldedFromProfileJSON(profileRaw)
		reconciled, _, beforeAdopted, err := reconcileReadWithFold(beforeRaw, view, profileFold)
		if err != nil {
			unavailable(w)
			return
		}
		workingRaw := beforeRaw
		if reconciled.TimelineDiverged {
			workingRaw = reconciled.Stored
		}
		record := view.record(workingRaw)
		if hasTimelineAdoption(req.Operations) || beforeAdopted {
			fold := profileFold
			record.TimelineFold = &fold
		}
		update, err := uiplacementsadapt.Patch(record, recommendationWithTimeline(view, beforeAdopted), req, newRevision())
		if err != nil {
			unavailable(w)
			return
		}
		if update.Rejection != nil {
			reject(w, *update.Rejection)
			return
		}
		if len(update.Stored) > maxRecordBytes {
			apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, errors.New(http.StatusText(http.StatusRequestEntityTooLarge)))
			return
		}

		values := map[string]any{layoutKey: update.Stored}
		expected := map[string]int64{layoutKey: revisions[layoutKey]}
		writeProfile := false
		var writeFoldValue bool
		if h.backgroundActivity != nil {
			if update.TargetFold != nil {
				// Adopted timeline or first-takeover undo: fence the profile row against concurrent edits and
				// write the profile row atomically whenever its resolved fold differs from TargetFold.
				expected[backgroundActivityProfileKey] = revisions[backgroundActivityProfileKey]
				if *update.TargetFold != profileFold {
					writeProfile = true
					writeFoldValue = *update.TargetFold
				}
			} else if !update.TimelineOnly {
				targetVis, sync := backgroundCommittedSync(beforeRaw, update.Stored, view, req.Operations)
				requestedVis, explicitSet := backgroundActivityVisibility(req.Operations)
				if sync || explicitSet {
					visibility := requestedVis
					if sync {
						visibility = targetVis
					}
					folded, supported := BackgroundActivityFolded(visibility)
					if !supported {
						unavailable(w)
						return
					}
					expected[backgroundActivityProfileKey] = revisions[backgroundActivityProfileKey]
					writeProfile = true
					writeFoldValue = folded
				}
			}
		}
		if writeProfile {
			nextProfile, err := mergeBackgroundActivityFold(profileRaw, writeFoldValue)
			if err != nil {
				unavailable(w)
				return
			}
			values[backgroundActivityProfileKey] = nextProfile
		}

		_, saved, err := st.CompareSettingsRevisions(ctx, expected, values)
		if err != nil {
			unavailable(w)
			return
		}
		if !saved {
			if attempt >= backgroundPatchAttempts {
				reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeRevisionConflict, Reread: true})
				return
			}
			continue
		}

		if writeProfile {
			h.backgroundActivity.profileCommitted(ctx)
		}
		scopes := update.Scopes
		if len(scopes) == 0 {
			scopes = changedScopes(req.Operations)
		}
		notify(ctx, h.publish, assistantwire.UIPlacementInvalidation{
			Owner: owner, Revision: update.Receipt.Layout.Revision, Scopes: scopes,
		})
		apierr.WriteJSON(w, update.Receipt)
		return
	}
}
