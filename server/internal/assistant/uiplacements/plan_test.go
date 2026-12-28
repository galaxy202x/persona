package uiplacements_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

type capturedPlanValue struct {
	vis      opt.Option[uiplacements.Visibility]
	slot     opt.Option[uiplacements.Slot]
	entryVar opt.Option[uiplacements.EntryVariant]
	order    []uiplacements.Key
	limit    opt.Option[uiplacements.Limit]
	variant  opt.Option[uiplacements.Label]
	indent   opt.Option[uiplacements.Indent]
}

func (v *capturedPlanValue) VisitPlanPresentation(vis opt.Option[uiplacements.Visibility], slot opt.Option[uiplacements.Slot], ev opt.Option[uiplacements.EntryVariant]) {
	v.vis = vis
	v.slot = slot
	v.entryVar = ev
}

func (v *capturedPlanValue) VisitPlanOrder(id uiplacements.Key) {
	v.order = append(v.order, id)
}

func (v *capturedPlanValue) VisitPlanStyle(limit opt.Option[uiplacements.Limit], variant opt.Option[uiplacements.Label], indent opt.Option[uiplacements.Indent]) {
	v.limit = limit
	v.variant = variant
	v.indent = indent
}

type capturedChange struct {
	key        uiplacements.PlanKey
	region     uiplacements.Key
	entry      opt.Option[uiplacements.Key]
	leaf       uiplacements.Leaf
	writeScope uiplacements.Scope
	state      uiplacements.PlanState
	current    capturedPlanValue
	target     capturedPlanValue
}

func (c *capturedChange) VisitPlanChangeMeta(key uiplacements.PlanKey, region uiplacements.Key, entry opt.Option[uiplacements.Key], leaf uiplacements.Leaf) {
	c.key = key
	c.region = region
	c.entry = entry
	c.leaf = leaf
}

func (c *capturedChange) VisitPlanChangeEffect(writeScope uiplacements.Scope, state uiplacements.PlanState, current, target uiplacements.PlanValue) {
	c.writeScope = writeScope
	c.state = state
	current.Accept(&c.current)
	target.Accept(&c.target)
}

type capturedTimelineChange struct {
	key        uiplacements.PlanKey
	class      uiplacements.TimelineClass
	writeScope uiplacements.Scope
	state      uiplacements.PlanState
	current    opt.Option[uiplacements.TimelinePosition]
	target     uiplacements.TimelinePosition
}

func (c *capturedTimelineChange) VisitTimelinePlanChangeMeta(key uiplacements.PlanKey, class uiplacements.TimelineClass) {
	c.key = key
	c.class = class
}

func (c *capturedTimelineChange) VisitTimelinePlanChangeEffect(writeScope uiplacements.Scope, state uiplacements.PlanState, current opt.Option[uiplacements.TimelinePosition], target uiplacements.TimelinePosition) {
	c.writeScope = writeScope
	c.state = state
	c.current = current
	c.target = target
}

type capturedPlan struct {
	revision        uiplacements.Revision
	scope           uiplacements.Scope
	digest          uiplacements.PlanDigest
	changes         []capturedChange
	timelineChanges []capturedTimelineChange
}

func (p *capturedPlan) VisitPlanHeader(_ uiplacements.Owner, rev uiplacements.Revision, scope uiplacements.Scope, _ uiplacements.PlanSource) {
	p.revision = rev
	p.scope = scope
}

func (p *capturedPlan) VisitPlanDigest(d uiplacements.PlanDigest) {
	p.digest = d
}

func (p *capturedPlan) VisitPlanChange(change uiplacements.PlanChange) {
	var c capturedChange
	change.Accept(&c)
	p.changes = append(p.changes, c)
}

func (p *capturedPlan) VisitPlanTimelineChange(change uiplacements.TimelinePlanChange) {
	var c capturedTimelineChange
	change.Accept(&c)
	p.timelineChanges = append(p.timelineChanges, c)
}

func (p capturedPlan) findTimeline(t *testing.T, rawKey string) (capturedTimelineChange, bool) {
	t.Helper()
	want := domaintest.Ok(t, uiplacements.ParsePlanKey(rawKey))
	for _, c := range p.timelineChanges {
		if c.key == want {
			return c, true
		}
	}
	return capturedTimelineChange{}, false
}

func readPlan(plan uiplacements.Plan) capturedPlan {
	var out capturedPlan
	plan.Accept(&out)
	return out
}

func (p capturedPlan) find(t *testing.T, rawKey string) (capturedChange, bool) {
	t.Helper()
	want := domaintest.Ok(t, uiplacements.ParsePlanKey(rawKey))
	for _, c := range p.changes {
		if c.key == want {
			return c, true
		}
	}
	return capturedChange{}, false
}

type capturedApplied struct {
	layout uiplacements.Layout
	scopes []uiplacements.Scope
	preset opt.Option[uiplacements.Label]
}

func (a *capturedApplied) VisitAppliedLayout(l uiplacements.Layout)            { a.layout = l }
func (a *capturedApplied) VisitAppliedScope(s uiplacements.Scope)              { a.scopes = append(a.scopes, s) }
func (a *capturedApplied) VisitAppliedPreset(p opt.Option[uiplacements.Label]) { a.preset = p }

func readApplied(applied uiplacements.AppliedPlan) capturedApplied {
	var out capturedApplied
	applied.Accept(&out)
	return out
}

type sheetCollector struct {
	buckets []bucketView
}

type bucketView struct {
	scope   uiplacements.Scope
	region  uiplacements.Key
	limit   opt.Option[uiplacements.Limit]
	variant opt.Option[uiplacements.Label]
	order   []uiplacements.Key
	entries []entryView
}

type entryView struct {
	id         uiplacements.Key
	bound      bool
	group      uiplacements.Label
	hosts      []uiplacements.Label
	visibility opt.Option[uiplacements.Visibility]
	slot       opt.Option[uiplacements.Slot]
	variant    opt.Option[uiplacements.EntryVariant]
}

func (s *sheetCollector) VisitBucket(b uiplacements.Bucket) {
	var bv bucketView
	b.Accept(&bv)
	s.buckets = append(s.buckets, bv)
}

func (b *bucketView) VisitLocation(scope uiplacements.Scope, region uiplacements.Key) {
	b.scope, b.region = scope, region
}

func (b *bucketView) VisitStyle(limit opt.Option[uiplacements.Limit], variant opt.Option[uiplacements.Label]) {
	b.limit = limit
	b.variant = variant
}

func (b *bucketView) VisitIndent(_ opt.Option[uiplacements.HeadingUnits], _ opt.Option[uiplacements.RowUnits], _ uiplacements.IndentAnchor) {
}

func (b *bucketView) VisitEntry(e uiplacements.Entry) {
	var ev entryView
	e.Accept(&ev)
	b.entries = append(b.entries, ev)
}

func (b *bucketView) VisitOrder(id uiplacements.Key) { b.order = append(b.order, id) }

func (e *entryView) VisitEntry(id uiplacements.Key, binding opt.Option[uiplacements.Binding]) {
	e.id = id
	binding.Match(func(b uiplacements.Binding) {
		e.bound = true
		b.Accept(e)
	}, func() {})
}

func (e *entryView) VisitPresentation(vis opt.Option[uiplacements.Visibility], slot opt.Option[uiplacements.Slot], variant opt.Option[uiplacements.EntryVariant]) {
	e.visibility = vis
	e.slot = slot
	e.variant = variant
}

func (e *entryView) VisitGroup(g uiplacements.Label) { e.group = g }
func (e *entryView) VisitHost(h uiplacements.Label)  { e.hosts = append(e.hosts, h) }

type layoutSnapshot struct {
	revision  uiplacements.Revision
	baseline  []bucketView
	overrides []bucketView
}

func (l *layoutSnapshot) VisitLayout(_ uiplacements.Owner, rev uiplacements.Revision, base, over uiplacements.Sheet) {
	l.revision = rev
	var bc, oc sheetCollector
	base.Accept(&bc)
	over.Accept(&oc)
	l.baseline, l.overrides = bc.buckets, oc.buckets
}

func inspectLayout(l uiplacements.Layout) layoutSnapshot {
	var snap layoutSnapshot
	l.Accept(&snap)
	return snap
}

type resolvedEntryCap struct {
	id         uiplacements.Key
	source     uiplacements.ResolvedSource
	visibility opt.Option[uiplacements.Visibility]
	slot       opt.Option[uiplacements.Slot]
	variant    opt.Option[uiplacements.EntryVariant]
}

func (e *resolvedEntryCap) VisitResolvedEntry(id uiplacements.Key, source uiplacements.ResolvedSource) {
	e.id = id
	e.source = source
}

func (e *resolvedEntryCap) VisitResolvedPresentation(vis opt.Option[uiplacements.Visibility], slot opt.Option[uiplacements.Slot], variant opt.Option[uiplacements.EntryVariant]) {
	e.visibility = vis
	e.slot = slot
	e.variant = variant
}

type resolvedBucketCap struct {
	scope   uiplacements.Scope
	region  uiplacements.Key
	mount   opt.Option[uiplacements.Label]
	limit   opt.Option[uiplacements.Limit]
	variant opt.Option[uiplacements.Label]
	entries []resolvedEntryCap
}

func (b *resolvedBucketCap) VisitResolvedTarget(scope uiplacements.Scope, region uiplacements.Key, mount opt.Option[uiplacements.Label], _ uiplacements.CountRule) {
	b.scope, b.region, b.mount = scope, region, mount
}

func (b *resolvedBucketCap) VisitResolvedStyle(limit opt.Option[uiplacements.Limit], variant opt.Option[uiplacements.Label]) {
	b.limit, b.variant = limit, variant
}

func (b *resolvedBucketCap) VisitResolvedIndent(_ opt.Option[uiplacements.HeadingUnits], _ opt.Option[uiplacements.RowUnits], _ uiplacements.IndentAnchor) {
}

func (b *resolvedBucketCap) VisitResolvedEntryItem(entry uiplacements.ResolvedEntry) {
	var ec resolvedEntryCap
	entry.Accept(&ec)
	b.entries = append(b.entries, ec)
}

type resolvedViewCap struct {
	buckets []resolvedBucketCap
}

func (v *resolvedViewCap) VisitResolvedBucket(bucket uiplacements.ResolvedBucket) {
	var bc resolvedBucketCap
	bucket.Accept(&bc)
	v.buckets = append(v.buckets, bc)
}

func resolveBuckets(t *testing.T, layout uiplacements.Layout, rec uiplacements.Recommendation, released uiplacements.ReleasedCatalog, host string) []resolvedBucketCap {
	t.Helper()
	parsedHost := domaintest.Ok(t, uiplacements.ParseHost(host))
	view := domaintest.Ok(t, uiplacements.Resolve(layout, rec, released, parsedHost))
	var cap resolvedViewCap
	view.Accept(&cap)
	return cap.buckets
}

func projectBucket(t *testing.T, l uiplacements.Layout, rec uiplacements.Recommendation, scope, region string) bucketView {
	t.Helper()
	wantScope := uiplacements.ParseScope(scope)
	wantRegion := mustKey(t, region)
	sheet := domaintest.Ok(t, uiplacements.Project(l, rec, wantScope))
	var col sheetCollector
	sheet.Accept(&col)
	for _, b := range col.buckets {
		if b.scope == wantScope && b.region == wantRegion {
			return b
		}
	}
	return bucketView{}
}

func mustKey(t *testing.T, raw string) uiplacements.Key {
	t.Helper()
	return domaintest.Ok(t, uiplacements.ParseKey(raw))
}

func boundEntry(t *testing.T, id, vis, group string, hosts ...string) uiplacements.Entry {
	t.Helper()
	hostLabels := make([]uiplacements.Label, 0, len(hosts))
	for _, h := range hosts {
		hostLabels = append(hostLabels, uiplacements.ParseLabel(h))
	}
	var visOpt opt.Option[uiplacements.Visibility]
	if vis != "" {
		visOpt = opt.Some(uiplacements.ParseVisibility(vis))
	}
	return uiplacements.NewEntry(
		mustKey(t, id),
		opt.Some(uiplacements.NewBinding(uiplacements.ParseLabel(group), hostLabels)),
		uiplacements.NewEntryPresentation(visOpt, opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()),
	)
}

func unboundEntry(t *testing.T, id, vis string) uiplacements.Entry {
	t.Helper()
	var visOpt opt.Option[uiplacements.Visibility]
	if vis != "" {
		visOpt = opt.Some(uiplacements.ParseVisibility(vis))
	}
	return uiplacements.NewEntry(
		mustKey(t, id),
		opt.None[uiplacements.Binding](),
		uiplacements.NewEntryPresentation(visOpt, opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()),
	)
}

func mustBucket(t *testing.T, scope, region string, entries []uiplacements.Entry, order []uiplacements.Key, style uiplacements.Style) uiplacements.Bucket {
	t.Helper()
	return domaintest.Ok(t, uiplacements.RestoreBucket(
		uiplacements.NewLocation(uiplacements.ParseScope(scope), mustKey(t, region)),
		entries, order, style,
	))
}

func mustSheet(t *testing.T, buckets ...uiplacements.Bucket) uiplacements.Sheet {
	t.Helper()
	return domaintest.Ok(t, uiplacements.RestoreSheet(buckets))
}

func mustReleasedEntry(t *testing.T, id, vis string) uiplacements.ReleasedEntry {
	t.Helper()
	return domaintest.Ok(t, uiplacements.NewReleasedEntry(
		mustKey(t, id),
		uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility(vis)), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()),
	))
}

// TestPlanCurrentValuesMatchResolve proves that for the same layout and ReleasedCatalog, every planned change's
// "current" value matches uiplacements.Resolve 1:1 across released, adopted, override, dormant (unbound), mount,
// style, and order layers.
func TestPlanCurrentValuesMatchResolve(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))
	region := "core/agents.history-actions"
	regionKey := mustKey(t, region)
	webRegular := uiplacements.ParseScope("web:regular")
	loc := uiplacements.NewLocation(webRegular, regionKey)

	idReleased := "core/agents.released-only"
	idAdopted := "core/agents.adopted-item"
	idOverride := "core/agents.override-item"
	idDormant := "core/agents.dormant-item"
	idSame := "core/agents.same-as-released"

	limit2 := domaintest.Ok(t, uiplacements.ParseLimit(2))
	limit4 := domaintest.Ok(t, uiplacements.ParseLimit(4))
	var emptyIndent uiplacements.Indent
	var emptyStyle uiplacements.Style
	var emptyChoices uiplacements.Choices
	overflow := domaintest.Ok(t, uiplacements.ParseCountRule("overflow"))

	// Canonical unmounted released region plus a mount-specific deviation (context_menu) that must not shadow planning.
	canonicalTarget := domaintest.Ok(t, uiplacements.NewReleasedTarget(loc, opt.None[uiplacements.Label](), overflow))
	canonicalRegion := domaintest.Ok(t, uiplacements.RestoreReleasedRegion(
		canonicalTarget,
		uiplacements.NewStyle(opt.Some(limit2), opt.Some(uiplacements.ParseLabel("compact")), emptyIndent),
		[]uiplacements.ReleasedEntry{
			mustReleasedEntry(t, idReleased, "pinned"),
			mustReleasedEntry(t, idAdopted, "pinned"),
			mustReleasedEntry(t, idOverride, "pinned"),
			mustReleasedEntry(t, idDormant, "pinned"),
			mustReleasedEntry(t, idSame, "more"),
		},
	))
	mountTarget := domaintest.Ok(t, uiplacements.NewReleasedTarget(loc, opt.Some(uiplacements.ParseLabel("context_menu")), overflow))
	mountRegion := domaintest.Ok(t, uiplacements.RestoreReleasedRegion(
		mountTarget,
		emptyStyle,
		[]uiplacements.ReleasedEntry{
			mustReleasedEntry(t, idReleased, "hidden"),
		},
	))
	releasedCatalog := domaintest.Ok(t, uiplacements.RestoreReleasedCatalog([]uiplacements.ReleasedRegion{canonicalRegion, mountRegion}))

	// Layout: idAdopted accepted as "more"; idOverride accepted with explicit override "hidden";
	// idDormant has an unbound override "hidden" (must stay inactive in Resolve and current);
	// idReleased and idSame are unadopted.
	baseSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, idAdopted, "more", "", "web"),
		boundEntry(t, idOverride, "pinned", "", "web"),
	}, nil, emptyStyle))
	overSheet := mustSheet(t, mustBucket(t, "web:regular", region, []uiplacements.Entry{
		unboundEntry(t, idOverride, "hidden"),
		unboundEntry(t, idDormant, "hidden"),
	}, nil, emptyStyle))
	layout := uiplacements.NewLayout(owner, rev, baseSheet, overSheet)

	// Recommendation swaps adopted order [idOverride, idAdopted], changes visibilities/limit/variant, leaves idSame unchanged.
	recSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, idOverride, "pinned", "", "web"),
		boundEntry(t, idAdopted, "pinned", "", "web"),
		boundEntry(t, idReleased, "more", "", "web"),
		boundEntry(t, idDormant, "more", "", "web"),
		boundEntry(t, idSame, "more", "", "web"),
	}, nil, uiplacements.NewStyle(opt.Some(limit4), opt.Some(uiplacements.ParseLabel("standard")), emptyIndent)))
	rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices)

	// Compute both Resolve and ProjectPlan on the exact same layout, recommendation, and ReleasedCatalog.
	resolvedList := resolveBuckets(t, layout, rec, releasedCatalog, "web")
	var canonicalResolved resolvedBucketCap
	for _, b := range resolvedList {
		if b.scope == webRegular && b.region == regionKey && b.mount.IsNone() {
			canonicalResolved = b
		}
	}
	resolvedByID := make(map[uiplacements.Key]resolvedEntryCap, len(canonicalResolved.entries))
	for _, e := range canonicalResolved.entries {
		resolvedByID[e.id] = e
	}

	input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())
	plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, releasedCatalog, input)))

	// Unadopted entry matching released behavior must produce no change.
	if _, found := plan.find(t, region+":"+idSame+":binding"); found {
		t.Fatalf("unadopted entry matching released behavior must not emit a change")
	}

	// Verify EVERY planned change's current value equals Resolve's canonical unmounted bucket 1:1.
	for _, change := range plan.changes {
		switch change.leaf {
		case uiplacements.ParseLeaf("binding"), uiplacements.ParseLeaf("visibility"):
			var id uiplacements.Key
			change.entry.Match(func(k uiplacements.Key) { id = k }, func() { t.Fatalf("missing entry key") })
			gotResolved, ok := resolvedByID[id]
			if !ok {
				t.Fatalf("planned entry not found in resolved bucket")
			}
			if change.current.vis != gotResolved.visibility {
				t.Fatalf("plan current visibility != resolved visibility for entry")
			}
		case uiplacements.ParseLeaf("limit"):
			if change.current.limit != canonicalResolved.limit {
				t.Fatalf("plan current limit != resolved limit")
			}
		case uiplacements.ParseLeaf("variant"):
			if change.current.variant != canonicalResolved.variant {
				t.Fatalf("plan current variant != resolved variant")
			}
		case uiplacements.ParseLeaf("order"):
			// Accepted entries in canonicalResolved.entries must appear in exact same order as plan current.order.
			var acceptedInResolved []uiplacements.Key
			for _, e := range canonicalResolved.entries {
				if e.id == mustKey(t, idAdopted) || e.id == mustKey(t, idOverride) {
					acceptedInResolved = append(acceptedInResolved, e.id)
				}
			}
			if !slices.Equal(change.current.order, acceptedInResolved) {
				t.Fatalf("plan current order != resolved accepted order")
			}
		}
	}

	// Specifically confirm dormant entry kept its released visibility (not the inactive unbound override) and state=dormant.
	dormantChange, ok := plan.find(t, region+":"+idDormant+":binding")
	if !ok || dormantChange.state != uiplacements.PlanStateDormant() || dormantChange.current.vis != opt.Some(uiplacements.ParseVisibility("pinned")) {
		t.Fatalf("dormant change must match resolved released visibility with state=dormant")
	}
	// Specifically confirm mount-specific context_menu (hidden) did not shadow canonical unmounted released (pinned).
	relChange, ok := plan.find(t, region+":"+idReleased+":binding")
	if !ok || relChange.state != uiplacements.PlanStateNew() || relChange.current.vis != opt.Some(uiplacements.ParseVisibility("pinned")) {
		t.Fatalf("released-only change must use canonical unmounted released visibility")
	}
}

func mustReleasedRegions(t *testing.T, scopes []string, regions ...string) uiplacements.ReleasedCatalog {
	t.Helper()
	rule := domaintest.Ok(t, uiplacements.ParseCountRule("overflow"))
	var emptyStyle uiplacements.Style
	var list []uiplacements.ReleasedRegion
	for _, sc := range scopes {
		for _, r := range regions {
			target := domaintest.Ok(t, uiplacements.NewReleasedTarget(
				uiplacements.NewLocation(uiplacements.ParseScope(sc), mustKey(t, r)),
				opt.None[uiplacements.Label](),
				rule,
			))
			list = append(list, domaintest.Ok(t, uiplacements.RestoreReleasedRegion(target, emptyStyle, nil)))
		}
	}
	return domaintest.Ok(t, uiplacements.RestoreReleasedCatalog(list))
}

func TestPlanDigestBindsAllInputsAndEffects(t *testing.T) {
	owner1 := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub-a", "mgr-a"))
	owner2 := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub-b", "mgr-a"))
	rev1 := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	rev2 := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest1 := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))
	recDigest2 := domaintest.Ok(t, uiplacements.ParseDigest("rec-2"))

	region := "core/conversation.header"
	itemA := "core/conversation.files"
	itemB := "core/conversation.new-chat"
	var emptyStyle uiplacements.Style
	emptyReleased := mustReleasedRegions(t, []string{"web:regular", "web:compact"}, region)

	baseSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, itemA, "pinned", "", "web", "ios"),
		boundEntry(t, itemB, "pinned", "", "web", "ios"),
	}, nil, emptyStyle))
	recSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, itemA, "more", "", "web", "ios"),
		boundEntry(t, itemB, "pinned", "", "web", "ios"),
	}, nil, emptyStyle))
	presetSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		unboundEntry(t, itemA, "hidden"),
	}, nil, emptyStyle))

	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	preset1 := domaintest.Ok(t, uiplacements.NewPreset(uiplacements.ParseLabel("compact_focus"), presetSheet, nil))
	preset2 := domaintest.Ok(t, uiplacements.NewPreset(uiplacements.ParseLabel("alt_focus"), presetSheet, nil))
	catalog := domaintest.Ok(t, uiplacements.NewPlanCatalog([]uiplacements.Preset{preset1, preset2}, nil))

	layout1 := uiplacements.NewLayout(owner1, rev1, baseSheet, emptySheet)
	rec1 := uiplacements.NewRecommendation(recDigest1, recSheet, emptyChoices)
	webRegular := uiplacements.ParseScope("web:regular")
	webCompact := uiplacements.ParseScope("web:compact")
	foldIn := domaintest.Ok(t, uiplacements.ParseTimelinePosition("inside"))
	foldOut := domaintest.Ok(t, uiplacements.ParseTimelinePosition("outside"))

	baseInput := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)
	pBase := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout1, rec1, emptyReleased, baseInput)))
	var zeroDigest uiplacements.PlanDigest
	if pBase.digest == zeroDigest {
		t.Fatalf("expected non-zero plan digest")
	}
	pRepeat := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout1, rec1, emptyReleased, baseInput)))
	if pBase.digest != pRepeat.digest {
		t.Fatalf("plan digest is not deterministic")
	}

	variants := []struct {
		name   string
		layout uiplacements.Layout
		rec    uiplacements.Recommendation
		input  uiplacements.PlanInput
	}{
		{"different owner", uiplacements.NewLayout(owner2, rev1, baseSheet, emptySheet), rec1, baseInput},
		{"different revision", uiplacements.NewLayout(owner1, rev2, baseSheet, emptySheet), rec1, baseInput},
		{"different recommendation digest", layout1, uiplacements.NewRecommendation(recDigest2, recSheet, emptyChoices), baseInput},
		{"different scope", layout1, rec1, uiplacements.NewPlanInput(webCompact, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)},
		{"entry presentation view", layout1, rec1, uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithEntryPresentation(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)},
		{"composer slots view", layout1, rec1, uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithEntryPresentation().WithComposerSlots(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)},
		{"timeline view", layout1, rec1, uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithTimeline(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)},
		{"legacy fold inside", layout1, rec1, uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.Some(foldIn)).WithCatalog(catalog)},
		{"legacy fold outside", layout1, rec1, uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.Some(foldOut)).WithCatalog(catalog)},
		{"preset compact_focus", layout1, rec1, uiplacements.NewPlanInput(webRegular, domaintest.Ok(t, uiplacements.NewPresetSource(uiplacements.ParseLabel("compact_focus"))), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)},
		{"preset alt_focus", layout1, rec1, uiplacements.NewPlanInput(webRegular, domaintest.Ok(t, uiplacements.NewPresetSource(uiplacements.ParseLabel("alt_focus"))), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)},
	}

	seen := map[uiplacements.PlanDigest]string{pBase.digest: "base"}
	for _, tc := range variants {
		got := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(tc.layout, tc.rec, emptyReleased, tc.input)))
		if prev, dup := seen[got.digest]; dup {
			t.Errorf("digest collision between %q and %q", prev, tc.name)
		}
		seen[got.digest] = tc.name
	}
}

func TestPlanRegionOrderInGroupPermutationAndProtection(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	fresh := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))

	region := "core/composer.actions"
	aKey := "core/composer.a"
	bKey := "core/composer.b"
	cKey := "core/composer.c"
	dKey := "core/composer.d"
	protKey := "core/composer.protected-x"
	lockKey := "core/composer.vis-locked"
	unkKey := "core/composer.unknown-future"
	unadoptedKey := "core/composer.unadopted"

	slotLeft := domaintest.Ok(t, uiplacements.ParseSlot("in-composer-left"))
	slotRight := domaintest.Ok(t, uiplacements.ParseSlot("in-composer-right"))
	webHost := uiplacements.ParseLabel("web")
	var emptyLabel uiplacements.Label
	mkSlotted := func(id, vis string, slot uiplacements.Slot) uiplacements.Entry {
		return uiplacements.NewEntry(
			mustKey(t, id),
			opt.Some(uiplacements.NewBinding(emptyLabel, []uiplacements.Label{webHost})),
			uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility(vis)), opt.Some(slot), opt.None[uiplacements.EntryVariant]()),
		)
	}

	var emptyStyle uiplacements.Style
	emptyReleased := mustReleasedRegions(t, []string{"web:regular"}, region)
	baseSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		mkSlotted(aKey, "pinned", slotLeft),
		boundEntry(t, unkKey, "pinned", "", "web"),
		mkSlotted(cKey, "pinned", slotRight),
		mkSlotted(lockKey, "pinned", slotLeft),
		mkSlotted(protKey, "pinned", slotLeft),
		mkSlotted(bKey, "pinned", slotLeft),
		mkSlotted(dKey, "pinned", slotRight),
	}, nil, emptyStyle))

	recSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		mkSlotted(bKey, "pinned", slotLeft),
		mkSlotted(dKey, "pinned", slotRight),
		mkSlotted(aKey, "pinned", slotLeft),
		mkSlotted(cKey, "pinned", slotRight),
		mkSlotted(lockKey, "hidden", slotLeft),
		mkSlotted(protKey, "hidden", slotLeft),
		mkSlotted(unadoptedKey, "more", slotLeft),
	}, nil, emptyStyle))

	webRegular := uiplacements.ParseScope("web:regular")
	loc := uiplacements.NewLocation(webRegular, mustKey(t, region))
	rules := []uiplacements.PlanEntryRule{
		domaintest.Ok(t, uiplacements.NewPlanEntryRule(uiplacements.NewTarget(loc, opt.Some(mustKey(t, protKey))), uiplacements.PlanEntryPolicyProtected())),
		domaintest.Ok(t, uiplacements.NewPlanEntryRule(uiplacements.NewTarget(loc, opt.Some(mustKey(t, lockKey))), uiplacements.PlanEntryPolicyVisibilityLocked())),
	}
	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	catalog := domaintest.Ok(t, uiplacements.NewPlanCatalog(nil, rules))
	layout := uiplacements.NewLayout(owner, rev, baseSheet, emptySheet)
	rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices)

	input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithEntryPresentation(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)
	plan := domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, emptyReleased, input))
	cp := readPlan(plan)

	if _, found := cp.find(t, region+":"+protKey+":visibility"); found {
		t.Fatalf("protected entry must not emit a visibility change")
	}
	if _, found := cp.find(t, region+":"+lockKey+":visibility"); found {
		t.Fatalf("visibility-locked entry must not emit a visibility change")
	}
	orderChange, ok := cp.find(t, region+"::order")
	if !ok {
		t.Fatalf("expected single region order change %s::order", region)
	}
	if !orderChange.entry.IsNone() || orderChange.state != uiplacements.PlanStateUpdate() || orderChange.writeScope != webRegular {
		t.Fatalf("unexpected order change metadata")
	}
	wantAcceptedBefore := []uiplacements.Key{mustKey(t, aKey), mustKey(t, cKey), mustKey(t, lockKey), mustKey(t, protKey), mustKey(t, bKey), mustKey(t, dKey)}
	wantAcceptedAfter := []uiplacements.Key{mustKey(t, bKey), mustKey(t, dKey), mustKey(t, aKey), mustKey(t, protKey), mustKey(t, lockKey), mustKey(t, cKey)}
	if !slices.Equal(orderChange.current.order, wantAcceptedBefore) {
		t.Fatalf("current order mismatch")
	}
	if !slices.Equal(orderChange.target.order, wantAcceptedAfter) {
		t.Fatalf("target order mismatch")
	}

	unadoptedChange, ok := cp.find(t, region+":"+unadoptedKey+":binding")
	if !ok {
		t.Fatalf("expected unadopted binding change")
	}
	selOnlyBind := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{unadoptedChange.key}))
	appliedUnselected := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, emptyReleased,
		uiplacements.NewApplyPlanRequest(owner, rev, cp.digest, input).WithSelected(selOnlyBind).WithFreshRevision(fresh)))
	effUnselected := projectBucket(t, readApplied(appliedUnselected).layout, rec, "web:regular", region)
	var gotIDs []uiplacements.Key
	for _, e := range effUnselected.entries {
		gotIDs = append(gotIDs, e.id)
	}
	if !slices.Equal(gotIDs[:len(wantAcceptedBefore)], wantAcceptedBefore) {
		t.Fatalf("unselected order changed")
	}

	selOrder := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{orderChange.key}))
	appliedOrder := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, emptyReleased,
		uiplacements.NewApplyPlanRequest(owner, rev, cp.digest, input).WithSelected(selOrder).WithFreshRevision(fresh)))
	if !appliedOrder.IsChanged() {
		t.Fatalf("expected order apply to change layout")
	}
	nextLayout := readApplied(appliedOrder).layout
	effAfter := projectBucket(t, nextLayout, rec, "web:regular", region)
	gotIDs = nil
	for _, e := range effAfter.entries {
		gotIDs = append(gotIDs, e.id)
	}
	if !slices.Equal(gotIDs, wantAcceptedAfter) {
		t.Fatalf("applied accepted order mismatch")
	}
	regionKey := mustKey(t, region)
	for _, b := range inspectLayout(nextLayout).baseline {
		if b.scope == webRegular && b.region == regionKey {
			if slices.Contains(b.order, mustKey(t, unkKey)) || slices.Contains(b.order, mustKey(t, protKey)) || slices.Contains(b.order, mustKey(t, unadoptedKey)) {
				t.Fatalf("non-participant leaked into baseline order")
			}
		}
	}
	nextPlan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(nextLayout, rec, emptyReleased, input)))
	if _, stillHasOrder := nextPlan.find(t, region+"::order"); stillHasOrder {
		t.Fatalf("order change remained after apply")
	}
}

// TestPlanScopeRules41353_41420_41474 turns the three historical Web scope/dormant bugs into server domain tests.
func TestPlanScopeRules41353_41420_41474(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	fresh := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))
	region := "core/navigation.sidebar-conversations"
	regionKey := mustKey(t, region)
	createBtn := "core/navigation.conversation-create"
	createKey := mustKey(t, createBtn)
	pinned := opt.Some(uiplacements.ParseVisibility("pinned"))
	hidden := opt.Some(uiplacements.ParseVisibility("hidden"))
	globalScope := uiplacements.ParseScope("global")
	webRegular := uiplacements.ParseScope("web:regular")
	var emptyStyle uiplacements.Style
	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	emptyReleased := mustReleasedRegions(t, []string{"web:regular"}, region)

	recSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, createBtn, "pinned", "", "web", "ios"),
	}, nil, emptyStyle))
	rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices)
	input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())

	t.Run("41353 exact-scope dormant hidden override stays dormant until selected and then projects pinned", func(t *testing.T) {
		overSheet := mustSheet(t, mustBucket(t, "web:regular", region, []uiplacements.Entry{
			unboundEntry(t, createBtn, "hidden"),
		}, nil, emptyStyle))
		layout := uiplacements.NewLayout(owner, rev, emptySheet, overSheet)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, emptyReleased, input)))
		change, ok := plan.find(t, region+":"+createBtn+":binding")
		if !ok {
			t.Fatalf("expected dormant binding change")
		}
		if change.state != uiplacements.PlanStateDormant() || !change.current.vis.IsNone() || change.target.vis != pinned || change.writeScope != webRegular {
			t.Fatalf("unexpected 41353 change")
		}
		sel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{change.key}))
		applied := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, emptyReleased,
			uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
		next := readApplied(applied).layout
		eff := projectBucket(t, next, rec, "web:regular", region)
		if len(eff.entries) != 1 || eff.entries[0].visibility != pinned {
			t.Fatalf("expected pinned after 41353 apply")
		}
		for _, b := range inspectLayout(next).overrides {
			if b.scope == webRegular && b.region == regionKey {
				for _, e := range b.entries {
					if e.id == createKey && !e.visibility.IsNone() {
						t.Fatalf("expected exact override cleared")
					}
				}
			}
		}
	})

	t.Run("41420 ancestor dormant hidden override writes selected-scope override and never mutates global", func(t *testing.T) {
		overSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
			unboundEntry(t, createBtn, "hidden"),
		}, nil, emptyStyle))
		layout := uiplacements.NewLayout(owner, rev, emptySheet, overSheet)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, emptyReleased, input)))
		change, ok := plan.find(t, region+":"+createBtn+":binding")
		if !ok {
			t.Fatalf("expected dormant binding change")
		}
		if change.state != uiplacements.PlanStateDormant() || !change.current.vis.IsNone() || change.target.vis != pinned || change.writeScope != webRegular {
			t.Fatalf("unexpected 41420 change")
		}
		sel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{change.key}))
		applied := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, emptyReleased,
			uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
		res := readApplied(applied)
		if !slices.Equal(res.scopes, []uiplacements.Scope{webRegular}) {
			t.Fatalf("expected only web:regular in written scopes")
		}
		effWeb := projectBucket(t, res.layout, rec, "web:regular", region)
		if len(effWeb.entries) != 1 || effWeb.entries[0].visibility != pinned {
			t.Fatalf("expected web:regular pinned")
		}
		effIOS := projectBucket(t, res.layout, rec, "ios:compact", region)
		if len(effIOS.entries) != 0 {
			t.Fatalf("ios:compact must remain unbound")
		}
		var globalStillHidden bool
		for _, b := range inspectLayout(res.layout).overrides {
			if b.scope == globalScope && b.region == regionKey {
				for _, e := range b.entries {
					if e.id == createKey && e.visibility == hidden {
						globalStillHidden = true
					}
				}
			}
		}
		if !globalStillHidden {
			t.Fatalf("global ancestor override must remain untouched")
		}
	})

	t.Run("41474 matching surviving ancestor skips redundant exact-scope visibility override", func(t *testing.T) {
		overSheet := mustSheet(t,
			mustBucket(t, "global", region, []uiplacements.Entry{unboundEntry(t, createBtn, "pinned")}, nil, emptyStyle),
			mustBucket(t, "web:regular", region, []uiplacements.Entry{unboundEntry(t, createBtn, "hidden")}, nil, emptyStyle),
		)
		layout := uiplacements.NewLayout(owner, rev, emptySheet, overSheet)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, emptyReleased, input)))
		change, ok := plan.find(t, region+":"+createBtn+":binding")
		if !ok {
			t.Fatalf("expected dormant binding change")
		}
		sel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{change.key}))
		applied := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, emptyReleased,
			uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
		next := readApplied(applied).layout
		effWeb := projectBucket(t, next, rec, "web:regular", region)
		if len(effWeb.entries) != 1 || effWeb.entries[0].visibility != pinned {
			t.Fatalf("expected web:regular pinned")
		}
		for _, b := range inspectLayout(next).overrides {
			if b.scope == webRegular && b.region == regionKey {
				for _, e := range b.entries {
					if e.id == createKey && !e.visibility.IsNone() {
						t.Fatalf("41474: must not write redundant web:regular override when global already matches pinned")
					}
				}
			}
		}
	})

	t.Run("ancestor order override writes scope-local order override without mutating ancestor", func(t *testing.T) {
		itemA := "core/navigation.item-a"
		itemB := "core/navigation.item-b"
		unknownU := "core/navigation.unknown-u"
		keyA, keyB := mustKey(t, itemA), mustKey(t, itemB)
		base := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
			boundEntry(t, itemA, "pinned", "", "web", "ios"),
			boundEntry(t, unknownU, "pinned", "", "web", "ios"),
			boundEntry(t, itemB, "pinned", "", "web", "ios"),
		}, nil, emptyStyle))
		over := mustSheet(t, mustBucket(t, "global", region, nil, []uiplacements.Key{keyA, keyB}, emptyStyle))
		recOrderSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
			boundEntry(t, itemB, "pinned", "", "web", "ios"),
			boundEntry(t, itemA, "pinned", "", "web", "ios"),
		}, nil, emptyStyle))
		recOrd := uiplacements.NewRecommendation(recDigest, recOrderSheet, emptyChoices)
		layout := uiplacements.NewLayout(owner, rev, base, over)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, recOrd, emptyReleased, input)))
		change, ok := plan.find(t, region+"::order")
		if !ok || change.state != uiplacements.PlanStateOverrides() || change.writeScope != webRegular {
			t.Fatalf("expected overrides order change at web:regular")
		}
		sel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{change.key}))
		applied := domaintest.Ok(t, uiplacements.DecidePlan(layout, recOrd, emptyReleased,
			uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
		next := readApplied(applied).layout
		effWeb := projectBucket(t, next, recOrd, "web:regular", region)
		effIOS := projectBucket(t, next, recOrd, "ios:regular", region)
		if effWeb.entries[0].id != keyB || effWeb.entries[1].id != keyA {
			t.Fatalf("web:regular order want [B, A]")
		}
		if effIOS.entries[0].id != keyA || effIOS.entries[1].id != keyB {
			t.Fatalf("ios:regular order must remain [A, B]")
		}
	})
}

func TestPlanPresetCompactFocusWriteScopesAndLegacyFold(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	fresh := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))

	headerRegion := "core/conversation.header"
	filesID := "core/conversation.files"
	processRegion := "core/message.process-blocks"
	bgID := "core/message.background-activity"

	limit4 := domaintest.Ok(t, uiplacements.ParseLimit(4))
	limit2 := domaintest.Ok(t, uiplacements.ParseLimit(2))
	var emptyIndent uiplacements.Indent
	var emptyStyle uiplacements.Style
	emptyReleased := mustReleasedRegions(t, []string{"web:regular"}, headerRegion, processRegion)

	baseSheet := mustSheet(t,
		mustBucket(t, "global", headerRegion, []uiplacements.Entry{
			boundEntry(t, filesID, "pinned", "", "web", "ios"),
		}, nil, uiplacements.NewStyle(opt.Some(limit4), opt.None[uiplacements.Label](), emptyIndent)),
		mustBucket(t, "global", processRegion, []uiplacements.Entry{
			boundEntry(t, bgID, "hidden", "", "web", "ios"),
		}, nil, emptyStyle),
	)
	presetSheet := mustSheet(t,
		mustBucket(t, "global", headerRegion, []uiplacements.Entry{
			unboundEntry(t, filesID, "more"),
		}, nil, uiplacements.NewStyle(opt.Some(limit2), opt.None[uiplacements.Label](), emptyIndent)),
		mustBucket(t, "global", processRegion, []uiplacements.Entry{
			unboundEntry(t, bgID, "hidden"),
		}, nil, emptyStyle),
	)
	compactFocusLabel := uiplacements.ParseLabel("compact_focus")
	preset := domaintest.Ok(t, uiplacements.NewPreset(
		compactFocusLabel,
		presetSheet,
		[]uiplacements.Key{mustKey(t, bgID)},
	))

	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	catalog := domaintest.Ok(t, uiplacements.NewPlanCatalog([]uiplacements.Preset{preset}, nil))
	catalog = domaintest.Ok(t, catalog.WithLegacyFoldTarget(uiplacements.NewTarget(
		uiplacements.NewLocation(uiplacements.ParseScope("global"), mustKey(t, processRegion)),
		opt.Some(mustKey(t, bgID)),
	)))

	layout := uiplacements.NewLayout(owner, rev, baseSheet, emptySheet)
	rec := uiplacements.NewRecommendation(recDigest, baseSheet, emptyChoices)
	webRegular := uiplacements.ParseScope("web:regular")
	globalScope := uiplacements.ParseScope("global")
	presetSource := domaintest.Ok(t, uiplacements.NewPresetSource(compactFocusLabel))
	foldExpanded := domaintest.Ok(t, uiplacements.ParseTimelinePosition("outside"))
	foldCollapsed := domaintest.Ok(t, uiplacements.ParseTimelinePosition("inside"))

	inputExpanded := uiplacements.NewPlanInput(webRegular, presetSource, uiplacements.NewPlanView(), opt.Some(foldExpanded)).WithCatalog(catalog)
	plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, emptyReleased, inputExpanded)))
	bgChange, ok := plan.find(t, processRegion+":"+bgID+":visibility")
	if !ok {
		t.Fatalf("expected global background-activity change when legacy fold is expanded")
	}
	if bgChange.writeScope != globalScope || bgChange.current.vis != opt.Some(uiplacements.ParseVisibility("pinned")) || bgChange.target.vis != opt.Some(uiplacements.ParseVisibility("hidden")) {
		t.Fatalf("unexpected bg change")
	}
	filesChange, ok := plan.find(t, headerRegion+":"+filesID+":visibility")
	if !ok || filesChange.writeScope != webRegular {
		t.Fatalf("expected web:regular files change")
	}

	inputCollapsed := uiplacements.NewPlanInput(webRegular, presetSource, uiplacements.NewPlanView(), opt.Some(foldCollapsed)).WithCatalog(catalog)
	selBoth := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{filesChange.key, bgChange.key}))
	if got := domaintest.Fails(t, uiplacements.DecidePlan(layout, rec, emptyReleased,
		uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, inputCollapsed).WithSelected(selBoth).WithFreshRevision(fresh))); got != "conflict plan_conflict" {
		t.Fatalf("expected conflict plan_conflict when legacy fold moved, got %q", got)
	}

	selLocal := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{filesChange.key}))
	appliedLocal := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, emptyReleased,
		uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, inputExpanded).WithSelected(selLocal).WithFreshRevision(fresh)))
	if got := readApplied(appliedLocal).scopes; !slices.Equal(got, []uiplacements.Scope{webRegular}) {
		t.Fatalf("expected actual scopes [web:regular]")
	}

	appliedBoth := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, emptyReleased,
		uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, inputExpanded).WithSelected(selBoth).WithFreshRevision(fresh)))
	resBoth := readApplied(appliedBoth)
	if !slices.Equal(resBoth.scopes, []uiplacements.Scope{webRegular, globalScope}) {
		t.Fatalf("expected actual scopes [web:regular global]")
	}
	if resBoth.preset != opt.Some(compactFocusLabel) {
		t.Fatalf("expected preset compact_focus")
	}
}

func TestDecidePlanRejections(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	otherOwner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "other"))
	privateOwner := domaintest.Ok(t, uiplacements.ParseOwner("assistant_private", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	staleRev := domaintest.Ok(t, uiplacements.ParseRevision("rev-0"))
	fresh := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))
	region := "core/conversation.header"
	itemA := "core/conversation.files"
	var emptyStyle uiplacements.Style
	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	emptyReleased := mustReleasedRegions(t, []string{"web:regular"}, region)

	baseSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, itemA, "pinned", "", "web"),
	}, nil, emptyStyle))
	recSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, itemA, "more", "", "web"),
	}, nil, emptyStyle))
	layout := uiplacements.NewLayout(owner, rev, baseSheet, emptySheet)
	rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices)
	webRegular := uiplacements.ParseScope("web:regular")
	input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())
	plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, emptyReleased, input)))
	validKey := plan.changes[0].key
	validSel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{validKey}))
	unknownKey := domaintest.Ok(t, uiplacements.ParsePlanKey("core/conversation.header:core/conversation.missing:visibility"))
	unknownSel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{unknownKey}))
	wrongDigest := domaintest.Ok(t, uiplacements.ParsePlanDigest("0000000000000000000000000000000000000000000000000000000000000000"))

	if got := domaintest.Fails(t, uiplacements.NewPlanSelection(nil)); got != "invalid invalid_operation selected" {
		t.Fatalf("empty selection: got %q", got)
	}
	if got := domaintest.Fails(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{validKey, validKey})); got != "invalid invalid_operation selected" {
		t.Fatalf("duplicate selection: got %q", got)
	}
	if got := domaintest.Fails(t, uiplacements.ParsePlanKey(" ")); got != "invalid invalid_operation selected" {
		t.Fatalf("blank key: got %q", got)
	}

	// Non-single-host scopes (global, compact, regular, unknown host) must fail closed on ProjectPlan.
	for _, nonHostScope := range []string{"global", "compact", "regular", "desktop:regular", "bad:scope:extra"} {
		badInput := uiplacements.NewPlanInput(uiplacements.ParseScope(nonHostScope), uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())
		if got := domaintest.Fails(t, uiplacements.ProjectPlan(layout, rec, emptyReleased, badInput)); got != "invalid invalid_operation scope" {
			t.Fatalf("ProjectPlan scope %q: got %q, want invalid_operation scope", nonHostScope, got)
		}
	}

	cases := []struct {
		name   string
		layout uiplacements.Layout
		req    uiplacements.ApplyPlanRequest
		want   string
	}{
		{
			name:   "owner mismatch",
			layout: layout,
			req:    uiplacements.NewApplyPlanRequest(otherOwner, rev, plan.digest, input).WithSelected(validSel).WithFreshRevision(fresh),
			want:   "refused owner_mismatch",
		},
		{
			name:   "global scope rejected",
			layout: layout,
			req: uiplacements.NewApplyPlanRequest(owner, rev, plan.digest,
				uiplacements.NewPlanInput(uiplacements.ParseScope("global"), uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())).WithSelected(validSel).WithFreshRevision(fresh),
			want: "invalid invalid_operation scope",
		},
		{
			name:   "composer slots without entry presentation",
			layout: layout,
			req: uiplacements.NewApplyPlanRequest(owner, rev, plan.digest,
				uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithComposerSlots(), opt.None[uiplacements.TimelinePosition]())).WithSelected(validSel).WithFreshRevision(fresh),
			want: "invalid invalid_operation view",
		},
		{
			name:   "unknown preset",
			layout: layout,
			req: uiplacements.NewApplyPlanRequest(owner, rev, plan.digest,
				uiplacements.NewPlanInput(webRegular, domaintest.Ok(t, uiplacements.NewPresetSource(uiplacements.ParseLabel("missing"))), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())).WithSelected(validSel).WithFreshRevision(fresh),
			want: "invalid invalid_operation preset",
		},
		{
			name:   "preset on private owner",
			layout: uiplacements.NewLayout(privateOwner, rev, baseSheet, emptySheet),
			req: uiplacements.NewApplyPlanRequest(privateOwner, rev, plan.digest,
				uiplacements.NewPlanInput(webRegular, domaintest.Ok(t, uiplacements.NewPresetSource(uiplacements.ParseLabel("compact_focus"))), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())).WithSelected(validSel).WithFreshRevision(fresh),
			want: "invalid invalid_operation preset",
		},
		{
			name:   "empty selection on request",
			layout: layout,
			req:    uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithFreshRevision(fresh),
			want:   "invalid invalid_operation selected",
		},
		{
			name:   "stale revision",
			layout: layout,
			req:    uiplacements.NewApplyPlanRequest(owner, staleRev, plan.digest, input).WithSelected(validSel).WithFreshRevision(fresh),
			want:   "conflict revision_conflict",
		},
		{
			name:   "stale digest",
			layout: layout,
			req:    uiplacements.NewApplyPlanRequest(owner, rev, wrongDigest, input).WithSelected(validSel).WithFreshRevision(fresh),
			want:   "conflict plan_conflict",
		},
		{
			name:   "unknown selected key",
			layout: layout,
			req:    uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(unknownSel).WithFreshRevision(fresh),
			want:   "conflict plan_conflict",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := domaintest.Fails(t, uiplacements.DecidePlan(tc.layout, rec, emptyReleased, tc.req)); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

type timelineCollector struct {
	positions map[uiplacements.TimelineClass]uiplacements.TimelinePosition
}

func (c *timelineCollector) VisitTimelinePosition(class uiplacements.TimelineClass, pos uiplacements.TimelinePosition, _ uiplacements.Scope) {
	c.positions[class] = pos
}
func (c *timelineCollector) VisitTimelineDisclosure(uiplacements.TimelineClass, uiplacements.TimelineDisclosure, uiplacements.Scope) {
}
func (c *timelineCollector) VisitTimelineGrouping(uiplacements.TimelineClass, uiplacements.TimelineGrouping, uiplacements.Scope) {
}
func (c *timelineCollector) VisitTimelineStyle(uiplacements.TimelineClass, uiplacements.TimelineStyle, uiplacements.Scope) {
}

func TestPlanCompactFocusTimelineChangesPreAndPostTakeover(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	fresh1 := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	fresh2 := domaintest.Ok(t, uiplacements.ParseRevision("rev-3"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))
	globalScope := uiplacements.ParseScope("global")
	webRegular := uiplacements.ParseScope("web:regular")
	headerRegion := domaintest.Ok(t, uiplacements.ParseKey("core/conversation.header"))
	processRegion := domaintest.Ok(t, uiplacements.ParseKey("core/message.process-blocks"))
	tasksID := domaintest.Ok(t, uiplacements.ParseKey("core/conversation.tasks"))
	bgID := domaintest.Ok(t, uiplacements.ParseKey("core/message.background-activity"))
	hosts := []uiplacements.Label{uiplacements.ParseLabel("web"), uiplacements.ParseLabel("ios")}
	inside := domaintest.Ok(t, uiplacements.ParseTimelinePosition("inside"))
	outside := domaintest.Ok(t, uiplacements.ParseTimelinePosition("outside"))
	var emptyIndent uiplacements.Indent
	var emptyChoices uiplacements.Choices
	var emptySheet uiplacements.Sheet
	emptyReleased := mustReleasedRegions(t, []string{"web:regular"}, "core/conversation.header", "core/message.process-blocks")
	var emptyScene uiplacements.TimelineScene

	recHeader := domaintest.Ok(t, uiplacements.RestoreBucket(
		uiplacements.NewLocation(globalScope, headerRegion),
		[]uiplacements.Entry{uiplacements.NewEntry(tasksID, opt.Some(uiplacements.NewBinding(uiplacements.ParseLabel("g1"), hosts)), uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("pinned")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()))},
		nil,
		uiplacements.NewStyle(opt.Some(domaintest.Ok(t, uiplacements.ParseLimit(4))), opt.None[uiplacements.Label](), emptyIndent),
	))
	recProcess := domaintest.Ok(t, uiplacements.RestoreBucket(
		uiplacements.NewLocation(globalScope, processRegion),
		[]uiplacements.Entry{uiplacements.NewEntry(bgID, opt.Some(uiplacements.NewBinding(uiplacements.ParseLabel("g1"), hosts)), uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("hidden")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()))},
		nil,
		uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), emptyIndent),
	))
	recSheet := domaintest.Ok(t, uiplacements.RestoreSheet([]uiplacements.Bucket{recHeader, recProcess}))

	// Timeline catalog defaults: 5 of the 7 historical classes default to inside; patrol_followup & supervision
	// default to outside; non-legacy mode_change defaults to outside (must NOT be expanded by compact_focus).
	classSupervision := domaintest.Ok(t, uiplacements.ParseTimelineClass("supervision"))
	classRelay := domaintest.Ok(t, uiplacements.ParseTimelineClass("conversation_relay"))
	classPatrol := domaintest.Ok(t, uiplacements.ParseTimelineClass("patrol_followup"))
	classScheduled := domaintest.Ok(t, uiplacements.ParseTimelineClass("scheduled_task"))
	classApproval := domaintest.Ok(t, uiplacements.ParseTimelineClass("settled_approval"))
	classExtInfo := domaintest.Ok(t, uiplacements.ParseTimelineClass("extension_info"))
	classDone := domaintest.Ok(t, uiplacements.ParseTimelineClass("task_done_notice"))
	classModeChange := domaintest.Ok(t, uiplacements.ParseTimelineClass("mode_change"))

	tlDefaults := []uiplacements.TimelineEntry{
		uiplacements.NewTimelineEntry(classSupervision, opt.Some(outside)),
		uiplacements.NewTimelineEntry(classRelay, opt.Some(inside)),
		uiplacements.NewTimelineEntry(classPatrol, opt.Some(outside)),
		uiplacements.NewTimelineEntry(classScheduled, opt.Some(inside)),
		uiplacements.NewTimelineEntry(classApproval, opt.Some(inside)),
		uiplacements.NewTimelineEntry(classExtInfo, opt.Some(inside)),
		uiplacements.NewTimelineEntry(classDone, opt.Some(inside)),
		uiplacements.NewTimelineEntry(classModeChange, opt.Some(outside)),
	}
	rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices).
		WithTimeline(uiplacements.NewTimelineRecommendation(nil, tlDefaults))

	presetHeader := domaintest.Ok(t, uiplacements.RestoreBucket(
		uiplacements.NewLocation(globalScope, headerRegion),
		nil, nil,
		uiplacements.NewStyle(opt.Some(domaintest.Ok(t, uiplacements.ParseLimit(2))), opt.None[uiplacements.Label](), emptyIndent),
	))
	presetProcess := domaintest.Ok(t, uiplacements.RestoreBucket(
		uiplacements.NewLocation(globalScope, processRegion),
		[]uiplacements.Entry{uiplacements.NewEntry(bgID, opt.None[uiplacements.Binding](), uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("hidden")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()))},
		nil,
		uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), emptyIndent),
	))
	presetSheet := domaintest.Ok(t, uiplacements.RestoreSheet([]uiplacements.Bucket{presetHeader, presetProcess}))
	compactPreset := domaintest.Ok(t, uiplacements.NewPreset(uiplacements.ParseLabel("compact_focus"), presetSheet, []uiplacements.Key{bgID}))
	catalog := domaintest.Ok(t, domaintest.Ok(t, uiplacements.NewPlanCatalog([]uiplacements.Preset{compactPreset}, nil)).
		WithLegacyFoldTarget(uiplacements.NewTarget(uiplacements.NewLocation(globalScope, processRegion), opt.Some(bgID))))
	presetSource := domaintest.Ok(t, uiplacements.NewPresetSource(uiplacements.ParseLabel("compact_focus")))

	// 1. Pre-takeover: compact_focus emits core/message.background-activity in changes (global) and empty timeline_changes.
	preLayout := uiplacements.NewLayout(owner, rev, recSheet, emptySheet)
	preInput := uiplacements.NewPlanInput(webRegular, presetSource, uiplacements.NewPlanView(), opt.Some(outside)).WithCatalog(catalog)
	prePlan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(preLayout, rec, emptyReleased, preInput)))
	if len(prePlan.timelineChanges) != 0 {
		t.Fatalf("pre-takeover compact_focus must emit no timeline_changes, got %d", len(prePlan.timelineChanges))
	}
	if bgChange, ok := prePlan.find(t, "core/message.process-blocks:core/message.background-activity:visibility"); !ok || bgChange.writeScope != globalScope {
		t.Fatalf("pre-takeover compact_focus must emit global background-activity visibility change, got ok=%v change=%+v", ok, bgChange)
	}

	// 2. Post-takeover: supervision (default outside), patrol_followup (default outside), and conversation_relay
	// (global override outside) actually change to inside; the other 4 legacy classes are already inside;
	// mode_change is non-legacy and must NOT be emitted; narrower web:regular override on patrol_followup stays untouched.
	tlOverrides := []uiplacements.TimelineBucket{
		uiplacements.NewTimelineBucket(globalScope, []uiplacements.TimelineEntry{
			uiplacements.NewTimelineEntry(classRelay, opt.Some(outside)),
		}, emptyScene),
		uiplacements.NewTimelineBucket(webRegular, []uiplacements.TimelineEntry{
			uiplacements.NewTimelineEntry(classPatrol, opt.Some(outside)),
		}, emptyScene),
	}
	adoptedTL := domaintest.Ok(t, uiplacements.RestoreTimeline(uiplacements.ParseTimelineAdoption("adopted"), nil, tlOverrides))
	postLayout := preLayout.WithTimeline(adoptedTL)
	postInput := uiplacements.NewPlanInput(webRegular, presetSource, uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)
	postPlan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(postLayout, rec, emptyReleased, postInput)))

	if _, ok := postPlan.find(t, "core/message.process-blocks:core/message.background-activity:visibility"); ok {
		t.Fatalf("post-takeover compact_focus must not emit legacy background-activity visibility change")
	}
	if len(postPlan.timelineChanges) != 3 {
		t.Fatalf("expected 3 changing legacy fold classes, got %d: %+v", len(postPlan.timelineChanges), postPlan.timelineChanges)
	}
	supChange, ok := postPlan.findTimeline(t, "timeline:supervision:position")
	if !ok || supChange.class != classSupervision || supChange.writeScope != globalScope || supChange.state != uiplacements.PlanStateUpdate() || supChange.current != opt.Some(outside) || supChange.target != inside {
		t.Fatalf("unexpected supervision timeline change: ok=%v %+v", ok, supChange)
	}
	relayChange, ok := postPlan.findTimeline(t, "timeline:conversation_relay:position")
	if !ok || relayChange.state != uiplacements.PlanStateOverrides() || relayChange.current != opt.Some(outside) || relayChange.target != inside {
		t.Fatalf("unexpected conversation_relay timeline change: ok=%v %+v", ok, relayChange)
	}
	patrolChange, ok := postPlan.findTimeline(t, "timeline:patrol_followup:position")
	if !ok || patrolChange.state != uiplacements.PlanStateUpdate() || patrolChange.current != opt.Some(outside) || patrolChange.target != inside {
		t.Fatalf("unexpected patrol_followup timeline change: ok=%v %+v", ok, patrolChange)
	}
	if _, ok := postPlan.findTimeline(t, "timeline:mode_change:position"); ok {
		t.Fatalf("compact_focus must not expand non-legacy class mode_change")
	}
	if _, ok := postPlan.findTimeline(t, "timeline:scheduled_task:position"); ok {
		t.Fatalf("compact_focus must omit legacy class already at inside")
	}

	// Out-of-band timeline override drift must change plan_digest and trigger plan_conflict.
	driftedTL := domaintest.Ok(t, uiplacements.RestoreTimeline(uiplacements.ParseTimelineAdoption("adopted"), nil, []uiplacements.TimelineBucket{
		uiplacements.NewTimelineBucket(globalScope, []uiplacements.TimelineEntry{
			uiplacements.NewTimelineEntry(classRelay, opt.Some(inside)),
		}, emptyScene),
	}))
	driftedLayout := preLayout.WithTimeline(driftedTL)
	mixedSel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{
		domaintest.Ok(t, uiplacements.ParsePlanKey("core/conversation.header::limit")),
		supChange.key,
		relayChange.key,
	}))
	conflictReq := uiplacements.NewApplyPlanRequest(owner, rev, postPlan.digest, postInput).WithSelected(mixedSel).WithFreshRevision(fresh1)
	if got := domaintest.Fails(t, uiplacements.DecidePlan(driftedLayout, rec, emptyReleased, conflictReq)); got != "conflict plan_conflict" {
		t.Fatalf("drifted timeline must fail with plan_conflict, got %q", got)
	}

	// 3. Apply a mixed selection (header limit + supervision + conversation_relay, leaving patrol_followup unselected).
	applyReq := uiplacements.NewApplyPlanRequest(owner, rev, postPlan.digest, postInput).WithSelected(mixedSel).WithFreshRevision(fresh1)
	applied := domaintest.Ok(t, uiplacements.DecidePlan(postLayout, rec, emptyReleased, applyReq))
	if !applied.IsChanged() || !applied.IsTimelineTouched() || applied.IsTimelineOnly() {
		t.Fatalf("mixed apply flags: changed=%v touched=%v timelineOnly=%v", applied.IsChanged(), applied.IsTimelineTouched(), applied.IsTimelineOnly())
	}
	res := readApplied(applied)
	if !slices.Contains(res.scopes, webRegular) || !slices.Contains(res.scopes, globalScope) {
		t.Fatalf("mixed apply scopes = %+v, want both web:regular and global", res.scopes)
	}

	// Global positions: supervision & conversation_relay are now inside; patrol_followup remains outside.
	globalTL := timelineCollector{positions: map[uiplacements.TimelineClass]uiplacements.TimelinePosition{}}
	domaintest.Ok(t, uiplacements.ProjectLayoutTimeline(res.layout, rec, globalScope)).Accept(&globalTL)
	if globalTL.positions[classSupervision] != inside || globalTL.positions[classRelay] != inside || globalTL.positions[classPatrol] != outside {
		t.Fatalf("global timeline after mixed apply = %+v", globalTL.positions)
	}
	// Narrower web:regular override on patrol_followup stays outside.
	webTL := timelineCollector{positions: map[uiplacements.TimelineClass]uiplacements.TimelinePosition{}}
	domaintest.Ok(t, uiplacements.ProjectLayoutTimeline(res.layout, rec, webRegular)).Accept(&webTL)
	if webTL.positions[classPatrol] != outside {
		t.Fatalf("narrower web:regular override must survive global preset apply, got %+v", webTL.positions[classPatrol])
	}

	// 4. Re-plan and apply ONLY the remaining patrol_followup timeline change -> IsTimelineOnly() == true.
	plan2 := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(res.layout, rec, emptyReleased, postInput)))
	if len(plan2.changes) != 0 || len(plan2.timelineChanges) != 1 || plan2.timelineChanges[0].class != classPatrol {
		t.Fatalf("re-plan after mixed apply: changes=%d timelineChanges=%+v", len(plan2.changes), plan2.timelineChanges)
	}
	tlOnlySel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{plan2.timelineChanges[0].key}))
	tlOnlyReq := uiplacements.NewApplyPlanRequest(owner, fresh1, plan2.digest, postInput).WithSelected(tlOnlySel).WithFreshRevision(fresh2)
	applied2 := domaintest.Ok(t, uiplacements.DecidePlan(res.layout, rec, emptyReleased, tlOnlyReq))
	if !applied2.IsChanged() || !applied2.IsTimelineTouched() || !applied2.IsTimelineOnly() {
		t.Fatalf("timeline-only apply flags: changed=%v touched=%v timelineOnly=%v", applied2.IsChanged(), applied2.IsTimelineTouched(), applied2.IsTimelineOnly())
	}
	res2 := readApplied(applied2)
	if len(res2.scopes) != 1 || res2.scopes[0] != globalScope {
		t.Fatalf("timeline-only apply scopes = %+v, want [global]", res2.scopes)
	}
}

func TestPlanReleasedNoLimitAndMultiMountMessageMoreSingleChange(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))
	globalScope := uiplacements.ParseScope("global")
	webRegular := uiplacements.ParseScope("web:regular")
	headerRegion := domaintest.Ok(t, uiplacements.ParseKey("core/conversation.header"))
	moreRegion := domaintest.Ok(t, uiplacements.ParseKey("core/message.more"))
	tasksID := domaintest.Ok(t, uiplacements.ParseKey("core/conversation.tasks"))
	sendToParentID := domaintest.Ok(t, uiplacements.ParseKey("core/message.send-to-parent"))
	pickForwardID := domaintest.Ok(t, uiplacements.ParseKey("core/message.pick-for-forward"))
	hosts := []uiplacements.Label{uiplacements.ParseLabel("web")}
	var emptyIndent uiplacements.Indent
	var emptyStyle uiplacements.Style
	var emptyChoices uiplacements.Choices
	var emptySheet uiplacements.Sheet

	recLimit := domaintest.Ok(t, uiplacements.ParseLimit(4))
	recHeader := domaintest.Ok(t, uiplacements.RestoreBucket(
		uiplacements.NewLocation(globalScope, headerRegion),
		[]uiplacements.Entry{uiplacements.NewEntry(tasksID, opt.Some(uiplacements.NewBinding(uiplacements.ParseLabel("g1"), hosts)), uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("pinned")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()))},
		nil,
		uiplacements.NewStyle(opt.Some(recLimit), opt.None[uiplacements.Label](), emptyIndent),
	))
	recMore := domaintest.Ok(t, uiplacements.RestoreBucket(
		uiplacements.NewLocation(globalScope, moreRegion),
		[]uiplacements.Entry{
			uiplacements.NewEntry(sendToParentID, opt.Some(uiplacements.NewBinding(uiplacements.ParseLabel("g1"), hosts)), uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("more")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]())),
			uiplacements.NewEntry(pickForwardID, opt.Some(uiplacements.NewBinding(uiplacements.ParseLabel("g1"), hosts)), uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("more")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]())),
		},
		nil,
		emptyStyle,
	))
	recSheet := domaintest.Ok(t, uiplacements.RestoreSheet([]uiplacements.Bucket{recHeader, recMore}))
	rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices)

	// Released catalog per Section 3:
	// - header has no default limit (emptyStyle), so current.limit must be None when unadopted.
	// - core/message.more has ONLY explicit mount buckets (context, desktop, side) and NO unmounted bucket.
	overflow := domaintest.Ok(t, uiplacements.ParseCountRule("overflow"))
	noneRule := domaintest.Ok(t, uiplacements.ParseCountRule("none"))
	relHeader := domaintest.Ok(t, uiplacements.RestoreReleasedRegion(
		domaintest.Ok(t, uiplacements.NewReleasedTarget(uiplacements.NewLocation(webRegular, headerRegion), opt.None[uiplacements.Label](), overflow)),
		emptyStyle,
		[]uiplacements.ReleasedEntry{
			mustReleasedEntry(t, "core/conversation.tasks", "pinned"),
		},
	))
	mkMoreMount := func(mount string, sendVis, pickVis string) uiplacements.ReleasedRegion {
		return domaintest.Ok(t, uiplacements.RestoreReleasedRegion(
			domaintest.Ok(t, uiplacements.NewReleasedTarget(uiplacements.NewLocation(webRegular, moreRegion), opt.Some(uiplacements.ParseLabel(mount)), noneRule)),
			emptyStyle,
			[]uiplacements.ReleasedEntry{
				mustReleasedEntry(t, "core/message.send-to-parent", sendVis),
				mustReleasedEntry(t, "core/message.pick-for-forward", pickVis),
			},
		))
	}
	released := domaintest.Ok(t, uiplacements.RestoreReleasedCatalog([]uiplacements.ReleasedRegion{
		relHeader,
		mkMoreMount("context", "more", "more"),
		mkMoreMount("desktop", "pinned", "hidden"),
		mkMoreMount("side", "more", "hidden"),
	}))

	layout := uiplacements.NewLayout(owner, rev, emptySheet, emptySheet)
	input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithEntryPresentation(), opt.None[uiplacements.TimelinePosition]())
	plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, released, input)))

	// 1. Header limit change has current.limit == None (no released default limit) -> target 4.
	limChange, ok := plan.find(t, "core/conversation.header::limit")
	if !ok {
		t.Fatalf("expected header limit change when released has no limit")
	}
	if !limChange.current.limit.IsNone() || limChange.target.limit != opt.Some(recLimit) {
		t.Fatalf("header limit change current=%+v target=%+v, want None -> %+v", limChange.current.limit, limChange.target.limit, recLimit)
	}

	// 2. core/message.more emits exactly ONE change per entry (not 3 per mount), using desktop canonical current.
	sendCount, pickCount := 0, 0
	for _, change := range plan.changes {
		if change.region != moreRegion {
			continue
		}
		if change.entry == opt.Some(sendToParentID) {
			sendCount++
			if change.current.vis != opt.Some(uiplacements.ParseVisibility("pinned")) || change.target.vis != opt.Some(uiplacements.ParseVisibility("more")) {
				t.Fatalf("send-to-parent change current=%+v target=%+v, want desktop pinned -> more", change.current.vis, change.target.vis)
			}
		}
		if change.entry == opt.Some(pickForwardID) {
			pickCount++
			if change.current.vis != opt.Some(uiplacements.ParseVisibility("hidden")) || change.target.vis != opt.Some(uiplacements.ParseVisibility("more")) {
				t.Fatalf("pick-for-forward change current=%+v target=%+v, want desktop hidden -> more", change.current.vis, change.target.vis)
			}
		}
	}
	if sendCount != 1 || pickCount != 1 {
		t.Fatalf("multi-mount core/message.more must emit 1 change per entry (not per mount), got sendCount=%d pickCount=%d", sendCount, pickCount)
	}
}

// TestPlanUnadoptedVisibleReleasedHiddenRecommendationSkipped covers the "new registration" protection:
// an entry whose released default is still visible (pinned/more, including real mount buckets) and whose
// recommendation asks for hidden must not produce an adopt change while it is unadopted. Once adopted, the
// same entry follows the normal update/override/dormant semantics.
func TestPlanUnadoptedVisibleReleasedHiddenRecommendationSkipped(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))
	globalScope := uiplacements.ParseScope("global")
	webRegular := uiplacements.ParseScope("web:regular")
	moreRegion := domaintest.Ok(t, uiplacements.ParseKey("core/message.more"))
	sendToParentID := domaintest.Ok(t, uiplacements.ParseKey("core/message.send-to-parent"))
	hosts := []uiplacements.Label{uiplacements.ParseLabel("web")}
	var emptyStyle uiplacements.Style
	var emptyChoices uiplacements.Choices
	var emptySheet uiplacements.Sheet

	recMore := domaintest.Ok(t, uiplacements.RestoreBucket(
		uiplacements.NewLocation(globalScope, moreRegion),
		[]uiplacements.Entry{
			uiplacements.NewEntry(sendToParentID, opt.Some(uiplacements.NewBinding(uiplacements.ParseLabel("g1"), hosts)), uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("hidden")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]())),
		},
		nil,
		emptyStyle,
	))
	rec := uiplacements.NewRecommendation(recDigest, mustSheet(t, recMore), emptyChoices)

	releasedWith := func(vis string) uiplacements.ReleasedCatalog {
		mount := domaintest.Ok(t, uiplacements.RestoreReleasedRegion(
			domaintest.Ok(t, uiplacements.NewReleasedTarget(
				uiplacements.NewLocation(webRegular, moreRegion),
				opt.Some(uiplacements.ParseLabel("desktop")),
				domaintest.Ok(t, uiplacements.ParseCountRule("none")),
			)),
			emptyStyle,
			[]uiplacements.ReleasedEntry{mustReleasedEntry(t, "core/message.send-to-parent", vis)},
		))
		return domaintest.Ok(t, uiplacements.RestoreReleasedCatalog([]uiplacements.ReleasedRegion{mount}))
	}

	input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithEntryPresentation(), opt.None[uiplacements.TimelinePosition]())

	for _, currentVis := range []string{"pinned", "more"} {
		t.Run("unadopted_"+currentVis, func(t *testing.T) {
			layout := uiplacements.NewLayout(owner, rev, emptySheet, emptySheet)
			plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, releasedWith(currentVis), input)))
			if change, found := plan.find(t, "core/message.more:core/message.send-to-parent:binding"); found {
				t.Fatalf("unadopted released-%s entry must not emit a binding change: %+v", currentVis, change)
			}
			if len(plan.changes) != 0 {
				t.Fatalf("expected no plan changes, got %d: %+v", len(plan.changes), plan.changes)
			}
		})
	}

	t.Run("adopted_still_emits_update", func(t *testing.T) {
		base := mustSheet(t, mustBucket(t, "global", "core/message.more", []uiplacements.Entry{
			boundEntry(t, "core/message.send-to-parent", "pinned", "g1", "web"),
		}, nil, emptyStyle))
		layout := uiplacements.NewLayout(owner, rev, base, emptySheet)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, releasedWith("pinned"), input)))
		change, ok := plan.find(t, "core/message.more:core/message.send-to-parent:visibility")
		if !ok {
			t.Fatalf("adopted entry must still emit a visibility change")
		}
		if change.state != uiplacements.PlanStateUpdate() || change.target.vis != opt.Some(uiplacements.ParseVisibility("hidden")) {
			t.Fatalf("adopted change state=%+v target=%+v, want update -> hidden", change.state, change.target.vis)
		}
	})

	t.Run("manual_override_still_emits_overrides_change", func(t *testing.T) {
		base := mustSheet(t, mustBucket(t, "global", "core/message.more", []uiplacements.Entry{
			boundEntry(t, "core/message.send-to-parent", "pinned", "g1", "web"),
		}, nil, emptyStyle))
		over := mustSheet(t, mustBucket(t, "web:regular", "core/message.more", []uiplacements.Entry{
			unboundEntry(t, "core/message.send-to-parent", "more"),
		}, nil, emptyStyle))
		layout := uiplacements.NewLayout(owner, rev, base, over)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, releasedWith("pinned"), input)))
		change, ok := plan.find(t, "core/message.more:core/message.send-to-parent:visibility")
		if !ok {
			t.Fatalf("manually overridden entry must still emit a visibility change")
		}
		if change.state != uiplacements.PlanStateOverrides() || change.target.vis != opt.Some(uiplacements.ParseVisibility("hidden")) {
			t.Fatalf("override change state=%+v target=%+v, want overrides -> hidden", change.state, change.target.vis)
		}
	})

	t.Run("dormant_unbound_override_still_emits_dormant_change", func(t *testing.T) {
		over := mustSheet(t, mustBucket(t, "web:regular", "core/message.more", []uiplacements.Entry{
			unboundEntry(t, "core/message.send-to-parent", "hidden"),
		}, nil, emptyStyle))
		layout := uiplacements.NewLayout(owner, rev, emptySheet, over)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, releasedWith("pinned"), input)))
		change, ok := plan.find(t, "core/message.more:core/message.send-to-parent:binding")
		if !ok {
			t.Fatalf("dormant override must still emit a binding change")
		}
		if change.state != uiplacements.PlanStateDormant() {
			t.Fatalf("dormant change state=%+v, want dormant", change.state)
		}
	})
}

func TestPlanRegionOrderUsesReleasedOrderGroupsAndFixesUngroupedEntries(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	fresh := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-og-1"))
	webRegular := uiplacements.ParseScope("web:regular")
	region := "core/navigation.sidebar-conversations"
	regionKey := mustKey(t, region)
	var emptyStyle uiplacements.Style

	a1, a2 := "core/navigation.conversation-display", "core/navigation.conversation-create"
	s1, s2 := "core/navigation.conversation-pinned-section", "core/navigation.conversation-recent-section"
	u1, u2 := "core/navigation.conversation-row-machine", "core/navigation.conversation-row-origin"

	relTarget := domaintest.Ok(t, uiplacements.NewReleasedTarget(
		uiplacements.NewLocation(webRegular, regionKey),
		opt.None[uiplacements.Label](),
		domaintest.Ok(t, uiplacements.ParseCountRule("content")),
	))
	relEntries := []uiplacements.ReleasedEntry{
		mustReleasedEntry(t, a1, "pinned"),
		mustReleasedEntry(t, a2, "pinned"),
		mustReleasedEntry(t, s1, "pinned"),
		mustReleasedEntry(t, s2, "pinned"),
		mustReleasedEntry(t, u1, "pinned"),
		mustReleasedEntry(t, u2, "pinned"),
	}
	grpActions := domaintest.Ok(t, uiplacements.NewOrderGroup([]uiplacements.Key{mustKey(t, a1), mustKey(t, a2)}))
	grpSections := domaintest.Ok(t, uiplacements.NewOrderGroup([]uiplacements.Key{mustKey(t, s1), mustKey(t, s2)}))
	groups := domaintest.Ok(t, uiplacements.RestoreOrderGroups([]uiplacements.OrderGroup{grpActions, grpSections}))
	relRegion := domaintest.Ok(t, domaintest.Ok(t, uiplacements.RestoreReleasedRegion(relTarget, emptyStyle, relEntries)).WithOrderGroups(groups))
	released := domaintest.Ok(t, uiplacements.RestoreReleasedCatalog([]uiplacements.ReleasedRegion{relRegion}))

	// Recommendation swaps u2 before u1 (ungrouped) AND swaps a2 before a1 (actions group) and s2 before s1 (sections group).
	// binding.group intentionally differs across a1/a2 to prove binding.group fallback is gone.
	baseSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, a1, "pinned", "legacy-g1", "web"),
		boundEntry(t, a2, "pinned", "legacy-g2", "web"),
		boundEntry(t, s1, "pinned", "legacy-g1", "web"),
		boundEntry(t, s2, "pinned", "legacy-g2", "web"),
		boundEntry(t, u1, "pinned", "legacy-g1", "web"),
		boundEntry(t, u2, "pinned", "legacy-g1", "web"),
	}, nil, emptyStyle))
	recSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, s2, "pinned", "legacy-g2", "web"),
		boundEntry(t, u2, "pinned", "legacy-g1", "web"),
		boundEntry(t, a2, "pinned", "legacy-g2", "web"),
		boundEntry(t, a1, "pinned", "legacy-g1", "web"),
		boundEntry(t, s1, "pinned", "legacy-g1", "web"),
		boundEntry(t, u1, "pinned", "legacy-g1", "web"),
	}, nil, emptyStyle))
	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	layout := uiplacements.NewLayout(owner, rev, baseSheet, emptySheet)
	rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices)
	input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithEntryPresentation(), opt.None[uiplacements.TimelinePosition]())

	plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, released, input)))
	orderChange, ok := plan.find(t, region+"::order")
	if !ok {
		t.Fatalf("expected order change for grouped region")
	}
	// Each group permutes strictly within its own slots ([a2, a1], [s2, s1]); ungrouped [u1, u2] stay fixed at indices 4, 5.
	wantTarget := []uiplacements.Key{mustKey(t, a2), mustKey(t, a1), mustKey(t, s2), mustKey(t, s1), mustKey(t, u1), mustKey(t, u2)}
	if !slices.Equal(orderChange.target.order, wantTarget) {
		t.Fatalf("target order = %v, want %v", orderChange.target.order, wantTarget)
	}

	sel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{orderChange.key}))
	applied := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, released,
		uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
	nextLayout := readApplied(applied).layout
	resolvedAfter := resolveBuckets(t, nextLayout, rec, released, "web")
	var gotAfter []uiplacements.Key
	for _, b := range resolvedAfter {
		if b.scope == webRegular && b.region == regionKey {
			for _, e := range b.entries {
				gotAfter = append(gotAfter, e.id)
			}
		}
	}
	if !slices.Equal(gotAfter, wantTarget) {
		t.Fatalf("post-apply resolved order = %v, want %v", gotAfter, wantTarget)
	}
}

// TestDecidePlanAdoptedLegacyFoldExecutesBeforeTimelineChanges pins rule 2 in the domain layer:
// when an adopted apply_plan selects BOTH the legacy fold entry in changes AND explicit per-class
// timeline_changes, the legacy fold executes first and per-class timeline_changes execute second so
// per-class choices take precedence while narrow overrides stay intact.
func TestDecidePlanAdoptedLegacyFoldExecutesBeforeTimelineChanges(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub-1", "mgr-1"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	fresh := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-mix"))
	globalScope := uiplacements.ParseScope("global")
	webRegular := uiplacements.ParseScope("web:regular")
	iosCompact := uiplacements.ParseScope("ios:compact")
	processRegion := domaintest.Ok(t, uiplacements.ParseKey("core/message.process-blocks"))
	bgID := domaintest.Ok(t, uiplacements.ParseKey("core/message.background-activity"))
	hosts := []uiplacements.Label{uiplacements.ParseLabel("web"), uiplacements.ParseLabel("ios")}
	inside := domaintest.Ok(t, uiplacements.ParseTimelinePosition("inside"))
	outside := domaintest.Ok(t, uiplacements.ParseTimelinePosition("outside"))
	var emptyIndent uiplacements.Indent
	var emptyChoices uiplacements.Choices
	var emptyScene uiplacements.TimelineScene

	classSupervision := domaintest.Ok(t, uiplacements.ParseTimelineClass("supervision"))
	classRelay := domaintest.Ok(t, uiplacements.ParseTimelineClass("conversation_relay"))
	classPatrol := domaintest.Ok(t, uiplacements.ParseTimelineClass("patrol_followup"))
	classScheduled := domaintest.Ok(t, uiplacements.ParseTimelineClass("scheduled_task"))
	classApproval := domaintest.Ok(t, uiplacements.ParseTimelineClass("settled_approval"))
	classExtInfo := domaintest.Ok(t, uiplacements.ParseTimelineClass("extension_info"))
	classDone := domaintest.Ok(t, uiplacements.ParseTimelineClass("task_done_notice"))
	classModeChange := domaintest.Ok(t, uiplacements.ParseTimelineClass("mode_change"))
	legacySeven := []uiplacements.TimelineClass{
		classSupervision, classRelay, classPatrol, classScheduled, classApproval, classExtInfo, classDone,
	}

	released := mustReleasedRegions(t, []string{"web:regular"}, "core/message.process-blocks")
	catalog := domaintest.Ok(t, domaintest.Ok(t, uiplacements.NewPlanCatalog(nil, nil)).
		WithLegacyFoldTarget(uiplacements.NewTarget(uiplacements.NewLocation(globalScope, processRegion), opt.Some(bgID))))

	t.Run("fold_to_folded_then_per_class_supervision_outside_and_mode_change_inside", func(t *testing.T) {
		recProcess := domaintest.Ok(t, uiplacements.RestoreBucket(
			uiplacements.NewLocation(globalScope, processRegion),
			[]uiplacements.Entry{uiplacements.NewEntry(bgID, opt.Some(uiplacements.NewBinding(uiplacements.ParseLabel("g1"), hosts)), uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("hidden")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()))},
			nil,
			uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), emptyIndent),
		))
		recSheet := domaintest.Ok(t, uiplacements.RestoreSheet([]uiplacements.Bucket{recProcess}))
		tlDefaults := []uiplacements.TimelineEntry{
			uiplacements.NewTimelineEntry(classSupervision, opt.Some(outside)),
			uiplacements.NewTimelineEntry(classRelay, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classPatrol, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classScheduled, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classApproval, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classExtInfo, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classDone, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classModeChange, opt.Some(inside)),
		}
		rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices).
			WithTimeline(uiplacements.NewTimelineRecommendation(nil, tlDefaults))

		ovSheet := domaintest.Ok(t, uiplacements.RestoreSheet([]uiplacements.Bucket{
			domaintest.Ok(t, uiplacements.RestoreBucket(
				uiplacements.NewLocation(globalScope, processRegion),
				[]uiplacements.Entry{uiplacements.NewEntry(bgID, opt.None[uiplacements.Binding](), uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("pinned")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()))},
				nil,
				uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), emptyIndent),
			)),
		}))
		globalEntries := make([]uiplacements.TimelineEntry, 0, len(legacySeven)+1)
		for _, cl := range legacySeven {
			globalEntries = append(globalEntries, uiplacements.NewTimelineEntry(cl, opt.Some(outside)))
		}
		globalEntries = append(globalEntries, uiplacements.NewTimelineEntry(classModeChange, opt.Some(outside)))
		adoptedTL := domaintest.Ok(t, uiplacements.RestoreTimeline(
			uiplacements.ParseTimelineAdoption("adopted"),
			[]uiplacements.TimelineBucket{uiplacements.NewTimelineBucket(globalScope, globalEntries, emptyScene)},
			[]uiplacements.TimelineBucket{
				uiplacements.NewTimelineBucket(webRegular, []uiplacements.TimelineEntry{uiplacements.NewTimelineEntry(classSupervision, opt.Some(inside))}, emptyScene),
				uiplacements.NewTimelineBucket(iosCompact, []uiplacements.TimelineEntry{uiplacements.NewTimelineEntry(classPatrol, opt.Some(outside))}, emptyScene),
			},
		))
		layout := uiplacements.NewLayout(owner, rev, recSheet, ovSheet).WithTimeline(adoptedTL)
		input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithTimeline(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, released, input)))

		bgKey := domaintest.Ok(t, uiplacements.ParsePlanKey("core/message.process-blocks:core/message.background-activity:visibility"))
		supKey := domaintest.Ok(t, uiplacements.ParsePlanKey("timeline:supervision:position"))
		modeKey := domaintest.Ok(t, uiplacements.ParsePlanKey("timeline:mode_change:position"))
		if _, ok := plan.find(t, "core/message.process-blocks:core/message.background-activity:visibility"); !ok {
			t.Fatalf("expected legacy fold leaf in recommendation plan changes")
		}
		if _, ok := plan.findTimeline(t, "timeline:supervision:position"); !ok {
			t.Fatalf("expected supervision in timeline_changes")
		}
		if _, ok := plan.findTimeline(t, "timeline:mode_change:position"); !ok {
			t.Fatalf("expected mode_change in timeline_changes")
		}

		sel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{bgKey, supKey, modeKey}))
		applied := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, released,
			uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
		res := readApplied(applied)

		webTL := timelineCollector{positions: map[uiplacements.TimelineClass]uiplacements.TimelinePosition{}}
		domaintest.Ok(t, uiplacements.ProjectLayoutTimeline(res.layout, rec, webRegular)).Accept(&webTL)
		if webTL.positions[classSupervision] != outside {
			t.Fatalf("web:regular supervision = %+v, want outside (per-class wins over fold)", webTL.positions[classSupervision])
		}
		if webTL.positions[classModeChange] != inside {
			t.Fatalf("web:regular mode_change = %+v, want inside", webTL.positions[classModeChange])
		}
		for _, cl := range legacySeven[1:] {
			if webTL.positions[cl] != inside {
				t.Fatalf("web:regular %+v = %+v, want inside (moved by fold)", cl, webTL.positions[cl])
			}
		}
		iosTL := timelineCollector{positions: map[uiplacements.TimelineClass]uiplacements.TimelinePosition{}}
		domaintest.Ok(t, uiplacements.ProjectLayoutTimeline(res.layout, rec, iosCompact)).Accept(&iosTL)
		if iosTL.positions[classPatrol] != outside {
			t.Fatalf("ios:compact patrol_followup = %+v, want outside", iosTL.positions[classPatrol])
		}
	})

	t.Run("fold_to_expanded_then_per_class_supervision_inside_yields_derived_folded", func(t *testing.T) {
		recProcess := domaintest.Ok(t, uiplacements.RestoreBucket(
			uiplacements.NewLocation(globalScope, processRegion),
			[]uiplacements.Entry{uiplacements.NewEntry(bgID, opt.Some(uiplacements.NewBinding(uiplacements.ParseLabel("g1"), hosts)), uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("pinned")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()))},
			nil,
			uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), emptyIndent),
		))
		recSheet := domaintest.Ok(t, uiplacements.RestoreSheet([]uiplacements.Bucket{recProcess}))
		tlDefaults := []uiplacements.TimelineEntry{
			uiplacements.NewTimelineEntry(classSupervision, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classRelay, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classPatrol, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classScheduled, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classApproval, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classExtInfo, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classDone, opt.Some(inside)),
			uiplacements.NewTimelineEntry(classModeChange, opt.Some(outside)),
		}
		rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices).
			WithTimeline(uiplacements.NewTimelineRecommendation(nil, tlDefaults))

		ovSheet := domaintest.Ok(t, uiplacements.RestoreSheet([]uiplacements.Bucket{
			domaintest.Ok(t, uiplacements.RestoreBucket(
				uiplacements.NewLocation(globalScope, processRegion),
				[]uiplacements.Entry{uiplacements.NewEntry(bgID, opt.None[uiplacements.Binding](), uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("hidden")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()))},
				nil,
				uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), emptyIndent),
			)),
		}))
		globalEntries := make([]uiplacements.TimelineEntry, 0, len(legacySeven)+1)
		for _, cl := range legacySeven {
			pos := inside
			if cl == classSupervision {
				pos = outside
			}
			globalEntries = append(globalEntries, uiplacements.NewTimelineEntry(cl, opt.Some(pos)))
		}
		globalEntries = append(globalEntries, uiplacements.NewTimelineEntry(classModeChange, opt.Some(outside)))
		adoptedTL := domaintest.Ok(t, uiplacements.RestoreTimeline(
			uiplacements.ParseTimelineAdoption("adopted"),
			[]uiplacements.TimelineBucket{uiplacements.NewTimelineBucket(globalScope, globalEntries, emptyScene)},
			nil,
		))
		layout := uiplacements.NewLayout(owner, rev, recSheet, ovSheet).WithTimeline(adoptedTL)
		input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithTimeline(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, released, input)))

		bgKey := domaintest.Ok(t, uiplacements.ParsePlanKey("core/message.process-blocks:core/message.background-activity:visibility"))
		supKey := domaintest.Ok(t, uiplacements.ParsePlanKey("timeline:supervision:position"))
		sel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{bgKey, supKey}))
		applied := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, released,
			uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
		res := readApplied(applied)

		webTL := timelineCollector{positions: map[uiplacements.TimelineClass]uiplacements.TimelinePosition{}}
		domaintest.Ok(t, uiplacements.ProjectLayoutTimeline(res.layout, rec, webRegular)).Accept(&webTL)
		if webTL.positions[classSupervision] != inside {
			t.Fatalf("web:regular supervision = %+v, want inside (per-class wins over expanded fold)", webTL.positions[classSupervision])
		}
		for _, cl := range legacySeven[1:] {
			if webTL.positions[cl] != outside {
				t.Fatalf("web:regular %+v = %+v, want outside (moved by expanded fold)", cl, webTL.positions[cl])
			}
		}
	})
}
