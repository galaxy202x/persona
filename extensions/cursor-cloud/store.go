package main

import (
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
	maxReceiptTextBytes     = 4096
	maxReceiptTextJSONBytes = 6144 // 256 entries * ~6.5 KiB stays strictly below maxReceiptFile even with JSON escaping
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type writeStore struct {
	mu      sync.Mutex
	path    string
	entries map[string]writeReceipt
}

func newWriteStore(path string) *writeStore {
	return &writeStore{path: path, entries: map[string]writeReceipt{}}
}

func validReceiptID(id string) bool {
	if len(id) == 0 || len(id) > maxReceiptIDLen || strings.TrimSpace(id) == "" {
		return false
	}
	return strings.IndexFunc(id, unicode.IsControl) < 0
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
		return nil, errors.New("Cursor write receipts path must be a regular file")
	}
	if info.Size() > maxReceiptFile {
		return nil, errors.New("Cursor write receipts are invalid")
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
		return nil, errors.New("Cursor write receipts path must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptFile || json.Unmarshal(data, &s.entries) != nil || s.entries == nil || len(s.entries) > maxReceipts {
		return nil, errors.New("Cursor write receipts are invalid")
	}
	for id, r := range s.entries {
		if !validReceiptID(id) || strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

// commit runs fn at most once per request id; key (the parameters) is stored as a SHA-256 digest only.
func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitWithPreflight(id, key, nil, fn)
	return text, err
}

func (s *writeStore) lookupLocked(id, digest string) (text string, replayed bool, err error, found bool) {
	old, ok := s.entries[id]
	if !ok {
		return "", false, nil, false
	}
	if old.Key != digest {
		return "", false, errors.New("request_id was already used for different Cursor parameters"), true
	}
	if old.Status == "done" {
		return old.Text, true, nil, true
	}
	return "", false, errors.New("the previous Cursor change has an unknown outcome; inspect it before retrying"), true
}

// commitWithPreflight runs an optional read-only preflight outside the lock before persisting a pending receipt,
// executes fn outside the lock so independent request_ids do not block one another, and keeps memory aligned with disk
// when persistence fails.
func (s *writeStore) commitWithPreflight(id, key string, preflight func() error, fn func() (string, error)) (string, bool, error) {
	if !validReceiptID(id) {
		return "", false, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	sum := sha256.Sum256([]byte(key))
	digest := hex.EncodeToString(sum[:])

	s.mu.Lock()
	if text, replayed, err, found := s.lookupLocked(id, digest); found {
		s.mu.Unlock()
		return text, replayed, err
	}
	if len(s.entries) >= maxReceipts {
		s.mu.Unlock()
		return "", false, errors.New("Cursor write receipt history is full; preserve it before more changes")
	}
	if preflight == nil {
		pending := writeReceipt{Key: digest, Status: "pending", StartedAt: time.Now().UTC()}
		s.entries[id] = pending
		if err := s.write(); err != nil {
			delete(s.entries, id)
			s.mu.Unlock()
			return "", false, err
		}
		s.mu.Unlock()
		return s.finishCommit(id, pending, fn)
	}
	s.mu.Unlock()

	if err := preflight(); err != nil {
		return "", false, err
	}

	s.mu.Lock()
	if text, replayed, err, found := s.lookupLocked(id, digest); found {
		s.mu.Unlock()
		return text, replayed, err
	}
	if len(s.entries) >= maxReceipts {
		s.mu.Unlock()
		return "", false, errors.New("Cursor write receipt history is full; preserve it before more changes")
	}
	pending := writeReceipt{Key: digest, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, err
	}
	s.mu.Unlock()

	return s.finishCommit(id, pending, fn)
}

func (s *writeStore) finishCommit(id string, pending writeReceipt, fn func() (string, error)) (string, bool, error) {
	text, err := fn()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if definite(err) {
			delete(s.entries, id)
			if werr := s.write(); werr != nil {
				// Restore pending in memory so it stays aligned with the on-disk record.
				s.entries[id] = pending
			}
			return "", false, err
		}
		return "", false, fmt.Errorf("Cursor change outcome is unknown; inspect it before retrying: %w", err)
	}
	storedText := clipReceiptText(text)
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: time.Now().UTC(), Text: storedText}
	if err := s.write(); err != nil {
		// Roll back in-memory state to pending so replays stay consistent with disk.
		s.entries[id] = pending
		return "", false, fmt.Errorf("the Cursor change may have completed; inspect it before retrying: %w", err)
	}
	return storedText, false, nil
}

func (s *writeStore) write() error {
	if s.path == "" {
		return nil
	}
	if info, err := os.Lstat(s.path); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("Cursor write receipts path must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptFile {
		return errors.New("Cursor write receipts exceed maximum size")
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}

func clipReceiptText(text string) string {
	out := clipBytesUTF8(text, maxReceiptTextBytes)
	raw, err := json.Marshal(out)
	if err != nil || len(raw) <= maxReceiptTextJSONBytes {
		return out
	}
	// Shrink on UTF-8 boundaries until JSON-escaped representation fits maxReceiptTextJSONBytes.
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
	if len(text) <= maxBytes {
		return text
	}
	const ellipsis = "…"
	limit := max(0, maxBytes-len(ellipsis))
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + ellipsis
}

// definite reports an error after which Cursor certainly did not apply the change, so the same request may be retried.
func definite(err error) bool {
	var api *apiError
	return errors.Is(err, errNoKey) || errors.Is(err, errToken) || errors.Is(err, errForbidden) || errors.Is(err, errNoRun) || errors.Is(err, errNotFound) || errors.Is(err, errRateLimited) ||
		errors.Is(err, errForeignHost) || errors.As(err, &api) && api.Status >= 400 && api.Status < 500
}
