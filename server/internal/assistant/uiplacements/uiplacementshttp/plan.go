package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// PlanCatalogSource isolates plan-specific metadata (preset global targets, protection/lock rules, legacy fold target)
// provided by catalog task C. Frozen released defaults are supplied through WithReleasedCatalog.
type PlanCatalogSource = uiplacementsadapt.UIPlacementPlanCatalog

// WithPlanCatalogSource optionally supplies a separate plan catalog source when the injected ReleasedSource
// does not itself implement PlanCatalogSource. Production assembly injects uiplacementscatalog.DefaultReleasedSource()
// once via WithReleasedCatalog, which satisfies both ReleasedSource and PlanCatalogSource.
func WithPlanCatalogSource(source PlanCatalogSource) RouteOption {
	return func(h *handler) { h.planCatalog = source }
}

func (h handler) resolvedPlanCatalog() PlanCatalogSource {
	if h.planCatalog != nil {
		return h.planCatalog
	}
	if source, ok := h.released.(PlanCatalogSource); ok {
		return source
	}
	return nil
}

func (h handler) planReady() bool {
	return h.released != nil && h.resolvedPlanCatalog() != nil
}

func (h handler) servePlan(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
		return
	}
	owner := assistantwire.UIPlacementOwnerRef{
		HubScope: r.Header.Get(assistantwire.UIPlacementHubHeader), ManagerID: h.manager,
		Kind: assistantwire.UIPlacementOwnerKindHubPublic,
	}
	st := h.store()
	if owner.HubScope == "" || st == nil || !h.planReady() {
		unavailable(w)
		return
	}
	query := r.URL.Query()
	if query.Has(assistantwire.UIPlacementResolvedQuery) {
		reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
		return
	}
	view, ok := h.resolvePublicView(query)
	if !ok {
		reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
		return
	}
	scope, source, ok := parsePlanQuery(query)
	if !ok {
		reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
		return
	}

	ctx, key := r.Context(), settingKey(owner)
	stored, err := h.readOrInitPublicRow(ctx, st, key, owner)
	if err != nil {
		unavailable(w)
		return
	}

	profileFold := true
	if h.backgroundActivity != nil {
		folded, foldErr := h.backgroundActivity.Folded(ctx)
		if foldErr != nil {
			unavailable(w)
			return
		}
		profileFold = folded
	}
	reconciled, effectiveFold, adopted, err := reconcileReadWithFold(stored, view, profileFold)
	if err != nil {
		unavailable(w)
		return
	}
	workingRaw := stored
	if reconciled.TimelineDiverged {
		workingRaw = reconciled.Stored
	}
	record := view.record(workingRaw)
	record.BotsListed = h.bots.now()
	if h.backgroundActivity != nil || adopted {
		f := effectiveFold
		record.TimelineFold = &f
	}
	plan, rej, err := uiplacementsadapt.Plan(record, view.recommendation, h.released, h.resolvedPlanCatalog(), scope, source)
	if err != nil {
		unavailable(w)
		return
	}
	if rej != nil {
		reject(w, *rej)
		return
	}
	apierr.WriteJSON(w, plan)
}

func (h handler) resolvePublicView(query url.Values) (placementView, bool) {
	timelineRequested := query.Has(assistantwire.UIPlacementTimelineQuery)
	composerSlotsRequested := query.Has(assistantwire.UIPlacementComposerSlotsQuery)
	if timelineRequested && !assistantwire.ValidUIPlacementTimelineQuery(query) {
		return placementView{}, false
	}
	if composerSlotsRequested && !assistantwire.ValidUIPlacementComposerSlotsQuery(query) {
		return placementView{}, false
	}
	view := placementView{recommendation: h.public, templates: h.templates()}
	if values, requested := query["view"]; requested {
		if len(values) != 1 || values[0] != assistantwire.CapabilityUIPlacementsEntryPresentationV1 {
			return placementView{}, false
		}
		view.recommendation, view.unified = h.presentation, true
		if composerSlotsRequested {
			view.recommendation = h.composerSlots
			view.composerSlots = true
		}
	} else if composerSlotsRequested {
		return placementView{}, false
	}
	if timelineRequested {
		view.timeline = true
		view.recommendation = timelineRecommendation(view.recommendation)
	}
	return view, true
}

func parsePlanQuery(query url.Values) (assistantwire.UIPlacementScope, assistantwire.UIPlacementPlanSource, bool) {
	scopeValues := query[assistantwire.UIPlacementPlanScopeQuery]
	sourceValues := query[assistantwire.UIPlacementPlanSourceQuery]
	presetValues, hasPreset := query[assistantwire.UIPlacementPlanPresetQuery]
	if len(scopeValues) != 1 || strings.TrimSpace(scopeValues[0]) == "" {
		return "", assistantwire.UIPlacementPlanSource{}, false
	}
	if len(sourceValues) != 1 {
		return "", assistantwire.UIPlacementPlanSource{}, false
	}
	source := assistantwire.UIPlacementPlanSource{
		Kind: assistantwire.UIPlacementPlanSourceKind(sourceValues[0]),
	}
	switch source.Kind {
	case assistantwire.UIPlacementPlanSourceKindRecommendation:
		if hasPreset {
			return "", assistantwire.UIPlacementPlanSource{}, false
		}
	case assistantwire.UIPlacementPlanSourceKindPreset:
		if !hasPreset || len(presetValues) != 1 || strings.TrimSpace(presetValues[0]) == "" {
			return "", assistantwire.UIPlacementPlanSource{}, false
		}
		source.PresetID = assistantwire.UIPlacementPresetID(presetValues[0])
	default:
		return "", assistantwire.UIPlacementPlanSource{}, false
	}
	return assistantwire.UIPlacementScope(scopeValues[0]), source, true
}

func (h handler) readOrInitPublicRow(ctx context.Context, st Store, key string, owner assistantwire.UIPlacementOwnerRef) (json.RawMessage, error) {
	var stored json.RawMessage
	found, err := st.Setting(ctx, key, &stored)
	if err == nil && !found {
		stored, err = st.UpdateSetting(ctx, key, func(current json.RawMessage) (json.RawMessage, error) {
			if len(current) != 0 {
				return nil, nil
			}
			baseline := h.public.Baseline
			if h.initialPublic != nil {
				baseline = h.initialPublic()
			}
			row, initErr := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, newRevision(), baseline)
			if initErr != nil {
				return nil, initErr
			}
			if len(row.Stored) > maxRecordBytes {
				return nil, errRecordTooLarge
			}
			return row.Stored, nil
		})
	}
	return stored, err
}

func hasApplyPlanOp(ops []assistantwire.UIPlacementOp) bool {
	return slices.ContainsFunc(ops, func(op assistantwire.UIPlacementOp) bool {
		return op.Op == assistantwire.UIPlacementOpApplyPlan
	})
}

func applyPlanTargetsBackgroundActivity(ops []assistantwire.UIPlacementOp) bool {
	if len(ops) != 1 || ops[0].Op != assistantwire.UIPlacementOpApplyPlan {
		return false
	}
	prefix := string(messageProcessBlocks) + ":" + string(messageBackgroundActivity) + ":"
	for _, key := range ops[0].Selected {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func (h handler) patchApplyPlan(w http.ResponseWriter, r *http.Request, st Store, owner assistantwire.UIPlacementOwnerRef, view placementView, req assistantwire.UIPlacementPatch) {
	if !h.planReady() {
		unavailable(w)
		return
	}
	if len(req.Operations) != 1 || req.Operations[0].Op != assistantwire.UIPlacementOpApplyPlan || req.PresetID != "" {
		reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
		return
	}
	if owner.Kind == assistantwire.UIPlacementOwnerKindHubPublic && h.backgroundActivity.commitsProfileRow() {
		if checked, ok := st.(checkedSettingsStore); ok {
			h.patchApplyPlanChecked(w, r.Context(), checked, owner, view, req)
			return
		}
	}

	ctx := r.Context()
	var legacyFold *bool
	if owner.Kind == assistantwire.UIPlacementOwnerKindHubPublic && h.backgroundActivity != nil {
		folded, err := h.backgroundActivity.Folded(ctx)
		if err != nil {
			unavailable(w)
			return
		}
		legacyFold = &folded
	}

	var result uiplacementsadapt.Record
	var beforeRaw json.RawMessage
	_, err := st.UpdateSetting(ctx, settingKey(owner), func(current json.RawMessage) (json.RawMessage, error) {
		switch {
		case req.Owner != owner:
			result.Rejection = &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeOwnerMismatch}
		case len(current) == 0:
			result.Rejection = &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeRevisionConflict, Reread: true}
		default:
			beforeRaw = append(json.RawMessage(nil), current...)
			profileFold := true
			if legacyFold != nil {
				profileFold = *legacyFold
			}
			reconciled, effectiveFold, adopted, recErr := reconcileReadWithFold(current, view, profileFold)
			if recErr != nil {
				return nil, recErr
			}
			workingRaw := current
			if reconciled.TimelineDiverged {
				workingRaw = reconciled.Stored
			}
			record := view.record(workingRaw)
			if legacyFold != nil || adopted {
				f := effectiveFold
				record.TimelineFold = &f
			}
			record.BotsListed = owner.Kind == assistantwire.UIPlacementOwnerKindHubPublic && h.bots.now()
			update, applyErr := uiplacementsadapt.ApplyPlan(record, recommendationWithTimeline(view, adopted), h.released, h.resolvedPlanCatalog(), req, newRevision())
			if applyErr != nil {
				return nil, applyErr
			}
			if len(update.Stored) > maxRecordBytes {
				return nil, errRecordTooLarge
			}
			result = update
		}
		return result.Stored, nil
	})
	switch {
	case errors.Is(err, errRecordTooLarge):
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, errors.New(http.StatusText(http.StatusRequestEntityTooLarge)))
	case err != nil:
		unavailable(w)
	case result.Rejection != nil:
		reject(w, *result.Rejection)
	default:
		if len(result.Stored) == 0 {
			// No-op apply_plan: no write, no undo slot occupied, no invalidation.
			apierr.WriteJSON(w, result.Receipt)
			return
		}
		if h.backgroundActivity != nil && owner.Kind == assistantwire.UIPlacementOwnerKindHubPublic && !result.TimelineOnly {
			if result.TargetFold != nil {
				if legacyFold == nil || *result.TargetFold != *legacyFold {
					if syncErr := h.backgroundActivity.SetVisibility(ctx, BackgroundActivityVisibility(*result.TargetFold)); syncErr != nil {
						unavailable(w)
						return
					}
				}
			} else if targetVis, sync := applyPlanBackgroundSync(beforeRaw, result.Stored, view, req.Operations); sync {
				if syncErr := h.backgroundActivity.SetVisibility(ctx, targetVis); syncErr != nil {
					unavailable(w)
					return
				}
			}
		}
		if len(result.Scopes) > 0 {
			notify(ctx, h.publish, assistantwire.UIPlacementInvalidation{
				Owner: owner, Revision: result.Receipt.Layout.Revision, Scopes: result.Scopes,
			})
		}
		apierr.WriteJSON(w, result.Receipt)
	}
}

func (h handler) patchApplyPlanChecked(w http.ResponseWriter, ctx context.Context, st checkedSettingsStore, owner assistantwire.UIPlacementOwnerRef, view placementView, req assistantwire.UIPlacementPatch) {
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
		case len(beforeRaw) == 0:
			reject(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeRevisionConflict, Reread: true})
			return
		}

		profileFold := BackgroundFoldedFromProfileJSON(profileRaw)
		reconciled, effectiveFold, beforeAdopted, err := reconcileReadWithFold(beforeRaw, view, profileFold)
		if err != nil {
			unavailable(w)
			return
		}
		workingRaw := beforeRaw
		if reconciled.TimelineDiverged {
			workingRaw = reconciled.Stored
		}

		record := view.record(workingRaw)
		if h.backgroundActivity != nil || beforeAdopted {
			f := effectiveFold
			record.TimelineFold = &f
		}
		record.BotsListed = owner.Kind == assistantwire.UIPlacementOwnerKindHubPublic && h.bots.now()
		update, err := uiplacementsadapt.ApplyPlan(record, recommendationWithTimeline(view, beforeAdopted), h.released, h.resolvedPlanCatalog(), req, newRevision())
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
		if len(update.Stored) == 0 {
			apierr.WriteJSON(w, update.Receipt)
			return
		}

		values := map[string]any{layoutKey: update.Stored}
		expected := map[string]int64{layoutKey: revisions[layoutKey]}
		writeFold := false
		var writeFoldValue bool
		if h.backgroundActivity != nil {
			if beforeAdopted {
				targetFold := update.TargetFold
				if targetFold == nil {
					targetFold = reconciled.TargetFold
				}
				if targetFold != nil {
					expected[backgroundActivityProfileKey] = revisions[backgroundActivityProfileKey]
					if *targetFold != profileFold {
						writeFold = true
						writeFoldValue = *targetFold
					}
				}
			} else if !update.TimelineOnly {
				if targetVis, sync := applyPlanBackgroundSync(beforeRaw, update.Stored, view, req.Operations); sync {
					folded, supported := BackgroundActivityFolded(targetVis)
					if !supported {
						unavailable(w)
						return
					}
					expected[backgroundActivityProfileKey] = revisions[backgroundActivityProfileKey]
					writeFold = true
					writeFoldValue = folded
				}
			}
		}
		if writeFold {
			nextProfile, mergeErr := mergeBackgroundActivityFold(profileRaw, writeFoldValue)
			if mergeErr != nil {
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

		if writeFold {
			h.backgroundActivity.profileCommitted(ctx)
		}
		if len(update.Scopes) > 0 {
			notify(ctx, h.publish, assistantwire.UIPlacementInvalidation{
				Owner: owner, Revision: update.Receipt.Layout.Revision, Scopes: update.Scopes,
			})
		}
		apierr.WriteJSON(w, update.Receipt)
		return
	}
}

func applyPlanBackgroundSync(beforeRaw, afterRaw json.RawMessage, view placementView, ops []assistantwire.UIPlacementOp) (assistantwire.UIPlacementVisibility, bool) {
	if targetVis, sync := backgroundCommittedSync(beforeRaw, afterRaw, view, ops); sync {
		return targetVis, true
	}
	if !applyPlanTargetsBackgroundActivity(ops) {
		return "", false
	}
	after, ok := backgroundScopeVisibilityMap(afterRaw, view)
	if !ok {
		return "", false
	}
	if target, found := resolveBackgroundScopeVisibility(after, "global"); found {
		return target, true
	}
	return "", false
}
