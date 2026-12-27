package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestImportConfinesDestination verifies every uploaded name lands inside the
// books folder after directory components are stripped, and that a symlink in
// the folder cannot redirect the import outside it.
func TestImportConfinesDestination(t *testing.T) {
	books := t.TempDir()
	up := t.TempDir()
	lib := &Library{Dir: books}
	src := writeFile(t, up, "upload.txt", []byte("body"))

	// A normal file stays in the books folder.
	got, err := lib.Import("ordinary.txt", src)
	if err != nil {
		t.Fatalf("ordinary import: %v", err)
	}
	if got != "ordinary.txt" {
		t.Fatalf("name = %q, want ordinary.txt", got)
	}
	if _, err := os.Stat(filepath.Join(books, "ordinary.txt")); err != nil {
		t.Fatalf("book not inside books folder: %v", err)
	}

	// ".." and directory prefixes are stripped to the base name; nothing is
	// written next to (or above) the books folder.
	for i, name := range []string{
		`../../etc/evil.txt`,
		`..\..\evil-win.txt`,
		`subdir/../evil-sub.txt`,
		`C:\down\evil-drive.txt`,
	} {
		got, err := lib.Import(name, writeFile(t, up, "src-"+string(rune('a'+i)), []byte("x")))
		if err != nil {
			t.Fatalf("%q import: %v", name, err)
		}
		base := filepath.Base(strings.ReplaceAll(name, `\`, "/"))
		if got != base {
			t.Fatalf("%q returned %q, want base %q", name, got, base)
		}
		if _, err := os.Stat(filepath.Join(books, base)); err != nil {
			t.Fatalf("%q did not land inside books: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(books, "..", base)); err == nil {
			t.Fatalf("%q escaped above the books folder", name)
		}
	}

	// A sibling directory sharing a string prefix is never written through.
	base := t.TempDir()
	inside := filepath.Join(base, "books")
	sibling := filepath.Join(base, "books-evil")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	lib2 := &Library{Dir: inside}
	if _, err := lib2.Import(`../books-evil/pwned.txt`, writeFile(t, up, "s", []byte("x"))); err != nil {
		t.Fatalf("base-name strip should still import: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sibling, "pwned.txt")); err == nil {
		t.Fatal("file escaped into the same-prefix sibling directory")
	}
	if _, err := os.Stat(filepath.Join(inside, "pwned.txt")); err != nil {
		t.Fatalf("book should be written inside books: %v", err)
	}

	// An existing symlink at the destination pointing outside is refused.
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "target.txt")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(books, "link.txt")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if _, err := lib.Import("link.txt", writeFile(t, up, "link-src", []byte("new"))); err == nil {
		t.Fatal("import onto an external symlink should be refused")
	}
}
