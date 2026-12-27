package knowledge

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

// The knowledge base at a glance (docs/assistant/knowledge.md "App API", hub feature kb_stats): GET /api/v1/kb/stats,
// for the Overview. The counts are the lists' own (Engine.List, in memory); the disk use is refreshed asynchronously
// by a backpressure-gated background goroutine at most every kbStatsDiskEvery so HTTP requests always return the
// latest snapshot in O(1) and never block on a full directory walk; the index's state is its manifest's.

const (
	// kbStatsDiskEvery is how long a measure of the data directory's size is used again.
	kbStatsDiskEvery = 10 * time.Minute
	// kbStatsDiskRetry is the cooldown before retrying a failed background disk walk.
	kbStatsDiskRetry = 30 * time.Second
	// kbStatsDiskMaxYield caps cumulative backpressure deferral per background disk walk so continuous foreground
	// activity cannot starve disk measurement indefinitely.
	kbStatsDiskMaxYield = 3 * time.Minute
)

// kbDiskUse holds the latest completed disk-use snapshot (kb.Store.DiskUseWithYield). mu is held only for O(1)
// snapshot reads and state transitions, never while walking the filesystem.
type kbDiskUse struct {
	mu           sync.Mutex
	dir          string // the data directory measured
	at           time.Time
	files, index int64
	refreshing   bool
	lastFailed   time.Time
	cancel       context.CancelFunc
	done         chan struct{}

	// Optional test hooks; nil/0 in production.
	measureFn func(context.Context, *kb.Store, func(context.Context) error) (int64, int64, error)
	nowFn     func() time.Time
	maxYield  time.Duration
}

func (u *kbDiskUse) staleLocked(dir string, now time.Time) bool {
	if u.dir != dir || u.at.IsZero() {
		return true
	}
	return now.Sub(u.at) >= kbStatsDiskEvery || now.Before(u.at)
}

func (u *kbDiskUse) coolingLocked(now time.Time) bool {
	return !u.lastFailed.IsZero() && !now.Before(u.lastFailed) && now.Sub(u.lastFailed) < kbStatsDiskRetry
}

// snapshot returns the latest completed measurement for dir in O(1) and reports whether a background refresh is due.
// On cold start (before the first walk finishes), it returns a zero KBDiskUse without blocking.
func (u *kbDiskUse) snapshot(dir string, now time.Time) (snap assistantwire.KBDiskUse, needRefresh bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.dir == dir && !u.at.IsZero() {
		snap = assistantwire.KBDiskUse{Bytes: u.files, IndexBytes: u.index, MeasuredAt: u.at.UTC()}
	}
	needRefresh = u.staleLocked(dir, now) && !u.refreshing && !u.coolingLocked(now)
	return snap, needRefresh
}

// stop cancels any in-flight background disk measurement and waits for it to exit.
func (u *kbDiskUse) stop() {
	u.mu.Lock()
	cancel := u.cancel
	done := u.done
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// waitRefresh returns the completion channel of any currently running refresh, or nil if idle (tests).
func (u *kbDiskUse) waitRefresh() <-chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.done
}

// maybeRefreshKBDisk starts at most one backpressure-gated background disk walk when the snapshot is missing or stale.
// It never blocks the caller and returns the in-flight completion channel (or nil when no refresh is needed).
func (c *Component) maybeRefreshKBDisk(parent context.Context, e *kb.Engine, now time.Time) <-chan struct{} {
	if e == nil || e.Store == nil {
		return nil
	}
	u := &c.kbDisk
	u.mu.Lock()
	if u.refreshing {
		done := u.done
		u.mu.Unlock()
		return done
	}
	if !u.staleLocked(e.Store.Dir, now) || u.coolingLocked(now) {
		u.mu.Unlock()
		return nil
	}
	if parent == nil {
		parent = context.Background()
	}
	rctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	u.refreshing = true
	u.cancel = cancel
	u.done = done
	measureFn := u.measureFn
	nowFn := u.nowFn
	maxYield := u.maxYield
	if maxYield <= 0 {
		maxYield = kbStatsDiskMaxYield
	}
	u.mu.Unlock()

	go c.runKBDiskRefresh(rctx, e, done, cancel, measureFn, nowFn, maxYield)
	return done
}

func (c *Component) runKBDiskRefresh(
	ctx context.Context,
	e *kb.Engine,
	done chan struct{},
	cancel context.CancelFunc,
	measureFn func(context.Context, *kb.Store, func(context.Context) error) (int64, int64, error),
	nowFn func() time.Time,
	maxYield time.Duration,
) {
	u := &c.kbDisk
	defer func() {
		cancel() // release the child of the long-lived loop context even after a normal completion
		u.mu.Lock()
		if u.done == done {
			u.refreshing = false
			u.cancel = nil
			u.done = nil
		}
		u.mu.Unlock()
		close(done)
	}()

	// Let a count scan that started with this stats request finish first. Both steps need the archive's heavy-disk
	// lock; queueing here is cancellation-aware and keeps a cold request from having one scan defer the other.
	if countsDone := c.kbCounts.waitRefresh(); countsDone != nil {
		select {
		case <-countsDone:
		case <-ctx.Done():
			return
		}
	}

	yield := c.kbStatsYield(ctx, e, maxYield)
	if err := yield(ctx); err != nil {
		return
	}
	// The walk reads every directory of the archive: it holds the heavy-disk lock (kb_heavy_disk.go), gives it back
	// while it yields, and is put off for kbStatsDiskRetry when a host tool holds it.
	session, ok := c.beginHeavyDisk(ctx, e, kbHeavyDiskStats, false)
	if !ok {
		if ctx.Err() == nil {
			deferredAt := time.Now()
			if nowFn != nil {
				deferredAt = nowFn()
			}
			u.mu.Lock()
			u.lastFailed = deferredAt
			u.mu.Unlock()
		}
		return
	}
	defer session.End()
	wctx := heavydisk.WithSession(ctx, session)
	var (
		files, index int64
		err          error
	)
	if measureFn != nil {
		files, index, err = measureFn(wctx, e.Store, yield)
	} else {
		files, index, err = e.Store.DiskUseWithYield(wctx, yield)
	}
	measuredAt := time.Now()
	if nowFn != nil {
		measuredAt = nowFn()
	}
	if errors.Is(err, heavydisk.ErrBusy) {
		c.heavyDisk.yield(c.kbLogf(), kbHeavyDiskStats, "lock_held")
		u.mu.Lock()
		u.lastFailed = measuredAt
		u.mu.Unlock()
		return
	}
	if err != nil {
		if ctx.Err() == nil {
			if c.host != nil {
				c.host.Logf("kb: stats: measuring the data directory: %v", err)
			}
			u.mu.Lock()
			u.lastFailed = measuredAt
			u.mu.Unlock()
		}
		return
	}
	u.mu.Lock()
	u.dir = e.Store.Dir
	u.at = measuredAt
	u.files = files
	u.index = index
	u.lastFailed = time.Time{}
	u.mu.Unlock()
}

// kbStats is GET /api/v1/kb/stats' O(1) answer from e. It returns the latest completed count and disk snapshots
// without blocking and schedules a backpressure-gated background refresh for each that is missing or stale.
func (s *Component) kbStats(_ context.Context, e *kb.Engine, now time.Time) (assistantwire.KBStats, error) {
	counts, countsReady, countsDue := s.kbCounts.snapshot(e.Store, now)
	disk, diskDue := s.kbDisk.snapshot(e.Store.Dir, now)
	if countsDue || diskDue {
		s.maybeRefreshKBStats(context.Background(), e, now)
	}
	idx := assistantwire.KBSearchIndex{Ready: e.Store.SearchIndexReady()}
	if at := e.Store.SearchIndexUpdated(); !at.IsZero() {
		idx.UpdatedAt = at.UTC()
	}
	return assistantwire.KBStats{
		Entries: counts, CountsReady: countsReady, CountsPending: !countsReady,
		Disk: disk, Search: idx,
	}, nil
}

// kbStatsRoutes is GET /api/v1/kb/stats, with the other knowledge-base routes' answers while it is off or not open
// (engine).
func (c *Component) kbStatsRoutes(engine func(http.ResponseWriter, *http.Request) *kb.Engine) {
	c.route(assistantwire.KBStatsRoute, func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		out, err := c.kbStats(r.Context(), e, time.Now())
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, out)
	})
}
