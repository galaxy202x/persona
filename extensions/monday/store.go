package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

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

var errUnsafeReceiptPath = errors.New("monday write receipt path is unsafe")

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
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, errUnsafeReceiptPath
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return newWriteStore(path), nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxReceiptBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptBytes || checkStrictJSONObject(data, maxReceiptBytes, false) != nil {
		return nil, errors.New("monday write receipts are invalid")
	}

	s := newWriteStore(path)
	if err := json.Unmarshal(data, &s.entries); err != nil || s.entries == nil {
		return nil, errors.New("monday write receipts are invalid")
	}
	for id, r := range s.entries {
		if len(id) == 0 || len(id) > 128 || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

func (s *writeStore) commit(ctx context.Context, id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitContext(ctx, id, key, fn)
	return text, err
}

// commitContext runs fn at most once for id. Distinct ids run concurrently;
// duplicate ids join the same flight. The lock is held only for state changes,
// never across the external write.
func (s *writeStore) commitContext(ctx context.Context, id, key string, fn func() (string, error)) (string, bool, error) {
	return s.commitWithPreflight(ctx, id, key, nil, fn)
}

// commitWithPreflight resolves replays, mismatches, and unknown outcomes before
// running preflight, and executes preflight outside s.mu without persisting a
// pending receipt if preflight fails.
func (s *writeStore) commitWithPreflight(ctx context.Context, id, key string, preflight func() error, fn func() (string, error)) (string, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if fn == nil {
		return "", false, errors.New("monday write operation is missing")
	}

	checkExistingLocked := func() (flight *inflightWrite, text string, handled bool, err error) {
		if s.entries == nil {
			s.entries = map[string]writeReceipt{}
		}
		if s.inflight == nil {
			s.inflight = map[string]*inflightWrite{}
		}
		if fl, ok := s.inflight[id]; ok {
			if fl.key != key {
				return nil, "", true, errors.New("request_id was already used for different monday parameters")
			}
			hook := s.onInflightWait
			if hook != nil {
				hook(id)
			}
			return fl, "", true, nil
		}
		if old, ok := s.entries[id]; ok {
			if old.Key != key {
				return nil, "", true, errors.New("request_id was already used for different monday parameters")
			}
			if old.Status == "done" {
				return nil, old.Text, true, nil
			}
			return nil, "", true, errors.New("the previous monday change has an unknown outcome; inspect it before retrying")
		}
		if len(s.entries) >= 256 {
			return nil, "", true, errors.New("monday write receipt history is full; preserve it before more changes")
		}
		if err := ctx.Err(); err != nil {
			return nil, "", true, err
		}
		return nil, "", false, nil
	}

	waitFlight := func(flight *inflightWrite) (string, bool, error) {
		select {
		case <-flight.done:
			if flight.panicked {
				return "", false, errors.New("the previous monday change panicked; inspect it before retrying")
			}
			return flight.text, false, flight.err
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}

	if preflight != nil {
		s.mu.Lock()
		flight, text, handled, err := checkExistingLocked()
		s.mu.Unlock()
		if handled {
			if flight != nil {
				return waitFlight(flight)
			}
			return text, false, err
		}
		if err := preflight(); err != nil {
			return "", false, err
		}
	}

	s.mu.Lock()
	flight, text, handled, err := checkExistingLocked()
	if handled {
		s.mu.Unlock()
		if flight != nil {
			return waitFlight(flight)
		}
		return text, false, err
	}

	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, err
	}

	newFlight := &inflightWrite{key: key, done: make(chan struct{})}
	s.inflight[id] = newFlight
	s.mu.Unlock()

	text, err = s.runInflight(id, pending, newFlight, fn)
	return text, true, err
}

func (s *writeStore) runInflight(id string, pending writeReceipt, flight *inflightWrite, fn func() (string, error)) (text string, err error) {
	locked := false
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("monday change panicked; inspect it before retrying: %v", recovered)
			if locked {
				s.mu.Unlock()
			}
			s.mu.Lock()
			flight.err = err
			flight.panicked = true
			delete(s.inflight, id)
			close(flight.done)
			s.mu.Unlock()
		}
	}()

	text, err = fn()
	if err != nil {
		outErr := fmt.Errorf("monday change outcome is unknown; inspect it before retrying: %w", err)
		s.mu.Lock()
		locked = true
		flight.err = outErr
		delete(s.inflight, id)
		close(flight.done)
		s.mu.Unlock()
		locked = false
		return "", outErr
	}

	done := writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: text}
	s.mu.Lock()
	locked = true
	s.entries[id] = done
	if writeErr := s.write(); writeErr != nil {
		// Keep memory aligned with the pending record that remains on disk.
		s.entries[id] = pending
		outErr := fmt.Errorf("the monday change may have completed; inspect it before retrying: %w", writeErr)
		flight.err = outErr
		delete(s.inflight, id)
		close(flight.done)
		s.mu.Unlock()
		locked = false
		return "", outErr
	}

	flight.text = text
	delete(s.inflight, id)
	close(flight.done)
	s.mu.Unlock()
	locked = false
	return text, nil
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
		return errors.New("monday write receipts exceed the size limit")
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
