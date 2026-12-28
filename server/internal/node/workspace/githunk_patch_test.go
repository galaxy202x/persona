package workspace_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	workspace "github.com/nwverse/persona/server/internal/node/workspace"
	"pgregory.net/rapid"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return string(out)
}

func gitFactory(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	return cmd
}

func TestParseSingleFilePatchValidAndRejected(t *testing.T) {
	valid := strings.Join([]string{
		"diff --git a/pkg/app.go b/pkg/app.go",
		"index 1111111..2222222 100644",
		"--- a/pkg/app.go",
		"+++ b/pkg/app.go",
		"@@ -1,3 +1,4 @@ package pkg",
		" line1",
		"+added",
		" line2",
		" line3",
	}, "\n") + "\n"

	got, err := workspace.ParseSingleFilePatch(valid)
	if err != nil {
		t.Fatalf("ParseSingleFilePatch(valid) err = %v", err)
	}
	if got.Path() != "pkg/app.go" || got.Hunks() != 1 {
		t.Fatalf("got path=%q hunks=%d", got.Path(), got.Hunks())
	}
	if strings.Contains(got.Body(), "diff --git") || !strings.HasPrefix(got.Body(), "--- a/pkg/app.go\n+++ b/pkg/app.go\n@@ -1,3 +1,4 @@") {
		t.Fatalf("unexpected normalized body:\n%s", got.Body())
	}

	rejected := []struct {
		name  string
		patch string
	}{
		{"empty", "   \n"},
		{"nul", "--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-a\x00\n+b\n"},
		{"oversized", "--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n+" + strings.Repeat("x", workspace.MaxPatchBytes) + "\n"},
		{"multi-file", "diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-a\n+b\ndiff --git a/b.txt b/b.txt\n--- a/b.txt\n+++ b/b.txt\n@@ -1 +1 @@\n-c\n+d\n"},
		{"new-file", "diff --git a/a.txt b/a.txt\nnew file mode 100644\n--- /dev/null\n+++ b/a.txt\n@@ -0,0 +1 @@\n+hi\n"},
		{"delete-file", "diff --git a/a.txt b/a.txt\ndeleted file mode 100644\n--- a/a.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-hi\n"},
		{"mode-change", "diff --git a/a.txt b/a.txt\nold mode 100644\nnew mode 100755\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-a\n+b\n"},
		{"binary", "diff --git a/a.bin b/a.bin\nGIT binary patch\nliteral 0\n"},
		{"rename", "diff --git a/a.txt b/b.txt\nrename from a.txt\nrename to b.txt\n"},
		{"traversal", "--- a/../secret.txt\n+++ b/../secret.txt\n@@ -1 +1 @@\n-a\n+b\n"},
		{"git-dir", "--- a/.git/config\n+++ b/.git/config\n@@ -1 +1 @@\n-a\n+b\n"},
		{"git-dir-upper", "--- a/.GIT/hooks/pre-commit\n+++ b/.GIT/hooks/pre-commit\n@@ -1 +1 @@\n-a\n+b\n"},
		{"abs-path", "--- a//etc/passwd\n+++ b//etc/passwd\n@@ -1 +1 @@\n-a\n+b\n"},
		{"mismatched-headers", "--- a/a.txt\n+++ b/b.txt\n@@ -1 +1 @@\n-a\n+b\n"},
		{"mismatched-hunk-count", "--- a/a.txt\n+++ b/a.txt\n@@ -1,2 +1,2 @@\n-a\n+b\n"},
		{"no-hunks", "--- a/a.txt\n+++ b/a.txt\n"},
		{"trailing-junk", "--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-a\n+b\njunk\n"},
	}
	for _, tc := range rejected {
		if _, err := workspace.ParseSingleFilePatch(tc.patch); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}
}

func TestApplyStageUnstageAndDiscardHunksInRealRepo(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	initial := strings.Join([]string{
		"line1", "line2", "line3", "line4", "line5",
		"line6", "line7", "line8", "line9", "line10",
		"line11", "line12",
	}, "\n") + "\n"
	target := filepath.Join(repo, "app.txt")
	if err := os.WriteFile(target, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "app.txt")
	runGit(t, repo, "commit", "-q", "-m", "init")

	// Modify two separated regions (hunk 1 near top, hunk 2 near bottom).
	modified := strings.Join([]string{
		"line1", "LINE2_CHANGED", "line3", "line4", "line5",
		"line6", "line7", "line8", "line9", "line10",
		"LINE11_CHANGED", "line12",
	}, "\n") + "\n"
	if err := os.WriteFile(target, []byte(modified), 0o644); err != nil {
		t.Fatal(err)
	}

	hunk1 := strings.Join([]string{
		"--- a/app.txt",
		"+++ b/app.txt",
		"@@ -1,4 +1,4 @@",
		" line1",
		"-line2",
		"+LINE2_CHANGED",
		" line3",
		" line4",
	}, "\n") + "\n"
	hunk2 := strings.Join([]string{
		"--- a/app.txt",
		"+++ b/app.txt",
		"@@ -9,4 +9,4 @@",
		" line9",
		" line10",
		"-line11",
		"+LINE11_CHANGED",
		" line12",
	}, "\n") + "\n"

	// 1. Stage ONLY hunk 1.
	if _, _, err := workspace.Apply(context.Background(), gitFactory, repo, hunk1, []string{"app.txt"}, false, false, nil); err != nil {
		t.Fatalf("stage hunk1: %v", err)
	}
	staged := runGit(t, repo, "diff", "--cached")
	if !strings.Contains(staged, "+LINE2_CHANGED") || strings.Contains(staged, "+LINE11_CHANGED") {
		t.Fatalf("unexpected staged diff after stage hunk1:\n%s", staged)
	}
	unstaged := runGit(t, repo, "diff")
	if strings.Contains(unstaged, "+LINE2_CHANGED") || !strings.Contains(unstaged, "+LINE11_CHANGED") {
		t.Fatalf("unexpected unstaged diff after stage hunk1:\n%s", unstaged)
	}

	// 2. Unstage hunk 1.
	if _, _, err := workspace.Apply(context.Background(), gitFactory, repo, hunk1, nil, true, false, nil); err != nil {
		t.Fatalf("unstage hunk1: %v", err)
	}
	if cached := runGit(t, repo, "diff", "--cached"); cached != "" {
		t.Fatalf("expected empty staged diff after unstage hunk1, got:\n%s", cached)
	}

	// 3. Discard ONLY hunk 2 in working tree; hunk 1 must remain intact.
	if _, _, err := workspace.Apply(context.Background(), gitFactory, repo, hunk2, nil, false, true, nil); err != nil {
		t.Fatalf("discard hunk2: %v", err)
	}
	after, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	gotText := string(after)
	if !strings.Contains(gotText, "LINE2_CHANGED") || strings.Contains(gotText, "LINE11_CHANGED") || !strings.Contains(gotText, "line11") {
		t.Fatalf("unexpected file content after discard hunk2:\n%s", gotText)
	}

	// 4. Reject combining unstage and discard, and reject mismatched paths.
	if _, _, err := workspace.Apply(context.Background(), gitFactory, repo, hunk1, nil, true, true, nil); err == nil {
		t.Fatal("expected error when combining unstage and discard")
	}
	if _, _, err := workspace.Apply(context.Background(), gitFactory, repo, hunk1, []string{"other.txt"}, false, false, nil); err == nil {
		t.Fatal("expected error when paths does not match patch target")
	}

	// 5. Reject patching a symlink escaping the repository.
	outside := filepath.Join(t.TempDir(), "outside.txt")
	_ = os.WriteFile(outside, []byte("secret\n"), 0o644)
	if err := os.Symlink(outside, filepath.Join(repo, "link.txt")); err == nil {
		symPatch := "--- a/link.txt\n+++ b/link.txt\n@@ -1 +1 @@\n-secret\n+pwned\n"
		if _, _, err := workspace.Apply(context.Background(), gitFactory, repo, symPatch, nil, false, true, nil); err == nil {
			t.Fatal("expected symlink patch to be rejected")
		}
	}
}

func TestParseSingleFilePatchPathsWithSpacesAndSlashB(t *testing.T) {
	validCases := []struct {
		name     string
		wantPath string
		patch    string
	}{
		{
			name:     "git-diff-with-spaces-and-trailing-tab",
			wantPath: "docs/my file.txt",
			patch: strings.Join([]string{
				"diff --git a/docs/my file.txt b/docs/my file.txt",
				"index 1111111..2222222 100644",
				"--- a/docs/my file.txt\t",
				"+++ b/docs/my file.txt\t",
				"@@ -1,2 +1,2 @@",
				" one",
				"-two",
				"+TWO",
			}, "\n") + "\n",
		},
		{
			name:     "headerless-spaces-and-trailing-tab",
			wantPath: "docs/my file.txt",
			patch: strings.Join([]string{
				"--- a/docs/my file.txt\t",
				"+++ b/docs/my file.txt\t",
				"@@ -1 +1 @@",
				"-old",
				"+new",
			}, "\n") + "\n",
		},
		{
			name:     "path-containing-space-b-slash",
			wantPath: "dir b/part b/notes.txt",
			patch: strings.Join([]string{
				"diff --git a/dir b/part b/notes.txt b/dir b/part b/notes.txt",
				"index 1111111..2222222 100644",
				"--- a/dir b/part b/notes.txt\t",
				"+++ b/dir b/part b/notes.txt\t",
				"@@ -1 +1 @@",
				"-old",
				"+new",
			}, "\n") + "\n",
		},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := workspace.ParseSingleFilePatch(tc.patch)
			if err != nil {
				t.Fatalf("ParseSingleFilePatch(%s) err = %v", tc.name, err)
			}
			if got.Path() != tc.wantPath {
				t.Fatalf("Path() = %q, want %q", got.Path(), tc.wantPath)
			}
			wantPrefix := "--- a/" + tc.wantPath + "\n+++ b/" + tc.wantPath + "\n@@ "
			if !strings.HasPrefix(got.Body(), wantPrefix) {
				t.Fatalf("unexpected canonical body prefix:\n%s", got.Body())
			}
		})
	}

	rejected := []struct {
		name  string
		patch string
	}{
		{"embedded-tab", "--- a/dir/a\tb.txt\n+++ b/dir/a\tb.txt\n@@ -1 +1 @@\n-a\n+b\n"},
		{"double-trailing-tab", "--- a/my file.txt\t\t\n+++ b/my file.txt\t\t\n@@ -1 +1 @@\n-a\n+b\n"},
		{"timestamp-after-tab", "--- a/my file.txt\t2026-01-01\n+++ b/my file.txt\t2026-01-01\n@@ -1 +1 @@\n-a\n+b\n"},
		{"empty-path-tab", "--- a/\t\n+++ b/\t\n@@ -1 +1 @@\n-a\n+b\n"},
		{"rename-with-space-b-slash", "diff --git a/dir b/old.txt b/dir b/new.txt\n--- a/dir b/old.txt\t\n+++ b/dir b/new.txt\t\n@@ -1 +1 @@\n-a\n+b\n"},
		{"mismatched-diff-git-with-space-b-slash", "diff --git a/dir b/a.txt b/dir b/b.txt\n--- a/dir b/a.txt\t\n+++ b/dir b/a.txt\t\n@@ -1 +1 @@\n-a\n+b\n"},
	}
	for _, tc := range rejected {
		if _, err := workspace.ParseSingleFilePatch(tc.patch); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}
}

func TestApplyRealGitDiffWithSpacesInPath(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	paths := []string{"my file.txt", "dir b/part b.txt"}
	for _, rel := range paths {
		full := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("line1\nline2\nline3\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "init")

	for _, rel := range paths {
		full := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.WriteFile(full, []byte("line1\nCHANGED\nline3\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rawDiff := runGit(t, repo, "-c", "core.quotepath=off", "diff", "--no-color", "--", rel)
		if _, _, err := workspace.Apply(context.Background(), gitFactory, repo, rawDiff, []string{rel}, false, false, nil); err != nil {
			t.Fatalf("stage %q from real git diff: %v\ndiff:\n%q", rel, err, rawDiff)
		}
		if staged := runGit(t, repo, "-c", "core.quotepath=off", "diff", "--cached", "--", rel); !strings.Contains(staged, "+CHANGED") {
			t.Fatalf("expected staged diff for %q, got:\n%s", rel, staged)
		}
		stagedDiff := runGit(t, repo, "-c", "core.quotepath=off", "diff", "--cached", "--no-color", "--", rel)
		if _, _, err := workspace.Apply(context.Background(), gitFactory, repo, stagedDiff, []string{rel}, true, false, nil); err != nil {
			t.Fatalf("unstage %q from real git diff: %v", rel, err)
		}
		if staged := runGit(t, repo, "-c", "core.quotepath=off", "diff", "--cached", "--", rel); staged != "" {
			t.Fatalf("expected empty staged diff for %q after unstage, got:\n%s", rel, staged)
		}
		if _, _, err := workspace.Apply(context.Background(), gitFactory, repo, rawDiff, []string{rel}, false, true, nil); err != nil {
			t.Fatalf("discard %q from real git diff: %v", rel, err)
		}
		after, err := os.ReadFile(full)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != "line1\nline2\nline3\n" {
			t.Fatalf("unexpected content after discard %q: %q", rel, string(after))
		}
	}
}

func TestRapidParseSingleFilePatchSpaceAndHeaderInvariants(t *testing.T) {
	segGen := rapid.SampledFrom([]string{"pkg", "dir b", "my file", "part a", "b", "中文", "notes 2026-01-01"})
	rapid.Check(t, func(rt *rapid.T) {
		nSegs := rapid.IntRange(1, 4).Draw(rt, "nSegs")
		segs := make([]string, nSegs)
		for i := range segs {
			segs[i] = segGen.Draw(rt, "seg")
		}
		rel := strings.Join(segs, "/") + ".txt"
		withDiffGit := rapid.Bool().Draw(rt, "withDiffGit")
		trailingTab := rapid.Bool().Draw(rt, "trailingTab")
		tab := ""
		if trailingTab {
			tab = "\t"
		}
		var lines []string
		if withDiffGit {
			lines = append(lines, "diff --git a/"+rel+" b/"+rel)
		}
		lines = append(lines,
			"--- a/"+rel+tab,
			"+++ b/"+rel+tab,
			"@@ -1 +1 @@",
			"-before",
			"+after",
		)
		got, err := workspace.ParseSingleFilePatch(strings.Join(lines, "\n") + "\n")
		if err != nil {
			rt.Fatalf("ParseSingleFilePatch rejected valid path %q (withDiffGit=%v tab=%v): %v", rel, withDiffGit, trailingTab, err)
		}
		if got.Path() != rel {
			rt.Fatalf("Path() = %q, want %q", got.Path(), rel)
		}
		if got.Hunks() != 1 {
			rt.Fatalf("Hunks() = %d, want 1", got.Hunks())
		}
		wantHead := "--- a/" + rel + "\n+++ b/" + rel + "\n"
		if !strings.HasPrefix(got.Body(), wantHead) {
			rt.Fatalf("Body() missing canonical header %q: %q", wantHead, got.Body())
		}

		// Mismatched diff --git paths must always be rejected even when paths contain " b/".
		other := rel + ".other"
		mismatch := strings.Join([]string{
			"diff --git a/" + rel + " b/" + other,
			"--- a/" + rel + tab,
			"+++ b/" + rel + tab,
			"@@ -1 +1 @@",
			"-before",
			"+after",
		}, "\n") + "\n"
		if _, err := workspace.ParseSingleFilePatch(mismatch); err == nil {
			rt.Fatalf("ParseSingleFilePatch accepted mismatched diff --git for %q vs %q", rel, other)
		}

		// Double trailing tab or embedded tab must always be rejected.
		badTab := strings.Join([]string{
			"--- a/" + rel + "\t\t",
			"+++ b/" + rel + "\t\t",
			"@@ -1 +1 @@",
			"-before",
			"+after",
		}, "\n") + "\n"
		if _, err := workspace.ParseSingleFilePatch(badTab); err == nil {
			rt.Fatalf("ParseSingleFilePatch accepted double trailing tab for %q", rel)
		}
	})
}

func TestVerifyContainedPathRejectsIntermediateSymlinks(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q")

	protectedDir := filepath.Join(repo, "protected")
	if err := os.MkdirAll(protectedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(protectedDir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".git", filepath.Join(repo, "gitlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", ".git"), filepath.Join(repo, "sub", "nested")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("protected", filepath.Join(repo, "alias")); err != nil {
		t.Fatal(err)
	}
	// External symlink to the repository root itself must remain allowed.
	repoLink := filepath.Join(base, "repo-link")
	if err := os.Symlink(repo, repoLink); err != nil {
		t.Fatal(err)
	}
	if err := workspace.VerifyContainedPath(repoLink, "protected/secret.txt"); err != nil {
		t.Fatalf("legitimate file under symlinked repo root rejected: %v", err)
	}

	for _, rel := range []string{
		"gitlink/config",
		"sub/nested/config",
		"alias/secret.txt",
	} {
		if err := workspace.VerifyContainedPath(repo, rel); err == nil {
			t.Errorf("VerifyContainedPath accepted intermediate symlink path %q", rel)
		}
	}

	// Apply must refuse to patch through an in-repo symlink directory before invoking git or bypassing guard.
	guard := func(p string) error {
		if strings.HasPrefix(p, "protected/") {
			return errors.New("protected path")
		}
		return nil
	}
	cmdCalled := false
	failFactory := func(ctx context.Context, dir string, args ...string) *exec.Cmd {
		cmdCalled = true
		return gitFactory(ctx, dir, args...)
	}
	for _, rel := range []string{"gitlink/config", "alias/secret.txt"} {
		patch := "--- a/" + rel + "\n+++ b/" + rel + "\n@@ -1 +1 @@\n-original\n+tampered\n"
		if _, _, err := workspace.Apply(t.Context(), failFactory, repo, patch, nil, false, true, guard); err == nil {
			t.Errorf("Apply accepted patch through intermediate symlink %q", rel)
		}
	}
	if cmdCalled {
		t.Fatal("git apply was invoked despite intermediate symlink path")
	}
}

func TestApplyPreservesCallerContextCancellation(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	target := filepath.Join(repo, "app.txt")
	if err := os.WriteFile(target, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	patch := "--- a/app.txt\n+++ b/app.txt\n@@ -1 +1 @@\n-old\n+new\n"
	_, _, err := workspace.Apply(ctx, gitFactory, repo, patch, nil, false, true, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Apply with canceled ctx returned %v, want context.Canceled", err)
	}
}
