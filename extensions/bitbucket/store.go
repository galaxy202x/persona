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
	maxReceipts         = 256
	maxReceiptFile      = 2 << 20
	maxRequestIDBytes   = 128
	maxReceiptTextRunes = 1024
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type inFlightWrite struct {
	key      string
	done     chan struct{}
	text     string
	err      error
	panicked bool
	panicVal any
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
		return errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("actions.do request_id contains unsupported control characters")
		}
	}
	return nil
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, errors.New("Bitbucket data directory must be a real directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(dir); err != nil {
		return nil, err
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("Bitbucket data directory must be a real directory")
	}
	path, err := pluginkit.JoinUnder(dir, "write-receipts.json")
	if err != nil {
		return nil, errors.New("Bitbucket write receipts path is invalid")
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
		return nil, errors.New("Bitbucket write receipts path must be a regular file")
	}
	if linfo.Size() > maxReceiptFile {
		return nil, errors.New("Bitbucket write receipts are invalid")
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
		return nil, errors.New("Bitbucket write receipts path must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptFile || checkStrictJSONObject(data, maxReceiptFile, false, false) != nil || json.Unmarshal(data, &s.entries) != nil || s.entries == nil {
		return nil, errors.New("Bitbucket write receipts are invalid")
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
	text, _, err := s.commitCtx(context.Background(), id, key, fn)
	return text, err
}

// commitCtx executes fn at most once per request_id while releasing the store
// lock across network I/O. Overlapping calls with the same request_id and
// matching key share the in-flight execution and honor waiter context
// cancellation; overlapping parameter mismatches fail immediately; unrelated
// request_ids run concurrently without blocking each other.
func (s *writeStore) commitCtx(ctx context.Context, id, key string, fn func() (string, error)) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("Bitbucket write receipt store is unavailable")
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
		if flight.key != key {
			return "", false, errors.New("request_id was already used for different Bitbucket parameters")
		}
		return waitInFlight(ctx, flight, onWait, false)
	}
	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if old.Key != key {
			return "", false, errors.New("request_id was already used for different Bitbucket parameters")
		}
		if old.Status == "done" {
			return old.Text, true, nil
		}
		return "", false, errors.New("the previous Bitbucket change has an unknown outcome; inspect it before retrying")
	}
	if len(s.entries) >= maxReceipts {
		s.mu.Unlock()
		return "", false, errors.New("Bitbucket write receipt history is full; preserve it before more changes")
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
	flight := &inFlightWrite{key: key, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	go s.runInFlight(id, flight, pending, fn)

	return waitInFlight(ctx, flight, nil, true)
}

func (s *writeStore) runInFlight(id string, flight *inFlightWrite, pending writeReceipt, fn func() (string, error)) {
	completed := false
	defer func() {
		if !completed {
			rec := recover()
			s.mu.Lock()
			if s.inflight[id] == flight {
				flight.panicked = true
				flight.panicVal = rec
				flight.err = errors.New("the previous Bitbucket change has an unknown outcome; inspect it before retrying")
				delete(s.inflight, id)
				close(flight.done)
			}
			s.mu.Unlock()
		}
	}()

	resText, callErr := fn()

	s.mu.Lock()
	defer s.mu.Unlock()
	if callErr != nil {
		var outErr error
		if isDefiniteRejection(callErr) {
			delete(s.entries, id)
			if werr := s.write(); werr != nil {
				// Keep memory aligned with the on-disk pending receipt when cleanup persistence fails.
				s.entries[id] = pending
			}
			outErr = callErr
		} else {
			outErr = fmt.Errorf("Bitbucket change outcome is unknown; inspect it before retrying: %w", callErr)
		}
		if s.inflight[id] == flight {
			flight.err = outErr
			delete(s.inflight, id)
			close(flight.done)
		}
		completed = true
		return
	}

	storedText := clipText(resText, maxReceiptTextRunes)
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: storedText}
	if werr := s.write(); werr != nil {
		// Roll back in-memory state to pending so retries stay aligned with disk.
		s.entries[id] = pending
		outErr := fmt.Errorf("the Bitbucket change may have completed; inspect it before retrying: %w", werr)
		if s.inflight[id] == flight {
			flight.err = outErr
			delete(s.inflight, id)
			close(flight.done)
		}
		completed = true
		return
	}
	if s.inflight[id] == flight {
		flight.text = storedText
		delete(s.inflight, id)
		close(flight.done)
	}
	completed = true
}

func waitInFlight(ctx context.Context, flight *inFlightWrite, onWait func(), isLeader bool) (string, bool, error) {
	finish := func() (string, bool, error) {
		if flight.panicked {
			if isLeader {
				panic(flight.panicVal)
			}
			return "", false, flight.err
		}
		if flight.err != nil {
			return "", false, flight.err
		}
		return flight.text, !isLeader, nil
	}
	select {
	case <-flight.done:
		return finish()
	default:
	}
	if onWait != nil {
		onWait()
	}
	select {
	case <-flight.done:
		return finish()
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func (s *writeStore) write() error {
	if s.path == "" && s.writeFn == nil {
		return nil
	}
	if s.path != "" {
		if info, err := os.Lstat(s.path); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return errors.New("Bitbucket write receipts path must be a regular file")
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
		return errors.New("Bitbucket write receipts exceed maximum size")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
