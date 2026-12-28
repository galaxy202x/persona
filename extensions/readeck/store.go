package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxRequestIDBytes   = 128
	maxReceiptEntries   = 256
	maxReceiptStoreSize = 2 << 20
)

var (
	errReceiptMismatch = errors.New("request_id was already used for different Readeck parameters")
	errOutcomeUnknown  = errors.New("the previous Readeck change has an unknown outcome; inspect it before retrying")
	errHistoryFull     = errors.New("Readeck write receipt history is full; preserve it before more changes")
)

// validRequestID bounds the id that names a write receipt. The same id is the
// in-memory map key and the persisted JSON object key, so it must be valid
// UTF-8 and short enough to survive the on-disk length validation.
func validRequestID(id string) error {
	if len(id) == 0 || len(id) > maxRequestIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	return nil
}

// receiptKeyDigest bounds the persisted key regardless of how large the
// arguments are. Callers may pass arguments whose validated labels still carry
// long whitespace runs, and storing that text verbatim could inflate one
// receipt entry past the per-entry load limit.
func receiptKeyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// receiptKeyMatches accepts the current digest and receipts written by older
// versions that stored the plaintext name+JSON key.
func receiptKeyMatches(stored, digest, legacyKey string) bool {
	return stored == digest || (legacyKey != "" && stored == legacyKey)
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
	// writeFn overrides the file writer so tests can deterministically inject a
	// persistence failure without chmod tricks.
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

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, errors.New("Readeck data directory must be a real directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(dir); err != nil {
		return nil, err
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("Readeck data directory must be a real directory")
	}
	path := filepath.Join(dir, "write-receipts.json")
	s := newWriteStore(path)
	lstat, err := os.Lstat(path)
	if err == nil {
		if lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() {
			return nil, errors.New("Readeck write receipts path must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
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
	if !info.Mode().IsRegular() || info.Size() > maxReceiptStoreSize || (lstat != nil && !os.SameFile(lstat, info)) {
		return nil, errors.New("Readeck write receipts are invalid")
	}
	// Bound the read so an oversized file is never fully buffered before the
	// size check. The strict walker rejects duplicate receipt ids and folded
	// field keys at any nesting level before decoding into the map.
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptStoreSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptStoreSize || checkStrictJSONObject(data, maxReceiptStoreSize, false) != nil {
		return nil, errors.New("Readeck write receipts are invalid")
	}
	var rawEntries map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawEntries); err != nil || rawEntries == nil {
		return nil, errors.New("Readeck write receipts are invalid")
	}
	if len(rawEntries) > maxReceiptEntries {
		return nil, errors.New("Readeck write receipts are invalid")
	}
	for id, raw := range rawEntries {
		if err := validRequestID(id); err != nil {
			return nil, errors.New("invalid write receipt")
		}
		var r writeReceipt
		// A receipt entry is bounded by the whole store file, not the smaller
		// tool-argument cap; legacy plaintext keys can legitimately be larger
		// than an individual argument payload after JSON escaping.
		if err := decodeStrictObjectBounded(raw, &r, maxReceiptStoreSize); err != nil {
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
	digest := receiptKeyDigest(key)

	s.mu.Lock()
	// A write that is still in flight takes precedence over the pending
	// receipt: matching callers coalesce on it, different keys conflict.
	if flight, ok := s.inflight[id]; ok {
		if flight.key != digest {
			s.mu.Unlock()
			return "", errReceiptMismatch
		}
		if s.onWait != nil {
			s.onWait()
		}
		s.mu.Unlock()
		return waitForFlight(ctx, flight)
	}
	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if !receiptKeyMatches(old.Key, digest, key) {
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
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", err
	}
	pending := writeReceipt{Key: digest, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if werr := s.write(); werr != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", werr
	}
	flight := &inFlightWrite{key: digest, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	go func() {
		text, callErr := runWrite(fn)
		s.finishFlight(id, flight, pending, text, callErr)
	}()
	return waitForFlight(ctx, flight)
}

// waitForFlight blocks until the leader finishes or the caller's context ends.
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
		// The persisted receipt remains pending; no entry transition to done.
		flight.text, flight.err = "", fmt.Errorf("Readeck change outcome is unknown; inspect it before retrying: %w", callErr)
		close(flight.done)
		return
	}
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: text}
	if werr := s.write(); werr != nil {
		s.entries[id] = pending
		flight.text = ""
		flight.err = fmt.Errorf("the Readeck change may have completed; inspect it before retrying: %w", werr)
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
				return errors.New("Readeck write receipts path must be a regular file")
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
		return errors.New("Readeck write receipts exceed the size limit")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
