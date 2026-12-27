package modelpool

import (
	"sync"
	"time"
)

// Default pool tuning. These mirror the node warm-ACP pool's guardrails.
const (
	DefaultIdleTTL     = 120 * time.Second
	DefaultMaxRequests = 50
	DefaultMaxWorkers  = 3
	DefaultStopGrace   = 2 * time.Second
)

// Worker is the process-level worker a Pool schedules. The node owns the concrete process/RPC engine and implements
// this narrow port; the pool owns only selection, rotation, cooldown and eviction generations.
type Worker interface {
	// WarmKey is the full start key the worker was launched with.
	WarmKey() WarmKey
	// Alive reports whether the worker process is still serving.
	Alive() bool
	// Requests is the number of turns served since the worker started.
	Requests() int
	// AddRequest increments the served-turn counter.
	AddRequest()
	// SnapshotDynamicCommands returns slash commands learned after start.
	SnapshotDynamicCommands() []string
	// Destroy tears the worker down (idempotent).
	Destroy()
}

// Option configures a Pool at construction.
type Option func(*Pool)

// WithIdleTTL sets the idle eviction delay.
func WithIdleTTL(d time.Duration) Option {
	return func(p *Pool) { p.idleTTL = d }
}

// WithMaxRequests sets the per-worker rotation threshold.
func WithMaxRequests(n int) Option {
	return func(p *Pool) { p.maxRequests = n }
}

// WithMaxWorkers sets the maximum coexisting process slots.
func WithMaxWorkers(n int) Option {
	return func(p *Pool) { p.maxWorkers = n }
}

// WithStopGrace sets the teardown grace period.
func WithStopGrace(d time.Duration) Option {
	return func(p *Pool) { p.stopGrace = d }
}

// WithOnIdleEvict registers a callback invoked after an idle worker is destroyed by its TTL.
func WithOnIdleEvict(fn func()) Option {
	return func(p *Pool) { p.onIdleEvict = fn }
}

// slot is one process key's place in the pool.
type slot struct {
	worker     Worker
	busy       bool
	acquireGen uint64
	idleTimer  *time.Timer
	idleGen    uint64
	lastUsed   uint64
}

// Pool is the warm-worker scheduling state machine: one slot per process key, LRU eviction of idle victims,
// busy rejection (callers fall back to cold), request-count rotation, and generation-guarded idle eviction.
//
// The zero value is not usable; construct with NewPool. All exported methods are safe for concurrent use.
type Pool struct {
	mu            sync.Mutex
	closed        bool
	slots         map[ProcKey]*slot
	gen           uint64 // source of slot idle generations and LRU ticks
	unsupported   map[string][32]byte
	knownCommands map[string]map[string]struct{} // per launcher dynamic slash commands

	idleTTL     time.Duration
	maxRequests int
	maxWorkers  int
	stopGrace   time.Duration
	onIdleEvict func()
}

// NewPool builds an empty pool with the default guardrails.
func NewPool(opts ...Option) *Pool {
	p := &Pool{
		slots:         map[ProcKey]*slot{},
		unsupported:   map[string][32]byte{},
		knownCommands: map[string]map[string]struct{}{},
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Lock takes the pool mutex. Tests and node-side extensions use it to coordinate multi-step reads.
func (p *Pool) Lock() { p.mu.Lock() }

// Unlock releases the pool mutex.
func (p *Pool) Unlock() { p.mu.Unlock() }

// SetIdleTTL overrides the idle eviction delay (tests).
func (p *Pool) SetIdleTTL(d time.Duration) { p.mu.Lock(); p.idleTTL = d; p.mu.Unlock() }

// SetMaxRequests overrides the rotation threshold (tests).
func (p *Pool) SetMaxRequests(n int) { p.mu.Lock(); p.maxRequests = n; p.mu.Unlock() }

// SetMaxWorkers overrides the slot cap (tests).
func (p *Pool) SetMaxWorkers(n int) { p.mu.Lock(); p.maxWorkers = n; p.mu.Unlock() }

// SetStopGrace overrides the teardown grace (tests).
func (p *Pool) SetStopGrace(d time.Duration) { p.mu.Lock(); p.stopGrace = d; p.mu.Unlock() }

// SetOnIdleEvict installs the idle-eviction callback (tests).
func (p *Pool) SetOnIdleEvict(fn func()) { p.mu.Lock(); p.onIdleEvict = fn; p.mu.Unlock() }

func (p *Pool) ttl() time.Duration {
	if p.idleTTL > 0 {
		return p.idleTTL
	}
	return DefaultIdleTTL
}

func (p *Pool) maxReq() int {
	if p.maxRequests > 0 {
		return p.maxRequests
	}
	return DefaultMaxRequests
}

func (p *Pool) maxProcs() int {
	if p.maxWorkers > 0 {
		return p.maxWorkers
	}
	return DefaultMaxWorkers
}

func (p *Pool) grace() time.Duration {
	if p.stopGrace > 0 {
		return p.stopGrace
	}
	return DefaultStopGrace
}

// Grace exposes the configured teardown grace.
func (p *Pool) Grace() time.Duration { return p.grace() }

// Close destroys every worker, idle or serving a turn.
func (p *Pool) Close() {
	p.mu.Lock()
	p.closed = true
	var workers []Worker
	for k, s := range p.slots {
		s.stopIdleTimerLocked()
		if s.worker != nil {
			workers = append(workers, s.worker)
		}
		delete(p.slots, k)
	}
	p.mu.Unlock()

	for _, w := range workers {
		w.Destroy()
	}
}

func (s *slot) stopIdleTimerLocked() {
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
}

// IsUnsupported reports whether a launcher was marked unsupported.
func (p *Pool) IsUnsupported(launcherKey string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.unsupported[launcherKey]
	return ok
}

// StillUnsupported checks a cached verdict without holding the pool lock during shell or disk I/O.
func (p *Pool) StillUnsupported(launcherKey string, fingerprint func() [32]byte) bool {
	p.mu.Lock()
	previous, ok := p.unsupported[launcherKey]
	p.mu.Unlock()
	if !ok {
		return false
	}
	if previous == fingerprint() {
		return true
	}
	p.mu.Lock()
	if p.unsupported[launcherKey] == previous {
		delete(p.unsupported, launcherKey)
	}
	p.mu.Unlock()
	return false
}

func (p *Pool) MarkUnsupported(launcherKey string, binary [32]byte) {
	if binary == [32]byte{} {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.unsupported[launcherKey] = binary
}

// RecordCommands merges dynamic slash commands learned for a launcher.
func (p *Pool) RecordCommands(launcherKey string, cmds []string) {
	if len(cmds) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	set := p.knownCommands[launcherKey]
	if set == nil {
		set = map[string]struct{}{}
		p.knownCommands[launcherKey] = set
	}
	for _, c := range cmds {
		if norm := NormalizeSlashCommandName(c); norm != "" {
			set[norm] = struct{}{}
		}
	}
}

// Acquire reserves key's process slot. See the package documentation for the full decision table.
//
// acquired is false when the caller must run cold. reused is the live worker to serve with when one is available;
// toDestroy is a worker the caller destroys outside the lock (stale replacement or LRU victim); gen identifies this
// acquisition for SetActive and Release so stale callers cannot interfere across profile drains and re-acquisitions.
func (p *Pool) Acquire(key WarmKey, prompt string) (reused Worker, toDestroy Worker, gen uint64, acquired bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	proc := key.Proc()
	if _, unsupported := p.unsupported[proc.LauncherKey()]; p.closed || unsupported {
		return nil, nil, 0, false
	}
	if PromptMatchesSlashCommand(prompt, p.stage1CommandsLocked(proc.LauncherKey())) {
		return nil, nil, 0, false
	}
	sl := p.slots[proc]
	if sl == nil {
		if len(p.slots) >= p.maxProcs() {
			victimKey, victim := p.lruIdleLocked()
			if victim == nil {
				return nil, nil, 0, false
			}
			victim.stopIdleTimerLocked()
			delete(p.slots, victimKey)
			toDestroy = victim.worker
		}
		sl = &slot{}
		p.slots[proc] = sl
	} else if sl.busy {
		return nil, nil, 0, false
	}
	sl.busy = true
	sl.stopIdleTimerLocked()
	p.gen++
	gen = p.gen
	sl.acquireGen = gen
	sl.idleGen = gen
	sl.lastUsed = gen
	if w := sl.worker; w != nil {
		if w.WarmKey() == key && w.Alive() && w.Requests() < p.maxReq() {
			return w, toDestroy, gen, true
		}
		sl.worker = nil
		toDestroy = w
	}
	return nil, toDestroy, gen, true
}

// lruIdleLocked is the idle slot used least recently, or nil when every slot is busy.
func (p *Pool) lruIdleLocked() (ProcKey, *slot) {
	var (
		bestKey ProcKey
		best    *slot
	)
	for k, s := range p.slots {
		if s.busy {
			continue
		}
		if best == nil || s.lastUsed < best.lastUsed {
			bestKey, best = k, s
		}
	}
	return bestKey, best
}

func (p *Pool) stage1CommandsLocked(launcherKey string) map[string]struct{} {
	cmds := make(map[string]struct{}, len(BuiltinSlashCommands)+len(p.knownCommands[launcherKey]))
	for _, c := range BuiltinSlashCommands {
		cmds[c] = struct{}{}
	}
	for c := range p.knownCommands[launcherKey] {
		cmds[c] = struct{}{}
	}
	for k, s := range p.slots {
		if k.LauncherKey() != launcherKey || s.worker == nil {
			continue
		}
		for _, c := range s.worker.SnapshotDynamicCommands() {
			cmds[c] = struct{}{}
		}
	}
	return cmds
}

// SetActive records w as the worker of key's held slot for acquisition gen. False when the pool closed
// or key's slot was evicted or reassigned to another acquisition meanwhile.
func (p *Pool) SetActive(key ProcKey, gen uint64, w Worker) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || gen == 0 {
		return false
	}
	s := p.slots[key]
	if s == nil || !s.busy || s.acquireGen != gen || (s.worker != nil && s.worker != w) {
		return false
	}
	s.worker = w
	return true
}

// Release finishes key's acquired slot for acquisition gen. When keep is true the worker is retained idle (or rotated
// at the request cap) and its eviction timer is armed. When keep is false the slot is freed and w destroyed.
func (p *Pool) Release(key ProcKey, gen uint64, w Worker, keep bool, countRequest bool) {
	var destroyW Worker

	p.mu.Lock()
	sl := p.slots[key]
	if sl != nil && (!sl.busy || sl.acquireGen != gen || (sl.worker != nil && sl.worker != w)) {
		if w != nil && sl.worker != w {
			destroyW = w
		}
		p.mu.Unlock()
		if destroyW != nil {
			destroyW.Destroy()
		}
		return
	}
	if sl != nil {
		sl.busy = false
		sl.acquireGen = 0
	}
	switch {
	case !keep || w == nil || p.closed || sl == nil || !w.Alive():
		destroyW = w
		if sl != nil {
			p.dropSlotLocked(key, sl)
		}
	default:
		if countRequest {
			w.AddRequest()
		}
		if w.Requests() >= p.maxReq() {
			destroyW = w
			p.dropSlotLocked(key, sl)
			break
		}
		sl.worker = w
		p.gen++
		idleGen := p.gen
		sl.idleGen = idleGen
		sl.lastUsed = idleGen
		sl.idleTimer = time.AfterFunc(p.ttl(), func() {
			p.EvictIfIdle(key, idleGen)
		})
	}
	p.mu.Unlock()

	if destroyW != nil {
		destroyW.Destroy()
	}
}

func (p *Pool) dropSlotLocked(key ProcKey, sl *slot) {
	sl.stopIdleTimerLocked()
	sl.worker = nil
	if p.slots[key] == sl {
		delete(p.slots, key)
	}
}

// EvictIfIdle evicts key's slot only when it still carries generation gen and is idle with a live worker.
func (p *Pool) EvictIfIdle(key ProcKey, gen uint64) {
	p.mu.Lock()
	sl := p.slots[key]
	if p.closed || sl == nil || sl.busy || sl.worker == nil || sl.idleGen != gen {
		p.mu.Unlock()
		return
	}
	w := sl.worker
	sl.idleTimer = nil
	p.dropSlotLocked(key, sl)
	cb := p.onIdleEvict
	p.mu.Unlock()

	w.Destroy()
	if cb != nil {
		cb()
	}
}

// StopProfile drops and destroys every slot whose launcher scope matches scope (profile drain).
func (p *Pool) StopProfile(scope string) {
	p.mu.Lock()
	var workers []Worker
	for key, sl := range p.slots {
		if key.LauncherKey() == scope {
			if sl.worker != nil {
				workers = append(workers, sl.worker)
			}
			p.dropSlotLocked(key, sl)
		}
	}
	p.mu.Unlock()
	for _, w := range workers {
		w.Destroy()
	}
}

// SoleWorkerLocked is SoleWorker for callers that already hold the pool mutex via Lock.
func (p *Pool) SoleWorkerLocked() Worker {
	var newest *slot
	for _, s := range p.slots {
		if s.worker == nil {
			continue
		}
		if newest == nil || s.lastUsed > newest.lastUsed {
			newest = s
		}
	}
	if newest == nil {
		return nil
	}
	return newest.worker
}

// SoleWorker returns the worker of the most recently used slot, or nil when the pool has no worker.
func (p *Pool) SoleWorker() Worker {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.SoleWorkerLocked()
}

// WorkerForLauncherLocked is WorkerForLauncher for callers that already hold the pool mutex.
func (p *Pool) WorkerForLauncherLocked(launcherKey string) Worker {
	var newest *slot
	for k, s := range p.slots {
		if k.LauncherKey() != launcherKey || s.worker == nil {
			continue
		}
		if newest == nil || s.lastUsed > newest.lastUsed {
			newest = s
		}
	}
	if newest == nil {
		return nil
	}
	return newest.worker
}

// WorkerForLauncher returns the most recently used live worker whose process key launcher matches launcherKey.
func (p *Pool) WorkerForLauncher(launcherKey string) Worker {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.WorkerForLauncherLocked(launcherKey)
}

// WorkersByLauncher returns each launcher's most recently used live worker (test inspection).
func (p *Pool) WorkersByLauncher() map[string]Worker {
	p.mu.Lock()
	defer p.mu.Unlock()
	best := map[string]*slot{}
	for k, s := range p.slots {
		if s.worker == nil {
			continue
		}
		lk := k.LauncherKey()
		if prev := best[lk]; prev == nil || s.lastUsed > prev.lastUsed {
			best[lk] = s
		}
	}
	out := make(map[string]Worker, len(best))
	for lk, s := range best {
		out[lk] = s.worker
	}
	return out
}

// SlotCount returns the number of slots currently held.
func (p *Pool) SlotCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.slots)
}
