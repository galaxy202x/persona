package sessionsearch

import (
	"os"
	"sync"
	"time"
)

// CandidateCache remembers, by a transcript's path, size and modification time,
// the id, title, cwd and eligibility a previous sessions.search scan already
// worked out for it, so a repeated search over mostly unchanged transcripts
// avoids repeating header/eligibility reads. It lives in process memory only,
// and an entry whose size or mtime changed is invalidated on lookup.
type CandidateCache struct {
	mu     sync.Mutex
	byPath map[string]candidateCacheEntry
}

type candidateCacheEntry struct {
	size           int64
	mtime          time.Time
	id, title, cwd string
	eligible       bool
}

// NewCandidateCache creates an empty in-memory candidate metadata cache.
func NewCandidateCache() *CandidateCache {
	return &CandidateCache{byPath: map[string]candidateCacheEntry{}}
}

// Get returns the cached metadata for path if its size and mtime match st.
func (c *CandidateCache) Get(path string, st os.FileInfo) (title, cwd string, eligible, ok bool) {
	if c == nil || st == nil {
		return "", "", false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, found := c.byPath[path]
	if !found || e.size != st.Size() || !e.mtime.Equal(st.ModTime()) {
		return "", "", false, false
	}
	return e.title, e.cwd, e.eligible, true
}

// Put stores the eligibility decision and metadata for path at st's size and mtime.
func (c *CandidateCache) Put(path string, st os.FileInfo, id, title, cwd string, eligible bool) {
	if c == nil || st == nil {
		return
	}
	c.mu.Lock()
	if c.byPath == nil {
		c.byPath = map[string]candidateCacheEntry{}
	}
	c.byPath[path] = candidateCacheEntry{
		size:     st.Size(),
		mtime:    st.ModTime(),
		id:       id,
		title:    title,
		cwd:      cwd,
		eligible: eligible,
	}
	c.mu.Unlock()
}

var defaultCandidateCache = NewCandidateCache()

// GetCachedCandidate reads from the process-wide candidate metadata cache.
func GetCachedCandidate(path string, st os.FileInfo) (title, cwd string, eligible, ok bool) {
	return defaultCandidateCache.Get(path, st)
}

// PutCachedCandidate writes to the process-wide candidate metadata cache.
func PutCachedCandidate(path string, st os.FileInfo, id, title, cwd string, eligible bool) {
	defaultCandidateCache.Put(path, st, id, title, cwd, eligible)
}
