package claude

import (
	"os"
	"sync"
	"time"
)

const defaultEntrypointCacheLimit = 20000

type entrypointMark struct {
	size        int64
	mtime       time.Time
	first, last string
}

// entrypointCache caches each transcript's first and last entrypoints keyed by
// path, invalidated whenever the file's size or modification time changes. The
// zero value is ready to use.
type entrypointCache struct {
	mu     sync.Mutex
	byPath map[string]entrypointMark
	limit  int
}

// lookup returns the first and last entrypoints of transcript p ("" where none
// is within reach), reading p again only when its size or mtime changed.
func (c *entrypointCache) lookup(p string, st os.FileInfo) (first, last string) {
	if c == nil || st == nil {
		return "", ""
	}
	c.mu.Lock()
	m, ok := c.byPath[p]
	c.mu.Unlock()
	if ok && m.size == st.Size() && m.mtime.Equal(st.ModTime()) {
		return m.first, m.last
	}
	first, last = readEntrypoints(p, st.Size())
	limit := c.limit
	if limit <= 0 {
		limit = defaultEntrypointCacheLimit
	}
	c.mu.Lock()
	if c.byPath == nil {
		c.byPath = map[string]entrypointMark{}
	}
	if len(c.byPath) > limit { // gone transcripts' marks: start over rather than keep them forever
		clear(c.byPath)
	}
	c.byPath[p] = entrypointMark{size: st.Size(), mtime: st.ModTime(), first: first, last: last}
	c.mu.Unlock()
	return first, last
}

var defaultEntrypoints entrypointCache

// CachedEntrypoints returns the cached first and last entrypoints of transcript
// p via the process-wide entrypointCache.
func CachedEntrypoints(p string, st os.FileInfo) (first, last string) {
	return defaultEntrypoints.lookup(p, st)
}
