package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestKBExtReadCacheHitWriteInvalidationAndCloneIsolation(t *testing.T) {
	f := newFakeHub()
	f.grants = map[string]DocGrant{"reader-ext": docGrant{}}
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	now := time.Now().UTC().Truncate(time.Second)
	if err := e.Store.PutChat(&kb.Chat{
		ID:        "chat-1",
		Source:    "chat",
		SourceID:  "1",
		Kind:      "group",
		Name:      "Project Thread",
		SourceURL: "https://example.com/org/repo/pull/1",
		State:     "open",
		StateAt:   now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&kb.Project{
		Slug:    "proj-alpha",
		Name:    "Alpha",
		OneLine: "Initial summary",
		Chats:   []string{"chat-1"},
		Tagging: kb.Tagging{Tags: []string{"core"}},
	}); err != nil {
		t.Fatal(err)
	}

	ctx := assistantwire.WithEntriesReader(context.Background(), "reader-ext")
	listParams := json.RawMessage(`{"kind":"projects","limit":10}`)

	out1, ok, err := s.Request(ctx, assistantwire.MethodKBList, listParams)
	if !ok || err != nil {
		t.Fatalf("first kb.list: ok=%v err=%v", ok, err)
	}
	res1 := out1.(assistantwire.KBListResult)
	if res1.Total != 1 || res1.Items[0].Name != "Alpha" {
		t.Fatalf("first kb.list result = %+v", res1)
	}
	if s.extReads.misses.Load() != 1 || s.extReads.hits.Load() != 0 {
		t.Fatalf("counters after first list: misses=%d hits=%d", s.extReads.misses.Load(), s.extReads.hits.Load())
	}

	// Mutating the caller's returned slices must not poison the cached entry.
	res1.Items[0].Tags[0] = "tampered"
	res1.Tags[0] = "tampered"

	out2, ok, err := s.Request(ctx, assistantwire.MethodKBList, listParams)
	if !ok || err != nil {
		t.Fatalf("second kb.list: ok=%v err=%v", ok, err)
	}
	res2 := out2.(assistantwire.KBListResult)
	if s.extReads.hits.Load() != 1 || s.extReads.misses.Load() != 1 {
		t.Fatalf("counters after second list: misses=%d hits=%d", s.extReads.misses.Load(), s.extReads.hits.Load())
	}
	if res2.Items[0].Tags[0] != "core" || res2.Tags[0] != "core" {
		t.Fatalf("cached entry was mutated by prior caller: %+v", res2)
	}

	// kb.get caches and isolates Detail copies as well.
	getParams := json.RawMessage(`{"kind":"projects","id":"proj-alpha"}`)
	g1, ok, err := s.Request(ctx, assistantwire.MethodKBGet, getParams)
	if !ok || err != nil {
		t.Fatalf("first kb.get: ok=%v err=%v", ok, err)
	}
	if g1.(assistantwire.KBGetResult).Detail == nil {
		t.Fatal("first kb.get returned nil detail")
	}
	g1.(assistantwire.KBGetResult).Detail.Meta[0] = '!'
	g2, ok, err := s.Request(ctx, assistantwire.MethodKBGet, getParams)
	if !ok || err != nil || g2.(assistantwire.KBGetResult).Detail == nil {
		t.Fatalf("second kb.get: ok=%v err=%v", ok, err)
	}
	if !json.Valid(g2.(assistantwire.KBGetResult).Detail.Meta) {
		t.Fatal("caller changed cached metadata")
	}
	if s.extReads.hits.Load() != 2 {
		t.Fatalf("expected kb.get cache hit, hits=%d", s.extReads.hits.Load())
	}

	// Writing to the store bumps MutationVersion and invalidates cached reads immediately.
	if err := e.Store.PutProject(&kb.Project{
		Slug:    "proj-alpha",
		Name:    "Alpha Renamed",
		OneLine: "Updated summary",
		Chats:   []string{"chat-1"},
		Tagging: kb.Tagging{Tags: []string{"core"}},
	}); err != nil {
		t.Fatal(err)
	}
	out3, ok, err := s.Request(ctx, assistantwire.MethodKBList, listParams)
	if !ok || err != nil {
		t.Fatalf("third kb.list: ok=%v err=%v", ok, err)
	}
	res3 := out3.(assistantwire.KBListResult)
	if res3.Items[0].Name != "Alpha Renamed" {
		t.Fatalf("stale result after write: got %q, want %q", res3.Items[0].Name, "Alpha Renamed")
	}
	if s.extReads.misses.Load() != 3 {
		t.Fatalf("expected cache miss after store write, misses=%d", s.extReads.misses.Load())
	}
}

func TestKBExtReadCacheTTLExpiryAndGrantIsolation(t *testing.T) {
	f := newFakeHub()
	f.grants = map[string]DocGrant{
		"ext-a": docGrant{categories: []string{"health"}},
		"ext-b": docGrant{},
	}
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	s.extReads.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	if err := e.Store.PutItem(&kb.Item{
		Kind:      kb.KindDoc,
		ID:        "doc-health",
		Title:     "Wellness Notes",
		Sensitive: true,
		Category:  "health",
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutItem(&kb.Item{
		Kind:  kb.KindDoc,
		ID:    "doc-public",
		Title: "Public Notes",
	}); err != nil {
		t.Fatal(err)
	}

	params := json.RawMessage(`{"kind":"docs","limit":10}`)
	ctxA := assistantwire.WithEntriesReader(context.Background(), "ext-a")
	ctxB := assistantwire.WithEntriesReader(context.Background(), "ext-b")

	outA, _, err := s.Request(ctxA, assistantwire.MethodKBList, params)
	if err != nil || outA.(assistantwire.KBListResult).Total != 2 {
		t.Fatalf("ext-a with health grant: %+v (%v)", outA, err)
	}
	outB, _, err := s.Request(ctxB, assistantwire.MethodKBList, params)
	if err != nil || outB.(assistantwire.KBListResult).Total != 1 {
		t.Fatalf("ext-b without health grant saw sensitive doc: %+v (%v)", outB, err)
	}

	// Revoking ext-a's health grant immediately misses the cache and hides the sensitive doc.
	f.grants["ext-a"] = docGrant{}
	outARevoked, _, err := s.Request(ctxA, assistantwire.MethodKBList, params)
	if err != nil || outARevoked.(assistantwire.KBListResult).Total != 1 {
		t.Fatalf("ext-a after grant revocation still saw sensitive doc: %+v (%v)", outARevoked, err)
	}

	// Advancing past TTL expires the entry even without a store write.
	missesBefore := s.extReads.misses.Load()
	clockMu.Lock()
	curTime = curTime.Add(kbExtReadCacheTTL + time.Second)
	clockMu.Unlock()
	if _, _, err := s.Request(ctxB, assistantwire.MethodKBList, params); err != nil {
		t.Fatal(err)
	}
	if s.extReads.misses.Load() != missesBefore+1 {
		t.Fatalf("expected TTL expiry miss: before=%d after=%d", missesBefore, s.extReads.misses.Load())
	}
}

func TestKBExtReadSingleflightCoalescesAndRespectsBackpressure(t *testing.T) {
	f := newFakeHub()
	f.grants = map[string]DocGrant{"ext-sf": docGrant{}}
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	s.extReads.yieldPoll = 5 * time.Millisecond
	s.extReads.yieldMax = 80 * time.Millisecond

	if err := e.Store.PutProject(&kb.Project{Slug: "proj-1", Name: "Proj 1"}); err != nil {
		t.Fatal(err)
	}

	// While foreground activity is in flight, extension reads yield cooperatively without marking lastForeground.
	releaseFG := s.trackForeground()
	s.kbPressure.mu.Lock()
	s.kbPressure.lastForeground = time.Time{}
	s.kbPressure.mu.Unlock()

	var releaseOnce sync.Once
	s.extReads.onYield = func() {
		releaseOnce.Do(releaseFG)
	}
	t.Cleanup(func() { s.extReads.onYield = nil })

	ctx := assistantwire.WithEntriesReader(context.Background(), "ext-sf")
	if _, _, err := s.Request(ctx, assistantwire.MethodKBList, json.RawMessage(`{"kind":"projects"}`)); err != nil {
		t.Fatalf("kb.list under foreground backpressure: %v", err)
	}
	if s.extReads.yields.Load() == 0 {
		t.Fatal("extension read did not yield while foreground request was active")
	}
	s.kbPressure.mu.Lock()
	fgAt := s.kbPressure.lastForeground
	s.kbPressure.mu.Unlock()
	if !fgAt.IsZero() {
		t.Fatalf("extension read must not mark foreground interaction, got %v", fgAt)
	}

	// Singleflight coalesces concurrent identical reads into one underlying execution.
	var execs atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	const workers = 6
	joined := make(chan struct{}, workers)
	s.extReads.onJoinFlight = func() {
		joined <- struct{}{}
	}
	t.Cleanup(func() { s.extReads.onJoinFlight = nil })

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := doExtRead(s, ctx, e, "synthetic.read", "k=1",
				cloneKBListResult, costKBListResult,
				func(context.Context, DocGrant) (*assistantwire.KBListResult, error) {
					if execs.Add(1) == 1 {
						close(started)
					}
					<-release
					return &assistantwire.KBListResult{Total: 7, Tags: []string{"ok"}}, nil
				})
			if err != nil {
				errs <- err
				return
			}
			if res.Total != 7 {
				errs <- fmt.Errorf("total=%d, want 7", res.Total)
			}
		}()
	}
	<-started
	for range workers - 1 {
		select {
		case <-joined:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for sibling callers to join singleflight")
		}
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := execs.Load(); got != 1 {
		t.Fatalf("singleflight executed %d times for %d concurrent callers, want 1", got, workers)
	}
	if got := s.extReads.coalesced.Load(); got != workers-1 {
		t.Fatalf("coalesced = %d, want %d", got, workers-1)
	}
}

func TestKBExtReadCacheByteBoundEvictsLRU(t *testing.T) {
	r := &kbExtReadCache{
		maxEntries: 16,
		maxBytes:   1200,
	}
	now := time.Now().UTC()
	k1 := kbExtReadKey{dir: "/d", method: "kb.list", reader: "e", params: "p=1"}
	k2 := kbExtReadKey{dir: "/d", method: "kb.list", reader: "e", params: "p=2"}
	k3 := kbExtReadKey{dir: "/d", method: "kb.list", reader: "e", params: "p=3"}

	r.put(k1, 1, now.Add(time.Minute), 500, "v1")
	r.put(k2, 1, now.Add(time.Minute), 500, "v2")
	// Touch k1 so k2 becomes least-recently-used.
	if v, ok := r.get(k1, 1, now); !ok || v != "v1" {
		t.Fatalf("k1 hit = %v, %v", v, ok)
	}
	r.put(k3, 1, now.Add(time.Minute), 500, "v3")

	r.mu.Lock()
	retained := r.bytes
	r.mu.Unlock()
	if retained > r.maxBytes {
		t.Fatalf("cache bytes %d exceeded cap %d", retained, r.maxBytes)
	}
	if _, ok := r.get(k2, 1, now); ok {
		t.Fatal("expected LRU entry k2 to be evicted")
	}
	if _, ok := r.get(k1, 1, now); !ok {
		t.Fatal("expected MRU entry k1 to remain cached")
	}
	if _, ok := r.get(k3, 1, now); !ok {
		t.Fatal("expected newly inserted entry k3 to remain cached")
	}
}

func TestKBExtReadSingleflightPanicUnblocksWaiters(t *testing.T) {
	f := newFakeHub()
	f.grants = map[string]DocGrant{"ext-panic": docGrant{}}
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	ctx := assistantwire.WithEntriesReader(context.Background(), "ext-panic")
	leaderEntered := make(chan struct{})
	waiterJoined := make(chan struct{}, 1)
	s.extReads.onJoinFlight = func() {
		select {
		case waiterJoined <- struct{}{}:
		default:
		}
	}
	t.Cleanup(func() { s.extReads.onJoinFlight = nil })

	leaderDone := make(chan any, 1)
	go func() {
		defer func() {
			leaderDone <- recover()
		}()
		_, _ = doExtRead(s, ctx, e, "synthetic.panic", "k=p",
			cloneKBListResult, costKBListResult,
			func(context.Context, DocGrant) (*assistantwire.KBListResult, error) {
				close(leaderEntered)
				<-waiterJoined
				panic("synthetic read panic")
			})
	}()

	<-leaderEntered
	waiterErr := make(chan error, 1)
	go func() {
		_, err := doExtRead(s, ctx, e, "synthetic.panic", "k=p",
			cloneKBListResult, costKBListResult,
			func(context.Context, DocGrant) (*assistantwire.KBListResult, error) {
				return &assistantwire.KBListResult{Total: 1}, nil
			})
		waiterErr <- err
	}()

	select {
	case rec := <-leaderDone:
		if rec == nil {
			t.Fatal("expected leader panic to propagate")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for leader panic")
	}
	select {
	case err := <-waiterErr:
		if err == nil {
			t.Fatal("expected sibling waiter to receive an error after leader panic")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sibling waiter hung after leader panic")
	}

	// Subsequent call must succeed because the panicked flight was removed from inFlight.
	res, err := doExtRead(s, ctx, e, "synthetic.panic", "k=p",
		cloneKBListResult, costKBListResult,
		func(context.Context, DocGrant) (*assistantwire.KBListResult, error) {
			return &assistantwire.KBListResult{Total: 42}, nil
		})
	if err != nil || res == nil || res.Total != 42 {
		t.Fatalf("recovery call after panic failed: res=%+v err=%v", res, err)
	}
}

func TestKBExtReadGrantChangeDuringRunSkipsStaleCache(t *testing.T) {
	f := newFakeHub()
	f.grants = map[string]DocGrant{"ext-grant": docGrant{categories: []string{"health"}}}
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	ctx := assistantwire.WithEntriesReader(context.Background(), "ext-grant")
	res, err := doExtRead(s, ctx, e, "synthetic.grant", "k=g",
		cloneKBListResult, costKBListResult,
		func(_ context.Context, grant DocGrant) (*assistantwire.KBListResult, error) {
			if grant == nil || grant.Hides(true, "health") {
				return nil, fmt.Errorf("expected initial health grant inside run")
			}
			// Revoke the extension's health grant mid-flight.
			f.grants["ext-grant"] = docGrant{}
			return &assistantwire.KBListResult{Total: 2}, nil
		})
	if err != nil || res.Total != 2 {
		t.Fatalf("first call: res=%+v err=%v", res, err)
	}

	// Restore health grant: because the mid-flight revocation skipped caching, this must miss rather than serve stale.
	f.grants["ext-grant"] = docGrant{categories: []string{"health"}}
	missesBefore := s.extReads.misses.Load()
	res2, err := doExtRead(s, ctx, e, "synthetic.grant", "k=g",
		cloneKBListResult, costKBListResult,
		func(context.Context, DocGrant) (*assistantwire.KBListResult, error) {
			return &assistantwire.KBListResult{Total: 3}, nil
		})
	if err != nil || res2.Total != 3 || s.extReads.misses.Load() != missesBefore+1 {
		t.Fatalf("post-revocation call unexpectedly hit stale cache: res=%+v misses=%d->%d err=%v",
			res2, missesBefore, s.extReads.misses.Load(), err)
	}
}

func TestKBExtReadSearchDoesNotStampForegroundActivity(t *testing.T) {
	f := newFakeHub()
	f.grants = map[string]DocGrant{"ext-search": docGrant{}}
	s := kbServiceOn(t, f, newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	if err := e.Store.PutItem(&kb.Item{
		Kind:  kb.KindDoc,
		ID:    "doc-1",
		Title: "Quarterly Roadmap Token",
	}); err != nil {
		t.Fatal(err)
	}

	ctx := assistantwire.WithEntriesReader(context.Background(), "ext-search")
	params := json.RawMessage(`{"query":"Roadmap","limit":10}`)

	out1, ok, err := s.Request(ctx, assistantwire.MethodKBSearch, params)
	if !ok || err != nil {
		t.Fatalf("first kb.search: ok=%v err=%v", ok, err)
	}
	if len(out1.(assistantwire.KBSearchResult).Hits) == 0 {
		t.Fatal("expected at least one search hit")
	}
	if !e.LastSearchAt().IsZero() {
		t.Fatalf("extension kb.search stamped foreground LastSearchAt: %v", e.LastSearchAt())
	}
	if e.SearchActive() {
		t.Fatal("extension kb.search left SearchActive=true")
	}
	s.kbPressure.mu.Lock()
	fgAt := s.kbPressure.lastForeground
	s.kbPressure.mu.Unlock()
	if !fgAt.IsZero() {
		t.Fatalf("extension kb.search stamped lastForeground: %v", fgAt)
	}

	// Second identical extension search hits cache.
	hitsBefore := s.extReads.hits.Load()
	out2, ok, err := s.Request(ctx, assistantwire.MethodKBSearch, params)
	if !ok || err != nil || len(out2.(assistantwire.KBSearchResult).Hits) == 0 {
		t.Fatalf("second kb.search: ok=%v err=%v out=%+v", ok, err, out2)
	}
	if s.extReads.hits.Load() != hitsBefore+1 {
		t.Fatalf("expected kb.search cache hit: before=%d after=%d", hitsBefore, s.extReads.hits.Load())
	}

	// Foreground kb.search (empty EntriesReader) still stamps LastSearchAt.
	if _, ok, err := s.Request(context.Background(), assistantwire.MethodKBSearch, params); !ok || err != nil {
		t.Fatalf("foreground kb.search: ok=%v err=%v", ok, err)
	}
	if e.LastSearchAt().IsZero() {
		t.Fatal("foreground kb.search did not stamp LastSearchAt")
	}
}

func BenchmarkKBExtReadProjectListCachedVsUncached(b *testing.B) {
	f := newFakeHub()
	f.grants = map[string]DocGrant{"bench-ext": docGrant{}}
	f.SetStore(newKBStore())
	f.hello.KB = &assistantwire.KBSettings{}
	f.logf = testLogf(b)
	s := New(f, Options{Dir: b.TempDir()})
	s.kbPressure.sample = func() kbResourceSample { return kbResourceSample{} }
	b.Cleanup(s.End)
	e, err := s.Get(context.Background())
	if err != nil {
		b.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	chatIDs := make([]string, 0, 40)
	for i := range 40 {
		cid := fmt.Sprintf("chat-%03d", i)
		chatIDs = append(chatIDs, cid)
		c := &kb.Chat{
			ID:           cid,
			Source:       "chat",
			SourceID:     cid,
			Kind:         "group",
			Name:         fmt.Sprintf("Synthetic Chat %03d", i),
			People:       []string{"p1", "p2", "p3", "p4", "p5", "p6"},
			Projects:     []string{"proj-00", "proj-01"},
			CompressedAt: now.Add(-time.Duration(i) * time.Minute),
			Pending:      2,
			Messages:     120,
			LastAt:       now,
			Tagging: kb.Tagging{
				Tags: []string{"eng", "infra", "perf"},
				Provenance: map[string]kbwire.Provenance{
					"tags": {By: "pipeline", Evidence: []kbwire.Evidence{{Chat: cid, Day: "2026-12-23", Note: "synthetic"}}},
				},
			},
		}
		if i < 5 {
			c.SourceURL = fmt.Sprintf("https://example.com/org/repo/pull/%d", i+1)
			c.State = "open"
			c.StateAt = now
		}
		if err := e.Store.PutChat(c); err != nil {
			b.Fatal(err)
		}
	}
	for i := range 12 {
		slug := fmt.Sprintf("proj-%02d", i)
		if err := e.Store.PutProject(&kb.Project{
			Slug:       slug,
			Name:       fmt.Sprintf("Synthetic Project %02d", i),
			OneLine:    "Synthetic benchmark project",
			Chats:      chatIDs[:10],
			SourceURLs: []string{"https://example.com/org/repo/pull/1"},
			Tagging:    kb.Tagging{Tags: []string{"bench"}},
		}); err != nil {
			b.Fatal(err)
		}
	}

	params := json.RawMessage(`{"kind":"projects","limit":30}`)
	extCtx := assistantwire.WithEntriesReader(context.Background(), "bench-ext")
	fgCtx := context.Background()

	// Warm entry index & metadata cache before benchmarking.
	if _, _, err := s.Request(extCtx, assistantwire.MethodKBList, params); err != nil {
		b.Fatal(err)
	}

	b.Run("uncached_foreground", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, _, err := s.Request(fgCtx, assistantwire.MethodKBList, params); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("cached_extension", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, _, err := s.Request(extCtx, assistantwire.MethodKBList, params); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestKBGetRetainsOnlyChargedJSONAndExpiresWhileIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var r kbExtReadCache
		key := kbExtReadKey{method: "kb.get", params: "document"}
		data := make(kbGetCached, 0, 4096)
		data = append(data, `{"detail":{"kind":"docs","meta":{"title":"Notes"}}}`...)
		shared := cloneKBGetCached(&data)
		if shared != &data || costKBGetCached(shared) != kbExtReadEntryFixedBytes+4096 {
			t.Fatal("cache must share one immutable payload and charge its full capacity")
		}
		want := costKBGetCached(shared) + int64(len(key.method)+len(key.params))
		r.maxBytes = want - 1
		r.put(key, 1, time.Now().Add(kbExtReadCacheTTL), costKBGetCached(shared), shared)
		r.mu.Lock()
		count := len(r.entries)
		r.mu.Unlock()
		if count != 0 {
			t.Fatal("oversized buffer admitted")
		}
		r.maxBytes = want
		r.put(key, 1, time.Now().Add(kbExtReadCacheTTL), costKBGetCached(shared), shared)
		r.mu.Lock()
		entry := r.entries[key]
		retained := r.bytes == want && entry != nil && entry.value == shared
		r.mu.Unlock()
		if !retained {
			t.Fatal("retained value or charge differs from the shared payload")
		}
		<-time.After(kbExtReadCacheTTL)
		synctest.Wait()
		r.mu.Lock()
		released := r.bytes == 0 && r.entries == nil && r.expiry == nil
		r.mu.Unlock()
		if !released {
			t.Fatal("expired data or timer retained without readers")
		}
	})
}

func TestKBExtReadCacheCloseStopsExpiryAndRejectsLateResults(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c Component
		r := &c.extReads
		key := kbExtReadKey{method: "kb.get", params: "notes"}
		deadline := time.Now().Add(kbExtReadCacheTTL)
		r.put(key, 1, deadline, 512, "original")
		r.mu.Lock()
		timer := r.expiry
		r.mu.Unlock()
		if timer == nil {
			t.Fatal("expected an active expiry timer")
		}
		c.Close()
		r.mu.Lock()
		cleared := r.entries == nil && r.order == nil && r.expiry == nil && r.bytes == 0
		r.mu.Unlock()
		if !cleared || timer.Stop() {
			t.Fatal("close must release entries and stop the timer immediately")
		}

		// The old reader may still finish after the same directory reopens.
		r.put(key, 1, deadline, 512, "late")
		if _, ok := r.get(key, 1, time.Now()); ok {
			t.Fatal("result from the closed store was admitted")
		}
		next := key
		next.epoch = r.epoch.Load()
		r.put(next, 1, deadline, 512, "reopened")
		r.expire(key.epoch)
		if value, ok := r.get(next, 1, time.Now()); !ok || value != "reopened" {
			t.Fatal("reopened cache did not retain its own result")
		}
		<-time.After(kbExtReadCacheTTL)
		synctest.Wait()
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.entries != nil || r.expiry != nil || r.bytes != 0 {
			t.Fatal("reopened cache did not expire")
		}
	})
}
