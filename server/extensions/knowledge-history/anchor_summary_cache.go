package kbhistory

import (
	"container/list"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/sdk/go/history"
)

const defaultAnchorSummaryCacheEntries = 64

// anchorFileStamp identifies one version of an anchors-<source>.json file on disk.
// On Unix platforms it includes device and inode so atomic replacements are detected
// even when size and coarse modification time happen to match.
type anchorFileStamp struct {
	size     int64
	modUnix  int64
	dev      uint64
	ino      uint64
	hasInode bool
}

type anchorSummaryCacheEntry struct {
	path         string
	source       string
	stamp        anchorFileStamp
	cleanJournal bool
	summary      *historyAnchorsSummary
	elem         *list.Element
}

type anchorSummaryFlight struct {
	stamp   anchorFileStamp
	source  string
	done    chan struct{}
	summary *historyAnchorsSummary
	err     error
}

// anchorSummaryCache caches lightweight historyAnchorsSummary projections keyed by cleaned
// file path and validated against file metadata (size, mtime, and Unix dev/inode). Concurrent
// cold misses for the same file stamp share a single streaming parse, and in-process journal
// appends update matching clean entries in place without re-reading the file.
type anchorSummaryCache struct {
	mu         sync.Mutex
	maxEntries int
	version    uint64
	entries    map[string]*anchorSummaryCacheEntry
	lru        *list.List
	inFlight   map[string]*anchorSummaryFlight
	parses     atomic.Int64
	parseFn    func(path, source string) (*historyAnchorsSummary, bool, anchorFileStamp, error) // test hook; nil uses parseHistoryAnchorsSummary
}

var defaultAnchorSummaryCache = newAnchorSummaryCache(defaultAnchorSummaryCacheEntries)

func newAnchorSummaryCache(maxEntries int) *anchorSummaryCache {
	if maxEntries <= 0 {
		maxEntries = defaultAnchorSummaryCacheEntries
	}
	return &anchorSummaryCache{
		maxEntries: maxEntries,
		entries:    make(map[string]*anchorSummaryCacheEntry),
		lru:        list.New(),
		inFlight:   make(map[string]*anchorSummaryFlight),
	}
}

func (c *anchorSummaryCache) parseCount() int64 {
	return c.parses.Load()
}

func (c *anchorSummaryCache) deleteLocked(cleanPath string) {
	if ent := c.entries[cleanPath]; ent != nil {
		c.lru.Remove(ent.elem)
		delete(c.entries, cleanPath)
	}
}

func (c *anchorSummaryCache) putLocked(cleanPath, source string, stamp anchorFileStamp, cleanJournal bool, summary *historyAnchorsSummary) {
	if ent := c.entries[cleanPath]; ent != nil {
		ent.source = source
		ent.stamp = stamp
		ent.cleanJournal = cleanJournal
		ent.summary = summary
		c.lru.MoveToFront(ent.elem)
		return
	}
	ent := &anchorSummaryCacheEntry{
		path:         cleanPath,
		source:       source,
		stamp:        stamp,
		cleanJournal: cleanJournal,
		summary:      summary,
	}
	ent.elem = c.lru.PushFront(ent)
	c.entries[cleanPath] = ent
	for len(c.entries) > c.maxEntries {
		tail := c.lru.Back()
		if tail == nil {
			break
		}
		evict := tail.Value.(*anchorSummaryCacheEntry)
		c.lru.Remove(tail)
		delete(c.entries, evict.path)
	}
}

func (c *anchorSummaryCache) invalidate(path string) {
	cleanPath := filepath.Clean(path)
	c.mu.Lock()
	c.version++
	c.deleteLocked(cleanPath)
	c.mu.Unlock()
}

// applyAppend updates a cached clean Format 1 summary after saveHistoryAnchors appends d.
// If the file was not cached or its pre-append stamp does not match, any entry is evicted.
func (c *anchorSummaryCache) applyAppend(path, source string, preStamp, postStamp anchorFileStamp, postOK bool, d historyAnchorDelta) {
	cleanPath := filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.version++
	ent := c.entries[cleanPath]
	if ent == nil || !postOK || !ent.cleanJournal || ent.stamp != preStamp || ent.source != source {
		c.deleteLocked(cleanPath)
		return
	}
	next := ent.summary.cloneForUpdate()
	next.applyDelta(d)
	ent.summary = next
	ent.stamp = postStamp
	c.lru.MoveToFront(ent.elem)
}

func (c *anchorSummaryCache) load(path, source string) (*historyAnchorsSummary, error) {
	cleanPath := filepath.Clean(path)
	info, err := os.Stat(cleanPath)
	if err != nil {
		c.invalidate(cleanPath)
		if errors.Is(err, fs.ErrNotExist) {
			return &historyAnchorsSummary{Source: source, Format: historyAnchorFormat}, nil
		}
		return nil, err
	}
	stamp := anchorStampFromInfo(info)

	c.mu.Lock()
	if ent := c.entries[cleanPath]; ent != nil && ent.stamp == stamp && ent.source == source {
		c.lru.MoveToFront(ent.elem)
		out := ent.summary.clone()
		c.mu.Unlock()
		return out, nil
	}
	if flight := c.inFlight[cleanPath]; flight != nil && flight.stamp == stamp && flight.source == source {
		c.mu.Unlock()
		<-flight.done
		if flight.err != nil {
			return nil, flight.err
		}
		return flight.summary.clone(), nil
	}
	genBefore := c.version
	var flight *anchorSummaryFlight
	if c.inFlight[cleanPath] == nil {
		flight = &anchorSummaryFlight{
			stamp:  stamp,
			source: source,
			done:   make(chan struct{}),
		}
		c.inFlight[cleanPath] = flight
	}
	c.mu.Unlock()

	var (
		summary      *historyAnchorsSummary
		cleanJournal bool
		openStamp    anchorFileStamp
		notExist     bool
		parseErr     error
	)
	defer func() {
		if flight != nil {
			flight.summary = summary
			flight.err = parseErr
			c.mu.Lock()
			if c.inFlight[cleanPath] == flight {
				delete(c.inFlight, cleanPath)
			}
			c.mu.Unlock()
			close(flight.done)
		}
	}()

	c.parses.Add(1)
	parse := c.parseFn
	if parse == nil {
		parse = parseHistoryAnchorsSummary
	}
	summary, cleanJournal, openStamp, parseErr = parse(cleanPath, source)
	if errors.Is(parseErr, fs.ErrNotExist) {
		summary = &historyAnchorsSummary{Source: source, Format: historyAnchorFormat}
		parseErr = nil
		notExist = true
	}
	if parseErr != nil || notExist {
		c.mu.Lock()
		if c.version == genBefore {
			c.deleteLocked(cleanPath)
		}
		c.mu.Unlock()
		if parseErr != nil {
			return nil, parseErr
		}
		return summary.clone(), nil
	}

	afterInfo, afterErr := os.Stat(cleanPath)
	stable := afterErr == nil && anchorStampFromInfo(afterInfo) == openStamp
	if stable {
		c.mu.Lock()
		if c.version == genBefore {
			c.putLocked(cleanPath, source, openStamp, cleanJournal, summary)
		}
		c.mu.Unlock()
	}
	return summary.clone(), nil
}

func (s *historyAnchorsSummary) applyDelta(d historyAnchorDelta) {
	s.Done = d.Done
	s.Since = d.Since
	s.UpdatedAt = d.UpdatedAt
	if d.LocalSeed != nil {
		cp := *d.LocalSeed
		s.LocalSeed = &cp
	}
	for _, y := range d.Years {
		y.Periods = slices.Clone(y.Periods)
		i := slices.IndexFunc(s.Years, func(old historyAnchorYear) bool { return old.Year == y.Year })
		if i >= 0 {
			s.Years[i] = y
		} else {
			s.Years = append(s.Years, y)
		}
	}
	sort.SliceStable(s.Years, func(i, j int) bool { return s.Years[i].Year > s.Years[j].Year })
	for _, a := range d.Anchors {
		// Match full-load recordChat: ignore unusable entries with empty chat or position so
		// completion() and addUnlisted() agree on unlisted chats.
		if a.Chat != "" && a.Position != "" {
			s.recordChat(a.Chat, a.Source)
		}
	}
}

// clone returns a caller-safe projection. The unexported chatOrder and chatSources fields
// are never mutated after a summary is published, so readers share them without copying.
func (s *historyAnchorsSummary) clone() *historyAnchorsSummary {
	if s == nil {
		return nil
	}
	out := *s
	if len(s.Years) > 0 {
		out.Years = make([]historyAnchorYear, len(s.Years))
		for i, y := range s.Years {
			y.Periods = slices.Clone(y.Periods)
			out.Years[i] = y
		}
	}
	if s.LocalSeed != nil {
		cp := *s.LocalSeed
		out.LocalSeed = &cp
	}
	return &out
}

func (s *historyAnchorsSummary) cloneForUpdate() *historyAnchorsSummary {
	out := s.clone()
	out.chatOrder = slices.Clone(s.chatOrder)
	out.chatSources = maps.Clone(s.chatSources)
	return out
}

func parseHistoryAnchorsSummary(path, source string) (s *historyAnchorsSummary, cleanJournal bool, openStamp anchorFileStamp, err error) {
	s = &historyAnchorsSummary{
		Source: source,
		Format: historyAnchorFormat,
	}
	var snapshotFormat int
	_, needsCompact, stat, err := streamAnchorFile(
		path,
		func(meta historyAnchorMeta) {
			snapshotFormat = meta.Format
			s.Format = historyAnchorFormat
			s.Source = meta.Source
			s.Years = meta.Years
			s.Done = meta.Done
			s.LocalSeed = meta.LocalSeed
			s.Since = meta.Since
			s.UpdatedAt = meta.UpdatedAt
		},
		func(d historyAnchorDelta) {
			s.Done = d.Done
			s.Since = d.Since
			s.UpdatedAt = d.UpdatedAt
			if d.LocalSeed != nil {
				cp := *d.LocalSeed
				s.LocalSeed = &cp
			}
			for _, y := range d.Years {
				i := slices.IndexFunc(s.Years, func(old historyAnchorYear) bool { return old.Year == y.Year })
				if i >= 0 {
					s.Years[i] = y
				} else {
					s.Years = append(s.Years, y)
				}
			}
			sort.SliceStable(s.Years, func(i, j int) bool { return s.Years[i].Year > s.Years[j].Year })
		},
		func(a history.HistoryAnchor, _ anchorDiskSpan) {
			// Match full-load recordChat: ignore unusable entries with empty chat or position so
			// completion() and addUnlisted() agree on unlisted chats.
			if a.Chat != "" && a.Position != "" {
				s.recordChat(a.Chat, a.Source)
			}
		},
	)
	if err != nil {
		return nil, false, anchorFileStamp{}, err
	}
	return s, !needsCompact && snapshotFormat == historyAnchorFormat, stat.stamp, nil
}
