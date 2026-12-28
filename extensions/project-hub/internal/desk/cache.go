package desk

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Deduplicate in-flight reads per key so one page closing does not cancel others; stop I/O only when the last waiter leaves.
type flight[T any] struct {
	ready   chan struct{}
	cancel  context.CancelFunc
	waiters int
	until   time.Time
	value   T
	err     error
}
type cache[T any] struct {
	mu      sync.Mutex
	entries map[string]*flight[T]
}

func (c *cache[T]) clear() {
	c.mu.Lock()
	// Detach in-flight entries so stale requests can still wake their own waiters without backfilling the next cache generation.
	c.entries = nil
	c.mu.Unlock()
}
func (c *cache[T]) get(ctx context.Context, key string, load func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]*flight[T])
	}
	f := c.entries[key]
	if f == nil || !f.until.IsZero() && !time.Now().Before(f.until) {
		for k, old := range c.entries {
			if !old.until.IsZero() && !time.Now().Before(old.until) {
				delete(c.entries, k)
			}
		}
		shared, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		f = &flight[T]{ready: make(chan struct{}), cancel: cancel}
		c.entries[key] = f
		go func() {
			defer cancel()
			value, err := load(shared)
			c.mu.Lock()
			defer c.mu.Unlock()
			f.value, f.err = value, err
			f.until = time.Now().Add(9 * time.Second)
			if err != nil && c.entries[key] == f {
				delete(c.entries, key)
			}
			close(f.ready)
		}()
	}
	f.waiters++
	c.mu.Unlock()
	select {
	case <-f.ready:
		return f.value, f.err
	case <-ctx.Done():
		c.mu.Lock()
		f.waiters--
		if f.waiters == 0 && f.until.IsZero() {
			if c.entries[key] == f {
				delete(c.entries, key)
			}
			f.cancel()
		}
		c.mu.Unlock()
		return zero, ctx.Err()
	}
}

type readCache struct {
	todos        cache[hub.TodoSnapshot]
	history      cache[ext.TodoDetail]
	leaders      cache[[]ext.Leader]
	assistant    cache[hub.AssistantView]
	machines     cache[[]hub.Machine]
	launchers    cache[[]hub.Launcher]
	sessions     cache[[]hub.Session]
	interactions cache[[]hub.Interaction]
	kb           cache[wire.KBDetail]
}

func (c *readCache) clear() {
	c.todos.clear()
	c.history.clear()
	c.leaders.clear()
	c.assistant.clear()
	c.machines.clear()
	c.launchers.clear()
	c.sessions.clear()
	c.interactions.clear()
	c.kb.clear()
}
func (o *op) leaders() ([]ext.Leader, error) {
	return o.cache.leaders.get(o, "leaders", o.c.ListLeaders)
}
func (o *op) assistant() (hub.AssistantView, error) {
	return o.cache.assistant.get(o, "assistant", o.c.Assistant)
}
func (o *op) machines() ([]hub.Machine, error) {
	return o.cache.machines.get(o, "machines", o.c.Machines)
}
func (o *op) launchers() ([]hub.Launcher, error) {
	return o.cache.launchers.get(o, "launchers", o.c.Launchers)
}
func (o *op) sessions() ([]hub.Session, error) {
	return o.cache.sessions.get(o, "sessions", func(ctx context.Context) ([]hub.Session, error) {
		return o.c.Sessions(ctx, "")
	})
}
func (o *op) interactions() ([]hub.Interaction, error) {
	return o.cache.interactions.get(o, "interactions", o.c.Interactions)
}
func (o *op) detail(ctx context.Context, p wire.KBGetParams) (wire.KBDetail, error) {
	return o.cache.kb.get(ctx, p.Kind+":"+p.ID, func(ctx context.Context) (wire.KBDetail, error) {
		r, e := o.c.KBGet(ctx, p)
		if e != nil {
			return wire.KBDetail{}, fmt.Errorf("%w: %w", errKBRead, e)
		}
		return r.Detail, nil
	})
}
