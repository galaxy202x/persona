package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestWriteStoreAtomicPersistsPrivateFile pins the shared atomic persistence
// contract for the write-receipt store: the file lives in a 0700 directory,
// is created with 0600 mode, the payload round-trips, no temporary file is left
// behind, and an empty path stays a no-op.
func TestWriteStoreAtomicPersistsPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private", "data")
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	store.entries["receipt-1"] = writeReceipt{Status: "done"}
	if err := store.write(); err != nil {
		t.Fatal(err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

	info, err := os.Stat(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	data, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]writeReceipt
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("persisted file is not valid receipts JSON: %v: %s", err, data)
	}
	if got["receipt-1"].Status != "done" {
		t.Fatalf("receipt did not round-trip: %s", data)
	}

	assertNoAtomicTempFiles(t, dir)

	emptyStore, err := openWriteStore("")
	if err != nil {
		t.Fatal(err)
	}
	if err := emptyStore.write(); err != nil {
		t.Fatalf("empty path should be a no-op, got %v", err)
	}
}

// TestWriteStoreAtomicReadOnlyDirLeavesNoTemp pins the failure path: when the
// data directory is not writable the write returns an error, the previously
// persisted file is left untouched, and no temporary file remains.
func TestWriteStoreAtomicReadOnlyDirLeavesNoTemp(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}

	dir := filepath.Join(t.TempDir(), "private", "data")
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	store.entries["receipt-1"] = writeReceipt{Status: "done"}
	if err := store.write(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	store.entries["receipt-2"] = writeReceipt{Status: "pending"}
	if err := store.write(); err == nil {
		t.Fatal("expected the write to fail in a read-only directory")
	}

	after, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("existing receipt file changed after a failed write")
	}

	assertNoAtomicTempFiles(t, dir)
}

// assertNoAtomicTempFiles fails when the directory still holds a temporary
// file from either the shared writer or the legacy ".receipts-*" pattern.
func assertNoAtomicTempFiles(t *testing.T, dir string) {
	t.Helper()
	for _, pattern := range []string{".*.tmp", ".receipts-*"} {
		leftovers, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			t.Fatal(err)
		}
		if len(leftovers) != 0 {
			t.Fatalf("temporary files left behind (%s): %v", pattern, leftovers)
		}
	}
}
