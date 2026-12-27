package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWriteStoreAtomicPersistsPrivateFile pins the shared atomic persistence
// contract for the write-receipt store: the data directory is 0700, the file is
// 0600, the receipts JSON round-trips, and no temporary file remains.
func TestWriteStoreAtomicPersistsPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private", "data")
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.entries["request-1"] = writeReceipt{Key: "key-1", Status: "done", Text: "saved"}
	if err := s.write(); err != nil {
		t.Fatal(err)
	}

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
	var got map[string]writeReceipt
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("persisted file is not valid receipts JSON: %v: %s", err, data)
	}
	if rec := got["request-1"]; rec.Status != "done" || rec.Key != "key-1" {
		t.Fatalf("receipt did not round-trip: %+v", rec)
	}

	assertNoAtomicTempFiles(t, dir)
}

// TestWriteStoreAtomicReadOnlyDirPreservesFile pins the failure path for the
// receipt store: a read-only directory fails the write, keeps the previous file
// byte-for-byte, and leaves no temporary file.
func TestWriteStoreAtomicReadOnlyDirPreservesFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}

	dir := filepath.Join(t.TempDir(), "private", "data")
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.entries["request-1"] = writeReceipt{Key: "key-1", Status: "done"}
	if err := s.write(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	s.entries["request-2"] = writeReceipt{Key: "key-2", Status: "pending"}
	if err := s.write(); err == nil {
		t.Fatal("expected the write to fail in a read-only directory")
	}

	after, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("existing receipt file changed after a failed write")
	}
	assertNoAtomicTempFiles(t, dir)
}

// TestAtomicWriteFile0600PersistsPrivateJSON pins the shared vault/reminder
// helper: it creates the parent directory 0700, writes 0600 JSON, round-trips,
// and surfaces the failure path without replacing the existing file.
func TestAtomicWriteFile0600PersistsPrivateJSON(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "private", "vault")
	path := filepath.Join(parent, "creds.json")
	payload := []byte(`{"client_id":"example"}`)

	if err := atomicWriteFile0600(path, payload); err != nil {
		t.Fatal(err)
	}

	dirInfo, err := os.Stat(parent)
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
	var got map[string]string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("persisted file is not valid JSON: %v: %s", err, data)
	}
	if got["client_id"] != "example" {
		t.Fatalf("payload did not round-trip: %s", data)
	}

	assertNoAtomicTempFiles(t, parent)

	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })

	if err := atomicWriteFile0600(path, []byte(`{"client_id":"changed"}`)); err == nil {
		t.Fatal("expected the write to fail in a read-only directory")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(payload) {
		t.Fatalf("existing file changed after a failed write")
	}
	assertNoAtomicTempFiles(t, parent)
}

// assertNoAtomicTempFiles fails when the directory holds a leftover temporary
// file from the shared writer or any legacy dot-prefixed temp pattern.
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
