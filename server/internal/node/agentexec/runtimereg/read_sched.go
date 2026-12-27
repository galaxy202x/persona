package runtimereg

import (
	"context"
	"sync"
)

const (
	// RuntimeBackfillLimit bounds concurrent bulk history backfills per runtime.
	RuntimeBackfillLimit = 1
	// NodeBackfillLimit bounds concurrent bulk history backfills node-wide.
	NodeBackfillLimit = 2
)

// ReadGate serializes bulk runtime history backfills and yields them to active
// foreground reads and watches without polling or goroutine leaks.
// The zero value is ready to use.
type ReadGate struct {
	mu     sync.Mutex
	fg     int
	bg     int
	notify chan struct{}
}

func (g *ReadGate) wakeLocked() {
	if g.notify != nil {
		close(g.notify)
		g.notify = nil
	}
}

func (g *ReadGate) notifyLocked() <-chan struct{} {
	if g.notify == nil {
		g.notify = make(chan struct{})
	}
	return g.notify
}

// EnterForeground marks a foreground read or watch active and returns an
// idempotent release function.
func (g *ReadGate) EnterForeground() func() {
	if g == nil {
		return func() {}
	}
	g.mu.Lock()
	g.fg++
	g.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.fg--
			if g.fg == 0 {
				g.wakeLocked()
			}
			g.mu.Unlock()
		})
	}
}

func normalizeBackfillLimit(limit int) int {
	if limit <= 0 {
		return 1
	}
	return limit
}

func (g *ReadGate) tryAcquireBackfill(limit int) (func(), <-chan struct{}) {
	limit = normalizeBackfillLimit(limit)
	g.mu.Lock()
	if g.fg == 0 && g.bg < limit {
		g.bg++
		g.mu.Unlock()
		var once sync.Once
		return func() {
			once.Do(func() {
				g.mu.Lock()
				g.bg--
				g.wakeLocked()
				g.mu.Unlock()
			})
		}, nil
	}
	ch := g.notifyLocked()
	g.mu.Unlock()
	return nil, ch
}

// AcquireBackfill waits until no foreground work is active and fewer than limit
// backfills hold g, or until ctx is cancelled.
func (g *ReadGate) AcquireBackfill(ctx context.Context, limit int) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if g == nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return func() {}, nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if release, waitCh := g.tryAcquireBackfill(limit); release != nil {
			return release, nil
		} else {
			select {
			case <-waitCh:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
}

// AcquireBackfillPaired acquires both local (up to localLimit) and optional
// global (up to globalLimit) without holding local while blocked on global.
func AcquireBackfillPaired(ctx context.Context, local *ReadGate, localLimit int, global *ReadGate, globalLimit int) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if local == nil {
		if global == nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return func() {}, nil
		}
		return global.AcquireBackfill(ctx, globalLimit)
	}
	if global == nil {
		return local.AcquireBackfill(ctx, localLimit)
	}
	if local == global {
		limit := min(normalizeBackfillLimit(localLimit), normalizeBackfillLimit(globalLimit))
		return local.AcquireBackfill(ctx, limit)
	}
	for {
		releaseLocal, err := local.AcquireBackfill(ctx, localLimit)
		if err != nil {
			return nil, err
		}
		releaseGlobal, waitGlobal := global.tryAcquireBackfill(globalLimit)
		if releaseGlobal != nil {
			var once sync.Once
			return func() {
				once.Do(func() {
					releaseGlobal()
					releaseLocal()
				})
			}, nil
		}
		releaseLocal()
		select {
		case <-waitGlobal:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// IsBackfillItems reports whether a session.items request is a bulk history
// backfill that should yield to foreground reads and watches.
func IsBackfillItems(afterSeq *int, limit, turns, beforeSeq, throughSeq int, foldWork, userInputs, strictRead bool) bool {
	return afterSeq != nil && (*afterSeq == 0 || limit >= 200) &&
		turns <= 0 && beforeSeq <= 0 && throughSeq <= 0 &&
		!foldWork && !userInputs && !strictRead
}

// IsGenerationProbe reports whether a session.items request is a lightweight
// generation probe (before_seq=1, limit=1) that bypasses foreground gating.
func IsGenerationProbe(afterSeq *int, limit, turns, beforeSeq, throughSeq int) bool {
	return beforeSeq == 1 && limit == 1 && afterSeq == nil && turns <= 0 && throughSeq <= 0
}
