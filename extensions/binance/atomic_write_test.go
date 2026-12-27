package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLedgerSaveAtomicPersistsPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	l := &ledger{path: filepath.Join(dir, "ledger.json"), st: emptyState()}
	l.st.Day = "2026-12-27"
	l.st.UsedUSDT = 12.5

	if err := l.save(); err != nil {
		t.Fatal(err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

	info, err := os.Stat(l.path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	raw, err := os.ReadFile(l.path)
	if err != nil {
		t.Fatal(err)
	}
	var got ledgerState
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("ledger is not valid JSON: %v: %s", err, raw)
	}
	if got.Day != "2026-12-27" || got.UsedUSDT != 12.5 {
		t.Fatalf("persisted ledger mismatch: %+v", got)
	}

	leftovers, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

func TestLedgerSaveFailureKeepsPreviousFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	l := &ledger{path: filepath.Join(dir, "ledger.json"), st: emptyState()}
	l.st.Day = "2026-12-27"
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(l.path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	l.st.Day = "2099-01-01"
	if err := l.save(); err == nil {
		t.Fatal("expected save to fail in a read-only directory")
	}

	got, err := os.ReadFile(l.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("previous ledger was modified after a failed save")
	}
	if info, err := os.Stat(l.path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode changed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}
