package history

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestHistoryQueryCheckClampedAndBounded(t *testing.T) {
	cases := []struct {
		name  string
		query HistoryQuery
		valid bool
	}{
		{name: "newest page", query: HistoryQuery{Chat: "c1"}, valid: true},
		{name: "before cursor", query: HistoryQuery{Chat: "c1", Before: "10", Limit: 50}, valid: true},
		{name: "after cursor", query: HistoryQuery{Chat: "c1", After: "10"}, valid: true},
		{name: "around cursor", query: HistoryQuery{Chat: "c1", Around: "10", Limit: 500}, valid: true},
		{name: "missing chat", query: HistoryQuery{Before: "10"}, valid: false},
		{name: "before and after", query: HistoryQuery{Chat: "c1", Before: "10", After: "20"}, valid: false},
		{name: "before and around", query: HistoryQuery{Chat: "c1", Before: "10", Around: "20"}, valid: false},
		{name: "after and around", query: HistoryQuery{Chat: "c1", After: "10", Around: "20"}, valid: false},
		{name: "all three cursors", query: HistoryQuery{Chat: "c1", Before: "1", After: "2", Around: "3"}, valid: false},
		{name: "negative limit", query: HistoryQuery{Chat: "c1", Limit: -1}, valid: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.query.Check()
			if (err == nil) != tc.valid {
				t.Fatalf("Check(%+v) = %v, want valid=%v", tc.query, err, tc.valid)
			}
			if err != nil && !errors.Is(err, ErrQuery) {
				t.Fatalf("Check(%+v) error %v does not wrap ErrQuery", tc.query, err)
			}
		})
	}

	orig := HistoryQuery{Chat: "c1", Limit: 350}
	clamped := orig.Clamped()
	if clamped.Limit != HistoryMost || orig.Limit != 350 {
		t.Fatalf("Clamped = %+v (orig = %+v), want limit %d", clamped, orig, HistoryMost)
	}
	if q := (HistoryQuery{Chat: "c1", Limit: 0}).Clamped(); q.Limit != 0 {
		t.Fatalf("zero limit changed to %d", q.Limit)
	}
	if q := (HistoryQuery{Chat: "c1", Limit: 42}).Clamped(); q.Limit != 42 {
		t.Fatalf("under-cap limit changed to %d", q.Limit)
	}

	for _, tc := range []struct{ req, bound, want int }{
		{0, 250, HistoryMost},
		{10, 20, 10},
		{50, 20, 20},
		{300, 0, HistoryMost},
		{300, -5, HistoryMost},
	} {
		if got := (HistoryQuery{Chat: "c1", Limit: tc.req}).Bounded(tc.bound).Limit; got != tc.want {
			t.Errorf("Bounded(req=%d, bound=%d) = %d, want %d", tc.req, tc.bound, got, tc.want)
		}
	}
}

func TestHistoryAnchorsQueryCheckAndClamped(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)

	cases := []struct {
		name  string
		query HistoryAnchorsQuery
		valid bool
	}{
		{name: "zero query", query: HistoryAnchorsQuery{}, valid: true},
		{name: "only since", query: HistoryAnchorsQuery{Since: t0}, valid: true},
		{name: "only until", query: HistoryAnchorsQuery{Until: t1}, valid: true},
		{name: "equal bounds", query: HistoryAnchorsQuery{Since: t0, Until: t0}, valid: true},
		{name: "ordered bounds", query: HistoryAnchorsQuery{Since: t0, Until: t1, Limit: 100}, valid: true},
		{name: "until before since", query: HistoryAnchorsQuery{Since: t1, Until: t0}, valid: false},
		{name: "negative limit", query: HistoryAnchorsQuery{Since: t0, Limit: -1}, valid: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.query.Check()
			if (err == nil) != tc.valid {
				t.Fatalf("Check(%+v) = %v, want valid=%v", tc.query, err, tc.valid)
			}
			if err != nil && !errors.Is(err, ErrQuery) {
				t.Fatalf("Check(%+v) error %v does not wrap ErrQuery", tc.query, err)
			}
		})
	}

	if q := (HistoryAnchorsQuery{Limit: 999}).Clamped(); q.Limit != HistoryMost {
		t.Fatalf("Clamped limit = %d, want %d", q.Limit, HistoryMost)
	}
	if q := (HistoryAnchorsQuery{Limit: 0}).Clamped(); q.Limit != 0 {
		t.Fatalf("Clamped zero limit = %d, want 0", q.Limit)
	}
}

func TestHistoryPageAtStart(t *testing.T) {
	msgs := []SourceMessage{{ID: "m1", Position: "1"}}
	cases := []struct {
		name string
		page HistoryPage
		want bool
	}{
		{name: "empty page more false", page: HistoryPage{}, want: true},
		{name: "messages with more false", page: HistoryPage{Messages: msgs}, want: true},
		{name: "messages with older but more false", page: HistoryPage{Messages: msgs, Older: "0", More: false}, want: true},
		{name: "empty page more true no older cursor", page: HistoryPage{More: true}, want: true},
		{name: "empty page more true with older cursor", page: HistoryPage{More: true, Older: "5"}, want: false},
		{name: "messages with more true no older cursor", page: HistoryPage{Messages: msgs, More: true}, want: false},
		{name: "messages with more true and older cursor", page: HistoryPage{Messages: msgs, Older: "0", More: true}, want: false},
		{name: "paced empty page", page: HistoryPage{Pace: &Pace{RetryAfterMS: 5000}}, want: false},
		{name: "stopped page", page: HistoryPage{Pace: &Pace{Stop: true, Reason: "expired"}}, want: false},
		{name: "unreadable empty page", page: HistoryPage{Unreadable: true}, want: false},
		{name: "deferred empty page", page: HistoryPage{Deferred: true, DeferredReason: "local_gap"}, want: false},
		{name: "deferred retry page", page: HistoryPage{Deferred: true, Retry: true, Remaining: 4}, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.page.AtStart(); got != tc.want {
				t.Fatalf("AtStart() = %v, want %v (page=%+v)", got, tc.want, tc.page)
			}
		})
	}
}

func TestHistoryPageAdvances(t *testing.T) {
	cases := []struct {
		name  string
		page  HistoryPage
		query HistoryQuery
		want  bool
	}{
		{
			name:  "backward empty page advances to new older cursor",
			page:  HistoryPage{More: true, Older: "40"},
			query: HistoryQuery{Chat: "c1", Before: "50"},
			want:  true,
		},
		{
			name:  "initial query backward empty page advances with older cursor",
			page:  HistoryPage{More: true, Older: "40"},
			query: HistoryQuery{Chat: "c1"},
			want:  true,
		},
		{
			name:  "backward stuck on same older cursor",
			page:  HistoryPage{More: true, Older: "50"},
			query: HistoryQuery{Chat: "c1", Before: "50"},
			want:  false,
		},
		{
			name:  "backward missing older cursor",
			page:  HistoryPage{More: true},
			query: HistoryQuery{Chat: "c1", Before: "50"},
			want:  false,
		},
		{
			name:  "backward more false cannot advance",
			page:  HistoryPage{More: false, Older: "40"},
			query: HistoryQuery{Chat: "c1", Before: "50"},
			want:  false,
		},
		{
			name:  "forward empty page advances with new newer cursor even when more false",
			page:  HistoryPage{More: false, Newer: "60"},
			query: HistoryQuery{Chat: "c1", After: "50"},
			want:  true,
		},
		{
			name:  "forward stuck on same newer cursor",
			page:  HistoryPage{More: true, Newer: "50"},
			query: HistoryQuery{Chat: "c1", After: "50"},
			want:  false,
		},
		{
			name:  "forward missing newer cursor",
			page:  HistoryPage{More: true, Older: "40"},
			query: HistoryQuery{Chat: "c1", After: "50"},
			want:  false,
		},
		{
			name:  "around query never advances",
			page:  HistoryPage{More: true, Older: "40", Newer: "60"},
			query: HistoryQuery{Chat: "c1", Around: "50"},
			want:  false,
		},
		{
			name:  "non-empty messages never treated as empty advance",
			page:  HistoryPage{Messages: []SourceMessage{{ID: "m1"}}, More: true, Older: "40"},
			query: HistoryQuery{Chat: "c1", Before: "50"},
			want:  false,
		},
		{
			name:  "paced page never advances",
			page:  HistoryPage{More: true, Older: "40", Pace: &Pace{RetryAfterMS: 1000}},
			query: HistoryQuery{Chat: "c1", Before: "50"},
			want:  false,
		},
		{
			name:  "unreadable page never advances",
			page:  HistoryPage{More: true, Older: "40", Unreadable: true},
			query: HistoryQuery{Chat: "c1", Before: "50"},
			want:  false,
		},
		{
			name:  "deferred local_gap cannot advance",
			page:  HistoryPage{More: true, Older: "40", Deferred: true, DeferredReason: "local_gap"},
			query: HistoryQuery{Chat: "c1", Before: "50"},
			want:  false,
		},
		{
			name:  "deferred empty reason cannot advance",
			page:  HistoryPage{More: true, Older: "40", Deferred: true},
			query: HistoryQuery{Chat: "c1", Before: "50"},
			want:  false,
		},
		{
			name:  "deferred history_cursor_unknown without retry advances backward",
			page:  HistoryPage{More: true, Older: "40", Deferred: true, DeferredReason: "history_cursor_unknown"},
			query: HistoryQuery{Chat: "c1", Before: "50"},
			want:  true,
		},
		{
			name:  "deferred history_cursor_unknown without retry advances forward",
			page:  HistoryPage{Newer: "60", Deferred: true, DeferredReason: "history_cursor_unknown"},
			query: HistoryQuery{Chat: "c1", After: "50"},
			want:  true,
		},
		{
			name:  "deferred history_cursor_unknown with retry keeps checkpoint",
			page:  HistoryPage{More: true, Older: "40", Deferred: true, DeferredReason: "history_cursor_unknown", Retry: true},
			query: HistoryQuery{Chat: "c1", Before: "50"},
			want:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.page.Advances(tc.query); got != tc.want {
				t.Fatalf("Advances(%+v) = %v, want %v (page=%+v)", tc.query, got, tc.want, tc.page)
			}
		})
	}
}

func TestPageTypesJSONRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	lo, hi := int64(0), int64(120)

	chat := HistoryChat{
		ID:        "chat-1",
		Name:      "Engineering",
		Kind:      "group",
		Muted:     true,
		Collapsed: true,
		Done:      true,
		Bot:       false,
		Estimate:  4200,
		Source:    "feed-a",
	}
	roundTripPageJSON(t, chat)

	// Zero ProvenLo pointer must serialize as 0 rather than being omitted like nil.
	page := HistoryPage{
		LocalOnly:            true,
		Messages:             []SourceMessage{{ID: "m1", Position: "10", At: at, Text: "hi"}},
		Older:                "9",
		Newer:                "11",
		More:                 true,
		Unreadable:           false,
		CachedAnchorsAllowed: true,
		Deferred:             true,
		DeferredReason:       "history_around_incomplete",
		Fill:                 "local",
		Retry:                true,
		Remaining:            15,
		ProvenLo:             &lo,
		ProvenHi:             &hi,
		Pace:                 &Pace{RetryAfterMS: 2000, Stop: false, Reason: "slow down"},
	}
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"proven_lo":0`) || !strings.Contains(string(raw), `"proven_hi":120`) {
		t.Fatalf("zero ProvenLo or ProvenHi missing from JSON: %s", raw)
	}
	roundTripPageJSON(t, page)

	// Omitted time fields on HistoryAnchorsQuery stay out of JSON.
	emptyAnchorQ, err := json.Marshal(HistoryAnchorsQuery{Chat: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if string(emptyAnchorQ) != `{"chat":"c1"}` {
		t.Fatalf("HistoryAnchorsQuery = %s, want {\"chat\":\"c1\"}", emptyAnchorQ)
	}
	roundTripPageJSON(t, HistoryAnchorsQuery{
		Chat:   "c1",
		Since:  at,
		Until:  at.Add(2 * time.Hour),
		Cursor: "next-1",
		Limit:  50,
		Fill:   "local",
	})

	hit := SourceMessage{ID: "m9", Position: "9", At: at, Mentioned: true, Text: "ping"}
	roundTripPageJSON(t, HistoryAnchors{
		MonotonicOrder: "desc",
		Anchors: []HistoryAnchor{
			{Chat: "c1", Source: "feed-a", Position: "9", At: at, Mine: false, Mention: true, Message: &hit},
			{Chat: "c2", Position: "2", Mine: true},
		},
		Next: "n2",
		More: true,
		Fill: "local",
		Pace: &Pace{RetryAfterMS: 500},
	})
}

func roundTripPageJSON[T any](t *testing.T, v T) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("Marshal(%T): %v", v, err)
	}
	var back T
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("Unmarshal(%T): %v", v, err)
	}
	if !reflect.DeepEqual(back, v) {
		t.Fatalf("round-trip %T mismatch:\n got %+v\nwant %+v", v, back, v)
	}
}
