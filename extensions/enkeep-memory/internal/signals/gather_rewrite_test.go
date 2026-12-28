package signals

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
)

type rewriteHub struct {
	hubapi.None
	sessions []hubapi.Session
	items    []hubapi.Item
	history  string
	queries  []hubapi.ItemsQuery
	onItems  func(session string) error
}

func (h *rewriteHub) Sessions(context.Context, time.Time) ([]hubapi.Session, error) {
	return h.sessions, nil
}

func (h *rewriteHub) ItemsPaged(_ context.Context, _, session string, q hubapi.ItemsQuery) (hubapi.ItemsPage, error) {
	h.queries = append(h.queries, q)
	if h.onItems != nil {
		if err := h.onItems(session); err != nil {
			return hubapi.ItemsPage{}, err
		}
	}
	var out []hubapi.Item
	for _, it := range h.items {
		if it.Seq > q.After {
			out = append(out, it)
		}
	}
	return hubapi.ItemsPage{
		Items:    hubapi.FoldWork(out, true),
		RawBytes: 100 * len(out),
		History:  h.history,
	}, nil
}

// When a session's transcript is rewritten shorter (new or empty history), signals rereads from seq 0
// and resets sd.Read[ref] to the new transcript's last seq instead of retaining the old out-of-range seq.
func TestGatherRewriteShortenedResetsSignalsCursor(t *testing.T) {
	day1 := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	const ref = "agents/m1/s1"

	var initial []hubapi.Item
	for i := 1; i <= 100; i++ {
		initial = append(initial, hubapi.Item{Seq: i, At: day1, Kind: kUser, Text: "day1"})
	}

	for _, next := range []string{"v2", ""} {
		t.Run("standalone_history_"+next, func(t *testing.T) {
			h := &rewriteHub{
				sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: day1, Updated: day1.Add(time.Hour)}},
				items:    initial,
				history:  "v1",
			}
			cache := sources.NewItemsCache()
			sd := &side{Read: map[string]Cursor{}}
			o := Options{Hub: h, Items: cache, Loc: time.UTC}

			if _, err := gather(context.Background(), o, "2026-11-03", sd); err != nil {
				t.Fatal(err)
			}
			if got := sd.Read[ref]; got != (Cursor{Seq: 100, Day: "2026-11-03"}) {
				t.Fatalf("day1 cursor = %+v, want {Seq:100 Day:2026-11-03}", got)
			}

			h.history = next
			h.sessions = []hubapi.Session{{Machine: "m1", ID: "s1", Started: day1, Updated: day2.Add(time.Hour)}}
			h.items = []hubapi.Item{
				{Seq: 1, At: day2, Kind: kUser, Text: "rewritten-signal"},
				{Seq: 2, At: day2.Add(time.Minute), Kind: kAgent, Text: "ack"},
			}
			g, err := gather(context.Background(), o, "2026-11-04", sd)
			if err != nil {
				t.Fatal(err)
			}
			sess := g.session(ref)
			if sess == nil || len(sess.Items) != 2 || sess.Items[0].Text != "rewritten-signal" {
				t.Fatalf("day2 gathered session = %+v", sess)
			}
			if got := sd.Read[ref]; got != (Cursor{Seq: 2, Day: "2026-11-04"}) {
				t.Fatalf("day2 cursor = %+v, want {Seq:2 Day:2026-11-04}", got)
			}
		})
	}

	t.Run("shared_with_daily_pass", func(t *testing.T) {
		h := &rewriteHub{
			sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: day1, Updated: day1.Add(time.Hour)}},
			items:    initial,
			history:  "v1",
		}
		cache := sources.NewItemsCache()
		sd := &side{Read: map[string]Cursor{ref: {Seq: 100, Day: "2026-11-03"}}}
		if _, err := cache.Read(context.Background(), h, sources.ItemsRead{
			By: sources.ReadDaily, Machine: "m1", Session: "s1", Updated: day1.Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}

		h.history = "v2"
		updated2 := day2.Add(time.Hour)
		h.sessions = []hubapi.Session{{Machine: "m1", ID: "s1", Started: day1, Updated: updated2}}
		h.items = []hubapi.Item{
			{Seq: 1, At: day2, Kind: kUser, Text: "rewritten-shared"},
			{Seq: 2, At: day2.Add(time.Minute), Kind: kAgent, Text: "ack"},
		}
		// Daily pass observes the rewrite first and caches the shortened transcript.
		if _, err := cache.Read(context.Background(), h, sources.ItemsRead{
			By: sources.ReadDaily, Machine: "m1", Session: "s1", Updated: updated2, After: 100, Cursor: "100|2026-11-03",
		}); err != nil {
			t.Fatal(err)
		}
		readsBeforeSignals := len(h.queries)

		// Same-pass signals still holds old cursor 100: it must reuse the daily cache without extra RPCs
		// and reset sd.Read[ref] to Seq 2 rather than filtering items out or keeping Seq 100.
		g, err := gather(context.Background(), Options{Hub: h, Items: cache, Loc: time.UTC}, "2026-11-04", sd)
		if err != nil {
			t.Fatal(err)
		}
		if len(h.queries) != readsBeforeSignals {
			t.Fatalf("expected zero hub reads for same-pass signals, got %d extra", len(h.queries)-readsBeforeSignals)
		}
		sess := g.session(ref)
		if sess == nil || len(sess.Items) != 2 || sess.Items[0].Text != "rewritten-shared" {
			t.Fatalf("shared day2 gathered session = %+v", sess)
		}
		if got := sd.Read[ref]; got != (Cursor{Seq: 2, Day: "2026-11-04"}) {
			t.Fatalf("shared day2 cursor = %+v, want {Seq:2 Day:2026-11-04}", got)
		}
	})
}

// If a signals gather is cancelled after reading a rewritten session (consuming maskSignals on the cache)
// and before committing sd.Read, retrying gather must still receive Rewritten: true and reset sd.Read[ref].
func TestGatherSignalsRetryAfterCancelledPassResetsCursor(t *testing.T) {
	day1 := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	const ref1 = "agents/m1/s1"

	var initial []hubapi.Item
	for i := 1; i <= 100; i++ {
		initial = append(initial, hubapi.Item{Seq: i, At: day1, Kind: kUser, Text: "day1"})
	}
	updated2 := day2.Add(time.Hour)
	h := &rewriteHub{
		sessions: []hubapi.Session{
			{Machine: "m1", ID: "s1", Started: day1, Updated: updated2},
			{Machine: "m1", ID: "s2", Started: day2, Updated: updated2},
		},
		items:   initial,
		history: "v1",
	}
	cache := sources.NewItemsCache()
	if _, err := cache.Read(context.Background(), h, sources.ItemsRead{
		By: sources.ReadDaily, Machine: "m1", Session: "s1", Updated: day1.Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	// Daily pass detects the rewrite on s1 first.
	h.history = "v2"
	h.items = []hubapi.Item{
		{Seq: 1, At: day2, Kind: kUser, Text: "rewritten-retry"},
		{Seq: 2, At: day2.Add(time.Minute), Kind: kAgent, Text: "ack"},
	}
	if _, err := cache.Read(context.Background(), h, sources.ItemsRead{
		By: sources.ReadDaily, Machine: "m1", Session: "s1", Updated: updated2, After: 100, Cursor: "100|2026-11-03",
	}); err != nil {
		t.Fatal(err)
	}

	// First gather reads s1 from cache (clearing maskSignals) then gets cancelled while reading s2,
	// so the caller discards its uncommitted side state and retries with the old cursor Seq: 100.
	ctx1, cancel := context.WithCancel(context.Background())
	h.onItems = func(session string) error {
		if session == "s2" {
			cancel()
			return context.Canceled
		}
		return nil
	}
	abortedSD := &side{Read: map[string]Cursor{ref1: {Seq: 100, Day: "2026-11-03"}}}
	if _, err := gather(ctx1, Options{Hub: h, Items: cache, Loc: time.UTC}, "2026-11-04", abortedSD); err == nil {
		t.Fatalf("expected cancelled first gather to return error")
	}
	if got := abortedSD.Read[ref1]; got != (Cursor{Seq: 2, Day: "2026-11-04"}) {
		t.Fatalf("expected s1 to be read and consume maskSignals before cancellation, got %+v", got)
	}

	// Retry gather with the pre-abort cursor Seq: 100.
	h.onItems = nil
	sd := &side{Read: map[string]Cursor{ref1: {Seq: 100, Day: "2026-11-03"}}}
	g, err := gather(context.Background(), Options{Hub: h, Items: cache, Loc: time.UTC}, "2026-11-04", sd)
	if err != nil {
		t.Fatal(err)
	}
	sess := g.session(ref1)
	if sess == nil || len(sess.Items) != 2 || sess.Items[0].Text != "rewritten-retry" {
		t.Fatalf("retried gathered session = %+v", sess)
	}
	if got := sd.Read[ref1]; got != (Cursor{Seq: 2, Day: "2026-11-04"}) {
		t.Fatalf("retried cursor = %+v, want {Seq:2 Day:2026-11-04}", got)
	}
}

// Cold-cache gather (e.g. after restart or cache eviction) detects shortened rewrites via CursorSeq both
// when c.Seq > contextSeqs and when c.Seq <= contextSeqs (without an extra After:0 fetch), while normal
// sessions ending in folded work at c.Seq are not misclassified as rewritten.
func TestGatherColdCacheShortenedRewriteResetsSignalsCursor(t *testing.T) {
	day1 := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	const ref = "agents/m1/s1"

	t.Run("c_seq_100_shortened_to_2", func(t *testing.T) {
		h := &rewriteHub{
			sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: day1, Updated: day2.Add(time.Hour)}},
			items: []hubapi.Item{
				{Seq: 1, At: day2, Kind: kUser, Text: "cold-rewritten-100"},
				{Seq: 2, At: day2.Add(time.Minute), Kind: kAgent, Text: "ack"},
			},
			history: "v2",
		}
		sd := &side{Read: map[string]Cursor{ref: {Seq: 100, Day: "2026-11-03"}}}
		g, err := gather(context.Background(), Options{Hub: h, Items: sources.NewItemsCache(), Loc: time.UTC}, "2026-11-04", sd)
		if err != nil {
			t.Fatal(err)
		}
		sess := g.session(ref)
		if sess == nil || len(sess.Items) != 2 || sess.Items[0].Text != "cold-rewritten-100" {
			t.Fatalf("cold gathered session = %+v", sess)
		}
		if got := sd.Read[ref]; got != (Cursor{Seq: 2, Day: "2026-11-04"}) {
			t.Fatalf("cold cursor = %+v, want {Seq:2 Day:2026-11-04}", got)
		}
		if len(h.queries) != 2 || h.queries[0] != (hubapi.ItemsQuery{Fold: true, After: 100 - contextSeqs}) || h.queries[1] != (hubapi.ItemsQuery{Fold: true}) {
			t.Fatalf("queries = %+v, want After:%d then After:0", h.queries, 100-contextSeqs)
		}
	})

	t.Run("c_seq_50_le_context_shortened_to_2", func(t *testing.T) {
		h := &rewriteHub{
			sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: day1, Updated: day2.Add(time.Hour)}},
			items: []hubapi.Item{
				{Seq: 1, At: day2, Kind: kUser, Text: "cold-rewritten-50"},
				{Seq: 2, At: day2.Add(time.Minute), Kind: kAgent, Text: "ack"},
			},
			history: "v2",
		}
		sd := &side{Read: map[string]Cursor{ref: {Seq: 50, Day: "2026-11-03"}}}
		g, err := gather(context.Background(), Options{Hub: h, Items: sources.NewItemsCache(), Loc: time.UTC}, "2026-11-04", sd)
		if err != nil {
			t.Fatal(err)
		}
		sess := g.session(ref)
		if sess == nil || len(sess.Items) != 2 || sess.Items[0].Text != "cold-rewritten-50" {
			t.Fatalf("cold gathered session = %+v", sess)
		}
		if got := sd.Read[ref]; got != (Cursor{Seq: 2, Day: "2026-11-04"}) {
			t.Fatalf("cold cursor = %+v, want {Seq:2 Day:2026-11-04}", got)
		}
		if len(h.queries) != 1 || h.queries[0] != (hubapi.ItemsQuery{Fold: true}) {
			t.Fatalf("queries = %+v, want single zero-after query", h.queries)
		}
	})

	t.Run("c_seq_100_normal_folded_tail_not_rewritten", func(t *testing.T) {
		h := &rewriteHub{
			sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: day1, Updated: day2.Add(time.Hour)}},
			items: []hubapi.Item{
				{Seq: 1, At: day1, Kind: kUser, Text: "start"},
				{Seq: 99, At: day1, Kind: kToolUse, Tool: "Bash", Text: "run", Call: "a"},
				{Seq: 100, At: day1, Kind: kToolResult, Tool: "Bash", Text: "ok", Call: "a"},
			},
			history: "v1",
		}
		sd := &side{Read: map[string]Cursor{ref: {Seq: 100, Day: "2026-11-03"}}}
		if _, err := gather(context.Background(), Options{Hub: h, Items: sources.NewItemsCache(), Loc: time.UTC}, "2026-11-04", sd); err != nil {
			t.Fatal(err)
		}
		if len(h.queries) != 1 || h.queries[0] != (hubapi.ItemsQuery{Fold: true, After: 100 - contextSeqs}) {
			t.Fatalf("queries = %+v, want single context query", h.queries)
		}
		if got := sd.Read[ref]; got != (Cursor{Seq: 100, Day: "2026-11-04"}) {
			t.Fatalf("normal cursor = %+v, want {Seq:100 Day:2026-11-04}", got)
		}
	})
}

// Retrying gather after cancellation still resets sd.Read[ref] even when the rewritten transcript length
// is >= q.After (c.Seq=100 -> 50 items, q.After=40) or when q.After == 0 (c.Seq=50 -> 20 items).
func TestGatherSignalsRetryAfterCancelledPassPreservesStaleCursor(t *testing.T) {
	day1 := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	const ref1 = "agents/m1/s1"

	makeItems := func(n int, atTime time.Time, text string) []hubapi.Item {
		out := make([]hubapi.Item, 0, n)
		for i := 1; i <= n; i++ {
			out = append(out, hubapi.Item{Seq: i, At: atTime, Kind: kUser, Text: text})
		}
		return out
	}

	for _, tc := range []struct {
		name        string
		initialSeq  int
		rewrittenTo int
		dailyCursor string
	}{
		{name: "seq_100_rewritten_to_50_ge_after_40", initialSeq: 100, rewrittenTo: 50, dailyCursor: "100|2026-11-03"},
		{name: "seq_50_rewritten_to_20_after_zero", initialSeq: 50, rewrittenTo: 20, dailyCursor: "50|2026-11-03"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updated2 := day2.Add(time.Hour)
			h := &rewriteHub{
				sessions: []hubapi.Session{
					{Machine: "m1", ID: "s1", Started: day1, Updated: updated2},
					{Machine: "m1", ID: "s2", Started: day2, Updated: updated2},
				},
				items:   makeItems(tc.initialSeq, day1, "day1"),
				history: "v1",
			}
			cache := sources.NewItemsCache()
			if _, err := cache.Read(context.Background(), h, sources.ItemsRead{
				By: sources.ReadDaily, Machine: "m1", Session: "s1", Updated: day1.Add(time.Hour),
			}); err != nil {
				t.Fatal(err)
			}

			h.history = "v2"
			h.items = makeItems(tc.rewrittenTo, day2, "rewritten")
			if _, err := cache.Read(context.Background(), h, sources.ItemsRead{
				By: sources.ReadDaily, Machine: "m1", Session: "s1", Updated: updated2, After: tc.initialSeq, Cursor: tc.dailyCursor,
			}); err != nil {
				t.Fatal(err)
			}

			ctx1, cancel := context.WithCancel(context.Background())
			h.onItems = func(session string) error {
				if session == "s2" {
					cancel()
					return context.Canceled
				}
				return nil
			}
			abortedSD := &side{Read: map[string]Cursor{ref1: {Seq: tc.initialSeq, Day: "2026-11-03"}}}
			if _, err := gather(ctx1, Options{Hub: h, Items: cache, Loc: time.UTC}, "2026-11-04", abortedSD); err == nil {
				t.Fatalf("expected cancelled first gather to return error")
			}
			if got := abortedSD.Read[ref1]; got != (Cursor{Seq: tc.rewrittenTo, Day: "2026-11-04"}) {
				t.Fatalf("aborted s1 cursor = %+v, want {Seq:%d Day:2026-11-04}", got, tc.rewrittenTo)
			}

			h.onItems = nil
			sd := &side{Read: map[string]Cursor{ref1: {Seq: tc.initialSeq, Day: "2026-11-03"}}}
			g, err := gather(context.Background(), Options{Hub: h, Items: cache, Loc: time.UTC}, "2026-11-04", sd)
			if err != nil {
				t.Fatal(err)
			}
			sess := g.session(ref1)
			if sess == nil || len(sess.Items) != tc.rewrittenTo {
				t.Fatalf("retried gathered session = %+v, want len %d", sess, tc.rewrittenTo)
			}
			if got := sd.Read[ref1]; got != (Cursor{Seq: tc.rewrittenTo, Day: "2026-11-04"}) {
				t.Fatalf("retried cursor = %+v, want {Seq:%d Day:2026-11-04}", got, tc.rewrittenTo)
			}
		})
	}
}

// Same-day signals rereads (c.Day == day) populate CursorSeq and Cursor even though After is 0, so a cold-cache
// shortened rewrite resets sd.Read[ref] and committing a same-day rewrite ending at the exact same seq clears
// the stale cursor marker without looping on Rewritten.
func TestGatherSameDayColdCacheShortenedAndSameSeqCommit(t *testing.T) {
	day := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	const ref = "agents/m1/s1"

	t.Run("same_day_cold_cache_shortened_resets_cursor", func(t *testing.T) {
		h := &rewriteHub{
			sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: day, Updated: day.Add(time.Hour)}},
			items: []hubapi.Item{
				{Seq: 1, At: day, Kind: kUser, Text: "short-same-day"},
				{Seq: 2, At: day.Add(time.Minute), Kind: kAgent, Text: "ack"},
			},
			history: "v2",
		}
		sd := &side{Read: map[string]Cursor{ref: {Seq: 100, Day: "2026-11-04"}}}
		g, err := gather(context.Background(), Options{Hub: h, Items: sources.NewItemsCache(), Loc: time.UTC}, "2026-11-04", sd)
		if err != nil {
			t.Fatal(err)
		}
		sess := g.session(ref)
		if sess == nil || len(sess.Items) != 2 || sess.Items[0].Text != "short-same-day" {
			t.Fatalf("same-day cold gathered session = %+v", sess)
		}
		if got := sd.Read[ref]; got != (Cursor{Seq: 2, Day: "2026-11-04"}) {
			t.Fatalf("same-day cold cursor = %+v, want {Seq:2 Day:2026-11-04}", got)
		}
		if len(h.queries) != 1 || h.queries[0] != (hubapi.ItemsQuery{Fold: true}) {
			t.Fatalf("queries = %+v, want single zero-after query", h.queries)
		}
	})

	t.Run("same_day_same_seq_commit_clears_stale_cursor", func(t *testing.T) {
		makeItems := func(n int, text string) []hubapi.Item {
			out := make([]hubapi.Item, 0, n)
			for i := 1; i <= n; i++ {
				out = append(out, hubapi.Item{Seq: i, At: day.Add(time.Duration(i) * time.Minute), Kind: kUser, Text: text})
			}
			return out
		}
		h := &rewriteHub{
			sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: day, Updated: day.Add(time.Hour)}},
			items:    makeItems(5, "v1"),
			history:  "v1",
		}
		cache := sources.NewItemsCache()
		sd := &side{Read: map[string]Cursor{}}
		if _, err := gather(context.Background(), Options{Hub: h, Items: cache, Loc: time.UTC}, "2026-11-04", sd); err != nil {
			t.Fatal(err)
		}
		if got := sd.Read[ref]; got != (Cursor{Seq: 5, Day: "2026-11-04"}) {
			t.Fatalf("initial cursor = %+v, want {Seq:5 Day:2026-11-04}", got)
		}

		// Same-day rewrite ending at the exact same seq 5.
		h.history = "v2"
		h.items = makeItems(5, "v2")
		h.sessions[0].Updated = day.Add(2 * time.Hour)
		g, err := gather(context.Background(), Options{Hub: h, Items: cache, Loc: time.UTC}, "2026-11-04", sd)
		if err != nil {
			t.Fatal(err)
		}
		if got := sd.Read[ref]; got != (Cursor{Seq: 5, Day: "2026-11-04"}) {
			t.Fatalf("rewritten cursor = %+v, want {Seq:5 Day:2026-11-04}", got)
		}
		// Commit the rewrite (same call signals.Run makes after sd.save succeeds).
		g.commitRewrites(cache)

		v, err := cache.Read(context.Background(), h, sources.ItemsRead{
			By:        sources.ReadSignals,
			Machine:   "m1",
			Session:   "s1",
			Updated:   day.Add(3 * time.Hour),
			After:     0,
			CursorSeq: 5,
			Cursor:    "sig:5|2026-11-04",
		})
		if err != nil {
			t.Fatal(err)
		}
		if v.Rewritten {
			t.Fatalf("post-commit ReadSignals looped on same-seq cursor: %+v", v)
		}
	})
}
