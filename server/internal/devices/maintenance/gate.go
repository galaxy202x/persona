// Package maintenance schedules device history rollups and retention outside the write queues.
//
//persona:layer application
package maintenance

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Gate admits one maintenance group per device manager. Its zero value is ready to use.
type Gate struct {
	slot sync.Mutex
}

// Step applies one operation to rows older than a cutoff.
type Step struct {
	name string
	age  time.Duration
	run  func(context.Context, time.Time) (int64, error)
}

func OlderThan(name string, age time.Duration, run func(context.Context, time.Time) (int64, error)) Step {
	return Step{name, age, run}
}

// RunUsage keeps ordered writes independent of the periodic rollup and prune group.
func RunUsage[T any](ctx context.Context, gate *Gate, store any, every time.Duration, logf func(string, ...any), writes <-chan T, save func(T), steps ...Step) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go gate.Run(ctx, store, every, every, logf, steps...)
	for {
		select {
		case <-ctx.Done():
			return
		case w, ok := <-writes:
			if !ok || ctx.Err() != nil {
				return
			}
			save(w)
		}
	}
}

// Run owns one group's timer. A missed turn retries off the minute boundary with a fresh cutoff.
// No tick queues another worker while a previous pass is running.
func (g *Gate) Run(ctx context.Context, store any, first, every time.Duration, logf func(string, ...any), steps ...Step) {
	if len(steps) == 0 {
		return
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	timer := time.NewTimer(first)
	defer timer.Stop()
	var deferred time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		now := time.Now()
		if g.try(ctx, store, now, logf, steps) {
			deferred = time.Time{}
			timer.Reset(every)
			continue
		}
		if deferred.IsZero() {
			deferred = now
		} else if now.Sub(deferred) >= every {
			logf("%s deferred for %v", steps[0].name, now.Sub(deferred))
			deferred = now
		}
		timer.Reset(5 * time.Second)
	}
}

func (g *Gate) try(ctx context.Context, store any, now time.Time, logf func(string, ...any), steps []Step) bool {
	if len(steps) == 0 {
		return true
	}
	if !g.slot.TryLock() {
		return false
	}
	defer g.slot.Unlock()
	if stats, ok := store.(interface{ PoolStats() db.PoolStatsReport }); ok {
		for _, p := range stats.PoolStats().Pools {
			if (p.Role == db.PoolBackground.String() || p.Role == "") &&
				(p.Waiting > 0 || p.MaxConns > 0 && p.Acquired*5 >= p.MaxConns*4) {
				return false
			}
		}
	}
	for _, step := range steps {
		if ctx.Err() != nil {
			break
		}
		if _, err := step.run(ctx, now.Add(-step.age)); err != nil {
			if ctx.Err() == nil && logf != nil {
				logf("%s: %v", step.name, err)
			}
			break // Never prune input that failed to roll up.
		}
	}
	return true
}
