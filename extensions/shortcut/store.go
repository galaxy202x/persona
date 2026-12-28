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

type inFlightWrite struct {
	key       string
	legacyKey string
	done      chan struct{}
	text      string
	err       error
	waiterErr error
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
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inFlight map[string]*inFlightWrite
	onWait   func()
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

type reserveOutcome struct {
	text    string
	done    bool
	pending writeReceipt
	flight  *inFlightWrite
	owned   bool
}

func (s *writeStore) checkEntryLocked(id, key, legacyKey string) (string, bool, *inFlightWrite, error) {
	if flight, ok := s.inFlight[id]; ok {
		if !flight.matches(key, legacyKey) {
			return "", false, nil, errors.New("request_id was already used for different Shortcut parameters")
		}
		return "", false, flight, nil
	}
	if old, ok := s.entries[id]; ok {
		if !old.matches(key, legacyKey) {
			return "", false, nil, errors.New("request_id was already used for different Shortcut parameters")
		}
		if old.Status == "done" {
			return old.Text, true, nil, nil
		}
		return "", false, nil, errors.New("the previous Shortcut change has an unknown outcome; inspect it before retrying")
	}
	if len(s.entries) >= maxReceiptEntries {
		return "", false, nil, errors.New("Shortcut write receipt history is full; preserve it before more changes")
	}
	return "", false, nil, nil
}

func (s *writeStore) lookup(id, key, legacyKey string) (string, bool, *inFlightWrite, error) {
	if err := validRequestID(id); err != nil {
		return "", false, nil, err
	}
	if strings.TrimSpace(key) == "" {
		return "", false, nil, errors.New("write receipt key must be nonempty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkEntryLocked(id, key, legacyKey)
}

func (s *writeStore) reserve(id, key, legacyKey string) (reserveOutcome, error) {
	if err := validRequestID(id); err != nil {
		return reserveOutcome{}, err
	}
	if strings.TrimSpace(key) == "" {
		return reserveOutcome{}, errors.New("write receipt key must be nonempty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inFlight == nil {
		s.inFlight = map[string]*inFlightWrite{}
	}
	if text, done, flight, err := s.checkEntryLocked(id, key, legacyKey); err != nil || done || flight != nil {
		return reserveOutcome{text: text, done: done, flight: flight}, err
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		return reserveOutcome{}, err
	}
	flight := &inFlightWrite{
		key:       key,
		legacyKey: legacyKey,
		done:      make(chan struct{}),
	}
	s.inFlight[id] = flight
	return reserveOutcome{pending: pending, flight: flight, owned: true}, nil
}

func (s *writeStore) finishInFlightLocked(id string, flight *inFlightWrite, text string, err, waiterErr error) {
	if flight == nil || s.inFlight[id] != flight {
		return
	}
	flight.text = text
	flight.err = err
	if waiterErr != nil {
		flight.waiterErr = waiterErr
	} else {
		flight.waiterErr = err
	}
	delete(s.inFlight, id)
	close(flight.done)
}

func (s *writeStore) finishInFlight(id string, flight *inFlightWrite, text string, err, waiterErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finishInFlightLocked(id, flight, text, err, waiterErr)
}

func (s *writeStore) waitInFlight(ctx context.Context, flight *inFlightWrite) (string, bool, error) {
	select {
	case <-flight.done:
		if flight.waiterErr != nil {
			return "", false, flight.waiterErr
		}
		return flight.text, true, nil
	default:
	}
	s.mu.Lock()
	onWait := s.onWait
	s.mu.Unlock()
	if onWait != nil {
		onWait()
	}
	if ctx == nil {
		<-flight.done
		if flight.waiterErr != nil {
			return "", false, flight.waiterErr
		}
		return flight.text, true, nil
	}
	select {
	case <-flight.done:
		if flight.waiterErr != nil {
			return "", false, flight.waiterErr
		}
		return flight.text, true, nil
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func (s *writeStore) waitLeader(ctx context.Context, flight *inFlightWrite) (string, bool, error) {
	select {
	case <-flight.done:
		if flight.err != nil {
			return "", false, flight.err
		}
		return flight.text, false, nil
	default:
	}
	if ctx == nil {
		<-flight.done
		if flight.err != nil {
			return "", false, flight.err
		}
		return flight.text, false, nil
	}
	select {
	case <-flight.done:
		if flight.err != nil {
			return "", false, flight.err
		}
		return flight.text, false, nil
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func (s *writeStore) complete(id string, pending writeReceipt, flight *inFlightWrite, text string) (string, error) {
	text = clipText(text, maxReceiptTextRunes)
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.entries[id]
	if !ok || cur.Status != "pending" || cur.Key != pending.Key {
		err := errors.New("the Shortcut change may have completed; inspect it before retrying")
		s.finishInFlightLocked(id, flight, "", err, err)
		return "", err
	}
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: time.Now().UTC(), Text: text}
	if err := s.write(); err != nil {
		s.entries[id] = pending
		outErr := fmt.Errorf("the Shortcut change may have completed; inspect it before retrying: %w", err)
		s.finishInFlightLocked(id, flight, "", outErr, outErr)
		return "", outErr
	}
	s.finishInFlightLocked(id, flight, text, nil, nil)
	return text, nil
}

func (s *writeStore) runInFlight(id string, pending writeReceipt, flight *inFlightWrite, fn func() (string, error)) {
	finished := false
	defer func() {
		if r := recover(); r != nil || !finished {
			leaderErr := errors.New("Shortcut change outcome is unknown; inspect it before retrying")
			waiterErr := errors.New("the previous Shortcut change has an unknown outcome; inspect it before retrying")
			s.finishInFlight(id, flight, "", leaderErr, waiterErr)
		}
	}()
	text, err := fn()
	if err != nil {
		leaderErr := fmt.Errorf("Shortcut change outcome is unknown; inspect it before retrying: %w", err)
		waiterErr := fmt.Errorf("the previous Shortcut change has an unknown outcome; inspect it before retrying: %w", err)
		s.finishInFlight(id, flight, "", leaderErr, waiterErr)
		finished = true
		return
	}
	_, _ = s.complete(id, pending, flight, text)
	finished = true
}

func (s *writeStore) commitWithKeys(ctx context.Context, id, key, legacyKey string, preflight func() error, fn func() (string, error)) (string, bool, error) {
	if text, done, flight, err := s.lookup(id, key, legacyKey); err != nil || done {
		return text, done, err
	} else if flight != nil {
		return s.waitInFlight(ctx, flight)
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
	res, err := s.reserve(id, key, legacyKey)
	if err != nil || res.done {
		return res.text, res.done, err
	}
	if !res.owned {
		return s.waitInFlight(ctx, res.flight)
	}
	go s.runInFlight(id, res.pending, res.flight, fn)
	return s.waitLeader(ctx, res.flight)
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
