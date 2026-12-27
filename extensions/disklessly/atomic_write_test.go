package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWriteFileAtomicPersistsPrivateFile pins the shared atomic persistence
// contract for the cold-index helper: the parent directory is created with
// mode 0700, the file is written with mode 0600, the payload round-trips, and
// no temporary file is left behind.
func TestWriteFileAtomicPersistsPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cold")
	name := "catalog.json"
	want := []byte(`{"machines":[]}`)
	if err := writeFileAtomic(dir, name, want); err != nil {
		t.Fatal(err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

	path := filepath.Join(dir, name)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(want) {
		t.Fatalf("payload changed: got %q want %q", data, want)
	}

	leftovers, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

// TestSaveAtomicPersistsPrivateState pins the main state-file writer: it keeps
// the indented JSON plus trailing newline, writes mode 0600, and leaves no
// temporary file behind.
func TestSaveAtomicPersistsPrivateState(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s := newStore(dir)
	if err := s.save(&State{}); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	data, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	var decoded State
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("state file is not valid JSON: %v: %s", err, data)
	}
	if !strings.HasSuffix(string(data), "\n") {
		t.Fatalf("state file should end with a newline: %s", data)
	}

	leftovers, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}
