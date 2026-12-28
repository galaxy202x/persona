package memsrc

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func buildSynthetic25KEntries(asOfDay string, includeInWindow bool) map[string]*entry.Entry {
	entries := make(map[string]*entry.Entry, 25000)
	for i := 0; i < 25000; i++ {
		id := fmt.Sprintf("syn-%05d", i)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.Work,
			Grain:  entry.Class,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Synthetic operational pattern %05d for orchard service", i),
			Count:  2 + (i % 4),
			First:  "2026-08-01",
			Last:   "2026-11-15",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: fmt.Sprintf("chats/c-%d", i%30), Day: "2026-08-01", Who: entry.WhoSelf, Role: "user", Quote: "baseline note"},
				{Source: entry.SrcChat, Ref: fmt.Sprintf("chats/c-%d", (i+1)%30), Day: "2026-11-15", Who: entry.WhoSelf, Role: "user"},
			},
			Members: []string{fmt.Sprintf("cold-m-%05d-a", i), fmt.Sprintf("cold-m-%05d-b", i)},
			MemberSummary: &entry.MemberSummary{
				Resolved:  2,
				AllTagged: i%5 == 0,
			},
		}
		switch {
		case i%10 == 0:
			// Recent e.Last but old direct owner quote: must not rely on e.Last, and must skip disk read.
			e.Last = asOfDay
			e.Type = "correction"
			e.Evidence[0].Day = "2026-09-10"
			e.Evidence[1].Day = asOfDay
			e.Evidence[1].Quote = ""
		case includeInWindow && i%1000 == 7:
			// Genuine recent explicit correction within 7-day window.
			e.Last = asOfDay
			e.Type = "correction"
			e.Evidence = append(e.Evidence, entry.Evidence{
				Source: entry.SrcChat, Ref: "chats/c-corr", Day: "2026-12-23", Who: entry.WhoSelf, Role: "user", Quote: "explicit recent correction",
			})
		case i%7 == 0:
			e.Facet = entry.People
			e.Person = fmt.Sprintf("person:synth-%03d", i%120)
			e.Part = entry.PartFact
			e.Type = "role"
			e.Members = nil
			e.MemberSummary = nil
		}
		entries[id] = e
	}
	return entries
}

// TestSynthetic25KPoolZeroBaseDiskReadsAndExactParity verifies on a 25,000-entry
// synthetic English store in serve mode that:
//  1. Base pool build triggers 0 Evidence disk reads and 0 MemberSummary disk
//     reads when direct owner quotes are outside the 7-day window (even when
//     e.Last is today).
//  2. Output order, IDs, counts, tags, rank, and standing entries are bit-for-bit
//     identical to an un-dehydrated full in-memory baseline state (including
//     in-window explicit corrections).
//  3. Segmented diagnostic log emits pre/base/standing/post timing and disk
//     reads plus invalidation reason, with zero entry text leaked.
func TestSynthetic25KPoolZeroBaseDiskReadsAndExactParity(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	asOfDay := "2026-12-25"
	refState := &store.State{Entries: buildSynthetic25KEntries(asOfDay, false)}

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	st.S.Entries = buildSynthetic25KEntries(asOfDay, false)
	if _, err := st.SaveHotStateOnly(); err != nil {
		st.Unlock()
		t.Fatalf("SaveHotStateOnly 25K: %v", err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()
	_ = st.Close()

	st, err = store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions serve: %v", err)
	}
	defer st.Close()
	if probe := st.S.Entries["syn-00000"]; probe == nil || probe.MemberSummary != nil || len(probe.Evidence) > 1 {
		t.Fatalf("expected serve-mode dehydration on syn-00000, got ms=%v evLen=%d", probe.MemberSummary, len(probe.Evidence))
	}

	var logMu sync.Mutex
	var logs []string
	cacheDiag.mu.Lock()
	prevLogf := cacheDiag.logf
	cacheDiag.logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	cacheDiag.mu.Unlock()
	t.Cleanup(func() {
		cacheDiag.mu.Lock()
		cacheDiag.logf = prevLogf
		cacheDiag.mu.Unlock()
	})

	p := Params{
		Contribution:       "enkeep-memory",
		Limit:              200,
		ResidentBytes:      4096,
		AsOfDay:            asOfDay,
		InvalidationReason: "curate",
	}

	ev0, ms0 := st.S.EvidenceDiskReads(), st.S.MemberSummaryDiskReads()
	t0 := time.Now()
	lazyRes, lazyCounts, err := HubPageWith(st.S, nil, nil, p)
	lazyElapsed := time.Since(t0)
	if err != nil {
		t.Fatalf("lazy HubPageWith: %v", err)
	}
	evDelta := st.S.EvidenceDiskReads() - ev0
	msDelta := st.S.MemberSummaryDiskReads() - ms0

	// Verify segmented diagnostic log format, 0 base-stage disk reads, and zero content leakage.
	logMu.Lock()
	joinedLogs := strings.Join(logs, "\n")
	logMu.Unlock()
	for _, token := range []string{
		"memsrc: pool build:",
		"reason=curate",
		"pre_ms=", "pre_ev_reads=", "pre_ms_reads=",
		"base_ms=", "base_ev_reads=0", "base_ms_reads=0",
		"standing_ms=", "standing_ev_reads=", "standing_ms_reads=",
		"post_ms=", "post_ev_reads=", "post_ms_reads=",
	} {
		if !strings.Contains(joinedLogs, token) {
			t.Fatalf("diag log missing %q:\n%s", token, joinedLogs)
		}
	}
	if strings.Contains(joinedLogs, "Synthetic operational pattern") {
		t.Fatalf("diag log leaked entry text:\n%s", joinedLogs)
	}

	// Compare exact output parity against full in-memory baseline.
	ClearPagePoolCache()
	refRes, refCounts, err := HubPageWith(refState, nil, nil, p)
	if err != nil {
		t.Fatalf("ref HubPageWith: %v", err)
	}
	if lazyCounts.Entries != refCounts.Entries || lazyCounts.Standing != refCounts.Standing || lazyCounts.Withheld != refCounts.Withheld {
		t.Fatalf("counts mismatch: lazy=%+v ref=%+v", lazyCounts, refCounts)
	}
	if len(lazyRes.Entries) != len(refRes.Entries) {
		t.Fatalf("page 1 len mismatch: lazy=%d ref=%d", len(lazyRes.Entries), len(refRes.Entries))
	}
	for i := range lazyRes.Entries {
		a, b := lazyRes.Entries[i], refRes.Entries[i]
		if a.ID != b.ID || a.Text != b.Text || a.Standing != b.Standing || a.Rank != b.Rank || strings.Join(a.Categories, ",") != strings.Join(b.Categories, ",") {
			t.Fatalf("entry[%d] mismatch:\nlazy=%+v\nref=%+v", i, a, b)
		}
	}

	// Verify tagged() and recentExplicitCorrectionRecallResolved() parity across sampled entries,
	// including an in-window correction entry that must fall back to disk and earn the bonus.
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("syn-%05d", i)
		if lt, rt := tagged(st.S, st.S.Entries[id], 0), tagged(refState, refState.Entries[id], 0); lt != rt {
			lr, la, lh := st.S.EntryMemberSummaryTaggedMeta(st.S.Entries[id])
			rr, ra, rh := refState.EntryMemberSummaryTaggedMeta(refState.Entries[id])
			t.Fatalf("tagged(%s) mismatch: lazy=%t(meta=%d,%t,%t,members=%d,hasLazy=%t,ms=%v) ref=%t(meta=%d,%t,%t,members=%d)",
				id, lt, lr, la, lh, len(st.S.Entries[id].Members), st.S.HasLazyMemberSummary(), st.S.Entries[id].MemberSummary,
				rt, rr, ra, rh, len(refState.Entries[id].Members))
		}
		a1, ok1 := recentExplicitCorrectionRecallResolved(st.S, st.S.Entries[id], asOfDay, true)
		a2, ok2 := recentExplicitCorrectionRecallResolved(refState, refState.Entries[id], asOfDay, true)
		if a1 != a2 || ok1 != ok2 {
			t.Fatalf("recentExplicitCorrectionRecallResolved(%s): lazy=(%d,%t) ref=(%d,%t)", id, a1, ok1, a2, ok2)
		}
	}

	// Sub-check: in-window correction entry with dehydrated evidence falls back to disk and gets exact age.
	dir2 := t.TempDir()
	st2, err := store.Open(dir2)
	if err != nil {
		t.Fatalf("store.Open in-window: %v", err)
	}
	st2.Lock()
	st2.S.Entries = map[string]*entry.Entry{
		"corr-in": {
			ID: "corr-in", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Type: "correction", Text: "Recent correction", Count: 2, First: "2026-10-01", Last: "2026-11-01", // deliberately older Last than evidence
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/c1", Day: "2026-10-01", Who: entry.WhoSelf, Role: "user", Quote: "old"},
				{Source: entry.SrcChat, Ref: "chats/c2", Day: "2026-12-23", Who: entry.WhoSelf, Role: "user", Quote: "fresh"},
			},
		},
	}
	_ = st2.Save()
	_, _ = st2.MigrateToSplit(store.SplitMigrateOptions{})
	st2.Unlock()
	_ = st2.Close()
	st2, err = store.OpenWithOptions(dir2, store.OpenOptions{LazyEvidence: true, LazyMemberSummary: true, SlimServeEntries: true})
	if err != nil {
		t.Fatalf("reopen in-window: %v", err)
	}
	defer st2.Close()
	wantBonus := recentCorrectionMaxBonus * (recentCorrectionWindowDays - 2) / recentCorrectionWindowDays
	if bonus, ok := recentExplicitCorrectionRecallResolved(st2.S, st2.S.Entries["corr-in"], asOfDay, true); !ok || bonus != wantBonus {
		t.Fatalf("in-window correction with older e.Last: got (bonus=%d, ok=%t), want (%d, true)", bonus, ok, wantBonus)
	}

	t.Logf("SYNTH25K_BENCH elapsed_ms=%d total_ev_reads=%d total_ms_reads=%d entries=%d standing=%d log=%s",
		lazyElapsed.Milliseconds(), evDelta, msDelta, lazyCounts.Entries, lazyCounts.Standing, joinedLogs)
}

// TestTimezoneCrossDayMaxDirectOwnerQuoteFallback verifies that when an entry
// has a direct owner quote dated asOfDay+1 (ahead by 1 day due to timezone
// skew) AND an older direct owner quote inside the 7-day correction window,
// serve-mode dehydration falls back to disk and still awards the correction
// bonus (catching any bug where negative age skips disk fallback).
func TestTimezoneCrossDayMaxDirectOwnerQuoteFallback(t *testing.T) {
	asOfDay := "2026-12-25"
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	st.S.Entries = map[string]*entry.Entry{
		"corr-tz-ahead": {
			ID: "corr-tz-ahead", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Type: "correction", Text: "Timezone ahead correction", Count: 2, First: "2026-12-23", Last: "2026-12-26",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/c1", Day: "2026-12-23", Who: entry.WhoSelf, Role: "user", Quote: "in-window quote"},
				{Source: entry.SrcChat, Ref: "chats/c2", Day: "2026-12-26", Who: entry.WhoSelf, Role: "user", Quote: "tz-ahead quote"},
			},
		},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Save: %v", err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()
	_ = st.Close()

	st, err = store.OpenWithOptions(dir, store.OpenOptions{LazyEvidence: true, LazyMemberSummary: true, SlimServeEntries: true})
	if err != nil {
		t.Fatalf("OpenWithOptions serve: %v", err)
	}
	defer st.Close()

	if hasCand, maxDay, lazy := st.S.EntryMaxDirectOwnerQuoteDay(st.S.Entries["corr-tz-ahead"]); !lazy || !hasCand || maxDay != "2026-12-26" {
		t.Fatalf("expected lazy MaxDirectOwnerQuoteDay=2026-12-26, got (cand=%t, day=%q, lazy=%t)", hasCand, maxDay, lazy)
	}
	ev0 := st.S.EvidenceDiskReads()
	bonus, ok := recentExplicitCorrectionRecallResolved(st.S, st.S.Entries["corr-tz-ahead"], asOfDay, true)
	wantBonus := recentCorrectionMaxBonus * (recentCorrectionWindowDays - 2) / recentCorrectionWindowDays
	if !ok || bonus != wantBonus {
		t.Fatalf("timezone cross-day correction: got (bonus=%d, ok=%t), want (%d, true)", bonus, ok, wantBonus)
	}
	if st.S.EvidenceDiskReads() <= ev0 {
		t.Fatal("expected timezone cross-day correction to fall back to disk evidence")
	}
}

func observedKeyCounts(idx *WirePlaceIndex) (projects, sessions, conversations int) {
	if idx == nil || idx.tracker == nil {
		return 0, 0, 0
	}
	t := idx.tracker
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.owner != idx {
		return 0, 0, 0
	}
	return len(t.proj), len(t.sess), len(t.conv)
}

// TestWirePlaceIndexObservedLookupReconcileAndMisses verifies:
//  1. All three lookup functions (lookupSession, lookupConversation, LookupKBProject)
//     record hits, misses (including misses on empty maps), and poisoned ambiguous keys.
//  2. Reconcile keeps ImpactVersion unchanged (returns false) when unrelated places
//     are added, while flipping ImpactVersion (returns true) whenever any recorded
//     hit, miss, or poisoned key changes result.
//  3. A -> B -> A revert never reuses A's ImpactVersion (monotonic sequence).
func TestWirePlaceIndexObservedLookupReconcileAndMisses(t *testing.T) {
	// 1. Misses on completely empty maps MUST be recorded so adding a matching
	//    key later triggers Reconcile() == true.
	empty := BuildWirePlaceIndex(nil, nil, nil, nil)
	empty.Reconcile(nil)
	if _, ok := empty.lookupSession("sess-late"); ok {
		t.Fatal("expected miss on empty Sessions")
	}
	if _, ok := empty.lookupConversation("conv-late"); ok {
		t.Fatal("expected miss on empty Conversations")
	}
	if _, ok := empty.LookupKBProject("proj-late"); ok {
		t.Fatal("expected miss on empty projectKeys")
	}
	pk, sk, ck := observedKeyCounts(empty)
	if pk != 1 || sk != 1 || ck != 1 {
		t.Fatalf("empty-map miss recording counts = (%d,%d,%d), want (1,1,1)", pk, sk, ck)
	}
	// Adding unrelated entries does not change any recorded miss.
	unrel := BuildWirePlaceIndex(
		[]entry.KBProject{{ID: "proj-other", Name: "Other"}}, nil,
		map[string]WireSessionPlace{"sess-other": {Found: true, Space: "work"}},
		map[string]WireConversationPlace{"conv-other": {Space: "work"}},
	)
	if unrel.Reconcile(empty) {
		t.Fatal("unrelated additions changed ImpactVersion after empty-map misses")
	}
	if unrel.EffectiveVersion() != empty.EffectiveVersion() {
		t.Fatalf("EffectiveVersion changed on unrelated add: %s -> %s", empty.EffectiveVersion(), unrel.EffectiveVersion())
	}

	// Each of the 3 recorded misses turning into a hit MUST invalidate.
	t.Run("session_miss_to_hit", func(t *testing.T) {
		a := BuildWirePlaceIndex(nil, nil, nil, nil)
		a.Reconcile(nil)
		_, _ = a.lookupSession("sess-late")
		b := BuildWirePlaceIndex(nil, nil, map[string]WireSessionPlace{"sess-late": {Found: true, Space: "work"}}, nil)
		if !b.Reconcile(a) {
			t.Fatal("session miss -> hit did not trigger Reconcile=true")
		}
	})
	t.Run("conversation_miss_to_hit", func(t *testing.T) {
		a := BuildWirePlaceIndex(nil, nil, nil, nil)
		a.Reconcile(nil)
		_, _ = a.lookupConversation("conv-late")
		b := BuildWirePlaceIndex(nil, nil, nil, map[string]WireConversationPlace{"conv-late": {Space: "work"}})
		if !b.Reconcile(a) {
			t.Fatal("conversation miss -> hit did not trigger Reconcile=true")
		}
	})
	t.Run("project_miss_to_hit_and_poisoned_ambiguity", func(t *testing.T) {
		a := BuildWirePlaceIndex(nil, nil, nil, nil)
		a.Reconcile(nil)
		_, _ = a.LookupKBProject("shared-dir")
		b := BuildWirePlaceIndex([]entry.KBProject{{ID: "p1", Name: "P1", Dirs: []string{"/w/shared-dir"}}}, nil, nil, nil)
		if !b.Reconcile(a) {
			t.Fatal("project miss -> hit did not trigger Reconcile=true")
		}
		if slug, ok := b.LookupKBProject("shared-dir"); !ok || slug != "p1" {
			t.Fatalf("expected p1, got (%q, %t)", slug, ok)
		}
		// Poisoning shared-dir by adding a second project with the same dir basename must invalidate.
		c := BuildWirePlaceIndex([]entry.KBProject{
			{ID: "p1", Name: "P1", Dirs: []string{"/w/shared-dir"}},
			{ID: "p2", Name: "P2", Dirs: []string{"/x/shared-dir"}},
		}, nil, nil, nil)
		if !c.Reconcile(b) {
			t.Fatal("poisoning a previously unique project key did not trigger Reconcile=true")
		}
		if slug, ok := c.LookupKBProject("shared-dir"); ok || slug != "" {
			t.Fatalf("expected poisoned lookup to miss, got (%q, %t)", slug, ok)
		}
		// Resolving ambiguity back to p1 (A -> B -> A revert) must invalidate AND use a fresh monotonic version.
		d := BuildWirePlaceIndex([]entry.KBProject{{ID: "p1", Name: "P1", Dirs: []string{"/w/shared-dir"}}}, nil, nil, nil)
		if !d.Reconcile(c) {
			t.Fatal("un-poisoning a previously ambiguous project key did not trigger Reconcile=true")
		}
		if d.EffectiveVersion() == b.EffectiveVersion() || d.EffectiveVersion() == c.EffectiveVersion() {
			t.Fatalf("A->B->A revert collided ImpactVersion: b=%s c=%s d=%s", b.EffectiveVersion(), c.EffectiveVersion(), d.EffectiveVersion())
		}
	})

	// 2. Recorded hits on all 3 lookup functions: unrelated changes keep version,
	//    modifying any of the 3 recorded keys invalidates.
	projs := []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha", Dirs: []string{"node-a:/work/alpha"}}}
	sess := map[string]WireSessionPlace{"sess-ref": {Found: true, LogicalID: "conv-logical-1", Space: "work", Project: "orchard-alpha"}}
	convs := map[string]WireConversationPlace{"conv-ref": {Space: "work", Project: "orchard-alpha"}}

	t.Run("hit_changes_invalidate_each_of_three", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			build func() *WirePlaceIndex
		}{
			{
				name: "project_changed",
				build: func() *WirePlaceIndex {
					return BuildWirePlaceIndex([]entry.KBProject{{ID: "orchard-alpha-v2", Name: "Orchard Alpha", Dirs: []string{"node-a:/work/alpha"}}}, nil, sess, convs)
				},
			},
			{
				name: "session_changed",
				build: func() *WirePlaceIndex {
					return BuildWirePlaceIndex(projs, nil, map[string]WireSessionPlace{"sess-ref": {Found: true, Space: "work", Project: "orchard-beta"}}, convs)
				},
			},
			{
				name: "conversation_changed",
				build: func() *WirePlaceIndex {
					return BuildWirePlaceIndex(projs, nil, sess, map[string]WireConversationPlace{"conv-ref": {Space: "work", Project: "orchard-gamma"}})
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				base := BuildWirePlaceIndex(projs, nil, sess, convs)
				base.Reconcile(nil)
				_, _ = base.LookupKBProject("orchard-alpha")
				_, _ = base.lookupSession("sess-ref")
				_, _ = base.lookupConversation("conv-ref")
				next := tc.build()
				if !next.Reconcile(base) {
					t.Fatalf("%s: expected Reconcile=true", tc.name)
				}
				if next.EffectiveVersion() == base.EffectiveVersion() {
					t.Fatalf("%s: EffectiveVersion stayed %s", tc.name, base.EffectiveVersion())
				}
			})
		}
	})
}

// TestWirePlaceIndexInFlightStaleBuildNeverBackfillsThreeCaches verifies that
// when idx2 supersedes idx1 mid-flight while inheriting idx1's ImpactVersion
// (previously observed keys matched), an in-flight build still using idx1 that
// subsequently queries a key differing in idx2 neither pollutes idx2's tracker
// nor writes stale results into pagePoolCache, standingCache, or selfCardWireCache.
func TestWirePlaceIndexInFlightStaleBuildNeverBackfillsThreeCaches(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	asOf := "2026-12-25"
	st := &store.State{
		Exits: &entry.Exits{Projects: []entry.KBProject{{ID: "proj-known", Name: "Known"}}},
		Entries: map[string]*entry.Entry{
			"e-inflight": {
				ID: "e-inflight", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
				Text: "Verify in-flight place index isolation", Count: 4, First: "2026-12-01", Last: asOf,
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "proj-late"}},
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/persona-c1", Day: asOf, Who: entry.WhoSelf, Role: "user", Quote: "check isolation"}},
			},
		},
	}

	idx1 := BuildWirePlaceIndex([]entry.KBProject{{ID: "proj-known", Name: "Known"}}, nil, nil, nil)
	idx1.Reconcile(nil)
	// Warm one unrelated key on idx1 so idx2.Reconcile(idx1) sees all recorded keys identical
	// and reuses idx1's ImpactVersion (while proj-late was NOT queried yet on idx1).
	_, _ = idx1.LookupKBProject("proj-known")
	idx2 := BuildWirePlaceIndex([]entry.KBProject{
		{ID: "proj-known", Name: "Known"},
		{ID: "proj-late", Name: "Late"},
	}, nil, nil, nil)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	restore := SetStandingBuildHooksForTest(func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}, nil)
	defer restore()

	src := synthAppClaimsSource(st, []string{"proj-known", "proj-late"}, nil, nil)
	mkParams := func(idx *WirePlaceIndex) Params {
		return Params{
			Contribution:      "enkeep-memory",
			Limit:             50,
			ResidentBytes:     ApplicabilityMaxResidentBytes,
			AsOfDay:           asOf,
			StandingProfile:   StandingProfileApplicability,
			UnifiedLine:       true,
			ClaimsSource:      src,
			WireApplicability: true,
			WireSource:        src,
			WirePlaceIndex:    idx,
			WireBase:          WireReadingBase{KnownProjects: []string{"proj-known", "proj-late"}, MainSpaceNames: []string{"main"}},
		}
	}

	done := make(chan error, 1)
	go func() {
		_, _, err := HubPageWith(st, nil, nil, mkParams(idx1))
		done <- err
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("in-flight HubPageWith(idx1) did not enter standing build hook")
	}

	// Supersede idx1 with idx2 mid-flight: idx2 inherits idx1's ImpactVersion!
	if changed := idx2.Reconcile(idx1); changed {
		close(release)
		t.Fatal("expected idx2.Reconcile(idx1) to return false (reusing ImpactVersion)")
	}
	if idx2.EffectiveVersion() != idx1.EffectiveVersion() {
		close(release)
		t.Fatalf("expected idx2 to reuse ImpactVersion %s, got %s", idx1.EffectiveVersion(), idx2.EffectiveVersion())
	}
	if idx1.Cacheable() {
		close(release)
		t.Fatal("expected superseded idx1.Cacheable() == false")
	}
	close(release)

	if err := <-done; err != nil {
		t.Fatalf("in-flight HubPageWith(idx1): %v", err)
	}

	// 1. Neither pagePoolCache nor standingCache may contain idx1's stale result.
	pagePoolCache.mu.RLock()
	poolBases := len(pagePoolCache.bases)
	pagePoolCache.mu.RUnlock()
	if poolBases != 0 {
		t.Fatalf("superseded idx1 backfilled pagePoolCache: bases=%d, want 0", poolBases)
	}
	standingCache.mu.RLock()
	standingSlots := len(standingCache.slots)
	standingCache.mu.RUnlock()
	if standingSlots != 0 {
		t.Fatalf("superseded idx1 backfilled standingCache: slots=%d, want 0", standingSlots)
	}

	// 2. idx2's tracker must NOT have been polluted with idx1's stale ("proj-late" -> miss) lookup!
	idx2Check := BuildWirePlaceIndex([]entry.KBProject{
		{ID: "proj-known", Name: "Known"},
		{ID: "proj-late", Name: "Late"},
		{ID: "proj-extra", Name: "Extra"},
	}, nil, nil, nil)
	if idx2Check.Reconcile(idx2) {
		t.Fatal("superseded idx1 polluted idx2 tracker with stale lookup result")
	}

	// 3. Subsequent read with idx2Check populates caches cleanly with proj-late aligned.
	res2, _, err := HubPageWith(st, nil, nil, mkParams(idx2Check))
	if err != nil {
		t.Fatalf("HubPageWith(idx2Check): %v", err)
	}
	if len(res2.Entries) == 0 {
		t.Fatal("expected HubPageWith(idx2Check) to return e-inflight")
	}
	if slug, ok := idx2Check.LookupKBProject("proj-late"); !ok || slug != "proj-late" {
		t.Fatalf("expected proj-late to resolve on idx2Check, got (%q, %t)", slug, ok)
	}

	// 4. selfCardWireCache must also refuse installing a superseded idxA build.
	idxA := BuildWirePlaceIndex([]entry.KBProject{{ID: "proj-known", Name: "Known"}}, nil, nil, nil)
	idxA.Reconcile(nil)
	idxB := BuildWirePlaceIndex([]entry.KBProject{{ID: "proj-known", Name: "Known"}, {ID: "proj-late", Name: "Late"}}, nil, nil, nil)
	v := &poolRoomView{}
	ck := selfCardWireCacheKey{selfCardHash: [16]byte{1}, wireAppKey: "wa:" + idxA.EffectiveVersion()}
	ws, err := v.getOrBuildSelfCardWireStateCtx(context.Background(), ck, idxA, func() *wirePoolState {
		_ = idxB.Reconcile(idxA) // supersede idxA mid-build while reusing ImpactVersion
		return &wirePoolState{}
	})
	if err != nil || ws == nil {
		t.Fatalf("getOrBuildSelfCardWireStateCtx: ws=%v err=%v", ws, err)
	}
	if _, cached := v.lookupSelfCardWireState(ck); cached {
		t.Fatal("superseded idxA backfilled selfCardWireCache")
	}
}

// TestWirePlaceObservedLookupCoversColdLazyDerivedAndUserExclusion verifies that
// observed-lookup recording catches coordinate changes across:
//   - cold-tier entries
//   - dehydrated lazy historical evidence
//   - derived content (person:fact / person:portrait)
//   - user-grade exclusion (WireNoSendUnalignedUserExclusion) withdrawal on conflict
func TestWirePlaceObservedLookupCoversColdLazyDerivedAndUserExclusion(t *testing.T) {
	now := "2026-12-25"

	// Case A: Cold-tier entry + dehydrated lazy historical evidence + derived person:fact
	//         whose referenced session changes project -> Reconcile MUST invalidate.
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	st.S.Exits = &entry.Exits{Projects: []entry.KBProject{
		{ID: "proj-a", Name: "Alpha"},
		{ID: "proj-b", Name: "Beta"},
	}}
	st.S.Entries = map[string]*entry.Entry{
		"e-lazy-hist": {
			ID: "e-lazy-hist", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Text: "Lazy historical rule", Count: 3, First: "2026-06-01", Last: "2026-12-20",
			Scopes: []entry.Scope{{Kind: "task", Name: "agents/node-1/sess-hist"}},
			Evidence: []entry.Evidence{
				{Source: entry.SrcAgent, Ref: "agents/node-1/sess-hist", Day: "2026-06-01", Who: entry.WhoSelf, Role: "user", Quote: "hist"},
				{Source: entry.SrcChat, Ref: "chats/c-cur", Day: "2026-12-20", Who: entry.WhoSelf, Role: "user", Quote: "cur"},
			},
		},
		"e-derived-person": {
			ID: "e-derived-person", Facet: entry.People, Person: "person:alex", Part: entry.PartFact,
			Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Text: "Alex leads orchard alpha reviews", Count: 3, First: "2026-12-01", Last: "2026-12-20",
			Scopes:   []entry.Scope{{Kind: "task", Name: "agents/node-1/sess-person"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/node-1/sess-person", Day: "2026-12-20", Who: entry.WhoSelf, Role: "user"}},
		},
		"e-cold-old": {
			ID: "e-cold-old", Facet: entry.Work, Grain: entry.Action, Status: entry.Dormant, Origin: entry.Behavior,
			Text: "Cold tier historical observation", Count: 1, First: "2025-01-01", Last: "2025-01-01",
			Scopes:   []entry.Scope{{Kind: "task", Name: "agents/node-1/sess-cold"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/node-1/sess-cold", Day: "2025-01-01", Who: entry.WhoSelf, Role: "user"}},
		},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Save: %v", err)
	}
	_ = st.Retier("2026-12-25")
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()
	_ = st.Close()

	serveSt, err := store.OpenWithOptions(dir, store.OpenOptions{LazyEvidence: true, LazyMemberSummary: true, SlimServeEntries: true})
	if err != nil {
		t.Fatalf("OpenWithOptions serve: %v", err)
	}
	defer serveSt.Close()

	baseSess := map[string]WireSessionPlace{
		"sess-hist":   {Found: true, LogicalID: "conv-hist-a", Space: "work", Project: "proj-a"},
		"sess-person": {Found: true, LogicalID: "conv-person-a", Space: "work", Project: "proj-a"},
		"sess-cold":   {Found: true, LogicalID: "conv-cold-a", Space: "work", Project: "proj-a"},
	}
	projs := serveSt.S.Exits.Projects

	// Exercise real alignment on lazy historical, derived person:fact, and cold-tier session IDs.
	for _, tc := range []struct {
		name      string
		entryID   string
		taskRef   string
		mutateKey string
		wantRoot  string
	}{
		{"lazy_historical_evidence", "e-lazy-hist", "agents/node-1/sess-hist", "sess-hist", "conv-hist-a"},
		{"derived_person_fact", "e-derived-person", "agents/node-1/sess-person", "sess-person", "conv-person-a"},
		{"cold_tier_entry", "e-cold-old", "agents/node-1/sess-cold", "sess-cold", "conv-cold-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx1 := BuildWirePlaceIndex(projs, nil, baseSess, nil)
			idx1.Reconcile(nil)
			var audit WireApplicabilityAudit
			res := finalizeAlignedWire(tc.entryID, settle.WireApplicability{
				Where: settle.WireWhere{
					Mode:   settle.WireModeLimited,
					Places: []settle.WirePlace{{Kind: settle.WirePlaceTask, ID: tc.taskRef}},
				},
				Who:  settle.WireWho{Mode: settle.WireModeUnstated},
				When: settle.WireWhen{Mode: settle.WireModeUnstated},
			}, nil, false, WireFoldOptions{Now: now, PlaceIndex: idx1}, &audit)
			if res.NoSend || res.Where == nil || len(res.Where.Places) != 1 || res.Where.Places[0].ID != tc.wantRoot {
				t.Fatalf("%s: expected aligned %s, got res=%+v", tc.name, tc.wantRoot, res)
			}
			// Mutate the session's project from proj-a -> proj-b.
			modSess := make(map[string]WireSessionPlace, len(baseSess))
			for k, v := range baseSess {
				modSess[k] = v
			}
			modSess[tc.mutateKey] = WireSessionPlace{Found: true, LogicalID: tc.wantRoot, Space: "work", Project: "proj-b"}
			idx2 := BuildWirePlaceIndex(projs, nil, modSess, nil)
			if !idx2.Reconcile(idx1) {
				t.Fatalf("%s: changing %s project did not invalidate via Reconcile", tc.name, tc.mutateKey)
			}
		})
	}

	// Case B: User-grade exclusion withdrawal on coordinate conflict (poisoned project key -> NoSend).
	t.Run("user_grade_exclusion_withdrawn_on_coordinate_conflict", func(t *testing.T) {
		idx1 := BuildWirePlaceIndex([]entry.KBProject{
			{ID: "proj-a", Name: "Alpha", Dirs: []string{"/work/shared-repo"}},
		}, nil, nil, nil)
		idx1.Reconcile(nil)
		app := settle.WireApplicability{
			Where: settle.WireWhere{
				Mode:     settle.WireModeAny,
				Excluded: []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "shared-repo"}},
			},
			Who:  settle.WireWho{Mode: settle.WireModeUnstated},
			When: settle.WireWhen{Mode: settle.WireModeUnstated},
		}
		var audit1 WireApplicabilityAudit
		res1 := finalizeAlignedWire("e-user-excl", app, nil, false, WireFoldOptions{Now: now, PlaceIndex: idx1}, &audit1)
		if res1.NoSend || res1.Where == nil || len(res1.Where.Excluded) != 1 || res1.Where.Excluded[0].ID != "proj-a" {
			t.Fatalf("initial aligned exclusion failed: res=%+v audit=%+v", res1, audit1)
		}
		// Introduce a second project with conflicting dir basename -> shared-repo becomes poisoned -> must invalidate & NoSend!
		idx2 := BuildWirePlaceIndex([]entry.KBProject{
			{ID: "proj-a", Name: "Alpha", Dirs: []string{"/work/shared-repo"}},
			{ID: "proj-b", Name: "Beta", Dirs: []string{"/other/shared-repo"}},
		}, nil, nil, nil)
		if !idx2.Reconcile(idx1) {
			t.Fatal("coordinate conflict on user-grade excluded project did not invalidate")
		}
		var audit2 WireApplicabilityAudit
		res2 := finalizeAlignedWire("e-user-excl", app, nil, false, WireFoldOptions{Now: now, PlaceIndex: idx2}, &audit2)
		if !res2.NoSend || audit2.NoSendReasons[WireNoSendUnalignedUserExclusion] != 1 {
			t.Fatalf("expected user-grade exclusion withdrawal (%s) on conflict, got res=%+v audit=%+v",
				WireNoSendUnalignedUserExclusion, res2, audit2)
		}
	})
}

// TestSynthetic25KObservedTrackerMemoryAndKeys measures the number of distinct
// observed lookup keys and incremental memory held by wirePlaceTracker on a
// 25,000-entry synthetic store with WireApplicability enabled.
func TestSynthetic25KObservedTrackerMemoryAndKeys(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	asOf := "2026-12-25"
	entries := buildSynthetic25KEntries(asOf, false)
	const (
		nProj = 200
		nSess = 500
		nConv = 500
	)
	projs := make([]entry.KBProject, 0, nProj)
	knownProjs := make([]string, 0, nProj)
	for i := 0; i < nProj; i++ {
		id := fmt.Sprintf("proj-%03d", i)
		projs = append(projs, entry.KBProject{ID: id, Name: fmt.Sprintf("Project %03d", i)})
		knownProjs = append(knownProjs, id)
	}
	convs := make(map[string]WireConversationPlace, nConv)
	sess := make(map[string]WireSessionPlace, nSess)
	for i := 0; i < nConv; i++ {
		convs[fmt.Sprintf("conv-%03d", i)] = WireConversationPlace{Space: "work", Project: fmt.Sprintf("proj-%03d", i%nProj)}
	}
	for i := 0; i < nSess; i++ {
		sess[fmt.Sprintf("sess-%03d", i)] = WireSessionPlace{Found: true, LogicalID: fmt.Sprintf("conv-%03d", i%nConv), Space: "work", Project: fmt.Sprintf("proj-%03d", i%nProj)}
	}
	for i := 0; i < 25000; i++ {
		e := entries[fmt.Sprintf("syn-%05d", i)]
		e.Evidence[0].SessionClass = entry.SessionDirectHuman
		e.Evidence[0].Authority = entry.AuthDirectSelfStatement
		switch i % 3 {
		case 0:
			pName := fmt.Sprintf("proj-%03d", (i/3)%nProj)
			e.Evidence[0].Workspace = pName
			c := entry.NewClaims()
			if obs, err := entry.NewClaimObs(
				entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: pName}}, Ss: entry.ClaimStated},
				"", "", e.Evidence[0].Ref, e.Evidence[0].Day, false,
				[]entry.ClaimCoord{{S: e.Evidence[0].Source, RK: "chat", Ws: pName}},
			); err == nil && c.Apply(obs) == nil {
				c.SetSeen(e.Evidence)
				e.Claims = c
			}
		case 1:
			idxS := (i / 3) % nSess
			alias := fmt.Sprintf("agent-alias-%03d", idxS)
			sRef := fmt.Sprintf("agents/node-a/sess-%03d", idxS)
			e.Evidence[0].Source = entry.SrcAgent
			e.Evidence[0].Ref = sRef
			e.Evidence[0].Workspace = alias
			c := entry.NewClaims()
			if obs, err := entry.NewClaimObs(
				entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: alias}}, Ss: entry.ClaimStated},
				"", "", sRef, e.Evidence[0].Day, false,
				[]entry.ClaimCoord{{S: entry.SrcAgent, RK: "agent", Ws: alias}},
			); err == nil && c.Apply(obs) == nil {
				c.SetSeen(e.Evidence)
				e.Claims = c
			}
		case 2:
			idxC := (i / 3) % nConv
			alias := fmt.Sprintf("alias-unmapped-%03d", idxC)
			cRef := fmt.Sprintf("chats/persona-conv-%03d", idxC)
			e.Evidence[0].Ref = cRef
			e.Evidence[0].Workspace = alias
			c := entry.NewClaims()
			if obs, err := entry.NewClaimObs(
				entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: alias}}, Ss: entry.ClaimStated},
				"", "", cRef, e.Evidence[0].Day, false,
				[]entry.ClaimCoord{{S: entry.SrcChat, RK: "chat", Ws: alias}},
			); err == nil && c.Apply(obs) == nil {
				c.SetSeen(e.Evidence)
				e.Claims = c
			}
		}
	}
	st := &store.State{
		Entries: entries,
		Exits:   &entry.Exits{Projects: projs},
	}
	idx := BuildWirePlaceIndex(projs, nil, sess, convs)
	idx.Reconcile(nil)
	src := synthAppClaimsSource(st, knownProjs, nil, nil)

	t0 := time.Now()
	after := ""
	totalEmitted := 0
	for {
		res, _, err := HubPageWith(st, nil, nil, Params{
			Contribution:      "enkeep-memory",
			Limit:             500,
			After:             after,
			ResidentBytes:     ApplicabilityMaxResidentBytes,
			AsOfDay:           asOf,
			StandingProfile:   StandingProfileApplicability,
			UnifiedLine:       true,
			ClaimsSource:      src,
			WireApplicability: true,
			WireSource:        src,
			WirePlaceIndex:    idx,
			WireBase:          WireReadingBase{KnownProjects: knownProjs, MainSpaceNames: []string{"main"}},
		})
		if err != nil {
			t.Fatalf("25K WireApplicability HubPageWith: %v", err)
		}
		totalEmitted += len(res.Entries)
		if !res.HasMore || res.After == "" || totalEmitted >= 25000 {
			break
		}
		after = res.After
	}
	elapsed := time.Since(t0)
	pk, sk, ck := observedKeyCounts(idx)
	if pk == 0 || sk == 0 || ck == 0 {
		t.Fatalf("expected non-zero observed tracker counts across all 3 maps on 25K store, got proj=%d sess=%d conv=%d (emitted=%d)", pk, sk, ck, totalEmitted)
	}
	// Verify Reconcile cost on unrelated refresh is sub-millisecond and returns false.
	idxUnrel := BuildWirePlaceIndex(append(projs, entry.KBProject{ID: "proj-unrel", Name: "Unrel"}), nil, sess, convs)
	rt0 := time.Now()
	changed := idxUnrel.Reconcile(idx)
	reconcileUs := time.Since(rt0).Microseconds()
	if changed {
		t.Fatal("unrelated project addition unexpectedly invalidated 25K tracker")
	}
	ClearPagePoolCache()

	// Measure the actual steady-state heap footprint of the populated 25K tracker.
	// Taking a single HeapAlloc delta across the whole HubPageWith loop is invalid
	// because GC can collect temporary allocations or dead setup fixtures between
	// mBefore and mAfter, collapsing the delta to 0 B. Instead, snapshot the exact
	// observed keys from idxUnrel.tracker and retain N identical replayed trackers
	// (with cloned key strings so each copy owns independent string backing memory)
	// across double-GC MemStats readings, keeping all fixtures live.
	var projKeys, sessKeys, convKeys []string
	idxUnrel.tracker.mu.RLock()
	for k := range idxUnrel.tracker.proj {
		projKeys = append(projKeys, k)
	}
	for k := range idxUnrel.tracker.sess {
		sessKeys = append(sessKeys, k)
	}
	for k := range idxUnrel.tracker.conv {
		convKeys = append(convKeys, k)
	}
	idxUnrel.tracker.mu.RUnlock()

	const sampleCopies = 16
	runtime.GC()
	runtime.GC()
	var mTrackerBefore runtime.MemStats
	runtime.ReadMemStats(&mTrackerBefore)

	copies := make([]*wirePlaceTracker, sampleCopies)
	for n := 0; n < sampleCopies; n++ {
		cloneIdx := &WirePlaceIndex{
			Sessions:      idxUnrel.Sessions,
			Conversations: idxUnrel.Conversations,
			projectKeys:   idxUnrel.projectKeys,
		}
		tr := &wirePlaceTracker{owner: cloneIdx}
		cloneIdx.tracker = tr
		for _, k := range projKeys {
			kc := strings.Clone(k)
			slug, ok := cloneIdx.lookupKBProjectRaw(kc)
			recordWireLookup(cloneIdx, &tr.proj, kc, slug, ok)
		}
		for _, k := range sessKeys {
			kc := strings.Clone(k)
			sp, ok := cloneIdx.Sessions[kc]
			recordWireLookup(cloneIdx, &tr.sess, kc, sp, ok)
		}
		for _, k := range convKeys {
			kc := strings.Clone(k)
			cp, ok := cloneIdx.Conversations[kc]
			recordWireLookup(cloneIdx, &tr.conv, kc, cp, ok)
		}
		copies[n] = tr
	}
	runtime.GC()
	runtime.GC()
	var mTrackerAfter runtime.MemStats
	runtime.ReadMemStats(&mTrackerAfter)

	runtime.KeepAlive(copies)
	runtime.KeepAlive(st)
	runtime.KeepAlive(entries)
	runtime.KeepAlive(src)
	runtime.KeepAlive(projs)
	runtime.KeepAlive(knownProjs)
	runtime.KeepAlive(sess)
	runtime.KeepAlive(convs)
	runtime.KeepAlive(idx)
	runtime.KeepAlive(idxUnrel)

	var trackerHeapBytes int64
	if mTrackerAfter.HeapAlloc > mTrackerBefore.HeapAlloc {
		trackerHeapBytes = int64((mTrackerAfter.HeapAlloc - mTrackerBefore.HeapAlloc) / sampleCopies)
	}
	if trackerHeapBytes <= 0 {
		t.Fatalf("invalid 25K tracker heap measurement: got %d B (before=%d after=%d copies=%d)",
			trackerHeapBytes, mTrackerBefore.HeapAlloc, mTrackerAfter.HeapAlloc, sampleCopies)
	}
	const maxTrackerBudgetBytes = 5 << 20
	if trackerHeapBytes >= maxTrackerBudgetBytes {
		t.Fatalf("25K tracker heap footprint %d B exceeded budget %d B", trackerHeapBytes, maxTrackerBudgetBytes)
	}
	totalKeys := pk + sk + ck
	t.Logf("SYNTH25K_TRACKER emitted=%d elapsed_ms=%d reconcile_us=%d tracked_proj=%d tracked_sess=%d tracked_conv=%d total_keys=%d tracker_heap_bytes=%d bytes_per_key=%d",
		totalEmitted, elapsed.Milliseconds(), reconcileUs, pk, sk, ck, totalKeys, trackerHeapBytes, trackerHeapBytes/int64(totalKeys))
}

// TestPoolBuildInFlightInvalidationDoesNotBackfill verifies that an in-flight
// pool build whose generation was superseded by ClearPagePoolCache() never
// backfills stale data into pagePoolCache.
func TestPoolBuildInFlightInvalidationDoesNotBackfill(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st := &store.State{Entries: map[string]*entry.Entry{
		"e-1": {
			ID: "e-1", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
			Text: "Original cached text", Count: 3, First: "2026-12-01", Last: "2026-12-25",
		},
	}}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	cacheDiag.mu.Lock()
	prevLogf := cacheDiag.logf
	cacheDiag.logf = func(format string, args ...any) {
		if strings.Contains(format, "memsrc: pool build:") {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
	}
	cacheDiag.mu.Unlock()
	t.Cleanup(func() {
		cacheDiag.mu.Lock()
		cacheDiag.logf = prevLogf
		cacheDiag.mu.Unlock()
	})

	done := make(chan error, 1)
	go func() {
		_, _, err := HubPageWith(st, nil, nil, Params{Contribution: "enkeep-memory", Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-25"})
		done <- err
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("in-flight pool build did not reach diag point before cache install")
	}

	// Invalidate cache while the build is in flight (between build completion and pagePoolCache install).
	ClearPagePoolCache()
	close(release)

	if err := <-done; err != nil {
		t.Fatalf("in-flight HubPageWith error: %v", err)
	}

	pagePoolCache.mu.RLock()
	cachedBases := len(pagePoolCache.bases)
	pagePoolCache.mu.RUnlock()
	if cachedBases != 0 {
		t.Fatalf("in-flight build backfilled pagePoolCache after ClearPagePoolCache(): bases=%d, want 0", cachedBases)
	}
}

// TestConcurrentReadWithNewWirePlaceIndexDoesNotCoalesceOntoOldBuild verifies
// that when an old WirePlaceIndex build is still in flight and a newer index
// inherits the same ImpactVersion (with a different full Version), a concurrent
// read using the new index does not coalesce onto the old singleflight build
// across poolViewSF/standingSF or selfCardWireSF.
func TestConcurrentReadWithNewWirePlaceIndexDoesNotCoalesceOntoOldBuild(t *testing.T) {
	t.Run("poolViewSF_and_standingSF", func(t *testing.T) {
		ClearPagePoolCache()
		t.Cleanup(ClearPagePoolCache)

		asOf := "2026-12-25"
		st := &store.State{
			Exits: &entry.Exits{Projects: []entry.KBProject{
				{ID: "proj-known", Name: "Known"},
				{ID: "proj-late", Name: "Late"},
			}},
			Entries: map[string]*entry.Entry{
				"e-sf": {
					ID: "e-sf", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
					Text: "Concurrent singleflight must not coalesce across WirePlaceIndex versions", Count: 4, First: "2026-12-01", Last: asOf,
					Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "proj-late"}},
					Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/persona-c1", Day: asOf, Who: entry.WhoSelf, Role: "user", Quote: "check singleflight isolation"}},
				},
			},
		}

		idx1 := BuildWirePlaceIndex([]entry.KBProject{{ID: "proj-known", Name: "Known"}}, nil, nil, nil)
		idx1.Reconcile(nil)
		_, _ = idx1.LookupKBProject("proj-known")
		idx2 := BuildWirePlaceIndex([]entry.KBProject{
			{ID: "proj-known", Name: "Known"},
			{ID: "proj-late", Name: "Late"},
		}, nil, nil, nil)

		entered := make(chan struct{})
		release := make(chan struct{})
		var blockedFirst atomic.Bool
		restore := SetStandingBuildHooksForTest(func() {
			if blockedFirst.CompareAndSwap(false, true) {
				close(entered)
				<-release
			}
		}, nil)
		defer restore()

		src := synthAppClaimsSource(st, []string{"proj-known", "proj-late"}, nil, nil)
		mkParams := func(idx *WirePlaceIndex) Params {
			return Params{
				Contribution:      "enkeep-memory",
				Limit:             50,
				ResidentBytes:     ApplicabilityMaxResidentBytes,
				AsOfDay:           asOf,
				StandingProfile:   StandingProfileApplicability,
				UnifiedLine:       true,
				ClaimsSource:      src,
				WireApplicability: true,
				WireSource:        src,
				WirePlaceIndex:    idx,
				WireBase:          WireReadingBase{KnownProjects: []string{"proj-known", "proj-late"}, MainSpaceNames: []string{"main"}},
			}
		}

		oldDone := make(chan error, 1)
		go func() {
			_, _, err := HubPageWith(st, nil, nil, mkParams(idx1))
			oldDone <- err
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("in-flight HubPageWith(idx1) did not reach standing build hook")
		}

		if changed := idx2.Reconcile(idx1); changed {
			close(release)
			t.Fatal("expected idx2.Reconcile(idx1) to return false (reusing ImpactVersion)")
		}
		if idx2.EffectiveVersion() != idx1.EffectiveVersion() {
			close(release)
			t.Fatalf("expected shared ImpactVersion %s, got %s", idx1.EffectiveVersion(), idx2.EffectiveVersion())
		}
		if idx2.Version == idx1.Version {
			close(release)
			t.Fatal("expected distinct full Versions for idx1 and idx2")
		}

		// Issue concurrent read with idx2 WHILE idx1 is still blocked inside its build.
		type newRes struct {
			res Result
			err error
		}
		newDone := make(chan newRes, 1)
		go func() {
			r, _, err := HubPageWith(st, nil, nil, mkParams(idx2))
			newDone <- newRes{res: r, err: err}
		}()

		var got newRes
		select {
		case got = <-newDone:
		case <-time.After(3 * time.Second):
			close(release)
			<-oldDone
			t.Fatal("concurrent HubPageWith(idx2) coalesced onto blocked idx1 build instead of building independently")
		}
		if got.err != nil {
			close(release)
			<-oldDone
			t.Fatalf("concurrent HubPageWith(idx2) error: %v", got.err)
		}
		var alignedLate bool
		for _, e := range got.res.Entries {
			if e.ID == "e-sf" && e.Where != nil {
				for _, p := range e.Where.Places {
					if p.Kind == settle.WirePlaceProject && p.ID == "proj-late" {
						alignedLate = true
					}
				}
			}
		}
		if !alignedLate {
			close(release)
			<-oldDone
			t.Fatalf("concurrent HubPageWith(idx2) did not align proj-late (likely received idx1 result): entries=%+v", got.res.Entries)
		}

		close(release)
		if err := <-oldDone; err != nil {
			t.Fatalf("in-flight HubPageWith(idx1) error: %v", err)
		}
	})

	t.Run("selfCardWireSF", func(t *testing.T) {
		idx1 := BuildWirePlaceIndex([]entry.KBProject{{ID: "proj-a", Name: "Alpha"}}, nil, nil, nil)
		idx1.Reconcile(nil)
		_, _ = idx1.LookupKBProject("proj-a")
		idx2 := BuildWirePlaceIndex([]entry.KBProject{
			{ID: "proj-a", Name: "Alpha"},
			{ID: "proj-b", Name: "Beta"},
		}, nil, nil, nil)
		if changed := idx2.Reconcile(idx1); changed {
			t.Fatal("expected idx2.Reconcile(idx1) to reuse ImpactVersion")
		}
		if idx2.EffectiveVersion() != idx1.EffectiveVersion() || idx2.Version == idx1.Version {
			t.Fatalf("expected same ImpactVersion and distinct Version: idx1=(%s,%s) idx2=(%s,%s)",
				idx1.EffectiveVersion(), idx1.Version, idx2.EffectiveVersion(), idx2.Version)
		}

		view := &poolRoomView{}
		ck := selfCardWireCacheKey{wireAppKey: idx1.EffectiveVersion()}
		ws1 := &wirePoolState{}
		ws2 := &wirePoolState{}
		entered := make(chan struct{})
		release := make(chan struct{})

		oldDone := make(chan *wirePoolState, 1)
		go func() {
			ws, _ := view.getOrBuildSelfCardWireStateCtx(context.Background(), ck, idx1, func() *wirePoolState {
				close(entered)
				<-release
				return ws1
			})
			oldDone <- ws
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("selfCardWireSF idx1 build did not start")
		}

		newDone := make(chan *wirePoolState, 1)
		go func() {
			ws, _ := view.getOrBuildSelfCardWireStateCtx(context.Background(), ck, idx2, func() *wirePoolState {
				return ws2
			})
			newDone <- ws
		}()
		select {
		case got := <-newDone:
			if got != ws2 {
				close(release)
				<-oldDone
				t.Fatalf("selfCardWireSF idx2 received wrong state pointer (got ws1=%t)", got == ws1)
			}
		case <-time.After(3 * time.Second):
			close(release)
			<-oldDone
			t.Fatal("selfCardWireSF idx2 coalesced onto blocked idx1 build")
		}
		close(release)
		<-oldDone
	})
}

// TestSupersededOldIndexLateLookupDoesNotPolluteNewTracker verifies that late
// lookups on an already-superseded WirePlaceIndex—including lookups that passed
// the lock-free superseded check before Reconcile took the write lock—never
// write stale entries into the new index's tracker.
func TestSupersededOldIndexLateLookupDoesNotPolluteNewTracker(t *testing.T) {
	t.Run("post_reconcile_late_lookups_ignored", func(t *testing.T) {
		idx1 := BuildWirePlaceIndex(
			[]entry.KBProject{{ID: "proj-old", Name: "Shared"}},
			nil,
			map[string]WireSessionPlace{"sess-late": {Found: true, LogicalID: "conv-old", Space: "work", Project: "proj-old"}},
			map[string]WireConversationPlace{"conv-late": {Space: "work", Project: "proj-old"}},
		)
		idx1.Reconcile(nil)
		idx2 := BuildWirePlaceIndex(
			[]entry.KBProject{{ID: "proj-new", Name: "Shared"}},
			nil,
			map[string]WireSessionPlace{"sess-late": {Found: true, LogicalID: "conv-new", Space: "work", Project: "proj-new"}},
			map[string]WireConversationPlace{"conv-late": {Space: "work", Project: "proj-new"}},
		)
		if changed := idx2.Reconcile(idx1); changed {
			t.Fatal("expected idx2.Reconcile(idx1) == false when idx1 recorded 0 keys")
		}
		if idx1.tracker != idx2.tracker {
			t.Fatal("expected idx2 to inherit idx1's tracker instance")
		}

		// Late lookups on superseded idx1 return idx1's old values but must NOT record into idx2's tracker.
		_, _ = idx1.lookupSession("sess-late")
		_, _ = idx1.lookupConversation("conv-late")
		_, _ = idx1.LookupKBProject("Shared")

		pk, sk, ck := observedKeyCounts(idx2)
		if pk != 0 || sk != 0 || ck != 0 {
			t.Fatalf("late lookups on superseded idx1 polluted idx2 tracker: proj=%d sess=%d conv=%d, want 0/0/0", pk, sk, ck)
		}
		// A third index agreeing with idx2 must still reconcile cleanly (no false invalidation from polluted keys).
		idx3 := BuildWirePlaceIndex(
			[]entry.KBProject{{ID: "proj-new", Name: "Shared"}, {ID: "proj-extra", Name: "Extra"}},
			nil,
			map[string]WireSessionPlace{"sess-late": {Found: true, LogicalID: "conv-new", Space: "work", Project: "proj-new"}},
			map[string]WireConversationPlace{"conv-late": {Space: "work", Project: "proj-new"}},
		)
		if idx3.Reconcile(idx2) {
			t.Fatal("idx3.Reconcile(idx2) unexpectedly invalidated due to polluted tracker state")
		}
	})

	t.Run("lock_internal_recheck_blocks_inflight_lookup_past_fast_check", func(t *testing.T) {
		idx1 := BuildWirePlaceIndex(
			[]entry.KBProject{{ID: "proj-old", Name: "Shared"}},
			nil,
			map[string]WireSessionPlace{"sess-race": {Found: true, LogicalID: "conv-old", Space: "work", Project: "proj-old"}},
			map[string]WireConversationPlace{"conv-race": {Space: "work", Project: "proj-old"}},
		)
		idx1.Reconcile(nil)
		idx2 := BuildWirePlaceIndex(
			[]entry.KBProject{{ID: "proj-new", Name: "Shared"}},
			nil,
			map[string]WireSessionPlace{"sess-race": {Found: true, LogicalID: "conv-new", Space: "work", Project: "proj-new"}},
			map[string]WireConversationPlace{"conv-race": {Space: "work", Project: "proj-new"}},
		)

		// Hold t.mu.Lock() while idx1.superseded is still false so the three lookup
		// goroutines pass the lock-free `idx.superseded.Load()` check and park on
		// t.mu.RLock(); then transfer ownership under t.mu.Lock() (exact Reconcile
		// critical section) before releasing the lock. The lock-internal guard
		// `t.owner == idx && !idx.superseded.Load()` must block all three writes.
		tr := idx1.tracker
		tr.mu.Lock()
		var wg sync.WaitGroup
		wg.Add(3)
		started := make(chan struct{}, 3)
		go func() {
			defer wg.Done()
			started <- struct{}{}
			_, _ = idx1.lookupSession("sess-race")
		}()
		go func() {
			defer wg.Done()
			started <- struct{}{}
			_, _ = idx1.lookupConversation("conv-race")
		}()
		go func() {
			defer wg.Done()
			started <- struct{}{}
			_, _ = idx1.LookupKBProject("Shared")
		}()
		for i := 0; i < 3; i++ {
			<-started
		}
		// Give goroutines time to pass the lock-free superseded check and park on tr.mu.RLock().
		time.Sleep(10 * time.Millisecond)

		idx1.superseded.Store(true)
		tr.owner = idx2
		idx2.tracker = tr
		idx2.ImpactVersion = idx1.EffectiveVersion()
		tr.mu.Unlock()

		wg.Wait()

		pk, sk, ck := observedKeyCounts(idx2)
		if pk != 0 || sk != 0 || ck != 0 {
			t.Fatalf("in-flight lookups past fast check polluted new tracker: proj=%d sess=%d conv=%d, want 0/0/0", pk, sk, ck)
		}
	})

	t.Run("concurrent_reconcile_and_old_lookups_race_clean", func(t *testing.T) {
		for iter := 0; iter < 20; iter++ {
			sess1 := make(map[string]WireSessionPlace, 32)
			sess2 := make(map[string]WireSessionPlace, 32)
			for i := 0; i < 32; i++ {
				k := fmt.Sprintf("sess-%02d", i)
				sess1[k] = WireSessionPlace{Found: true, LogicalID: "conv-old", Space: "work", Project: "proj-old"}
				sess2[k] = WireSessionPlace{Found: true, LogicalID: "conv-new", Space: "work", Project: "proj-new"}
			}
			idx1 := BuildWirePlaceIndex(nil, nil, sess1, nil)
			idx1.Reconcile(nil)
			idx2 := BuildWirePlaceIndex(nil, nil, sess2, nil)

			var wg sync.WaitGroup
			start := make(chan struct{})
			for g := 0; g < 4; g++ {
				wg.Add(1)
				go func(base int) {
					defer wg.Done()
					<-start
					for i := 0; i < 8; i++ {
						_, _ = idx1.lookupSession(fmt.Sprintf("sess-%02d", base*8+i))
					}
				}(g)
			}
			var changed bool
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				changed = idx2.Reconcile(idx1)
			}()
			close(start)
			wg.Wait()

			if !changed {
				// Reconcile returned false (inherited tracker), so NO key recorded in idx2.tracker
				// may carry idx1's conflicting "proj-old" value.
				idx2.tracker.mu.RLock()
				for k, res := range idx2.tracker.sess {
					if res.ok && res.v.Project == "proj-old" {
						idx2.tracker.mu.RUnlock()
						t.Fatalf("iter %d: stale idx1 lookup %q=%+v polluted idx2 tracker after Reconcile()==false", iter, k, res)
					}
				}
				idx2.tracker.mu.RUnlock()
			}
		}
	})
}

// TestReconcileAlreadySupersededOldIndexForcesNewImpactVersion verifies that
// calling Reconcile against an already-superseded WirePlaceIndex always returns
// true and allocates a fresh ImpactVersion, without disturbing the current owner.
func TestReconcileAlreadySupersededOldIndexForcesNewImpactVersion(t *testing.T) {
	t.Run("after_tracker_transfer_changed_false", func(t *testing.T) {
		idx1 := BuildWirePlaceIndex([]entry.KBProject{{ID: "proj-a", Name: "Alpha"}}, nil, nil, nil)
		idx1.Reconcile(nil)
		v1 := idx1.EffectiveVersion()
		_, _ = idx1.LookupKBProject("proj-a")

		idx2 := BuildWirePlaceIndex([]entry.KBProject{
			{ID: "proj-a", Name: "Alpha"},
			{ID: "proj-u1", Name: "Unrel1"},
		}, nil, nil, nil)
		if idx2.Reconcile(idx1) {
			t.Fatal("expected idx2.Reconcile(idx1) == false on unrelated addition")
		}
		if idx2.EffectiveVersion() != v1 {
			t.Fatalf("expected idx2 to keep ImpactVersion %s, got %s", v1, idx2.EffectiveVersion())
		}

		// Re-reconciling a third index against the already-superseded idx1 MUST invalidate and allocate a new version.
		idx3 := BuildWirePlaceIndex([]entry.KBProject{
			{ID: "proj-a", Name: "Alpha"},
			{ID: "proj-u2", Name: "Unrel2"},
		}, nil, nil, nil)
		if !idx3.Reconcile(idx1) {
			t.Fatal("expected idx3.Reconcile(superseded idx1) == true")
		}
		if idx3.EffectiveVersion() == "" || idx3.EffectiveVersion() == v1 {
			t.Fatalf("expected fresh ImpactVersion != %s, got %q", v1, idx3.EffectiveVersion())
		}
		// idx2's tracker ownership must remain intact.
		idx2.tracker.mu.RLock()
		owner := idx2.tracker.owner
		idx2.tracker.mu.RUnlock()
		if owner != idx2 {
			t.Fatalf("re-reconciling against superseded idx1 corrupted idx2 tracker owner")
		}
	})

	t.Run("after_invalidation_changed_true", func(t *testing.T) {
		idx1 := BuildWirePlaceIndex([]entry.KBProject{{ID: "proj-a", Name: "Alpha"}}, nil, nil, nil)
		idx1.Reconcile(nil)
		v1 := idx1.EffectiveVersion()
		_, _ = idx1.LookupKBProject("proj-a")

		// Mutate observed proj-a so idx2.Reconcile(idx1) returns true and drops t.owner to nil.
		idx2 := BuildWirePlaceIndex([]entry.KBProject{{ID: "proj-b", Name: "Beta"}}, nil, nil, nil)
		if !idx2.Reconcile(idx1) {
			t.Fatal("expected idx2.Reconcile(idx1) == true on observed project removal")
		}
		v2 := idx2.EffectiveVersion()
		if v2 == v1 {
			t.Fatalf("expected idx2 new ImpactVersion != %s", v1)
		}

		// Even if idx3 restores proj-a verbatim, re-reconciling against superseded idx1 MUST return true with a brand-new version.
		idx3 := BuildWirePlaceIndex([]entry.KBProject{{ID: "proj-a", Name: "Alpha"}}, nil, nil, nil)
		if !idx3.Reconcile(idx1) {
			t.Fatal("expected idx3.Reconcile(already-invalidated idx1) == true")
		}
		v3 := idx3.EffectiveVersion()
		if v3 == "" || v3 == v1 || v3 == v2 {
			t.Fatalf("expected fresh ImpactVersion distinct from %s and %s, got %q", v1, v2, v3)
		}
	})
}

// TestWirePlaceTrackerCapAndFailClosedRotation verifies that wirePlaceTracker
// enforces a bounded total key cap across proj/sess/conv, normalizes project
// lookup keys, stops growing once full, and fails closed on the next Reconcile
// by rotating ImpactVersion and starting fresh on a clean tracker.
func TestWirePlaceTrackerCapAndFailClosedRotation(t *testing.T) {
	if wirePlaceTrackerMaxKeys != 16384 {
		t.Fatalf("unexpected wirePlaceTrackerMaxKeys = %d, want 16384", wirePlaceTrackerMaxKeys)
	}

	idx1 := BuildWirePlaceIndex(
		[]entry.KBProject{{ID: "proj-a", Name: "Alpha"}},
		nil,
		map[string]WireSessionPlace{"sess-0": {Found: true, LogicalID: "conv-0", Space: "work", Project: "proj-a"}},
		map[string]WireConversationPlace{"conv-0": {Space: "work", Project: "proj-a"}},
	)
	idx1.Reconcile(nil)
	v1 := idx1.EffectiveVersion()
	oldTracker := idx1.tracker
	oldTracker.maxKeys = 8

	// Case/whitespace variants of the same project key must normalize to 1 slot in t.proj.
	for _, raw := range []string{"proj-a", "PROJ-A", "  Proj-A  ", "proj-a\t"} {
		slug, ok := idx1.LookupKBProject(raw)
		if !ok || slug != "proj-a" {
			t.Fatalf("LookupKBProject(%q) = (%q, %t), want (proj-a, true)", raw, slug, ok)
		}
	}
	pk, sk, ck := observedKeyCounts(idx1)
	if pk != 1 || sk != 0 || ck != 0 {
		t.Fatalf("project key variants consumed %d proj slots (sess=%d conv=%d), want 1/0/0", pk, sk, ck)
	}

	// Exceed maxKeys across sess, conv, and proj.
	for i := 0; i < 10; i++ {
		_, _ = idx1.lookupSession(fmt.Sprintf("sess-%d", i))
		_, _ = idx1.lookupConversation(fmt.Sprintf("conv-%d", i))
		_, _ = idx1.LookupKBProject(fmt.Sprintf("unknown-proj-%d", i))
	}

	pk, sk, ck = observedKeyCounts(idx1)
	if total := pk + sk + ck; total != 8 {
		t.Fatalf("capped tracker retained %d keys (proj=%d sess=%d conv=%d), want exactly 8", total, pk, sk, ck)
	}
	oldTracker.mu.RLock()
	overflowed := oldTracker.overflowed
	oldTracker.mu.RUnlock()
	if !overflowed {
		t.Fatal("expected tracker.overflowed == true after exceeding cap")
	}

	// Lookups after overflow must still return accurate results without growing maps.
	if sp, ok := idx1.lookupSession("sess-0"); !ok || sp.Project != "proj-a" {
		t.Fatalf("lookupSession after overflow returned (%+v, %t), want proj-a", sp, ok)
	}
	pk2, sk2, ck2 := observedKeyCounts(idx1)
	if pk2+sk2+ck2 != 8 {
		t.Fatalf("tracker grew past cap after overflow: %d", pk2+sk2+ck2)
	}

	// Next Reconcile (even on a completely unrelated project addition) MUST fail closed,
	// rotate ImpactVersion, detach oldTracker, and leave idx2 with a fresh empty tracker.
	idx2 := BuildWirePlaceIndex(
		[]entry.KBProject{
			{ID: "proj-a", Name: "Alpha"},
			{ID: "proj-unrel", Name: "Unrel"},
		},
		nil,
		map[string]WireSessionPlace{"sess-0": {Found: true, LogicalID: "conv-0", Space: "work", Project: "proj-a"}},
		map[string]WireConversationPlace{"conv-0": {Space: "work", Project: "proj-a"}},
	)
	if !idx2.Reconcile(idx1) {
		t.Fatal("expected Reconcile on overflowed tracker to fail closed (return true)")
	}
	v2 := idx2.EffectiveVersion()
	if v2 == "" || v2 == v1 {
		t.Fatalf("expected rotated ImpactVersion != %s after overflow, got %q", v1, v2)
	}
	oldTracker.mu.RLock()
	oldOwner := oldTracker.owner
	oldTracker.mu.RUnlock()
	if oldOwner != nil {
		t.Fatal("expected overflowed oldTracker.owner to be cleared to nil on rotation")
	}
	if idx2.tracker == oldTracker {
		t.Fatal("expected idx2 to start with a fresh tracker after overflow rotation")
	}
	pk, sk, ck = observedKeyCounts(idx2)
	if pk != 0 || sk != 0 || ck != 0 {
		t.Fatalf("expected fresh empty tracker on idx2, got proj=%d sess=%d conv=%d", pk, sk, ck)
	}

	// Fresh tracker on idx2 resumes normal tracking and avoids invalidation on unrelated refresh.
	_, _ = idx2.LookupKBProject("proj-a")
	idx3 := BuildWirePlaceIndex(
		[]entry.KBProject{
			{ID: "proj-a", Name: "Alpha"},
			{ID: "proj-unrel", Name: "Unrel"},
			{ID: "proj-unrel-2", Name: "Unrel2"},
		},
		nil,
		map[string]WireSessionPlace{"sess-0": {Found: true, LogicalID: "conv-0", Space: "work", Project: "proj-a"}},
		map[string]WireConversationPlace{"conv-0": {Space: "work", Project: "proj-a"}},
	)
	if idx3.Reconcile(idx2) {
		t.Fatal("expected fresh tracker on idx2 to reconcile cleanly (return false) on unrelated addition")
	}
	if idx3.EffectiveVersion() != v2 {
		t.Fatalf("expected idx3 to inherit v2=%s, got %s", v2, idx3.EffectiveVersion())
	}
}

// TestLookupKBProjectNormalizedKeyMatchesRawAndReconciles locks down the
// invariant required by storing normalizeWirePlaceID(trimmed) in tracker.proj
// while Reconcile replays lookupKBProjectRaw on the stored normalized key:
// lookupKBProjectRaw(trimmed) and lookupKBProjectRaw(normalizeWirePlaceID(trimmed))
// must always agree across case variants, repeated spaces/tabs, project:/projects/
// prefixes, colon-prefixed directory paths, ambiguous/poisoned collisions, and
// display forms stripped by export.KBSlug / stripProjectDisplay.
func TestLookupKBProjectNormalizedKeyMatchesRawAndReconciles(t *testing.T) {
	baseProjects := []entry.KBProject{
		{
			ID:      "alpha-project",
			Name:    "Alpha  Project",
			Aliases: []string{"Alpha Alias", "My Core"},
			Dirs:    []string{"box-a:/Users/dev/Work Space/Alpha Repo/"},
		},
		{
			ID:      "cjk-display",
			Name:    "星辰计划（内部代号）：一句话简介",
			Aliases: []string{"星辰计划"},
			Dirs:    []string{"box-b:/srv/repos/StarProj"},
		},
		{
			ID:      "beta-svc",
			Name:    "Beta Service",
			Aliases: []string{"Shared Name", "Unique-Beta"},
			Dirs:    []string{"box-a:/opt/common/app"},
		},
		{
			ID:      "gamma-svc",
			Name:    "Gamma Service",
			Aliases: []string{"shared name"},
			Dirs:    []string{"box-b:/var/common/app"},
		},
		{
			ID:   "dup-display-1",
			Name: "重名项目（一）：甲",
		},
		{
			ID:   "dup-display-2",
			Name: "重名项目（二）：乙",
		},
		{
			ID:   "parens-only",
			Name: "（只有括号）",
		},
		{
			ID:   "lead-colon",
			Name: "：前导全角冒号",
		},
	}

	idx1 := BuildWirePlaceIndex(baseProjects, nil, nil, nil)
	idx1.Reconcile(nil)

	cases := []struct {
		name     string
		raw      string
		wantSlug string
		wantOK   bool
	}{
		// Case variants
		{name: "case_id_upper", raw: "ALPHA-PROJECT", wantSlug: "alpha-project", wantOK: true},
		{name: "case_id_mixed", raw: "Alpha-Project", wantSlug: "alpha-project", wantOK: true},
		{name: "case_alias_mixed", raw: "aLpHa AlIaS", wantSlug: "alpha-project", wantOK: true},
		{name: "case_alias_upper", raw: "MY CORE", wantSlug: "alpha-project", wantOK: true},

		// Consecutive spaces and tabs
		{name: "spaces_and_tabs_name", raw: "  Alpha   \t  Project  ", wantSlug: "alpha-project", wantOK: true},
		{name: "tabs_alias", raw: "\tAlpha\t\tAlias\t", wantSlug: "alpha-project", wantOK: true},
		{name: "mixed_ws_alias", raw: "  My   \t\t Core  ", wantSlug: "alpha-project", wantOK: true},

		// project:, projects/, scope:project: prefixes
		{name: "prefix_project_lower", raw: "project:alpha-project", wantSlug: "alpha-project", wantOK: true},
		{name: "prefix_project_upper_ws", raw: "PROJECT:  Alpha\tProject", wantSlug: "alpha-project", wantOK: true},
		{name: "prefix_projects_slash_upper", raw: "projects/ALPHA-PROJECT", wantSlug: "alpha-project", wantOK: true},
		{name: "prefix_projects_slash_tab", raw: "PROJECTS/\tAlpha   Alias", wantSlug: "alpha-project", wantOK: true},
		{name: "prefix_nested_scope_projects", raw: "SCOPE:PROJECT:  PROJECTS/  Alpha  Project", wantSlug: "alpha-project", wantOK: true},

		// Directory paths with colons (and trailing slashes / mixed case / repeated whitespace)
		{name: "colon_dir_exact", raw: "box-a:/Users/dev/Work Space/Alpha Repo/", wantSlug: "alpha-project", wantOK: true},
		{name: "colon_dir_upper_ws_slashes", raw: "BOX-A:/USERS/DEV/WORK   \t SPACE/ALPHA   REPO///", wantSlug: "alpha-project", wantOK: true},
		{name: "colon_dir_other_host", raw: "other-box:/Users/dev/Work Space/Alpha Repo", wantSlug: "alpha-project", wantOK: true},
		{name: "colon_dir_starproj_slash", raw: "box-b:/srv/repos/StarProj/", wantSlug: "cjk-display", wantOK: true},
		{name: "colon_dir_starproj_upper", raw: "BOX-B:/SRV/REPOS/STARPROJ//", wantSlug: "cjk-display", wantOK: true},
		{name: "colon_dir_unique_full_path_for_ambiguous_base", raw: "BOX-A:/OPT/COMMON/APP/", wantSlug: "beta-svc", wantOK: true},

		// Ambiguous / poisoned colliding keys
		{name: "ambiguous_alias_exact", raw: "Shared Name", wantSlug: "", wantOK: false},
		{name: "ambiguous_alias_upper_tabs", raw: "  SHARED  \t  NAME  ", wantSlug: "", wantOK: false},
		{name: "ambiguous_alias_project_prefix", raw: "project:Shared   Name", wantSlug: "", wantOK: false},
		{name: "ambiguous_alias_projects_prefix", raw: "projects/SHARED\tNAME", wantSlug: "", wantOK: false},
		{name: "ambiguous_dir_basename", raw: "  APP  ", wantSlug: "", wantOK: false},
		{name: "ambiguous_dir_basename_prefix", raw: "PROJECT:APP", wantSlug: "", wantOK: false},
		{name: "ambiguous_display_slug", raw: "  重名项目  （三）：丙  ", wantSlug: "", wantOK: false},

		// Display forms handled by KBSlug / stripProjectDisplay
		{name: "display_cjk_exact", raw: "星辰计划（内部代号）：一句话简介", wantSlug: "cjk-display", wantOK: true},
		{name: "display_cjk_multi_parens_ws", raw: "  星辰计划  （别名A） (Alias B) ： 另一句说明  ", wantSlug: "cjk-display", wantOK: true},
		{name: "display_cjk_project_prefix", raw: "PROJECT:  星辰计划\t(V2)（测试）：说明", wantSlug: "cjk-display", wantOK: true},
		{name: "display_ascii_mixed_parens_colon", raw: "Alpha  Project (Main)（主力）：核心项目", wantSlug: "alpha-project", wantOK: true},
		{name: "display_projects_prefix_parens", raw: "PROJECTS/  Alpha\t\tProject  (v1) (v2)：Summary", wantSlug: "alpha-project", wantOK: true},
		{name: "display_beta_project_prefix", raw: "project:Beta   Service（旧名）：描述", wantSlug: "beta-svc", wantOK: true},
		{name: "display_parens_only_fallback", raw: "  （只有括号）  ", wantSlug: "parens-only", wantOK: true},
		{name: "display_leading_fullwidth_colon", raw: "  ：前导全角冒号  ", wantSlug: "lead-colon", wantOK: true},

		// Misses
		{name: "miss_ws", raw: "Unknown   \t Project", wantSlug: "", wantOK: false},
		{name: "miss_prefix", raw: "project:NoSuch\tProj", wantSlug: "", wantOK: false},
		{name: "miss_colon_dir", raw: "box-z:/tmp/unknown  dir/", wantSlug: "", wantOK: false},
		{name: "miss_display_form", raw: "未知项目（别名）：说明", wantSlug: "", wantOK: false},
	}

	for _, tc := range cases {
		trimmed := strings.TrimSpace(tc.raw)
		nk := normalizeWirePlaceID(trimmed)
		if nk == "" {
			t.Fatalf("%s: normalizeWirePlaceID(%q) returned empty", tc.name, trimmed)
		}

		rawSlug, rawOK := idx1.lookupKBProjectRaw(trimmed)
		normSlug, normOK := idx1.lookupKBProjectRaw(nk)
		if rawSlug != normSlug || rawOK != normOK {
			t.Fatalf("%s: raw vs normalized mismatch for %q -> %q: raw=(%q, %t), norm=(%q, %t)",
				tc.name, trimmed, nk, rawSlug, rawOK, normSlug, normOK)
		}
		if rawSlug != tc.wantSlug || rawOK != tc.wantOK {
			t.Fatalf("%s: lookupKBProjectRaw(%q) = (%q, %t), want (%q, %t)",
				tc.name, trimmed, rawSlug, rawOK, tc.wantSlug, tc.wantOK)
		}

		gotSlug, gotOK := idx1.LookupKBProject(tc.raw)
		if gotSlug != rawSlug || gotOK != rawOK {
			t.Fatalf("%s: LookupKBProject(%q) = (%q, %t), want (%q, %t)",
				tc.name, tc.raw, gotSlug, gotOK, rawSlug, rawOK)
		}
		idx1.tracker.mu.RLock()
		recorded, recordedOK := idx1.tracker.proj[nk]
		idx1.tracker.mu.RUnlock()
		if !recordedOK || recorded.v != rawSlug || recorded.ok != rawOK {
			t.Fatalf("%s: tracker.proj[%q] = (%+v, %t), want ({%q %t}, true)",
				tc.name, nk, recorded, recordedOK, rawSlug, rawOK)
		}
	}

	// Reconcile against an unrelated project addition must reuse ImpactVersion across all recorded normalized keys.
	unrelProjects := append(append([]entry.KBProject(nil), baseProjects...), entry.KBProject{
		ID:   "unrelated-proj",
		Name: "Unrelated Project",
	})
	idxUnrel := BuildWirePlaceIndex(unrelProjects, nil, nil, nil)
	if idxUnrel.Reconcile(idx1) {
		t.Fatal("expected Reconcile with unrelated project addition to return false")
	}

	// Removing gamma-svc resolves the previously ambiguous "shared name" and "app" keys;
	// Reconcile must detect the change via the normalized tracker keys and invalidate.
	t.Run("disambiguating_poisoned_key_invalidates", func(t *testing.T) {
		idxBase := BuildWirePlaceIndex(baseProjects, nil, nil, nil)
		idxBase.Reconcile(nil)
		if slug, ok := idxBase.LookupKBProject("  SHARED  \t  NAME  "); ok || slug != "" {
			t.Fatalf("expected ambiguous miss on base, got (%q, %t)", slug, ok)
		}
		var withoutGamma []entry.KBProject
		for _, p := range baseProjects {
			if p.ID != "gamma-svc" {
				withoutGamma = append(withoutGamma, p)
			}
		}
		idxNext := BuildWirePlaceIndex(withoutGamma, nil, nil, nil)
		if !idxNext.Reconcile(idxBase) {
			t.Fatal("expected Reconcile to return true when ambiguous normalized key becomes unique")
		}
	})

	// Adding a project matching a previously-missed display-form key must invalidate.
	t.Run("resolving_missed_display_key_invalidates", func(t *testing.T) {
		idxBase := BuildWirePlaceIndex(baseProjects, nil, nil, nil)
		idxBase.Reconcile(nil)
		if slug, ok := idxBase.LookupKBProject("  未知项目  （别名）：说明  "); ok || slug != "" {
			t.Fatalf("expected display miss on base, got (%q, %t)", slug, ok)
		}
		withNew := append(append([]entry.KBProject(nil), baseProjects...), entry.KBProject{
			ID:   "unknown-now-known",
			Name: "未知项目",
		})
		idxNext := BuildWirePlaceIndex(withNew, nil, nil, nil)
		if !idxNext.Reconcile(idxBase) {
			t.Fatal("expected Reconcile to return true when missed display-form normalized key resolves")
		}
	})
}
