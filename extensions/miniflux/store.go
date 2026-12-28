package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxRequestIDBytes   = 128
	maxReceiptEntries   = 256
	maxReceiptStoreSize = 2 << 20
)

var (
	errReceiptMismatch = errors.New("request_id was already used for different Miniflux parameters")
	errOutcomeUnknown  = errors.New("the previous Miniflux change has an unknown outcome; inspect it before retrying")
	errHistoryFull     = errors.New("Miniflux write receipt history is full; preserve it before more changes")
)

// validRequestID bounds the id that names a write receipt. The same id is the
// in-memory map key and the persisted JSON object key, so it must be nonempty,
// valid UTF-8, free of control/bidi characters and short enough to survive the
// on-disk length validation.
func validRequestID(id string) error {
	if len(id) == 0 || len(id) > maxRequestIDBytes || strings.TrimSpace(id) == "" || !validIDCharacters(id) {
		return errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	return nil
}

// validIDCharacters rejects invalid UTF-8, C0/C1 control characters and the
// Unicode bidirectional formatting controls that can spoof an identifier.
func validIDCharacters(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || isBidiControl(r) {
			return false
		}
	}
	return true
}

func isBidiControl(r rune) bool {
	switch r {
	case 0x061C,
		0x200E, 0x200F, 0x202A, 0x202B, 0x202C, 0x202D, 0x202E,
		0x2066, 0x2067, 0x2068, 0x2069:
		return true
	}
	return false
}

// validDraftID validates the UI draft id that becomes part of a request id.
// Empty is allowed for list views; any leading, trailing or internal
// whitespace and control/bidi characters are rejected.
func validDraftID(draft string) bool {
	if draft == "" {
		return true
	}
	if !validIDCharacters(draft) {
		return false
	}
	for _, r := range draft {
		if unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

// inFlightWrite is the singleflight record for a request_id whose external
// write is running outside the store lock. Waiters block on done and share the
// leader's result.
type inFlightWrite struct {
	key  string
	done chan struct{}
	text string
	err  error
}

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inFlightWrite
	// writeFn overrides the file writer so tests can inject a deterministic
	// persistence failure without permission tricks.
	writeFn func(path string, data []byte) error
	// onWait is a test hook signalled when a caller joins an in-flight write.
	onWait func()
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inFlightWrite{},
	}
}

// ensureRealDir rejects symlinks and non-directories before creating the data
// directory, then re-checks the created entry so a replacement in the gap
// cannot redirect writes elsewhere.
func ensureRealDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("Miniflux data directory must be a real directory")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err = os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("Miniflux data directory must be a real directory")
	}
	return nil
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if err := ensureRealDir(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "write-receipts.json")
	s := newWriteStore(path)

	lstat, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// Nothing to read. Returning here (with lstat == nil) must stay ahead of
		// os.Open: a symlink planted in the Lstat-to-Open gap would otherwise be
		// followed and the SameFile identity check below would be skipped.
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() {
		return nil, errors.New("Miniflux write receipts path must be a regular file")
	}
	if lstat.Size() > maxReceiptStoreSize {
		return nil, errors.New("Miniflux write receipts are invalid")
	}

	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		// Removed in the Lstat-to-Open gap; no descriptor was opened to follow.
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	// lstat is non-nil here (its NotExist case returned above). Re-check through
	// the open descriptor and compare the inode to close the replacement window.
	if !info.Mode().IsRegular() || info.Size() > maxReceiptStoreSize || !os.SameFile(lstat, info) {
		return nil, errors.New("Miniflux write receipts are invalid")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptStoreSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptStoreSize || checkStrictJSONObject(data, maxReceiptStoreSize, false) != nil {
		return nil, errors.New("Miniflux write receipts are invalid")
	}

	var rawEntries map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawEntries); err != nil || rawEntries == nil {
		return nil, errors.New("Miniflux write receipts are invalid")
	}
	if len(rawEntries) > maxReceiptEntries {
		return nil, errors.New("Miniflux write receipts are invalid")
	}
	for id, raw := range rawEntries {
		if err := validRequestID(id); err != nil {
			return nil, errors.New("invalid write receipt")
		}
		var r writeReceipt
		if err := decodeStrictObject(raw, &r); err != nil {
			return nil, errors.New("invalid write receipt")
		}
		if strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
		s.entries[id] = r
	}
	return s, nil
}

// commit is the context-free wrapper used by tests and callers without a
// request context. Production actions use commitCtx so waiters can cancel.
func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	return s.commitCtx(context.Background(), id, key, fn)
}

// commitCtx runs fn at most once per request_id. The external write runs
// without holding the store lock, so unrelated request ids proceed
// concurrently. Callers sharing an in-flight id+key coalesce on its result; a
// caller whose context is cancelled stops waiting without aborting the leader
// or issuing another write. A different key for the same in-flight id fails
// immediately.
func (s *writeStore) commitCtx(ctx context.Context, id, key string, fn func() (string, error)) (text string, err error) {
	if err := validRequestID(id); err != nil {
		return "", err
	}
	if strings.TrimSpace(key) == "" {
		return "", errors.New("write receipt key is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	if flight, ok := s.inflight[id]; ok {
		if flight.key != key {
			s.mu.Unlock()
			return "", errReceiptMismatch
		}
		hook := s.onWait
		s.mu.Unlock()
		if hook != nil {
			hook()
		}
		return waitForFlight(ctx, flight)
	}
	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if old.Key != key {
			return "", errReceiptMismatch
		}
		if old.Status == "done" {
			return old.Text, nil
		}
		return "", errOutcomeUnknown
	}
	if len(s.entries) >= maxReceiptEntries {
		s.mu.Unlock()
		return "", errHistoryFull
	}
	// A canceled caller must not leave a pending receipt behind before the
	// external write is even started.
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", err
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if werr := s.write(); werr != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", werr
	}
	flight := &inFlightWrite{key: key, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	// The external write runs in its own goroutine, detached from the leader's
	// wait. Cancelling the leader's context only stops it waiting; the write and
	// its receipt transition still finish and wake every coalesced waiter.
	go func() {
		text, callErr := runWrite(fn)
		s.finishFlight(id, flight, pending, text, callErr)
	}()
	return waitForFlight(ctx, flight)
}

func waitForFlight(ctx context.Context, flight *inFlightWrite) (string, error) {
	select {
	case <-flight.done:
		return flight.text, flight.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// runWrite contains a panic from the external write so the leader can publish
// an unknown-outcome error and wake every waiter instead of crashing the
// process or leaving the in-flight record dangling.
func runWrite(fn func() (string, error)) (text string, err error) {
	defer func() {
		if r := recover(); r != nil {
			text = ""
			err = fmt.Errorf("%v", r)
		}
	}()
	return fn()
}

// finishFlight publishes the leader result under the lock, clears the
// in-flight record and wakes waiters. A failed completion write rolls the
// in-memory receipt back to pending so memory stays aligned with disk.
func (s *writeStore) finishFlight(id string, flight *inFlightWrite, pending writeReceipt, text string, callErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, ok := s.inflight[id]; ok && current == flight {
		delete(s.inflight, id)
	}
	if callErr != nil {
		flight.text, flight.err = "", fmt.Errorf("Miniflux change outcome is unknown; inspect it before retrying: %w", callErr)
		close(flight.done)
		return
	}
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: text}
	if werr := s.write(); werr != nil {
		s.entries[id] = pending
		flight.text = ""
		flight.err = fmt.Errorf("the Miniflux change may have completed; inspect it before retrying: %w", werr)
	} else {
		flight.text, flight.err = text, nil
	}
	close(flight.done)
}

func (s *writeStore) write() error {
	if s.path == "" && s.writeFn == nil {
		return nil
	}
	if s.path != "" {
		if info, err := os.Lstat(s.path); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return errors.New("Miniflux write receipts path must be a regular file")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptStoreSize {
		return errors.New("Miniflux write receipts exceed the size limit")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
