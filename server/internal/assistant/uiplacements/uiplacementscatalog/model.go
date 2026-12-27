package uiplacementscatalog

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	pinned = assistantwire.UIPlacementVisibilityPinned
	more   = assistantwire.UIPlacementVisibilityMore
	hidden = assistantwire.UIPlacementVisibilityHidden
)

// CountRule declares how a host applies a region's numeric limit.
type CountRule struct {
	raw string
}

// String returns the canonical string form of the count rule.
func (r CountRule) String() string { return r.raw }

var (
	CountRuleOverflow       = CountRule{raw: "overflow"}
	CountRuleContent        = CountRule{raw: "content"}
	CountRuleTruncate       = CountRule{raw: "truncate"}
	CountRuleProtectedTotal = CountRule{raw: "protected_total"}
	CountRuleNone           = CountRule{raw: "none"}
)

// DeviceScopes lists every host:form_factor scope in canonical order.
var DeviceScopes = []assistantwire.UIPlacementScope{
	"web:compact", "web:regular",
	"ios:compact", "ios:regular",
	"macos:regular",
	"android:compact", "android:regular",
	"harmony:compact", "harmony:regular",
}

// MountState holds per-mount released presentation overrides for controls mounted in multiple surfaces.
type MountState struct {
	visibility assistantwire.UIPlacementVisibility
	slot       assistantwire.UIPlacementSlotID
	variant    assistantwire.UIPlacementEntryVariantID
}

func (m MountState) Visibility() assistantwire.UIPlacementVisibility  { return m.visibility }
func (m MountState) Slot() assistantwire.UIPlacementSlotID            { return m.slot }
func (m MountState) Variant() assistantwire.UIPlacementEntryVariantID { return m.variant }

// EntryState holds released or recommended presentation fields for one entry at one scope.
type EntryState struct {
	visibility assistantwire.UIPlacementVisibility
	slot       assistantwire.UIPlacementSlotID
	variant    assistantwire.UIPlacementEntryVariantID
	mounts     map[string]MountState
}

func (s EntryState) Visibility() assistantwire.UIPlacementVisibility  { return s.visibility }
func (s EntryState) Slot() assistantwire.UIPlacementSlotID            { return s.slot }
func (s EntryState) Variant() assistantwire.UIPlacementEntryVariantID { return s.variant }
func (s EntryState) MountNames() []string {
	if len(s.mounts) == 0 {
		return nil
	}
	keys := slices.Collect(maps.Keys(s.mounts))
	slices.Sort(keys)
	return keys
}
func (s EntryState) Mount(name string) (MountState, bool) {
	m, ok := s.mounts[name]
	return m, ok
}

// EffectiveReleased resolves the true unmounted pre-adoption presentation for runtime consumers
// (ReleasedForHost and generated client constants) and returns only genuine multi-surface mounts
// (excluding governance-only "pre_adoption" and "fixed" markers).
func (s EntryState) EffectiveReleased() (assistantwire.UIPlacementVisibility, assistantwire.UIPlacementSlotID, assistantwire.UIPlacementEntryVariantID, map[string]MountState) {
	vis, slot, variant := s.visibility, s.slot, s.variant
	for _, marker := range []string{"pre_adoption", "fixed"} {
		if m, ok := s.mounts[marker]; ok {
			vis = m.visibility
			if m.slot != "" {
				slot = m.slot
			}
			if m.variant != "" {
				variant = m.variant
			}
		}
	}
	var realMounts map[string]MountState
	for name, m := range s.mounts {
		if name == "pre_adoption" || name == "fixed" {
			continue
		}
		if realMounts == nil {
			realMounts = make(map[string]MountState)
		}
		realMounts[name] = m
	}
	return vis, slot, variant, realMounts
}

// ScopeEntry pairs the immutable released behavior and mutable recommended value for one scope.
type ScopeEntry struct {
	released    EntryState
	recommended EntryState
}

func (e ScopeEntry) Released() EntryState    { return e.released }
func (e ScopeEntry) Recommended() EntryState { return e.recommended }

// EntryDef is one catalog entry with its policy flags and scoped released/recommended states.
type EntryDef struct {
	id               assistantwire.UIPlacementID
	protected        bool
	visibilityLocked bool
	scopes           map[assistantwire.UIPlacementScope]ScopeEntry
}

func (e EntryDef) ID() assistantwire.UIPlacementID { return e.id }
func (e EntryDef) Protected() bool                 { return e.protected }
func (e EntryDef) VisibilityLocked() bool          { return e.visibilityLocked }
func (e EntryDef) Scope(scope assistantwire.UIPlacementScope) (ScopeEntry, bool) {
	se, ok := e.scopes[scope]
	return se, ok
}

// RegionScopeState holds region-level released or recommended metadata for one scope.
type RegionScopeState struct {
	countRule CountRule
	limit     *int
	variant   assistantwire.UIPlacementVariantID
	order     []assistantwire.UIPlacementID
}

func (r RegionScopeState) CountRule() CountRule { return r.countRule }
func (r RegionScopeState) Limit() (int, bool) {
	if r.limit == nil {
		return 0, false
	}
	return *r.limit, true
}
func (r RegionScopeState) Variant() assistantwire.UIPlacementVariantID { return r.variant }
func (r RegionScopeState) Order() []assistantwire.UIPlacementID        { return slices.Clone(r.order) }

// ScopeRegion pairs region-level released and recommended metadata for one scope.
type ScopeRegion struct {
	released    *RegionScopeState
	recommended *RegionScopeState
}

func (s ScopeRegion) Released() (RegionScopeState, bool) {
	if s.released == nil {
		return RegionScopeState{}, false
	}
	return *s.released, true
}

func (s ScopeRegion) Recommended() (RegionScopeState, bool) {
	if s.recommended == nil {
		return RegionScopeState{}, false
	}
	return *s.recommended, true
}

// RegionDef is one governed region in the unified placement catalog.
type RegionDef struct {
	regionID    assistantwire.UIPlacementRegionID
	domain      string
	countRule   CountRule
	scopes      map[assistantwire.UIPlacementScope]ScopeRegion
	entries     []EntryDef
	orderGroups [][]assistantwire.UIPlacementID
}

func (r RegionDef) RegionID() assistantwire.UIPlacementRegionID { return r.regionID }
func (r RegionDef) Domain() string                              { return r.domain }
func (r RegionDef) CountRule() CountRule                        { return r.countRule }
func (r RegionDef) Entries() []EntryDef                         { return slices.Clone(r.entries) }

// OrderGroups returns the declared disjoint co-orderable entry groups for this region, or nil when all
// entries in the region belong to a single region-wide co-orderable group.
func (r RegionDef) OrderGroups() [][]assistantwire.UIPlacementID {
	if len(r.orderGroups) == 0 {
		return nil
	}
	out := make([][]assistantwire.UIPlacementID, len(r.orderGroups))
	for i, group := range r.orderGroups {
		out[i] = slices.Clone(group)
	}
	return out
}
func (r RegionDef) Scope(scope assistantwire.UIPlacementScope) (ScopeRegion, bool) {
	sr, ok := r.scopes[scope]
	return sr, ok
}
func (r RegionDef) Scopes() []assistantwire.UIPlacementScope {
	out := slices.Collect(maps.Keys(r.scopes))
	slices.Sort(out)
	return out
}

// Catalog is the full resolved placement catalog emitted to spec/ui-placements/catalog.gen.json.
type Catalog struct {
	schemaVersion int
	generatedBy   string
	regions       []RegionDef
}

func (c Catalog) SchemaVersion() int   { return c.schemaVersion }
func (c Catalog) GeneratedBy() string  { return c.generatedBy }
func (c Catalog) Regions() []RegionDef { return slices.Clone(c.regions) }

// Region looks up a region definition by ID.
func (c Catalog) Region(id assistantwire.UIPlacementRegionID) (RegionDef, bool) {
	for _, r := range c.regions {
		if r.regionID == id {
			return r, true
		}
	}
	return RegionDef{}, false
}

// --- Internal declarative builder types ---

type scopedEntrySpec struct {
	scope assistantwire.UIPlacementScope
	vis   assistantwire.UIPlacementVisibility
	hosts []string
}

type entryDecl struct {
	id               assistantwire.UIPlacementID
	globalHosts      []string
	globalVis        assistantwire.UIPlacementVisibility
	protected        bool
	visibilityLocked bool
	scoped           []scopedEntrySpec
	releasedVis      map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility
	releasedSlot     map[assistantwire.UIPlacementScope]assistantwire.UIPlacementSlotID
	releasedVariant  map[assistantwire.UIPlacementScope]assistantwire.UIPlacementEntryVariantID
	releasedMounts   map[assistantwire.UIPlacementScope]map[string]MountState
	recSlot          map[assistantwire.UIPlacementScope]assistantwire.UIPlacementSlotID
	recVariant       map[assistantwire.UIPlacementScope]assistantwire.UIPlacementEntryVariantID
}

type regionDecl struct {
	id             assistantwire.UIPlacementRegionID
	domain         string
	countRule      CountRule
	globalLimit    *int
	releasedLimits map[assistantwire.UIPlacementScope]*int
	scopedVariants map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVariantID
	releasedOrders map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID
	orderGroups    [][]assistantwire.UIPlacementID
	entries        []entryDecl
}

func mountState(vis assistantwire.UIPlacementVisibility) MountState {
	return MountState{visibility: vis}
}

func webEntry(id assistantwire.UIPlacementID, vis assistantwire.UIPlacementVisibility) entryDecl {
	return hostedEntry(id, vis, "web")
}

func hostedEntry(id assistantwire.UIPlacementID, vis assistantwire.UIPlacementVisibility, hosts ...string) entryDecl {
	return entryDecl{id: id, globalHosts: slices.Clone(hosts), globalVis: vis}
}

func scopedOnlyEntry(id assistantwire.UIPlacementID, scope assistantwire.UIPlacementScope, vis assistantwire.UIPlacementVisibility, hosts ...string) entryDecl {
	return entryDecl{
		id:     id,
		scoped: []scopedEntrySpec{{scope: scope, vis: vis, hosts: slices.Clone(hosts)}},
	}
}

func (e entryDecl) withProtected() entryDecl {
	e.protected = true
	return e
}

func (e entryDecl) withVisibilityLocked() entryDecl {
	e.visibilityLocked = true
	return e
}

func (e entryDecl) recAt(scope assistantwire.UIPlacementScope, vis assistantwire.UIPlacementVisibility, hosts ...string) entryDecl {
	e.scoped = append(e.scoped, scopedEntrySpec{scope: scope, vis: vis, hosts: slices.Clone(hosts)})
	return e
}

func (e entryDecl) recAtBoth(host string, vis assistantwire.UIPlacementVisibility) entryDecl {
	e.scoped = append(e.scoped,
		scopedEntrySpec{scope: assistantwire.UIPlacementScope(host + ":compact"), vis: vis},
		scopedEntrySpec{scope: assistantwire.UIPlacementScope(host + ":regular"), vis: vis},
	)
	return e
}

func (e entryDecl) releasedAt(scope assistantwire.UIPlacementScope, vis assistantwire.UIPlacementVisibility) entryDecl {
	if e.releasedVis == nil {
		e.releasedVis = map[assistantwire.UIPlacementScope]assistantwire.UIPlacementVisibility{}
	}
	e.releasedVis[scope] = vis
	return e
}

func (e entryDecl) webSlot(slot assistantwire.UIPlacementSlotID) entryDecl {
	if e.releasedSlot == nil {
		e.releasedSlot = map[assistantwire.UIPlacementScope]assistantwire.UIPlacementSlotID{}
	}
	if e.recSlot == nil {
		e.recSlot = map[assistantwire.UIPlacementScope]assistantwire.UIPlacementSlotID{}
	}
	for _, s := range []assistantwire.UIPlacementScope{"web:compact", "web:regular"} {
		e.releasedSlot[s] = slot
		e.recSlot[s] = slot
	}
	return e
}

func (e entryDecl) webVariant(variant assistantwire.UIPlacementEntryVariantID) entryDecl {
	if e.releasedVariant == nil {
		e.releasedVariant = map[assistantwire.UIPlacementScope]assistantwire.UIPlacementEntryVariantID{}
	}
	if e.recVariant == nil {
		e.recVariant = map[assistantwire.UIPlacementScope]assistantwire.UIPlacementEntryVariantID{}
	}
	for _, s := range []assistantwire.UIPlacementScope{"web:compact", "web:regular"} {
		e.releasedVariant[s] = variant
		e.recVariant[s] = variant
	}
	return e
}

func (e entryDecl) mobileVariant(variant assistantwire.UIPlacementEntryVariantID) entryDecl {
	if e.releasedVariant == nil {
		e.releasedVariant = map[assistantwire.UIPlacementScope]assistantwire.UIPlacementEntryVariantID{}
	}
	if e.recVariant == nil {
		e.recVariant = map[assistantwire.UIPlacementScope]assistantwire.UIPlacementEntryVariantID{}
	}
	for _, s := range []assistantwire.UIPlacementScope{
		"android:compact", "android:regular", "harmony:compact", "harmony:regular", "ios:compact", "ios:regular",
	} {
		e.releasedVariant[s] = variant
		e.recVariant[s] = variant
	}
	return e
}

func (e entryDecl) webMounts(mounts map[string]MountState) entryDecl {
	if e.releasedMounts == nil {
		e.releasedMounts = map[assistantwire.UIPlacementScope]map[string]MountState{}
	}
	for _, s := range []assistantwire.UIPlacementScope{"web:compact", "web:regular"} {
		cp := make(map[string]MountState, len(mounts))
		for k, v := range mounts {
			cp[k] = v
		}
		e.releasedMounts[s] = cp
	}
	return e
}

func (e entryDecl) webFixedMount(vis assistantwire.UIPlacementVisibility) entryDecl {
	return e.webMounts(map[string]MountState{"fixed": mountState(vis)})
}

func (e entryDecl) webPreAdoptionMount(vis assistantwire.UIPlacementVisibility) entryDecl {
	return e.webMounts(map[string]MountState{"pre_adoption": mountState(vis)})
}

func (e entryDecl) scopePreAdoption(scope assistantwire.UIPlacementScope, vis assistantwire.UIPlacementVisibility) entryDecl {
	if e.releasedMounts == nil {
		e.releasedMounts = map[assistantwire.UIPlacementScope]map[string]MountState{}
	}
	cp := make(map[string]MountState, len(e.releasedMounts[scope])+1)
	for k, v := range e.releasedMounts[scope] {
		cp[k] = v
	}
	cp["pre_adoption"] = mountState(vis)
	e.releasedMounts[scope] = cp
	return e
}

func (e entryDecl) hostPreAdoption(host string, vis assistantwire.UIPlacementVisibility) entryDecl {
	if host == "macos" {
		return e.scopePreAdoption("macos:regular", vis)
	}
	return e.scopePreAdoption(assistantwire.UIPlacementScope(host+":compact"), vis).
		scopePreAdoption(assistantwire.UIPlacementScope(host+":regular"), vis)
}

func limitPtr(v int) *int { return &v }

// allRegionDecls returns every Core region declaration in canonical public-recommendation order.
func allRegionDecls() []regionDecl {
	return slices.Concat(
		chatRegionDecls(),
		filePreviewRegionDecls(),
		navigationRegionDecls(),
		inboxListRegionDecls(),
		agentRegionDecls(),
		workspaceRegionDecls(),
		secondaryPageRegionDecls(),
		linkPreviewRegionDecls(),
	)
}

func scopeLayers(scope assistantwire.UIPlacementScope) []assistantwire.UIPlacementScope {
	s := scope.String()
	if s == "global" {
		return []assistantwire.UIPlacementScope{"global"}
	}
	if s == "compact" || s == "regular" {
		return []assistantwire.UIPlacementScope{"global", scope}
	}
	_, form, ok := strings.Cut(s, ":")
	if !ok {
		return nil
	}
	return []assistantwire.UIPlacementScope{"global", assistantwire.UIPlacementScope(form), scope}
}

func (r regionDecl) resolveRegion() RegionDef {
	def := RegionDef{
		regionID:  r.id,
		domain:    r.domain,
		countRule: r.countRule,
		scopes:    map[assistantwire.UIPlacementScope]ScopeRegion{},
		entries:   make([]EntryDef, 0, len(r.entries)),
	}
	supportedByScope := map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{}

	for _, e := range r.entries {
		ed := EntryDef{
			id:               e.id,
			protected:        e.protected,
			visibilityLocked: e.visibilityLocked,
			scopes:           map[assistantwire.UIPlacementScope]ScopeEntry{},
		}
		for _, scope := range DeviceScopes {
			host, _, _ := strings.Cut(scope.String(), ":")
			layers := scopeLayers(scope)
			var hosts []string
			var recVis assistantwire.UIPlacementVisibility
			if len(e.globalHosts) > 0 {
				hosts = e.globalHosts
				recVis = e.globalVis
			}
			for _, layer := range layers[1:] {
				for _, spec := range e.scoped {
					if spec.scope != layer {
						continue
					}
					if len(spec.hosts) > 0 {
						hosts = spec.hosts
					}
					if spec.vis != "" {
						recVis = spec.vis
					}
				}
			}
			if !slices.Contains(hosts, host) || recVis == "" {
				continue
			}
			relVis := recVis
			if v, ok := e.releasedVis[scope]; ok {
				relVis = v
			}
			relState := EntryState{
				visibility: relVis,
				slot:       e.releasedSlot[scope],
				variant:    e.releasedVariant[scope],
				mounts:     e.releasedMounts[scope],
			}
			recState := EntryState{
				visibility: recVis,
				slot:       e.recSlot[scope],
				variant:    e.recVariant[scope],
			}
			ed.scopes[scope] = ScopeEntry{released: relState, recommended: recState}
			supportedByScope[scope] = append(supportedByScope[scope], e.id)
		}
		if len(ed.scopes) > 0 {
			def.entries = append(def.entries, ed)
		}
	}

	for _, scope := range DeviceScopes {
		ids := supportedByScope[scope]
		if len(ids) == 0 {
			continue
		}
		relOrder := slices.Clone(ids)
		if explicit, ok := r.releasedOrders[scope]; ok {
			relOrder = slices.Clone(explicit)
		}
		relReg := &RegionScopeState{
			countRule: r.countRule,
			order:     relOrder,
		}
		recReg := &RegionScopeState{
			countRule: r.countRule,
			order:     slices.Clone(ids),
		}
		if lim := r.releasedLimits[scope]; lim != nil {
			v := *lim
			relReg.limit = &v
		}
		if r.globalLimit != nil {
			v := *r.globalLimit
			recReg.limit = &v
		}
		if variant, ok := r.scopedVariants[scope]; ok {
			relReg.variant = variant
			recReg.variant = variant
		}
		def.scopes[scope] = ScopeRegion{
			released:    relReg,
			recommended: recReg,
		}
	}
	if len(r.orderGroups) > 0 {
		known := make(map[assistantwire.UIPlacementID]bool, len(r.entries))
		for _, e := range r.entries {
			known[e.id] = true
		}
		seen := make(map[assistantwire.UIPlacementID]bool)
		def.orderGroups = make([][]assistantwire.UIPlacementID, 0, len(r.orderGroups))
		for _, group := range r.orderGroups {
			if len(group) == 0 {
				panic(fmt.Sprintf("uiplacementscatalog: region %q declares an empty order group", r.id))
			}
			for _, id := range group {
				if !known[id] {
					panic(fmt.Sprintf("uiplacementscatalog: region %q order group references unknown entry %q", r.id, id))
				}
				if seen[id] {
					panic(fmt.Sprintf("uiplacementscatalog: region %q order group lists duplicate entry %q", r.id, id))
				}
				seen[id] = true
			}
			def.orderGroups = append(def.orderGroups, slices.Clone(group))
		}
	}
	return def
}

var publicCatalogOnce = sync.OnceValue(buildPublicCatalog)

func buildPublicCatalog() Catalog {
	decls := allRegionDecls()
	regions := make([]RegionDef, 0, len(decls))
	for _, decl := range decls {
		regions = append(regions, decl.resolveRegion())
	}
	return Catalog{
		schemaVersion: 1,
		generatedBy:   "server/internal/assistant/uiplacements/uiplacementscatalog",
		regions:       regions,
	}
}

// PublicCatalog returns the full unified Core UI placement catalog with both released and recommended declarations.
// The catalog is immutable and built once per process.
func PublicCatalog() Catalog {
	return publicCatalogOnce()
}

// PublicRecommendation builds the hub-public wire recommendation (baseline, presets, and digest) directly
// from the single-source domain catalog.
func PublicRecommendation() assistantwire.UIPlacementRecommendation {
	decls := allRegionDecls()
	byRegion := make(map[assistantwire.UIPlacementRegionID]regionDecl, len(decls))
	var baseline []assistantwire.UIPlacementBucket
	for _, decl := range decls {
		byRegion[decl.id] = decl
		var entries []assistantwire.UIPlacementEntry
		for _, e := range decl.entries {
			if len(e.globalHosts) == 0 {
				continue
			}
			entries = append(entries, assistantwire.UIPlacementEntry{
				ID:         e.id,
				Visibility: e.globalVis,
				Binding:    &assistantwire.UIPlacementBinding{Hosts: slices.Clone(e.globalHosts)},
			})
		}
		if len(entries) > 0 {
			var limit *int
			if decl.globalLimit != nil {
				v := *decl.globalLimit
				limit = &v
			}
			baseline = append(baseline, assistantwire.UIPlacementBucket{
				Scope:    "global",
				RegionID: decl.id,
				Limit:    limit,
				Entries:  entries,
			})
		}
	}

	type scopeRef struct {
		scope  assistantwire.UIPlacementScope
		region assistantwire.UIPlacementRegionID
	}
	scopedOrder := []scopeRef{
		{"compact", ConversationHeader},
		{"web:regular", ConversationHeader},
		{"web:compact", "core/navigation.sidebar-conversations"},
		{"web:regular", "core/navigation.sidebar-conversations"},
		{"web:compact", "core/agents.directory-actions"},
		{"web:compact", "core/inbox.detail-toolbar"},
		{"android:compact", "core/files.preview-toolbar"},
		{"android:regular", "core/files.preview-toolbar"},
		{"ios:compact", "core/files.preview-toolbar"},
		{"ios:regular", "core/files.preview-toolbar"},
		{"android:compact", "core/agents.directory-actions"},
		{"android:regular", "core/agents.directory-actions"},
		{"harmony:compact", "core/agents.directory-actions"},
		{"ios:compact", "core/agents.directory-actions"},
		{"ios:regular", "core/agents.directory-actions"},
		{"harmony:regular", "core/agents.directory-actions"},
		{"harmony:compact", "core/files.browser-toolbar"},
		{"harmony:regular", "core/files.browser-toolbar"},
		{"ios:compact", "core/files.browser-toolbar"},
		{"ios:regular", "core/files.browser-toolbar"},
		{"android:compact", "core/files.browser-toolbar"},
		{"android:regular", "core/files.browser-toolbar"},
		{"harmony:compact", "core/files.workspace-tabs"},
		{"harmony:regular", "core/files.workspace-tabs"},
		{"android:compact", "core/files.workspace-tabs"},
		{"android:regular", "core/files.workspace-tabs"},
		{"ios:compact", "core/files.workspace-tabs"},
		{"ios:regular", "core/files.workspace-tabs"},
		{"harmony:compact", "core/terminal.history-and-pane-actions"},
		{"harmony:regular", "core/terminal.history-and-pane-actions"},
		{"ios:compact", "core/terminal.history-and-pane-actions"},
		{"ios:regular", "core/terminal.history-and-pane-actions"},
		{"android:compact", "core/terminal.history-and-pane-actions"},
		{"android:regular", "core/terminal.history-and-pane-actions"},
		{"ios:compact", "core/inbox.detail-toolbar"},
		{"ios:regular", "core/inbox.detail-toolbar"},
		{"android:compact", "core/inbox.detail-toolbar"},
		{"android:regular", "core/inbox.detail-toolbar"},
		{"harmony:compact", "core/inbox.detail-toolbar"},
		{"harmony:regular", "core/inbox.detail-toolbar"},
		{"android:compact", "core/messages.workspace-toolbar"},
		{"android:regular", "core/messages.workspace-toolbar"},
		{"android:compact", "core/tasks.detail-toolbar"},
		{"android:regular", "core/tasks.detail-toolbar"},
		{"harmony:compact", "core/tasks.detail-toolbar"},
		{"harmony:regular", "core/tasks.detail-toolbar"},
		{"android:compact", "core/web-and-document-preview.toolbar"},
		{"android:regular", "core/web-and-document-preview.toolbar"},
		{"ios:compact", "core/web-and-document-preview.toolbar"},
		{"ios:regular", "core/web-and-document-preview.toolbar"},
		{"android:compact", ConversationHeader},
		{"android:regular", ConversationHeader},
		{"harmony:compact", ConversationHeader},
		{"ios:compact", ConversationHeader},
		{"ios:regular", ConversationHeader},
		{"macos:regular", ConversationHeader},
		{"android:compact", MessageFooter},
		{"android:regular", MessageFooter},
		{"harmony:compact", MessageFooter},
		{"harmony:regular", MessageFooter},
		{"ios:compact", MessageFooter},
		{"ios:regular", MessageFooter},
		{"ios:compact", MobileTabBar},
	}

	seenScoped := make(map[scopeRef]bool, len(scopedOrder))
	emitScoped := func(ref scopeRef) {
		seenScoped[ref] = true
		decl, ok := byRegion[ref.region]
		if !ok {
			return
		}
		var entries []assistantwire.UIPlacementEntry
		for _, e := range decl.entries {
			for _, spec := range e.scoped {
				if spec.scope != ref.scope {
					continue
				}
				we := assistantwire.UIPlacementEntry{ID: e.id, Visibility: spec.vis}
				if len(spec.hosts) > 0 {
					we.Binding = &assistantwire.UIPlacementBinding{Hosts: slices.Clone(spec.hosts)}
				}
				entries = append(entries, we)
			}
		}
		if ref.region == "core/terminal.history-and-pane-actions" && (ref.scope == "android:compact" || ref.scope == "android:regular") {
			slices.Reverse(entries)
		}
		variant := decl.scopedVariants[ref.scope]
		if len(entries) == 0 && variant == "" {
			return
		}
		baseline = append(baseline, assistantwire.UIPlacementBucket{
			Scope:    ref.scope,
			RegionID: ref.region,
			Variant:  variant,
			Entries:  entries,
		})
	}
	for _, ref := range scopedOrder {
		emitScoped(ref)
	}
	for _, decl := range decls {
		extraScopes := []assistantwire.UIPlacementScope{}
		for _, e := range decl.entries {
			for _, spec := range e.scoped {
				ref := scopeRef{scope: spec.scope, region: decl.id}
				if !seenScoped[ref] && !slices.Contains(extraScopes, spec.scope) {
					extraScopes = append(extraScopes, spec.scope)
				}
			}
		}
		for s := range decl.scopedVariants {
			ref := scopeRef{scope: s, region: decl.id}
			if !seenScoped[ref] && !slices.Contains(extraScopes, s) {
				extraScopes = append(extraScopes, s)
			}
		}
		slices.Sort(extraScopes)
		for _, s := range extraScopes {
			emitScoped(scopeRef{scope: s, region: decl.id})
		}
	}

	rec := AssembleRecommendation(baseline)
	rec.Presets = PublicPresets()
	return WithDigest(rec)
}

// AssembleRecommendation builds a recommendation from baseline and entry choices without presets or digest.
func AssembleRecommendation(baseline []assistantwire.UIPlacementBucket, choices ...assistantwire.UIPlacementEntryChoices) assistantwire.UIPlacementRecommendation {
	rec := assistantwire.UIPlacementRecommendation{Baseline: baseline}
	for _, choice := range choices {
		choice.Slots = sortedChoices(choice.Slots)
		choice.Variants = sortedChoices(choice.Variants)
		choice.Visibilities = sortedChoices(choice.Visibilities)
		rec.EntryChoices = append(rec.EntryChoices, choice)
	}
	slices.SortFunc(rec.EntryChoices, func(left, right assistantwire.UIPlacementEntryChoices) int {
		return cmp.Or(cmp.Compare(left.Scope, right.Scope), cmp.Compare(left.RegionID, right.RegionID), cmp.Compare(left.ID, right.ID))
	})
	return rec
}

// WithDigest sorts indent choices and computes the SHA-256 recommendation digest.
func WithDigest(rec assistantwire.UIPlacementRecommendation) assistantwire.UIPlacementRecommendation {
	rec.IndentChoices = slices.Clone(rec.IndentChoices)
	slices.SortFunc(rec.IndentChoices, func(left, right assistantwire.UIPlacementIndentChoices) int {
		return cmp.Or(cmp.Compare(left.Scope, right.Scope), cmp.Compare(left.RegionID, right.RegionID))
	})
	encoded, _ := json.Marshal(rec)
	digest := sha256.Sum256(encoded)
	rec.Digest = hex.EncodeToString(digest[:])
	return rec
}

func sortedChoices[Choice ~string](values []Choice) []Choice {
	result := slices.Clone(values)
	slices.Sort(result)
	return result
}

// UpgradeBaseline freezes the last known default for the migrated Web conversation action. Start page,
// sidebar, Overview and phone tabs stay in their original setting. The retired home layout is outside this contract.
func UpgradeBaseline() []assistantwire.UIPlacementBucket {
	task := assistantwire.UIPlacementEntry{ID: ConversationTasks}
	regular := task
	regular.Binding = &assistantwire.UIPlacementBinding{Hosts: []string{"web"}}
	regular.Visibility = assistantwire.UIPlacementVisibilityPinned
	task.Visibility = assistantwire.UIPlacementVisibilityMore
	return []assistantwire.UIPlacementBucket{
		{Scope: "global", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{regular}},
		{Scope: "compact", RegionID: ConversationHeader, Entries: []assistantwire.UIPlacementEntry{task}},
	}
}

// BackgroundActivityChoice returns the global two-state choice for core/message.background-activity.
func BackgroundActivityChoice() assistantwire.UIPlacementEntryChoices {
	return assistantwire.UIPlacementEntryChoices{
		Scope:        "global",
		RegionID:     MessageProcessBlocks,
		ID:           MessageBackgroundActivity,
		Visibilities: []assistantwire.UIPlacementVisibility{hidden, pinned},
	}
}
