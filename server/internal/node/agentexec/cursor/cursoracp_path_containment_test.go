package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func mustCreateSymlink(t testing.TB, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable on windows: %v", err)
		}
		t.Fatalf("os.Symlink(%q, %q): %v", target, link, err)
	}
}

func setupCursorSymlinkFixture(t testing.TB) (realRepo, aliasRepo, nestedAliasRepo, outsideDir string) {
	t.Helper()
	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", base, err)
	}
	realRepo = filepath.Join(realBase, "real", "repo")
	outsideDir = filepath.Join(realBase, "real", "outside")
	outsideDeep := filepath.Join(outsideDir, "deep")
	otherDir := filepath.Join(realBase, "elsewhere")
	for _, d := range []string{filepath.Join(realRepo, "pkg"), outsideDeep, otherDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(realRepo, "pkg", "main.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	aliasRepo = filepath.Join(realBase, "repo-link")
	mustCreateSymlink(t, realRepo, aliasRepo)

	nestedAliasRepo = filepath.Join(otherDir, "nested-repo-link")
	mustCreateSymlink(t, realRepo, nestedAliasRepo)

	mustCreateSymlink(t, filepath.Join(realRepo, "pkg"), filepath.Join(realRepo, "in_link"))
	mustCreateSymlink(t, filepath.Join(realRepo, "future_pkg"), filepath.Join(realRepo, "dangling_in"))
	mustCreateSymlink(t, outsideDir, filepath.Join(realRepo, "escape_dir"))
	mustCreateSymlink(t, outsideDeep, filepath.Join(realRepo, "escape_deep"))
	mustCreateSymlink(t, filepath.Join(outsideDir, "future_dir"), filepath.Join(realRepo, "dangling_escape"))
	mustCreateSymlink(t, filepath.Join("..", "outside"), filepath.Join(realRepo, "rel_escape"))
	mustCreateSymlink(t, "escape_deep"+string(filepath.Separator)+".."+string(filepath.Separator)+"secret.txt", filepath.Join(realRepo, "chain_dotdot_escape"))
	mustCreateSymlink(t, "loop_b", filepath.Join(realRepo, "loop_a"))
	mustCreateSymlink(t, "loop_a", filepath.Join(realRepo, "loop_b"))
	return realRepo, aliasRepo, nestedAliasRepo, outsideDir
}

func TestPathStrictlyWithinDirSymlinksAndNonexistentTargets(t *testing.T) {
	t.Parallel()

	realRepo, aliasRepo, nestedAliasRepo, outsideDir := setupCursorSymlinkFixture(t)

	cases := []struct {
		name   string
		target string
		dir    string
		want   bool
	}{
		{"canonical existing file against symlinked cwd", filepath.Join(realRepo, "pkg", "main.go"), aliasRepo, true},
		{"symlinked existing file against canonical cwd", filepath.Join(aliasRepo, "pkg", "main.go"), realRepo, true},
		{"canonical nonexistent file against symlinked cwd", filepath.Join(realRepo, "pkg", "new.go"), aliasRepo, true},
		{"symlinked nonexistent file against canonical cwd", filepath.Join(aliasRepo, "pkg", "new.go"), realRepo, true},
		{"symlinked cwd equals canonical dir", aliasRepo, realRepo, true},
		{"canonical dir equals symlinked cwd", realRepo, aliasRepo, true},
		{"in-workspace symlink existing file", filepath.Join(realRepo, "in_link", "main.go"), realRepo, true},
		{"in-workspace symlink nonexistent leaf via alias cwd", filepath.Join(realRepo, "in_link", "missing.go"), aliasRepo, true},
		{"dangling symlink pointing inside workspace", filepath.Join(realRepo, "dangling_in", "missing.go"), realRepo, true},
		{"outside existing file rejected", filepath.Join(outsideDir, "secret.txt"), realRepo, false},
		{"escaping symlink existing file rejected", filepath.Join(realRepo, "escape_dir", "secret.txt"), realRepo, false},
		{"escaping symlink nonexistent leaf rejected", filepath.Join(realRepo, "escape_dir", "missing.txt"), realRepo, false},
		{"escaping symlink nonexistent leaf via alias cwd rejected", filepath.Join(aliasRepo, "escape_dir", "missing.txt"), aliasRepo, false},
		{"dangling escaping symlink rejected", filepath.Join(realRepo, "dangling_escape", "sub", "missing.txt"), realRepo, false},
		{"relative escaping symlink via symlinked parent rejected", filepath.Join(nestedAliasRepo, "rel_escape", "missing.txt"), nestedAliasRepo, false},
		{"symlink loop target rejected", filepath.Join(realRepo, "loop_a"), realRepo, false},
		{"nonexistent leaf under symlink loop rejected", filepath.Join(realRepo, "loop_a", "missing.txt"), realRepo, false},
		{"nul byte in target rejected", filepath.Join(realRepo, "pkg", "a\x00b"), realRepo, false},
		{"dot-dot after escaping symlink rejected (no lexical collapse)", realRepo + string(filepath.Separator) + "escape_deep" + string(filepath.Separator) + ".." + string(filepath.Separator) + "secret.txt", realRepo, false},
		{"dot-dot inside chained symlink target rejected", filepath.Join(realRepo, "chain_dotdot_escape"), realRepo, false},
		{"dot-dot after in-workspace symlink accepted", realRepo + string(filepath.Separator) + "in_link" + string(filepath.Separator) + ".." + string(filepath.Separator) + "pkg" + string(filepath.Separator) + "main.go", aliasRepo, true},
		{"dot-dot after dangling symlink fails closed", realRepo + string(filepath.Separator) + "dangling_in" + string(filepath.Separator) + ".." + string(filepath.Separator) + "pkg" + string(filepath.Separator) + "main.go", realRepo, false},
		{"dot-dot after nonexistent component fails closed", realRepo + string(filepath.Separator) + "missing_dir" + string(filepath.Separator) + ".." + string(filepath.Separator) + "pkg" + string(filepath.Separator) + "main.go", realRepo, false},
		{"dot-dot through regular file fails closed", realRepo + string(filepath.Separator) + "pkg" + string(filepath.Separator) + "main.go" + string(filepath.Separator) + ".." + string(filepath.Separator) + "main.go", realRepo, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pathStrictlyWithinDir(tc.target, tc.dir); got != tc.want {
				t.Fatalf("pathStrictlyWithinDir(%q, %q) = %v, want %v", tc.target, tc.dir, got, tc.want)
			}
		})
	}
}

func TestCursorACPAutoApproveSymlinkWorkspace(t *testing.T) {
	// Serial (mutates package-level read-only probe callbacks restored on cleanup).
	origPath, origBash, origCmd := PathAllowedProbe, LocalBashProbe, LocalCommandProbe
	t.Cleanup(func() {
		PathAllowedProbe, LocalBashProbe, LocalCommandProbe = origPath, origBash, origCmd
	})
	PathAllowedProbe = func(_, _, _ string, _ bool) bool { return true }
	LocalBashProbe = func(_, _, _, _ string) bool { return false }
	LocalCommandProbe = func(_ string, name string, args []string, _ string, _ bool) bool {
		return name == "pwd" || (name == "git" && len(args) > 0 && args[0] == "status")
	}

	home := t.TempDir()
	realRepo, aliasRepo, _, _ := setupCursorSymlinkFixture(t)

	mustJSON := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	cases := []struct {
		name      string
		cwd       string
		toolName  string
		toolInput json.RawMessage
		want      bool
	}{
		{"Read canonical file when cwd is symlink alias", aliasRepo, "Read", mustJSON(map[string]string{"file_path": filepath.Join(realRepo, "pkg", "main.go")}), true},
		{"Read symlink-aliased file when cwd is canonical", realRepo, "Read", mustJSON(map[string]string{"file_path": filepath.Join(aliasRepo, "pkg", "main.go")}), true},
		{"Search canonical subdir when cwd is symlink alias", aliasRepo, "Search", mustJSON(map[string]string{"pattern": "pkg", "path": filepath.Join(realRepo, "pkg")}), true},
		{"Grep symlink subdir when cwd is canonical", realRepo, "Grep", mustJSON(map[string]string{"pattern": "pkg", "path": filepath.Join(aliasRepo, "pkg")}), true},
		{"Glob canonical subdir when cwd is symlink alias", aliasRepo, "Glob", mustJSON(map[string]string{"pattern": "*.go", "path": filepath.Join(realRepo, "pkg")}), true},
		{"Bash cd to canonical subdir when cwd is symlink alias", aliasRepo, "Bash", mustJSON(map[string]string{"command": "cd " + filepath.ToSlash(filepath.Join(realRepo, "pkg")) + " && git status"}), true},
		{"Read nonexistent file under escaping symlink denied", realRepo, "Read", mustJSON(map[string]string{"file_path": filepath.Join(realRepo, "escape_dir", "missing.txt")}), false},
		{"Read dot-dot through escaping symlink denied (relative)", realRepo, "Read", mustJSON(map[string]string{"file_path": "escape_deep/../secret.txt"}), false},
		{"Read dot-dot through escaping symlink denied (absolute)", realRepo, "Read", mustJSON(map[string]string{"file_path": realRepo + "/escape_deep/../secret.txt"}), false},
		{"Read chained symlink with dot-dot in target denied", realRepo, "Read", mustJSON(map[string]string{"file_path": "chain_dotdot_escape"}), false},
		{"Search dot-dot through escaping symlink denied", realRepo, "Search", mustJSON(map[string]string{"pattern": "secret", "path": "escape_deep/.."}), false},
		{"Bash cd dot-dot through escaping symlink denied", realRepo, "Bash", mustJSON(map[string]string{"command": "cd escape_deep/.. && pwd"}), false},
		{"Read dot-dot through in-workspace symlink allowed", aliasRepo, "Read", mustJSON(map[string]string{"file_path": "in_link/../pkg/main.go"}), true},
		{"Read dot-dot through dangling symlink denied", realRepo, "Read", mustJSON(map[string]string{"file_path": "dangling_in/../pkg/main.go"}), false},
		{"Search nonexistent dir under dangling escaping symlink denied", aliasRepo, "Search", mustJSON(map[string]string{"pattern": "x", "path": filepath.Join(aliasRepo, "dangling_escape", "sub")}), false},
		{"Bash cd into symlink loop denied", realRepo, "Bash", mustJSON(map[string]string{"command": "cd " + filepath.ToSlash(filepath.Join(realRepo, "loop_a")) + " && pwd"}), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cursorACPAutoApprove(proto.ModeDefault, tc.toolName, tc.toolInput, tc.cwd, home); got != tc.want {
				t.Fatalf("cursorACPAutoApprove(default, %q, %s, cwd=%q) = %v, want %v", tc.toolName, string(tc.toolInput), tc.cwd, got, tc.want)
			}
		})
	}
	if cursorACPAutoApprove(proto.ModeDefault, "Read", mustJSON(map[string]string{"file_path": "~/escape_deep/../secret.txt"}), realRepo, realRepo) {
		t.Fatal("cursorACPAutoApprove allowed Read via ~/escape_deep/../secret.txt")
	}
}

func TestRapidPathStrictlyWithinDirInvariants(t *testing.T) {
	t.Parallel()

	realRepo, aliasRepo, nestedAliasRepo, outsideDir := setupCursorSymlinkFixture(t)
	segGen := rapid.StringMatching(`leaf-[a-z0-9]{1,6}`)

	rapid.Check(t, func(rt *rapid.T) {
		dirSpelling := rapid.SampledFrom([]string{realRepo, aliasRepo, nestedAliasRepo}).Draw(rt, "dir")
		segs := rapid.SliceOfN(segGen, 0, 3).Draw(rt, "segs")
		route := rapid.IntRange(0, 7).Draw(rt, "route")

		var base string
		var want bool
		switch route {
		case 0:
			base, want = realRepo, true
		case 1:
			base, want = aliasRepo, true
		case 2:
			base, want = filepath.Join(realRepo, "in_link"), true
		case 3:
			base, want = filepath.Join(aliasRepo, "dangling_in"), true
		case 4:
			base, want = outsideDir, false
		case 5:
			base, want = filepath.Join(aliasRepo, "escape_dir"), false
		case 6:
			base, want = filepath.Join(nestedAliasRepo, "rel_escape"), false
		case 7:
			base, want = filepath.Join(realRepo, "loop_a"), false
		}

		parts := append([]string{base}, segs...)
		target := filepath.Join(parts...)
		if got := pathStrictlyWithinDir(target, dirSpelling); got != want {
			rt.Fatalf("route=%d pathStrictlyWithinDir(%q, %q) = %v, want %v", route, target, dirSpelling, got, want)
		}
		// Any NUL byte must fail closed even on an otherwise valid target.
		if strings.IndexByte(target, 0) < 0 {
			if pathStrictlyWithinDir(target+"\x00", dirSpelling) {
				rt.Fatalf("pathStrictlyWithinDir accepted NUL byte for %q", target)
			}
		}
	})
}
