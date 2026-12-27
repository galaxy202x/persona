package uiplacementsadapt

import (
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// ReleasedSource supplies the frozen released behavior for a host across all of its form factors, along with
// optional per-region co-orderable entry groups shared by server-resolved reads and diff planning.
type ReleasedSource interface {
	ReleasedForHost(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementResolvedBucket
	OrderGroups() map[assistantwire.UIPlacementRegionID][][]assistantwire.UIPlacementID
}

// ReadResolved extends Read with the server-resolved effective layout for every form factor of host.
// It fails closed if the released catalog seam is nil or the host is invalid.
func ReadResolved(current Record, recommendation assistantwire.UIPlacementRecommendation, host assistantwire.UIPlacementHost, released ReleasedSource) (assistantwire.UIPlacementState, error) {
	if released == nil {
		return assistantwire.UIPlacementState{}, errors.New("UI placements: released catalog unavailable")
	}
	if _, failure := outcome.Unpack(uiplacements.ParseHost(string(host))); failure != nil {
		return assistantwire.UIPlacementState{}, failureError("host", failure)
	}
	state, row, layout, rec, err := readDecoded(current, recommendation)
	if err != nil {
		return assistantwire.UIPlacementState{}, err
	}
	resolved, err := resolveHost(row.Value(), layout, rec, current.EntryPresentation, host, released)
	if err != nil {
		return assistantwire.UIPlacementState{}, err
	}
	state.Resolved = resolved.buckets
	if current.EntryPresentation && !current.ComposerSlots {
		state.Resolved = legacyResolvedComposerSlots(state.Resolved)
	}
	return state, nil
}

type resolvedHost struct {
	catalog        uiplacements.ReleasedCatalog
	buckets        []assistantwire.UIPlacementResolvedBucket
	mergedComposer map[assistantwire.UIPlacementScope]bool
}

// resolveHost evaluates every form factor of host. Resolved reads, diff plans and the Web templates share it, so they
// cannot disagree about what a client shows.
func resolveHost(row storedLayout, layout uiplacements.Layout, rec uiplacements.Recommendation, unified bool, host assistantwire.UIPlacementHost, released ReleasedSource) (out resolvedHost, err error) {
	parsedHost, failure := outcome.Unpack(uiplacements.ParseHost(string(host)))
	if failure != nil {
		return out, failureError("host", failure)
	}
	rows := released.ReleasedForHost(host)
	var status map[assistantwire.UIPlacementID]bool
	if unified {
		rows, out.mergedComposer, status = normalizeResolvedComposerReleased(row, layout, rec, host, rows)
	}
	out.catalog, err = decodeReleasedCatalog(rows, released.OrderGroups())
	if err != nil {
		return out, err
	}
	view, failure := outcome.Unpack(uiplacements.Resolve(layout, rec, out.catalog, parsedHost))
	if failure != nil {
		return out, failureError("resolve", failure)
	}
	out.buckets = resolvedViewToWire(view)
	if len(out.mergedComposer) != 0 {
		row.arrangeResolvedComposer(out.buckets, out.mergedComposer, status)
	}
	return out, nil
}

// normalizeResolvedComposerReleased aligns the released composer regions with joinComposer per concrete host scope.
// When a scope has no active status-bar entry for host, core/composer.actions and core/composer.status-bar stay
// separate so zero-edit and dormant-only layouts match ReleasedForHost byte-for-byte. When at least one status-bar
// entry is active for host in that scope, released status-bar entries prepend released actions entries under
// core/composer.actions (keeping actions count_rule/limit/variant/indent) and the separate status-bar bucket is omitted.
func normalizeResolvedComposerReleased(
	row storedLayout,
	layout uiplacements.Layout,
	rec uiplacements.Recommendation,
	host assistantwire.UIPlacementHost,
	rows []assistantwire.UIPlacementResolvedBucket,
) ([]assistantwire.UIPlacementResolvedBucket, map[assistantwire.UIPlacementScope]bool, map[assistantwire.UIPlacementID]bool) {
	statusSet := row.statusIDs()
	candidateScopes := make([]assistantwire.UIPlacementScope, 0, 2)
	seenScope := make(map[assistantwire.UIPlacementScope]bool, 2)
	for _, bucket := range rows {
		if bucket.Mount != "" || (bucket.RegionID != composerActions && bucket.RegionID != composerStatus) {
			continue
		}
		if bucket.RegionID == composerStatus {
			for _, entry := range bucket.Entries {
				statusSet[entry.ID] = true
			}
		}
		if !seenScope[bucket.Scope] {
			seenScope[bucket.Scope] = true
			candidateScopes = append(candidateScopes, bucket.Scope)
		}
	}
	if len(candidateScopes) == 0 {
		return rows, nil, nil
	}
	mergedScopes := make(map[assistantwire.UIPlacementScope]bool, len(candidateScopes))
	for _, scope := range candidateScopes {
		projected, failure := outcome.Unpack(uiplacements.Project(layout, rec, uiplacements.ParseScope(scope.String())))
		if failure != nil {
			continue
		}
		for _, bucket := range sheetToWire(projected) {
			if bucket.RegionID != composerActions {
				continue
			}
			for _, entry := range bucket.Entries {
				if statusSet[entry.ID] && entry.Binding != nil && slices.Contains(entry.Binding.Hosts, string(host)) {
					mergedScopes[scope] = true
					break
				}
			}
		}
	}
	if len(mergedScopes) == 0 {
		return rows, nil, nil
	}
	statusByScope := make(map[assistantwire.UIPlacementScope]assistantwire.UIPlacementResolvedBucket, len(mergedScopes))
	for _, bucket := range rows {
		if bucket.RegionID == composerStatus && bucket.Mount == "" && mergedScopes[bucket.Scope] {
			statusByScope[bucket.Scope] = bucket
		}
	}
	normalized := make([]assistantwire.UIPlacementResolvedBucket, 0, len(rows))
	for _, bucket := range rows {
		if bucket.Mount == "" && mergedScopes[bucket.Scope] {
			switch bucket.RegionID {
			case composerStatus:
				continue
			case composerActions:
				if bar, ok := statusByScope[bucket.Scope]; ok {
					delete(statusByScope, bucket.Scope)
					bucket.Entries = concatUniqueResolvedEntries(bar.Entries, bucket.Entries)
				}
			}
		}
		normalized = append(normalized, bucket)
	}
	for _, bucket := range rows {
		if bucket.RegionID == composerStatus && bucket.Mount == "" {
			if bar, alone := statusByScope[bucket.Scope]; alone {
				delete(statusByScope, bucket.Scope)
				bar.RegionID = composerActions
				normalized = append(normalized, bar)
			}
		}
	}
	return normalized, mergedScopes, statusSet
}

func concatUniqueResolvedEntries(first, second []assistantwire.UIPlacementResolvedEntry) []assistantwire.UIPlacementResolvedEntry {
	out := make([]assistantwire.UIPlacementResolvedEntry, 0, len(first)+len(second))
	seen := make(map[assistantwire.UIPlacementID]bool, len(first)+len(second))
	for _, entry := range first {
		if seen[entry.ID] {
			continue
		}
		seen[entry.ID] = true
		out = append(out, entry)
	}
	for _, entry := range second {
		if seen[entry.ID] {
			continue
		}
		seen[entry.ID] = true
		out = append(out, entry)
	}
	return out
}

// arrangeResolvedComposer mirrors effectiveComposer/arrangeComposer on active entries in merged composer.actions
// buckets: when no ancestor or current layer records explicit StatusPositions, active status entries precede active
// action entries within their occupied slots while unadopted released entries stay in place.
func (row storedLayout) arrangeResolvedComposer(
	buckets []assistantwire.UIPlacementResolvedBucket,
	mergedScopes map[assistantwire.UIPlacementScope]bool,
	status map[assistantwire.UIPlacementID]bool,
) {
	for i := range buckets {
		bucket := &buckets[i]
		if bucket.RegionID != composerActions || bucket.Mount != "" || !mergedScopes[bucket.Scope] {
			continue
		}
		if row.hasComposerStatusPositions(bucket.Scope) {
			continue
		}
		activeIdx := make([]int, 0, len(bucket.Entries))
		activeEntries := make([]assistantwire.UIPlacementResolvedEntry, 0, len(bucket.Entries))
		for idx, entry := range bucket.Entries {
			if entry.Source != assistantwire.UIPlacementResolvedSourceReleased {
				activeIdx = append(activeIdx, idx)
				activeEntries = append(activeEntries, entry)
			}
		}
		compare := func(left, right assistantwire.UIPlacementResolvedEntry) int {
			if status[left.ID] == status[right.ID] {
				return 0
			}
			if status[left.ID] {
				return -1
			}
			return 1
		}
		if slices.IsSortedFunc(activeEntries, compare) {
			continue
		}
		slices.SortStableFunc(activeEntries, compare)
		for k, idx := range activeIdx {
			bucket.Entries[idx] = activeEntries[k]
		}
	}
}

func decodeReleasedCatalog(
	rows []assistantwire.UIPlacementResolvedBucket,
	orderGroups map[assistantwire.UIPlacementRegionID][][]assistantwire.UIPlacementID,
) (catalog uiplacements.ReleasedCatalog, err error) {
	d := decoder{}
	regions := make([]uiplacements.ReleasedRegion, 0, len(rows))
	for _, row := range rows {
		where := d.location(row.Scope, row.RegionID)
		mount := opt.None[uiplacements.Label]()
		if row.Mount != "" {
			mount = opt.Some(uiplacements.ParseLabel(row.Mount.String()))
		}
		rule := read(&d, uiplacements.ParseCountRule(string(row.CountRule)))
		if d.err != nil {
			return catalog, d.err
		}
		target := read(&d, uiplacements.NewReleasedTarget(where, mount, rule))
		limit := opt.None[uiplacements.Limit]()
		if row.Limit != nil {
			limit = opt.Some(read(&d, uiplacements.ParseLimit(*row.Limit)))
		}
		variant := opt.None[uiplacements.Label]()
		if row.Variant != "" {
			variant = opt.Some(uiplacements.ParseLabel(row.Variant.String()))
		}
		style := uiplacements.NewStyle(limit, variant, d.indent(row.Indent))
		entries := make([]uiplacements.ReleasedEntry, 0, len(row.Entries))
		for _, entry := range row.Entries {
			id := read(&d, uiplacements.ParseKey(entry.ID.String()))
			if d.err != nil {
				return catalog, d.err
			}
			vis := opt.None[uiplacements.Visibility]()
			if entry.Visibility != "" {
				vis = opt.Some(uiplacements.ParseVisibility(string(entry.Visibility)))
			}
			slot := opt.None[uiplacements.Slot]()
			if entry.Slot != "" {
				slot = opt.Some(read(&d, uiplacements.ParseSlot(canonicalComposerSlot(row.RegionID, entry.ID, entry.Slot).String())))
			}
			ev := opt.None[uiplacements.EntryVariant]()
			if entry.Variant != "" {
				ev = opt.Some(read(&d, uiplacements.ParseEntryVariant(entry.Variant.String())))
			}
			if d.err != nil {
				return catalog, d.err
			}
			entries = append(entries, read(&d, uiplacements.NewReleasedEntry(id, uiplacements.NewEntryPresentation(vis, slot, ev))))
			if d.err != nil {
				return catalog, d.err
			}
		}
		region := read(&d, uiplacements.RestoreReleasedRegion(target, style, entries))
		if d.err != nil {
			return catalog, d.err
		}
		if rawGroups := orderGroups[row.RegionID]; len(rawGroups) > 0 {
			groups := make([]uiplacements.OrderGroup, 0, len(rawGroups))
			for _, rawGroup := range rawGroups {
				keys := make([]uiplacements.Key, 0, len(rawGroup))
				for _, rawID := range rawGroup {
					keys = append(keys, read(&d, uiplacements.ParseKey(rawID.String())))
					if d.err != nil {
						return catalog, d.err
					}
				}
				groups = append(groups, read(&d, uiplacements.NewOrderGroup(keys)))
				if d.err != nil {
					return catalog, d.err
				}
			}
			groupSet := read(&d, uiplacements.RestoreOrderGroups(groups))
			if d.err != nil {
				return catalog, d.err
			}
			region = read(&d, region.WithOrderGroups(groupSet))
			if d.err != nil {
				return catalog, d.err
			}
		}
		regions = append(regions, region)
	}
	catalog = read(&d, uiplacements.RestoreReleasedCatalog(regions))
	if d.err != nil {
		return catalog, d.err
	}
	return catalog, nil
}

func legacyResolvedComposerSlots(buckets []assistantwire.UIPlacementResolvedBucket) []assistantwire.UIPlacementResolvedBucket {
	for i := range buckets {
		switch buckets[i].RegionID {
		case composerActions, composerStatus, composerTrailing:
		default:
			continue
		}
		for j := range buckets[i].Entries {
			if slot := buckets[i].Entries[j].Slot; slot == composerLeftSlot || slot == composerRightSlot {
				buckets[i].Entries[j].Slot = legacyComposerSlot
			}
		}
	}
	return buckets
}

// Read prepares the canonical layout and its effective buckets from one committed setting.
func Read(current Record, recommendation assistantwire.UIPlacementRecommendation) (assistantwire.UIPlacementState, error) {
	state, _, _, _, err := readDecoded(current, recommendation)
	return state, err
}

func readDecoded(current Record, recommendation assistantwire.UIPlacementRecommendation) (state assistantwire.UIPlacementState, row settingshape.Preserving[storedLayout], layout uiplacements.Layout, rec uiplacements.Recommendation, err error) {
	current, err = shown(current, recommendation)
	if err != nil {
		return state, row, layout, rec, err
	}
	row, layout, err = decodeRow(current)
	if err != nil {
		return state, row, layout, rec, err
	}
	rec, err = readRecommendation(recommendation)
	if err != nil {
		return state, row, layout, rec, err
	}
	state = assistantwire.UIPlacementState{
		Layout: row.Value().receipt(current.EntryPresentation, current.ComposerSlots), Recommendation: recommendation, Effective: []assistantwire.UIPlacementBucket{},
		ProtectedUndo: ProtectedUndoProjection(row.Value()),
	}
	projectTimelineMembership(&state.Layout, current.IncludeTimeline)
	scopes := projectionScopes(state.Layout, recommendation)
	if current.IncludeTimeline {
		scopes = timelineProjectionScopes(scopes, state.Layout.Timeline, recommendation.Timeline)
	}
	for _, scope := range scopes {
		view, failure := outcome.Unpack(uiplacements.Project(layout, rec, uiplacements.ParseScope(string(scope))))
		if failure == nil {
			state.Effective = append(state.Effective, sheetToWire(view)...)
		}
		// Scopes this domain version cannot project remain in the accepted layout and stored row.
		if !current.IncludeTimeline {
			continue
		}
		timelineView, failure := outcome.Unpack(uiplacements.ProjectLayoutTimeline(layout, rec, uiplacements.ParseScope(string(scope))))
		if failure != nil {
			continue
		}
		visitor := effectiveTimelineVisitor{value: assistantwire.UIPlacementTimelineBucket{Scope: scope}}
		timelineView.Accept(&visitor)
		state.EffectiveTimeline = append(state.EffectiveTimeline, visitor.value)
	}
	row.Value().effectiveComposer(state.Effective, current.EntryPresentation)
	if current.EntryPresentation && !current.ComposerSlots {
		state.Recommendation.Baseline = legacyComposerSlots(state.Recommendation.Baseline)
		state.Effective = legacyComposerSlots(state.Effective)
	}
	return state, row, layout, rec, nil
}

// timelineProjectionScopes adds every scope named by accepted or recommended timeline buckets without changing the
// inherited global, form-factor and client order already produced by projectionScopes.
func timelineProjectionScopes(scopes []assistantwire.UIPlacementScope, section *assistantwire.UIPlacementTimelineSection, recommendation *assistantwire.UIPlacementTimelineRecommendation) []assistantwire.UIPlacementScope {
	seen := make(map[assistantwire.UIPlacementScope]bool, len(scopes))
	for _, scope := range scopes {
		seen[scope] = true
	}
	add := func(buckets []assistantwire.UIPlacementTimelineBucket) {
		for _, bucket := range buckets {
			if bucket.Scope == "" || seen[bucket.Scope] {
				continue
			}
			seen[bucket.Scope] = true
			scopes = append(scopes, bucket.Scope)
		}
	}
	if section != nil {
		add(section.Baseline)
		add(section.Overrides)
	}
	if recommendation != nil {
		add(recommendation.Baseline)
	}
	return scopes
}

type effectiveTimelineVisitor struct {
	value assistantwire.UIPlacementTimelineBucket
}

func (v *effectiveTimelineVisitor) VisitTimelinePosition(class uiplacements.TimelineClass, position uiplacements.TimelinePosition, _ uiplacements.Scope) {
	entry := assistantwire.UIPlacementTimelineEntry{ClassID: assistantwire.UIPlacementTimelineClassID(class.Wire())}
	if raw := position.Wire(); raw != "" {
		entry.Position = assistantwire.UIPlacementTimelinePosition(raw)
	}
	v.value.Entries = append(v.value.Entries, entry)
}

func (v *effectiveTimelineVisitor) VisitTimelineDisclosure(_ uiplacements.TimelineClass, value uiplacements.TimelineDisclosure, _ uiplacements.Scope) {
	if raw := value.Wire(); raw != "" {
		v.value.InitialDisclosure = assistantwire.UIPlacementTimelineDisclosure(raw)
	}
}

func (v *effectiveTimelineVisitor) VisitTimelineGrouping(_ uiplacements.TimelineClass, value uiplacements.TimelineGrouping, _ uiplacements.Scope) {
	if raw := value.Wire(); raw != "" {
		v.value.Grouping = assistantwire.UIPlacementTimelineGrouping(raw)
	}
}

func (v *effectiveTimelineVisitor) VisitTimelineStyle(_ uiplacements.TimelineClass, value uiplacements.TimelineStyle, _ uiplacements.Scope) {
	if raw := value.Wire(); raw != "" {
		v.value.Style = assistantwire.UIPlacementTimelineStyle(raw)
	}
}

func (row storedLayout) receipt(unified, composerSlots bool) assistantwire.UIPlacementLayout {
	layout := row.layout(unified)
	if !unified {
		legacyPresentation(layout.Baseline)
		legacyPresentation(layout.Overrides)
	} else if !composerSlots {
		layout.Baseline = legacyComposerSlots(layout.Baseline)
		layout.Overrides = legacyComposerSlots(layout.Overrides)
	}
	return layout
}

func projectionScopes(layout assistantwire.UIPlacementLayout, recommendation assistantwire.UIPlacementRecommendation) []assistantwire.UIPlacementScope {
	// Shared projections also serve clients that have yet to edit their own scope. Materialize any other scope
	// named by the layout or recommendation and let the domain decide whether it can be projected.
	scopes := []assistantwire.UIPlacementScope{"global", "compact", "regular"}
	seen := make(map[assistantwire.UIPlacementScope]bool, len(scopes))
	for _, scope := range scopes {
		seen[scope] = true
	}
	add := func(scope assistantwire.UIPlacementScope) {
		if !seen[scope] {
			scopes = append(scopes, scope)
			seen[scope] = true
		}
	}
	for _, buckets := range [][]assistantwire.UIPlacementBucket{layout.Baseline, layout.Overrides, recommendation.Baseline} {
		for _, bucket := range buckets {
			add(bucket.Scope)
		}
	}
	for _, choice := range recommendation.VariantChoices {
		add(choice.Scope)
	}
	for _, choice := range recommendation.EntryChoices {
		add(choice.Scope)
	}
	for _, choice := range recommendation.IndentChoices {
		add(choice.Scope)
	}
	return scopes
}
