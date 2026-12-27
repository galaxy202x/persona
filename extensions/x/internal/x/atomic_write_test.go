package x

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestStoreWriteAtomicPrivateFile pins the atomic per-name persistence used by
// the X connector: a nested 0700 data directory, a 0600 file, JSON round-trip,
// and no temporary file left behind. An empty directory keeps memory-only
// semantics and writes nothing.
func TestStoreWriteAtomicPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s := store{dir: dir}
	if err := s.write("posts.json", map[string]any{"id": "p1"}); err != nil {
		t.Fatal(err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

	path := filepath.Join(dir, "posts.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("persisted file is not valid JSON: %v: %s", err, data)
	}
	if got["id"] != "p1" {
		t.Fatalf("payload did not round-trip: %s", data)
	}

	leftovers, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}

	if err := (store{}).write("posts.json", nil); err != nil {
		t.Fatalf("empty directory should be a no-op, got %v", err)
	}
}
