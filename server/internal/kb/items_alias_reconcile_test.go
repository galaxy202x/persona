package kb

import (
	"fmt"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestReconcileItemAliasesPreservesPreferredHollowSurvivorAndConvergesAllDuplicates(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	const key = "source_doc:shared-hollow-key"

	// Three hollow canonical items sharing the same CanonicalKey:
	// doc-a has the highest revision (preferred survivor), doc-b and doc-c must both merge into doc-a.
	a := &Item{
		Kind: KindDoc, ID: "doc-a", CanonicalKey: key, Revision: 3, Title: "Survivor A",
		Projects: []string{"proj-a"}, Aliases: []string{"alias-a"},
		Tagging: Tagging{Tags: []string{"tag-a"}},
	}
	b := &Item{
		Kind: KindDoc, ID: "doc-b", CanonicalKey: key, Revision: 2, Title: "Dup B",
		Projects: []string{"proj-b"}, Aliases: []string{"alias-b"},
		Tagging: Tagging{Tags: []string{"tag-b"}},
	}
	c := &Item{
		Kind: KindDoc, ID: "doc-c", CanonicalKey: key, Revision: 1, Title: "Dup C",
		Projects: []string{"proj-c"}, Aliases: []string{"alias-c"},
		Tagging: Tagging{Tags: []string{"tag-c"}},
	}
	for _, it := range []*Item{a, b, c} {
		if err := st.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}

	// Legacy stub sharing an alias only with lower-revision dup doc-b, and linked in a project.
	legacy := &Item{
		Kind: KindDoc, ID: "alias-b", Source: "source-a", Title: "Legacy stub B",
		Projects: []string{"proj-legacy"}, Tagging: Tagging{Tags: []string{"tag-legacy"}},
	}
	if err := st.PutItem(legacy); err != nil {
		t.Fatal(err)
	}
	proj := &Project{
		Slug:  "proj-legacy",
		Name:  "Legacy Project",
		Items: []string{KindDoc + "/alias-b", KindDoc + "/doc-b", KindDoc + "/doc-c"},
	}
	if err := st.PutProject(proj); err != nil {
		t.Fatal(err)
	}

	removed, err := e.ReconcileItemAliases()
	if err != nil {
		t.Fatalf("ReconcileItemAliases: %v", err)
	}
	if removed != 3 {
		t.Fatalf("removed = %d, want 3 (doc-b, doc-c, and alias-b)", removed)
	}

	// Preferred survivor doc-a must survive; all other duplicates and the legacy stub must be gone.
	got, ok := st.Item(KindDoc, "doc-a")
	if !ok {
		t.Fatal("preferred survivor doc-a was deleted")
	}
	for _, gone := range []string{"doc-b", "doc-c", "alias-b"} {
		if _, exists := st.Item(KindDoc, gone); exists {
			t.Fatalf("duplicate %q still exists after reconciliation", gone)
		}
	}
	for _, tag := range []string{"tag-a", "tag-b", "tag-c", "tag-legacy"} {
		if !slices.Contains(got.Tags, tag) {
			t.Errorf("survivor tags %v missing %q", got.Tags, tag)
		}
	}
	for _, alias := range []string{"alias-a", "alias-b", "alias-c", "doc-b", "doc-c"} {
		if !slices.Contains(got.Aliases, alias) {
			t.Errorf("survivor aliases %v missing %q", got.Aliases, alias)
		}
	}

	// Project links must point solely to the live survivor doc-a, never to deleted doc-b/doc-c/alias-b.
	gotProj, ok := st.Project("proj-legacy")
	if !ok {
		t.Fatal("project missing")
	}
	if !slices.Contains(gotProj.Items, KindDoc+"/doc-a") {
		t.Fatalf("project items %v missing survivor doc/doc-a", gotProj.Items)
	}
	for _, dead := range []string{KindDoc + "/doc-b", KindDoc + "/doc-c", KindDoc + "/alias-b"} {
		if slices.Contains(gotProj.Items, dead) {
			t.Fatalf("project items %v still reference deleted %q", gotProj.Items, dead)
		}
	}
}

func TestFinishItemMergesFlattensChainedRedirects(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	survivor := &Item{
		Kind: KindDoc, ID: "doc-final", CanonicalKey: "source_doc:chain", Revision: 3,
		Projects: []string{"proj-chain"},
	}
	if err := st.PutItem(survivor); err != nil {
		t.Fatal(err)
	}
	proj := &Project{
		Slug:  "proj-chain",
		Name:  "Chain Project",
		Items: []string{KindDoc + "/stub-1"},
		Tagging: Tagging{
			Excluded: map[string][]string{"items": {KindDoc + "/stub-excl"}},
		},
	}
	if err := st.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	removedMid := &Item{Kind: KindDoc, ID: "doc-mid", Projects: []string{"proj-chain"}}
	e.finishItemMerges([]itemRedirect{
		{kind: KindDoc, from: "stub-1", to: "doc-mid", survivor: removedMid},
		{kind: KindDoc, from: "stub-excl", to: "doc-mid", survivor: removedMid},
		{kind: KindDoc, from: "doc-mid", to: "doc-final", survivor: survivor},
	})

	gotProj, ok := st.Project("proj-chain")
	if !ok {
		t.Fatal("project missing")
	}
	if slices.Contains(gotProj.Items, KindDoc+"/doc-mid") || slices.Contains(gotProj.Items, KindDoc+"/stub-1") {
		t.Fatalf("chained redirect left dead item link in project: %v", gotProj.Items)
	}
	if !slices.Contains(gotProj.Excluded["items"], KindDoc+"/doc-final") {
		t.Fatalf("chained exclusion did not follow redirect to doc-final: %v", gotProj.Excluded["items"])
	}
	if slices.Contains(gotProj.Excluded["items"], KindDoc+"/doc-mid") {
		t.Fatalf("chained exclusion left removed doc-mid: %v", gotProj.Excluded["items"])
	}
}

func TestReconcileItemAliasesRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		e := testEngine(t, nil)
		st := e.Store
		const key = "source_doc:rapid-key"

		nCanon := rapid.IntRange(2, 5).Draw(rt, "nCanon")
		nLegacy := rapid.IntRange(0, 3).Draw(rt, "nLegacy")
		bodyIdx := rapid.IntRange(-1, nCanon-1).Draw(rt, "bodyIdx")

		canonItems := make([]*Item, nCanon)
		for i := range nCanon {
			id := fmt.Sprintf("canon-%d", i)
			rev := int64(rapid.IntRange(0, 5).Draw(rt, "rev"))
			body := ""
			if i == bodyIdx {
				body = "full body content"
			}
			it := &Item{
				Kind:         KindDoc,
				ID:           id,
				CanonicalKey: key,
				Revision:     rev,
				Content:      body,
				Aliases:      []string{fmt.Sprintf("alias-%d", i)},
				Projects:     []string{"proj-rapid"},
				Tagging:      Tagging{Tags: []string{fmt.Sprintf("tag-c-%d", i)}},
			}
			canonItems[i] = it
			if err := st.PutItem(it); err != nil {
				rt.Fatal(err)
			}
		}

		// Determine the unique expected survivor under preferCanonicalSurvivor.
		wantSurvivor := canonItems[0]
		for _, it := range canonItems[1:] {
			if preferCanonicalSurvivor(it, wantSurvivor) {
				wantSurvivor = it
			}
		}

		var projItems []string
		for j := range nLegacy {
			target := rapid.IntRange(0, nCanon-1).Draw(rt, "legacyTarget")
			legacyID := fmt.Sprintf("legacy-%d", j)
			// Link the legacy stub via the target canonical's alias so it may attach to a non-winning duplicate.
			stub := &Item{
				Kind:     KindDoc,
				ID:       legacyID,
				Source:   "source-a",
				Aliases:  []string{fmt.Sprintf("alias-%d", target)},
				Projects: []string{"proj-rapid"},
				Tagging:  Tagging{Tags: []string{fmt.Sprintf("tag-l-%d", j)}},
			}
			if err := st.PutItem(stub); err != nil {
				rt.Fatal(err)
			}
			projItems = append(projItems, KindDoc+"/"+legacyID)
		}
		for _, it := range canonItems {
			projItems = append(projItems, KindDoc+"/"+it.ID)
		}
		if err := st.PutProject(&Project{Slug: "proj-rapid", Name: "Rapid", Items: projItems}); err != nil {
			rt.Fatal(err)
		}

		removed, err := e.ReconcileItemAliases()
		if err != nil {
			rt.Fatalf("ReconcileItemAliases: %v", err)
		}
		wantRemoved := (nCanon - 1) + nLegacy
		if removed != wantRemoved {
			rt.Fatalf("removed = %d, want %d (items left: %d)", removed, wantRemoved, len(st.Items(KindDoc)))
		}
		left := st.Items(KindDoc)
		if len(left) != 1 || left[0].ID != wantSurvivor.ID {
			var ids []string
			for _, it := range left {
				ids = append(ids, it.ID)
			}
			rt.Fatalf("remaining items = %v, want [%s]", ids, wantSurvivor.ID)
		}
		gotProj, ok := st.Project("proj-rapid")
		if !ok {
			rt.Fatal("project missing")
		}
		wantKey := KindDoc + "/" + wantSurvivor.ID
		if !slices.Equal(gotProj.Items, []string{wantKey}) {
			rt.Fatalf("project items = %v, want [%s]", gotProj.Items, wantKey)
		}
	})
}

func TestReconcileItemAliasesPreservesURLTokenAmbiguityAcrossRedirect(t *testing.T) {
	t.Run("ambiguous_legacy_stub_via_redirected_url_token_stays_unmerged", func(t *testing.T) {
		e := testEngine(t, nil)
		st := e.Store

		// Two canonical records for key-1: the populated survivor has a different URL than the hollow duplicate.
		if err := st.PutItem(&Item{
			Kind:         KindDoc,
			ID:           "c1-live",
			CanonicalKey: "doc:key-1",
			URL:          "https://example.feishu.cn/docx/tokPrimary1",
			Content:      "populated body for key-1",
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutItem(&Item{
			Kind:         KindDoc,
			ID:           "c1-dup",
			CanonicalKey: "doc:key-1",
			URL:          "https://example.feishu.cn/docx/tokLegacyShared",
		}); err != nil {
			t.Fatal(err)
		}
		// Second distinct canonical item for key-2.
		if err := st.PutItem(&Item{
			Kind:         KindDoc,
			ID:           "c2-live",
			CanonicalKey: "doc:key-2",
			Content:      "populated body for key-2",
			Aliases:      []string{"shared-alias-c2"},
		}); err != nil {
			t.Fatal(err)
		}
		// Legacy hollow stub matches c1-dup only by URL token AND matches c2-live by alias: ambiguous across keys.
		if err := st.PutItem(&Item{
			Kind:    KindDoc,
			ID:      "legacy-ambiguous",
			URL:     "https://example.feishu.cn/docx/tokLegacyShared",
			Aliases: []string{"shared-alias-c2"},
		}); err != nil {
			t.Fatal(err)
		}

		removed, err := e.ReconcileItemAliases()
		if err != nil {
			t.Fatalf("ReconcileItemAliases: %v", err)
		}
		if removed != 1 {
			t.Fatalf("removed = %d, want 1 (only c1-dup should merge into c1-live)", removed)
		}
		if _, ok := st.Item(KindDoc, "c1-dup"); ok {
			t.Fatal("c1-dup should have merged into c1-live")
		}
		if _, ok := st.Item(KindDoc, "legacy-ambiguous"); !ok {
			t.Fatal("ambiguous legacy stub was incorrectly merged after c1-dup redirect")
		}
		c1, ok := st.Item(KindDoc, "c1-live")
		if !ok {
			t.Fatal("c1-live missing")
		}
		if !slices.Contains(c1.Aliases, "tokLegacyShared") {
			t.Fatalf("c1-live aliases = %v, want distinct URL token tokLegacyShared preserved", c1.Aliases)
		}
	})

	t.Run("unambiguous_legacy_stub_via_redirected_url_token_merges_into_survivor", func(t *testing.T) {
		e := testEngine(t, nil)
		st := e.Store

		if err := st.PutItem(&Item{
			Kind:         KindDoc,
			ID:           "c1-live",
			CanonicalKey: "doc:key-1",
			URL:          "https://example.feishu.cn/docx/tokPrimary1",
			Content:      "populated body for key-1",
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutItem(&Item{
			Kind:         KindDoc,
			ID:           "c1-dup",
			CanonicalKey: "doc:key-1",
			URL:          "https://example.feishu.cn/docx/tokRedirectedOnly",
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutItem(&Item{
			Kind: KindDoc,
			ID:   "legacy-only-c1",
			URL:  "https://example.feishu.cn/docx/tokRedirectedOnly",
		}); err != nil {
			t.Fatal(err)
		}

		removed, err := e.ReconcileItemAliases()
		if err != nil {
			t.Fatalf("ReconcileItemAliases: %v", err)
		}
		if removed != 2 {
			t.Fatalf("removed = %d, want 2 (c1-dup and legacy-only-c1)", removed)
		}
		if _, ok := st.Item(KindDoc, "legacy-only-c1"); ok {
			t.Fatal("legacy-only-c1 should have merged into c1-live")
		}
	})
}
