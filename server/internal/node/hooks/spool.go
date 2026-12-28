package hooks

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// While a resident node has no manager connection (the manager restarting, crashed, or not installed yet), it answers
// node.sock itself in standby: what hooks report and what `personad notify` sends goes into a bounded spool persisted
// under the data dir, and the next manager connection's Node replays it, in order, before it takes new hooks. Hooks
// that wait on the phone, and `personad ask`, are told to retry while the manager has been away less than standbyHold,
// so a manager restart does not drop their card to the terminal; past that they go to the terminal at once, as without
// a manager. Everything else on the socket (MCP, launchers, CLI calls) is answered "away", which clients take for "no
// node", exactly as before (docs/protocol/protocol.md "When the manager is away").

// SpoolFile is the spool's name in the data dir: one JSON entry per line, oldest first.
const SpoolFile = "node-spool.jsonl"

// Bounds of the spool: the oldest entries go first when either is reached. An entry older than SpoolMaxAge is dropped
// at replay: a day-old "done" is no news.
var (
	spoolMost      = 500
	spoolBytesMost = 1 << 20
	SpoolMaxAge    = 24 * time.Hour
)

// SpoolTriesMost: a notification refused (or not answered) this often is dropped: it would hold the spool forever.
// Only real refusals count, not "not now" (nodeproto.ErrSpoolBusy, ErrHubAway); with the retries on the same
// connection (RetryWait) this is about 7 minutes of them.
const SpoolTriesMost = 5

// SpoolPath is where a resident node keeps what it took while its manager was away.
func SpoolPath() string { return filepath.Join(identity.HomeDir(), SpoolFile) }

// spoolEntry is one thing taken in standby. ID goes with it to the manager (spool_id), which drops a repeat.
type spoolEntry struct {
	ID             string             `json:"id"`
	At             time.Time          `json:"at"`
	Kind           string             `json:"kind"` // "hook" or "notify"
	Request        nodeclient.Request `json:"request"`
	SharedWorkflow string             `json:"shared_workflow,omitempty"` // the task of the shared workspace at command time
	Tries          int                `json:"tries,omitempty"`           // replays that failed
}

// spool is the file of entries. Only the resident node's process uses it (Attach): its standby writes it and its
// connections' Nodes replay it, one at a time (replayMu).
type Spool struct {
	path     string
	replayMu sync.Mutex
	logf     func(string, ...any)
	rewrites int // how often writeLocked replaced (or removed) the file, under spoolMu: tests count them
	// held is what the notifications' own calls do (notices.go), by id, under spoolMu: true while one is on its way,
	// false once it left the spool that way. A replay sends neither, also when it read the file before.
	held map[string]bool
}

var spoolMu sync.Mutex // one spool file per process

func OpenSpool(path string) *Spool { return &Spool{path: path, held: map[string]bool{}} }

// hold marks a notification whose own call is on its way.
func (s *Spool) hold(id string) {
	spoolMu.Lock()
	defer spoolMu.Unlock()
	s.held[id] = true
}

// letGo is the end of that call; delivered: it took the notification out of the spool.
func (s *Spool) letGo(id string, delivered bool) {
	spoolMu.Lock()
	defer spoolMu.Unlock()
	if delete(s.held, id); delivered {
		s.held[id] = false
	}
}

// ownCall says whether id's own call is on its way, or took it out of the spool.
func (s *Spool) ownCall(id string) (onItsWay, delivered bool) {
	spoolMu.Lock()
	defer spoolMu.Unlock()
	on, known := s.held[id]
	return on, known && !on
}

// newPass forgets what left the spool before a replay reads it; replayMu is held.
func (s *Spool) newPass() {
	spoolMu.Lock()
	defer spoolMu.Unlock()
	maps.DeleteFunc(s.held, func(_ string, on bool) bool { return !on })
}

func (s *Spool) log(format string, args ...any) {
	if s.logf != nil {
		s.logf(format, args...)
	}
}

// load reads the entries; a line that does not parse is skipped.
func (s *Spool) Load() []spoolEntry {
	spoolMu.Lock()
	defer spoolMu.Unlock()
	entries, _, err := s.loadLocked()
	if err != nil {
		s.log("load %s: %v", s.path, err)
	}
	return entries
}

// loadLocked reads the entries and, for each, its line in the file: a rewrite keeps those bytes instead of encoding
// every entry again. Scanning directly over the already-loaded buffer avoids bufio.Scanner's token-size cap so neither
// an oversized corrupt line nor a near-cap entry grown by failed() can wedge Load/Add/remove/failed with ErrTooLong.
func (s *Spool) loadLocked() (entries []spoolEntry, lines [][]byte, err error) {
	b, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	b = bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})
	badLines := 0
	for len(b) > 0 {
		var raw []byte
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			raw, b = b[:i], b[i+1:]
		} else {
			raw, b = b, nil
		}
		raw = bytes.TrimSuffix(raw, []byte{'\r'})
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var e spoolEntry
		if err := json.Unmarshal(raw, &e); err == nil && e.ID != "" {
			entries = append(entries, e)
			lines = append(lines, bytes.Clone(raw)) // detach from the full file buffer
		} else {
			badLines++
		}
	}
	if badLines > 0 {
		s.log("skipped %d bad line(s) in %s", badLines, s.path)
	}
	return entries, lines, nil
}

// add appends e, dropping the oldest entries past the bounds. dropped is how many went.
func (s *Spool) Add(e spoolEntry) (dropped int, err error) {
	spoolMu.Lock()
	defer spoolMu.Unlock()
	line, err := json.Marshal(e)
	if err != nil {
		return 0, err
	}
	if len(line) >= spoolBytesMost {
		return 0, errors.New("too large to keep")
	}
	if ok, err := s.appendLocked(line); ok || err != nil {
		return 0, err
	}
	_, lines, err := s.loadLocked()
	if err != nil {
		return 0, err
	}
	lines = append(lines, line)
	size := 0
	for _, l := range lines {
		size += len(l) + 1
	}
	for len(lines) > spoolMost || size > spoolBytesMost {
		size -= len(lines[0]) + 1
		lines = lines[1:]
		dropped++
	}
	return dropped, s.writeLocked(lines)
}

// appendLocked adds line at the end of the file when that stays within the bounds (counting every line, bad ones too)
// and the file ends with a whole line. ok false: add rewrites the file instead (there is none yet, a bound is reached,
// or a torn last line from a crash is to go).
func (s *Spool) appendLocked(line []byte) (ok bool, err error) {
	f, err := os.OpenFile(s.path, os.O_RDWR|os.O_APPEND, 0)
	if os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	defer f.Close()
	count, size, last := 0, 0, byte('\n')
	buf := make([]byte, 32<<10)
	for {
		k, err := f.Read(buf)
		if k > 0 {
			count += bytes.Count(buf[:k], []byte{'\n'})
			size, last = size+k, buf[k-1]
		}
		if err == io.EOF {
			break
		} else if err != nil {
			return false, err
		}
	}
	if last != '\n' || count+1 > spoolMost || size+len(line)+1 > spoolBytesMost {
		return false, nil
	}
	if _, err = f.Write(append(line, '\n')); err == nil {
		err = f.Sync()
	}
	if err != nil {
		_ = f.Truncate(int64(size)) // not kept: leave no part of it
		return false, err
	}
	return true, nil
}

// failed counts a failed replay of id and says whether it is to be dropped now.
func (s *Spool) failed(id string) (drop bool, err error) {
	spoolMu.Lock()
	defer spoolMu.Unlock()
	entries, lines, err := s.loadLocked()
	if err != nil {
		return false, err
	}
	kept := lines[:0]
	matched := false
	for i, x := range entries {
		if x.ID != id {
			kept = append(kept, lines[i])
			continue
		}
		matched = true
		if x.Tries++; x.Tries >= SpoolTriesMost {
			drop = true
			continue
		}
		b, err := json.Marshal(x)
		if err != nil {
			return false, err
		}
		kept = append(kept, b)
	}
	if !matched {
		return false, nil
	}
	return drop, s.writeLocked(kept)
}

// remove takes the entries ids out (delivered, or dropped), in one rewrite; none of them there writes nothing.
func (s *Spool) remove(ids ...string) error {
	spoolMu.Lock()
	defer spoolMu.Unlock()
	gone := make(map[string]bool, len(ids))
	for _, id := range ids {
		gone[id] = true
	}
	entries, lines, err := s.loadLocked()
	if err != nil {
		return err
	}
	kept := lines[:0]
	for i, x := range entries {
		if !gone[x.ID] {
			kept = append(kept, lines[i])
		}
	}
	if len(kept) == len(entries) {
		return nil
	}
	return s.writeLocked(kept)
}

// SpoolRemoveEvery bounds how far the file lags behind a replay: what it handed over leaves the file in one rewrite,
// once this many are due and when the pass ends. A node stopped in between sends at most these again, and the manager
// drops the repeats by spool_id.
const SpoolRemoveEvery = 64

// spoolRemovals collects the entries a replay pass is done with (sp.remove once SpoolRemoveEvery are due, and at flush).
type spoolRemovals struct {
	sp   *Spool
	logf func(string, ...any)
	ids  []string
}

func (r *spoolRemovals) add(id string) {
	if r.ids = append(r.ids, id); len(r.ids) >= SpoolRemoveEvery {
		r.flush()
	}
}

func (r *spoolRemovals) flush() {
	if len(r.ids) == 0 {
		return
	}
	if err := r.sp.remove(r.ids...); err != nil {
		r.logf("spool: %v", err)
	}
	r.ids = r.ids[:0]
}

// writeLocked replaces the file with lines (atomically: a crash leaves the old file or the new one); none removes it.
func (s *Spool) writeLocked(lines [][]byte) error {
	s.rewrites++
	if len(lines) == 0 {
		if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	_ = os.Remove(tmp) // a leftover keeps its mode through O_TRUNC
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for _, l := range lines {
		_, _ = w.Write(l)
		_ = w.WriteByte('\n')
	}
	if err := w.Flush(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (s *Spool) SetLogger(logf func(string, ...any)) { s.logf = logf }
func NewEntry(id string, at time.Time, kind string, req nodeclient.Request) spoolEntry {
	return spoolEntry{ID: id, At: at, Kind: kind, Request: req}
}
