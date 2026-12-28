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
	// maxRequestIDBytes bounds every persisted request id. openWriteStore
	// refuses a longer key, so UI ids must fit the prefix plus this budget.
	maxRequestIDBytes = 128
	// The longest UI prefix is ui-create: (10 bytes); reserve room for it.
	maxDraftIDBytes = maxRequestIDBytes - len("ui-create:")
)

// validRequestID mirrors the envelope validation and the receipt loader's key
// rule, so an id that would brick the next open is never persisted.
func validRequestID(id string) error {
	if id == "" || len(id) > maxRequestIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errors.New("actions.do needs a nonempty request_id of at most 128 bytes")
	}
	return nil
}

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type inflightWrite struct {
	key      string
	done     chan struct{}
	text     string
	err      error
	panicked bool
}

type writeStore struct {
	mu             sync.Mutex
	path           string
	entries        map[string]writeReceipt
	inflight       map[string]*inflightWrite
	onInflightWait func(string)
}

var errUnsafeReceiptPath = errors.New("Readwise Library write receipt path is unsafe")

// preWriteErr wraps an error that occurred strictly before any remote write
// was attempted, allowing commitContext to clean up the pending receipt safely.
type preWriteErr struct{ err error }

func (e preWriteErr) Error() string { return e.err.Error() }
func (e preWriteErr) Unwrap() error { return e.err }

func asPreWriteErr(err error) error {
	if err == nil {
		return nil
	}
	return preWriteErr{err: err}
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inflightWrite{},
	}
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	// Reject a symlinked or non-directory target before creating anything, then
	// re-check after MkdirAll to close the create-time swap window.
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, errUnsafeReceiptPath
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return nil, errUnsafeReceiptPath
	}

	path := filepath.Join(dir, "write-receipts.json")
	pathInfo, lstatErr := os.Lstat(path)
	existed := lstatErr == nil
	if existed && !pathInfo.Mode().IsRegular() {
		return nil, errUnsafeReceiptPath
	}
	if lstatErr != nil && !errors.Is(lstatErr, os.ErrNotExist) {
		return nil, lstatErr
	}

	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return newWriteStore(path), nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// Validate the opened handle against the earlier Lstat: a file that appeared
	// in the Lstat-Open gap, or was swapped for another inode, is rejected.
	if err := validateOpenedReceipt(f, pathInfo, existed); err != nil {
		return nil, err
	}

	data, err := io.ReadAll(io.LimitReader(f, maxReceiptBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptBytes || checkStrictJSONObject(data, maxReceiptBytes, false) != nil {
		return nil, errors.New("Readwise Library write receipts are invalid")
	}

	s := newWriteStore(path)
	if err := json.Unmarshal(data, &s.entries); err != nil || s.entries == nil {
		return nil, errors.New("Readwise Library write receipts are invalid")
	}
	for id, r := range s.entries {
		if err := validRequestID(id); err != nil || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

// validateOpenedReceipt closes the Lstat-to-Open TOCTOU gap. existed is the
// result of the path's Lstat before opening; an unexpected appearance or an
// inode change means the path was replaced and the handle must not be trusted.
func validateOpenedReceipt(f *os.File, pathInfo os.FileInfo, existed bool) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maxReceiptBytes {
		return errUnsafeReceiptPath
	}
	if !existed || pathInfo == nil || !os.SameFile(pathInfo, info) {
		return errUnsafeReceiptPath
	}
	return nil
}

func (s *writeStore) commit(ctx context.Context, id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitContext(ctx, id, key, fn)
	return text, err
}

// commitContext runs fn at most once for id. Distinct ids run concurrently;
// duplicate ids join the same flight. The lock is held only for state changes,
// never across the external write. The returned executed flag is true only for
// the call that actually ran fn.
func (s *writeStore) commitContext(ctx context.Context, id, key string, fn func() (string, error)) (string, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if fn == nil {
		return "", false, errors.New("Readwise Library write operation is missing")
	}
	if err := validRequestID(id); err != nil {
		return "", false, err
	}

	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inflightWrite{}
	}

	if flight, ok := s.inflight[id]; ok {
		if flight.key != key {
			s.mu.Unlock()
			return "", false, errors.New("request_id was already used for different Readwise Library parameters")
		}
		hook := s.onInflightWait
		if hook != nil {
			hook(id)
		}
		s.mu.Unlock()

		select {
		case <-flight.done:
			if flight.panicked {
				return "", false, errors.New("the previous Readwise Library change panicked; inspect it before retrying")
			}
			return flight.text, false, flight.err
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}

	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if old.Key != key {
			return "", false, errors.New("request_id was already used for different Readwise Library parameters")
		}
		if old.Status == "done" {
			return old.Text, false, nil
		}
		return "", false, errors.New("the previous Readwise Library change has an unknown outcome; inspect it before retrying")
	}
	if len(s.entries) >= 256 {
		s.mu.Unlock()
		return "", false, errors.New("Readwise Library write receipt history is full; preserve it before more changes")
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

	flight := &inflightWrite{key: key, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	go s.runInflight(id, pending, flight, fn)

	select {
	case <-flight.done:
		if flight.panicked {
			return "", true, flight.err
		}
		return flight.text, true, flight.err
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

type writeResult struct {
	text      string
	err       error
	panicked  bool
	panicText string
}

// runWrite runs the external write outside the store lock and isolates a
// panic so finalization always happens in runInflight.
func runWrite(fn func() (string, error)) (res writeResult) {
	defer func() {
		if recovered := recover(); recovered != nil {
			res.panicked = true
			res.panicText = fmt.Sprint(recovered)
			res.err = fmt.Errorf("Readwise Library change panicked; inspect it before retrying: %v", recovered)
		}
	}()
	res.text, res.err = fn()
	return res
}

func (s *writeStore) runInflight(id string, pending writeReceipt, flight *inflightWrite, fn func() (string, error)) (string, error) {
	res := runWrite(fn)

	s.mu.Lock()
	defer s.mu.Unlock()

	if res.panicked {
		flight.err = res.err
		flight.panicked = true
		delete(s.inflight, id)
		close(flight.done)
		return "", res.err
	}
	if res.err != nil {
		var outErr error
		var pre preWriteErr
		if errors.As(res.err, &pre) {
			delete(s.entries, id)
			if werr := s.write(); werr != nil {
				s.entries[id] = pending
			}
			outErr = pre.err
		} else {
			outErr = fmt.Errorf("Readwise Library change outcome is unknown; inspect it before retrying: %w", res.err)
		}
		flight.err = outErr
		delete(s.inflight, id)
		close(flight.done)
		return "", outErr
	}

	done := writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: res.text}
	s.entries[id] = done
	if writeErr := s.write(); writeErr != nil {
		// Keep memory aligned with the pending record that remains on disk.
		s.entries[id] = pending
		outErr := fmt.Errorf("the Readwise Library change may have completed; inspect it before retrying: %w", writeErr)
		flight.err = outErr
		delete(s.inflight, id)
		close(flight.done)
		return "", outErr
	}

	flight.text = res.text
	delete(s.inflight, id)
	close(flight.done)
	return res.text, nil
}

func (s *writeStore) write() error {
	if s.path == "" {
		return nil
	}
	if err := checkWriteTarget(s.path); err != nil {
		return err
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptBytes {
		return errors.New("Readwise Library write receipts exceed the size limit")
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}

func checkWriteTarget(path string) error {
	parent := filepath.Dir(path)
	if info, err := os.Lstat(parent); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errUnsafeReceiptPath
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return errUnsafeReceiptPath
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
