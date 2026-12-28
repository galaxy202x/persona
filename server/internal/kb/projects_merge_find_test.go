package kb

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestFindProjectFollowsMultiHopMergeChain(t *testing.T) {
	e := testEngine(t, nil)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Simulate A -> B -> C where C's aliases do not include A's name or aliases (e.g., locked or capped).
	for _, p := range []*Project{
		{Slug: "alpha", Name: "Alpha Legacy", Aliases: []string{"Old Codename"}, Status: "merged", MergedInto: "beta", Updated: now.Add(-3 * time.Hour)},
		{Slug: "beta", Name: "Beta Transition", Aliases: []string{"Mid Codename"}, Status: "merged", MergedInto: "gamma", Updated: now.Add(-2 * time.Hour)},
		{Slug: "gamma", Name: "Gamma Final", Status: "active", Updated: now.Add(-time.Hour), Tagging: Tagging{LockedFields: []string{"aliases"}}},
		{Slug: "cyc-a", Name: "Cycle Alpha", Status: "merged", MergedInto: "cyc-b", Updated: now},
		{Slug: "cyc-b", Name: "Cycle Beta", Status: "merged", MergedInto: "cyc-a", Updated: now},
		{Slug: "dangling", Name: "Dangling Work", Status: "merged", MergedInto: "does-not-exist", Updated: now},
	} {
		if err := e.Store.putEntity(KindProject, p.Slug, p, &p.Tagging, false); err != nil {
			t.Fatal(err)
		}
	}

	for _, query := range []string{"Alpha Legacy", "alpha", "Old Codename", "Beta Transition", "Mid Codename"} {
		got := e.FindProject(query)
		if got == nil || got.Slug != "gamma" {
			t.Fatalf("FindProject(%q) = %+v, want gamma", query, got)
		}
	}

	// Mentioning Alpha Legacy during compression must route to gamma instead of resurrecting alpha as active.
	chat := &Chat{ID: "chat-1", Kind: "group", Name: "Eng"}
	if slug := e.evolveProject("Alpha Legacy", "short", nil, "", chat, false, "status update", now, now); slug != "gamma" {
		t.Fatalf("evolveProject(Alpha Legacy) = %q, want gamma", slug)
	}
	alpha, ok := e.Store.Project("alpha")
	if !ok || alpha.Live() || alpha.MergedInto != "beta" {
		t.Fatalf("merged project alpha was corrupted or resurrected: %+v (ok=%v)", alpha, ok)
	}

	// Cyclic and dangling merge chains must resolve to nil without hanging.
	for _, query := range []string{"Cycle Alpha", "Cycle Beta", "Dangling Work"} {
		if got := e.FindProject(query); got != nil {
			t.Fatalf("FindProject(%q) = %+v, want nil", query, got)
		}
	}
}

func TestFindProjectDeadMergedDoesNotShadowResolvableMerged(t *testing.T) {
	e := testEngine(t, nil)
	base := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

	for _, p := range []*Project{
		{Slug: "live-target", Name: "Live Target", Status: "active", Updated: base},
		{Slug: "live-by-alias", Name: "Live Alias Target", Status: "active", Updated: base},
		{Slug: "mid", Name: "Mid Project", Status: "merged", MergedInto: "live-target", Updated: base.Add(time.Hour)},
		// Older merged project resolves to live-target through 2 hops.
		{Slug: "m-resolvable", Name: "Shared Legacy", Status: "merged", MergedInto: "mid", Updated: base.Add(2 * time.Hour)},
		// Newer merged project has the same name, but its target was deleted.
		{Slug: "m-dangling", Name: "Shared Legacy", Status: "merged", MergedInto: "deleted-target", Updated: base.Add(4 * time.Hour)},
		// Newer merged project matches only by alias, whereas older merged project matches by exact name.
		{Slug: "m-alias-newer", Name: "Other Name", Aliases: []string{"Precedence Name"}, Status: "merged", MergedInto: "live-by-alias", Updated: base.Add(5 * time.Hour)},
		{Slug: "m-name-older", Name: "Precedence Name", Status: "merged", MergedInto: "mid", Updated: base.Add(time.Hour)},
	} {
		if err := e.Store.putEntity(KindProject, p.Slug, p, &p.Tagging, false); err != nil {
			t.Fatal(err)
		}
	}

	if got := e.FindProject("Shared Legacy"); got == nil || got.Slug != "live-target" {
		t.Fatalf("FindProject(Shared Legacy) = %+v, want live-target", got)
	}
	if got := e.FindProject("Precedence Name"); got == nil || got.Slug != "live-target" {
		t.Fatalf("FindProject(Precedence Name) = %+v, want live-target (merged exact name beats merged alias)", got)
	}
}

func TestFindProjectMergeChainInvariantRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		e := testEngine(t, nil)
		base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

		n := rapid.IntRange(2, 8).Draw(rt, "projectCount")
		namePool := []string{"Orion Core", "Vega Sync", "Nova Mesh", "Pulse Grid"}
		aliasPool := []string{"Orion Core", "Vega Sync", "Legacy Wing", "Shared Tag"}

		projects := make([]*Project, n)
		bySlug := make(map[string]*Project, n)
		for i := range n {
			slug := fmt.Sprintf("proj-%d", i)
			name := rapid.SampledFrom(namePool).Draw(rt, fmt.Sprintf("name_%d", i))
			var aliases []string
			for _, a := range aliasPool {
				if rapid.Bool().Draw(rt, fmt.Sprintf("alias_%d_%s", i, a)) {
					aliases = append(aliases, a)
				}
			}
			updated := base.Add(time.Duration(rapid.IntRange(0, 10).Draw(rt, fmt.Sprintf("updated_%d", i))) * time.Hour)
			p := &Project{
				Slug:    slug,
				Name:    name,
				Aliases: aliases,
				Status:  "active",
				Updated: updated,
			}
			projects[i] = p
			bySlug[slug] = p
		}

		// Assign random merge targets (including multi-hop chains, cycles, and dangling targets).
		for i, p := range projects {
			if rapid.Bool().Draw(rt, fmt.Sprintf("merged_%d", i)) {
				p.Status = "merged"
				targetIdx := rapid.IntRange(0, n).Draw(rt, fmt.Sprintf("target_%d", i))
				if targetIdx == n {
					p.MergedInto = "missing-target"
				} else {
					p.MergedInto = fmt.Sprintf("proj-%d", targetIdx)
				}
			}
		}

		for _, p := range projects {
			if err := e.Store.putEntity(KindProject, p.Slug, p, &p.Tagging, false); err != nil {
				rt.Fatal(err)
			}
		}

		resolveOracle := func(start *Project) *Project {
			seen := map[string]bool{}
			cur := start
			for cur != nil && !cur.Live() && cur.MergedInto != "" && !seen[cur.Slug] {
				seen[cur.Slug] = true
				cur = bySlug[cur.MergedInto]
			}
			if cur == nil || !cur.Live() {
				return nil
			}
			return cur
		}

		lookup := e.ProjectLookup()
		queries := append(slices.Clone(namePool), aliasPool...)
		for i := range n {
			queries = append(queries, fmt.Sprintf("proj-%d", i))
		}

		for _, q := range queries {
			qn := normName(q)
			qslug := Slug(q)
			var liveName, liveAlias, mergedName, mergedAlias *Project
			for _, p := range projects {
				exact := normName(p.Name) == qn || p.Slug == qslug
				aliasMatch := false
				for _, a := range p.Aliases {
					if normName(a) == qn {
						aliasMatch = true
						break
					}
				}
				if !exact && !aliasMatch {
					continue
				}
				if p.Live() {
					if exact {
						liveName = preferProject(liveName, p)
					} else {
						liveAlias = preferProject(liveAlias, p)
					}
					continue
				}
				if resolveOracle(p) == nil {
					continue
				}
				if exact {
					mergedName = preferProject(mergedName, p)
				} else {
					mergedAlias = preferProject(mergedAlias, p)
				}
			}

			var want *Project
			switch {
			case liveName != nil:
				want = liveName
			case liveAlias != nil:
				want = liveAlias
			case mergedName != nil:
				want = resolveOracle(mergedName)
			case mergedAlias != nil:
				want = resolveOracle(mergedAlias)
			}

			got := lookup.Find(q)
			if want == nil {
				if got != nil {
					rt.Fatalf("Find(%q) = %q, want nil", q, got.Slug)
				}
			} else if got == nil || got.Slug != want.Slug || !got.Live() {
				gotSlug := "<nil>"
				if got != nil {
					gotSlug = got.Slug
				}
				rt.Fatalf("Find(%q) = %s, want live %q", q, gotSlug, want.Slug)
			}
		}
	})
}
