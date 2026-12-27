package kb

import (
	"container/list"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/bits"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Bounded, file-stamp-validated two-layer (immutable baseline + delta overlay) LRU caches for per-chat
// .receipts.json/.receipts.log and retention.json/.retention.log.
//
// Active chats append small delta records frequently while their baseline files stay unchanged until compaction.
// Keeping the decoded baseline immutable and replaying only the small delta log when the log stamp advances avoids
// repeated multi-megabyte JSON unmarshaling on hot ingest and reaction-update paths, while remaining strictly bounded
// in memory and consistent across crashes, compactions, and external file changes.
const (
	receiptCacheMaxEntries   = 64
	defaultReceiptCacheBytes = int64(16 << 20)
	receiptCacheEnvBytes     = "KB_RECEIPT_CACHE_BYTES"

	ledgerCacheMaxEntries   = 64
	defaultLedgerCacheBytes = int64(8 << 20)
	ledgerCacheEnvBytes     = "KB_LEDGER_CACHE_BYTES"

	archiveCacheEntryFixedBytes = int64(256)
)

type archiveFileStamp struct {
	exists bool
	meta   metaStamp
}

func statArchiveFile(path string) (archiveFileStamp, bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return archiveFileStamp{exists: false}, true, nil
	}
	if err != nil {
		return archiveFileStamp{}, false, err
	}
	if !info.Mode().IsRegular() {
		return archiveFileStamp{}, false, nil
	}
	return archiveFileStamp{exists: true, meta: stampOf(info)}, true, nil
}

func readJSONWithStamp(path string, out any) (archiveFileStamp, bool, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return archiveFileStamp{exists: false}, false, true, nil
	}
	if err != nil {
		return archiveFileStamp{}, false, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return archiveFileStamp{}, false, false, err
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return archiveFileStamp{}, false, false, err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return archiveFileStamp{}, false, false, err
	}
	if !info.Mode().IsRegular() {
		return archiveFileStamp{}, true, false, nil
	}
	openStamp := archiveFileStamp{exists: true, meta: stampOf(info)}
	after, aerr := os.Stat(path)
	cacheable := aerr == nil && after.Mode().IsRegular() && stampOf(after) == openStamp.meta
	return openStamp, true, cacheable, nil
}

// receiptView is a read-only view over a chat's receipt baseline and delta overlay.
// Callers must never mutate any map reachable through receiptView.
type receiptView struct {
	source, chat string
	gen          uint64
	baseIDs      map[string]time.Time
	baseLines    map[string]messageReceiptLine
	overlayIDs   map[string]time.Time
	overlayLines map[string]messageReceiptLine
}

func (v receiptView) lookupID(mid string) (time.Time, bool) {
	if at, ok := v.overlayIDs[mid]; ok {
		return at, true
	}
	at, ok := v.baseIDs[mid]
	return at, ok
}

func (v receiptView) lookupLine(mid string) (messageReceiptLine, bool) {
	if lr, ok := v.overlayLines[mid]; ok {
		return lr, true
	}
	lr, ok := v.baseLines[mid]
	return lr, ok
}

type receiptCacheEntry struct {
	baseBytes int64 // includes the key and fixed entry cost; reused across log refreshes
	baseStamp archiveFileStamp
	logStamp  archiveFileStamp
	logDirty  bool
	base      *messageReceipts      // immutable once published
	overlay   messageReceiptEntries // immutable once published
	size      int64
	elem      *list.Element
}

func (e *receiptCacheEntry) view() receiptView {
	return receiptView{
		source:       e.base.Source,
		chat:         e.base.Chat,
		gen:          e.base.Gen,
		baseIDs:      e.base.IDs,
		baseLines:    e.base.Lines,
		overlayIDs:   e.overlay.IDs,
		overlayLines: e.overlay.Lines,
	}
}

type receiptCache struct {
	mu        sync.Mutex
	entries   map[string]*receiptCacheEntry
	order     *list.List
	bytes     int64
	maxBytes  atomic.Int64
	baseReads atomic.Int64 // full .receipts.json disk reads (tests & benchmarks)
	logReads  atomic.Int64 // .receipts.log disk reads (tests & benchmarks)
}

func (c *receiptCache) configureFromEnv() {
	c.maxBytes.Store(itemMetaEnvLimit(receiptCacheEnvBytes, defaultReceiptCacheBytes))
}

func (c *receiptCache) byteLimit() int64 {
	if limit := c.maxBytes.Load(); limit > 0 {
		return limit
	}
	return defaultReceiptCacheBytes
}

// Each map slot holds a string header and either a time or a hash header
// plus a padded flag (40 bytes total on 64-bit systems). Allow for group
// control bytes, alignment, the 7/8 load limit and power-of-two growth.
func receiptMapBytes(n int) int64 {
	groups := int64(1)
	if n > 8 {
		groups <<= bits.Len64((uint64(n) - 1) / 7)
	}
	return 64 + groups*352
}

func receiptStringBytes(s string) int64 {
	return (int64(len(s)) + 15) &^ 15
}

func receiptPayloadBytes(ids map[string]time.Time, lines map[string]messageReceiptLine) int64 {
	var n int64
	if ids != nil {
		n += receiptMapBytes(len(ids))
		for id := range ids {
			n += receiptStringBytes(id)
		}
	}
	if lines != nil {
		n += receiptMapBytes(len(lines))
		for id, line := range lines {
			n += receiptStringBytes(id) + receiptStringBytes(line.Hash)
		}
	}
	return n
}

func receiptEntryBytes(id string, base *messageReceipts, overlay messageReceiptEntries) int64 {
	return 384 + receiptStringBytes(id) + receiptStringBytes(base.Source) + receiptStringBytes(base.Chat) +
		receiptPayloadBytes(base.IDs, base.Lines) + receiptPayloadBytes(overlay.IDs, overlay.Lines)
}

func (c *receiptCache) lookup(id string, baseStamp, logStamp archiveFileStamp) (view receiptView, base *messageReceipts, fullHit bool, baseHit bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[id]
	if !ok || e.baseStamp != baseStamp {
		return receiptView{}, nil, false, false
	}
	c.order.MoveToFront(e.elem)
	if !e.logDirty && e.logStamp == logStamp {
		return e.view(), e.base, true, true
	}
	return receiptView{}, e.base, false, true
}

func (c *receiptCache) put(id string, baseStamp, logStamp archiveFileStamp, base *messageReceipts, overlay messageReceiptEntries) {
	// Replaying a small delta must not rescan the immutable baseline.
	c.mu.Lock()
	var baseBytes int64
	if old := c.entries[id]; old != nil && old.base == base {
		baseBytes = old.baseBytes
	}
	c.mu.Unlock()
	if baseBytes == 0 {
		baseBytes = receiptEntryBytes(id, base, messageReceiptEntries{})
	}
	size := baseBytes + receiptPayloadBytes(overlay.IDs, overlay.Lines)
	maxBytes := c.byteLimit()
	c.mu.Lock()
	defer c.mu.Unlock()
	if size > maxBytes {
		if old, ok := c.entries[id]; ok {
			c.order.Remove(old.elem)
			c.bytes -= old.size
			delete(c.entries, id)
		}
		return
	}
	if c.entries == nil {
		c.entries, c.order = map[string]*receiptCacheEntry{}, list.New()
	}
	if e, ok := c.entries[id]; ok {
		c.bytes -= e.size
		e.baseStamp, e.logStamp, e.logDirty = baseStamp, logStamp, false
		e.base, e.overlay, e.size, e.baseBytes = base, overlay, size, baseBytes
		c.bytes += size
		c.order.MoveToFront(e.elem)
		c.evictLocked(maxBytes)
		return
	}
	c.entries[id] = &receiptCacheEntry{
		baseBytes: baseBytes,
		baseStamp: baseStamp,
		logStamp:  logStamp,
		base:      base,
		overlay:   overlay,
		size:      size,
		elem:      c.order.PushFront(id),
	}
	c.bytes += size
	c.evictLocked(maxBytes)
}

func (c *receiptCache) drop(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[id]; ok {
		c.order.Remove(e.elem)
		c.bytes -= e.size
		delete(c.entries, id)
	}
}

func (c *receiptCache) dropOverlay(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[id]; ok {
		e.logDirty = true
	}
}

func (c *receiptCache) evictLocked(maxBytes int64) {
	if c.order == nil {
		return
	}
	for c.order.Len() > 0 && (len(c.entries) > receiptCacheMaxEntries || c.bytes > maxBytes) {
		oldest := c.order.Back()
		key := oldest.Value.(string)
		c.order.Remove(oldest)
		if old := c.entries[key]; old != nil {
			c.bytes -= old.size
			delete(c.entries, key)
		}
	}
}

func (s *Store) replayReceiptOverlay(id string, gen uint64) (messageReceiptEntries, archiveFileStamp, bool, error) {
	var overlay messageReceiptEntries
	logStamp, read, cacheable, err := replayArchiveDeltasWithStamp(s.path(KindChat, id, ingestReceiptLog), gen, func(entries messageReceiptEntries) {
		if len(entries.IDs) > 0 {
			if overlay.IDs == nil {
				overlay.IDs = make(map[string]time.Time, len(entries.IDs))
			}
			maps.Copy(overlay.IDs, entries.IDs)
		}
		if len(entries.Lines) > 0 {
			if overlay.Lines == nil {
				overlay.Lines = make(map[string]messageReceiptLine, len(entries.Lines))
			}
			maps.Copy(overlay.Lines, entries.Lines)
		}
	})
	if read {
		s.receiptsCache.logReads.Add(1)
	}
	if err != nil {
		return messageReceiptEntries{}, archiveFileStamp{}, false, err
	}
	return overlay, logStamp, cacheable, nil
}

func (s *Store) readReceiptView(id string) (receiptView, bool, error) {
	basePath := s.path(KindChat, id, ingestReceipts)
	logPath := s.path(KindChat, id, ingestReceiptLog)
	baseStamp, baseStatOK, err := statArchiveFile(basePath)
	if err != nil {
		return receiptView{}, false, err
	}
	if baseStatOK && !baseStamp.exists {
		s.receiptsCache.drop(id)
		return receiptView{}, false, nil
	}
	logStamp, logStatOK, err := statArchiveFile(logPath)
	if err != nil {
		return receiptView{}, false, err
	}
	if baseStatOK && logStatOK {
		if view, base, fullHit, baseHit := s.receiptsCache.lookup(id, baseStamp, logStamp); fullHit {
			return view, true, nil
		} else if baseHit {
			overlay, actualLogStamp, logCacheable, err := s.replayReceiptOverlay(id, base.Gen)
			if err != nil {
				return receiptView{}, false, err
			}
			afterBaseStamp, afterBaseOK, err := statArchiveFile(basePath)
			if err != nil {
				return receiptView{}, false, err
			}
			if afterBaseOK && afterBaseStamp == baseStamp {
				if logCacheable {
					s.receiptsCache.put(id, baseStamp, actualLogStamp, base, overlay)
				}
				return receiptView{
					source:       base.Source,
					chat:         base.Chat,
					gen:          base.Gen,
					baseIDs:      base.IDs,
					baseLines:    base.Lines,
					overlayIDs:   overlay.IDs,
					overlayLines: overlay.Lines,
				}, true, nil
			}
		}
	}

	var base messageReceipts
	actualBaseStamp, ok, baseCacheable, err := readJSONWithStamp(basePath, &base)
	if err != nil {
		return receiptView{}, false, err
	}
	if !ok {
		s.receiptsCache.drop(id)
		return receiptView{}, false, nil
	}
	s.receiptsCache.baseReads.Add(1)
	if base.IDs == nil {
		return receiptView{}, false, fmt.Errorf("archive identity mismatch for %s", id)
	}
	overlay, actualLogStamp, logCacheable, err := s.replayReceiptOverlay(id, base.Gen)
	if err != nil {
		return receiptView{}, false, err
	}
	if baseCacheable && logCacheable {
		s.receiptsCache.put(id, actualBaseStamp, actualLogStamp, &base, overlay)
	}
	return receiptView{
		source:       base.Source,
		chat:         base.Chat,
		gen:          base.Gen,
		baseIDs:      base.IDs,
		baseLines:    base.Lines,
		overlayIDs:   overlay.IDs,
		overlayLines: overlay.Lines,
	}, true, nil
}

func (s *Store) receiptView(source, chat, id string) (receiptView, error) {
	v, ok, err := s.readReceiptView(id)
	if err != nil {
		return receiptView{}, err
	}
	if !ok {
		return receiptView{source: source, chat: chat}, nil
	}
	if v.source != source || v.chat != chat {
		return receiptView{}, fmt.Errorf("archive identity mismatch for %s", id)
	}
	return v, nil
}

// ledgerView is a read-only view over a chat's retention ledger baseline and delta overlay.
// Callers must never mutate any map reachable through ledgerView.
type ledgerView struct {
	gen     uint64
	rule    string
	base    map[string]map[string]string
	overlay map[string]map[string]string
}

func (v ledgerView) lookup(day, key string) (string, bool) {
	if r, ok := v.overlay[day][key]; ok {
		return r, true
	}
	r, ok := v.base[day][key]
	return r, ok
}

type ledgerCacheEntry struct {
	baseStamp archiveFileStamp
	logStamp  archiveFileStamp
	logDirty  bool
	base      *retentionLedger             // immutable once published
	overlay   map[string]map[string]string // immutable once published
	size      int64
	elem      *list.Element
}

func (e *ledgerCacheEntry) view() ledgerView {
	return ledgerView{
		gen:     e.base.Gen,
		rule:    e.base.Rule,
		base:    e.base.Lines,
		overlay: e.overlay,
	}
}

type ledgerCache struct {
	mu        sync.Mutex
	entries   map[string]*ledgerCacheEntry
	order     *list.List
	bytes     int64
	maxBytes  atomic.Int64
	baseReads atomic.Int64 // full retention.json disk reads (tests & benchmarks)
	logReads  atomic.Int64 // .retention.log disk reads (tests & benchmarks)
}

func (c *ledgerCache) configureFromEnv() {
	c.maxBytes.Store(itemMetaEnvLimit(ledgerCacheEnvBytes, defaultLedgerCacheBytes))
}

func (c *ledgerCache) byteLimit() int64 {
	if limit := c.maxBytes.Load(); limit > 0 {
		return limit
	}
	return defaultLedgerCacheBytes
}

func ledgerEntryBytes(id string, base *retentionLedger, overlay map[string]map[string]string) int64 {
	n := archiveCacheEntryFixedBytes + int64(len(id)+len(base.Rule))
	for _, day := range base.Lines {
		n += 64 + int64(len(day))*80
	}
	for _, day := range overlay {
		n += 64 + int64(len(day))*80
	}
	return n
}

func (c *ledgerCache) lookup(id string, baseStamp, logStamp archiveFileStamp) (view ledgerView, base *retentionLedger, fullHit bool, baseHit bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[id]
	if !ok || e.baseStamp != baseStamp {
		return ledgerView{}, nil, false, false
	}
	c.order.MoveToFront(e.elem)
	if !e.logDirty && e.logStamp == logStamp {
		return e.view(), e.base, true, true
	}
	return ledgerView{}, e.base, false, true
}

func (c *ledgerCache) put(id string, baseStamp, logStamp archiveFileStamp, base *retentionLedger, overlay map[string]map[string]string) {
	size := ledgerEntryBytes(id, base, overlay)
	maxBytes := c.byteLimit()
	c.mu.Lock()
	defer c.mu.Unlock()
	if size > maxBytes {
		if old, ok := c.entries[id]; ok {
			c.order.Remove(old.elem)
			c.bytes -= old.size
			delete(c.entries, id)
		}
		return
	}
	if c.entries == nil {
		c.entries, c.order = map[string]*ledgerCacheEntry{}, list.New()
	}
	if e, ok := c.entries[id]; ok {
		c.bytes -= e.size
		e.baseStamp, e.logStamp, e.logDirty = baseStamp, logStamp, false
		e.base, e.overlay, e.size = base, overlay, size
		c.bytes += size
		c.order.MoveToFront(e.elem)
		c.evictLocked(maxBytes)
		return
	}
	c.entries[id] = &ledgerCacheEntry{
		baseStamp: baseStamp,
		logStamp:  logStamp,
		base:      base,
		overlay:   overlay,
		size:      size,
		elem:      c.order.PushFront(id),
	}
	c.bytes += size
	c.evictLocked(maxBytes)
}

func (c *ledgerCache) drop(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[id]; ok {
		c.order.Remove(e.elem)
		c.bytes -= e.size
		delete(c.entries, id)
	}
}

func (c *ledgerCache) dropOverlay(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[id]; ok {
		e.logDirty = true
	}
}

func (c *ledgerCache) evictLocked(maxBytes int64) {
	if c.order == nil {
		return
	}
	for c.order.Len() > 0 && (len(c.entries) > ledgerCacheMaxEntries || c.bytes > maxBytes) {
		oldest := c.order.Back()
		key := oldest.Value.(string)
		c.order.Remove(oldest)
		if old := c.entries[key]; old != nil {
			c.bytes -= old.size
			delete(c.entries, key)
		}
	}
}

func (s *Store) replayLedgerOverlay(id string, gen uint64) (map[string]map[string]string, archiveFileStamp, bool, error) {
	var overlay map[string]map[string]string
	logStamp, read, cacheable, err := replayArchiveDeltasWithStamp(s.path(KindChat, id, retentionLog), gen, func(entries map[string]map[string]string) {
		if len(entries) > 0 && overlay == nil {
			overlay = make(map[string]map[string]string, len(entries))
		}
		for day, rules := range entries {
			if len(rules) == 0 {
				continue
			}
			if overlay[day] == nil {
				overlay[day] = make(map[string]string, len(rules))
			}
			maps.Copy(overlay[day], rules)
		}
	})
	if read {
		s.ledgerCache.logReads.Add(1)
	}
	if err != nil {
		return nil, archiveFileStamp{}, false, fmt.Errorf("retention ledger of %s: %w", id, err)
	}
	return overlay, logStamp, cacheable, nil
}

func (s *Store) readLedgerView(id string) (ledgerView, bool, error) {
	basePath := s.ledgerPath(id)
	logPath := s.path(KindChat, id, retentionLog)
	baseStamp, baseStatOK, err := statArchiveFile(basePath)
	if err != nil {
		return ledgerView{}, false, fmt.Errorf("retention ledger of %s: %w", id, err)
	}
	if baseStatOK && !baseStamp.exists {
		s.ledgerCache.drop(id)
		return ledgerView{}, false, nil
	}
	logStamp, logStatOK, err := statArchiveFile(logPath)
	if err != nil {
		return ledgerView{}, false, fmt.Errorf("retention ledger of %s: %w", id, err)
	}
	if baseStatOK && logStatOK {
		if view, base, fullHit, baseHit := s.ledgerCache.lookup(id, baseStamp, logStamp); fullHit {
			return view, true, nil
		} else if baseHit {
			overlay, actualLogStamp, logCacheable, err := s.replayLedgerOverlay(id, base.Gen)
			if err != nil {
				return ledgerView{}, false, err
			}
			afterBaseStamp, afterBaseOK, err := statArchiveFile(basePath)
			if err != nil {
				return ledgerView{}, false, fmt.Errorf("retention ledger of %s: %w", id, err)
			}
			if afterBaseOK && afterBaseStamp == baseStamp {
				if logCacheable {
					s.ledgerCache.put(id, baseStamp, actualLogStamp, base, overlay)
				}
				return ledgerView{gen: base.Gen, rule: base.Rule, base: base.Lines, overlay: overlay}, true, nil
			}
		}
	}

	var base retentionLedger
	actualBaseStamp, ok, baseCacheable, err := readJSONWithStamp(basePath, &base)
	if err != nil {
		return ledgerView{}, false, fmt.Errorf("retention ledger of %s: %w", id, err)
	}
	if !ok {
		s.ledgerCache.drop(id)
		return ledgerView{}, false, nil
	}
	s.ledgerCache.baseReads.Add(1)
	if base.Version != 1 {
		return ledgerView{}, false, fmt.Errorf("retention ledger of %s: version %d", id, base.Version)
	}
	overlay, actualLogStamp, logCacheable, err := s.replayLedgerOverlay(id, base.Gen)
	if err != nil {
		return ledgerView{}, false, err
	}
	if baseCacheable && logCacheable {
		s.ledgerCache.put(id, actualBaseStamp, actualLogStamp, &base, overlay)
	}
	return ledgerView{gen: base.Gen, rule: base.Rule, base: base.Lines, overlay: overlay}, true, nil
}
