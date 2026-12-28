package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	maxReceipts             = 256
	maxReceiptFile          = 2 << 20
	maxReceiptTextBytes     = 1024
	maxReceiptTextJSONBytes = 1536
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type inflightWrite struct {
	digest   string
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
	inflight map[string]*inflightWrite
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
	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("Memos write receipts path must be a regular file")
	}
	if info.Size() > maxReceiptFile {
		return nil, errors.New("Memos write receipts are invalid")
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
	if !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		return nil, errors.New("Memos write receipts path must be a regular file")
	}
	data, err := ext.ReadBounded(f, maxReceiptFile)
	if err != nil {
		return nil, errors.New("Memos write receipts are invalid")
	}
	if err := decodeStrictObject(data, &s.entries, strictJSONOpts{
		maxBytes:        maxReceiptFile,
		allowNull:       false,
		allowUnknown:    false,
		caseFoldTopKeys: false,
	}); err != nil || s.entries == nil {
		return nil, errors.New("Memos write receipts are invalid")
	}
	if len(s.entries) > maxReceipts {
		return nil, errors.New("Memos write receipts exceed maximum entries")
	}
	for id, r := range s.entries {
		if validRequestID(id) != nil || r.Key == "" || (r.Status != "pending" && r.Status != "done") || !utf8.ValidString(r.Text) {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

func receiptKeyDigest(rawKey string) string {
	sum := sha256.Sum256([]byte(rawKey))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func receiptKeyMatches(storedKey, digest, rawKey string) bool {
	return storedKey == digest || storedKey == rawKey
}

func (s *writeStore) commit(ctx context.Context, id, rawKey string, preflight func() error, fn func() (string, error)) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("Memos write store is not initialized")
	}
	if err := validRequestID(id); err != nil {
		return "", false, err
	}
	if rawKey == "" {
		return "", false, inputError{msg: "write key is required"}
	}
	digest := receiptKeyDigest(rawKey)

	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inflightWrite{}
	}
	if old, ok := s.entries[id]; ok {
		if !receiptKeyMatches(old.Key, digest, rawKey) {
			s.mu.Unlock()
			return "", false, errors.New("request_id was already used for different Memos parameters")
		}
		if old.Status == "done" {
			s.mu.Unlock()
			return old.Text, true, nil
		}
		if call, active := s.inflight[id]; active {
			s.mu.Unlock()
			return waitInflight(ctx, call, false)
		}
		s.mu.Unlock()
		return "", false, errors.New("the previous Memos change has an unknown outcome; inspect it before retrying")
	}
	if call, active := s.inflight[id]; active {
		if call.digest != digest {
			s.mu.Unlock()
			return "", false, errors.New("request_id was already used for different Memos parameters")
		}
		s.mu.Unlock()
		return waitInflight(ctx, call, false)
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return "", false, err
		}
	}
	if len(s.entries) >= maxReceipts {
		s.mu.Unlock()
		return "", false, errors.New("Memos write receipt history is full; preserve it before more changes")
	}

	call := &inflightWrite{digest: digest, done: make(chan struct{})}
	s.inflight[id] = call

	var pending writeReceipt
	if preflight == nil {
		pending = writeReceipt{Key: digest, Status: "pending", StartedAt: time.Now().UTC()}
		s.entries[id] = pending
		if err := s.write(); err != nil {
			delete(s.entries, id)
			delete(s.inflight, id)
			s.mu.Unlock()
			call.err = err
			close(call.done)
			return "", false, err
		}
	}
	s.mu.Unlock()

	go s.runInflight(id, digest, call, pending, preflight, fn)

	return waitInflight(ctx, call, true)
}

func (s *writeStore) runInflight(id, digest string, call *inflightWrite, pending writeReceipt, preflight func() error, fn func() (string, error)) {
	completed := false
	finish := func(resText string, resErr error) {
		call.text = resText
		call.err = resErr
		completed = true
		close(call.done)
	}
	defer func() {
		if !completed {
			rec := recover()
			s.mu.Lock()
			if s.inflight[id] == call {
				delete(s.inflight, id)
			}
			s.mu.Unlock()
			call.panicked = true
			call.panicVal = rec
			call.err = errors.New("Memos change aborted unexpectedly; inspect it before retrying")
			close(call.done)
		}
	}()

	if preflight != nil {
		if err := preflight(); err != nil {
			s.mu.Lock()
			if s.inflight[id] == call {
				delete(s.inflight, id)
			}
			s.mu.Unlock()
			finish("", err)
			return
		}
		s.mu.Lock()
		if len(s.entries) >= maxReceipts {
			if s.inflight[id] == call {
				delete(s.inflight, id)
			}
			s.mu.Unlock()
			finish("", errors.New("Memos write receipt history is full; preserve it before more changes"))
			return
		}
		pending = writeReceipt{Key: digest, Status: "pending", StartedAt: time.Now().UTC()}
		s.entries[id] = pending
		if err := s.write(); err != nil {
			delete(s.entries, id)
			if s.inflight[id] == call {
				delete(s.inflight, id)
			}
			s.mu.Unlock()
			finish("", err)
			return
		}
		s.mu.Unlock()
	}

	text, err := fn()
	s.mu.Lock()
	if err != nil {
		if s.inflight[id] == call {
			delete(s.inflight, id)
		}
		s.mu.Unlock()
		finish("", fmt.Errorf("Memos change outcome is unknown; inspect it before retrying: %w", err))
		return
	}
	storedText := clipReceiptText(text)
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: time.Now().UTC(), Text: storedText}
	if err := s.write(); err != nil {
		// Roll back in-memory state to pending so replays remain consistent with disk.
		s.entries[id] = pending
		if s.inflight[id] == call {
			delete(s.inflight, id)
		}
		s.mu.Unlock()
		finish("", fmt.Errorf("the Memos change may have completed; inspect it before retrying: %w", err))
		return
	}
	if s.inflight[id] == call {
		delete(s.inflight, id)
	}
	s.mu.Unlock()
	finish(storedText, nil)
}

func waitInflight(ctx context.Context, call *inflightWrite, isLeader bool) (string, bool, error) {
	finish := func() (string, bool, error) {
		if call.panicked {
			if isLeader {
				panic(call.panicVal)
			}
			return "", false, call.err
		}
		if call.err != nil {
			return "", false, call.err
		}
		return call.text, !isLeader, nil
	}
	if ctx == nil {
		<-call.done
		return finish()
	}
	select {
	case <-call.done:
		return finish()
	default:
	}
	select {
	case <-call.done:
		return finish()
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func (s *writeStore) write() error {
	if s.path == "" {
		return nil
	}
	if info, err := os.Lstat(s.path); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("Memos write receipts path must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptFile {
		return errors.New("Memos write receipts exceed maximum size")
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}

func clipReceiptText(text string) string {
	clean := sanitizeSingleLine(text)
	out := clipBytesUTF8(clean, maxReceiptTextBytes)
	raw, err := json.Marshal(out)
	if err != nil || len(raw) <= maxReceiptTextJSONBytes {
		return out
	}
	lo, hi := 0, len(out)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		cand := clipBytesUTF8(out, mid)
		if b, merr := json.Marshal(cand); merr == nil && len(b) <= maxReceiptTextJSONBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return clipBytesUTF8(out, lo)
}

func clipBytesUTF8(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	const ellipsis = "…"
	if maxBytes <= len(ellipsis) {
		return ""
	}
	cut := maxBytes - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + ellipsis
}
