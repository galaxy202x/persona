package uiplacements

import (
	"bytes"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// PlanKey is an opaque stable identifier for one planned change. The zero PlanKey is no key.
type PlanKey struct{ planKey string }

// ParsePlanKey validates a client-supplied plan change key without interpreting its internal syntax.
func ParsePlanKey(raw string) (out outcome.Of[PlanKey, Fail]) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return out.Err(bad("selected"))
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return out.Err(bad("selected"))
		}
	}
	return out.Ok(PlanKey{planKey: raw})
}

func (k PlanKey) known() {
	if k == (PlanKey{}) {
		defect.Raise("uiplacements.PlanKey", "the zero PlanKey")
	}
}

// Wire returns the opaque plan change key for the adapter.
func (k PlanKey) Wire() string { return k.planKey }

// PlanDigest binds a previewed plan to its owner, revision, scope, source, negotiated view, inputs and effects.
// The zero PlanDigest is no digest.
type PlanDigest struct{ planDigest string }

// ParsePlanDigest validates a non-empty plan digest without interpreting its encoding.
func ParsePlanDigest(raw string) (out outcome.Of[PlanDigest, Fail]) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return out.Err(bad("planDigest"))
	}
	return out.Ok(PlanDigest{planDigest: raw})
}

// Wire returns the plan digest for the adapter.
func (d PlanDigest) Wire() string { return d.planDigest }

// PlanSourceKind selects whether a plan compares against recommendations or a named preset.
// The zero PlanSourceKind is unspecified.
type PlanSourceKind struct{ planSourceKind string }

// PlanSourceKindRecommendation selects the owner's current recommendation as the plan target.
func PlanSourceKindRecommendation() PlanSourceKind {
	return PlanSourceKind{planSourceKind: "recommendation"}
}

// PlanSourceKindPreset selects a named curated preset as the plan target.
func PlanSourceKindPreset() PlanSourceKind { return PlanSourceKind{planSourceKind: "preset"} }

// ParsePlanSourceKind parses a wire plan source kind.
func ParsePlanSourceKind(raw string) (out outcome.Of[PlanSourceKind, Fail]) {
	switch raw {
	case "recommendation", "preset":
		return out.Ok(PlanSourceKind{planSourceKind: raw})
	default:
		return out.Err(bad("source"))
	}
}

// Wire returns the plan source kind spelling for the adapter.
func (k PlanSourceKind) Wire() string { return k.planSourceKind }

// PlanSource pairs the plan source kind with its optional preset identifier. The zero PlanSource is unspecified.
type PlanSource struct {
	planSourceKind PlanSourceKind
	presetLabel    opt.Option[Label]
}

// NewRecommendationSource builds a recommendation plan source.
func NewRecommendationSource() PlanSource {
	return PlanSource{planSourceKind: PlanSourceKindRecommendation()}
}

// NewPresetSource builds a preset plan source for a non-empty preset identifier.
func NewPresetSource(preset Label) (out outcome.Of[PlanSource, Fail]) {
	if preset == (Label{}) {
		return out.Err(bad("preset"))
	}
	return out.Ok(PlanSource{planSourceKind: PlanSourceKindPreset(), presetLabel: opt.Some(preset)})
}

func (s PlanSource) valid() bool {
	switch s.planSourceKind.planSourceKind {
	case "recommendation":
		return s.presetLabel.IsNone()
	case "preset":
		return !s.presetLabel.IsNone() && labelOf(s.presetLabel) != (Label{})
	default:
		return false
	}
}

// PlanSourceVisitor receives a plan source's kind and optional preset identifier.
type PlanSourceVisitor interface {
	VisitPlanSource(PlanSourceKind, opt.Option[Label])
}

// Accept visits the plan source.
func (s PlanSource) Accept(v PlanSourceVisitor) {
	v.VisitPlanSource(s.planSourceKind, s.presetLabel)
}

// PlanState classifies how a planned change relates to the user's existing layout.
// The zero PlanState is unspecified.
type PlanState struct{ planState string }

// PlanStateNew marks an unadopted entry without dormant overrides (default selected).
func PlanStateNew() PlanState { return PlanState{planState: "new"} }

// PlanStateUpdate marks an update to an accepted baseline without replacing an explicit override (default selected).
func PlanStateUpdate() PlanState { return PlanState{planState: "update"} }

// PlanStateOverrides marks a change that replaces or masks an explicit user override (default unselected).
func PlanStateOverrides() PlanState { return PlanState{planState: "overrides"} }

// PlanStateDormant marks an unadopted entry that has an unbound legacy override (default unselected).
func PlanStateDormant() PlanState { return PlanState{planState: "dormant"} }

// Wire returns the plan state spelling for the adapter.
func (s PlanState) Wire() string { return s.planState }

// PlanView records the negotiated view capabilities that shape a plan and its digest.
// The zero PlanView is the legacy view with no negotiated extensions.
type PlanView struct{ planView uint8 }

const (
	planViewEntryPresentation uint8 = 1 << iota
	planViewComposerSlots
	planViewTimeline
)

// NewPlanView returns the legacy view with no negotiated extensions.
func NewPlanView() PlanView { return PlanView{} }

// WithEntryPresentation enables the negotiated entry-presentation view (slots, entry variants, indents).
func (v PlanView) WithEntryPresentation() PlanView {
	v.planView |= planViewEntryPresentation
	return v
}

// WithComposerSlots enables canonical left/right composer slots under the entry-presentation view.
func (v PlanView) WithComposerSlots() PlanView {
	v.planView |= planViewComposerSlots
	return v
}

// WithTimeline enables the negotiated timeline view.
func (v PlanView) WithTimeline() PlanView {
	v.planView |= planViewTimeline
	return v
}

// IncludesEntryPresentation reports whether the entry-presentation view is negotiated.
func (v PlanView) IncludesEntryPresentation() bool { return v.planView&planViewEntryPresentation != 0 }

// IncludesComposerSlots reports whether composer left/right slots are negotiated.
func (v PlanView) IncludesComposerSlots() bool { return v.planView&planViewComposerSlots != 0 }

// IncludesTimeline reports whether the timeline view is negotiated.
func (v PlanView) IncludesTimeline() bool { return v.planView&planViewTimeline != 0 }

// Preset is one curated override set supplied by the catalog. The zero Preset is empty and invalid.
type Preset struct {
	presetID      Label
	presetSheet   Sheet
	presetGlobals []Key
}

// NewPreset validates a preset identifier, its canonical override buckets, and any global-scope entry IDs.
func NewPreset(id Label, overrides Sheet, globalEntries []Key) (out outcome.Of[Preset, Fail]) {
	if id == (Label{}) {
		return out.Err(bad("preset"))
	}
	for _, entryID := range globalEntries {
		entryID.known()
	}
	return out.Ok(Preset{
		presetID:      id,
		presetSheet:   overrides,
		presetGlobals: slices.Clone(globalEntries),
	})
}

func (p Preset) isGlobalEntry(id Key) bool {
	return slices.Contains(p.presetGlobals, id)
}

// PlanEntryPolicy restricts how the planner may touch one entry. The zero PlanEntryPolicy is editable.
type PlanEntryPolicy struct{ planEntryPolicy uint8 }

const (
	planEntryEditable uint8 = iota
	planEntryProtected
	planEntryVisibilityLocked
)

// PlanEntryPolicyEditable marks an entry that can be adopted, changed, and reordered normally.
func PlanEntryPolicyEditable() PlanEntryPolicy {
	return PlanEntryPolicy{planEntryPolicy: planEntryEditable}
}

// PlanEntryPolicyProtected marks a host-protected entry that is never changed or moved by a plan.
func PlanEntryPolicyProtected() PlanEntryPolicy {
	return PlanEntryPolicy{planEntryPolicy: planEntryProtected}
}

// PlanEntryPolicyVisibilityLocked marks an entry whose visibility cannot be changed, though it may still be reordered.
func PlanEntryPolicyVisibilityLocked() PlanEntryPolicy {
	return PlanEntryPolicy{planEntryPolicy: planEntryVisibilityLocked}
}

// PlanEntryRule attaches protection or visibility-lock policy metadata to one entry target.
// The zero PlanEntryRule is empty and invalid.
type PlanEntryRule struct {
	ruleTarget Target
	rulePolicy PlanEntryPolicy
}

// NewPlanEntryRule declares a protection or visibility-lock policy for one entry in a region and scope.
func NewPlanEntryRule(target Target, policy PlanEntryPolicy) (out outcome.Of[PlanEntryRule, Fail]) {
	if target.key.IsNone() || !target.location.scope.editable() {
		return out.Err(bad("entryRule"))
	}
	return out.Ok(PlanEntryRule{
		ruleTarget: target,
		rulePolicy: policy,
	})
}

// PlanCatalog carries only plan-specific catalog metadata (presets, protection/lock rules, and legacy-fold target).
// Frozen released behavior is supplied separately through ReleasedCatalog. The zero PlanCatalog is empty.
type PlanCatalog struct {
	catalogPresets    []Preset
	catalogRules      []PlanEntryRule
	catalogLegacyFold opt.Option[Target]
}

// NewPlanCatalog validates that preset identifiers are unique and captures plan-specific catalog metadata.
func NewPlanCatalog(presets []Preset, rules []PlanEntryRule) (out outcome.Of[PlanCatalog, Fail]) {
	seen := make(map[Label]bool, len(presets))
	for _, preset := range presets {
		if preset.presetID == (Label{}) || seen[preset.presetID] {
			return out.Err(bad("preset"))
		}
		seen[preset.presetID] = true
	}
	return out.Ok(PlanCatalog{
		catalogPresets: slices.Clone(presets),
		catalogRules:   slices.Clone(rules),
	})
}

// WithLegacyFoldTarget names the placement entry reconciled against the legacy background fold before timeline takeover.
func (c PlanCatalog) WithLegacyFoldTarget(target Target) (out outcome.Of[PlanCatalog, Fail]) {
	if target.key.IsNone() {
		return out.Err(bad("legacyFoldTarget"))
	}
	c.catalogLegacyFold = opt.Some(target)
	return out.Ok(c)
}

func (c PlanCatalog) presetByID(id Label) (Preset, bool) {
	for _, preset := range c.catalogPresets {
		if preset.presetID == id {
			return preset, true
		}
	}
	return Preset{}, false
}

func (c PlanCatalog) hasPreset(id Label) bool {
	for _, preset := range c.catalogPresets {
		if preset.presetID == id {
			return true
		}
	}
	return false
}

func (c PlanCatalog) policyOf(where Location, id Key) PlanEntryPolicy {
	policy := PlanEntryPolicyEditable()
	for _, scope := range where.scope.layers() {
		loc := Location{scope: scope, key: where.key}
		for _, rule := range c.catalogRules {
			if rule.ruleTarget.location == loc && rule.ruleTarget.entryID() == id {
				if rule.rulePolicy != PlanEntryPolicyEditable() {
					policy = rule.rulePolicy
				}
			}
		}
	}
	return policy
}

func (c PlanCatalog) isProtected(where Location, id Key) bool {
	return c.policyOf(where, id) == PlanEntryPolicyProtected()
}

func (c PlanCatalog) isVisibilityLocked(where Location, id Key) bool {
	policy := c.policyOf(where, id)
	return policy == PlanEntryPolicyProtected() || policy == PlanEntryPolicyVisibilityLocked()
}

func (c PlanCatalog) isLegacyFoldEntry(region, id Key) bool {
	matched := false
	c.catalogLegacyFold.Match(func(target Target) {
		matched = target.location.key == region && target.entryID() == id
	}, func() {})
	return matched
}

// ParseResolvedSource validates a resolved entry source identifier.
func ParseResolvedSource(raw string) (out outcome.Of[ResolvedSource, Fail]) {
	switch raw {
	case "override":
		return out.Ok(resolvedSourceOverride())
	case "adopted":
		return out.Ok(resolvedSourceAdopted())
	case "released":
		return out.Ok(resolvedSourceReleased())
	default:
		return out.Err(bad("resolvedSource"))
	}
}

// NewResolvedEntry validates a resolved entry's ID, editable visibility, and source.
func NewResolvedEntry(id Key, presentation EntryPresentation, source ResolvedSource) (out outcome.Of[ResolvedEntry, Fail]) {
	id.known()
	if !visibilityOf(presentation.visibility).editable() || source == (ResolvedSource{}) {
		return out.Err(bad("resolvedEntry"))
	}
	return out.Ok(ResolvedEntry{key: id, presentation: presentation, resolvedSource: source})
}

// RestoreResolvedBucket validates entry uniqueness for one adapter-resolved region bucket.
func RestoreResolvedBucket(target ReleasedTarget, style Style, entries []ResolvedEntry) (out outcome.Of[ResolvedBucket, Fail]) {
	if target.countRule == (CountRule{}) {
		return out.Err(bad("releasedTarget"))
	}
	seen := make(map[Key]bool, len(entries))
	for _, entry := range entries {
		entry.key.known()
		if seen[entry.key] {
			return out.Err(bad("entry"))
		}
		seen[entry.key] = true
	}
	return out.Ok(ResolvedBucket{releasedTarget: target, style: style, entries: slices.Clone(entries)})
}

// RestoreResolvedView validates that no scope, region, and mount combination appears twice in a resolved view.
func RestoreResolvedView(buckets []ResolvedBucket) (out outcome.Of[ResolvedView, Fail]) {
	type key struct {
		location Location
		mount    Label
	}
	seen := make(map[key]bool, len(buckets))
	for _, bucket := range buckets {
		if bucket.releasedTarget.countRule == (CountRule{}) {
			return out.Err(bad("releasedTarget"))
		}
		k := key{location: bucket.releasedTarget.location, mount: labelOf(bucket.releasedTarget.mount)}
		if seen[k] {
			return out.Err(bad("region"))
		}
		seen[k] = true
	}
	return out.Ok(ResolvedView{resolvedView: slices.Clone(buckets)})
}

// TransientEntryDefault declares a non-stored runtime visibility default for one entry in a scope.
// The zero TransientEntryDefault is unset.
type TransientEntryDefault struct {
	transientTarget     Target
	transientVisibility Visibility
}

// NewTransientEntryDefault validates a non-stored runtime visibility default for one entry target.
func NewTransientEntryDefault(target Target, visibility Visibility) (out outcome.Of[TransientEntryDefault, Fail]) {
	if target.key.IsNone() || !target.location.scope.editable() || !visibility.editable() {
		return out.Err(bad("transientDefault"))
	}
	return out.Ok(TransientEntryDefault{transientTarget: target, transientVisibility: visibility})
}

// PlanInput bundles the caller-chosen planning parameters and plan-specific catalog metadata.
// The zero PlanInput is unset.
type PlanInput struct {
	planScope             Scope
	planSource            PlanSource
	planView              PlanView
	planLegacyFold        opt.Option[TimelinePosition]
	planCatalog           PlanCatalog
	planResolved          ResolvedView
	planTransientDefaults []TransientEntryDefault
}

// NewPlanInput pairs the target client scope (<host>:compact|regular), source, negotiated view, and optional
// canonical legacy fold input.
func NewPlanInput(scope Scope, source PlanSource, view PlanView, legacyFold opt.Option[TimelinePosition]) PlanInput {
	return PlanInput{
		planScope:      scope,
		planSource:     source,
		planView:       view,
		planLegacyFold: legacyFold,
	}
}

// WithCatalog attaches plan-specific catalog metadata (presets, entry rules, and legacy fold target).
func (i PlanInput) WithCatalog(catalog PlanCatalog) PlanInput {
	i.planCatalog = catalog
	return i
}

// WithResolvedView supplies the adapter-computed resolved view so planning reads "before" values from the
// exact same resolution pipeline as ?resolved=<host> without recomputing region resolution.
func (i PlanInput) WithResolvedView(view ResolvedView) PlanInput {
	i.planResolved = view
	return i
}

// WithTransientDefault attaches one non-stored runtime visibility default (such as Android's Bots default while
// a computer lists a bot) so planning matches the live resolved view and apply_plan never persists it.
func (i PlanInput) WithTransientDefault(item TransientEntryDefault) PlanInput {
	i.planTransientDefaults = append(slices.Clone(i.planTransientDefaults), item)
	return i
}

func (i PlanInput) transientVisibilityOf(loc Location, id Key) (Visibility, bool) {
	for _, item := range i.planTransientDefaults {
		if item.transientTarget.location == loc && item.transientTarget.entryID() == id {
			return item.transientVisibility, true
		}
	}
	return Visibility{}, false
}

// PlanValue carries only the changed fields of one plan change's current or target state.
// The zero PlanValue is empty (for example, the current value of an unadopted entry absent from released defaults).
type PlanValue struct {
	planVisibility   opt.Option[Visibility]
	planSlot         opt.Option[Slot]
	planEntryVariant opt.Option[EntryVariant]
	planOrder        []Key
	planLimit        opt.Option[Limit]
	planVariant      opt.Option[Label]
	planIndent       opt.Option[Indent]
}

// PlanValueVisitor receives the fields present on one PlanValue.
type PlanValueVisitor interface {
	VisitPlanPresentation(opt.Option[Visibility], opt.Option[Slot], opt.Option[EntryVariant])
	VisitPlanOrder(Key)
	VisitPlanStyle(opt.Option[Limit], opt.Option[Label], opt.Option[Indent])
}

// Accept visits every field of the PlanValue.
func (v PlanValue) Accept(visitor PlanValueVisitor) {
	visitor.VisitPlanPresentation(v.planVisibility, v.planSlot, v.planEntryVariant)
	for _, id := range v.planOrder {
		visitor.VisitPlanOrder(id)
	}
	visitor.VisitPlanStyle(v.planLimit, v.planVariant, v.planIndent)
}

type orderGroupPlan struct {
	participants []Key
	desired      []Key
}

// PlanChange is one selectable change in a diff plan. The zero PlanChange is empty.
type PlanChange struct {
	changeKey             PlanKey
	changeRegion          Key
	changeEntry           opt.Option[Key]
	changeLeaf            Leaf
	changeWriteScope      Scope
	changeCurrent         PlanValue
	changeTarget          PlanValue
	changeState           PlanState
	changeBinding         opt.Option[Binding]
	changePreset          planBool
	changeSeedVisibility  opt.Option[Visibility]
	changeForceWriteScope planBool
	changeOrderGroups     []orderGroupPlan
}

type planBool struct{ planBool uint8 }

func planTrue() planBool    { return planBool{planBool: 1} }
func planFalse() planBool   { return planBool{planBool: 0} }
func (b planBool) on() bool { return b.planBool != 0 }

// PlanChangeVisitor receives the identity, write scope, state, and before/after values of one change.
type PlanChangeVisitor interface {
	VisitPlanChangeMeta(PlanKey, Key, opt.Option[Key], Leaf)
	VisitPlanChangeEffect(Scope, PlanState, PlanValue, PlanValue)
}

// Accept visits the change's metadata and before/after effect.
func (c PlanChange) Accept(v PlanChangeVisitor) {
	v.VisitPlanChangeMeta(c.changeKey, c.changeRegion, c.changeEntry, c.changeLeaf)
	v.VisitPlanChangeEffect(c.changeWriteScope, c.changeState, c.changeCurrent, c.changeTarget)
}

// TimelinePlanChange is one selectable class-level timeline position change in a diff plan.
// The zero TimelinePlanChange is empty.
type TimelinePlanChange struct {
	timelineChangeKey        PlanKey
	timelineChangeClass      TimelineClass
	timelineChangeWriteScope Scope
	timelineChangeCurrent    opt.Option[TimelinePosition]
	timelineChangeTarget     TimelinePosition
	timelineChangeState      PlanState
	timelineChangePreset     planBool
}

// TimelinePlanChangeVisitor receives the identity, write scope, state, and before/after positions of one timeline change.
type TimelinePlanChangeVisitor interface {
	VisitTimelinePlanChangeMeta(PlanKey, TimelineClass)
	VisitTimelinePlanChangeEffect(Scope, PlanState, opt.Option[TimelinePosition], TimelinePosition)
}

// Accept visits the timeline change's metadata and before/after effect.
func (c TimelinePlanChange) Accept(v TimelinePlanChangeVisitor) {
	v.VisitTimelinePlanChangeMeta(c.timelineChangeKey, c.timelineChangeClass)
	v.VisitTimelinePlanChangeEffect(c.timelineChangeWriteScope, c.timelineChangeState, c.timelineChangeCurrent, c.timelineChangeTarget)
}

// Plan is the stateless diff computed from a layout, recommendation, released catalog, and request input.
// The zero Plan is empty.
type Plan struct {
	planOwner           Owner
	planRevision        Revision
	planScope           Scope
	planSource          PlanSource
	planDigest          PlanDigest
	planChanges         []PlanChange
	planTimelineChanges []TimelinePlanChange
}

// IsEmpty reports whether the plan contains zero region/entry and zero timeline changes.
func (p Plan) IsEmpty() bool { return len(p.planChanges) == 0 && len(p.planTimelineChanges) == 0 }

// PlanVisitor receives a plan's header, digest, ordered region/entry changes, and ordered timeline changes.
type PlanVisitor interface {
	VisitPlanHeader(Owner, Revision, Scope, PlanSource)
	VisitPlanDigest(PlanDigest)
	VisitPlanChange(PlanChange)
	VisitPlanTimelineChange(TimelinePlanChange)
}

// Accept visits the plan header, digest, each region/entry change, and each timeline change in deterministic order.
func (p Plan) Accept(v PlanVisitor) {
	v.VisitPlanHeader(p.planOwner, p.planRevision, p.planScope, p.planSource)
	v.VisitPlanDigest(p.planDigest)
	for _, change := range p.planChanges {
		v.VisitPlanChange(change)
	}
	for _, change := range p.planTimelineChanges {
		v.VisitPlanTimelineChange(change)
	}
}

// PlanSelection is a non-empty deduplicated list of opaque plan change keys. The zero PlanSelection is empty.
type PlanSelection struct{ planSelection []PlanKey }

// NewPlanSelection validates that at least one non-zero, non-duplicate plan change key is selected.
func NewPlanSelection(keys []PlanKey) (out outcome.Of[PlanSelection, Fail]) {
	if len(keys) == 0 {
		return out.Err(bad("selected"))
	}
	seen := make(map[PlanKey]bool, len(keys))
	for _, key := range keys {
		if key == (PlanKey{}) || seen[key] {
			return out.Err(bad("selected"))
		}
		seen[key] = true
	}
	return out.Ok(PlanSelection{planSelection: slices.Clone(keys)})
}

// ApplyPlanRequest binds a client's apply_plan submission to its previewed digest, input, and selected keys.
// The zero ApplyPlanRequest is unset.
type ApplyPlanRequest struct {
	reqOwner    Owner
	reqRevision Revision
	reqDigest   PlanDigest
	reqInput    PlanInput
	reqSelected PlanSelection
	reqFresh    Revision
}

// NewApplyPlanRequest builds an apply_plan request for the previewed owner, revision, digest, and input.
func NewApplyPlanRequest(owner Owner, revision Revision, digest PlanDigest, input PlanInput) ApplyPlanRequest {
	return ApplyPlanRequest{
		reqOwner:    owner,
		reqRevision: revision,
		reqDigest:   digest,
		reqInput:    input,
	}
}

// WithSelected attaches the opaque keys selected by the user.
func (r ApplyPlanRequest) WithSelected(selection PlanSelection) ApplyPlanRequest {
	r.reqSelected = selection
	return r
}

// WithFreshRevision attaches the fresh revision to assign when the plan produces an actual change.
func (r ApplyPlanRequest) WithFreshRevision(fresh Revision) ApplyPlanRequest {
	r.reqFresh = fresh
	return r
}

// AppliedPlan is the outcome of DecidePlan: the resulting layout, whether sheets changed, and the actual written scopes.
// The zero AppliedPlan is unchanged.
type AppliedPlan struct {
	appliedLayout          Layout
	appliedChanged         planBool
	appliedScopes          []Scope
	appliedPreset          opt.Option[Label]
	appliedTouchesTimeline planBool
	appliedTimelineOnly    planBool
}

// IsChanged reports whether the applied plan actually modified the layout or timeline sheets.
func (a AppliedPlan) IsChanged() bool { return a.appliedChanged.on() }

// IsTimelineTouched reports whether the applied plan modified the layout's timeline section.
func (a AppliedPlan) IsTimelineTouched() bool { return a.appliedTouchesTimeline.on() }

// IsTimelineOnly reports whether only timeline leaves were modified.
func (a AppliedPlan) IsTimelineOnly() bool { return a.appliedTimelineOnly.on() }

// AppliedPlanVisitor receives the committed layout, actual written scopes, and optional preset identifier.
type AppliedPlanVisitor interface {
	VisitAppliedLayout(Layout)
	VisitAppliedScope(Scope)
	VisitAppliedPreset(opt.Option[Label])
}

// Accept visits the applied plan result.
func (a AppliedPlan) Accept(v AppliedPlanVisitor) {
	v.VisitAppliedLayout(a.appliedLayout)
	for _, scope := range a.appliedScopes {
		v.VisitAppliedScope(scope)
	}
	v.VisitAppliedPreset(a.appliedPreset)
}

// ProjectPlan computes a deterministic diff plan without modifying the layout or persisting plan state.
// The target scope must identify a single supported client host (<host>:compact|regular) so current effective
// values align 1:1 with Resolve(layout, recommendation, released, host); global and bare form-factor scopes
// have no single host released catalog and fail closed with invalid_operation.
func ProjectPlan(current Layout, recommendation Recommendation, released ReleasedCatalog, input PlanInput) (out outcome.Of[Plan, Fail]) {
	current.known()
	recommendation.known()
	host, ok := scopeHost(input.planScope)
	if !ok {
		return out.Err(bad("scope"))
	}
	if !input.planSource.valid() {
		return out.Err(bad("source"))
	}
	if input.planView.IncludesComposerSlots() && !input.planView.IncludesEntryPresentation() {
		return out.Err(bad("view"))
	}
	if !input.planLegacyFold.IsNone() {
		validFold := true
		input.planLegacyFold.Match(func(pos TimelinePosition) { validFold = pos.known() }, func() {})
		if !validFold {
			return out.Err(bad("legacyFold"))
		}
	}

	var changes []PlanChange
	var timelineChanges []TimelinePlanChange
	switch input.planSource.planSourceKind.planSourceKind {
	case "recommendation":
		changes, timelineChanges = planRecommendation(current, recommendation, released, host, input)
	case "preset":
		if current.owner.kind.kind != "hub_public" {
			return out.Err(bad("preset"))
		}
		preset, found := input.planCatalog.presetByID(labelOf(input.planSource.presetLabel))
		if !found {
			return out.Err(bad("preset"))
		}
		changes, timelineChanges = planPreset(current, recommendation, released, host, input, preset)
	default:
		return out.Err(bad("source"))
	}

	seenKeys := make(map[PlanKey]bool, len(changes)+len(timelineChanges))
	for _, change := range changes {
		if seenKeys[change.changeKey] {
			defect.Raise("uiplacements.ProjectPlan", "duplicate plan key across changes")
		}
		seenKeys[change.changeKey] = true
	}
	for _, change := range timelineChanges {
		if seenKeys[change.timelineChangeKey] {
			defect.Raise("uiplacements.ProjectPlan", "duplicate plan key across changes and timeline_changes")
		}
		seenKeys[change.timelineChangeKey] = true
	}

	plan := Plan{
		planOwner:           current.owner,
		planRevision:        current.revision,
		planScope:           input.planScope,
		planSource:          input.planSource,
		planChanges:         changes,
		planTimelineChanges: timelineChanges,
	}
	plan.planDigest = computePlanDigest(current, recommendation, input, changes, timelineChanges)
	return out.Ok(plan)
}

// DecidePlan recomputes the plan on the current layout, verifies the digest and selected keys, and applies only the
// selected changes in one atomic transition.
func DecidePlan(current Layout, recommendation Recommendation, released ReleasedCatalog, req ApplyPlanRequest) (out outcome.Of[AppliedPlan, Fail]) {
	current.known()
	recommendation.known()
	if req.reqOwner != current.owner {
		return out.Err(denied("owner_mismatch"))
	}
	host, ok := scopeHost(req.reqInput.planScope)
	if !ok {
		return out.Err(bad("scope"))
	}
	if !req.reqInput.planSource.valid() {
		return out.Err(bad("source"))
	}
	if req.reqInput.planView.IncludesComposerSlots() && !req.reqInput.planView.IncludesEntryPresentation() {
		return out.Err(bad("view"))
	}
	if !req.reqInput.planLegacyFold.IsNone() {
		validFold := true
		req.reqInput.planLegacyFold.Match(func(pos TimelinePosition) { validFold = pos.known() }, func() {})
		if !validFold {
			return out.Err(bad("legacyFold"))
		}
	}
	if req.reqInput.planSource.planSourceKind.planSourceKind == "preset" {
		if current.owner.kind.kind != "hub_public" {
			return out.Err(bad("preset"))
		}
		if !req.reqInput.planCatalog.hasPreset(labelOf(req.reqInput.planSource.presetLabel)) {
			return out.Err(bad("preset"))
		}
	}
	if req.reqDigest == (PlanDigest{}) {
		return out.Err(bad("planDigest"))
	}
	if len(req.reqSelected.planSelection) == 0 {
		return out.Err(bad("selected"))
	}
	selectedSet := make(map[PlanKey]bool, len(req.reqSelected.planSelection))
	for _, key := range req.reqSelected.planSelection {
		if key == (PlanKey{}) || selectedSet[key] {
			return out.Err(bad("selected"))
		}
		selectedSet[key] = true
	}
	if req.reqRevision != current.revision {
		return out.Err(reread("revision_conflict"))
	}

	recomputed, failure := outcome.Unpack(ProjectPlan(current, recommendation, released, req.reqInput))
	if failure != nil {
		return out.Err(failure)
	}
	if req.reqDigest != recomputed.planDigest {
		return out.Err(reread("plan_conflict"))
	}

	byKey := make(map[PlanKey]PlanChange, len(recomputed.planChanges))
	for _, change := range recomputed.planChanges {
		byKey[change.changeKey] = change
	}
	timelineByKey := make(map[PlanKey]TimelinePlanChange, len(recomputed.planTimelineChanges))
	for _, change := range recomputed.planTimelineChanges {
		timelineByKey[change.timelineChangeKey] = change
	}
	for _, key := range req.reqSelected.planSelection {
		_, inChanges := byKey[key]
		_, inTimeline := timelineByKey[key]
		if !inChanges && !inTimeline {
			return out.Err(reread("plan_conflict"))
		}
	}

	next := current
	var writtenScopes []Scope
	addScope := func(scope Scope) {
		if !slices.Contains(writtenScopes, scope) {
			writtenScopes = append(writtenScopes, scope)
		}
	}

	// Apply non-order changes first in deterministic plan order, then region order permutations, then timeline changes.
	// When the timeline is adopted and a selected change targets the legacy fold leaf, apply the legacy fold rule
	// before per-class timeline_changes so explicit per-class selections take precedence.
	var selectedOrder []PlanChange
	for _, change := range recomputed.planChanges {
		if !selectedSet[change.changeKey] {
			continue
		}
		if change.changeLeaf.leaf == "order" {
			selectedOrder = append(selectedOrder, change)
			continue
		}
		before := next
		applySingleChange(&next, recommendation, released, host, change)
		if !sheetsEqual(before.baseline, next.baseline) || !sheetsEqual(before.overrides, next.overrides) || change.changeForceWriteScope.on() {
			addScope(change.changeWriteScope)
		}
		if next.timeline.adoption.IsAdopted() && !change.changeEntry.IsNone() &&
			req.reqInput.planCatalog.isLegacyFoldEntry(change.changeRegion, keyOf(change.changeEntry)) &&
			(change.changeLeaf.leaf == "visibility" || change.changeLeaf.leaf == "binding") {
			if foldState, ok := visibilityToLegacyFold(change.changeTarget.planVisibility); ok {
				beforeTL := next.timeline
				updatedTL, foldFail := outcome.Unpack(applyLegacyFoldTimeline(next.timeline, recommendation.timeline, foldState))
				if foldFail != nil {
					return out.Err(foldFail)
				}
				next.timeline = updatedTL
				if !timelinesEqual(beforeTL, next.timeline) {
					addScope(Scope{scope: "global"})
					addScope(Scope{scope: "compact"})
					addScope(Scope{scope: "regular"})
				}
			}
		}
	}
	for _, change := range selectedOrder {
		before := next
		applyOrderChange(&next, recommendation, released, host, change)
		if !sheetsEqual(before.baseline, next.baseline) || !sheetsEqual(before.overrides, next.overrides) {
			addScope(change.changeWriteScope)
		}
	}
	for _, change := range recomputed.planTimelineChanges {
		if !selectedSet[change.timelineChangeKey] {
			continue
		}
		beforeTimeline := next.timeline
		applyTimelinePlanChange(&next, recommendation, change)
		if !timelinesEqual(beforeTimeline, next.timeline) {
			addScope(change.timelineChangeWriteScope)
		}
	}

	regionChanged := !sheetsEqual(current.baseline, next.baseline) || !sheetsEqual(current.overrides, next.overrides)
	timelineChanged := !timelinesEqual(current.timeline, next.timeline)
	changed := regionChanged || timelineChanged || len(writtenScopes) > 0
	if !changed {
		return out.Ok(AppliedPlan{
			appliedLayout:  current,
			appliedChanged: planFalse(),
			appliedPreset:  req.reqInput.planSource.presetLabel,
		})
	}
	if req.reqFresh == (Revision{}) || req.reqFresh == current.revision {
		defect.Raise("uiplacements.DecidePlan", "a changing plan needs a fresh revision")
	}
	next.revision = req.reqFresh
	touchesTimeline := planFalse()
	timelineOnly := planFalse()
	if timelineChanged {
		touchesTimeline = planTrue()
		if !regionChanged {
			timelineOnly = planTrue()
		}
	}
	return out.Ok(AppliedPlan{
		appliedLayout:          next,
		appliedChanged:         planTrue(),
		appliedScopes:          writtenScopes,
		appliedPreset:          req.reqInput.planSource.presetLabel,
		appliedTouchesTimeline: touchesTimeline,
		appliedTimelineOnly:    timelineOnly,
	})
}

// scopeHost extracts the single supported client host from a client-scoped plan target (<host>:compact|regular).
func scopeHost(scope Scope) (Host, bool) {
	rawHost, formFactor, ok := strings.Cut(scope.scope, ":")
	if !ok || (formFactor != "compact" && formFactor != "regular") {
		return Host{}, false
	}
	host, failure := outcome.Unpack(ParseHost(rawHost))
	if failure != nil {
		return Host{}, false
	}
	return host, true
}

// defaultReleasedRegion selects the canonical unmounted ReleasedRegion (mount == None) for loc.
// Mount-specific deviations (e.g. context_menu) do not replace an unmounted region's canonical defaults.
// Genuine multi-mount regions (such as Web core/message.more with desktop/context/side) intentionally omit an
// unmounted bucket; for those, fall back to desktop when present or else the first sorted mount.
func defaultReleasedRegion(released ReleasedCatalog, loc Location) ReleasedRegion {
	for _, region := range released.releasedCatalog {
		if region.releasedTarget.location == loc && region.releasedTarget.mount.IsNone() {
			return region
		}
	}
	var fallback ReleasedRegion
	hasFallback := false
	for _, region := range released.releasedCatalog {
		if region.releasedTarget.location != loc {
			continue
		}
		if !hasFallback {
			fallback = region
			hasFallback = true
		}
		region.releasedTarget.mount.Match(func(m Label) {
			if m.label == "desktop" {
				fallback = region
			}
		}, func() {})
	}
	if hasFallback {
		return fallback
	}
	return ReleasedRegion{releasedTarget: ReleasedTarget{location: loc}}
}

// hasReleasedRegion reports whether loc exists in the host's released catalog (under any mount) or
// adapter-resolved view. Regions absent from the host's released catalog produce no region/entry changes.
func hasReleasedRegion(released ReleasedCatalog, input PlanInput, loc Location) bool {
	for _, region := range released.releasedCatalog {
		if region.releasedTarget.location == loc {
			return true
		}
	}
	for _, bucket := range input.planResolved.resolvedView {
		if bucket.releasedTarget.location == loc {
			return true
		}
	}
	return false
}

func defaultResolvedBucket(view ResolvedView, loc Location) (ResolvedBucket, bool) {
	for _, bucket := range view.resolvedView {
		if bucket.releasedTarget.location == loc && bucket.releasedTarget.mount.IsNone() {
			return bucket, true
		}
	}
	var fallback ResolvedBucket
	hasFallback := false
	for _, bucket := range view.resolvedView {
		if bucket.releasedTarget.location != loc {
			continue
		}
		if !hasFallback {
			fallback = bucket
			hasFallback = true
		}
		bucket.releasedTarget.mount.Match(func(m Label) {
			if m.label == "desktop" {
				fallback = bucket
			}
		}, func() {})
	}
	return fallback, hasFallback
}

func resolvedRegionForPlan(current Layout, recommendation Recommendation, released ReleasedCatalog, host Label, input PlanInput, loc Location) ResolvedBucket {
	if len(input.planResolved.resolvedView) > 0 {
		if bucket, found := defaultResolvedBucket(input.planResolved, loc); found {
			return bucket
		}
	}
	relRegion := defaultReleasedRegion(released, loc)
	return resolveRegion(current, recommendation, relRegion, host)
}

func resolvedEntryFor(bucket ResolvedBucket, id Key) (ResolvedEntry, bool) {
	for _, entry := range bucket.entries {
		if entry.key == id {
			return entry, true
		}
	}
	return ResolvedEntry{}, false
}

func planRecommendation(current Layout, recommendation Recommendation, released ReleasedCatalog, host Host, input PlanInput) ([]PlanChange, []TimelinePlanChange) {
	scope := input.planScope
	layers := scope.layers()
	unified := input.planView.IncludesEntryPresentation()
	catalog := input.planCatalog
	hostLabel := ParseLabel(host.host)

	regions := recommendationRegions(recommendation.baseline, layers)
	var changes []PlanChange
	for _, region := range regions {
		loc := Location{scope: scope, key: region}
		if !hasReleasedRegion(released, input, loc) {
			continue
		}
		recBucket := combine(loc, recommendation.baseline.layers(loc))
		resolved := resolvedRegionForPlan(current, recommendation, released, hostLabel, input, loc)
		baseBucket := combine(loc, current.baseline.layers(loc))
		effBucket := current.effective(loc)
		exactOverride := current.overrides.at(loc)
		ancOverrides := ancestorOverrideBuckets(current.overrides, loc)

		for _, recEntry := range recBucket.entries {
			id := recEntry.key
			if catalog.isProtected(loc, id) || recEntry.binding.IsNone() || !scope.allowsBinding(recEntry.binding) {
				continue
			}
			target := Target{location: loc, key: opt.Some(id)}
			choices := recommendation.choicesFor(target)
			visLocked := catalog.isVisibilityLocked(loc, id)
			recVis := opt.None[Visibility]()
			if !visLocked && !recEntry.presentation.visibility.IsNone() && choices.allowsVisibility(visibilityOf(recEntry.presentation.visibility)) {
				recVis = recEntry.presentation.visibility
			}
			recSlot := opt.None[Slot]()
			if unified && !recEntry.presentation.slot.IsNone() && slices.ContainsFunc(choices.slots, func(s Slot) bool { return recEntry.presentation.slot == opt.Some(s) }) {
				recSlot = recEntry.presentation.slot
			}
			recEntryVar := opt.None[EntryVariant]()
			if unified && !recEntry.presentation.variant.IsNone() && slices.ContainsFunc(choices.variants, func(v EntryVariant) bool { return recEntry.presentation.variant == opt.Some(v) }) {
				recEntryVar = recEntry.presentation.variant
			}

			resEntry, inResolved := resolvedEntryFor(resolved, id)

			if !scope.accepted(id, effBucket, recBucket) {
				// Unadopted entry: binding and its required initial presentation are one indivisible option.
				// Per Resolve semantics, unbound overrides remain dormant and do not alter current effective values.
				seedVis := recVis
				if seedVis.IsNone() {
					if baseVis := baseBucket.entry(id).presentation.visibility; !baseVis.IsNone() && visibilityOf(baseVis).editable() {
						seedVis = baseVis
					}
				}
				if seedVis.IsNone() && !visLocked {
					continue
				}
				hasDormant := hasDormantOverride(ancOverrides, exactOverride, id, unified, choices, visLocked)

				targetVal := PlanValue{
					planVisibility:   seedVis,
					planSlot:         recSlot,
					planEntryVariant: recEntryVar,
				}
				curVal := PlanValue{}
				if inResolved {
					if !seedVis.IsNone() {
						curVal.planVisibility = resEntry.presentation.visibility
					}
					if !recSlot.IsNone() {
						curVal.planSlot = resEntry.presentation.slot
					}
					if !recEntryVar.IsNone() {
						curVal.planEntryVariant = resEntry.presentation.variant
					}
				}

				if hasDormant {
					dormantTarget := targetVal
					if transientVis, hasTransient := input.transientVisibilityOf(loc, id); hasTransient && !hasEntryVisibilityOverride(Bucket{}, ancOverrides, id) {
						dormantTarget.planVisibility = opt.Some(transientVis)
					}
					changes = append(changes, PlanChange{
						changeKey:            entryPlanKey(region, id, "binding"),
						changeRegion:         region,
						changeEntry:          opt.Some(id),
						changeLeaf:           ParseLeaf("binding"),
						changeWriteScope:     scope,
						changeCurrent:        curVal,
						changeTarget:         dormantTarget,
						changeState:          PlanStateDormant(),
						changeBinding:        recEntry.binding,
						changeSeedVisibility: seedVis,
					})
					continue
				}

				if inResolved {
					visDiffers := !seedVis.IsNone() && curVal.planVisibility != seedVis
					if visDiffers {
						if transientVis, hasTransient := input.transientVisibilityOf(loc, id); hasTransient && curVal.planVisibility == opt.Some(transientVis) {
							visDiffers = false
						}
					}
					differs := visDiffers ||
						(!recSlot.IsNone() && curVal.planSlot != recSlot) ||
						(!recEntryVar.IsNone() && curVal.planEntryVariant != recEntryVar)
					if !differs {
						continue
					}
					if resEntry.resolvedSource == resolvedSourceReleased() &&
						recVis == opt.Some(ParseVisibility("hidden")) &&
						resEntry.presentation.visibility != opt.Some(ParseVisibility("hidden")) {
						continue
					}
				}

				changes = append(changes, PlanChange{
					changeKey:            entryPlanKey(region, id, "binding"),
					changeRegion:         region,
					changeEntry:          opt.Some(id),
					changeLeaf:           ParseLeaf("binding"),
					changeWriteScope:     scope,
					changeCurrent:        curVal,
					changeTarget:         targetVal,
					changeState:          PlanStateNew(),
					changeBinding:        recEntry.binding,
					changeSeedVisibility: seedVis,
				})
				continue
			}

			// Accepted entry: current effective presentation comes directly from Resolve (released < baseline < override).
			curVis := effectiveEntryVisibility(resEntry.presentation.visibility, current, catalog, input, region, id)
			skipTransientVis := false
			if transientVis, hasTransient := input.transientVisibilityOf(loc, id); hasTransient && curVis == opt.Some(transientVis) {
				skipTransientVis = true
			}
			if !recVis.IsNone() && curVis != recVis && !skipTransientVis {
				state := PlanStateUpdate()
				if hasEntryVisibilityOverride(exactOverride, ancOverrides, id) {
					state = PlanStateOverrides()
				}
				forceWrite := planFalse()
				if curVis != resEntry.presentation.visibility {
					forceWrite = planTrue()
				}
				changes = append(changes, PlanChange{
					changeKey:             entryPlanKey(region, id, "visibility"),
					changeRegion:          region,
					changeEntry:           opt.Some(id),
					changeLeaf:            ParseLeaf("visibility"),
					changeWriteScope:      scope,
					changeCurrent:         PlanValue{planVisibility: curVis},
					changeTarget:          PlanValue{planVisibility: recVis},
					changeState:           state,
					changeForceWriteScope: forceWrite,
				})
			}

			if !recSlot.IsNone() && resEntry.presentation.slot != recSlot {
				state := PlanStateUpdate()
				if hasEntrySlotOverride(exactOverride, ancOverrides, id) {
					state = PlanStateOverrides()
				}
				changes = append(changes, PlanChange{
					changeKey:        entryPlanKey(region, id, "slot"),
					changeRegion:     region,
					changeEntry:      opt.Some(id),
					changeLeaf:       ParseLeaf("slot"),
					changeWriteScope: scope,
					changeCurrent:    PlanValue{planSlot: resEntry.presentation.slot},
					changeTarget:     PlanValue{planSlot: recSlot},
					changeState:      state,
				})
			}

			if !recEntryVar.IsNone() && resEntry.presentation.variant != recEntryVar {
				state := PlanStateUpdate()
				if hasEntryVariantOverride(exactOverride, ancOverrides, id) {
					state = PlanStateOverrides()
				}
				changes = append(changes, PlanChange{
					changeKey:        entryPlanKey(region, id, "entry_variant"),
					changeRegion:     region,
					changeEntry:      opt.Some(id),
					changeLeaf:       ParseLeaf("entry_variant"),
					changeWriteScope: scope,
					changeCurrent:    PlanValue{planEntryVariant: resEntry.presentation.variant},
					changeTarget:     PlanValue{planEntryVariant: recEntryVar},
					changeState:      state,
				})
			}
		}

		// Region-level order change (at most one per region; permutes only within ReleasedRegion order groups).
		relRegion := defaultReleasedRegion(released, loc)
		if orderChange, ok := planRegionOrder(loc, relRegion, resolved, effBucket, recBucket, exactOverride, ancOverrides, catalog, unified); ok {
			changes = append(changes, orderChange)
		}

		// Region-level limit change (current comes directly from Resolve).
		if !recBucket.style.limit.IsNone() {
			curLimit := resolved.style.limit
			if curLimit != recBucket.style.limit {
				state := PlanStateUpdate()
				if hasLimitOverride(exactOverride, ancOverrides) {
					state = PlanStateOverrides()
				}
				changes = append(changes, PlanChange{
					changeKey:        regionPlanKey(region, "limit"),
					changeRegion:     region,
					changeLeaf:       ParseLeaf("limit"),
					changeWriteScope: scope,
					changeCurrent:    PlanValue{planLimit: curLimit},
					changeTarget:     PlanValue{planLimit: recBucket.style.limit},
					changeState:      state,
				})
			}
		}

		// Region-level variant change (current comes directly from Resolve).
		if !recBucket.style.variant.IsNone() && recommendation.allowsVariant(loc, labelOf(recBucket.style.variant)) {
			curVar := resolved.style.variant
			if curVar != recBucket.style.variant {
				state := PlanStateUpdate()
				if hasVariantOverride(exactOverride, ancOverrides) {
					state = PlanStateOverrides()
				}
				changes = append(changes, PlanChange{
					changeKey:        regionPlanKey(region, "variant"),
					changeRegion:     region,
					changeLeaf:       ParseLeaf("variant"),
					changeWriteScope: scope,
					changeCurrent:    PlanValue{planVariant: curVar},
					changeTarget:     PlanValue{planVariant: recBucket.style.variant},
					changeState:      state,
				})
			}
		}

		// Region-level indent change (exact-scope declared indent choices only; current comes from Resolve).
		if choice, offered := recommendation.choices.indents[loc]; offered {
			recIndent := choice.defaults.overlay(recBucket.style.indent)
			if choice.allows(recIndent) {
				curIndent := choice.defaults.overlay(resolved.style.indent)
				if curIndent != recIndent {
					state := PlanStateUpdate()
					if hasIndentOverride(exactOverride, ancOverrides) {
						state = PlanStateOverrides()
					}
					changes = append(changes, PlanChange{
						changeKey:        regionPlanKey(region, "indent"),
						changeRegion:     region,
						changeLeaf:       ParseLeaf("indent"),
						changeWriteScope: scope,
						changeCurrent:    PlanValue{planIndent: opt.Some(curIndent)},
						changeTarget:     PlanValue{planIndent: opt.Some(recIndent)},
						changeState:      state,
					})
				}
			}
		}
	}
	timelineChanges := planTimelineRecommendation(current, recommendation, scope)
	return changes, timelineChanges
}

func planPreset(current Layout, recommendation Recommendation, released ReleasedCatalog, host Host, input PlanInput, preset Preset) ([]PlanChange, []TimelinePlanChange) {
	targetScope := input.planScope
	globalScope := Scope{scope: "global"}
	unified := input.planView.IncludesEntryPresentation()
	catalog := input.planCatalog
	hostLabel := ParseLabel(host.host)

	var changes []PlanChange
	var timelineChanges []TimelinePlanChange
	for _, presetBucket := range preset.presetSheet.sheet {
		region := presetBucket.location.key
		targetLoc := Location{scope: targetScope, key: region}
		regionPresent := hasReleasedRegion(released, input, targetLoc)
		resolvedTarget := resolvedRegionForPlan(current, recommendation, released, hostLabel, input, targetLoc)

		// 1. Region limit leaf (writes to targetScope; current comes directly from Resolve).
		if regionPresent && !presetBucket.style.limit.IsNone() && recommendation.baseline.defines(targetLoc) {
			curLimit := resolvedTarget.style.limit
			if curLimit != presetBucket.style.limit {
				exactOverride := current.overrides.at(targetLoc)
				ancOverrides := ancestorOverrideBuckets(current.overrides, targetLoc)
				state := PlanStateUpdate()
				if hasLimitOverride(exactOverride, ancOverrides) {
					state = PlanStateOverrides()
				}
				changes = append(changes, PlanChange{
					changeKey:        regionPlanKey(region, "limit"),
					changeRegion:     region,
					changeLeaf:       ParseLeaf("limit"),
					changeWriteScope: targetScope,
					changeCurrent:    PlanValue{planLimit: curLimit},
					changeTarget:     PlanValue{planLimit: presetBucket.style.limit},
					changeState:      state,
					changePreset:     planTrue(),
				})
			}
		}

		// 2. Region variant leaf (writes to targetScope; current comes directly from Resolve).
		if regionPresent && !presetBucket.style.variant.IsNone() && recommendation.baseline.defines(targetLoc) && recommendation.allowsVariant(targetLoc, labelOf(presetBucket.style.variant)) {
			curVar := resolvedTarget.style.variant
			if curVar != presetBucket.style.variant {
				exactOverride := current.overrides.at(targetLoc)
				ancOverrides := ancestorOverrideBuckets(current.overrides, targetLoc)
				state := PlanStateUpdate()
				if hasVariantOverride(exactOverride, ancOverrides) {
					state = PlanStateOverrides()
				}
				changes = append(changes, PlanChange{
					changeKey:        regionPlanKey(region, "variant"),
					changeRegion:     region,
					changeLeaf:       ParseLeaf("variant"),
					changeWriteScope: targetScope,
					changeCurrent:    PlanValue{planVariant: curVar},
					changeTarget:     PlanValue{planVariant: presetBucket.style.variant},
					changeState:      state,
					changePreset:     planTrue(),
				})
			}
		}

		// 3. Entry visibility leaves (global product switches -> global; all others -> targetScope).
		for _, presetEntry := range presetBucket.entries {
			if presetEntry.presentation.visibility.IsNone() || !visibilityOf(presetEntry.presentation.visibility).editable() {
				continue
			}
			id := presetEntry.key
			targetVis := presetEntry.presentation.visibility
			if current.timeline.adoption.IsAdopted() && catalog.isLegacyFoldEntry(region, id) {
				timelineChanges = append(timelineChanges, planTimelineLegacyFold(current, recommendation, targetVis)...)
				continue
			}
			if !regionPresent {
				continue
			}
			writeScope := targetScope
			if preset.isGlobalEntry(id) {
				writeScope = globalScope
			}
			loc := Location{scope: writeScope, key: region}
			if !recommendation.baseline.defines(loc) || catalog.isVisibilityLocked(loc, id) {
				continue
			}
			recBucket := combine(loc, recommendation.baseline.layers(loc))
			recEntry := recBucket.entry(id)
			if recEntry.binding.IsNone() || !writeScope.allowsBinding(recEntry.binding) {
				continue
			}
			target := Target{location: loc, key: opt.Some(id)}
			choices := recommendation.choicesFor(target)
			if !choices.allowsVisibility(visibilityOf(targetVis)) {
				continue
			}

			effBucket := current.effective(loc)
			exactOverride := current.overrides.at(loc)
			ancOverrides := ancestorOverrideBuckets(current.overrides, loc)
			resEntry, inResolved := resolvedEntryFor(resolvedTarget, id)
			transientVis, hasTransient := input.transientVisibilityOf(targetLoc, id)
			forceForTransient := hasTransient && targetVis != opt.Some(transientVis)

			if writeScope.accepted(id, effBucket, recBucket) {
				storedVis := resEntry.presentation.visibility
				if writeScope == globalScope {
					storedVis = effBucket.entry(id).presentation.visibility
					if storedVis.IsNone() && inResolved {
						storedVis = resEntry.presentation.visibility
					}
				}
				curVis := effectiveEntryVisibility(storedVis, current, catalog, input, region, id)
				if curVis == targetVis {
					continue
				}
				state := PlanStateUpdate()
				if hasEntryVisibilityOverride(exactOverride, ancOverrides, id) {
					state = PlanStateOverrides()
				}
				forceWrite := planFalse()
				if curVis != storedVis || forceForTransient {
					forceWrite = planTrue()
				}
				changes = append(changes, PlanChange{
					changeKey:             entryPlanKey(region, id, "visibility"),
					changeRegion:          region,
					changeEntry:           opt.Some(id),
					changeLeaf:            ParseLeaf("visibility"),
					changeWriteScope:      writeScope,
					changeCurrent:         PlanValue{planVisibility: curVis},
					changeTarget:          PlanValue{planVisibility: targetVis},
					changeState:           state,
					changePreset:          planTrue(),
					changeForceWriteScope: forceWrite,
				})
				continue
			}

			// Unadopted preset entry: bind atomically on apply; current effective value matches Resolve (dormant overrides inactive).
			hasDormant := hasDormantOverride(ancOverrides, exactOverride, id, unified, choices, false)
			seedVis := recEntry.presentation.visibility
			if seedVis.IsNone() || !choices.allowsVisibility(visibilityOf(seedVis)) {
				seedVis = targetVis
			}
			curVis := opt.None[Visibility]()
			if inResolved {
				curVis = resEntry.presentation.visibility
			}
			curVis = effectiveEntryVisibility(curVis, current, catalog, input, region, id)
			unadoptedForceWrite := planFalse()
			if forceForTransient {
				unadoptedForceWrite = planTrue()
			}

			if hasDormant {
				changes = append(changes, PlanChange{
					changeKey:             entryPlanKey(region, id, "visibility"),
					changeRegion:          region,
					changeEntry:           opt.Some(id),
					changeLeaf:            ParseLeaf("visibility"),
					changeWriteScope:      writeScope,
					changeCurrent:         PlanValue{planVisibility: curVis},
					changeTarget:          PlanValue{planVisibility: targetVis},
					changeState:           PlanStateDormant(),
					changeBinding:         recEntry.binding,
					changePreset:          planTrue(),
					changeSeedVisibility:  seedVis,
					changeForceWriteScope: unadoptedForceWrite,
				})
				continue
			}

			if inResolved && curVis == targetVis {
				continue
			}
			changes = append(changes, PlanChange{
				changeKey:             entryPlanKey(region, id, "visibility"),
				changeRegion:          region,
				changeEntry:           opt.Some(id),
				changeLeaf:            ParseLeaf("visibility"),
				changeWriteScope:      writeScope,
				changeCurrent:         PlanValue{planVisibility: curVis},
				changeTarget:          PlanValue{planVisibility: targetVis},
				changeState:           PlanStateNew(),
				changeBinding:         recEntry.binding,
				changePreset:          planTrue(),
				changeSeedVisibility:  seedVis,
				changeForceWriteScope: unadoptedForceWrite,
			})
		}
	}
	return changes, timelineChanges
}

func timelinePlanKey(class TimelineClass) PlanKey {
	return PlanKey{planKey: "timeline:" + class.timelineClass + ":position"}
}

// legacyTimelineFoldClasses mirrors the seven historical fold classes in contract order (matching LegacyFoldPresetBucket).
func legacyTimelineFoldClasses() []TimelineClass {
	raw := []string{
		"supervision", "conversation_relay", "patrol_followup", "scheduled_task",
		"settled_approval", "extension_info", "task_done_notice",
	}
	out := make([]TimelineClass, 0, len(raw))
	for _, id := range raw {
		out = append(out, TimelineClass{timelineClass: id})
	}
	return out
}

func timelinePositionInView(view TimelineView, class TimelineClass) TimelinePosition {
	for _, placement := range view.timelineView {
		if placement.class == class {
			return placement.position
		}
	}
	return TimelinePosition{}
}

func hasTimelinePositionOverride(timeline Timeline, scope Scope, class TimelineClass) bool {
	for _, layerScope := range scope.layers() {
		bucket := timeline.at(timeline.overrides, layerScope)
		if !bucket.entry(class).position.IsNone() {
			return true
		}
	}
	return false
}

func planTimelineLegacyFold(current Layout, recommendation Recommendation, targetVis opt.Option[Visibility]) []TimelinePlanChange {
	var targetPos TimelinePosition
	targetVis.Match(func(vis Visibility) {
		switch vis.visibility {
		case "hidden":
			targetPos = TimelinePosition{timelinePosition: "inside"}
		case "pinned":
			targetPos = TimelinePosition{timelinePosition: "outside"}
		}
	}, func() {})
	if !targetPos.known() {
		return nil
	}
	globalScope := Scope{scope: "global"}
	view, failure := outcome.Unpack(ProjectTimeline(current.timeline, recommendation.timeline, globalScope))
	if failure != nil {
		return nil
	}
	var out []TimelinePlanChange
	for _, class := range legacyTimelineFoldClasses() {
		curPos := timelinePositionInView(view, class)
		if curPos == targetPos {
			continue
		}
		curOpt := opt.None[TimelinePosition]()
		if curPos.known() {
			curOpt = opt.Some(curPos)
		}
		state := PlanStateUpdate()
		if hasTimelinePositionOverride(current.timeline, globalScope, class) {
			state = PlanStateOverrides()
		} else if curOpt.IsNone() {
			state = PlanStateNew()
		}
		out = append(out, TimelinePlanChange{
			timelineChangeKey:        timelinePlanKey(class),
			timelineChangeClass:      class,
			timelineChangeWriteScope: globalScope,
			timelineChangeCurrent:    curOpt,
			timelineChangeTarget:     targetPos,
			timelineChangeState:      state,
			timelineChangePreset:     planTrue(),
		})
	}
	return out
}

func planTimelineRecommendation(current Layout, recommendation Recommendation, scope Scope) []TimelinePlanChange {
	if !current.timeline.adoption.IsAdopted() {
		return nil
	}
	if len(recommendation.timeline.baseline) == 0 && len(recommendation.timeline.defaults) == 0 {
		return nil
	}
	view, failure := outcome.Unpack(ProjectTimeline(current.timeline, recommendation.timeline, scope))
	if failure != nil {
		return nil
	}
	layers := scope.layers()
	var out []TimelinePlanChange
	for _, class := range NewTimelineClassCatalog().timelineClassCatalog {
		var recPos TimelinePosition
		for _, entry := range recommendation.timeline.defaults {
			if entry.class == class {
				entry.position.Match(func(p TimelinePosition) { recPos = p }, func() {})
			}
		}
		for _, layerScope := range layers {
			bucket := timelineBucketFrom(recommendation.timeline.baseline, layerScope)
			bucket.entry(class).position.Match(func(p TimelinePosition) { recPos = p }, func() {})
		}
		if !recPos.known() {
			continue
		}
		curPos := timelinePositionInView(view, class)
		if curPos == recPos {
			continue
		}
		curOpt := opt.None[TimelinePosition]()
		if curPos.known() {
			curOpt = opt.Some(curPos)
		}
		state := PlanStateUpdate()
		if hasTimelinePositionOverride(current.timeline, scope, class) {
			state = PlanStateOverrides()
		} else if curOpt.IsNone() {
			state = PlanStateNew()
		}
		out = append(out, TimelinePlanChange{
			timelineChangeKey:        timelinePlanKey(class),
			timelineChangeClass:      class,
			timelineChangeWriteScope: scope,
			timelineChangeCurrent:    curOpt,
			timelineChangeTarget:     recPos,
			timelineChangeState:      state,
			timelineChangePreset:     planFalse(),
		})
	}
	return out
}

func applyTimelinePlanChange(layout *Layout, recommendation Recommendation, change TimelinePlanChange) {
	scope := change.timelineChangeWriteScope
	class := change.timelineChangeClass
	target := change.timelineChangeTarget

	if change.timelineChangePreset.on() {
		bucket := layout.timeline.at(layout.timeline.overrides, scope)
		entry := bucket.entry(class)
		entry.position = opt.Some(target)
		bucket.entries = withTimelineEntry(entry, bucket.entries)
		layout.timeline.overrides = layout.timeline.withBucket(layout.timeline.overrides, bucket)
		return
	}

	// Recommendation change: update baseline at write scope and reconcile exact/ancestor overrides so target takes effect.
	baseBucket := layout.timeline.at(layout.timeline.baseline, scope)
	baseEntry := baseBucket.entry(class)
	baseEntry.position = opt.Some(target)
	baseBucket.entries = withTimelineEntry(baseEntry, baseBucket.entries)
	layout.timeline.baseline = layout.timeline.withBucket(layout.timeline.baseline, baseBucket)

	clearExactTimelinePositionOverride(&layout.timeline, scope, class)
	view, failure := outcome.Unpack(ProjectTimeline(layout.timeline, recommendation.timeline, scope))
	if failure != nil {
		return
	}
	if timelinePositionInView(view, class) != target {
		ovBucket := layout.timeline.at(layout.timeline.overrides, scope)
		ovEntry := ovBucket.entry(class)
		ovEntry.position = opt.Some(target)
		ovBucket.entries = withTimelineEntry(ovEntry, ovBucket.entries)
		layout.timeline.overrides = layout.timeline.withBucket(layout.timeline.overrides, ovBucket)
	}
}

func clearExactTimelinePositionOverride(timeline *Timeline, scope Scope, class TimelineClass) {
	bucket := timeline.at(timeline.overrides, scope)
	entry := bucket.entry(class)
	if entry.position.IsNone() {
		return
	}
	entry.position = opt.None[TimelinePosition]()
	bucket.entries = withTimelineEntry(entry, bucket.entries)
	timeline.overrides = timeline.withBucket(timeline.overrides, bucket)
}

func timelinesEqual(a, b Timeline) bool {
	if a.adoption != b.adoption {
		return false
	}
	return timelineBucketsEqual(a.baseline, b.baseline) && timelineBucketsEqual(a.overrides, b.overrides)
}

func timelineBucketsEqual(a, b []TimelineBucket) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].scope != b[i].scope || a[i].scene != b[i].scene || !slices.Equal(a[i].entries, b[i].entries) {
			return false
		}
	}
	return true
}

type orderGroupIndex struct{ orderGroupIndex int }

type reorderGroupKey struct {
	group orderGroupIndex
	slot  Slot
}

func planRegionOrder(
	loc Location,
	relRegion ReleasedRegion,
	resolved ResolvedBucket,
	effBucket, recBucket, exactOverride Bucket,
	ancOverrides []Bucket,
	catalog PlanCatalog,
	unified bool,
) (PlanChange, bool) {
	scope := loc.scope
	// Derive current accepted order directly from Resolve so plan current.order matches resolved order 1:1.
	var acceptedOrder []Key
	for _, entry := range resolved.entries {
		if scope.accepted(entry.key, effBucket, recBucket) {
			acceptedOrder = append(acceptedOrder, entry.key)
		}
	}
	if len(acceptedOrder) <= 1 {
		return PlanChange{}, false
	}

	// Read co-orderable groups solely from ReleasedRegion.orderGroups.
	// When no groups are declared, the whole region forms one group (still sub-partitioned by slot when unified).
	// When groups are declared, entries outside all groups keep fixed positions and never participate in reordering.
	declaredGroups := relRegion.orderGroups.orderGroups
	groupIndexOf := make(map[Key]orderGroupIndex)
	for idx, group := range declaredGroups {
		for _, id := range group.orderGroup {
			groupIndexOf[id] = orderGroupIndex{orderGroupIndex: idx}
		}
	}

	var groupKeys []reorderGroupKey
	groupCurrent := make(map[reorderGroupKey][]Key)
	for _, id := range acceptedOrder {
		if catalog.isProtected(loc, id) {
			continue
		}
		var groupIdx orderGroupIndex
		if len(declaredGroups) > 0 {
			var grouped bool
			groupIdx, grouped = groupIndexOf[id]
			if !grouped {
				continue
			}
		}
		var slot Slot
		if unified {
			if resEntry, ok := resolvedEntryFor(resolved, id); ok {
				resEntry.presentation.slot.Match(func(s Slot) { slot = s }, func() {})
			}
		}
		gk := reorderGroupKey{group: groupIdx, slot: slot}
		if _, seen := groupCurrent[gk]; !seen {
			groupKeys = append(groupKeys, gk)
		}
		groupCurrent[gk] = append(groupCurrent[gk], id)
	}

	recRank := make(map[Key]int, len(recBucket.entries))
	for i, entry := range recBucket.entries {
		recRank[entry.key] = i
	}

	targetAccepted := slices.Clone(acceptedOrder)
	var changingGroups []orderGroupPlan
	movingSet := make(map[Key]bool)

	for _, gk := range groupKeys {
		members := groupCurrent[gk]
		if len(members) <= 1 {
			continue
		}
		desired := slices.Clone(members)
		slices.SortStableFunc(desired, func(a, b Key) int {
			return recRank[a] - recRank[b]
		})
		if slices.Equal(members, desired) {
			continue
		}
		changingGroups = append(changingGroups, orderGroupPlan{
			participants: members,
			desired:      desired,
		})
		for _, id := range members {
			movingSet[id] = true
		}
		permuteGroupInPlace(targetAccepted, members, desired)
	}

	if len(changingGroups) == 0 {
		return PlanChange{}, false
	}

	state := PlanStateUpdate()
	if hasOrderOverrideForAny(exactOverride, ancOverrides, movingSet) {
		state = PlanStateOverrides()
	}

	return PlanChange{
		changeKey:         regionPlanKey(loc.key, "order"),
		changeRegion:      loc.key,
		changeLeaf:        ParseLeaf("order"),
		changeWriteScope:  scope,
		changeCurrent:     PlanValue{planOrder: acceptedOrder},
		changeTarget:      PlanValue{planOrder: targetAccepted},
		changeState:       state,
		changeOrderGroups: changingGroups,
	}, true
}

func permuteGroupInPlace(order []Key, participants, desired []Key) {
	inGroup := make(map[Key]bool, len(participants))
	for _, id := range participants {
		inGroup[id] = true
	}
	next := 0
	for i, id := range order {
		if inGroup[id] {
			order[i] = desired[next]
			next++
		}
	}
}

func applySingleChange(layout *Layout, recommendation Recommendation, released ReleasedCatalog, host Host, change PlanChange) {
	loc := Location{scope: change.changeWriteScope, key: change.changeRegion}
	hostLabel := ParseLabel(host.host)
	relRegion := defaultReleasedRegion(released, loc)

	switch change.changeLeaf.leaf {
	case "binding":
		id := keyOf(change.changeEntry)
		baseBucket := layout.baseline.at(loc)
		baseEntry := baseBucket.entry(id)
		baseEntry.binding = change.changeBinding
		storedVis := change.changeSeedVisibility
		if storedVis.IsNone() {
			storedVis = change.changeTarget.planVisibility
		}
		if !storedVis.IsNone() {
			baseEntry.presentation.visibility = storedVis
		}
		if !change.changeTarget.planSlot.IsNone() {
			baseEntry.presentation.slot = change.changeTarget.planSlot
		}
		if !change.changeTarget.planEntryVariant.IsNone() {
			baseEntry.presentation.variant = change.changeTarget.planEntryVariant
		}
		layout.baseline = withBucket(layout.baseline, withEntry(baseBucket, baseEntry))

		if !storedVis.IsNone() {
			reconcileEntryOverrideLeaf(layout, recommendation, loc, id, ParseLeaf("visibility"), EntryPresentation{visibility: storedVis}, false)
		}
		if !change.changeTarget.planSlot.IsNone() {
			reconcileEntryOverrideLeaf(layout, recommendation, loc, id, ParseLeaf("slot"), EntryPresentation{slot: change.changeTarget.planSlot}, false)
		}
		if !change.changeTarget.planEntryVariant.IsNone() {
			reconcileEntryOverrideLeaf(layout, recommendation, loc, id, ParseLeaf("entry_variant"), EntryPresentation{variant: change.changeTarget.planEntryVariant}, false)
		}

	case "visibility":
		id := keyOf(change.changeEntry)
		if change.changePreset.on() {
			if !change.changeBinding.IsNone() {
				baseBucket := layout.baseline.at(loc)
				baseEntry := baseBucket.entry(id)
				baseEntry.binding = change.changeBinding
				if baseEntry.presentation.visibility.IsNone() {
					baseEntry.presentation.visibility = change.changeSeedVisibility
				}
				layout.baseline = withBucket(layout.baseline, withEntry(baseBucket, baseEntry))
			}
			reconcileEntryOverrideLeaf(layout, recommendation, loc, id, ParseLeaf("visibility"), EntryPresentation{visibility: change.changeTarget.planVisibility}, change.changeForceWriteScope.on())
			return
		}
		baseBucket := layout.baseline.at(loc)
		baseEntry := baseBucket.entry(id)
		baseEntry.presentation.visibility = change.changeTarget.planVisibility
		layout.baseline = withBucket(layout.baseline, withEntry(baseBucket, baseEntry))
		reconcileEntryOverrideLeaf(layout, recommendation, loc, id, ParseLeaf("visibility"), EntryPresentation{visibility: change.changeTarget.planVisibility}, change.changeForceWriteScope.on())

	case "slot":
		id := keyOf(change.changeEntry)
		baseBucket := layout.baseline.at(loc)
		baseEntry := baseBucket.entry(id)
		baseEntry.presentation.slot = change.changeTarget.planSlot
		layout.baseline = withBucket(layout.baseline, withEntry(baseBucket, baseEntry))
		reconcileEntryOverrideLeaf(layout, recommendation, loc, id, ParseLeaf("slot"), EntryPresentation{slot: change.changeTarget.planSlot}, false)

	case "entry_variant":
		id := keyOf(change.changeEntry)
		baseBucket := layout.baseline.at(loc)
		baseEntry := baseBucket.entry(id)
		baseEntry.presentation.variant = change.changeTarget.planEntryVariant
		layout.baseline = withBucket(layout.baseline, withEntry(baseBucket, baseEntry))
		reconcileEntryOverrideLeaf(layout, recommendation, loc, id, ParseLeaf("entry_variant"), EntryPresentation{variant: change.changeTarget.planEntryVariant}, false)

	case "limit":
		if change.changePreset.on() {
			clearExactLimitOverride(layout, loc)
			if resolveRegion(*layout, recommendation, relRegion, hostLabel).style.limit != change.changeTarget.planLimit {
				ovBucket := layout.overrides.at(loc)
				ovBucket.style.limit = change.changeTarget.planLimit
				layout.overrides = withBucket(layout.overrides, ovBucket)
			}
			return
		}
		baseBucket := layout.baseline.at(loc)
		baseBucket.style.limit = change.changeTarget.planLimit
		layout.baseline = withBucket(layout.baseline, baseBucket)
		clearExactLimitOverride(layout, loc)
		if resolveRegion(*layout, recommendation, relRegion, hostLabel).style.limit != change.changeTarget.planLimit {
			ovBucket := layout.overrides.at(loc)
			ovBucket.style.limit = change.changeTarget.planLimit
			layout.overrides = withBucket(layout.overrides, ovBucket)
		}

	case "variant":
		if change.changePreset.on() {
			clearExactVariantOverride(layout, loc)
			if resolveRegion(*layout, recommendation, relRegion, hostLabel).style.variant != change.changeTarget.planVariant {
				ovBucket := layout.overrides.at(loc)
				ovBucket.style.variant = change.changeTarget.planVariant
				layout.overrides = withBucket(layout.overrides, ovBucket)
			}
			return
		}
		baseBucket := layout.baseline.at(loc)
		baseBucket.style.variant = change.changeTarget.planVariant
		layout.baseline = withBucket(layout.baseline, baseBucket)
		clearExactVariantOverride(layout, loc)
		if resolveRegion(*layout, recommendation, relRegion, hostLabel).style.variant != change.changeTarget.planVariant {
			ovBucket := layout.overrides.at(loc)
			ovBucket.style.variant = change.changeTarget.planVariant
			layout.overrides = withBucket(layout.overrides, ovBucket)
		}

	case "indent":
		var targetIndent Indent
		change.changeTarget.planIndent.Match(func(ind Indent) { targetIndent = ind }, func() {})
		baseBucket := layout.baseline.at(loc)
		baseBucket.style.indent = targetIndent
		layout.baseline = withBucket(layout.baseline, baseBucket)
		clearExactIndentOverride(layout, loc)
		if choice, offered := recommendation.choices.indents[loc]; offered {
			if choice.defaults.overlay(resolveRegion(*layout, recommendation, relRegion, hostLabel).style.indent) != targetIndent {
				ovBucket := layout.overrides.at(loc)
				ovBucket.style.indent = targetIndent
				layout.overrides = withBucket(layout.overrides, ovBucket)
			}
		}
	}
}

func reconcileEntryOverrideLeaf(layout *Layout, recommendation Recommendation, loc Location, id Key, leaf Leaf, target EntryPresentation, forceWrite bool) {
	// Clear exact-scope override leaf first (preserving unknown members and other leaves) without adding an empty bucket.
	ovBucket := layout.overrides.at(loc)
	ovEntry := ovBucket.entry(id)
	if leaf.copyPresentation(ovEntry.presentation, EntryPresentation{}) != (EntryPresentation{}) {
		ovEntry.presentation = leaf.copyPresentation(EntryPresentation{}, ovEntry.presentation)
		choices := recommendation.choicesFor(Target{location: loc, key: opt.Some(id)})
		if !choices.target.key.IsNone() && ovEntry.binding.IsNone() && ovEntry.presentation == (EntryPresentation{}) {
			ovBucket.entries = slices.DeleteFunc(slices.Clone(ovBucket.entries), func(old Entry) bool { return old.key == id })
		} else {
			ovBucket = withEntry(ovBucket, ovEntry)
		}
		layout.overrides = withBucket(layout.overrides, ovBucket)
	}

	// Check whether surviving layers (baseline + ancestor overrides) already achieve the target value (#41420/#41474).
	effPres := layout.effective(loc).entry(id).presentation
	if !forceWrite && leaf.copyPresentation(effPres, EntryPresentation{}) == target {
		return
	}
	ovBucket = layout.overrides.at(loc)
	ovEntry = ovBucket.entry(id)
	ovEntry.presentation = ovEntry.presentation.overlay(target)
	layout.overrides = withBucket(layout.overrides, withEntry(ovBucket, ovEntry))
}

func clearExactLimitOverride(layout *Layout, loc Location) {
	ovBucket := layout.overrides.at(loc)
	if ovBucket.style.limit.IsNone() {
		return
	}
	ovBucket.style.limit = opt.None[Limit]()
	layout.overrides = withBucket(layout.overrides, ovBucket)
}

func clearExactVariantOverride(layout *Layout, loc Location) {
	ovBucket := layout.overrides.at(loc)
	if ovBucket.style.variant.IsNone() {
		return
	}
	ovBucket.style.variant = opt.None[Label]()
	layout.overrides = withBucket(layout.overrides, ovBucket)
}

func clearExactIndentOverride(layout *Layout, loc Location) {
	ovBucket := layout.overrides.at(loc)
	if ovBucket.style.indent == (Indent{}) {
		return
	}
	ovBucket.style.indent = Indent{}
	layout.overrides = withBucket(layout.overrides, ovBucket)
}

func applyOrderChange(layout *Layout, recommendation Recommendation, released ReleasedCatalog, host Host, change PlanChange) {
	loc := Location{scope: change.changeWriteScope, key: change.changeRegion}
	hostLabel := ParseLabel(host.host)
	relRegion := defaultReleasedRegion(released, loc)

	participantSet := make(map[Key]bool)
	for _, group := range change.changeOrderGroups {
		for _, id := range group.participants {
			participantSet[id] = true
		}
	}

	// 1. Update baseline[scope].order by permuting only each changing group across its occupied positions.
	baseCombined := combine(loc, layout.baseline.layers(loc))
	baseIDs := entryOrder(baseCombined)
	desiredBase := slices.Clone(baseIDs)
	for _, group := range change.changeOrderGroups {
		permuteGroupInPlace(desiredBase, group.participants, group.desired)
	}
	baseBucket := layout.baseline.at(loc)
	baseBucket.order = mergeBucketOrder(baseBucket.order, participantSet, desiredBase)
	layout.baseline = withBucket(layout.baseline, baseBucket)

	// 2. Remove participating IDs from exact-scope override order, preserving any non-participant overrides.
	ovBucket := layout.overrides.at(loc)
	if len(ovBucket.order) > 0 {
		ovBucket.order = slices.DeleteFunc(slices.Clone(ovBucket.order), func(id Key) bool {
			return participantSet[id]
		})
		layout.overrides = withBucket(layout.overrides, ovBucket)
	}

	// 3. Check whether resolved order after clearing exact-scope participants already matches every changing group.
	resolvedAfter := resolvedEntryOrder(resolveRegion(*layout, recommendation, relRegion, hostLabel))
	if groupsMatchOrder(resolvedAfter, change.changeOrderGroups) {
		return
	}

	// 4. An ancestor override still conflicts: write a scope-local override permuting only changing groups (#41420/6.4).
	desiredFinal := slices.Clone(resolvedAfter)
	for _, group := range change.changeOrderGroups {
		permuteGroupInPlace(desiredFinal, group.participants, group.desired)
	}
	ovBucket = layout.overrides.at(loc)
	ovBucket.order = mergeBucketOrder(ovBucket.order, participantSet, desiredFinal)
	layout.overrides = withBucket(layout.overrides, ovBucket)
}

func resolvedEntryOrder(bucket ResolvedBucket) []Key {
	ids := make([]Key, 0, len(bucket.entries))
	for _, entry := range bucket.entries {
		ids = append(ids, entry.key)
	}
	return ids
}

func mergeBucketOrder(existing []Key, participants map[Key]bool, desiredCombined []Key) []Key {
	include := make(map[Key]bool, len(existing)+len(participants))
	for _, id := range existing {
		include[id] = true
	}
	for _, id := range desiredCombined {
		if participants[id] {
			include[id] = true
		}
	}
	result := make([]Key, 0, len(include))
	for _, id := range desiredCombined {
		if include[id] {
			result = append(result, id)
		}
	}
	return result
}

func groupsMatchOrder(order []Key, groups []orderGroupPlan) bool {
	for _, group := range groups {
		inGroup := make(map[Key]bool, len(group.participants))
		for _, id := range group.participants {
			inGroup[id] = true
		}
		actual := make([]Key, 0, len(group.participants))
		for _, id := range order {
			if inGroup[id] {
				actual = append(actual, id)
			}
		}
		if !slices.Equal(actual, group.desired) {
			return false
		}
	}
	return true
}

func recommendationRegions(baseline Sheet, layers []Scope) []Key {
	seen := make(map[Key]bool)
	var regions []Key
	for _, bucket := range baseline.sheet {
		if seen[bucket.location.key] || !slices.Contains(layers, bucket.location.scope) {
			continue
		}
		seen[bucket.location.key] = true
		regions = append(regions, bucket.location.key)
	}
	return regions
}

func ancestorOverrideBuckets(overrides Sheet, loc Location) []Bucket {
	layers := loc.scope.layers()
	if len(layers) <= 1 {
		return nil
	}
	buckets := make([]Bucket, 0, len(layers)-1)
	for _, scope := range layers[:len(layers)-1] {
		buckets = append(buckets, overrides.at(Location{scope: scope, key: loc.key}))
	}
	return buckets
}

func hasDormantOverride(ancOverrides []Bucket, exactOverride Bucket, id Key, unified bool, choices EntryChoices, visLocked bool) bool {
	all := make([]Bucket, 0, len(ancOverrides)+1)
	all = append(all, ancOverrides...)
	all = append(all, exactOverride)
	for _, bucket := range all {
		entry := bucket.entry(id)
		if !visLocked && !entry.presentation.visibility.IsNone() && visibilityOf(entry.presentation.visibility).editable() {
			return true
		}
		if unified && !entry.presentation.slot.IsNone() && len(choices.slots) > 0 {
			return true
		}
		if unified && !entry.presentation.variant.IsNone() && len(choices.variants) > 0 {
			return true
		}
	}
	return false
}

func effectiveEntryVisibility(stored opt.Option[Visibility], layout Layout, catalog PlanCatalog, input PlanInput, region, id Key) opt.Option[Visibility] {
	if !layout.timeline.adoption.IsAdopted() && !input.planLegacyFold.IsNone() && catalog.isLegacyFoldEntry(region, id) {
		var mapped Visibility
		input.planLegacyFold.Match(func(pos TimelinePosition) {
			if pos.state() == timelinePositionInside {
				mapped = ParseVisibility("hidden")
			} else if pos.state() == timelinePositionOutside {
				mapped = ParseVisibility("pinned")
			}
		}, func() {})
		if mapped != (Visibility{}) {
			return opt.Some(mapped)
		}
	}
	return stored
}

func hasEntryVisibilityOverride(exact Bucket, ancestors []Bucket, id Key) bool {
	check := func(b Bucket) bool {
		v := b.entry(id).presentation.visibility
		return !v.IsNone() && visibilityOf(v).editable()
	}
	return check(exact) || slices.ContainsFunc(ancestors, check)
}

func hasEntrySlotOverride(exact Bucket, ancestors []Bucket, id Key) bool {
	check := func(b Bucket) bool { return !b.entry(id).presentation.slot.IsNone() }
	return check(exact) || slices.ContainsFunc(ancestors, check)
}

func hasEntryVariantOverride(exact Bucket, ancestors []Bucket, id Key) bool {
	check := func(b Bucket) bool { return !b.entry(id).presentation.variant.IsNone() }
	return check(exact) || slices.ContainsFunc(ancestors, check)
}

func hasOrderOverrideForAny(exact Bucket, ancestors []Bucket, ids map[Key]bool) bool {
	check := func(b Bucket) bool {
		return slices.ContainsFunc(b.order, func(id Key) bool { return ids[id] })
	}
	return check(exact) || slices.ContainsFunc(ancestors, check)
}

func hasLimitOverride(exact Bucket, ancestors []Bucket) bool {
	check := func(b Bucket) bool { return !b.style.limit.IsNone() }
	return check(exact) || slices.ContainsFunc(ancestors, check)
}

func hasVariantOverride(exact Bucket, ancestors []Bucket) bool {
	check := func(b Bucket) bool { return !b.style.variant.IsNone() }
	return check(exact) || slices.ContainsFunc(ancestors, check)
}

func hasIndentOverride(exact Bucket, ancestors []Bucket) bool {
	check := func(b Bucket) bool { return b.style.indent != (Indent{}) }
	return check(exact) || slices.ContainsFunc(ancestors, check)
}

func entryPlanKey(region, id Key, leaf string) PlanKey {
	return PlanKey{planKey: region.key + ":" + id.key + ":" + leaf}
}

func regionPlanKey(region Key, leaf string) PlanKey {
	return PlanKey{planKey: region.key + "::" + leaf}
}

func keyOf(value opt.Option[Key]) Key {
	var k Key
	value.Match(func(v Key) { k = v }, func() {
		defect.Raise("uiplacements.PlanChange", "missing entry Key")
	})
	return k
}

func sheetsEqual(a, b Sheet) bool {
	if len(a.sheet) != len(b.sheet) {
		return false
	}
	for i := range a.sheet {
		if !bucketsEqual(a.sheet[i], b.sheet[i]) {
			return false
		}
	}
	return true
}

func bucketsEqual(a, b Bucket) bool {
	if a.location != b.location || a.style != b.style || !slices.Equal(a.order, b.order) || len(a.entries) != len(b.entries) {
		return false
	}
	for i := range a.entries {
		if !entriesEqual(a.entries[i], b.entries[i]) {
			return false
		}
	}
	return true
}

func entriesEqual(a, b Entry) bool {
	if a.key != b.key || a.presentation != b.presentation || a.binding.IsNone() != b.binding.IsNone() {
		return false
	}
	if a.binding.IsNone() {
		return true
	}
	ba, bb := bindingOf(a.binding), bindingOf(b.binding)
	return ba.group == bb.group && slices.Equal(ba.hosts, bb.hosts)
}

func computePlanDigest(layout Layout, recommendation Recommendation, input PlanInput, changes []PlanChange, timelineChanges []TimelinePlanChange) PlanDigest {
	var buf bytes.Buffer
	writeField(&buf, "ui_placements_plan_v1")
	writeField(&buf, layout.owner.kind.kind)
	writeField(&buf, layout.owner.hub.hub)
	writeField(&buf, layout.owner.manager.manager)
	writeField(&buf, layout.revision.revision)
	writeField(&buf, recommendation.digest.digest)
	writeField(&buf, input.planScope.scope)
	writeField(&buf, input.planSource.planSourceKind.planSourceKind)
	writeField(&buf, labelOf(input.planSource.presetLabel).label)
	writeField(&buf, strconv.Itoa(int(input.planView.planView)))
	writeOptTimelinePosition(&buf, input.planLegacyFold)
	if layout.timeline.adoption.IsAdopted() {
		writeField(&buf, "timeline_adopted:1")
	} else {
		writeField(&buf, "timeline_adopted:0")
	}
	writeField(&buf, strconv.Itoa(len(input.planTransientDefaults)))
	for _, item := range input.planTransientDefaults {
		writeField(&buf, item.transientTarget.location.scope.scope)
		writeField(&buf, item.transientTarget.location.key.key)
		writeField(&buf, item.transientTarget.entryID().key)
		writeField(&buf, item.transientVisibility.visibility)
	}
	writeField(&buf, strconv.Itoa(len(changes)))
	for _, change := range changes {
		writeField(&buf, change.changeKey.planKey)
		writeField(&buf, change.changeRegion.key)
		writeOptKey(&buf, change.changeEntry)
		writeField(&buf, change.changeLeaf.leaf)
		writeField(&buf, change.changeWriteScope.scope)
		writeField(&buf, change.changeState.planState)
		writePlanValue(&buf, change.changeCurrent)
		writePlanValue(&buf, change.changeTarget)
	}
	writeField(&buf, strconv.Itoa(len(timelineChanges)))
	for _, change := range timelineChanges {
		writeField(&buf, change.timelineChangeKey.planKey)
		writeField(&buf, change.timelineChangeClass.timelineClass)
		writeField(&buf, change.timelineChangeWriteScope.scope)
		writeField(&buf, change.timelineChangeState.planState)
		writeOptTimelinePosition(&buf, change.timelineChangeCurrent)
		writeField(&buf, change.timelineChangeTarget.timelinePosition)
	}
	return PlanDigest{planDigest: sha256Hex(buf.Bytes())}
}

func writeField(buf *bytes.Buffer, s string) {
	buf.WriteString(strconv.Itoa(len(s)))
	buf.WriteByte(':')
	buf.WriteString(s)
	buf.WriteByte('|')
}

func writeOptKey(buf *bytes.Buffer, value opt.Option[Key]) {
	value.Match(func(k Key) { writeField(buf, "1:"+k.key) }, func() { writeField(buf, "0") })
}

func writeOptTimelinePosition(buf *bytes.Buffer, value opt.Option[TimelinePosition]) {
	value.Match(func(p TimelinePosition) { writeField(buf, "1:"+p.timelinePosition) }, func() { writeField(buf, "0") })
}

func writePlanValue(buf *bytes.Buffer, val PlanValue) {
	val.planVisibility.Match(func(v Visibility) { writeField(buf, "v:"+v.visibility) }, func() { writeField(buf, "v:") })
	val.planSlot.Match(func(s Slot) { writeField(buf, "s:"+s.slot) }, func() { writeField(buf, "s:") })
	val.planEntryVariant.Match(func(ev EntryVariant) { writeField(buf, "ev:"+ev.entryVariant) }, func() { writeField(buf, "ev:") })
	writeField(buf, "o:"+strconv.Itoa(len(val.planOrder)))
	for _, id := range val.planOrder {
		writeField(buf, id.key)
	}
	val.planLimit.Match(func(l Limit) { writeField(buf, "l:"+strconv.Itoa(l.limit)) }, func() { writeField(buf, "l:") })
	val.planVariant.Match(func(v Label) { writeField(buf, "rv:"+v.label) }, func() { writeField(buf, "rv:") })
	val.planIndent.Match(func(ind Indent) {
		var h, r string
		ind.heading.Match(func(u HeadingUnits) { h = strconv.Itoa(u.headingUnits) }, func() {})
		ind.row.Match(func(u RowUnits) { r = strconv.Itoa(u.rowUnits) }, func() {})
		writeField(buf, "in:"+h+"/"+r+"/"+ind.anchor.indentAnchor)
	}, func() { writeField(buf, "in:") })
}

// sha256Hex computes the FIPS 180-4 SHA-256 hex digest using only math/bits so the pure core needs no crypto import.
func sha256Hex(data []byte) string {
	k := [64]uint32{
		0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
		0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
		0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
		0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
		0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
		0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
		0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
		0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
	}
	h := [8]uint32{
		0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
		0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
	}

	bitLen := uint64(len(data)) * 8
	rem := (len(data) + 1) % 64
	padZeros := 56 - rem
	if padZeros < 0 {
		padZeros += 64
	}
	msg := make([]byte, 0, len(data)+1+padZeros+8)
	msg = append(msg, data...)
	msg = append(msg, 0x80)
	msg = append(msg, make([]byte, padZeros)...)
	for shift := 56; shift >= 0; shift -= 8 {
		msg = append(msg, byte(bitLen>>uint(shift)))
	}

	var w [64]uint32
	for off := 0; off < len(msg); off += 64 {
		for i := 0; i < 16; i++ {
			j := off + i*4
			w[i] = uint32(msg[j])<<24 | uint32(msg[j+1])<<16 | uint32(msg[j+2])<<8 | uint32(msg[j+3])
		}
		for i := 16; i < 64; i++ {
			s0 := bits.RotateLeft32(w[i-15], -7) ^ bits.RotateLeft32(w[i-15], -18) ^ (w[i-15] >> 3)
			s1 := bits.RotateLeft32(w[i-2], -17) ^ bits.RotateLeft32(w[i-2], -19) ^ (w[i-2] >> 10)
			w[i] = w[i-16] + s0 + w[i-7] + s1
		}
		a, b, c, d, e, f, g, hh := h[0], h[1], h[2], h[3], h[4], h[5], h[6], h[7]
		for i := 0; i < 64; i++ {
			S1 := bits.RotateLeft32(e, -6) ^ bits.RotateLeft32(e, -11) ^ bits.RotateLeft32(e, -25)
			ch := (e & f) ^ (^e & g)
			temp1 := hh + S1 + ch + k[i] + w[i]
			S0 := bits.RotateLeft32(a, -2) ^ bits.RotateLeft32(a, -13) ^ bits.RotateLeft32(a, -22)
			maj := (a & b) ^ (a & c) ^ (b & c)
			temp2 := S0 + maj
			hh = g
			g = f
			f = e
			e = d + temp1
			d = c
			c = b
			b = a
			a = temp1 + temp2
		}
		h[0] += a
		h[1] += b
		h[2] += c
		h[3] += d
		h[4] += e
		h[5] += f
		h[6] += g
		h[7] += hh
	}

	const hexDigits = "0123456789abcdef"
	var out [64]byte
	for i, word := range h {
		for nib := 0; nib < 8; nib++ {
			out[i*8+nib] = hexDigits[(word>>uint(28-nib*4))&0xf]
		}
	}
	return string(out[:])
}
