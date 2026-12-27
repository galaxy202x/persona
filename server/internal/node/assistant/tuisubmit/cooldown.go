package tuisubmit

import (
	"sync"
	"time"
)

// Cooldown holds interactive starts back for a while after one that failed, and says why it failed.
type Cooldown struct {
	mu     sync.Mutex
	until  time.Time
	reason string
}

// Reason is why new starts wait before trying again.
func (c *Cooldown) Reason(now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Before(c.until) {
		return c.reason, true
	}
	return "", false
}

func (c *Cooldown) Left(now time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.until.Sub(now)
}

func (c *Cooldown) Hold(reason string, until time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.until, c.reason = until, reason
}
