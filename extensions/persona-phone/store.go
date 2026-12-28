package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// Covers maximum valid deviceID (128) + ":" + maximum request_id (128).
	maxReceiptKeyLen      = 257
	maxReceiptEntries     = 512
	maxWriteReceiptsBytes = 2 << 20
)

var errFileTooLarge = errors.New("file exceeds maximum allowed size")

// readBoundedRegularFile reads a local state file safely: it rejects symlinks,
// directories, FIFOs, and device nodes before opening, re-verifies the opened
// descriptor against the Lstat identity, and enforces a strict byte cap so an
// oversized or special file can never cause OOM or block indefinitely.
func readBoundedRegularFile(path string, maxBytes int64) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("refusing to read symlink state file")
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("refusing to read non-regular state file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fstat, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fstat.Mode().IsRegular() || !os.SameFile(fi, fstat) {
		return nil, errors.New("state file changed or is not a regular file")
	}
	if fstat.Size() > maxBytes {
		return nil, errFileTooLarge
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

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

func receiptKey(deviceID, requestID string) string {
	if deviceID == "" {
		return requestID
	}
	return deviceID + ":" + requestID
}

type writeStore struct {
	mu      sync.Mutex
	path    string
	entries map[string]writeReceipt
}

func newWriteStore(path string) *writeStore {
	return &writeStore{path: path, entries: map[string]writeReceipt{}}
}

func openWriteStore(dir string) (*writeStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return newWriteStore(""), nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := newWriteStore(filepath.Join(dir, "write-receipts.json"))
	data, err := readBoundedRegularFile(s.path, maxWriteReceiptsBytes)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		if errors.Is(err, errFileTooLarge) {
			return nil, errors.New("Persona Phone write receipts are invalid")
		}
		return nil, err
	}
	if json.Unmarshal(data, &s.entries) != nil || s.entries == nil {
		return nil, errors.New("Persona Phone write receipts are invalid")
	}
	for id, r := range s.entries {
		if len(id) == 0 || len(id) > maxReceiptKeyLen || r.Key == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid Persona Phone write receipt")
		}
	}
	if len(s.entries) > maxReceiptEntries {
		return nil, errors.New("invalid Persona Phone write receipt: receipt history exceeds capacity")
	}
	return s, nil
}

// preWriteErr marks an error raised before any remote phone-control action was
// dispatched, allowing commitWithReplay to roll back the pending receipt
// instead of permanently blocking the request_id.
type preWriteErr struct{ err error }

func (e preWriteErr) Error() string { return e.err.Error() }
func (e preWriteErr) Unwrap() error { return e.err }

func asPreWriteErr(err error) error {
	if err == nil {
		return nil
	}
	return preWriteErr{err: err}
}

func runWriteAction(fn func() (string, error)) (text string, err error) {
	defer func() {
		if r := recover(); r != nil {
			text = ""
			err = fmt.Errorf("internal panic during write action: %v", r)
		}
	}()
	return fn()
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitWithReplay(id, key, fn)
	return text, err
}

func (s *writeStore) commitWithReplay(id, key string, fn func() (string, error)) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("Persona Phone write store is unavailable")
	}
	if len(id) == 0 || len(id) > maxReceiptKeyLen {
		return "", false, fmt.Errorf("%w: write receipt key must be nonempty and at most %d bytes", errInvalidArgument, maxReceiptKeyLen)
	}
	if key == "" {
		return "", false, fmt.Errorf("%w: write receipt parameters key is required", errInvalidArgument)
	}
	if fn == nil {
		return "", false, errors.New("Persona Phone write action callback is missing")
	}

	// Phase 1: check idempotency and persist pending receipt under lock, then
	// release the lock before executing fn so unrelated write actions never
	// block behind slow remote calls and duplicate retries fail fast.
	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if old.Key != key {
			return "", false, errors.New("request_id was already used for different Persona Phone parameters")
		}
		if old.Status == "done" {
			return old.Text, true, nil
		}
		return "", false, errors.New("the previous Persona Phone action has an unknown outcome; inspect task status before retrying")
	}
	if len(s.entries) >= maxReceiptEntries {
		s.mu.Unlock()
		return "", false, errors.New("Persona Phone write receipt history is full; preserve it before more actions")
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, err
	}
	s.mu.Unlock()

	// Phase 2: execute the write action without holding the store mutex,
	// recovering any panic so the pending receipt remains durable.
	text, err := runWriteAction(fn)

	// Phase 3: reconcile receipt state and keep in-memory state consistent with
	// what was durably persisted.
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		var pre preWriteErr
		if errors.As(err, &pre) || isDefiniteRefusal(err) {
			unwrapped := err
			if pre.err != nil {
				unwrapped = pre.err
			}
			delete(s.entries, id)
			if werr := s.write(); werr != nil {
				s.entries[id] = pending
				return "", false, fmt.Errorf("Persona Phone action refused but receipt rollback failed: %w", unwrapped)
			}
			return "", false, unwrapped
		}
		return "", false, fmt.Errorf("Persona Phone action outcome is unknown; inspect task status before retrying: %w", err)
	}
	s.entries[id] = writeReceipt{Key: key, Status: "done", StartedAt: pending.StartedAt, Text: text}
	if err := s.write(); err != nil {
		s.entries[id] = pending
		return "", false, fmt.Errorf("the Persona Phone action may have completed; inspect task status before retrying: %w", err)
	}
	return text, false, nil
}

func isDefiniteRefusal(err error) bool {
	return errors.Is(err, errInvalidArgument) ||
		errors.Is(err, errPermissionDenied) ||
		errors.Is(err, errControlDisabled) ||
		errors.Is(err, errDeviceNotFound) ||
		errors.Is(err, errDeviceOffline) ||
		errors.Is(err, errAccessibilityOffline) ||
		errors.Is(err, errNoDevices) ||
		errors.Is(err, errForbidden) ||
		errors.Is(err, errNotFound) ||
		errors.Is(err, errConflict) ||
		errors.Is(err, errRateLimited)
}

func (s *writeStore) write() error {
	if s.path == "" {
		return nil
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".receipts-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, s.path)
}
