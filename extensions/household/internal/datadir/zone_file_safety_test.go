package datadir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestZoneRefusesSymlinkAndOversizedZoneFile(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		real := filepath.Join(dir, "real-zone")
		if err := os.WriteFile(real, []byte("Asia/Shanghai\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, filepath.Join(dir, zoneFile)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if got := Zone(dir); got != time.Local {
			t.Fatalf("Zone = %q, want this machine's zone", got)
		}
	})
	t.Run("oversized", func(t *testing.T) {
		dir := t.TempDir()
		body := "Asia/Shanghai" + strings.Repeat(" ", 64<<10)
		if err := os.WriteFile(filepath.Join(dir, zoneFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := Zone(dir); got != time.Local {
			t.Fatalf("Zone = %q, want this machine's zone", got)
		}
	})
}

func TestRememberRefusesSymlinkedLocatorWithoutTouchingTarget(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loc := filepath.Join(dir, "persona-household", "data-dir")
	if err := os.MkdirAll(filepath.Dir(loc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, loc); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	withLocator(t, func() string { return loc })
	Remember(t.TempDir())
	raw, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "keep me\n" {
		t.Fatalf("victim changed through symlink: %q", raw)
	}
	fi, err := os.Lstat(loc)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("locator mode = %v, want the symlink left in place", fi.Mode())
	}
}
