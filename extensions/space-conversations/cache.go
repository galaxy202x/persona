package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"hash"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// cacheMaxEntries caps per-space cache maps so long-lived extension processes stay bounded.
	cacheMaxEntries = 64
	// trackStateMaxEntries caps recorded track signatures while retaining every cached slug's signature.
	trackStateMaxEntries = cacheMaxEntries * 4
)

var (
	// launchersCacheTTL bounds how long healthy launcher discovery results are reused for one space.
	launchersCacheTTL = 60 * time.Second
	// spaceMDCacheTTL bounds how long SPACE.md summaries are reused across space switches.
	spaceMDCacheTTL = 45 * time.Second
	// siblingCountCacheTTL bounds how long sibling space conversation counts are reused for tab badges.
	siblingCountCacheTTL = 20 * time.Second
	// bgWarmWait caps detached background warm fetches when a slow call exceeds its foreground budget.
	bgWarmWait = 8 * time.Second
)

type cachedLaunchers struct {
	value   TrackLaunchers
	expires time.Time
}

type cachedSpaceMD struct {
	content string
	expires time.Time
}

type cachedCount struct {
	total   int
	expires time.Time
}

type flight[T any] struct {
	done   chan struct{}
	cancel context.CancelFunc
	gen    uint64
	val    T
	err    error
	stale  bool
}

type trackSig [32]byte

func writeNormalizedJSON(h hash.Hash, raw json.RawMessage) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return
	}
	var buf bytes.Buffer
	if json.Compact(&buf, trimmed) == nil {
		_, _ = h.Write(buf.Bytes())
		return
	}
	_, _ = h.Write(trimmed)
}

func trackSignature(t Track) trackSig {
	h := sha256.New()
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(t.Revision))
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(t.Kind)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(t.Config.Sidebar.Group)))
	_, _ = h.Write([]byte{0})
	cats := slices.Clone(t.DefaultCategories)
	for i := range cats {
		cats[i] = strings.TrimSpace(cats[i])
	}
	slices.Sort(cats)
	for _, cat := range cats {
		_, _ = h.Write([]byte(cat))
		_, _ = h.Write([]byte{0})
	}
	writeNormalizedJSON(h, t.Config.Dispatch)
	_, _ = h.Write([]byte{0})
	writeNormalizedJSON(h, t.Config.Usage)
	var sum trackSig
	h.Sum(sum[:0])
	return sum
}

// genTracker provides bounded-memory monotonic generation fencing per key plus global reset.
// Any bump or reset strictly advances the key's generation so an older in-flight read can never commit.
type genTracker struct {
	seq    uint64
	floor  uint64
	perKey map[string]uint64
}

func (g *genTracker) current(key string) uint64 {
	if v, ok := g.perKey[key]; ok {
		return v
	}
	return g.floor
}

func (g *genTracker) bump(key string) uint64 {
	g.seq++
	if g.perKey == nil {
		g.perKey = make(map[string]uint64)
	}
	if _, exists := g.perKey[key]; !exists && len(g.perKey) >= cacheMaxEntries*2 {
		// Fold evicted keys into floor so map size stays bounded without ever losing an invalidation.
		g.floor = g.seq
		clear(g.perKey)
	}
	g.perKey[key] = g.seq
	return g.seq
}

func (g *genTracker) resetAll() {
	g.seq++
	g.floor = g.seq
	g.perKey = nil
}

func cancelAll(fns []context.CancelFunc) {
	for _, fn := range fns {
		if fn != nil {
			fn()
		}
	}
}

// pageCache keeps short-lived, per-space read caches with in-flight deduplication and generation fencing
// so switching spaces stays responsive without cross-space leakage or stale read-after-write corruption.
// All methods are safe on a zero value and safe for concurrent use.
type pageCache struct {
	mu sync.Mutex

	launchers        map[string]cachedLaunchers
	launchersFlights map[string]*flight[TrackLaunchers]
	launchersGen     genTracker

	spaceMD        map[string]cachedSpaceMD
	spaceMDFlights map[string]*flight[string]
	mdGen          genTracker

	counts   map[string]cachedCount
	countGen genTracker

	trackState map[string]trackSig
}

func (c *pageCache) reset() {
	c.mu.Lock()
	var toCancel []context.CancelFunc
	for _, fl := range c.launchersFlights {
		toCancel = append(toCancel, fl.cancel)
	}
	for _, fl := range c.spaceMDFlights {
		toCancel = append(toCancel, fl.cancel)
	}
	c.launchers = nil
	c.launchersFlights = nil
	c.launchersGen.resetAll()
	c.spaceMD = nil
	c.spaceMDFlights = nil
	c.mdGen.resetAll()
	c.counts = nil
	c.countGen.resetAll()
	c.trackState = nil
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) invalidateSpaceLocked(slug string) []context.CancelFunc {
	var toCancel []context.CancelFunc
	c.mdGen.bump(slug)
	c.countGen.bump(slug)
	c.launchersGen.bump(slug)
	delete(c.spaceMD, slug)
	delete(c.counts, slug)
	delete(c.launchers, slug)
	delete(c.trackState, slug)
	if fl, ok := c.spaceMDFlights[slug]; ok {
		delete(c.spaceMDFlights, slug)
		toCancel = append(toCancel, fl.cancel)
	}
	if fl, ok := c.launchersFlights[slug]; ok {
		delete(c.launchersFlights, slug)
		toCancel = append(toCancel, fl.cancel)
	}
	return toCancel
}

func (c *pageCache) invalidateSpace(slug string) {
	c.mu.Lock()
	toCancel := c.invalidateSpaceLocked(slug)
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) hasCachedEntryLocked(slug string) bool {
	if _, ok := c.spaceMD[slug]; ok {
		return true
	}
	if _, ok := c.spaceMDFlights[slug]; ok {
		return true
	}
	if _, ok := c.counts[slug]; ok {
		return true
	}
	if _, ok := c.launchers[slug]; ok {
		return true
	}
	if _, ok := c.launchersFlights[slug]; ok {
		return true
	}
	return false
}

func (c *pageCache) setTrackStateLocked(slug string, sig trackSig) []context.CancelFunc {
	if c.trackState == nil {
		c.trackState = make(map[string]trackSig)
	}
	if _, exists := c.trackState[slug]; !exists && len(c.trackState) >= trackStateMaxEntries {
		evicted := false
		for k := range c.trackState {
			if !c.hasCachedEntryLocked(k) {
				delete(c.trackState, k)
				evicted = true
				break
			}
		}
		if !evicted {
			for k := range c.trackState {
				toCancel := c.invalidateSpaceLocked(k)
				c.trackState[slug] = sig
				return toCancel
			}
		}
	}
	c.trackState[slug] = sig
	return nil
}

func (c *pageCache) trackTrack(t Track) {
	slug := strings.TrimSpace(t.Slug)
	if !isActiveSpace(t) || slug == "" {
		return
	}
	sig := trackSignature(t)
	c.mu.Lock()
	var toCancel []context.CancelFunc
	if oldSig, exists := c.trackState[slug]; exists && oldSig != sig {
		toCancel = append(toCancel, c.invalidateSpaceLocked(slug)...)
	}
	toCancel = append(toCancel, c.setTrackStateLocked(slug, sig)...)
	c.mu.Unlock()
	cancelAll(toCancel)
}

// reconcileTracks evicts cached entries and cancels in-flight warm fetches for any space that disappeared,
// became archived/non-space, or changed its track revision/categories/policy since the previous snapshot.
func (c *pageCache) reconcileTracks(tracks []Track) {
	active := make(map[string]trackSig, len(tracks))
	for _, t := range tracks {
		slug := strings.TrimSpace(t.Slug)
		if !isActiveSpace(t) || slug == "" {
			continue
		}
		if _, dup := active[slug]; dup {
			continue
		}
		active[slug] = trackSignature(t)
	}

	c.mu.Lock()
	var toCancel []context.CancelFunc
	seen := make(map[string]struct{}, len(c.trackState)+len(c.spaceMD)+len(c.counts)+len(c.launchers))
	addKeys := func(slug string) { seen[slug] = struct{}{} }
	for k := range c.trackState {
		addKeys(k)
	}
	for k := range c.spaceMD {
		addKeys(k)
	}
	for k := range c.spaceMDFlights {
		addKeys(k)
	}
	for k := range c.counts {
		addKeys(k)
	}
	for k := range c.launchers {
		addKeys(k)
	}
	for k := range c.launchersFlights {
		addKeys(k)
	}
	for slug := range seen {
		newSig, ok := active[slug]
		if !ok {
			toCancel = append(toCancel, c.invalidateSpaceLocked(slug)...)
			continue
		}
		if oldSig, hasOld := c.trackState[slug]; hasOld && oldSig != newSig {
			toCancel = append(toCancel, c.invalidateSpaceLocked(slug)...)
			toCancel = append(toCancel, c.setTrackStateLocked(slug, newSig)...)
			continue
		}
		if _, hasOld := c.trackState[slug]; !hasOld {
			toCancel = append(toCancel, c.setTrackStateLocked(slug, newSig)...)
		}
	}
	for slug, sig := range active {
		if _, exists := c.trackState[slug]; exists {
			continue
		}
		if len(c.trackState) >= trackStateMaxEntries {
			break
		}
		toCancel = append(toCancel, c.setTrackStateLocked(slug, sig)...)
	}
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) getSpaceMD(slug string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.spaceMD[slug]
	if !ok || now.After(entry.expires) {
		return "", false
	}
	return entry.content, true
}

func (c *pageCache) setSpaceMD(slug, content string, now time.Time) {
	c.mu.Lock()
	c.mdGen.bump(slug)
	var toCancel []context.CancelFunc
	if fl, ok := c.spaceMDFlights[slug]; ok {
		delete(c.spaceMDFlights, slug)
		toCancel = append(toCancel, fl.cancel)
	}
	c.setSpaceMDLocked(slug, content, now)
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) setSpaceMDLocked(slug, content string, now time.Time) {
	if c.spaceMD == nil {
		c.spaceMD = make(map[string]cachedSpaceMD)
	}
	if _, exists := c.spaceMD[slug]; !exists && len(c.spaceMD) >= cacheMaxEntries {
		evictExpiredOrOneSpaceMD(c.spaceMD, now)
	}
	c.spaceMD[slug] = cachedSpaceMD{content: content, expires: now.Add(spaceMDCacheTTL)}
}

func (c *pageCache) invalidateSpaceMD(slug string) {
	c.mu.Lock()
	c.mdGen.bump(slug)
	delete(c.spaceMD, slug)
	var toCancel []context.CancelFunc
	if fl, ok := c.spaceMDFlights[slug]; ok {
		delete(c.spaceMDFlights, slug)
		toCancel = append(toCancel, fl.cancel)
	}
	c.mu.Unlock()
	cancelAll(toCancel)
}

func (c *pageCache) getLaunchers(slug string, now time.Time) (TrackLaunchers, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.launchers[slug]
	if !ok || now.After(entry.expires) {
		return TrackLaunchers{}, false
	}
	return entry.value, true
}

func (c *pageCache) setLaunchersLocked(slug string, val TrackLaunchers, now time.Time) {
	if c.launchers == nil {
		c.launchers = make(map[string]cachedLaunchers)
	}
	if _, exists := c.launchers[slug]; !exists && len(c.launchers) >= cacheMaxEntries {
		evictExpiredOrOneLaunchers(c.launchers, now)
	}
	c.launchers[slug] = cachedLaunchers{value: val, expires: now.Add(launchersCacheTTL)}
}

func (c *pageCache) beginCountRead(slug string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.countGen.current(slug)
}

func (c *pageCache) getCount(slug string, now time.Time) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.counts[slug]
	if !ok || now.After(entry.expires) {
		return 0, false
	}
	return entry.total, true
}

func (c *pageCache) setCountIfGen(slug string, total int, now time.Time, gen uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.countGen.current(slug) != gen {
		return false
	}
	c.setCountLocked(slug, total, now)
	return true
}

func (c *pageCache) setCount(slug string, total int, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.countGen.bump(slug)
	c.setCountLocked(slug, total, now)
}

func (c *pageCache) setCountLocked(slug string, total int, now time.Time) {
	if c.counts == nil {
		c.counts = make(map[string]cachedCount)
	}
	if _, exists := c.counts[slug]; !exists && len(c.counts) >= cacheMaxEntries {
		evictExpiredOrOneCount(c.counts, now)
	}
	c.counts[slug] = cachedCount{total: total, expires: now.Add(siblingCountCacheTTL)}
}

func (c *pageCache) invalidateCount(slug string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.countGen.bump(slug)
	delete(c.counts, slug)
}

func evictExpiredOrOneSpaceMD(m map[string]cachedSpaceMD, now time.Time) {
	for k, v := range m {
		if now.After(v.expires) {
			delete(m, k)
		}
	}
	if len(m) >= cacheMaxEntries {
		for k := range m {
			delete(m, k)
			return
		}
	}
}

func evictExpiredOrOneLaunchers(m map[string]cachedLaunchers, now time.Time) {
	for k, v := range m {
		if now.After(v.expires) {
			delete(m, k)
		}
	}
	if len(m) >= cacheMaxEntries {
		for k := range m {
			delete(m, k)
			return
		}
	}
}

func evictExpiredOrOneCount(m map[string]cachedCount, now time.Time) {
	for k, v := range m {
		if now.After(v.expires) {
			delete(m, k)
		}
	}
	if len(m) >= cacheMaxEntries {
		for k := range m {
			delete(m, k)
			return
		}
	}
}

// fetchLaunchersBounded reads per-space TrackLaunchers from cache when fresh, otherwise waits at most
// launchersWait in the foreground while allowing a single bounded background warm to populate the cache
// for subsequent switches to the same space.
func (c *pageCache) fetchLaunchersBounded(ctx context.Context, client *Client, slug string) TrackLaunchers {
	now := clock()
	c.mu.Lock()
	if entry, ok := c.launchers[slug]; ok && !now.After(entry.expires) {
		val := entry.value
		c.mu.Unlock()
		return val
	}
	if ctx.Err() != nil {
		c.mu.Unlock()
		return TrackLaunchers{}
	}
	wait := launchersWait
	bgWait := max(bgWarmWait, wait)
	if c.launchersFlights == nil {
		c.launchersFlights = make(map[string]*flight[TrackLaunchers])
	}
	f := c.launchersFlights[slug]
	if f == nil {
		if len(c.launchersFlights) >= cacheMaxEntries {
			c.mu.Unlock()
			return TrackLaunchers{}
		}
		bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bgWait)
		f = &flight[TrackLaunchers]{
			done:   make(chan struct{}),
			cancel: cancel,
			gen:    c.launchersGen.current(slug),
		}
		c.launchersFlights[slug] = f
		go func(fl *flight[TrackLaunchers], bgCtx context.Context, cancel context.CancelFunc) {
			defer cancel()
			val, err := client.TrackLaunchers(bgCtx, slug)
			var toCancel []context.CancelFunc
			c.mu.Lock()
			stale := c.launchersGen.current(slug) != fl.gen
			if c.launchersFlights[slug] == fl {
				delete(c.launchersFlights, slug)
			}
			fl.val, fl.err, fl.stale = val, err, stale
			if !stale {
				if err == nil {
					c.setLaunchersLocked(slug, val, clock())
				} else if spaceAccessDenied(err) {
					toCancel = c.invalidateSpaceLocked(slug)
				}
			}
			c.mu.Unlock()
			cancelAll(toCancel)
			close(fl.done)
		}(f, bgCtx, cancel)
	}
	c.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-f.done:
		if f.stale {
			if val, ok := c.getLaunchers(slug, clock()); ok {
				return val
			}
			return TrackLaunchers{}
		}
		if f.err == nil {
			return f.val
		}
		return TrackLaunchers{}
	case <-timer.C:
		return TrackLaunchers{}
	case <-ctx.Done():
		return TrackLaunchers{}
	}
}

// fetchSpaceMDBounded reads SPACE.md from cache when fresh, otherwise waits at most wait in the foreground
// while allowing a single bounded background warm to populate the cache if the node responds slowly.
func (c *pageCache) fetchSpaceMDBounded(ctx context.Context, client *Client, slug string, wait time.Duration) (string, error) {
	now := clock()
	c.mu.Lock()
	if entry, ok := c.spaceMD[slug]; ok && !now.After(entry.expires) {
		c.mu.Unlock()
		return entry.content, nil
	}
	if ctx.Err() != nil {
		c.mu.Unlock()
		return "", ctx.Err()
	}
	bgWait := max(bgWarmWait, wait)
	if c.spaceMDFlights == nil {
		c.spaceMDFlights = make(map[string]*flight[string])
	}
	f := c.spaceMDFlights[slug]
	if f == nil {
		if len(c.spaceMDFlights) >= cacheMaxEntries {
			c.mu.Unlock()
			return "", context.DeadlineExceeded
		}
		bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bgWait)
		f = &flight[string]{
			done:   make(chan struct{}),
			cancel: cancel,
			gen:    c.mdGen.current(slug),
		}
		c.spaceMDFlights[slug] = f
		go func(fl *flight[string], bgCtx context.Context, cancel context.CancelFunc) {
			defer cancel()
			md, err := client.SpaceMD(bgCtx, slug)
			var toCancel []context.CancelFunc
			c.mu.Lock()
			stale := c.mdGen.current(slug) != fl.gen
			if c.spaceMDFlights[slug] == fl {
				delete(c.spaceMDFlights, slug)
			}
			fl.val, fl.err, fl.stale = md.Content, err, stale
			if !stale {
				if err == nil {
					c.setSpaceMDLocked(slug, md.Content, clock())
				} else if spaceMDGone(err) {
					toCancel = c.invalidateSpaceLocked(slug)
				}
			}
			c.mu.Unlock()
			cancelAll(toCancel)
			close(fl.done)
		}(f, bgCtx, cancel)
	}
	c.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-f.done:
		if f.stale {
			if content, ok := c.getSpaceMD(slug, clock()); ok {
				return content, nil
			}
			return "", context.Canceled
		}
		return f.val, f.err
	case <-timer.C:
		return "", context.DeadlineExceeded
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
