package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestStoreSaveLockedAtomicPersistsPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s, err := openStore(dir, nil, nil)
	if err != nil {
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

	raw, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	var data Data
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("store is not valid JSON: %v: %s", err, raw)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		t.Fatalf("store should keep its trailing newline: %s", raw[len(raw)-1:])
	}
	assertNoTempFiles(t, dir)
}

func TestStoreSaveLockedFailureKeepsPreviousFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	s, err := openStore(dir, nil, nil)
	if err != nil {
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

	if err := s.saveLocked(); err == nil {
		t.Fatal("expected save to fail in a read-only directory")
	}

	got, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatal("previous store content was modified after a failed save")
	}
	if info, err := os.Stat(s.path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode changed: %v", err)
	}
	assertNoTempFiles(t, dir)
}

func TestLoadOrCreateTokenAtomicPersistsPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	tok, err := loadOrCreateToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 64 {
		t.Fatalf("token length = %d, want 64 hex chars", len(tok))
	}

	path := filepath.Join(dir, "api-token")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("token mode = %o, want 0600", got)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(raw)) != tok {
		t.Fatalf("token file content does not match returned token")
	}

	again, err := loadOrCreateToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again != tok {
		t.Fatal("existing token should be read back unchanged")
	}
	assertNoTempFiles(t, dir)
}

func TestLoadOrCreateTokenFailureLeavesNoTempFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if _, err := loadOrCreateToken(dir); err == nil {
		t.Fatal("expected token creation to fail in a read-only directory")
	}
	assertNoTempFiles(t, dir)
}
