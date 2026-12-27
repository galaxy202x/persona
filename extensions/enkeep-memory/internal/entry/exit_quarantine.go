package entry

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Temporary read-only exit quarantine for outbound memory exits (scheduled for removal).

const (
	ExitQuarantineFilename = "exit-quarantine.json"
	exitQuarantineVersion  = 1
	exitQuarantineMaxBytes = 4 << 20
)

// ExitQuarantine is an immutable exact-ID set checked at outbound exits.
// Only primary entry IDs and overview short IDs (ov:<hash>) are guaranteed to be
// supported; portrait, ledger, stance, and graph IDs are not guaranteed.
type ExitQuarantine struct {
	ids map[string]struct{}
	fp  string
}

// ParseExitQuarantine parses exit-quarantine.json; invalid payloads fail open with (nil, reason, count).
func ParseExitQuarantine(raw []byte) (*ExitQuarantine, string, int) {
	if len(raw) == 0 {
		return nil, "empty_file", 0
	}
	if len(raw) > exitQuarantineMaxBytes {
		return nil, "file_too_large", 0
	}
	var p struct {
		Version *int      `json:"version"`
		IDs     *[]string `json:"ids"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&p); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		return nil, "invalid_json", 0
	}
	if p.Version == nil || *p.Version != exitQuarantineVersion {
		n := 0
		if p.IDs != nil {
			n = len(*p.IDs)
		}
		return nil, "unsupported_version", n
	}
	if p.IDs == nil {
		return nil, "missing_ids", 0
	}
	return NewExitQuarantine(*p.IDs), "", len(*p.IDs)
}

// NewExitQuarantine builds an immutable exact-ID quarantine set with a stable fingerprint.
func NewExitQuarantine(ids []string) *ExitQuarantine {
	m := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		if id := strings.TrimSpace(raw); id != "" {
			m[id] = struct{}{}
		}
	}
	if len(m) == 0 {
		return nil
	}
	sorted := make([]string, 0, len(m))
	for id := range m {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	h := sha256.New()
	for _, id := range sorted {
		h.Write([]byte(id))
		h.Write([]byte{'\n'})
	}
	return &ExitQuarantine{ids: m, fp: hex.EncodeToString(h.Sum(nil)[:8])}
}

// Fingerprint returns a stable content hash for cache keys, or "" when nil/empty.
func (q *ExitQuarantine) Fingerprint() string {
	if q == nil {
		return ""
	}
	return q.fp
}

// Len returns the number of quarantined IDs (0 when nil/empty).
func (q *ExitQuarantine) Len() int {
	if q == nil {
		return 0
	}
	return len(q.ids)
}

// Range calls fn once for each quarantined ID in q.
func (q *ExitQuarantine) Range(fn func(id string)) {
	if q == nil || fn == nil {
		return
	}
	for id := range q.ids {
		fn(id)
	}
}

// Has matches exact IDs, stripping only wire prefixes of the same ledger/overview/portrait ID.
func (q *ExitQuarantine) Has(id string) bool {
	if q == nil || len(q.ids) == 0 || id == "" {
		return false
	}
	if _, ok := q.ids[id]; ok {
		return true
	}
	switch {
	case strings.HasPrefix(id, "led:"):
		_, ok := q.ids[id[4:]]
		return ok
	case strings.HasPrefix(id, "pt:"):
		_, ok := q.ids[id[3:]]
		return ok
	case strings.HasPrefix(id, "ov:"):
		if i := strings.LastIndexByte(id, ':'); i >= 2 && i+1 < len(id) {
			_, ok := q.ids["ov:"+id[i+1:]]
			return ok
		}
	}
	return false
}

// ExitQuarantineLoader polls <dir>/exit-quarantine.json with throttling and rate-limited warnings.
type ExitQuarantineLoader struct {
	CheckInterval time.Duration
	WarnInterval  time.Duration
	Now           func() time.Time
	Warnf         func(reason string, count int)

	path       string
	lastCheck  atomic.Int64
	cur        atomic.Pointer[ExitQuarantine]
	mu         sync.Mutex
	hasRaw     bool
	lastRaw    []byte
	lastWarnAt map[string]time.Time
}

func NewExitQuarantineLoader(dir string) *ExitQuarantineLoader {
	path := ""
	if d := strings.TrimSpace(dir); d != "" {
		path = filepath.Join(d, ExitQuarantineFilename)
	}
	return &ExitQuarantineLoader{
		CheckInterval: 2 * time.Second,
		WarnInterval:  60 * time.Second,
		Now:           time.Now,
		Warnf: func(reason string, count int) {
			log.Printf("enkeep-memory: exit quarantine ignored (reason=%s count=%d)", reason, count)
		},
		path: path,
	}
}

// Current returns the active ExitQuarantine or nil when missing or invalid.
func (l *ExitQuarantineLoader) Current() *ExitQuarantine {
	if l == nil || l.path == "" {
		return nil
	}
	if l.CheckInterval > 0 {
		if last := l.lastCheck.Load(); last != 0 && l.Now().UnixNano()-last < int64(l.CheckInterval) {
			return l.cur.Load()
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.Now()
	if l.CheckInterval > 0 {
		if last := l.lastCheck.Load(); last != 0 && now.UnixNano()-last < int64(l.CheckInterval) {
			return l.cur.Load()
		}
	}
	l.lastCheck.Store(now.UnixNano())
	failOpen := func(reason string, count int) *ExitQuarantine {
		l.hasRaw, l.lastRaw = false, nil
		l.cur.Store(nil)
		if reason != "" && l.Warnf != nil {
			if l.lastWarnAt == nil {
				l.lastWarnAt = map[string]time.Time{}
			}
			if prev, ok := l.lastWarnAt[reason]; !ok || l.WarnInterval <= 0 || now.Sub(prev) >= l.WarnInterval {
				l.lastWarnAt[reason] = now
				l.Warnf(reason, count)
			}
		}
		return nil
	}
	switch info, err := os.Stat(l.path); {
	case errors.Is(err, os.ErrNotExist):
		return failOpen("", 0)
	case err != nil:
		return failOpen("stat_error", 0)
	case info.IsDir():
		return failOpen("invalid_file_type", 0)
	case info.Size() > exitQuarantineMaxBytes:
		return failOpen("file_too_large", 0)
	}
	raw, err := os.ReadFile(l.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return failOpen("", 0)
		}
		return failOpen("read_error", 0)
	}
	if l.hasRaw && bytes.Equal(raw, l.lastRaw) {
		return l.cur.Load()
	}
	q, reason, count := ParseExitQuarantine(raw)
	if reason != "" {
		return failOpen(reason, count)
	}
	l.hasRaw, l.lastRaw = true, raw
	l.cur.Store(q)
	return q
}
