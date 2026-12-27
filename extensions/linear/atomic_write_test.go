package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestSaveJSONAtomicPrivateFile pins the shared atomic helper used by both the
// write-receipt and sync-state stores: mode 0600, JSON round-trip, and no
// temporary file left behind. An empty path remains a no-op.
func TestSaveJSONAtomicPrivateFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sync-state.json")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := saveJSON(path, map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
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
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("persisted file is not valid JSON: %v: %s", err, data)
	}
	if got["ok"] != true {
		t.Fatalf("payload did not round-trip: %s", data)
	}

	leftovers, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}

	if err := saveJSON("", map[string]any{}); err != nil {
		t.Fatalf("empty path should be a no-op, got %v", err)
	}
}
