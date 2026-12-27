package main

import (
	"context"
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
	maxReceiptEntries    = 256
	maxReceiptStoreBytes = 2 << 20
	maxRequestIDBytes    = 128
	maxReceiptTextRunes  = 1024
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

func (r writeReceipt) matches(key, legacyKey string) bool {
	if r.Key == key {
		return true
	}
	return legacyKey != "" && r.Key == legacyKey
}

type writeStore struct {
	mu      sync.Mutex
	path    string
	entries map[string]writeReceipt
}

func newWriteStore(path string) *writeStore {
	return &writeStore{path: path, entries: map[string]writeReceipt{}}
}

func validRequestID(id string) error {
	if len(id) == 0 || len(id) > maxRequestIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errors.New("request_id must be nonempty and at most 128 bytes")
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("request_id contains unsupported control characters")
		}
	}
	return nil
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path, err := pluginkit.JoinUnder(dir, "write-receipts.json")
	if err != nil {
		return nil, errors.New("Shortcut write receipts path is invalid")
	}
	s := newWriteStore(path)
	lstatInfo, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 || !lstatInfo.Mode().IsRegular() {
		return nil, errors.New("Shortcut write receipts path must be a regular file")
	}
	f, err := os.Open(s.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fstatInfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fstatInfo.Mode().IsRegular() || !os.SameFile(lstatInfo, fstatInfo) {
		return nil, errors.New("Shortcut write receipts path must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptStoreBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptStoreBytes || json.Unmarshal(data, &s.entries) != nil || s.entries == nil {
		return nil, errors.New("Shortcut write receipts are invalid")
	}
	if len(s.entries) > maxReceiptEntries {
		return nil, errors.New("invalid write receipt")
	}
	for id, r := range s.entries {
		if validRequestID(id) != nil || strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

func (s *writeStore) checkEntryLocked(id, key, legacyKey string) (string, bool, error) {
	if old, ok := s.entries[id]; ok {
		if !old.matches(key, legacyKey) {
			return "", false, errors.New("request_id was already used for different Shortcut parameters")
		}
		if old.Status == "done" {
			return old.Text, true, nil
		}
		return "", false, errors.New("the previous Shortcut change has an unknown outcome; inspect it before retrying")
	}
	if len(s.entries) >= maxReceiptEntries {
		return "", false, errors.New("Shortcut write receipt history is full; preserve it before more changes")
	}
	return "", false, nil
}

func (s *writeStore) lookup(id, key, legacyKey string) (string, bool, error) {
	if err := validRequestID(id); err != nil {
		return "", false, err
	}
	if strings.TrimSpace(key) == "" {
		return "", false, errors.New("write receipt key must be nonempty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkEntryLocked(id, key, legacyKey)
}

func (s *writeStore) reserve(id, key, legacyKey string) (string, bool, writeReceipt, error) {
	if err := validRequestID(id); err != nil {
		return "", false, writeReceipt{}, err
	}
	if strings.TrimSpace(key) == "" {
		return "", false, writeReceipt{}, errors.New("write receipt key must be nonempty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if text, done, err := s.checkEntryLocked(id, key, legacyKey); err != nil || done {
		return text, done, writeReceipt{}, err
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		return "", false, writeReceipt{}, err
	}
	return "", false, pending, nil
}

func (s *writeStore) complete(id string, pending writeReceipt, text string) (string, error) {
	text = clipText(text, maxReceiptTextRunes)
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.entries[id]
	if !ok || cur.Status != "pending" || cur.Key != pending.Key {
		return "", errors.New("the Shortcut change may have completed; inspect it before retrying")
	}
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: time.Now().UTC(), Text: text}
	if err := s.write(); err != nil {
		s.entries[id] = pending
		return "", fmt.Errorf("the Shortcut change may have completed; inspect it before retrying: %w", err)
	}
	return text, nil
}

func (s *writeStore) commitWithKeys(ctx context.Context, id, key, legacyKey string, preflight func() error, fn func() (string, error)) (string, bool, error) {
	if text, done, err := s.lookup(id, key, legacyKey); err != nil || done {
		return text, done, err
	}
	if preflight != nil {
		if err := preflight(); err != nil {
			return "", false, err
		}
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
	}
	text, done, pending, err := s.reserve(id, key, legacyKey)
	if err != nil || done {
		return text, done, err
	}
	text, err = fn()
	if err != nil {
		return "", false, fmt.Errorf("Shortcut change outcome is unknown; inspect it before retrying: %w", err)
	}
	saved, err := s.complete(id, pending, text)
	return saved, false, err
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitWithKeys(context.Background(), id, key, "", nil, fn)
	return text, err
}

func (s *writeStore) write() error {
	if s.path == "" {
		return nil
	}
	if info, err := os.Lstat(s.path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("Shortcut write receipts path must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptStoreBytes {
		return errors.New("Shortcut write receipts exceed size limit")
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
