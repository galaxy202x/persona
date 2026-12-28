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
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxReceipts             = 256
	maxReceiptFile          = 2 << 20
	maxReceiptIDLen         = 128
	maxDraftIDLen           = maxReceiptIDLen - len("ui-complete:")
	maxReceiptTextBytes     = 4096
	maxReceiptTextJSONBytes = 6144 // 256 entries * ~7 KiB stays strictly below maxReceiptFile
)

var (
	errInvalidReceiptID = errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	errReceiptMismatch  = errors.New("request_id was already used for different task parameters")
	errUnknownOutcome   = errors.New("the previous Todoist change has an unknown outcome; inspect the task before retrying")
	errInflightAborted  = errors.New("the in-flight Todoist change aborted unexpectedly; inspect the task before retrying")
	errReceiptsFull     = errors.New("Todoist write receipt history is full; preserve it before more changes")
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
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
	onInflightWait func(id string) // optional test hook fired right before waiting on an in-flight leader
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inflightWrite{},
	}
}

func validReceiptID(id string) bool {
	if len(id) == 0 || len(id) > maxReceiptIDLen || strings.TrimSpace(id) == "" {
		return false
	}
	return strings.IndexFunc(id, func(r rune) bool {
		return unicode.IsControl(r) || isUnsafeDisplayRune(r)
	}) < 0
}

func validDraftID(id string) bool {
	if len(id) == 0 || len(id) > maxDraftIDLen || strings.TrimSpace(id) != id {
		return false
	}
	return strings.IndexFunc(id, func(r rune) bool {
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

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := newWriteStore(filepath.Join(dir, "write-receipts.json"))
	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("Todoist write receipts path must be a regular file")
	}
	if info.Size() > maxReceiptFile {
		return nil, errors.New("Todoist write receipts are invalid; preserve and inspect the extension data")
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
	if !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		return nil, errors.New("Todoist write receipts path must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptFile || checkStrictJSONObject(data, maxReceiptFile, false, false) != nil ||
		json.Unmarshal(data, &s.entries) != nil || s.entries == nil || len(s.entries) > maxReceipts {
		return nil, errors.New("Todoist write receipts are invalid; preserve and inspect the extension data")
	}
	for id, r := range s.entries {
		if !validReceiptID(id) || strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("Todoist write receipts have an invalid entry")
		}
	}
	return s, nil
}

func (s *writeStore) lookupRecorded(id, key string) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("Todoist write store is not initialized")
	}
	if !validReceiptID(id) {
		return "", true, errInvalidReceiptID
	}
	digest := receiptKeyDigest(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, ok := s.entries[id]
	if !ok {
		return "", false, nil
	}
	if !receiptKeyMatches(previous.Key, key, digest) {
		return "", true, errReceiptMismatch
	}
	if previous.Status == "done" {
		return previous.Text, true, nil
	}
	return "", true, errUnknownOutcome
}

// commit runs fn at most once per request_id without holding the store lock across network I/O.
func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitContext(context.Background(), id, key, fn)
	return text, err
}

// commitContext executes fn at most once per request_id:
//   - Distinct request_ids execute concurrently without blocking one another across fn().
//   - Concurrent duplicates with the same request_id and matching key wait for the in-flight
//     leader without holding s.mu and reuse its first result (or unblock on ctx cancellation
//     or unexpected leader panic).
//   - Failed disk persistence rolls back in-memory state so memory never diverges from disk.
//   - commit never assumes that a failed response proves that no remote change occurred.
func (s *writeStore) commitContext(ctx context.Context, id, key string, fn func() (string, error)) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("Todoist write store is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !validReceiptID(id) {
		return "", false, errInvalidReceiptID
	}
	if fn == nil {
		return "", false, errors.New("missing Todoist write operation")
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
	if len(s.entries) >= maxReceipts {
		s.mu.Unlock()
		return "", false, errReceiptsFull
	}
	pending := writeReceipt{Key: digest, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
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
		outErr := fmt.Errorf("Todoist change outcome is unknown; inspect it before retrying: %w", err)
		flight.err = outErr
		delete(s.inflight, id)
		close(flight.done)
		return
	}
	storedText := clipReceiptText(text)
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: time.Now().UTC(), Text: storedText}
	if werr := s.write(); werr != nil {
		// Roll back in-memory state to pending so replays stay consistent with disk.
		s.entries[id] = pending
		outErr := fmt.Errorf("the Todoist change may have completed; inspect it before retrying: %w", werr)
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
	if info, err := os.Lstat(s.path); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("Todoist write receipts path must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptFile {
		return errors.New("Todoist write receipts exceed maximum size")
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
