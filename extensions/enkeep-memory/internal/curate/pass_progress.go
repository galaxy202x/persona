package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/pressure"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// DefaultDailyHeartbeatInterval is the periodic progress heartbeat cadence
	// emitted while a daily pass is active.
	DefaultDailyHeartbeatInterval = 60 * time.Second

	// DefaultStage1ReadTimeout bounds each Stage-1 platform/KB RPC so a slow hub
	// cannot stall a daily pass indefinitely.
	DefaultStage1ReadTimeout = 120 * time.Second

	// DefaultStage1AggregateReadTimeout is the anti-hang ceiling for a full Stage-1
	// Recent scan across all sources. Each KB RPC keeps DefaultStage1ReadTimeout
	// (120s) and HTTP requests keep their 60s timeout; 20m allows legitimately slow
	// multi-source backfills while preventing an unbounded stall.
	DefaultStage1AggregateReadTimeout = 20 * time.Minute

	// DefaultStage1OptionalSourceTimeout is the 10m fallback ceiling for one optional
	// Stage-1 source (e.g., paginated to-dos with per-item hydration); a source may
	// issue many requests and individual HTTP calls already enforce a 60s timeout.
	DefaultStage1OptionalSourceTimeout = 10 * time.Minute

	// stage1MaxConsecutiveTimeouts aborts Stage 1 immediately when consecutive
	// per-unit reads time out rather than waiting the full per-call budget on
	// every remaining item.
	stage1MaxConsecutiveTimeouts = 3

	// dailyYieldStride controls how often long local loops in daily curation
	// check cancellation, pause_background, and host-pressure suspension.
	dailyYieldStride = 256
)

// ErrDailyStage1ReadTimeout reports that Stage-1 platform reads (or Stage-2
// recording version lookup) exceeded their per-call timeout budget. It
// intentionally does NOT wrap context.DeadlineExceeded so callers never confuse
// a per-RPC timeout with parent-context cancellation.
var ErrDailyStage1ReadTimeout = errors.New("daily stage-1 hub read timed out")

type passProgressKey struct{}

// passProgress tracks live stage, monotonic progress counters, and periodic
// content-free heartbeats for a single daily pass. It never logs titles,
// bodies, or names, and never advances checkpoint updated_at unless counters
// genuinely moved forward.
type passProgress struct {
	day      string
	cp       *dailyCheckpoint
	interval time.Duration
	now      func() time.Time
	logf     func(string, ...any)

	mu             sync.Mutex
	stage          string
	stageStarted   time.Time
	unitsDone      int
	unitsTotal     int
	replayed       int64
	recorded       int64
	replayMisses   int64
	items          int64
	lastProgressAt time.Time
	started        bool
	stopped        bool

	stopCh chan struct{}
	doneCh chan struct{}
}

func newPassProgress(day string, cp *dailyCheckpoint, interval time.Duration, now func() time.Time, logf func(string, ...any)) *passProgress {
	if interval <= 0 {
		interval = DefaultDailyHeartbeatInterval
	}
	if now == nil {
		now = time.Now
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	ts := now()
	return &passProgress{
		day:            day,
		cp:             cp,
		interval:       interval,
		now:            now,
		logf:           logf,
		stage:          DailyStageS1,
		stageStarted:   ts,
		lastProgressAt: ts,
		stopCh:         make(chan struct{}),
		doneCh:         make(chan struct{}),
	}
}

func (p *passProgress) Start() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.started || p.stopped {
		p.mu.Unlock()
		return
	}
	p.started = true
	interval := p.interval
	p.mu.Unlock()

	go func() {
		defer close(p.doneCh)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-p.stopCh:
				return
			case <-t.C:
				p.HeartbeatOnce()
			}
		}
	}()
}

func (p *passProgress) Stop() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.stopped = true
	wasStarted := p.started
	close(p.stopCh)
	p.mu.Unlock()
	if wasStarted {
		<-p.doneCh
	}
}

func (p *passProgress) EnterStage(stage string) {
	if p == nil || stage == "" {
		return
	}
	now := p.now()
	p.mu.Lock()
	if p.stage != stage {
		p.stage = stage
		p.stageStarted = now
		p.lastProgressAt = now
	}
	p.mu.Unlock()
}

func (p *passProgress) NoteUnits(done, total int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	advanced := false
	if done > p.unitsDone {
		p.unitsDone = done
		advanced = true
	}
	if total > p.unitsTotal {
		p.unitsTotal = total
		advanced = true
	}
	if advanced {
		p.lastProgressAt = p.now()
	}
	p.mu.Unlock()
}

func (p *passProgress) NoteReplayed(delta int64) {
	if p == nil || delta <= 0 {
		return
	}
	p.mu.Lock()
	p.replayed += delta
	p.lastProgressAt = p.now()
	p.mu.Unlock()
}

func (p *passProgress) NoteRecorded(delta int64) {
	if p == nil || delta <= 0 {
		return
	}
	p.mu.Lock()
	p.recorded += delta
	p.lastProgressAt = p.now()
	p.mu.Unlock()
}

func (p *passProgress) NoteReplayMiss() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.replayMisses++
	p.lastProgressAt = p.now()
	p.mu.Unlock()
}

func (p *passProgress) NoteItems(delta int64) {
	if p == nil || delta <= 0 {
		return
	}
	p.mu.Lock()
	p.items += delta
	p.lastProgressAt = p.now()
	p.mu.Unlock()
}

// HeartbeatOnce emits one content-free heartbeat line and flushes checkpoint
// meta.json ONLY when checkpoint-persisted counters actually moved forward
// since the previous meta write. When nothing advanced, updated_at stays
// untouched so a stall is never masked.
func (p *passProgress) HeartbeatOnce() {
	if p == nil {
		return
	}
	now := p.now()
	p.mu.Lock()
	stage := p.stage
	unitsDone, unitsTotal := p.unitsDone, p.unitsTotal
	replayed, recorded := p.replayed, p.recorded
	replayMisses, items := p.replayMisses, p.items
	sinceProgress := now.Sub(p.lastProgressAt)
	if sinceProgress < 0 {
		sinceProgress = 0
	}
	p.mu.Unlock()

	if p.cp != nil {
		p.cp.flushMetaIfDirty()
	}
	p.logf("daily %s heartbeat: stage=%s units=%d/%d replayed=%d recorded=%d replay_miss=%d items=%d since_progress=%.0fs",
		p.day, stage, unitsDone, unitsTotal, replayed, recorded, replayMisses, items, sinceProgress.Seconds())
}

func withPassProgress(ctx context.Context, p *passProgress) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, passProgressKey{}, p)
}

func passProgressOf(ctx context.Context) *passProgress {
	if ctx == nil {
		return nil
	}
	p, _ := ctx.Value(passProgressKey{}).(*passProgress)
	return p
}

// dailyLoopCheckCtx checks pause_background, host-pressure suspension, and
// context cancellation WITHOUT waiting or releasing St.Lock.
func dailyLoopCheckCtx(ctx context.Context, c *Curator, checkPause bool) error {
	if checkPause && c != nil && c.BackgroundPaused() {
		return ErrBackgroundPaused
	}
	if ctx == nil {
		return nil
	}
	if pressure.Suspended(ctx) {
		return pressure.ErrSuspended
	}
	return ctx.Err()
}

// dailyLoopCheckNow immediately checks pause_background, host-pressure
// suspension, and ctx cancellation without waiting or releasing St.Lock.
func (c *Curator) dailyLoopCheckNow(ctx context.Context, checkPause bool) error {
	return dailyLoopCheckCtx(ctx, c, checkPause)
}

// dailyLoopStep advances a long local loop counter and every dailyYieldStride
// items records progress and checks cancellation, pause_background, and
// host-pressure suspension WITHOUT ever waiting or releasing c.St.Lock().
func (c *Curator) dailyLoopStep(ctx context.Context, checkPause bool, count *int) error {
	*count++
	if *count%dailyYieldStride != 0 {
		return nil
	}
	if p := passProgressOf(ctx); p != nil {
		p.NoteItems(dailyYieldStride)
	}
	return dailyLoopCheckCtx(ctx, c, checkPause)
}

// ---- Unified Stage-1 platform read gateway & timeout tracker ------------------------------------------------------

type stage1ReadBudgetKey struct{}
type stage1UnitScopeKey struct{}

// stage1ReadTracker records every Stage-1 platform read timeout in one
// pass-scoped ledger regardless of whether intermediate helpers swallow errors.
type stage1ReadTracker struct {
	mu           sync.Mutex
	commonErr    error
	unitTimeouts map[string]error
	retryAttempt map[string]error
}

func newStage1ReadTracker() *stage1ReadTracker {
	return &stage1ReadTracker{
		unitTimeouts: map[string]error{},
		retryAttempt: map[string]error{},
	}
}

func (t *stage1ReadTracker) recordCommonTimeout(err error) {
	if t == nil || err == nil {
		return
	}
	t.mu.Lock()
	if t.commonErr == nil {
		t.commonErr = err
	}
	t.mu.Unlock()
}

func (t *stage1ReadTracker) recordUnitTimeout(unitRef string, err error) {
	if t == nil || err == nil {
		return
	}
	if unitRef == "" {
		t.recordCommonTimeout(err)
		return
	}
	t.mu.Lock()
	if t.unitTimeouts[unitRef] == nil {
		t.unitTimeouts[unitRef] = err
	}
	t.retryAttempt[unitRef] = err
	t.mu.Unlock()
}

func (t *stage1ReadTracker) commonTimeoutErr() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.commonErr
}

func (t *stage1ReadTracker) hasUnitTimeout(unitRef string) bool {
	if t == nil || unitRef == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.unitTimeouts[unitRef] != nil
}

func (t *stage1ReadTracker) beginUnitRetry(unitRef string) {
	if t == nil || unitRef == "" {
		return
	}
	t.mu.Lock()
	delete(t.retryAttempt, unitRef)
	t.mu.Unlock()
}

func (t *stage1ReadTracker) hasUnitRetryTimeout(unitRef string) bool {
	if t == nil || unitRef == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.retryAttempt[unitRef] != nil
}

func (t *stage1ReadTracker) resolveUnit(unitRef string) {
	if t == nil || unitRef == "" {
		return
	}
	t.mu.Lock()
	delete(t.unitTimeouts, unitRef)
	delete(t.retryAttempt, unitRef)
	t.mu.Unlock()
}

func (t *stage1ReadTracker) unresolvedErr() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.commonErr != nil {
		return t.commonErr
	}
	for _, err := range t.unitTimeouts {
		if err != nil {
			return err
		}
	}
	return nil
}

type stage1ReadBudget struct {
	day       string
	timeout   time.Duration
	parentCtx context.Context
	tracker   *stage1ReadTracker
}

func withStage1ReadBudget(ctx context.Context, day string, timeout time.Duration) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = DefaultStage1ReadTimeout
	}
	return context.WithValue(ctx, stage1ReadBudgetKey{}, stage1ReadBudget{
		day:       day,
		timeout:   timeout,
		parentCtx: ctx,
		tracker:   newStage1ReadTracker(),
	})
}

func stage1ReadBudgetOf(ctx context.Context) (stage1ReadBudget, bool) {
	if ctx == nil {
		return stage1ReadBudget{}, false
	}
	b, ok := ctx.Value(stage1ReadBudgetKey{}).(stage1ReadBudget)
	return b, ok && b.timeout > 0
}

func stage1TrackerOf(ctx context.Context) *stage1ReadTracker {
	b, ok := stage1ReadBudgetOf(ctx)
	if !ok {
		return nil
	}
	return b.tracker
}

func stage1TrackerErr(ctx context.Context) error {
	return stage1TrackerOf(ctx).unresolvedErr()
}

func withStage1UnitScope(ctx context.Context, unitRef string) context.Context {
	if ctx == nil || unitRef == "" {
		return ctx
	}
	return context.WithValue(ctx, stage1UnitScopeKey{}, unitRef)
}

func stage1UnitScopeOf(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	ref, _ := ctx.Value(stage1UnitScopeKey{}).(string)
	return ref
}

func (c *Curator) stage1ReadTimeout() time.Duration {
	if c != nil && c.Stage1ReadTimeout > 0 {
		return c.Stage1ReadTimeout
	}
	return DefaultStage1ReadTimeout
}

func (c *Curator) dailyHeartbeatInterval() time.Duration {
	if c != nil && c.DailyHeartbeatInterval > 0 {
		return c.DailyHeartbeatInterval
	}
	return DefaultDailyHeartbeatInterval
}

// runStage1Call is the single timeout-enforcing entry point for every Stage-1
// platform/KB/ledger RPC (and Stage-2 recording version lookup). When a call
// times out, it ALWAYS records the timeout in the pass-scoped tracker (even if
// a caller later ignores the error) and returns an error wrapping ONLY
// ErrDailyStage1ReadTimeout (never context.DeadlineExceeded).
func (c *Curator) runStage1Call(ctx context.Context, kind string, alwaysCommon bool, fn func(callCtx context.Context) error) error {
	return c.runStage1CallMode(ctx, kind, alwaysCommon, false, fn)
}

func (c *Curator) runStage1CallMode(ctx context.Context, kind string, alwaysCommon, optional bool, fn func(callCtx context.Context) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	budget, ok := stage1ReadBudgetOf(ctx)
	if !ok {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fn(ctx)
	}
	if budget.parentCtx != nil && budget.parentCtx.Err() != nil {
		return budget.parentCtx.Err()
	}
	timeout := budget.timeout
	if optional {
		timeout = DefaultStage1OptionalSourceTimeout
		if c != nil && c.Stage1OptionalSourceTimeout > 0 {
			timeout = c.Stage1OptionalSourceTimeout
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	err := fn(callCtx)
	elapsed := time.Since(start)

	// Parent cancellation (shutdown, user pause, host-pressure suspension) always
	// takes precedence and is never classified or recorded as a platform timeout.
	if budget.parentCtx != nil && budget.parentCtx.Err() != nil {
		return budget.parentCtx.Err()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ctx.Err()
	}
	if errors.Is(callCtx.Err(), context.DeadlineExceeded) || (err != nil && errors.Is(err, context.DeadlineExceeded)) {
		if optional {
			c.logf("daily %s slow hub call: kind=%s elapsed=%.1fs timeout=true skipped=true", budget.day, kind, elapsed.Seconds())
			if err == nil {
				err = context.DeadlineExceeded
			}
			return err
		}
		c.logf("daily %s slow hub call: kind=%s elapsed=%.1fs timeout=true", budget.day, kind, elapsed.Seconds())
		terr := fmt.Errorf("%w: %s after %.1fs", ErrDailyStage1ReadTimeout, kind, elapsed.Seconds())
		if unitRef := stage1UnitScopeOf(ctx); alwaysCommon || unitRef == "" {
			budget.tracker.recordCommonTimeout(terr)
		} else {
			budget.tracker.recordUnitTimeout(unitRef, terr)
		}
		return terr
	}
	slowThreshold := min(30*time.Second, budget.timeout/2)
	if err == nil && budget.timeout >= 2*time.Second && elapsed >= slowThreshold {
		c.logf("daily %s slow hub call: kind=%s elapsed=%.1fs timeout=false", budget.day, kind, elapsed.Seconds())
	}
	return err
}

// stage1BoundedSource wraps a kbsrc.Source (already storeIO-unlocked when
// appropriate) so every KB read under a Stage-1 budget goes through
// runStage1Call and records timeouts in the pass tracker.
type stage1BoundedSource struct {
	c     *Curator
	inner kbsrc.Source
}

func (s stage1BoundedSource) List(ctx context.Context, kind string) (out []wire.KBEntry, err error) {
	err = s.c.runStage1Call(ctx, "kb.list:"+kind, true, func(callCtx context.Context) error {
		var rerr error
		out, rerr = s.inner.List(callCtx, kind)
		return rerr
	})
	return out, err
}

func (s stage1BoundedSource) Get(ctx context.Context, kind, id string) (out wire.KBDetail, err error) {
	err = s.c.runStage1Call(ctx, "kb.get:"+kind, false, func(callCtx context.Context) error {
		var rerr error
		out, rerr = s.inner.Get(callCtx, kind, id)
		return rerr
	})
	return out, err
}

func (s stage1BoundedSource) Day(ctx context.Context, chat, day string) (out wire.KBDayResult, err error) {
	err = s.c.runStage1Call(ctx, "kb.day", false, func(callCtx context.Context) error {
		var rerr error
		out, rerr = s.inner.Day(callCtx, chat, day)
		return rerr
	})
	return out, err
}

func (c *Curator) runStage1Recent(ctx context.Context, src kbsrc.Source, fn func(context.Context) error) error {
	if u, ok := src.(unlockedSource); ok {
		src = u.inner
	}
	if _, ok := src.(kbsrc.AggregateRecentSource); !ok {
		return c.runStage1Call(ctx, "kb.recent", true, fn)
	}
	budget, ok := stage1ReadBudgetOf(ctx)
	if !ok {
		return fn(ctx)
	}
	checkYield := func(yctx context.Context) error {
		if !isDryRunContext(yctx) && c != nil && c.BackgroundPaused() {
			return ErrBackgroundPaused
		}
		if budget.parentCtx != nil && budget.parentCtx.Err() != nil {
			return budget.parentCtx.Err()
		}
		return yieldStep(yctx)
	}
	aggTimeout := DefaultStage1AggregateReadTimeout
	if c != nil && c.Stage1AggregateReadTimeout > 0 {
		aggTimeout = c.Stage1AggregateReadTimeout
	}
	aggCtx, cancel := context.WithTimeout(ctx, aggTimeout)
	defer cancel()
	aggCtx = kbsrc.WithReadHooks(aggCtx, kbsrc.ReadHooks{
		RunRPC: func(rctx context.Context, kind string, req bool, rfn func(context.Context) error) error {
			return c.runStage1CallMode(rctx, kind, true, !req, rfn)
		},
		CheckYield: checkYield,
		Logf:       func(format string, args ...any) { c.logf("daily "+budget.day+" stage1 read: "+format, args...) },
	})
	start := time.Now()
	err := fn(aggCtx)
	if budget.parentCtx != nil && budget.parentCtx.Err() != nil {
		return budget.parentCtx.Err()
	}
	if !errors.Is(err, ErrBackgroundPaused) && !errors.Is(err, pressure.ErrSuspended) && !errors.Is(err, ErrDailyStage1ReadTimeout) && errors.Is(aggCtx.Err(), context.DeadlineExceeded) {
		elapsed := time.Since(start)
		c.logf("daily %s slow hub call: kind=stage1.recent_aggregate elapsed=%.1fs timeout=true", budget.day, elapsed.Seconds())
		terr := fmt.Errorf("%w: stage1.recent_aggregate after %.1fs", ErrDailyStage1ReadTimeout, elapsed.Seconds())
		budget.tracker.recordCommonTimeout(terr)
		return terr
	}
	return err
}

func (s stage1BoundedSource) Recent(ctx context.Context, since, until time.Time) (out []wire.KBEntry, err error) {
	err = s.c.runStage1Recent(ctx, s.inner, func(rctx context.Context) error {
		var rerr error
		out, rerr = s.inner.Recent(rctx, since, until)
		return rerr
	})
	return out, err
}

func (s stage1BoundedSource) Update(ctx context.Context, p wire.KBUpdateParams) (out map[string]json.RawMessage, err error) {
	return s.inner.Update(ctx, p)
}

func (s stage1BoundedSource) Owner(ctx context.Context) (out wire.KBOwner, err error) {
	err = s.c.runStage1Call(ctx, "kb.owner", true, func(callCtx context.Context) error {
		var rerr error
		out, rerr = s.inner.Owner(callCtx)
		return rerr
	})
	return out, err
}

// kbRecent routes both RecentForKinds (when supported by c.Src) and Recent
// through the unified Stage-1 gateway with storeIO lock release.
func (c *Curator) kbRecent(ctx context.Context, since, until time.Time, kinds []string) ([]wire.KBEntry, error) {
	if len(kinds) > 0 {
		if kr, ok := c.Src.(interface {
			RecentForKinds(context.Context, time.Time, time.Time, []string) ([]wire.KBEntry, error)
		}); ok {
			var entries []wire.KBEntry
			err := c.runStage1Recent(ctx, c.Src, func(rctx context.Context) error {
				var rerr error
				storeIOOf(ctx).do(func() { entries, rerr = kr.RecentForKinds(rctx, since, until, kinds) })
				return rerr
			})
			return entries, err
		}
	}
	return c.src(ctx).Recent(ctx, since, until)
}

// readLedger routes hub ledger queries through the unified Stage-1 gateway with
// storeIO lock release so network waits never hold St.Lock and timeouts are
// always accounted as common-read timeouts.
func (c *Curator) readLedger(ctx context.Context, lr hubapi.LedgerReader, q hubapi.LedgerQuery) ([]hubapi.LedgerEntry, error) {
	var es []hubapi.LedgerEntry
	err := c.runStage1Call(ctx, "hub.ledger", true, func(callCtx context.Context) error {
		var rerr error
		storeIOOf(ctx).do(func() { es, rerr = lr.Ledger(callCtx, q) })
		return rerr
	})
	return es, err
}
