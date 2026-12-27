//go:build unix

package identity

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestHarmonySocketDir(t *testing.T) {
	root, err := os.MkdirTemp("", "sock-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	files := filepath.Join(root, "files")
	if err := os.Mkdir(files, 0700); err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(files, "persona")
	fallback := filepath.Join(root, "persona-"+strconv.Itoa(os.Geteuid()))
	check := func(want string) {
		t.Helper()
		if got := localSocketDir("persona", "unavailable", nil, files, root); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	check(primary)
	check(primary)
	if err := os.Chmod(primary, 0755); err != nil {
		t.Fatal(err)
	}
	check(fallback)
	if err := os.Remove(primary); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, primary); err != nil {
		t.Fatal(err)
	}
	check(fallback)
	if err := os.Chmod(fallback, 0755); err != nil {
		t.Fatal(err)
	}
	check("unavailable")
	t.Setenv("PERSONA_HOME", files)
	if SocketDir(root) != files || DataDir(root) != files {
		t.Fatal("ignored explicit root")
	}
}

func TestHarmonyConfigSocketDirs(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "xdg-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	files := filepath.Join(root, "files")
	if err := os.Mkdir(files, 0700); err != nil {
		t.Fatal(err)
	}
	// A real directory whose pathname exceeds sockaddr_un lets us exercise
	// relocation on Unix even when the test filesystem supports sockets.
	long := filepath.Join(root, strings.Repeat("x", 110))
	defaultDir := func() string { return filepath.Join(long, "default", "herdr") }
	resolve := func(xdg string) string {
		return localSocketDir("herdr", filepath.Join(xdg, "herdr"), defaultDir, files, root)
	}
	for _, name := range []string{"a", "b"} {
		xdg := filepath.Join(root, name)
		if got := resolve(xdg); got != filepath.Join(xdg, "herdr") {
			t.Fatalf("moved usable config: %q", got)
		}
	}
	a, b := filepath.Join(long, "a"), filepath.Join(long, "b")
	check := func(base string) string {
		t.Helper()
		if got := resolve(filepath.Dir(defaultDir())); got != base {
			t.Fatalf("default: %q, want %q", got, base)
		}
		first, second := resolve(a), resolve(b)
		if first == second || filepath.Dir(first) != base || filepath.Dir(second) != base {
			t.Fatalf("profiles: %q and %q under %q", first, second, base)
		}
		alias := filepath.Join(long, "alias")
		if err := os.Symlink(a, alias); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(alias)
		if first != resolve(alias) || first != resolve(a) {
			t.Fatal("unstable profile address")
		}
		return filepath.Base(first)
	}
	primary := filepath.Join(files, "herdr")
	key := check(primary)
	unsafe := filepath.Join(root, "a", "herdr")
	if err := os.Chmod(unsafe, 0777); err != nil {
		t.Fatal(err)
	}
	if got := resolve(filepath.Dir(unsafe)); filepath.Dir(got) != primary {
		t.Fatalf("unsafe socket directory: %q", got)
	}
	if err := os.Chmod(primary, 0755); err != nil {
		t.Fatal(err)
	}
	if check(filepath.Join(root, "herdr-"+strconv.Itoa(os.Geteuid()))) != key {
		t.Fatal("profile changed on temporary storage")
	}
}
