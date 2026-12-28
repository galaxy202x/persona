package main

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"
)

func TestLockConfigDirDoesNotFollowSymlinks(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	root := t.TempDir()

	outsideFile := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outsideFile, 0o644); err != nil {
		t.Fatal(err)
	}
	outsideDir := filepath.Join(root, "outside-dir")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := filepath.Join(root, "cfg")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(cfg, "inside.json")
	if err := os.WriteFile(inside, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(inside, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(cfg, "link.txt")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(cfg, "linkdir")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := lockConfigDir(cfg); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(outsideFile); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o644 {
		t.Fatalf("symlink target file perm=%v want 0644", fi.Mode().Perm())
	}
	if fi, err := os.Stat(outsideDir); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o755 {
		t.Fatalf("symlink target dir perm=%v want 0755", fi.Mode().Perm())
	}
	if fi, err := os.Stat(inside); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Fatalf("regular config file perm=%v want 0600", fi.Mode().Perm())
	}

	linkCfg := filepath.Join(root, "linkcfg")
	if err := os.Symlink(outsideDir, linkCfg); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := lockConfigDir(linkCfg); err == nil {
		t.Fatal("lockConfigDir accepted a symlinked directory")
	}
	if err := lockConfigDir(linkCfg + string(filepath.Separator)); err == nil {
		t.Fatal("lockConfigDir accepted a symlinked directory with trailing separator")
	}
	if fi, err := os.Stat(outsideDir); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o755 {
		t.Fatalf("target dir perm=%v changed via symlinked config dir", fi.Mode().Perm())
	}
}
