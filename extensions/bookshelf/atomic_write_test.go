package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestStoreSaveAtomicPersistsPrivateFile pins the atomic persistence contract
// for reading progress: the file is written into a 0700 directory with 0600
// mode, the payload round-trips, and no temporary file remains.
func TestStoreSaveAtomicPersistsPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private", "data")
	path := filepath.Join(dir, "progress.json")
	store := &Store{
		Path:  path,
		data:  map[string]Progress{"book-1": {Title: "Title", Chapter: 2, Offset: 3, Updated: time.Now()}},
		prefs: map[string]int{"book-1": 12},
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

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
	var got file
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("progress file is not valid JSON: %v: %s", err, data)
	}
	if got.Books["book-1"].Chapter != 2 || got.Prefs["book-1"] != 12 {
		t.Fatalf("progress did not round-trip: %s", data)
	}

	assertNoBookshelfTempFiles(t, dir, path)
}

// TestStoreSaveAtomicReadOnlyDirLeavesNoTemp pins the failure path: in a
// read-only directory the save fails, the previous progress file is kept, and
// neither the legacy fixed ".tmp" name nor the shared writer's temp name is
// left behind.
func TestStoreSaveAtomicReadOnlyDirLeavesNoTemp(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}

	dir := filepath.Join(t.TempDir(), "private", "data")
	path := filepath.Join(dir, "progress.json")
	store := &Store{
		Path:  path,
		data:  map[string]Progress{"book-1": {Title: "Title", Chapter: 1}},
		prefs: map[string]int{},
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	store.data["book-2"] = Progress{Title: "Second", Chapter: 9}
	if err := store.save(); err == nil {
		t.Fatal("expected the save to fail in a read-only directory")
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("existing progress file changed after a failed save")
	}

	assertNoBookshelfTempFiles(t, dir, path)
}

func assertNoBookshelfTempFiles(t *testing.T, dir, path string) {
	t.Helper()
	for _, pattern := range []string{".*.tmp", filepath.Base(path) + ".tmp"} {
		leftovers, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			t.Fatal(err)
		}
		if len(leftovers) != 0 {
			t.Fatalf("temporary files left behind (%s): %v", pattern, leftovers)
		}
	}
}
