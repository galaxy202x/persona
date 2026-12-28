package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func createTestSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symbolic links need privilege on Windows: %v", err)
		}
		t.Fatal(err)
	}
}

func TestReadFileBoundedRejectsSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	const original = `{"format":2,"days":[]}`
	if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "usage.json")
	createTestSymlink(t, target, link)

	if raw, err := ReadFileBounded(link, 1024); err == nil {
		t.Fatalf("ReadFileBounded followed symlink and read %q", raw)
	} else if !errors.Is(err, ErrNotRegularFile) {
		t.Fatalf("symlink read error = %v, want ErrNotRegularFile", err)
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("symlink read error leaked host path: %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != original {
		t.Fatalf("symlink target changed: %q, %v", got, err)
	}
}

func TestStoreRefusesSymlinkedUsageFileAndPreservesTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	const original = `{"format":2,"days":[]}`
	if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, fileName)
	createTestSymlink(t, target, link)

	s := Open(dir)
	if err := s.View(func(*State) error { return nil }); err == nil {
		t.Fatal("View followed symlinked usage file")
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("View error leaked host path: %v", err)
	}
	if _, err := s.Merge("m1", []Bucket{bkt(day("2026-11-13", 9, 0), "alpha", "cli", 1, 1)}, loc); err == nil {
		t.Fatal("Merge accepted symlinked usage file")
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("Merge error leaked host path: %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != original {
		t.Fatalf("symlink target changed: %q, %v", got, err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink entry was replaced: %v %v", info, err)
	}
}

func TestReadFileBoundedRejectsDirectoryAndHidesHostPath(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadFileBounded(dir, 1024); err == nil {
		t.Fatal("ReadFileBounded accepted a directory")
	} else if !errors.Is(err, ErrNotRegularFile) {
		t.Fatalf("directory read error = %v, want ErrNotRegularFile", err)
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("directory read error leaked host path: %v", err)
	}
	missing := filepath.Join(dir, "missing.json")
	if _, err := ReadFileBounded(missing, 1024); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing read error = %v, want fs.ErrNotExist", err)
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("missing read error leaked host path: %v", err)
	}
}

func TestLockDirRejectsSymlinkedLockFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.lock")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, lockName)
	createTestSymlink(t, target, lockPath)

	if unlock, err := LockDir(dir); err == nil {
		unlock()
		t.Fatal("LockDir accepted a symlinked lock file")
	} else if !errors.Is(err, ErrNotRegularFile) {
		t.Fatalf("LockDir error = %v, want ErrNotRegularFile", err)
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("LockDir error leaked host path: %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "keep" {
		t.Fatalf("lock target changed: %q, %v", got, err)
	}
}

func TestResolveRejectsSymlinkedLocator(t *testing.T) {
	base := t.TempDir()
	recorded := filepath.Join(base, "recorded")
	if err := os.MkdirAll(recorded, 0o700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(base, "record")
	if err := os.WriteFile(record, []byte(recorded+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loc := filepath.Join(base, "config", locName)
	if err := os.MkdirAll(filepath.Dir(loc), 0o700); err != nil {
		t.Fatal(err)
	}
	createTestSymlink(t, record, loc)
	old := Locator
	Locator = func() string { return loc }
	t.Cleanup(func() { Locator = old })
	t.Setenv(envData, "")

	if got, err := Resolve(""); err == nil {
		t.Fatalf("Resolve followed symlinked locator and returned %q", got)
	} else if !strings.Contains(err.Error(), "不是普通文件") || strings.Contains(err.Error(), base) {
		t.Fatalf("Resolve symlink error = %v", err)
	}
}

func TestZoneCheckedRefusesSymlinkedRecord(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target-zone")
	if err := os.WriteFile(target, []byte("Asia/Shanghai\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	createTestSymlink(t, target, filepath.Join(dir, zoneFile))

	if _, err := ZoneChecked(dir); err == nil {
		t.Fatal("ZoneChecked accepted a symlinked zone record")
	} else if !strings.Contains(err.Error(), "不是普通文件") || strings.Contains(err.Error(), dir) {
		t.Fatalf("ZoneChecked error = %v", err)
	}
	if got := Zone(dir); got != time.Local {
		t.Fatalf("Zone(symlink) = %v, want local fallback %v", got, time.Local)
	}
}
