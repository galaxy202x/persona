package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testLogger(logs *[]string) func(string, ...any) {
	return func(format string, args ...any) {
		*logs = append(*logs, fmt.Sprintf(format, args...))
	}
}

// TestStoreFlushAtomicPersistsPrivateState pins the shared atomic persistence
// contract for the reading store: the data directory is 0700, reading.json is
// 0600, the state JSON round-trips, and no temporary file remains.
func TestStoreFlushAtomicPersistsPrivateState(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private", "data")
	var logs []string
	s := openStore(dir, testLogger(&logs))
	s.readingState = readingState{
		Mode: modeTranslation,
		Words: map[string]savedWord{
			"hello": {Lemma: "hello", Gloss: "你好"},
		},
	}
	s.flush()

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

	info, err := os.Stat(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	data, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	var got readingState
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("state file is not valid JSON: %v: %s", err, data)
	}
	if w := got.Words["hello"]; w.Gloss != "你好" {
		t.Fatalf("word did not round-trip: %+v", w)
	}

	assertNoAtomicTempFiles(t, dir)
}

// TestStoreFlushReadOnlyDirPreservesFile pins the failure path for the
// log-and-continue flush: a read-only directory leaves the previous file
// untouched, records the failure, and leaves no temporary file behind.
func TestStoreFlushReadOnlyDirPreservesFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}

	dir := filepath.Join(t.TempDir(), "private", "data")
	var logs []string
	s := openStore(dir, testLogger(&logs))
	s.readingState = readingState{
		Mode:  modeTranslation,
		Words: map[string]savedWord{"a": {Lemma: "a", Gloss: "甲"}},
	}
	s.flush()

	original, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	s.readingState.Words["b"] = savedWord{Lemma: "b", Gloss: "乙"}
	s.flush()

	if len(logs) == 0 {
		t.Fatal("expected flush to log the write failure in a read-only directory")
	}

	after, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("existing state file changed after a failed flush")
	}
	assertNoAtomicTempFiles(t, dir)
}

// assertNoAtomicTempFiles fails when the directory holds a leftover temporary
// file from the shared writer or the legacy reading.json.tmp-* pattern.
func assertNoAtomicTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.Contains(name, ".tmp") {
			t.Fatalf("temporary file left behind in %s: %s", dir, name)
		}
	}
}
