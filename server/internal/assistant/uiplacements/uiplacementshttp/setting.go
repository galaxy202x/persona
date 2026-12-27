package uiplacementshttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// Setting uses the public owner's presentation view for persona_settings.
type Setting struct {
	manager w.UIPlacementManagerID
	hello   func(context.Context) w.Hello
	store   func() Store
	publish func(context.Context, w.UIPlacementInvalidation)
	// backgroundActivity links the core/message.background-activity leaf to the canonical
	// assistant.main_background_folded bool for persona_settings get/set/reset/restore. Nil keeps
	// the generic layout tool usable in tests and compositions without the profile seam.
	backgroundActivity *BackgroundActivityBridge
	bots               BotsListed // the default of Android's Bots section (bots_default.go)
}

// NewSetting binds the same store and publisher as Routes. Discovery never reads the layout row.
func NewSetting(manager string, hello func(context.Context) w.Hello, store func() Store, publish func(context.Context, w.UIPlacementInvalidation)) Setting {
	return Setting{manager: w.UIPlacementManagerID(manager), hello: hello, store: store, publish: publish}
}

// WithBackgroundActivityBridge installs the canonical fold bridge for the persona_settings surface.
func (s Setting) WithBackgroundActivityBridge(b *BackgroundActivityBridge) Setting {
	s.backgroundActivity = b
	return s
}

// NewBackgroundLinkedSetting builds the persona_settings resource with the canonical
// main_background_folded bridge wired in. The bridge is constructed per call over the same
// store seam as Routes; its fold merge is an atomic UpdateSetting row update, so multiple
// bridge instances are safe and no long-lived Service field is required. Keeping the wiring
// inside this subpackage also keeps the assistant-root source-line count from growing.
func NewBackgroundLinkedSetting(manager string, hello func(context.Context) w.Hello, store func() Store, publish func(context.Context, w.UIPlacementInvalidation), afterChange func(context.Context)) Setting {
	bridge := NewStoreBackgroundActivityBridge(store, afterChange)
	return NewSetting(manager, hello, store, publish).WithBackgroundActivityBridge(bridge)
}

// ErrLayoutChanged reports that the public layout row moved before a prepared edit or restore could commit.
var ErrLayoutChanged = errors.New("Interface Layout changed. Get the current layout and try again")

var errLayoutChanged = ErrLayoutChanged

var ErrUnavailable = errors.New("shared Interface Layout is unavailable on this manager")

func (s Setting) source(ctx context.Context) (w.UIPlacementOwnerRef, Store) {
	owner := s.hello(ctx).UIPlacementsOwner
	if owner.Kind != w.UIPlacementOwnerKindHubPublic || owner.HubScope == "" || owner.ManagerID != s.manager {
		return owner, nil
	}
	return owner, s.store()
}

// Available reports whether this manager can serve the public layout.
func (s Setting) Available(ctx context.Context) bool {
	_, st := s.source(ctx)
	return st != nil
}

func (s Setting) read(ctx context.Context) (w.UIPlacementState, json.RawMessage, json.RawMessage, bool, bool, error) {
	state, raw, workingRaw, effectiveFold, _, adopted, err := s.readInBatch(ctx, nil, nil, nil)
	return state, raw, workingRaw, effectiveFold, adopted, err
}

func (s Setting) readInBatch(ctx context.Context, initialRaw, currentRaw json.RawMessage, stagedFold *bool) (w.UIPlacementState, json.RawMessage, json.RawMessage, bool, bool, bool, error) {
	owner, st := s.source(ctx)
	if st == nil {
		return w.UIPlacementState{}, nil, nil, true, true, false, ErrUnavailable
	}
	var raw json.RawMessage
	if len(currentRaw) > 0 {
		raw = currentRaw
	} else {
		found, err := st.Setting(ctx, settingKey(owner), &raw)
		if err != nil {
			return w.UIPlacementState{}, nil, nil, true, true, false, err
		}
		if !found {
			// Preview the same initial state as the apps without committing a row before approval.
			initial, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, "initial", UpgradeBaseline())
			if err != nil {
				return w.UIPlacementState{}, nil, nil, true, true, false, err
			}
			raw = initial.Stored
		}
	}
	dbProfileFold := true
	if s.backgroundActivity != nil {
		if folded, foldErr := s.backgroundActivity.Folded(ctx); foldErr == nil {
			dbProfileFold = folded
		}
	}
	profileFold := dbProfileFold
	if stagedFold != nil {
		profileFold = *stagedFold
	}
	view := presentationPlacementView()
	reconciled, effectiveFold, adopted, err := reconcileReadWithFold(raw, view, profileFold)
	if err != nil {
		return w.UIPlacementState{}, nil, nil, true, true, false, err
	}
	preBatchFold := effectiveFold
	if len(initialRaw) > 0 && !bytes.Equal(initialRaw, raw) {
		_, initialFold, _, initErr := reconcileReadWithFold(initialRaw, view, dbProfileFold)
		if initErr != nil {
			return w.UIPlacementState{}, nil, nil, true, true, false, initErr
		}
		preBatchFold = initialFold
	}
	workingRaw := raw
	if reconciled.TimelineDiverged {
		workingRaw = reconciled.Stored
	}
	state, err := readPresentation(workingRaw)
	if err == nil && state.Layout.Owner != owner {
		err = errLayoutChanged
	}
	if err == nil && (adopted || s.backgroundActivity != nil) {
		ReconcileBackgroundActivityState(&state, effectiveFold)
	}
	return state, raw, workingRaw, effectiveFold, preBatchFold, adopted, err
}

func readPresentation(raw json.RawMessage) (w.UIPlacementState, error) {
	view := presentationPlacementView()
	return uiplacementsadapt.Read(view.record(raw), view.recommendation)
}

// presentationPlacementView is the EntryPresentation view every persona_settings read/edit uses.
func presentationPlacementView() placementView {
	return placementView{recommendation: presentationRecommendation(publicRecommendation(), true), unified: true, composerSlots: true, templates: uiplacementscatalog.DefaultReleasedSource()}
}

// A restore may remove a newly adopted binding. Only the exact previous row can
// do this. Bind its bytes and a fresh nonce to the committed opaque revision.
type undoLayout struct {
	Nonce    w.UIPlacementRevision `json:"nonce"`
	Scopes   []w.UIPlacementScope  `json:"scopes"`
	Previous []byte                `json:"previous"`
}

func (u undoLayout) revision() w.UIPlacementRevision {
	raw, _ := json.Marshal(u)
	return w.UIPlacementRevision(fmt.Sprintf("%x", sha256.Sum256(raw)))
}

type proposal struct {
	setting Setting
	owner   w.UIPlacementOwnerRef
	base    w.UIPlacementRevision
	next    w.UIPlacementRevision
	stored  json.RawMessage
	undo    undoLayout
	scopes  []w.UIPlacementScope
	changes []layoutDiff
	digest  string
	// backgroundOps are the validated operations of a non-restore proposal. The shared scope-aware sync decision
	// derives explicit-leaf intent from them; a target-less restore carries no ops and relies on the committed
	// before/after visibility diff instead.
	backgroundOps []w.UIPlacementOp
	// targetFold carries the derived fold boolean to commit alongside the layout row when the timeline is adopted.
	targetFold  *bool
	adopted     bool
	foldChanged bool
}

// Prepare validates the entire edit in memory. A nil proposal means no visible change.
func (s Setting) Prepare(ctx context.Context, action string, value json.RawMessage) (*proposal, error) {
	return s.PrepareInBatch(ctx, action, value, nil, nil, nil, nil)
}

// PrepareInBatch validates an edit in memory, composing on top of currentRaw when an earlier item in the same
// persona_settings batch already staged a layout update while binding undoLayout.Previous to initialRaw.
func (s Setting) PrepareInBatch(ctx context.Context, action string, value json.RawMessage, initialRaw, currentRaw json.RawMessage, stagedFold *bool, priorScopes []string) (*proposal, error) {
	state, raw, workingRaw, effectiveFold, preBatchFold, adopted, err := s.readInBatch(ctx, initialRaw, currentRaw, stagedFold)
	if err != nil {
		return nil, err
	}
	ops, restore, err := operations(state, action, value)
	if err != nil || len(ops) == 0 && restore == nil {
		return nil, err
	}
	undoPrev := raw
	if len(initialRaw) > 0 {
		undoPrev = initialRaw
	}
	p := &proposal{setting: s, owner: state.Layout.Owner, base: state.Layout.Revision, undo: undoLayout{Nonce: newRevision(), Previous: undoPrev}, adopted: adopted}
	if restore != nil {
		p.scopes = restore.Scopes
	} else {
		p.scopes = changedScopes(ops)
	}
	for _, scope := range priorScopes {
		if sc := w.UIPlacementScope(scope); sc != "" && !slices.Contains(p.scopes, sc) {
			p.scopes = append(p.scopes, sc)
		}
	}
	p.undo.Scopes = p.scopes
	p.next = p.undo.revision()
	view := presentationPlacementView()
	if restore != nil {
		if restore.revision() != p.base {
			return nil, errLayoutChanged
		}
		rebound, err := uiplacementsadapt.RebindRevision(uiplacementsadapt.Record{Stored: restore.Previous}, p.next)
		if err != nil {
			return nil, err
		}
		p.stored = rebound.Stored
		restoredRec, err := uiplacementsadapt.DerivedTimelineRecord(view.record(p.stored), timelineRecommendationForView(view))
		if err != nil {
			return nil, err
		}
		if restoredRec.TimelineAdopted {
			p.adopted = true
			p.targetFold = restoredRec.TargetFold
			p.stored = restoredRec.Stored
			p.foldChanged = p.targetFold != nil && *p.targetFold != effectiveFold
		}
	} else {
		req := w.UIPlacementPatch{Owner: p.owner, Revision: p.base, Operations: ops}
		rec := state.Recommendation
		if adopted && rec.Timeline == nil {
			rec.Timeline = timelineRecommendationForView(view).Timeline
		}
		result, err := uiplacementsadapt.Patch(view.record(workingRaw), rec, req, p.next)
		if err != nil {
			return nil, err
		}
		if result.Rejection != nil {
			return nil, fmt.Errorf("layout edit rejected (%s). Check the entry choices and order with get", result.Rejection.Code)
		}
		p.stored = result.Stored
		p.backgroundOps = ops
		p.targetFold = result.TargetFold
		p.foldChanged = result.FoldChanged || (adopted && backgroundActivityVisibilityTouched(ops) && result.TargetFold != nil && *result.TargetFold != preBatchFold)
		for _, scope := range result.Scopes {
			if scope != "" && !slices.Contains(p.scopes, scope) {
				p.scopes = append(p.scopes, scope)
			}
		}
	}
	if stagedFold != nil && p.foldChanged {
		return nil, errors.New("conflicting background visibility changes")
	}
	if len(p.stored) > maxRecordBytes {
		return nil, errRecordTooLarge
	}
	after, err := readPresentation(p.stored)
	if err != nil {
		return nil, err
	}
	if after.Layout.Owner != p.owner {
		return nil, errLayoutChanged
	}
	if p.targetFold != nil {
		ReconcileBackgroundActivityState(&after, *p.targetFold)
	}
	if s.bots.now() { // on both sides, so that hiding a section shown by default is a change
		showBots(&state)
		showBots(&after)
		p.changes = diffWithBots(state.Effective, after.Effective, p.scopes)
	} else {
		p.changes = diffLayouts(state.Effective, after.Effective, p.scopes)
	}
	if restore != nil && len(p.changes) == 0 && (p.adopted || adopted) && timelineSectionChanged(workingRaw, p.stored) {
		afterFold := effectiveFold
		if p.targetFold != nil {
			afterFold = *p.targetFold
		}
		p.changes = append(p.changes, layoutDiff{
			target: w.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: messageBackgroundActivity},
			before: presentation{UIPlacementEntry: w.UIPlacementEntry{ID: messageBackgroundActivity, Visibility: BackgroundActivityVisibility(effectiveFold)}},
			after:  presentation{UIPlacementEntry: w.UIPlacementEntry{ID: messageBackgroundActivity, Visibility: BackgroundActivityVisibility(afterFold)}},
		})
	}
	if len(p.changes) == 0 {
		return nil, nil
	}
	// Approval replay must compare the complete proposal without its fresh revision (and without any
	// ephemeral in-batch intermediate revision from an earlier fold step).
	digestBase := p.base
	if len(initialRaw) > 0 && !bytes.Equal(initialRaw, raw) {
		var hdr struct {
			Revision w.UIPlacementRevision `json:"revision"`
		}
		if json.Unmarshal(initialRaw, &hdr) == nil && hdr.Revision != "" {
			digestBase = hdr.Revision
		}
	}
	after.Layout.Revision = digestBase
	b, _ := json.Marshal(after.Layout)
	p.digest = fmt.Sprintf("%x", sha256.Sum256(b))
	return p, nil
}

func timelineSectionChanged(beforeRaw, afterRaw json.RawMessage) bool {
	var before, after struct {
		Timeline json.RawMessage `json:"timeline"`
	}
	if json.Unmarshal(beforeRaw, &before) != nil || json.Unmarshal(afterRaw, &after) != nil {
		return true
	}
	return !bytes.Equal(bytes.TrimSpace(before.Timeline), bytes.TrimSpace(after.Timeline))
}

// ScopeStrings returns the proposal's affected scopes as plain strings for batch coordination.
func (p *proposal) ScopeStrings() []string {
	out := make([]string, 0, len(p.scopes))
	for _, s := range p.scopes {
		if s != "" {
			out = append(out, s.String())
		}
	}
	return out
}

// Digest identifies the exact proposed state for durable and batch approvals.
func (p *proposal) Digest() string { return p.digest }

// Audit captures changed values and a single-use restore call for reversible settings history.
func (p *proposal) Audit() (json.RawMessage, json.RawMessage, json.RawMessage) {
	before, after := make([]any, 0, len(p.changes)), make([]any, 0, len(p.changes))
	for _, d := range p.changes {
		before = append(before, d.before)
		after = append(after, d.after)
	}
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	undo, _ := json.Marshal(map[string]any{"action": "set", "key": "appearance.ui_placements", "value": map[string]any{"restore": p.undo}})
	return a, b, undo
}

// PrepareRestore validates the revision-bound inverse before any row is written.
func (s Setting) PrepareRestore(ctx context.Context, args json.RawMessage) (*proposal, error) {
	var call struct {
		Value struct {
			Restore *undoLayout `json:"restore"`
		} `json:"value"`
	}
	if json.Unmarshal(args, &call) != nil || call.Value.Restore == nil {
		return nil, errLayoutChanged
	}
	raw, _ := json.Marshal(call.Value)
	p, err := s.Prepare(ctx, "set", raw)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errLayoutChanged
	}
	return p, nil
}

// StorageKey identifies the layout row to fence before preparing a batch.
func (s Setting) StorageKey(ctx context.Context) string {
	return settingKey(s.hello(ctx).UIPlacementsOwner)
}

// BackgroundFold reports whether this layout proposal changes the canonical background fold boolean so
// batch orchestration can link (or detect conflicts with) assistant.main_background_folded.
func (p *proposal) BackgroundFold() (bool, bool) {
	if p.setting.backgroundActivity == nil {
		return false, false
	}
	if p.adopted {
		if !p.foldChanged || p.targetFold == nil {
			return false, false
		}
		return *p.targetFold, true
	}
	target, sync := backgroundCommittedSync(p.undo.Previous, p.stored, presentationPlacementView(), p.backgroundOps)
	if !sync {
		return false, false
	}
	return BackgroundActivityFolded(target)
}

// Stage supplies the exact row precondition and replacement for a guarded batch write.
func (p *proposal) Stage(ctx context.Context, stage func(string, json.RawMessage, json.RawMessage) error) error {
	if p.setting.hello(ctx).UIPlacementsOwner != p.owner {
		return errLayoutChanged
	}
	return stage(settingKey(p.owner), p.undo.Previous, p.stored)
}

// Apply compares the approved revision and commits the layout row (plus the linked profile fold when needed) in one
// CompareSettingsRevisions transaction. Notifications run only after that transaction commits.
func (p *proposal) Apply(ctx context.Context) (string, error) {
	st := p.setting.store()
	if st == nil || p.setting.hello(ctx).UIPlacementsOwner != p.owner {
		return "", errLayoutChanged
	}
	targetFold, writeFold := p.BackgroundFold()
	if !writeFold && p.setting.backgroundActivity != nil && p.targetFold != nil {
		targetFold, writeFold = *p.targetFold, true
	}
	layoutKey := settingKey(p.owner)
	if checked, ok := st.(checkedSettingsStore); ok {
		for attempt := 1; ; attempt++ {
			var currentLayout, profileRaw json.RawMessage
			readMap := map[string]any{layoutKey: &currentLayout}
			if writeFold && p.setting.backgroundActivity != nil {
				readMap[backgroundActivityProfileKey] = &profileRaw
			}
			revisions, err := checked.SettingsWithRevisions(ctx, readMap)
			if err != nil {
				return "", err
			}
			if !(len(currentLayout) == 0 && p.base == "initial" || slices.Equal(currentLayout, p.undo.Previous)) {
				return "", errLayoutChanged
			}
			values := map[string]any{layoutKey: p.stored}
			expected := map[string]int64{layoutKey: revisions[layoutKey]}
			profileWritten := false
			if writeFold && p.setting.backgroundActivity != nil {
				expected[backgroundActivityProfileKey] = revisions[backgroundActivityProfileKey]
				if !p.adopted || BackgroundFoldedFromProfileJSON(profileRaw) != targetFold {
					nextProfile, err := mergeBackgroundActivityFold(profileRaw, targetFold)
					if err != nil {
						return "", err
					}
					values[backgroundActivityProfileKey] = nextProfile
					profileWritten = true
				}
			}
			_, saved, err := checked.CompareSettingsRevisions(ctx, expected, values)
			if err != nil {
				return "", err
			}
			if !saved {
				if attempt >= backgroundPatchAttempts {
					return "", errLayoutChanged
				}
				continue
			}
			if profileWritten {
				p.setting.backgroundActivity.profileCommitted(ctx)
			}
			p.Publish(ctx)
			return "Interface Layout saved.", nil
		}
	}
	if writeFold && p.setting.backgroundActivity != nil {
		return "", errors.New("layout and profile changes require atomic settings storage")
	}
	_, err := st.UpdateSetting(ctx, layoutKey, func(current json.RawMessage) (json.RawMessage, error) {
		if len(current) == 0 && p.base == "initial" || slices.Equal(current, p.undo.Previous) {
			return p.stored, nil
		}
		return nil, errLayoutChanged
	})
	if err != nil {
		return "", err
	}
	p.Publish(ctx)
	return "Interface Layout saved.", nil
}

// Publish invalidates affected scopes only after a successful commit.
func (p *proposal) Publish(ctx context.Context) {
	notify(ctx, p.setting.publish, w.UIPlacementInvalidation{Owner: p.owner, Revision: p.next, Scopes: p.scopes})
}
