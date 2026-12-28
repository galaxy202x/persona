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

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxWriteReceipts      = 256
	maxWriteReceiptsBytes = 2 << 20
	maxReceiptTextRunes   = 1024
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type inflightCall struct {
	canonicalKey string
	legacyKey    string
	done         chan struct{}
	text         string
	retryable    bool
	err          error
}

func (c *inflightCall) matches(canonicalKey, legacyKey string) bool {
	if c.canonicalKey == canonicalKey {
		return true
	}
	return legacyKey != "" && c.legacyKey == legacyKey
}

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inflightCall
	onWait   func(id string) // test hook invoked just before waiting on an in-flight call
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inflightCall{},
	}
}

func ensureSafeDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("BookStack data directory must be a real directory")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err = os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("BookStack data directory must be a real directory")
	}
	return nil
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	cleanDir := filepath.Clean(dir)
	if err := ensureSafeDir(cleanDir); err != nil {
		return nil, err
	}
	s := newWriteStore(filepath.Join(cleanDir, "write-receipts.json"))
	linfo, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, errors.New("BookStack write receipts must be a regular file")
	}
	if linfo.Size() > maxWriteReceiptsBytes {
		return nil, errors.New("BookStack write receipts are invalid")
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
		return nil, errors.New("BookStack write receipts must be a regular file")
	}
	if finfo.Size() > maxWriteReceiptsBytes {
		return nil, errors.New("BookStack write receipts are invalid")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxWriteReceiptsBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxWriteReceiptsBytes {
		return nil, errors.New("BookStack write receipts are invalid")
	}
	var entries map[string]writeReceipt
	if err := decodeStrictJSONObject(data, &entries, strictJSONOptions{
		allowUnknown:    false,
		exactStructKeys: true,
		mapTopLevel:     true,
	}); err != nil || entries == nil {
		return nil, errors.New("BookStack write receipts are invalid")
	}
	if len(entries) > maxWriteReceipts {
		return nil, errors.New("BookStack write receipts are invalid")
	}
	for id, r := range entries {
		if !validRequestID(id) || strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	s.entries = entries
	return s, nil
}

func receiptKeyMatches(stored, canonicalKey, legacyKey string) bool {
	if stored == canonicalKey {
		return true
	}
	return legacyKey != "" && stored == legacyKey
}

func (s *writeStore) reservedCountLocked() int {
	count := len(s.entries)
	for id := range s.inflight {
		if _, exists := s.entries[id]; !exists {
			count++
		}
	}
	return count
}

func (s *writeStore) commit(
	ctx context.Context,
	id, canonicalKey, legacyKey string,
	preflight func(context.Context) error,
	mutate func(context.Context) (string, error),
) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("BookStack write receipt store is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !validRequestID(id) {
		return "", false, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	if strings.TrimSpace(canonicalKey) == "" {
		return "", false, errors.New("missing BookStack write receipt key")
	}
	if mutate == nil {
		return "", false, errors.New("missing BookStack write operation")
	}

	var call *inflightCall
	for {
		s.mu.Lock()
		if s.entries == nil {
			s.entries = map[string]writeReceipt{}
		}
		if s.inflight == nil {
			s.inflight = map[string]*inflightCall{}
		}
		if active, ok := s.inflight[id]; ok {
			hook := s.onWait
			s.mu.Unlock()
			if !active.matches(canonicalKey, legacyKey) {
				return "", false, errors.New("request_id was already used for different BookStack parameters")
			}
			if hook != nil {
				hook(id)
			}
			waitedDone := false
			select {
			case <-active.done:
				waitedDone = true
			default:
			}
			if !waitedDone {
				select {
				case <-active.done:
					waitedDone = true
				case <-ctx.Done():
					return "", false, ctx.Err()
				}
			}
			// If the leader exited before persisting a pending receipt because its own
			// context was canceled, a still-live waiter retries as leader.
			if active.err != nil && active.retryable && ctx.Err() == nil {
				continue
			}
			return active.text, false, active.err
		}
		if old, ok := s.entries[id]; ok {
			s.mu.Unlock()
			if !receiptKeyMatches(old.Key, canonicalKey, legacyKey) {
				return "", false, errors.New("request_id was already used for different BookStack parameters")
			}
			if old.Status == "done" {
				return old.Text, false, nil
			}
			return "", false, errors.New("the previous BookStack change has an unknown outcome; inspect it before retrying")
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return "", false, err
		}
		if s.reservedCountLocked() >= maxWriteReceipts {
			s.mu.Unlock()
			return "", false, errors.New("BookStack write receipt history is full; preserve it before more changes")
		}
		call = &inflightCall{
			canonicalKey: canonicalKey,
			legacyKey:    legacyKey,
			done:         make(chan struct{}),
		}
		s.inflight[id] = call
		s.mu.Unlock()
		break
	}

	finished := false
	defer func() {
		if finished {
			return
		}
		s.mu.Lock()
		if s.inflight[id] == call {
			delete(s.inflight, id)
		}
		s.mu.Unlock()
		call.err = errors.New("BookStack change aborted unexpectedly; inspect it before retrying")
		close(call.done)
	}()

	complete := func(resText string, retryable bool, resErr error) {
		call.text = resText
		call.retryable = retryable
		call.err = resErr
		s.mu.Lock()
		if s.inflight[id] == call {
			delete(s.inflight, id)
		}
		s.mu.Unlock()
		finished = true
		close(call.done)
	}

	if preflight != nil {
		if err := preflight(ctx); err != nil {
			retryable := ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
			complete("", retryable, err)
			return "", false, err
		}
	}
	if err := ctx.Err(); err != nil {
		complete("", true, err)
		return "", false, err
	}

	startedAt := time.Now().UTC()
	s.mu.Lock()
	if len(s.entries) >= maxWriteReceipts {
		if s.inflight[id] == call {
			delete(s.inflight, id)
		}
		s.mu.Unlock()
		err := errors.New("BookStack write receipt history is full; preserve it before more changes")
		call.err = err
		finished = true
		close(call.done)
		return "", false, err
	}
	pending := writeReceipt{Key: canonicalKey, Status: "pending", StartedAt: startedAt}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		if s.inflight[id] == call {
			delete(s.inflight, id)
		}
		s.mu.Unlock()
		call.err = err
		finished = true
		close(call.done)
		return "", false, err
	}
	s.mu.Unlock()

	text, err := mutate(ctx)
	if err != nil {
		wrapped := fmt.Errorf("BookStack change outcome is unknown; inspect it before retrying: %w", err)
		complete("", false, wrapped)
		return "", false, wrapped
	}

	doneText := clipText(text, maxReceiptTextRunes)
	s.mu.Lock()
	prev := s.entries[id]
	s.entries[id] = writeReceipt{Key: canonicalKey, Status: "done", StartedAt: startedAt, Text: doneText}
	if err := s.write(); err != nil {
		s.entries[id] = prev
		if s.inflight[id] == call {
			delete(s.inflight, id)
		}
		s.mu.Unlock()
		wrapped := fmt.Errorf("the BookStack change may have completed; inspect it before retrying: %w", err)
		call.err = wrapped
		finished = true
		close(call.done)
		return "", false, wrapped
	}
	if s.inflight[id] == call {
		delete(s.inflight, id)
	}
	s.mu.Unlock()

	call.text = doneText
	finished = true
	close(call.done)
	return doneText, true, nil
}

func (s *writeStore) write() error {
	if s == nil || s.path == "" {
		return nil
	}
	dir := filepath.Dir(s.path)
	dinfo, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if dinfo.Mode()&os.ModeSymlink != 0 || !dinfo.IsDir() {
		return errors.New("BookStack data directory must be a real directory")
	}
	if info, err := os.Lstat(s.path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("BookStack write receipts must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entries := s.entries
	if entries == nil {
		entries = map[string]writeReceipt{}
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if len(data) > maxWriteReceiptsBytes {
		return errors.New("BookStack write receipts exceed size limit")
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
