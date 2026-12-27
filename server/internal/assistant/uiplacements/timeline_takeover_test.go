package uiplacements_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

func mustClass(t *testing.T, raw string) uiplacements.TimelineClass {
	t.Helper()
	return outcome.Must("class "+raw, uiplacements.ParseTimelineClass(raw))
}

func mustPos(t *testing.T, raw string) uiplacements.TimelinePosition {
	t.Helper()
	return outcome.Must("position "+raw, uiplacements.ParseTimelinePosition(raw))
}

func mustFoldState(t *testing.T, raw string) uiplacements.LegacyFoldState {
	t.Helper()
	return outcome.Must("fold "+raw, uiplacements.ParseLegacyFoldState(raw))
}

func mustPolicy(t *testing.T, raw string) uiplacements.InactiveChoicePolicy {
	t.Helper()
	return outcome.Must("policy "+raw, uiplacements.ParseInactiveChoicePolicy(raw))
}

type classCollector struct{ classes []uiplacements.TimelineClass }

func (c *classCollector) VisitTimelineClass(class uiplacements.TimelineClass) {
	c.classes = append(c.classes, class)
}

type positionMapVisitor struct {
	positions map[uiplacements.TimelineClass]uiplacements.TimelinePosition
}

func (v *positionMapVisitor) VisitTimelinePosition(class uiplacements.TimelineClass, pos uiplacements.TimelinePosition, _ uiplacements.Scope) {
	v.positions[class] = pos
}
func (v *positionMapVisitor) VisitTimelineDisclosure(uiplacements.TimelineClass, uiplacements.TimelineDisclosure, uiplacements.Scope) {
}
func (v *positionMapVisitor) VisitTimelineGrouping(uiplacements.TimelineClass, uiplacements.TimelineGrouping, uiplacements.Scope) {
}
func (v *positionMapVisitor) VisitTimelineStyle(uiplacements.TimelineClass, uiplacements.TimelineStyle, uiplacements.Scope) {
}

func timelineTakeoverFixture(t *testing.T) (uiplacements.Owner, uiplacements.Layout, uiplacements.Recommendation) {
	t.Helper()
	owner := outcome.Must("owner", uiplacements.ParseOwner("hub_public", "hub-1", "assistant"))
	rev := outcome.Must("rev", uiplacements.ParseRevision("r1"))
	digest := outcome.Must("digest", uiplacements.ParseDigest("d1"))
	sheet := outcome.Must("sheet", uiplacements.RestoreSheet(nil))
	choices := outcome.Must("choices", uiplacements.NewChoices(nil, nil, nil))

	var allClasses classCollector
	uiplacements.NewTimelineClassCatalog().Accept(&allClasses)
	var legacyClasses classCollector
	uiplacements.NewLegacyTimelineFoldClassCatalog().Accept(&legacyClasses)

	inside := mustPos(t, "inside")
	outside := mustPos(t, "outside")
	defaults := make([]uiplacements.TimelineEntry, 0, len(allClasses.classes))
	for _, class := range allClasses.classes {
		pos := outside
		if slices.Contains(legacyClasses.classes, class) {
			pos = inside
		}
		defaults = append(defaults, uiplacements.NewTimelineEntry(class, opt.Some(pos)))
	}
	scene := uiplacements.NewTimelineScene(
		opt.Some(outcome.Must("disclosure", uiplacements.ParseTimelineDisclosure("collapsed"))),
		opt.Some(outcome.Must("grouping", uiplacements.ParseTimelineGrouping("adjacent"))),
		opt.Some(outcome.Must("style", uiplacements.ParseTimelineStyle("compact"))),
	)
	baseline := []uiplacements.TimelineBucket{
		uiplacements.NewTimelineBucket(uiplacements.ParseScope("global"), defaults, scene),
	}
	rec := uiplacements.NewRecommendation(digest, sheet, choices).
		WithTimeline(uiplacements.NewTimelineRecommendation(baseline, defaults))
	layout := uiplacements.NewLayout(owner, rev, sheet, sheet)
	return owner, layout, rec
}

func legacySeed(t *testing.T, pos string) uiplacements.TimelineSeed {
	t.Helper()
	var c classCollector
	uiplacements.NewLegacyTimelineFoldClassCatalog().Accept(&c)
	return uiplacements.NewTimelineSeed(mustPos(t, pos), c.classes)
}

func projectPositions(t *testing.T, layout uiplacements.Layout, rec uiplacements.Recommendation, scope string) map[uiplacements.TimelineClass]uiplacements.TimelinePosition {
	t.Helper()
	view := outcome.Must("project", uiplacements.ProjectLayoutTimeline(layout, rec, uiplacements.ParseScope(scope)))
	v := &positionMapVisitor{positions: map[uiplacements.TimelineClass]uiplacements.TimelinePosition{}}
	view.Accept(v)
	return v.positions
}

func TestTakeOverTimelineSeedsFromPublicOwnerFoldAndHandlesInactiveChoices(t *testing.T) {
	owner, baseLayout, rec := timelineTakeoverFixture(t)
	r1 := outcome.Must("r1", uiplacements.ParseRevision("r1"))
	r2 := outcome.Must("r2", uiplacements.ParseRevision("r2"))
	r3 := outcome.Must("r3", uiplacements.ParseRevision("r3"))
	d1 := outcome.Must("d1", uiplacements.ParseDigest("d1"))
	inside := mustPos(t, "inside")
	outside := mustPos(t, "outside")
	supervision := mustClass(t, "supervision")
	patrol := mustClass(t, "patrol_followup")
	modeChange := mustClass(t, "mode_change")

	// Seed an inactive pre-takeover override while unadopted.
	preEdit := uiplacements.NewBatch(owner, r1, []uiplacements.Command{
		uiplacements.NewSetTimelinePosition(uiplacements.ParseScope("web:regular"), modeChange, inside),
	})
	withInactive := outcome.Must("pre-edit", uiplacements.Decide(baseLayout, rec, preEdit, r2))
	if withInactive.TimelineAdopted() {
		t.Fatal("pre-takeover edit unexpectedly adopted timeline")
	}

	t.Run("keep_inactive_choices=true with fold off and trailing edit in one commit", func(t *testing.T) {
		batch := uiplacements.NewBatch(owner, r2, []uiplacements.Command{
			uiplacements.NewTakeOverTimeline(r2, d1, legacySeed(t, "outside"), mustPolicy(t, "keep")),
			uiplacements.NewSetTimelinePosition(uiplacements.ParseScope("global"), supervision, inside),
		})
		taken := outcome.Must("takeover keep", uiplacements.Decide(withInactive, rec, batch, r3))
		if !taken.TimelineAdopted() {
			t.Fatal("takeover did not mark timeline adopted")
		}
		global := projectPositions(t, taken, rec, "global")
		if global[supervision] != inside {
			t.Fatalf("trailing edit missing: supervision=%+v", global[supervision])
		}
		if global[patrol] != outside {
			t.Fatalf("expanded fold seed did not seed outside: patrol_followup=%+v", global[patrol])
		}
		web := projectPositions(t, taken, rec, "web:regular")
		if web[modeChange] != inside {
			t.Fatalf("inactive choice was not kept: mode_change=%+v", web[modeChange])
		}
		derived := outcome.Must("derived", uiplacements.DerivedLayoutLegacyFold(taken, rec))
		if !derived.IsFolded() {
			t.Fatalf("derived fold = %+v, want folded because supervision is inside", derived)
		}
	})

	t.Run("keep_inactive_choices=false drops pre-takeover overrides", func(t *testing.T) {
		batch := uiplacements.NewBatch(owner, r2, []uiplacements.Command{
			uiplacements.NewTakeOverTimeline(r2, d1, legacySeed(t, "outside"), mustPolicy(t, "discard")),
		})
		taken := outcome.Must("takeover discard", uiplacements.Decide(withInactive, rec, batch, r3))
		web := projectPositions(t, taken, rec, "web:regular")
		if web[modeChange] != outside {
			t.Fatalf("inactive choice was not discarded: mode_change=%+v", web[modeChange])
		}
		derived := outcome.Must("derived", uiplacements.DerivedLayoutLegacyFold(taken, rec))
		if !derived.IsExpanded() {
			t.Fatalf("derived fold = %+v, want expanded", derived)
		}
	})
}

func TestTakeOverTimelineBatchRulesAndConflictWhenAlreadyAdopted(t *testing.T) {
	owner, layout, rec := timelineTakeoverFixture(t)
	r1 := outcome.Must("r1", uiplacements.ParseRevision("r1"))
	r2 := outcome.Must("r2", uiplacements.ParseRevision("r2"))
	r3 := outcome.Must("r3", uiplacements.ParseRevision("r3"))
	d1 := outcome.Must("d1", uiplacements.ParseDigest("d1"))

	// Must be first op.
	_, failure := outcome.Unpack(uiplacements.Decide(layout, rec, uiplacements.NewBatch(owner, r1, []uiplacements.Command{
		uiplacements.NewSetTimelinePosition(uiplacements.ParseScope("global"), mustClass(t, "mode_change"), mustPos(t, "inside")),
		uiplacements.NewTakeOverTimeline(r1, d1, legacySeed(t, "inside"), mustPolicy(t, "discard")),
	}), r2))
	if failure == nil {
		t.Fatal("non-first take_over_timeline should fail")
	}

	// Trailing non-timeline op must fail.
	_, failure = outcome.Unpack(uiplacements.Decide(layout, rec, uiplacements.NewBatch(owner, r1, []uiplacements.Command{
		uiplacements.NewTakeOverTimeline(r1, d1, legacySeed(t, "inside"), mustPolicy(t, "discard")),
		uiplacements.NewAdoptTimelineBaseline(r1, d1, legacySeed(t, "inside")),
	}), r2))
	if failure == nil {
		t.Fatal("take_over_timeline followed by adopt_timeline_baseline should fail")
	}

	// Succeed once, then second takeover must fail (conflict rejection code verified in adapter/HTTP tests).
	taken := outcome.Must("takeover", uiplacements.Decide(layout, rec, uiplacements.NewBatch(owner, r1, []uiplacements.Command{
		uiplacements.NewTakeOverTimeline(r1, d1, legacySeed(t, "inside"), mustPolicy(t, "discard")),
	}), r2))
	_, failure = outcome.Unpack(uiplacements.Decide(taken, rec, uiplacements.NewBatch(owner, r2, []uiplacements.Command{
		uiplacements.NewTakeOverTimeline(r2, d1, legacySeed(t, "inside"), mustPolicy(t, "discard")),
	}), r3))
	if failure == nil {
		t.Fatal("second take_over_timeline should fail with conflict")
	}
}

func TestApplyLegacyFoldSameValueNoOpAndGlobalSevenClassSwitchPreservesNarrow(t *testing.T) {
	owner, layout, rec := timelineTakeoverFixture(t)
	r1 := outcome.Must("r1", uiplacements.ParseRevision("r1"))
	r2 := outcome.Must("r2", uiplacements.ParseRevision("r2"))
	r3 := outcome.Must("r3", uiplacements.ParseRevision("r3"))
	r4 := outcome.Must("r4", uiplacements.ParseRevision("r4"))
	r5 := outcome.Must("r5", uiplacements.ParseRevision("r5"))
	d1 := outcome.Must("d1", uiplacements.ParseDigest("d1"))
	inside := mustPos(t, "inside")
	outside := mustPos(t, "outside")
	supervision := mustClass(t, "supervision")
	patrol := mustClass(t, "patrol_followup")
	modeChange := mustClass(t, "mode_change")

	// Take over with folded=true, then customize: supervision=outside globally, web:regular keeps patrol_followup=outside,
	// and non-legacy class mode_change=inside globally.
	taken := outcome.Must("takeover", uiplacements.Decide(layout, rec, uiplacements.NewBatch(owner, r1, []uiplacements.Command{
		uiplacements.NewTakeOverTimeline(r1, d1, legacySeed(t, "inside"), mustPolicy(t, "discard")),
		uiplacements.NewSetTimelinePosition(uiplacements.ParseScope("global"), supervision, outside),
		uiplacements.NewSetTimelinePosition(uiplacements.ParseScope("global"), modeChange, inside),
		uiplacements.NewSetTimelinePosition(uiplacements.ParseScope("web:regular"), patrol, outside),
	}), r2))

	// Derived fold is still folded (6 of 7 global legacy classes are inside).
	// Writing folded (same value) must preserve fine-grained supervision=outside!
	same := outcome.Must("same-value fold", uiplacements.Decide(taken, rec, uiplacements.NewBatch(owner, r2, []uiplacements.Command{
		uiplacements.NewApplyLegacyFold(mustFoldState(t, "folded")),
	}), r3))
	globalSame := projectPositions(t, same, rec, "global")
	if globalSame[supervision] != outside || globalSame[patrol] != inside || globalSame[modeChange] != inside {
		t.Fatalf("same-value legacy fold altered fine-grained positions: %+v", globalSame)
	}

	// Writing expanded (different value) moves all 7 global legacy classes outside, leaves mode_change and narrow scope untouched.
	expanded := outcome.Must("expand fold", uiplacements.Decide(same, rec, uiplacements.NewBatch(owner, r3, []uiplacements.Command{
		uiplacements.NewApplyLegacyFold(mustFoldState(t, "expanded")),
	}), r4))
	var legacy classCollector
	uiplacements.NewLegacyTimelineFoldClassCatalog().Accept(&legacy)
	globalExpanded := projectPositions(t, expanded, rec, "global")
	for _, class := range legacy.classes {
		if globalExpanded[class] != outside {
			t.Fatalf("global %+v = %+v, want outside", class, globalExpanded[class])
		}
	}
	if globalExpanded[modeChange] != inside {
		t.Fatalf("non-legacy class changed: mode_change=%+v", globalExpanded[modeChange])
	}
	if got := outcome.Must("derived expanded", uiplacements.DerivedLayoutLegacyFold(expanded, rec)); !got.IsExpanded() {
		t.Fatalf("derived = %+v, want expanded", got)
	}

	// Writing folded again moves all 7 global legacy classes inside, while web:regular narrow override stays outside!
	refolded := outcome.Must("refold", uiplacements.Decide(expanded, rec, uiplacements.NewBatch(owner, r4, []uiplacements.Command{
		uiplacements.NewApplyLegacyFold(mustFoldState(t, "folded")),
	}), r5))
	globalRefolded := projectPositions(t, refolded, rec, "global")
	for _, class := range legacy.classes {
		if globalRefolded[class] != inside {
			t.Fatalf("global %+v = %+v, want inside", class, globalRefolded[class])
		}
	}
	webRefolded := projectPositions(t, refolded, rec, "web:regular")
	if webRefolded[patrol] != outside {
		t.Fatalf("narrow override clobbered by global legacy fold: web:regular patrol_followup=%+v", webRefolded[patrol])
	}
}

type bucketCollector struct {
	scope   uiplacements.Scope
	entries map[uiplacements.TimelineClass]uiplacements.TimelinePosition
}

func (b *bucketCollector) VisitTimelineBucket(scope uiplacements.Scope, _ opt.Option[uiplacements.TimelineDisclosure], _ opt.Option[uiplacements.TimelineGrouping], _ opt.Option[uiplacements.TimelineStyle]) {
	b.scope = scope
}
func (b *bucketCollector) VisitTimelineEntry(class uiplacements.TimelineClass, pos opt.Option[uiplacements.TimelinePosition]) {
	pos.Match(func(value uiplacements.TimelinePosition) { b.entries[class] = value }, func() {})
}

func TestLegacyFoldPresetBucketForCompactFocus(t *testing.T) {
	bucket := outcome.Must("preset bucket", uiplacements.LegacyFoldPresetBucket(mustFoldState(t, "folded")))
	col := &bucketCollector{entries: map[uiplacements.TimelineClass]uiplacements.TimelinePosition{}}
	bucket.Accept(col)
	if col.scope != uiplacements.ParseScope("global") || len(col.entries) != 7 {
		t.Fatalf("preset bucket scope=%+v entries=%+v", col.scope, col.entries)
	}
	var legacy classCollector
	uiplacements.NewLegacyTimelineFoldClassCatalog().Accept(&legacy)
	inside := mustPos(t, "inside")
	for _, class := range legacy.classes {
		if col.entries[class] != inside {
			t.Fatalf("compact_focus preset target %+v = %+v, want inside", class, col.entries[class])
		}
	}
}
