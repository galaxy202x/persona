package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

type store string

// maxWorkspaceBytes bounds a single workspace state file so a damaged or
// oversized file cannot exhaust memory. Writes enforce the same limit so a
// committed workspace always stays readable.
const maxWorkspaceBytes = 16 << 20

var errWorkspaceTooLarge = errors.New("workspace data too large")

type limitedWriter struct {
	w   io.Writer
	max int64
	n   int64
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n+int64(len(p)) > l.max {
		return 0, errWorkspaceTooLarge
	}
	n, err := l.w.Write(p)
	l.n += int64(n)
	return n, err
}

func readWorkspaceFile(name string) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxWorkspaceBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxWorkspaceBytes {
		return nil, errWorkspaceTooLarge
	}
	return data, nil
}

func (s store) dir(id string) (string, error) {
	if s == "" || !validID.MatchString(id) {
		return "", errors.New("extension data directory and a valid workspace ID are required")
	}
	return filepath.Join(string(s), "directions", id), nil
}

func (s store) load(id string) (workspace, error) {
	dir, err := s.dir(id)
	if err != nil {
		return workspace{}, err
	}
	b, err := readWorkspaceFile(filepath.Join(dir, "workspace.json"))
	if err != nil {
		return workspace{}, err
	}
	var w workspace
	if err = json.Unmarshal(b, &w); err != nil || w.ID != id {
		return workspace{}, errors.New("invalid workspace data")
	}
	return w, nil
}

// update serializes CLI and hub writers on the directory inode. Readers see
// either complete version of the file. An unchanged import does no writes.
func (s store) update(id string, create bool, change func(*workspace) error) error {
	dir, err := s.dir(id)
	if err != nil {
		return err
	}
	if create {
		if err = os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	lock, err := lockDirectory(dir)
	if err != nil {
		return err
	}
	defer lock.close()
	w, err := s.load(id)
	if create && errors.Is(err, os.ErrNotExist) {
		w.ID = id
	} else if err != nil {
		return err
	}
	if err := change(&w); err != nil {
		if errors.Is(err, unchanged) {
			return nil
		}
		return err
	}
	f, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(&limitedWriter{w: f, max: maxWorkspaceBytes}).Encode(w)
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, "workspace.json")); err != nil {
		return err
	}
	return lock.sync()
}

var unchanged = errors.New("already imported")
