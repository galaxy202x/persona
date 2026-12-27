package main

import (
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

type writeStore struct {
	mu      sync.Mutex
	path    string
	entries map[string]writeReceipt
}

func newWriteStore(path string) *writeStore {
	return &writeStore{path: path, entries: map[string]writeReceipt{}}
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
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
	if len(data) > 2<<20 || json.Unmarshal(data, &s.entries) != nil || s.entries == nil {
		return nil, errors.New("Graft write receipts are invalid")
	}
	for id, r := range s.entries {
		if len(id) == 0 || len(id) > 128 || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

func isDefinitiveRejection(err error) bool {
	return errors.Is(err, errReadOnly) ||
		errors.Is(err, errForbidden) ||
		errors.Is(err, errToken) ||
		errors.Is(err, errNotFound) ||
		errors.Is(err, errRejected)
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	if len(id) == 0 || len(id) > 128 {
		return "", errors.New("invalid request_id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.entries[id]; ok {
		if old.Key != key {
			return "", errors.New("request_id was already used for different Graft parameters")
		}
		if old.Status == "done" {
			return old.Text, nil
		}
		return "", errors.New("the previous Graft change has an unknown outcome; inspect it before retrying")
	}
	if len(s.entries) >= 256 {
		return "", errors.New("Graft write receipt history is full; preserve it before more changes")
	}
	s.entries[id] = writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	if err := s.write(); err != nil {
		delete(s.entries, id)
		return "", err
	}
	text, err := fn()
	if err != nil {
		if isDefinitiveRejection(err) {
			prev := s.entries[id]
			delete(s.entries, id)
			if werr := s.write(); werr != nil {
				s.entries[id] = prev
				return "", fmt.Errorf("Graft rejected the operation (%w), and receipt cleanup failed: %v", err, werr)
			}
			return "", err
		}
		return "", fmt.Errorf("Graft change outcome is unknown; inspect it before retrying: %w", err)
	}
	s.entries[id] = writeReceipt{Key: key, Status: "done", StartedAt: time.Now().UTC(), Text: text}
	if err := s.write(); err != nil {
		return "", fmt.Errorf("the Graft change may have completed; inspect it before retrying: %w", err)
	}
	return text, nil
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
