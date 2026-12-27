package uiplacements_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"pgregory.net/rapid"
)

type rpTimelineLayer struct {
	position   string
	disclosure string
	grouping   string
	style      string
}

type rpTimelineProjection struct {
	position        uiplacements.TimelinePosition
	disclosure      uiplacements.TimelineDisclosure
	grouping        uiplacements.TimelineGrouping
	style           uiplacements.TimelineStyle
	positionScope   uiplacements.Scope
	disclosureScope uiplacements.Scope
	groupingScope   uiplacements.Scope
	styleScope      uiplacements.Scope
}

func (v *rpTimelineProjection) VisitTimelinePosition(class uiplacements.TimelineClass, value uiplacements.TimelinePosition, scope uiplacements.Scope) {
	if class == rpTimelineClass("mode_change") {
		v.position, v.positionScope = value, scope
	}
}

func (v *rpTimelineProjection) VisitTimelineDisclosure(class uiplacements.TimelineClass, value uiplacements.TimelineDisclosure, scope uiplacements.Scope) {
	if class == rpTimelineClass("mode_change") {
		v.disclosure, v.disclosureScope = value, scope
	}
}

func (v *rpTimelineProjection) VisitTimelineGrouping(class uiplacements.TimelineClass, value uiplacements.TimelineGrouping, scope uiplacements.Scope) {
	if class == rpTimelineClass("mode_change") {
		v.grouping, v.groupingScope = value, scope
	}
}

func (v *rpTimelineProjection) VisitTimelineStyle(class uiplacements.TimelineClass, value uiplacements.TimelineStyle, scope uiplacements.Scope) {
	if class == rpTimelineClass("mode_change") {
		v.style, v.styleScope = value, scope
	}
}

func rpTimelineClass(raw string) uiplacements.TimelineClass {
	class, _ := outcome.Unpack(uiplacements.ParseStoredTimelineClass(raw))
	return class
}

func rpTimelinePosition(raw string) uiplacements.TimelinePosition {
	return outcome.Must("timeline position", uiplacements.ParseTimelinePosition(raw))
}

func rpTimelineDisclosure(raw string) uiplacements.TimelineDisclosure {
	return outcome.Must("timeline disclosure", uiplacements.ParseTimelineDisclosure(raw))
}

func rpTimelineGrouping(raw string) uiplacements.TimelineGrouping {
	return outcome.Must("timeline grouping", uiplacements.ParseTimelineGrouping(raw))
}

func rpTimelineStyle(raw string) uiplacements.TimelineStyle {
	return outcome.Must("timeline style", uiplacements.ParseTimelineStyle(raw))
}

func rpTimelinePositionOption(raw string) opt.Option[uiplacements.TimelinePosition] {
	if raw == "" {
		return opt.None[uiplacements.TimelinePosition]()
	}
	return opt.Some(rpTimelinePosition(raw))
}

func rpTimelineDisclosureOption(raw string) opt.Option[uiplacements.TimelineDisclosure] {
	if raw == "" {
		return opt.None[uiplacements.TimelineDisclosure]()
	}
	return opt.Some(rpTimelineDisclosure(raw))
}

func rpTimelineGroupingOption(raw string) opt.Option[uiplacements.TimelineGrouping] {
	if raw == "" {
		return opt.None[uiplacements.TimelineGrouping]()
	}
	return opt.Some(rpTimelineGrouping(raw))
}

func rpTimelineStyleOption(raw string) opt.Option[uiplacements.TimelineStyle] {
	if raw == "" {
		return opt.None[uiplacements.TimelineStyle]()
	}
	return opt.Some(rpTimelineStyle(raw))
}

func rpTimelineBucket(scope string, layer rpTimelineLayer) uiplacements.TimelineBucket {
	var entries []uiplacements.TimelineEntry
	if layer.position != "" {
		entries = append(entries, uiplacements.NewTimelineEntry(
			rpTimelineClass("mode_change"), rpTimelinePositionOption(layer.position)))
	}
	return uiplacements.NewTimelineBucket(uiplacements.ParseScope(scope), entries, uiplacements.NewTimelineScene(
		rpTimelineDisclosureOption(layer.disclosure), rpTimelineGroupingOption(layer.grouping), rpTimelineStyleOption(layer.style)))
}

func rpTimelineLayerDraw(t *rapid.T, prefix string) rpTimelineLayer {
	draw := func(name string, values []string) string {
		if !rapid.Bool().Draw(t, prefix+"-set-"+name) {
			return ""
		}
		return rapid.SampledFrom(values).Draw(t, prefix+"-"+name)
	}
	return rpTimelineLayer{
		position:   draw("position", []string{"inside", "outside"}),
		disclosure: draw("disclosure", []string{"collapsed", "expanded"}),
		grouping:   draw("grouping", []string{"adjacent", "same_class", "single"}),
		style:      draw("style", []string{"compact", "card"}),
	}
}

// TestTimelineRapidInheritanceIsMonotonicPerLeaf applies random independent leaves through global -> form factor ->
// client in baseline and then overrides. The narrowest later writer must win each leaf without disturbing siblings.
func TestTimelineRapidInheritanceIsMonotonicPerLeaf(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		form := rapid.SampledFrom([]string{"compact", "regular"}).Draw(t, "form")
		scopes := []string{"global", form, "web:" + form}
		var baseline, overrides []uiplacements.TimelineBucket
		var baselineModel, overrideModel [3]rpTimelineLayer
		for i, scope := range scopes {
			baselineModel[i] = rpTimelineLayerDraw(t, "baseline-"+scope)
			if baselineModel[i] != (rpTimelineLayer{}) {
				baseline = append(baseline, rpTimelineBucket(scope, baselineModel[i]))
			}
			overrideModel[i] = rpTimelineLayerDraw(t, "override-"+scope)
			if overrideModel[i] != (rpTimelineLayer{}) {
				overrides = append(overrides, rpTimelineBucket(scope, overrideModel[i]))
			}
		}
		timeline, failure := outcome.Unpack(uiplacements.RestoreTimeline(
			uiplacements.ParseTimelineAdoption("adopted"), baseline, overrides))
		if failure != nil {
			t.Fatalf("restore: %v", failure)
		}
		recommendation := uiplacements.NewTimelineRecommendation(nil, nil)
		view, failure := outcome.Unpack(uiplacements.ProjectTimeline(timeline, recommendation, uiplacements.ParseScope(scopes[2])))
		if failure != nil {
			t.Fatalf("project: %v", failure)
		}
		got := &rpTimelineProjection{}
		view.Accept(got)

		want := rpTimelineProjection{}
		apply := func(scope string, layer rpTimelineLayer) {
			if layer.position != "" {
				want.position, want.positionScope = rpTimelinePosition(layer.position), uiplacements.ParseScope(scope)
			}
			if layer.disclosure != "" {
				want.disclosure, want.disclosureScope = rpTimelineDisclosure(layer.disclosure), uiplacements.ParseScope(scope)
			}
			if layer.grouping != "" {
				want.grouping, want.groupingScope = rpTimelineGrouping(layer.grouping), uiplacements.ParseScope(scope)
			}
			if layer.style != "" {
				want.style, want.styleScope = rpTimelineStyle(layer.style), uiplacements.ParseScope(scope)
			}
		}
		for i, scope := range scopes {
			apply(scope, baselineModel[i])
		}
		for i, scope := range scopes {
			apply(scope, overrideModel[i])
		}
		if *got != want {
			t.Fatalf("projection mismatch:\n got %+v\nwant %+v", *got, want)
		}
	})
}

func TestTimelineRapidHardLockedClassesAlwaysRejected(t *testing.T) {
	owner := mustRPOwner("hub_public", "example-hub", "layout-manager")
	emptySheet, failure := outcome.Unpack(uiplacements.RestoreSheet(nil))
	if failure != nil {
		t.Fatal(failure)
	}
	layout := uiplacements.NewLayout(owner, mustRPRevision("timeline-base"), emptySheet, emptySheet)
	digest, failure := outcome.Unpack(uiplacements.ParseDigest("timeline-digest"))
	if failure != nil {
		t.Fatal(failure)
	}
	choices, failure := outcome.Unpack(uiplacements.NewChoices(nil, nil, nil))
	if failure != nil {
		t.Fatal(failure)
	}
	recommendation := uiplacements.NewRecommendation(digest, emptySheet, choices)
	rapid.Check(t, func(t *rapid.T) {
		class := rapid.SampledFrom([]string{"protected", "unknown", "future_unregistered", ""}).Draw(t, "class")
		command := uiplacements.NewSetTimelinePosition(
			uiplacements.ParseScope("global"), rpTimelineClass(class),
			outcome.Must("timeline position", uiplacements.ParseTimelinePosition("inside")))
		batch := uiplacements.NewBatch(owner, mustRPRevision("timeline-base"), []uiplacements.Command{command})
		if _, failure := outcome.Unpack(uiplacements.Decide(layout, recommendation, batch, mustRPRevision("timeline-next"))); failure == nil {
			t.Fatalf("class %q was accepted", class)
		}
	})
}

type rpTimelineClassMap map[uiplacements.TimelineClass]uiplacements.TimelinePosition

func (m rpTimelineClassMap) VisitTimelinePosition(class uiplacements.TimelineClass, pos uiplacements.TimelinePosition, _ uiplacements.Scope) {
	m[class] = pos
}
func (rpTimelineClassMap) VisitTimelineDisclosure(uiplacements.TimelineClass, uiplacements.TimelineDisclosure, uiplacements.Scope) {
}
func (rpTimelineClassMap) VisitTimelineGrouping(uiplacements.TimelineClass, uiplacements.TimelineGrouping, uiplacements.Scope) {
}
func (rpTimelineClassMap) VisitTimelineStyle(uiplacements.TimelineClass, uiplacements.TimelineStyle, uiplacements.Scope) {
}

func rpAllTimelineClasses() []uiplacements.TimelineClass {
	var classes []uiplacements.TimelineClass
	uiplacements.NewTimelineClassCatalog().Accept(rpClassCollector{fn: func(c uiplacements.TimelineClass) {
		classes = append(classes, c)
	}})
	return classes
}

type rpClassCollector struct {
	fn func(uiplacements.TimelineClass)
}

func (c rpClassCollector) VisitTimelineClass(class uiplacements.TimelineClass) { c.fn(class) }

// TestTimelineRapidMixedFoldAndPositionBatchEqualsSequential verifies that any arbitrary sequence of
// [NewApplyLegacyFold, NewSetTimelinePosition, NewClearTimelineOverride] commands executed in one Decide batch
// yields the exact same effective positions across all scopes and the same derived legacy fold as executing
// each command one-by-one in order.
func TestTimelineRapidMixedFoldAndPositionBatchEqualsSequential(t *testing.T) {
	owner := mustRPOwner("hub_public", "example-hub", "layout-manager")
	emptySheet, failure := outcome.Unpack(uiplacements.RestoreSheet(nil))
	if failure != nil {
		t.Fatal(failure)
	}
	digest, failure := outcome.Unpack(uiplacements.ParseDigest("mixed-digest"))
	if failure != nil {
		t.Fatal(failure)
	}
	choices, failure := outcome.Unpack(uiplacements.NewChoices(nil, nil, nil))
	if failure != nil {
		t.Fatal(failure)
	}
	allClasses := rpAllTimelineClasses()
	inside := rpTimelinePosition("inside")
	outside := rpTimelinePosition("outside")
	var legacyClasses []uiplacements.TimelineClass
	uiplacements.NewLegacyTimelineFoldClassCatalog().Accept(rpClassCollector{fn: func(c uiplacements.TimelineClass) {
		legacyClasses = append(legacyClasses, c)
	}})
	legacySet := make(map[uiplacements.TimelineClass]bool, len(legacyClasses))
	for _, class := range legacyClasses {
		legacySet[class] = true
	}
	defaults := make([]uiplacements.TimelineEntry, 0, len(allClasses))
	for _, class := range allClasses {
		pos := outside
		if legacySet[class] {
			pos = inside
		}
		defaults = append(defaults, uiplacements.NewTimelineEntry(class, opt.Some(pos)))
	}
	globalScope := uiplacements.ParseScope("global")
	var emptyScene uiplacements.TimelineScene
	baselineBucket := uiplacements.NewTimelineBucket(globalScope, defaults, emptyScene)
	rec := uiplacements.NewRecommendation(digest, emptySheet, choices).
		WithTimeline(uiplacements.NewTimelineRecommendation([]uiplacements.TimelineBucket{baselineBucket}, defaults))
	scopes := []uiplacements.Scope{
		globalScope,
		uiplacements.ParseScope("regular"),
		uiplacements.ParseScope("web:regular"),
		uiplacements.ParseScope("ios:compact"),
	}
	posLeaf := outcome.Must("position leaf", uiplacements.ParseTimelineLeaf("position"))

	rapid.Check(t, func(t *rapid.T) {
		initFolded := rapid.Bool().Draw(t, "initFolded")
		initPos := outside
		if initFolded {
			initPos = inside
		}
		baseLayout := uiplacements.NewLayout(owner, mustRPRevision("r0"), emptySheet, emptySheet)
		takeOver := uiplacements.NewTakeOverTimeline(
			mustRPRevision("r0"), digest,
			uiplacements.NewTimelineSeed(initPos, legacyClasses),
			outcome.Must("discard", uiplacements.ParseInactiveChoicePolicy("discard")),
		)
		startLayout, fail := outcome.Unpack(uiplacements.Decide(baseLayout, rec, uiplacements.NewBatch(owner, mustRPRevision("r0"), []uiplacements.Command{takeOver}), mustRPRevision("r1")))
		if fail != nil {
			t.Fatalf("takeover: %v", fail)
		}

		// Optional pre-existing narrow override so narrow preservation is exercised in every run.
		startRev := mustRPRevision("r1")
		if rapid.Bool().Draw(t, "seedNarrow") {
			narrowScope := rapid.SampledFrom([]uiplacements.Scope{uiplacements.ParseScope("web:regular"), uiplacements.ParseScope("ios:compact")}).Draw(t, "narrowScope")
			narrowClass := rapid.SampledFrom(allClasses).Draw(t, "narrowClass")
			narrowPos := rapid.SampledFrom([]uiplacements.TimelinePosition{inside, outside}).Draw(t, "narrowPos")
			var seedFail uiplacements.Fail
			startLayout, seedFail = outcome.Unpack(uiplacements.Decide(startLayout, rec,
				uiplacements.NewBatch(owner, startRev, []uiplacements.Command{uiplacements.NewSetTimelinePosition(narrowScope, narrowClass, narrowPos)}),
				mustRPRevision("r2")))
			if seedFail != nil {
				t.Fatalf("seed narrow: %v", seedFail)
			}
			startRev = mustRPRevision("r2")
		}

		n := rapid.IntRange(1, 8).Draw(t, "cmdCount")
		cmds := make([]uiplacements.Command, 0, n)
		for i := range n {
			kind := rapid.IntRange(0, 2).Draw(t, "kind")
			switch kind {
			case 0:
				rawFold := rapid.SampledFrom([]string{"folded", "expanded"}).Draw(t, "fold")
				cmds = append(cmds, uiplacements.NewApplyLegacyFold(outcome.Must("fold", uiplacements.ParseLegacyFoldState(rawFold))))
			case 1:
				sc := rapid.SampledFrom(scopes).Draw(t, "scope")
				cl := rapid.SampledFrom(allClasses).Draw(t, "class")
				pos := rapid.SampledFrom([]uiplacements.TimelinePosition{inside, outside}).Draw(t, "pos")
				cmds = append(cmds, uiplacements.NewSetTimelinePosition(sc, cl, pos))
			default:
				sc := rapid.SampledFrom(scopes).Draw(t, "clearScope")
				cl := rapid.SampledFrom(allClasses).Draw(t, "clearClass")
				cmds = append(cmds, uiplacements.NewClearTimelineOverride(sc, posLeaf, opt.Some(cl)))
			}
			_ = i
		}

		// Execute all commands in one batch.
		batched, bFail := outcome.Unpack(uiplacements.Decide(startLayout, rec, uiplacements.NewBatch(owner, startRev, cmds), mustRPRevision("batch-done")))
		if bFail != nil {
			t.Fatalf("batched Decide failed: %v", bFail)
		}

		// Execute the exact same commands one-by-one sequentially.
		seq := startLayout
		seqRev := startRev
		for i, cmd := range cmds {
			nextRev := mustRPRevision("seq-" + string(rune('a'+i)))
			var sFail uiplacements.Fail
			seq, sFail = outcome.Unpack(uiplacements.Decide(seq, rec, uiplacements.NewBatch(owner, seqRev, []uiplacements.Command{cmd}), nextRev))
			if sFail != nil {
				t.Fatalf("sequential Decide step %d failed: %v", i, sFail)
			}
			seqRev = nextRev
		}

		// Compare derived legacy fold and effective positions across every scope.
		batchedFold, bfFail := outcome.Unpack(uiplacements.DerivedLayoutLegacyFold(batched, rec))
		seqFold, sfFail := outcome.Unpack(uiplacements.DerivedLayoutLegacyFold(seq, rec))
		if bfFail != nil || sfFail != nil || batchedFold != seqFold {
			t.Fatalf("derived fold mismatch: batched=%v (%v) seq=%v (%v)", batchedFold, bfFail, seqFold, sfFail)
		}
		for _, sc := range scopes {
			bMap := rpTimelineClassMap{}
			sMap := rpTimelineClassMap{}
			bView, bvFail := outcome.Unpack(uiplacements.ProjectLayoutTimeline(batched, rec, sc))
			sView, svFail := outcome.Unpack(uiplacements.ProjectLayoutTimeline(seq, rec, sc))
			if bvFail != nil || svFail != nil {
				t.Fatalf("project %+v: %v / %v", sc, bvFail, svFail)
			}
			bView.Accept(bMap)
			sView.Accept(sMap)
			for _, cl := range allClasses {
				if bMap[cl] != sMap[cl] {
					t.Fatalf("scope %+v class %+v: batched=%+v seq=%+v", sc, cl, bMap[cl], sMap[cl])
				}
			}
		}
	})
}
