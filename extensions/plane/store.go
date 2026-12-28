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
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxReceipts             = 256
	maxReceiptFile          = 2 << 20
	maxRequestIDBytes       = 128
	maxDraftIDLen           = maxRequestIDBytes - len("ui-create:")
	maxReceiptTextBytes     = 4096
	maxReceiptTextJSONBytes = 6144
)

var (
	errInvalidRequestID = errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	errReceiptMismatch  = errors.New("request_id was already used for different Plane parameters")
	errUnknownOutcome   = errors.New("the previous Plane change has an unknown outcome; inspect it before retrying")
	errReceiptsFull     = errors.New("Plane write receipt history is full; preserve it before more changes")
)

// preWriteErr wraps an error that failed strictly before any remote write
// request was sent, allowing commitCtx to remove the pending receipt safely.
type preWriteErr struct{ err error }

func (e preWriteErr) Error() string { return e.err.Error() }
func (e preWriteErr) Unwrap() error { return e.err }

func asPreWriteErr(err error) error {
	if err == nil {
		return nil
	}
	return preWriteErr{err: err}
}

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type inFlightWrite struct {
	digest   string
	done     chan struct{}
	text     string
	err      error
	panicked bool
	panicVal any
}

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inFlightWrite
	writeFn  func(path string, data []byte) error
	onWait   func()
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inFlightWrite{},
	}
}

func validRequestID(id string) error {
	if len(id) == 0 || len(id) > maxRequestIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errInvalidRequestID
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("actions.do request_id contains unsupported control characters")
		}
	}
	return nil
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDLen || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return errors.New("draft is required")
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("draft ID contains unsupported characters")
		}
	}
	return nil
}

func receiptKeyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// receiptKeyMatches checks the hashed SHA-256 digest and keeps backward
// compatibility with legacy plaintext JSON keys stored on disk.
func receiptKeyMatches(stored, digest, legacyKey string) bool {
	return stored == digest || (legacyKey != "" && stored == legacyKey)
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, errors.New("Plane data directory must be a real directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(dir); err != nil {
		return nil, err
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("Plane data directory must be a real directory")
	}
	path, err := pluginkit.JoinUnder(dir, "write-receipts.json")
	if err != nil {
		return nil, errors.New("Plane write receipts path is invalid")
	}
	s := newWriteStore(path)
	linfo, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, errors.New("Plane write receipts path must be a regular file")
	}
	if linfo.Size() > maxReceiptFile {
		return nil, errors.New("Plane write receipts are invalid")
	}
	f, err := os.Open(s.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return nil, errors.New("Plane write receipts path must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptFile+1))
	if err != nil {
		return nil, err
	}
	// Top-level keys are case-sensitive request_ids; nested receipt fields are
	// Unicode SimpleFold duplicate-checked.
	if len(data) > maxReceiptFile || checkStrictJSONObject(data, maxReceiptFile, false, false) != nil ||
		json.Unmarshal(data, &s.entries) != nil || s.entries == nil {
		return nil, errors.New("Plane write receipts are invalid")
	}
	if len(s.entries) > maxReceipts {
		return nil, errors.New("invalid write receipt")
	}
	for id, r := range s.entries {
		if validRequestID(id) != nil || strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitCtx(context.Background(), id, key, key, fn)
	return text, err
}

// commitCtx executes fn at most once per request_id while releasing s.mu across
// network I/O. Overlapping calls with the same request_id and matching key
// singleflight on the leader and honor waiter context cancellation; parameter
// mismatches fail fast; distinct request_ids run concurrently. Disk write
// failures roll back in-memory state so memory never diverges from disk.
func (s *writeStore) commitCtx(ctx context.Context, id, key, legacyKey string, fn func() (string, error)) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("Plane write receipt store is unavailable")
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
		if flight.digest != digest {
			return "", false, errReceiptMismatch
		}
		return waitInFlight(ctx, flight, onWait, false)
	}
	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if !receiptKeyMatches(old.Key, digest, legacyKey) {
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
	if err := s.write(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, err
	}
	flight := &inFlightWrite{digest: digest, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	go s.runInFlight(id, pending, flight, fn)

	return waitInFlight(ctx, flight, nil, true)
}

func (s *writeStore) runInFlight(id string, pending writeReceipt, flight *inFlightWrite, fn func() (string, error)) {
	completed := false
	defer func() {
		if r := recover(); r != nil || !completed {
			s.mu.Lock()
			s.entries[id] = pending
			if s.inflight[id] == flight {
				flight.panicked = true
				flight.panicVal = r
				flight.err = errUnknownOutcome
				delete(s.inflight, id)
				close(flight.done)
			}
			s.mu.Unlock()
		}
	}()

	resText, callErr := fn()

	s.mu.Lock()
	defer s.mu.Unlock()
	if callErr != nil {
		var outErr error
		var pre preWriteErr
		if errors.As(callErr, &pre) {
			delete(s.entries, id)
			if werr := s.write(); werr != nil {
				// Keep memory aligned with the on-disk pending receipt when cleanup persistence fails.
				s.entries[id] = pending
			}
			outErr = pre.err
		} else {
			outErr = fmt.Errorf("Plane change outcome is unknown; inspect it before retrying: %w", callErr)
		}
		if s.inflight[id] == flight {
			flight.err = outErr
			delete(s.inflight, id)
			close(flight.done)
		}
		completed = true
		return
	}

	storedText := clipReceiptText(sanitizeInline(resText))
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: storedText}
	if werr := s.write(); werr != nil {
		// Roll back in-memory state to pending so retries stay aligned with disk.
		s.entries[id] = pending
		outErr := fmt.Errorf("the Plane change may have completed; inspect it before retrying: %w", werr)
		if s.inflight[id] == flight {
			flight.err = outErr
			delete(s.inflight, id)
			close(flight.done)
		}
		completed = true
		return
	}
	if s.inflight[id] == flight {
		flight.text = storedText
		delete(s.inflight, id)
		close(flight.done)
	}
	completed = true
}

func waitInFlight(ctx context.Context, flight *inFlightWrite, onWait func(), isLeader bool) (string, bool, error) {
	select {
	case <-flight.done:
		if flight.panicked {
			if isLeader && flight.panicVal != nil {
				panic(flight.panicVal)
			}
			return "", false, flight.err
		}
		if flight.err != nil {
			return "", false, flight.err
		}
		return flight.text, !isLeader, nil
	default:
	}
	if onWait != nil {
		onWait()
	}
	select {
	case <-flight.done:
		if flight.panicked {
			if isLeader && flight.panicVal != nil {
				panic(flight.panicVal)
			}
			return "", false, flight.err
		}
		if flight.err != nil {
			return "", false, flight.err
		}
		return flight.text, !isLeader, nil
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func (s *writeStore) write() error {
	if s.path == "" && s.writeFn == nil {
		return nil
	}
	if s.path != "" {
		if info, err := os.Lstat(s.path); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return errors.New("Plane write receipts path must be a regular file")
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
		return errors.New("Plane write receipts exceed maximum size")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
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
