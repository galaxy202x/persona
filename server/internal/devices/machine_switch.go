package devices

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Each setting has its own lock and snapshot. Serialize the entire read-modify-write per key.
type machineSwitches struct {
	mu       sync.Mutex
	loadedAt time.Time // zero: never loaded
	failedAt time.Time
	on       map[string]bool
}

// machineSwitchFresh is how long a load of the switches is trusted: another manager process on the same settings (a
// blue-green switch) may have turned one off, and an off switch must not stay on here for long.
const machineSwitchFresh = 10 * time.Second

func (d *Devices) switchOn(c *machineSwitches, key, label, machine string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.loadedAt) >= machineSwitchFresh && (c.failedAt.IsZero() || time.Since(c.failedAt) >= engineRetry) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.reloadLocked(ctx, d.opts.Store, key); err != nil {
			d.logf("%s switches: %v (retried in %s)", label, err, engineRetry)
			c.failedAt, c.on = time.Now(), nil // fails closed
		}
	}
	return c.on[machine]
}

func (c *machineSwitches) reloadLocked(ctx context.Context, store Store, key string) error {
	on := map[string]bool{}
	if store != nil {
		if _, err := store.Setting(ctx, key, &on); err != nil {
			return err
		}
	}
	c.on, c.loadedAt, c.failedAt = on, time.Now(), time.Time{}
	return nil
}

func (d *Devices) setSwitch(ctx context.Context, c *machineSwitches, key, machine string, on bool) error {
	if d.opts.Store == nil {
		return i18n.Err("devices-api.no_store")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.reloadLocked(ctx, d.opts.Store, key); err != nil {
		return err
	}
	// Publish the reloaded snapshot even if persisting the edit fails.
	next := make(map[string]bool, len(c.on)+1)
	for id, v := range c.on {
		next[id] = v
	}
	if on {
		next[machine] = true
	} else {
		delete(next, machine)
	}
	if err := d.opts.Store.PutSetting(ctx, key, next); err != nil {
		return err
	}
	c.on = next
	return nil
}
