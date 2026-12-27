package voice

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathWithinWorkspaceConfinement(t *testing.T) {
	root := t.TempDir()

	// Normal relative and absolute subpaths stay inside.
	for _, target := range []string{
		"server/main.go",
		filepath.Join(root, "server", "main.go"),
		"./server/../server/main.go",
	} {
		if !pathWithinWorkspace(root, target) {
			t.Errorf("pathWithinWorkspace(%q) = false, want true", target)
		}
	}

	// Traversal out of the workspace is refused.
	for _, target := range []string{
		"../outside.txt",
		"server/../../outside.txt",
		"/etc/passwd",
		`C:\Windows\system32\passwd`,
		`..\..\outside.txt`,
		`server\..\..\outside.txt`,
	} {
		if pathWithinWorkspace(root, target) {
			t.Errorf("pathWithinWorkspace(%q) = true, want false", target)
		}
	}

	// A same-prefix sibling directory must not pass a naive string prefix.
	base := t.TempDir()
	inside := filepath.Join(base, "repo")
	sibling := filepath.Join(base, "repo-evil")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	if pathWithinWorkspace(inside, filepath.Join(sibling, "x.go")) {
		t.Error("same-prefix sibling directory accepted")
	}
	if pathWithinWorkspace(inside, "../repo-evil/x.go") {
		t.Error("relative same-prefix sibling accepted")
	}

	// Home and variable spellings stay refused even when they never traverse.
	for _, target := range []string{"~/notes.md", "$HOME/notes.md", "~root/x"} {
		if pathWithinWorkspace(root, target) {
			t.Errorf("%q should stay outside the workspace", target)
		}
	}

	// The root itself is allowed for read-style checks.
	if !pathWithinWorkspace(root, ".") {
		t.Error("workspace root should be allowed for reads")
	}

	// With no cwd the lexical fallback still rejects absolute and "..".
	if pathWithinWorkspace("", "server/main.go") != true {
		t.Error("relative path without cwd should be accepted lexically")
	}
	if pathWithinWorkspace("", "/etc/passwd") {
		t.Error("absolute path without cwd should be rejected")
	}
	if pathWithinWorkspace("", "../x") {
		t.Error("traversal without cwd should be rejected")
	}
}

func TestPathWithinWorkspaceRejectsExternalSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	for _, target := range []string{
		"link/secret.txt",
		filepath.Join(root, "link", "secret.txt"),
	} {
		if pathWithinWorkspace(root, target) {
			t.Errorf("symlink escape %q accepted", target)
		}
	}
}

func TestSafeWorkspaceWritePathRequiresStrictlyBelowRoot(t *testing.T) {
	root := t.TempDir()
	if !isSafeWorkspaceWritePath(root, "server/ordinary.go") {
		t.Error("ordinary source file should be writable")
	}
	// The write predicate rejects the root itself even though the shared
	// primitive allows it.
	for _, target := range []string{".", "server/..", root} {
		if isSafeWorkspaceWritePath(root, target) {
			t.Errorf("root-equality target %q should be rejected for writes", target)
		}
	}
	if isSafeWorkspaceWritePath(root, "../outside.go") {
		t.Error("traversal accepted for writes")
	}
	if isSafeWorkspaceWritePath(root, ".env") {
		t.Error("hidden file accepted for writes")
	}

	// An external symlink at the destination is refused.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if isSafeWorkspaceWritePath(root, "link/new.go") {
		t.Error("external symlink accepted for writes")
	}
}
