package assistant

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCategoriesFileHoldsKnownCategoriesAndNoFileForUnknown(t *testing.T) {
	dir := t.TempDir()
	path := NewCategoriesFile(dir, "", true)
	read := func(want string) {
		t.Helper()
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("file = %q, %v, want %q", got, err, want)
		}
	}
	read("\n")
	if err := WriteCategoriesFile(path, "emotion,finance", true); err != nil {
		t.Fatal(err)
	}
	read("emotion,finance\n")
	for range 2 { // the second finds nothing to remove
		if err := WriteCategoriesFile(path, "", false); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("unknown categories left a file: %v", err)
		}
	}
	RemoveCategoriesFile("")
}

func TestNewCategoriesFileSweepsOnlyAbandonedFiles(t *testing.T) {
	dir := t.TempDir()
	old := NewCategoriesFile(dir, "health", true)
	long := time.Now().Add(-2 * categoriesFileMaxAge)
	if err := os.Chtimes(old, long, long); err != nil {
		t.Fatal(err)
	}
	kept := NewCategoriesFile(dir, "health", true)
	last := NewCategoriesFile(dir, "", false)
	if filepath.Dir(last) != filepath.Dir(kept) || last == kept {
		t.Fatalf("path %q", last)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("abandoned file kept: %v", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatal(err)
	}
}
