package generic

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteLockedAtomicPersistsPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s := &store{
		path:  filepath.Join(dir, stateFileName),
		hosts: map[string]hostState{"host-a": {LastRenewal: "req-1"}},
	}
	if err := s.writeLocked(); err != nil {
		t.Fatal(err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

	info, err := os.Stat(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	back := openStore(dir)
	if _, ok := back.hosts["host-a"]; !ok {
		t.Fatalf("persisted hosts missing: %+v", back.hosts)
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

func TestWriteLockedFailureKeepsPreviousFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	s := &store{
		path:  filepath.Join(dir, stateFileName),
		hosts: map[string]hostState{"host-a": {LastRenewal: "req-1"}},
	}
	if err := s.writeLocked(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	s.hosts["host-b"] = hostState{LastRenewal: "req-2"}
	if err := s.writeLocked(); err == nil {
		t.Fatal("expected writeLocked to fail in a read-only directory")
	}

	got, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatal("previous state file was modified after a failed write")
	}
	if info, err := os.Stat(s.path); err != nil || info.Mode().Perm() != 0o600 {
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
