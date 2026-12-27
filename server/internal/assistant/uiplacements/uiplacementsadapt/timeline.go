package uiplacementsadapt

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// storedTimelineSection is the optional timeline member of the same settings row as the legacy layout. Every array
// boundary is preserving so a legacy PATCH that carries this section forward also keeps future nested members.
// MirroredFold is internal storage only and is never projected to wire responses.
type storedTimelineSection struct {
	Adopted      bool                                            `json:"adopted,omitempty"`
	MirroredFold *bool                                           `json:"mirrored_fold,omitempty"`
	Baseline     []settingshape.Preserving[storedTimelineBucket] `json:"baseline"`
	Overrides    []settingshape.Preserving[storedTimelineBucket] `json:"overrides"`
}

type storedTimelineBucket struct {
	Scope             assistantwire.UIPlacementScope                 `json:"scope"`
	Entries           []settingshape.Preserving[storedTimelineEntry] `json:"entries,omitempty"`
	InitialDisclosure assistantwire.UIPlacementTimelineDisclosure    `json:"initial_disclosure,omitempty"`
	Grouping          assistantwire.UIPlacementTimelineGrouping      `json:"grouping,omitempty"`
	Style             assistantwire.UIPlacementTimelineStyle         `json:"style,omitempty"`
}

type storedTimelineEntry struct {
	ClassID  assistantwire.UIPlacementTimelineClassID  `json:"class_id"`
	Position assistantwire.UIPlacementTimelinePosition `json:"position,omitempty"`
}

func timelineSectionWire(section *settingshape.Preserving[storedTimelineSection]) *assistantwire.UIPlacementTimelineSection {
	if section == nil {
		return nil
	}
	value := section.Value()
	return &assistantwire.UIPlacementTimelineSection{
		Adopted:   value.Adopted,
		Baseline:  timelineBucketsWire(value.Baseline),
		Overrides: timelineBucketsWire(value.Overrides),
	}
}

// projectTimelineMembership omits the section from legacy bodies and materializes the unadopted empty section for a
// negotiated first read without writing it to the row.
func projectTimelineMembership(layout *assistantwire.UIPlacementLayout, include bool) {
	if !include {
		layout.Timeline = nil
		return
	}
	if layout.Timeline == nil {
		layout.Timeline = &assistantwire.UIPlacementTimelineSection{
			Baseline: []assistantwire.UIPlacementTimelineBucket{}, Overrides: []assistantwire.UIPlacementTimelineBucket{},
		}
	}
}

func timelineBucketsWire(buckets []settingshape.Preserving[storedTimelineBucket]) []assistantwire.UIPlacementTimelineBucket {
	result := make([]assistantwire.UIPlacementTimelineBucket, 0, len(buckets))
	for _, preserving := range buckets {
		bucket := preserving.Value()
		wire := assistantwire.UIPlacementTimelineBucket{
			Scope:             bucket.Scope,
			InitialDisclosure: bucket.InitialDisclosure,
			Grouping:          bucket.Grouping,
			Style:             bucket.Style,
		}
		for _, entry := range bucket.Entries {
			value := entry.Value()
			wire.Entries = append(wire.Entries, assistantwire.UIPlacementTimelineEntry{ClassID: value.ClassID, Position: value.Position})
		}
		result = append(result, wire)
	}
	return result
}

func restoreStoredTimeline(section storedTimelineSection) (uiplacements.Timeline, error) {
	baseline, err := timelineBucketsDomain(section.Baseline)
	if err != nil {
		return emptyTimelineValue(), err
	}
	overrides, err := timelineBucketsDomain(section.Overrides)
	if err != nil {
		return emptyTimelineValue(), err
	}
	adoption := uiplacements.ParseTimelineAdoption("")
	if section.Adopted {
		adoption = uiplacements.ParseTimelineAdoption("adopted")
	}
	restored, failure := outcome.Unpack(uiplacements.RestoreTimeline(adoption, baseline, overrides))
	if failure != nil {
		return emptyTimelineValue(), failureError("timeline", failure)
	}
	return restored, nil
}

func timelineBucketsDomain(buckets []settingshape.Preserving[storedTimelineBucket]) ([]uiplacements.TimelineBucket, error) {
	return timelineWireBucketsDomain(timelineBucketsWire(buckets))
}

func timelineWireBucketsDomain(buckets []assistantwire.UIPlacementTimelineBucket) ([]uiplacements.TimelineBucket, error) {
	result := make([]uiplacements.TimelineBucket, 0, len(buckets))
	for _, bucket := range buckets {
		if bucket.Scope == "" {
			return nil, errInvalidTimeline("missing scope")
		}
		entries := make([]uiplacements.TimelineEntry, 0, len(bucket.Entries))
		for _, entry := range bucket.Entries {
			if entry.ClassID == "" {
				return nil, errInvalidTimeline("missing class_id")
			}
			class, failure := outcome.Unpack(uiplacements.ParseStoredTimelineClass(string(entry.ClassID)))
			if failure != nil {
				return nil, errInvalidTimeline("invalid class_id")
			}
			position, err := restoreTimelineOption(string(entry.Position), uiplacements.ParseStoredTimelinePosition, "invalid position")
			if err != nil {
				return nil, err
			}
			entries = append(entries, uiplacements.NewTimelineEntry(class, position))
		}
		disclosure, err := restoreTimelineOption(string(bucket.InitialDisclosure), uiplacements.ParseStoredTimelineDisclosure, "invalid initial_disclosure")
		if err != nil {
			return nil, err
		}
		grouping, err := restoreTimelineOption(string(bucket.Grouping), uiplacements.ParseStoredTimelineGrouping, "invalid grouping")
		if err != nil {
			return nil, err
		}
		style, err := restoreTimelineOption(string(bucket.Style), uiplacements.ParseStoredTimelineStyle, "invalid style")
		if err != nil {
			return nil, err
		}
		scene := uiplacements.NewTimelineScene(disclosure, grouping, style)
		result = append(result, uiplacements.NewTimelineBucket(uiplacements.ParseScope(bucket.Scope.String()), entries, scene))
	}
	return result, nil
}

func recommendationTimelineDomain(wire *assistantwire.UIPlacementTimelineRecommendation) (uiplacements.TimelineRecommendation, error) {
	if wire == nil {
		return emptyTimelineRecommendation(), nil
	}
	baseline, err := timelineWireBucketsDomain(wire.Baseline)
	if err != nil {
		return emptyTimelineRecommendation(), err
	}
	if _, failure := outcome.Unpack(uiplacements.RestoreTimeline(uiplacements.ParseTimelineAdoption(""), baseline, nil)); failure != nil {
		return emptyTimelineRecommendation(), failureError("timeline recommendation", failure)
	}
	defaults := make([]uiplacements.TimelineEntry, 0, len(wire.Catalog))
	for _, entry := range wire.Catalog {
		if entry.ClassID == "" {
			return emptyTimelineRecommendation(), errInvalidTimeline("missing catalog class_id")
		}
		class, failure := outcome.Unpack(uiplacements.ParseStoredTimelineClass(string(entry.ClassID)))
		if failure != nil {
			return emptyTimelineRecommendation(), errInvalidTimeline("invalid catalog class_id")
		}
		position, err := restoreTimelineOption(string(entry.DefaultPosition), uiplacements.ParseStoredTimelinePosition, "invalid default position")
		if err != nil {
			return emptyTimelineRecommendation(), err
		}
		defaults = append(defaults, uiplacements.NewTimelineEntry(class, position))
	}
	return uiplacements.NewTimelineRecommendation(baseline, defaults), nil
}

func restoreTimelineOption[T any](raw string, restore func(string) outcome.Of[T, uiplacements.Fail], reason string) (opt.Option[T], error) {
	if raw == "" {
		return opt.None[T](), nil
	}
	value, failure := outcome.Unpack(restore(raw))
	if failure != nil {
		return opt.None[T](), errInvalidTimeline(reason)
	}
	return opt.Some(value), nil
}

func errInvalidTimeline(reason string) error {
	return &timelineDecodeError{reason: reason}
}

type timelineDecodeError struct{ reason string }

func (e *timelineDecodeError) Error() string { return "UI placements timeline: " + e.reason }

type timelineWireVisitor struct {
	value assistantwire.UIPlacementTimelineSection
}

func newTimelineWireVisitor() *timelineWireVisitor {
	return &timelineWireVisitor{value: assistantwire.UIPlacementTimelineSection{
		Baseline: []assistantwire.UIPlacementTimelineBucket{}, Overrides: []assistantwire.UIPlacementTimelineBucket{},
	}}
}

func (v *timelineWireVisitor) VisitTimelineAdoption(adoption uiplacements.TimelineAdoption) {
	v.value.Adopted = adoption.IsAdopted()
}

func (v *timelineWireVisitor) VisitTimelineBaseline(bucket uiplacements.TimelineBucket) {
	v.value.Baseline = append(v.value.Baseline, timelineBucketWire(bucket))
}

func (v *timelineWireVisitor) VisitTimelineOverride(bucket uiplacements.TimelineBucket) {
	v.value.Overrides = append(v.value.Overrides, timelineBucketWire(bucket))
}

type timelineBucketWireVisitor struct {
	value assistantwire.UIPlacementTimelineBucket
}

func timelineBucketWire(bucket uiplacements.TimelineBucket) assistantwire.UIPlacementTimelineBucket {
	visitor := timelineBucketWireVisitor{}
	bucket.Accept(&visitor)
	return visitor.value
}

func (v *timelineBucketWireVisitor) VisitTimelineBucket(scope uiplacements.Scope, disclosure opt.Option[uiplacements.TimelineDisclosure], grouping opt.Option[uiplacements.TimelineGrouping], style opt.Option[uiplacements.TimelineStyle]) {
	v.value.Scope = assistantwire.UIPlacementScope(scope.Wire())
	disclosure.Match(func(value uiplacements.TimelineDisclosure) {
		v.value.InitialDisclosure = assistantwire.UIPlacementTimelineDisclosure(value.Wire())
	}, func() {})
	grouping.Match(func(value uiplacements.TimelineGrouping) {
		v.value.Grouping = assistantwire.UIPlacementTimelineGrouping(value.Wire())
	}, func() {})
	style.Match(func(value uiplacements.TimelineStyle) {
		v.value.Style = assistantwire.UIPlacementTimelineStyle(value.Wire())
	}, func() {})
}

func (v *timelineBucketWireVisitor) VisitTimelineEntry(class uiplacements.TimelineClass, position opt.Option[uiplacements.TimelinePosition]) {
	entry := assistantwire.UIPlacementTimelineEntry{ClassID: assistantwire.UIPlacementTimelineClassID(class.Wire())}
	position.Match(func(value uiplacements.TimelinePosition) {
		entry.Position = assistantwire.UIPlacementTimelinePosition(value.Wire())
	}, func() {})
	v.value.Entries = append(v.value.Entries, entry)
}

// mergeTimeline replaces known timeline members by scope and class while retaining unknown members on every object
// that survives the write. Legacy layout operations never call this: they carry the whole previous pointer forward.
func mergeTimeline(previous *settingshape.Preserving[storedTimelineSection], next assistantwire.UIPlacementTimelineSection, mirroredFold *bool) *settingshape.Preserving[storedTimelineSection] {
	var preserved settingshape.Preserving[storedTimelineSection]
	if previous != nil {
		preserved = *previous
	}
	old := preserved.Value()
	var mirrored *bool
	if mirroredFold != nil {
		value := *mirroredFold
		mirrored = &value
	} else if next.Adopted && old.MirroredFold != nil {
		value := *old.MirroredFold
		mirrored = &value
	}
	value := storedTimelineSection{
		Adopted:      next.Adopted,
		MirroredFold: mirrored,
		Baseline:     mergeTimelineBuckets(old.Baseline, next.Baseline),
		Overrides:    mergeTimelineBuckets(old.Overrides, next.Overrides),
	}
	merged := preserved.With(value)
	return &merged
}

func mergeTimelineBuckets(before []settingshape.Preserving[storedTimelineBucket], after []assistantwire.UIPlacementTimelineBucket) []settingshape.Preserving[storedTimelineBucket] {
	old := make(map[assistantwire.UIPlacementScope]settingshape.Preserving[storedTimelineBucket], len(before))
	for _, bucket := range before {
		old[bucket.Value().Scope] = bucket
	}
	result := make([]settingshape.Preserving[storedTimelineBucket], 0, len(after))
	for _, wire := range after {
		preserved := old[wire.Scope]
		value := storedTimelineBucket{
			Scope:             wire.Scope,
			InitialDisclosure: wire.InitialDisclosure,
			Grouping:          wire.Grouping,
			Style:             wire.Style,
			Entries:           mergeTimelineEntries(preserved.Value().Entries, wire.Entries),
		}
		result = append(result, preserved.With(value))
	}
	return result
}

func mergeTimelineEntries(before []settingshape.Preserving[storedTimelineEntry], after []assistantwire.UIPlacementTimelineEntry) []settingshape.Preserving[storedTimelineEntry] {
	old := make(map[assistantwire.UIPlacementTimelineClassID]settingshape.Preserving[storedTimelineEntry], len(before))
	for _, entry := range before {
		old[entry.Value().ClassID] = entry
	}
	result := make([]settingshape.Preserving[storedTimelineEntry], 0, len(after))
	for _, wire := range after {
		preserved := old[wire.ClassID]
		value := storedTimelineEntry{ClassID: wire.ClassID, Position: wire.Position}
		result = append(result, preserved.With(value))
	}
	return result
}

func requestTouchesTimeline(operations []assistantwire.UIPlacementOp) bool {
	for _, op := range operations {
		switch op.Op {
		case assistantwire.UIPlacementOpAdoptTimelineBaseline,
			assistantwire.UIPlacementOpTakeOverTimeline,
			assistantwire.UIPlacementOpSetTimelinePosition,
			assistantwire.UIPlacementOpSetTimelineScene,
			assistantwire.UIPlacementOpClearTimelineOverride:
			return true
		}
	}
	return false
}

func timelineOnlyOperations(operations []assistantwire.UIPlacementOp) bool {
	if len(operations) == 0 {
		return false
	}
	for _, op := range operations {
		switch op.Op {
		case assistantwire.UIPlacementOpAdoptTimelineBaseline,
			assistantwire.UIPlacementOpTakeOverTimeline,
			assistantwire.UIPlacementOpSetTimelinePosition,
			assistantwire.UIPlacementOpSetTimelineScene,
			assistantwire.UIPlacementOpClearTimelineOverride:
		default:
			return false
		}
	}
	return true
}

// defaultTimelineFoldClasses are the categories the server already folds and every supported native surface can
// summarize. Only these receive the one-time legacy boolean seed; newer card classes keep their catalog default.
var defaultTimelineFoldClasses = []string{
	"supervision", "conversation_relay", "patrol_followup", "scheduled_task", "settled_approval",
	"extension_info", "task_done_notice",
}

func timelineFoldSeed(folded bool) uiplacements.TimelineSeed {
	position := "outside"
	if folded {
		position = "inside"
	}
	classes := make([]uiplacements.TimelineClass, 0, len(defaultTimelineFoldClasses))
	for _, class := range defaultTimelineFoldClasses {
		classes = append(classes, outcome.Must("timeline fold class", uiplacements.ParseTimelineClass(class)))
	}
	return uiplacements.NewTimelineSeed(
		outcome.Must("timeline fold position", uiplacements.ParseTimelinePosition(position)), classes)
}

func emptyTimelineValue() uiplacements.Timeline {
	var value uiplacements.Timeline
	return value
}

func emptyTimelineRecommendation() uiplacements.TimelineRecommendation {
	var value uiplacements.TimelineRecommendation
	return value
}

func legacyFoldStateDomain(folded bool) uiplacements.LegacyFoldState {
	if folded {
		return outcome.Must("legacy fold folded", uiplacements.ParseLegacyFoldState("folded"))
	}
	return outcome.Must("legacy fold expanded", uiplacements.ParseLegacyFoldState("expanded"))
}

func derivedLegacyFoldBool(layout uiplacements.Layout, rec uiplacements.Recommendation) (bool, error) {
	state, failure := outcome.Unpack(uiplacements.DerivedLayoutLegacyFold(layout, rec))
	if failure != nil {
		return false, failureError("derived legacy fold", failure)
	}
	return state.IsFolded(), nil
}

// inspectTimeline reports whether raw contains an adopted shared timeline and its stored mirrored_fold marker.
// Empty raw bytes return unadopted with no error.
func inspectTimeline(raw json.RawMessage) (adopted bool, mirroredFold *bool, err error) {
	if len(raw) == 0 {
		return false, nil, nil
	}
	var row settingshape.Preserving[storedLayout]
	if err := json.Unmarshal(raw, &row); err != nil {
		return false, nil, err
	}
	section := row.Value().Timeline
	if section == nil {
		return false, nil, nil
	}
	val := section.Value()
	if val.MirroredFold != nil {
		v := *val.MirroredFold
		mirroredFold = &v
	}
	return val.Adopted, mirroredFold, nil
}

// DerivedTimelineRecord derives the legacy fold boolean directly from an adopted layout row without comparing
// mirrored_fold against an external profile value. Use this when restoring a pre-image (audit restore / undo)
// so the restored timeline's own positions determine the derived fold and mirrored_fold.
func DerivedTimelineRecord(current Record, recommendation assistantwire.UIPlacementRecommendation) (Record, error) {
	out := current
	out.TimelineAdopted = false
	out.TargetFold = nil
	if len(current.Stored) == 0 {
		return out, nil
	}
	adopted, mirrored, err := inspectTimeline(current.Stored)
	if err != nil || !adopted {
		return out, err
	}
	decodeRec := current
	decodeRec.IncludeTimeline = true
	row, layout, err := decodeRow(decodeRec)
	if err != nil {
		return out, err
	}
	rec, err := readRecommendation(recommendation)
	if err != nil {
		return out, err
	}
	derived, err := derivedLegacyFoldBool(layout, rec)
	if err != nil {
		return out, err
	}
	out.TimelineAdopted = true
	out.TargetFold = &derived
	if mirrored == nil || *mirrored != derived {
		stored := row.Value()
		section := stored.Timeline.Value()
		section.MirroredFold = &derived
		updated := stored.Timeline.With(section)
		stored.Timeline = &updated
		encoded, err := json.Marshal(row.With(stored))
		if err != nil {
			return out, err
		}
		out.Stored = encoded
	}
	return out, nil
}

// ReconcileTimelineFold inspects an existing layout record against the profile's legacy main_background_folded boolean.
// When the timeline is unadopted, it returns the record unchanged with TimelineAdopted=false and TargetFold=&profileFold.
// When adopted and mirrored_fold differs from profileFold (indicating the legacy switch was flipped while rolled back
// to an older server), it applies the legacy fold rule in memory and returns the reconciled row bytes with
// TimelineAdopted=true, TimelineDiverged=true, and TargetFold set to the derived fold.
// Otherwise it returns the record unchanged with TimelineAdopted=true and TargetFold set to the derived fold.
func ReconcileTimelineFold(current Record, recommendation assistantwire.UIPlacementRecommendation, profileFold bool) (Record, error) {
	out := current
	fold := profileFold
	out.TargetFold = &fold
	out.TimelineAdopted = false
	out.TimelineDiverged = false
	if len(current.Stored) == 0 {
		return out, nil
	}
	adopted, mirrored, err := inspectTimeline(current.Stored)
	if err != nil || !adopted {
		return out, err
	}
	decodeRec := current
	decodeRec.IncludeTimeline = true
	row, layout, err := decodeRow(decodeRec)
	if err != nil {
		return out, err
	}
	rec, err := readRecommendation(recommendation)
	if err != nil {
		return out, err
	}
	out.TimelineAdopted = true
	if mirrored == nil || *mirrored == profileFold {
		derived, err := derivedLegacyFoldBool(layout, rec)
		if err != nil {
			return out, err
		}
		out.TargetFold = &derived
		return out, nil
	}
	// Rollback switch flip detected: apply the legacy fold rule in memory so reads and subsequent writes honor it.
	reconciledLayout, err := applyLegacyFoldDomain(layout, rec, row.Value().Owner.Value(), row.Value().Revision, profileFold)
	if err != nil {
		return out, err
	}
	derived, err := derivedLegacyFoldBool(reconciledLayout, rec)
	if err != nil {
		return out, err
	}
	timelineWire := newTimelineWireVisitor()
	reconciledLayout.AcceptTimeline(timelineWire)
	stored := row.Value()
	stored.Timeline = mergeTimeline(stored.Timeline, timelineWire.value, &derived)
	encoded, err := json.Marshal(row.With(stored))
	if err != nil {
		return out, err
	}
	out.Stored = encoded
	out.TargetFold = &derived
	out.TimelineDiverged = true
	return out, nil
}

func applyLegacyFoldDomain(layout uiplacements.Layout, rec uiplacements.Recommendation, ownerWire assistantwire.UIPlacementOwnerRef, revisionWire assistantwire.UIPlacementRevision, targetFold bool) (uiplacements.Layout, error) {
	d := decoder{}
	owner := d.owner(ownerWire)
	rev := read(&d, uiplacements.ParseRevision(revisionWire.String()))
	if d.err != nil {
		return layout, d.err
	}
	freshRev := revisionWire.String() + ":reconcile"
	fresh, failure := outcome.Unpack(uiplacements.ParseRevision(freshRev))
	if failure != nil {
		return layout, failureError("reconcile revision", failure)
	}
	batch := uiplacements.NewBatch(owner, rev, []uiplacements.Command{uiplacements.NewApplyLegacyFold(legacyFoldStateDomain(targetFold))})
	next, failure := outcome.Unpack(uiplacements.Decide(layout, rec, batch, fresh))
	if failure != nil {
		return layout, failureError("apply legacy fold", failure)
	}
	return next, nil
}

// ApplyLegacyFold applies a legacy fold write to an adopted layout row using the single domain rule:
// same derived value leaves the timeline untouched (TimelineChanged=false); a different value moves all seven
// historical classes at global scope while leaving narrower scopes and other classes intact (TimelineChanged=true).
// If the row is unadopted, TimelineAdopted=false and TimelineChanged=false.
func ApplyLegacyFold(current Record, recommendation assistantwire.UIPlacementRecommendation, profileFold bool, targetFold bool, next assistantwire.UIPlacementRevision) (Record, error) {
	reconciled, err := ReconcileTimelineFold(current, recommendation, profileFold)
	if err != nil {
		return Record{}, err
	}
	if !reconciled.TimelineAdopted {
		fold := targetFold
		reconciled.TargetFold = &fold
		reconciled.TimelineChanged = false
		return reconciled, nil
	}
	derivedBefore := reconciled.TargetFold != nil && *reconciled.TargetFold
	if derivedBefore == targetFold && !reconciled.TimelineDiverged {
		reconciled.TimelineChanged = false
		return reconciled, nil
	}
	decodeRec := reconciled
	decodeRec.IncludeTimeline = true
	row, layout, err := decodeRow(decodeRec)
	if err != nil {
		return Record{}, err
	}
	rec, err := readRecommendation(recommendation)
	if err != nil {
		return Record{}, err
	}
	d := decoder{}
	owner := d.owner(row.Value().Owner.Value())
	rev := read(&d, uiplacements.ParseRevision(row.Value().Revision.String()))
	if d.err != nil {
		return Record{}, d.err
	}
	fresh, failure := outcome.Unpack(uiplacements.ParseRevision(next.String()))
	if failure != nil {
		return Record{}, failureError("next revision", failure)
	}
	batch := uiplacements.NewBatch(owner, rev, []uiplacements.Command{uiplacements.NewApplyLegacyFold(legacyFoldStateDomain(targetFold))})
	result, failure := outcome.Unpack(uiplacements.Decide(layout, rec, batch, fresh))
	if failure != nil {
		return Record{}, failureError("legacy fold write", failure)
	}
	derivedAfter, err := derivedLegacyFoldBool(result, rec)
	if err != nil {
		return Record{}, err
	}
	timelineWire := newTimelineWireVisitor()
	result.AcceptTimeline(timelineWire)
	stored := row.Value()
	stored.Revision = next
	stored.Timeline = mergeTimeline(stored.Timeline, timelineWire.value, &derivedAfter)
	stored.ProtectedUndo = nil
	encoded, err := json.Marshal(row.With(stored))
	if err != nil {
		return Record{}, err
	}
	receipt := &assistantwire.UIPlacementReceipt{Layout: stored.receipt(current.EntryPresentation, current.ComposerSlots)}
	projectTimelineMembership(&receipt.Layout, current.IncludeTimeline)
	return Record{
		EntryPresentation: current.EntryPresentation,
		ComposerSlots:     current.ComposerSlots,
		IncludeTimeline:   current.IncludeTimeline,
		Stored:            encoded,
		Receipt:           receipt,
		Scopes:            []assistantwire.UIPlacementScope{"global", "compact", "regular"},
		TargetFold:        &derivedAfter,
		TimelineAdopted:   true,
		TimelineDiverged:  reconciled.TimelineDiverged,
		TimelineChanged:   true,
	}, nil
}

// TakeOverTimeline executes the atomic timeline takeover operation (with optional trailing timeline edit operations)
// in one revision commit, seeding the baseline from originalFold, keeping or discarding pre-takeover inactive choices,
// recording mirrored_fold on the stored section, and capturing originalFold on the single-slot protected undo marker.
func TakeOverTimeline(current Record, recommendation assistantwire.UIPlacementRecommendation, owner assistantwire.UIPlacementOwnerRef, revision assistantwire.UIPlacementRevision, digest string, keepInactive bool, originalFold bool, trailing []assistantwire.UIPlacementOp, next assistantwire.UIPlacementRevision) (Record, error) {
	current.IncludeTimeline = true
	row, layout, err := decodeRow(current)
	if err != nil {
		return Record{}, err
	}
	rec, err := readRecommendation(recommendation)
	if err != nil {
		return Record{}, err
	}
	fresh, failure := outcome.Unpack(uiplacements.ParseRevision(next.String()))
	if failure != nil {
		return Record{}, failureError("next revision", failure)
	}
	d := decoder{timelineSeed: timelineFoldSeed(originalFold), presentation: current.EntryPresentation}
	batchOwner := d.owner(owner)
	batchRev := read(&d, uiplacements.ParseRevision(revision.String()))
	batchDigest := read(&d, uiplacements.ParseDigest(digest))
	policyRaw := "discard"
	if keepInactive {
		policyRaw = "keep"
	}
	policy := read(&d, uiplacements.ParseInactiveChoicePolicy(policyRaw))
	commands := make([]uiplacements.Command, 0, 1+len(trailing))
	commands = append(commands, uiplacements.NewTakeOverTimeline(batchRev, batchDigest, d.timelineSeed, policy))
	for _, op := range trailing {
		commands = append(commands, d.command(op))
		if d.err != nil {
			break
		}
	}
	if d.err != nil {
		return Record{Rejection: &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}}, nil
	}
	batch := uiplacements.NewBatch(batchOwner, batchRev, commands)
	result, failure := outcome.Unpack(uiplacements.Decide(layout, rec, batch, fresh))
	if failure != nil {
		return Record{Rejection: rejection(failure)}, nil
	}
	derivedFold, err := derivedLegacyFoldBool(result, rec)
	if err != nil {
		return Record{}, err
	}
	wire := layoutWire{value: assistantwire.UIPlacementLayout{Owner: row.Value().Owner.Value()}}
	result.Accept(&wire)
	timelineWire := newTimelineWireVisitor()
	result.AcceptTimeline(timelineWire)
	var stored storedLayout
	if current.EntryPresentation {
		stored = row.Value().mergeComposer(wire.value)
	} else {
		stored = row.Value().merge(wire.value)
	}
	stored.Timeline = mergeTimeline(row.Value().Timeline, timelineWire.value, &derivedFold)
	scopes := takeoverScopes(trailing)
	image, err := stripProtectedUndo(current.Stored)
	if err != nil {
		return Record{}, err
	}
	prevFold := originalFold
	stored.ProtectedUndo = &storedProtectedUndo{
		CommittedRevision: next,
		Scopes:            scopes,
		Previous:          image,
		TimelineOnly:      false,
		PreviousFold:      &prevFold,
	}
	encoded, err := json.Marshal(row.With(stored))
	if err != nil {
		return Record{}, err
	}
	receipt := &assistantwire.UIPlacementReceipt{Layout: stored.receipt(current.EntryPresentation, current.ComposerSlots)}
	receipt.ProtectedUndo = ProtectedUndoProjection(stored)
	projectTimelineMembership(&receipt.Layout, true)
	return Record{
		EntryPresentation: current.EntryPresentation,
		ComposerSlots:     current.ComposerSlots,
		IncludeTimeline:   true,
		Stored:            encoded,
		Receipt:           receipt,
		Scopes:            scopes,
		TimelineOnly:      false,
		TargetFold:        &derivedFold,
		TimelineAdopted:   true,
	}, nil
}

func takeoverScopes(trailing []assistantwire.UIPlacementOp) []assistantwire.UIPlacementScope {
	scopes := []assistantwire.UIPlacementScope{"global", "compact", "regular"}
	for _, scope := range OperationScopes(trailing) {
		if scope != "" && !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}
