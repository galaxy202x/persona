package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	onInflightWait func(id string)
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
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := newWriteStore(filepath.Join(dir, "write-receipts.json"))
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > 2<<20 || !json.Valid(data) {
		return nil, errors.New("Vikunja write receipts are invalid")
	}
	if err := checkStrictJSONObject(data, 2<<20, false, nil); err != nil {
		return nil, errors.New("Vikunja write receipts are invalid")
	}
	if err := json.Unmarshal(data, &s.entries); err != nil || s.entries == nil {
		return nil, errors.New("Vikunja write receipts are invalid")
	}
	for id, r := range s.entries {
		if len(id) == 0 || len(id) > 128 || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

func (s *writeStore) lookupRecorded(id, key string) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("write receipts are not initialized")
	}
	if len(id) == 0 || len(id) > 128 {
		return "", true, errors.New("request_id must be between 1 and 128 characters")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.entries[id]
	if !ok {
		return "", false, nil
	}
	if old.Key != key {
		return "", true, errors.New("request_id was already used for different Vikunja parameters")
	}
	if old.Status == "done" {
		return old.Text, true, nil
	}
	return "", true, errors.New("the previous Vikunja change has an unknown outcome; inspect it before retrying")
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitContext(context.Background(), id, key, fn)
	return text, err
}

// commitContext runs fn once for a request_id. Concurrent calls with the same
// id and key wait for the leader and reuse its result; calls with a different
// key fail immediately. The external write is never repeated for a receipt
// whose outcome is unknown.
func (s *writeStore) commitContext(ctx context.Context, id, key string, fn func() (string, error)) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("write receipts are not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if fn == nil {
		return "", false, errors.New("missing Vikunja write operation")
	}
	if len(id) == 0 || len(id) > 128 {
		return "", false, errors.New("request_id must be between 1 and 128 characters")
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
			return "", false, errors.New("request_id was already used for different Vikunja parameters")
		}
		hook := s.onInflightWait
		s.mu.Unlock()
		if hook != nil {
			hook(id)
		}
		select {
		case <-flight.done:
			if flight.panicked {
				return "", true, errors.New("the previous Vikunja change stopped unexpectedly; inspect it before retrying")
			}
			return flight.text, true, flight.err
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}

	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if old.Key != key {
			return "", false, errors.New("request_id was already used for different Vikunja parameters")
		}
		if old.Status == "done" {
			return old.Text, true, nil
		}
		return "", true, errors.New("the previous Vikunja change has an unknown outcome; inspect it before retrying")
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", false, err
	}
	if len(s.entries) >= 256 {
		s.mu.Unlock()
		return "", false, errors.New("Vikunja write receipt history is full; preserve it before more changes")
	}

	startedAt := time.Now().UTC()
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: startedAt}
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
	return s.waitLeader(ctx, flight)
}

func (s *writeStore) waitLeader(ctx context.Context, flight *inflightWrite) (string, bool, error) {
	select {
	case <-flight.done:
		return flight.text, false, flight.err
	default:
	}
	select {
	case <-flight.done:
		return flight.text, false, flight.err
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func (s *writeStore) runInflight(id string, pending writeReceipt, flight *inflightWrite, fn func() (string, error)) {
	finished := false
	defer func() {
		if recovered := recover(); recovered != nil {
			s.recoverInflight(id, flight, recovered)
			return
		}
		if !finished {
			s.recoverInflight(id, flight, errors.New("write goroutine terminated unexpectedly"))
		}
	}()

	text, err := fn()

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		outErr := fmt.Errorf("Vikunja change outcome is unknown; inspect it before retrying: %w", err)
		flight.err = outErr
		delete(s.inflight, id)
		close(flight.done)
		finished = true
		return
	}

	done := writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: text}
	s.entries[id] = done
	if writeErr := s.write(); writeErr != nil {
		// Restore the persisted pending state in memory as well. The external
		// write may have succeeded, so later attempts must stay blocked.
		s.entries[id] = pending
		outErr := fmt.Errorf("the Vikunja change may have completed; inspect it before retrying: %w", writeErr)
		flight.err = outErr
		delete(s.inflight, id)
		close(flight.done)
		finished = true
		return
	}

	flight.text = text
	delete(s.inflight, id)
	close(flight.done)
	finished = true
}

func (s *writeStore) recoverInflight(id string, flight *inflightWrite, recovered any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	flight.panicked = true
	flight.err = fmt.Errorf("Vikunja change outcome is unknown; inspect it before retrying: %v", recovered)
	delete(s.inflight, id)
	close(flight.done)
}

func (s *writeStore) write() error {
	if s.path == "" {
		return nil
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
