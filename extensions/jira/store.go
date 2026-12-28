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

type inflightWrite struct {
	key       string
	legacyKey string
	done      chan struct{}
	closed    bool
	text      string
	err       error
	panicked  bool
	panicVal  any
}

func (w *inflightWrite) closeLocked(text string, err error) {
	if w.closed {
		return
	}
	w.text = text
	w.err = err
	w.closed = true
	close(w.done)
}

func (w *inflightWrite) matches(key, legacyKey string) bool {
	if w.key == key {
		return true
	}
	return legacyKey != "" && (w.key == legacyKey || w.legacyKey == legacyKey)
}

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inflightWrite
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inflightWrite{},
	}
}

func validRequestID(id string) error {
	if len(id) == 0 || len(id) > maxRequestIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errors.New("actions.do needs a nonempty request_id of at most 128 characters")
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
		return nil, errors.New("Jira write receipts path is invalid")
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
		return nil, errors.New("Jira write receipts path must be a regular file")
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
		return nil, errors.New("Jira write receipts path must be a regular file")
	}
	if fstatInfo.Size() > maxReceiptStoreBytes {
		return nil, errors.New("Jira write receipts are invalid")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptStoreBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptStoreBytes {
		return nil, errors.New("Jira write receipts are invalid")
	}
	if err := decodeReceiptStore(data, &s.entries); err != nil || s.entries == nil {
		return nil, errors.New("Jira write receipts are invalid")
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

func (s *writeStore) ensureInitLocked() {
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inflightWrite{}
	}
}

func (s *writeStore) checkStateLocked(id, key, legacyKey string) (string, bool, *inflightWrite, error) {
	s.ensureInitLocked()
	if active, ok := s.inflight[id]; ok {
		if !active.matches(key, legacyKey) {
			return "", false, nil, errors.New("request_id was already used for different Jira parameters")
		}
		return "", false, active, nil
	}
	if old, ok := s.entries[id]; ok {
		if !old.matches(key, legacyKey) {
			return "", false, nil, errors.New("request_id was already used for different Jira parameters")
		}
		if old.Status == "done" {
			return old.Text, true, nil, nil
		}
		return "", false, nil, errors.New("the previous Jira change has an unknown outcome; inspect it before retrying")
	}
	if len(s.entries) >= maxReceiptEntries {
		return "", false, nil, errors.New("Jira write receipt history is full; preserve it before more changes")
	}
	return "", false, nil, nil
}

func (s *writeStore) lookupOrJoin(id, key, legacyKey string) (string, bool, *inflightWrite, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkStateLocked(id, key, legacyKey)
}

func (s *writeStore) reserveOrJoin(ctx context.Context, id, key, legacyKey string) (string, bool, *inflightWrite, *inflightWrite, writeReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if text, done, active, err := s.checkStateLocked(id, key, legacyKey); err != nil || done || active != nil {
		return text, done, active, nil, writeReceipt{}, err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", false, nil, nil, writeReceipt{}, err
		}
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		return "", false, nil, nil, writeReceipt{}, err
	}
	own := &inflightWrite{key: key, legacyKey: legacyKey, done: make(chan struct{})}
	s.inflight[id] = own
	return "", false, nil, own, pending, nil
}

func (s *writeStore) abortInflight(id string, own *inflightWrite, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight[id] == own {
		delete(s.inflight, id)
	}
	own.closeLocked("", err)
}

func (s *writeStore) abortInflightPanic(id string, own *inflightWrite, panicVal any, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight[id] == own {
		delete(s.inflight, id)
	}
	own.panicked = true
	own.panicVal = panicVal
	own.closeLocked("", err)
}

func (s *writeStore) completeInflight(id string, own *inflightWrite, pending writeReceipt, text string) (string, error) {
	text = clipText(text, maxReceiptTextRunes)
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.entries[id]
	if !ok || cur.Status != "pending" || cur.Key != pending.Key {
		err := errors.New("the Jira change may have completed; inspect it before retrying")
		if s.inflight[id] == own {
			delete(s.inflight, id)
		}
		own.closeLocked("", err)
		return "", err
	}
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: time.Now().UTC(), Text: text}
	if err := s.write(); err != nil {
		// Roll back memory to pending so in-memory state stays consistent with disk.
		s.entries[id] = pending
		wrapped := fmt.Errorf("the Jira change may have completed; inspect it before retrying: %w", err)
		if s.inflight[id] == own {
			delete(s.inflight, id)
		}
		own.closeLocked("", wrapped)
		return "", wrapped
	}
	if s.inflight[id] == own {
		delete(s.inflight, id)
	}
	own.closeLocked(text, nil)
	return text, nil
}

func waitInflight(ctx context.Context, w *inflightWrite) (string, bool, error) {
	select {
	case <-w.done:
		return w.text, true, w.err
	default:
	}
	if ctx == nil {
		<-w.done
		return w.text, true, w.err
	}
	select {
	case <-w.done:
		return w.text, true, w.err
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func waitLeader(ctx context.Context, w *inflightWrite) (string, bool, error) {
	select {
	case <-w.done:
		if w.panicked {
			panic(w.panicVal)
		}
		return w.text, false, w.err
	default:
	}
	if ctx == nil {
		<-w.done
		if w.panicked {
			panic(w.panicVal)
		}
		return w.text, false, w.err
	}
	select {
	case <-w.done:
		if w.panicked {
			panic(w.panicVal)
		}
		return w.text, false, w.err
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func (s *writeStore) runInflight(id string, own *inflightWrite, pending writeReceipt, fn func() (string, error)) {
	settled := false
	defer func() {
		if r := recover(); r != nil {
			s.abortInflightPanic(id, own, r, errors.New("Jira change outcome is unknown; inspect it before retrying"))
			settled = true
		} else if !settled {
			s.abortInflight(id, own, errors.New("Jira change outcome is unknown; inspect it before retrying"))
		}
	}()

	result, fnErr := fn()
	if fnErr != nil {
		wrapped := fmt.Errorf("Jira change outcome is unknown; inspect it before retrying: %w", fnErr)
		s.abortInflight(id, own, wrapped)
		settled = true
		return
	}

	_, _ = s.completeInflight(id, own, pending, result)
	settled = true
}

// commitWithKeys runs a two-phase idempotent write protocol:
//  1. Offline check/join under s.mu (replays done, joins in-flight same-id writes,
//     rejects parameter conflicts and persisted pending receipts without I/O).
//  2. Optional read-only preflight outside s.mu.
//  3. Atomic pending reservation on disk and in-flight registration under s.mu.
//  4. Detached remote write fn() in a background goroutine outside s.mu (distinct
//     request_ids run concurrently) with panic-safe in-flight cleanup so canceling
//     the leader returns ctx.Err() promptly without stranding live waiters.
//  5. Atomic transition from pending to done on disk + memory (rolling back to
//     pending on persist error) and release of in-flight waiters under s.mu.
func (s *writeStore) commitWithKeys(
	ctx context.Context,
	id, key, legacyKey string,
	preflight func() error,
	fn func() (string, error),
) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("Jira write receipt store is not initialized")
	}
	if err := validRequestID(id); err != nil {
		return "", false, err
	}
	if strings.TrimSpace(key) == "" {
		return "", false, errors.New("write receipt key must be nonempty")
	}

	if text, done, active, err := s.lookupOrJoin(id, key, legacyKey); err != nil {
		return "", false, err
	} else if done {
		return text, true, nil
	} else if active != nil {
		return waitInflight(ctx, active)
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

	text, done, active, own, pending, err := s.reserveOrJoin(ctx, id, key, legacyKey)
	if err != nil {
		return "", false, err
	}
	if done {
		return text, true, nil
	}
	if active != nil {
		return waitInflight(ctx, active)
	}

	go s.runInflight(id, own, pending, fn)
	return waitLeader(ctx, own)
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitWithKeys(context.Background(), id, key, "", nil, fn)
	return text, err
}

func (s *writeStore) write() error {
	if s.path == "" {
		return nil
	}
	if _, err := pluginkit.JoinUnder(filepath.Dir(s.path), filepath.Base(s.path)); err != nil {
		return errors.New("Jira write receipts path is invalid")
	}
	if info, err := os.Lstat(s.path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("Jira write receipts path must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptStoreBytes {
		return errors.New("Jira write receipts exceed size limit")
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
