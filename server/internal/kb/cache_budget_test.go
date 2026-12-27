package kb

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestReceiptCacheChargesMapGrowthAndPayload(t *testing.T) {
	base := &messageReceipts{IDs: map[string]time.Time{}, Lines: map[string]messageReceiptLine{}}
	fill := func(i int) {
		key := fmt.Sprintf("message-%056d", i)
		base.IDs[key] = time.Time{}
		base.Lines[key] = messageReceiptLine{Hash: strings.Repeat("a", 64)}
	}
	for i := range 14 {
		fill(i)
	}
	empty := messageReceiptEntries{}
	before := receiptEntryBytes("one", base, empty)
	fill(14)
	size := receiptEntryBytes("one", base, empty)
	if size-before < 2*16*40+3*64 || size < 15*(3*64+2*40) {
		t.Fatalf("missing group growth, string headers or payload: %d to %d", before, size)
	}
	overlay := messageReceiptEntries{IDs: map[string]time.Time{"extra": {}}, Lines: map[string]messageReceiptLine{"extra": {Hash: strings.Repeat("b", 512)}}}
	full := receiptEntryBytes("one", base, overlay)
	if full-size < 2*8*40+512 {
		t.Fatal("overlay storage was not charged")
	}
	var c receiptCache
	c.maxBytes.Store(full)
	var stamp archiveFileStamp
	c.put("one", stamp, stamp, base, empty)
	c.put("one", stamp, stamp, base, overlay)
	if c.bytes != full {
		t.Fatalf("replay charged %d, want %d", c.bytes, full)
	}
	c.put("two", stamp, stamp, base, overlay)
	if len(c.entries) != 1 || c.entries["two"] == nil || c.bytes != full {
		t.Fatal("receipt eviction failed")
	}
	c.maxBytes.Store(full - 1)
	c.put("two", stamp, stamp, base, overlay)
	if len(c.entries) != 0 || c.bytes != 0 {
		t.Fatal("oversized receipt remained cached")
	}
}

func TestFindTextSingleCopyAndFoldParity(t *testing.T) {
	for _, raw := range []string{
		"Title: SAMPLE Notes", "already lower", "aAaAb", "aaAaAAB", "xxAAaB", "X@y [test]", "CAF\u00c9\nCafe\u0301", "\u212aelvin \u0130tem",
		"\u03a3\u03af\u03b3\u03bc\u03b1", "\u6771\u4eac Build", "a\xffB", strings.Repeat("UPPER ", 4096),
	} {
		tx := newFindText(fileStat{path: "notes.md"}, raw)
		if tx.raw != raw || tx.cost() != len(raw)+len("notes.md")+256 {
			t.Fatalf("unexpected text or retained charge: %d for %d bytes", tx.cost(), len(raw))
		}
		for _, q := range []string{"sample title", "lower", "aaab", "xxa", "aab", "ab", "x@y", "[TEST]", "x`y", "cafe\u0301", "kelvin", "item", "\u03c3\u03af", "\u6771\u4eac build", "upper absent", "a\ufffdb", "notes", "!?"} {
			ws := words(q)
			want := fold(raw)
			if tx.matchesWords(raw, ws, false) != hasAll(want, ws) || tx.matchesWords(raw, ws, true) != hasAny(want, ws) {
				t.Fatalf("fold mismatch for query %q", q)
			}
		}
	}
}

func TestFindTextMixedCaseLiteralAllocations(t *testing.T) {
	// A timestamp overlaps a letter in the absent term. A miss used to
	// lowercase and copy each document on every warm search.
	line := `{"title":"Archive","modified_at":"2026-03-10T00:00:00Z"}`
	tx := newFindText(fileStat{}, strings.Repeat(line+"\n", 32))
	miss, hit := words("quarryvisit"), words("archive 10t00")
	if allocs := testing.AllocsPerRun(100, func() {
		if tx.matchesWords(tx.raw, miss, false) || !tx.matchesWords(line, hit, false) || !tx.matchesWords(line, hit, true) {
			t.Fatal("unexpected mixed-case literal match")
		}
	}); allocs != 0 {
		t.Fatalf("warm literal checks allocated %v times", allocs)
	}
}

func TestFindCacheIdleReclaimsColdTextsKnownAndWalk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &cacheBudget{limit: 1 << 20}
		c := &findCache{}
		c.textCharge.budget, c.knownCharge.budget, c.dirCharge.budget = b, b, b
		for _, name := range []string{"cold", "hot"} {
			c.admit(newFindText(fileStat{path: name}, "Example"))
		}
		c.entries(nil, func() map[string]Entry { return map[string]Entry{"notes": {}} })
		c.walkMu.Lock()
		c.beginWalkLocked()
		l := &dirListing{stat: fileStat{path: "docs"}, ents: []dirEnt{{rel: "notes.md"}}}
		l.bytes = dirListingBytes("docs", l)
		c.keepDir("docs", l)
		c.walk = &dirWalk{files: []*dirEnt{&l.ents[0]}}
		c.scratch[0] = c.walk.files
		c.walked = true
		c.accountWalkLocked()
		c.walkMu.Unlock()
		advance := func(d time.Duration) { <-time.After(d); synctest.Wait() }
		advance(15 * time.Minute)
		c.mu.Lock()
		c.touchLocked(c.texts["hot"], 2)
		c.mu.Unlock()
		c.walkMu.Lock()
		c.beginWalkLocked()
		missed := c.keepDir("docs", l)
		c.walkMu.Unlock()
		if missed {
			t.Fatal("active listing missed")
		}
		advance(16 * time.Minute)
		// Wait covers callbacks that already ran. Use the owner locks to
		// order these reads before the next expiry as fake time advances.
		c.mu.Lock()
		onlyHot := c.texts["hot"] != nil && c.texts["cold"] == nil && c.known == nil
		textBytes := int64(c.bytes)
		c.mu.Unlock()
		c.walkMu.Lock()
		activeWalk := c.walk != nil && len(c.dirs) == 1
		walkBytes := c.dirBytes + c.walkBytes
		c.walkMu.Unlock()
		if !onlyHot || !activeWalk {
			t.Fatal("idle expiry did not distinguish active and cold entries")
		}
		if b.used.Load() != textBytes+walkBytes {
			t.Fatal("incorrect partial refund")
		}
		advance(15 * time.Minute)
		c.mu.Lock()
		textsReleased := c.texts == nil && c.oldest == nil && c.newest == nil && c.textTimer == nil && c.bytes == 0
		c.mu.Unlock()
		c.walkMu.Lock()
		walkReleased := !c.walked && c.dirs == nil && c.walk == nil && c.scratch[0] == nil && c.scratch[1] == nil &&
			c.dirTimer == nil && c.dirBytes == 0 && c.walkBytes == 0
		c.walkMu.Unlock()
		if !textsReleased || !walkReleased || b.used.Load() != 0 {
			t.Fatal("idle state or budget remained pinned")
		}
	})
}

func TestCacheBudgetConcurrentWatermark(t *testing.T) {
	b := &cacheBudget{limit: 16384}
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			c := cacheCharge{budget: b}
			for j := range 500 {
				want := int64((j + 1) * (i + 1) % 8192)
				got := c.resize(want)
				if used := b.used.Load(); used < 0 || used > b.limit || got < 0 || got > want {
					t.Errorf("requested %d, got %d, total %d", want, got, used)
				}
			}
			c.resize(0)
		})
	}
	wg.Wait()
	if n := b.used.Load(); n != 0 {
		t.Fatalf("leaked %d bytes", n)
	}
}

func TestCacheBudgetAcrossAllLayers(t *testing.T) {
	b := &cacheBudget{limit: 8192}
	var s Store
	var c findCache
	s.meta.charge.budget = b
	s.entryBudget.charge.budget = b
	sh := s.itemMeta.shard("item")
	sh.charge.budget = b
	c.textCharge.budget, c.knownCharge.budget, c.dirCharge.budget = b, b, b
	s.meta.put("chat", metaStamp{}, &Chat{ID: "example"})
	s.itemMeta.put("item", metaStamp{}, &Item{Title: "Example"})
	addSyntheticEntryRows(&s.projectList, "example", 2, 512)
	s.SetEntryIndexCacheBytes(2048)
	c.entries(nil, func() map[string]Entry { return map[string]Entry{"one": {}} })
	l := &dirListing{stat: fileStat{path: "docs"}, bytes: 512}
	c.keepDir("docs", l)
	for i := range 32 {
		c.admit(newFindText(fileStat{path: fmt.Sprint(i)}, strings.Repeat("a", 1024)))
	}
	total := s.meta.bytes + sh.bytes + s.projectList.bytes + knownCacheBytes(c.metas, c.known) + c.dirBytes + int64(c.bytes)
	if total != b.used.Load() || total > b.limit || c.bytes == 0 || len(c.texts) >= 6 {
		t.Fatalf("combined caches retained %d, charged %d, text count %d", total, b.used.Load(), len(c.texts))
	}
	s.meta.drop("chat")
	s.itemMeta.drop("item")
	s.SetEntryIndexCacheBytes(1)
	if b.used.Load() != knownCacheBytes(c.metas, c.known)+c.dirBytes+int64(c.bytes) {
		t.Fatal("store did not refund its charges")
	}
	runtime.KeepAlive(&s)
	runtime.KeepAlive(&c)
}

func TestFindWalkCannotPinUnchargedListing(t *testing.T) {
	var e Engine
	c := &e.find
	c.dirCharge.budget = &cacheBudget{limit: 4096}
	l := &dirListing{stat: fileStat{path: "docs"}, ents: make([]dirEnt, 1, 16)}
	l.bytes = dirListingBytes("docs", l)
	if l.bytes < 16*findDirEntryFixedBytes {
		t.Fatal("listing capacity omitted")
	}
	c.keepDir("docs", l)
	c.walk = &dirWalk{files: []*dirEnt{&l.ents[0]}}
	c.scratch[0] = c.walk.files
	c.accountWalkLocked()
	if c.walk == nil {
		t.Fatal("fitting walk dropped")
	}
	e.SetFindDirsCacheBytes(l.bytes - 1)
	if c.dirs["docs"] != nil || c.walk != nil || c.scratch[0] != nil || c.dirCharge.budget.used.Load() != 0 {
		t.Fatal("removed listing remains reachable through cached walk")
	}
}

func TestFindAndMetadataLimitsRemainIndependent(t *testing.T) {
	for _, key := range []string{metaCacheEnvBytes, itemMetaCacheEnvBytes, entryIndexEnvBytes, findKnownCacheEnvBytes, findTextCacheEnvBytes, findDirsCacheEnvBytes} {
		t.Setenv(key, "32768")
	}
	var s Store
	s.configureCacheLimits()
	var c findCache
	_, shardBytes := s.itemMeta.limits()
	for _, limit := range []int64{s.meta.byteLimit(), shardBytes * itemMetaCacheShards, s.projectList.byteLimit(), c.knownLimit(), c.textLimit(), c.dirsLimit()} {
		if limit != 32768 {
			t.Fatalf("local override changed to %d", limit)
		}
	}
}

func TestMetaCacheOversizedAdmissionPreservesHotRowsAtGlobalLimit(t *testing.T) {
	row := Chat{Name: "Notes"}
	size := metaEntryBytes("hot", row)
	b := &cacheBudget{limit: 3 * size}
	other := cacheCharge{budget: b}
	other.resize(size)
	defer other.resize(0)
	m := metaCache{charge: cacheCharge{budget: b}}
	m.maxBytes.Store(8 * size)
	m.put("old", metaStamp{}, &row)
	m.put("hot", metaStamp{}, &row)
	large := Chat{Name: strings.Repeat("a", int(2*size))}
	if cost := metaEntryBytes("new", large); cost <= 2*size || cost > m.byteLimit() || b.used.Load() != b.limit {
		t.Fatal("expected a full shared budget and a locally admissible row")
	}

	m.put("new", metaStamp{}, &large)
	if len(m.entries) != 2 || m.entries["hot"] == nil || m.entries["old"] == nil || m.order.Back().Value != "old" {
		t.Fatal("rejected insertion evicted or reordered hot rows")
	}
	if m.bytes != 2*size || m.charge.held.Load() != m.bytes || b.used.Load() != b.limit {
		t.Fatal("rejected insertion lost the existing reservation")
	}

	m.put("old", metaStamp{}, &large)
	if len(m.entries) != 1 || m.entries["hot"] == nil || m.order.Len() != 1 {
		t.Fatal("rejected update must invalidate only the replaced row")
	}
	if m.bytes != size || m.charge.held.Load() != size || b.used.Load() != 2*size {
		t.Fatal("rejected update refunded the wrong number of bytes")
	}
	m.put("new", metaStamp{}, &row)
	if m.entries["new"] == nil || m.entries["hot"] == nil || b.used.Load() != b.limit {
		t.Fatal("refunded capacity could not be reused")
	}
}

func TestCacheChargeResizeBoundaries(t *testing.T) {
	b := &cacheBudget{limit: 100}
	c := cacheCharge{budget: b}
	if got := c.resize(-1); got != 0 || b.used.Load() != 0 {
		t.Fatal("negative initial request must not create credit")
	}
	if got := c.resize(100); got != 100 {
		t.Fatalf("initial grant = %d", got)
	}
	// A full or temporarily overcommitted budget cannot fund growth.
	for _, limit := range []int64{100, 90} {
		b.limit = limit
		if got := c.resize(120); got != 100 || c.held.Load() != 100 || b.used.Load() != 100 {
			t.Fatalf("growth at limit %d changed an existing reservation", limit)
		}
	}
	if got := c.resize(-10); got != 0 || c.held.Load() != 0 || b.used.Load() != 0 {
		t.Fatal("negative release must refund only held bytes")
	}
}
