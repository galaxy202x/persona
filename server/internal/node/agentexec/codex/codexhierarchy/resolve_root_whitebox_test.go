package codexhierarchy_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
)

// Project-root resolution suite moved from the node root codex_hierarchy_test.go
// and codex_project_root_test.go (#33387, W10-1a2). The cached node wrapper and
// its TTL stay in the root; these cases exercise the node-free ResolveRoot
// rule directly with the real git runner and the same symlink resolver the node
// injects. Assertions are unchanged.

func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestCodexProjectRootRealWorktrees(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "one", "project")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) {
		t.Helper()
		if out, err := git(context.Background(), dir, args...); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	run(repo, "init")
	run(repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "Initial")
	for _, name := range []string{"tree-one", "tree-two"} {
		tree := filepath.Join(base, name)
		run(repo, "worktree", "add", "--detach", tree)
		nested := filepath.Join(tree, "src")
		if err := os.Mkdir(nested, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, root := codexhierarchy.ResolveRoot(nested, realPath, git); root != realPath(repo) {
			t.Fatalf("%s root=%s", tree, root)
		}
	}
	other := filepath.Join(base, "two", "project")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	run(other, "init")
	if _, root := codexhierarchy.ResolveRoot(other, realPath, git); root == realPath(repo) {
		t.Fatal("same basename merged independent repositories")
	}
	t.Run("symlink", func(t *testing.T) {
		alias := filepath.Join(base, "alias")
		if err := os.Symlink(repo, alias); err != nil {
			if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
				t.Skip("Windows symlink creation requires Developer Mode or the symlink privilege")
			}
			t.Fatal(err)
		}
		if _, root := codexhierarchy.ResolveRoot(alias, realPath, git); root != realPath(repo) {
			t.Fatal("symlink did not resolve")
		}
	})
}

func TestRepositoryMarkerWalksAncestors(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	if codexhierarchy.RepositoryMarker(deep) {
		t.Fatal("marker present without .git")
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !codexhierarchy.RepositoryMarker(deep) {
		t.Fatal("ancestor .git not found")
	}
	// A trailing clean path and a missing path both stay fail-closed.
	if !codexhierarchy.RepositoryMarker(filepath.Join(deep, "..", "..")) {
		t.Fatal("relative ancestor walk failed")
	}
}

func TestRepositoryMarkerRejectsBlankCwdAndResolveRootGuardsNilOrEmptyGit(t *testing.T) {
	// Even when the process CWD is inside a git repo, empty/whitespace cwd must return false.
	if codexhierarchy.RepositoryMarker("") || codexhierarchy.RepositoryMarker("   ") {
		t.Fatal("RepositoryMarker returned true for empty/whitespace cwd")
	}

	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Nil realPath and nil git must not panic.
	gotCwd, gotRoot := codexhierarchy.ResolveRoot(repo, nil, nil)
	if gotCwd != filepath.Clean(repo) || gotRoot != filepath.Clean(repo) {
		t.Fatalf("ResolveRoot(nil, nil) = (%q, %q), want (%q, %q)", gotCwd, gotRoot, filepath.Clean(repo), filepath.Clean(repo))
	}
	// Empty git output must not clobber root to "".
	emptyGit := func(context.Context, string, ...string) (string, error) { return "   \n", nil }
	_, gotRoot = codexhierarchy.ResolveRoot(repo, realPath, emptyGit)
	if gotRoot != realPath(repo) {
		t.Fatalf("ResolveRoot with empty git output = %q, want %q", gotRoot, realPath(repo))
	}
	// Non-.git common dir followed by empty --show-toplevel must preserve cwd.
	weirdGit := func(_ context.Context, _ string, args ...string) (string, error) {
		if len(args) >= 2 && args[1] == "--git-common-dir" {
			return filepath.Join(repo, "custom-gitdir"), nil
		}
		return " \n", nil
	}
	_, gotRoot = codexhierarchy.ResolveRoot(repo, realPath, weirdGit)
	if gotRoot != realPath(repo) {
		t.Fatalf("ResolveRoot with empty --show-toplevel = %q, want %q", gotRoot, realPath(repo))
	}
}

var _ = strings.TrimSpace
