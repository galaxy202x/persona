package history

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHistoryStateFinished(t *testing.T) {
	cases := []struct {
		state string
		want  bool
	}{
		{HistoryDone, true},
		{HistoryError, true},
		{HistoryUnreadable, true},
		{HistoryRunning, false},
		{HistoryPaused, false},
		{HistoryDeferred, false},
		{"", false},
		{"unknown", false},
	}

	for _, tc := range cases {
		t.Run(tc.state, func(t *testing.T) {
			if got := (HistoryState{State: tc.state}).Finished(); got != tc.want {
				t.Fatalf("HistoryState{State: %q}.Finished() = %v, want %v", tc.state, got, tc.want)
			}
		})
	}
}

func TestAnchorFilterStateClean(t *testing.T) {
	t.Run("empty ring returned unchanged", func(t *testing.T) {
		at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		st := AnchorFilterState{
			Older:        3,
			OlderMention: 2,
			Omitted:      10,
			OmittedAt:    at,
			Windows:      4,
			Kept:         12,
			Read:         50,
			Dropped:      38,
		}
		got := st.Clean()
		if !reflect.DeepEqual(got, st) {
			t.Fatalf("Clean() = %+v, want %+v", got, st)
		}
	})

	t.Run("strips SenderHandles without mutating original slice", func(t *testing.T) {
		at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		orig := AnchorFilterState{
			Ring: []SourceMessage{
				{
					ID:            "m1",
					SenderID:      "u1",
					SenderName:    "Alice",
					Text:          "hello",
					At:            at,
					Media:         []string{"img/1.png"},
					SenderHandles: []Handle{{Kind: "email", Value: "alice@example.com"}},
				},
				{
					ID:            "m2",
					SenderID:      "u2",
					Text:          "world",
					SenderHandles: []Handle{{Kind: "phone", Value: "+15550100"}},
				},
			},
			Older:        5,
			OlderMention: 1,
		}

		cleaned := orig.Clean()
		if len(cleaned.Ring) != 2 {
			t.Fatalf("cleaned ring len = %d, want 2", len(cleaned.Ring))
		}
		for i, m := range cleaned.Ring {
			if m.SenderHandles != nil {
				t.Fatalf("cleaned.Ring[%d].SenderHandles = %+v, want nil", i, m.SenderHandles)
			}
		}
		if cleaned.Ring[0].ID != "m1" || cleaned.Ring[0].Text != "hello" || len(cleaned.Ring[0].Media) != 1 || cleaned.Older != 5 || cleaned.OlderMention != 1 {
			t.Fatalf("cleaned state dropped non-handle fields: %+v", cleaned)
		}
		// Original ring retains its SenderHandles.
		if len(orig.Ring[0].SenderHandles) != 1 || orig.Ring[0].SenderHandles[0].Value != "alice@example.com" {
			t.Fatalf("Clean() mutated original Ring[0].SenderHandles: %+v", orig.Ring[0].SenderHandles)
		}
		if len(orig.Ring[1].SenderHandles) != 1 || orig.Ring[1].SenderHandles[0].Value != "+15550100" {
			t.Fatalf("Clean() mutated original Ring[1].SenderHandles: %+v", orig.Ring[1].SenderHandles)
		}

		// Concurrent Clean calls remain race-free and non-mutating.
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 50 {
					c := orig.Clean()
					if c.Ring[0].SenderHandles != nil || len(orig.Ring[0].SenderHandles) != 1 {
						t.Errorf("concurrent Clean invariant broken")
						return
					}
				}
			}()
		}
		wg.Wait()
	})
}

func TestReadPlanWider(t *testing.T) {
	unread := ReadPlan{}
	whole30 := ReadPlan{Read: true, Whole: true, Days: 30}
	whole90 := ReadPlan{Read: true, Whole: true, Days: 90}
	mineOnly := ReadPlan{Read: true, Personal: true, Mine: true, Context: 5, Days: 30}
	mentionOnly := ReadPlan{Read: true, Personal: true, Mentions: true, MentionContext: 2, Days: 30}
	mentionBotFiltered := ReadPlan{Read: true, Personal: true, Mentions: true, MentionContext: 2, IgnoreBotSenders: true, Days: 30}
	both := ReadPlan{Read: true, Personal: true, Mine: true, Mentions: true, Context: 5, MentionContext: 2, Days: 30}

	cases := []struct {
		name string
		p, q ReadPlan
		want bool
	}{
		{name: "unread never widens unread", p: unread, q: unread, want: false},
		{name: "unread never widens whole", p: unread, q: whole30, want: false},
		{name: "unread never widens personal", p: unread, q: mineOnly, want: false},
		{name: "whole widens unread", p: whole30, q: unread, want: true},
		{name: "personal widens unread", p: mineOnly, q: unread, want: true},
		{name: "whole widens personal even with fewer days", p: ReadPlan{Read: true, Whole: true, Days: 7}, q: both, want: true},
		{name: "whole same days does not widen whole", p: whole30, q: whole30, want: false},
		{name: "whole fewer days does not widen whole", p: whole30, q: whole90, want: false},
		{name: "whole more days widens whole", p: whole90, q: whole30, want: true},
		{name: "personal within whole horizon does not widen whole", p: both, q: whole90, want: false},
		{name: "personal beyond whole horizon widens whole", p: ReadPlan{Read: true, Personal: true, Mine: true, Days: 120}, q: whole90, want: true},
		{name: "adding mine widens mention-only", p: both, q: mentionOnly, want: true},
		{name: "adding mentions widens mine-only", p: both, q: mineOnly, want: true},
		{name: "dropping mentions does not widen both", p: mineOnly, q: both, want: false},
		{name: "dropping mine does not widen both", p: mentionOnly, q: both, want: false},
		{name: "larger mine context widens when mine enabled", p: ReadPlan{Read: true, Personal: true, Mine: true, Context: 10, Days: 30}, q: mineOnly, want: true},
		{name: "smaller mine context does not widen", p: ReadPlan{Read: true, Personal: true, Mine: true, Context: 2, Days: 30}, q: mineOnly, want: false},
		{name: "mine context ignored when mine disabled", p: ReadPlan{Read: true, Personal: true, Mentions: true, Context: 99, MentionContext: 2, Days: 30}, q: mentionOnly, want: false},
		{name: "larger mention context widens when mentions enabled", p: ReadPlan{Read: true, Personal: true, Mentions: true, MentionContext: 5, Days: 30}, q: mentionOnly, want: true},
		{name: "smaller mention context does not widen", p: ReadPlan{Read: true, Personal: true, Mentions: true, MentionContext: 1, Days: 30}, q: mentionOnly, want: false},
		{name: "mention context ignored when mentions disabled", p: ReadPlan{Read: true, Personal: true, Mine: true, Context: 5, MentionContext: 99, Days: 30}, q: mineOnly, want: false},
		{name: "disabling bot sender filter widens mentions", p: mentionOnly, q: mentionBotFiltered, want: true},
		{name: "enabling bot sender filter narrows mentions", p: mentionBotFiltered, q: mentionOnly, want: false},
		{name: "toggling bot sender filter does not widen mine-only", p: mineOnly, q: ReadPlan{Read: true, Personal: true, Mine: true, Context: 5, IgnoreBotSenders: true, Days: 30}, want: false},
		{name: "longer horizon widens personal", p: ReadPlan{Read: true, Personal: true, Mine: true, Context: 5, Days: 60}, q: mineOnly, want: true},
		{name: "shorter horizon does not widen personal", p: ReadPlan{Read: true, Personal: true, Mine: true, Context: 5, Days: 15}, q: mineOnly, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.p.Wider(tc.q); got != tc.want {
				t.Fatalf("Wider = %v, want %v\np=%+v\nq=%+v", got, tc.want, tc.p, tc.q)
			}
			// Irreflexivity: no plan is wider than itself.
			if tc.p.Wider(tc.p) {
				t.Fatalf("plan is wider than itself: %+v", tc.p)
			}
		})
	}
}

func TestOmissionLine(t *testing.T) {
	at := time.Date(2026, 12, 5, 14, 30, 0, 0, time.UTC)
	for _, n := range []int{0, 1, 42} {
		msg := OmissionLine(at, n)
		if msg.Type != TypeOmitted {
			t.Fatalf("Type = %q, want %q", msg.Type, TypeOmitted)
		}
		if msg.SenderName != omissionSender {
			t.Fatalf("SenderName = %q, want %q", msg.SenderName, omissionSender)
		}
		if !msg.At.Equal(at) {
			t.Fatalf("At = %v, want %v", msg.At, at)
		}
		wantText := "[……此处省略 " + string(mustMarshal(t, n)) + " 条]"
		if msg.Text != wantText {
			t.Fatalf("Text = %q, want %q", msg.Text, wantText)
		}
	}
}

func TestHistoryStateAndPositionStateJSON(t *testing.T) {
	updatedAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	retryAt := time.Date(2026, 12, 10, 12, 5, 0, 0, time.UTC)
	edgeAt := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	startAt := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	full := HistoryState{
		Connector:        "chat-conn",
		SourceID:         "chat/raw:1",
		Source:           "chat-filed",
		Mode:             HistoryAnchorMode,
		Cursor:           "cur-99",
		Read:             120,
		Written:          45,
		Deferred:         2,
		DeferredReason:   "local_gap",
		DeferredFill:     "local",
		RetryLast:        80,
		Stalls:           1,
		ZeroYieldRetries: 2,
		Retries:          3,
		RetryAt:          retryAt,
		State:            HistoryDeferred,
		LastError:        "local_gap",
		UpdatedAt:        updatedAt,
		Filter: &AnchorFilterState{
			Ring:         []SourceMessage{{ID: "m1", Position: "10", Text: "buffered", At: edgeAt}},
			Older:        3,
			OlderMention: 1,
			Omitted:      14,
			OmittedAt:    edgeAt,
			Windows:      2,
			Kept:         6,
			Read:         20,
			Dropped:      14,
		},
		Positions: &PositionState{
			Anchors: []PositionAnchor{
				{Pos: 100, At: edgeAt, Mine: true},
				{Pos: 200, MentionChecked: true},
			},
			Dropped:     []int64{150, 175},
			Have:        [][2]int64{{95, 105}, {198, 202}},
			Edges:       map[int64]time.Time{95: edgeAt},
			WindowsDone: true,
			Fallback:    []int{2026, 2025},
			Year:        2026,
			Start:       startAt,
			Probed:      true,
		},
		Plan: &ReadPlan{
			Read:             true,
			Personal:         true,
			Mine:             true,
			Mentions:         true,
			Context:          5,
			MentionContext:   2,
			IgnoreBotSenders: true,
			Days:             180,
		},
	}

	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var decoded HistoryState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, full) {
		t.Fatalf("HistoryState round-trip mismatch:\n got %+v\nwant %+v", decoded, full)
	}

	// Zero timestamps and optional sub-objects are omitted for compact on-disk checkpoints.
	minimal := HistoryState{
		Mode:      HistoryFull,
		State:     HistoryRunning,
		UpdatedAt: updatedAt,
		Filter:    &AnchorFilterState{Older: 2},
		Positions: &PositionState{Anchors: []PositionAnchor{{Pos: 5}}},
	}
	minRaw, err := json.Marshal(minimal)
	if err != nil {
		t.Fatal(err)
	}
	s := string(minRaw)
	for _, omitted := range []string{"retry_at", "omitted_at", `"start"`, `"at"`, "plan", "older_mention", "zero_yield_retries", "dropped"} {
		if strings.Contains(s, omitted) {
			t.Fatalf("minimal checkpoint unexpectedly serialized %q: %s", omitted, s)
		}
	}

	// Legacy checkpoint JSON without newer optional fields decodes cleanly.
	var legacy HistoryState
	if err := json.Unmarshal([]byte(`{"mode":"anchor","state":"running","filter":{"older":4},"plan":{"read":true,"personal":true,"mentions":true,"days":30}}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Filter == nil || legacy.Filter.Older != 4 || legacy.Filter.OlderMention != 0 {
		t.Fatalf("legacy filter = %+v", legacy.Filter)
	}
	if legacy.Plan == nil || legacy.Plan.IgnoreBotSenders || legacy.Plan.MentionContext != 0 {
		t.Fatalf("legacy plan = %+v", legacy.Plan)
	}
}

func TestCheckpointSentinelsAndConstants(t *testing.T) {
	if SearchIndexDir != ".search" {
		t.Fatalf("SearchIndexDir = %q, want .search", SearchIndexDir)
	}
	sentinels := []error{
		ErrHistoryNotApproved,
		ErrHistoryReadChanged,
		ErrHistorySelectionUnavailable,
		ErrReadOnly,
		ErrSelection,
		ErrDownloadAborted,
	}
	for i, a := range sentinels {
		if a == nil {
			t.Fatalf("sentinel %d is nil", i)
		}
		for j := i + 1; j < len(sentinels); j++ {
			if errors.Is(a, sentinels[j]) {
				t.Fatalf("sentinels %d and %d unexpectedly match: %v / %v", i, j, a, sentinels[j])
			}
		}
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
