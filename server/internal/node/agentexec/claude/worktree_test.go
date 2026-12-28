package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

// TestPluginWorktreeCwd keeps the root plugin-scope behavior the node start
// path calls; the helper now lives with the Claude plugin ownership.
func TestPluginWorktreeCwd(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "state", "node-plugins")
	cwd := mkdirAll(t, filepath.Join(root, "plugin", "worktree"))
	outside := mkdirAll(t, filepath.Join(home, "project"))
	outsideChild := mkdirAll(t, filepath.Join(outside, "child"))
	escapeChild := filepath.Join(root, "escape-child")
	links := map[string]string{
		filepath.Join(root, "escape"): outside,
		filepath.Join(home, "alias"):  cwd,
		filepath.Join(home, "root"):  root,
		escapeChild:                   outsideChild,
	}
	for name, target := range links {
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, cwd string
		want      bool
	}{
		{"empty", "", false},
		{"inside", cwd, true},
		{"root itself", root, false},
		{"symlink to root itself", filepath.Join(home, "root"), false},
		{"prefix sibling", filepath.Join(root+"-backup", "plugin"), false},
		{"ordinary directory", outside, false},
		{"symlink out of root", filepath.Join(root, "escape"), false},
		{"parent segment after a symlink", escapeChild + string(filepath.Separator) + filepath.FromSlash("../child"), false},
		{"symlink into root", filepath.Join(home, "alias"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PluginWorktreeStartCwd(tc.cwd, root); (got != "") != tc.want {
				t.Errorf("PluginWorktreeStartCwd(%q) = %q, want inside=%v", tc.cwd, got, tc.want)
			}
		})
	}
	t.Run("symlinked plugin root and data directory fallback", func(t *testing.T) {
		state := mkdirAll(t, filepath.Join(home, "fallback"))
		t.Setenv("PERSONA_HOME", state)
		if err := os.Symlink(root, filepath.Join(state, "node-plugins")); err != nil {
			t.Fatal(err)
		}
		fallbackRoot := filepath.Join(identity.DataDir(home), "node-plugins")
		if got := PluginWorktreeStartCwd(cwd, fallbackRoot); got == "" {
			t.Error("resolved plugin root must contain its descendants")
		}
		if got := PluginWorktreeStartCwd(root, fallbackRoot); got != "" {
			t.Errorf("the plugin root itself must be excluded, got %q", got)
		}
	})
}

func mkdirAll(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}
