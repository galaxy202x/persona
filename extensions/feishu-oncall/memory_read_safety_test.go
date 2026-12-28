package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMemoryReadersRejectSymlinksAndOversizedFiles(t *testing.T) {
	dataDir := t.TempDir()
	if err := ensureDataDirs(dataDir); err != nil {
		t.Fatal(err)
	}
	_, casesDir, _, casesIndexPath, pitfallsPath, _, _ := memoryPaths(dataDir)
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("secret-value"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(casesDir, "rcase_link.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, md := readCaseReportMarkdown(dataDir, "rcase_link"); md != "" {
		t.Fatalf("symlinked report read: %q", md)
	}
	if err := os.Symlink(secret, casesIndexPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	snap := readPublicMemorySnapshot(dataDir)
	if snap.CasesIndexMD != "" || snap.PitfallsMD != "" {
		t.Fatalf("symlinked snapshot read: %+v", snap)
	}

	if err := os.Remove(casesIndexPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(casesIndexPath, []byte("index-ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pitfallsPath, []byte("pitfall-ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap = readPublicMemorySnapshot(dataDir)
	if snap.CasesIndexMD != "index-ok" || snap.PitfallsMD != "pitfall-ok" {
		t.Fatalf("regular snapshot read failed: %+v", snap)
	}

	huge := filepath.Join(casesDir, "rcase_huge.md")
	f, err := os.Create(huge)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(16<<20 + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, md := readCaseReportMarkdown(dataDir, "rcase_huge"); md != "" {
		t.Fatalf("oversized report read: %d bytes", len(md))
	}
	if err := os.Truncate(casesIndexPath, 1<<20+1); err != nil {
		t.Fatal(err)
	}
	snap = readPublicMemorySnapshot(dataDir)
	if snap.CasesIndexMD != "" || snap.PitfallsMD != "pitfall-ok" {
		t.Fatalf("oversized snapshot read: %+v", snap)
	}
}
