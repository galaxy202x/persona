package fleetinventory

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// EnvDirectionTreeBGThrottle disables background direction-tree and session-projection
// throttling when set to "0", "false", "off", or "no" (enabled by default).
const EnvDirectionTreeBGThrottle = "PERSONA_DIRECTION_TREE_BG_THROTTLE"

const (
	bgDeletionCacheTTL       = 15 * time.Second
	treeBurstQuietWindow     = 10 * time.Second
	treeMaxDeferral          = 15 * time.Second
	treePressureFloorDelay   = 8 * time.Second
	sessionPublishCoalesce   = 1500 * time.Millisecond
	sessionPublishPressure   = 4 * time.Second
	hostPressureSampleWindow = time.Second
	poolPressureUtilPercent  = 75
	hostLoadPressureFactor   = 1.5
	hostIOFullPressureFloor  = 5.0
	bgFNVOffset64            = 14695981039346656037
	bgFNVPrime64             = 1099511628211
)

var treeBackoffSteps = [...]time.Duration{
	2 * time.Second,
	3 * time.Second,
	4 * time.Second,
	8 * time.Second,
	treeMaxDeferral,
}

type bgDeletionTTLKey struct{}
type bgFakeClockKey struct{}

// BGThrottleEnabled reports whether background direction-tree and session-projection
// throttling is active. It defaults to true so operators can revert immediately via
// PERSONA_DIRECTION_TREE_BG_THROTTLE=0.
func BGThrottleEnabled() bool {
	return bgThrottleEnabledFrom(os.Getenv(EnvDirectionTreeBGThrottle))
}

func bgThrottleEnabledFrom(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

// BackgroundContext marks ctx for the database background pool when throttling is enabled.
func BackgroundContext(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if !BGThrottleEnabled() {
		return ctx
	}
	return db.Background(ctx)
}

// BackgroundDeletionContext marks ctx for the database background pool and enables
// the extended deletion-ledger TTL for background sweeps.
func BackgroundDeletionContext(ctx context.Context) context.Context {
	ctx = BackgroundContext(ctx)
	if !BGThrottleEnabled() {
		return ctx
	}
	return context.WithValue(ctx, bgDeletionTTLKey{}, true)
}

// DeletionReadContext routes bare context.Background() deletion-ledger reads to the
// background DB pool while leaving explicit foreground request contexts untouched.
func DeletionReadContext(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if !BGThrottleEnabled() {
		return ctx
	}
	if ctx == context.Background() {
		return db.Background(ctx)
	}
	return ctx
}

// DeletionCacheTTL returns the deletion-ledger cache TTL for ctx: extended for tagged
// background sweeps and unchanged for foreground or unmarked callers.
func DeletionCacheTTL(ctx context.Context, base time.Duration) time.Duration {
	if !BGThrottleEnabled() || ctx == nil {
		return base
	}
	if ok, _ := ctx.Value(bgDeletionTTLKey{}).(bool); ok && bgDeletionCacheTTL > base {
		return bgDeletionCacheTTL
	}
	return base
}

// LookupDeletedByOrigin resolves ids from an already-loaded deletion ledger by each id's
// origin machine (falling back to primary) without issuing database queries.
func LookupDeletedByOrigin[T any](
	rows map[string]T,
	primary string,
	ids []string,
	far map[string]string,
	lookup func(map[string]T, string, string) (T, bool),
) map[string]T {
	out := make(map[string]T)
	if len(rows) == 0 || len(ids) == 0 {
		return out
	}
	for _, id := range ids {
		machine := primary
		if origin := far[id]; origin != "" {
			machine = origin
		}
		if row, ok := lookup(rows, machine, id); ok {
			out[id] = row
		}
	}
	return out
}

// CachedDeletedByOrigin resolves deleted conversations from the write-through snapshot
// cache when throttling is enabled, falling back to the caller's DB path on error or disable.
func CachedDeletedByOrigin[T any](
	ctx context.Context,
	snapshot func(context.Context) (map[string]T, error),
	primary string,
	ids []string,
	far map[string]string,
	lookup func(map[string]T, string, string) (T, bool),
) (map[string]T, bool) {
	if !BGThrottleEnabled() {
		return nil, false
	}
	rows, err := snapshot(ctx)
	if err != nil {
		return nil, false
	}
	return LookupDeletedByOrigin(rows, primary, ids, far, lookup), true
}

// DirectionTreeMaxBuilds bounds rebuild attempts per call: background syncs build at most
// once per timer fire (coalescing newer changes into the next scheduled tick), while
// foreground user reads keep base attempts to return fresh data.
func DirectionTreeMaxBuilds(ctx context.Context, base int) int {
	if base <= 1 || !BGThrottleEnabled() || ctx == nil {
		return base
	}
	if ok, _ := ctx.Value(bgFakeClockKey{}).(bool); ok {
		return base
	}
	if db.PoolRoleFromContext(ctx) == db.PoolBackground {
		return 1
	}
	return base
}

// DirectionTreeGate computes adaptive background debounce intervals with bounded
// deferral and automatic pressure backoff. Its zero value is ready for use.
type DirectionTreeGate struct {
	mu              sync.Mutex
	now             func() time.Time
	enabled         func() bool
	lastSyncAt      time.Time
	firstPendingAt  time.Time
	streak          int
	priorityPending bool
	armedDelay      time.Duration
	pressure        pressureCache
}

type pressureCache struct {
	mu       sync.Mutex
	at       time.Time
	stressed bool
}

func (c *pressureCache) sample(store any) bool {
	if !BGThrottleEnabled() {
		return false
	}
	now := time.Now()
	c.mu.Lock()
	if !c.at.IsZero() && now.Sub(c.at) < hostPressureSampleWindow {
		stressed := c.stressed
		c.mu.Unlock()
		return stressed
	}
	c.mu.Unlock()
	stressed := StorePressure(store)
	c.mu.Lock()
	c.at = now
	c.stressed = stressed
	c.mu.Unlock()
	return stressed
}

// NewDirectionTreeGate creates a gate with optional clock and toggle overrides for tests.
func NewDirectionTreeGate(now func() time.Time, enabled func() bool) *DirectionTreeGate {
	return &DirectionTreeGate{now: now, enabled: enabled}
}

func (g *DirectionTreeGate) clock() time.Time {
	if g != nil && g.now != nil {
		return g.now()
	}
	return time.Now()
}

func (g *DirectionTreeGate) isEnabled() bool {
	if g != nil && g.enabled != nil {
		return g.enabled()
	}
	return BGThrottleEnabled()
}

// MarkPriority resets burst backoff and marks the next direction-tree sync as high priority
// (task mutations, deletions, due/wake deadlines, direction changes) so it runs at base delay.
func (g *DirectionTreeGate) MarkPriority() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.priorityPending = true
	g.streak = 0
	g.firstPendingAt = time.Time{}
	g.mu.Unlock()
}

// NextDelay returns the debounce delay for the next background direction-tree rebuild.
// High-priority business triggers always keep base (<=1s) and bypass burst/pressure backoff.
// Pure session-list bursts step through 2s -> 3s -> 4s -> 8s -> 15s (or jump to >=8s under
// pressure) while capping total deferral from the first pending change to treeMaxDeferral.
func (g *DirectionTreeGate) NextDelay(base time.Duration, pressured bool) time.Duration {
	if g == nil || !g.isEnabled() {
		return base
	}
	now := g.clock()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.priorityPending {
		g.armedDelay = base
		return base
	}
	if g.firstPendingAt.IsZero() {
		g.firstPendingAt = now
	}
	if !g.lastSyncAt.IsZero() && now.Sub(g.lastSyncAt) >= treeBurstQuietWindow {
		g.streak = 0
	}
	delay := base
	if g.streak > 0 {
		idx := g.streak - 1
		if idx >= len(treeBackoffSteps) {
			idx = len(treeBackoffSteps) - 1
		}
		delay = treeBackoffSteps[idx]
		if delay < base {
			delay = base
		}
	}
	if pressured {
		if delay < treePressureFloorDelay {
			delay = treePressureFloorDelay
		}
		if g.streak >= 2 && delay < treeMaxDeferral {
			delay = treeMaxDeferral
		}
	}
	maxCap := treeMaxDeferral
	if maxCap < base {
		maxCap = base
	}
	if elapsed := now.Sub(g.firstPendingAt); elapsed > 0 {
		if remaining := maxCap - elapsed; remaining < delay {
			delay = remaining
		}
	}
	if delay < base {
		delay = base
	}
	g.armedDelay = delay
	return delay
}

// MarkSyncDone records completion of one background sync and advances the burst streak
// for session-driven rebuilds while clearing any pending high-priority flag.
func (g *DirectionTreeGate) MarkSyncDone() {
	if g == nil {
		return
	}
	now := g.clock()
	g.mu.Lock()
	if g.priorityPending {
		g.priorityPending = false
		g.streak = 0
	} else if !g.lastSyncAt.IsZero() && now.Sub(g.lastSyncAt) >= treeBurstQuietWindow {
		g.streak = 1
	} else {
		g.streak++
		if g.streak > len(treeBackoffSteps) {
			g.streak = len(treeBackoffSteps)
		}
	}
	g.lastSyncAt = now
	g.firstPendingAt = time.Time{}
	g.armedDelay = 0
	g.mu.Unlock()
}

var directionTreeGates sync.Map // *sync.Mutex -> *DirectionTreeGate

func directionTreeGateFor(key *sync.Mutex) *DirectionTreeGate {
	if v, ok := directionTreeGates.Load(key); ok {
		return v.(*DirectionTreeGate)
	}
	gate := &DirectionTreeGate{}
	actual, _ := directionTreeGates.LoadOrStore(key, gate)
	return actual.(*DirectionTreeGate)
}

// PrepareDirectionTreeSoonLocked keeps the reason with the call under the tree lock.
// Session updates, view invalidations, progress and periodic reports preserve backoff.
// A concurrent notification cannot consume the priority of a task or direction change.
func PrepareDirectionTreeSoonLocked(key *sync.Mutex, base time.Duration, timer **time.Timer, armed, priority bool) {
	if priority {
		PromoteDirectionTreeLocked(key, base, timer, armed)
	}
}

// PromoteDirectionTreeLocked resets adaptive backoff for a high-priority business trigger
// (todo mutation, conversation deletion, due/wake timer) and immediately shortens any
// already-armed long-backoff timer back to base (<=1s). Caller must hold b.mu.
func PromoteDirectionTreeLocked(key *sync.Mutex, base time.Duration, timer **time.Timer, armed bool) {
	if key == nil || !BGThrottleEnabled() {
		return
	}
	g := directionTreeGateFor(key)
	g.mu.Lock()
	g.priorityPending = true
	g.streak = 0
	g.firstPendingAt = time.Time{}
	shorten := armed && timer != nil && *timer != nil && g.armedDelay > base
	if shorten {
		g.armedDelay = base
	}
	g.mu.Unlock()
	if shorten && (*timer).Stop() {
		(*timer).Reset(base)
	}
}

// DirectionTreeSyncDone advances the burst streak after a background direction-tree sync.
func DirectionTreeSyncDone(ctx context.Context, key *sync.Mutex) {
	if key == nil || ctx == nil || !BGThrottleEnabled() {
		return
	}
	if db.PoolRoleFromContext(ctx) != db.PoolBackground {
		return
	}
	directionTreeGateFor(key).MarkSyncDone()
}

// ResetBGThrottle releases per-service throttle state and stops pending coalesced publish timers.
func ResetBGThrottle(treeKey, fleetKey *sync.Mutex) {
	if treeKey != nil {
		directionTreeGates.Delete(treeKey)
		treeSessionFilters.Delete(treeKey)
	}
	StopSessionPublish(fleetKey)
}

// StopDirectionTreeTimers stops pending direction-tree timers, waits for running syncs,
// and releases both direction-tree and session-publish throttle state for shutdown.
func StopDirectionTreeTimers(
	treeKey, fleetKey *sync.Mutex,
	mu *sync.Mutex,
	timer **time.Timer,
	armed *bool,
	runs *sync.WaitGroup,
	wakeTimer **time.Timer,
	wake *time.Time,
) {
	mu.Lock()
	if *timer != nil && (*timer).Stop() {
		runs.Done()
		*armed = false
	}
	*timer = nil
	if *wakeTimer != nil {
		(*wakeTimer).Stop()
	}
	*wakeTimer, *wake = nil, time.Time{}
	mu.Unlock()
	runs.Wait()
	ResetBGThrottle(treeKey, fleetKey)
}

// BeginDirectionTreeSync enters the single-flight busy section for a direction-tree sync
// and returns the deferred release callback that reschedules if another change arrived.
func BeginDirectionTreeSync(mu *sync.Mutex, armed, busy, pending *bool, rescheduleLocked func()) (func(), bool) {
	mu.Lock()
	*armed = false
	if *busy {
		*pending = true
		mu.Unlock()
		return nil, false
	}
	*busy = true
	mu.Unlock()
	return func() {
		mu.Lock()
		*busy = false
		if *pending {
			*pending = false
			rescheduleLocked()
		}
		mu.Unlock()
	}, true
}

// ArmDirectionTreeTimer arms either the injected test clock or a real timer with adaptive
// background debounce, deriving the sync context from runCtx with db.Background tagging.
func ArmDirectionTreeTimer(
	key *sync.Mutex,
	base time.Duration,
	store any,
	runCtx context.Context,
	after func(time.Duration, func()),
	runs *sync.WaitGroup,
	setTimer func(*time.Timer),
	clearTimer func(),
	syncFn func(context.Context),
) {
	if after != nil {
		after(base, func() {
			if runCtx != nil && runCtx.Err() != nil {
				return
			}
			syncFn(context.WithValue(BackgroundDeletionContext(runCtx), bgFakeClockKey{}, true))
		})
		return
	}
	delay := base
	if key != nil && BGThrottleEnabled() {
		g := directionTreeGateFor(key)
		g.mu.Lock()
		priority := g.priorityPending
		g.mu.Unlock()
		pressured := false
		if !priority {
			pressured = g.pressure.sample(store)
		}
		delay = g.NextDelay(base, pressured)
	}
	runs.Add(1)
	setTimer(time.AfterFunc(delay, func() {
		defer runs.Done()
		clearTimer()
		if runCtx != nil && runCtx.Err() != nil {
			return
		}
		syncFn(BackgroundDeletionContext(runCtx))
	}))
}

type poolStatsReader interface {
	PoolStats() db.PoolStatsReport
}

// StorePressure reports whether database pools or host CPU/IO are under pressure.
func StorePressure(store any) bool {
	if !BGThrottleEnabled() {
		return false
	}
	if reader, ok := store.(poolStatsReader); ok {
		if PoolReportPressured(reader.PoolStats()) {
			return true
		}
	}
	return sampleHostPressure()
}

// PoolReportPressured evaluates a DB pool snapshot for foreground or background contention.
func PoolReportPressured(rep db.PoolStatsReport) bool {
	for _, p := range rep.Pools {
		if p.Role != db.PoolForeground.String() && p.Role != db.PoolBackground.String() && p.Role != "" {
			continue
		}
		if p.Waiting > 0 {
			return true
		}
		if p.MaxConns > 0 && int(p.Acquired)*100 >= int(p.MaxConns)*poolPressureUtilPercent {
			return true
		}
	}
	return false
}

var hostPressureCache struct {
	mu       sync.Mutex
	at       time.Time
	stressed bool
}

func sampleHostPressure() bool {
	now := time.Now()
	hostPressureCache.mu.Lock()
	if !hostPressureCache.at.IsZero() && now.Sub(hostPressureCache.at) < hostPressureSampleWindow {
		stressed := hostPressureCache.stressed
		hostPressureCache.mu.Unlock()
		return stressed
	}
	hostPressureCache.mu.Unlock()

	stressed := readHostPressureFiles("/proc/loadavg", "/proc/pressure/io", runtime.NumCPU())
	hostPressureCache.mu.Lock()
	hostPressureCache.at = now
	hostPressureCache.stressed = stressed
	hostPressureCache.mu.Unlock()
	return stressed
}

func readHostPressureFiles(loadPath, ioPath string, cores int) bool {
	if cores <= 0 {
		cores = 1
	}
	if raw, err := os.ReadFile(loadPath); err == nil {
		if fields := strings.Fields(string(raw)); len(fields) > 0 {
			if load1, err := strconv.ParseFloat(fields[0], 64); err == nil && load1 >= float64(cores)*hostLoadPressureFactor {
				return true
			}
		}
	}
	if raw, err := os.ReadFile(ioPath); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			kind, rest, ok := strings.Cut(line, " ")
			if !ok || kind != "full" {
				continue
			}
			for _, field := range strings.Fields(rest) {
				name, value, ok := strings.Cut(field, "=")
				if !ok || name != "avg10" {
					continue
				}
				if full10, err := strconv.ParseFloat(value, 64); err == nil && full10 >= hostIOFullPressureFloor {
					return true
				}
			}
		}
	}
	return false
}

// SessionPublishGate coalesces rapid streaming-progress session-list publications per
// machine while letting structural, state-edge, and explicit updates publish immediately.
type SessionPublishGate struct {
	mu       sync.Mutex
	runs     sync.WaitGroup
	stopped  bool
	now      func() time.Time
	enabled  func() bool
	after    func(time.Duration, func()) *time.Timer
	machines map[string]*sessionMachinePublish
	pressure pressureCache
}

type sessionMachinePublish struct {
	arrivals      uint64
	seenArrival   uint64
	lastDigest    uint64
	hasDigest     bool
	lastPublishAt time.Time
	timer         *time.Timer
	pendingFn     func()
}

// NewSessionPublishGate creates a publish coalescer with optional test hooks.
func NewSessionPublishGate(now func() time.Time, enabled func() bool, after func(time.Duration, func()) *time.Timer) *SessionPublishGate {
	return &SessionPublishGate{now: now, enabled: enabled, after: after}
}

func (g *SessionPublishGate) clock() time.Time {
	if g != nil && g.now != nil {
		return g.now()
	}
	return time.Now()
}

func (g *SessionPublishGate) isEnabled() bool {
	if g != nil && g.enabled != nil {
		return g.enabled()
	}
	return BGThrottleEnabled()
}

func (g *SessionPublishGate) machineLocked(machine string) *sessionMachinePublish {
	if g.machines == nil {
		g.machines = map[string]*sessionMachinePublish{}
	}
	st := g.machines[machine]
	if st == nil {
		st = &sessionMachinePublish{}
		g.machines[machine] = st
	}
	return st
}

// NoteArrival marks that machine received a new raw session list from its node.
func (g *SessionPublishGate) NoteArrival(machine string) {
	if g == nil || machine == "" {
		return
	}
	g.mu.Lock()
	if !g.stopped {
		g.machineLocked(machine).arrivals++
	}
	g.mu.Unlock()
}

// Invalidate clears cached publish state for machine so the next publish runs immediately.
func (g *SessionPublishGate) Invalidate(machine string) {
	if g == nil || machine == "" {
		return
	}
	g.mu.Lock()
	if st := g.machines[machine]; st != nil {
		if st.timer != nil {
			if st.timer.Stop() {
				g.runs.Done()
			}
			st.timer = nil
		}
		st.pendingFn = nil
		st.hasDigest = false
		st.lastPublishAt = time.Time{}
	}
	g.mu.Unlock()
}

// Stop cancels all pending trailing publish timers and waits for in-flight callbacks.
func (g *SessionPublishGate) Stop() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.stopped = true
	for _, st := range g.machines {
		if st.timer != nil {
			if st.timer.Stop() {
				g.runs.Done()
			}
			st.timer = nil
		}
		st.pendingFn = nil
	}
	clear(g.machines)
	g.mu.Unlock()
	g.runs.Wait()
}

// TrySchedule returns true when publish should run immediately, or arms a single
// trailing timer invoking onTrailing and returns false when coalescing a streaming burst.
func (g *SessionPublishGate) TrySchedule(machine string, digest uint64, hasStructuralSnapshot bool, pressured bool, runCtx context.Context, onTrailing func()) bool {
	if runCtx != nil && runCtx.Err() != nil {
		return false
	}
	if g == nil || machine == "" || !g.isEnabled() {
		return true
	}
	now := g.clock()
	window := sessionPublishCoalesce
	if pressured {
		window = sessionPublishPressure
	}
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return false
	}
	st := g.machineLocked(machine)
	fromNode := st.arrivals != st.seenArrival
	st.seenArrival = st.arrivals
	immediate := !fromNode || !hasStructuralSnapshot || !st.hasDigest || st.lastDigest != digest || st.lastPublishAt.IsZero() || now.Sub(st.lastPublishAt) >= window
	if immediate {
		if st.timer != nil {
			if st.timer.Stop() {
				g.runs.Done()
			}
			st.timer = nil
		}
		st.pendingFn = nil
		st.lastDigest = digest
		st.hasDigest = hasStructuralSnapshot
		st.lastPublishAt = now
		g.mu.Unlock()
		return true
	}
	st.pendingFn = onTrailing
	if st.timer != nil {
		g.mu.Unlock()
		return false
	}
	remaining := window - now.Sub(st.lastPublishAt)
	if remaining < 50*time.Millisecond {
		remaining = 50 * time.Millisecond
	}
	g.runs.Add(1)
	fire := func() {
		defer g.runs.Done()
		g.mu.Lock()
		cur := g.machines[machine]
		if g.stopped || cur != st {
			g.mu.Unlock()
			return
		}
		fn := cur.pendingFn
		cur.pendingFn = nil
		cur.timer = nil
		if runCtx != nil && runCtx.Err() != nil {
			g.mu.Unlock()
			return
		}
		cur.lastPublishAt = time.Time{}
		g.mu.Unlock()
		if fn != nil {
			fn()
		}
	}
	if g.after != nil {
		st.timer = g.after(remaining, fire)
	} else {
		st.timer = time.AfterFunc(remaining, fire)
	}
	g.mu.Unlock()
	return false
}

// Schedule runs publish immediately for explicit calls, structural/state changes, or
// once the coalesce window has elapsed; rapid pure-streaming node updates within the
// coalesce window share one trailing publish timer.
func (g *SessionPublishGate) Schedule(machine string, digest uint64, hasStructuralSnapshot bool, pressured bool, runCtx context.Context, publish func()) {
	if publish == nil {
		return
	}
	if g.TrySchedule(machine, digest, hasStructuralSnapshot, pressured, runCtx, publish) {
		publish()
	}
}

var sessionPublishGates sync.Map // *sync.Mutex -> *SessionPublishGate

func sessionPublishGateFor(key *sync.Mutex) *SessionPublishGate {
	if v, ok := sessionPublishGates.Load(key); ok {
		return v.(*SessionPublishGate)
	}
	gate := &SessionPublishGate{}
	actual, _ := sessionPublishGates.LoadOrStore(key, gate)
	return actual.(*SessionPublishGate)
}

// NoteSessionListArrival marks a raw node list update for key/machine.
func NoteSessionListArrival(key *sync.Mutex, machine string) {
	if key != nil && BGThrottleEnabled() {
		sessionPublishGateFor(key).NoteArrival(machine)
	}
}

// InvalidateSessionPublish forces immediate publication for key/machine on the next call.
func InvalidateSessionPublish(key *sync.Mutex, machine string) {
	if key != nil {
		sessionPublishGateFor(key).Invalidate(machine)
	}
}

// StopSessionPublish cancels pending coalesced publish timers and clears state for key.
func StopSessionPublish(key *sync.Mutex) {
	if key == nil {
		return
	}
	if v, ok := sessionPublishGates.LoadAndDelete(key); ok {
		v.(*SessionPublishGate).Stop()
	}
}

// ScheduleSessionPublish runs publish immediately or coalesces streaming bursts for key/machine.
func ScheduleSessionPublish(key *sync.Mutex, machine string, digest uint64, hasStructuralSnapshot bool, store any, runCtx context.Context, publish func()) {
	if key == nil || !BGThrottleEnabled() {
		publish()
		return
	}
	g := sessionPublishGateFor(key)
	g.Schedule(machine, digest, hasStructuralSnapshot, g.pressure.sample(store), runCtx, publish)
}

// DigestBuilder accumulates an order-independent structural signature for a session map
// combined with ambient publish counters, with zero heap allocations.
type DigestBuilder struct {
	xor   uint64
	sum   uint64
	count uint64
}

// AddSession folds one session's non-streaming structural fields into the digest.
func (d *DigestBuilder) AddSession(id, status, launcher, permMode, lastText string, activeFlags uint64) {
	var h uint64 = bgFNVOffset64
	h = bgFNVStr(h, id)
	h = bgFNVStr(h, status)
	h = bgFNVStr(h, launcher)
	h = bgFNVStr(h, permMode)
	h = bgFNVU64(h, activeFlags)
	if status != "working" {
		h = bgFNVStr(h, lastText)
	}
	d.xor ^= h
	d.sum += h
	d.count++
}

// Finish combines the session fold with ambient counters into one 64-bit digest.
func (d *DigestBuilder) Finish(connNano int64, archiveMark, todosGen uint64, interactions, held int) uint64 {
	var h uint64 = bgFNVOffset64
	h = bgFNVU64(h, d.count)
	h = bgFNVU64(h, d.xor)
	h = bgFNVU64(h, d.sum)
	h = bgFNVU64(h, uint64(connNano))
	h = bgFNVU64(h, archiveMark)
	h = bgFNVU64(h, todosGen)
	h = bgFNVU64(h, uint64(interactions))
	h = bgFNVU64(h, uint64(held))
	return h
}

// DigestSessionMap computes a zero-allocation structural signature over prev combined
// with ambient counters so streaming-only working updates share one digest.
func DigestSessionMap[P any](
	prev map[string]P,
	connNano int64,
	archiveMark, todosGen uint64,
	interactions, held int,
	fold func(*DigestBuilder, string, P),
) uint64 {
	var d DigestBuilder
	for id, p := range prev {
		fold(&d, id, p)
	}
	return d.Finish(connNano, archiveMark, todosGen, interactions, held)
}

// TryLockedSessionPublish snapshots prev under mu, computes its structural digest,
// releases mu, and reports whether the caller should publish now or let onTrailing run later.
func TryLockedSessionPublish[P any](
	mu *sync.Mutex,
	machine string,
	prev func() (map[string]P, int64, int),
	archiveMark, todosGen uint64,
	store any,
	runCtx context.Context,
	fold func(*DigestBuilder, string, P),
	onTrailing func(),
) bool {
	if mu == nil || !BGThrottleEnabled() {
		return true
	}
	mu.Lock()
	rows, connNano, held := prev()
	digest := DigestSessionMap(rows, connNano, archiveMark, todosGen, 0, held, fold)
	mu.Unlock()
	g := sessionPublishGateFor(mu)
	return g.TrySchedule(machine, digest, true, g.pressure.sample(store), runCtx, onTrailing)
}

// ScheduleLockedSessionPublish snapshots prev under mu, computes its structural digest,
// releases mu, and schedules publish through the per-service coalescing gate.
func ScheduleLockedSessionPublish[P any](
	mu *sync.Mutex,
	machine string,
	prev func() (map[string]P, int64, int),
	archiveMark, todosGen uint64,
	store any,
	runCtx context.Context,
	fold func(*DigestBuilder, string, P),
	publish func(),
) {
	if publish == nil {
		return
	}
	if TryLockedSessionPublish(mu, machine, prev, archiveMark, todosGen, store, runCtx, fold, publish) {
		publish()
	}
}

// PackBoolFlags packs up to 64 booleans into a compact bitmask for DigestBuilder.
func PackBoolFlags(flags ...bool) uint64 {
	var bits uint64
	for i, f := range flags {
		if f && i < 64 {
			bits |= 1 << uint(i)
		}
	}
	return bits
}

func bgFNVStr(h uint64, s string) uint64 {
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= bgFNVPrime64
	}
	h ^= 0xff
	h *= bgFNVPrime64
	return h
}

func bgFNVU64(h uint64, v uint64) uint64 {
	for range 8 {
		h ^= v & 0xff
		h *= bgFNVPrime64
		v >>= 8
	}
	return h
}

func bgFNVBool(h uint64, b bool) uint64 {
	if b {
		h ^= 1
	} else {
		h ^= 0
	}
	return h * bgFNVPrime64
}

func bgFNVTime(h uint64, t time.Time) uint64 {
	if t.IsZero() {
		return bgFNVU64(h, 0)
	}
	return bgFNVU64(h, uint64(t.UnixNano()))
}

type bgTreeSessionDigest struct {
	count int
	xor   uint64
	sum   uint64
}

type bgTreeSessionFilter struct {
	mu      sync.Mutex
	digests map[string]bgTreeSessionDigest
}

var treeSessionFilters sync.Map // *sync.Mutex -> *bgTreeSessionFilter

func treeSessionFilterFor(key *sync.Mutex) *bgTreeSessionFilter {
	if v, ok := treeSessionFilters.Load(key); ok {
		return v.(*bgTreeSessionFilter)
	}
	f := &bgTreeSessionFilter{}
	actual, _ := treeSessionFilters.LoadOrStore(key, f)
	return actual.(*bgTreeSessionFilter)
}

// TreeSessionsChanged suppresses redundant direction-tree invalidations when a machine's
// session list changes only in streaming-progress fields while working (Rev, LastText,
// UpdatedAt, ContextTokens, ContextWindow, OutputTokens). Every tree-relevant field
// (including Subagents, Workflows, Work, and non-working UpdatedAt) invalidates
// immediately. An empty list clears the cached digest and returns true.
func TreeSessionsChanged(key *sync.Mutex, machine string, list []proto.Session) bool {
	if key == nil || machine == "" || !BGThrottleEnabled() {
		return true
	}
	f := treeSessionFilterFor(key)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(list) == 0 {
		delete(f.digests, machine)
		return true
	}
	next := bgTreeSessionDigest{count: len(list)}
	for i := range list {
		h := hashBGTreeSession(&list[i])
		next.xor ^= h
		next.sum += h
	}
	if f.digests == nil {
		f.digests = map[string]bgTreeSessionDigest{}
	}
	prev, ok := f.digests[machine]
	f.digests[machine] = next
	return !ok || prev != next
}

func hashBGTreeSession(s *proto.Session) uint64 {
	var h uint64 = bgFNVOffset64
	h = bgFNVStr(h, s.SessionID)
	h = bgFNVStr(h, s.ParentSessionID)
	h = bgFNVStr(h, s.RootSessionID)
	h = bgFNVStr(h, s.MachineID)
	h = bgFNVStr(h, s.Agent)
	h = bgFNVStr(h, s.Launcher)
	h = bgFNVStr(h, s.Title)
	h = bgFNVStr(h, s.State)
	h = bgFNVStr(h, s.Status)
	h = bgFNVStr(h, s.Cwd)
	h = bgFNVStr(h, s.WorkspaceCwd)
	h = bgFNVStr(h, s.RepoRoot)
	h = bgFNVStr(h, s.Worktree)
	h = bgFNVStr(h, s.Branch)
	h = bgFNVStr(h, s.Space)
	h = bgFNVStr(h, s.Origin)
	h = bgFNVStr(h, s.OriginRef)
	h = bgFNVStr(h, s.TurnError)
	h = bgFNVStr(h, s.TurnErrorKind)
	h = bgFNVStr(h, s.TurnErrorCode)
	h = bgFNVStr(h, s.StartError)
	h = bgFNVStr(h, s.StartErrorCode)
	h = bgFNVStr(h, s.Asks)
	h = bgFNVBool(h, s.Assistant)
	h = bgFNVBool(h, s.Archived)
	h = bgFNVBool(h, s.IsDeleted())
	h = bgFNVBool(h, s.IsSubagent)
	h = bgFNVBool(h, s.Starting)
	h = bgFNVBool(h, s.Quiet)
	h = bgFNVBool(h, s.BackgroundWorking)
	h = bgFNVBool(h, s.BackgroundWaiting)
	h = bgFNVBool(h, s.AwaitsReply)
	h = bgFNVBool(h, s.UnseenResult)
	h = bgFNVBool(h, s.LogicalPlaceholder)
	h = bgFNVU64(h, uint64(s.PendingInteractions))
	h = bgFNVU64(h, uint64(s.BlockingBackgroundCount()))
	h = bgFNVTime(h, s.StateSince)
	h = bgFNVBool(h, s.TurnErrorResetsAt != nil)
	if s.TurnErrorResetsAt != nil {
		h = bgFNVTime(h, *s.TurnErrorResetsAt)
	}
	ch := s.Children()
	h = bgFNVU64(h, uint64(ch.Total))
	h = bgFNVU64(h, uint64(ch.Working))
	h = bgFNVU64(h, uint64(ch.NeedsYou))
	aliases := s.Aliases()
	h = bgFNVU64(h, uint64(len(aliases)))
	for _, a := range aliases {
		h = bgFNVStr(h, a)
	}
	h = bgFNVU64(h, uint64(len(s.Workflows)))
	for i := range s.Workflows {
		h = bgFNVBool(h, s.Workflows[i].Running)
		h = bgFNVStr(h, string(s.Workflows[i].Status))
	}
	h = bgFNVU64(h, uint64(len(s.Subagents)))
	for i := range s.Subagents {
		h = bgFNVStr(h, s.Subagents[i].ID)
		h = bgFNVStr(h, s.Subagents[i].ParentID)
		h = bgFNVStr(h, s.Subagents[i].SessionID)
		h = bgFNVStr(h, s.Subagents[i].Description)
		h = bgFNVStr(h, s.Subagents[i].Type)
		h = bgFNVBool(h, s.Subagents[i].Running)
	}
	h = bgFNVBool(h, s.Work != nil)
	if w := s.Work; w != nil {
		if raw, err := json.Marshal(w); err == nil {
			h = bgFNVU64(h, uint64(len(raw)))
			for _, b := range raw {
				h ^= uint64(b)
				h *= bgFNVPrime64
			}
		} else {
			h = bgFNVStr(h, string(w.Phase))
			h = bgFNVStr(h, w.On)
			h = bgFNVStr(h, w.Wait)
			h = bgFNVU64(h, uint64(w.Running))
			h = bgFNVU64(h, uint64(w.NeedsYou))
			h = bgFNVU64(h, uint64(w.Failed))
			h = bgFNVU64(h, uint64(w.DoneRecent))
			h = bgFNVTime(h, w.ResetsAt)
			h = bgFNVTime(h, w.WakeAt)
		}
	}
	if s.State != proto.StateWorking && s.Status != proto.StatusWorking && !s.UpdatedAt.IsZero() {
		h = bgFNVU64(h, uint64(s.UpdatedAt.Unix()))
	}
	h ^= h >> 30
	h *= 0xbf58476d1ce4e5b9
	h ^= h >> 27
	h *= 0x94d049bb133111eb
	h ^= h >> 31
	return h
}
