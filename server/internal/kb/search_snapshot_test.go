package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func buildBoundArchive(t testing.TB, n int) *Engine {
	t.Helper()
	e, dir := tierTestEngine(t)
	now := time.Date(2026, 3, 12, 0, 0, 0, 0, time.UTC)
	e.SetClock(func() time.Time { return now })
	for i := range n {
		date := now.AddDate(0, 0, i-n)
		title, body := "Archive", "sandstone"
		if i%7 == 0 || i == n-1 {
			title, body = "sandstone", "Notes"
		}
		if i%17 == 0 {
			body = "sand stone scattered"
		}
		tierWrite(t, dir, fmt.Sprintf("docs/file-%05d.json", i), fmt.Sprintf(`{"id":"file-%05d","title":%q,"content":%q,"modified_at":%q}`, i, title, body, date.Format(time.RFC3339)))
	}
	tierWrite(t, dir, "projects/example/summary.md", "sandstone\ncedar\nchalk\n")
	tierWrite(t, dir, "recordings/example/meta.json", `{"id":"example","title":"Workshop","started_at":"2026-03-10T00:00:00Z"}`)
	tierWrite(t, dir, "recordings/example/transcript.md", "quarryvisit sandstone\n")
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestSearchBoundParityAndGlobalPriority(t *testing.T) {
	for _, n := range []int{67, 1100} {
		e := buildBoundArchive(t, n)
		want := stage1SearchCoverage(e, "sandstone", nil)
		smallSegments(t)
		updateIndex(t, e)
		cold := &Engine{Store: e.Store}
		cold.SetClock(e.now)
		got := stage1SearchCoverage(cold, "sandstone", nil)
		if !reflect.DeepEqual(got, want) || !strings.Contains(got.text, fmt.Sprintf("file-%05d", n-1)) {
			t.Fatalf("ranking or coverage changed: %+v vs %+v", got, want)
		}
		if n > 1000 && e.Store.search.directory.Load() != nil && cold.find.reads.Load() >= int64(n) {
			t.Fatal("the best title in the last batch did not prune any reads")
		}
		for _, q := range []string{"cedar chalk", "quarryvisit", "chalk sandstone", "absentword"} {
			fast := stage1SearchCoverage(cold, q, nil)
			e.Store.search.broken.Store(true)
			full := stage1SearchCoverage(e, q, nil)
			e.Store.search.broken.Store(false)
			if !reflect.DeepEqual(fast, full) {
				t.Fatalf("%s: %+v vs %+v", q, fast, full)
			}
		}
	}
}

func TestSearchPhysicalSnapshotInvalidation(t *testing.T) {
	e := buildBoundArchive(t, 32)
	updateIndex(t, e)
	req := newSearchRequest(t.Context(), e, "", false, nil)
	filter := e.searchFilter(words("quarryvisit"))
	req.prepare(filter)
	if req.directory != nil && (req.didWalk || len(req.order.files) != 1) {
		t.Fatalf("unexpected candidate vector: %d", len(req.order.files))
	}
	writeOld(t, e, "docs/file-00000.json", `{"id":"one","title":"externaladdition"}`, 2*time.Hour)
	writeOld(t, e, "docs/brandnew.md", "externaladdition", 2*time.Hour)
	if got := stage1SearchCoverage(e, "externaladdition", nil); got.total != 2 {
		t.Fatalf("missed an external edit: %+v", got)
	}
	e.Store.bumpMutationVersion()
	req.prepare(filter)
	if !req.didWalk {
		t.Fatal("store version drift retained an old snapshot")
	}
	updateIndex(t, e)
	if v, _, _ := e.Store.verifiedDirectory(filter.snap); v != nil {
		t.Fatal("accepted a superseded segment set")
	}
	v := e.Store.search.directory.Load()
	if v != nil {
		v.mu.Lock()
		v.watch.close()
		v.mu.Unlock()
	}
	if got := stage1SearchCoverage(e, "externaladdition", nil); got.total != 2 {
		t.Fatal(got)
	}
}

func TestSourceHintFallback(t *testing.T) {
	e := buildBoundArchive(t, 19)
	smallSegments(t)
	updateIndex(t, e)
	const rel = "docs/file-00018.json"
	want := stage1SearchCoverage(e, "sandstone", nil)
	snap := e.Store.search.current()
	if v := e.Store.search.directory.Load(); v != nil {
		hint := v.hints[rel]
		for _, bad := range []sourceHint{{}, {stamp: fileTime{mod: 1, ok: true}, at: time.Unix(1, 0)}, {stamp: hint.stamp}} {
			v.hints[rel] = bad
			if got := stage1SearchCoverage(e, "sandstone", nil); !reflect.DeepEqual(got, want) {
				t.Fatal(got)
			}
		}
		delete(v.hints, rel)
		if got := stage1SearchCoverage(e, "sandstone", nil); !reflect.DeepEqual(got, want) {
			t.Fatal(got)
		}
	}
	if err := os.WriteFile(snap.segs[0].path, []byte("damaged segment"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := stage1SearchCoverage(e, "sandstone", nil); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestRecordingIndexAndCacheHonorBothJournals(t *testing.T) {
	for _, journal := range []string{recordingJournal, kbdocCommitJournalFile} {
		t.Run(journal, func(t *testing.T) {
			e := buildBoundArchive(t, 2)
			updateIndex(t, e)
			const rel = "recordings/example/transcript.md"
			if _, ok := indexHolds(t, e.Store.Dir)[rel]; !ok {
				t.Fatal("clean transcript not indexed")
			}
			load := func() *recordingProjection {
				r := e.Store.recordingSearchSourceContext(t.Context())
				r.shared = &e.find
				return r.projection("example")
			}
			old := load()
			if load() != old {
				t.Fatal("clean recording was not reused")
			}
			before, err := e.Store.recordingDiskSnapshot("example")
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(recordingUndo{Version: 1, ID: "example", Files: before})
			if err != nil {
				t.Fatal(err)
			}
			tierWrite(t, e.Store.Dir, "recordings/example/"+journal, string(data))
			writeOld(t, e, rel, "unacceptedtranscript", 2*time.Hour)
			writeOld(t, e, "recordings/example/meta.json", `{"id":"example","title":"unacceptedtitle"}`, 2*time.Hour)
			updateIndex(t, e)
			if load() == old {
				t.Fatal("journal reused a clean cache entry")
			}
			for _, q := range []string{"quarryvisit", "unacceptedtranscript", "unacceptedtitle"} {
				got := stage1SearchCoverage(e, q, nil)
				if (got.hitCount > 0) != (q == "quarryvisit") {
					t.Fatalf("%s: %+v", q, got)
				}
			}
			if indexEverHolds(t, e.Store.Dir, rel, gramKey('u', 'n', 'a')) {
				t.Fatal("rejected text entered postings")
			}
			tierWrite(t, e.Store.Dir, "recordings/example/"+journal, "{")
			if got := stage1SearchCoverage(e, "unacceptedtranscript", nil); got.total != 0 {
				t.Fatal(got)
			}
		})
	}
}

func TestSearchTextBudgetAndConcurrentAdmission(t *testing.T) {
	e := buildBoundArchive(t, 12)
	updateIndex(t, e)
	p := func(i int) string { return filepath.Join(e.Store.Dir, fmt.Sprintf("docs/file-%05d.json", i)) }
	first, _, ok := e.find.text(p(0), 1)
	if !ok {
		t.Fatal("missing file")
	}
	limit := int64(first.cost()*2 + 64)
	e.SetFindCacheLimits(limit, 128)
	for _, i := range []int{1, 0, 2, 2} {
		e.find.text(p(i), 1)
	}
	if e.find.texts[p(2)] == nil || e.find.texts[p(0)] == nil || e.find.texts[p(1)] != nil {
		t.Fatal("second touch failed to replace the least recent entry")
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 12 {
				e.find.text(p((i+j)%12), 2)
				e.SetFindCacheLimits(limit, 128)
				if got := stage1SearchCoverage(e, "quarryvisit", nil); got.total != 1 {
					t.Errorf("lost recording: %+v", got)
				}
			}
		}()
	}
	wg.Wait()
	n, bytes := 0, 0
	for entry := e.find.oldest; entry != nil; entry = entry.newer {
		n++
		if n > len(e.find.texts) {
			t.Fatal("cycle in cache")
		}
		bytes += entry.cost()
	}
	if bytes != e.find.bytes || int64(bytes) > limit || n != len(e.find.texts) {
		t.Fatalf("entries %d, retained %d, charged %d", n, bytes, e.find.bytes)
	}
}

func BenchmarkSearchBounded(b *testing.B) {
	for _, q := range []string{"sandstone", "cedar chalk", "quarryvisit"} {
		for _, indexed := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/indexed=%v", q, indexed), func(b *testing.B) {
				e := buildBoundArchive(b, 1200)
				if indexed {
					if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportAllocs()
				for b.Loop() {
					if got := stage1SearchCoverage(e, q, nil); got.hitCount == 0 {
						b.Fatal(got)
					}
				}
			})
		}
	}
}

// Publish at the first cancellation boundary inside searchTieredOnce, after
// the outer search has started but before either path acquires a directory.
type publishDirectoryContext struct {
	context.Context
	publish func()
}

func (c publishDirectoryContext) Err() error {
	c.publish()
	return c.Context.Err()
}

func TestSearchRechecksDirectoryPublishedDuringRun(t *testing.T) {
	for _, query := range []string{"granite", "granite arch"} {
		t.Run(query, func(t *testing.T) {
			e, dir := stage1Engine(t)
			rel := stage1Doc(t, dir, "first", "granite arch", "initial")
			updateIndex(t, e)
			ix := &e.Store.search
			v := ix.directory.Swap(nil)
			if v == nil {
				t.Skip("filesystem has no synchronous directory watch")
			}
			ctx := publishDirectoryContext{t.Context(), sync.OnceFunc(func() { ix.directory.Store(v) })}
			var calls atomic.Int32
			skip := func(path string) bool {
				if path == rel && calls.Add(1) == 1 {
					// The file vector has already been selected. This external
					// write changes the watch revision without a Store mutation.
					if err := os.WriteFile(filepath.Join(dir, "docs", "second.json"), []byte(`{"id":"second","title":"granite arch","content":"added"}`), 0600); err != nil {
						t.Error(err)
					}
				}
				return false
			}
			coverage := &searchCoverage{maxCount: 500, outward: true}
			report := e.searchTieredCovered(ctx, coverage, query, KindDoc, false, 10, skip)
			if calls.Load() != 2 || len(report.Hits) != 2 || coverage.total != 2 || !coverage.outward || coverage.maxCount != 500 {
				t.Fatalf("expected one fresh walk with fresh coverage, got checks=%d hits=%v coverage=%+v", calls.Load(), report.Hits, coverage)
			}
		})
	}
}

func TestSearchRetainsFirstDirectoryRevisionAcrossRounds(t *testing.T) {
	e, dir := stage1Engine(t)
	stage1Doc(t, dir, "first", "granite", "initial")
	updateIndex(t, e)
	var used directoryUse
	ctx := context.WithValue(t.Context(), directoryUseKey{}, &used)
	req := newSearchRequest(ctx, e, KindDoc, false, nil)
	filter := e.searchFilter(words("granite"))
	req.prepare(filter)
	if req.directory == nil {
		t.Skip("filesystem has no synchronous directory watch")
	}
	if used.stale(e.Store) {
		t.Fatal("stable directory forced a retry")
	}
	stage1Doc(t, dir, "second", "granite", "added")
	req.prepare(filter)
	if len(req.order.files) != 2 || !used.stale(e.Store) {
		t.Fatal("later acquisition masked the first round's stale revision")
	}
}

const calendarRecordingMeta = `{"id":"example","kind":"meeting","writer":{},"started_at":"2026-03-10T00:00:00Z"}`

func TestIndexRechecksTranscriptMetadataAfterLook(t *testing.T) {
	for _, change := range []string{"removed", "calendar"} {
		t.Run(change, func(t *testing.T) {
			e := buildBoundArchive(t, 1)
			meta := e.Store.path(KindRecording, "example", "meta.json")
			var changed bool
			e.Store.search.hook = func(moment, _ string) {
				if moment != hookLooked {
					return
				}
				changed = true
				var err error
				if change == "removed" {
					err = os.Remove(meta)
				} else {
					err = os.WriteFile(meta, []byte(calendarRecordingMeta), 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			updateIndex(t, e)
			if !changed {
				t.Fatal("metadata was not replaced between look and read")
			}
			if _, exists := indexHolds(t, e.Store.Dir)["recordings/example/transcript.md"]; exists {
				t.Fatal("physical transcript indexed after its metadata changed")
			}
		})
	}
}

func TestRecordingProjectionChangesOnRezone(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "recordings/example/meta.json", calendarRecordingMeta)
	tierWrite(t, dir, "recordings/example/segments.json", "[]")
	tierWrite(t, dir, "recordings/example/transcript.md", "legacy transcript")
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	load := func() *recordingProjection {
		r := e.Store.recordingSearchSourceContext(t.Context())
		r.shared = &e.find
		return r.projection("example")
	}
	if _, err := e.Store.Rezone(time.UTC); err != nil {
		t.Fatal(err)
	}
	first := load()
	if load() != first || !strings.Contains(first.texts["transcript.md"].raw, "UTC") {
		t.Fatal("expected a cached calendar transcript in UTC")
	}
	if _, err := e.Store.Rezone(time.FixedZone("TestEast", 3600)); err != nil {
		t.Fatal(err)
	}
	second := load()
	if second == first || !strings.Contains(second.texts["transcript.md"].raw, "TestEast") || load() != second {
		t.Fatal("calendar transcript retained its previous zone")
	}
}

func TestFindCacheDropsOversizedReplacements(t *testing.T) {
	var e Engine
	c := &e.find
	old := []fileStat{{path: "old.json"}}
	one := map[string]Entry{"first": {}}
	e.SetFindCacheLimits(512, knownCacheBytes(old, one))
	c.entries(old, func() map[string]Entry { return one })
	if c.known == nil {
		t.Fatal("missing original metadata")
	}
	larger := []fileStat{{path: "old.json"}, {path: "new.json"}}
	list := func() map[string]Entry { return map[string]Entry{"first": {}, "second": {}} }
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.entriesContext(ctx, larger, list)
	if c.known == nil {
		t.Fatal("canceled rebuild evicted the previous snapshot")
	}
	if got := c.entries(larger, list); len(got) != 2 || c.metas != nil || c.known != nil || c.knownOverBudget.Load() != 1 {
		t.Fatal("oversized rebuild retained stale metadata")
	}

	st := fileStat{path: "page.md"}
	c.admit(&findText{stat: st, raw: "small", same: true})
	if c.texts[st.path] == nil {
		t.Fatal("missing original text")
	}
	c.admit(&findText{stat: st, raw: strings.Repeat("x", 1024), same: true})
	if c.bytes != 0 || c.oldest != nil || c.newest != nil || len(c.texts) != 0 {
		t.Fatal("oversized replacement retained the previous text")
	}
}
