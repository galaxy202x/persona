package resident

import (
	"cmp"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"time"
)

// occurrenceMax bounds the times one store keeps; the oldest go first.
const occurrenceMax = 1024

// occurrenceStore is the tiny durable map of a request's key -> when it was
// first made, so that the same request made again to a process that started
// after this one keeps its time: a plugin permission after a hot-upgrade exec
// (PermLedger), a runtime's card after any restart (CardTimes). It is a
// best-effort hint: a missing, unreadable or corrupt file yields an empty map
// and the caller mints a fresh time, never an allow. The file sits under the
// node's excluded run/ coordination tree, is private, and is rebuildable state
// rather than backup data.
type occurrenceStore struct {
	path string        // "": in memory only
	keep time.Duration // how long a time stays that nothing forgets
	now  func() time.Time
	mu   sync.Mutex
	mem  map[string]time.Time
}

func newOccurrenceStore(path string, keep time.Duration, now func() time.Time) *occurrenceStore {
	if now == nil {
		now = time.Now
	}
	s := &occurrenceStore{path: path, keep: keep, now: now, mem: map[string]time.Time{}}
	s.load() // best effort; the constructor runs outside ledger locks
	return s
}

// load reads the hint file once. Any failure leaves the empty map.
func (s *occurrenceStore) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return
	}
	b, err := os.ReadFile(s.path)
	if err != nil || len(b) == 0 {
		return
	}
	var raw map[string]time.Time
	if err := json.Unmarshal(b, &raw); err != nil {
		return
	}
	for key, at := range raw {
		if !at.IsZero() {
			s.mem[key] = at
		}
	}
	s.compactLocked()
}

// recall returns the kept first time for key.
func (s *occurrenceStore) recall(key string) (time.Time, bool) {
	if s == nil {
		return time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.mem[key]
	return at, ok && s.now().Sub(at) < s.keep
}

// remember upserts key and atomically persists the map. An unchanged value is
// not rewritten. Persistence errors are ignored: losing the hint only degrades
// to a fresh timestamp and never grants a decision.
func (s *occurrenceStore) remember(key string, at time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.mem[key]; ok && cur.Equal(at) {
		return
	}
	s.mem[key] = at
	s.compactLocked()
	s.flushLocked()
}

// forget drops key, from the file too: the next request under it is another
// one.
func (s *occurrenceStore) forget(key string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.mem[key]; !ok {
		return
	}
	delete(s.mem, key)
	s.compactLocked()
	s.flushLocked()
}

// forgetAt drops key only when its kept time still equals at, so a late finish
// cannot erase a newer occurrence's timestamp.
func (s *occurrenceStore) forgetAt(key string, at time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.mem[key]
	if !ok || !cur.Equal(at) {
		return
	}
	delete(s.mem, key)
	s.compactLocked()
	s.flushLocked()
}

type occurrenceEntry struct {
	key string
	at  time.Time
}

// snapshot returns the live (non-expired) entries, oldest first.
func (s *occurrenceStore) snapshot() []occurrenceEntry {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.mem) == 0 {
		return nil
	}
	before := len(s.mem)
	s.compactLocked()
	if len(s.mem) != before {
		s.flushLocked()
	}
	if len(s.mem) == 0 {
		return nil
	}
	out := make([]occurrenceEntry, 0, len(s.mem))
	for k, at := range s.mem {
		out = append(out, occurrenceEntry{key: k, at: at})
	}
	slices.SortFunc(out, func(a, b occurrenceEntry) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})
	return out
}

// compactLocked drops the times older than keep, and the oldest beyond
// occurrenceMax.
func (s *occurrenceStore) compactLocked() {
	cutoff := s.now().Add(-s.keep)
	for key, at := range s.mem {
		if !at.After(cutoff) {
			delete(s.mem, key)
		}
	}
	for len(s.mem) > occurrenceMax {
		oldest, first := "", time.Time{}
		for key, at := range s.mem {
			if first.IsZero() || at.Before(first) || (at.Equal(first) && key < oldest) {
				oldest, first = key, at
			}
		}
		delete(s.mem, oldest)
	}
}

// flushLocked atomically replaces the hint file. Caller holds s.mu.
func (s *occurrenceStore) flushLocked() {
	if s.path == "" {
		return
	}
	b, err := json.Marshal(s.mem)
	if err != nil {
		return
	}
	_ = WritePrivateFile(s.path, b)
}
