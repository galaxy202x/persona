package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestRecallPlanColdPromotionAndInvalidation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		retire      bool
		wantRescans int64
	}{
		{name: "still live promotion needs no rescan", retire: false, wantRescans: 0},
		{name: "invalidated ranked entry rescans once", retire: true, wantRescans: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _, ids := buildRecallRoundFixture(t, 4, 160)
			reS := openRecallFixtureStore(t, dir)
			defer reS.Unlock()
			a := reS.S.Entries[ids[0]]
			if a == nil {
				t.Fatal("pending action is not hot")
			}
			var scans atomic.Int64
			reS.S.ColdStreamHook = func() { scans.Add(1) }

			plan := buildStreamingRecallPlan(reS.S, []*entry.Entry{a}, recallTop)
			base := plan.accs[a.ID]
			if base == nil || base.total <= recallAll || len(base.globalTop) == 0 {
				t.Fatalf("cold accumulator = %+v, want more than %d candidates", base, recallAll)
			}
			target := base.globalTop[0].entryID()
			cold, _ := reS.S.LookupColdBatch(map[string]bool{target: true}, false)
			e := cold[target]
			if e == nil {
				t.Fatalf("cold target %s was not found", target)
			}
			reS.S.Entries[target] = e
			if tc.retire {
				e.Status = entry.Retired
			}
			clone := base.cloneForHot(reS.S)
			if clone.total != base.total-1 {
				t.Fatalf("adjusted total = %d, want %d", clone.total, base.total-1)
			}

			scans.Store(0) // exclude the initial plan scan from the refresh assertion
			got := plan.refreshFor([]*entry.Entry{a})
			if scans.Load() != tc.wantRescans {
				t.Fatalf("cold scans after refresh = %d, want %d", scans.Load(), tc.wantRescans)
			}
			plan.Close()

			rel, err := reS.AcquireCold()
			if err != nil {
				t.Fatal(err)
			}
			defer rel()
			want := recallEntryIDs(recall(reS.S, a, recallTop))
			if !slices.Equal(recallEntryIDs(got[a.ID]), want) {
				t.Fatalf("recall after promotion/invalidation differs:\nplan=%v\nfull=%v",
					recallEntryIDs(got[a.ID]), want)
			}
		})
	}
}

func TestRecallPlanUnrankedColdPromotionInvalidationMatchesFullRecall(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := "2026-12-20"
	st.Lock()

	const targetDay = "2026-12-19"
	const batch1Day = "2026-12-20"
	var unrankedID string
	for i := 0; i < 10; i++ {
		e := synthTieredAction(entry.World, "review",
			fmt.Sprintf("synthetic garden review checklist item %02d", i),
			"when inspecting the garden gate", "verify latch and log", "garden",
			fmt.Sprintf("chats/garden-review-%02d", i), "2026-08-01", entry.Dormant)
		e.Subject = "garden"
		e.Count = 8
		e.Flags = []string{flagStandalone}
		st.S.Entries[e.ID] = e
	}
	for i := 0; i < recallAll+1-10; i++ {
		cnt := 5
		txt := fmt.Sprintf("synthetic library archive sorting rule %02d", i)
		sit := "when organizing shelves"
		ch := "label shelf index"
		if i == recallAll-10 {
			cnt = 1
			txt = "zzzz obsolete cellar kettle descale notice"
			sit = "winter kettle maintenance"
			ch = "boil vinegar once"
		}
		e := synthTieredAction(entry.World, "other", txt, sit, ch, "library",
			fmt.Sprintf("chats/library-other-%02d", i), "2026-08-01", entry.Dormant)
		e.Subject = "garden"
		e.Count = cnt
		e.Flags = []string{flagStandalone}
		st.S.Entries[e.ID] = e
		if i == recallAll-10 {
			unrankedID = e.ID
		}
	}

	firstAct := synthTieredAction(entry.World, "other",
		"zzzz obsolete cellar kettle descale notice updated",
		"winter kettle maintenance", "boil vinegar once", "library",
		"chats/cellar-00", targetDay, entry.Candidate)
	firstAct.Subject = ""
	firstAct.Flags = []string{"durable"}
	st.S.Entries[firstAct.ID] = firstAct

	for i := 1; i < consolidateBatchItems; i++ {
		filler := synthTieredAction(entry.World, "planning",
			fmt.Sprintf("synthetic filler batch one action %02d", i),
			"during morning standup", "note milestone", "kitchen",
			fmt.Sprintf("chats/filler-%02d", i), targetDay, entry.Candidate)
		filler.Subject = "kitchen"
		filler.Flags = []string{"durable"}
		st.S.Entries[filler.ID] = filler
	}

	targetAct := synthTieredAction(entry.World, "review",
		"synthetic garden review checklist verification",
		"when inspecting the garden gate", "verify latch and log", "garden",
		"chats/garden-target", batch1Day, entry.Candidate)
	targetAct.Subject = "garden"
	targetAct.Flags = []string{"durable"}
	st.S.Entries[targetAct.ID] = targetAct

	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(day); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	reS := openRecallFixtureStore(t, dir)
	reS.Unlock()
	var scans atomic.Int64
	reS.S.ColdStreamHook = func() { scans.Add(1) }

	// Sanity check: unrankedID is cold and outside targetAct's globalTop and byType.
	reS.Lock()
	if reS.S.Entries[unrankedID] != nil {
		reS.Unlock()
		t.Fatalf("expected %s to be tiered cold", unrankedID)
	}
	checkPlan := buildStreamingRecallPlan(reS.S, []*entry.Entry{reS.S.Entries[firstAct.ID], reS.S.Entries[targetAct.ID]}, recallTop)
	targetAcc := checkPlan.accs[targetAct.ID]
	if targetAcc.total != recallAll+1 {
		reS.Unlock()
		t.Fatalf("targetAcc.total = %d, want %d", targetAcc.total, recallAll+1)
	}
	for _, sc := range targetAcc.globalTop {
		if sc.entryID() == unrankedID {
			reS.Unlock()
			t.Fatalf("unranked target %s unexpectedly landed in targetAct globalTop", unrankedID)
		}
	}
	for _, xs := range targetAcc.byType {
		for _, sc := range xs {
			if sc.entryID() == unrankedID {
				reS.Unlock()
				t.Fatalf("unranked target %s unexpectedly landed in targetAct byType", unrankedID)
			}
		}
	}
	checkPlan.Close()
	reS.Unlock()

	// Run real multi-batch consolidation via consolidateStreamingExec.
	scans.Store(0)
	c := &Curator{
		St:      reS,
		Cfg:     Defaults(),
		Loc:     time.UTC,
		Workers: 1,
		Now:     func() time.Time { return time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC) },
		Logf:    func(string, ...any) {},
		Live:    &Live{},
	}
	run := &store.Run{ID: "repro-unranked", Kind: "daily", Period: day, Counts: map[string]int{}}

	var targetPromptTexts []string
	var fullRecallTexts []string
	batchCalls := 0
	m := stubModelFunc(func(_ context.Context, req model.Request) (model.Response, error) {
		batchCalls++
		var in consInput
		if err := json.Unmarshal([]byte(req.User), &in); err != nil {
			t.Fatalf("unmarshal consInput: %v", err)
		}
		entryByShort := map[string]consEntry{}
		for _, e := range in.Entries {
			entryByShort[e.ID] = e
		}
		var decisions []consDecision
		for _, it := range in.Items {
			if it.Text == firstAct.Text {
				targetShort := ""
				for _, cid := range it.Candidates {
					if entryByShort[cid].Text == "zzzz obsolete cellar kettle descale notice" {
						targetShort = cid
						break
					}
				}
				if targetShort == "" {
					t.Fatalf("batch %d: firstAct was not shown unranked cold target", batchCalls)
				}
				decisions = append(decisions, consDecision{
					Item:   it.ID,
					Action: "replaces",
					Entry:  targetShort,
					Reason: "supersede obsolete kettle notice",
				})
			} else if it.Text == targetAct.Text {
				for _, cid := range it.Candidates {
					targetPromptTexts = append(targetPromptTexts, entryByShort[cid].Text)
				}
			}
		}
		raw, _ := json.Marshal(consOutput{Decisions: decisions})
		return model.Response{Text: string(raw)}, nil
	})

	if err := c.consolidateStreamingExec(context.Background(), m, day, run, nil, true, true); err != nil {
		t.Fatalf("consolidateStreamingExec: %v", err)
	}
	if batchCalls != 2 {
		t.Fatalf("batchCalls = %d, want 2", batchCalls)
	}

	reS.Lock()
	rel, err := reS.AcquireCold()
	if err != nil {
		reS.Unlock()
		t.Fatal(err)
	}
	fullPool := candidatePool(reS.S, reS.S.Entries[targetAct.ID])
	fullRecalled := recall(reS.S, reS.S.Entries[targetAct.ID], recallTop)
	for _, e := range fullRecalled {
		fullRecallTexts = append(fullRecallTexts, e.Shown())
	}
	rel()
	reS.Unlock()

	if len(fullPool) != recallAll {
		t.Fatalf("real full candidate pool after batch 1 invalidation = %d, want %d (recallAll)", len(fullPool), recallAll)
	}
	if !slices.Equal(targetPromptTexts, fullRecallTexts) {
		t.Fatalf("batch 2 prompt candidates diverged from full recall (got %d, want %d):\ngot =%v\nwant=%v",
			len(targetPromptTexts), len(fullRecallTexts), targetPromptTexts, fullRecallTexts)
	}
}

func TestRecallPlanUnrankedColdPromotionScanCountAndBounds(t *testing.T) {
	t.Run("boundary crossing rescans once and matches full recall", func(t *testing.T) {
		t.Setenv("ENKEEP_COLD_TIER", "on")
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		day := "2026-12-20"
		st.Lock()
		var unrankedID string
		for i := 0; i < 10; i++ {
			cls := synthTieredClass(entry.Workflow, "review",
				fmt.Sprintf("synthetic garden review checklist %02d", i),
				"check the garden gate", "record the result", "garden",
				entry.Dormant, "2026-08-01", 8)
			st.S.Entries[cls.ID] = cls
		}
		for i := 0; i < recallAll+1-10; i++ {
			cnt := 5
			txt := fmt.Sprintf("synthetic library sorting rule %02d", i)
			if i == recallAll-10 {
				cnt = 1
				txt = "zzzz obsolete cellar kettle rule"
			}
			cls := synthTieredClass(entry.Workflow, "other", txt,
				"organize shelves", "label index", "library",
				entry.Dormant, "2026-08-01", cnt)
			st.S.Entries[cls.ID] = cls
			if i == recallAll-10 {
				unrankedID = cls.ID
			}
		}
		a := synthTieredAction(entry.Workflow, "review",
			"synthetic garden review checklist verify",
			"check the garden gate", "record the result", "garden",
			"chats/garden-boundary", day, entry.Candidate)
		a.Flags = []string{"durable"}
		st.S.Entries[a.ID] = a
		if err := st.Save(); err != nil {
			t.Fatal(err)
		}
		if err := st.Retier(day); err != nil {
			t.Fatal(err)
		}
		st.Unlock()
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}

		reS := openRecallFixtureStore(t, dir)
		defer reS.Unlock()
		var scans atomic.Int64
		reS.S.ColdStreamHook = func() { scans.Add(1) }

		act := reS.S.Entries[a.ID]
		plan := buildStreamingRecallPlan(reS.S, []*entry.Entry{act}, recallTop)
		defer plan.Close()
		if scans.Load() != 1 {
			t.Fatalf("initial cold scans = %d, want 1", scans.Load())
		}
		if len(plan.planHot) != len(reS.S.Entries) {
			t.Fatalf("planHot size = %d, want %d (bounded by hot tier)", len(plan.planHot), len(reS.S.Entries))
		}
		// Fault in and retire the unranked cold entry (outside globalTop and byType).
		cold, _ := reS.S.LookupColdBatch(map[string]bool{unrankedID: true}, false)
		e := cold[unrankedID]
		if e == nil {
			t.Fatalf("cold entry %s missing", unrankedID)
		}
		e.Status = entry.Retired
		reS.S.Entries[unrankedID] = e

		scans.Store(0)
		got := plan.refreshFor([]*entry.Entry{act})
		if scans.Load() != 1 {
			t.Fatalf("boundary-crossing unranked invalidation cold scans = %d, want 1", scans.Load())
		}
		// Subsequent batch without new invalidations incurs 0 cold scans.
		scans.Store(0)
		gotAgain := plan.refreshFor([]*entry.Entry{act})
		if scans.Load() != 0 {
			t.Fatalf("steady-state subsequent refresh cold scans = %d, want 0", scans.Load())
		}
		if !slices.Equal(recallEntryIDs(got[act.ID]), recallEntryIDs(gotAgain[act.ID])) {
			t.Fatalf("subsequent refresh differed from rescan result")
		}

		rel, err := reS.AcquireCold()
		if err != nil {
			t.Fatal(err)
		}
		defer rel()
		want := recallEntryIDs(recall(reS.S, act, recallTop))
		if len(want) != recallAll {
			t.Fatalf("full recall count = %d, want %d", len(want), recallAll)
		}
		if !slices.Equal(recallEntryIDs(got[act.ID]), want) {
			t.Fatalf("plan recall after unranked invalidation differs from full recall:\nplan=%v\nfull=%v",
				recallEntryIDs(got[act.ID]), want)
		}
	})

	t.Run("large corpus well above recallAll skips rescan on unranked promotion", func(t *testing.T) {
		// 240 cold entries across 4 types = 60 per type (> sameLimit=40 and > globalTop=60),
		// guaranteeing cold entries that fall outside both globalTop and every byType list.
		dir, _, ids := buildRecallRoundFixture(t, 4, 240)
		reS := openRecallFixtureStore(t, dir)
		defer reS.Unlock()
		a := reS.S.Entries[ids[0]]
		var scans atomic.Int64
		reS.S.ColdStreamHook = func() { scans.Add(1) }

		plan := buildStreamingRecallPlan(reS.S, []*entry.Entry{a}, recallTop)
		defer plan.Close()
		base := plan.accs[a.ID]
		ranked := map[string]bool{}
		for _, sc := range base.globalTop {
			ranked[sc.entryID()] = true
		}
		for _, xs := range base.byType {
			for _, sc := range xs {
				ranked[sc.entryID()] = true
			}
		}
		var unranked *entry.Entry
		_ = reS.S.StreamColdEntries(false, func(e *entry.Entry) error {
			if unranked == nil && isCandidateFor(e, a) && !ranked[e.ID] {
				unranked = e
			}
			return nil
		})
		if unranked == nil {
			t.Fatal("failed to locate an unranked cold candidate in 240-entry fixture")
		}
		// Promote and invalidate an unranked cold entry when total (~264) >> recallAll (60).
		unranked.Status = entry.Retired
		reS.S.Entries[unranked.ID] = unranked

		scans.Store(0)
		got := plan.refreshFor([]*entry.Entry{a})
		if scans.Load() != 0 {
			t.Fatalf("unranked invalidation far above recallAll caused %d rescans, want 0", scans.Load())
		}

		rel, err := reS.AcquireCold()
		if err != nil {
			t.Fatal(err)
		}
		defer rel()
		want := recallEntryIDs(recall(reS.S, a, recallTop))
		if !slices.Equal(recallEntryIDs(got[a.ID]), want) {
			t.Fatalf("recall mismatch on large corpus unranked invalidation:\nplan=%v\nfull=%v",
				recallEntryIDs(got[a.ID]), want)
		}
	})
}
