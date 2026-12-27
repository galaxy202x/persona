package uiplacements

import (
	"slices"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// TimelineClass identifies one configurable timeline class. The zero TimelineClass is no class. A non-empty class
// unknown to this build keeps its raw spelling for stored-data round trips, but is not a legal write target.
type TimelineClass struct{ timelineClass string }

type timelineClassState uint8

const (
	timelineClassUnknown timelineClassState = iota
	timelineClassSupervision
	timelineClassConversationRelay
	timelineClassPatrolFollowup
	timelineClassScheduledTask
	timelineClassSettledDispatch
	timelineClassSettledApproval
	timelineClassInboxAutoForward
	timelineClassExtensionInfo
	timelineClassTaskDoneNotice
	timelineClassAutoRollover
	timelineClassTodayBriefing
	timelineClassActiveTaskCard
	timelineClassAnsweredReceipt
	timelineClassDraftSuggestion
	timelineClassDynamicViewReport
	timelineClassCompactionRecap
	timelineClassModeChange
	timelineClassDeviceHandoff
)

func (c TimelineClass) state() timelineClassState {
	switch c.timelineClass {
	case "supervision":
		return timelineClassSupervision
	case "conversation_relay":
		return timelineClassConversationRelay
	case "patrol_followup":
		return timelineClassPatrolFollowup
	case "scheduled_task":
		return timelineClassScheduledTask
	case "settled_dispatch":
		return timelineClassSettledDispatch
	case "settled_approval":
		return timelineClassSettledApproval
	case "inbox_auto_forward":
		return timelineClassInboxAutoForward
	case "extension_info":
		return timelineClassExtensionInfo
	case "task_done_notice":
		return timelineClassTaskDoneNotice
	case "auto_rollover":
		return timelineClassAutoRollover
	case "today_briefing":
		return timelineClassTodayBriefing
	case "active_task_card":
		return timelineClassActiveTaskCard
	case "answered_receipt":
		return timelineClassAnsweredReceipt
	case "draft_suggestion":
		return timelineClassDraftSuggestion
	case "dynamic_view_report":
		return timelineClassDynamicViewReport
	case "compaction_recap":
		return timelineClassCompactionRecap
	case "mode_change":
		return timelineClassModeChange
	case "device_handoff":
		return timelineClassDeviceHandoff
	default:
		return timelineClassUnknown
	}
}

func (c TimelineClass) known() bool { return c.state() != timelineClassUnknown }

// Wire returns the class spelling for the adapter, including an unknown stored value.
func (c TimelineClass) Wire() string { return c.timelineClass }

// timelineClassList returns the closed configurable vocabulary shared with the wire contract. protected and unknown
// are deliberately absent: those entries are hard-locked or fail-closed and can never be placed by this resource.
func timelineClassList() []string {
	return []string{
		"supervision", "conversation_relay", "patrol_followup", "scheduled_task", "settled_dispatch",
		"settled_approval", "inbox_auto_forward", "extension_info", "task_done_notice", "auto_rollover",
		"today_briefing", "active_task_card", "answered_receipt", "draft_suggestion", "dynamic_view_report",
		"compaction_recap", "mode_change", "device_handoff",
	}
}

// ParseTimelineClass validates a class that a write may address. Unknown, protected and unregistered classes fail.
func ParseTimelineClass(raw string) (out outcome.Of[TimelineClass, Fail]) {
	value := TimelineClass{timelineClass: raw}
	if !value.known() {
		return out.Err(bad("timelineClass"))
	}
	return out.Ok(value)
}

// ParseStoredTimelineClass reads a stored or recommended class. A non-empty value introduced by a newer peer restores as
// the explicit unknown state with its raw spelling intact; only an empty class is invalid.
func ParseStoredTimelineClass(raw string) (out outcome.Of[TimelineClass, Fail]) {
	if raw == "" {
		return out.Err(bad("timelineClass"))
	}
	return out.Ok(TimelineClass{timelineClass: raw})
}

// TimelineClassCatalog is the closed configurable class collection. The zero TimelineClassCatalog is empty; use
// NewTimelineClassCatalog for the complete contract set.
type TimelineClassCatalog struct{ timelineClassCatalog []TimelineClass }

// NewTimelineClassCatalog returns the configurable classes in contract order.
func NewTimelineClassCatalog() TimelineClassCatalog {
	ids := timelineClassList()
	classes := make([]TimelineClass, 0, len(ids))
	for _, id := range ids {
		classes = append(classes, TimelineClass{timelineClass: id})
	}
	return TimelineClassCatalog{timelineClassCatalog: classes}
}

// TimelineClassVisitor receives one configurable class.
type TimelineClassVisitor interface{ VisitTimelineClass(TimelineClass) }

// Accept visits every configurable class in contract order.
func (c TimelineClassCatalog) Accept(v TimelineClassVisitor) {
	for _, class := range c.timelineClassCatalog {
		v.VisitTimelineClass(class)
	}
}

// TimelinePosition is an inside/outside placement. The zero TimelinePosition is unset; a non-empty unknown stored
// value keeps its spelling for round trips but cannot be written by a new operation.
type TimelinePosition struct{ timelinePosition string }

type timelinePositionState uint8

const (
	timelinePositionUnknown timelinePositionState = iota
	timelinePositionInside
	timelinePositionOutside
)

func (p TimelinePosition) state() timelinePositionState {
	switch p.timelinePosition {
	case "inside":
		return timelinePositionInside
	case "outside":
		return timelinePositionOutside
	default:
		return timelinePositionUnknown
	}
}

func (p TimelinePosition) known() bool { return p.state() != timelinePositionUnknown }

// Wire returns the position spelling for the adapter, including an unknown stored value.
func (p TimelinePosition) Wire() string { return p.timelinePosition }

// ParseTimelinePosition validates a timeline position supplied by a write.
func ParseTimelinePosition(raw string) (out outcome.Of[TimelinePosition, Fail]) {
	value := TimelinePosition{timelinePosition: raw}
	if !value.known() {
		return out.Err(bad("timelinePosition"))
	}
	return out.Ok(value)
}

// ParseStoredTimelinePosition reads a stored or recommended position, preserving a non-empty unknown value verbatim.
func ParseStoredTimelinePosition(raw string) (out outcome.Of[TimelinePosition, Fail]) {
	if raw == "" {
		return out.Err(bad("timelinePosition"))
	}
	return out.Ok(TimelinePosition{timelinePosition: raw})
}

// TimelineDisclosure is an initial scene disclosure state. The zero TimelineDisclosure is unset; a non-empty unknown
// stored value keeps its spelling but cannot be written by a new operation.
type TimelineDisclosure struct{ timelineDisclosure string }

type timelineDisclosureState uint8

const (
	timelineDisclosureUnknown timelineDisclosureState = iota
	timelineDisclosureCollapsed
	timelineDisclosureExpanded
)

func (d TimelineDisclosure) state() timelineDisclosureState {
	switch d.timelineDisclosure {
	case "collapsed":
		return timelineDisclosureCollapsed
	case "expanded":
		return timelineDisclosureExpanded
	default:
		return timelineDisclosureUnknown
	}
}

func (d TimelineDisclosure) known() bool { return d.state() != timelineDisclosureUnknown }

// Wire returns the disclosure spelling for the adapter, including an unknown stored value.
func (d TimelineDisclosure) Wire() string { return d.timelineDisclosure }

// ParseTimelineDisclosure validates an initial disclosure scene leaf.
func ParseTimelineDisclosure(raw string) (out outcome.Of[TimelineDisclosure, Fail]) {
	value := TimelineDisclosure{timelineDisclosure: raw}
	if !value.known() {
		return out.Err(bad("timelineDisclosure"))
	}
	return out.Ok(value)
}

// ParseStoredTimelineDisclosure reads a stored or recommended disclosure, preserving a non-empty unknown value verbatim.
func ParseStoredTimelineDisclosure(raw string) (out outcome.Of[TimelineDisclosure, Fail]) {
	if raw == "" {
		return out.Err(bad("timelineDisclosure"))
	}
	return out.Ok(TimelineDisclosure{timelineDisclosure: raw})
}

// TimelineGrouping is a scene grouping mode. The zero TimelineGrouping is unset; a non-empty unknown stored value
// keeps its spelling but cannot be written by a new operation.
type TimelineGrouping struct{ timelineGrouping string }

type timelineGroupingState uint8

const (
	timelineGroupingUnknown timelineGroupingState = iota
	timelineGroupingAdjacent
	timelineGroupingSameClass
	timelineGroupingSingle
)

func (g TimelineGrouping) state() timelineGroupingState {
	switch g.timelineGrouping {
	case "adjacent":
		return timelineGroupingAdjacent
	case "same_class":
		return timelineGroupingSameClass
	case "single":
		return timelineGroupingSingle
	default:
		return timelineGroupingUnknown
	}
}

func (g TimelineGrouping) known() bool { return g.state() != timelineGroupingUnknown }

// Wire returns the grouping spelling for the adapter, including an unknown stored value.
func (g TimelineGrouping) Wire() string { return g.timelineGrouping }

// ParseTimelineGrouping validates a grouping scene leaf.
func ParseTimelineGrouping(raw string) (out outcome.Of[TimelineGrouping, Fail]) {
	value := TimelineGrouping{timelineGrouping: raw}
	if !value.known() {
		return out.Err(bad("timelineGrouping"))
	}
	return out.Ok(value)
}

// ParseStoredTimelineGrouping reads a stored or recommended grouping, preserving a non-empty unknown value verbatim.
func ParseStoredTimelineGrouping(raw string) (out outcome.Of[TimelineGrouping, Fail]) {
	if raw == "" {
		return out.Err(bad("timelineGrouping"))
	}
	return out.Ok(TimelineGrouping{timelineGrouping: raw})
}

// TimelineStyle is a scene presentation style. The zero TimelineStyle is unset; a non-empty unknown stored value
// keeps its spelling but cannot be written by a new operation.
type TimelineStyle struct{ timelineStyle string }

type timelineStyleState uint8

const (
	timelineStyleUnknown timelineStyleState = iota
	timelineStyleCompact
	timelineStyleCard
)

func (s TimelineStyle) state() timelineStyleState {
	switch s.timelineStyle {
	case "compact":
		return timelineStyleCompact
	case "card":
		return timelineStyleCard
	default:
		return timelineStyleUnknown
	}
}

func (s TimelineStyle) known() bool { return s.state() != timelineStyleUnknown }

// Wire returns the style spelling for the adapter, including an unknown stored value.
func (s TimelineStyle) Wire() string { return s.timelineStyle }

// ParseTimelineStyle validates a style scene leaf.
func ParseTimelineStyle(raw string) (out outcome.Of[TimelineStyle, Fail]) {
	value := TimelineStyle{timelineStyle: raw}
	if !value.known() {
		return out.Err(bad("timelineStyle"))
	}
	return out.Ok(value)
}

// ParseStoredTimelineStyle reads a stored or recommended style, preserving a non-empty unknown value verbatim.
func ParseStoredTimelineStyle(raw string) (out outcome.Of[TimelineStyle, Fail]) {
	if raw == "" {
		return out.Err(bad("timelineStyle"))
	}
	return out.Ok(TimelineStyle{timelineStyle: raw})
}

// TimelineLeaf names one removable timeline override leaf. The zero TimelineLeaf is no leaf.
type TimelineLeaf struct{ timelineLeaf string }

type timelineLeafState uint8

const (
	timelineLeafUnknown timelineLeafState = iota
	timelineLeafPosition
	timelineLeafInitialDisclosure
	timelineLeafGrouping
	timelineLeafStyle
)

func (l TimelineLeaf) state() timelineLeafState {
	switch l.timelineLeaf {
	case "position":
		return timelineLeafPosition
	case "initial_disclosure":
		return timelineLeafInitialDisclosure
	case "grouping":
		return timelineLeafGrouping
	case "style":
		return timelineLeafStyle
	default:
		return timelineLeafUnknown
	}
}

// Wire returns the leaf spelling for the adapter.
func (l TimelineLeaf) Wire() string { return l.timelineLeaf }

// ParseTimelineLeaf validates a leaf named by a clear operation. Unknown values and the empty string fail.
func ParseTimelineLeaf(raw string) (out outcome.Of[TimelineLeaf, Fail]) {
	value := TimelineLeaf{timelineLeaf: raw}
	if value.state() == timelineLeafUnknown {
		return out.Err(bad("timelineLeaf"))
	}
	return out.Ok(value)
}

// TimelineAdoption records whether the one-time legacy fold seed has happened. The zero TimelineAdoption is unadopted.
type TimelineAdoption struct{ timelineAdoption string }

// ParseTimelineAdoption restores the adoption marker from its stored spelling.
func ParseTimelineAdoption(raw string) TimelineAdoption {
	return TimelineAdoption{timelineAdoption: raw}
}

// IsAdopted reports whether the baseline has completed its first adoption.
func (a TimelineAdoption) IsAdopted() bool { return a.timelineAdoption == "adopted" }

// TimelineScene holds the independently inherited scene leaves. The zero TimelineScene is the all-inherited scene.
type TimelineScene struct {
	disclosure opt.Option[TimelineDisclosure]
	grouping   opt.Option[TimelineGrouping]
	style      opt.Option[TimelineStyle]
}

// NewTimelineScene sets only the supplied scene leaves.
func NewTimelineScene(disclosure opt.Option[TimelineDisclosure], grouping opt.Option[TimelineGrouping], style opt.Option[TimelineStyle]) TimelineScene {
	return TimelineScene{disclosure: disclosure, grouping: grouping, style: style}
}

func (s TimelineScene) overlay(next TimelineScene) TimelineScene {
	if !next.disclosure.IsNone() {
		s.disclosure = next.disclosure
	}
	if !next.grouping.IsNone() {
		s.grouping = next.grouping
	}
	if !next.style.IsNone() {
		s.style = next.style
	}
	return s
}

// TimelineEntry is one class's position in a scope layer. The zero TimelineEntry is invalid to construct directly because it has no class.
type TimelineEntry struct {
	class    TimelineClass
	position opt.Option[TimelinePosition]
}

// NewTimelineEntry records a class and its optional position leaf.
func NewTimelineEntry(class TimelineClass, position opt.Option[TimelinePosition]) TimelineEntry {
	if class == (TimelineClass{}) {
		defect.Raise("uiplacements.TimelineEntry", "the zero class")
	}
	return TimelineEntry{class: class, position: position}
}

// TimelineBucket is one scope layer. Entries address class positions; the scene leaves apply to the whole timeline. The zero TimelineBucket is invalid to construct directly because it has no scope.
type TimelineBucket struct {
	scope   Scope
	entries []TimelineEntry
	scene   TimelineScene
}

// NewTimelineBucket builds one scope layer.
func NewTimelineBucket(scope Scope, entries []TimelineEntry, scene TimelineScene) TimelineBucket {
	if scope == (Scope{}) {
		defect.Raise("uiplacements.TimelineBucket", "the zero scope")
	}
	return TimelineBucket{scope: scope, entries: slices.Clone(entries), scene: scene}
}

func (b TimelineBucket) entry(class TimelineClass) TimelineEntry {
	for _, entry := range b.entries {
		if entry.class == class {
			return entry
		}
	}
	return TimelineEntry{class: class}
}

func withTimelineEntry(bucket TimelineEntry, entries []TimelineEntry) []TimelineEntry {
	next := slices.Clone(entries)
	for i, old := range next {
		if old.class == bucket.class {
			next[i] = bucket
			return next
		}
	}
	return append(next, bucket)
}

// Timeline is the accepted baseline and explicit override sheets. The zero Timeline is an unadopted empty section.
type Timeline struct {
	adoption  TimelineAdoption
	baseline  []TimelineBucket
	overrides []TimelineBucket
}

// RestoreTimeline validates sheet uniqueness before accepting a stored or recommended timeline section.
func RestoreTimeline(adoption TimelineAdoption, baseline, overrides []TimelineBucket) (out outcome.Of[Timeline, Fail]) {
	if !timelineSheetsUnique(baseline) || !timelineSheetsUnique(overrides) {
		return out.Err(bad("timelineScope"))
	}
	return out.Ok(Timeline{adoption: adoption, baseline: slices.Clone(baseline), overrides: slices.Clone(overrides)})
}

func timelineSheetsUnique(buckets []TimelineBucket) bool {
	seen := make(map[Scope]bool, len(buckets))
	for _, bucket := range buckets {
		if bucket.scope == (Scope{}) || seen[bucket.scope] {
			return false
		}
		seen[bucket.scope] = true
	}
	return true
}

func (t Timeline) at(sheet []TimelineBucket, scope Scope) TimelineBucket {
	for _, bucket := range sheet {
		if bucket.scope == scope {
			return bucket
		}
	}
	return TimelineBucket{scope: scope}
}

func (t Timeline) withBucket(sheet []TimelineBucket, bucket TimelineBucket) []TimelineBucket {
	next := slices.Clone(sheet)
	for i, old := range next {
		if old.scope == bucket.scope {
			next[i] = bucket
			return next
		}
	}
	return append(next, bucket)
}

// TimelineRecommendation supplies the previewed baseline and catalog position defaults. The zero TimelineRecommendation is unset and only valid when timeline negotiation is absent.
type TimelineRecommendation struct {
	baseline []TimelineBucket
	defaults []TimelineEntry
}

// NewTimelineRecommendation binds a recommendation baseline and catalog defaults.
func NewTimelineRecommendation(baseline []TimelineBucket, defaults []TimelineEntry) TimelineRecommendation {
	return TimelineRecommendation{baseline: slices.Clone(baseline), defaults: slices.Clone(defaults)}
}

// WithTimeline attaches an adopted timeline section to a canonical layout.
func (l Layout) WithTimeline(timeline Timeline) Layout {
	l.timeline = timeline
	return l
}

// WithTimelineFrom carries source's decoded timeline onto a layout whose legacy sheets were rebuilt for composer
// move seeding. The source is the only place the decoded section comes from; an unnegotiated source keeps its zero.
func (l Layout) WithTimelineFrom(source Layout) Layout {
	l.timeline = source.timeline
	return l
}

// WithTimeline attaches the negotiated timeline recommendation to a recommendation.
func (r Recommendation) WithTimeline(timeline TimelineRecommendation) Recommendation {
	r.timeline = timeline
	return r
}

// TimelineSeed is the one-time legacy fold conversion applied at the first adoption. The zero TimelineSeed is a no-op seed.
type TimelineSeed struct {
	position TimelinePosition
	classes  []TimelineClass
}

// NewTimelineSeed names the position every listed class receives once, derived from the old fold boolean.
func NewTimelineSeed(position TimelinePosition, classes []TimelineClass) TimelineSeed {
	return TimelineSeed{position: position, classes: slices.Clone(classes)}
}

type setTimelinePosition struct {
	scope    Scope
	class    TimelineClass
	position TimelinePosition
}

type setTimelineScene struct {
	scope Scope
	scene TimelineScene
}

type clearTimelineOverride struct {
	scope Scope
	leaf  TimelineLeaf
	class opt.Option[TimelineClass]
}

type adoptTimelineBaseline struct {
	revision Revision
	digest   Digest
	seed     TimelineSeed
}

// NewSetTimelinePosition changes one registered class's position in one editable scope.
func NewSetTimelinePosition(scope Scope, class TimelineClass, position TimelinePosition) Command {
	return setTimelinePosition{scope: scope, class: class, position: position}
}

// NewSetTimelineScene changes only the supplied scene leaves in one editable scope.
func NewSetTimelineScene(scope Scope, scene TimelineScene) Command {
	return setTimelineScene{scope: scope, scene: scene}
}

// NewClearTimelineOverride removes one position or scene leaf from an override layer.
func NewClearTimelineOverride(scope Scope, leaf TimelineLeaf, class opt.Option[TimelineClass]) Command {
	return clearTimelineOverride{scope: scope, leaf: leaf, class: class}
}

// NewAdoptTimelineBaseline adopts the previewed recommendation and seeds the legacy fold once.
func NewAdoptTimelineBaseline(revision Revision, digest Digest, seed TimelineSeed) Command {
	return adoptTimelineBaseline{revision: revision, digest: digest, seed: seed}
}

func (c setTimelinePosition) edit(layout *Layout, _ Recommendation) Fail {
	if !c.scope.editable() || !c.class.known() || !c.position.known() {
		return bad("timelinePosition")
	}
	bucket := layout.timeline.at(layout.timeline.overrides, c.scope)
	entry := bucket.entry(c.class)
	entry.position = opt.Some(c.position)
	bucket.entries = withTimelineEntry(entry, bucket.entries)
	layout.timeline.overrides = layout.timeline.withBucket(layout.timeline.overrides, bucket)
	return nil
}

func (c setTimelineScene) edit(layout *Layout, _ Recommendation) Fail {
	if !c.scope.editable() {
		return bad("timelineScope")
	}
	if !validScene(c.scene) || c.scene == (TimelineScene{}) {
		return bad("timelineScene")
	}
	bucket := layout.timeline.at(layout.timeline.overrides, c.scope)
	bucket.scene = bucket.scene.overlay(c.scene)
	layout.timeline.overrides = layout.timeline.withBucket(layout.timeline.overrides, bucket)
	return nil
}

func validScene(scene TimelineScene) bool {
	valid := true
	scene.disclosure.Match(func(value TimelineDisclosure) { valid = valid && value.known() }, func() {})
	scene.grouping.Match(func(value TimelineGrouping) { valid = valid && value.known() }, func() {})
	scene.style.Match(func(value TimelineStyle) { valid = valid && value.known() }, func() {})
	return valid
}

func (c clearTimelineOverride) edit(layout *Layout, _ Recommendation) Fail {
	if !c.scope.editable() {
		return bad("timelineScope")
	}
	if c.leaf.state() == timelineLeafPosition {
		var class TimelineClass
		c.class.Match(func(value TimelineClass) { class = value }, func() {})
		if class == (TimelineClass{}) || !class.known() {
			return bad("timelineClass")
		}
		bucket := layout.timeline.at(layout.timeline.overrides, c.scope)
		entry := bucket.entry(class)
		if entry.position.IsNone() {
			return nil
		}
		entry.position = opt.None[TimelinePosition]()
		// Keep the class addressable so nested unknown members survive a clear, like legacy entry clears.
		bucket.entries = withTimelineEntry(entry, bucket.entries)
		layout.timeline.overrides = layout.timeline.withBucket(layout.timeline.overrides, bucket)
		return nil
	}
	if !c.class.IsNone() || !c.leaf.sceneLeaf() {
		return bad("timelineLeaf")
	}
	bucket := layout.timeline.at(layout.timeline.overrides, c.scope)
	switch c.leaf.state() {
	case timelineLeafInitialDisclosure:
		bucket.scene.disclosure = opt.None[TimelineDisclosure]()
	case timelineLeafGrouping:
		bucket.scene.grouping = opt.None[TimelineGrouping]()
	case timelineLeafStyle:
		bucket.scene.style = opt.None[TimelineStyle]()
	}
	layout.timeline.overrides = layout.timeline.withBucket(layout.timeline.overrides, bucket)
	return nil
}

func (l TimelineLeaf) sceneLeaf() bool {
	switch l.state() {
	case timelineLeafInitialDisclosure, timelineLeafGrouping, timelineLeafStyle:
		return true
	}
	return false
}

func (c adoptTimelineBaseline) edit(layout *Layout, recommendation Recommendation) Fail {
	if c.revision != layout.revision {
		return reread("revision_conflict")
	}
	if c.digest != recommendation.digest || recommendation.timeline.baseline == nil {
		return reread("recommendation_conflict")
	}
	baseline := slices.Clone(recommendation.timeline.baseline)
	if !layout.timeline.adoption.IsAdopted() && c.seed.position.known() && len(c.seed.classes) != 0 {
		global := Scope{scope: "global"}
		bucket := timelineBucketFrom(baseline, global)
		for _, class := range c.seed.classes {
			if !class.known() {
				return bad("timelineClass")
			}
			entry := bucket.entry(class)
			entry.position = opt.Some(c.seed.position)
			bucket.entries = withTimelineEntry(entry, bucket.entries)
		}
		baseline = setTimelineBucket(baseline, bucket)
	}
	layout.timeline = Timeline{
		adoption:  ParseTimelineAdoption("adopted"),
		baseline:  baseline,
		overrides: nil,
	}
	return nil
}

func timelineBucketFrom(buckets []TimelineBucket, scope Scope) TimelineBucket {
	for _, bucket := range buckets {
		if bucket.scope == scope {
			return bucket
		}
	}
	return TimelineBucket{scope: scope}
}

func setTimelineBucket(buckets []TimelineBucket, bucket TimelineBucket) []TimelineBucket {
	next := slices.Clone(buckets)
	for i, old := range next {
		if old.scope == bucket.scope {
			next[i] = bucket
			return next
		}
	}
	return append(next, bucket)
}

// TimelinePlacement is one class's effective leaves and the scope that supplied each leaf. The zero TimelinePlacement is an empty placement with no class. A zero source scope means
// the catalog default or that the leaf is unset.
type TimelinePlacement struct {
	class           TimelineClass
	position        TimelinePosition
	positionScope   Scope
	disclosure      TimelineDisclosure
	disclosureScope Scope
	grouping        TimelineGrouping
	groupingScope   Scope
	style           TimelineStyle
	styleScope      Scope
}

// TimelinePlacementVisitor receives one effective class at a time.
type TimelinePlacementVisitor interface {
	VisitTimelinePosition(TimelineClass, TimelinePosition, Scope)
	VisitTimelineDisclosure(TimelineClass, TimelineDisclosure, Scope)
	VisitTimelineGrouping(TimelineClass, TimelineGrouping, Scope)
	VisitTimelineStyle(TimelineClass, TimelineStyle, Scope)
}

// Accept visits all four effective leaves and their source scopes.
func (p TimelinePlacement) Accept(v TimelinePlacementVisitor) {
	v.VisitTimelinePosition(p.class, p.position, p.positionScope)
	v.VisitTimelineDisclosure(p.class, p.disclosure, p.disclosureScope)
	v.VisitTimelineGrouping(p.class, p.grouping, p.groupingScope)
	v.VisitTimelineStyle(p.class, p.style, p.styleScope)
}

// TimelineView is the effective timeline for one requested scope. The zero TimelineView is empty.
type TimelineView struct{ timelineView []TimelinePlacement }

// Accept visits every registered class in contract order.
func (v TimelineView) Accept(visitor TimelinePlacementVisitor) {
	for _, placement := range v.timelineView {
		placement.Accept(visitor)
	}
}

// ProjectTimeline evaluates catalog defaults, recommendation scene defaults, accepted baseline and overrides through
// global, form factor and client scope. Each leaf inherits independently; a narrower explicit leaf replaces only
// that leaf. Unset defaults stay empty rather than acquiring hard-coded scene values.
func ProjectTimeline(timeline Timeline, recommendation TimelineRecommendation, scope Scope) (out outcome.Of[TimelineView, Fail]) {
	scopes := scope.layers()
	if len(scopes) == 0 {
		return out.Err(bad("timelineScope"))
	}
	placements := make([]TimelinePlacement, 0, len(timelineClassList()))
	for _, class := range NewTimelineClassCatalog().timelineClassCatalog {
		placement := TimelinePlacement{class: class}
		for _, entry := range recommendation.defaults {
			if entry.class == class {
				entry.position.Match(func(value TimelinePosition) {
					placement.position = value
				}, func() {})
			}
		}
		// The recommendation previews the scene a first adoption will accept. Its scopes inherit in the same order
		// as the stored sheets, but its entries do not replace the catalog position defaults.
		for _, layerScope := range scopes {
			bucket := timelineBucketFrom(recommendation.baseline, layerScope)
			bucket.scene.disclosure.Match(func(value TimelineDisclosure) {
				placement.disclosure, placement.disclosureScope = value, layerScope
			}, func() {})
			bucket.scene.grouping.Match(func(value TimelineGrouping) {
				placement.grouping, placement.groupingScope = value, layerScope
			}, func() {})
			bucket.scene.style.Match(func(value TimelineStyle) {
				placement.style, placement.styleScope = value, layerScope
			}, func() {})
		}
		for _, sheet := range [][]TimelineBucket{timeline.baseline, timeline.overrides} {
			for _, layerScope := range scopes {
				bucket := timeline.at(sheet, layerScope)
				for _, entry := range bucket.entries {
					if entry.class != class {
						continue
					}
					entry.position.Match(func(value TimelinePosition) {
						placement.position, placement.positionScope = value, layerScope
					}, func() {})
				}
				bucket.scene.disclosure.Match(func(value TimelineDisclosure) {
					placement.disclosure, placement.disclosureScope = value, layerScope
				}, func() {})
				bucket.scene.grouping.Match(func(value TimelineGrouping) {
					placement.grouping, placement.groupingScope = value, layerScope
				}, func() {})
				bucket.scene.style.Match(func(value TimelineStyle) {
					placement.style, placement.styleScope = value, layerScope
				}, func() {})
			}
		}
		placements = append(placements, placement)
	}
	return out.Ok(TimelineView{timelineView: placements})
}

// ProjectLayoutTimeline evaluates the timeline carried by a canonical layout and its recommendation for scope.
func ProjectLayoutTimeline(layout Layout, recommendation Recommendation, scope Scope) (out outcome.Of[TimelineView, Fail]) {
	return ProjectTimeline(layout.timeline, recommendation.timeline, scope)
}

// TimelineVisitor receives the adoption marker and each stored bucket in order.
type TimelineVisitor interface {
	VisitTimelineAdoption(TimelineAdoption)
	VisitTimelineBaseline(TimelineBucket)
	VisitTimelineOverride(TimelineBucket)
}

// Accept visits a layout's timeline section.
func (t Timeline) Accept(v TimelineVisitor) {
	v.VisitTimelineAdoption(t.adoption)
	for _, bucket := range t.baseline {
		v.VisitTimelineBaseline(bucket)
	}
	for _, bucket := range t.overrides {
		v.VisitTimelineOverride(bucket)
	}
}

// AcceptTimeline visits the timeline held by a canonical layout.
func (l Layout) AcceptTimeline(v TimelineVisitor) {
	l.timeline.Accept(v)
}

// TimelineBucketVisitor receives one bucket's scope, scene options and class entries.
type TimelineBucketVisitor interface {
	VisitTimelineBucket(Scope, opt.Option[TimelineDisclosure], opt.Option[TimelineGrouping], opt.Option[TimelineStyle])
	VisitTimelineEntry(TimelineClass, opt.Option[TimelinePosition])
}

// Accept visits one timeline layer.
func (b TimelineBucket) Accept(v TimelineBucketVisitor) {
	v.VisitTimelineBucket(b.scope, b.scene.disclosure, b.scene.grouping, b.scene.style)
	for _, entry := range b.entries {
		v.VisitTimelineEntry(entry.class, entry.position)
	}
}

// legacyTimelineFoldClassList names the seven classes historically controlled by the binary fold toggle.
func legacyTimelineFoldClassList() []string {
	return []string{
		"supervision", "conversation_relay", "patrol_followup", "scheduled_task",
		"settled_approval", "extension_info", "task_done_notice",
	}
}

// NewLegacyTimelineFoldClassCatalog returns the seven historical fold classes in contract order.
func NewLegacyTimelineFoldClassCatalog() TimelineClassCatalog {
	ids := legacyTimelineFoldClassList()
	classes := make([]TimelineClass, 0, len(ids))
	for _, id := range ids {
		classes = append(classes, TimelineClass{timelineClass: id})
	}
	return TimelineClassCatalog{timelineClassCatalog: classes}
}

// InactiveChoicePolicy decides whether pre-takeover timeline overrides survive first takeover.
// The zero InactiveChoicePolicy is unset and rejected by takeover; parse "keep" or "discard".
type InactiveChoicePolicy struct{ inactiveChoicePolicy string }

type inactiveChoicePolicyState uint8

const (
	inactiveChoicePolicyUnknown inactiveChoicePolicyState = iota
	inactiveChoicePolicyKeep
	inactiveChoicePolicyDiscard
)

func (p InactiveChoicePolicy) state() inactiveChoicePolicyState {
	switch p.inactiveChoicePolicy {
	case "keep":
		return inactiveChoicePolicyKeep
	case "discard":
		return inactiveChoicePolicyDiscard
	default:
		return inactiveChoicePolicyUnknown
	}
}

func (p InactiveChoicePolicy) known() bool { return p.state() != inactiveChoicePolicyUnknown }
func (p InactiveChoicePolicy) keep() bool  { return p.state() == inactiveChoicePolicyKeep }

// Wire returns the policy spelling for the adapter.
func (p InactiveChoicePolicy) Wire() string { return p.inactiveChoicePolicy }

// ParseInactiveChoicePolicy validates "keep" or "discard".
func ParseInactiveChoicePolicy(raw string) (out outcome.Of[InactiveChoicePolicy, Fail]) {
	value := InactiveChoicePolicy{inactiveChoicePolicy: raw}
	if !value.known() {
		return out.Err(bad("inactiveChoicePolicy"))
	}
	return out.Ok(value)
}

// LegacyFoldState is the binary background-fold state derived from or applied to an adopted timeline.
// The zero LegacyFoldState is unset.
type LegacyFoldState struct{ legacyFoldState string }

type legacyFoldStateKind uint8

const (
	legacyFoldStateUnknown legacyFoldStateKind = iota
	legacyFoldStateFolded
	legacyFoldStateExpanded
)

func (s LegacyFoldState) state() legacyFoldStateKind {
	switch s.legacyFoldState {
	case "folded":
		return legacyFoldStateFolded
	case "expanded":
		return legacyFoldStateExpanded
	default:
		return legacyFoldStateUnknown
	}
}

func (s LegacyFoldState) known() bool { return s.state() != legacyFoldStateUnknown }

// IsFolded reports whether the legacy fold state is folded.
func (s LegacyFoldState) IsFolded() bool { return s.state() == legacyFoldStateFolded }

// IsExpanded reports whether the legacy fold state is expanded.
func (s LegacyFoldState) IsExpanded() bool { return s.state() == legacyFoldStateExpanded }

// Wire returns the legacy fold spelling for the adapter.
func (s LegacyFoldState) Wire() string { return s.legacyFoldState }

// ParseLegacyFoldState validates "folded" or "expanded".
func ParseLegacyFoldState(raw string) (out outcome.Of[LegacyFoldState, Fail]) {
	value := LegacyFoldState{legacyFoldState: raw}
	if !value.known() {
		return out.Err(bad("legacyFoldState"))
	}
	return out.Ok(value)
}

func (s LegacyFoldState) targetPosition() TimelinePosition {
	if s.IsFolded() {
		return TimelinePosition{timelinePosition: "inside"}
	}
	return TimelinePosition{timelinePosition: "outside"}
}

// TimelineAdopted reports whether the layout's shared timeline has completed takeover.
func (l Layout) TimelineAdopted() bool {
	return l.timeline.adoption.IsAdopted()
}

type takeOverTimeline struct {
	revision Revision
	digest   Digest
	seed     TimelineSeed
	policy   InactiveChoicePolicy
}

// NewTakeOverTimeline performs the one-time takeover from the public owner's legacy fold state to the shared timeline.
// It must be the first command in its batch and may only be followed by timeline edit commands.
func NewTakeOverTimeline(revision Revision, digest Digest, seed TimelineSeed, policy InactiveChoicePolicy) Command {
	return takeOverTimeline{revision: revision, digest: digest, seed: seed, policy: policy}
}

func validateTimelineBatch(commands []Command) Fail {
	for i, command := range commands {
		if command == nil {
			return denied("unknown_operation")
		}
		if _, isTakeOver := command.(takeOverTimeline); isTakeOver && i != 0 {
			return bad("takeOverTimeline")
		}
	}
	if _, isTakeOver := commands[0].(takeOverTimeline); isTakeOver {
		for _, command := range commands[1:] {
			switch command.(type) {
			case setTimelinePosition, setTimelineScene, clearTimelineOverride:
			default:
				return bad("takeOverTimeline")
			}
		}
	}
	return nil
}

func cloneTimelineBuckets(buckets []TimelineBucket) []TimelineBucket {
	if len(buckets) == 0 {
		return nil
	}
	cloned := make([]TimelineBucket, len(buckets))
	for i, bucket := range buckets {
		cloned[i] = TimelineBucket{
			scope:   bucket.scope,
			entries: slices.Clone(bucket.entries),
			scene:   bucket.scene,
		}
	}
	return cloned
}

func (c takeOverTimeline) edit(layout *Layout, recommendation Recommendation) Fail {
	if c.revision != layout.revision {
		return reread("revision_conflict")
	}
	if c.digest != recommendation.digest || recommendation.timeline.baseline == nil {
		return reread("recommendation_conflict")
	}
	if layout.timeline.adoption.IsAdopted() {
		return reread("revision_conflict")
	}
	if !c.policy.known() {
		return bad("takeOverTimeline")
	}
	baseline := cloneTimelineBuckets(recommendation.timeline.baseline)
	if c.seed.position.known() && len(c.seed.classes) != 0 {
		global := Scope{scope: "global"}
		bucket := timelineBucketFrom(baseline, global)
		for _, class := range c.seed.classes {
			if !class.known() {
				return bad("timelineClass")
			}
			entry := bucket.entry(class)
			entry.position = opt.Some(c.seed.position)
			bucket.entries = withTimelineEntry(entry, bucket.entries)
		}
		baseline = setTimelineBucket(baseline, bucket)
	}
	var overrides []TimelineBucket
	if c.policy.keep() {
		overrides = cloneTimelineBuckets(layout.timeline.overrides)
	}
	layout.timeline = Timeline{
		adoption:  ParseTimelineAdoption("adopted"),
		baseline:  baseline,
		overrides: overrides,
	}
	return nil
}

// DerivedLegacyFold computes the binary legacy fold state from an adopted timeline's global effective positions.
// If any of the seven historical fold classes is placed inside at global scope, the result is folded; otherwise expanded.
func DerivedLegacyFold(timeline Timeline, recommendation TimelineRecommendation) (out outcome.Of[LegacyFoldState, Fail]) {
	if !timeline.adoption.IsAdopted() {
		return out.Err(bad("timelineAdoption"))
	}
	view, failure := outcome.Unpack(ProjectTimeline(timeline, recommendation, Scope{scope: "global"}))
	if failure != nil {
		return out.Err(failure)
	}
	legacy := legacyTimelineFoldClassList()
	for _, placement := range view.timelineView {
		if slices.Contains(legacy, placement.class.timelineClass) && placement.position.state() == timelinePositionInside {
			return out.Ok(LegacyFoldState{legacyFoldState: "folded"})
		}
	}
	return out.Ok(LegacyFoldState{legacyFoldState: "expanded"})
}

// DerivedLayoutLegacyFold computes the binary legacy fold state from a canonical layout's adopted timeline.
func DerivedLayoutLegacyFold(layout Layout, recommendation Recommendation) (out outcome.Of[LegacyFoldState, Fail]) {
	return DerivedLegacyFold(layout.timeline, recommendation.timeline)
}

// applyLegacyFoldTimeline applies a legacy fold write to an adopted timeline. When target matches the current derived
// fold, the timeline is returned unchanged so fine-grained choices survive. When target differs, all seven historical
// fold classes are moved together in the global override sheet while narrower scopes and other classes stay untouched.
func applyLegacyFoldTimeline(timeline Timeline, recommendation TimelineRecommendation, target LegacyFoldState) (out outcome.Of[Timeline, Fail]) {
	if !target.known() {
		return out.Err(bad("legacyFoldState"))
	}
	current, failure := outcome.Unpack(DerivedLegacyFold(timeline, recommendation))
	if failure != nil {
		return out.Err(failure)
	}
	if current == target {
		return out.Ok(Timeline{
			adoption:  timeline.adoption,
			baseline:  cloneTimelineBuckets(timeline.baseline),
			overrides: cloneTimelineBuckets(timeline.overrides),
		})
	}
	next := Timeline{
		adoption:  timeline.adoption,
		baseline:  cloneTimelineBuckets(timeline.baseline),
		overrides: cloneTimelineBuckets(timeline.overrides),
	}
	global := Scope{scope: "global"}
	bucket := next.at(next.overrides, global)
	pos := target.targetPosition()
	for _, rawClass := range legacyTimelineFoldClassList() {
		class := TimelineClass{timelineClass: rawClass}
		entry := bucket.entry(class)
		entry.position = opt.Some(pos)
		bucket.entries = withTimelineEntry(entry, bucket.entries)
	}
	next.overrides = next.withBucket(next.overrides, bucket)
	return out.Ok(next)
}

func visibilityToLegacyFold(v opt.Option[Visibility]) (LegacyFoldState, bool) {
	var state LegacyFoldState
	ok := false
	v.Match(func(vis Visibility) {
		switch vis.visibility {
		case "hidden":
			state = LegacyFoldState{legacyFoldState: "folded"}
			ok = true
		case "pinned":
			state = LegacyFoldState{legacyFoldState: "expanded"}
			ok = true
		}
	}, func() {})
	return state, ok
}

type applyLegacyFold struct{ target LegacyFoldState }

// NewApplyLegacyFold applies a legacy fold toggle to an adopted timeline using the same-value no-op / global-7-class rule.
func NewApplyLegacyFold(target LegacyFoldState) Command {
	return applyLegacyFold{target: target}
}

func (c applyLegacyFold) edit(layout *Layout, recommendation Recommendation) Fail {
	next, failure := outcome.Unpack(applyLegacyFoldTimeline(layout.timeline, recommendation.timeline, c.target))
	if failure != nil {
		return failure
	}
	layout.timeline = next
	return nil
}

type setLegacyFoldVisibility struct {
	target Target
	value  Visibility
}

// NewSetLegacyFoldVisibility validates target and visibility with the exact same domain rules as NewSetVisibility
// (knownRegion, accepted entry/host binding, and EntryChoices), then applies the legacy fold rule to the adopted
// timeline in place.
func NewSetLegacyFoldVisibility(target Target, value Visibility) Command {
	return setLegacyFoldVisibility{target: target, value: value}
}

func (c setLegacyFoldVisibility) edit(layout *Layout, recommendation Recommendation) Fail {
	t := c.target
	pres := EntryPresentation{visibility: opt.Some(c.value)}
	if !t.knownRegion(recommendation) || !t.accepted(*layout, recommendation) || !recommendation.choicesFor(t).allows(pres) {
		return bad("visibility")
	}
	fold, ok := visibilityToLegacyFold(opt.Some(c.value))
	if !ok {
		return bad("visibility")
	}
	next, failure := outcome.Unpack(applyLegacyFoldTimeline(layout.timeline, recommendation.timeline, fold))
	if failure != nil {
		return failure
	}
	layout.timeline = next
	return nil
}

type clearLegacyFoldOverride struct{ confirmation Confirmation }

// NewClearLegacyFoldOverride clears a legacy background-activity visibility override and, when the timeline is
// adopted, applies the resulting baseline fold state to the timeline at this exact position in the batch.
func NewClearLegacyFoldOverride(confirmation Confirmation) Command {
	return clearLegacyFoldOverride{confirmation: confirmation}
}

func (c clearLegacyFoldOverride) edit(layout *Layout, recommendation Recommendation) Fail {
	if c.confirmation.leaf.leaf != "visibility" || !c.confirmation.valid(*layout, recommendation) {
		return bad("override")
	}
	if failure := clearLeaf(layout, recommendation, c.confirmation); failure != nil {
		return failure
	}
	if !layout.timeline.adoption.IsAdopted() {
		return nil
	}
	loc := c.confirmation.target.location
	id := c.confirmation.target.entryID()
	vis := combine(loc, layout.baseline.layers(loc)).entry(id).presentation.visibility
	if vis.IsNone() {
		vis = c.confirmation.target.active(recommendation).entry(id).presentation.visibility
	}
	if fold, ok := visibilityToLegacyFold(vis); ok {
		next, failure := outcome.Unpack(applyLegacyFoldTimeline(layout.timeline, recommendation.timeline, fold))
		if failure != nil {
			return failure
		}
		layout.timeline = next
	}
	return nil
}

type adoptionWithLegacyFold struct {
	base         adoption
	legacyTarget Target
}

// NewAdoptionWithLegacyFold adopts the selected recommendation leaves and, when the timeline is adopted, applies
// the adopted legacy fold entry's baseline visibility to the timeline at this exact position in the batch.
func NewAdoptionWithLegacyFold(revision Revision, digest Digest, confirmed []Confirmation, legacyTarget Target) Command {
	return adoptionWithLegacyFold{
		base:         adoption{revision: revision, digest: digest, confirmations: slices.Clone(confirmed)},
		legacyTarget: legacyTarget,
	}
}

func (c adoptionWithLegacyFold) edit(layout *Layout, recommendation Recommendation) Fail {
	if failure := c.base.edit(layout, recommendation); failure != nil {
		return failure
	}
	if !layout.timeline.adoption.IsAdopted() || c.legacyTarget.key.IsNone() {
		return nil
	}
	loc := c.legacyTarget.location
	id := c.legacyTarget.entryID()
	vis := combine(loc, layout.baseline.layers(loc)).entry(id).presentation.visibility
	if vis.IsNone() {
		vis = c.legacyTarget.active(recommendation).entry(id).presentation.visibility
	}
	if fold, ok := visibilityToLegacyFold(vis); ok {
		next, failure := outcome.Unpack(applyLegacyFoldTimeline(layout.timeline, recommendation.timeline, fold))
		if failure != nil {
			return failure
		}
		layout.timeline = next
	}
	return nil
}

// LegacyFoldPresetBucket returns the global timeline bucket placing all seven historical fold classes at target's
// position. Preset planners use this after timeline takeover to expand legacy fold preset entries (such as compact_focus)
// into timeline_position targets.
func LegacyFoldPresetBucket(target LegacyFoldState) (out outcome.Of[TimelineBucket, Fail]) {
	if !target.known() {
		return out.Err(bad("legacyFoldState"))
	}
	pos := opt.Some(target.targetPosition())
	ids := legacyTimelineFoldClassList()
	entries := make([]TimelineEntry, 0, len(ids))
	for _, rawClass := range ids {
		entries = append(entries, TimelineEntry{
			class:    TimelineClass{timelineClass: rawClass},
			position: pos,
		})
	}
	return out.Ok(TimelineBucket{
		scope:   Scope{scope: "global"},
		entries: entries,
	})
}
