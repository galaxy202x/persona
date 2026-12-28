package sources

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// versionedHub is the placeholder hub answering pages as the hub's node does: with the transcript's version.
type versionedHub struct {
	*hub
	mu      sync.Mutex
	history string
	fail    error
	limit   int    // the most items a read gives, as the page cap does (0: all)
	during  func() // runs once, after the next read has its page and before the reader gets it
}

func (h *versionedHub) ItemsPaged(_ context.Context, _, _ string, q hubapi.ItemsQuery) (hubapi.ItemsPage, error) {
	p, during, err := h.page(q)
	if during != nil {
		during()
	}
	return p, err
}

func (h *versionedHub) page(q hubapi.ItemsQuery) (hubapi.ItemsPage, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.queries = append(h.queries, q)
	during := h.during
	h.during = nil
	if h.fail != nil {
		return hubapi.ItemsPage{}, during, h.fail
	}
	var before, after []hubapi.Item
	truncated := false
	for _, it := range h.items {
		if h.limit > 0 && it.Seq > q.After && len(before)+len(after) == h.limit {
			truncated = true
			break
		}
		switch {
		case it.Seq <= q.After:
		case it.Seq <= q.Split:
			before = append(before, it)
		default:
			after = append(after, it)
		}
	}
	return hubapi.ItemsPage{
		Items:     append(hubapi.FoldWork(before, true), hubapi.FoldWork(after, true)...),
		Truncated: truncated,
		RawBytes:  100 * (len(before) + len(after)),
		History:   h.history,
	}, during, nil
}

func (h *versionedHub) afters() []int {
	var out []int
	for _, q := range h.queries {
		out = append(out, q.After)
	}
	return out
}

func readCache(t *testing.T, c *ItemsCache, h hubapi.Hub, q ItemsRead) ItemsView {
	t.Helper()
	q.Machine, q.Session = "m1", "s1"
	v, err := c.Read(context.Background(), h, q)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A later read asks only for what came after the last one, and gives what one read of the whole session would: the
// work it was in the middle of is one stretch. What a caller does to its items stays with it.
func TestItemsCacheReadsOnlyWhatIsNew(t *testing.T) {
	h := &versionedHub{hub: &hub{items: sessionItems()[:3]}, history: "v1"}
	c := NewItemsCache()
	first := readCache(t, c, h, ItemsRead{By: ReadFast})
	if len(first.Items) != 2 || first.Base != 0 || first.Stats.Reads != 1 || first.Stats.RawBytes != 300 {
		t.Fatalf("first read: %+v", first)
	}
	first.Items[0].Text = "changed by the caller"
	h.items = sessionItems()
	second := readCache(t, c, h, ItemsRead{By: ReadFast})
	if want := hubapi.FoldWork(sessionItems(), true); !reflect.DeepEqual(second.Items, want) {
		t.Fatalf("grown view:\n%+v\nwant\n%+v", second.Items, want)
	}
	if second.Stats.RawBytes != 600 || !reflect.DeepEqual(h.afters(), []int{0, 3}) {
		t.Fatalf("second read: %+v, after_seq %v", second.Stats, h.afters())
	}
}

// Another transcript version, or none, is read from the start again.
func TestItemsCacheHistoryChangeReadsAgain(t *testing.T) {
	for _, next := range []string{"v2", ""} {
		h := &versionedHub{hub: &hub{items: sessionItems()}, history: "v1"}
		c := NewItemsCache()
		readCache(t, c, h, ItemsRead{By: ReadFast})
		h.history = next
		h.items = []hubapi.Item{{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser, Text: "rewritten"}}
		v := readCache(t, c, h, ItemsRead{By: ReadFast})
		if !v.Rewritten || v.Base != 0 || v.After != 0 || len(v.Items) != 1 || v.Items[0].Text != "rewritten" || !reflect.DeepEqual(h.afters(), []int{0, 9, 0}) {
			t.Fatalf("history %q: view %+v, after_seq %v", next, v, h.afters())
		}
	}
}

// A transcript rewrite with a non-zero cursor (changed or vanished history) must reread from seq 0 without Split,
// discard the longer pre-rewrite cache entry, and expose the shorter rewritten items instead of returning empty.
func TestItemsCacheHistoryChangeWithNonZeroCursorRereadsFromZero(t *testing.T) {
	var initial []hubapi.Item
	for i := 1; i <= 100; i++ {
		initial = append(initial, hubapi.Item{Seq: i, At: at(3, 9), Kind: hubapi.KindUser, Text: "before"})
	}
	for _, next := range []string{"v2", ""} {
		for _, by := range []ItemsReader{ReadDaily, ReadFast, ReadSignals} {
			t.Run(string(by)+"_history_"+next, func(t *testing.T) {
				h := &versionedHub{hub: &hub{items: initial}, history: "v1"}
				c := NewItemsCache()
				readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10)})

				h.history = next
				h.items = []hubapi.Item{
					{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "rewritten-1"},
					{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "rewritten-2"},
				}
				after := 100
				cursor := "100|2026-11-03"
				if by == ReadSignals {
					after = 100 - LeadSeqs
					cursor = "sig:100|2026-11-03"
				}
				v := readCache(t, c, h, ItemsRead{By: by, Updated: at(4, 10), After: after, Cursor: cursor})
				if !v.Rewritten || v.Base != 0 || v.After != 0 || len(v.Items) != 2 || v.Items[0].Text != "rewritten-1" || v.Items[1].Text != "rewritten-2" {
					t.Fatalf("rewritten view: %+v", v)
				}
				if want := (hubapi.ItemsQuery{Fold: true}); len(h.queries) != 3 || h.queries[2] != want {
					t.Fatalf("reread query: %+v, want last %+v", h.queries, want)
				}
				if got := c.sessions["m1/s1"]; got == nil || got.top != 2 || got.history != next {
					t.Fatalf("stale cache entry not replaced: %+v", got)
				}
				c.CommitRewrite(by, "m1", "s1", v.RewriteGen, "2|2026-11-04")
				if next != "" {
					h.items = append(h.items, hubapi.Item{Seq: 3, At: at(4, 11), Kind: hubapi.KindUser, Text: "after-rewrite"})
					v2 := readCache(t, c, h, ItemsRead{By: by, Updated: at(4, 11), After: 2, Cursor: "2|2026-11-04"})
					if v2.Rewritten || len(v2.Fresh) != 1 || v2.Fresh[0].Seq != 3 || !reflect.DeepEqual(h.afters(), []int{0, 100, 0, 2}) {
						t.Fatalf("incremental after rewrite: view %+v, after_seq %v", v2, h.afters())
					}
				}
			})
		}
	}
}

// A shortened rewrite observed by one reader propagates cleanly to other readers still carrying pre-rewrite cursors:
// same-pass signals reuse the daily pass's rewritten cache with zero hub RPCs, and a repeated fast read with an
// uncommitted old cursor still reads incrementally without re-triggering Rewritten.
func TestItemsCacheRewriteShortenedPropagatesAcrossReaders(t *testing.T) {
	var initial []hubapi.Item
	for i := 1; i <= 100; i++ {
		initial = append(initial, hubapi.Item{Seq: i, At: at(3, 9), Kind: hubapi.KindUser, Text: "before"})
	}
	t.Run("daily_then_same_pass_signals", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: initial}, history: "v1"}
		c := NewItemsCache()
		readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10)})

		h.history = "v2"
		h.items = []hubapi.Item{
			{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "rewritten-1"},
			{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "rewritten-2"},
		}
		daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), After: 100, Cursor: "100|2026-11-03"})
		if !daily.Rewritten || daily.Base != 0 || daily.After != 0 || len(daily.Items) != 2 {
			t.Fatalf("daily rewrite: %+v", daily)
		}
		sig := readCache(t, c, h, ItemsRead{By: ReadSignals, Updated: at(4, 10), After: 100 - LeadSeqs, Cursor: "sig:100|2026-11-03"})
		if !sig.Rewritten || sig.Base != 0 || sig.After != 0 || sig.Stats.Reads != 0 || len(sig.Items) != 2 || sig.Items[0].Text != "rewritten-1" {
			t.Fatalf("same-pass signals after daily rewrite: %+v", sig)
		}
	})

	t.Run("fast_then_fast_then_daily_then_signals", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: initial}, history: "v1"}
		c := NewItemsCache()
		readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10)})

		h.history = "v2"
		h.items = []hubapi.Item{
			{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "rewritten-1"},
			{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "rewritten-2"},
		}
		fast1 := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 10), After: 100, Cursor: "100|2026-11-03"})
		if !fast1.Rewritten || fast1.RewriteGen == 0 || len(fast1.Items) != 2 {
			t.Fatalf("fast1: %+v", fast1)
		}
		c.CommitRewrite(ReadFast, "m1", "s1", fast1.RewriteGen, "")
		h.items = append(h.items, hubapi.Item{Seq: 3, At: at(4, 11), Kind: hubapi.KindUser, Text: "rewritten-3"})
		fast2 := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 11), After: 100, Cursor: "100|2026-11-03"})
		if fast2.Rewritten || fast2.Base != 0 || fast2.After != 0 || len(fast2.Items) != 3 || !reflect.DeepEqual(h.afters(), []int{0, 100, 0, 2}) {
			t.Fatalf("fast2: view %+v, after_seq %v", fast2, h.afters())
		}
		daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 11), After: 100, Cursor: "100|2026-11-03"})
		if !daily.Rewritten || daily.Base != 0 || daily.After != 0 || len(daily.Items) != 3 || !reflect.DeepEqual(h.afters(), []int{0, 100, 0, 2, 3}) {
			t.Fatalf("daily: view %+v, after_seq %v", daily, h.afters())
		}
		sig := readCache(t, c, h, ItemsRead{By: ReadSignals, Updated: at(4, 11), After: 100 - LeadSeqs, Cursor: "sig:100|2026-11-03"})
		if !sig.Rewritten || sig.Base != 0 || sig.After != 0 || sig.Stats.Reads != 0 || len(sig.Items) != 3 {
			t.Fatalf("signals: %+v", sig)
		}
		nextDaily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(5, 9), After: 3, Cursor: "3|2026-11-04"})
		if nextDaily.Rewritten {
			t.Fatalf("next day daily should not report rewritten: %+v", nextDaily)
		}
	})
}

// Even when the cached entry does not cover q (for example a truncated read), observing a different history during
// the fallback read drops the old entry and rereads from seq 0 without Split.
func TestItemsCacheRewriteWhenUncoveredRereadsFromZero(t *testing.T) {
	var initial []hubapi.Item
	for i := 1; i <= 10; i++ {
		initial = append(initial, hubapi.Item{Seq: i, At: at(3, 9), Kind: hubapi.KindAgent, Text: "before"})
	}
	h := &versionedHub{hub: &hub{items: initial}, history: "v1", limit: 4}
	c := NewItemsCache()
	first := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10)})
	if !first.Truncated {
		t.Fatalf("expected truncated first read: %+v", first)
	}
	h.limit = 0
	h.history = "v2"
	h.items = []hubapi.Item{
		{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "short-1"},
		{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "short-2"},
	}
	v := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), After: 80, Cursor: "80|2026-11-03"})
	if !v.Rewritten || v.Base != 0 || v.After != 0 || len(v.Items) != 2 || v.Items[0].Text != "short-1" {
		t.Fatalf("uncovered rewrite view: %+v", v)
	}
	if want := (hubapi.ItemsQuery{Fold: true}); len(h.queries) != 3 || h.queries[2] != want {
		t.Fatalf("queries: %+v, want last %+v", h.queries, want)
	}
}

// Cold-cache reads (e.g. after restart or LRU eviction) and runtimes that omit History still detect a
// shortened transcript rewrite when hq.After < q.After returns an untruncated page whose max endSeq < q.After,
// while normal sessions ending in folded work at q.After are never misclassified as rewritten.
func TestItemsCacheShortenedRewriteColdCacheAndNoHistory(t *testing.T) {
	t.Run("cold_cache_empty_page", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: []hubapi.Item{
			{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "short-1"},
			{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "short-2"},
		}}, history: "v2"}
		c := NewItemsCache()
		v := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), After: 100, Cursor: "100|2026-11-03"})
		if !v.Rewritten || v.Base != 0 || v.After != 0 || len(v.Items) != 2 || v.Items[0].Text != "short-1" {
			t.Fatalf("cold cache shortened view: %+v", v)
		}
		if want := []hubapi.ItemsQuery{{Fold: true, After: 100 - LeadSeqs, Split: 100}, {Fold: true}}; !reflect.DeepEqual(h.queries, want) {
			t.Fatalf("queries = %+v, want %+v", h.queries, want)
		}
	})

	t.Run("no_history_runtime_shortened", func(t *testing.T) {
		var initial []hubapi.Item
		for i := 1; i <= 100; i++ {
			initial = append(initial, hubapi.Item{Seq: i, At: at(3, 9), Kind: hubapi.KindUser, Text: "before"})
		}
		h := &versionedHub{hub: &hub{items: initial}, history: ""}
		c := NewItemsCache()
		readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10)})

		h.items = []hubapi.Item{
			{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "nohist-1"},
			{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "nohist-2"},
		}
		v := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 10), After: 100, Cursor: "100|2026-11-03"})
		if !v.Rewritten || v.Base != 0 || v.After != 0 || len(v.Items) != 2 || v.Items[0].Text != "nohist-1" {
			t.Fatalf("no-history shortened view: %+v", v)
		}
		if want := (hubapi.ItemsQuery{Fold: true}); len(h.queries) != 3 || h.queries[2] != want {
			t.Fatalf("queries = %+v, want last %+v", h.queries, want)
		}
	})

	t.Run("normal_folded_tail_at_cursor_not_rewritten", func(t *testing.T) {
		rows := []hubapi.Item{
			{Seq: 1, At: at(3, 8), Kind: hubapi.KindUser, Text: "start"},
			{Seq: 99, At: at(3, 9), Kind: hubapi.KindToolUse, Tool: "Bash", Text: "run", Call: "a"},
			{Seq: 100, At: at(3, 9), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "ok", Call: "a"},
		}
		h := &versionedHub{hub: &hub{items: rows}, history: ""}
		c := NewItemsCache()
		v := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10), After: 100, Cursor: "100|2026-11-03"})
		if v.Rewritten || len(h.queries) != 1 || len(v.Items) != 0 {
			t.Fatalf("normal folded tail: view=%+v queries=%+v, want non-rewritten single read", v, h.queries)
		}
	})
}

// A non-stale fallback rebuild (for example on a history-less runtime) must preserve unnotified readers'
// resetFor bits and staleCursors from the replaced rewritten cache entry.
func TestItemsCacheNonStaleFallbackPreservesUnnotifiedResetFor(t *testing.T) {
	h := &versionedHub{hub: &hub{items: []hubapi.Item{
		{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "rewritten-1"},
		{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "rewritten-2"},
	}}, history: ""}
	c := NewItemsCache()

	// Fast path detects shortened rewrite first (cold cache, no history), leaving daily and signals unnotified.
	fast1 := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 10), After: 100, Cursor: "100|2026-11-03"})
	if !fast1.Rewritten || fast1.RewriteGen == 0 || len(fast1.Items) != 2 {
		t.Fatalf("fast1: %+v", fast1)
	}
	c.CommitRewrite(ReadFast, "m1", "s1", fast1.RewriteGen, "")
	// A second non-stale fast read rebuilds the cache entry via the fallback path (history == "").
	h.items = append(h.items, hubapi.Item{Seq: 3, At: at(4, 11), Kind: hubapi.KindUser, Text: "rewritten-3"})
	fast2 := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 11), After: 2, Cursor: "2|2026-11-04"})
	if fast2.Rewritten {
		t.Fatalf("fast2 should not report rewritten: %+v", fast2)
	}
	// Daily and signals still carrying pre-rewrite cursors must still be notified of the rewrite.
	daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 11), After: 100, Cursor: "100|2026-11-03"})
	if !daily.Rewritten || daily.Base != 0 || daily.After != 0 || len(daily.Items) != 3 {
		t.Fatalf("daily after non-stale fallback rebuild: %+v", daily)
	}
	sig := readCache(t, c, h, ItemsRead{By: ReadSignals, Updated: at(4, 11), After: 100 - LeadSeqs, Cursor: "sig:100|2026-11-03"})
	if !sig.Rewritten || sig.Base != 0 || sig.After != 0 || len(sig.Items) != 3 {
		t.Fatalf("signals after non-stale fallback rebuild: %+v", sig)
	}
}

// If a ReadSignals read consumes its resetFor bit and the pass is later cancelled before committing sd.Read,
// retrying with the old high cursor (q.After > e.top) still reports Rewritten: true.
func TestItemsCacheSignalsRetryAfterCancelledReadReceivesRewritten(t *testing.T) {
	var initial []hubapi.Item
	for i := 1; i <= 100; i++ {
		initial = append(initial, hubapi.Item{Seq: i, At: at(3, 9), Kind: hubapi.KindUser, Text: "before"})
	}
	h := &versionedHub{hub: &hub{items: initial}, history: "v1"}
	c := NewItemsCache()
	readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10)})

	h.history = "v2"
	h.items = []hubapi.Item{
		{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "short-1"},
		{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "short-2"},
	}
	daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), After: 100, Cursor: "100|2026-11-03"})
	if !daily.Rewritten {
		t.Fatalf("daily rewrite: %+v", daily)
	}
	sigQ := ItemsRead{By: ReadSignals, Updated: at(4, 10), After: 100 - LeadSeqs, Cursor: "sig:100|2026-11-03"}
	sig1 := readCache(t, c, h, sigQ)
	if !sig1.Rewritten || sig1.Stats.Reads != 0 {
		t.Fatalf("first signals read: %+v", sig1)
	}
	// Retry after a cancelled gather: maskSignals was already cleared, but q.After (40) > e.top (2).
	sig2 := readCache(t, c, h, sigQ)
	if !sig2.Rewritten || sig2.Base != 0 || sig2.After != 0 || len(sig2.Items) != 2 || sig2.Stats.Reads != 0 {
		t.Fatalf("retry signals read: %+v", sig2)
	}
}

// Cold-cache ReadSignals calls pass CursorSeq (committed seq before subtracting LeadSeqs) so shortened
// rewrites are detected both above and at/below LeadSeqs, avoiding redundant After:0 fetches when After==0,
// while normal folded tails ending at CursorSeq are not misclassified.
func TestItemsCacheReadSignalsColdCacheShortenedRewrite(t *testing.T) {
	t.Run("c_seq_100_shortened_to_2", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: []hubapi.Item{
			{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "sig-short-1"},
			{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "sig-short-2"},
		}}, history: "v2"}
		c := NewItemsCache()
		v := readCache(t, c, h, ItemsRead{
			By: ReadSignals, Updated: at(4, 10), After: 100 - LeadSeqs, CursorSeq: 100, Cursor: "sig:100|2026-11-03",
		})
		if !v.Rewritten || v.Base != 0 || v.After != 0 || len(v.Items) != 2 || v.Items[0].Text != "sig-short-1" {
			t.Fatalf("cold ReadSignals c.Seq=100 shortened view: %+v", v)
		}
		if want := []hubapi.ItemsQuery{{Fold: true, After: 100 - LeadSeqs}, {Fold: true}}; !reflect.DeepEqual(h.queries, want) {
			t.Fatalf("queries = %+v, want %+v", h.queries, want)
		}
	})

	t.Run("c_seq_50_le_lead_shortened_to_2_no_redundant_refetch", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: []hubapi.Item{
			{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "sig-short50-1"},
			{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "sig-short50-2"},
		}}, history: "v2"}
		c := NewItemsCache()
		v := readCache(t, c, h, ItemsRead{
			By: ReadSignals, Updated: at(4, 10), After: 0, CursorSeq: 50, Cursor: "sig:50|2026-11-03",
		})
		if !v.Rewritten || v.Base != 0 || v.After != 0 || len(v.Items) != 2 || v.Items[0].Text != "sig-short50-1" {
			t.Fatalf("cold ReadSignals c.Seq=50 shortened view: %+v", v)
		}
		if want := []hubapi.ItemsQuery{{Fold: true}}; !reflect.DeepEqual(h.queries, want) {
			t.Fatalf("queries = %+v, want single zero-after read %+v", h.queries, want)
		}
	})

	t.Run("normal_folded_tail_at_cursor_100_not_rewritten", func(t *testing.T) {
		rows := []hubapi.Item{
			{Seq: 1, At: at(3, 8), Kind: hubapi.KindUser, Text: "start"},
			{Seq: 99, At: at(3, 9), Kind: hubapi.KindToolUse, Tool: "Bash", Text: "run", Call: "a"},
			{Seq: 100, At: at(3, 9), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "ok", Call: "a"},
		}
		h := &versionedHub{hub: &hub{items: rows}, history: "v1"}
		c := NewItemsCache()
		v := readCache(t, c, h, ItemsRead{
			By: ReadSignals, Updated: at(3, 10), After: 100 - LeadSeqs, CursorSeq: 100, Cursor: "sig:100|2026-11-03",
		})
		if v.Rewritten || len(h.queries) != 1 || len(v.Items) != 1 || endSeq(v.Items[0]) != 100 {
			t.Fatalf("normal ReadSignals folded tail: view=%+v queries=%+v, want non-rewritten single read", v, h.queries)
		}
	})
}

// Consuming maskSignals records ReadSignals' pre-rewrite Cursor in staleCursors so a retry after cancellation
// still receives Rewritten: true even when the rewritten transcript length >= q.After, when q.After == 0
// (c.Seq <= LeadSeqs), or after subsequent items grow past the old c.Seq.
func TestItemsCacheSignalsRetryRecordsStaleCursorAcrossLengths(t *testing.T) {
	makeItems := func(n int, day int, text string) []hubapi.Item {
		out := make([]hubapi.Item, 0, n)
		for i := 1; i <= n; i++ {
			out = append(out, hubapi.Item{Seq: i, At: at(day, 9), Kind: hubapi.KindUser, Text: text})
		}
		return out
	}

	t.Run("seq_100_rewritten_to_50_ge_after_40", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: makeItems(100, 3, "before")}, history: "v1"}
		c := NewItemsCache()
		readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10)})

		h.history = "v2"
		h.items = makeItems(50, 4, "rewritten-50")
		daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), After: 100, Cursor: "100|2026-11-03"})
		if !daily.Rewritten || len(daily.Items) != 50 {
			t.Fatalf("daily rewrite: %+v", daily)
		}
		sigQ := ItemsRead{By: ReadSignals, Updated: at(4, 10), After: 100 - LeadSeqs, CursorSeq: 100, Cursor: "sig:100|2026-11-03"}
		sig1 := readCache(t, c, h, sigQ)
		if !sig1.Rewritten || sig1.Stats.Reads != 0 || len(sig1.Items) != 50 {
			t.Fatalf("first signals read: %+v", sig1)
		}
		// Retry while top (50) >= q.After (40): staleCursors keeps Rewritten: true.
		sig2 := readCache(t, c, h, sigQ)
		if !sig2.Rewritten || sig2.Base != 0 || sig2.After != 0 || sig2.Stats.Reads != 0 || len(sig2.Items) != 50 {
			t.Fatalf("retry signals read (top=50 >= after=40): %+v", sig2)
		}
		// Even after v2 grows past old c.Seq=100, retrying with the recorded pre-rewrite Cursor still gets Rewritten.
		h.items = makeItems(110, 4, "rewritten-110")
		readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 11), After: 50, Cursor: "50|2026-11-04"})
		sigQ.Updated = at(4, 11)
		sig3 := readCache(t, c, h, sigQ)
		if !sig3.Rewritten || sig3.Base != 0 || sig3.After != 0 || sig3.Stats.Reads != 0 || len(sig3.Items) != 110 {
			t.Fatalf("retry signals read after growth past 100: %+v", sig3)
		}
	})

	t.Run("seq_50_rewritten_to_20_after_zero", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: makeItems(50, 3, "before")}, history: "v1"}
		c := NewItemsCache()
		readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10)})

		h.history = "v2"
		h.items = makeItems(20, 4, "rewritten-20")
		daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), After: 50, Cursor: "50|2026-11-03"})
		if !daily.Rewritten || len(daily.Items) != 20 {
			t.Fatalf("daily rewrite: %+v", daily)
		}
		sigQ := ItemsRead{By: ReadSignals, Updated: at(4, 10), After: 0, CursorSeq: 50, Cursor: "sig:50|2026-11-03"}
		sig1 := readCache(t, c, h, sigQ)
		if !sig1.Rewritten || sig1.Stats.Reads != 0 || len(sig1.Items) != 20 {
			t.Fatalf("first signals read: %+v", sig1)
		}
		sig2 := readCache(t, c, h, sigQ)
		if !sig2.Rewritten || sig2.Base != 0 || sig2.After != 0 || sig2.Stats.Reads != 0 || len(sig2.Items) != 20 {
			t.Fatalf("retry signals read (after=0): %+v", sig2)
		}
	})
}

// When a concurrent reader snapshots resetFor before another reader consumes maskFast (and clearReset records
// a pre-rewrite cursor), writing the replacing entry with a larger top on the same rewritten history must
// intersect resetFor and merge cur.staleCursors rather than resurrecting maskFast or dropping staleCursors.
func TestItemsCachePutReplaceIntersectsResetForAndMergesStaleCursors(t *testing.T) {
	initial := []hubapi.Item{
		{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser, Text: "before-1"},
		{Seq: 2, At: at(3, 10), Kind: hubapi.KindAgent, Text: "before-2"},
	}
	h := &versionedHub{hub: &hub{items: initial}, history: "v1"}
	c := NewItemsCache()
	readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10)})

	h.history = "v2"
	rewrittenTwo := []hubapi.Item{
		{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "v2-1"},
		{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "v2-2"},
	}
	h.items = slices.Clone(rewrittenTwo)
	if daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), After: 2, Cursor: "2|2026-11-03"}); !daily.Rewritten {
		t.Fatalf("daily rewrite: %+v", daily)
	}

	// Daily advances v2 to top=3 (> old CursorSeq=2); after its hub page is built (with snapshotted resetFor
	// containing maskFast and maskSignals), fast consumes maskFast and signals consumes maskSignals + records
	// its pre-rewrite cursor on cur.
	rewrittenThree := append(slices.Clone(rewrittenTwo), hubapi.Item{Seq: 3, At: at(4, 11), Kind: hubapi.KindUser, Text: "v2-3"})
	h.items = rewrittenThree
	h.during = func() {
		h.mu.Lock()
		h.items = slices.Clone(rewrittenTwo)
		h.mu.Unlock()
		fast := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 10), After: 2, Cursor: "2|2026-11-03"})
		if !fast.Rewritten || fast.RewriteGen == 0 || len(fast.Items) != 2 {
			t.Errorf("concurrent fast rewrite read: %+v", fast)
		}
		c.CommitRewrite(ReadFast, "m1", "s1", fast.RewriteGen, "")
		sig := readCache(t, c, h, ItemsRead{By: ReadSignals, Updated: at(4, 10), After: 0, CursorSeq: 2, Cursor: "sig:2|2026-11-03"})
		if !sig.Rewritten || sig.Stats.Reads != 0 || len(sig.Items) != 2 {
			t.Errorf("concurrent signals rewrite read: %+v", sig)
		}
		h.mu.Lock()
		h.items = rewrittenThree
		h.mu.Unlock()
	}
	advanced := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 11), After: 2, Cursor: "2|2026-11-04"})
	if advanced.Rewritten || len(advanced.Items) != 3 {
		t.Fatalf("advanced daily read: %+v", advanced)
	}

	// maskFast must NOT be resurrected by the larger-top replacement put.
	fastAfter := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 11), After: 2, Cursor: "2|2026-11-04"})
	if fastAfter.Rewritten || fastAfter.Base != 0 || fastAfter.After != 2 || len(fastAfter.Items) != 3 {
		t.Fatalf("fast after replacement put must not see resurrected Rewritten: %+v", fastAfter)
	}
	// Stale cursor recorded by concurrent clearReset must survive into the replacing entry even though top (3) > CursorSeq (2).
	sigRetry := readCache(t, c, h, ItemsRead{By: ReadSignals, Updated: at(4, 11), After: 0, CursorSeq: 2, Cursor: "sig:2|2026-11-03"})
	if !sigRetry.Rewritten || sigRetry.Base != 0 || sigRetry.After != 0 || sigRetry.Stats.Reads != 0 || len(sigRetry.Items) != 3 {
		t.Fatalf("signals retry after replacement put must keep stale cursor: %+v", sigRetry)
	}
}

// The signals after a daily pass take what it read, far enough before the cursor; with activity since, only that is
// asked for.
func TestItemsCacheSharedWithSignals(t *testing.T) {
	var rows []hubapi.Item
	for i := 1; i <= 205; i++ {
		rows = append(rows, hubapi.Item{Seq: i, At: at(3, 9), Kind: hubapi.KindAgent, Text: "x"})
	}
	h := &versionedHub{hub: &hub{items: rows}, history: "v1"}
	c := NewItemsCache()
	daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10), After: 200})
	if daily.Base != 200 || len(daily.Items) != 5 {
		t.Fatalf("the daily pass gets what is after its cursor: base %d, %d items", daily.Base, len(daily.Items))
	}
	sig := ItemsRead{By: ReadSignals, Updated: at(3, 10), After: 200 - LeadSeqs}
	v := readCache(t, c, h, sig)
	if len(v.Items) != LeadSeqs+5 || v.Items[0].Seq != 201-LeadSeqs || v.Stats.Reads != 0 || len(h.queries) != 1 {
		t.Fatalf("signals: %d items, %+v, after_seq %v", len(v.Items), v.Stats, h.afters())
	}
	h.items = append(h.items, hubapi.Item{Seq: 206, At: at(3, 11), Kind: hubapi.KindAgent, Text: "y"})
	sig.Updated = at(3, 11)
	if v = readCache(t, c, h, sig); len(v.Items) != LeadSeqs+6 || !reflect.DeepEqual(h.afters(), []int{140, 205}) {
		t.Fatalf("signals after activity: %d items, after_seq %v", len(v.Items), h.afters())
	}
	// The fast path's read does not stand for the signals' own.
	c = NewItemsCache()
	readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(3, 11)})
	if v = readCache(t, c, h, sig); v.Stats.Reads != 1 {
		t.Fatalf("signals after the fast path: %+v", v.Stats)
	}
}

// A read cut short answers again only for the seq it started after, not for a later one whose items it may lack.
func TestItemsCacheTruncatedDoesNotAnswerForLater(t *testing.T) {
	var rows []hubapi.Item
	for i := 1; i <= 10; i++ {
		rows = append(rows, hubapi.Item{Seq: i, At: at(3, 9), Kind: hubapi.KindAgent, Text: "x"})
	}
	h := &versionedHub{hub: &hub{items: rows}, history: "v1", limit: 4}
	c := NewItemsCache()
	daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10)})
	if len(daily.Items) != 4 || !daily.Truncated {
		t.Fatalf("daily: %d items, truncated %t", len(daily.Items), daily.Truncated)
	}
	same := readCache(t, c, h, ItemsRead{By: ReadSignals, Updated: at(3, 10)})
	if len(same.Items) != 4 || !same.Truncated || same.Stats.Reads != 0 {
		t.Fatalf("signals from the same seq: %d items, truncated %t, %+v", len(same.Items), same.Truncated, same.Stats)
	}
	later := readCache(t, c, h, ItemsRead{By: ReadSignals, Updated: at(3, 10), After: 6})
	if len(later.Items) != 4 || later.Items[0].Seq != 7 || later.Truncated || !reflect.DeepEqual(h.afters(), []int{0, 6}) {
		t.Fatalf("signals from a later seq: %+v, truncated %t, after_seq %v", later.Items, later.Truncated, h.afters())
	}
}

// A cursor beyond what is kept is where the work read next is split: what was done after it stays a fold of its own.
func TestItemsCacheCursorBeyondTheTopSplitsWork(t *testing.T) {
	rows := []hubapi.Item{
		{Seq: 1, At: at(3, 8), Kind: hubapi.KindUser, Text: "start"},
		{Seq: 2, At: at(3, 9), Kind: hubapi.KindAgent, Text: "on it"},
		{Seq: 3, At: at(3, 10), Kind: hubapi.KindToolUse, Tool: "Bash", Text: "first", Call: "a"},
		{Seq: 4, At: at(3, 10), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "ok", Call: "a"},
		{Seq: 5, At: at(4, 9), Kind: hubapi.KindToolUse, Tool: "Bash", Text: "second", Call: "b"},
		{Seq: 6, At: at(4, 9), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "ok", Call: "b"},
	}
	for _, by := range []ItemsReader{ReadFast, ReadDaily} {
		h := &versionedHub{hub: &hub{items: rows[:2]}, history: "v1"}
		c := NewItemsCache()
		readCache(t, c, h, ItemsRead{By: by})
		h.items = rows
		v := readCache(t, c, h, ItemsRead{By: by, After: 4})
		if n := len(v.Items); n != 4 || v.Items[2].Fold.To != 4 || v.Items[3].Seq != 5 || v.Items[3].Fold.To != 6 {
			t.Fatalf("%s: work across the cursor: %+v", by, v.Items)
		}
		if want := (hubapi.ItemsQuery{Fold: true, Split: 4}); len(h.queries) != 2 || h.queries[1] != want {
			t.Fatalf("%s: asked %+v, want %+v last", by, h.queries, want)
		}
	}
}

// A fast read that ends after a daily one started later does not take its place: the signals still share the daily's.
func TestItemsCacheSlowReadKeepsTheDailys(t *testing.T) {
	for _, had := range []int{3, len(sessionItems())} { // what the session had when the fast path read it
		h := &versionedHub{hub: &hub{items: sessionItems()[:had]}, history: "v1"}
		c := NewItemsCache()
		h.during = func() {
			h.items = sessionItems()
			readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 12)})
		}
		fast := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 12)})
		if want := hubapi.FoldWork(sessionItems()[:had], true); !reflect.DeepEqual(fast.Items, want) {
			t.Fatalf("%d items: fast got %+v, want %+v", had, fast.Items, want)
		}
		v := readCache(t, c, h, ItemsRead{By: ReadSignals, Updated: at(4, 12)})
		if want := hubapi.FoldWork(sessionItems(), true); v.Stats.Reads != 0 || !reflect.DeepEqual(v.Items, want) {
			t.Fatalf("%d items: signals read %d times, got %+v, want %+v", had, v.Stats.Reads, v.Items, want)
		}
	}
}

func TestItemsCachePutKeepsWhatHasMore(t *testing.T) {
	for _, tc := range []struct {
		name string
		cur  cachedItems
		e    cachedItems
		keep bool
	}{
		{"older", cachedItems{base: 10, top: 20, history: "v1", by: ReadFast}, cachedItems{base: 10, top: 19, history: "v1", by: ReadDaily}, true},
		{"narrower and older", cachedItems{top: 20, history: "v1", by: ReadDaily}, cachedItems{base: 10, top: 19, history: "v1", by: ReadFast}, true},
		{"as far, not daily", cachedItems{base: 10, top: 20, history: "v1", by: ReadDaily}, cachedItems{base: 10, top: 20, history: "v1", by: ReadSignals}, true},
		{"as far, daily", cachedItems{base: 10, top: 20, history: "v1", by: ReadDaily}, cachedItems{base: 10, top: 20, history: "v1", by: ReadDaily}, false},
		{"further", cachedItems{base: 10, top: 20, history: "v1", by: ReadDaily}, cachedItems{base: 10, top: 21, history: "v1", by: ReadFast}, false},
		{"wider", cachedItems{base: 10, top: 20, history: "v1", by: ReadDaily}, cachedItems{base: 9, top: 19, history: "v1", by: ReadFast}, false},
		{"whole", cachedItems{base: 10, top: 20, history: "v1", by: ReadDaily, truncated: true}, cachedItems{base: 10, top: 19, history: "v1", by: ReadFast}, false},
		{"another version", cachedItems{base: 10, top: 20, history: "v1", by: ReadDaily}, cachedItems{base: 10, top: 19, history: "v2", by: ReadFast}, false},
		{"no version", cachedItems{base: 10, top: 20, by: ReadDaily}, cachedItems{base: 10, top: 19, by: ReadFast}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewItemsCache()
			cur, e := tc.cur, tc.e
			cur.size, e.size = 300, 500
			c.put("m1/s1", &cur, false)
			used := cur.used
			c.put("m1/s1", &e, false)
			want := &e
			if tc.keep {
				want = &cur
			}
			if got := c.sessions["m1/s1"]; got != want || got.used <= used || c.size != want.size {
				t.Fatalf("kept %+v, %d bytes; want %+v", got, c.size, want)
			}
		})
	}
}

// A session without items takes room too, and gives back what it took.
func TestItemsCacheCountsEmptySessions(t *testing.T) {
	h := &versionedHub{hub: &hub{}, history: "v1"}
	c := NewItemsCache()
	read := func(id string) error {
		_, err := c.Read(context.Background(), h, ItemsRead{By: ReadFast, Machine: "m1", Session: id})
		return err
	}
	c.put("m1/big", &cachedItems{size: maxItemsCacheBytes - cachedItemsBytes}, false)
	for range 2 { // read again, it counts once
		if err := read("s1"); err != nil {
			t.Fatal(err)
		}
		if len(c.sessions) != 2 || c.size != maxItemsCacheBytes {
			t.Fatalf("full: %d sessions, %d bytes", len(c.sessions), c.size)
		}
	}
	if err := read("s2"); err != nil {
		t.Fatal(err)
	}
	if c.sessions["m1/big"] != nil || len(c.sessions) != 2 || c.size != 2*cachedItemsBytes {
		t.Fatalf("past the bound: %d sessions, %d bytes", len(c.sessions), c.size)
	}
	h.fail = hubapi.ErrNoScope
	for _, id := range []string{"s1", "s2"} {
		if err := read(id); !errors.Is(err, hubapi.ErrNoScope) {
			t.Fatalf("err %v", err)
		}
	}
	if len(c.sessions) != 0 || c.size != 0 {
		t.Fatalf("let go: %d sessions, %d bytes", len(c.sessions), c.size)
	}
}

func TestItemsCacheLetsGo(t *testing.T) {
	h := &versionedHub{hub: &hub{items: []hubapi.Item{{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser,
		Text: strings.Repeat("x", maxItemsCacheBytes/3*2)}}}, history: "v1"}
	c := NewItemsCache()
	for _, id := range []string{"s1", "s2"} {
		if _, err := c.Read(context.Background(), h, ItemsRead{By: ReadFast, Machine: "m1", Session: id}); err != nil {
			t.Fatal(err)
		}
	}
	if c.sessions["m1/s1"] != nil || c.sessions["m1/s2"] == nil || c.size > maxItemsCacheBytes {
		t.Fatalf("kept %d sessions, %d bytes", len(c.sessions), c.size)
	}
	h.fail = hubapi.ErrNoScope
	if _, err := c.Read(context.Background(), h, ItemsRead{By: ReadFast, Machine: "m1", Session: "s2"}); !errors.Is(err, hubapi.ErrNoScope) {
		t.Fatalf("err %v", err)
	}
	if len(c.sessions) != 0 || c.size != 0 {
		t.Fatalf("a session no longer readable is kept: %d sessions, %d bytes", len(c.sessions), c.size)
	}
}

func TestItemsCacheConcurrentReaders(t *testing.T) {
	h := &versionedHub{hub: &hub{items: sessionItems()}, history: "v1"}
	c := NewItemsCache()
	want := len(hubapi.FoldWork(sessionItems(), true))
	var wg sync.WaitGroup
	for _, by := range []ItemsReader{ReadFast, ReadDaily, ReadSignals} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				v, err := c.Read(context.Background(), h, ItemsRead{By: by, Machine: "m1", Session: "s1", Updated: at(4, 12)})
				if err != nil || len(v.Items) != want {
					t.Errorf("%s: %d items, %v", by, len(v.Items), err)
				}
			}
		}()
	}
	wg.Wait()
}

func passDay(t *testing.T, s *Source, st *store.State, day string) []string {
	t.Helper()
	s.Begin(st, day)
	since, err := time.ParseInLocation("2006-01-02", day, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Recent(context.Background(), since, time.Time{}); err != nil {
		t.Fatal(err)
	}
	lines := dayLines(t, s, "agents/m1/s1", day)
	s.End(st, day, 1)
	return lines
}

// Work going on after the day the cursor stands at is the next day's, read on from the cache or, after a restart,
// from the hub: the lines, and so their numbers, are the same.
func TestCachedWorkAfterTheCursorIsTheNextDays(t *testing.T) {
	h := &versionedHub{hub: &hub{items: []hubapi.Item{
		{Seq: 1, At: at(3, 8), Kind: hubapi.KindUser, Text: "start"},
		{Seq: 2, At: at(3, 9), Kind: hubapi.KindToolUse, Tool: "Bash", Text: "first", Call: "a"},
		{Seq: 3, At: at(3, 10), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "ok", Call: "a"},
	}}, history: "v1"}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	passDay(t, s, st, "2026-11-03")
	if got := st.Cursors["S3/m1/s1"]; got != "3|2026-11-03" {
		t.Fatalf("cursor: %q", got)
	}
	h.items = append(h.items,
		hubapi.Item{Seq: 4, At: at(4, 8), Kind: hubapi.KindToolUse, Tool: "Bash", Text: "second", Call: "b"},
		hubapi.Item{Seq: 5, At: at(4, 9), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "ok", Call: "b"},
		hubapi.Item{Seq: 6, At: at(4, 10), Kind: hubapi.KindAgent, Text: "done"},
	)
	cold := passDay(t, With(&kb{}, h, time.UTC), &store.State{Cursors: map[string]string{"S3/m1/s1": "3|2026-11-03"}}, "2026-11-04")
	warm := passDay(t, s, st, "2026-11-04")
	if len(warm) != 2 || !strings.Contains(warm[0], "[seq 4-5]") || !strings.Contains(warm[1], "Agent: done") {
		t.Fatalf("day 4: %v", warm)
	}
	if !reflect.DeepEqual(cold, warm) {
		t.Fatalf("after a restart: %v, want %v", cold, warm)
	}
	if got := st.Cursors["S3/m1/s1"]; got != "6|2026-11-04" || !reflect.DeepEqual(h.afters(), []int{0, 0, 3}) {
		t.Fatalf("cursor %q, after_seq %v", got, h.afters())
	}
}

// A day read again has the same lines, and asks the hub only for what is new.
func TestRerunDayFromTheCache(t *testing.T) {
	h := &versionedHub{hub: &hub{items: sessionItems()}, history: "v1"}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	first := passDay(t, s, st, "2026-11-03")
	passDay(t, s, st, "2026-11-04")
	again := passDay(t, s, st, "2026-11-03")
	if len(first) == 0 || !reflect.DeepEqual(first, again) {
		t.Fatalf("rerun: %v, want %v", again, first)
	}
	if !reflect.DeepEqual(h.afters(), []int{0, 9, 9}) || st.Cursors["S3/m1/s1"] != "9|2026-11-04" {
		t.Fatalf("after_seq %v, cursors %v", h.afters(), st.Cursors)
	}
}

// A day without items moves the cursor to the last item before its end, not over the next day's.
func TestEmptyDayCursorStopsAtTheDaysEnd(t *testing.T) {
	h := &versionedHub{hub: &hub{
		sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: at(3, 8), Updated: at(5, 12)}},
		items: []hubapi.Item{
			{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser, Text: "before"},
			{Seq: 2, At: at(5, 0), Kind: hubapi.KindUser, Text: "after midnight"},
		},
	}, history: "v1"}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	if lines := passDay(t, s, st, "2026-11-04"); len(lines) != 0 {
		t.Fatalf("day 4: %v", lines)
	}
	if got := st.Cursors["S3/m1/s1"]; got != "1|2026-11-04" {
		t.Fatalf("cursor: %q", got)
	}
	if lines := passDay(t, s, st, "2026-11-05"); len(lines) != 1 || !strings.Contains(lines[0], "after midnight") {
		t.Fatalf("day 5: %v", lines)
	}
}

// A pass that looks back at an earlier day after its own keeps its own cursor.
func TestLookingBackKeepsTheCursor(t *testing.T) {
	s := With(&kb{}, &versionedHub{hub: &hub{items: sessionItems()}, history: "v1"}, time.UTC)
	st := &store.State{}
	s.Begin(st, "2026-11-04")
	if _, err := s.Recent(context.Background(), at(4, 0), time.Time{}); err != nil {
		t.Fatal(err)
	}
	dayLines(t, s, "agents/m1/s1", "2026-11-04")
	dayLines(t, s, "agents/m1/s1", "2026-11-03")
	s.End(st, "2026-11-04", 1)
	if got := st.Cursors["S3/m1/s1"]; got != "9|2026-11-04" {
		t.Fatalf("cursor: %q", got)
	}
}

// When a cached session's transcript is rewritten shorter (with a new or empty history), the daily pass reads the
// rewritten day lines and shrinks the committed cursor—even when the rewrite happens on the same day or empties the session.
func TestDailyPassRewriteShortenedResetsCommittedCursor(t *testing.T) {
	for _, next := range []string{"v2", ""} {
		t.Run("history_"+next, func(t *testing.T) {
			var initial []hubapi.Item
			for i := 1; i <= 80; i++ {
				initial = append(initial, hubapi.Item{Seq: i, At: at(3, 9), Kind: hubapi.KindUser, Text: "day3"})
			}
			h := &versionedHub{hub: &hub{
				sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: at(3, 8), Updated: at(3, 12)}},
				items:    initial,
			}, history: "v1"}
			s := With(&kb{}, h, time.UTC)
			st := &store.State{}
			passDay(t, s, st, "2026-11-03")
			if got := st.Cursors["S3/m1/s1"]; got != "80|2026-11-03" {
				t.Fatalf("day3 cursor: %q", got)
			}

			h.history = next
			h.sessions = []hubapi.Session{{Machine: "m1", ID: "s1", Started: at(3, 8), Updated: at(4, 12)}}
			h.items = []hubapi.Item{
				{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "rewritten-day4"},
				{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "reply-day4"},
			}
			lines := passDay(t, s, st, "2026-11-04")
			if len(lines) != 2 || !strings.Contains(lines[0], "rewritten-day4") || !strings.Contains(lines[1], "reply-day4") {
				t.Fatalf("day4 lines: %v", lines)
			}
			if got := st.Cursors["S3/m1/s1"]; got != "2|2026-11-04" {
				t.Fatalf("day4 cursor: %q, want 2|2026-11-04", got)
			}

			if next != "" {
				// Same-day rewrite that empties the transcript shrinks the committed cursor to 0|2026-11-04.
				h.history = "v3"
				h.sessions = []hubapi.Session{{Machine: "m1", ID: "s1", Started: at(3, 8), Updated: at(4, 13)}}
				h.items = nil
				if lines := passDay(t, s, st, "2026-11-04"); len(lines) != 0 {
					t.Fatalf("empty rewrite lines: %v", lines)
				}
				if got := st.Cursors["S3/m1/s1"]; got != "0|2026-11-04" {
					t.Fatalf("empty rewrite cursor: %q, want 0|2026-11-04", got)
				}
			}
		})
	}
}

// A session that could not be read is not a day without items: the next try in the same pass reads it.
func TestFailedReadIsNotAnEmptyDay(t *testing.T) {
	h := &versionedHub{hub: &hub{items: sessionItems()}, history: "v1", fail: errors.New("hub 504: timeout")}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	s.Begin(st, "2026-11-03")
	if _, err := s.Recent(context.Background(), day3, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if lines := dayLines(t, s, "agents/m1/s1", "2026-11-03"); len(lines) != 0 {
		t.Fatalf("unreadable: %v", lines)
	}
	h.fail = nil
	if lines := dayLines(t, s, "agents/m1/s1", "2026-11-03"); len(lines) == 0 {
		t.Fatal("the failed read was kept as an empty day")
	}
}

func TestAgentFilter(t *testing.T) {
	var sessions []hubapi.Session
	for _, m := range []string{"m1", "m2", "m3"} {
		sessions = append(sessions, hubapi.Session{Machine: m, ID: "s1", Started: at(3, 8), Updated: at(3, 12)})
	}
	s := With(&kb{}, &hub{items: sessionItems(), sessions: sessions}, time.UTC)
	for _, tc := range []struct {
		filter AgentFilter
		want   string
	}{
		{AgentFilter{}, "m1 m2 m3 m4"},
		{AgentFilter{Include: []string{"m1", "m2"}}, "m1 m2"},
		{AgentFilter{Exclude: []string{"m2", "m4"}}, "m1 m3"},
		{AgentFilter{Include: []string{"m1", "m2"}, Exclude: []string{"m2"}}, "m1"},
		{AgentFilter{Off: true}, ""},
	} {
		s.SetAgents(tc.filter)
		st := &store.State{Cursors: map[string]string{"S3/m4/s1": "1|2026-11-03"}} // known, no longer listed
		got := agentRefs(t, s, st, "2026-11-03")
		var machines []string
		for _, m := range []string{"m1", "m2", "m3", "m4"} {
			if got["agents/"+m+"/s1"] {
				machines = append(machines, m)
			}
		}
		if strings.Join(machines, " ") != tc.want {
			t.Errorf("%+v: %v, want %s", tc.filter, machines, tc.want)
		}
		if missing := s.Status()["S3/agents"].Missing; (missing == "off") != tc.filter.Off {
			t.Errorf("%+v: missing %q", tc.filter, missing)
		}
	}
}

// Zero-After rereads (same-day reruns, lookbacks, and history-less fast-only sessions) still detect shortened
// rewrites when CursorSeq or a cached item top is above the shortened transcript's max endSeq.
func TestItemsCacheZeroAfterRereadShortenedRewrite(t *testing.T) {
	t.Run("cold_cache_zero_after_with_cursor_seq", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: []hubapi.Item{
			{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "short-1"},
			{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "short-2"},
		}}, history: "v2"}
		c := NewItemsCache()
		v := readCache(t, c, h, ItemsRead{
			By: ReadDaily, Updated: at(4, 10), After: 0, CursorSeq: 80, Cursor: "80|2026-11-04",
		})
		if !v.Rewritten || v.RewriteGen == 0 || v.Base != 0 || v.After != 0 || len(v.Items) != 2 {
			t.Fatalf("cold zero-after shortened view: %+v", v)
		}
		if want := []hubapi.ItemsQuery{{Fold: true}}; !reflect.DeepEqual(h.queries, want) {
			t.Fatalf("queries = %+v, want single zero-after read %+v", h.queries, want)
		}
	})

	t.Run("no_history_warm_cache_zero_cursor_seq_shortened", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: []hubapi.Item{
			{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "m1"},
			{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "m2"},
			{Seq: 3, At: at(4, 11), Kind: hubapi.KindUser, Text: "m3"},
			{Seq: 4, At: at(4, 12), Kind: hubapi.KindAgent, Text: "m4"},
			{Seq: 5, At: at(4, 13), Kind: hubapi.KindUser, Text: "m5"},
		}}, history: ""}
		c := NewItemsCache()
		first := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 13)})
		if first.Rewritten || len(first.Items) != 5 {
			t.Fatalf("first read: %+v", first)
		}

		h.items = []hubapi.Item{
			{Seq: 1, At: at(4, 14), Kind: hubapi.KindUser, Text: "short-1"},
			{Seq: 2, At: at(4, 15), Kind: hubapi.KindAgent, Text: "short-2"},
		}
		second := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 15)})
		if !second.Rewritten || second.RewriteGen == 0 || len(second.Items) != 2 || second.Items[0].Text != "short-1" {
			t.Fatalf("shortened no-history fast read: %+v", second)
		}
	})

	t.Run("source_same_day_and_lookback_cold_cache_resets_cursor", func(t *testing.T) {
		h := &versionedHub{hub: &hub{
			sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: at(3, 8), Updated: at(4, 12)}},
			items: []hubapi.Item{
				{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "rewritten-day4"},
				{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "reply-day4"},
			},
		}, history: ""}
		s := With(&kb{}, h, time.UTC)
		st := &store.State{Cursors: map[string]string{"S3/m1/s1": "80|2026-11-04"}}
		lines := passDay(t, s, st, "2026-11-04")
		if len(lines) != 2 || !strings.Contains(lines[0], "rewritten-day4") {
			t.Fatalf("same-day cold rewrite lines: %v", lines)
		}
		if got := st.Cursors["S3/m1/s1"]; got != "2|2026-11-04" {
			t.Fatalf("same-day cold rewrite cursor = %q, want 2|2026-11-04", got)
		}

		// Lookback to an earlier day (day < through) on a cold cache also passes CursorSeq and resets the cursor.
		sLookback := With(&kb{}, h, time.UTC)
		stLookback := &store.State{Cursors: map[string]string{"S3/m1/s1": "80|2026-11-04"}}
		passDay(t, sLookback, stLookback, "2026-11-03")
		if got := stLookback.Cursors["S3/m1/s1"]; got != "0|2026-11-03" {
			t.Fatalf("lookback cold rewrite cursor = %q, want 0|2026-11-03", got)
		}
	})
}

// An uncommitted ReadFast rewrite keeps reporting Rewritten: true on retry (for example after cancellation before
// FastSeen is persisted), and stops reporting Rewritten only after CommitRewrite for that generation runs.
func TestItemsCacheFastRewriteStaysRewrittenUntilCommitted(t *testing.T) {
	var initial []hubapi.Item
	for i := 1; i <= 100; i++ {
		initial = append(initial, hubapi.Item{Seq: i, At: at(3, 9), Kind: hubapi.KindUser, Text: "before"})
	}
	h := &versionedHub{hub: &hub{items: initial}, history: "v1"}
	c := NewItemsCache()
	readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10)})

	h.history = "v2"
	h.items = []hubapi.Item{
		{Seq: 1, At: at(4, 9), Kind: hubapi.KindUser, Text: "v2-1"},
		{Seq: 2, At: at(4, 10), Kind: hubapi.KindAgent, Text: "v2-2"},
	}
	fast1 := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 10), After: 100, Cursor: "100|2026-11-03"})
	if !fast1.Rewritten || fast1.RewriteGen == 0 {
		t.Fatalf("fast1: %+v", fast1)
	}

	// Simulate RunFast cancelled before persisting FastSeen: retrying with the same old cursor still reports Rewritten.
	fastRetry := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 10), After: 100, Cursor: "100|2026-11-03"})
	if !fastRetry.Rewritten || fastRetry.RewriteGen != fast1.RewriteGen || fastRetry.After != 0 || len(fastRetry.Items) != 2 {
		t.Fatalf("uncommitted fast retry: %+v", fastRetry)
	}

	// Even if ReadDaily commits a new cursor in the meantime, uncommitted ReadFast still receives Rewritten.
	daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), After: 100, Cursor: "100|2026-11-03"})
	if !daily.Rewritten {
		t.Fatalf("daily: %+v", daily)
	}
	c.CommitRewrite(ReadDaily, "m1", "s1", daily.RewriteGen, "2|2026-11-04")
	fastAfterDaily := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 10), After: 2, Cursor: "2|2026-11-04"})
	if !fastAfterDaily.Rewritten || fastAfterDaily.RewriteGen != fast1.RewriteGen {
		t.Fatalf("uncommitted fast after daily commit: %+v", fastAfterDaily)
	}

	// Once ReadFast commits its FastSeen reset, subsequent reads (even with an old snapshot cursor) stop reporting Rewritten.
	c.CommitRewrite(ReadFast, "m1", "s1", fastAfterDaily.RewriteGen, "")
	h.items = append(h.items, hubapi.Item{Seq: 3, At: at(4, 11), Kind: hubapi.KindUser, Text: "v2-3"})
	fastCommitted := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 11), After: 100, Cursor: "100|2026-11-03"})
	if fastCommitted.Rewritten || fastCommitted.Base != 0 || fastCommitted.After != 0 || len(fastCommitted.Items) != 3 {
		t.Fatalf("fast after commit with old cursor: %+v", fastCommitted)
	}

	// A stale generation commit must not clear a subsequent rewrite's pending fast reset.
	h.history = "v3"
	h.items = []hubapi.Item{{Seq: 1, At: at(4, 12), Kind: hubapi.KindUser, Text: "v3-1"}}
	dailyV3 := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 12), After: 2, Cursor: "2|2026-11-04"})
	if !dailyV3.Rewritten || dailyV3.RewriteGen == fast1.RewriteGen {
		t.Fatalf("dailyV3: %+v", dailyV3)
	}
	c.CommitRewrite(ReadFast, "m1", "s1", fast1.RewriteGen, "")
	fastV3 := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 12), After: 2, Cursor: "2|2026-11-04"})
	if !fastV3.Rewritten || fastV3.RewriteGen != dailyV3.RewriteGen || len(fastV3.Items) != 1 {
		t.Fatalf("fastV3 after stale gen commit: %+v", fastV3)
	}
}

// A same-day rewrite ending at the exact pre-rewrite seq produces the same cursor string ("5|2026-11-04");
// committing the replacement cursor clears stale-cursor markers for that reader so subsequent reads do not loop
// on Rewritten, while concurrent cache puts cannot resurrect pruned stale cursors.
func TestItemsCacheSameDaySameSeqRewriteClearsStaleCursorOnCommit(t *testing.T) {
	makeItems := func(n int, day int, text string) []hubapi.Item {
		out := make([]hubapi.Item, 0, n)
		for i := 1; i <= n; i++ {
			out = append(out, hubapi.Item{Seq: i, At: at(day, 9), Kind: hubapi.KindUser, Text: text})
		}
		return out
	}

	t.Run("daily_same_day_same_seq_does_not_loop", func(t *testing.T) {
		h := &versionedHub{hub: &hub{
			sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: at(4, 8), Updated: at(4, 10)}},
			items:    makeItems(5, 4, "v1"),
		}, history: "v1"}
		s := With(&kb{}, h, time.UTC)
		st := &store.State{}
		passDay(t, s, st, "2026-11-04")
		if got := st.Cursors["S3/m1/s1"]; got != "5|2026-11-04" {
			t.Fatalf("initial cursor = %q, want 5|2026-11-04", got)
		}

		// Same-day rewrite ending at the exact same seq 5.
		h.history = "v2"
		h.sessions = []hubapi.Session{{Machine: "m1", ID: "s1", Started: at(4, 8), Updated: at(4, 11)}}
		h.items = makeItems(5, 4, "v2")
		lines := passDay(t, s, st, "2026-11-04")
		if len(lines) != 5 || !strings.Contains(lines[0], "v2") {
			t.Fatalf("rewritten same-seq lines: %v", lines)
		}
		if got := st.Cursors["S3/m1/s1"]; got != "5|2026-11-04" {
			t.Fatalf("rewritten cursor = %q, want 5|2026-11-04", got)
		}

		// Subsequent daily reads with the newly committed "5|2026-11-04" must NOT report Rewritten or full-scan.
		next := readCache(t, s.SessionItems(), h, ItemsRead{
			By: ReadDaily, Updated: at(5, 9), After: 5, CursorSeq: 5, Cursor: "5|2026-11-04",
		})
		if next.Rewritten || next.After != 5 {
			t.Fatalf("post-commit daily read looped on rewrite: %+v", next)
		}
		// Uncommitted ReadFast and ReadSignals still receive Rewritten until they commit.
		fast := readCache(t, s.SessionItems(), h, ItemsRead{
			By: ReadFast, Updated: at(5, 9), After: 0, CursorSeq: 5, Cursor: "5|2026-11-04",
		})
		if !fast.Rewritten {
			t.Fatalf("uncommitted fast after daily same-seq commit should still receive Rewritten: %+v", fast)
		}
		s.SessionItems().CommitRewrite(ReadFast, "m1", "s1", fast.RewriteGen, "")
		fast2 := readCache(t, s.SessionItems(), h, ItemsRead{
			By: ReadFast, Updated: at(5, 9), After: 5, CursorSeq: 5, Cursor: "5|2026-11-04",
		})
		if fast2.Rewritten || fast2.After != 5 {
			t.Fatalf("committed fast should not loop on same-seq cursor: %+v", fast2)
		}
	})

	t.Run("regrowth_to_pre_rewrite_seq_does_not_retrigger", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: makeItems(10, 4, "v1")}, history: "v1"}
		c := NewItemsCache()
		readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), After: 0, Cursor: "10|2026-11-04"})

		h.history = "v2"
		h.items = makeItems(5, 4, "v2")
		rew := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 11), After: 0, CursorSeq: 10, Cursor: "10|2026-11-04"})
		if !rew.Rewritten {
			t.Fatalf("expected rewrite: %+v", rew)
		}
		c.CommitRewrite(ReadDaily, "m1", "s1", rew.RewriteGen, "5|2026-11-04")

		// v2 later grows back to 10 on the same day, committing "10|2026-11-04" again.
		h.items = makeItems(10, 4, "v2")
		grown := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 12), After: 0, CursorSeq: 5, Cursor: "5|2026-11-04"})
		if grown.Rewritten {
			t.Fatalf("grown v2 should not report rewritten: %+v", grown)
		}
		afterRegrow := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(5, 9), After: 10, CursorSeq: 10, Cursor: "10|2026-11-04"})
		if afterRegrow.Rewritten || afterRegrow.After != 10 {
			t.Fatalf("after regrowth to pre-rewrite seq must not report rewritten: %+v", afterRegrow)
		}
	})

	t.Run("concurrent_put_cannot_resurrect_committed_stale_cursor", func(t *testing.T) {
		h := &versionedHub{hub: &hub{items: makeItems(5, 4, "v1")}, history: "v1"}
		c := NewItemsCache()
		readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), Cursor: "5|2026-11-04"})

		h.history = "v2"
		h.items = makeItems(5, 4, "v2")
		rew := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 11), After: 0, CursorSeq: 5, Cursor: "5|2026-11-04"})
		if !rew.Rewritten {
			t.Fatalf("expected rewrite: %+v", rew)
		}

		// Start a concurrent ReadFast that snapshots staleCursors containing "5|2026-11-04"; during its hub read,
		// ReadDaily commits "5|2026-11-04". When ReadFast calls put(), it must not resurrect "5|2026-11-04".
		h.items = makeItems(6, 4, "v2")
		h.during = func() {
			c.CommitRewrite(ReadDaily, "m1", "s1", rew.RewriteGen, "5|2026-11-04")
		}
		fast := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 12), After: 0, CursorSeq: 5, Cursor: "5|2026-11-04"})
		if !fast.Rewritten || len(fast.Items) != 6 {
			t.Fatalf("concurrent fast: %+v", fast)
		}
		dailyAfter := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 12), After: 5, CursorSeq: 5, Cursor: "5|2026-11-04"})
		if dailyAfter.Rewritten || dailyAfter.After != 5 {
			t.Fatalf("daily after concurrent put resurrected stale cursor: %+v", dailyAfter)
		}
	})
}

func TestItemsCacheFastCommitPrunesFastStaleCursorBits(t *testing.T) {
	makeItems := func(n int, day int, text string) []hubapi.Item {
		out := make([]hubapi.Item, 0, n)
		for i := 1; i <= n; i++ {
			out = append(out, hubapi.Item{Seq: i, At: at(day, 9), Kind: hubapi.KindUser, Text: text})
		}
		return out
	}

	h := &versionedHub{hub: &hub{items: makeItems(5, 4, "v1")}, history: "v1"}
	c := NewItemsCache()
	readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 10), Cursor: "5|2026-11-04"})

	// Same-day rewrite ending at the same seq 5; ReadFast observes the rewrite first.
	h.history = "v2"
	h.items = makeItems(5, 4, "v2")
	fast := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 11), After: 0, CursorSeq: 5, Cursor: "5|2026-11-04"})
	if !fast.Rewritten || fast.RewriteGen == 0 {
		t.Fatalf("fast rewrite: %+v", fast)
	}

	// Committing ReadFast must clear maskFast from staleCursors while keeping maskDaily until ReadDaily commits.
	c.CommitRewrite(ReadFast, "m1", "s1", fast.RewriteGen, "")
	c.mu.Lock()
	gotMask := c.sessions["m1/s1"].staleCursors["5|2026-11-04"]
	c.mu.Unlock()
	if gotMask&maskFast != 0 || gotMask&maskDaily == 0 {
		t.Fatalf("staleCursors mask after fast commit = %#x, want maskDaily only", gotMask)
	}

	// With maskFast pruned, a subsequent ReadFast using the same-seq cursor must not force After to 0.
	fastAfter := readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(4, 11), After: 5, CursorSeq: 5, Cursor: "5|2026-11-04"})
	if fastAfter.Rewritten || fastAfter.After != 5 {
		t.Fatalf("fast after commit forced zero/rewrite: %+v", fastAfter)
	}

	// ReadDaily has not committed yet: it still receives Rewritten, and recording its stale cursor must not
	// re-introduce the already-committed maskFast bit.
	daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(4, 11), After: 5, CursorSeq: 5, Cursor: "5|2026-11-04"})
	if !daily.Rewritten || daily.After != 0 || daily.RewriteGen != fast.RewriteGen {
		t.Fatalf("uncommitted daily after fast commit: %+v", daily)
	}
	c.mu.Lock()
	gotMaskAfterDailyRead := c.sessions["m1/s1"].staleCursors["5|2026-11-04"]
	c.mu.Unlock()
	if gotMaskAfterDailyRead&maskFast != 0 || gotMaskAfterDailyRead&maskDaily == 0 {
		t.Fatalf("staleCursors mask after daily read = %#x, want maskDaily only", gotMaskAfterDailyRead)
	}

	// Once ReadDaily also commits, staleCursors is deleted completely.
	c.CommitRewrite(ReadDaily, "m1", "s1", daily.RewriteGen, "5|2026-11-04")
	c.mu.Lock()
	remaining := c.sessions["m1/s1"].staleCursors
	c.mu.Unlock()
	if len(remaining) != 0 {
		t.Fatalf("staleCursors after both readers commit = %v, want empty", remaining)
	}
}
