package cursor

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func mustSlugSymlink(t testing.TB, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable on windows: %v", err)
		}
		t.Fatalf("os.Symlink(%q, %q): %v", target, link, err)
	}
}

func slugOfRelative(rel string) string {
	return strings.TrimLeft(cursorSlugReplacer.Replace(filepath.ToSlash(rel)), "-")
}

func TestResolveCursorProjectCwdSymlinksAndBacktracking(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realTarget := filepath.Join(root, "real_storage", "my_project")
	ambigTarget := filepath.Join(root, "foo", "bar-baz")
	siblingDecoy := filepath.Join(root, "foo-bar")
	dotTarget := filepath.Join(root, ".workspace", "sub_dir")
	plainFile := filepath.Join(root, "plain_file")

	for _, d := range []string{realTarget, ambigTarget, siblingDecoy, dotTarget} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(plainFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	mustSlugSymlink(t, filepath.Join(root, "real_storage"), filepath.Join(root, "link_root"))
	mustSlugSymlink(t, plainFile, filepath.Join(root, "file_link"))
	mustSlugSymlink(t, filepath.Join(root, "does_not_exist"), filepath.Join(root, "broken_link"))
	mustSlugSymlink(t, ".", filepath.Join(root, "self_loop"))

	cases := []struct {
		name string
		slug string
		want string
	}{
		{
			name: "symlinked intermediate directory resolves to aliased path",
			slug: slugOfRelative("link_root/my_project"),
			want: filepath.Join(root, "link_root", "my_project"),
		},
		{
			name: "backtracks past longer sibling prefix decoy",
			slug: slugOfRelative("foo/bar-baz"),
			want: ambigTarget,
		},
		{
			name: "longer exact sibling directory still resolves when targeted",
			slug: slugOfRelative("foo-bar"),
			want: siblingDecoy,
		},
		{
			name: "dot-prefixed directory resolves with double-dash or stripped-dot slug",
			slug: slugOfRelative(".workspace/sub_dir"),
			want: dotTarget,
		},
		{
			name: "dot-prefixed directory resolves when leading dot stripped",
			slug: "workspace-sub-dir",
			want: dotTarget,
		},
		{
			name: "symlink to regular file rejected",
			slug: slugOfRelative("file_link"),
			want: "",
		},
		{
			name: "broken symlink rejected",
			slug: slugOfRelative("broken_link"),
			want: "",
		},
		{
			name: "all-digit slug rejected",
			slug: "123456",
			want: "",
		},
		{
			name: "missing path rejected",
			slug: "missing-dir-xyz",
			want: "",
		},
		{
			name: "symlink self-loop terminates cleanly",
			slug: strings.Repeat("self-loop-", 12) + "nonexistent",
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveCursorProjectCwdFrom(root, tc.slug); got != tc.want {
				t.Fatalf("resolveCursorProjectCwdFrom(%q, %q) = %q, want %q", root, tc.slug, got, tc.want)
			}
		})
	}

	// Verify full absolute resolution against t.TempDir() (which traverses /var -> /private/var on macOS).
	if runtime.GOOS != "windows" {
		absSlug := strings.TrimLeft(cursorSlugReplacer.Replace(ambigTarget), "-")
		if got := resolveCursorProjectCwd(absSlug); got != ambigTarget {
			t.Fatalf("resolveCursorProjectCwd(%q) = %q, want %q", absSlug, got, ambigTarget)
		}
	}
}

func TestRapidResolveCursorProjectCwdInvariants(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	backing := filepath.Join(root, "backing")
	if err := os.MkdirAll(filepath.Join(backing, "sub_a", "leaf-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(backing, "sub-a-leaf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "alpha", "beta-gamma"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "alpha-beta"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "not_a_dir"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustSlugSymlink(t, backing, filepath.Join(root, "sym_root"))
	mustSlugSymlink(t, filepath.Join(root, "not_a_dir"), filepath.Join(root, "sym_file"))
	mustSlugSymlink(t, filepath.Join(root, "missing_target"), filepath.Join(root, "sym_broken"))

	validDirs := []string{
		filepath.Join(root, "backing", "sub_a", "leaf-1"),
		filepath.Join(root, "backing", "sub-a-leaf"),
		filepath.Join(root, "sym_root", "sub_a", "leaf-1"),
		filepath.Join(root, "sym_root", "sub-a-leaf"),
		filepath.Join(root, "alpha", "beta-gamma"),
		filepath.Join(root, "alpha-beta"),
	}

	rapid.Check(t, func(rt *rapid.T) {
		if rapid.Bool().Draw(rt, "valid") {
			target := rapid.SampledFrom(validDirs).Draw(rt, "target")
			rel, err := filepath.Rel(root, target)
			if err != nil {
				rt.Fatal(err)
			}
			leadDashes := strings.Repeat("-", rapid.IntRange(0, 3).Draw(rt, "lead"))
			slug := leadDashes + slugOfRelative(rel)
			got := resolveCursorProjectCwdFrom(root, slug)
			if got != target {
				rt.Fatalf("resolveCursorProjectCwdFrom(%q, %q) = %q, want %q", root, slug, got, target)
			}
			return
		}
		badSlug := rapid.SampledFrom([]string{
			"",
			"---",
			"012345",
			"not-a-dir",
			"sym-file",
			"sym-broken",
			"sym-root-missing",
			"alpha-beta-missing",
		}).Draw(rt, "bad")
		if got := resolveCursorProjectCwdFrom(root, badSlug); got != "" {
			rt.Fatalf("resolveCursorProjectCwdFrom(%q, %q) = %q, want empty", root, badSlug, got)
		}
	})
}
