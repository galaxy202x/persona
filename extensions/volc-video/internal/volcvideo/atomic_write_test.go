package volcvideo

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/ark"
)

func TestHistorySaveAtomicPersistsPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h := &history{
		path:    filepath.Join(dir, historyFile),
		records: []Record{record("a", ark.StateQueued)},
	}
	h.save()

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

	info, err := os.Stat(h.path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	var reloaded history
	reloaded.load(dir)
	if got := reloaded.list(); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("persisted history mismatch: %+v", got)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestHistorySaveFailureKeepsPreviousFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h := &history{
		path:    filepath.Join(dir, historyFile),
		records: []Record{record("a", ark.StateQueued)},
	}
	h.save()
	original, err := os.ReadFile(h.path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	h.records = append(h.records, record("b", ark.StateRunning))
	h.save() // failures are intentionally swallowed so the page keeps history in memory

	got, err := os.ReadFile(h.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatal("previous history was modified after a failed save")
	}
	if info, err := os.Stat(h.path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode changed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}
