package codexdiscovery

import "sync"

// SessionVersionCache remembers the Codex version each rollout's session_meta
// names. The value never changes for a rollout, and it serves as the fallback
// when the pane process's executable cannot be read. The reader runs outside
// the lock and is injected by the node (rollout metadata parsing stays there).
type SessionVersionCache struct {
	mu     sync.Mutex
	byPath map[string]string
}

// NewSessionVersionCache builds an empty cache.
func NewSessionVersionCache() *SessionVersionCache {
	return &SessionVersionCache{byPath: map[string]string{}}
}

// Version returns the cached version for path, reading it via read on a miss.
// An empty result is not cached: a new rollout may not have its session_meta yet.
// Once the map reaches 1024 entries it is cleared, matching the node's bound.
func (c *SessionVersionCache) Version(path string, read func(path string) string) string {
	c.mu.Lock()
	v, ok := c.byPath[path]
	c.mu.Unlock()
	if ok {
		return v
	}
	if v = read(path); v != "" {
		c.mu.Lock()
		if c.byPath == nil || len(c.byPath) >= 1024 {
			c.byPath = map[string]string{}
		}
		c.byPath[path] = v
		c.mu.Unlock()
	}
	return v
}
