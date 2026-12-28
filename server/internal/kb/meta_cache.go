package kb

import (
	"container/list"
	"errors"
	"io/fs"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"time"
)

// metaCacheMax is how many decoded meta.json files a Store keeps (metaCache): every chat and project of a large archive
// (8,051 chats and 2,114 projects on the hub measured in #21982), with room to grow. People are not kept: listing them
// is rare, and their tens of thousands of files would push the chats and projects out.
// The byte default is 128 MiB: #39854's 32 MiB was smaller than a large archive's working set and thrashed;
// KB_META_CACHE_BYTES overrides it.
const (
	metaCacheMax             = 16384
	defaultMetaCacheBytes    = int64(128 << 20)
	metaCacheEnvBytes        = "KB_META_CACHE_BYTES"
	metaCacheEntryFixedBytes = int64(256)
)

// metaCache keeps the decoded meta.json of chats and projects (#21982). A listing (Store.Chats, Store.Projects) read
// and decoded every one of them at each call, tens of thousands of files a minute on a large archive. An entry is good
// while its file has the same size, modification time and (where there is one) inode, which one stat checks: every
// writer here replaces a file through a temporary file and a rename (writeFile), which gives it a new inode and time,
// and a file edited by hand or by another process changes at least its time or size. A read hands out a deep copy
// (cloneValue), so a caller that changes what it got changes neither the cache nor the next reader's copy. At most
// metaCacheMax entries and maxBytes estimated bytes; the one read longest ago goes first.
type metaCache struct {
	charge   cacheCharge
	mu       sync.Mutex
	entries  map[string]*metaEntry
	order    *list.List // paths, most recently read first
	bytes    int64
	maxBytes atomic.Int64 // 0: defaultMetaCacheBytes
	// misses counts the reads that went to the file (tests).
	misses atomic.Int64
}

// metaEntry is one cached file: its stamp when it was read, and what it decoded to (never changed once stored).
// Chat and Project values are stored directly in typed to avoid reflection cloning on Store.Chats / Store.Projects.
type metaEntry struct {
	stamp metaStamp
	typed any
	value reflect.Value
	size  int64
	elem  *list.Element
}

func (m *metaCache) configureFromEnv() {
	m.maxBytes.Store(itemMetaEnvLimit(metaCacheEnvBytes, defaultMetaCacheBytes))
}

func (m *metaCache) byteLimit() int64 {
	if limit := m.maxBytes.Load(); limit > 0 {
		return limit
	}
	return defaultMetaCacheBytes
}

// SetMetaCacheBytes changes the estimated byte cap for the chat/project metadata LRU cache.
// Non-positive values restore the default.
func (s *Store) SetMetaCacheBytes(maxBytes int64) {
	if maxBytes <= 0 {
		maxBytes = defaultMetaCacheBytes
	}
	s.meta.maxBytes.Store(maxBytes)
	s.meta.mu.Lock()
	s.meta.trimLocked(metaCacheMax, maxBytes)
	s.meta.charge.reserve(cacheMeta, s.meta.bytes)
	s.meta.mu.Unlock()
}

func metaEntryBytes(path string, typed any) int64 {
	n := metaCacheEntryFixedBytes + int64(len(path))
	addStrings := func(xs []string) {
		n += int64(len(xs)) * 16
		for _, x := range xs {
			n += int64(len(x))
		}
	}
	addTagging := func(t *Tagging) {
		n += int64(len(t.Importance) + len(t.Pinned))
		addStrings(t.Tags)
		addStrings(t.SensitiveCategories)
		addStrings(t.LockedFields)
		for k, xs := range t.Excluded {
			n += int64(len(k)) + 32
			addStrings(xs)
		}
		for k, prov := range t.Provenance {
			n += int64(len(k)+len(prov.By)) + 96
			for _, ev := range prov.Evidence {
				n += int64(len(ev.Chat)+len(ev.Day)+len(ev.Note)) + 48
			}
		}
	}
	switch v := typed.(type) {
	case Chat:
		n += int64(len(v.ID) + len(v.Source) + len(v.SourceID) + len(v.Connector) + len(v.Kind) + len(v.Name) +
			len(v.Cursor) + len(v.HistoryMode) + len(v.Rule) + len(v.Oldest) + len(v.OneLine) +
			len(v.CompressFailReason) + len(v.State) + len(v.SourceURL) + len(v.CommunicationStyle) + len(v.SummaryOrigin))
		addStrings(v.People)
		addStrings(v.Projects)
		addTagging(&v.Tagging)
		for _, r := range v.ReactionRefs {
			n += int64(len(r.Sender)+len(r.Snippet)+len(r.MessageID)) + 64
			addStrings(r.Reactions)
		}
	case Project:
		n += int64(len(v.Slug) + len(v.Name) + len(v.Kind) + len(v.Status) + len(v.MergedInto) +
			len(v.Goal) + len(v.MyRole) + len(v.Note) + len(v.OneLine) + len(v.Pinned) + len(v.Mode) + len(v.SummaryPolicy) + len(v.SummaryOrigin))
		addStrings(v.Aliases)
		addStrings(v.People)
		addStrings(v.Chats)
		addStrings(v.Items)
		addStrings(v.Dirs)
		addStrings(v.Keywords)
		addStrings(v.SourceURLs)
		for _, m := range v.Moments {
			n += int64(len(m.ID)+len(m.Note)) + 48
		}
		for k, rec := range v.FieldCoverage {
			n += int64(len(k)+len(rec.EffectiveInputHash)+len(rec.Writer)+len(rec.Source)+len(rec.ValueHash)+len(rec.SummaryHash)+len(rec.TimelineHash)) + 128
			if rec.Cutoff != nil {
				for _, src := range rec.Cutoff.Sources {
					n += int64(len(src.Ref)+len(src.SourceID)+len(src.Position)) + 48
				}
			}
		}
		addTagging(&v.Tagging)
	}
	return n
}

func (m *metaCache) removeLocked(path string) {
	if e := m.entries[path]; e != nil {
		m.order.Remove(e.elem)
		m.bytes -= e.size
		delete(m.entries, path)
	}
}

func (m *metaCache) trimLocked(maxEntries int, maxBytes int64) {
	for len(m.entries) > maxEntries || m.bytes > maxBytes {
		m.removeLocked(m.order.Back().Value.(string))
	}
}

// chatFacts carries only the scalar fields of a Chat needed by project freshness and source-catalog projections,
// avoiding deep clones of People, Projects, Tagging, Provenance, and ReactionRefs on read-only hot paths.
type chatFacts struct {
	id           string
	kind         string
	sourceURL    string
	state        string
	stateAt      time.Time
	compressedAt time.Time
	lastAt       time.Time
	pending      int
	messages     int
}

func chatFactsFrom(c *Chat) chatFacts {
	return chatFacts{
		id:           c.ID,
		kind:         c.Kind,
		sourceURL:    c.SourceURL,
		state:        c.State,
		stateAt:      c.StateAt,
		compressedAt: c.CompressedAt,
		lastAt:       c.LastAt,
		pending:      c.Pending,
		messages:     c.Messages,
	}
}

func (m *metaCache) getChatFacts(p string, st metaStamp) (chatFacts, bool) {
	m.mu.Lock()
	e, ok := m.entries[p]
	if !ok || e.stamp != st {
		m.mu.Unlock()
		return chatFacts{}, false
	}
	cached, ok := e.typed.(Chat)
	if !ok {
		m.mu.Unlock()
		return chatFacts{}, false
	}
	m.order.MoveToFront(e.elem)
	facts := chatFactsFrom(&cached)
	m.mu.Unlock()
	return facts, true
}

// chatFacts reads only scalar projection fields for chat id without cloning slices or maps on a cache hit.
func (s *Store) chatFacts(id string) (chatFacts, bool) {
	p := s.path(KindChat, id, "meta.json")
	info, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		s.meta.drop(p)
		s.chatFactsIdx.drop(p)
		return chatFacts{}, false
	}
	if err == nil && info.Mode().IsRegular() {
		st := stampOf(info)
		if facts, ok := s.chatFactsIdx.get(p, st); ok {
			return facts, true
		}
		if facts, ok := s.meta.getChatFacts(p, st); ok {
			s.chatFactsIdx.put(p, st, facts)
			return facts, true
		}
		// The scan reads through the facts index only: putting every chat into metaCache made a full scan evict the
		// whole byte-bounded LRU each time, so every call decoded every meta.json again.
		s.chatFactsIdx.misses.Add(1)
		var c Chat
		ok, err := readJSON(p, &c)
		if !ok || err != nil {
			return chatFacts{}, false
		}
		facts := chatFactsFrom(&c)
		s.chatFactsIdx.put(p, st, facts)
		return facts, true
	}
	var c Chat
	ok, err := readJSON(p, &c)
	if !ok || err != nil {
		return chatFacts{}, false
	}
	return chatFactsFrom(&c), true
}

// allChatSourceFacts returns scalar facts only for chats that carry a non-empty SourceURL, avoiding full Chat clones.
func (s *Store) allChatSourceFacts() []chatFacts {
	ids, err := s.entityIDs(KindChat)
	var out []chatFacts
	for _, id := range ids {
		if facts, ok := s.chatFacts(id); ok && facts.sourceURL != "" {
			out = append(out, facts)
		}
	}
	if err == nil && s.chatFactsIdx.size() > len(ids) {
		keep := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			keep[s.path(KindChat, id, "meta.json")] = struct{}{}
		}
		s.chatFactsIdx.retain(keep)
	}
	return out
}

// metaStamp is what tells one version of a file from another without reading it.
type metaStamp struct {
	size, mod int64
	inode     uint64
}

func stampOf(info fs.FileInfo) metaStamp {
	return metaStamp{size: info.Size(), mod: info.ModTime().UnixNano(), inode: fileInode(info)}
}

// get copies the entry for p into out when it was stored at stamp st with out's type.
func (m *metaCache) get(p string, st metaStamp, out any) bool {
	switch dst := out.(type) {
	case *Chat:
		m.mu.Lock()
		e, ok := m.entries[p]
		if !ok || e.stamp != st {
			m.mu.Unlock()
			return false
		}
		cached, ok := e.typed.(Chat)
		if !ok {
			m.mu.Unlock()
			return false
		}
		m.order.MoveToFront(e.elem)
		m.mu.Unlock()
		*dst = cloneChat(cached)
		return true
	case *Project:
		m.mu.Lock()
		e, ok := m.entries[p]
		if !ok || e.stamp != st {
			m.mu.Unlock()
			return false
		}
		cached, ok := e.typed.(Project)
		if !ok {
			m.mu.Unlock()
			return false
		}
		m.order.MoveToFront(e.elem)
		m.mu.Unlock()
		*dst = cloneProject(cached)
		return true
	}
	dst := reflect.ValueOf(out).Elem()
	m.mu.Lock()
	e, ok := m.entries[p]
	if !ok || e.stamp != st || e.typed != nil || e.value.Type() != dst.Type() {
		m.mu.Unlock()
		return false
	}
	m.order.MoveToFront(e.elem)
	v := e.value
	m.mu.Unlock()
	cloneInto(dst, v)
	return true
}

// put keeps a copy of *out as p's content at stamp st.
func (m *metaCache) put(p string, st metaStamp, out any) {
	var typed any
	var v reflect.Value
	switch src := out.(type) {
	case *Chat:
		typed = cloneChat(*src)
	case *Project:
		typed = cloneProject(*src)
	default:
		v = cloneValue(reflect.ValueOf(out).Elem())
	}
	size := metaEntryBytes(p, typed)
	if _, checkpoint := out.(*HistoryState); checkpoint {
		// Include decoded anchor windows and position maps in the shared byte budget.
		size += 2 * st.size
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Invalidate the old stamp but keep its reservation for the replacement.
	// An entry that cannot fit by itself must not evict unrelated hot rows.
	m.removeLocked(p)
	defer func() { m.charge.reserve(cacheMeta, m.bytes) }()
	maxBytes := m.byteLimit()
	if size > maxBytes {
		return
	}
	grant := m.charge.reserve(cacheMeta, min(maxBytes, m.bytes+size))
	if size > grant {
		return
	}
	if m.entries == nil {
		m.entries, m.order = map[string]*metaEntry{}, list.New()
	}
	m.trimLocked(metaCacheMax-1, grant-size)
	m.entries[p] = &metaEntry{stamp: st, typed: typed, value: v, size: size, elem: m.order.PushFront(p)}
	m.bytes += size
}

// drop forgets p (its file is gone).
func (m *metaCache) drop(p string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.removeLocked(p)
	m.charge.reserve(cacheMeta, m.bytes)
}

// readMeta is readJSON for a chat's or project's meta.json through the store's cache (metaCache): one stat when the
// file is as it was last read, the read and decode otherwise.
func (s *Store) readMeta(p string, out any) (bool, error) {
	info, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		s.meta.drop(p)
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return readJSON(p, out)
	}
	st := stampOf(info)
	if s.meta.get(p, st, out) {
		return true, nil
	}
	s.meta.misses.Add(1)
	ok, err := readJSON(p, out)
	if ok && err == nil {
		s.meta.put(p, st, out)
	}
	return ok, err
}

// cloneValue is a deep copy of v (cloneInto).
func cloneValue(v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	cloneInto(out, v)
	return out
}

// cloneInto sets dst to a deep copy of src: what a pointer, slice, map or interface holds is copied too, so the copy
// shares nothing a caller could change. A struct is copied whole first (its unexported fields as they are: time.Time's
// location is never changed), then each exported field that holds references (deepFields) gets its own copy. Strings
// and other values that hold no references are copied as they are.
func cloneInto(dst, src reflect.Value) {
	switch src.Kind() {
	case reflect.Struct:
		dst.Set(src)
		for _, i := range deepFields(src.Type()) {
			cloneInto(dst.Field(i), src.Field(i))
		}
	case reflect.Pointer:
		if src.IsNil() {
			dst.Set(src)
			return
		}
		p := reflect.New(src.Type().Elem())
		cloneInto(p.Elem(), src.Elem())
		dst.Set(p)
	case reflect.Slice:
		if src.IsNil() {
			dst.Set(src)
			return
		}
		out := reflect.MakeSlice(src.Type(), src.Len(), src.Len())
		if needsDeep(src.Type().Elem()) {
			for i := range src.Len() {
				cloneInto(out.Index(i), src.Index(i))
			}
		} else {
			reflect.Copy(out, src)
		}
		dst.Set(out)
	case reflect.Array:
		dst.Set(src)
		if needsDeep(src.Type().Elem()) {
			for i := range src.Len() {
				cloneInto(dst.Index(i), src.Index(i))
			}
		}
	case reflect.Map:
		if src.IsNil() {
			dst.Set(src)
			return
		}
		out := reflect.MakeMapWithSize(src.Type(), src.Len())
		deep := needsDeep(src.Type().Elem())
		for it := src.MapRange(); it.Next(); {
			v := it.Value()
			if deep {
				v = cloneValue(v)
			}
			out.SetMapIndex(it.Key(), v)
		}
		dst.Set(out)
	case reflect.Interface:
		if src.IsNil() {
			dst.Set(src)
			return
		}
		dst.Set(cloneValue(src.Elem()))
	default:
		dst.Set(src)
	}
}

// deepFieldsOf caches deepFields by type.
var deepFieldsOf sync.Map // reflect.Type → []int

// deepFields are the indexes of t's exported fields whose values hold references (needsDeep), which a copy of a t must
// copy in turn.
func deepFields(t reflect.Type) []int {
	if f, ok := deepFieldsOf.Load(t); ok {
		return f.([]int)
	}
	var out []int // a struct cannot hold itself but through a pointer, which needsDeep answers without walking it
	for i := range t.NumField() {
		if f := t.Field(i); f.IsExported() && needsDeep(f.Type) {
			out = append(out, i)
		}
	}
	deepFieldsOf.Store(t, out)
	return out
}

// needsDeep reports whether a value of type t can share memory with its copy, so a deep copy must go into it.
func needsDeep(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		return true
	case reflect.Array:
		return needsDeep(t.Elem())
	case reflect.Struct:
		return len(deepFields(t)) > 0
	}
	return false
}
