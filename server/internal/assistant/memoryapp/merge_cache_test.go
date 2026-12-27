package memoryapp

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

func TestMemoryExtensionCachePartialRefresh(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	source := func(id, text string) SourceRead {
		page := wire.MemoryEntriesResult{Tagged: true}
		if text != "" {
			page.Entries = []wire.MemoryEntry{{ID: id, Text: text, Status: "active", Standing: true}}
		}
		return ReadSource(id, id, []wire.MemoryEntriesResult{page}, nil, false, false)
	}
	broken := ReadSource("qa-b", "qa-b", nil, nil, false, true)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	reads := []SourceRead{source("qa-a", "old"), source("qa-b", "other")}
	cache := memrecall.NewBatchCache(func(context.Context) (Merged, memrecall.ReadOutcome) {
		b := MergeSources(reads)
		return b, b.Outcome()
	}, func() uint64 { return 1 }, func(b Merged) bool { return len(b.Entries()) > 0 }, func() time.Time { return now })
	wait := func() Merged {
		t.Helper()
		if err := cache.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		return cache.Cached(ctx)
	}
	cache.NotifyChange(ctx)
	if b := wait(); len(b.Entries()) != 2 {
		t.Fatalf("initial batch: %+v", b)
	}
	reads = []SourceRead{source("qa-a", "corrected"), broken}
	cache.NotifyChange(ctx)
	if got := wait().Entries(); len(got) != 1 || got[0].Assistant("").Text != "corrected" {
		t.Fatalf("another provider's outage masked a correction: %+v", got)
	}
	reads = []SourceRead{source("qa-a", ""), broken}
	cache.NotifyChange(ctx)
	if b := wait(); len(b.Entries()) != 0 || len(b.Names()) != 0 {
		t.Fatalf("withdrawn memory survived a successful empty read: %+v", b)
	}
	if cache.Failures() != 2 {
		t.Fatal("partial reads must keep the retry backoff")
	}
	reads = []SourceRead{source("qa-a", ""), source("qa-b", "recovered")}
	now = now.Add(2 * memrecall.CacheRetryBase)
	cache.Cached(ctx)
	if got := wait().Entries(); len(got) != 1 || got[0].Assistant("").Text != "recovered" || cache.Failures() != 0 {
		t.Fatalf("recovery: %+v", got)
	}
}
