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
		return nil, errors.New("Linear write receipts are invalid")
	}
	for id, r := range s.entries {
		if len(id) == 0 || len(id) > 128 || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.entries[id]; ok {
		if old.Key != key {
			return "", errors.New("request_id was already used for different Linear parameters")
		}
		if old.Status == "done" {
			return old.Text, nil
		}
		return "", errors.New("the previous Linear change has an unknown outcome; inspect it before retrying")
	}
	s.prune()
	if len(s.entries) >= 256 {
		return "", errors.New("Linear write receipt history is full; preserve it before more changes")
	}
	s.entries[id] = writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	if err := s.write(); err != nil {
		delete(s.entries, id)
		return "", err
	}
	text, err := fn()
	if err != nil {
		return "", fmt.Errorf("Linear change outcome is unknown; inspect it before retrying: %w", err)
	}
	s.entries[id] = writeReceipt{Key: key, Status: "done", StartedAt: time.Now().UTC(), Text: text}
	if err := s.write(); err != nil {
		return "", fmt.Errorf("the Linear change may have completed; inspect it before retrying: %w", err)
	}
	return text, nil
}

// prune forgets finished writes older than a day, and the oldest finished ones while the
// history is full; a pending write is never forgotten, its outcome being unknown.
func (s *writeStore) prune() {
	for id, r := range s.entries {
		if r.Status == "done" && time.Since(r.StartedAt) > 24*time.Hour {
			delete(s.entries, id)
		}
	}
	for len(s.entries) >= 256 {
		oldest := ""
		for id, r := range s.entries {
			if r.Status == "done" && (oldest == "" || r.StartedAt.Before(s.entries[oldest].StartedAt)) {
				oldest = id
			}
		}
		if oldest == "" {
			return
		}
		delete(s.entries, oldest)
	}
}

func (s *writeStore) write() error { return saveJSON(s.path, s.entries) }

// saveJSON replaces a private file atomically with mode 0600; an empty path keeps nothing.
func saveJSON(path string, v any) error {
	if path == "" {
		return nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return pluginkit.WriteFileAtomic(path, data, 0o600)
}
