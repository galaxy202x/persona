package sources

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
)

// ItemsReader is the pass an items read is for; what is read is counted under it.
type ItemsReader string

const (
	ReadFast    ItemsReader = "fast"
	ReadDaily   ItemsReader = "daily"
	ReadSignals ItemsReader = "signals"
)

type readerMask uint8

const (
	maskFast readerMask = 1 << iota
	maskDaily
	maskSignals
	maskAll = maskFast | maskDaily | maskSignals
)

func readerBit(by ItemsReader) readerMask {
	switch by {
	case ReadFast:
		return maskFast
	case ReadDaily:
		return maskDaily
	case ReadSignals:
		return maskSignals
	default:
		return 0
	}
}

func cursorMask(by ItemsReader) readerMask {
	switch by {
	case ReadSignals:
		return maskSignals
	case ReadDaily, ReadFast:
		return maskDaily | maskFast
	default:
		return 0
	}
}

func clearReadBit(m readerMask, by ItemsReader) readerMask {
	// ReadFast keeps maskFast set until RunFast durably commits its FastSeen reset via CommitRewrite,
	// so a fast pass cancelled before persistence still receives Rewritten on retry.
	if by == ReadFast {
		return m
	}
	return m &^ readerBit(by)
}

func viewRewriteGen(notifyRewritten bool, gen uint64) uint64 {
	if notifyRewritten {
		return gen
	}
	return 0
}

// LeadSeqs is how far before a cursor a session is read again, for the words around the first new ones.
const LeadSeqs = 60

// maxItemsCacheBytes bounds what ItemsCache keeps: past it the sessions read longest ago go.
const maxItemsCacheBytes = 32 << 20

// cachedItemsBytes is what a kept session counts for before its items.
const cachedItemsBytes = 256

// ItemsStats counts reads of session items from the hub.
type ItemsStats struct {
	Reads        int
	RawBytes     int // response bytes; 0 from a hub client that does not say
	MaxPageBytes int
}

// Add adds o to t.
func (t *ItemsStats) Add(o ItemsStats) {
	t.Reads += o.Reads
	t.RawBytes += o.RawBytes
	t.MaxPageBytes = max(t.MaxPageBytes, o.MaxPageBytes)
}

// Log writes the counts of a pass, without any content; nothing read writes nothing.
func (t ItemsStats) Log(logf func(format string, args ...any), by ItemsReader, day string) {
	if t.Reads > 0 {
		logf("session items %s %s: reads=%d raw_bytes=%d", by, day, t.Reads, t.RawBytes)
	}
}

// ItemsRead asks for a session's folded items after a seq.
type ItemsRead struct {
	By        ItemsReader
	Machine   string
	Session   string
	Origin    hubapi.ItemsOrigin
	Updated   time.Time // the session's last activity, as listed
	After     int
	CursorSeq int    // committed cursor seq; falls back to After when <= 0
	Cursor    string // the committed cursor the read goes on from
}

func (q ItemsRead) cursorSeq() int {
	if q.CursorSeq > 0 {
		return q.CursorSeq
	}
	return q.After
}

// ItemsView is a session's folded items. Items is the caller's to change (not the folds in it); Fresh is not.
type ItemsView struct {
	Base       int // the seq Items starts after; 0: the session's start
	After      int // the seq asked for (0 when rewritten and reread from the start)
	Items      []hubapi.Item
	Fresh      []hubapi.Item // what this read got from the hub
	Truncated  bool
	Rewritten  bool   // true when the transcript's history changed or vanished and was reread from the start
	RewriteGen uint64 // generation of the rewrite reported by Rewritten (0 when not rewritten); pass to CommitRewrite
	Stats      ItemsStats
}

// ItemsCache keeps the sessions' folded items between passes, so that a pass reads from the hub only what came after
// the last read. It has its own lock, never held during a read: the fast path and the daily pass share it without
// waiting for each other. What it keeps is never changed in place. A nil cache reads everything from the hub.
type ItemsCache struct {
	mu         sync.Mutex
	sessions   map[string]*cachedItems
	size       int
	tick       uint64
	rewriteGen uint64
	epoch      string
}

func newCacheEpoch() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// NewItemsCache is an empty cache.
func NewItemsCache() *ItemsCache {
	return &ItemsCache{
		sessions: map[string]*cachedItems{},
		epoch:    newCacheEpoch(),
	}
}

func (c *ItemsCache) cacheEpoch() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.epoch == "" {
		c.epoch = newCacheEpoch()
	}
	return c.epoch
}

type cachedItems struct {
	base, top      int // the items after base, through top
	items          []hubapi.Item
	seams          []int // where one read ended and the next began: a stretch of work across one is two folds in items
	truncated      bool
	history        string // "": the runtime gives no version, nothing can be added to it
	by             ItemsReader
	updated        time.Time
	cursor         string
	rewritten      bool                  // true when created by a transcript rewrite (base == 0)
	rewriteGen     uint64                // monotonic rewrite generation assigned by ItemsCache (> 0 when rewritten)
	staleCursors   map[string]readerMask // pre-rewrite cursors -> readers for which they remain stale; guarded by ItemsCache.mu once stored
	resetFor       readerMask            // readers not yet committed (ReadFast) or notified (ReadDaily/ReadSignals) for this rewrite; guarded by ItemsCache.mu
	committed      readerMask            // readers whose post-rewrite cursor committed for rewriteGen; monotonically OR'd under ItemsCache.mu
	committedDaily string                // post-rewrite daily cursor string once ReadDaily commits; guarded by ItemsCache.mu
	size           int
	used           uint64 // guarded by ItemsCache.mu
}

// Read gives a session's items after q.After: from the cache with what the hub has after it when the transcript is
// still the same version, otherwise from the hub. When a cached session's history changes or vanishes, it drops the
// stale cache entry and rereads the full transcript from seq 0 without Split so a shortened rewrite never hides items.
func (c *ItemsCache) Read(ctx context.Context, hub hubapi.Hub, q ItemsRead) (ItemsView, error) {
	key := q.Machine + "/" + q.Session
	retry, err := hubapi.ItemsRetry(hub, q.Machine, q.Session, q.Origin)
	if retry {
		c.forget(key)
	}
	if err != nil {
		return ItemsView{}, err
	}
	var stats ItemsStats
	old, stale, resetForSnap, staleCursorsSnap, oldGen, oldCommitted, oldCommittedDaily := c.get(key, q)
	qEff := q
	if stale {
		qEff.After = 0
	}
	rewritten := false
	notifyRewritten := resetForSnap&readerBit(q.By) != 0 ||
		(q.By != ReadFast && stale)
	if old != nil && old.covers(qEff) {
		if old.stands(qEff) {
			if q.By != ReadFast && (resetForSnap&readerBit(q.By) != 0 || (stale && q.Cursor != "" && staleCursorsSnap[q.Cursor]&readerBit(q.By) == 0)) {
				c.clearReset(key, old, q.By, q.Cursor)
			}
			return old.view(qEff, nil, notifyRewritten, viewRewriteGen(notifyRewritten, oldGen), stats), nil
		}
		if old.history != "" {
			p, err := readItems(ctx, hub, q, hubapi.ItemsQuery{Fold: true, After: old.top}, &stats)
			if err != nil {
				c.failed(key, err)
				return ItemsView{Stats: stats}, err
			}
			if p.History == old.history {
				next := old.grown(qEff, p)
				next.rewriteGen = oldGen
				next.committed = oldCommitted
				next.committedDaily = oldCommittedDaily
				next.staleCursors = staleCursorsSnap
				if q.By != ReadFast && notifyRewritten {
					next.staleCursors = addStaleCursor(next.staleCursors, q.Cursor, cursorMask(q.By))
				}
				next.resetFor = clearReadBit(resetForSnap, q.By)
				gen := c.put(key, next, false)
				return next.view(qEff, p.Items, notifyRewritten, viewRewriteGen(notifyRewritten, gen), stats), nil
			}
			rewritten = true
			notifyRewritten = true
			qEff.After = 0
			c.dropIf(key, old)
		}
	}
	hq := hubapi.ItemsQuery{Fold: true}
	if !rewritten && !stale {
		hq.After = q.After
		if _, paged := hub.(hubapi.ItemsPagedHub); paged && q.By != ReadSignals {
			// Read far enough back for the signals of the same day to share it.
			hq.After, hq.Split = max(0, q.After-LeadSeqs), q.After
		}
	}
	p, err := readItems(ctx, hub, q, hq, &stats)
	if err != nil {
		c.failed(key, err)
		return ItemsView{Stats: stats}, err
	}
	historyChanged := old != nil && old.history != "" && p.History != old.history
	// On an unrewritten session, priorSeq comes from a previously returned item's endSeq (either the caller's
	// committed cursorSeq or a previously cached item top). When the request starts strictly before priorSeq
	// (hq.After < priorSeq) without truncation, both the hub/node after_seq page and workFolder preserve every
	// valid item/fold endSeq (tool_use/tool_result/thinking fold up to Fold.To), so pageMaxEndSeq(p.Items) < priorSeq
	// (including an empty page) proves a shortened rewrite even with a cold cache (old == nil), ReadSignals
	// context lead, zero-After rereads, or a runtime that omits History.
	priorSeq := q.cursorSeq()
	if old != nil && old.top > old.base && old.top > priorSeq {
		priorSeq = old.top
	}
	shortened := !stale && priorSeq > 0 && hq.After < priorSeq && !p.Truncated && pageMaxEndSeq(p.Items) < priorSeq
	if !rewritten && (historyChanged || shortened) {
		rewritten = true
		notifyRewritten = true
		qEff.After = 0
		c.dropIf(key, old)
		if hq.After > 0 || hq.Split > 0 {
			hq = hubapi.ItemsQuery{Fold: true}
			p, err = readItems(ctx, hub, q, hq, &stats)
			if err != nil {
				c.failed(key, err)
				return ItemsView{Stats: stats}, err
			}
		}
	}
	if c == nil {
		return ItemsView{Base: hq.After, After: qEff.After, Items: p.Items, Fresh: p.Items,
			Truncated: p.Truncated, Rewritten: notifyRewritten, Stats: stats}, nil
	}
	var staleCursors map[string]readerMask
	var resetFor readerMask
	var rewriteGen uint64
	var committed readerMask
	var committedDaily string
	keepRewrite := false
	if rewritten {
		oldCursor := ""
		var oldMask readerMask
		if old != nil {
			oldCursor = old.cursor
			oldMask = cursorMask(old.by)
		}
		staleCursors = mergeStaleCursors(staleCursorsSnap, oldCursor, oldMask, q.Cursor, cursorMask(q.By))
		resetFor = clearReadBit(maskAll, q.By)
		keepRewrite = true
	} else if old != nil && old.rewritten {
		remainingReset := clearReadBit(resetForSnap, q.By)
		if q.By != ReadFast && notifyRewritten {
			staleCursorsSnap = addStaleCursor(staleCursorsSnap, q.Cursor, cursorMask(q.By))
		}
		if stale || old.history == p.History {
			staleCursors = staleCursorsSnap
			resetFor = remainingReset
			rewriteGen = oldGen
			committed = oldCommitted
			committedDaily = oldCommittedDaily
			keepRewrite = true
		}
	}
	start := &cachedItems{
		base:      hq.After,
		top:       hq.After,
		history:   p.History,
		rewritten: keepRewrite,
		size:      cachedItemsBytes,
	}
	if hq.Split > 0 {
		start.seams = []int{hq.Split}
	}
	e := start.grown(qEff, p)
	e.rewriteGen = rewriteGen
	e.staleCursors = staleCursors
	e.resetFor = resetFor
	e.committed = committed
	e.committedDaily = committedDaily
	gen := c.put(key, e, rewritten)
	return e.view(qEff, p.Items, notifyRewritten, viewRewriteGen(notifyRewritten, gen), stats), nil
}

func readItems(ctx context.Context, hub hubapi.Hub, q ItemsRead, hq hubapi.ItemsQuery, stats *ItemsStats) (hubapi.ItemsPage, error) {
	ctx = hubapi.WithItemsOrigin(ctx, q.Origin)
	var p hubapi.ItemsPage
	var err error
	if ph, ok := hub.(hubapi.ItemsPagedHub); ok {
		p, err = ph.ItemsPaged(ctx, q.Machine, q.Session, hq)
	} else {
		p.Items, err = hub.Items(ctx, q.Machine, q.Session, hq)
	}
	stats.Add(ItemsStats{Reads: 1, RawBytes: p.RawBytes, MaxPageBytes: p.MaxPageBytes})
	return p, err
}

// covers says whether e has every item q asks for, and work up to q.After apart from the work after it. The signals
// take a stretch of work across q.After whole. A read cut short may lack what is after a later seq, and reading on from
// e.top would not split the work at a q.After beyond it: neither covers q.
func (e *cachedItems) covers(q ItemsRead) bool {
	if (e.truncated && q.After > e.base) || (q.By != ReadSignals && q.After > e.top) {
		return false
	}
	return e.base <= q.After && (q.By == ReadSignals || q.After == 0 || !slices.ContainsFunc(e.items, func(it hubapi.Item) bool {
		return it.Seq <= q.After && q.After < endSeq(it)
	}))
}

// stands says whether e answers q without asking the hub: only what a daily pass read, of a session with no activity
// since. The signals read right after the pass; a later pass of days read before goes by the same cursor when the
// runtime gives no version to go on from.
func (e *cachedItems) stands(q ItemsRead) bool {
	if e.by != ReadDaily || q.Updated.IsZero() || !q.Updated.Equal(e.updated) {
		return false
	}
	return q.By == ReadSignals || (q.By == ReadDaily && e.history == "" && q.After == 0 && q.Cursor == e.cursor)
}

// grown is e with the items read after its top.
func (e *cachedItems) grown(q ItemsRead, p hubapi.ItemsPage) *cachedItems {
	next := &cachedItems{base: e.base, top: e.top, items: slices.Concat(e.items, p.Items), seams: e.seams,
		truncated: p.Truncated, history: e.history, by: q.By, updated: q.Updated, cursor: q.Cursor,
		rewritten: e.rewritten, size: e.size}
	if len(e.items) > 0 && len(p.Items) > 0 {
		next.seams = append(slices.Clone(e.seams), e.top)
	}
	for _, it := range p.Items {
		next.top = max(next.top, endSeq(it))
		next.size += 256 + len(it.Text)
	}
	return next
}

// view is what e has for q, the work across a seam joined as one read would have it, except at q.After: what was done
// after the cursor is not part of the work before it. A day is read with the session's start when e has it.
func (e *cachedItems) view(q ItemsRead, fresh []hubapi.Item, rewritten bool, rewriteGen uint64, stats ItemsStats) ItemsView {
	v := ItemsView{Base: e.base, After: q.After, Items: make([]hubapi.Item, 0, len(e.items)), Fresh: fresh,
		Truncated: e.truncated, Rewritten: rewritten, RewriteGen: rewriteGen, Stats: stats}
	if e.base > 0 || q.By == ReadSignals {
		v.Base = q.After
	}
	for _, it := range e.items {
		if e.base < v.Base && endSeq(it) <= v.Base {
			continue
		}
		if n := len(v.Items); n > 0 && e.joined(v.Items[n-1], it, q.After) {
			v.Items[n-1] = hubapi.JoinFolds(v.Items[n-1], it)
			continue
		}
		v.Items = append(v.Items, it)
	}
	return v
}

func (e *cachedItems) joined(a, b hubapi.Item, after int) bool {
	between := func(seq int) bool { return endSeq(a) <= seq && seq < b.Seq }
	return a.Fold != nil && b.Fold != nil && !between(after) && slices.ContainsFunc(e.seams, between)
}

// endSeq is the last seq an item stands for.
func endSeq(it hubapi.Item) int {
	if it.Fold != nil {
		return max(it.Seq, it.Fold.To)
	}
	return it.Seq
}

func pageMaxEndSeq(items []hubapi.Item) int {
	top := 0
	for _, it := range items {
		top = max(top, endSeq(it))
	}
	return top
}

// isStaleLocked reports whether q carries a cursor/after_seq from before e's transcript rewrite.
// The caller must hold ItemsCache.mu.
func (e *cachedItems) isStaleLocked(q ItemsRead) bool {
	if !e.rewritten {
		return false
	}
	bit := readerBit(q.By)
	if q.Cursor != "" && e.staleCursors[q.Cursor]&bit != 0 {
		return true
	}
	if e.resetFor&bit != 0 {
		return true
	}
	cursorSeq := q.cursorSeq()
	return cursorSeq > 0 && e.base == 0 && !e.truncated && cursorSeq > e.top
}

func addStaleCursor(m map[string]readerMask, cursor string, mask readerMask) map[string]readerMask {
	if cursor == "" || mask == 0 {
		return m
	}
	if m == nil {
		m = map[string]readerMask{}
	}
	m[cursor] |= mask
	return m
}

func mergeCursorMaps(dst, src map[string]readerMask) map[string]readerMask {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]readerMask, len(src))
	}
	for k, v := range src {
		dst[k] |= v
	}
	return dst
}

func mergeStaleCursors(base map[string]readerMask, oldCursor string, oldMask readerMask, cursor string, mask readerMask) map[string]readerMask {
	out := maps.Clone(base)
	out = addStaleCursor(out, oldCursor, oldMask)
	out = addStaleCursor(out, cursor, mask)
	return out
}

// pruneCommittedStaleLocked removes stale-cursor bits for readers that have already committed a
// replacement cursor for e.rewriteGen. The caller must hold ItemsCache.mu.
func (e *cachedItems) pruneCommittedStaleLocked() {
	if len(e.staleCursors) == 0 {
		return
	}
	clearAll := e.committed
	clearDailyFast := e.committed&maskDaily != 0 && e.committedDaily != ""
	if clearAll == 0 && !clearDailyFast {
		return
	}
	for cursor, m := range e.staleCursors {
		rm := clearAll
		if clearDailyFast && cursor == e.committedDaily {
			rm |= maskFast
		}
		m &^= rm
		if m == 0 {
			delete(e.staleCursors, cursor)
		} else {
			e.staleCursors[cursor] = m
		}
	}
	if len(e.staleCursors) == 0 {
		e.staleCursors = nil
	}
}

func (e *cachedItems) mergeRewriteMetaLocked(other *cachedItems) {
	e.committed |= other.committed
	if e.committedDaily == "" {
		e.committedDaily = other.committedDaily
	}
	e.resetFor = (e.resetFor & other.resetFor) &^ e.committed
	e.staleCursors = mergeCursorMaps(e.staleCursors, other.staleCursors)
	e.pruneCommittedStaleLocked()
}

// CommitRewrite records that reader by has durably committed its post-rewrite cursor or fast-seen
// position for the rewrite identified by gen. For ReadFast this clears the pending fast rewrite
// notification so retries after cancellation still receive Rewritten while later passes after commit
// do not; for ReadDaily and ReadSignals it clears stale-cursor markers for by (and for ReadDaily's
// committedCursor on ReadFast) so a same-day rewrite ending at the old seq does not loop on Rewritten.
func (c *ItemsCache) CommitRewrite(by ItemsReader, machine, session string, gen uint64, committedCursor string) {
	if c == nil || gen == 0 {
		return
	}
	bit := readerBit(by)
	if bit == 0 {
		return
	}
	key := machine + "/" + session
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := c.sessions[key]
	if cur == nil || !cur.rewritten || cur.rewriteGen != gen {
		return
	}
	cur.committed |= bit
	cur.resetFor &^= bit
	if by == ReadDaily && committedCursor != "" {
		cur.committedDaily = committedCursor
	}
	cur.pruneCommittedStaleLocked()
}

func (c *ItemsCache) get(key string, q ItemsRead) (*cachedItems, bool, readerMask, map[string]readerMask, uint64, readerMask, string) {
	if c == nil {
		return nil, false, 0, nil, 0, 0, ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.sessions[key]
	if e != nil {
		c.tick++
		e.used = c.tick
		return e, e.isStaleLocked(q), e.resetFor, maps.Clone(e.staleCursors), e.rewriteGen, e.committed, e.committedDaily
	}
	return nil, false, 0, nil, 0, 0, ""
}

func (c *ItemsCache) clearReset(key string, old *cachedItems, by ItemsReader, staleCursor string) {
	if c == nil || old == nil || by == ReadFast {
		return
	}
	bit := readerBit(by)
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur := c.sessions[key]; cur == old {
		cur.resetFor &^= bit
		if staleCursor != "" && cur.committed&bit == 0 {
			cur.staleCursors = addStaleCursor(cur.staleCursors, staleCursor, cursorMask(by))
			cur.pruneCommittedStaleLocked()
		}
	}
}

func (c *ItemsCache) dropIf(key string, old *cachedItems) {
	if c == nil || old == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessions[key] == old {
		c.drop(key)
	}
}

// put keeps e, unless a read that ended meanwhile left more of the same transcript, or as much for the signals to share.
func (c *ItemsCache) put(key string, e *cachedItems, freshRewrite bool) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := c.sessions[key]
	if freshRewrite && e.rewritten {
		if cur != nil && cur.rewritten && cur.history != "" && cur.history == e.history {
			e.rewriteGen = cur.rewriteGen
		} else {
			c.rewriteGen++
			e.rewriteGen = c.rewriteGen
		}
	}
	if cur != nil && cur.outdoes(e) {
		c.tick++
		cur.used = c.tick
		if cur.rewritten && e.rewritten && cur.rewriteGen == e.rewriteGen {
			cur.mergeRewriteMetaLocked(e)
		}
		return cur.rewriteGen
	}
	if cur != nil && cur.rewritten && e.rewritten && cur.rewriteGen == e.rewriteGen {
		e.mergeRewriteMetaLocked(cur)
	} else if e.rewritten {
		e.pruneCommittedStaleLocked()
	}
	c.drop(key)
	if e.size > maxItemsCacheBytes {
		return e.rewriteGen
	}
	c.tick++
	e.used = c.tick
	c.sessions[key] = e
	c.size += e.size
	for c.size > maxItemsCacheBytes {
		oldest := key
		for k, x := range c.sessions {
			if x.used < c.sessions[oldest].used {
				oldest = k
			}
		}
		c.drop(oldest)
	}
	return e.rewriteGen
}

// outdoes says whether keeping o in place of e would lose something: e has all of o's transcript and goes further, or
// as far and is the daily pass's.
func (e *cachedItems) outdoes(o *cachedItems) bool {
	if e.history == "" || e.history != o.history || e.base > o.base || (e.truncated && !o.truncated) || (!e.rewritten && o.rewritten) {
		return false
	}
	return e.top > o.top || (e.top == o.top && e.by == ReadDaily && o.by != ReadDaily)
}

// failed lets go of a session the hub no longer lets the extension read.
func (c *ItemsCache) failed(key string, err error) {
	if _, permanent := hubapi.ItemsFailure(err); permanent {
		c.forget(key)
	}
}

func (c *ItemsCache) forget(key string) {
	if c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.drop(key)
	}
}

// drop forgets a session (the caller holds mu).
func (c *ItemsCache) drop(key string) {
	if e := c.sessions[key]; e != nil {
		c.size -= e.size
		delete(c.sessions, key)
	}
}
