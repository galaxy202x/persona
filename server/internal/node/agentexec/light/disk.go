package light

// OMP's stopped sessions on disk (docs/integrations/omp.md): the node lists the recent ones as offline rows. pi has a
// companion process for this; omp does not need one — the reader reads the head of what omp wrote:
// <agent dir>/sessions/<encoded cwd>/<time>_<uuid>.jsonl, a title line and a session line with the id and cwd.
//
// Nothing of the conversation leaves this machine: a row carries the title, the cwd and the time, no words.

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	diskEvery = 15 * time.Second // a list this soon after the last scan reuses it
	diskDays  = 7                // how old a session file may be
	diskMax   = 80               // the most rows listed
	diskHead  = 8 << 10          // the head read for the title and the session line (over-long lines skipped)
)

// defaultDiskTimeout is one scan's reading budget. A slower disk keeps the last list and what this scan read, so the
// next scan goes on from there.
const defaultDiskTimeout = 3 * time.Second

// DiskSession is one stopped session as its file tells it.
type diskSession struct {
	ID       string    // the session id (session line, a UUID)
	Path     string    // the session file
	Cwd      string    // the session's working directory
	Title    string    // the title (the session line's, else the title line's)
	Modified time.Time // the file's mtime: when it was last used
}

// diskEntry is what a file's head and tail said, kept until its mtime or size changes.
type diskEntry struct {
	mtime time.Time
	size  int64
	s     DiskSession
}

// DiskStore is the scan's cache: entries by path, the sessions by id, and when it last ran. It is safe for concurrent
// use; the node keeps one store per machine and the history index shares the entry parsing.
type diskStore struct {
	mu      sync.Mutex
	Dir     string
	Files   map[string]diskEntry
	ByID    map[string]DiskSession
	Order   []DiskSession
	At      time.Time
	Reads   int // files read in all, a test's cache-hit count
	Scanned time.Time

	// Timeout bounds one scan's reads; zero means DefaultDiskTimeout.
	Timeout time.Duration
	// Now is the clock used for the age window and TTL; tests replace it.
	Now func() time.Time
}

// NewDiskStore returns an empty recent-scan cache.
func NewDiskStore() *DiskStore { return &DiskStore{} }

// Lock and Unlock expose the cache mutex for node-side tests that seed state directly.
func (d *DiskStore) Lock()   { d.mu.Lock() }
func (d *DiskStore) Unlock() { d.mu.Unlock() }

// setTimeout records the scan time budget under the store lock so concurrent scans never race with test overrides.
func (d *DiskStore) setTimeout(t time.Duration) {
	d.mu.Lock()
	d.Timeout = t
	d.mu.Unlock()
}

func (d *DiskStore) clock() func() time.Time {
	if d.Now != nil {
		return d.Now
	}
	return time.Now
}

func (d *DiskStore) timeout() time.Duration {
	if d.Timeout > 0 {
		return d.Timeout
	}
	return defaultDiskTimeout
}

// AgentDir is omp's agent directory, the one omp and its Persona extension use (integrations/omp/lib/compat.js):
// PI_CODING_AGENT_DIR when it is set, whatever its name, else <home>/.omp/agent. It mirrors
// usagemeter/local.PiAgentDir without importing that package, whose broader transcript sources reach the node
// packages the execution-domain guard forbids.
func AgentDir(home string) string {
	if d := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); d != "" {
		return d
	}
	return filepath.Join(home, "."+AgentOmp, "agent")
}

// Sessions returns the recent stopped sessions, newest first: cached for diskEvery, and a scan that runs out of time
// keeps the last result. dir is the sessions directory (AgentDir(home)/sessions).
func (d *DiskStore) Sessions(dir string) []DiskSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.clock()
	if d.Dir == dir && !d.At.IsZero() {
		if elapsed := now().Sub(d.At); elapsed >= 0 && elapsed < diskEvery {
			return d.Order
		}
	}
	if d.Dir != dir {
		d.Files, d.Order = nil, nil
	}
	if d.Files == nil {
		d.Files = map[string]diskEntry{}
	}
	d.Dir = dir
	d.scanLocked(now)
	d.At = now()
	return d.Order
}

// sessionJSONLFiles enumerates <dir>/<subdir>/*.jsonl directly via os.ReadDir so
// directory paths containing glob metacharacters ('[', ']', '*', '?') scan cleanly.
func sessionJSONLFiles(dir string) ([]string, error) {
	subdirs, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var files []string
	for _, sub := range subdirs {
		subPath := filepath.Join(dir, sub.Name())
		entries, err := os.ReadDir(subPath)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".jsonl") {
				files = append(files, filepath.Join(subPath, entry.Name()))
			}
		}
	}
	return files, nil
}

// scanLocked walks the session files (newest diskMax within diskDays) and parses the ones that changed.
func (d *DiskStore) scanLocked(now func() time.Time) {
	files, err := sessionJSONLFiles(d.Dir)
	if err != nil {
		return
	}
	type cand struct {
		path string
		st   os.FileInfo
	}
	var cands []cand
	nowT := now()
	for _, p := range files {
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() || nowT.Sub(st.ModTime()) > diskDays*24*time.Hour {
			continue
		}
		cands = append(cands, cand{p, st})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].st.ModTime().After(cands[j].st.ModTime()) })
	if len(cands) > diskMax {
		cands = cands[:diskMax]
	}
	kept := make(map[string]diskEntry, len(cands))
	seen := map[string]bool{}
	var order []DiskSession
	deadline := now().Add(d.timeout())
	full, read := true, 0
	for _, c := range cands {
		var s DiskSession
		if e, ok := d.Files[c.path]; ok && e.mtime.Equal(c.st.ModTime()) && e.size == c.st.Size() {
			s = e.s
		} else {
			if read > 0 && now().After(deadline) {
				full = false // a slow disk: the rest next time, from what this scan read
				break
			}
			read++
			d.Reads++
			s = ReadSession(c.path)
			s.Modified = c.st.ModTime()
		}
		kept[c.path] = diskEntry{mtime: c.st.ModTime(), size: c.st.Size(), s: s}
		if s.ID == "" || seen[s.ID] {
			continue // no session, or the same session in two directories: the newest file is the one above
		}
		seen[s.ID] = true
		order = append(order, s)
	}
	if !full {
		// The last list stands until a scan finishes; the heads read here are kept, so each scan reads only files it
		// has not seen and a slow disk still gets through them.
		if d.Files == nil {
			d.Files = map[string]diskEntry{}
		}
		for p, e := range kept {
			d.Files[p] = e
		}
		return
	}
	d.Files = kept
	d.Order = order
}

// ReadSession reads the head for the session and its title.
func ReadSession(path string) DiskSession {
	s := DiskSession{Path: path}
	f, err := os.Open(path)
	if err != nil {
		return s
	}
	defer f.Close()
	head := make([]byte, diskHead)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	var titleLine string
	for _, line := range strings.Split(string(head), "\n") {
		var e struct {
			Type  string `json:"type"`
			Title string `json:"title"`
			ID    string `json:"id"`
			Cwd   string `json:"cwd"`
		}
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		switch {
		case e.Type == "title" && titleLine == "":
			titleLine = e.Title
		case e.Type == "session" && e.ID != "" && s.ID == "":
			s.ID, s.Cwd, s.Title = e.ID, e.Cwd, e.Title
		}
	}
	if s.ID == "" {
		s.ID = strings.TrimSuffix(filepath.Base(path), ".jsonl")
		if i := strings.LastIndexByte(s.ID, '_'); i >= 0 {
			s.ID = s.ID[i+1:]
		}
	}
	if s.Title == "" {
		s.Title = titleLine
	}
	return s
}
