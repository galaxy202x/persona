package kb

import (
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestRemoveExpiredDocInvalidatesCanonicalAliasCache(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	expired := &Item{
		Kind:         KindDoc,
		ID:           "doc-expired",
		Source:       "lark-sync",
		Title:        "Expired Canonical Doc",
		CanonicalKey: "docx:expired-key",
		Aliases:      []string{"shared-alias", "only-expired-alias"},
		At:           now.AddDate(0, 0, -60),
		Seen:         now.AddDate(0, 0, -60),
	}
	fresh := &Item{
		Kind:         KindDoc,
		ID:           "doc-fresh",
		Source:       "lark-sync",
		Title:        "Fresh Canonical Doc",
		CanonicalKey: "docx:fresh-key",
		Aliases:      []string{"shared-alias"},
		At:           now.AddDate(0, 0, -2),
		Seen:         now.AddDate(0, 0, -2),
	}
	if err := st.PutItem(expired); err != nil {
		t.Fatal(err)
	}
	if err := st.PutItem(fresh); err != nil {
		t.Fatal(err)
	}

	// Prime the 5-minute canonical alias cache: shared-alias is ambiguous ("") while both docs exist.
	if got, ok := st.canonicalItemByName(KindDoc, "shared-alias"); ok || got != nil {
		t.Fatalf("before prune: canonicalItemByName(shared-alias) = (%v, %v), want (nil, false) due to ambiguity", got, ok)
	}
	if got := st.canonicalAliasTargets(KindDoc)["only-expired-alias"]; got != "doc-expired" {
		t.Fatalf("before prune: only-expired-alias = %q, want doc-expired", got)
	}

	days := 30
	sel := Defaults()
	sel.Items = []SelectionItem{{Source: "lark-sync", Kind: ItemDoc, ID: "doc-expired", Read: true, Store: true, Days: &days}}
	if pruned := e.pruneDocs(now, &sel); pruned != 1 {
		t.Fatalf("pruneDocs = %d, want 1", pruned)
	}

	// After removing doc-expired, shared-alias is uniquely owned by doc-fresh and must resolve immediately,
	// without waiting for the 5-minute alias cache TTL.
	got, ok := st.canonicalItemByName(KindDoc, "shared-alias")
	if !ok || got == nil || got.ID != "doc-fresh" {
		t.Fatalf("after prune: canonicalItemByName(shared-alias) = (%v, %v), want doc-fresh", got, ok)
	}
	if target, exists := st.canonicalAliasTargets(KindDoc)["only-expired-alias"]; exists || target != "" {
		t.Fatalf("after prune: stale alias target for removed doc remained cached: (%q, %v)", target, exists)
	}
}

func TestRemoveExpiredDocAliasCacheInvariantRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			rt.Fatal(err)
		}
		e := &Engine{Store: st}
		now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

		aliasPool := []string{"tok-a", "tok-b", "tok-c"}
		n := rapid.IntRange(1, 6).Draw(rt, "docCount")
		days := 30
		sel := Defaults()

		allNames := map[string]bool{}
		for i := range n {
			id := fmt.Sprintf("doc-%d", i)
			expired := rapid.Bool().Draw(rt, fmt.Sprintf("expired_%d", i))
			canonical := rapid.Bool().Draw(rt, fmt.Sprintf("canonical_%d", i))
			pinned := rapid.Bool().Draw(rt, fmt.Sprintf("pinned_%d", i))

			at := now.AddDate(0, 0, -5)
			if expired {
				at = now.AddDate(0, 0, -45)
			}
			it := &Item{
				Kind:   KindDoc,
				ID:     id,
				Source: "lark-sync",
				Title:  "Title " + id,
				At:     at,
				Seen:   at,
			}
			if pinned {
				it.Pinned = "keep"
			}
			if canonical {
				it.CanonicalKey = fmt.Sprintf("docx:key-%d", i)
				for _, tok := range aliasPool {
					if rapid.Bool().Draw(rt, fmt.Sprintf("alias_%d_%s", i, tok)) {
						it.Aliases = append(it.Aliases, tok)
						allNames[tok] = true
					}
				}
				allNames[SafeID(id)] = true
				allNames[fmt.Sprintf("key-%d", i)] = true
			}
			if err := st.PutItem(it); err != nil {
				rt.Fatal(err)
			}
			sel.Items = append(sel.Items, SelectionItem{
				Source: "lark-sync",
				Kind:   ItemDoc,
				ID:     id,
				Read:   true,
				Store:  true,
				Days:   &days,
			})
		}

		// Prime the canonical alias snapshot before pruning.
		_ = st.canonicalAliasTargets(KindDoc)

		_ = e.pruneDocs(now, &sel)

		// Compute exact ground-truth alias map from surviving canonical docs on disk.
		want := map[string]string{}
		for _, it := range st.Items(KindDoc) {
			if it.CanonicalKey == "" {
				continue
			}
			for name := range itemNameSet(it) {
				if prev, exists := want[name]; exists && prev != it.ID {
					want[name] = ""
				} else if !exists {
					want[name] = it.ID
				}
			}
		}

		gotTargets := st.canonicalAliasTargets(KindDoc)
		for name := range allNames {
			wantID, wantExists := want[name]
			gotID, gotExists := gotTargets[name]
			if gotExists != wantExists || gotID != wantID {
				rt.Fatalf("alias %q: got (%q, %v), want (%q, %v)", name, gotID, gotExists, wantID, wantExists)
			}
			resolved, ok := st.canonicalItemByName(KindDoc, name)
			if wantID != "" {
				if !ok || resolved == nil || resolved.ID != wantID {
					rt.Fatalf("canonicalItemByName(%q) = (%v, %v), want %q", name, resolved, ok, wantID)
				}
			} else if ok || resolved != nil {
				rt.Fatalf("canonicalItemByName(%q) = (%v, %v), want (nil, false)", name, resolved, ok)
			}
		}
	})
}
