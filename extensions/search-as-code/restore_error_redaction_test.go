package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRestoreErrorsRedactHostPaths(t *testing.T) {
	st, _, _ := seedColdFixtures(t)
	missing := filepath.Join(t.TempDir(), "no-such-disklessly")
	t.Setenv("DISKLESSLY_BIN", missing)
	_, err := restoreArchived(context.Background(), st, "entry-cold-01", t.TempDir())
	if err == nil {
		t.Fatal("missing DISKLESSLY_BIN must fail")
	}
	if strings.Contains(err.Error(), missing) || strings.Contains(err.Error(), filepath.Dir(missing)) {
		t.Fatalf("restore error leaked the binary path: %v", err)
	}
	if !strings.Contains(err.Error(), "DISKLESSLY_BIN") {
		t.Fatalf("restore error lost the setting name: %v", err)
	}

	if runtime.GOOS == "windows" {
		return
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	script := filepath.Join(t.TempDir(), "disklessly")
	body := "#!/bin/sh\nprintf 'failed at %s/secret/file\\n' \"$HOME\" >&2\nexit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISKLESSLY_BIN", script)
	_, err = restoreArchived(context.Background(), st, "entry-cold-01", t.TempDir())
	if err == nil {
		t.Fatal("failing restore script must fail")
	}
	if strings.Contains(err.Error(), home) {
		t.Fatalf("restore error leaked the home directory: %v", err)
	}
	if !strings.Contains(err.Error(), "~") {
		t.Fatalf("restore error did not keep a redacted detail: %v", err)
	}
}
