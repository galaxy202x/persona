package stoploss

import (
	"cmp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// FenceOption configures a reconnect stop-loss sync Fence.
type FenceOption func(*Fence)

// WithFenceClock overrides the wall clock used by Fence expiry checks (tests).
func WithFenceClock(fn func() time.Time) FenceOption {
	return func(f *Fence) {
		if fn != nil {
			f.clock = fn
		}
	}
}

// Fence enforces the node-side offline reconnect sync barrier and lock-free stop-loss evaluation.
// Ready() stays open until either an authoritative snapshot is applied (via state.load or ControlLane)
// or MarkLegacyReady() is called for an N-1 Manager without stoploss_sync_v1.
type Fence struct {
	mu          sync.Mutex
	readyInit   sync.Once
	ready       chan struct{}
	readyOnce   sync.Once
	synced      bool
	legacy      atomic.Bool
	rev         int64
	fallbackSeq int64
	cache       atomic.Pointer[cachedSnap]
	clock       func() time.Time
}

func (f *Fence) ensureReady() chan struct{} {
	f.readyInit.Do(func() {
		if f.ready == nil {
			f.ready = make(chan struct{})
		}
	})
	return f.ready
}

// NewFence builds a fresh armed Fence whose Ready() channel blocks until synced or marked legacy.
func NewFence(opts ...FenceOption) *Fence {
	f := &Fence{
		ready: make(chan struct{}),
		clock: func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(f)
		}
	}
	f.cache.Store(&cachedSnap{})
	return f
}

func (f *Fence) now() time.Time {
	if f != nil && f.clock != nil {
		return f.clock().UTC()
	}
	return time.Now().UTC()
}

// Ready returns the barrier channel closed once initial stop-loss state is known.
func (f *Fence) Ready() <-chan struct{} {
	if f == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return f.ensureReady()
}

// IsReady reports whether the reconnect sync barrier has been released.
func (f *Fence) IsReady() bool {
	if f == nil {
		return true
	}
	select {
	case <-f.ensureReady():
		return true
	default:
		return false
	}
}

// IsLegacy reports whether the barrier was released by MarkLegacyReady for an N-1 Manager.
func (f *Fence) IsLegacy() bool {
	return f != nil && f.legacy.Load()
}

// MarkLegacyReady releases the barrier immediately for an N-1 Manager that does not advertise stoploss_sync_v1.
func (f *Fence) MarkLegacyReady() {
	if f == nil {
		return
	}
	f.mu.Lock()
	if !f.synced {
		f.legacy.Store(true)
	}
	f.mu.Unlock()
	ch := f.ensureReady()
	f.readyOnce.Do(func() { close(ch) })
}

// ApplySnapshot monotonically installs snap and releases the reconnect barrier.
// Older revisions are always rejected after initial sync. At the same revision, authoritative snapshots
// (FallbackSeq == 0) cannot be replaced, while a non-authoritative fallback (FallbackSeq > 0) may be
// superseded by a strictly newer fallback correction (higher FallbackSeq) or an authoritative heal (FallbackSeq == 0).
func (f *Fence) ApplySnapshot(snap proto.StopLossSnapshot) (applied bool, rev int64) {
	if f == nil {
		return false, 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	seq := max(snap.FallbackSeq, 0)
	if f.synced {
		if snap.Revision < f.rev {
			return false, f.rev
		}
		if snap.Revision == f.rev {
			if f.fallbackSeq == 0 || (seq != 0 && seq <= f.fallbackSeq) {
				return false, f.rev
			}
		}
	}
	now := f.now()
	curMachine := wireids.MachineID(strings.TrimSpace(string(snap.MachineID)))
	if curMachine == "" {
		if cur := f.cache.Load(); cur != nil {
			curMachine = cur.snap.MachineID
		}
	}
	norm := proto.StopLossSnapshot{
		Revision:    snap.Revision,
		FallbackSeq: seq,
		MachineID:   curMachine,
		Directives:  activeDirectivesAt(snap.Directives, now),
		SyncedAt:    cmp.Or(snap.SyncedAt, now),
	}
	f.rev = norm.Revision
	f.fallbackSeq = seq
	f.synced = true
	f.legacy.Store(false)
	f.cache.Store(&cachedSnap{snap: norm})
	ch := f.ensureReady()
	f.readyOnce.Do(func() { close(ch) })
	return true, f.rev
}

// Revision returns the highest applied stop-loss revision.
func (f *Fence) Revision() int64 {
	if f == nil {
		return 0
	}
	if cur := f.cache.Load(); cur != nil {
		return cur.snap.Revision
	}
	return 0
}

// MachineID returns the Manager-assigned machine identifier received with the snapshot, if any.
func (f *Fence) MachineID() string {
	if f == nil {
		return ""
	}
	if cur := f.cache.Load(); cur != nil {
		return string(cur.snap.MachineID)
	}
	return ""
}

// Snapshot returns a lock-free copy of the currently active directives held by f.
func (f *Fence) Snapshot() proto.StopLossSnapshot {
	if f == nil {
		return proto.StopLossSnapshot{}
	}
	cur := f.cache.Load()
	if cur == nil {
		return proto.StopLossSnapshot{}
	}
	return proto.StopLossSnapshot{
		Revision:    cur.snap.Revision,
		FallbackSeq: cur.snap.FallbackSeq,
		MachineID:   cur.snap.MachineID,
		Directives:  activeDirectivesAt(cur.snap.Directives, f.now()),
		SyncedAt:    cur.snap.SyncedAt,
	}
}

// Evaluate checks target against the active directives in f, defaulting target.Machine to the synced MachineID if unset.
func (f *Fence) Evaluate(target Target) Decision {
	if f == nil {
		return Decision{}
	}
	cur := f.cache.Load()
	if cur == nil || len(cur.snap.Directives) == 0 {
		return Decision{}
	}
	if target.machine == "" && cur.snap.MachineID != "" {
		target.machine = string(cur.snap.MachineID)
	}
	return EvaluateSlice(cur.snap.Directives, target, f.now())
}

// BlocksNewStart reports whether target is blocked from starting or replaying by drain or cancel.
func (f *Fence) BlocksNewStart(target Target) (Decision, bool) {
	dec := f.Evaluate(target)
	return dec, dec.Blocked()
}

// CancelsActive reports whether target matches an active cancel directive (drain returns false).
func (f *Fence) CancelsActive(target Target) (Decision, bool) {
	dec := f.Evaluate(target)
	return dec, dec.CancelsActive()
}
