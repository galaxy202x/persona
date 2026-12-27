package kb

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// EntryCountsWithYield reaches its cooperative checkpoint after 256 chats and propagates the yield's cancellation.
func TestEntryCountsWithYieldChecksDuringChatScan(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		if err := os.MkdirAll(st.path(KindChat, fmt.Sprintf("chat-%03d", i)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e := &Engine{Store: st}
	stop := errors.New("synthetic yield stop")
	calls := 0
	_, err = e.EntryCountsWithYield(context.Background(), func(context.Context) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("EntryCountsWithYield error = %v, want the yield error", err)
	}
	if calls != 1 {
		t.Fatalf("yield calls = %d, want 1 at the 256-chat checkpoint", calls)
	}
}

// The search hot caches retain generous headroom for a large synthetic working set while preventing unbounded
// growth. These are mechanism defaults, not deployment measurements; a fitting walk stays warm while active.
func TestFindSearchCacheDefaultsProtectWarmReads(t *testing.T) {
	if findCacheBytes < 56<<20 {
		t.Fatalf("find text cap = %d, want >= 56 MiB", findCacheBytes)
	}
	if defaultFindKnownCacheBytes < 128<<20 {
		t.Fatalf("find known cap = %d, want >= 128 MiB", defaultFindKnownCacheBytes)
	}
	if defaultFindDirsCacheBytes < 48<<20 {
		t.Fatalf("dirs+walk cap = %d, want >= 48 MiB", defaultFindDirsCacheBytes)
	}
}

// Ten thousand synthetic directory listings must stay under the configured byte ceiling instead of accumulating
// forever. A single listing larger than the cap is used by the current walk but not retained.
func TestFindDirsCacheByteCap(t *testing.T) {
	c := &findCache{}
	const limit = int64(256 << 10)
	c.maxDirBytes.Store(limit)

	for i := range 10000 {
		dir := fmt.Sprintf("/synthetic/chats/chat-%d", i)
		l := &dirListing{
			stat: fileStat{path: dir},
			ents: []dirEnt{{rel: fmt.Sprintf("chats/chat-%d/meta.json", i)}},
		}
		l.bytes = dirListingBytes(dir, l)
		c.keepDir(dir, l)
	}
	if c.dirBytes > limit {
		t.Fatalf("cached dirs use %d bytes, cap %d", c.dirBytes, limit)
	}
	if len(c.dirs) == 0 {
		t.Fatal("bounded directory cache retained nothing")
	}

	bigDir := "/synthetic/big-directory"
	big := &dirListing{stat: fileStat{path: bigDir}, ents: make([]dirEnt, 5000)}
	for i := range big.ents {
		big.ents[i].rel = fmt.Sprintf("big/file-%d.md", i)
	}
	big.bytes = dirListingBytes(bigDir, big)
	c.keepDir(bigDir, big)
	if _, ok := c.dirs[bigDir]; ok {
		t.Fatal("a listing larger than the cap was retained")
	}
}

func addSyntheticEntryRows(idx *entryIndex, prefix string, count int, size int64) {
	if idx.rows == nil {
		idx.rows = map[string]*indexedEntry{}
		idx.order = list.New()
	}
	for i := range count {
		id := fmt.Sprintf("%s-%d", prefix, i)
		row := &indexedEntry{entry: Entry{ID: id}, size: size}
		row.elem = idx.order.PushFront(id)
		idx.rows[id] = row
		idx.bytes += size
	}
	idx.complete = true
	idx.ranked = []*Entry{{ID: prefix}}
}

// KB_ENTRY_INDEX_CACHE_BYTES is one total for project and people rows, not an independent allowance for each.
func TestEntryIndexesShareOneByteBudget(t *testing.T) {
	s := &Store{}
	s.entryBudget.maxBytes.Store(4096)
	s.projectList.budget = &s.entryBudget
	s.peopleList.budget = &s.entryBudget
	addSyntheticEntryRows(&s.projectList, "project", 20, 300)
	addSyntheticEntryRows(&s.peopleList, "person", 20, 300)

	s.SetEntryIndexCacheBytes(4096)
	total := s.projectList.bytes + s.peopleList.bytes + s.projectList.catalogBytes + s.peopleList.catalogBytes
	if total > 4096 {
		t.Fatalf("shared entry indexes use %d bytes, want <= 4096", total)
	}
	if s.projectList.byteLimit() != 4096 || s.peopleList.byteLimit() != 4096 {
		t.Fatalf("limits = %d/%d, want the shared 4096", s.projectList.byteLimit(), s.peopleList.byteLimit())
	}
	if s.projectList.complete || s.projectList.ranked != nil {
		t.Fatal("evicted project index kept a complete ranking")
	}
	if s.projectList.bytes == 0 || s.peopleList.bytes == 0 {
		t.Fatalf("unbalanced eviction starved one index: project=%d people=%d", s.projectList.bytes, s.peopleList.bytes)
	}

	ro, err := OpenReadOnly(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if ro.projectList.budget != &ro.entryBudget || ro.peopleList.budget != &ro.entryBudget {
		t.Fatal("read-only store did not use the shared entry-index budget")
	}
}

// A first index that already filled the budget must yield its excess fair half when the other kind is queried, so
// the second index is not permanently pinned at zero rows.
func TestEntryIndexSecondSideGetsFairRoom(t *testing.T) {
	s := &Store{}
	s.entryBudget.maxBytes.Store(8192)
	s.projectList.budget = &s.entryBudget
	s.peopleList.budget = &s.entryBudget
	addSyntheticEntryRows(&s.projectList, "project", 20, 300) // 6000: fits the total but exceeds one fair half

	s.metaMu.Lock()
	ownBudget := s.prepareEntryRowsForUpdateLocked(&s.peopleList, 8192)
	addSyntheticEntryRows(&s.peopleList, "person", 20, 300)
	s.peopleList.evictEntryRowsToLocked(ownBudget)
	s.metaMu.Unlock()

	total := s.projectList.bytes + s.peopleList.bytes
	if total > 8192 {
		t.Fatalf("two indexes use %d bytes, want <= 8192", total)
	}
	if s.projectList.bytes == 0 || s.peopleList.bytes == 0 {
		t.Fatalf("first/second index bytes = %d/%d, want both cached", s.projectList.bytes, s.peopleList.bytes)
	}
}

// Maintenance clears its per-pass bitsets and membership maps before returning, even when no merge is needed.
func TestSearchMaintainReleasesBuildState(t *testing.T) {
	u := &indexUpdate{
		snap:     &searchSnap{},
		seen:     make([]bitset, 3),
		alive:    make([]bitset, 3),
		logSeen:  map[string]bool{"a": true},
		logAlive: map[string]bool{"a": true},
		logLen:   0,
	}
	if err := u.maintain(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if u.seen != nil || u.alive != nil || u.logSeen != nil || u.logAlive != nil {
		t.Fatalf("maintenance retained build state: seen=%v alive=%v logSeen=%v logAlive=%v",
			u.seen, u.alive, u.logSeen, u.logAlive)
	}
}

// Chat facts and distill reads are also bounded by estimated retained bytes and refuse new entries once full.
func TestChatFactsAndDistillByteCaps(t *testing.T) {
	facts := &chatFactsIndex{}
	facts.maxBytes.Store(2048)
	for i := range 100 {
		p := fmt.Sprintf("chats/chat-%d/meta.json", i)
		facts.put(p, metaStamp{size: int64(i)}, chatFacts{id: fmt.Sprintf("chat-%d", i), kind: KindChat})
	}
	if facts.bytes > 2048 {
		t.Fatalf("chat facts use %d bytes, want <= 2048", facts.bytes)
	}
	if facts.size() == 0 || facts.size() == 100 {
		t.Fatalf("chat facts retained %d entries, want a bounded subset", facts.size())
	}

	distill := &distillFileCache[string]{maxBytes: 2048}
	dir := t.TempDir()
	for i := range 100 {
		path := filepath.Join(dir, fmt.Sprintf("summary-%d.md", i))
		if err := os.WriteFile(path, []byte("synthetic summary text"), 0o600); err != nil {
			t.Fatal(err)
		}
		distill.read(distillSourceKey{kind: KindChat, id: fmt.Sprintf("chat-%d", i)}, path,
			func(raw []byte, _ error) string { return string(raw) })
	}
	if distill.bytes > 2048 {
		t.Fatalf("distill cache uses %d bytes, want <= 2048", distill.bytes)
	}
	if len(distill.entries) == 0 || len(distill.entries) == 100 {
		t.Fatalf("distill cache retained %d entries, want a bounded subset", len(distill.entries))
	}
}

// The three alias snapshots share one small budget; an oversized result is returned to its caller but not retained.
func TestItemAliasSnapshotByteCap(t *testing.T) {
	a := &itemAliasIndex{maxBytes: 1024}
	big := make(map[string]string, 1000)
	for i := range 1000 {
		big[fmt.Sprintf("synthetic alias %d", i)] = fmt.Sprintf("doc-%d", i)
	}
	a.publish(0, 0, big)
	if snap := a.snapshot[0].Load(); snap != nil {
		t.Fatalf("oversized alias snapshot retained with %d bytes", snap.bytes)
	}
	a.publish(0, 0, map[string]string{"one": "doc-1"})
	if snap := a.snapshot[0].Load(); snap == nil || len(snap.names) != 1 {
		t.Fatal("small alias snapshot was not retained")
	}
	a.snapshot[1].Store(&itemAliasSnapshot{
		at:    time.Now().Add(-itemAliasLookupTTL - time.Second),
		names: map[string]string{"stale": "doc-stale"},
		bytes: 128,
	})
	a.publish(0, 0, map[string]string{"two": "doc-2"})
	if snap := a.snapshot[1].Load(); snap != nil {
		t.Fatal("expired alias snapshot was not cleared")
	}
}
