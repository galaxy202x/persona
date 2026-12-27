package knowledge

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/heavydisk"
)

// Entry counts are scanned like disk use: a request gets the latest completed snapshot in O(1) and never repeats a
// scan that is already running. The first snapshot starts in the background; until it completes, KBStats says so
// explicitly because its numeric fields still have their zero values and zero must not be mistaken for a real count.
// Once ready, in-process refreshes are driven by Store.CountsVersion(). For external changes on POSIX filesystems,
// a lightweight periodic 8-directory stat check detects direct child additions, removals, and renames within
// kbStatsCountsEvery, while kbStatsCountsMaxAge caps steady-state snapshot age so external in-place edits to nested
// files (such as <kind>/<id>/meta.json) and ReadOnly instances sharing a directory still converge with bounded delay.
const (
	// kbStatsCountsEvery is how often an unchanged entry-count snapshot checks the top-level kind directories
	// for external direct-child additions, removals, or renames.
	kbStatsCountsEvery = time.Minute
	// kbStatsCountsMaxAge caps how long a completed snapshot is reused without a full recount, bounding
	// staleness from external in-place edits to nested metadata files and ReadOnly shared-directory observers.
	kbStatsCountsMaxAge = 30 * time.Minute
	// kbStatsCountsRetry is the cooldown before retrying a failed count scan.
	kbStatsCountsRetry = 30 * time.Second
	// kbStatsCountsBusyRetry is the shorter cooldown when another archive step holds the heavy-disk lock.
	kbStatsCountsBusyRetry = time.Second
	// kbStatsCountsMaxYield caps cumulative backpressure deferral per scan. It is shorter than the disk walk's cap:
	// the overview's count should become available soon even while the user keeps browsing the knowledge base.
	kbStatsCountsMaxYield = 15 * time.Second
)

var kbCountedKinds = [8]string{
	kb.KindProject, kb.KindTopic, kb.KindChat, kb.KindPerson,
	kb.KindDoc, kb.KindMeeting, kb.KindEvent, kb.KindRecording,
}

type kbDirStamp struct {
	exists  bool
	modUnix int64
	err     bool
}

type kbKindDirsStamp [8]kbDirStamp

func (a kbKindDirsStamp) matches(b kbKindDirsStamp) bool {
	for i := range a {
		if a[i].err || b[i].err || a[i] != b[i] {
			return false
		}
	}
	return true
}

func readKBKindDirsStamp(dir string) kbKindDirsStamp {
	var st kbKindDirsStamp
	for i, kind := range kbCountedKinds {
		info, err := os.Stat(filepath.Join(dir, kind))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			st[i].err = true
			continue
		}
		st[i] = kbDirStamp{exists: true, modUnix: info.ModTime().UnixNano()}
	}
	return st
}

// kbCountsSnapshot holds the latest completed entry counts. mu is held only for O(1) reads and state transitions,
// never while scanning the store.
type kbCountsSnapshot struct {
	mu         sync.Mutex
	store      *kb.Store
	dir        string // the data directory counted
	at         time.Time
	checkedAt  time.Time
	version    uint64
	dirStamp   kbKindDirsStamp
	counts     assistantwire.KBEntryCounts
	ready      bool
	refreshing bool
	lastFailed time.Time
	lastBusy   time.Time
	cancel     context.CancelFunc
	done       chan struct{}

	// Optional test hooks; nil/0 in production.
	measureFn func(context.Context, *kb.Engine, func(context.Context) error) (map[string]int, error)
	nowFn     func() time.Time
	maxYield  time.Duration
}

func (u *kbCountsSnapshot) dirtyLocked(store *kb.Store, now time.Time) bool {
	if store == nil || u.store != store || u.dir != store.Dir || u.at.IsZero() || !u.ready {
		return true
	}
	if store.CountsVersion() != u.version {
		return true
	}
	return now.Sub(u.at) >= kbStatsCountsMaxAge || now.Before(u.at)
}

func (u *kbCountsSnapshot) dirCheckDueLocked(now time.Time) bool {
	return u.checkedAt.IsZero() || now.Sub(u.checkedAt) >= kbStatsCountsEvery || now.Before(u.checkedAt)
}

func (u *kbCountsSnapshot) coolingLocked(now time.Time) bool {
	if !u.lastFailed.IsZero() && !now.Before(u.lastFailed) && now.Sub(u.lastFailed) < kbStatsCountsRetry {
		return true
	}
	return !u.lastBusy.IsZero() && !now.Before(u.lastBusy) && now.Sub(u.lastBusy) < kbStatsCountsBusyRetry
}

// snapshot returns the latest completed counts and whether a refresh or steady-state directory check is due.
// ready false means no completed count exists for store.Dir yet; the returned numeric fields are zero in that case.
func (u *kbCountsSnapshot) snapshot(store *kb.Store, now time.Time) (counts assistantwire.KBEntryCounts, ready, needRefresh bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if store != nil && u.dir == store.Dir && u.ready {
		counts, ready = u.counts, true
	}
	needRefresh = !u.refreshing && !u.coolingLocked(now) && (u.dirtyLocked(store, now) || u.dirCheckDueLocked(now))
	return counts, ready, needRefresh
}

// stop cancels any in-flight count scan and waits for it to exit.
func (u *kbCountsSnapshot) stop() {
	u.mu.Lock()
	cancel, done := u.cancel, u.done
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// waitRefresh returns the completion channel of any currently running refresh, or nil if idle (tests).
func (u *kbCountsSnapshot) waitRefresh() <-chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.done
}

// maybeRefreshKBCounts starts at most one background count scan when the snapshot is missing, a count-affecting
// store mutation occurred, or a periodic top-level directory stat detects external filesystem changes. It never
// blocks the caller on a full scan and returns the in-flight completion channel (or nil when no refresh is needed).
func (c *Component) maybeRefreshKBCounts(parent context.Context, e *kb.Engine, now time.Time) <-chan struct{} {
	if e == nil || e.Store == nil {
		return nil
	}
	store := e.Store
	u := &c.kbCounts
	u.mu.Lock()
	if u.refreshing {
		done := u.done
		u.mu.Unlock()
		return done
	}
	if u.coolingLocked(now) {
		u.mu.Unlock()
		return nil
	}
	dirty := u.dirtyLocked(store, now)
	dirCheckDue := !dirty && u.dirCheckDueLocked(now)
	if !dirty && !dirCheckDue {
		u.mu.Unlock()
		return nil
	}
	if dirCheckDue {
		savedDir := u.dir
		savedVer := u.version
		savedDirStamp := u.dirStamp
		u.mu.Unlock()

		curDirStamp := readKBKindDirsStamp(savedDir)

		u.mu.Lock()
		if u.refreshing {
			done := u.done
			u.mu.Unlock()
			return done
		}
		if u.coolingLocked(now) {
			u.mu.Unlock()
			return nil
		}
		if !u.dirtyLocked(store, now) && u.version == savedVer && savedDirStamp.matches(curDirStamp) {
			u.checkedAt = now
			u.mu.Unlock()
			return nil
		}
	}
	if parent == nil {
		parent = context.Background()
	}
	rctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	u.refreshing = true
	u.cancel = cancel
	u.done = done
	measureFn, nowFn, maxYield := u.measureFn, u.nowFn, u.maxYield
	if maxYield <= 0 {
		maxYield = kbStatsCountsMaxYield
	}
	u.mu.Unlock()

	go c.runKBCountsRefresh(rctx, e, done, cancel, measureFn, nowFn, maxYield)
	return done
}

// maybeRefreshKBStats starts both snapshots. A disk scan waits for an in-flight count scan before taking the
// heavy-disk lock (kb_stats.go), so the two do not make each other defer; the request itself never waits.
func (c *Component) maybeRefreshKBStats(parent context.Context, e *kb.Engine, now time.Time) {
	c.maybeRefreshKBCounts(parent, e, now)
	c.maybeRefreshKBDisk(parent, e, now)
}

func (c *Component) runKBCountsRefresh(
	ctx context.Context,
	e *kb.Engine,
	done chan struct{},
	cancel context.CancelFunc,
	measureFn func(context.Context, *kb.Engine, func(context.Context) error) (map[string]int, error),
	nowFn func() time.Time,
	maxYield time.Duration,
) {
	u := &c.kbCounts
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

	yield := c.kbStatsYield(ctx, e, maxYield)
	if err := yield(ctx); err != nil {
		return
	}
	// Counting reads metadata and may stat every chat: it takes the same heavy-disk lock as the other archive-wide
	// steps and gives it back while yielding to foreground activity.
	session, ok := c.beginHeavyDisk(ctx, e, kbHeavyCountsStats, false)
	if !ok {
		if ctx.Err() == nil {
			deferredAt := time.Now()
			if nowFn != nil {
				deferredAt = nowFn()
			}
			u.mu.Lock()
			u.lastBusy = deferredAt
			u.mu.Unlock()
		}
		return
	}
	defer session.End()
	wctx := heavydisk.WithSession(ctx, session)
	// Capture the store's count version and kind-directory mtimes before scanning so any mutation
	// landing concurrently during the scan leaves the snapshot dirty for the next refresh.
	startVer := e.Store.CountsVersion()
	startDirStamp := readKBKindDirsStamp(e.Store.Dir)
	var (
		raw map[string]int
		err error
	)
	if measureFn != nil {
		raw, err = measureFn(wctx, e, yield)
	} else {
		raw, err = e.EntryCountsWithYield(wctx, yield)
	}
	countedAt := time.Now()
	if nowFn != nil {
		countedAt = nowFn()
	}
	if errors.Is(err, heavydisk.ErrBusy) {
		c.heavyDisk.yield(c.kbLogf(), kbHeavyCountsStats, "lock_held")
		u.mu.Lock()
		u.lastBusy = countedAt
		u.mu.Unlock()
		return
	}
	if err != nil {
		if ctx.Err() == nil {
			if c.host != nil {
				c.host.Logf("kb: stats: counting entries: %v", err)
			}
			u.mu.Lock()
			u.lastFailed = countedAt
			u.mu.Unlock()
		}
		return
	}
	n := func(kind string) int { return raw[kind] }
	counts := assistantwire.KBEntryCounts{
		Projects: n(kb.KindProject), Topics: n(kb.KindTopic), Chats: n(kb.KindChat),
		People: n(kb.KindPerson), Docs: n(kb.KindDoc), Meetings: n(kb.KindMeeting), Events: n(kb.KindEvent),
		Recordings: n(kb.KindRecording),
	}
	counts.Total = counts.Projects + counts.Topics + counts.Chats + counts.People + counts.Docs +
		counts.Meetings + counts.Events + counts.Recordings
	u.mu.Lock()
	u.store = e.Store
	u.dir = e.Store.Dir
	u.at = countedAt
	u.checkedAt = countedAt
	u.version = startVer
	u.dirStamp = startDirStamp
	u.counts = counts
	u.ready = true
	u.lastFailed = time.Time{}
	u.lastBusy = time.Time{}
	u.mu.Unlock()
}
