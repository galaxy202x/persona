package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultRestoreLockDirIsPrivate(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)
	t.Setenv("HOME", cacheRoot)
	t.Setenv("LocalAppData", cacheRoot)

	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatalf("UserCacheDir: %v", err)
	}
	got, err := defaultRestoreLockDir()
	if err != nil {
		t.Fatalf("defaultRestoreLockDir: %v", err)
	}
	want := filepath.Join(cacheDir, "persona-search-as-code", "restore-locks")
	if got != want {
		t.Fatalf("lock dir = %q, want %q", got, want)
	}
	// Legacy fallback placed restore-*.lock directly in the shared temp root.
	if filepath.Dir(got) == os.TempDir() || strings.HasPrefix(got, os.TempDir()+string(filepath.Separator)+"restore-") {
		t.Fatalf("lock dir %q still uses the shared temp root", got)
	}
}

func TestLockRestoreEmptyDirUsesPrivateCacheAndSerializes(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)
	t.Setenv("HOME", cacheRoot)
	t.Setenv("LocalAppData", cacheRoot)

	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatalf("UserCacheDir: %v", err)
	}
	wantDir := filepath.Join(cacheDir, "persona-search-as-code", "restore-locks")

	const entryID = "entry-temp-guard-01"
	unlock, err := lockRestore("", entryID)
	if err != nil {
		t.Fatalf("first lockRestore: %v", err)
	}

	lockFile := filepath.Join(wantDir, "restore-"+entryID+".lock")
	if fi, err := os.Stat(lockFile); err != nil {
		t.Fatalf("lock file %s missing: %v", lockFile, err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Fatalf("lock file mode = %o, want 0600", fi.Mode().Perm())
	}
	if fi, err := os.Stat(wantDir); err != nil {
		t.Fatalf("lock dir missing: %v", err)
	} else if fi.Mode().Perm() != 0o700 {
		t.Fatalf("lock dir mode = %o, want 0700", fi.Mode().Perm())
	}

	if _, err := lockRestore("", entryID); err != errRestoreBusy {
		t.Fatalf("second lock while held: got %v, want %v", err, errRestoreBusy)
	}

	unlock()
	unlock2, err := lockRestore("", entryID)
	if err != nil {
		t.Fatalf("lock after unlock: %v", err)
	}
	unlock2()
}

func TestLockRestoreExplicitDirUnchanged(t *testing.T) {
	dir := t.TempDir()
	unlock, err := lockRestore(dir, "entry-explicit-01")
	if err != nil {
		t.Fatalf("lockRestore: %v", err)
	}
	defer unlock()
	if _, err := os.Stat(filepath.Join(dir, "restore-entry-explicit-01.lock")); err != nil {
		t.Fatalf("lock file not created in explicit dir: %v", err)
	}
}
