package app

import (
	"context"
	"slices"
	"sync"
	"time"
)

func noopRelease() {}

// WriteGate is the narrow pause/resume write-admission contract shared by the
// hub quiescer and push subsystems (Pusher, WebPush, LiveActivity and grading).
//
// The zero value always admits writes, which keeps standalone unit tests and
// store-less setups free of a quiescer. When bound to the hub's writeQuiescer:
//   - Acquire honors contexts already admitted at the outer HTTP quiesce gate
//     (avoiding nested begin while a pause waits for the request to finish).
//   - AcquireOrDefer runs onPaused atomically while the quiescer holds its
//     pause mutex, guaranteeing any deferred state published there is visible
//     to the resume wake pass that follows quiesce.resume().
type WriteGate struct {
	held         func(context.Context) bool
	beginOrDefer func(onPaused func()) bool
	end          func()
}

// NewWriteGate binds a WriteGate to a single underlying quiescer. Nil callbacks
// fall back to always-admitting behavior.
func NewWriteGate(
	held func(context.Context) bool,
	beginOrDefer func(onPaused func()) bool,
	end func(),
) WriteGate {
	return WriteGate{
		held:         held,
		beginOrDefer: beginOrDefer,
		end:          end,
	}
}

// Held reports whether ctx already holds an outer write-quiesce turn.
func (g WriteGate) Held(ctx context.Context) bool {
	return g.held != nil && g.held(ctx)
}

// Acquire admits one non-deferrable write. When ctx already holds a turn it
// returns a no-op release function without re-entering the quiescer.
func (g WriteGate) Acquire(ctx context.Context) (release func(), ok bool) {
	return g.AcquireOrDefer(ctx, nil)
}

// AcquireOrDefer admits one write, or invokes onPaused atomically under the
// quiescer lock when writes are paused. When ctx already holds a turn it
// returns a no-op release function without calling onPaused.
func (g WriteGate) AcquireOrDefer(ctx context.Context, onPaused func()) (release func(), ok bool) {
	if g.Held(ctx) || g.beginOrDefer == nil {
		return noopRelease, true
	}
	if !g.beginOrDefer(onPaused) {
		return nil, false
	}
	if g.end == nil {
		return noopRelease, true
	}
	return g.end, true
}

// EpochFence tracks monotonic per-key generations so deferred or asynchronous
// writes (dead-token forgets, paused dispatches, deferred saves) can verify
// that no revocation or replacement superseded the registration they observed.
//
// EpochFence carries no mutex of its own: callers synchronize it under the
// owning subsystem's existing lock so state mutations and generation bumps
// happen atomically without merging locks across subsystems.
type EpochFence struct {
	epochs map[string]uint64
}

// Current returns key's current generation (0 before its first Advance).
func (f *EpochFence) Current(key string) uint64 {
	if f == nil || f.epochs == nil {
		return 0
	}
	return f.epochs[key]
}

// Advance bumps key's generation and returns the new value.
func (f *EpochFence) Advance(key string) uint64 {
	if f.epochs == nil {
		f.epochs = map[string]uint64{}
	}
	f.epochs[key]++
	return f.epochs[key]
}

// Matches reports whether key is still at expected.
func (f *EpochFence) Matches(key string, expected uint64) bool {
	return f.Current(key) == expected
}

// DeferredForget pairs one dead-token forget target with the registration epoch
// active when the 410 Gone signal arrived.
type DeferredForget[T any] struct {
	target T
	epoch  uint64
}

// NewDeferredForget captures target at epoch.
func NewDeferredForget[T any](target T, epoch uint64) DeferredForget[T] {
	return DeferredForget[T]{target: target, epoch: epoch}
}

// Target returns the captured forget target.
func (f DeferredForget[T]) Target() T { return f.target }

// Epoch returns the registration epoch captured with Target.
func (f DeferredForget[T]) Epoch() uint64 { return f.epoch }

// PendingForgets queues dead-token forgets deferred while writes are paused.
// Callers synchronize it under their own subsystem mutex alongside EpochFence
// so each push subsystem keeps its independent lock boundary.
type PendingForgets[T any] struct {
	items []DeferredForget[T]
}

// AddIfCurrent appends item when key is still at item.Epoch().
func (q *PendingForgets[T]) AddIfCurrent(fence *EpochFence, key string, item DeferredForget[T]) {
	if fence.Matches(key, item.epoch) {
		q.items = append(q.items, item)
	}
}

// Take removes and returns all queued forgets for resume replay.
func (q *PendingForgets[T]) Take() []DeferredForget[T] {
	items := q.items
	q.items = nil
	return items
}

// Prune removes every queued forget matched by drop.
func (q *PendingForgets[T]) Prune(drop func(T) bool) {
	if len(q.items) == 0 {
		return
	}
	q.items = slices.DeleteFunc(q.items, func(f DeferredForget[T]) bool {
		return drop(f.target)
	})
}

type deferredHold struct {
	device string
	epoch  uint64
	asOf   time.Time
	hold   time.Duration
}

// HoldApply persists one Live Activity start hold/lift against durable storage.
type HoldApply func(ctx context.Context, device string, asOf time.Time, hold time.Duration)

// DeferredHolds owns the pause/resume ordering and revocation invalidation
// contract for Live Activity start holds and start claims:
//   - Holds deferred during a snapshot pause replay strictly in FIFO order
//     before any newer hold/lift writes to storage (so an older fleetMaxAge
//     hold cannot land after and overwrite a newer fleetRefresh lift).
//   - Deferred holds drain before any ClaimLiveActivityStart call and before a
//     deferred start claim triggers its post-resume repair wake.
//   - Invalidate drops queued holds for a revoked device and bumps its epoch
//     so an in-flight replay skips stale holds from before revocation.
//
// Lock order is strictly replayMu -> quiesce.mu (via WriteGate) -> mu.
// All fields are unexported; callers keep their own independent subsystem locks.
type DeferredHolds struct {
	replayMu      sync.Mutex
	mu            sync.Mutex
	claimDeferred bool
	queued        []deferredHold
	epochs        EpochFence
}

// Invalidate discards any queued holds for device and advances its epoch so an
// in-flight replay skips stale holds from before revocation or replacement.
func (h *DeferredHolds) Invalidate(device string) {
	if h == nil || device == "" {
		return
	}
	h.mu.Lock()
	h.epochs.Advance(device)
	if len(h.queued) > 0 {
		h.queued = slices.DeleteFunc(h.queued, func(entry deferredHold) bool {
			return entry.device == device
		})
	}
	h.mu.Unlock()
}

// ApplyOrDefer persists one hold/lift after draining any holds deferred during
// a pause, or enqueues it atomically if writes are currently paused.
func (h *DeferredHolds) ApplyOrDefer(
	ctx context.Context,
	gate WriteGate,
	device string,
	asOf time.Time,
	hold time.Duration,
	apply HoldApply,
) {
	if h == nil || apply == nil {
		return
	}
	held := gate.Held(ctx)
	h.mu.Lock()
	epoch := h.epochs.Current(device)
	h.mu.Unlock()

	incoming := deferredHold{device: device, epoch: epoch, asOf: asOf, hold: hold}
	enqueue := func() {
		h.mu.Lock()
		if h.epochs.Matches(incoming.device, incoming.epoch) {
			h.queued = append(h.queued, incoming)
		}
		h.mu.Unlock()
	}

	h.replayMu.Lock()
	for {
		if !h.drainLocked(gate, held, apply) {
			// Writes paused mid-drain. Enqueue incoming atomically under quiesce.mu
			// if still paused; if writes already resumed, loop to drain and apply.
			release, ok := gate.AcquireOrDefer(ctx, enqueue)
			if !ok {
				h.replayMu.Unlock()
				return
			}
			release()
			continue
		}
		release, ok := gate.AcquireOrDefer(ctx, enqueue)
		if !ok {
			h.replayMu.Unlock()
			return
		}
		if !h.epochMatches(device, epoch) {
			h.replayMu.Unlock()
			release()
			return
		}
		// Release replayMu before the caller's apply. apply may re-enter
		// DeferredHolds (an update that lifts a hold reaches ApplyOrDefer), and
		// replayMu is not reentrant. The drain and write-gate admission above
		// keep queued holds ahead of this write.
		h.replayMu.Unlock()
		defer release()
		apply(ctx, device, asOf, hold)
		return
	}
}

// RunClaim drains any deferred holds and acquires a quiesce write turn before
// invoking claim. When writes are paused it records that a start claim was
// deferred so Resume wakes a repair pass only after deferred holds have
// persisted. It returns false when paused before claim could run.
func (h *DeferredHolds) RunClaim(
	gate WriteGate,
	apply HoldApply,
	claim func(),
) bool {
	if h == nil {
		if claim != nil {
			claim()
		}
		return true
	}
	h.replayMu.Lock()
	for !h.drainLocked(gate, false, apply) {
		release, ok := gate.AcquireOrDefer(context.Background(), func() {
			h.mu.Lock()
			h.claimDeferred = true
			h.mu.Unlock()
		})
		if !ok {
			h.replayMu.Unlock()
			return false
		}
		release()
	}
	release, ok := gate.AcquireOrDefer(context.Background(), func() {
		h.mu.Lock()
		h.claimDeferred = true
		h.mu.Unlock()
	})
	if !ok {
		h.replayMu.Unlock()
		return false
	}
	// Release replayMu before claim: the claim can re-enter DeferredHolds, and
	// replayMu is not reentrant. The queue was already drained above.
	h.replayMu.Unlock()
	defer release()
	if claim != nil {
		claim()
	}
	return true
}

// ResumeState describes the deferred work snapshot taken at resume time.
// Callers keep their own scheduling and worker tracking.
func (h *DeferredHolds) Resume(
	gate WriteGate,
	apply HoldApply,
	onRepair func(),
	runAsync func(func()),
) {
	if h == nil {
		return
	}
	h.mu.Lock()
	claimDeferred := h.claimDeferred
	h.claimDeferred = false
	hasHolds := len(h.queued) > 0
	h.mu.Unlock()

	if !hasHolds {
		if claimDeferred && onRepair != nil {
			onRepair()
		}
		return
	}
	work := func() {
		replayed := h.drain(gate, apply)
		if !claimDeferred || onRepair == nil {
			return
		}
		if replayed {
			onRepair()
			return
		}
		// Writes paused again while draining holds; re-arm claimDeferred under
		// quiesce.mu if still paused, or wake repair if already resumed.
		release, ok := gate.AcquireOrDefer(context.Background(), func() {
			h.mu.Lock()
			h.claimDeferred = true
			h.mu.Unlock()
		})
		if ok {
			release()
			onRepair()
		}
	}
	if runAsync != nil {
		runAsync(work)
	} else {
		work()
	}
}

func (h *DeferredHolds) epochMatches(device string, epoch uint64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.epochs.Matches(device, epoch)
}

func (h *DeferredHolds) drain(gate WriteGate, apply HoldApply) bool {
	h.replayMu.Lock()
	defer h.replayMu.Unlock()
	return h.drainLocked(gate, false, apply)
}

func (h *DeferredHolds) drainLocked(gate WriteGate, held bool, apply HoldApply) bool {
	for {
		h.mu.Lock()
		if len(h.queued) == 0 {
			h.mu.Unlock()
			return true
		}
		entry := h.queued[0]
		h.queued = h.queued[1:]
		stale := !h.epochs.Matches(entry.device, entry.epoch)
		h.mu.Unlock()
		if stale {
			continue
		}
		if !h.replayOne(gate, held, entry, apply) {
			return false
		}
	}
}

func (h *DeferredHolds) replayOne(gate WriteGate, held bool, entry deferredHold, apply HoldApply) bool {
	var release func()
	if !held {
		var ok bool
		release, ok = gate.AcquireOrDefer(context.Background(), func() {
			h.mu.Lock()
			if h.epochs.Matches(entry.device, entry.epoch) {
				h.queued = append([]deferredHold{entry}, h.queued...)
			}
			h.mu.Unlock()
		})
		if !ok {
			return false
		}
		defer release()
	}
	if !h.epochMatches(entry.device, entry.epoch) {
		return true
	}
	if apply != nil {
		apply(context.Background(), entry.device, entry.asOf, entry.hold)
	}
	return true
}
