package kb

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Cache byte limits bound findCache's live heap across file texts, known entry snapshots and directory listings.
// Keep active walks and listings together. Existing per-layer overrides
// remain upper bounds within the process budget.
const (
	findTextIdle               = 20 * time.Minute
	findDirsIdle               = 30 * time.Minute
	findCacheBytes             = 56 << 20
	defaultFindKnownCacheBytes = int64(128 << 20)
	defaultFindDirsCacheBytes  = int64(48 << 20)
	findTextCacheEnvBytes      = "KB_FIND_TEXT_CACHE_BYTES"
	findKnownCacheEnvBytes     = "KB_FIND_KNOWN_CACHE_BYTES"
	findDirsCacheEnvBytes      = "KB_FIND_DIRS_CACHE_BYTES"
	findDirListingFixedBytes   = int64(160)
	findDirEntryFixedBytes     = int64(64)
	findWalkFixedBytes         = int64(512)
)

// findSettle: a file changed this recently is not kept. A write within the same mtime tick and of the same size
// would otherwise go unseen; once the mtime is this old, any later write gives a newer one.
const findSettle = 2 * time.Second

// fileStat is what tells a file changed.
type fileStat struct {
	path    string
	content [32]byte // accepted recording bytes can differ from physical files under a journal
	mod     int64    // UnixNano
	size    int64
}

// findReadHook, when set by a test, runs between a file's stat and its read.
var findReadHook func(path string)

func settling(st fileStat) bool { return time.Since(time.Unix(0, st.mod)) < findSettle }

type findText struct {
	older, newer *findText // linked only under findCache.mu
	recording    *recordingProjection
	stat         fileStat
	raw          string
	lastUse      time.Time
	asciiChanges uint32 // letters changed by folding, zero for non-ASCII transformations
	same         bool   // fold(raw) == raw, so Find matches the lines as written (see matchFolded)
	gen          uint64 // the last search that saw the file (prune drops the ones no search saw since)
}

// Retain the original for snippets. A mask lets mixed-case files use
// strings.Contains directly when ASCII lowercasing cannot affect a term.
// Check against the actual fold so NFC and Unicode case mappings (including
// length changes) always take the same path as uncached searches.
func newFindText(st fileStat, raw string) *findText {
	t := &findText{stat: st, raw: raw}
	var mask uint32
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch >= 0x80 {
			lower := fold(raw)
			t.same = lower == raw
			if !t.same && len(lower) == len(raw) {
				t.asciiChanges = asciiFoldChanges(raw, lower)
			}
			return t
		}
		if ch >= 'A' && ch <= 'Z' {
			mask |= 1 << (ch - 'A')
		}
	}
	t.same = mask == 0
	t.asciiChanges = mask
	return t
}

func asciiFoldChanges(raw, lower string) uint32 {
	var mask uint32
	for i := 0; i < len(raw); i++ {
		if raw[i] == lower[i] {
			continue
		}
		if raw[i] < 'A' || raw[i] > 'Z' || lower[i] != raw[i]+('a'-'A') {
			return 0
		}
		mask |= 1 << (lower[i] - 'a')
	}
	return mask
}

// matchesWords accepts the whole file or one of its lines. An uppercase
// letter shared with a missing term (such as the T in a timestamp) does
// not justify allocating a lowercase copy of the entire file.
func (t *findText) matchesWords(text string, ws []string, anyWord bool) bool {
	if t.asciiChanges == 0 {
		if !t.same {
			text = fold(text)
		}
		if anyWord {
			return hasAny(text, ws)
		}
		return hasAll(text, ws)
	}
	for _, w := range ws {
		if containsASCIIChanges(text, w, t.asciiChanges) == anyWord {
			return anyWord
		}
	}
	return !anyWord
}

// Only ASCII uppercase bytes can differ from the canonical text here.
// Search the longest unchanged prefix with the standard substring matcher,
// then check the rest in place. Advance one byte to retain overlapping hits.
func containsASCIIChanges(text, word string, changes uint32) bool {
	prefix := 0
	for ; prefix < len(word); prefix++ {
		ch := word[prefix]
		if ch >= 'a' && ch <= 'z' && changes&(1<<(ch-'a')) != 0 {
			break
		}
	}
	if prefix == len(word) {
		return strings.Contains(text, word)
	}
	for len(text) >= len(word) {
		if prefix > 0 {
			i := strings.Index(text, word[:prefix])
			if i < 0 || i > len(text)-len(word) {
				return false
			}
			text = text[i:]
		}
		j := prefix
		for ; j < len(word); j++ {
			ch := text[j]
			if ch >= 'A' && ch <= 'Z' {
				ch += 'a' - 'A'
			}
			if ch != word[j] {
				break
			}
		}
		if j == len(word) {
			return true
		}
		text = text[1:]
	}
	return false
}

// findCache is what Find keeps between searches: each file's text, and the entries of the lists while no JSON file
// changed. Everything is checked against a fresh stat on every search, so results are those of reading every file.
type findCache struct {
	envOnce       sync.Once
	maxTextBytes  atomic.Int64 // 0: findCacheBytes
	maxKnownBytes atomic.Int64 // 0: defaultFindKnownCacheBytes
	maxDirBytes   atomic.Int64 // 0: defaultFindDirsCacheBytes

	mu                      sync.Mutex
	gen                     uint64
	texts                   map[string]*findText
	oldest, newest          *findText
	textCharge, knownCharge cacheCharge
	textTimer               *time.Timer
	knownUse                time.Time
	bytes                   int
	// metas: the stats of the JSON files known was built from (sorted by path as files lists them).
	metas []fileStat
	known map[string]Entry

	// The walk (files): each directory's listing while its mtime holds (adding, removing or renaming an entry
	// changes it), and the sorted result while no listing changed.
	walkMu     sync.Mutex
	dirCharge  cacheCharge
	dirTimer   *time.Timer
	dirUse     time.Time
	incomplete bool
	walkGen    uint64
	dirs       map[string]*dirListing
	dirBytes   int64 // under walkMu: estimated bytes held by dirs
	walked     bool
	walk       *dirWalk
	walkBytes  int64        // under walkMu: retained pointer arrays in walk and scratch
	scratch    [2][]*dirEnt // the files and days a walk gathers, reused by the next one
	// staleChecked says whether this walkGen was scanned for listings from an older walk. Once none remain,
	// same-generation eviction can take any key without another map-wide search for a stale one.
	staleChecked    bool
	staleCheckedGen uint64

	// reads counts the files text read from disk (tests tell by it what a search did not have to read).
	reads atomic.Int64
	// dirReads counts os.ReadDir calls performed by probeDir (tests verify steady-state walks do not thrash).
	dirReads atomic.Int64
	// knownOverBudget counts known-entry snapshots skipped because their estimated bytes exceeded maxKnownBytes.
	knownOverBudget atomic.Int64
}

func (c *findCache) ensureEnvLimits() {
	c.envOnce.Do(func() {
		if c.maxTextBytes.Load() <= 0 {
			c.maxTextBytes.Store(itemMetaEnvLimit(findTextCacheEnvBytes, int64(findCacheBytes)))
		}
		if c.maxKnownBytes.Load() <= 0 {
			c.maxKnownBytes.Store(itemMetaEnvLimit(findKnownCacheEnvBytes, defaultFindKnownCacheBytes))
		}
		if c.maxDirBytes.Load() <= 0 {
			c.maxDirBytes.Store(itemMetaEnvLimit(findDirsCacheEnvBytes, defaultFindDirsCacheBytes))
		}
	})
}

func (c *findCache) textLimit() int64 {
	c.ensureEnvLimits()
	if v := c.maxTextBytes.Load(); v > 0 {
		return v
	}
	return int64(findCacheBytes)
}

func (c *findCache) knownLimit() int64 {
	c.ensureEnvLimits()
	if v := c.maxKnownBytes.Load(); v > 0 {
		return v
	}
	return defaultFindKnownCacheBytes
}

func (c *findCache) dirsLimit() int64 {
	c.ensureEnvLimits()
	if v := c.maxDirBytes.Load(); v > 0 {
		return v
	}
	return defaultFindDirsCacheBytes
}

func (c *findCache) beginWalkLocked() {
	c.walkGen++
	c.incomplete = false
	c.dirUse = time.Now()
	if c.dirTimer == nil {
		c.dirTimer = NewCacheExpiryTimer(c, findDirsIdle, (*findCache).expireDirs)
	}
}

func (c *findCache) expireDirs() {
	c.walkMu.Lock()
	defer c.walkMu.Unlock()
	if left := findDirsIdle - time.Since(c.dirUse); left > 0 {
		c.dirTimer.Reset(left)
		return
	}
	c.dirTimer = nil
	c.dropWalkLocked()
	c.dirs, c.dirBytes = nil, 0
	c.dirCharge.resize(0)
}

func (c *findCache) dropWalkLocked() {
	c.walk, c.walked, c.walkBytes = nil, false, 0
	c.scratch = [2][]*dirEnt{}
}

// Pointers in the walk and scratch keep whole listing arrays alive. Retain
// them only if every referenced listing is still charged to the cache.
func (c *findCache) trimToWalkBudgetLocked() {
	limit := c.dirCharge.resize(min(c.dirsLimit(), c.dirBytes+c.walkBytes))
	if c.incomplete || c.dirBytes+c.walkBytes > limit {
		c.dropWalkLocked()
	}
	for c.dirBytes > limit && c.evictDirLocked("") {
	}
	c.dirCharge.resize(c.dirBytes + c.walkBytes)
}

// accountWalkLocked estimates the pointer arrays retained by the walk, its search order and the reusable scratch.
func (c *findCache) accountWalkLocked() {
	if c.walk == nil {
		return
	}
	n := findWalkFixedBytes
	adding := func(entries []*dirEnt) { n += int64(cap(entries)) * 8 }
	if w := c.walk; w != nil {
		adding(w.files)
		adding(w.days)
		adding(w.all)
		adding(w.walkDays)
		if w.search != nil {
			adding(w.search.files)
			adding(w.search.days)
			adding(w.search.moments)
		}
	}
	adding(c.scratch[0])
	adding(c.scratch[1])
	c.walkBytes = n
	c.trimToWalkBudgetLocked()
}

// SetFindDirsCacheBytes sets the shared byte cap for cached directory listings and the retained walk, immediately
// trimming excess state above it. Non-positive values restore the default. It takes the walk lock briefly.
func (e *Engine) SetFindDirsCacheBytes(maxBytes int64) {
	if maxBytes <= 0 {
		maxBytes = defaultFindDirsCacheBytes
	}
	c := &e.find
	c.maxDirBytes.Store(maxBytes)
	c.ensureEnvLimits()
	c.walkMu.Lock()
	defer c.walkMu.Unlock()
	c.trimToWalkBudgetLocked()
}

// SetFindCacheLimits configures byte caps for findCache's file text and known-entry caches, immediately trimming
// cached entries above the new bounds. Non-positive values restore the defaults.
func (e *Engine) SetFindCacheLimits(textBytes, knownBytes int64) {
	if textBytes <= 0 {
		textBytes = int64(findCacheBytes)
	}
	if knownBytes <= 0 {
		knownBytes = defaultFindKnownCacheBytes
	}
	c := &e.find
	c.ensureEnvLimits()

	c.mu.Lock()
	c.maxTextBytes.Store(textBytes)
	c.maxKnownBytes.Store(knownBytes)
	c.trimTextsLocked(textBytes)
	c.textCharge.resize(int64(c.bytes))
	if c.known != nil && knownCacheBytes(c.metas, c.known) > knownBytes {
		c.dropKnownLocked()
	}
	c.mu.Unlock()
}

// dirWalk is what one walk of the data dir found (files). Shared and read-only, but for search, which the first
// Search after the walk fills in with walkMu held (searchFiles).
type dirWalk struct {
	files    []*dirEnt // profile files, as walked
	days     []*dirEnt // message days, newest first (stable: same-named days as walked)
	all      []*dirEnt // files then days: what Find looks at
	walkDays []*dirEnt // the days as walked
	search   *searchOrder
}

type dirListing struct {
	stat  fileStat
	ents  []dirEnt
	gen   uint64
	bytes int64
}

// dirEnt is a directory's child with what the searches would otherwise work out for every file on every search.
type dirEnt struct {
	rel      string // relative to the data dir, with slashes
	name, id string // slices of rel
	// The kind is a fixed directory name at the start of rel. Zero for files Find skips.
	kindLen uint8
	dir     bool
	// day: under a messages/ directory. moment: under moments/posts/ (Search reads the .md ones last). file: any
	// other file a search may read: searchable, .md or .json and not a recording's segments.json (transcript.md has
	// the same text), or a Moments .md.
	day, file, moment bool
}

func (d *dirEnt) kind() string { return d.rel[:d.kindLen] }

func (d *dirEnt) fullPath(root string) string { return filepath.Join(root, d.rel) }

func newDirEnt(rel, name string, isDir bool) dirEnt {
	d := dirEnt{dir: isDir, rel: name}
	if rel != "" {
		d.rel = rel + "/" + name
	}
	d.name = d.rel[len(d.rel)-len(name):] // one string kept, not two
	if isDir {
		return d
	}
	if strings.HasPrefix(name, ".") {
		return d
	}
	// A file under messages/ is a day only when allowlisted by searchable (chats/<id>/messages/<day>.md).
	d.day = under(d.rel, "/messages/") && searchable(d.rel)
	d.moment = under(d.rel, "/moments/posts/")
	md := strings.HasSuffix(name, ".md")
	d.file = !d.day && searchable(d.rel) && (md || strings.HasSuffix(name, ".json"))
	if kind, id, ok := entryOf(d.rel); ok && shown(kind, d.rel) {
		d.kindLen, d.id = uint8(len(kind)), id
	}
	return d
}

// under reports whether rel (with slashes) is in a directory named as sub ("/messages/") at any depth.
func under(rel, sub string) bool {
	return strings.HasPrefix(rel, sub[1:]) || strings.Contains(rel, sub)
}

// listDir returns a directory's entries sorted by name, and whether they were read now rather than kept; rel is the
// directory's path relative to the data dir ("" for itself). Called with walkMu held.
func (c *findCache) listDir(dir, rel string) ([]dirEnt, bool) {
	l := c.probeDir(dir, rel)
	return l.ents, c.keepDir(dir, l)
}

// probeDir reads the cache without mutating it so sibling directories
// can be checked concurrently. The walk owner publishes after the batch.
func (c *findCache) probeDir(dir, rel string) *dirListing {
	fi, err := os.Stat(dir)
	if err != nil {
		return &dirListing{}
	}
	st := fileStat{path: dir, mod: fi.ModTime().UnixNano(), size: fi.Size()}
	if l := c.dirs[dir]; l != nil && l.stat == st {
		return l
	}
	c.dirReads.Add(1)
	des, err := os.ReadDir(dir)
	ents := make([]dirEnt, 0, len(des))
	for _, d := range des {
		if d.Type()&os.ModeSymlink != 0 {
			childRel := d.Name()
			if rel != "" {
				childRel = rel + "/" + childRel
			}
			if isProjectLogShardRel(childRel) {
				continue
			}
		}
		ents = append(ents, newDirEnt(rel, d.Name(), d.IsDir()))
	}
	l := &dirListing{ents: ents}
	l.bytes = dirListingBytes(dir, l)
	if err == nil && !settling(st) {
		l.stat = st
	}
	return l
}

// dirListingBytes estimates the retained bytes of a listing: its fixed maps/slices and the relative path strings.
// dirEnt.name and id are slices of rel, so they do not add another copy of the name.
func dirListingBytes(dir string, l *dirListing) int64 {
	n := findDirListingFixedBytes + int64(len(dir)) + int64(cap(l.ents))*findDirEntryFixedBytes
	for i := range l.ents {
		n += int64(len(l.ents[i].rel))
	}
	return n
}

// removeDirLocked drops dir from the cache and accounts for its bytes. walkMu is held.
func (c *findCache) removeDirLocked(dir string) bool {
	l := c.dirs[dir]
	if l == nil {
		return false
	}
	if l.gen == c.walkGen {
		c.incomplete = true
	}
	c.dropWalkLocked()
	c.dirBytes -= l.bytes
	if c.dirBytes < 0 {
		c.dirBytes = 0
	}
	delete(c.dirs, dir)
	return true
}

// evictDirLocked removes one cached directory, preferring listings the current walk did not visit. exclude keeps the
// listing being inserted when every other directory is already gone. It reports whether anything was removed.
func (c *findCache) evictDirLocked(exclude string) bool {
	if !c.staleChecked || c.staleCheckedGen != c.walkGen {
		for dir, l := range c.dirs {
			if dir != exclude && l.gen != c.walkGen {
				return c.removeDirLocked(dir)
			}
		}
		c.staleChecked = true
		c.staleCheckedGen = c.walkGen
	}
	// No older generation remains: the first other key is enough (O(1) map iteration for a non-empty map).
	for dir := range c.dirs {
		if dir != exclude {
			return c.removeDirLocked(dir)
		}
	}
	return false
}

func (c *findCache) pruneDirsLocked(gen uint64) bool {
	pruned := false
	for dir, l := range c.dirs {
		if l.gen != gen {
			if c.removeDirLocked(dir) {
				pruned = true
			}
		}
	}
	if pruned {
		c.dirCharge.resize(c.dirBytes)
	}
	return pruned
}

func (c *findCache) keepDir(dir string, l *dirListing) bool {
	l.gen = c.walkGen
	if c.dirs[dir] == l {
		return false
	}
	c.removeDirLocked(dir)
	c.dropWalkLocked()
	limit := c.dirsLimit()
	if l.stat.path == "" || l.bytes > limit {
		c.incomplete = true
		c.dirCharge.resize(c.dirBytes)
		return true
	}
	grant := c.dirCharge.resize(min(limit, c.dirBytes+l.bytes))
	if l.bytes > grant {
		c.incomplete = true
		c.dirCharge.resize(c.dirBytes)
		return true
	}
	for c.dirBytes+l.bytes > grant && c.evictDirLocked(dir) {
	}
	if c.dirs == nil {
		c.dirs = map[string]*dirListing{}
	}
	c.dirs[dir] = l
	c.dirBytes += l.bytes
	c.dirCharge.resize(c.dirBytes)
	return true
}

func (c *findCache) begin() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	return c.gen
}

// Recording text bypasses the disk cache: a journal may mask a newer physical
// file without changing that file's stat. Other archive files keep their cache.
func (e *Engine) searchText(p string, gen uint64, recording *recordingSearchCache) (*findText, fileStat, bool) {
	return e.searchTextObserved(p, gen, recording, nil)
}

// searchTextObserved is searchText with internal non-recording stat accounting.
func (e *Engine) searchTextObserved(p string, gen uint64, recording *recordingSearchCache, stats *searchRunStats) (*findText, fileStat, bool) {
	rel, _ := filepath.Rel(e.Store.Dir, p)
	return e.searchTextAtRel(p, filepath.ToSlash(rel), gen, recording, stats)
}

// Ranked walks already have a slash-separated relative path. Reuse it
// instead of rebuilding and splitting a path for every candidate.
func (e *Engine) searchTextAtRel(p, rel string, gen uint64, recording *recordingSearchCache, stats *searchRunStats) (*findText, fileStat, bool) {
	if rest, ok := strings.CutPrefix(rel, KindRecording+"/"); ok {
		if id, name, found := strings.Cut(rest, "/"); found && (name == "meta.json" || name == "transcript.md") {
			if recording != nil {
				if t := recording.projection(id).texts[name]; t != nil {
					return t, t.stat, true
				}
			}
			return nil, fileStat{}, false
		}
	}
	return e.find.textObserved(p, gen, stats)
}

func (c *findCache) removeTextLocked(p string) {
	old, ok := c.texts[p]
	if !ok {
		return
	}
	c.unlinkLocked(old)
	c.bytes -= old.cost()
	delete(c.texts, p)
}

func (c *findCache) trimTextsLocked(limit int64) {
	for c.oldest != nil && int64(c.bytes) > limit {
		c.removeTextLocked(c.oldest.stat.path)
	}
}

func (c *findCache) unlinkLocked(t *findText) {
	if t.older != nil {
		t.older.newer = t.newer
	} else {
		c.oldest = t.newer
	}
	if t.newer != nil {
		t.newer.older = t.older
	} else {
		c.newest = t.older
	}
	t.older, t.newer = nil, nil
}

func (c *findCache) touchLocked(t *findText, gen uint64) {
	t.gen = max(t.gen, gen)
	t.lastUse = time.Now()
	c.armTextTimerLocked()
	if c.newest == t {
		return
	}
	if t.newer != nil {
		c.unlinkLocked(t)
	}
	t.older = c.newest
	if c.newest == nil {
		c.oldest = t
	} else {
		c.newest.newer = t
	}
	c.newest = t
}

// text returns a file's text and its stat, from the cache while the file is unchanged.
func (c *findCache) text(p string, gen uint64) (*findText, fileStat, bool) {
	return c.textObserved(p, gen, nil)
}

// textObserved is text with the stat it performs reported to the search's counters. Search paths that do not stat
// before reading still account for the os.Stat here; a nil stats keeps non-search callers unchanged.
func (c *findCache) textObserved(p string, gen uint64, stats *searchRunStats) (*findText, fileStat, bool) {
	fi, err := os.Stat(p)
	stats.noteStat()
	if err != nil {
		return nil, fileStat{}, false
	}
	st := fileStat{path: p, mod: fi.ModTime().UnixNano(), size: fi.Size()}
	c.mu.Lock()
	t := c.texts[p]
	if t != nil && t.stat == st {
		c.touchLocked(t, gen)
		c.mu.Unlock()
		return t, st, true
	}
	c.mu.Unlock()
	c.reads.Add(1)
	// The text is read through one handle between two stats of it, so it is kept only under the stat of the file
	// it came from: a stat by path and a read by path could be two files.
	raw, read, kept, err := readStable(p)
	if err != nil {
		return nil, st, false
	}
	st = read
	s := string(searchableReplayText(p, raw))
	t = newFindText(st, s)
	t.gen = gen
	if !kept || settling(st) {
		return t, st, true // changing while read, or just now: used once, not kept
	}
	c.admit(t)
	return t, st, true
}

func (c *findCache) admit(t *findText) {
	cost := t.cost()
	c.mu.Lock()
	defer c.mu.Unlock()
	p := t.stat.path
	c.removeTextLocked(p)
	defer func() { c.textCharge.resize(int64(c.bytes)) }()
	limit := c.textLimit()
	if int64(cost) > limit {
		return
	}
	grant := c.textCharge.resize(min(limit, int64(c.bytes)+int64(cost)))
	if int64(cost) > grant {
		return
	}
	c.trimTextsLocked(grant - int64(cost))
	if c.texts == nil {
		c.texts = map[string]*findText{}
	}
	c.texts[p] = t
	c.touchLocked(t, max(c.gen, t.gen))
	c.bytes += cost
}

// readStable reads a file through one handle and returns its text with the handle's stat, and whether the text is
// that stat's: the handle's stat is the same after the read and the length read is its size.
func readStable(p string) ([]byte, fileStat, bool, error) {
	return readStableInto(p, nil)
}

// A caller owning the result only until the next read may reuse its buffer.
func readStableInto(p string, scratch []byte) ([]byte, fileStat, bool, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, fileStat{}, false, err
	}
	defer f.Close()
	stat := func() (fileStat, error) {
		fi, err := f.Stat()
		if err != nil {
			return fileStat{}, err
		}
		return fileStat{path: p, mod: fi.ModTime().UnixNano(), size: fi.Size()}, nil
	}
	st, err := stat()
	if err != nil {
		return nil, fileStat{}, false, err
	}
	if findReadHook != nil {
		findReadHook(p)
	}
	b := bytes.NewBuffer(scratch[:0])
	b.Grow(int(st.size) + bytes.MinRead) // the size and room to see the end without growing, as os.ReadFile
	if _, err := b.ReadFrom(f); err != nil {
		return nil, st, false, err
	}
	after, err := stat()
	return b.Bytes(), st, err == nil && after == st && int64(b.Len()) == st.size, nil
}

// textAt is text for a file whose stat was just read (st): the cached text when it is of that stat; otherwise the
// file is read as it is now.
func (c *findCache) textAt(p string, gen uint64, st fileStat) (*findText, bool) {
	return c.textAtObserved(p, gen, st, nil)
}

// textAtObserved reports an internal re-stat to stats when the supplied stat did not match the retained text.
func (c *findCache) textAtObserved(p string, gen uint64, st fileStat, stats *searchRunStats) (*findText, bool) {
	c.mu.Lock()
	if t := c.texts[p]; t != nil && t.stat == st {
		c.touchLocked(t, gen)
		c.mu.Unlock()
		return t, true
	}
	c.mu.Unlock()
	t, _, ok := c.textObserved(p, gen, stats)
	return t, ok
}

// seen marks the cached texts of files the search gen did not read but found unchanged (their stats now are files'):
// prune keeps them.
func (c *findCache) seen(gen uint64, files func(yield func(fileStat) bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.texts) == 0 {
		return
	}
	files(func(st fileStat) bool {
		if t := c.texts[st.path]; t != nil && t.stat == st {
			t.gen = gen
		}
		return true
	})
}

// Allow 192 bytes for the aligned text (including fileStat and LRU
// links) and 64 for the map key/value, control bytes and spare slots.
// The path and original text each have one backing allocation.
func (t *findText) cost() int {
	n := 192 + 64 + len(t.stat.path) + len(t.raw)
	if t.recording != nil {
		n += t.recording.bytes
	}
	return n
}

// prune drops the files the search gen and those after it did not see (deleted, or no longer searched).
func (c *findCache) prune(gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for p, t := range c.texts {
		if t.gen < gen {
			c.removeTextLocked(p)
		}
	}
	c.textCharge.resize(int64(c.bytes))
}

func knownCacheBytes(metas []fileStat, known map[string]Entry) int64 {
	n := int64(len(metas)) * 96
	for i := range metas {
		n += int64(len(metas[i].path))
	}
	for k, en := range known {
		// The map stores large Entry values indirectly. Include the rest
		// of the aligned struct beyond entryBytes' fixed allowance and
		// the map key header, pointer and spare slots.
		n += 640 - entryIndexRowFixedBytes + entryBytes(&en)
		n += int64(len(k) + len(en.Source) + len(en.RecordingKind) + len(en.RecordingDate) + len(en.MeetingID) + len(en.URL) + len(en.Where) + len(en.MinutesState) + len(en.Paused))
	}
	return n
}

// entries returns the lists' entries, built again by list unless metas (the JSON files' stats now) are those they
// were built from. The map is shared: callers only read it.
func (c *findCache) entries(metas []fileStat, list func() map[string]Entry) map[string]Entry {
	return c.entriesContext(context.Background(), metas, list)
}

// entriesContext is entries with a cancellation check before the rebuilt map is published. A Find canceled while
// recording metadata is being gathered must not leave a partial known map for later searches.
func (c *findCache) entriesContext(ctx context.Context, metas []fileStat, list func() map[string]Entry) map[string]Entry {
	c.mu.Lock()
	if c.known != nil && slices.Equal(c.metas, metas) {
		known := c.known
		c.knownUse = time.Now()
		c.mu.Unlock()
		return known
	}
	c.mu.Unlock()
	known := list()
	if ctx.Err() != nil {
		return known
	}
	for _, m := range metas {
		if settling(m) {
			return known // a file just written: build again next time
		}
	}
	if ctx.Err() != nil {
		return known
	}
	knownBytes := knownCacheBytes(metas, known)
	c.mu.Lock()
	defer c.mu.Unlock()
	limit := c.knownLimit()
	if ctx.Err() != nil {
		return known
	}
	withinBudget := knownBytes <= limit && c.knownCharge.resize(knownBytes) == knownBytes
	if !withinBudget {
		c.knownOverBudget.Add(1)
		c.dropKnownLocked()
	} else {
		c.metas, c.known = slices.Clone(metas), known
		c.knownUse = time.Now()
		c.armTextTimerLocked()
	}
	return known
}

func (c *findCache) dropKnownLocked() {
	c.metas, c.known = nil, nil
	c.knownUse = time.Time{}
	c.knownCharge.resize(0)
}

// One timer follows the LRU tail and the separate known snapshot. A weak
// reference lets short-lived engines disappear before the idle deadline.
func (c *findCache) armTextTimerLocked() {
	if c.textTimer == nil {
		c.textTimer = NewCacheExpiryTimer(c, findTextIdle, (*findCache).expireTexts)
	}
}

func (c *findCache) expireTexts() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for c.oldest != nil && now.Sub(c.oldest.lastUse) >= findTextIdle {
		c.removeTextLocked(c.oldest.stat.path)
	}
	c.textCharge.resize(int64(c.bytes))
	if c.oldest == nil {
		c.texts = nil
	}
	if now.Sub(c.knownUse) >= findTextIdle {
		c.dropKnownLocked()
	}
	next := c.knownUse
	if c.oldest != nil && (next.IsZero() || c.oldest.lastUse.Before(next)) {
		next = c.oldest.lastUse
	}
	if next.IsZero() {
		c.textTimer = nil
		return
	}
	c.textTimer.Reset(findTextIdle - now.Sub(next))
}
