package budget

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestSaveLockedAtomicPersistsPrivateJSON pins the shared atomic persistence
// contract for budgets.json: the data directory is 0700, the file is 0600, the
// budget state JSON round-trips, and no temporary file remains.
func TestSaveLockedAtomicPersistsPrivateJSON(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private", "data")
	f := Open(dir)
	st := &State{Budgets: []Budget{{Model: "", Span: Daily, Limit: 100}}}

	if err := f.saveLocked(st); err != nil {
		t.Fatal(err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

	info, err := os.Stat(f.path())
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	data, err := os.ReadFile(f.path())
	if err != nil {
		t.Fatal(err)
	}
	var got State
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("state file is not valid JSON: %v: %s", err, data)
	}
	if len(got.Budgets) != 1 || got.Budgets[0].Limit != 100 {
		t.Fatalf("budget did not round-trip: %+v", got.Budgets)
	}

	assertNoAtomicTempFiles(t, dir)
}

// TestSaveLockedReadOnlyDirPreservesFile pins the failure path: a read-only
// directory returns an error, keeps the previous budgets.json byte-for-byte,
// and leaves no temporary file behind.
func TestSaveLockedReadOnlyDirPreservesFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permission bits are not enforced on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}

	dir := filepath.Join(t.TempDir(), "private", "data")
	f := Open(dir)
	original := &State{Budgets: []Budget{{Model: "", Span: Daily, Limit: 100}}}
	if err := f.saveLocked(original); err != nil {
		t.Fatal(err)
	}
	originalBytes, err := os.ReadFile(f.path())
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if err := f.saveLocked(&State{Budgets: []Budget{{Span: Weekly, Limit: 5}}}); err == nil {
		t.Fatal("expected the write to fail in a read-only directory")
	} else if strings.Contains(err.Error(), dir) {
		t.Fatalf("budget write failure leaked host path: %v", err)
	}

	after, err := os.ReadFile(f.path())
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(originalBytes) {
		t.Fatalf("existing budget file changed after a failed write")
	}
	assertNoAtomicTempFiles(t, dir)
}

// assertNoAtomicTempFiles fails when the directory holds a leftover temporary
// file from the shared writer or the legacy budgets.json.*.tmp pattern.
func assertNoAtomicTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.Contains(name, ".tmp") {
			t.Fatalf("temporary file left behind in %s: %s", dir, name)
		}
	}
}
