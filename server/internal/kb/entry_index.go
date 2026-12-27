package kb

import (
	"container/list"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

const (
	defaultEntryIndexCacheBytes = int64(32 << 20)
	entryIndexEnvBytes          = "KB_ENTRY_INDEX_CACHE_BYTES"
	entryIndexRowFixedBytes     = int64(256)
	entryFileFixedBytes         = int64(48)
)

// Each index contains only the current directory's listing metadata. The
// ranked slice and rows are immutable after publication. No grant is cached.
// Rows are bounded by an explicit byte-level LRU cap so live heap stays finite
// as the corpus grows.
type entryIndex struct {
	rows         map[string]*indexedEntry
	order        *list.List // entity IDs, most recently used first
	bytes        int64
	maxBytes     atomic.Int64 // fallback when budget is nil (standalone tests)
	budget       *entryIndexBudget
	ranked       []*Entry
	complete     bool // true only when every live ID is retained in rows and ranked
	catalog      []entryFile
	catalogBytes int64
	zone         *time.Location
}

// entryIndexBudget is the single byte ceiling shared by the project and people indexes. The configured value is a
// total for both, not a separate allowance for each.
type entryIndexBudget struct {
	charge   cacheCharge
	maxBytes atomic.Int64 // 0: defaultEntryIndexCacheBytes
}

type indexedEntry struct {
	entry       Entry
	files       []entryFile
	usesCatalog bool
	size        int64
	elem        *list.Element
}

type entryFile struct {
	path  string
	stamp metaStamp
	dir   bool
}

func (idx *entryIndex) configureFromEnv() {
	idx.maxBytes.Store(itemMetaEnvLimit(entryIndexEnvBytes, defaultEntryIndexCacheBytes))
}

func (idx *entryIndex) byteLimit() int64 {
	if idx.budget != nil {
		if limit := idx.budget.maxBytes.Load(); limit > 0 {
			return limit
		}
		return defaultEntryIndexCacheBytes
	}
	if limit := idx.maxBytes.Load(); limit > 0 {
		return limit
	}
	return defaultEntryIndexCacheBytes
}

// otherEntryIndex returns the other half of the shared budget. s.metaMu is held by the caller.
func (s *Store) otherEntryIndex(idx *entryIndex) *entryIndex {
	if idx == &s.projectList {
		return &s.peopleList
	}
	return &s.projectList
}

// trimEntryCatalogsLocked keeps the two catalog snapshots within their shared reserve (at most half the total
// budget). Larger catalogs are dropped first; they are only caches and are rebuilt on the next projection.
func (s *Store) trimEntryCatalogsLocked(total int64) {
	for s.projectList.catalogBytes+s.peopleList.catalogBytes > total/2 {
		idx := &s.projectList
		if s.peopleList.catalogBytes > idx.catalogBytes {
			idx = &s.peopleList
		}
		if idx.catalogBytes == 0 {
			return
		}
		idx.catalog = nil
		idx.catalogBytes = 0
	}
}

// evictEntryRowsToLocked evicts rows from idx down to rowBudget and invalidates its published ranking when rows go.
func (idx *entryIndex) evictEntryRowsToLocked(rowBudget int64) {
	if rowBudget < 0 {
		rowBudget = 0
	}
	if idx.evictRowsLocked(rowBudget) {
		idx.complete = false
		idx.ranked = nil
	}
}

// balanceEntryRowsLocked shrinks the larger side toward its fair half until both row sets fit their shared budget.
// Shrinking the larger side first prevents an index that filled the cache earlier from permanently starving the
// other one. s.metaMu is held.
func (s *Store) balanceEntryRowsLocked(rowBudget int64) {
	if rowBudget < 0 {
		rowBudget = 0
	}
	for s.projectList.bytes+s.peopleList.bytes > rowBudget {
		idx, other := &s.projectList, &s.peopleList
		if other.bytes > idx.bytes {
			idx, other = other, idx
		}
		if idx.bytes == 0 {
			return
		}
		target := rowBudget / 2
		if idx.bytes <= target {
			target = rowBudget - other.bytes
		}
		if target < 0 {
			target = 0
		}
		before := idx.bytes
		idx.evictEntryRowsToLocked(target)
		if idx.bytes == before {
			other.evictEntryRowsToLocked(0)
		}
	}
}

// prepareEntryRowsForUpdateLocked makes room for an update to idx. If the other index exceeds its fair half, it
// gives LRU rows back before idx is bounded, so a full first index cannot pin the second one at zero. It returns
// the resulting byte allowance for idx. s.metaMu is held.
func (s *Store) prepareEntryRowsForUpdateLocked(idx *entryIndex, rowBudget int64) int64 {
	other := s.otherEntryIndex(idx)
	fair := rowBudget / 2
	if other.bytes > fair {
		other.evictEntryRowsToLocked(fair)
	}
	ownBudget := rowBudget - other.bytes
	if ownBudget < 0 {
		ownBudget = 0
	}
	if idx.bytes > ownBudget {
		idx.evictEntryRowsToLocked(ownBudget)
	}
	return ownBudget
}

// Reconcile both indexes as one owner under metaMu. A ranking already
// assembled for the current caller remains complete even after eviction.
func (s *Store) accountEntryIndexesLocked() {
	bytes := func() int64 {
		return s.projectList.bytes + s.peopleList.bytes + s.projectList.catalogBytes + s.peopleList.catalogBytes
	}
	want := bytes()
	if grant := s.entryBudget.charge.resize(want); grant < want {
		s.trimEntryCatalogsLocked(grant)
		s.balanceEntryRowsLocked(grant - s.projectList.catalogBytes - s.peopleList.catalogBytes)
		s.entryBudget.charge.resize(bytes())
	}
}

// SetEntryIndexCacheBytes sets the shared byte-level LRU cap for the Store's people and project listing caches,
// immediately evicting excess catalogs and rows. Non-positive values restore the default.
func (s *Store) SetEntryIndexCacheBytes(maxBytes int64) {
	if maxBytes <= 0 {
		maxBytes = defaultEntryIndexCacheBytes
	}
	s.entryBudget.maxBytes.Store(maxBytes)
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	// Both indexes read their budget while metaMu is held; publishing the pointers inside the same critical
	// section avoids a race with an in-flight indexedEntries call.
	s.projectList.budget = &s.entryBudget
	s.peopleList.budget = &s.entryBudget
	s.trimEntryCatalogsLocked(maxBytes)
	rowBudget := maxBytes - s.projectList.catalogBytes - s.peopleList.catalogBytes
	s.balanceEntryRowsLocked(rowBudget)
	s.accountEntryIndexesLocked()
}

func entryBytes(en *Entry) int64 {
	n := entryIndexRowFixedBytes + int64(len(en.Kind)+len(en.ID)+len(en.Name)+len(en.OneLine)+
		len(en.Importance)+len(en.Extra)+len(en.Category)+len(en.BodyState)+len(en.ProjectMode))
	for _, t := range en.Tags {
		n += 16 + int64(len(t))
	}
	for _, src := range en.Sources {
		n += 96 + int64(len(src.ID)+len(src.URL)+len(src.DeliveryState)+len(src.EnvironmentVerification))
		for _, ref := range src.Refs {
			n += 16 + int64(len(ref))
		}
	}
	if en.Freshness != nil {
		n += 128 + int64(len(en.Freshness.TimelineHash))
		for _, ev := range en.Freshness.Evidence {
			n += 64 + int64(len(ev.Ref)+len(ev.SourceID)+len(ev.Position))
		}
		for k, f := range en.Freshness.Fields {
			n += 128 + int64(len(k)+len(f.Writer)+len(f.Source)+len(f.LockReason)+len(f.ReviewBy)+len(f.ReviewReason))
			if f.Cutoff != nil {
				for _, src := range f.Cutoff.Sources {
					n += 64 + int64(len(src.Ref)+len(src.SourceID)+len(src.Position))
				}
			}
		}
	}
	return n
}

func entryFilesBytes(files []entryFile) int64 {
	n := int64(len(files)) * entryFileFixedBytes
	for i := range files {
		n += int64(len(files[i].path))
	}
	return n
}

func indexedEntryBytes(id string, row *indexedEntry) int64 {
	return int64(len(id)) + entryBytes(&row.entry) + entryFilesBytes(row.files)
}

func (idx *entryIndex) removeRowLocked(id string) bool {
	old, ok := idx.rows[id]
	if !ok {
		return false
	}
	if old.elem != nil && idx.order != nil {
		idx.order.Remove(old.elem)
		old.elem = nil
	}
	idx.bytes -= old.size
	delete(idx.rows, id)
	return true
}

func (idx *entryIndex) evictRowsLocked(budget int64) bool {
	if idx.order == nil {
		return false
	}
	evicted := false
	for idx.order.Len() > 0 && idx.bytes > budget {
		oldest := idx.order.Back()
		key := oldest.Value.(string)
		if idx.removeRowLocked(key) {
			evicted = true
		} else {
			idx.order.Remove(oldest)
		}
	}
	return evicted
}

func entryStamp(path string) metaStamp {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return metaStamp{size: -1}
	}
	if err != nil || !info.Mode().IsRegular() {
		return metaStamp{size: -2}
	}
	return stampOf(info)
}

func entryDirStamp(path string) metaStamp {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return metaStamp{size: -1}
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return metaStamp{size: -2}
	}
	return stampOf(info)
}

func filesCurrent(files []entryFile) bool {
	for _, f := range files {
		if f.stamp.size == -2 {
			return false
		}
		if f.dir {
			if entryDirStamp(f.path) != f.stamp {
				return false
			}
			continue
		}
		if entryStamp(f.path) != f.stamp {
			return false
		}
	}
	return true
}

// A URL can acquire delivery facts from any chat, even an unlinked one.
// Validate the shared catalog once, only when a project actually uses it.
func (s *Store) catalogVersion(ctx context.Context, old []entryFile) ([]entryFile, bool) {
	ids, _ := s.entityIDs(KindChat)
	if old != nil && len(ids) == len(old) && filesCurrent(old) && slices.EqualFunc(ids, old, func(id string, f entryFile) bool { return id == filepath.Base(filepath.Dir(f.path)) }) {
		return old, false
	}
	files := make([]entryFile, 0, len(ids))
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		path := s.entityPath(KindChat, id)
		files = append(files, entryFile{path: path, stamp: entryStamp(path)})
	}
	return files, true
}

func (s *Store) projectInputs(row *indexedEntry, p *Project) {
	add := func(path string) { row.files = append(row.files, entryFile{path: path, stamp: entryStamp(path)}) }
	for _, name := range []string{"summary.md", "log.md", "memory.jsonl"} {
		add(s.path(KindProject, p.Slug, name))
	}
	logsDir := s.path(KindProject, p.Slug, projectLogArchiveDir)
	row.files = append(row.files, entryFile{path: logsDir, stamp: entryDirStamp(logsDir), dir: true})
	if shards, err := s.projectLogShardPaths(p.Slug); err == nil {
		for _, shard := range shards {
			add(shard)
		}
	}
	for _, id := range p.Chats {
		add(s.entityPath(KindChat, id))
		add(s.path(KindChat, id, "summary.md"))
	}
	for _, ref := range p.Items {
		if k, id, ok := strings.Cut(ref, "/"); ok && (k == KindDoc || k == KindMeeting || k == KindEvent) {
			add(s.entityPath(k, id))
		}
	}
	for _, m := range p.Moments {
		add(filepath.Join(s.momentsDir(), SafeID(m.ID)+".json"))
	}
}

func (e *Engine) indexedEntries(ctx context.Context, kind string) ([]*Entry, error) {
	s := e.Store
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	idx := &s.peopleList
	if kind == KindProject {
		idx = &s.projectList
	}
	ids, err := s.entityIDs(kind)
	if err != nil {
		return nil, err
	}
	zone := s.Zone()
	var catalog []entryFile
	var catalogChanged bool
	if idx.catalog != nil {
		catalog, catalogChanged = s.catalogVersion(ctx, idx.catalog)
	} else {
		// When the shared catalog snapshot was omitted or cleared under a tight byte cap,
		// rows that depend on the catalog cannot be proven unchanged and must recompute.
		catalogChanged = true
	}
	lookup := e.projectSourceLookup()
	if catalogChanged {
		// The rows keep these facts under the chat stamps just read, so they must not come from a catalog cached before
		// those files changed (a write not yet counted in MutationVersion, or an edit by another process within the TTL).
		lookup = e.freshProjectSourceLookup()
	}
	// Build replacements separately so a cancelled read never publishes a
	// partial directory or advances the shared dependency version.
	var changes map[string]*indexedEntry
	usesCatalog := false
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		old := idx.rows[id]
		if old != nil && zone == idx.zone && !(old.usesCatalog && catalogChanged) && filesCurrent(old.files) {
			usesCatalog = usesCatalog || old.usesCatalog
			continue
		}
		path := s.entityPath(kind, id)
		row := &indexedEntry{files: []entryFile{{path: path, stamp: entryStamp(path)}}}
		if kind == KindPerson {
			if p, ok := s.Person(id); ok && p.Status != "ignored" {
				row.entry = Entry{Kind: kind, ID: p.ID, Name: p.Name, OneLine: p.Note, Importance: p.Importance, Relevance: p.Relevance, Tags: p.Tags, Updated: p.LastSeen}
				sens, cat := SensitivityOfTagging(p.Tagging)
				applyEntrySensitivity(&row.entry, sens, cat)
			}
		} else if p, ok := s.Project(id); ok && p.Live() {
			s.projectInputs(row, p)
			row.entry = e.projectEntry(p, lookup)
			for _, src := range row.entry.Sources {
				if src.URL != "" {
					row.usesCatalog = true
					usesCatalog = true
					break
				}
			}
		}
		if changes == nil {
			changes = make(map[string]*indexedEntry)
		}
		changes[id] = row
	}
	if usesCatalog && catalog == nil {
		catalog, _ = s.catalogVersion(ctx, nil)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(changes) == 0 && len(ids) == len(idx.rows) && idx.complete && zone == idx.zone {
		for _, id := range ids {
			if row := idx.rows[id]; row != nil && row.elem != nil && idx.order != nil {
				idx.order.MoveToFront(row.elem)
			}
		}
		return idx.ranked, nil
	}
	if idx.rows == nil {
		idx.rows = make(map[string]*indexedEntry)
		idx.order = list.New()
	}
	present := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		present[id] = struct{}{}
	}
	for id := range idx.rows {
		if _, ok := present[id]; !ok {
			idx.removeRowLocked(id)
		}
	}
	maxBytes := idx.byteLimit()
	other := s.otherEntryIndex(idx)
	s.trimEntryCatalogsLocked(maxBytes)
	if usesCatalog {
		catBytes := entryFilesBytes(catalog)
		if catBytes <= maxBytes/2-other.catalogBytes {
			idx.catalog = catalog
			idx.catalogBytes = catBytes
		} else {
			idx.catalog = nil
			idx.catalogBytes = 0
		}
	} else {
		idx.catalog = nil
		idx.catalogBytes = 0
	}
	// Both indexes share row room after their catalog reserves. The other index cannot change during this function
	// because s.metaMu is held, so budgeting against its current bytes keeps their sum under maxBytes.
	rowBudget := maxBytes - idx.catalogBytes - other.catalogBytes
	ranked := make([]*Entry, 0, len(ids))
	for _, id := range ids {
		row := changes[id]
		if row == nil {
			row = idx.rows[id]
		}
		if row != nil && row.entry.Kind != "" {
			ranked = append(ranked, &row.entry)
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool { return rankedBefore(ranked[i], ranked[j]) })
	// Make room only after the returned ranking was assembled: eviction may drop rows from the cache, not from this
	// answer's complete page. The other index gives back excess above its fair half instead of starving this one.
	ownBudget := s.prepareEntryRowsForUpdateLocked(idx, rowBudget)
	for _, id := range ids {
		if row := changes[id]; row != nil {
			idx.removeRowLocked(id)
			size := indexedEntryBytes(id, row)
			if size <= ownBudget {
				row.size = size
				row.elem = idx.order.PushFront(id)
				idx.rows[id] = row
				idx.bytes += size
				idx.evictRowsLocked(ownBudget)
			}
		} else if row := idx.rows[id]; row != nil && row.elem != nil {
			idx.order.MoveToFront(row.elem)
		}
	}
	idx.evictRowsLocked(ownBudget)
	idx.zone = zone
	if len(idx.rows) == len(ids) {
		idx.complete = true
		idx.ranked = ranked
	} else {
		idx.complete = false
		idx.ranked = nil
	}
	s.accountEntryIndexesLocked()
	return ranked, nil
}

// CloneEntry returns an isolated deep copy of en without reflection overhead.
func CloneEntry(en Entry) Entry {
	return copyEntry(&en)
}

func copyEntry(en *Entry) Entry {
	out := *en
	out.Tags = slices.Clone(en.Tags)
	if en.MeetingRef != nil {
		ref := *en.MeetingRef
		out.MeetingRef = &ref
	}
	if en.Sources != nil {
		sources := make([]kbwire.ProjectSource, len(en.Sources))
		for i, src := range en.Sources {
			src.Refs = slices.Clone(src.Refs)
			if src.DeliveryAt != nil {
				at := *src.DeliveryAt
				src.DeliveryAt = &at
			}
			sources[i] = src
		}
		out.Sources = sources
	}
	if en.Freshness != nil {
		f := *en.Freshness
		f.Evidence = slices.Clone(en.Freshness.Evidence)
		if en.Freshness.Fields != nil {
			fields := make(map[string]kbwire.ProjectFieldFreshness, len(en.Freshness.Fields))
			for k, v := range en.Freshness.Fields {
				if v.Cutoff != nil {
					c := *v.Cutoff
					c.Sources = slices.Clone(v.Cutoff.Sources)
					v.Cutoff = &c
				}
				if v.UncoveredEvidenceCount != nil {
					n := *v.UncoveredEvidenceCount
					v.UncoveredEvidenceCount = &n
				}
				fields[k] = v
			}
			f.Fields = fields
		}
		out.Freshness = &f
	}
	return out
}

func (e *Engine) copyIndexedEntries(ctx context.Context, kind string, has func([]string) bool) ([]Entry, error) {
	rows, err := e.indexedEntries(ctx, kind)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, row := range rows {
		if has(row.Tags) {
			out = append(out, copyEntry(row))
		}
	}
	return out, nil
}

// ListPage counts tags over the visible kind before applying query filters.
// Only page rows leave the index. Evidence is scrubbed by the request's reader.
func (e *Engine) ListPage(ctx context.Context, kind, tag string, untitled bool, states []string, since, observed time.Time, offset, limit int, hide func(bool, string) bool) ([]Entry, []string, int, error) {
	var indexed []*Entry
	var rows []Entry
	var err error
	if kind == KindPerson || kind == KindProject {
		indexed, err = e.indexedEntries(ctx, kind)
	} else {
		rows, err = e.ListByBodyStateContext(ctx, kind, "", untitled, states)
	}
	if err != nil {
		return nil, nil, 0, err
	}
	counts := map[string]int{}
	page := make([]Entry, 0, min(max(limit, 0), len(rows)+len(indexed)))
	total := 0
	for i := range len(indexed) + len(rows) {
		if err := ctx.Err(); err != nil {
			return nil, nil, 0, err
		}
		var en *Entry
		if indexed != nil {
			en = indexed[i]
		} else {
			en = &rows[i]
		}
		if hide != nil && hide(en.Sensitive, en.Category) {
			continue
		}
		for _, t := range en.Tags {
			counts[t]++
		}
		if tag != "" && !slices.Contains(en.Tags, tag) || !since.IsZero() && !e.EntryInRange(*en, false, since, time.Time{}) || !observed.IsZero() && EntryObservedAt(*en).Before(observed) {
			continue
		}
		if total >= offset && len(page) < limit {
			page = append(page, copyEntry(en))
		}
		total++
	}
	return page, rankedTags(counts, 30), total, nil
}
