package memrecall

import (
	"context"
	"sync"
	"time"
)

type cacheRefreshReasonKey struct{}

// WithCacheRefreshReason returns a derived context carrying the BatchCache refresh reason.
func WithCacheRefreshReason(ctx context.Context, reason string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, cacheRefreshReasonKey{}, reason)
}

// CacheRefreshReasonFromContext returns the BatchCache refresh reason attached to ctx, if any.
func CacheRefreshReasonFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	reason, _ := ctx.Value(cacheRefreshReasonKey{}).(string)
	return reason
}

// ReadOutcome distinguishes a complete outage from a partial result. The
// zero value is a successful read with no configured providers.
type ReadOutcome struct {
	answered, failed bool
}

// WithSource records one provider's outcome, independent of its entry count.
func (o ReadOutcome) WithSource(failed bool) ReadOutcome {
	o.answered = o.answered || !failed
	o.failed = o.failed || failed
	return o
}

// NeedsRetry reports whether at least one provider failed.
func (o ReadOutcome) NeedsRetry() bool { return o.failed }

// BatchCache caches the merged batch of a generation-versioned memory source with
// event-driven invalidation, calendar day-rollover refresh, 15m fallback TTL,
// stale-while-revalidate retention on same-generation failures (up to CacheStaleMax)
// and bounded exponential retry backoff (10s -> 20s -> 30s).
// All fields are unexported; construct with NewBatchCache.
type BatchCache[T any] struct {
	read         func(context.Context) (T, ReadOutcome)
	gen          func() uint64
	nonEmpty     func(T) bool
	now          func() time.Time
	guardCommits bool

	mu             sync.Mutex
	at             time.Time
	goodAt         time.Time
	staleSince     time.Time
	lastGen        uint64
	inv            uint64
	lastInv        uint64
	lastReason     string
	failed         bool
	failures       int
	batch          T
	reading        chan struct{}
	pendingRefresh bool
	pendingCtx     context.Context
}

// NewBatchCache constructs a BatchCache. read returns a batch and its outcome;
// gen returns the current source configuration generation; nonEmpty reports
// whether a batch holds entries worth retaining stale; now overrides time.Now when non-nil.
func NewBatchCache[T any](
	read func(context.Context) (T, ReadOutcome),
	gen func() uint64,
	nonEmpty func(T) bool,
	now func() time.Time,
) *BatchCache[T] {
	if now == nil {
		now = time.Now
	}
	return &BatchCache[T]{
		read:         read,
		gen:          gen,
		nonEmpty:     nonEmpty,
		now:          now,
		guardCommits: cacheCommitGuardEnabled(),
	}
}

// Get returns the current generation's batch immediately when one is cached and not
// invalidated (starting a background refresh if stale), or waits up to wait for the
// current generation's / post-invalidation read. If wait elapses before the read arrives,
// Get returns errSlow.
func (c *BatchCache[T]) Get(ctx context.Context, wait time.Duration, errSlow error) (T, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		b, have, reading := c.current(ctx, true)
		if have {
			return b, nil
		}
		select {
		case <-reading:
		case <-timer.C:
			var zero T
			return zero, errSlow
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
	}
}

// Cached returns the cached batch without waiting, starting a background refresh
// when needed. During a live invalidation or configuration generation refresh
// (such as extension settings change or upgrade), Cached continues returning the
// last non-expired non-empty batch (stale-while-revalidate) until a new successful
// read arrives so prompt assembly never drops standing memory mid-reload.
func (c *BatchCache[T]) Cached(ctx context.Context) T {
	b, _, _ := c.current(ctx, false)
	return b
}

// Healthy reports whether the cache has committed a non-failing read for the current generation.
func (c *BatchCache[T]) Healthy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.at.IsZero() && !c.failed && c.lastGen == c.gen()
}

// Invalidate marks the current cached batch stale immediately without waiting for the
// fallback CacheFresh (15m) window, day rollover, or failure backoff to expire. The next
// Get waits for a fresh read; Cached continues serving same-generation stale-while-revalidate
// data while triggering the background refresh.
func (c *BatchCache[T]) Invalidate() {
	c.mu.Lock()
	c.inv++
	c.mu.Unlock()
}

// NotifyChange invalidates the cached batch and non-blockingly kicks off a background
// refresh immediately using ctx (typically a long-lived runtime context so shutdown
// cancels the push refresh promptly). Multiple notifications arriving while a refresh is
// already in flight coalesce into a single follow-up read after the in-flight read ends.
func (c *BatchCache[T]) NotifyChange(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	c.mu.Lock()
	c.inv++
	if c.reading != nil {
		c.pendingRefresh = true
		c.pendingCtx = ctx
		c.mu.Unlock()
		return
	}
	gen, inv := c.gen(), c.inv
	done := make(chan struct{})
	c.reading = done
	c.mu.Unlock()
	go c.runRead(WithCacheRefreshReason(ctx, CacheRefreshEvent), gen, inv, done)
}

// Wait blocks until any in-flight background refresh (including a coalesced follow-up
// refresh triggered by NotifyChange) finishes or ctx is canceled.
func (c *BatchCache[T]) Wait(ctx context.Context) error {
	for {
		c.mu.Lock()
		reading := c.reading
		c.mu.Unlock()
		if reading == nil {
			return nil
		}
		select {
		case <-reading:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Failures reports the current consecutive failure count.
func (c *BatchCache[T]) Failures() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failures
}

// LastReason reports the trigger reason of the most recently committed read.
func (c *BatchCache[T]) LastReason() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastReason
}

func (c *BatchCache[T]) current(ctx context.Context, requireFreshInv bool) (T, bool, chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now, gen := c.now(), c.gen()
	if CacheStaleExpired(c.failed, c.staleSince, now) {
		var zero T
		c.batch, c.goodAt, c.staleSince = zero, time.Time{}, time.Time{}
	}
	if !requireFreshInv {
		recordCacheHealth(ctx, !c.at.IsZero() && !c.failed && c.lastGen == gen)
	}
	sameGen := !c.at.IsZero() && c.lastGen == gen
	invFresh := c.lastInv == c.inv
	reason := CacheRefreshReason(c.at, sameGen, invFresh, c.failed, c.failures, now)
	if reason == "" {
		return c.batch, true, nil
	}
	if c.reading == nil {
		c.reading = make(chan struct{})
		// Request-triggered reads are shared and outlive their caller (each source call has its own timeout).
		go c.runRead(WithCacheRefreshReason(context.WithoutCancel(ctx), reason), gen, c.inv, c.reading)
	}
	if !requireFreshInv && !c.goodAt.IsZero() && (c.nonEmpty == nil || c.nonEmpty(c.batch)) {
		return c.batch, true, c.reading
	}
	if sameGen && (!requireFreshInv || invFresh) {
		return c.batch, true, c.reading
	}
	var zero T
	return zero, false, c.reading
}

func (c *BatchCache[T]) runRead(ctx context.Context, gen, inv uint64, done chan struct{}) {
	reason := CacheRefreshReasonFromContext(ctx)
	token := captureCacheReadToken(gen, inv)
	b, outcome := c.read(ctx)
	c.mu.Lock()
	if c.guardCommits && c.cacheReadTokenChangedLocked(token) {
		nextReason := CacheRefreshEvent
		if token.generation != c.gen() {
			nextReason = CacheRefreshGenerationChanged
		}
		nextCtx, nextToken, nextDone := c.rescheduleStaleReadLocked(ctx)
		c.mu.Unlock()
		close(done)
		if nextDone != nil {
			go c.runRead(WithCacheRefreshReason(nextCtx, nextReason), nextToken.generation, nextToken.invalidation, nextDone)
		}
		return
	}
	now := c.now()
	sameGen := !c.at.IsZero() && c.lastGen == gen
	c.failed = outcome.NeedsRetry()
	if !sameGen || !c.failed {
		c.failures = 0
	}
	if c.failed {
		c.failures++
	}
	if !c.failed || outcome.answered {
		// A successful empty source can withdraw entries. Never roll its
		// answer back just because a different provider needs a retry.
		c.batch, c.goodAt, c.staleSince = b, now, time.Time{}
	} else {
		if c.staleSince.IsZero() && !c.goodAt.IsZero() {
			c.staleSince = now
		}
		if !CacheShouldKeepStale(sameGen, c.nonEmpty != nil && c.nonEmpty(c.batch), c.staleSince, now) {
			var zero T
			c.batch, c.goodAt, c.staleSince = zero, time.Time{}, time.Time{}
		}
	}
	c.at, c.lastGen, c.lastInv, c.lastReason = now, gen, inv, reason
	var nextDone chan struct{}
	var nextGen, nextInv uint64
	var nextCtx context.Context
	if c.pendingRefresh {
		nextCtx = c.pendingCtx
		if nextCtx == nil {
			nextCtx = ctx
		}
		c.pendingRefresh = false
		c.pendingCtx = nil
		if nextCtx.Err() == nil {
			nextGen, nextInv = c.gen(), c.inv
			nextDone = make(chan struct{})
			c.reading = nextDone
		} else {
			c.reading = nil
		}
	} else {
		c.reading = nil
	}
	c.mu.Unlock()
	close(done)
	if nextDone != nil {
		go c.runRead(WithCacheRefreshReason(nextCtx, CacheRefreshEvent), nextGen, nextInv, nextDone)
	}
}
