package knowledge

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// Extension KB read RPCs (kb.list, kb.get, kb.recent, kb.day, kb.search, kb.bodyless_items via extmgr.kbAsk) share
// one bounded short-TTL, mutation-version-invalidated LRU cache, singleflight coalescing, and cooperative #39089
// backpressure gate. In-process Store writes bump MutationVersion for immediate invalidation; any external filesystem
// edits expire within kbExtReadCacheTTL (5s). Foreground user calls (empty EntriesReader) bypass this cache and
// continue to mark interactive priority; extension reads never falsely trip foreground activity and yield when
// foreground search or host pressure is active.

const (
	kbExtReadCacheTTL        = 5 * time.Second
	kbExtReadCacheMaxEntries = 256
	kbExtReadCacheMaxBytes   = int64(8 << 20)
	kbExtReadEntryFixedBytes = int64(384) // entry, map slot, list node, boxed key and value

	kbExtReadSlotsNormal = 2
	kbExtReadSlotsBusy   = 1
	kbExtReadYieldPoll   = 25 * time.Millisecond
	kbExtReadYieldMax    = 1500 * time.Millisecond
)

type kbExtReadKey struct {
	epoch     uint64
	dir       string
	method    string
	reader    string
	params    string
	grantMask uint8
}

type kbExtReadFlightKey struct {
	key     kbExtReadKey
	version uint64
}

type kbExtReadEntry struct {
	version   uint64
	expiresAt time.Time
	size      int64
	value     any
	elem      *list.Element
}

type kbExtReadFlight struct {
	done  chan struct{}
	value any
	err   error
}

type kbExtReadCache struct {
	mu       sync.Mutex
	epoch    atomic.Uint64 // separates flights across close and reopen
	entries  map[kbExtReadKey]*kbExtReadEntry
	order    *list.List // kbExtReadKey, most recently used first
	bytes    int64
	inFlight map[kbExtReadFlightKey]*kbExtReadFlight
	expiry   *time.Timer

	// Concurrency gate for in-flight extension read cache misses.
	gateMu      sync.Mutex
	gateActive  int
	gateWaiters []chan struct{}

	// Configurable overrides for tests (0 uses defaults).
	ttl          time.Duration
	maxEntries   int
	maxBytes     int64
	yieldPoll    time.Duration
	yieldMax     time.Duration
	nowFn        func() time.Time
	onYield      func()
	onJoinFlight func()

	// Counters for unit tests and observability.
	hits      atomic.Int64
	misses    atomic.Int64
	coalesced atomic.Int64
	yields    atomic.Int64
}

func (r *kbExtReadCache) now() time.Time {
	if r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

func (r *kbExtReadCache) cacheTTL() time.Duration {
	if r.ttl > 0 {
		return r.ttl
	}
	return kbExtReadCacheTTL
}

func (r *kbExtReadCache) limits() (int, int64) {
	maxEntries := r.maxEntries
	if maxEntries <= 0 {
		maxEntries = kbExtReadCacheMaxEntries
	}
	maxBytes := r.maxBytes
	if maxBytes <= 0 {
		maxBytes = kbExtReadCacheMaxBytes
	}
	return maxEntries, maxBytes
}

func (r *kbExtReadCache) yieldConfig() (time.Duration, time.Duration) {
	poll := r.yieldPoll
	if poll <= 0 {
		poll = kbExtReadYieldPoll
	}
	maxWait := r.yieldMax
	if maxWait <= 0 {
		maxWait = kbExtReadYieldMax
	}
	return poll, maxWait
}

func (r *kbExtReadCache) removeLocked(k kbExtReadKey) {
	old, ok := r.entries[k]
	if !ok {
		return
	}
	if old.elem != nil && r.order != nil {
		r.order.Remove(old.elem)
		old.elem = nil
	}
	r.bytes -= old.size
	delete(r.entries, k)
}

func (r *kbExtReadCache) get(k kbExtReadKey, version uint64, now time.Time) (any, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[k]
	if !ok {
		return nil, false
	}
	if e.version != version || !now.Before(e.expiresAt) {
		r.removeLocked(k)
		return nil, false
	}
	if e.elem != nil && r.order != nil {
		r.order.MoveToFront(e.elem)
	}
	return e.value, true
}

func (r *kbExtReadCache) put(k kbExtReadKey, version uint64, expiresAt time.Time, size int64, value any) {
	maxEntries, maxBytes := r.limits()
	if size <= 0 {
		size = kbExtReadEntryFixedBytes
	}
	size += int64(len(k.dir) + len(k.method) + len(k.reader) + len(k.params))
	if size > maxBytes {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if k.epoch != r.epoch.Load() {
		return // an in-flight read finished after the component closed
	}
	if r.entries == nil {
		r.entries = make(map[kbExtReadKey]*kbExtReadEntry)
		r.order = list.New()
	}
	r.removeLocked(k)
	for r.order.Len() > 0 && (len(r.entries) >= maxEntries || r.bytes+size > maxBytes) {
		oldest := r.order.Back()
		key := oldest.Value.(kbExtReadKey)
		if _, ok := r.entries[key]; ok {
			r.removeLocked(key)
		} else {
			r.order.Remove(oldest)
		}
	}
	elem := r.order.PushFront(k)
	r.entries[k] = &kbExtReadEntry{
		version:   version,
		expiresAt: expiresAt,
		size:      size,
		value:     value,
		elem:      elem,
	}
	r.bytes += size
	if r.expiry == nil {
		epoch := k.epoch
		r.expiry = kb.NewCacheExpiryTimer(r, r.cacheTTL(), func(cache *kbExtReadCache) {
			cache.expire(epoch)
		})
	}
}

// Let existing callers finish, but do not let a reopened component join
// their flights or accept results from the previous store.
func (r *kbExtReadCache) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.epoch.Add(1)
	if r.expiry != nil {
		r.expiry.Stop()
	}
	r.entries, r.order, r.expiry, r.inFlight = nil, nil, nil, nil
	r.bytes = 0
}

// Hits change LRU order without extending TTL. Sweep the bounded map even
// when reads stop, then sleep until the next deadline or stop when empty.
func (r *kbExtReadCache) expire(epoch uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if epoch != r.epoch.Load() {
		return // Stop can race with a callback already waiting for the lock
	}
	now := r.now()
	var next time.Time
	for key, e := range r.entries {
		if !now.Before(e.expiresAt) {
			r.removeLocked(key)
		} else if next.IsZero() || e.expiresAt.Before(next) {
			next = e.expiresAt
		}
	}
	if next.IsZero() {
		r.entries, r.order, r.expiry = nil, nil, nil
		return
	}
	r.expiry.Reset(next.Sub(now))
}

func (r *kbExtReadCache) acquireSlot(ctx context.Context, limitFn func() int) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.gateMu.Lock()
		limit := limitFn()
		if limit < 1 {
			limit = 1
		}
		if r.gateActive < limit {
			r.gateActive++
			r.gateMu.Unlock()
			return func() {
				r.gateMu.Lock()
				r.gateActive--
				waiters := r.gateWaiters
				r.gateWaiters = nil
				r.gateMu.Unlock()
				for _, ch := range waiters {
					close(ch)
				}
			}, nil
		}
		ch := make(chan struct{})
		r.gateWaiters = append(r.gateWaiters, ch)
		r.gateMu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			r.gateMu.Lock()
			for i, w := range r.gateWaiters {
				if w == ch {
					r.gateWaiters = append(r.gateWaiters[:i], r.gateWaiters[i+1:]...)
					break
				}
			}
			r.gateMu.Unlock()
			return nil, ctx.Err()
		}
	}
}

// acquireExtReadGate cooperatively yields extension reads to active foreground searches, active foreground HTTP/RPC
// reads, or host resource pressure, then bounds concurrent extension read misses.
func (c *Component) acquireExtReadGate(ctx context.Context, e *kb.Engine) (func(), error) {
	r := &c.extReads
	poll, maxWait := r.yieldConfig()
	started := r.now()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := c.kbPolicy(e)
		busy := (e != nil && e.SearchActive()) || c.kb.foregroundActive.Load() > 0 || p.pressured
		if !busy || r.now().Sub(started) >= maxWait {
			break
		}
		r.yields.Add(1)
		if r.onYield != nil {
			r.onYield()
		}
		t := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
	return r.acquireSlot(ctx, func() int {
		if c.kbPolicy(e).restricted {
			return kbExtReadSlotsBusy
		}
		return kbExtReadSlotsNormal
	})
}

// docGrantCacheKey computes a 1-byte visibility mask across Persona's sensitive categories so grant changes immediately
// miss the cache. Pointer-backed grants (such as counting test doubles) bypass caching to avoid mutating probe counts
// or aliasing in-place state.
func docGrantCacheKey(grant DocGrant) (uint8, bool) {
	if grant == nil {
		return 0, true
	}
	if reflect.TypeOf(grant).Kind() == reflect.Pointer {
		return 0, false
	}
	var mask uint8
	if !grant.Hides(true, "") {
		mask |= 1 << 0
	}
	for i, cat := range kbwire.SensitiveCategoryNames {
		if i < 7 && !grant.Hides(true, cat) {
			mask |= 1 << uint(i+1)
		}
	}
	return mask, true
}

// doExtRead runs an extension read RPC through the short-TTL mutation-version cache, singleflight coalescing, and
// #39089 backpressure gate. Foreground calls (empty EntriesReader) run directly without touching this cache.
// The reader's DocGrant is sampled once per call and passed into run so cache keys and returned visibility always match.
func doExtRead[T any](
	c *Component,
	ctx context.Context,
	e *kb.Engine,
	method string,
	paramsKey string,
	clone func(*T) *T,
	cost func(*T) int64,
	run func(context.Context, DocGrant) (*T, error),
) (*T, error) {
	reader := strings.TrimSpace(assistantwire.EntriesReader(ctx))
	if reader == "" {
		return run(ctx, nil)
	}
	grant := c.kbRPCReaderGrant(ctx)
	grantMask, cacheable := docGrantCacheKey(grant)
	if !cacheable {
		release, err := c.acquireExtReadGate(ctx, e)
		if err != nil {
			return nil, kbRPCError(err)
		}
		defer release()
		return run(ctx, grant)
	}
	r := &c.extReads
	key := kbExtReadKey{
		epoch:     r.epoch.Load(),
		dir:       e.Store.Dir,
		method:    method,
		reader:    reader,
		params:    paramsKey,
		grantMask: grantMask,
	}
	for {
		curVer := e.Store.MutationVersion()
		now := r.now()
		if cached, ok := r.get(key, curVer, now); ok {
			r.hits.Add(1)
			return clone(cached.(*T)), nil
		}
		fk := kbExtReadFlightKey{key: key, version: curVer}
		r.mu.Lock()
		if r.inFlight == nil {
			r.inFlight = make(map[kbExtReadFlightKey]*kbExtReadFlight)
		}
		if existing, ok := r.inFlight[fk]; ok {
			onJoin := r.onJoinFlight
			r.mu.Unlock()
			if onJoin != nil {
				onJoin()
			}
			select {
			case <-existing.done:
			case <-ctx.Done():
				return nil, kbRPCError(ctx.Err())
			}
			if existing.err != nil {
				// If the leader failed only because its own context was canceled while ours is still live, retry.
				if ctx.Err() == nil && (errors.Is(existing.err, context.Canceled) || errors.Is(existing.err, context.DeadlineExceeded)) {
					continue
				}
				return nil, existing.err
			}
			r.coalesced.Add(1)
			return clone(existing.value.(*T)), nil
		}
		flight := &kbExtReadFlight{done: make(chan struct{})}
		r.inFlight[fk] = flight
		r.mu.Unlock()

		r.misses.Add(1)
		res, err := func() (*T, error) {
			completed := false
			defer func() {
				if !completed {
					flight.err = errors.New("kb extension read failed unexpectedly")
				}
				r.mu.Lock()
				delete(r.inFlight, fk)
				r.mu.Unlock()
				close(flight.done)
			}()
			release, gateErr := c.acquireExtReadGate(ctx, e)
			if gateErr != nil {
				completed = true
				flight.err = kbRPCError(gateErr)
				return nil, flight.err
			}
			defer release()
			out, runErr := run(ctx, grant)
			var shared *T
			if runErr == nil && out != nil {
				shared = clone(out)
				curMask, curCacheable := docGrantCacheKey(c.kbRPCReaderGrant(ctx))
				if curCacheable && curMask == grantMask && e.Store.MutationVersion() == curVer {
					r.put(key, curVer, r.now().Add(r.cacheTTL()), cost(shared), shared)
				}
			}
			flight.value = shared
			flight.err = runErr
			completed = true
			return out, runErr
		}()

		if err != nil {
			return nil, err
		}
		return res, nil
	}
}

// --- Canonical parameter keys ---

func kbListParamsKey(p assistantwire.KBListParams) string {
	var b strings.Builder
	fmt.Fprintf(&b, "k=%s|t=%s|u=%t|bs=%s|s=%s|o=%s|ex=%s|bl=%t|off=%d|lim=%d",
		p.Kind, p.Tag, p.IncludeUntitled, strings.Join(p.BodyState, ","), p.Since, p.ObservedSince,
		p.ExcludeSource, p.BodylessOnly, p.Offset, p.Limit)
	return b.String()
}

func kbRecentParamsKey(p assistantwire.KBRecentParams) string {
	kinds := slices.Clone(p.Kinds)
	slices.Sort(kinds)
	return fmt.Sprintf("s=%s|u=%s|k=%s|off=%d|lim=%d|m=%t|o=%t",
		p.Since, p.Until, strings.Join(kinds, ","), p.Offset, p.Limit, p.ByModified, p.ByObserved)
}

func kbGetParamsKey(p assistantwire.KBGetParams) string {
	rc := -1
	if p.RecentChars != nil {
		rc = *p.RecentChars
	}
	if p.IDs != nil {
		ids := make([]string, len(p.IDs))
		for i, id := range p.IDs {
			ids[i] = string(id)
		}
		return fmt.Sprintf("k=%s|ids=%s|body=%t", p.Kind, strings.Join(ids, ","), p.IncludeBody)
	}
	return fmt.Sprintf("k=%s|id=%s|rc=%d", p.Kind, p.ID, rc)
}

func kbDayParamsKey(p assistantwire.KBDayParams) string {
	return fmt.Sprintf("id=%s|d=%s", p.ID, p.Day)
}

func kbSearchParamsKey(p assistantwire.KBSearchParams) string {
	msgs := p.Messages == nil || *p.Messages
	return fmt.Sprintf("q=%s|m=%t|lim=%d", p.Query, msgs, p.Limit)
}

func kbBodylessItemsParamsKey(kinds []string, excludeSource, observedSince string, limit int) string {
	sorted := slices.Clone(kinds)
	slices.Sort(sorted)
	return fmt.Sprintf("k=%s|ex=%s|o=%s|lim=%d", strings.Join(sorted, ","), excludeSource, observedSince, limit)
}

// --- Cloners and byte-size estimators ---

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneEntries(items []kbwire.Entry) []kbwire.Entry {
	if items == nil {
		return nil
	}
	out := make([]kbwire.Entry, len(items))
	for i, en := range items {
		out[i] = kb.CloneEntry(en)
	}
	return out
}

func entriesCostBytes(items []kbwire.Entry) int64 {
	n := int64(len(items)) * 256
	for i := range items {
		en := &items[i]
		n += int64(len(en.Kind) + len(en.ID) + len(en.Name) + len(en.OneLine) + len(en.Extra) + len(en.Category))
		for _, t := range en.Tags {
			n += 16 + int64(len(t))
		}
		for _, s := range en.Sources {
			n += 64 + int64(len(s.ID)+len(s.URL)+len(s.DeliveryState))
		}
		if en.Freshness != nil {
			n += 128 + int64(len(en.Freshness.Evidence))*96 + int64(len(en.Freshness.Fields))*128
		}
	}
	return n
}

func cloneKBListResult(in *assistantwire.KBListResult) *assistantwire.KBListResult {
	if in == nil {
		return nil
	}
	out := *in
	out.Items = cloneEntries(in.Items)
	out.Tags = slices.Clone(in.Tags)
	out.NextOffset = cloneIntPtr(in.NextOffset)
	return &out
}

func costKBListResult(in *assistantwire.KBListResult) int64 {
	if in == nil {
		return kbExtReadEntryFixedBytes
	}
	n := kbExtReadEntryFixedBytes + entriesCostBytes(in.Items)
	for _, t := range in.Tags {
		n += 16 + int64(len(t))
	}
	return n
}

func cloneKBRecentResult(in *assistantwire.KBRecentResult) *assistantwire.KBRecentResult {
	if in == nil {
		return nil
	}
	out := *in
	out.Items = cloneEntries(in.Items)
	out.NextOffset = cloneIntPtr(in.NextOffset)
	return &out
}

func costKBRecentResult(in *assistantwire.KBRecentResult) int64 {
	if in == nil {
		return kbExtReadEntryFixedBytes
	}
	return kbExtReadEntryFixedBytes + entriesCostBytes(in.Items)
}

// Only immutable JSON crosses the cache and flight boundary. Each reader
// decodes its own nested slices, maps and raw messages.
type kbGetCached []byte

func cloneKBGetCached(in *kbGetCached) *kbGetCached { return in }

func costKBGetCached(in *kbGetCached) int64 {
	if in == nil {
		return kbExtReadEntryFixedBytes
	}
	return kbExtReadEntryFixedBytes + int64(cap(*in))
}

func cloneKBDayResult(in *assistantwire.KBDayResult) *assistantwire.KBDayResult {
	if in == nil {
		return nil
	}
	out := *in
	if in.Messages != nil {
		out.Messages = make([]kbwire.DayMessage, len(in.Messages))
		for i, m := range in.Messages {
			if m.RecalledAt != nil {
				at := *m.RecalledAt
				m.RecalledAt = &at
			}
			out.Messages[i] = m
		}
	}
	return &out
}

func costKBDayResult(in *assistantwire.KBDayResult) int64 {
	if in == nil {
		return kbExtReadEntryFixedBytes
	}
	n := kbExtReadEntryFixedBytes + int64(len(in.SentOrigin)+len(in.Day)+len(in.Prev)+len(in.Next))
	for i := range in.Messages {
		m := &in.Messages[i]
		n += 96 + int64(len(m.Text)+len(m.SentBy)+len(m.Authored)+len(m.ToneCard))
	}
	return n
}

func cloneKBSearchResult(in *assistantwire.KBSearchResult) *assistantwire.KBSearchResult {
	if in == nil {
		return nil
	}
	out := *in
	out.Hits = slices.Clone(in.Hits)
	return &out
}

func costKBSearchResult(in *assistantwire.KBSearchResult) int64 {
	if in == nil {
		return kbExtReadEntryFixedBytes
	}
	n := kbExtReadEntryFixedBytes
	for i := range in.Hits {
		h := &in.Hits[i]
		n += 64 + int64(len(h.Path)+len(h.Line))
	}
	return n
}

func cloneKBBodylessItemsResult(in *assistantwire.KBBodylessItemsResult) *assistantwire.KBBodylessItemsResult {
	if in == nil {
		return nil
	}
	out := *in
	out.Items = slices.Clone(in.Items)
	return &out
}

func costKBBodylessItemsResult(in *assistantwire.KBBodylessItemsResult) int64 {
	if in == nil {
		return kbExtReadEntryFixedBytes
	}
	n := kbExtReadEntryFixedBytes
	for i := range in.Items {
		it := &in.Items[i]
		n += 96 + int64(len(it.Kind)+len(it.ID)+len(it.Source)+len(it.URL)+len(it.At)+len(it.Seen))
	}
	return n
}
