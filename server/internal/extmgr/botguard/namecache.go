package botguard

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
)

const (
	// NamesCap bounds the positive Contact API display-name cache in memory.
	NamesCap = 500
	// NameMissesCap bounds the negative cache for definitive Contact API errors.
	NameMissesCap = 500
	// NameMissTTL is how long a definitive Contact API error suppresses repeat lookups before re-probing.
	NameMissTTL = 10 * time.Minute
	// ContactScopeDeniedCode is Feishu/Lark's missing-permission error code (e.g., missing contact:user.base:readonly).
	ContactScopeDeniedCode = 99991672
	// NameScopeBreakerTTL is how long a 99991672 missing-scope error suppresses Contact API lookups for one app scope.
	NameScopeBreakerTTL = 30 * time.Minute
	// ScopeBreakersCap bounds the number of per-scope breaker and generation records kept in memory.
	ScopeBreakersCap = 256
)

// UserNameReader resolves a user's display name from the Contact API.
type UserNameReader interface {
	UserName(ctx context.Context, openID string) (string, error)
}

// IsDefinitiveContactError reports Contact API errors that will not succeed on an immediate retry
// for the same open_id: cross-app open_id (99992361), user outside app contact visibility scope
// (41050), no such user (41012), or invalid parameter (40001). Rate limits, timeouts, network
// failures and 5xx errors return false.
func IsDefinitiveContactError(err error) bool {
	switch botcard.ErrorCode(err) {
	case 99992361, 41050, 41012, 40001:
		return true
	}
	return false
}

// IsContactScopeDeniedError reports whether err is a Feishu/Lark 99991672 missing-scope error.
func IsContactScopeDeniedError(err error) bool {
	return botcard.ErrorCode(err) == ContactScopeDeniedCode
}

type nameScope struct {
	appID  string
	domain string
}

type nameCacheKey struct {
	scope  nameScope
	openID string
}

type nameEntry struct {
	name string
	gen  uint64
}

type nameMissEntry struct {
	exp time.Time
	gen uint64
}

type nameScopeMeta struct {
	breakerUntil time.Time
	breakerGen   uint64
	successGen   uint64
}

type nameFlight struct {
	done      chan struct{}
	cancel    context.CancelFunc
	gen       uint64
	waiters   int
	abandoned bool
	logf      func(string, ...any)

	// Written by runFlight before closing done; read by waiters only after <-done.
	name string
	ok   bool
}

func scopeForClient(client UserNameReader) nameScope {
	if id, ok := client.(ClientIdentity); ok {
		return nameScope{appID: id.AppID(), domain: id.Domain()}
	}
	return nameScope{}
}

func scopeLabel(s string) string {
	if s == "" {
		return "<default>"
	}
	return s
}

func callFallback(fallback func() string) string {
	if fallback == nil {
		return ""
	}
	return fallback()
}

// NameCache caches resolved Contact display names in a bounded FIFO map isolated by (AppID, Domain),
// suppresses repeat lookups for definitive Contact errors in a bounded short-TTL negative cache,
// trips a per-app 30-minute circuit breaker on 99991672 missing-scope errors, and coalesces
// concurrent lookups for the same (scope, openID) via singleflight with a monotonic generation fence.
// Transient errors and fallback values are never cached. Its zero value is ready to use.
type NameCache struct {
	mu sync.Mutex

	// Primary-scope mirrors kept in lockstep with scopedNames/scopedOrder/scopedMisses for
	// the first scope seen on this cache instance.
	hasPrimary   bool
	primaryScope nameScope
	names        map[string]string
	order        []string
	misses       map[string]time.Time

	scopedNames  map[nameCacheKey]nameEntry
	scopedOrder  []nameCacheKey
	scopedMisses map[nameCacheKey]nameMissEntry
	scopeState   map[nameScope]nameScopeMeta
	inflight     map[nameCacheKey]*nameFlight
	gen          uint64
	logf         func(string, ...any)
}

// SetLogf configures the default warning logger used when a per-app 99991672 scope breaker trips.
// When unset and no per-call logger is provided, NameCache falls back to log.Printf.
func (c *NameCache) SetLogf(logf func(string, ...any)) {
	c.mu.Lock()
	c.logf = logf
	c.mu.Unlock()
}

// Resolve returns the cached or freshly resolved display name for openID, calling fallback when
// openID cannot be resolved. Fallback values are never stored in the positive cache so language or
// owner-name changes take effect immediately.
func (c *NameCache) Resolve(ctx context.Context, client UserNameReader, openID string, now func() time.Time, fallback func() string) string {
	return c.ResolveWithLog(ctx, client, openID, now, nil, fallback)
}

// ResolveWithLog behaves like Resolve and routes once-per-window 99991672 scope-breaker warnings
// through logf when non-nil (falling back to the cache logger configured via SetLogf, then log.Printf).
func (c *NameCache) ResolveWithLog(
	ctx context.Context,
	client UserNameReader,
	openID string,
	now func() time.Time,
	logf func(string, ...any),
	fallback func() string,
) string {
	if openID == "" || client == nil {
		return callFallback(fallback)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	clock := now
	if clock == nil {
		clock = time.Now
	}
	scope := scopeForClient(client)
	key := nameCacheKey{scope: scope, openID: openID}
	ts := clock()

	c.mu.Lock()
	if !c.hasPrimary {
		c.primaryScope = scope
		c.hasPrimary = true
	}
	if e, ok := c.scopedNames[key]; ok {
		c.mu.Unlock()
		return e.name
	}
	if c.breakerActiveLocked(scope, ts) {
		c.mu.Unlock()
		return callFallback(fallback)
	}
	if e, ok := c.scopedMisses[key]; ok {
		if ts.Before(e.exp) {
			c.mu.Unlock()
			return callFallback(fallback)
		}
		c.deleteMissLocked(key)
	}
	if ctx.Err() != nil {
		c.mu.Unlock()
		return callFallback(fallback)
	}

	if c.inflight == nil {
		c.inflight = map[nameCacheKey]*nameFlight{}
	}
	fl, joined := c.inflight[key]
	if joined {
		fl.waiters++
		if fl.logf == nil && logf != nil {
			fl.logf = logf
		}
		c.mu.Unlock()
	} else {
		c.gen++
		flightCtx, flightCancel := context.WithCancel(context.WithoutCancel(ctx))
		fl = &nameFlight{
			done:    make(chan struct{}),
			cancel:  flightCancel,
			gen:     c.gen,
			waiters: 1,
			logf:    logf,
		}
		c.inflight[key] = fl
		c.mu.Unlock()

		go c.runFlight(flightCtx, client, key, fl, clock)
	}

	select {
	case <-fl.done:
		if fl.ok {
			return fl.name
		}
		return callFallback(fallback)
	case <-ctx.Done():
		var cancelFn context.CancelFunc
		c.mu.Lock()
		fl.waiters--
		if fl.waiters == 0 && c.inflight[key] == fl {
			fl.abandoned = true
			delete(c.inflight, key)
			cancelFn = fl.cancel
		}
		c.mu.Unlock()
		if cancelFn != nil {
			cancelFn()
		}
		return callFallback(fallback)
	}
}

func (c *NameCache) runFlight(
	flightCtx context.Context,
	client UserNameReader,
	key nameCacheKey,
	fl *nameFlight,
	clock func() time.Time,
) {
	defer fl.cancel()
	defer close(fl.done)

	name, err := client.UserName(flightCtx, key.openID)
	name = strings.TrimSpace(name)
	ts := clock()

	var shouldLogBreaker bool
	var emitLog func(string, ...any)

	c.mu.Lock()
	active := !fl.abandoned && c.inflight[key] == fl
	if active {
		delete(c.inflight, key)
	}
	if err == nil && name != "" {
		fl.name = name
		fl.ok = true
		if active {
			existing, exists := c.scopedNames[key]
			if !exists || fl.gen >= existing.gen {
				c.rememberLocked(key, name, fl.gen)
			}
			c.recordScopeSuccessLocked(key.scope, fl.gen, ts)
		}
	} else if active && err != nil {
		if IsContactScopeDeniedError(err) {
			shouldLogBreaker = c.tripScopeBreakerLocked(key.scope, fl.gen, ts)
			if shouldLogBreaker {
				emitLog = fl.logf
				if emitLog == nil {
					emitLog = c.logf
				}
			}
		} else if IsDefinitiveContactError(err) {
			if _, exists := c.scopedNames[key]; !exists {
				existingMiss, hasMiss := c.scopedMisses[key]
				if !hasMiss || fl.gen >= existingMiss.gen {
					c.recordMissLocked(key, fl.gen, ts)
				}
			}
		}
	}
	c.mu.Unlock()

	if shouldLogBreaker {
		if emitLog == nil {
			emitLog = log.Printf
		}
		emitLog("bots: contact API returned %d (missing contact scope) for app=%s domain=%s; suppressing lookups for %s",
			ContactScopeDeniedCode, scopeLabel(key.scope.appID), scopeLabel(key.scope.domain), NameScopeBreakerTTL)
	}
}

func (c *NameCache) breakerActiveLocked(scope nameScope, now time.Time) bool {
	meta, ok := c.scopeState[scope]
	if !ok || meta.breakerUntil.IsZero() {
		return false
	}
	if now.Before(meta.breakerUntil) {
		return true
	}
	meta.breakerUntil = time.Time{}
	c.scopeState[scope] = meta
	return false
}

func (c *NameCache) recordScopeSuccessLocked(scope nameScope, gen uint64, now time.Time) {
	if c.scopeState == nil {
		c.scopeState = map[nameScope]nameScopeMeta{}
	}
	meta, exists := c.scopeState[scope]
	if !exists && len(c.scopeState) >= ScopeBreakersCap {
		c.evictScopeStateLocked(now)
	}
	if gen > meta.successGen {
		meta.successGen = gen
	}
	if gen > meta.breakerGen {
		meta.breakerUntil = time.Time{}
	}
	c.scopeState[scope] = meta
}

func (c *NameCache) tripScopeBreakerLocked(scope nameScope, gen uint64, now time.Time) bool {
	if c.scopeState == nil {
		c.scopeState = map[nameScope]nameScopeMeta{}
	}
	meta, exists := c.scopeState[scope]
	if gen < meta.successGen {
		// A newer generation already succeeded for this scope; ignore stale 99991672.
		return false
	}
	if !meta.breakerUntil.IsZero() && now.Before(meta.breakerUntil) {
		// Breaker is already open in the current 30-minute window; do not extend or re-log.
		return false
	}
	if !exists && len(c.scopeState) >= ScopeBreakersCap {
		c.evictScopeStateLocked(now)
	}
	meta.breakerUntil = now.Add(NameScopeBreakerTTL)
	if gen > meta.breakerGen {
		meta.breakerGen = gen
	}
	c.scopeState[scope] = meta
	return true
}

func (c *NameCache) evictScopeStateLocked(now time.Time) {
	var idleKey nameScope
	var idleGen uint64
	foundIdle := false

	var activeKey nameScope
	var activeUntil time.Time
	foundActive := false

	for k, meta := range c.scopeState {
		active := !meta.breakerUntil.IsZero() && now.Before(meta.breakerUntil)
		if !active {
			g := max(meta.successGen, meta.breakerGen)
			if !foundIdle || g < idleGen {
				idleKey, idleGen, foundIdle = k, g, true
			}
			continue
		}
		if !foundActive || meta.breakerUntil.Before(activeUntil) {
			activeKey, activeUntil, foundActive = k, meta.breakerUntil, true
		}
	}
	if foundIdle {
		delete(c.scopeState, idleKey)
		return
	}
	if foundActive {
		delete(c.scopeState, activeKey)
	}
}

func (c *NameCache) rememberLocked(key nameCacheKey, name string, gen uint64) {
	c.deleteMissLocked(key)
	if c.scopedNames == nil {
		c.scopedNames = map[nameCacheKey]nameEntry{}
	}
	if _, exists := c.scopedNames[key]; !exists {
		c.scopedOrder = append(c.scopedOrder, key)
		if c.hasPrimary && key.scope == c.primaryScope {
			c.order = append(c.order, key.openID)
		}
		for len(c.scopedOrder) > NamesCap {
			evict := c.scopedOrder[0]
			c.scopedOrder[0] = nameCacheKey{}
			c.scopedOrder = c.scopedOrder[1:]
			delete(c.scopedNames, evict)
			if c.hasPrimary && evict.scope == c.primaryScope {
				delete(c.names, evict.openID)
				if len(c.order) > 0 {
					c.order[0] = ""
					c.order = c.order[1:]
				}
			}
		}
	}
	c.scopedNames[key] = nameEntry{name: name, gen: gen}
	if c.hasPrimary && key.scope == c.primaryScope {
		if c.names == nil {
			c.names = map[string]string{}
		}
		c.names[key.openID] = name
	}
}

func (c *NameCache) deleteMissLocked(key nameCacheKey) {
	delete(c.scopedMisses, key)
	if c.hasPrimary && key.scope == c.primaryScope {
		delete(c.misses, key.openID)
	}
}

func (c *NameCache) recordMissLocked(key nameCacheKey, gen uint64, now time.Time) {
	if c.scopedMisses == nil {
		c.scopedMisses = map[nameCacheKey]nameMissEntry{}
	}
	if _, exists := c.scopedMisses[key]; !exists && len(c.scopedMisses) >= NameMissesCap {
		for k, entry := range c.scopedMisses {
			if !now.Before(entry.exp) {
				c.deleteMissLocked(k)
			}
		}
		if len(c.scopedMisses) >= NameMissesCap {
			var oldestKey nameCacheKey
			var oldestExp time.Time
			first := true
			for k, entry := range c.scopedMisses {
				if first || entry.exp.Before(oldestExp) {
					oldestKey, oldestExp, first = k, entry.exp, false
				}
			}
			if !first {
				c.deleteMissLocked(oldestKey)
			}
		}
	}
	exp := now.Add(NameMissTTL)
	c.scopedMisses[key] = nameMissEntry{exp: exp, gen: gen}
	if c.hasPrimary && key.scope == c.primaryScope {
		if c.misses == nil {
			c.misses = map[string]time.Time{}
		}
		c.misses[key.openID] = exp
	}
}
