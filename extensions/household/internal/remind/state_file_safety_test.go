package remind

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReminderStateFileRejectsSymlinkAndOversizedContent(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		real := filepath.Join(dir, "real.json")
		if err := os.WriteFile(real, []byte(`{"notified":"2026-11-10"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "remind.json")
		if err := os.Symlink(real, path); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		api := newFake(ScopeNotify)
		r := &Reminder{Hub: api, Path: path, Config: Config{Mode: "notify"}}
		if err := r.Run(context.Background(), busyHome(), at(9, 0), cst); err == nil {
			t.Fatal("a symlinked state file was overwritten")
		} else if strings.Contains(err.Error(), dir) {
			t.Fatalf("state error exposed a host path: %v", err)
		}
		raw, err := os.ReadFile(real)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != `{"notified":"2026-11-10"}` {
			t.Fatalf("symlink target changed: %q", raw)
		}
	})
	t.Run("oversized", func(t *testing.T) {
		dir := t.TempDir()
		body := `{"notified":"2026-11-10","pad":"` + strings.Repeat("a", 4<<20) + `"}`
		path := filepath.Join(dir, "remind.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		api := newFake(ScopeNotify)
		r := &Reminder{Hub: api, Path: path, Config: Config{Mode: "notify"}}
		if err := r.Run(context.Background(), busyHome(), at(9, 0), cst); err != nil {
			t.Fatal(err)
		}
		if len(api.notices) != 1 {
			t.Fatalf("notices = %d, want 1 from an oversized state file", len(api.notices))
		}
	})
}

func TestReminderStateErrorsDoNotExposeHostPaths(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blocker, "remind.json")
	api := newFake(ScopeNotify)
	r := &Reminder{Hub: api, Path: path, Config: Config{Mode: "notify"}}
	err := r.Run(context.Background(), busyHome(), at(9, 0), cst)
	if err == nil {
		t.Fatal("writing a state file under a regular file succeeded")
	}
	if strings.Contains(err.Error(), blocker) || strings.Contains(err.Error(), dir) {
		t.Fatalf("state error exposed a host path: %v", err)
	}
}
