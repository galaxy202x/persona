package x

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit"
)

// TestStoreNameConfined pins that store filenames stay directly inside the
// data directory: a normal name round-trips through read/write/remove, while
// traversal, absolute paths, separator/empty-segment injection and escaping
// symlinks are rejected by the shared path primitive.
func TestStoreNameConfined(t *testing.T) {
	dir := t.TempDir()
	s := store{dir: dir}

	if err := s.write("posts.json", map[string]any{"id": "p1"}); err != nil {
		t.Fatalf("valid write rejected: %v", err)
	}
	if p, err := s.path("posts.json"); err != nil || p != filepath.Join(dir, "posts.json") {
		t.Fatalf("path(posts.json) = %q, %v", p, err)
	}
	var got map[string]any
	if err := s.read("posts.json", &got); err != nil {
		t.Fatalf("valid read rejected: %v", err)
	}
	if got["id"] != "p1" {
		t.Fatalf("read payload = %#v", got)
	}
	if err := s.remove("posts.json"); err != nil {
		t.Fatalf("valid remove rejected: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "posts.json")); !os.IsNotExist(err) {
		t.Fatalf("file still present after remove: %v", err)
	}

	for _, bad := range []string{
		"",
		"../evil.json",
		`..\evil.json`,
		"/etc/passwd",
		"sub/dir.json",
		`sub\dir.json`,
		"a//b.json",
	} {
		if _, err := s.path(bad); !errors.Is(err, pluginkit.ErrPathEscape) {
			t.Fatalf("path(%q) error = %v, want ErrPathEscape", bad, err)
		}
		if err := s.write(bad, map[string]any{}); !errors.Is(err, pluginkit.ErrPathEscape) {
			t.Fatalf("write(%q) error = %v, want ErrPathEscape", bad, err)
		}
		if err := s.remove(bad); !errors.Is(err, pluginkit.ErrPathEscape) {
			t.Fatalf("remove(%q) error = %v, want ErrPathEscape", bad, err)
		}
	}

	// The ".." traversal attempt must not create a file in the parent dir.
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil.json")); !os.IsNotExist(err) {
		t.Fatalf("traversal wrote outside store (err=%v)", err)
	}

	// A symlink inside the store pointing outside must not be followed.
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.json")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "linked.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.path("linked.json"); !errors.Is(err, pluginkit.ErrPathEscape) {
		t.Fatalf("symlink path error = %v, want ErrPathEscape", err)
	}
	if err := s.remove("linked.json"); !errors.Is(err, pluginkit.ErrPathEscape) {
		t.Fatalf("symlink remove error = %v, want ErrPathEscape", err)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatalf("outside target must be untouched: %v", err)
	}
}
