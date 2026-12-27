package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// PublicOwner returns the public layout owner and its settings key only when manager owns the Hub's public UI
// placements record. Non-public-owner managers return ok=false and never touch the public layout row.
func PublicOwner(hello assistantwire.Hello, manager string) (assistantwire.UIPlacementOwnerRef, string, bool) {
	owner := hello.UIPlacementsOwner
	if owner.Kind != assistantwire.UIPlacementOwnerKindHubPublic || owner.HubScope == "" || owner.ManagerID.String() != manager {
		return assistantwire.UIPlacementOwnerRef{}, "", false
	}
	return owner, settingKey(owner), true
}

// ResolveLegacyFoldFor returns the effective legacy fold boolean for manager. Non-public-owner managers return
// profileFold untouched without reading the public layout row.
func ResolveLegacyFoldFor(ctx context.Context, hello assistantwire.Hello, manager string, st Store, profileFold bool) bool {
	if _, key, ok := PublicOwner(hello, manager); ok {
		return ResolveLegacyFold(ctx, st, key, profileFold)
	}
	return profileFold
}

// BackgroundFoldLoader returns the adopted-fold loader callback for settings.PrepareBackgroundFoldSetting.
func BackgroundFoldLoader[T any](
	hello assistantwire.Hello,
	manager string,
	st Store,
	publish func(context.Context, assistantwire.UIPlacementInvalidation),
	profileFold bool,
	raw json.RawMessage,
	auto bool,
	build func(adopted, unchanged, before, after bool, layoutKey string, layoutRaw, stored json.RawMessage, nextRev string, scopes []string, layoutRestore json.RawMessage, notify func(context.Context)) T,
) func(context.Context, func(string) (json.RawMessage, json.RawMessage, []string)) (T, error) {
	return func(ctx context.Context, snap func(string) (json.RawMessage, json.RawMessage, []string)) (T, error) {
		t, key, err := LoadAndPrepareLegacyFoldToolInBatch(ctx, hello, manager, st, snap, profileFold, raw, auto)
		var notify func(context.Context)
		if t.Adopted() && t.Layout().Changed() && publish != nil {
			inv := t.Layout().Invalidation()
			notify = func(ctx context.Context) { publish(ctx, inv) }
		}
		return build(
			t.Adopted(), t.Unchanged(), t.Before(), t.After(),
			key, t.LayoutRaw(), t.Layout().Stored(), t.NextRevision().String(), t.Scopes(), t.LayoutRestore(), notify,
		), err
	}
}

// ResolveLegacyFold returns the effective legacy fold boolean for the public owner. Before timeline takeover,
// profileFold wins; after takeover, the boolean is derived from the adopted timeline (with mirrored_fold rollback
// reconciliation applied in memory).
func ResolveLegacyFold(ctx context.Context, st Store, layoutKey string, profileFold bool) bool {
	if st == nil || layoutKey == "" {
		return profileFold
	}
	var raw json.RawMessage
	found, err := st.Setting(ctx, layoutKey, &raw)
	if err != nil || !found || len(raw) == 0 {
		return profileFold
	}
	rec, err := uiplacementsadapt.ReconcileTimelineFold(
		uiplacementsadapt.Record{Stored: raw, EntryPresentation: true, ComposerSlots: true, IncludeTimeline: true},
		PublicTimelineRecommendation(),
		profileFold,
	)
	if err != nil || !rec.TimelineAdopted || rec.TargetFold == nil {
		return profileFold
	}
	return *rec.TargetFold
}

// LegacyFoldPlan is the result of applying the single legacy fold write rule to a stored public layout row.
type LegacyFoldPlan struct {
	adopted      bool
	changed      bool
	diverged     bool
	derivedFold  bool
	layoutKey    string
	stored       json.RawMessage
	invalidation assistantwire.UIPlacementInvalidation
}

func (p LegacyFoldPlan) Adopted() bool                                       { return p.adopted }
func (p LegacyFoldPlan) Changed() bool                                       { return p.changed }
func (p LegacyFoldPlan) DerivedFold() bool                                   { return p.derivedFold }
func (p LegacyFoldPlan) Stored() json.RawMessage                             { return p.stored }
func (p LegacyFoldPlan) Invalidation() assistantwire.UIPlacementInvalidation { return p.invalidation }

// PlanLegacyFoldWrite applies the unified legacy fold rule to layoutRaw: before takeover Adopted=false; after
// takeover a same-value write leaves the timeline untouched (Changed=false), while a different value moves all seven
// historical fold classes in global scope and keeps narrower scopes intact (Changed=true).
func PlanLegacyFoldWrite(
	layoutRaw json.RawMessage,
	owner assistantwire.UIPlacementOwnerRef,
	profileFold bool,
	targetFold bool,
) (LegacyFoldPlan, error) {
	return PlanLegacyFoldWriteWithRevision(layoutRaw, owner, profileFold, targetFold, newRevision())
}

// PlanLegacyFoldWriteWithRevision runs PlanLegacyFoldWrite using nextRev as the committed layout revision
// (used when a persona_settings undo token binds the committed revision in advance).
func PlanLegacyFoldWriteWithRevision(
	layoutRaw json.RawMessage,
	owner assistantwire.UIPlacementOwnerRef,
	profileFold bool,
	targetFold bool,
	nextRev assistantwire.UIPlacementRevision,
) (LegacyFoldPlan, error) {
	if nextRev == "" {
		nextRev = newRevision()
	}
	updated, err := uiplacementsadapt.ApplyLegacyFold(
		uiplacementsadapt.Record{Stored: layoutRaw, EntryPresentation: true, ComposerSlots: true, IncludeTimeline: true},
		PublicTimelineRecommendation(),
		profileFold,
		targetFold,
		nextRev,
	)
	if err != nil {
		return LegacyFoldPlan{}, err
	}
	derived := targetFold
	if updated.TargetFold != nil {
		derived = *updated.TargetFold
	}
	plan := LegacyFoldPlan{
		adopted:     updated.TimelineAdopted,
		changed:     updated.TimelineChanged,
		diverged:    updated.TimelineDiverged,
		derivedFold: derived,
		layoutKey:   settingKey(owner),
		stored:      updated.Stored,
	}
	if updated.TimelineChanged {
		plan.invalidation = assistantwire.UIPlacementInvalidation{
			Owner: owner, Revision: nextRev, Scopes: updated.Scopes,
		}
	}
	return plan, nil
}

// LegacyFoldToolPlan describes a validated persona_settings change to assistant.main_background_folded after takeover.
type LegacyFoldToolPlan struct {
	adopted       bool
	unchanged     bool
	before        bool
	after         bool
	layout        LegacyFoldPlan
	layoutRaw     json.RawMessage
	nextRev       assistantwire.UIPlacementRevision
	layoutRestore json.RawMessage
	scopes        []string
}

func (p LegacyFoldToolPlan) Adopted() bool                                   { return p.adopted }
func (p LegacyFoldToolPlan) Unchanged() bool                                 { return p.unchanged }
func (p LegacyFoldToolPlan) Before() bool                                    { return p.before }
func (p LegacyFoldToolPlan) After() bool                                     { return p.after }
func (p LegacyFoldToolPlan) Layout() LegacyFoldPlan                          { return p.layout }
func (p LegacyFoldToolPlan) LayoutRaw() json.RawMessage                      { return p.layoutRaw }
func (p LegacyFoldToolPlan) NextRevision() assistantwire.UIPlacementRevision { return p.nextRev }
func (p LegacyFoldToolPlan) LayoutRestore() json.RawMessage                  { return p.layoutRestore }
func (p LegacyFoldToolPlan) Scopes() []string                                { return p.scopes }

// PrepareLegacyFoldTool validates a persona_settings write to assistant.main_background_folded against an adopted
// timeline row. When the timeline is unadopted, Adopted=false and the caller falls back to its legacy bool path.
func PrepareLegacyFoldTool(
	layoutRaw json.RawMessage,
	owner assistantwire.UIPlacementOwnerRef,
	profileFold bool,
	raw json.RawMessage,
	auto bool,
) (LegacyFoldToolPlan, error) {
	return PrepareLegacyFoldToolWithBatch(layoutRaw, layoutRaw, owner, profileFold, raw, auto, nil)
}

// PrepareLegacyFoldToolWithBatch validates a persona_settings fold write on top of currentRaw (which may carry
// an earlier layout edit from the same batch), binding the layout restore inverse to initialRaw.
func PrepareLegacyFoldToolWithBatch(
	initialRaw json.RawMessage,
	currentRaw json.RawMessage,
	owner assistantwire.UIPlacementOwnerRef,
	profileFold bool,
	raw json.RawMessage,
	auto bool,
	priorScopes []string,
) (LegacyFoldToolPlan, error) {
	reconciled, err := uiplacementsadapt.ReconcileTimelineFold(
		uiplacementsadapt.Record{Stored: currentRaw, EntryPresentation: true, ComposerSlots: true, IncludeTimeline: true},
		PublicTimelineRecommendation(),
		profileFold,
	)
	if err != nil {
		return LegacyFoldToolPlan{}, err
	}
	if !reconciled.TimelineAdopted {
		return LegacyFoldToolPlan{adopted: false}, nil
	}
	var next *bool
	if err := json.Unmarshal(raw, &next); err != nil {
		return LegacyFoldToolPlan{adopted: true}, errors.New("value must be true or false")
	}
	if next == nil && !auto {
		next = new(bool)
	}
	after := true
	if next != nil {
		after = *next
	}
	before := profileFold
	if reconciled.TargetFold != nil {
		before = *reconciled.TargetFold
	}
	if after == before && !reconciled.TimelineDiverged {
		return LegacyFoldToolPlan{adopted: true, unchanged: true, before: before, after: after}, nil
	}
	scopes := []assistantwire.UIPlacementScope{"global", "compact", "regular"}
	for _, scope := range priorScopes {
		if sc := assistantwire.UIPlacementScope(scope); sc != "" && !slices.Contains(scopes, sc) {
			scopes = append(scopes, sc)
		}
	}
	undoPrev := currentRaw
	if len(initialRaw) > 0 {
		undoPrev = initialRaw
	}
	undo := undoLayout{Nonce: newRevision(), Scopes: scopes, Previous: undoPrev}
	nextRev := undo.revision()
	plan, err := PlanLegacyFoldWriteWithRevision(currentRaw, owner, profileFold, after, nextRev)
	if err != nil {
		return LegacyFoldToolPlan{adopted: true}, err
	}
	var restoreArgs json.RawMessage
	if plan.changed {
		plan.invalidation.Scopes = scopes
		restoreArgs, _ = json.Marshal(map[string]any{
			"action": "set",
			"key":    "appearance.ui_placements",
			"value":  map[string]any{"restore": undo},
		})
	}
	scopeStrs := make([]string, 0, len(scopes))
	for _, sc := range scopes {
		scopeStrs = append(scopeStrs, sc.String())
	}
	return LegacyFoldToolPlan{
		adopted:       true,
		before:        before,
		after:         plan.derivedFold,
		layout:        plan,
		layoutRaw:     currentRaw,
		nextRev:       nextRev,
		layoutRestore: restoreArgs,
		scopes:        scopeStrs,
	}, nil
}

// ApplyProfileLegacyFold executes the single unified legacy fold write rule inside a profile edit transaction.
// It updates *currentPtr in place, stages the updated layout row when needed, and returns an optional post-commit
// invalidation callback.
func ApplyProfileLegacyFold(
	ctx context.Context,
	hello assistantwire.Hello,
	manager string,
	readGuarded func(context.Context, string, any) error,
	stage func(string, any),
	publish func(context.Context, assistantwire.UIPlacementInvalidation),
	currentPtr **bool,
	target *bool,
) (func(context.Context), error) {
	return ApplyProfileLegacyFoldWithRevision(ctx, hello, manager, readGuarded, stage, publish, currentPtr, target, nil, "", nil)
}

// ApplyProfileLegacyFoldWithRevision executes ApplyProfileLegacyFold, and when fixedRev is non-empty verifies
// that the live layout row still matches expectedRaw (returning staleErr when non-nil, else ErrLayoutChanged)
// and commits with fixedRev so the bound restore inverse matches.
func ApplyProfileLegacyFoldWithRevision(
	ctx context.Context,
	hello assistantwire.Hello,
	manager string,
	readGuarded func(context.Context, string, any) error,
	stage func(string, any),
	publish func(context.Context, assistantwire.UIPlacementInvalidation),
	currentPtr **bool,
	target *bool,
	expectedRaw json.RawMessage,
	fixedRev string,
	staleErr error,
) (func(context.Context), error) {
	owner, key, ok := PublicOwner(hello, manager)
	if !ok || readGuarded == nil {
		*currentPtr = target
		return nil, nil
	}
	var raw json.RawMessage
	if err := readGuarded(ctx, key, &raw); err != nil {
		return nil, err
	}
	if fixedRev != "" && !slices.Equal(raw, expectedRaw) {
		if staleErr != nil {
			return nil, staleErr
		}
		return nil, ErrLayoutChanged
	}
	profileFold := *currentPtr == nil || **currentPtr
	wantFold := target == nil || *target
	plan, err := PlanLegacyFoldWriteWithRevision(raw, owner, profileFold, wantFold, assistantwire.UIPlacementRevision(fixedRev))
	if err != nil {
		return nil, err
	}
	if !plan.adopted {
		*currentPtr = target
		return nil, nil
	}
	derived := plan.derivedFold
	*currentPtr = &derived
	if !plan.changed {
		return nil, nil
	}
	stage(key, plan.stored)
	return func(ctx context.Context) { publish(ctx, plan.invalidation) }, nil
}

// LoadAndPrepareLegacyFoldTool loads the public layout row (preferring a batch snapshot if present) and runs
// PrepareLegacyFoldTool for assistant.main_background_folded.
func LoadAndPrepareLegacyFoldTool(
	ctx context.Context,
	hello assistantwire.Hello,
	manager string,
	st Store,
	snap func(string) json.RawMessage,
	profileFold bool,
	raw json.RawMessage,
	auto bool,
) (LegacyFoldToolPlan, string, error) {
	return LoadAndPrepareLegacyFoldToolInBatch(ctx, hello, manager, st, func(key string) (json.RawMessage, json.RawMessage, []string) {
		r := snap(key)
		return r, r, nil
	}, profileFold, raw, auto)
}

// LoadAndPrepareLegacyFoldToolInBatch loads the public layout row (preferring an in-batch staged row if present)
// and runs PrepareLegacyFoldToolWithBatch for assistant.main_background_folded.
func LoadAndPrepareLegacyFoldToolInBatch(
	ctx context.Context,
	hello assistantwire.Hello,
	manager string,
	st Store,
	snap func(string) (json.RawMessage, json.RawMessage, []string),
	profileFold bool,
	raw json.RawMessage,
	auto bool,
) (LegacyFoldToolPlan, string, error) {
	owner, key, ok := PublicOwner(hello, manager)
	if !ok || st == nil {
		return LegacyFoldToolPlan{}, "", nil
	}
	var initialRaw, currentRaw json.RawMessage
	var priorScopes []string
	if snap != nil {
		initialRaw, currentRaw, priorScopes = snap(key)
	}
	if len(currentRaw) == 0 {
		if _, err := st.Setting(ctx, key, &currentRaw); err != nil {
			return LegacyFoldToolPlan{}, key, err
		}
		if len(initialRaw) == 0 {
			initialRaw = currentRaw
		}
	}
	plan, err := PrepareLegacyFoldToolWithBatch(initialRaw, currentRaw, owner, profileFold, raw, auto, priorScopes)
	return plan, key, err
}
