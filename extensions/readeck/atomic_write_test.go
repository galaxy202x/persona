package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestWriteStoreAtomicPersistsPrivateFile pins the shared atomic persistence
// contract: the receipt file is written in a nested 0700 directory with mode
// 0600, the payload round-trips, no temporary file is left behind, and an empty
// path stays a no-op.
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

	leftovers, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}

	emptyStore, err := openWriteStore("")
	if err != nil {
		t.Fatal(err)
	}
	if err := emptyStore.write(); err != nil {
		t.Fatalf("empty path should be a no-op, got %v", err)
	}
}
