package uiplacements_test

import (
	"slices"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

func TestPlanRapidInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		owner, _ := outcome.Unpack(uiplacements.ParseOwner("hub_public", "hub", "mgr"))
		rev, _ := outcome.Unpack(uiplacements.ParseRevision("rev-1"))
		fresh, _ := outcome.Unpack(uiplacements.ParseRevision("rev-2"))
		recDigest, _ := outcome.Unpack(uiplacements.ParseDigest("rec-1"))
		regionKey, _ := outcome.Unpack(uiplacements.ParseKey("core/rapid.region"))
		webRegular := uiplacements.ParseScope("web:regular")
		globalScope := uiplacements.ParseScope("global")
		visChoices := []string{"pinned", "more", "hidden"}
		var emptyIndent uiplacements.Indent
		var emptyStyle uiplacements.Style

		ids := []string{"core/rapid.a", "core/rapid.b", "core/rapid.c", "core/rapid.d"}
		unknownID := "core/rapid.unknown"
		protectedID := "core/rapid.protected"
		hosts := []uiplacements.Label{uiplacements.ParseLabel("web"), uiplacements.ParseLabel("ios")}
		groupA := uiplacements.ParseLabel("g1")
		groupB := uiplacements.ParseLabel("g2")

		recIDs := slices.Clone(ids)
		for i := len(recIDs) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "recSwap")
			recIDs[i], recIDs[j] = recIDs[j], recIDs[i]
		}
		recEntries := make([]uiplacements.Entry, 0, len(recIDs)+1)
		groupOf := map[string]uiplacements.Label{
			ids[0]: groupA, ids[1]: groupA,
			ids[2]: groupB, ids[3]: groupB,
			protectedID: groupA,
		}
		for _, id := range recIDs {
			k, _ := outcome.Unpack(uiplacements.ParseKey(id))
			v := visChoices[rapid.IntRange(0, 2).Draw(rt, "recVis_"+id)]
			recEntries = append(recEntries, uiplacements.NewEntry(
				k,
				opt.Some(uiplacements.NewBinding(groupOf[id], hosts)),
				uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility(v)), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()),
			))
		}
		protKey, _ := outcome.Unpack(uiplacements.ParseKey(protectedID))
		recEntries = append(recEntries, uiplacements.NewEntry(
			protKey,
			opt.Some(uiplacements.NewBinding(groupA, hosts)),
			uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("pinned")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()),
		))
		recLimit, _ := outcome.Unpack(uiplacements.ParseLimit(rapid.IntRange(1, 5).Draw(rt, "recLimit")))
		recBucket, _ := outcome.Unpack(uiplacements.RestoreBucket(
			uiplacements.NewLocation(globalScope, regionKey),
			recEntries, nil,
			uiplacements.NewStyle(opt.Some(recLimit), opt.None[uiplacements.Label](), emptyIndent),
		))
		recSheet, _ := outcome.Unpack(uiplacements.RestoreSheet([]uiplacements.Bucket{recBucket}))
		var emptyChoices uiplacements.Choices
		rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices)

		var baseEntries []uiplacements.Entry
		unkKey, _ := outcome.Unpack(uiplacements.ParseKey(unknownID))
		for idx, id := range ids {
			if idx == 1 {
				baseEntries = append(baseEntries, uiplacements.NewEntry(
					unkKey,
					opt.Some(uiplacements.NewBinding(groupA, hosts)),
					uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("pinned")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()),
				))
			}
			if idx == 2 {
				baseEntries = append(baseEntries, uiplacements.NewEntry(
					protKey,
					opt.Some(uiplacements.NewBinding(groupA, hosts)),
					uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("pinned")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()),
				))
			}
			if rapid.Bool().Draw(rt, "accept_"+id) {
				k, _ := outcome.Unpack(uiplacements.ParseKey(id))
				v := visChoices[rapid.IntRange(0, 2).Draw(rt, "baseVis_"+id)]
				baseEntries = append(baseEntries, uiplacements.NewEntry(
					k,
					opt.Some(uiplacements.NewBinding(groupOf[id], hosts)),
					uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility(v)), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()),
				))
			}
		}
		baseLimit, _ := outcome.Unpack(uiplacements.ParseLimit(rapid.IntRange(1, 5).Draw(rt, "baseLimit")))
		baseBucket, _ := outcome.Unpack(uiplacements.RestoreBucket(
			uiplacements.NewLocation(globalScope, regionKey),
			baseEntries, nil,
			uiplacements.NewStyle(opt.Some(baseLimit), opt.None[uiplacements.Label](), emptyIndent),
		))
		baseSheet, _ := outcome.Unpack(uiplacements.RestoreSheet([]uiplacements.Bucket{baseBucket}))

		var ovBuckets []uiplacements.Bucket
		scopeNames := []struct {
			name  string
			scope uiplacements.Scope
		}{{"global", globalScope}, {"web:regular", webRegular}}
		for _, item := range scopeNames {
			var ovEntries []uiplacements.Entry
			for _, id := range ids {
				if rapid.Bool().Draw(rt, "ov_"+item.name+"_"+id) {
					k, _ := outcome.Unpack(uiplacements.ParseKey(id))
					v := visChoices[rapid.IntRange(0, 2).Draw(rt, "ovVis_"+item.name+"_"+id)]
					ovEntries = append(ovEntries, uiplacements.NewEntry(
						k,
						opt.None[uiplacements.Binding](),
						uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility(v)), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()),
					))
				}
			}
			ovStyle := emptyStyle
			if rapid.Bool().Draw(rt, "ovLim_"+item.name) {
				lim, _ := outcome.Unpack(uiplacements.ParseLimit(rapid.IntRange(1, 5).Draw(rt, "ovLimVal_"+item.name)))
				ovStyle = uiplacements.NewStyle(opt.Some(lim), opt.None[uiplacements.Label](), emptyIndent)
			}
			if len(ovEntries) > 0 || ovStyle != emptyStyle {
				b, _ := outcome.Unpack(uiplacements.RestoreBucket(uiplacements.NewLocation(item.scope, regionKey), ovEntries, nil, ovStyle))
				ovBuckets = append(ovBuckets, b)
			}
		}
		overSheet, _ := outcome.Unpack(uiplacements.RestoreSheet(ovBuckets))
		layout := uiplacements.NewLayout(owner, rev, baseSheet, overSheet)

		loc := uiplacements.NewLocation(webRegular, regionKey)
		protRule, _ := outcome.Unpack(uiplacements.NewPlanEntryRule(
			uiplacements.NewTarget(loc, opt.Some(protKey)),
			uiplacements.PlanEntryPolicyProtected(),
		))
		overflowRule, _ := outcome.Unpack(uiplacements.ParseCountRule("overflow"))
		relTarget, _ := outcome.Unpack(uiplacements.NewReleasedTarget(uiplacements.NewLocation(webRegular, regionKey), opt.None[uiplacements.Label](), overflowRule))
		k0, _ := outcome.Unpack(uiplacements.ParseKey(ids[0]))
		k1, _ := outcome.Unpack(uiplacements.ParseKey(ids[1]))
		k2, _ := outcome.Unpack(uiplacements.ParseKey(ids[2]))
		k3, _ := outcome.Unpack(uiplacements.ParseKey(ids[3]))
		og1, _ := outcome.Unpack(uiplacements.NewOrderGroup([]uiplacements.Key{k0, k1, protKey}))
		og2, _ := outcome.Unpack(uiplacements.NewOrderGroup([]uiplacements.Key{k2, k3}))
		ogs, _ := outcome.Unpack(uiplacements.RestoreOrderGroups([]uiplacements.OrderGroup{og1, og2}))
		relRegion, _ := outcome.Unpack(uiplacements.RestoreReleasedRegion(relTarget, emptyStyle, nil))
		relRegion, _ = outcome.Unpack(relRegion.WithOrderGroups(ogs))
		emptyReleased, _ := outcome.Unpack(uiplacements.RestoreReleasedCatalog([]uiplacements.ReleasedRegion{relRegion}))
		catalog, _ := outcome.Unpack(uiplacements.NewPlanCatalog(nil, []uiplacements.PlanEntryRule{protRule}))
		input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]()).WithCatalog(catalog)

		plan, fail := outcome.Unpack(uiplacements.ProjectPlan(layout, rec, emptyReleased, input))
		if fail != nil {
			rt.Fatalf("ProjectPlan failed: %v", fail)
		}
		cp := readPlan(plan)
		if len(cp.changes) == 0 {
			return
		}

		globalBefore := ancestorOverridesFor(layout, globalScope)

		var selected []uiplacements.PlanKey
		selectedSet := make(map[uiplacements.PlanKey]bool)
		for idx, c := range cp.changes {
			if rapid.Bool().Draw(rt, "sel_"+string(rune('a'+idx))) {
				selected = append(selected, c.key)
				selectedSet[c.key] = true
			}
		}
		if len(selected) == 0 {
			selected = append(selected, cp.changes[0].key)
			selectedSet[cp.changes[0].key] = true
		}
		sel, fail := outcome.Unpack(uiplacements.NewPlanSelection(selected))
		if fail != nil {
			rt.Fatalf("NewPlanSelection failed: %v", fail)
		}

		applied, fail := outcome.Unpack(uiplacements.DecidePlan(layout, rec, emptyReleased,
			uiplacements.NewApplyPlanRequest(owner, rev, cp.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
		if fail != nil {
			rt.Fatalf("DecidePlan failed: %v", fail)
		}
		res := readApplied(applied)

		// Invariant 1: Global ancestor overrides are NEVER mutated by editing web:regular.
		globalAfter := ancestorOverridesFor(res.layout, globalScope)
		if !slices.Equal(globalBefore, globalAfter) {
			rt.Fatalf("global ancestor overrides mutated")
		}

		// Invariant 2: Protected entry never appears in changes.
		for _, c := range cp.changes {
			if c.entry == opt.Some(protKey) {
				rt.Fatalf("protected entry emitted change")
			}
		}

		// Invariant 3: Re-planning after applying selected changes must NOT re-emit any selected non-order change.
		nextPlan, fail := outcome.Unpack(uiplacements.ProjectPlan(res.layout, rec, emptyReleased, input))
		if fail != nil {
			rt.Fatalf("re-plan failed: %v", fail)
		}
		nextCP := readPlan(nextPlan)
		orderLeaf := uiplacements.ParseLeaf("order")
		for _, c := range nextCP.changes {
			if selectedSet[c.key] && c.leaf != orderLeaf {
				rt.Fatalf("selected non-order change still present after apply")
			}
		}

		// Invariant 4: Unknown entry never leaked into web:regular baseline/override order.
		snap := inspectLayout(res.layout)
		for _, sheet := range [][]bucketView{snap.baseline, snap.overrides} {
			for _, b := range sheet {
				if b.scope == webRegular && slices.Contains(b.order, unkKey) {
					rt.Fatalf("unknown entry leaked into web:regular order")
				}
			}
		}
	})
}

type overrideSig struct {
	limit   opt.Option[uiplacements.Limit]
	entryID uiplacements.Key
	vis     opt.Option[uiplacements.Visibility]
	ordID   uiplacements.Key
}

func ancestorOverridesFor(l uiplacements.Layout, scope uiplacements.Scope) []overrideSig {
	snap := inspectLayout(l)
	var out []overrideSig
	for _, b := range snap.overrides {
		if b.scope != scope {
			continue
		}
		if !b.limit.IsNone() {
			out = append(out, overrideSig{limit: b.limit})
		}
		for _, e := range b.entries {
			out = append(out, overrideSig{entryID: e.id, vis: e.visibility})
		}
		for _, id := range b.order {
			out = append(out, overrideSig{ordID: id})
		}
	}
	return out
}
