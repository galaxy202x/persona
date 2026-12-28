package kbhistory

import (
	"context"
	"encoding/json"
	mrand "math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

type observeNearAssets struct {
	Assets
	mu          sync.Mutex
	nearMine    map[int]bool
	nearMention map[int]bool
}

func (a *observeNearAssets) WriteHistory(ctx context.Context, r history.KBHistoryRead, msgs []history.SourceMessage, opt history.KBHistoryWindow) (int, error) {
	a.mu.Lock()
	if a.nearMine == nil {
		a.nearMine = map[int]bool{}
	}
	if a.nearMention == nil {
		a.nearMention = map[int]bool{}
	}
	for _, m := range msgs {
		if m.Type == history.TypeOmitted {
			continue
		}
		p := mustPos(m)
		if opt.NearMine != nil && opt.NearMine(m) {
			a.nearMine[p] = true
		}
		if opt.NearMention != nil && opt.NearMention(m) {
			a.nearMention[p] = true
		}
	}
	a.mu.Unlock()
	return a.Assets.WriteHistory(ctx, r, msgs, opt)
}

func (a *observeNearAssets) resetNear() {
	a.mu.Lock()
	a.nearMine = map[int]bool{}
	a.nearMention = map[int]bool{}
	a.mu.Unlock()
}

func (a *observeNearAssets) snapshotNear() (mine, mention map[int]bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	mine = make(map[int]bool, len(a.nearMine))
	for k, v := range a.nearMine {
		mine[k] = v
	}
	mention = make(map[int]bool, len(a.nearMention))
	for k, v := range a.nearMention {
		mention[k] = v
	}
	return mine, mention
}

// TestAnchorFilterNarrowingFromTwoClassPreservesBufferedAnchorsAndNeighbors verifies that
// narrowing selection mid-import (after pushTwoClass buffered anchors and older-side context in
// AnchorFilterState.Ring) neither drops buffered anchors nor shifts Older/OlderMention onto
// unrelated messages from subsequent pages, and never leaks NearMine/NearMention for a disabled
// or narrowed context class.
func TestAnchorFilterNarrowingFromTwoClassPreservesBufferedAnchorsAndNeighbors(t *testing.T) {
	mention := func(m history.SourceMessage) bool { return m.Mentioned }
	roundTrip := func(t *testing.T, st history.AnchorFilterState) history.AnchorFilterState {
		t.Helper()
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		var out history.AnchorFilterState
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	t.Run("buffered_mine_anchor_survives_narrowing_to_mine_only", func(t *testing.T) {
		msgs := conversation(20, 17) // mine anchor at 17, buffered in Ring after page 1 ([15..19])
		f := newAnchorFilter(mine, 5, nil)
		f.MentionAnchor = mention
		f.MentionSpan = 3

		// Page 1 (newest 5 messages, oldest first): pushTwoClass buffers all 5 because ringCap == 5.
		out := f.Push(msgs[15:20])
		st := roundTrip(t, f.State())

		// User narrows selection by turning Mentions off; Covers(oldPlan, newPlan) is true, so st is reused.
		nearMine := map[int]bool{}
		nearMention := map[int]bool{}
		f2 := newAnchorFilter(mine, 5, &st)
		f2.NearMine = func(m history.SourceMessage) { nearMine[mustPos(m)] = true }
		f2.NearMention = func(m history.SourceMessage) { nearMention[mustPos(m)] = true }

		out = append(out, f2.Push(msgs[0:15])...)
		out = append(out, f2.Flush()...)

		gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
		wantKept := span(12, 19)
		wantGaps := [][2]int{{12, 0}}
		if !slices.Equal(gotKept, wantKept) || !slices.Equal(gotGaps, wantGaps) {
			t.Fatalf("kept=%v want=%v; gaps=%v want=%v", gotKept, wantKept, gotGaps, wantGaps)
		}
		for _, p := range wantKept {
			if !nearMine[p] {
				t.Fatalf("position %d missing NearMine after narrowing", p)
			}
		}
		if len(nearMention) != 0 {
			t.Fatalf("unexpected NearMention tags after disabling mentions: %v", nearMention)
		}
		if f2.State().Read != len(msgs) {
			t.Fatalf("Read=%d, want %d", f2.State().Read, len(msgs))
		}
	})

	t.Run("older_counter_drains_buffered_ring_instead_of_shifting_onto_next_page", func(t *testing.T) {
		// Page 1 pushes 6 messages [15..20] with mine anchor at 20 and ringCap=5:
		// pushing 15 pops 20 (setting Older=5) and leaves [19,18,17,16,15] buffered in Ring.
		msgs := conversation(21, 20)
		f := newAnchorFilter(mine, 5, nil)
		f.MentionAnchor = mention
		f.MentionSpan = 2
		nearMine := map[int]bool{}
		f.NearMine = func(m history.SourceMessage) { nearMine[mustPos(m)] = true }

		out := f.Push(msgs[15:21])
		st := roundTrip(t, f.State())
		if st.Older != 5 || len(st.Ring) != 5 {
			t.Fatalf("expected Older=5 and len(Ring)=5 before narrowing, got Older=%d len(Ring)=%d", st.Older, len(st.Ring))
		}

		// User turns Mentions off; mineSpan remains 5. Positions [15..19] must be emitted NearMine,
		// and positions [0..14] must NOT receive shifted NearMine tags.
		f2 := newAnchorFilter(mine, 5, &st)
		f2.NearMine = func(m history.SourceMessage) { nearMine[mustPos(m)] = true }

		out = append(out, f2.Push(msgs[0:15])...)
		out = append(out, f2.Flush()...)

		gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
		wantKept := span(15, 20)
		wantGaps := [][2]int{{15, 0}}
		if !slices.Equal(gotKept, wantKept) || !slices.Equal(gotGaps, wantGaps) {
			t.Fatalf("kept=%v want=%v; gaps=%v want=%v", gotKept, wantKept, gotGaps, wantGaps)
		}
		for _, p := range span(15, 20) {
			if !nearMine[p] {
				t.Fatalf("adjacent position %d missing NearMine", p)
			}
		}
		for _, p := range span(0, 14) {
			if nearMine[p] {
				t.Fatalf("unrelated position %d wrongly tagged NearMine", p)
			}
		}
		if f2.State().Read != len(msgs) {
			t.Fatalf("Read=%d, want %d", f2.State().Read, len(msgs))
		}
	})

	t.Run("immediate_flush_after_narrowing_preserves_buffered_anchor", func(t *testing.T) {
		msgs := conversation(5, 3) // all 5 messages fit inside ringCap=5 on page 1
		f := newAnchorFilter(mine, 5, nil)
		f.MentionAnchor = mention
		f.MentionSpan = 2

		out := f.Push(msgs)
		st := roundTrip(t, f.State())

		// Narrow to mine-only and flush immediately (e.g. next page reached AtStart with no messages).
		nearMine := map[int]bool{}
		f2 := newAnchorFilter(mine, 5, &st)
		f2.NearMine = func(m history.SourceMessage) { nearMine[mustPos(m)] = true }

		out = append(out, f2.Flush()...)
		gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
		wantKept := span(0, 4)
		if !slices.Equal(gotKept, wantKept) || len(gotGaps) != 0 {
			t.Fatalf("kept=%v want=%v gaps=%v", gotKept, wantKept, gotGaps)
		}
		for _, p := range wantKept {
			if !nearMine[p] {
				t.Fatalf("position %d missing NearMine on flush after narrowing", p)
			}
		}
		if f2.State().Read != len(msgs) {
			t.Fatalf("Read=%d, want %d", f2.State().Read, len(msgs))
		}
	})

	t.Run("disabling_mention_context_clears_stale_older_mention", func(t *testing.T) {
		msgs := conversation(20)
		msgs[18].Mentioned = true
		f := newAnchorFilter(mine, 3, nil)
		f.MentionAnchor = mention
		f.MentionSpan = 5
		out := f.Push(msgs[12:20]) // emits 19, 18, 17 -> OlderMention == 4, Ring == [16..12]
		st := roundTrip(t, f.State())
		if st.OlderMention != 4 || len(st.Ring) != 5 {
			t.Fatalf("precondition failed: OlderMention=%d len(Ring)=%d, want 4 and 5", st.OlderMention, len(st.Ring))
		}

		// Narrow mention context from 5 to 0 (MentionAnchor becomes nil, Keep handles mentions alone).
		nearMention := map[int]bool{}
		f2 := newAnchorFilter(mine, 3, &st)
		f2.Keep = mention
		f2.NearMention = func(m history.SourceMessage) { nearMention[mustPos(m)] = true }

		out = append(out, f2.Push(msgs[0:12])...)
		out = append(out, f2.Flush()...)

		if len(nearMention) != 0 {
			t.Fatalf("stale OlderMention leaked NearMention tags after mentionSpan narrowed to 0: %v", nearMention)
		}
		gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
		wantKept := []int{17, 18, 19}
		wantGaps := [][2]int{{17, 0}}
		if !slices.Equal(gotKept, wantKept) || !slices.Equal(gotGaps, wantGaps) {
			t.Fatalf("kept=%v want=%v; gaps=%v want=%v", gotKept, wantKept, gotGaps, wantGaps)
		}
		if f2.State().Read != len(msgs) {
			t.Fatalf("Read=%d, want %d", f2.State().Read, len(msgs))
		}
	})

	t.Run("shrinking_mine_span_clamps_older_counter", func(t *testing.T) {
		msgs := conversation(25, 22)
		f := newAnchorFilter(mine, 10, nil)
		nearMine := map[int]bool{}
		f.NearMine = func(m history.SourceMessage) { nearMine[mustPos(m)] = true }
		out := f.Push(msgs[20:25]) // emits 20..24 -> Older == 8
		st := roundTrip(t, f.State())
		if st.Older != 8 {
			t.Fatalf("expected Older=8, got %d", st.Older)
		}

		// User narrows mine.context from 10 to 2 (Older must clamp to 2, keeping only 19 and 18).
		f2 := newAnchorFilter(mine, 2, &st)
		f2.NearMine = func(m history.SourceMessage) { nearMine[mustPos(m)] = true }
		out = append(out, f2.Push(msgs[0:20])...)
		out = append(out, f2.Flush()...)

		gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
		wantKept := span(18, 24)
		wantGaps := [][2]int{{18, 0}}
		if !slices.Equal(gotKept, wantKept) || !slices.Equal(gotGaps, wantGaps) {
			t.Fatalf("kept=%v want=%v; gaps=%v want=%v", gotKept, wantKept, gotGaps, wantGaps)
		}
		for p := 0; p < len(msgs); p++ {
			wantNear := p >= 18 && p <= 24
			if nearMine[p] != wantNear {
				t.Fatalf("position %d nearMine=%v, want %v", p, nearMine[p], wantNear)
			}
		}
		if len(f2.State().Ring) != 0 || f2.State().Read != len(msgs) {
			t.Fatalf("final state=%+v", f2.State())
		}
	})

	t.Run("shrinking_mine_span_trims_oversized_ring", func(t *testing.T) {
		msgs := conversation(25, 12) // no anchors in [15..24], so page 1 fills Ring to 10
		f := newAnchorFilter(mine, 10, nil)
		out := f.Push(msgs[15:25])
		st := roundTrip(t, f.State())
		if len(st.Ring) != 10 {
			t.Fatalf("precondition failed: len(Ring)=%d, want 10", len(st.Ring))
		}

		// Shrink mine.context from 10 to 2; excess ring entries must be trimmed to ringCap=2 immediately.
		nearMine := map[int]bool{}
		f2 := newAnchorFilter(mine, 2, &st)
		f2.NearMine = func(m history.SourceMessage) { nearMine[mustPos(m)] = true }
		out = append(out, f2.Push(msgs[14:15])...)
		if got := len(f2.State().Ring); got > 2 {
			t.Fatalf("oversized Ring not trimmed after shrinking span: len=%d, want <= 2", got)
		}
		out = append(out, f2.Push(msgs[0:14])...)
		out = append(out, f2.Flush()...)

		gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
		wantKept := span(10, 14)
		wantGaps := [][2]int{{10, 0}, {10, 15}}
		if !slices.Equal(gotKept, wantKept) || !slices.Equal(gotGaps, wantGaps) {
			t.Fatalf("kept=%v want=%v; gaps=%v want=%v", gotKept, wantKept, gotGaps, wantGaps)
		}
		for p := 0; p < len(msgs); p++ {
			wantNear := p >= 10 && p <= 14
			if nearMine[p] != wantNear {
				t.Fatalf("position %d nearMine=%v, want %v", p, nearMine[p], wantNear)
			}
		}
		if f2.State().Read != len(msgs) {
			t.Fatalf("Read=%d, want %d", f2.State().Read, len(msgs))
		}
	})
}

// TestAnchorFilterNarrowingEndToEndHistoryRun verifies the full historyDriver backward import
// when the user narrows mention_context from 4 to 0 between page 1 and page 2: the buffered owner
// message at 20 (mineSpan=2 -> [18..22]) must be archived with its window, while mention 25's
// stale OlderMention carry-over into position 23 must NOT be archived or tagged NearMention.
func TestAnchorFilterNarrowingEndToEndHistoryRun(t *testing.T) {
	const n = 35
	// Page 1 (limit=10 + 5 = 15 msgs) reads [20..34]. With mineSpan=2, mentionSpan=4 (ringCap=4):
	// mention at 25 is popped when 20 arrives (setting OlderMention=3, Ring=[23,22,21,20]), while
	// owner message at 20 stays buffered in Ring and position 23 sits outside mine window [18..22].
	msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, 20)
	msgs[25].Mentioned = true

	src := &fakeHistory{
		chats:   groupChat("g"),
		convs:   map[string][]history.SourceMessage{"g": msgs},
		pageCap: 10, // page 1 reads [20..34]; page 2 reads [5..19]; page 3 reads [0..4]
	}
	ht := newHistoryTest(t, src)
	obs := &observeNearAssets{Assets: ht.e}
	ht.d.assets = func(context.Context) (Assets, error) { return obs, nil }
	ht.selection(func(s *testSelection) {
		s.History[testSource] = testHistorySelection{Messages: historyMessages(t, intPtr(2), intPtr(4), false)}
	})
	ht.plan(true, nil)

	narrowed := false
	src.hook = func(call int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
		if call == 2 && !narrowed {
			narrowed = true
			obs.resetNear()
			// Legal narrowing: reduce mentions context from 4 to 0 while keeping Mine context 2.
			ht.selection(func(s *testSelection) {
				s.History[testSource] = testHistorySelection{Messages: historyMessages(t, intPtr(2), intPtr(0), false)}
			})
		}
		return history.HistoryPage{}, nil, false
	}

	ht.run()
	if !narrowed {
		t.Fatal("expected narrowing hook to fire on page 2")
	}
	if st := ht.state("g"); st.State != history.HistoryDone {
		t.Fatalf("state=%+v, want done", st)
	}
	got := ht.kept("g")
	// Pre-narrow emitted [24..29] (25 + newer 4 + 24); post-narrow must archive owner window [18..22]
	// and MUST NOT archive position 23 (which belonged only to mention 25's now-disabled context).
	want := append(span(18, 22), span(24, 29)...)
	if !slices.Equal(got, want) {
		t.Fatalf("kept=%v, want %v", got, want)
	}
	postNearMine, postNearMention := obs.snapshotNear()
	for _, p := range span(18, 22) {
		if !postNearMine[p] {
			t.Fatalf("owner window position %d missing post-narrow NearMine: %v", p, postNearMine)
		}
	}
	if len(postNearMention) != 0 {
		t.Fatalf("stale OlderMention leaked post-narrow NearMention tags: %v", postNearMention)
	}
}

// TestAnchorFilterNarrowingWholeChatPreservesNearMine verifies that narrowing mentionSpan from
// 4 to 0 mid-import on a whole chat (DM) still re-emits buffered mine anchors and neighbors in
// Ring with NearMine=true so their longer mine retention is preserved, with zero post-narrow NearMention.
func TestAnchorFilterNarrowingWholeChatPreservesNearMine(t *testing.T) {
	const n = 35
	msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour, 21)
	msgs[26].Mentioned = true

	src := &fakeHistory{
		chats:   []history.HistoryChat{{ID: "a", Name: "DM", Kind: "dm"}},
		convs:   map[string][]history.SourceMessage{"a": msgs},
		pageCap: 10, // page 1 reads [20..34]; mine anchor 21 stays in Ring (ringCap=4)
	}
	ht := newHistoryTest(t, src)
	obs := &observeNearAssets{Assets: ht.e}
	ht.d.assets = func(context.Context) (Assets, error) { return obs, nil }
	ht.selection(func(s *testSelection) {
		s.History[testSource] = testHistorySelection{Messages: historyMessages(t, intPtr(4), intPtr(4), false)}
	})
	ht.plan(true, nil)

	narrowed := false
	var preNearMine map[int]bool
	src.hook = func(call int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
		if call == 2 && !narrowed {
			narrowed = true
			preNearMine, _ = obs.snapshotNear()
			obs.resetNear()
			ht.selection(func(s *testSelection) {
				s.History[testSource] = testHistorySelection{Messages: historyMessages(t, intPtr(4), intPtr(0), false)}
			})
		}
		return history.HistoryPage{}, nil, false
	}

	ht.run()
	if !narrowed {
		t.Fatal("expected narrowing hook to fire on page 2")
	}
	if got := ht.kept("a"); !slices.Equal(got, span(0, n-1)) {
		t.Fatalf("whole chat kept=%v, want all %d messages", got, n)
	}
	postNearMine, postNearMention := obs.snapshotNear()
	// Positions [20..23] stayed buffered in Ring on page 1 and must be re-emitted with NearMine after narrowing;
	// together with page 1's [24..25] and page 2's [17..19], the full mine window [17..25] carries NearMine.
	for _, p := range span(17, 23) {
		if !postNearMine[p] {
			t.Fatalf("whole chat position %d missing post-narrow NearMine tag: %v", p, postNearMine)
		}
	}
	for _, p := range span(17, 25) {
		if !preNearMine[p] && !postNearMine[p] {
			t.Fatalf("whole chat position %d missing NearMine tag across pre=%v post=%v", p, preNearMine, postNearMine)
		}
	}
	if len(postNearMention) != 0 {
		t.Fatalf("whole chat leaked post-narrow NearMention after narrowing mentionSpan=0: %v", postNearMention)
	}
}

// TestAnchorFilterNarrowingStateMachineProperty is a bounded seeded property test covering
// arbitrary mid-stream narrowing transitions across checkpoint boundaries (two-class -> mine-only,
// two-class -> mention-only, two-class -> keep-only, span reduction while two-class, span
// reduction in single-class, mine context narrowed to 0 via Span=-1, and immediate flush after
// narrowing), verified against independent lower- and upper-bound oracles with state-observed
// anti-vacuity gates.
func TestAnchorFilterNarrowingStateMachineProperty(t *testing.T) {
	type covCounts struct {
		seeds                        int
		singleClassRingReplayed      int
		olderClamped                 int
		olderMentionClearedOrClamped int
		ringTrimmed                  int
		bufferedAnchorSaved          int
		flushAfterNarrow             int
		negativeSpanTested           int
	}
	var cov covCounts

	mention := func(m history.SourceMessage) bool { return m.Mentioned }
	reacted := func(m history.SourceMessage) bool { return len(m.Reactions) > 0 }

	const numSeeds = 60
	for seed := uint64(1); seed <= numSeeds; seed++ {
		cov.seeds++
		rng := mrand.New(mrand.NewPCG(seed, seed*0x9e3779b97f4a7c15+17))

		n := 25 + rng.IntN(40)
		msgs := conversation(n)
		for k := 0; k < 2+rng.IntN(4); k++ {
			msgs[rng.IntN(n)].Mine = true
		}
		for k := 0; k < 2+rng.IntN(4); k++ {
			msgs[rng.IntN(n)].Mentioned = true
		}
		for k := 0; k < rng.IntN(3); k++ {
			msgs[rng.IntN(n)].Reactions = []history.SourceReaction{{Key: "ok", Mine: true}}
		}

		// Initial configuration before narrowing.
		initMine := true
		initMention := seed%6 != 4
		initMineSpan := 3 + rng.IntN(6)
		initMentionSpan := 2 + rng.IntN(5)

		narrowMode := seed % 6
		var nextMine, nextMention, nextKeepMention bool
		var nextMineSpan, nextMentionSpan int
		switch narrowMode {
		case 0: // two-class -> mine-only
			nextMine, nextMention = true, false
			nextMineSpan = 1 + rng.IntN(initMineSpan)
		case 1: // two-class -> mention-only
			nextMine, nextMention = false, true
			nextMentionSpan = 1 + rng.IntN(initMentionSpan)
		case 2: // two-class -> keep-only (mention context narrowed to 0, mine turned off)
			nextMine, nextMention, nextKeepMention = false, false, true
		case 3: // two-class -> narrower two-class
			nextMine, nextMention = true, true
			nextMineSpan = max(1, initMineSpan-1-rng.IntN(max(1, initMineSpan-1)))
			nextMentionSpan = max(1, initMentionSpan-1-rng.IntN(max(1, initMentionSpan-1)))
		case 4: // single-class -> narrower single-class
			initMention = false
			nextMine, nextMention = true, false
			nextMineSpan = max(1, initMineSpan-2)
		case 5: // two-class -> mine anchor-alone (Span = -1) with mentions off
			nextMine, nextMention = true, false
			nextMineSpan = -1
		}

		widthOf := func(sp int) int {
			if sp < 0 {
				return 0
			}
			if sp == 0 {
				return AnchorSpan
			}
			return sp
		}

		build := func(st *history.AnchorFilterState, useMine, useMention, keepMention bool, mSpan, menSpan int, onMine, onMention func(int)) *anchorFilter {
			var aPred func(history.SourceMessage) bool
			if useMine {
				aPred = mine
			}
			f := newAnchorFilter(aPred, mSpan, st)
			if useMention {
				f.MentionAnchor = mention
				f.MentionSpan = menSpan
			}
			if keepMention {
				f.Keep = mention
			} else if useMine {
				f.Keep = reacted
			}
			f.NearMine = func(m history.SourceMessage) { onMine(mustPos(m)) }
			f.NearMention = func(m history.SourceMessage) { onMention(mustPos(m)) }
			return f
		}

		splitAt := 5 + rng.IntN(n-10)
		if seed%7 == 0 {
			splitAt = 0 // page 1 covers all messages, then narrow and immediately Flush
		}

		nearMine := map[int]bool{}
		nearMention := map[int]bool{}
		var preOut, postOut []history.SourceMessage
		f := build(nil, initMine, initMention, false, initMineSpan, initMentionSpan,
			func(p int) { nearMine[p] = true },
			func(p int) { nearMention[p] = true },
		)

		for end := n; end > splitAt; {
			step := 1 + rng.IntN(7)
			start := max(splitAt, end-step)
			emitted := f.Push(msgs[start:end])
			if !slices.IsSortedFunc(emitted, func(a, b history.SourceMessage) int { return a.At.Compare(b.At) }) {
				t.Fatalf("seed=%d pre-narrow page not oldest-first", seed)
			}
			preOut = append(preOut, emitted...)
			end = start
		}

		st := f.State()
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		var restored history.AnchorFilterState
		if err := json.Unmarshal(raw, &restored); err != nil {
			t.Fatal(err)
		}

		postNearMine := map[int]bool{}
		postNearMention := map[int]bool{}
		f2 := build(&restored, nextMine, nextMention, nextKeepMention, nextMineSpan, nextMentionSpan,
			func(p int) { nearMine[p] = true; postNearMine[p] = true },
			func(p int) { nearMention[p] = true; postNearMention[p] = true },
		)

		nextMineW := 0
		if nextMine {
			nextMineW = widthOf(nextMineSpan)
		}
		nextMentionW := 0
		if nextMention {
			nextMentionW = widthOf(nextMentionSpan)
		}
		// Record state-observed anti-vacuity counters strictly from actual runtime checkpoint state.
		if !(nextMine && nextMention) && len(restored.Ring) > 0 {
			cov.singleClassRingReplayed++
		}
		if restored.Older > nextMineW {
			cov.olderClamped++
		}
		if restored.OlderMention > nextMentionW {
			cov.olderMentionClearedOrClamped++
		}
		if len(restored.Ring) > f2.ringCap() {
			cov.ringTrimmed++
		}
		if nextMineSpan < 0 {
			cov.negativeSpanTested++
		}
		for _, rm := range restored.Ring {
			if (nextMine && rm.Mine) || (nextMention && rm.Mentioned) || (nextKeepMention && rm.Mentioned) {
				cov.bufferedAnchorSaved++
				break
			}
		}

		if splitAt == 0 {
			cov.flushAfterNarrow++
		} else {
			for end := splitAt; end > 0; {
				step := 1 + rng.IntN(7)
				start := max(0, end-step)
				emitted := f2.Push(msgs[start:end])
				if !slices.IsSortedFunc(emitted, func(a, b history.SourceMessage) int { return a.At.Compare(b.At) }) {
					t.Fatalf("seed=%d post-narrow page not oldest-first", seed)
				}
				postOut = append(postOut, emitted...)
				end = start
			}
		}
		flushed := f2.Flush()
		if !slices.IsSortedFunc(flushed, func(a, b history.SourceMessage) int { return a.At.Compare(b.At) }) {
			t.Fatalf("seed=%d flush not oldest-first", seed)
		}
		postOut = append(postOut, flushed...)

		out := append(slices.Clone(preOut), postOut...)
		gotKept, gotGaps := parseFilterOutput(t, msgs[0].At, out)
		postKept, _ := parseFilterOutput(t, msgs[0].At, postOut)

		// Independent pre-narrow and post-narrow window oracles.
		preMineWin := map[int]bool{}
		preMentionWin := map[int]bool{}
		preAllowed := map[int]bool{}
		initMineW := widthOf(initMineSpan)
		initMentionW := widthOf(initMentionSpan)
		for k, m := range msgs {
			if initMine && m.Mine {
				for j := max(0, k-initMineW); j <= min(n-1, k+initMineW); j++ {
					preMineWin[j] = true
					preAllowed[j] = true
				}
			}
			if initMention && m.Mentioned {
				for j := max(0, k-initMentionW); j <= min(n-1, k+initMentionW); j++ {
					preMentionWin[j] = true
					preAllowed[j] = true
				}
			}
			if initMine && reacted(m) {
				preAllowed[k] = true
			}
		}
		postMineWin := map[int]bool{}
		postMentionWin := map[int]bool{}
		postAllowed := map[int]bool{}
		for k, m := range msgs {
			if nextMine && m.Mine {
				for j := max(0, k-nextMineW); j <= min(n-1, k+nextMineW); j++ {
					postMineWin[j] = true
					postAllowed[j] = true
				}
			}
			if nextMention && m.Mentioned {
				for j := max(0, k-nextMentionW); j <= min(n-1, k+nextMentionW); j++ {
					postMentionWin[j] = true
					postAllowed[j] = true
				}
			}
			if nextKeepMention && m.Mentioned {
				postAllowed[k] = true
			}
			if !nextKeepMention && nextMine && reacted(m) {
				postAllowed[k] = true
			}
		}

		// Invariant 1: no duplicate non-omission positions emitted.
		seenPos := make(map[int]bool, len(gotKept))
		for _, p := range gotKept {
			if seenPos[p] {
				t.Fatalf("seed=%d duplicate emitted position %d in %v", seed, p, gotKept)
			}
			seenPos[p] = true
		}

		// Invariant 2: gaps partition [0..n-1] \ gotKept exactly whenever anything was kept.
		var wantGaps [][2]int
		for k := 0; len(gotKept) > 0 && k < n; {
			if seenPos[k] {
				k++
				continue
			}
			j := k
			for j < n && !seenPos[j] {
				j++
			}
			wantGaps = append(wantGaps, [2]int{j - k, k})
			k = j
		}
		if !slices.Equal(gotGaps, wantGaps) {
			t.Fatalf("seed=%d gaps mismatch: got=%v want=%v (kept=%v)", seed, gotGaps, wantGaps, gotKept)
		}

		// Invariant 3 (lower bound): EVERY message required by the narrowed rule MUST be kept
		// with exact NearMine/NearMention attribution (including reacted Keep messages).
		for p := range postAllowed {
			if !seenPos[p] {
				t.Fatalf("seed=%d mode=%d splitAt=%d: lost required position %d; kept=%v", seed, narrowMode, splitAt, p, gotKept)
			}
		}
		for p := range postMineWin {
			if !nearMine[p] {
				t.Fatalf("seed=%d mode=%d splitAt=%d: missing NearMine on %d", seed, narrowMode, splitAt, p)
			}
		}
		for p := range postMentionWin {
			if !nearMention[p] {
				t.Fatalf("seed=%d mode=%d splitAt=%d: missing NearMention on %d", seed, narrowMode, splitAt, p)
			}
		}

		// Invariant 4 (upper bound): NO message or near-tag outside pre-narrow windows may ever be
		// emitted, and post-narrow emissions/near-tags may never exceed post-narrow windows plus
		// the clamped carry-over from restored.Older / restored.OlderMention starting at firstPost.
		for _, p := range gotKept {
			if !preAllowed[p] && !postAllowed[p] {
				t.Fatalf("seed=%d mode=%d: extraneous position %d kept outside pre/post windows", seed, narrowMode, p)
			}
		}
		for p := range nearMine {
			if !preMineWin[p] {
				t.Fatalf("seed=%d mode=%d: NearMine leaked on %d outside preMineWin", seed, narrowMode, p)
			}
		}
		for p := range nearMention {
			if !preMentionWin[p] {
				t.Fatalf("seed=%d mode=%d: NearMention leaked on %d outside preMentionWin", seed, narrowMode, p)
			}
		}
		firstPost := splitAt + len(restored.Ring) - 1
		clampedOlder := 0
		if nextMine {
			clampedOlder = min(restored.Older, nextMineW)
		}
		clampedOlderMention := 0
		if nextMention {
			clampedOlderMention = min(restored.OlderMention, nextMentionW)
		}
		inMineCarry := func(p int) bool {
			return nextMine && preMineWin[p] && p <= firstPost && firstPost-p < clampedOlder
		}
		inMentionCarry := func(p int) bool {
			return nextMention && preMentionWin[p] && p <= firstPost && firstPost-p < clampedOlderMention
		}
		for p := range postNearMine {
			if !postMineWin[p] && !inMineCarry(p) {
				t.Fatalf("seed=%d mode=%d: post-narrow NearMine leaked on %d (firstPost=%d clampedOlder=%d)",
					seed, narrowMode, p, firstPost, clampedOlder)
			}
		}
		for p := range postNearMention {
			if !postMentionWin[p] && !inMentionCarry(p) {
				t.Fatalf("seed=%d mode=%d: post-narrow NearMention leaked on %d (firstPost=%d clampedOlderMention=%d)",
					seed, narrowMode, p, firstPost, clampedOlderMention)
			}
		}
		for _, p := range postKept {
			if !postAllowed[p] && !inMineCarry(p) && !inMentionCarry(p) {
				t.Fatalf("seed=%d mode=%d: post-narrow kept leaked on %d (firstPost=%d clampedOlder=%d/%d)",
					seed, narrowMode, p, firstPost, clampedOlder, clampedOlderMention)
			}
		}

		// Invariant 5: Read is exact (no double-counting during replay), Ring is empty, counters zero after Flush.
		finalSt := f2.State()
		if finalSt.Read != n || len(finalSt.Ring) != 0 || finalSt.Older != 0 || finalSt.OlderMention != 0 {
			t.Fatalf("seed=%d final state mismatch: Read=%d (want %d), state=%+v", seed, finalSt.Read, n, finalSt)
		}
	}

	checks := []struct {
		name  string
		count int
		min   int
	}{
		{"seeds", cov.seeds, numSeeds},
		{"singleClassRingReplayed", cov.singleClassRingReplayed, 10},
		{"olderClamped", cov.olderClamped, 5},
		{"olderMentionClearedOrClamped", cov.olderMentionClearedOrClamped, 5},
		{"ringTrimmed", cov.ringTrimmed, 10},
		{"bufferedAnchorSaved", cov.bufferedAnchorSaved, 10},
		{"flushAfterNarrow", cov.flushAfterNarrow, 5},
		{"negativeSpanTested", cov.negativeSpanTested, 5},
	}
	for _, c := range checks {
		if c.count < c.min {
			t.Fatalf("anchor filter narrowing property anti-vacuity failure: %s=%d < %d (full=%+v)",
				c.name, c.count, c.min, cov)
		}
	}
}
