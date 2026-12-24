package main

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// The background passes of the hub program yield to the host's foreground: the central vector index refresh
// (semantic_service.go) and the sync of the picked computers' indexes (remote.go) ask the hub for its pressure
// grade (host.pressure; docs/extensions/extensions.md, "Host pressure: host.pressure") before each pass.
//
//   - L0: nothing changes; the pass runs at its own pace.
//   - L1: the pass slows down and does less. The vector refresh embeds at most l1VecMaxChunks exchanges in batches of
//     at most l1VecBatch with a gap of l1VecGap between batches; the remote sync puts l1SyncGap between computers.
//   - L2: the pass is skipped, and no pass runs again before the hub's retry_after_ms has passed.
//
// The grade is advisory: a hub without host.pressure (Hub.HostPressure reads it as L0 with reason "unsupported"), a
// call that fails and a tier this SDK does not know all run the pass at L0, so background work never stops because
// the grade could not be read. Foreground searches do not go through the pacer.

// How long a pass waits after L2. The hub never asks for less than 5 seconds at L2 and caps retry_after_ms at one
// minute; a longer or missing value is kept within these bounds.
const (
	l2MinWait = 5 * time.Second
	l2MaxWait = time.Hour
)

// What a pass does at L1; tests shrink the vector limits to keep their fixtures small.
const (
	l1VecMaxChunks = 500
	l1VecBatch     = 8
	l1VecGap       = 250 * time.Millisecond
	l1SyncGap      = 2 * time.Second
)

// PressureHub is the hub's typed host.pressure call: *ext.Hub in production.
type PressureHub interface {
	HostPressure(ctx context.Context) (ext.Pressure, error)
}

// hostPacer turns the hub's pressure grade into what one background pass does. It is safe for concurrent use and
// shared by both background loops, so an L2 wait seen by one pass also holds the other without asking again.
type hostPacer struct {
	Hub PressureHub
	// Now and Sleep are the clock; tests replace them. Sleep returns ctx's error as soon as ctx is done.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error

	// Tunables of L1; zero means the default above.
	L1MaxChunks int
	L1Batch     int
	L1Gap       time.Duration
	L1SyncGap   time.Duration

	// AfterDecide, when set, is called with the pace of every decide (a deterministic test hook, nil in production).
	AfterDecide func(pace)

	mu    sync.Mutex
	until time.Time // no pass before this: the hub asked to wait after L2
}

// newHostPacer is a pacer over hub (nil: no hub, every pass runs at L0).
func newHostPacer(hub PressureHub) *hostPacer {
	return &hostPacer{Hub: hub, Now: time.Now, Sleep: sleepCtx}
}

// pace is what one background pass does about the host's grade.
type pace struct {
	Tier ext.PressureTier
	Skip bool // L2: skip this pass

	// L1 vector refresh limits; zero at L0 keeps the refresh's own pace.
	MaxChunks int
	Batch     int
	Gap       time.Duration
	// SyncGap is the L1 pause between synced computers.
	SyncGap time.Duration
	// Sleep is the wait between the paced steps; nil: sleepCtx. Tests replace it to record waits without sleeping.
	Sleep func(ctx context.Context, d time.Duration) error
}

// wait pauses d between paced steps, returning ctx's error if it ends first.
func (pc pace) wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	if pc.Sleep != nil {
		return pc.Sleep(ctx, d)
	}
	return sleepCtx(ctx, d)
}

func (p *hostPacer) now() time.Time {
	if p != nil && p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// sleep waits d on the pacer's clock unless ctx ends first.
func (p *hostPacer) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	if p != nil && p.Sleep != nil {
		return p.Sleep(ctx, d)
	}
	return sleepCtx(ctx, d)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func firstPositive(values ...int) int {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	return 0
}

func firstPositiveDuration(values ...time.Duration) time.Duration {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	return 0
}

// decide reads the hub's grade and returns what this pass does. While an L2 wait is in effect the hub is not asked
// and the pass is skipped; any failure to read the grade is L0.
func (p *hostPacer) decide(ctx context.Context) (pc pace) {
	if p != nil && p.AfterDecide != nil {
		defer func() { p.AfterDecide(pc) }()
	}
	return p.decideAt(ctx)
}

func (p *hostPacer) decideAt(ctx context.Context) pace {
	l0 := pace{Tier: ext.PressureL0}
	if p == nil || p.Hub == nil {
		return l0
	}
	now := p.now()
	p.mu.Lock()
	until := p.until
	p.mu.Unlock()
	if now.Before(until) {
		return pace{Tier: ext.PressureL2, Skip: true}
	}
	pr, err := p.Hub.HostPressure(ctx)
	if err != nil {
		// Fail open. Hub.HostPressure already turns an older hub and an unknown tier into L0 with no error; this
		// covers a failed or slow call.
		return l0
	}
	switch pr.Tier {
	case ext.PressureL1:
		return pace{
			Tier:      ext.PressureL1,
			MaxChunks: firstPositive(p.L1MaxChunks, l1VecMaxChunks),
			Batch:     firstPositive(p.L1Batch, l1VecBatch),
			Gap:       firstPositiveDuration(p.L1Gap, l1VecGap),
			SyncGap:   firstPositiveDuration(p.L1SyncGap, l1SyncGap),
			Sleep:     p.sleep,
		}
	case ext.PressureL2:
		ms := min(max(pr.RetryAfterMS, 0), int64(l2MaxWait/time.Millisecond))
		wait := max(time.Duration(ms)*time.Millisecond, l2MinWait)
		p.mu.Lock()
		p.until = now.Add(wait)
		p.mu.Unlock()
		return pace{Tier: ext.PressureL2, Skip: true}
	default:
		// L0, an empty tier and any tier the SDK did not already normalize all read as L0.
		return l0
	}
}
