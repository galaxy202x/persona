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
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxReceiptEntries       = 256
	maxReceiptStoreBytes    = 2 << 20
	maxRequestIDBytes       = 128
	maxReceiptTextRunes     = 1024
	defaultWriteExecTimeout = 30 * time.Second
)

var (
	errWriteOutcomeUnknown = errors.New("Karakeep change outcome is unknown; inspect it before retrying")
	errReceiptHistoryFull  = errors.New("Karakeep write receipt history is full; preserve it before more changes")
	errReceiptMismatch     = errors.New("request_id was already used for different Karakeep parameters")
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

type inFlightWrite struct {
	key       string
	legacyKey string
	done      chan struct{}
	cancel    context.CancelFunc
	waiters   int
	finished  bool
	text      string
	err       error
}

func (f *inFlightWrite) matches(key, legacyKey string) bool {
	if f.key == key {
		return true
	}
	if legacyKey != "" && f.key == legacyKey {
		return true
	}
	return f.legacyKey != "" && (f.legacyKey == key || (legacyKey != "" && f.legacyKey == legacyKey))
}

type writeStore struct {
	mu          sync.Mutex
	path        string
	entries     map[string]writeReceipt
	inFlight    map[string]*inFlightWrite
	writeFn     func(path string, data []byte) error
	execTimeout time.Duration
	onWait      func()
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inFlight: map[string]*inFlightWrite{},
	}
}

func validRequestID(id string) error {
	if len(id) == 0 || len(id) > maxRequestIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	for _, r := range id {
		if hasUnsafeInlineChar(r) {
			return errors.New("request_id contains unsupported control characters")
		}
	}
	return nil
}

func resolveWriteStorePath(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New("Karakeep data directory must be a real directory")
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
		return "", errors.New("Karakeep data directory must be a real directory")
	}
	path, err := pluginkit.JoinUnder(dir, "write-receipts.json")
	if err != nil {
		return "", errors.New("Karakeep write receipts path is invalid")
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
	lstatInfo, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 || !lstatInfo.Mode().IsRegular() {
		return nil, errors.New("Karakeep write receipts path must be a regular file")
	}
	if lstatInfo.Size() > maxReceiptStoreBytes {
		return nil, errors.New("Karakeep write receipts are invalid")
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
	if !fstatInfo.Mode().IsRegular() || !os.SameFile(lstatInfo, fstatInfo) || fstatInfo.Size() > maxReceiptStoreBytes {
		return nil, errors.New("Karakeep write receipts path must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptStoreBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptStoreBytes || checkStrictJSONObject(data, maxReceiptStoreBytes, false) != nil {
		return nil, errors.New("Karakeep write receipts are invalid")
	}
	var rawEntries map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawEntries); err != nil || rawEntries == nil {
		return nil, errors.New("Karakeep write receipts are invalid")
	}
	if len(rawEntries) > maxReceiptEntries {
		return nil, errors.New("invalid write receipt")
	}
	for id, rawEntry := range rawEntries {
		if validRequestID(id) != nil {
			return nil, errors.New("invalid write receipt")
		}
		var r writeReceipt
		if err := decodeStrictNonNullObject(rawEntry, maxReceiptStoreBytes, &r, "key", "status", "started_at", "text"); err != nil {
			return nil, errors.New("invalid write receipt")
		}
		if strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
		s.entries[id] = r
	}
	return s, nil
}

func (s *writeStore) ensureMapsLocked() {
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inFlight == nil {
		s.inFlight = map[string]*inFlightWrite{}
	}
}

func (s *writeStore) checkEntryLocked(id, key, legacyKey string) (string, bool, *inFlightWrite, error) {
	s.ensureMapsLocked()
	if flight, ok := s.inFlight[id]; ok {
		if !flight.matches(key, legacyKey) {
			return "", false, nil, errReceiptMismatch
		}
		return "", false, flight, nil
	}
	if old, ok := s.entries[id]; ok {
		if !old.matches(key, legacyKey) {
			return "", false, nil, errReceiptMismatch
		}
		if old.Status == "done" {
			return old.Text, true, nil, nil
		}
		return "", false, nil, errors.New("the previous Karakeep change has an unknown outcome; inspect it before retrying")
	}
	if len(s.entries) >= maxReceiptEntries {
		return "", false, nil, errReceiptHistoryFull
	}
	return "", false, nil, nil
}

func (s *writeStore) lookupOrJoin(id, key, legacyKey string) (string, bool, *inFlightWrite, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	text, done, flight, err := s.checkEntryLocked(id, key, legacyKey)
	if err != nil || done {
		return text, done, nil, nil, err
	}
	if flight != nil {
		flight.waiters++
		return "", false, flight, s.onWait, nil
	}
	return "", false, nil, nil, nil
}

func (s *writeStore) finishInFlight(id string, flight *inFlightWrite, text string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if flight == nil || flight.finished {
		return
	}
	flight.text = text
	flight.err = err
	flight.finished = true
	if s.inFlight[id] == flight {
		delete(s.inFlight, id)
	}
	close(flight.done)
}

func (s *writeStore) releaseWaiter(flight *inFlightWrite) {
	s.mu.Lock()
	var cancel context.CancelFunc
	if flight.waiters > 0 {
		flight.waiters--
		if flight.waiters == 0 && !flight.finished {
			cancel = flight.cancel
		}
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *writeStore) waitInFlight(ctx context.Context, flight *inFlightWrite, onWait func(), isWaiter bool) (string, bool, error) {
	select {
	case <-flight.done:
		s.releaseWaiter(flight)
		if flight.err != nil {
			return "", false, flight.err
		}
		return flight.text, isWaiter, nil
	default:
	}
	if err := ctx.Err(); err != nil {
		s.releaseWaiter(flight)
		return "", false, err
	}
	if onWait != nil {
		onWait()
	}
	select {
	case <-flight.done:
		s.releaseWaiter(flight)
		if flight.err != nil {
			return "", false, flight.err
		}
		return flight.text, isWaiter, nil
	case <-ctx.Done():
		s.releaseWaiter(flight)
		return "", false, ctx.Err()
	}
}

func (s *writeStore) persistDone(id string, pending writeReceipt, text string) (string, error) {
	saved := clipText(text, maxReceiptTextRunes)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureMapsLocked()
	cur, ok := s.entries[id]
	if !ok || cur.Status != "pending" || cur.Key != pending.Key {
		return "", errors.New("the Karakeep change may have completed; inspect it before retrying")
	}
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: saved}
	if err := s.write(); err != nil {
		// Roll back in-memory state to pending so replays remain consistent with disk.
		s.entries[id] = pending
		return "", fmt.Errorf("the Karakeep change may have completed; inspect it before retrying: %w", err)
	}
	return saved, nil
}

func (s *writeStore) runInFlight(
	id string,
	pending writeReceipt,
	flight *inFlightWrite,
	execCtx context.Context,
	cancelExec context.CancelFunc,
	fn func(context.Context) (string, error),
	onCommitted func(),
) {
	defer cancelExec()
	settled := false
	defer func() {
		if r := recover(); r != nil {
			if !settled {
				s.finishInFlight(id, flight, "", errWriteOutcomeUnknown)
			}
			return
		}
		if !settled {
			s.finishInFlight(id, flight, "", errWriteOutcomeUnknown)
		}
	}()

	text, err := fn(execCtx)
	if err != nil {
		outErr := fmt.Errorf("%w: %w", errWriteOutcomeUnknown, err)
		s.finishInFlight(id, flight, "", outErr)
		settled = true
		return
	}

	saved, err := s.persistDone(id, pending, text)
	if err != nil {
		s.finishInFlight(id, flight, "", err)
		settled = true
		return
	}

	if onCommitted != nil {
		func() {
			defer func() { _ = recover() }()
			onCommitted()
		}()
	}
	s.finishInFlight(id, flight, saved, nil)
	settled = true
}

// commitWithKeys executes fn at most once per request_id using a two-phase lock
// with per-request singleflight coalescing in an independent recovered
// goroutine. Distinct request_ids and offline replays never block behind
// unrelated network I/O; overlapping matching request_ids share the first
// execution result; overlapping mismatched parameters fail immediately; waiter
// cancellation unblocks that caller without aborting active writes while other
// callers remain, and cancels the execution context when all callers leave.
func (s *writeStore) commitWithKeys(
	ctx context.Context,
	id, key, legacyKey string,
	preflight func() error,
	fn func(context.Context) (string, error),
	onCommitted func(),
) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("Karakeep write store is not initialized")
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
		return "", false, errors.New("Karakeep write operation is required")
	}

	if text, done, flight, onWait, err := s.lookupOrJoin(id, key, legacyKey); err != nil || done {
		return text, done, err
	} else if flight != nil {
		return s.waitInFlight(ctx, flight, onWait, true)
	}

	if preflight != nil {
		if err := preflight(); err != nil {
			return "", false, err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}

	s.mu.Lock()
	text, done, existing, err := s.checkEntryLocked(id, key, legacyKey)
	if err != nil || done {
		s.mu.Unlock()
		return text, done, err
	}
	if existing != nil {
		existing.waiters++
		onWait := s.onWait
		s.mu.Unlock()
		return s.waitInFlight(ctx, existing, onWait, true)
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", false, err
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, err
	}
	timeout := s.execTimeout
	if timeout <= 0 {
		timeout = defaultWriteExecTimeout
	}
	execCtx, cancelExec := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	flight := &inFlightWrite{
		key:       key,
		legacyKey: legacyKey,
		done:      make(chan struct{}),
		cancel:    cancelExec,
		waiters:   1,
	}
	s.inFlight[id] = flight
	s.mu.Unlock()

	go s.runInFlight(id, pending, flight, execCtx, cancelExec, fn, onCommitted)
	return s.waitInFlight(ctx, flight, nil, false)
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	if fn == nil {
		return "", errors.New("Karakeep write operation is required")
	}
	text, _, err := s.commitWithKeys(context.Background(), id, key, "", nil, func(context.Context) (string, error) {
		return fn()
	}, nil)
	return text, err
}

func (s *writeStore) write() error {
	if s.path == "" && s.writeFn == nil {
		return nil
	}
	if s.path != "" {
		dir := filepath.Dir(s.path)
		if dirInfo, err := os.Lstat(dir); err != nil {
			return err
		} else if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
			return errors.New("Karakeep data directory must be a real directory")
		}
		if info, err := os.Lstat(s.path); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return errors.New("Karakeep write receipts path must be a regular file")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptStoreBytes {
		return errors.New("Karakeep write receipts exceed size limit")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
