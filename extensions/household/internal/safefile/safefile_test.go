package safefile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadFileChecksTypeAndSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadFile(path, 16); err != nil || string(data) != "0123456789abcdef" {
		t.Fatalf("ReadFile at limit = %q, %v", data, err)
	}
	if _, err := ReadFile(path, 15); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("ReadFile over limit = %v, want ErrTooLarge", err)
	}
	if _, err := ReadFile(filepath.Join(dir, "missing"), 16); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadFile missing = %v, want ErrNotExist", err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(sub, 16); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("ReadFile directory = %v, want ErrNotRegular", err)
	}
	real := filepath.Join(dir, "real")
	if err := os.WriteFile(real, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err == nil {
		if _, err := ReadFile(link, 16); !errors.Is(err, ErrNotRegular) {
			t.Fatalf("ReadFile symlink = %v, want ErrNotRegular", err)
		}
	}
	linkedDir := filepath.Join(dir, "linked-dir")
	if err := os.Symlink(dir, linkedDir); err == nil {
		if _, err := ReadFile(filepath.Join(linkedDir, "state.json"), 16); !errors.Is(err, ErrNotDir) {
			t.Fatalf("ReadFile through symlinked dir = %v, want ErrNotDir", err)
		}
		if err := WriteAtomic(filepath.Join(linkedDir, "new.json"), []byte("x")); !errors.Is(err, ErrNotDir) {
			t.Fatalf("WriteAtomic through symlinked dir = %v, want ErrNotDir", err)
		}
	}
}

func TestWriteAtomicRefusesSymlinkTargetAndReplacesRegularFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := WriteAtomic(path, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomic(path, []byte("second")); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "second" {
		t.Fatalf("after replace = %q, %v", data, err)
	}
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(victim, link); err == nil {
		if err := WriteAtomic(link, []byte("changed")); !errors.Is(err, ErrNotRegular) {
			t.Fatalf("WriteAtomic symlink = %v, want ErrNotRegular", err)
		}
		if data, err := os.ReadFile(victim); err != nil || string(data) != "keep" {
			t.Fatalf("victim changed through symlink: %q, %v", data, err)
		}
	}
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

func TestSanitizeRemovesHostPaths(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	err := &fs.PathError{Op: "open", Path: filepath.Join(dir, "imports.json"), Err: fs.ErrPermission}
	got := Sanitize(err, dir).Error()
	if strings.Contains(got, dir) || strings.Contains(got, "data") {
		t.Fatalf("sanitized error still exposes the directory: %q", got)
	}
	if !errors.Is(Sanitize(err, dir), fs.ErrPermission) {
		t.Fatal("Sanitize lost the underlying error")
	}
	msg := `结构文件 ` + filepath.Join(dir, "spaces.json") + ` 不是合法的 JSON，已拒绝读取`
	if scrubbed := Scrub(msg); strings.Contains(scrubbed, dir) {
		t.Fatalf("Scrub kept the host path: %q", scrubbed)
	}
	if scrubbed := Scrub(`无法读取结构文件 /tmp/a b/spaces.json：open /tmp/a b/spaces.json: permission denied`); strings.Contains(scrubbed, "/tmp/a b") {
		t.Fatalf("Scrub kept a path with spaces: %q", scrubbed)
	}
	if scrubbed := Scrub(`无法读取结构文件 C:\Users\A B\mcp_receipts.json：denied`); strings.Contains(scrubbed, `C:\Users`) {
		t.Fatalf("Scrub kept a Windows path: %q", scrubbed)
	}
	if got := RedactDir("读不了 "+filepath.Join(dir, "imports.json"), dir); strings.Contains(got, dir) {
		t.Fatalf("RedactDir kept the host path: %q", got)
	}
}
