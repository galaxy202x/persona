package kbhistory

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// TestPositionalDeletedMentionAnchorProvedAroundConverges verifies that when a mention-only
// search anchor with mentionSpan > 0 has been deleted and the connector certifies the deleted
// interval via provedAround, stepPositionalMode marks it MentionChecked and completes the
// remaining mention context and all older anchors instead of permanently deferring the chat.
func TestPositionalDeletedMentionAnchorProvedAroundConverges(t *testing.T) {
	const n = 220
	msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, 40) // older owner anchor at 40
	src := positionalSource("g", msgs, 40)
	src.pageCap = 4
	y := msgs[100].At.Year()
	src.anchors[y] = append(src.anchors[y], history.HistoryAnchor{
		Chat: "g", Position: "100", At: msgs[100].At, Mention: true,
	})
	src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if q.Around == "100" {
			return history.HistoryPage{
				Deferred:       true,
				DeferredReason: "history_around_incomplete",
				ProvenLo:       proofBound(98),
				ProvenHi:       proofBound(102),
			}, nil, true
		}
		return history.HistoryPage{}, nil, false
	}
	src.post = func(_ history.HistoryQuery, p history.HistoryPage) history.HistoryPage {
		p.Messages = slices.DeleteFunc(p.Messages, func(m history.SourceMessage) bool {
			return m.Position == "98" || m.Position == "99" || m.Position == "100" || m.Position == "101" || m.Position == "102"
		})
		return p
	}

	ht := newHistoryTest(t, src)
	configureAnchorSpans(t, ht, true, 3, 5) // mineSpan=3 ([37..43]), mentionSpan=5 ([95..105])
	ht.plan(true, nil)
	ht.run()

	st := ht.state("g")
	if st.State != history.HistoryDone {
		t.Fatalf("chat stalled instead of completing: state=%q deferredReason=%q have=%v anchors=%+v",
			st.State, st.DeferredReason, st.Positions.Have, st.Positions.Anchors)
	}
	idx := slices.IndexFunc(st.Positions.Anchors, func(a history.PositionAnchor) bool { return a.Pos == 100 })
	if idx < 0 || !st.Positions.Anchors[idx].MentionChecked {
		t.Fatalf("deleted mention anchor 100 not marked MentionChecked: %+v", st.Positions.Anchors)
	}
	var want []int
	want = append(want, span(37, 43)...)
	want = append(want, span(95, 97)...)
	want = append(want, span(103, 105)...)
	if got := ht.kept("g"); !slices.Equal(got, want) {
		t.Fatalf("kept=%v, want %v", got, want)
	}
}

// TestPositionalDeletedMentionAnchorNonEmptyProofConverges verifies that a non-empty around page
// carrying ProvenLo/ProvenHi for a deleted mention anchor marks the certified-deleted anchor
// checked so both the current page's context messages and follow-up directional reads complete.
func TestPositionalDeletedMentionAnchorNonEmptyProofConverges(t *testing.T) {
	ht, w, st := proofFixture(t)
	st.Positions.Anchors = []history.PositionAnchor{
		{Pos: 40, Mine: true, At: ht.src.convs["g"][40].At},
		{Pos: 100, Mine: false, At: ht.src.convs["g"][100].At},
	}
	configureAnchorSpans(t, ht, true, 2, 5) // mineSpan=2 ([38..42]), mentionSpan=5 ([95..105])
	ht.plan(true, nil)
	w.need = Need(ht.e.Selection(), testSource, w.chat)
	st.Plan = &w.need

	sawBefore98 := false
	ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if q.Around == "100" {
			// Certifies [98..102] deleted and returns [103..105], leaving [95..97] for a follow-up Before: "98" read.
			return history.HistoryPage{
				Messages: slices.Clone(ht.src.convs["g"][103:106]),
				ProvenLo: proofBound(98),
				ProvenHi: proofBound(102),
				More:     true,
				Older:    "103",
				Newer:    "105",
			}, nil, true
		}
		if q.Before == "98" {
			sawBefore98 = true
		}
		return history.HistoryPage{}, nil, false
	}
	ht.src.post = func(_ history.HistoryQuery, p history.HistoryPage) history.HistoryPage {
		p.Messages = slices.DeleteFunc(p.Messages, func(m history.SourceMessage) bool {
			return m.Position == "98" || m.Position == "99" || m.Position == "100" || m.Position == "101" || m.Position == "102"
		})
		return p
	}

	ctx := context.Background()
	for i := 0; i < 20 && st.State != history.HistoryDone; i++ {
		if _, err := ht.d.stepPositional(ctx, ht.e, w, st); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if st.State == history.HistoryDeferred {
			t.Fatalf("step %d falsely deferred chat: reason=%q have=%v anchors=%+v",
				i, st.DeferredReason, st.Positions.Have, st.Positions.Anchors)
		}
	}
	if st.State != history.HistoryDone {
		t.Fatalf("chat did not finish: state=%+v", st)
	}
	if !sawBefore98 {
		t.Fatalf("expected follow-up directional Before:\"98\" read for [95..97]; queries=%+v", ht.src.queries)
	}
	idx := slices.IndexFunc(st.Positions.Anchors, func(a history.PositionAnchor) bool { return a.Pos == 100 })
	if idx < 0 || !st.Positions.Anchors[idx].MentionChecked {
		t.Fatalf("deleted mention anchor 100 not marked MentionChecked: %+v", st.Positions.Anchors)
	}
	var want []int
	want = append(want, span(38, 42)...)
	want = append(want, span(95, 97)...)
	want = append(want, span(103, 105)...)
	if got := ht.kept("g"); !slices.Equal(got, want) {
		t.Fatalf("kept=%v, want %v", got, want)
	}
}

// TestPositionalDeletedMentionAnchorStraddledByNeighborsConverges verifies that when an around
// page for a deleted mention anchor returns contiguous surviving neighbors on both sides of the
// deleted position (lo < pos < hi, without ProvenLo/ProvenHi), the conversation archives the
// surviving mention context and older anchors rather than hard-deferring as history_around_incomplete.
func TestPositionalDeletedMentionAnchorStraddledByNeighborsConverges(t *testing.T) {
	const n = 220
	msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, 40)
	src := positionalSource("g", msgs, 40)
	y := msgs[100].At.Year()
	src.anchors[y] = append(src.anchors[y], history.HistoryAnchor{
		Chat: "g", Position: "100", At: msgs[100].At, Mention: true,
	})
	src.post = func(_ history.HistoryQuery, p history.HistoryPage) history.HistoryPage {
		p.Messages = slices.DeleteFunc(p.Messages, func(m history.SourceMessage) bool {
			return m.Position == "100"
		})
		return p
	}

	ht := newHistoryTest(t, src)
	configureAnchorSpans(t, ht, true, 2, 4) // mineSpan=2 ([38..42]), mentionSpan=4 ([96..99, 101..104])
	ht.plan(true, nil)
	ht.run()

	st := ht.state("g")
	if st.State != history.HistoryDone {
		t.Fatalf("chat deferred instead of completing: state=%q reason=%q have=%v anchors=%+v",
			st.State, st.DeferredReason, st.Positions.Have, st.Positions.Anchors)
	}
	idx := slices.IndexFunc(st.Positions.Anchors, func(a history.PositionAnchor) bool { return a.Pos == 100 })
	if idx < 0 || !st.Positions.Anchors[idx].MentionChecked {
		t.Fatalf("straddled deleted mention anchor 100 not marked MentionChecked: %+v", st.Positions.Anchors)
	}
	var want []int
	want = append(want, span(38, 42)...)
	want = append(want, span(96, 99)...)
	want = append(want, span(101, 104)...)
	if got := ht.kept("g"); !slices.Equal(got, want) {
		t.Fatalf("kept=%v, want %v", got, want)
	}
}

// TestPositionalDeletedMentionAnchorWave2CheckQueryConverges verifies that when a late (Wave-2)
// mention anchor arrives at a deleted position already covered inside an earlier owner window,
// windowQuery's checkQuery(Around: pos, Limit: 1) converges cleanly for both an empty certified
// deleted proof and a non-empty Limit:1 proof without permanently deferring the conversation.
func TestPositionalDeletedMentionAnchorWave2CheckQueryConverges(t *testing.T) {
	for _, tc := range []struct {
		name  string
		empty bool
	}{
		{name: "empty_certified_proof", empty: true},
		{name: "non_empty_limit1_proof", empty: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			configureAnchorSpans(t, ht, true, 10, 20) // mine at 100 ([90..110]), late mention at 105 ([85..125])
			ht.plan(true, nil)
			w.need = Need(ht.e.Selection(), testSource, w.chat)
			st.Plan = &w.need

			// Wave 1 already covered [90..110] around mine anchor 100 (pos 105 deleted).
			// Wave 2 now adds unchecked mention anchor 105 inside Have=[90..110].
			st.Positions.Have = [][2]int64{{90, 110}}
			st.Positions.Anchors = []history.PositionAnchor{
				{Pos: 100, At: ht.src.convs["g"][100].At, Mine: true},
				{Pos: 105, At: ht.src.convs["g"][105].At, Mine: false, MentionChecked: false},
			}
			ht.src.post = func(_ history.HistoryQuery, p history.HistoryPage) history.HistoryPage {
				p.Messages = slices.DeleteFunc(p.Messages, func(m history.SourceMessage) bool {
					return m.Position == "105"
				})
				return p
			}
			sawCheckQuery := false
			ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Around == "105" && q.Limit == 1 {
					sawCheckQuery = true
					if tc.empty {
						return history.HistoryPage{
							Deferred:       true,
							DeferredReason: "history_around_incomplete",
							ProvenLo:       proofBound(105),
							ProvenHi:       proofBound(105),
						}, nil, true
					}
					return history.HistoryPage{
						Messages: []history.SourceMessage{ht.src.convs["g"][104]},
						ProvenLo: proofBound(105),
						ProvenHi: proofBound(105),
						More:     true,
						Older:    "104",
						Newer:    "104",
					}, nil, true
				}
				return history.HistoryPage{}, nil, false
			}

			ctx := context.Background()
			for i := 0; i < 20 && st.State != history.HistoryDone; i++ {
				if _, err := ht.d.stepPositional(ctx, ht.e, w, st); err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
				if st.State == history.HistoryDeferred {
					t.Fatalf("step %d falsely deferred on Wave-2 checkQuery: reason=%q have=%v anchors=%+v",
						i, st.DeferredReason, st.Positions.Have, st.Positions.Anchors)
				}
			}
			if !sawCheckQuery {
				t.Fatal("expected checkQuery Around:\"105\" Limit:1 to fire")
			}
			if st.State != history.HistoryDone {
				t.Fatalf("chat did not converge: state=%+v", st)
			}
			idx := slices.IndexFunc(st.Positions.Anchors, func(a history.PositionAnchor) bool { return a.Pos == 105 })
			if idx < 0 || !st.Positions.Anchors[idx].MentionChecked {
				t.Fatalf("Wave-2 deleted mention 105 not marked MentionChecked: %+v", st.Positions.Anchors)
			}
			got := ht.kept("g")
			for _, p := range append(span(85, 89), span(111, 125)...) {
				if !slices.Contains(got, p) {
					t.Fatalf("missing surviving mention context position %d: kept=%v", p, got)
				}
			}
		})
	}
}

// TestPositionalDeletedMentionAnchorFailClosedInvalidProofs verifies that unchecked mention
// anchors with mentionSpan > 0 stay fail-closed (never marked MentionChecked, Have unchanged,
// zero mention-window messages archived, deferred with the expected reason) on missing/invalid
// proofs, one-sided non-straddling pages, out-of-direction pages, and duplicate empty proofs.
func TestPositionalDeletedMentionAnchorFailClosedInvalidProofs(t *testing.T) {
	cases := []struct {
		name       string
		have       [][2]int64
		checkedIn  bool
		page       func(msgs []history.SourceMessage) history.HistoryPage
		wantReason string
	}{
		{
			name: "empty_missing_proof",
			page: func([]history.SourceMessage) history.HistoryPage {
				return history.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete"}
			},
			wantReason: "history_around_incomplete",
		},
		{
			name: "empty_missing_low",
			page: func([]history.SourceMessage) history.HistoryPage {
				return history.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete", ProvenHi: proofBound(101)}
			},
			wantReason: "history_around_incomplete",
		},
		{
			name: "empty_missing_high",
			page: func([]history.SourceMessage) history.HistoryPage {
				return history.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete", ProvenLo: proofBound(99)}
			},
			wantReason: "history_around_incomplete",
		},
		{
			name: "empty_inverted_proof",
			page: func([]history.SourceMessage) history.HistoryPage {
				return history.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete", ProvenLo: proofBound(105), ProvenHi: proofBound(95)}
			},
			wantReason: "history_around_incomplete",
		},
		{
			name: "empty_negative_low",
			page: func([]history.SourceMessage) history.HistoryPage {
				return history.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete", ProvenLo: proofBound(-1), ProvenHi: proofBound(105)}
			},
			wantReason: "history_around_incomplete",
		},
		{
			name: "empty_misses_center",
			page: func([]history.SourceMessage) history.HistoryPage {
				return history.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete", ProvenLo: proofBound(101), ProvenHi: proofBound(105)}
			},
			wantReason: "history_around_incomplete",
		},
		{
			name: "non_empty_one_sided_neighbors_without_proof",
			page: func(msgs []history.SourceMessage) history.HistoryPage {
				return history.HistoryPage{Messages: slices.Clone(msgs[101:105]), More: true, Older: "101", Newer: "104"}
			},
			wantReason: "history_around_incomplete",
		},
		{
			name:       "out_of_direction_before_straddling_unchecked_mention",
			wantReason: "history_cursor_unknown",
		},
		{
			name:      "duplicate_empty_proof_after_already_covered_and_checked",
			have:      [][2]int64{{98, 102}},
			checkedIn: true,
			page: func([]history.SourceMessage) history.HistoryPage {
				return history.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete", ProvenLo: proofBound(98), ProvenHi: proofBound(102)}
			},
			wantReason: "history_around_incomplete",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			configureAnchorSpans(t, ht, true, 2, 5) // mentionSpan=5 ([95..105])
			ht.plan(true, nil)
			w.need = Need(ht.e.Selection(), testSource, w.chat)
			st.Plan = &w.need

			switch tc.name {
			case "out_of_direction_before_straddling_unchecked_mention":
				// Mine anchor at 90 (span 2 -> [88..92]) with Have=[90..105] leaves gap [88..89]
				// queried via Before:"90" (b=89). Unchecked mention 96 is outside b+mentionSpan so
				// windowQuery sends Before:"90"; returning [86, 98] straddles 96 with hi=98 > b=89.
				st.Positions.Anchors = []history.PositionAnchor{
					{Pos: 90, Mine: true, At: ht.src.convs["g"][90].At},
					{Pos: 96, Mine: false, MentionChecked: false, At: ht.src.convs["g"][96].At},
				}
				st.Positions.Have = [][2]int64{{90, 105}}
				ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
					if q.Before != "90" {
						t.Fatalf("expected Before:\"90\", got %+v", q)
					}
					return history.HistoryPage{
						Messages: []history.SourceMessage{ht.src.convs["g"][86], ht.src.convs["g"][98]},
						More:     true,
						Older:    "86",
						Newer:    "98",
					}, nil, true
				}
				beforeHave := slices.Clone(st.Positions.Have)
				if _, err := ht.d.stepPositional(context.Background(), ht.e, w, st); err != nil {
					t.Fatal(err)
				}
				if st.State != history.HistoryDeferred || st.DeferredReason != tc.wantReason {
					t.Fatalf("state=%q reason=%q, want deferred/%q", st.State, st.DeferredReason, tc.wantReason)
				}
				if !slices.Equal(st.Positions.Have, beforeHave) {
					t.Fatalf("Have mutated on out-of-direction page: got %v want %v", st.Positions.Have, beforeHave)
				}
				if st.Positions.Anchors[1].MentionChecked {
					t.Fatal("out-of-direction page must not mark straddled mention anchor MentionChecked")
				}
				if len(ht.kept("g")) != 0 {
					t.Fatalf("expected 0 archived messages, got %v", ht.kept("g"))
				}
				return

			case "duplicate_empty_proof_after_already_covered_and_checked":
				st.Positions.Anchors = []history.PositionAnchor{
					{Pos: 100, Mine: false, MentionChecked: true, At: ht.src.convs["g"][100].At},
				}
				st.Positions.Have = slices.Clone(tc.have)
			default:
				st.Positions.Anchors = []history.PositionAnchor{
					{Pos: 100, Mine: false, MentionChecked: tc.checkedIn, At: ht.src.convs["g"][100].At},
				}
				st.Positions.Have = slices.Clone(tc.have)
			}

			beforeHave := slices.Clone(st.Positions.Have)
			ht.src.hook = func(_ int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
				return tc.page(ht.src.convs["g"]), nil, true
			}
			if _, err := ht.d.stepPositional(context.Background(), ht.e, w, st); err != nil {
				t.Fatal(err)
			}
			if st.State != history.HistoryDeferred || st.DeferredReason != tc.wantReason {
				t.Fatalf("state=%q reason=%q, want deferred/%q", st.State, st.DeferredReason, tc.wantReason)
			}
			if !slices.Equal(st.Positions.Have, beforeHave) {
				t.Fatalf("Have changed on invalid proof: got %v want %v", st.Positions.Have, beforeHave)
			}
			if !tc.checkedIn && st.Positions.Anchors[0].MentionChecked {
				t.Fatalf("invalid proof must not mark MentionChecked: %+v", st.Positions.Anchors[0])
			}
			if len(ht.kept("g")) != 0 {
				t.Fatalf("expected 0 archived messages on invalid proof, got %v", ht.kept("g"))
			}
		})
	}
}
