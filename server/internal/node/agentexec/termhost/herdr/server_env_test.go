package herdr

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// The herdr server's login shell starts from the system's directories with the tool directories after them, and
// still nothing of the node's own PATH.
func TestHerdrServerEnvHasToolDirs(t *testing.T) {
	environ := []string{"HOME=/Users/me", "PATH=/Users/me/.persona/bin:/usr/bin"}
	got := ServerEnv(environ, "/bin/zsh", []string{"/opt/tools/bin", "/Users/me/.local/share/mise/shims"})
	if !slices.Contains(got, "PATH=/usr/bin:/bin:/usr/sbin:/sbin:/opt/tools/bin:/Users/me/.local/share/mise/shims") {
		t.Fatalf("env %q", got)
	}
}

func TestHerdrWithDirsAfterDropsEmptyAndDeduplicates(t *testing.T) {
	sep := string(os.PathListSeparator)
	for _, tc := range []struct {
		path string
		dirs []string
		want string
	}{
		{"/usr/bin", []string{""}, "/usr/bin"},
		{sep + "/usr/bin" + sep, []string{"", "/opt/bin/", "/opt/bin"}, "/usr/bin" + sep + "/opt/bin/"},
		{"/opt/bin" + sep + "/usr/bin", []string{"/opt/bin/"}, "/opt/bin" + sep + "/usr/bin"},
		{"." + sep + "/usr/bin", []string{"", "/opt/bin"}, "." + sep + "/usr/bin" + sep + "/opt/bin"},
	} {
		if got := WithDirsAfter(tc.path, tc.dirs); got != tc.want {
			t.Errorf("WithDirsAfter(%q, %q) = %q, want %q", tc.path, tc.dirs, got, tc.want)
		}
	}
}

func TestHerdrWithDirsAfterProperty(t *testing.T) {
	sep := string(os.PathListSeparator)
	rapid.Check(t, func(rt *rapid.T) {
		pool := []string{"", "/usr/bin", "/usr/bin/", "/bin", "/opt/bin", "/opt/bin/", "."}
		pathSegs := rapid.SliceOfN(rapid.SampledFrom(pool), 0, 5).Draw(rt, "pathSegs")
		dirs := rapid.SliceOfN(rapid.SampledFrom(pool), 0, 5).Draw(rt, "dirs")
		rawPath := strings.Join(pathSegs, sep)
		got := WithDirsAfter(rawPath, dirs)
		if got != "" {
			parts := strings.Split(got, sep)
			seen := make(map[string]bool, len(parts))
			for _, p := range parts {
				if p == "" {
					rt.Fatalf("empty PATH segment in WithDirsAfter(%q, %q) = %q", rawPath, dirs, got)
				}
				clean := filepath.Clean(p)
				if seen[clean] {
					rt.Fatalf("duplicate cleaned dir %q in WithDirsAfter(%q, %q) = %q", clean, rawPath, dirs, got)
				}
				seen[clean] = true
			}
		}
	})
}
