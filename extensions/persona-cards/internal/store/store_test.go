package store

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSaveAndLoad(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	var missing struct{ A int }
	missing.A = 7
	if err := s.Load(Card("to_owner"), &missing); err != nil || missing.A != 7 {
		t.Fatalf("a missing file is no error and leaves v: %v %+v", err, missing)
	}
	if err := s.Save(Card("to_owner"), map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	var got map[string]int
	if err := s.Load(Card("to_owner"), &got); err != nil || got["a"] != 1 {
		t.Fatalf("got %v %v", got, err)
	}
	info, err := os.Stat(filepath.Join(s.Dir(), "cards", "to_owner.json"))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("file mode: %v %v", info, err)
	}
	entries, _ := os.ReadDir(filepath.Join(s.Dir(), "cards"))
	if len(entries) != 1 {
		t.Fatalf("no temporary file left behind: %v", entries)
	}
	if err := s.Remove(Card("to_owner")); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(Card("to_owner")); err != nil {
		t.Fatal("removing twice is no error")
	}
}

func TestRefusesPathsOutside(t *testing.T) {
	s, _ := Open(t.TempDir())
	for _, bad := range []string{"../x.json", "/etc/passwd", "a/../../b"} {
		if err := s.Save(bad, 1); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if _, err := Open(" "); err == nil {
		t.Error("no data directory")
	}
}

func TestPathConfinesNamesUnderDataDir(t *testing.T) {
	root := filepath.Join(t.TempDir(), "data")
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}

	// A normal nested subpath is returned inside the data directory.
	got, err := s.path("cards/to_owner.json")
	if err != nil {
		t.Fatalf("normal subpath rejected: %v", err)
	}
	if want := filepath.Join(root, "cards", "to_owner.json"); got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}

	// The root itself is not a file name.
	for _, bad := range []string{".", "cards/..", "./.."} {
		if _, err := s.path(bad); err == nil {
			t.Errorf("%q should be refused (root equality)", bad)
		} else if want := `bad file name "` + bad + `"`; err.Error() != want {
			t.Errorf("%q error = %q, want %q", bad, err.Error(), want)
		}
	}

	// Lexical traversal, absolute paths and Windows drive references.
	for _, bad := range []string{
		"../x.json",
		"a/../../outside.json",
		"/etc/passwd",
		`C:\Windows\system32\passwd`,
		`..\x.json`,
		`a\..\..\outside.json`,
	} {
		if _, err := s.path(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}

	// A sibling directory sharing a string prefix must not bypass the check.
	base := t.TempDir()
	inside := filepath.Join(base, "app")
	sibling := filepath.Join(base, "app-evil")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sibling, 0o700); err != nil {
		t.Fatal(err)
	}
	sib, err := Open(inside)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sib.path("../app-evil/secret.json"); err == nil {
		t.Error("same-prefix sibling directory should be refused")
	}

	// Backslashes are separators: a mixed path that stays inside is accepted and
	// lands in the same directory the separator spelling describes.
	got, err = s.path(`cards\mixed.json`)
	if err != nil {
		t.Fatalf("mixed separator subpath rejected: %v", err)
	}
	if want := filepath.Join(root, "cards", "mixed.json"); got != want {
		t.Fatalf("mixed path = %q, want %q", got, want)
	}

	// A symlinked directory pointing outside the root is rejected even though
	// the lexical path stays inside.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := s.path("escape/passwd"); err == nil {
		t.Error("external symlink escape should be refused")
	}
}

func TestSaveCleansTempFileWhenRenameFails(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Create a non-empty directory at the target file path so os.Rename fails deterministically.
	targetDir := filepath.Join(dir, "cards", "blocked.json")
	if err := os.MkdirAll(filepath.Join(targetDir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Save("cards/blocked.json", struct{ A int }{A: 1}); err == nil {
		t.Fatal("expected Save to fail when target is a non-empty directory")
	}
	entries, err := os.ReadDir(filepath.Join(dir, "cards"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "blocked.json" {
			t.Fatalf("stray temp file left behind after failed rename: %s", e.Name())
		}
	}
}

func TestErrorsDoNotLeakDataDirectoryPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private-data-dir")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(dir, "cards", "blocked.json")
	if err := os.MkdirAll(filepath.Join(blocked, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Save("cards/blocked.json", struct{ A int }{A: 1}); err == nil {
		t.Fatal("expected Save to fail on a non-empty directory target")
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("Save error leaked the data directory path: %v", err)
	}
	var v struct{}
	if err := s.Load("cards/blocked.json", &v); err == nil {
		t.Fatal("expected Load to fail on a directory target")
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("Load error leaked the data directory path: %v", err)
	}
	if err := s.Remove("cards/blocked.json"); err == nil {
		t.Fatal("expected Remove to fail on a non-empty directory target")
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("Remove error leaked the data directory path: %v", err)
	}
}

func TestLoadRefusesOversizedFile(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "cards", "huge.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p, maxFileBytes+1); err != nil {
		t.Skipf("sparse truncate unsupported: %v", err)
	}
	var v struct{}
	err = s.Load("cards/huge.json", &v)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("Load of oversized file = %v, want a too-large error", err)
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("oversized file error leaked the data directory: %v", err)
	}
}

func TestOpenErrorDoesNotLeakPath(t *testing.T) {
	base := t.TempDir()
	blocker := filepath.Join(base, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(blocker, "data")); err == nil {
		t.Fatal("expected Open to fail when the parent is a file")
	} else if strings.Contains(err.Error(), base) {
		t.Fatalf("Open error leaked the path: %v", err)
	}
}
