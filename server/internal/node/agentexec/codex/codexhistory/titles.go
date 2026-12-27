package codexhistory

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
)

// Stuck title reads cannot consume the slots used to verify home availability.
var titleWarmSlots = make(chan struct{}, codexhome.ScanSlots)

// Tests can block or count title index opens, including opens on index workers.
var openTitleIndex atomic.Pointer[func(string) (*os.File, error)]

// SwapOpenTitleIndex replaces the file opener used for session_index.jsonl and
// returns a restore function. Only tests install a non-nil opener.
func SwapOpenTitleIndex(fn func(string) (*os.File, error)) func() {
	var next *func(string) (*os.File, error)
	if fn != nil {
		next = &fn
	}
	prev := openTitleIndex.Swap(next)
	return func() { openTitleIndex.Store(prev) }
}

// TitleCache caches a home's session_index.jsonl title snapshot and publishes
// immutable snapshots lock-free for list passes.
type TitleCache struct {
	mu        sync.Mutex
	parsed    *TitleSnapshot // retained under mu so a reappearing index with the same mtime can be reused
	published atomic.Pointer[TitleSnapshot]
}

// TitleSnapshot is an immutable parsed view of session_index.jsonl.
type TitleSnapshot struct {
	byID   map[string]string
	former map[string][]string
	path   string
	mtime  time.Time
	size   int64
}

var emptyTitleSnapshot TitleSnapshot

// Title returns the latest indexed title for id, or "" when absent.
func (s *TitleSnapshot) Title(id string) string {
	if s == nil {
		return ""
	}
	return s.byID[id]
}

// FormerlyNamed reports whether session_index.jsonl gave thread id a name that
// passes match before its latest one.
func (s *TitleSnapshot) FormerlyNamed(id string, match func(string) bool) bool {
	if s == nil {
		return false
	}
	for _, t := range s.former[id] {
		if match(t) {
			return true
		}
	}
	return false
}

// ThreadsNamed lists the thread IDs whose latest title passes match.
func (s *TitleSnapshot) ThreadsNamed(match func(string) bool) []string {
	if s == nil {
		return nil
	}
	var out []string
	for id, t := range s.byID {
		if match(t) {
			out = append(out, id)
		}
	}
	return out
}

// Published returns the last published title snapshot without touching disk or
// taking the reload mutex.
func (c *TitleCache) Published() *TitleSnapshot {
	return c.published.Load()
}

// Reload reads home's session_index.jsonl when its path, mtime, or size
// changed and publishes the resulting immutable snapshot.
func (c *TitleCache) Reload(home string) *TitleSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reloadLocked(home)
}

// Warm starts at most one title read per home without queueing behind an active
// reader. Only the first attempt supplies a completion channel for the initial
// title lookup.
func (c *TitleCache) Warm(home string) <-chan struct{} {
	if !c.mu.TryLock() {
		return nil
	}
	select {
	case titleWarmSlots <- struct{}{}:
	default:
		c.mu.Unlock()
		return nil
	}
	var first chan struct{}
	if c.published.Load() == nil {
		first = make(chan struct{})
	}
	go func() {
		c.reloadLocked(home)
		c.mu.Unlock()
		<-titleWarmSlots
		if first != nil {
			close(first)
		}
	}()
	return first
}

func (c *TitleCache) reloadLocked(home string) *TitleSnapshot {
	path := filepath.Join(home, "session_index.jsonl")
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		// A missing index supplies neither a title nor evidence of a rename.
		c.published.Store(&emptyTitleSnapshot)
		return &emptyTitleSnapshot
	}
	if c.parsed == nil || c.parsed.path != path || !st.ModTime().Equal(c.parsed.mtime) || st.Size() != c.parsed.size {
		titles, former, err := readTitleIndex(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				c.published.Store(&emptyTitleSnapshot)
				return &emptyTitleSnapshot
			}
			if prev := c.published.Load(); prev != nil && c.parsed != nil && c.parsed.path == path {
				return prev
			}
			c.published.Store(&emptyTitleSnapshot)
			return &emptyTitleSnapshot
		}
		c.parsed = &TitleSnapshot{byID: titles, former: former, path: path, mtime: st.ModTime(), size: st.Size()}
	}
	c.published.Store(c.parsed)
	return c.parsed
}

func readTitleIndex(path string) (map[string]string, map[string][]string, error) {
	base := os.Open
	if hook := openTitleIndex.Load(); hook != nil {
		base = *hook
	}
	var openErr error
	titles, former := codexrewrite.ReadThreadTitleIndex(path, func(name string) (*os.File, error) {
		f, err := base(name)
		if err != nil {
			openErr = err
		}
		return f, err
	})
	return titles, former, openErr
}
