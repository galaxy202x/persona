package kbhistory

import (
	"context"
	"errors"
	"fmt"
	"maps"
	mrand "math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// TestAnchorPeriodSplittingProperty is a bounded seeded property test verifying the
// anchor-search period partitioning, descending prefix retirement, dense month splitting,
// split floor termination, deduplicated anchor merging, and hit recount invariants
// against an independent interval-union and unique-anchor oracle.
func TestAnchorPeriodSplittingProperty(t *testing.T) {
	type covCounts struct {
		seeds                 int
		monthlySplits         int
		bisectSplits          int
		floorRejections       int
		descendingRetirements int
		nonDescFallbacks      int
		denseMonthSplits      int
		duplicateMerges       int
		anchorUpgrades        int
		recounts              int
	}
	var cov covCounts

	baseYear := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const numSeeds = 64

	for seed := uint64(1); seed <= numSeeds; seed++ {
		cov.seeds++
		rng := mrand.New(mrand.NewPCG(seed, seed*0x517cc1b727220a95+7))

		// Pick a contiguous whole-second range [since, until] spanning 12h .. 364d within 2026.
		startDay := rng.IntN(200)
		var spanSec int64
		switch seed % 4 {
		case 0:
			spanSec = int64((12 + rng.IntN(12)) * 3600) // <= 24h (hits split floor)
		case 1:
			spanSec = int64((2 + rng.IntN(40)) * 86400) // 2d..41d (hits bisection)
		case 2:
			spanSec = int64((46 + rng.IntN(120)) * 86400) // >45d (hits monthly split)
		default:
			spanSec = int64((1 + rng.IntN(150)) * 86400)
		}
		since := baseYear.Add(time.Duration(startDay) * 24 * time.Hour)
		until := since.Add(time.Duration(spanSec) * time.Second)
		if endOfYear := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC); until.After(endOfYear) {
			until = endOfYear
		}

		// Independent oracle tracking unique anchors by (chat, pos).
		type oracleAnchor struct {
			at      time.Time
			mine    bool
			mention bool
		}
		oracle := map[historyAnchorKey]oracleAnchor{}

		cache := &historyAnchorsCache{
			Source: testSource,
			Years: []historyAnchorYear{{
				Year:    2026,
				Since:   since,
				Until:   until,
				Periods: []historyAnchorPeriod{{Since: since, Until: until}},
			}},
		}
		y := &cache.Years[0]

		assertPartition := func(phase string) {
			t.Helper()
			if len(y.Periods) == 0 {
				t.Fatalf("seed=%d %s: empty periods", seed, phase)
			}
			if !y.Periods[0].Until.Equal(until) {
				t.Fatalf("seed=%d %s: newest period Until=%v != year Until=%v", seed, phase, y.Periods[0].Until, until)
			}
			if !y.Periods[len(y.Periods)-1].Since.Equal(since) {
				t.Fatalf("seed=%d %s: oldest period Since=%v != year Since=%v", seed, phase, y.Periods[len(y.Periods)-1].Since, since)
			}
			for i, p := range y.Periods {
				if p.Until.Before(p.Since) {
					t.Fatalf("seed=%d %s: inverted period[%d] [%v, %v]", seed, phase, i, p.Since, p.Until)
				}
				if i+1 < len(y.Periods) {
					wantPrevUntil := p.Since.Add(-time.Second)
					if !y.Periods[i+1].Until.Equal(wantPrevUntil) {
						t.Fatalf("seed=%d %s: gap/overlap between period[%d].Since=%v and period[%d].Until=%v (want %v)",
							seed, phase, i, p.Since, i+1, y.Periods[i+1].Until, wantPrevUntil)
					}
				}
			}
		}

		assertPartition("initial")

		// Seed anchors (including duplicates and Mention->Mine upgrades).
		numAnchors := 8 + rng.IntN(20)
		for k := 0; k < numAnchors; k++ {
			chat := fmt.Sprintf("c%d", rng.IntN(4))
			pos := strconv.Itoa(rng.IntN(8))
			offset := int64(0)
			if total := until.Unix() - since.Unix(); total > 0 {
				offset = rng.Int64N(total + 1)
			}
			at := time.Unix(since.Unix()+offset, 0).UTC()
			mine := rng.IntN(2) == 1
			mention := !mine || rng.IntN(3) == 0
			a := history.HistoryAnchor{Chat: chat, Position: pos, At: at, Mine: mine, Mention: mention}

			added, upgraded := cache.addAnchor(a)
			key := historyAnchorKey{chat: chat, position: pos}
			prev, exists := oracle[key]
			if !exists {
				if !added || upgraded {
					t.Fatalf("seed=%d: first add of %v returned added=%v upgraded=%v", seed, key, added, upgraded)
				}
				oracle[key] = oracleAnchor{at: at, mine: mine, mention: mention}
			} else {
				wantUpgrade := (!prev.mine && mine) || (!prev.mention && mention)
				if added || upgraded != wantUpgrade {
					t.Fatalf("seed=%d: merge of %v returned added=%v upgraded=%v, want added=false upgraded=%v",
						seed, key, added, upgraded, wantUpgrade)
				}
				if wantUpgrade {
					cov.anchorUpgrades++
				} else {
					cov.duplicateMerges++
				}
				prev.mine = prev.mine || mine
				prev.mention = prev.mention || mention
				oracle[key] = prev
			}
		}

		// Perform a sequence of splits, descending retirements, and dense month splits.
		for step := 0; step < 6; step++ {
			idx := rng.IntN(len(y.Periods))
			p := y.Periods[idx]
			if !canSplitHistoryAnchorWindow(p) {
				cov.floorRejections++
				if p.Until.Sub(p.Since) > minAnchorSplitWindow {
					t.Fatalf("seed=%d: canSplit false for span %v > 24h", seed, p.Until.Sub(p.Since))
				}
				continue
			}

			beforeSpan := p.Until.Sub(p.Since)
			useDescending := rng.IntN(2) == 1
			if useDescending && beforeSpan > 4*time.Second {
				// Pick a MinSeenAt strictly inside (p.Since, p.Until - 2s) so retirement is triggered.
				margin := p.Until.Unix() - p.Since.Unix() - 3
				if margin > 0 {
					minSeen := time.Unix(p.Since.Unix()+1+rng.Int64N(margin), 0).UTC()
					p.Descending = true
					p.MinSeenAt = minSeen
				}
			} else {
				p.Descending = false
				p.MinSeenAt = time.Time{}
			}

			var children []historyAnchorPeriod
			if p.Descending && !p.MinSeenAt.IsZero() {
				children = remainingAnchorWindows(p, time.UTC)
				if len(children) >= 2 && children[0].Done {
					cov.descendingRetirements++
					// Every retired second must be strictly above MinSeenAt + 1s (preserving tie buffer).
					safeCutoff := p.MinSeenAt.Truncate(time.Second).Add(time.Second)
					if !children[0].Since.After(safeCutoff) {
						t.Fatalf("seed=%d: retired prefix Since=%v <= safeCutoff=%v (MinSeenAt=%v)",
							seed, children[0].Since, safeCutoff, p.MinSeenAt)
					}
					for _, tail := range children[1:] {
						if tail.Done {
							t.Fatalf("seed=%d: unread tail child marked Done: %+v", seed, tail)
						}
					}
				} else {
					cov.nonDescFallbacks++
				}
			} else {
				if beforeSpan > anchorMonthlySplitSpan {
					cov.monthlySplits++
				} else {
					cov.bisectSplits++
				}
				children = remainingAnchorWindows(p, time.UTC)
				for _, ch := range children {
					if ch.Done {
						t.Fatalf("seed=%d: non-descending split retired child %+v", seed, ch)
					}
				}
				cov.nonDescFallbacks++
			}

			if len(children) == 0 {
				t.Fatalf("seed=%d: splittable window [%v, %v] produced 0 children", seed, p.Since, p.Until)
			}
			for _, ch := range children {
				if ch.Until.Sub(ch.Since) >= beforeSpan {
					t.Fatalf("seed=%d: child span %v did not strictly shrink parent %v", seed, ch.Until.Sub(ch.Since), beforeSpan)
				}
			}
			y.Periods = slices.Replace(y.Periods, idx, idx+1, children...)
			assertPartition(fmt.Sprintf("split-%d", step))

			if rng.IntN(3) == 0 {
				if splitDenseAnchorMonths(y, anchorDenseSplitSpan) {
					cov.denseMonthSplits++
					assertPartition(fmt.Sprintf("dense-%d", step))
				}
			}

			if err := cache.recountYearHits(y, true); err != nil {
				t.Fatalf("seed=%d recountYearHits: %v", seed, err)
			}
			cov.recounts++

			// Independent hit-conservation oracle check.
			if y.Hits != len(oracle) {
				t.Fatalf("seed=%d step=%d: y.Hits=%d != oracle unique anchors %d", seed, step, y.Hits, len(oracle))
			}
			if y.Cursor != "" {
				t.Fatalf("seed=%d step=%d: y.Cursor=%q should be cleared when periods exist", seed, step, y.Cursor)
			}
			sumHits := 0
			wantDone := true
			wantPartial := false
			for _, pp := range y.Periods {
				sumHits += pp.Hits
				if !pp.Done {
					wantDone = false
				}
				if pp.Partial {
					wantPartial = true
				}
			}
			if sumHits != len(oracle) || y.Done != wantDone || y.Partial != wantPartial {
				t.Fatalf("seed=%d step=%d: aggregate mismatch sum=%d oracle=%d done=%v/%v partial=%v/%v",
					seed, step, sumHits, len(oracle), y.Done, wantDone, y.Partial, wantPartial)
			}
		}
	}

	checks := []struct {
		name  string
		count int
		min   int
	}{
		{"seeds", cov.seeds, numSeeds},
		{"monthlySplits", cov.monthlySplits, 5},
		{"bisectSplits", cov.bisectSplits, 10},
		{"floorRejections", cov.floorRejections, 10},
		{"descendingRetirements", cov.descendingRetirements, 10},
		{"nonDescFallbacks", cov.nonDescFallbacks, 10},
		{"denseMonthSplits", cov.denseMonthSplits, 5},
		{"duplicateMerges", cov.duplicateMerges, 10},
		{"anchorUpgrades", cov.anchorUpgrades, 5},
		{"recounts", cov.recounts, 30},
	}
	for _, c := range checks {
		if c.count < c.min {
			t.Fatalf("anchor period property anti-vacuity failure: %s hit %d times, want >= %d (full=%+v)",
				c.name, c.count, c.min, cov)
		}
	}
}

// TestAnchorWindowAndCheckpointStateMachineProperty is a bounded seeded model-based
// property test for the positional anchor-window and checkpoint state machine
// (historyWindows, historyCover, historyGap, nextWindowGap, syncPositions,
// stepPositionalMode, loadCheckpoint). It compares real production execution against
// an independent position-set oracle across incremental anchor discovery, searching vs
// completed phases, bot/@all mention exclusions, mention->mine upgrades, certified
// deleted-span proofs, and checkpoint reloads (owner mismatch, widening, narrowing,
// interrupted pauses), with strict anti-vacuity gates on every transition class.
func TestAnchorWindowAndCheckpointStateMachineProperty(t *testing.T) {
	type covCounts struct {
		seeds                      int
		syncIdempotent             int
		searchingYieldNoDone       int
		mentionToMineUpgrades      int
		excludedMentionsDropped    int
		droppedNotReinserted       int
		aroundProofCovered         int
		deletedMentionProofDone    int
		wave2DeletedMentionCheck   int
		ownerMismatchRejected      int
		widenedPlanReset           int
		narrowedPlanPreserved      int
		interruptedPauseDetected   int
		nonInterruptedPauseCleared int
		convergedDone              int
	}
	var cov covCounts

	const numSeeds = 36
	for seed := uint64(1); seed <= numSeeds; seed++ {
		cov.seeds++
		rng := mrand.New(mrand.NewPCG(seed, seed*0x9e3779b97f4a7c15+31))

		convLen := 28 + rng.IntN(32)
		mineSpan := rng.IntN(4)    // 0..3
		mentionSpan := rng.IntN(4) // 0..3
		ignoreBots := rng.IntN(2) == 1
		if seed%3 == 0 {
			ignoreBots = true
		}
		if seed%4 == 0 && mentionSpan == 0 {
			mentionSpan = 2
		}

		start := recentStart(convLen, time.Minute)
		msgs := historyConv("g", convLen, start, time.Minute)

		// Randomly choose message classes: mine, valid mention, bot-excluded mention, @all-excluded mention,
		// and optionally one deleted position served via connector-certified around proof.
		mineSet := map[int]bool{}
		validMentionSet := map[int]bool{}
		excludedMentionSet := map[int]bool{}
		deletedPos := -1
		deletedIsMention := false
		deletedInWave2 := false

		numMine := 1 + rng.IntN(3)
		for k := 0; k < numMine; k++ {
			pos := rng.IntN(convLen)
			msgs[pos].Mine = true
			mineSet[pos] = true
		}

		numMention := 1 + rng.IntN(3)
		for k := 0; k < numMention; k++ {
			pos := rng.IntN(convLen)
			if mineSet[pos] {
				continue
			}
			switch rng.IntN(3) {
			case 0:
				msgs[pos].Mentioned = true
				validMentionSet[pos] = true
			case 1:
				msgs[pos].Mentioned = true
				if ignoreBots {
					msgs[pos].SenderType = "bot"
					excludedMentionSet[pos] = true
				} else {
					validMentionSet[pos] = true
				}
			case 2:
				// IncludeAll is false in configureAnchorSpans, so MentionedAll-only is excluded.
				msgs[pos].MentionedAll = true
				excludedMentionSet[pos] = true
			}
		}

		// Pick one deleted anchor: Wave-1 (alternating mine and mention-with-span) on seed%3 == 1,
		// and Wave-2 deleted mention inside an existing Wave-1 mine window on seed%9 == 2 to
		// deterministically exercise both provedAround and Wave-2 checkQuery paths.
		sortedMine := slices.Sorted(maps.Keys(mineSet))
		sortedValidMention := slices.Sorted(maps.Keys(validMentionSet))
		sortedExcludedMention := slices.Sorted(maps.Keys(excludedMentionSet))
		switch {
		case seed%9 == 2:
			deletedIsMention = true
			deletedInWave2 = true
			if mineSpan == 0 {
				mineSpan = 2
			}
			if mentionSpan <= mineSpan {
				mentionSpan = mineSpan + 2
			}
			for _, mp := range sortedMine {
				cand := mp + 1
				if cand >= convLen-1 {
					cand = mp - 1
				}
				if cand >= 1 && cand < convLen-1 && !mineSet[cand] && !validMentionSet[cand] && !excludedMentionSet[cand] {
					deletedPos = cand
					break
				}
			}
		case seed%3 == 1:
			// Prefer a position isolated from other anchors' +/-6 around pages so provedAround runs directly.
			isIsolated := func(p int) bool {
				const margin = 8
				for _, other := range sortedMine {
					if max(p-other, other-p) <= margin {
						return false
					}
				}
				for _, other := range sortedValidMention {
					if max(p-other, other-p) <= margin {
						return false
					}
				}
				for _, other := range sortedExcludedMention {
					if max(p-other, other-p) <= margin {
						return false
					}
				}
				return true
			}
			for _, requireIsolated := range []bool{true, false} {
				for p := 3; p < convLen-3; p++ {
					if mineSet[p] || validMentionSet[p] || excludedMentionSet[p] {
						continue
					}
					if requireIsolated && !isIsolated(p) {
						continue
					}
					deletedPos = p
					if seed%2 == 0 {
						deletedIsMention = true
						if mentionSpan == 0 {
							mentionSpan = 2
						}
					}
					break
				}
				if deletedPos >= 0 {
					break
				}
			}
		}

		// Build search hits split across two waves (wave1 while !cache.Done, wave2 before cache.Done).
		var wave1, wave2 []history.HistoryAnchor
		addWave := func(a history.HistoryAnchor, first bool) {
			if first {
				wave1 = append(wave1, a)
			} else {
				wave2 = append(wave2, a)
			}
		}
		for _, pos := range sortedMine {
			m := msgs[pos]
			// On some seeds, initially discover a mine message only as a mention hit, then upgrade it via page/wave2.
			if deletedInWave2 {
				addWave(history.HistoryAnchor{Chat: "g", Position: m.Position, At: m.At, Mine: true}, true)
			} else if rng.IntN(3) == 0 {
				addWave(history.HistoryAnchor{Chat: "g", Position: m.Position, At: m.At, Mention: true}, true)
				addWave(history.HistoryAnchor{Chat: "g", Position: m.Position, At: m.At, Mine: true}, false)
			} else {
				addWave(history.HistoryAnchor{Chat: "g", Position: m.Position, At: m.At, Mine: true}, rng.IntN(2) == 0)
			}
		}
		for _, pos := range sortedValidMention {
			m := msgs[pos]
			addWave(history.HistoryAnchor{Chat: "g", Position: m.Position, At: m.At, Mention: true}, rng.IntN(2) == 0)
		}
		for _, pos := range sortedExcludedMention {
			m := msgs[pos]
			addWave(history.HistoryAnchor{Chat: "g", Position: m.Position, At: m.At, Mention: true}, true)
		}
		if deletedPos >= 0 {
			addWave(history.HistoryAnchor{
				Chat: "g", Position: strconv.Itoa(deletedPos), At: msgs[deletedPos].At,
				Mine: !deletedIsMention, Mention: deletedIsMention,
			}, !deletedInWave2)
		}
		if len(wave1) == 0 && len(wave2) > 0 {
			wave1 = append(wave1, wave2[0])
			wave2 = wave2[1:]
		}

		src := &fakeHistory{
			info:    history.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
			chats:   []history.HistoryChat{{ID: "g", Kind: "group"}},
			convs:   map[string][]history.SourceMessage{"g": msgs},
			pageCap: 3, // small pages force multi-step positional coverage + directional fills
		}
		proofServed := false
		wave2CheckServed := false
		if deletedPos >= 0 {
			delStr := strconv.Itoa(deletedPos)
			delLo := int64(deletedPos)
			delHi := int64(deletedPos)
			src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Around == delStr {
					proofServed = true
					if deletedInWave2 && q.Limit == 1 {
						wave2CheckServed = true
					}
					return history.HistoryPage{
						Deferred:       true,
						DeferredReason: "history_around_incomplete",
						ProvenLo:       &delLo,
						ProvenHi:       &delHi,
					}, nil, true
				}
				return history.HistoryPage{}, nil, false
			}
			src.post = func(_ history.HistoryQuery, p history.HistoryPage) history.HistoryPage {
				p.Messages = slices.DeleteFunc(p.Messages, func(m history.SourceMessage) bool {
					return m.Position == delStr
				})
				return p
			}
		}

		ht := newHistoryTest(t, src)
		configureAnchorSpans(t, ht, ignoreBots, mineSpan, mentionSpan)
		ht.plan(true, nil)
		initResumeBackoffDriver(t, ht)
		ht.d.info = src.info
		ht.d.verifiedChats = map[string]bool{}
		ht.d.yields = map[string]float64{}
		ht.d.droppedMentions = map[string]map[int64]bool{}
		ht.d.unreadableDuringSearch = map[string]bool{}
		ht.d.remotePacer.pace.QuietPerDay = historyRange(0, 0)
		ht.d.localPacer.pace.QuietPerDay = historyRange(0, 0)

		chat := planChat{ID: "g", Kind: "group", FiledAs: testSource}
		need := Need(ht.e.Selection(), testSource, chat)
		w := historyWork{chat: chat, id: archiveID(testSource, "g"), need: need}

		now := ht.clock.Now()
		cut := ht.e.CutoffFor(need.Days)
		cache := &historyAnchorsCache{
			Source: testSource,
			Since:  cut,
			Done:   false,
			Years: []historyAnchorYear{{
				Year:    now.Year(),
				Since:   cut,
				Until:   now,
				Hits:    len(wave1) + len(wave2),
				Done:    true,
				Periods: []historyAnchorPeriod{{Since: cut, Until: now, Done: true, Hits: len(wave1) + len(wave2)}},
			}},
		}
		for _, a := range wave1 {
			cache.addAnchor(a)
		}

		st, err := ht.d.loadState(ht.e, w)
		if err != nil {
			t.Fatalf("seed=%d loadState: %v", seed, err)
		}

		// Verify independent interval invariants on ps.Have / historyWindows / historyGap.
		assertWindowInvariants := func(ps *history.PositionState, phase string) {
			t.Helper()
			if ps == nil {
				return
			}
			// Have must be strictly sorted, disjoint, and non-adjacent.
			for i, r := range ps.Have {
				if r[0] > r[1] || r[0] < 0 {
					t.Fatalf("seed=%d %s: invalid Have range[%d]=%v", seed, phase, i, r)
				}
				if i > 0 && ps.Have[i-1][1]+1 >= r[0] {
					t.Fatalf("seed=%d %s: overlapping/adjacent Have ranges %v and %v", seed, phase, ps.Have[i-1], r)
				}
			}
			// Independent oracle for historyWindows: brute-force union of [max(0, pos-span), pos+span].
			wins := historyWindows(ps.Anchors, mineSpan, effectiveMentionSpan(w))
			oracleIn := map[int64]bool{}
			for _, a := range ps.Anchors {
				sp := int64(effectiveMentionSpan(w))
				if a.Mine {
					sp = int64(mineSpan)
				}
				lo := max(int64(0), a.Pos-sp)
				hi := a.Pos + sp
				for p := lo; p <= hi; p++ {
					oracleIn[p] = true
				}
			}
			gotIn := map[int64]bool{}
			for i, win := range wins {
				if win.lo > win.hi || win.lo < 0 {
					t.Fatalf("seed=%d %s: invalid window[%d]=%+v", seed, phase, i, win)
				}
				if i > 0 && wins[i-1].hi+1 >= win.lo {
					t.Fatalf("seed=%d %s: unmerged windows %+v and %+v", seed, phase, wins[i-1], win)
				}
				for p := win.lo; p <= win.hi; p++ {
					gotIn[p] = true
				}
				// Verify historyGap matches brute-force newest uncovered contiguous run in win.
				ga, gb, found := historyGap(ps.Have, win)
				oracleFound := false
				var oLo, oHi int64
				for p := win.hi; p >= win.lo; p-- {
					if !historyCovered(ps.Have, p) {
						oHi = p
						oLo = p
						for oLo > win.lo && !historyCovered(ps.Have, oLo-1) {
							oLo--
						}
						oracleFound = true
						break
					}
				}
				if found != oracleFound || (found && (ga != oLo || gb != oHi)) {
					t.Fatalf("seed=%d %s: historyGap(%+v)=(%d,%d,%v) != oracle (%d,%d,%v)",
						seed, phase, win, ga, gb, found, oLo, oHi, oracleFound)
				}
			}
			if len(gotIn) != len(oracleIn) {
				t.Fatalf("seed=%d %s: historyWindows coverage size=%d != oracle=%d", seed, phase, len(gotIn), len(oracleIn))
			}
			for p := range oracleIn {
				if !gotIn[p] {
					t.Fatalf("seed=%d %s: position %d missing from historyWindows", seed, phase, p)
				}
			}
		}

		// Phase 1: syncPositions + searching steps while !cache.Done.
		changed, nonNum, err := cache.syncPositions(ht.e, w, &st, ht.d.droppedMentionsFor("g"))
		if err != nil || nonNum {
			t.Fatalf("seed=%d wave1 syncPositions: changed=%v nonNum=%v err=%v", seed, changed, nonNum, err)
		}
		// Idempotence check: second syncPositions with unchanged cache must report changed=false.
		if ch2, _, err := cache.syncPositions(ht.e, w, &st, ht.d.droppedMentionsFor("g")); err != nil || ch2 {
			t.Fatalf("seed=%d wave1 syncPositions not idempotent: changed=%v err=%v", seed, ch2, err)
		}
		cov.syncIdempotent++
		if err := ht.d.saveState(context.Background(), ht.e, w, &st); err != nil {
			t.Fatalf("seed=%d saveState: %v", seed, err)
		}
		assertWindowInvariants(st.Positions, "after-wave1-sync")

		// Run bounded steps during searching=true (must NEVER mark WindowsDone, HistoryDone, or Fallback).
		for s := 0; s < 4 && st.Positions != nil; s++ {
			beforeAnchors := slices.Clone(st.Positions.Anchors)
			beforeHave := slices.Clone(st.Positions.Have)
			done, err := ht.d.stepPositionalMode(context.Background(), ht.e, w, &st, true)
			if err != nil {
				t.Fatalf("seed=%d searching step %d: %v", seed, s, err)
			}
			if st.Positions.WindowsDone || st.State == history.HistoryDone || len(st.Positions.Fallback) > 0 {
				t.Fatalf("seed=%d searching step %d finalized prematurely: windowsDone=%v state=%q fallback=%v",
					seed, s, st.Positions.WindowsDone, st.State, st.Positions.Fallback)
			}
			assertWindowInvariants(st.Positions, fmt.Sprintf("searching-%d", s))
			for _, a := range st.Positions.Anchors {
				for _, prev := range beforeAnchors {
					if prev.Pos == a.Pos && !prev.Mine && a.Mine {
						cov.mentionToMineUpgrades++
					}
				}
			}
			if deletedPos >= 0 && proofServed && !historyCovered(beforeHave, int64(deletedPos)) && historyCovered(st.Positions.Have, int64(deletedPos)) {
				cov.aroundProofCovered++
			}
			if done {
				cov.searchingYieldNoDone++
				break
			}
		}

		// Track dropped excluded mentions and verify subsequent syncPositions never re-inserts them.
		droppedBeforeWave2 := len(st.Positions.Dropped)
		if droppedBeforeWave2 > 0 {
			cov.excludedMentionsDropped += droppedBeforeWave2
		}

		// Phase 2: Checkpoint state-machine transitions via loadCheckpoint (owner check, pause resume,
		// plan narrowing preservation, and plan widening reset).
		savedSnap := st
		// 2a. Wrong owner fails closed with errCheckpointOwner.
		wrongOwner := w
		wrongOwner.chat.ID = "other-chat"
		if _, _, err := ht.d.loadCheckpoint(ht.e, wrongOwner); !errors.Is(err, errCheckpointOwner) {
			t.Fatalf("seed=%d loadCheckpoint wrong owner: err=%v, want errCheckpointOwner", seed, err)
		}
		cov.ownerMismatchRejected++

		// 2b. Interrupted vs non-interrupted paused checkpoint reload.
		pausedSt := savedSnap
		pausedSt.State = history.HistoryPaused
		if seed%2 == 0 {
			pausedSt.LastError = "stopped"
		} else {
			pausedSt.LastError = "retry_after=60000"
		}
		if err := ht.d.saveState(context.Background(), ht.e, w, &pausedSt); err != nil {
			t.Fatalf("seed=%d save paused: %v", seed, err)
		}
		loaded, interrupted, err := ht.d.loadCheckpoint(ht.e, w)
		if err != nil {
			t.Fatalf("seed=%d load paused checkpoint: %v", seed, err)
		}
		if loaded.State != history.HistoryRunning {
			t.Fatalf("seed=%d paused checkpoint state=%q, want running", seed, loaded.State)
		}
		wantInterrupted := seed%2 == 0
		if interrupted != wantInterrupted {
			t.Fatalf("seed=%d interrupted=%v, want %v (lastError=%q)", seed, interrupted, wantInterrupted, pausedSt.LastError)
		}
		if wantInterrupted {
			cov.interruptedPauseDetected++
		} else {
			cov.nonInterruptedPauseCleared++
		}

		// 2c. Narrowed plan preserves Positions/Have/Dropped.
		if need.Days > 5 {
			narrowW := w
			narrowW.need.Days = need.Days - 1
			narrowSt, _, err := ht.d.loadCheckpoint(ht.e, narrowW)
			if err != nil {
				t.Fatalf("seed=%d narrowed loadCheckpoint: %v", seed, err)
			}
			if narrowSt.Positions == nil || !slices.Equal(narrowSt.Positions.Have, savedSnap.Positions.Have) {
				t.Fatalf("seed=%d narrowed plan lost Have: got %+v want %+v", seed, narrowSt.Positions, savedSnap.Positions)
			}
			cov.narrowedPlanPreserved++
		}

		// 2d. Widened plan resets Positions/Cursor/Filter while keeping Read/Written/Deferred counters.
		wideW := w
		wideW.need.Days = need.Days + 30
		wideSt, _, err := ht.d.loadCheckpoint(ht.e, wideW)
		if err != nil {
			t.Fatalf("seed=%d widened loadCheckpoint: %v", seed, err)
		}
		if wideSt.Positions != nil || wideSt.Cursor != "" || wideSt.Filter != nil || wideSt.State != history.HistoryRunning {
			t.Fatalf("seed=%d widened plan did not reset position state: %+v", seed, wideSt)
		}
		if wideSt.Read != savedSnap.Read || wideSt.Written != savedSnap.Written || wideSt.Deferred != savedSnap.Deferred {
			t.Fatalf("seed=%d widened plan lost counters: got (%d,%d,%d) want (%d,%d,%d)",
				seed, wideSt.Read, wideSt.Written, wideSt.Deferred, savedSnap.Read, savedSnap.Written, savedSnap.Deferred)
		}
		cov.widenedPlanReset++

		// Restore pre-probe checkpoint and continue to Phase 3 (wave2 + cache.Done=true -> convergence).
		st = savedSnap
		if err := ht.d.saveState(context.Background(), ht.e, w, &st); err != nil {
			t.Fatalf("seed=%d restore checkpoint: %v", seed, err)
		}
		for _, a := range wave2 {
			cache.addAnchor(a)
		}
		cache.Done = true
		if _, nonNum, err := cache.syncPositions(ht.e, w, &st, ht.d.droppedMentionsFor("g")); err != nil || nonNum {
			t.Fatalf("seed=%d final syncPositions: nonNum=%v err=%v", seed, nonNum, err)
		}
		// Ensure previously dropped mention-only positions were NOT re-inserted as mention-only anchors.
		if droppedBeforeWave2 > 0 {
			droppedSet := map[int64]bool{}
			for _, dp := range st.Positions.Dropped {
				droppedSet[dp] = true
			}
			for _, a := range st.Positions.Anchors {
				if !a.Mine && droppedSet[a.Pos] {
					t.Fatalf("seed=%d dropped mention position %d was re-inserted by syncPositions", seed, a.Pos)
				}
			}
			cov.droppedNotReinserted++
		}
		if err := ht.d.saveState(context.Background(), ht.e, w, &st); err != nil {
			t.Fatalf("seed=%d saveState wave2: %v", seed, err)
		}
		assertWindowInvariants(st.Positions, "after-wave2-sync")

		w.cache = cache
		converged := false
		for step := 0; step < convLen+20; step++ {
			beforeAnchors := slices.Clone(st.Positions.Anchors)
			beforeHave := slices.Clone(st.Positions.Have)
			done, err := ht.d.stepPositionalMode(context.Background(), ht.e, w, &st, false)
			if err != nil {
				t.Fatalf("seed=%d final step %d: %v", seed, step, err)
			}
			for _, a := range st.Positions.Anchors {
				for _, prev := range beforeAnchors {
					if prev.Pos == a.Pos && !prev.Mine && a.Mine {
						cov.mentionToMineUpgrades++
					}
				}
			}
			if deletedPos >= 0 && proofServed && !historyCovered(beforeHave, int64(deletedPos)) && historyCovered(st.Positions.Have, int64(deletedPos)) {
				cov.aroundProofCovered++
			}
			assertWindowInvariants(st.Positions, fmt.Sprintf("final-%d", step))
			if done {
				converged = true
				break
			}
		}
		if !converged || st.State != history.HistoryDone || !st.Positions.WindowsDone {
			t.Fatalf("seed=%d did not converge to HistoryDone: converged=%v state=%q windowsDone=%v",
				seed, converged, st.State, st.Positions.WindowsDone)
		}
		cov.convergedDone++
		if deletedPos >= 0 && deletedIsMention && proofServed {
			cov.deletedMentionProofDone++
		}
		if wave2CheckServed {
			cov.wave2DeletedMentionCheck++
		}

		// Final coverage & archive oracle check:
		// 1. Every surviving eligible anchor window must be 100% covered in ps.Have.
		finalWins := historyWindows(st.Positions.Anchors, mineSpan, effectiveMentionSpan(w))
		if hasUnreadWindow(st.Positions.Have, finalWins) {
			t.Fatalf("seed=%d completed with unread window remaining: have=%v wins=%v", seed, st.Positions.Have, finalWins)
		}
		// 2. Every non-deleted message inside an eligible anchor window (and NO message strictly
		// outside all true mine/valid-mention windows) must be archived in ht.kept("g").
		oracleKept := map[int]bool{}
		for pos := range mineSet {
			for p := max(0, pos-mineSpan); p <= min(convLen-1, pos+mineSpan); p++ {
				if p != deletedPos {
					oracleKept[p] = true
				}
			}
		}
		if deletedPos >= 0 {
			sp := mineSpan
			if deletedIsMention {
				sp = mentionSpan
			}
			for p := max(0, deletedPos-sp); p <= min(convLen-1, deletedPos+sp); p++ {
				if p != deletedPos {
					oracleKept[p] = true
				}
			}
		}
		for pos := range validMentionSet {
			for p := max(0, pos-mentionSpan); p <= min(convLen-1, pos+mentionSpan); p++ {
				if p != deletedPos {
					oracleKept[p] = true
				}
			}
		}
		// Any additional mine/mention discovered inside the read windows is already accounted for
		// because mineSet/validMentionSet are the complete ground truth of msgs.
		var wantKept []int
		for p := range oracleKept {
			wantKept = append(wantKept, p)
		}
		slices.Sort(wantKept)
		gotKept := ht.kept("g")
		if !slices.Equal(gotKept, wantKept) {
			t.Fatalf("seed=%d archived messages mismatch:\n got=%v\nwant=%v\n(mine=%v validMention=%v excluded=%v deleted=%d spans=%d/%d)",
				seed, gotKept, wantKept, mineSet, validMentionSet, excludedMentionSet, deletedPos, mineSpan, mentionSpan)
		}
	}

	// Anti-vacuity gates: every anchor-window and checkpoint transition class must have exercised.
	checks := []struct {
		name  string
		count int
		min   int
	}{
		{"seeds", cov.seeds, numSeeds},
		{"syncIdempotent", cov.syncIdempotent, numSeeds},
		{"searchingYieldNoDone", cov.searchingYieldNoDone, 5},
		{"mentionToMineUpgrades", cov.mentionToMineUpgrades, 3},
		{"excludedMentionsDropped", cov.excludedMentionsDropped, 5},
		{"droppedNotReinserted", cov.droppedNotReinserted, 5},
		{"aroundProofCovered", cov.aroundProofCovered, 5},
		{"deletedMentionProofDone", cov.deletedMentionProofDone, 4},
		{"wave2DeletedMentionCheck", cov.wave2DeletedMentionCheck, 2},
		{"ownerMismatchRejected", cov.ownerMismatchRejected, numSeeds},
		{"widenedPlanReset", cov.widenedPlanReset, numSeeds},
		{"narrowedPlanPreserved", cov.narrowedPlanPreserved, numSeeds},
		{"interruptedPauseDetected", cov.interruptedPauseDetected, 10},
		{"nonInterruptedPauseCleared", cov.nonInterruptedPauseCleared, 10},
		{"convergedDone", cov.convergedDone, numSeeds},
	}
	for _, c := range checks {
		if c.count < c.min {
			t.Fatalf("anchor state-machine property anti-vacuity failure: %s hit %d times, want >= %d (full=%+v)",
				c.name, c.count, c.min, cov)
		}
	}
}
