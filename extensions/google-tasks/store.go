package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxWriteReceipts        = 256
	maxReceiptFile          = 2 << 20
	maxReceiptIDLen         = 128
	maxActionSeedLen        = maxReceiptIDLen - len("ui-complete:")
	maxReceiptTextBytes     = 4096
	maxReceiptTextJSONBytes = 6144 // 256 entries * ~7 KiB stays strictly below maxReceiptFile
)

var (
	errNonRegularFile   = errors.New("storage path must be a regular file and not a symbolic link")
	errFileTooLarge     = errors.New("stored file exceeds maximum allowed size")
	errInvalidReceiptID = errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	errReceiptMismatch  = errors.New("request_id was already used for different task parameters")
	errUnknownOutcome   = errors.New("the previous Google Tasks change has an unknown outcome; inspect the task before retrying")
	errInflightAborted  = errors.New("the in-flight Google Tasks change aborted unexpectedly; inspect the task before retrying")
)

func ensurePrivateDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("empty data directory")
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errNonRegularFile
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errNonRegularFile
	}
	return nil
}

func checkRegularWriteTarget(path string) error {
	parent := filepath.Dir(path)
	if pinfo, err := os.Lstat(parent); err == nil {
		if pinfo.Mode()&os.ModeSymlink != 0 || !pinfo.IsDir() {
			return errNonRegularFile
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return errNonRegularFile
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func readRegularFileBounded(path string, maxBytes int64) ([]byte, error) {
	parent := filepath.Dir(path)
	if pinfo, err := os.Lstat(parent); err == nil {
		if pinfo.Mode()&os.ModeSymlink != 0 || !pinfo.IsDir() {
			return nil, errNonRegularFile
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNonRegularFile
	}
	if info.Size() > maxBytes {
		return nil, errFileTooLarge
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		return nil, errNonRegularFile
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errFileTooLarge
	}
	return data, nil
}

func validReceiptID(id string) bool {
	if len(id) == 0 || len(id) > maxReceiptIDLen || strings.TrimSpace(id) == "" {
		return false
	}
	return strings.IndexFunc(id, func(r rune) bool {
		return unicode.IsControl(r) || isUnsafeDisplayRune(r)
	}) < 0
}

func validActionSeed(seed string) bool {
	if len(seed) == 0 || len(seed) > maxActionSeedLen || strings.TrimSpace(seed) != seed {
		return false
	}
	return strings.IndexFunc(seed, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isUnsafeDisplayRune(r)
	}) < 0
}

func receiptKeyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// receiptKeyMatches compares against the current SHA-256 digest and preserves
// rolling-upgrade compatibility with legacy raw-JSON keys stored on disk.
func receiptKeyMatches(stored, rawKey, digest string) bool {
	return stored == digest || stored == rawKey
}

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	Text      string    `json:"text,omitempty"`
}

func (r writeReceipt) sortTime() time.Time {
	if !r.UpdatedAt.IsZero() {
		return r.UpdatedAt
	}
	return r.StartedAt
}

type inflightWrite struct {
	digest   string
	done     chan struct{}
	text     string
	err      error
	panicked bool
	panicVal any
}

type writeStore struct {
	mu             sync.Mutex
	path           string
	entries        map[string]writeReceipt
	inflight       map[string]*inflightWrite
	now            func() time.Time
	onInflightWait func(id string) // optional test hook fired right before waiting on an in-flight leader
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inflightWrite{},
		now:      func() time.Time { return time.Now().UTC() },
	}
}

func (s *writeStore) nowTime() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if err := ensurePrivateDir(dir); err != nil {
		return nil, err
	}
	s := newWriteStore(filepath.Join(dir, "write-receipts.json"))
	data, err := readRegularFileBounded(s.path, maxReceiptFile)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if errors.Is(err, errNonRegularFile) {
		return nil, errors.New("Google Tasks write receipts path must be a regular file")
	}
	if errors.Is(err, errFileTooLarge) {
		return nil, errors.New("Google Tasks write receipts are invalid; preserve and inspect the extension data")
	}
	if err != nil {
		return nil, err
	}
	if checkStrictJSONObject(data, maxReceiptFile, false) != nil ||
		json.Unmarshal(data, &s.entries) != nil || s.entries == nil || len(s.entries) > maxWriteReceipts {
		return nil, errors.New("Google Tasks write receipts are invalid; preserve and inspect the extension data")
	}
	for id, r := range s.entries {
		if !validReceiptID(id) || strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("Google Tasks write receipts have an invalid entry")
		}
	}
	return s, nil
}

// evictOldestDoneLocked removes the oldest completed ("done") receipts until len(s.entries) < maxWriteReceipts.
// Pending and in-flight receipts are never evicted. Returns the evicted entries (for rollback on disk write failure)
// or an error when no done receipts are available to evict.
func (s *writeStore) evictOldestDoneLocked() (map[string]writeReceipt, error) {
	if len(s.entries) < maxWriteReceipts {
		return nil, nil
	}
	type cand struct {
		id  string
		rec writeReceipt
	}
	done := make([]cand, 0, len(s.entries))
	for id, r := range s.entries {
		if r.Status == "done" {
			if _, active := s.inflight[id]; !active {
				done = append(done, cand{id: id, rec: r})
			}
		}
	}
	need := len(s.entries) - maxWriteReceipts + 1
	if len(done) < need {
		return nil, errors.New("Google Tasks write receipt history is full of pending changes; preserve it before more changes")
	}
	slices.SortFunc(done, func(a, b cand) int {
		if c := a.rec.sortTime().Compare(b.rec.sortTime()); c != 0 {
			return c
		}
		if c := a.rec.StartedAt.Compare(b.rec.StartedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	evicted := make(map[string]writeReceipt, need)
	for i := 0; i < need; i++ {
		evicted[done[i].id] = done[i].rec
		delete(s.entries, done[i].id)
	}
	return evicted, nil
}

// lookupRecorded checks whether id already has a persisted receipt without starting
// or reserving a new write. It returns (text, true, nil) on a matching "done" replay,
// ("", true, err) on a key mismatch or "pending" unknown outcome, and ("", false, nil)
// when id has not been recorded yet.
func (s *writeStore) lookupRecorded(id, key string) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("Google Tasks write store is not initialized")
	}
	if !validReceiptID(id) {
		return "", true, errInvalidReceiptID
	}
	digest := receiptKeyDigest(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous, ok := s.entries[id]; ok {
		if !receiptKeyMatches(previous.Key, key, digest) {
			return "", true, errReceiptMismatch
		}
		if previous.Status == "done" {
			return previous.Text, true, nil
		}
		return "", true, errUnknownOutcome
	}
	return "", false, nil
}

// commit runs fn at most once per request_id without holding the store lock across network I/O.
func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitContext(context.Background(), id, key, fn)
	return text, err
}

// commitContext executes fn at most once per request_id using a two-phase per-request singleflight protocol:
//   - Distinct request_ids and offline replays run concurrently without blocking across fn().
//   - Concurrent duplicates with matching request_id and key wait without holding s.mu, reuse the
//     first result, and unblock cleanly on waiter ctx cancellation or leader panic.
//   - Concurrent duplicates with mismatched parameters fail immediately.
//   - Failed disk persistence rolls back in-memory state (evictions or done->pending) so memory stays aligned with disk.
func (s *writeStore) commitContext(ctx context.Context, id, key string, fn func() (string, error)) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("Google Tasks write store is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !validReceiptID(id) {
		return "", false, errInvalidReceiptID
	}
	if fn == nil {
		return "", false, errors.New("missing Google Tasks write operation")
	}
	digest := receiptKeyDigest(key)

	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inflightWrite{}
	}
	if flight, ok := s.inflight[id]; ok {
		if flight.digest != digest {
			s.mu.Unlock()
			return "", false, errReceiptMismatch
		}
		hook := s.onInflightWait
		s.mu.Unlock()
		if hook != nil {
			hook(id)
		}
		select {
		case <-flight.done:
			if flight.panicked {
				return "", false, errInflightAborted
			}
			return flight.text, false, flight.err
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}
	if previous, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if !receiptKeyMatches(previous.Key, key, digest) {
			return "", false, errReceiptMismatch
		}
		if previous.Status == "done" {
			return previous.Text, false, nil
		}
		return "", false, errUnknownOutcome
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", false, err
	}
	evicted, err := s.evictOldestDoneLocked()
	if err != nil {
		s.mu.Unlock()
		return "", false, err
	}
	startedAt := s.nowTime()
	pending := writeReceipt{Key: digest, Status: "pending", StartedAt: startedAt, UpdatedAt: startedAt}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		for k, v := range evicted {
			s.entries[k] = v
		}
		s.mu.Unlock()
		return "", false, err
	}
	flight := &inflightWrite{digest: digest, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	go s.runInflight(id, pending, flight, fn)
	return s.waitLeader(ctx, flight)
}

func (s *writeStore) waitLeader(ctx context.Context, flight *inflightWrite) (string, bool, error) {
	result := func() (string, bool, error) {
		if flight.panicked {
			if flight.panicVal != nil {
				panic(flight.panicVal)
			}
			return "", true, errInflightAborted
		}
		return flight.text, true, flight.err
	}
	select {
	case <-flight.done:
		return result()
	default:
	}
	select {
	case <-flight.done:
		return result()
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func (s *writeStore) runInflight(id string, pending writeReceipt, flight *inflightWrite, fn func() (string, error)) {
	panicked := true
	defer func() {
		if r := recover(); r != nil {
			s.mu.Lock()
			flight.panicked = true
			flight.panicVal = r
			delete(s.inflight, id)
			close(flight.done)
			s.mu.Unlock()
			return
		}
		if panicked {
			s.mu.Lock()
			flight.panicked = true
			delete(s.inflight, id)
			close(flight.done)
			s.mu.Unlock()
		}
	}()

	text, err := fn()
	panicked = false

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		outErr := fmt.Errorf("Google Tasks change outcome is unknown; inspect it before retrying: %w", err)
		flight.err = outErr
		delete(s.inflight, id)
		close(flight.done)
		return
	}
	storedText := clipReceiptText(text)
	finishedAt := s.nowTime()
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, UpdatedAt: finishedAt, Text: storedText}
	if werr := s.write(); werr != nil {
		// Roll back in-memory state to pending so replays stay consistent with disk.
		s.entries[id] = pending
		outErr := fmt.Errorf("the Google Tasks change may have completed; inspect it before retrying: %w", werr)
		flight.err = outErr
		delete(s.inflight, id)
		close(flight.done)
		return
	}
	flight.text = storedText
	delete(s.inflight, id)
	close(flight.done)
}

func (s *writeStore) write() error {
	if s.path == "" {
		return nil
	}
	if err := checkRegularWriteTarget(s.path); err != nil {
		return errors.New("Google Tasks write receipts path must be a regular file")
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptFile {
		return errors.New("Google Tasks write receipts exceed maximum size")
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}

func clipReceiptText(text string) string {
	out := clipBytesUTF8(text, maxReceiptTextBytes)
	raw, err := json.Marshal(out)
	if err != nil || len(raw) <= maxReceiptTextJSONBytes {
		return out
	}
	lo, hi := 0, len(out)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		cand := clipBytesUTF8(out, mid)
		if b, merr := json.Marshal(cand); merr == nil && len(b) <= maxReceiptTextJSONBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return clipBytesUTF8(out, lo)
}

func clipBytesUTF8(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	const ellipsis = "…"
	if maxBytes < len(ellipsis) {
		return ""
	}
	cut := maxBytes - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + ellipsis
}
