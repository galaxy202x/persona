// Package store keeps the extension's state as JSON files in its data directory: the drafts (cards/), the local
// version log, the evidence (evidence/), the scan watermarks, the weekly proposals, the saves waiting for the
// owner's confirmation and the blind tests. Every write replaces a file whole (written beside it, then renamed), so a
// crash never leaves half a file.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/pluginkit"
)

// The files the extension keeps, relative to its data directory.
const (
	Versions   = "versions.json"
	Watermarks = "watermarks.json"
	Proposals  = "proposals.json"
	Pending    = "pending.json"
	Scan       = "scan.json"
	Holdout    = "evidence/holdout.json"
)

// Card is a draft's file.
func Card(key string) string { return "cards/" + key + ".json" }

// Evidence is a draft's evidence file.
func Evidence(key string) string { return "evidence/" + key + ".json" }

// Blind is a blind test's file.
func Blind(id string) string { return "blind/" + id + ".json" }

// maxFileBytes bounds one stored JSON file. Every file the extension writes is bounded by its own limits (for
// example at most 3000 evidence items); a larger file is corrupt or foreign and is refused before reading it whole.
const maxFileBytes = 64 << 20

// Store is the data directory.
type Store struct {
	dir string
	mu  sync.Mutex
}

// Open is the store in dir, made when missing.
func Open(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("no data directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, redactPathError(err, "data directory")
	}
	return &Store{dir: dir}, nil
}

// redactPathError replaces a host path in a file error with the store-relative name, so errors that reach tools,
// scan reports and the page never reveal the extension's data directory.
func redactPathError(err error, name string) error {
	if err == nil {
		return nil
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return &fs.PathError{Op: pe.Op, Path: name, Err: pe.Err}
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return &os.LinkError{Op: le.Op, Old: name, New: name, Err: le.Err}
	}
	return err
}

// Dir is the data directory.
func (s *Store) Dir() string { return s.dir }

func (s *Store) path(name string) (string, error) {
	// Backslashes are separators in the shared primitive too, so normalize
	// before the lexical checks to keep validation and the opened path equal.
	normalized := strings.ReplaceAll(name, `\`, "/")
	clean := filepath.Clean(normalized)
	// The store keeps files strictly below its directory; JoinUnder allows the
	// root itself, so keep the explicit root-equality and prefix rejection.
	if clean == "." || filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("bad file name %q", name)
	}
	full, err := pluginkit.JoinUnder(s.dir, clean)
	if err != nil {
		return "", fmt.Errorf("bad file name %q", name)
	}
	return full, nil
}

// Load reads name into v. A missing file leaves v as it is and is no error.
func (s *Store) Load(name string, v any) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return redactPathError(err, name)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return redactPathError(err, name)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s: not a regular file", name)
	}
	if info.Size() > maxFileBytes {
		return fmt.Errorf("%s: file is too large", name)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return redactPathError(err, name)
	}
	if len(raw) > maxFileBytes {
		return fmt.Errorf("%s: file is too large", name)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// Save writes v to name whole.
func (s *Store) Save(name string, v any) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return redactPathError(err, name)
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".*")
	if err != nil {
		return redactPathError(err, name)
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return redactPathError(err, name)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return redactPathError(err, name)
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		os.Remove(tmp.Name())
		return redactPathError(err, name)
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		os.Remove(tmp.Name())
		return redactPathError(err, name)
	}
	return nil
}

// Remove deletes name; a missing file is no error.
func (s *Store) Remove(name string) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return redactPathError(err, name)
	}
	return nil
}
