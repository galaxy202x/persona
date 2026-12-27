package kbhistory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestHistoryAnchorsSummaryCacheSkipsRepeatedParses(t *testing.T) {
	src := directChat(2)
	src.info = history.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	if st := ht.state("a"); !st.Finished() {
		t.Fatalf("listed chat not finished: %+v", st)
	}

	now := ht.clock.Now()
	u := unlistedNeed(ht.e.Selection(), testSource)
	since := ht.e.CutoffFor(u.Days).AddDate(-1, 0, 0)
	until := time.Date(now.UTC().Year(), 12, 31, 23, 59, 59, 0, time.UTC)
	c := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year:  now.UTC().Year(),
			Since: since,
			Until: until,
			Done:  true,
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "a", Source: testSource, Position: "1", At: now, Mine: true},
			{Chat: "a", Source: testSource, Position: "2", At: now, Mention: true},
		},
	}
	if err := saveHistoryAnchors(ht.data, testSource, c, now); err != nil {
		t.Fatal(err)
	}

	sel := ht.e.Selection()
	cfg := ht.d.cfg(t.Context()).Sources[0]
	info := src.info

	before := defaultAnchorSummaryCache.parseCount()
	for i := range 6 {
		why, _ := ht.d.historyBlock(cfg, &info, ht.e, sel)
		if why != "done" {
			t.Fatalf("iter %d historyBlock = %q, want done", i, why)
		}
		jobs := ht.driver.JobSnapshots(t.Context())
		if len(jobs) != 1 || string(jobs[0].State) != "completed" {
			t.Fatalf("iter %d JobSnapshots = %+v, want completed", i, jobs)
		}
	}
	if parses := defaultAnchorSummaryCache.parseCount() - before; parses != 1 {
		t.Fatalf("unchanged anchor file parsed %d times across repeated historyBlock/JobSnapshots calls, want 1", parses)
	}
}

func TestHistoryAnchorsSummaryCacheUpdatesOnAppendReplaceAndDelete(t *testing.T) {
	src := directChat(2)
	src.info = history.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()

	now := ht.clock.Now()
	u := unlistedNeed(ht.e.Selection(), testSource)
	since := ht.e.CutoffFor(u.Days).AddDate(-1, 0, 0)
	until := time.Date(now.UTC().Year(), 12, 31, 23, 59, 59, 0, time.UTC)
	c := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   false,
		Years: []historyAnchorYear{{
			Year:  now.UTC().Year(),
			Since: since,
			Until: until,
			Done:  false,
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "a", Source: testSource, Position: "1", At: now, Mine: true},
		},
	}
	if err := saveHistoryAnchors(ht.data, testSource, c, now); err != nil {
		t.Fatal(err)
	}

	sel := ht.e.Selection()
	cfg := ht.d.cfg(t.Context()).Sources[0]
	info := src.info
	p, ok, err := ht.e.LoadPlan(testSource)
	if err != nil || !ok {
		t.Fatalf("LoadPlan: ok=%v err=%v", ok, err)
	}

	before := defaultAnchorSummaryCache.parseCount()
	// Cold read parses once and sees Done=false.
	if why, _ := ht.d.historyBlock(cfg, &info, ht.e, sel); why != "" {
		t.Fatalf("incomplete anchors historyBlock = %q, want empty", why)
	}
	if jobs := ht.driver.JobSnapshots(t.Context()); len(jobs) != 1 || string(jobs[0].State) == "completed" {
		t.Fatalf("incomplete anchors JobSnapshots = %+v, want non-completed", jobs)
	}
	if parses := defaultAnchorSummaryCache.parseCount() - before; parses != 1 {
		t.Fatalf("initial parses = %d, want 1", parses)
	}

	// 1. In-process append delta updates cached summary in place (zero extra full-file parse)
	// and immediately reflects Done=true and newly discovered unlisted chat.
	c.Done = true
	c.Years[0].Done = true
	c.addAnchor(history.HistoryAnchor{Chat: "unlisted-1", Source: testSource, Position: "9", At: now, Mine: true})
	if err := saveHistoryAnchors(ht.data, testSource, c, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	sum, err := loadHistoryAnchorsSummary(ht.data, testSource)
	if err != nil {
		t.Fatal(err)
	}
	if !sum.Done || len(sum.unlistedChats(p)) != 1 || sum.unlistedChats(p)[0].ID != "unlisted-1" {
		t.Fatalf("after append: done=%v unlisted=%+v", sum.Done, sum.unlistedChats(p))
	}
	if why, _ := ht.d.historyBlock(cfg, &info, ht.e, sel); why != "" {
		t.Fatalf("unlisted chat present: historyBlock = %q, want empty", why)
	}
	if parses := defaultAnchorSummaryCache.parseCount() - before; parses != 1 {
		t.Fatalf("append delta triggered unexpected full re-parse: parses = %d, want 1", parses)
	}

	// 2. External replacement (atomic rename to a new inode) invalidates cache and reflects updated state.
	path := historyAnchorsPath(ht.data, testSource)
	replaced := &historyAnchorsCache{
		Format: historyAnchorFormat,
		Source: testSource,
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year:  now.UTC().Year(),
			Since: since,
			Until: until,
			Done:  true,
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "a", Source: testSource, Position: "1", At: now, Mine: true},
		},
	}
	tmpPath := filepath.Join(filepath.Dir(path), "anchors-replace.tmp")
	if err := writeJSONFile(tmpPath, replaced); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		t.Fatal(err)
	}
	if why, _ := ht.d.historyBlock(cfg, &info, ht.e, sel); why != "done" {
		t.Fatalf("after atomic replace: historyBlock = %q, want done", why)
	}
	if jobs := ht.driver.JobSnapshots(t.Context()); len(jobs) != 1 || string(jobs[0].State) != "completed" {
		t.Fatalf("after atomic replace: JobSnapshots = %+v, want completed", jobs)
	}
	afterReplaceParses := defaultAnchorSummaryCache.parseCount() - before
	if afterReplaceParses != 2 {
		t.Fatalf("parses after external replace = %d, want 2", afterReplaceParses)
	}

	// 3. Corrupt overwrite invalidates cache and surfaces parse error instead of stale healthy data.
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadHistoryAnchorsSummary(ht.data, testSource); err == nil {
		t.Fatal("expected parse error after corrupt overwrite")
	}

	// 4. Deletion evicts cached entry immediately and returns empty unfinished summary.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	missing, err := loadHistoryAnchorsSummary(ht.data, testSource)
	if err != nil {
		t.Fatalf("after delete loadHistoryAnchorsSummary: %v", err)
	}
	if missing.Done || len(missing.unlistedChats(p)) != 0 {
		t.Fatalf("after delete expected empty summary, got done=%v unlisted=%+v", missing.Done, missing.unlistedChats(p))
	}
	if jobs := ht.driver.JobSnapshots(t.Context()); len(jobs) != 1 || string(jobs[0].State) != "completed" {
		t.Fatalf("after delete JobSnapshots = %+v, want completed (missing anchor file)", jobs)
	}
}

func TestHistoryAnchorsSummaryCacheConcurrentReadWriteRace(t *testing.T) {
	src := directChat(2)
	src.info = history.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()

	now := ht.clock.Now()
	u := unlistedNeed(ht.e.Selection(), testSource)
	since := ht.e.CutoffFor(u.Days).AddDate(-1, 0, 0)
	until := time.Date(now.UTC().Year(), 12, 31, 23, 59, 59, 0, time.UTC)
	c := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   false,
		Years: []historyAnchorYear{{
			Year:  now.UTC().Year(),
			Since: since,
			Until: until,
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "a", Source: testSource, Position: "1", At: now, Mine: true},
		},
	}
	if err := saveHistoryAnchors(ht.data, testSource, c, now); err != nil {
		t.Fatal(err)
	}

	sel := ht.e.Selection()
	cfg := ht.d.cfg(t.Context()).Sources[0]
	info := src.info

	stop := make(chan struct{})
	var wg sync.WaitGroup
	// Concurrent readers across JobSnapshots, historyBlock, and direct summary loads.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = ht.driver.JobSnapshots(t.Context())
				d := historyDriver{data: ht.data}
				_, _ = d.historyBlock(cfg, &info, ht.e, sel)
				_, _ = loadHistoryAnchorsSummary(ht.data, testSource)
			}
		}()
	}

	// Sequential writer performing appends, compactions, and a final done state.
	for i := range 20 {
		c.addAnchor(history.HistoryAnchor{
			Chat:     fmt.Sprintf("chat-%d", i%5),
			Source:   testSource,
			Position: fmt.Sprintf("%d", i+10),
			At:       now.Add(time.Duration(i) * time.Second),
			Mine:     true,
		})
		if i%7 == 0 {
			c.needsCompact = true
		}
		if err := saveHistoryAnchors(ht.data, testSource, c, now.Add(time.Duration(i+1)*time.Second)); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("saveHistoryAnchors iter %d: %v", i, err)
		}
	}
	c.Done = true
	c.Years[0].Done = true
	if err := saveHistoryAnchors(ht.data, testSource, c, now.Add(time.Minute)); err != nil {
		close(stop)
		wg.Wait()
		t.Fatal(err)
	}

	close(stop)
	wg.Wait()

	final, err := loadHistoryAnchorsSummary(ht.data, testSource)
	if err != nil {
		t.Fatal(err)
	}
	if !final.Done {
		t.Fatalf("final summary Done = false, want true")
	}
}

func TestHistoryAnchorsSummaryCacheBoundedEviction(t *testing.T) {
	cache := newAnchorSummaryCache(4)
	now := time.Now().UTC()
	for i := range 10 {
		dir := t.TempDir()
		src := fmt.Sprintf("src-%d", i)
		c := &historyAnchorsCache{
			Source:  src,
			Done:    true,
			Anchors: []history.HistoryAnchor{{Chat: "c1", Position: "1", At: now, Mine: true}},
		}
		if err := saveHistoryAnchors(dir, src, c, now); err != nil {
			t.Fatal(err)
		}
		if _, err := cache.load(historyAnchorsPath(dir, src), src); err != nil {
			t.Fatal(err)
		}
	}
	cache.mu.Lock()
	gotEntries := len(cache.entries)
	cache.mu.Unlock()
	if gotEntries > 4 {
		t.Fatalf("cache entries = %d, want <= 4", gotEntries)
	}
}

func TestHistoryAnchorsSummaryCacheSingleflightCoalescesSameStamp(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	c := &historyAnchorsCache{
		Source:  testSource,
		Done:    true,
		Anchors: []history.HistoryAnchor{{Chat: "c1", Position: "1", At: now, Mine: true}},
	}
	if err := saveHistoryAnchors(dir, testSource, c, now); err != nil {
		t.Fatal(err)
	}
	path := historyAnchorsPath(dir, testSource)

	cache := newAnchorSummaryCache(8)

	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		var startOnce sync.Once
		cache.parseFn = func(p, src string) (*historyAnchorsSummary, bool, anchorFileStamp, error) {
			startOnce.Do(func() { close(started) })
			<-release
			return parseHistoryAnchorsSummary(p, src)
		}

		const readers = 4
		results := make(chan *historyAnchorsSummary, readers)
		errs := make(chan error, readers)
		var wg sync.WaitGroup

		// Start the first reader and wait until it is inside parseFn with inFlight registered.
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := cache.load(path, testSource)
			errs <- err
			results <- s
		}()
		<-started

		// Launch additional concurrent readers for the same unchanged stamp; all must join the in-flight call.
		for range readers - 1 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s, err := cache.load(path, testSource)
				errs <- err
				results <- s
			}()
		}

		// Block deterministically until every follower goroutine is parked on the in-flight channel.
		synctest.Wait()
		close(release)
		wg.Wait()
		close(errs)
		close(results)

		for err := range errs {
			if err != nil {
				t.Fatalf("singleflight load error: %v", err)
			}
		}
		for s := range results {
			if s == nil || !s.Done || s.Source != testSource {
				t.Fatalf("unexpected singleflight summary: %+v", s)
			}
		}
	})
	if got := cache.parseCount(); got != 1 {
		t.Fatalf("singleflight parses = %d, want 1", got)
	}
}

func TestHistoryAnchorsSummaryCacheCleanJournalFalseEvictsOnAppend(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	// Legacy Format 0 document has cleanJournal=false even though it is cacheable for unchanged reads.
	legacy := &historyAnchorsCache{
		Format:  0,
		Source:  testSource,
		Done:    true,
		Anchors: []history.HistoryAnchor{{Chat: "legacy-chat", Position: "1", At: now, Mine: true}},
	}
	path := historyAnchorsPath(dir, testSource)
	if err := writeJSONFile(path, legacy); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stamp := anchorStampFromInfo(info)

	cache := newAnchorSummaryCache(8)
	s1, err := cache.load(path, testSource)
	if err != nil || !s1.Done {
		t.Fatalf("first legacy load: s=%+v err=%v", s1, err)
	}
	s2, err := cache.load(path, testSource)
	if err != nil || !s2.Done {
		t.Fatalf("second legacy load: s=%+v err=%v", s2, err)
	}
	if got := cache.parseCount(); got != 1 {
		t.Fatalf("unchanged legacy parses = %d, want 1", got)
	}

	// applyAppend against a cleanJournal=false entry must evict instead of patching in place.
	cache.applyAppend(path, testSource, stamp, stamp, true, historyAnchorDelta{
		V:    historyAnchorDeltaVersion,
		Done: false,
	})
	if _, err := cache.load(path, testSource); err != nil {
		t.Fatal(err)
	}
	if got := cache.parseCount(); got != 2 {
		t.Fatalf("parses after applyAppend on cleanJournal=false = %d, want 2 (evicted)", got)
	}
}

func TestHistoryAnchorsSummaryCacheParseErrorNotCachedAndRecovers(t *testing.T) {
	dir := t.TempDir()
	path := historyAnchorsPath(dir, testSource)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{broken json"), 0o600); err != nil {
		t.Fatal(err)
	}

	cache := newAnchorSummaryCache(8)
	if _, err := cache.load(path, testSource); err == nil {
		t.Fatal("first corrupt load unexpectedly succeeded")
	}
	// Errors must never be cached: a second read of the corrupt file retries parsing.
	if _, err := cache.load(path, testSource); err == nil {
		t.Fatal("second corrupt load unexpectedly succeeded")
	}
	if got := cache.parseCount(); got != 2 {
		t.Fatalf("corrupt parses = %d, want 2 (errors must not be cached)", got)
	}

	// Repair the file and verify immediate recovery plus caching on subsequent reads.
	now := time.Now().UTC()
	repaired := &historyAnchorsCache{
		Source:  testSource,
		Done:    true,
		Anchors: []history.HistoryAnchor{{Chat: "repaired", Position: "1", At: now, Mine: true}},
	}
	if err := saveHistoryAnchors(dir, testSource, repaired, now); err != nil {
		t.Fatal(err)
	}
	got1, err := cache.load(path, testSource)
	if err != nil || !got1.Done {
		t.Fatalf("repaired load 1: s=%+v err=%v", got1, err)
	}
	got2, err := cache.load(path, testSource)
	if err != nil || !got2.Done {
		t.Fatalf("repaired load 2: s=%+v err=%v", got2, err)
	}
	if got := cache.parseCount(); got != 3 {
		t.Fatalf("parses after repair + cached hit = %d, want 3", got)
	}
}

func TestHistoryAnchorsSummaryCacheAppendPostOKCheckAndEviction(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	c := &historyAnchorsCache{
		Source:  testSource,
		Done:    false,
		Anchors: []history.HistoryAnchor{{Chat: "c1", Position: "1", At: now, Mine: true}},
	}
	if err := saveHistoryAnchors(dir, testSource, c, now); err != nil {
		t.Fatal(err)
	}
	path := historyAnchorsPath(dir, testSource)
	cache := newAnchorSummaryCache(8)
	if _, err := cache.load(path, testSource); err != nil {
		t.Fatal(err)
	}
	if cache.parseCount() != 1 {
		t.Fatalf("initial parses = %d, want 1", cache.parseCount())
	}

	// Clean appendSynced verifies exact byte length and same inode, setting postOK=true.
	deltaLine := []byte(`{"v":1,"updated_at":"2026-12-26T12:00:01Z","done":true}` + "\n")
	app, err := appendSynced(path, deltaLine)
	if err != nil {
		t.Fatal(err)
	}
	if !app.postOK || app.newSize != app.appendOff+int64(len(deltaLine)) {
		t.Fatalf("clean appendSynced: postOK=%v off=%d newSize=%d deltaLen=%d", app.postOK, app.appendOff, app.newSize, len(deltaLine))
	}

	// When postOK is false (e.g., concurrent external append shifted newSize or inode), applyAppend must evict.
	cache.applyAppend(path, testSource, app.preStamp, app.postStamp, false, historyAnchorDelta{V: historyAnchorDeltaVersion, Done: true})
	sum, err := cache.load(path, testSource)
	if err != nil || !sum.Done {
		t.Fatalf("post-eviction reload: sum=%+v err=%v", sum, err)
	}
	if cache.parseCount() != 2 {
		t.Fatalf("parses after postOK=false eviction = %d, want 2", cache.parseCount())
	}

	// Parse error via injected parseFn must not poison cache.
	cache2 := newAnchorSummaryCache(8)
	cache2.parseFn = func(string, string) (*historyAnchorsSummary, bool, anchorFileStamp, error) {
		return nil, false, anchorFileStamp{}, errors.New("synthetic parse error")
	}
	if _, err := cache2.load(path, testSource); err == nil {
		t.Fatal("expected synthetic parse error")
	}
	cache2.mu.Lock()
	cached := len(cache2.entries)
	cache2.mu.Unlock()
	if cached != 0 {
		t.Fatalf("error path cached %d entries, want 0", cached)
	}
}
