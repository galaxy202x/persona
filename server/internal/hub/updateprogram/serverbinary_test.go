package updateprogram

import (
	"os"
	"path/filepath"
	"testing"
)

// The server's binary is the one running, unless that is persona-hub (the hub alone): then the personad beside it,
// resolved through symlinks, and an error when there is none (never persona-hub itself, which runs no built-in
// manager and is no update target).
func TestServerBinary(t *testing.T) {
	dir := realDir(t)
	touch := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	personad, hub := touch("personad"), touch("persona-hub")
	for _, c := range []struct{ running, want string }{
		{personad, personad},
		{hub, personad},
		{touch("personad-linux-amd64"), filepath.Join(dir, "personad-linux-amd64")}, // the Docker image's
		{touch("hub.test"), filepath.Join(dir, "hub.test")},
	} {
		if got, err := ServerBinaryOf(c.running); err != nil || got != c.want {
			t.Errorf("%s: %q %v, want %q", filepath.Base(c.running), got, err, c.want)
		}
	}
	if got, err := ServerBinaryOf(touch("persona-hub.exe")); err == nil {
		t.Errorf("persona-hub.exe without personad.exe beside it: %q", got)
	}
	touch("personad.exe")
	if got, err := ServerBinaryOf(filepath.Join(dir, "persona-hub.exe")); err != nil || got != filepath.Join(dir, "personad.exe") {
		t.Errorf("persona-hub.exe: %q %v", got, err)
	}
	alone := filepath.Join(t.TempDir(), "persona-hub")
	if err := os.WriteFile(alone, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := ServerBinaryOf(alone); err == nil {
		t.Errorf("persona-hub without personad beside it: %q", got)
	}
	// An install under the former name: personad is a link to the real file, which the update replaces.
	legacy := realDir(t)
	real := filepath.Join(legacy, "legacyd")
	if err := os.WriteFile(real, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("legacyd", filepath.Join(legacy, "personad")); err != nil {
		t.Fatal(err)
	}
	if got, err := ServerBinaryOf(filepath.Join(legacy, "persona-hub")); err != nil || got != real {
		t.Errorf("personad as a link: %q %v, want %q", got, err, real)
	}
}

// realDir is a temporary directory by its path with symlinks resolved (macOS's /var is one), as the running binary's.
func realDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
