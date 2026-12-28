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
	errReceiptMismatch  = errors.New("request_id was already used for different YouTrack parameters")
	errUnknownOutcome   = errors.New("the previous YouTrack change has an unknown outcome; inspect it before retrying")
	errReceiptsFull     = errors.New("YouTrack write receipt history is full; preserve it before more changes")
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
}

type callResult struct {
	text     string
	err      error
	panicked bool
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

// storedReceiptKey keeps the action name readable while replacing the unbounded
// argument JSON with a fixed-size digest. The prefix before the first colon is
// the action name (e.g. youtrack_create_issue).
func storedReceiptKey(canonicalKey string) string {
	digest := receiptKeyDigest(canonicalKey)
	if i := strings.IndexByte(canonicalKey, ':'); i >= 0 {
		return canonicalKey[:i] + ":" + digest
	}
	return digest
}

// receiptKeyMatches accepts the new action-prefixed digest and keeps backward
// compatibility with legacy plaintext keys stored on disk.
func receiptKeyMatches(stored, storedKey, legacyKey string) bool {
	return stored == storedKey || (legacyKey != "" && stored == legacyKey)
}

func resolveWriteStorePath(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New("YouTrack data directory must be a real directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if info, err := os.Lstat(dir); err != nil {
		return "", err
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("YouTrack data directory must be a real directory")
	}
	path, err := pluginkit.JoinUnder(dir, "write-receipts.json")
	if err != nil {
		return "", errors.New("YouTrack write receipts path is invalid")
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
	linfo, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, errors.New("YouTrack write receipts path must be a regular file")
	}
	if linfo.Size() > maxReceiptFile {
		return nil, errors.New("YouTrack write receipts are invalid")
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
		return nil, errors.New("YouTrack write receipts path must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptFile+1))
	if err != nil {
		return nil, err
	}
	// Top-level keys are case-sensitive request_ids; nested receipt fields are
	// Unicode SimpleFold duplicate-checked.
	if len(data) > maxReceiptFile || checkStrictJSONObject(data, maxReceiptFile, false, false) != nil ||
		json.Unmarshal(data, &s.entries) != nil || s.entries == nil {
		return nil, errors.New("YouTrack write receipts are invalid")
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
// mismatches fail fast; distinct request_ids run concurrently. The network write
// runs in an independent goroutine with its own recover, so a leader returning
// on context cancellation never leaves waiters blocked or panics the process.
// Disk write failures roll back in-memory state so memory never diverges from disk.
func (s *writeStore) commitCtx(ctx context.Context, id, key, legacyKey string, fn func() (string, error)) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("YouTrack write receipt store is unavailable")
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
	storedKey := storedReceiptKey(key)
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
		text, err := waitFlight(ctx, flight, onWait)
		return text, true, err
	}
	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if !receiptKeyMatches(old.Key, storedKey, legacyKey) {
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
	pending := writeReceipt{Key: storedKey, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, err
	}
	flight := &inFlightWrite{digest: digest, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	resultCh := make(chan callResult, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				resultCh <- callResult{err: errUnknownOutcome, panicked: true}
			}
		}()
		text, err := fn()
		resultCh <- callResult{text: text, err: err}
	}()
	go s.finish(id, flight, pending, resultCh)

	text, err := waitFlight(ctx, flight, nil)
	// The leader performed the first write, so it must report replayed=false;
	// only overlapping waiters and done-receipt cache hits report true.
	return text, false, err
}

func (s *writeStore) finish(id string, flight *inFlightWrite, pending writeReceipt, resultCh <-chan callResult) {
	res := <-resultCh
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(flight.done)

	if res.panicked || res.err != nil {
		if res.panicked {
			flight.panicked = true
		}
		var pre preWriteErr
		if res.err != nil && errors.As(res.err, &pre) {
			delete(s.entries, id)
			if werr := s.write(); werr != nil {
				// Keep memory aligned with the on-disk pending receipt when cleanup persistence fails.
				s.entries[id] = pending
			}
			flight.err = pre.err
		} else {
			flight.err = fmt.Errorf("YouTrack change outcome is unknown; inspect it before retrying: %w", res.err)
		}
	} else {
		storedText := clipReceiptText(sanitizeInline(res.text))
		s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: storedText}
		if werr := s.write(); werr != nil {
			// Roll back in-memory state to pending so retries stay aligned with disk.
			s.entries[id] = pending
			flight.err = fmt.Errorf("the YouTrack change may have completed; inspect it before retrying: %w", werr)
		} else {
			flight.text = storedText
		}
	}
	if s.inflight[id] == flight {
		delete(s.inflight, id)
	}
}

func waitFlight(ctx context.Context, flight *inFlightWrite, onWait func()) (string, error) {
	select {
	case <-flight.done:
		if flight.panicked || flight.err != nil {
			return "", flight.err
		}
		return flight.text, nil
	default:
	}
	if onWait != nil {
		onWait()
	}
	select {
	case <-flight.done:
		if flight.panicked || flight.err != nil {
			return "", flight.err
		}
		return flight.text, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *writeStore) write() error {
	if s.path == "" && s.writeFn == nil {
		return nil
	}
	if s.path != "" {
		if info, err := os.Lstat(s.path); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return errors.New("YouTrack write receipts path must be a regular file")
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
		return errors.New("YouTrack write receipts exceed maximum size")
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
