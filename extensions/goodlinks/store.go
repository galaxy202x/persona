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
	maxReceipts         = 256
	maxReceiptFile      = 2 << 20
	backgroundWriteWait = 30 * time.Second
	maxRequestIDBytes   = 128
	uiReadPrefix        = "ui-read:"
	uiStarPrefix        = "ui-star:"
	// maxDraftIDLen leaves room for the UI request-id prefix so a page state can
	// never grow the persisted request id past maxRequestIDBytes and brick the
	// next store open.
	maxDraftIDLen = maxRequestIDBytes - len(uiReadPrefix)
)

var (
	errInvalidRequestID = errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	errReceiptMismatch  = errors.New("request_id was already used for different GoodLinks parameters")
	errUnknownOutcome   = errors.New("the previous GoodLinks change has an unknown outcome; inspect it before retrying")
	errReceiptsFull     = errors.New("GoodLinks write receipt history is full; preserve it before more changes")
	errStoreUnavailable = errors.New("GoodLinks write receipt store is unavailable")
	errReceiptKeyLarge  = errors.New("GoodLinks write receipt key is too large")
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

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
	// writeFn is a deterministic test seam for forcing a persist failure.
	writeFn func(path string, data []byte) error
	// onWait is copied under the lock and invoked outside it before parking on
	// an in-flight write; it is a test synchronization hook.
	onWait func()
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inFlightWrite{},
	}
}

func validRequestID(id string) error {
	if len(id) == 0 || len(id) > maxRequestIDBytes || !utf8.ValidString(id) || hasUnsafeRune(id) {
		return errInvalidRequestID
	}
	return nil
}

// validDraftID validates the page draft id before it is prefixed into a
// request id. Empty is allowed for states that are not on a detail action.
func validDraftID(id string) bool {
	if id == "" {
		return true
	}
	return utf8.ValidString(id) && len(id) <= maxDraftIDLen && !hasUnsafeRune(id)
}

// receiptKeyDigest bounds the persisted key regardless of argument size.
func receiptKeyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// receiptKeyMatches accepts the current digest and plaintext keys written by
// older versions, so existing receipts keep replaying.
func receiptKeyMatches(stored, digest, legacyKey string) bool {
	return stored == digest || (legacyKey != "" && stored == legacyKey)
}

// ensureSafeDir rejects a symlinked or non-directory data path before any
// receipt file is created or replaced.
func ensureSafeDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("GoodLinks data directory must be a real directory")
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
		return errors.New("GoodLinks data directory must be a real directory")
	}
	return nil
}

func resolveWriteStorePath(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	cleanDir := filepath.Clean(dir)
	if err := ensureSafeDir(cleanDir); err != nil {
		return "", err
	}
	path, err := pluginkit.JoinUnder(cleanDir, "write-receipts.json")
	if err != nil {
		return "", errors.New("GoodLinks write receipts path is invalid")
	}
	return path, nil
}

func openWriteStore(dir string) (*writeStore, error) {
	path, err := resolveWriteStorePath(dir)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return newWriteStore(""), nil
	}
	s := newWriteStore(path)

	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errors.New("GoodLinks write receipts path must be a regular file")
	}
	if info.Size() > maxReceiptFile {
		return nil, errors.New("GoodLinks write receipts are invalid")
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
		return nil, errors.New("GoodLinks write receipts path must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptFile {
		return nil, errors.New("GoodLinks write receipts are invalid")
	}
	// Root map keys are request ids and stay case-sensitive; nested receipt
	// fields are duplicate/fold checked.
	if err := checkStrictJSONObject(data, maxReceiptFile, true); err != nil {
		return nil, errors.New("GoodLinks write receipts are invalid")
	}
	var rawEntries map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawEntries); err != nil || rawEntries == nil {
		return nil, errors.New("GoodLinks write receipts are invalid")
	}
	if len(rawEntries) > maxReceipts {
		return nil, errors.New("invalid write receipt")
	}
	entries := make(map[string]writeReceipt, len(rawEntries))
	for id, raw := range rawEntries {
		var r writeReceipt
		if err := decodeStrictObject(raw, maxReceiptFile, &r, true,
			"key", "status", "started_at", "text"); err != nil {
			return nil, errors.New("invalid write receipt")
		}
		if validRequestID(id) != nil || strings.TrimSpace(r.Key) == "" ||
			(r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
		entries[id] = r
	}
	s.entries = entries
	return s, nil
}

// commit is the context-free wrapper retained for callers that do not need
// cancellation.
func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitCtx(context.Background(), id, key,
		func(context.Context) (string, error) { return fn() })
	return text, err
}

// commitCtx runs fn at most once per request_id. The global lock is released
// across network I/O: distinct ids run concurrently, same id + same key merges
// overlapping callers onto one leader, and same id + different key conflicts
// immediately. It returns replayed=true for waiters and done-cache hits.
func (s *writeStore) commitCtx(
	ctx context.Context,
	id, key string,
	fn func(context.Context) (string, error),
) (text string, replayed bool, err error) {
	if s == nil {
		return "", false, errStoreUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validRequestID(id); err != nil {
		return "", false, err
	}
	if strings.TrimSpace(key) == "" {
		return "", false, errors.New("write receipt key must be nonempty")
	}
	if len(key) > maxArgsBytes {
		return "", false, errReceiptKeyLarge
	}
	if fn == nil {
		return "", false, errors.New("write operation is missing")
	}
	digest := receiptKeyDigest(key)

	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inFlightWrite{}
	}
	if flight, active := s.inflight[id]; active {
		onWait := s.onWait
		s.mu.Unlock()
		if flight.key != digest {
			return "", false, errReceiptMismatch
		}
		text, err = waitFlight(ctx, flight, onWait)
		return text, true, err
	}
	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if !receiptKeyMatches(old.Key, digest, key) {
			return "", false, errReceiptMismatch
		}
		if old.Status == "done" {
			return old.Text, true, nil
		}
		return "", false, errUnknownOutcome
	}
	if len(s.entries) >= maxReceipts {
		s.mu.Unlock()
		return "", false, errReceiptsFull
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", false, err
	}
	pending := writeReceipt{Key: digest, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.writeLocked(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, err
	}
	flight := &inFlightWrite{key: digest, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	go s.run(ctx, id, flight, fn)

	text, err = waitFlight(ctx, flight, nil)
	// The leader performed the first write; report replayed=false so callers
	// invalidate the page exactly once.
	return text, false, err
}

// run executes the external write outside the store lock. It derives a
// detached, bounded background context only on the leader path, so cancelling
// the leader request neither cancels the shared write nor leaks a timer on
// non-leader paths. A panic is recovered and wakes waiters.
func (s *writeStore) run(parent context.Context, id string, flight *inFlightWrite, fn func(context.Context) (string, error)) {
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), backgroundWriteWait)
	defer cancel()

	text, err, panicked := func() (text string, err error, panicked bool) {
		defer func() {
			if r := recover(); r != nil {
				panicked = true
				err = errUnknownOutcome
			}
		}()
		text, err = fn(bgCtx)
		return text, err, false
	}()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight[id] == flight {
		delete(s.inflight, id)
	}
	switch {
	case panicked || err != nil:
		// The pending receipt stays on disk and in memory; a retry must not
		// repeat the external write blindly.
		flight.err = fmt.Errorf("%w: %v", errUnknownOutcome, err)
	default:
		prev := s.entries[id]
		s.entries[id] = writeReceipt{
			Key:       flight.key,
			Status:    "done",
			StartedAt: prev.StartedAt,
			Text:      text,
		}
		if werr := s.writeLocked(); werr != nil {
			// Roll memory back to the pending state that is already on disk so
			// the two cannot diverge into a false done receipt.
			s.entries[id] = prev
			flight.err = fmt.Errorf("the GoodLinks change may have completed; inspect it before retrying: %w", werr)
		} else {
			flight.text = text
		}
	}
	close(flight.done)
}

func waitFlight(ctx context.Context, flight *inFlightWrite, onWait func()) (string, error) {
	select {
	case <-flight.done:
		return flight.text, flight.err
	default:
	}
	if onWait != nil {
		onWait()
	}
	select {
	case <-flight.done:
		return flight.text, flight.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// write persists entries for direct callers and tests that do not hold the
// lock.
func (s *writeStore) write() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked()
}

// writeLocked persists entries; the caller must hold s.mu.
func (s *writeStore) writeLocked() error {
	if s.path == "" && s.writeFn == nil {
		return nil
	}
	if s.path != "" {
		if err := ensureSafeDir(filepath.Dir(s.path)); err != nil {
			return err
		}
		if info, err := os.Lstat(s.path); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return errors.New("GoodLinks write receipts path must be a regular file")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptFile {
		return errors.New("GoodLinks write receipts exceed maximum size")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
