package uiplacements

import (
	"slices"

	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Project evaluates one scope. The recommendation supplies current availability. Accepted group, variant and host
// applicability come from the baseline and explicit overrides.
func Project(layout Layout, recommendation Recommendation, scope Scope) (out outcome.Of[Sheet, Fail]) {
	layout.known()
	recommendation.known()
	scopes := scope.layers()
	if len(scopes) == 0 {
		return out.Err(bad("scope"))
	}
	seen := make(map[Key]bool)
	var projected []Bucket
	for _, sheet := range []Sheet{layout.baseline, layout.overrides} {
		for _, layer := range sheet.sheet {
			where := layer.location
			if seen[where.key] || !slices.Contains(scopes, where.scope) {
				continue
			}
			seen[where.key] = true
			where.scope = scope
			bucket := layout.effective(where)
			active := combine(where, recommendation.baseline.layers(where))
			bucket.entries = slices.DeleteFunc(bucket.entries, func(entry Entry) bool {
				return !visibilityOf(entry.presentation.visibility).editable() ||
					entry.binding.IsNone() || active.entry(entry.key).binding.IsNone()
			})
			for i, entry := range bucket.entries {
				binding := bindingOf(entry.binding)
				activeHosts := bindingOf(active.entry(entry.key).binding).hosts
				binding.hosts = slices.DeleteFunc(slices.Clone(binding.hosts), func(host Label) bool {
					return !slices.Contains(activeHosts, host)
				})
				bucket.entries[i].binding = opt.Some(binding)
			}
			projected = append(projected, bucket)
		}
	}
	return out.Ok(Sheet{sheet: projected})
}

func (l Layout) effective(where Location) Bucket {
	layers := append(l.baseline.layers(where), l.overrides.layers(where)...)
	return combine(where, layers)
}

// Apply membership and leaves in layer order. Applying order after all membership is known lets a global override
// refer to an entry also used in a narrower scope.
func combine(where Location, layers []Bucket) Bucket {
	result := Bucket{location: where}
	indices := make(map[Key]int)
	for _, layer := range layers {
		for _, entry := range layer.entries {
			i, found := indices[entry.key]
			if !found {
				i = len(result.entries)
				indices[entry.key] = i
				result.entries = append(result.entries, Entry{key: entry.key})
			}
			if !entry.binding.IsNone() {
				result.entries[i].binding = entry.binding
			}
			result.entries[i].presentation = result.entries[i].presentation.overlay(entry.presentation)
		}
		if !layer.style.limit.IsNone() {
			result.style.limit = layer.style.limit
		}
		if !layer.style.variant.IsNone() {
			result.style.variant = layer.style.variant
		}
		result.style.indent = result.style.indent.overlay(layer.style.indent)
	}
	for _, layer := range layers {
		for _, id := range layer.order {
			if _, found := indices[id]; !found {
				indices[id] = len(result.entries)
				result.entries = append(result.entries, Entry{key: id})
			}
		}
	}
	for _, layer := range layers {
		permute(result.entries, layer.order)
	}
	return result
}

// Permute only occupied positions of IDs named in order. Unnamed and dormant entries retain their order.
func permute(entries []Entry, order []Key) {
	if len(order) == 0 {
		return
	}
	byID := make(map[Key]Entry, len(entries))
	for _, entry := range entries {
		byID[entry.key] = entry
	}
	ranked := make(map[Key]bool, len(order))
	var ordered []Entry
	for _, id := range order {
		if entry, ok := byID[id]; ok {
			ranked[id] = true
			ordered = append(ordered, entry)
		}
	}
	for i, entry := range entries {
		if ranked[entry.key] {
			entries[i] = ordered[0]
			ordered = ordered[1:]
		}
	}
}

// Host identifies a client host for server-resolved placement reads. The zero Host is unspecified.
type Host struct{ host string }

// ParseHost validates a supported client host identifier.
func ParseHost(raw string) (out outcome.Of[Host, Fail]) {
	switch raw {
	case "web", "ios", "macos", "android", "harmony":
		return out.Ok(Host{host: raw})
	default:
		return out.Err(bad("host"))
	}
}

// Wire returns the host identifier for the adapter.
func (h Host) Wire() string { return h.host }

func (h Host) matchesScope(scope Scope) bool {
	return scope.scope == h.host+":compact" || scope.scope == h.host+":regular"
}

// CountRule declares how a host applies a region's numeric limit to visible entries. The zero CountRule is unset.
type CountRule struct{ countRule string }

// ParseCountRule validates a closed count rule.
func ParseCountRule(raw string) (out outcome.Of[CountRule, Fail]) {
	switch raw {
	case "overflow", "content", "truncate", "protected_total", "none":
		return out.Ok(CountRule{countRule: raw})
	default:
		return out.Err(bad("countRule"))
	}
}

// Wire returns the count rule for the adapter.
func (r CountRule) Wire() string { return r.countRule }

// ResolvedSource names which layer produced an entry's resolved placement. The zero ResolvedSource is unset.
type ResolvedSource struct{ resolvedSource string }

func resolvedSourceOverride() ResolvedSource { return ResolvedSource{resolvedSource: "override"} }
func resolvedSourceAdopted() ResolvedSource  { return ResolvedSource{resolvedSource: "adopted"} }
func resolvedSourceReleased() ResolvedSource { return ResolvedSource{resolvedSource: "released"} }

// Wire returns the resolved source for the adapter.
func (s ResolvedSource) Wire() string { return s.resolvedSource }

// ReleasedEntry declares one entry's frozen released behavior within a region. The zero ReleasedEntry is unset.
type ReleasedEntry struct {
	key          Key
	presentation EntryPresentation
}

// NewReleasedEntry validates a released entry's ID and editable visibility.
func NewReleasedEntry(id Key, presentation EntryPresentation) (out outcome.Of[ReleasedEntry, Fail]) {
	id.known()
	if !visibilityOf(presentation.visibility).editable() {
		return out.Err(bad("visibility"))
	}
	return out.Ok(ReleasedEntry{key: id, presentation: presentation})
}

// ReleasedTarget addresses one released region (and optional mount) together with its count rule.
// The zero ReleasedTarget is unset.
type ReleasedTarget struct {
	location  Location
	mount     opt.Option[Label]
	countRule CountRule
}

// NewReleasedTarget pairs a scoped region, optional mount point, and count rule.
func NewReleasedTarget(location Location, mount opt.Option[Label], rule CountRule) (out outcome.Of[ReleasedTarget, Fail]) {
	location.key.known()
	if !location.scope.editable() || rule == (CountRule{}) {
		return out.Err(bad("releasedTarget"))
	}
	return out.Ok(ReleasedTarget{location: location, mount: mount, countRule: rule})
}

// OrderGroup is one co-orderable subset of entry keys within a region. The zero OrderGroup is empty.
type OrderGroup struct {
	orderGroup []Key
}

// NewOrderGroup validates that one co-orderable group is non-empty and contains no duplicate keys.
func NewOrderGroup(keys []Key) (out outcome.Of[OrderGroup, Fail]) {
	if len(keys) == 0 {
		return out.Err(bad("orderGroup"))
	}
	seen := make(map[Key]bool, len(keys))
	for _, key := range keys {
		key.known()
		if seen[key] {
			return out.Err(bad("orderGroup"))
		}
		seen[key] = true
	}
	return out.Ok(OrderGroup{orderGroup: slices.Clone(keys)})
}

// OrderGroups is the disjoint set of co-orderable groups declared for one region. The zero OrderGroups is unset
// (meaning all entries in the region belong to one region-wide group).
type OrderGroups struct {
	orderGroups []OrderGroup
}

// RestoreOrderGroups validates that a region's co-orderable groups are non-empty and pairwise disjoint.
func RestoreOrderGroups(groups []OrderGroup) (out outcome.Of[OrderGroups, Fail]) {
	if len(groups) == 0 {
		return out.Err(bad("orderGroups"))
	}
	seen := make(map[Key]bool)
	cloned := make([]OrderGroup, 0, len(groups))
	for _, group := range groups {
		if len(group.orderGroup) == 0 {
			return out.Err(bad("orderGroups"))
		}
		for _, key := range group.orderGroup {
			key.known()
			if seen[key] {
				return out.Err(bad("orderGroups"))
			}
			seen[key] = true
		}
		cloned = append(cloned, OrderGroup{orderGroup: slices.Clone(group.orderGroup)})
	}
	return out.Ok(OrderGroups{orderGroups: cloned})
}

// ReleasedRegion declares one scoped region's frozen released defaults and entry order. The zero ReleasedRegion is unset.
type ReleasedRegion struct {
	releasedTarget ReleasedTarget
	style          Style
	entries        []ReleasedEntry
	orderGroups    OrderGroups
}

// RestoreReleasedRegion validates entry uniqueness for one released region declaration.
func RestoreReleasedRegion(target ReleasedTarget, style Style, entries []ReleasedEntry) (out outcome.Of[ReleasedRegion, Fail]) {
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
	return out.Ok(ReleasedRegion{releasedTarget: target, style: style, entries: slices.Clone(entries)})
}

// WithOrderGroups attaches disjoint co-orderable groups to a released region. When set, each group permutes
// strictly within its own occupied slots while entries absent from all groups retain their fixed released slots.
func (r ReleasedRegion) WithOrderGroups(groups OrderGroups) (out outcome.Of[ReleasedRegion, Fail]) {
	if r.releasedTarget.countRule == (CountRule{}) || len(groups.orderGroups) == 0 {
		return out.Err(bad("orderGroups"))
	}
	r.orderGroups = groups
	return out.Ok(r)
}

// ReleasedCatalog holds the frozen released declarations injected from the domain catalog.
// The zero ReleasedCatalog is empty.
type ReleasedCatalog struct {
	releasedCatalog []ReleasedRegion
}

// RestoreReleasedCatalog validates that no scope, region, and mount combination is declared twice.
func RestoreReleasedCatalog(regions []ReleasedRegion) (out outcome.Of[ReleasedCatalog, Fail]) {
	type key struct {
		location Location
		mount    Label
	}
	seen := make(map[key]bool, len(regions))
	for _, region := range regions {
		if region.releasedTarget.countRule == (CountRule{}) {
			return out.Err(bad("releasedTarget"))
		}
		k := key{location: region.releasedTarget.location, mount: labelOf(region.releasedTarget.mount)}
		if seen[k] {
			return out.Err(bad("region"))
		}
		seen[k] = true
	}
	return out.Ok(ReleasedCatalog{releasedCatalog: slices.Clone(regions)})
}

// ResolvedEntry is one ordered entry in a server-resolved region. The zero ResolvedEntry is unset.
type ResolvedEntry struct {
	key            Key
	presentation   EntryPresentation
	resolvedSource ResolvedSource
}

// ResolvedEntryVisitor receives one resolved entry's ID, source, and presentation leaves.
type ResolvedEntryVisitor interface {
	VisitResolvedEntry(Key, ResolvedSource)
	VisitResolvedPresentation(opt.Option[Visibility], opt.Option[Slot], opt.Option[EntryVariant])
}

// Accept visits the resolved entry.
func (e ResolvedEntry) Accept(v ResolvedEntryVisitor) {
	e.key.known()
	v.VisitResolvedEntry(e.key, e.resolvedSource)
	v.VisitResolvedPresentation(e.presentation.visibility, e.presentation.slot, e.presentation.variant)
}

// ResolvedBucket is one resolved region (and optional mount) for a host scope. The zero ResolvedBucket is unset.
type ResolvedBucket struct {
	releasedTarget ReleasedTarget
	style          Style
	entries        []ResolvedEntry
}

// ResolvedBucketVisitor receives the address, count rule, style, and ordered entries of one resolved bucket.
type ResolvedBucketVisitor interface {
	VisitResolvedTarget(Scope, Key, opt.Option[Label], CountRule)
	VisitResolvedStyle(opt.Option[Limit], opt.Option[Label])
	VisitResolvedIndent(opt.Option[HeadingUnits], opt.Option[RowUnits], IndentAnchor)
	VisitResolvedEntryItem(ResolvedEntry)
}

// Accept visits the resolved bucket's parts.
func (b ResolvedBucket) Accept(v ResolvedBucketVisitor) {
	b.releasedTarget.location.key.known()
	v.VisitResolvedTarget(b.releasedTarget.location.scope, b.releasedTarget.location.key, b.releasedTarget.mount, b.releasedTarget.countRule)
	v.VisitResolvedStyle(b.style.limit, b.style.variant)
	if indent := b.style.indent; indent != (Indent{}) {
		v.VisitResolvedIndent(indent.heading, indent.row, indent.anchor)
	}
	for _, entry := range b.entries {
		v.VisitResolvedEntryItem(entry)
	}
}

// ResolvedView holds all resolved buckets for a requested host. The zero ResolvedView is empty.
type ResolvedView struct {
	resolvedView []ResolvedBucket
}

// ResolvedViewVisitor receives resolved buckets in catalog order.
type ResolvedViewVisitor interface {
	VisitResolvedBucket(ResolvedBucket)
}

// Accept visits every resolved bucket.
func (v ResolvedView) Accept(visitor ResolvedViewVisitor) {
	for _, bucket := range v.resolvedView {
		visitor.VisitResolvedBucket(bucket)
	}
}

// Resolve computes the complete ordered effective placement for every form factor of host.
// Unadopted entries keep their released presentation and position; overrides without an effective
// host binding remain dormant and do not alter visibility, presentation, source, or order.
func Resolve(layout Layout, recommendation Recommendation, released ReleasedCatalog, host Host) (out outcome.Of[ResolvedView, Fail]) {
	layout.known()
	recommendation.known()
	if host == (Host{}) {
		return out.Err(bad("host"))
	}
	hostLabel := ParseLabel(host.host)
	buckets := make([]ResolvedBucket, 0, len(released.releasedCatalog))
	for _, region := range released.releasedCatalog {
		if !host.matchesScope(region.releasedTarget.location.scope) {
			continue
		}
		buckets = append(buckets, resolveRegion(layout, recommendation, region, hostLabel))
	}
	return out.Ok(ResolvedView{resolvedView: buckets})
}

func resolveRegion(layout Layout, recommendation Recommendation, region ReleasedRegion, host Label) ResolvedBucket {
	where := region.releasedTarget.location
	baseLayers := layout.baseline.layers(where)
	overrideLayers := layout.overrides.layers(where)
	base := combine(where, baseLayers)
	overrides := combine(where, overrideLayers)
	effective := layout.effective(where)
	active := combine(where, recommendation.baseline.layers(where))

	style := overlayStyle(overlayStyle(region.style, base.style), overrides.style)
	if region.style.limit.IsNone() && style.limit == opt.Some(unlimited()) {
		style.limit = opt.None[Limit]()
	}

	activeSet := make(map[Key]bool, len(effective.entries))
	for _, effEntry := range effective.entries {
		recEntry := active.entry(effEntry.key)
		if !effEntry.binding.IsNone() &&
			!recEntry.binding.IsNone() &&
			slices.Contains(bindingOf(effEntry.binding).hosts, host) &&
			slices.Contains(bindingOf(recEntry.binding).hosts, host) {
			activeSet[effEntry.key] = true
		}
	}

	entries := make([]ResolvedEntry, 0, len(region.entries))
	present := make(map[Key]bool, len(region.entries))
	for _, rel := range region.entries {
		present[rel.key] = true
		presentation := rel.presentation
		source := resolvedSourceReleased()
		if activeSet[rel.key] {
			presentation = overlayValidPresentation(presentation, base.entry(rel.key).presentation)
			ovrPres := overrides.entry(rel.key).presentation
			presentation = overlayValidPresentation(presentation, ovrPres)
			if hasValidPresentation(ovrPres) {
				source = resolvedSourceOverride()
			} else {
				source = resolvedSourceAdopted()
			}
		}
		entries = append(entries, ResolvedEntry{
			key:            rel.key,
			presentation:   presentation,
			resolvedSource: source,
		})
	}
	for _, effEntry := range effective.entries {
		if present[effEntry.key] || !activeSet[effEntry.key] {
			continue
		}
		presentation := overlayValidPresentation(EntryPresentation{}, base.entry(effEntry.key).presentation)
		ovrPres := overrides.entry(effEntry.key).presentation
		presentation = overlayValidPresentation(presentation, ovrPres)
		if !visibilityOf(presentation.visibility).editable() {
			continue
		}
		source := resolvedSourceAdopted()
		if hasValidPresentation(ovrPres) {
			source = resolvedSourceOverride()
		}
		present[effEntry.key] = true
		entries = append(entries, ResolvedEntry{
			key:            effEntry.key,
			presentation:   presentation,
			resolvedSource: source,
		})
	}

	// Released order is the base; active adopted entries permute only within their occupied positions.
	// Accumulate first-seen active IDs across baseline layers then override layers (mirroring combine's
	// membership pass while excluding unbound/dormant/unknown entries), permute once, and then apply
	// each layer's explicit order filtered to active entries.
	seen := make(map[Key]bool, len(activeSet))
	firstSeen := make([]Key, 0, len(activeSet))
	collectFirstSeen := func(layers []Bucket) {
		for _, layer := range layers {
			for _, entry := range layer.entries {
				if activeSet[entry.key] && !seen[entry.key] {
					seen[entry.key] = true
					firstSeen = append(firstSeen, entry.key)
				}
			}
		}
	}
	collectFirstSeen(baseLayers)
	collectFirstSeen(overrideLayers)
	if len(region.orderGroups.orderGroups) == 0 {
		permuteResolved(entries, firstSeen)
		for _, layer := range baseLayers {
			permuteResolved(entries, filterActiveOrder(layer.order, activeSet))
		}
		for _, layer := range overrideLayers {
			permuteResolved(entries, filterActiveOrder(layer.order, activeSet))
		}
	} else {
		for _, group := range region.orderGroups.orderGroups {
			inGroup := make(map[Key]bool, len(group.orderGroup))
			for _, id := range group.orderGroup {
				if activeSet[id] {
					inGroup[id] = true
				}
			}
			if len(inGroup) < 2 {
				continue
			}
			permuteResolved(entries, filterActiveOrder(firstSeen, inGroup))
			for _, layer := range baseLayers {
				permuteResolved(entries, filterActiveOrder(layer.order, inGroup))
			}
			for _, layer := range overrideLayers {
				permuteResolved(entries, filterActiveOrder(layer.order, inGroup))
			}
		}
	}

	return ResolvedBucket{
		releasedTarget: region.releasedTarget,
		style:          style,
		entries:        entries,
	}
}

func overlayStyle(base, next Style) Style {
	if !next.limit.IsNone() {
		base.limit = next.limit
	}
	if !next.variant.IsNone() {
		base.variant = next.variant
	}
	base.indent = base.indent.overlay(next.indent)
	return base
}

func overlayValidPresentation(base, next EntryPresentation) EntryPresentation {
	if visibilityOf(next.visibility).editable() {
		base.visibility = next.visibility
	}
	if !next.slot.IsNone() {
		base.slot = next.slot
	}
	if !next.variant.IsNone() {
		base.variant = next.variant
	}
	return base
}

func hasValidPresentation(p EntryPresentation) bool {
	return visibilityOf(p.visibility).editable() || !p.slot.IsNone() || !p.variant.IsNone()
}

func filterActiveOrder(order []Key, active map[Key]bool) []Key {
	if len(order) == 0 {
		return nil
	}
	filtered := make([]Key, 0, len(order))
	for _, id := range order {
		if active[id] {
			filtered = append(filtered, id)
		}
	}
	return filtered
}

func permuteResolved(entries []ResolvedEntry, order []Key) {
	if len(order) == 0 {
		return
	}
	byID := make(map[Key]ResolvedEntry, len(entries))
	for _, entry := range entries {
		byID[entry.key] = entry
	}
	ranked := make(map[Key]bool, len(order))
	var ordered []ResolvedEntry
	for _, id := range order {
		if entry, ok := byID[id]; ok {
			ranked[id] = true
			ordered = append(ordered, entry)
		}
	}
	for i, entry := range entries {
		if ranked[entry.key] {
			entries[i] = ordered[0]
			ordered = ordered[1:]
		}
	}
}
