package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// A place in a packed script is found in the sources here, and in those of an earlier commit when the package is older.
func TestFind(t *testing.T) {
	src := filepath.Join(t.TempDir(), "integrations")
	write := func(script string) (hash string) {
		t.Helper()
		for _, patterns := range runtimepkg.Packages {
			for _, pattern := range patterns {
				put(t, filepath.Join(src, filepath.FromSlash(strings.ReplaceAll(pattern, "*", "a"))), script)
			}
		}
		put(t, filepath.Join(src, "claude-code-plugin", "a.txt"), "a")
		pkgs, err := runtimepkg.PackedFiles(src)
		if err != nil {
			t.Fatal(err)
		}
		return runtimepkg.Hash(pkgs["persona-dsh-runtime"])
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", src, "-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	older := write("// a script\nconst a = {\n  b: '\u4e00\U0001F600',\n  c() {\n    throw new Error('older')\n  },\n}\n")
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "a")
	newer := write("const a = {\n  c() { throw new Error('newer') },\n}\n")

	packed := "const a={b:'\u4e00\U0001F600',c(){"
	column := len([]rune(packed)) + 2 // the emoji is two units, and columns count from 1
	for _, tc := range []struct{ hash, place, want string }{
		{newer, "dsh/lib/a.js:1:14", "integrations/dsh/lib/a.js:2:9\tc() { throw new Error('newer') },\n"},
		{older[:8], "    at c (file:///home/me/.persona/runtime-packages/persona-dsh-runtime/" + older + "/dsh/lib/a.js:1:" + strconv.Itoa(column) + ")", "integrations/dsh/lib/a.js:5:5\tthrow new Error('older')\n"},
	} {
		var out strings.Builder
		if err := find(&out, src, tc.hash, []string{tc.place}); err != nil || !strings.HasSuffix(out.String(), tc.want) {
			t.Errorf("%s: %q, %v; want %q", tc.place, out.String(), err, tc.want)
		}
		if strings.Contains(out.String(), "at commit") != (tc.hash != newer) {
			t.Errorf("%s: %q", tc.place, out.String())
		}
	}
	for _, tc := range []struct{ hash, place string }{{strings.Repeat("0", 64), "dsh/lib/a.js:1:1"}, {"abc", "dsh/lib/a.js:1:1"}, {newer, "dsh/lib/a.js"}, {newer, "dsh/lib/b.js:1:1"}, {newer, "dsh/lib/a.js:9:1"}, {newer, "dsh/lib/a.js:1:999"}} {
		if err := find(new(strings.Builder), src, tc.hash, []string{tc.place}); err == nil {
			t.Errorf("%v was found", tc)
		}
	}
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
