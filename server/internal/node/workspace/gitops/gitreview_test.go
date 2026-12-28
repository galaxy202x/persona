package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestGitQuote(t *testing.T) {
	if got := gitQuote("a\tb\"c\\d\x01é"); got != `a\tb\"c\\d\001é` {
		t.Fatalf("got %q", got)
	}
	for _, tc := range []struct{ old, path, want string }{
		{"", "x", "diff --git a/x b/x"},
		{"", "x\ty", `diff --git "a/x\ty" "b/x\ty"`},
		{"x\ty", "notes b/x", `diff --git "a/x\ty" b/notes b/x`},
		{"plain", `x"y`, `diff --git a/plain "b/x\"y"`},
	} {
		if got := diffHeaderLine(tc.old, tc.path); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestDiffHeaderLineUnique(t *testing.T) {
	special := rapid.SampledFrom([]string{"", " b/", " ", "\"", "\\", "\t", "\n", "\x01", "\x7f"})
	path := rapid.Custom(func(t *rapid.T) string {
		return rapid.String().Draw(t, "prefix") + special.Draw(t, "middle") + rapid.String().Draw(t, "suffix")
	}).Filter(func(p string) bool { return p != "" })
	rapid.Check(t, func(t *rapid.T) {
		a, b := path.Draw(t, "a"), path.Draw(t, "b")
		if diffHeaderLine("", a) != diffHeaderLine(a, a) {
			t.Fatalf("missing old path changed header for %q", a)
		}
		if a == b {
			return
		}
		if gitQuote(a) == gitQuote(b) || diffHeaderLine("", a) == diffHeaderLine("", b) {
			t.Fatalf("path collision for %q and %q", a, b)
		}
		// Git leaves spaces unquoted, so hold one side fixed when checking rename uniqueness.
		fixed := path.Draw(t, "fixed")
		if diffHeaderLine(fixed, a) == diffHeaderLine(fixed, b) || diffHeaderLine(a, fixed) == diffHeaderLine(b, fixed) {
			t.Fatalf("rename collision for %q and %q with %q", a, b, fixed)
		}
	})
}

// git.review against real repositories (docs/web/review.md, #151): each scope, renames, new files, binaries,
// deletions, odd names, generated files, a detached HEAD, no default branch, no commit yet, guarded files, and files
// too big for a page.

func TestGitReviewUncommitted(t *testing.T) {
	tab := map[bool]string{false: "tab\tx.txt", true: "tab x.txt"}[runtime.GOOS == "windows"] // Git quotes a tab C-style; Windows refuses one in a name (#33029)
	r := newTestReviewRepo(t, map[string]string{
		"app.go":      "package app\n\nfunc A() {}\n\nfunc B() {}\n",
		"old.txt":     reviewLines(12, "moved"),
		"gone.txt":    "bye\n",
		"logo.png":    "\x89PNG\r\n\x1a\n\x00\x00",
		"docs/a b.md": "spaces\n",
		"日本.txt":      "一\n",
		tab:           "tab\n",
	})
	r.write("app.go", "package app\n\nfunc A() { println() }\n\nfunc B() {}\n")
	r.git("add", "app.go")
	r.write("app.go", "package app\n\nfunc A() { println() }\n\nfunc B() {}\n\nfunc C() {}\n") // staged, then more
	r.git("mv", "old.txt", "new.txt")
	r.git("rm", "-q", "gone.txt")
	r.write("logo.png", "\x89PNG\r\n\x1a\n\x00\x01")
	r.write("docs/a b.md", "spaces, edited\n")
	r.write("日本.txt", "二\n")
	r.write(tab, "tab, edited\n")
	r.write("fresh/new.ts", "export const a = 1\nexport const b = 2") // untracked, no newline at the end
	r.write("fresh/empty.txt", "")

	res := r.review(proto.ReviewUncommitted, "")
	head := r.git("rev-parse", "HEAD")
	if res.Base.Hash != head || res.Head == nil || res.Head.Hash != head || res.Head.Branch != "main" || res.Scope != "uncommitted" {
		t.Fatalf("base %+v head %+v", res.Base, res.Head)
	}
	want := []string{"app.go", "docs/a b.md", "fresh/empty.txt", "fresh/new.ts", "gone.txt", "logo.png", "new.txt", tab, "日本.txt"}
	if got := pathsOf(res); !slices.Equal(got, want) {
		t.Fatalf("files %q, want %q", got, want)
	}

	app := fileOf(t, res, "app.go")
	if app.Status != "modified" || app.Added != 3 || app.Deleted != 1 || app.Revision == "" || len(app.Hunks) != 1 {
		t.Fatalf("app.go %+v", app)
	}
	if h := app.Hunks[0]; h.OldStart != 1 || h.NewStart != 1 || !slices.Contains(h.Lines, "+func A() { println() }") || !slices.Contains(h.Lines, "-func A() {}") || !slices.Contains(h.Lines, "+func C() {}") {
		t.Fatalf("app.go hunk %+v", h)
	}
	if f := fileOf(t, res, "new.txt"); f.Status != "renamed" || f.OldPath != "old.txt" || f.Added != 0 || f.Deleted != 0 || len(f.Hunks) != 0 || f.Big {
		t.Fatalf("rename %+v", f)
	}
	if f := fileOf(t, res, "gone.txt"); f.Status != "deleted" || f.Deleted != 1 || len(f.Hunks) != 1 || f.Hunks[0].Lines[0] != "-bye" || f.Hunks[0].NewStart != 1 {
		t.Fatalf("deleted %+v", f)
	}
	if f := fileOf(t, res, "logo.png"); !f.Binary || len(f.Hunks) != 0 || f.Big {
		t.Fatalf("binary %+v", f)
	}
	for _, p := range []string{"docs/a b.md", "日本.txt", tab} {
		if f := fileOf(t, res, p); len(f.Hunks) != 1 || f.Added != 1 || f.Deleted != 1 || f.Big {
			t.Fatalf("%q %+v", p, f)
		}
	}
	if nw := fileOf(t, res, "fresh/new.ts"); !nw.Untracked || nw.Status != "added" || nw.Added != 2 || len(nw.Hunks) != 1 ||
		!slices.Equal(nw.Hunks[0].Lines, []string{"+export const a = 1", "+export const b = 2", `\ No newline at end of file`}) {
		t.Fatalf("untracked %+v", nw)
	}
	if f := fileOf(t, res, "fresh/empty.txt"); !f.Untracked || f.Added != 0 || len(f.Hunks) != 0 {
		t.Fatalf("empty %+v", f)
	}

	// from a folder inside the repository
	if sub, err := r.svc.GitReview(context.Background(), proto.GitReviewRequest{Cwd: filepath.Join(r.dir, "docs"), Scope: proto.ReviewUncommitted}); err != nil {
		t.Fatal(err)
	} else if got := pathsOf(sub); !slices.Equal(got, want) {
		t.Fatalf("from docs/: %q", got)
	}
	// a clean tree has nothing to review
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "Save")
	if res := r.review(proto.ReviewUncommitted, ""); len(res.Files) != 0 {
		t.Fatalf("clean tree: %q", pathsOf(res))
	}
}

func TestGitReviewHunkNumbers(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"list.txt": reviewLines(40, "line")})
	lines := strings.Split(strings.TrimSuffix(reviewLines(40, "line"), "\n"), "\n")
	// line 5 deleted, line 30 changed: two hunks; the deletion's new side starts after line 4
	edited := append(append([]string{}, lines[:4]...), lines[5:]...)
	edited[28] = "changed"
	r.write("list.txt", strings.Join(edited, "\n")+"\n")
	f := fileOf(t, r.review(proto.ReviewUncommitted, ""), "list.txt")
	if len(f.Hunks) != 2 {
		t.Fatalf("hunks %+v", f.Hunks)
	}
	if h := f.Hunks[0]; h.OldStart != 2 || h.NewStart != 2 || !slices.Contains(h.Lines, "-"+lines[4]) {
		t.Fatalf("first %+v", h)
	}
	if h := f.Hunks[1]; h.OldStart != 27 || h.NewStart != 26 || !slices.Contains(h.Lines, "+changed") {
		t.Fatalf("second %+v", h)
	}
	// a hunk that only takes lines away at the very start: the new side starts at 1
	r.write("list.txt", strings.Join(lines[3:], "\n")+"\n")
	h := fileOf(t, r.review(proto.ReviewUncommitted, ""), "list.txt").Hunks[0]
	if h.OldStart != 1 || h.NewStart != 1 || h.Lines[0] != "-"+lines[0] {
		t.Fatalf("deleted at the start %+v", h)
	}
	if hunkStart("4", "0") != 5 || hunkStart("0", "0") != 1 || hunkStart("7", "") != 7 || hunkStart("7", "3") != 7 {
		t.Fatal("hunkStart")
	}
}

func TestGitReviewBranch(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"app.go": "package app\n", "README.md": "# App\n"})
	start := r.git("rev-parse", "HEAD")
	r.git("switch", "-q", "-c", "feat/x")
	r.write("feature.go", "package app\n\nfunc F() {}\n")
	r.git("add", "feature.go")
	r.git("commit", "-q", "-m", "Add F")
	r.write("app.go", "package app\n\n// edited, not committed\n")
	// main moves on meanwhile: its commit is not the branch's change
	other := filepath.Join(filepath.Dir(r.dir), "other")
	runTestGit(t, filepath.Dir(r.dir), "clone", "-q", r.git("remote", "get-url", "origin"), other)
	if err := os.WriteFile(filepath.Join(other, "main-only.txt"), []byte("later\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, other, "add", "-A")
	runTestGit(t, other, "commit", "-q", "-m", "Main moves on")
	runTestGit(t, other, "push", "-q")
	r.git("fetch", "-q")

	res := r.review(proto.ReviewBranch, "")
	if res.Base.Ref != "origin/main" || res.Base.Hash != start || res.Base.Subject != "Start" || res.Head.Branch != "feat/x" {
		t.Fatalf("base %+v head %+v", res.Base, res.Head)
	}
	if got := pathsOf(res); !slices.Equal(got, []string{"app.go", "feature.go"}) {
		t.Fatalf("branch files %q", got)
	}
	if f := fileOf(t, res, "feature.go"); f.Status != "added" || f.Untracked || f.Added != 3 {
		t.Fatalf("committed %+v", f)
	}
	// uncommitted alone is only the edit
	if got := pathsOf(r.review(proto.ReviewUncommitted, "")); !slices.Equal(got, []string{"app.go"}) {
		t.Fatalf("uncommitted %q", got)
	}
	// since a commit: the commit's own change is not in it
	since := r.review(proto.ReviewCommit, r.git("rev-parse", "--short", "HEAD"))
	if got := pathsOf(since); !slices.Equal(got, []string{"app.go"}) || since.Base.Hash != r.git("rev-parse", "HEAD") {
		t.Fatalf("since HEAD %q %+v", got, since.Base)
	}
	if got := pathsOf(r.review(proto.ReviewCommit, start)); !slices.Equal(got, []string{"app.go", "feature.go"}) {
		t.Fatalf("since start %q", got)
	}
	// against another branch named: where the branch left it
	if res := r.review(proto.ReviewBranch, "origin/main"); res.Base.Hash != start {
		t.Fatalf("named %+v", res.Base)
	}

	// detached: the same changes, no branch
	r.git("switch", "-q", "--detach")
	res = r.review(proto.ReviewBranch, "")
	if res.Head == nil || res.Head.Branch != "" || !slices.Equal(pathsOf(res), []string{"app.go", "feature.go"}) {
		t.Fatalf("detached %+v %q", res.Head, pathsOf(res))
	}
}

func TestGitReviewDefaultBranch(t *testing.T) {
	testGitEnv(t)
	dir := t.TempDir()
	svc := New(newTestDeps(dir))
	runTestGit(t, dir, "init", "-q", "--initial-branch=trunk")
	r := &testReviewRepo{t: t, svc: svc, home: dir, dir: dir}
	r.write("a.txt", "a\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "Start")
	r.git("switch", "-q", "-c", "work")
	r.write("a.txt", "b\n")
	ctx := context.Background()
	var re *rpc.Error
	_, err := svc.GitReview(ctx, proto.GitReviewRequest{Cwd: dir, Scope: proto.ReviewBranch})
	if !errors.As(err, &re) || re.Code != proto.CodeNoDefaultBranch {
		t.Fatalf("no default branch: %v", err)
	}
	if res := r.review(proto.ReviewBranch, "trunk"); res.Base.Ref != "trunk" || len(res.Files) != 1 {
		t.Fatalf("named trunk %+v", res)
	}
	// a local main counts when there is no remote
	r.git("branch", "main", "trunk")
	if res := r.review(proto.ReviewBranch, ""); res.Base.Ref != "main" {
		t.Fatalf("local main %+v", res.Base)
	}
	// histories with nothing in common
	r.git("commit", "-q", "-am", "Work")
	r.git("switch", "-q", "--orphan", "alone")
	r.write("b.txt", "b\n")
	r.git("add", "b.txt")
	r.git("commit", "-q", "-m", "Alone")
	if _, err := svc.GitReview(ctx, proto.GitReviewRequest{Cwd: dir, Scope: proto.ReviewBranch}); !errors.As(err, &re) || re.Code != proto.CodeNoMergeBase {
		t.Fatalf("unrelated: %v", err)
	}
}

func TestGitReviewRefusals(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"a.txt": "a\n"})
	ctx := context.Background()
	for _, c := range []struct {
		req  proto.GitReviewRequest
		code string
	}{
		{proto.GitReviewRequest{Cwd: r.dir, Scope: "everything"}, proto.CodeBadScope},
		{proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewCommit}, proto.CodeBadScope},
		{proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewCommit, Base: "nope"}, proto.CodeBadBase},
		{proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewCommit, Base: "--output=/tmp/x"}, proto.CodeBadBase},
		{proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewCommit, Base: "HEAD:a.txt"}, proto.CodeBadBase},
		{proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewBranch, Base: "no-such-branch"}, proto.CodeBadBase},
		{proto.GitReviewRequest{Cwd: t.TempDir(), Scope: proto.ReviewUncommitted}, proto.CodeNotGit},
		{proto.GitReviewRequest{Cwd: filepath.Join(t.TempDir(), "removed-worktree"), Scope: proto.ReviewBranch}, proto.CodeNoFolder},
	} {
		_, err := r.svc.GitReview(ctx, c.req)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != c.code {
			t.Errorf("%+v: %v, want %s", c.req, err, c.code)
		}
	}
	if _, err := r.svc.GitReview(ctx, proto.GitReviewRequest{Cwd: r.dir, Scope: proto.ReviewUncommitted, Paths: []string{"../x"}}); err == nil {
		t.Error("a path outside the repository was taken")
	}
}

func TestGitReviewBeforeTheFirstCommit(t *testing.T) {
	testGitEnv(t)
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-q", "--initial-branch=main")
	r := &testReviewRepo{t: t, svc: New(newTestDeps(dir)), home: dir, dir: dir}
	r.write("staged.txt", "s\n")
	r.git("add", "staged.txt")
	r.write("loose.txt", "l\n")
	for _, scope := range []string{proto.ReviewUncommitted, proto.ReviewBranch} {
		res, err := r.svc.GitReview(context.Background(), proto.GitReviewRequest{Cwd: dir, Scope: scope, Base: map[string]string{"branch": "main"}[scope]})
		if scope == proto.ReviewBranch {
			// main has no commit yet: not a branch to compare with
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeBadBase {
				t.Fatalf("branch before the first commit: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !res.Base.Empty || res.Head != nil || !slices.Equal(pathsOf(res), []string{"loose.txt", "staged.txt"}) {
			t.Fatalf("%s: %+v %q", scope, res.Base, pathsOf(res))
		}
		if f := fileOf(t, res, "staged.txt"); f.Status != "added" || f.Untracked || f.Hunks[0].Lines[0] != "+s" {
			t.Fatalf("staged %+v", f)
		}
		if f := fileOf(t, res, "loose.txt"); !f.Untracked || f.Hunks[0].Lines[0] != "+l" {
			t.Fatalf("loose %+v", f)
		}
	}
}

func TestGitReviewLeavesOutGuardedFiles(t *testing.T) {
	// keys are refused wherever they are; a home's credentials folders where a home kept in Git has them
	r := newTestReviewRepo(t, map[string]string{"main.go": "package main\n", "deploy/id_ed25519": "SECRET-1\n", "keys/id_rsa": "SECRET-RSA\n"})
	r.write("main.go", "package main\n\n// edited\n")
	r.write("deploy/id_ed25519", "SECRET-2\n")
	r.git("mv", "keys/id_rsa", "keys/rsa.txt") // moved out from under its name: its diff is still the key
	r.write("new/id_ecdsa", "SECRET-NEW\n")
	res := r.review(proto.ReviewUncommitted, "")
	blob, _ := json.Marshal(res)
	if strings.Contains(string(blob), "SECRET") {
		t.Fatalf("a guarded file's content was sent: %s", blob)
	}
	for _, p := range []string{"deploy/id_ed25519", "new/id_ecdsa"} {
		if f := fileOf(t, res, p); !f.Refused || len(f.Hunks) != 0 || f.Added != 0 {
			t.Fatalf("%s %+v", p, f)
		}
	}
	if f := fileOf(t, res, "keys/rsa.txt"); !f.Refused || f.OldPath != "keys/id_rsa" {
		t.Fatalf("moved key %+v", f)
	}
	if f := fileOf(t, res, "main.go"); f.Refused || len(f.Hunks) != 1 {
		t.Fatalf("main.go %+v", f)
	}
	// asked for on its own, still refused
	alone := r.review(proto.ReviewUncommitted, "", "deploy/id_ed25519")
	if blob, _ := json.Marshal(alone); strings.Contains(string(blob), "SECRET") || len(alone.Files) != 1 || !alone.Files[0].Refused {
		t.Fatalf("alone: %s", blob)
	}

	// a home kept in Git (dotfiles)
	home := r.home
	h := &testReviewRepo{t: t, svc: r.svc, deps: r.deps, home: home, dir: home}
	h.git("init", "-q", "--initial-branch=main")
	h.write(".gitignore", "code/\nremote.git/\nseed/\n")
	h.write("notes.md", "plain\n")
	h.write(".netrc", "SECRET-NETRC\n")
	h.git("add", "-A")
	h.git("commit", "-q", "-m", "Dotfiles")
	h.write("notes.md", "plain, edited\n")
	h.write(".netrc", "SECRET-NETRC-2\n")
	h.write(".aws/credentials", "SECRET-AWS\n")
	res = h.review(proto.ReviewUncommitted, "")
	if blob, _ := json.Marshal(res); strings.Contains(string(blob), "SECRET") {
		t.Fatalf("a home's credentials were sent: %s", blob)
	}
	if !fileOf(t, res, ".netrc").Refused || !fileOf(t, res, ".aws/credentials").Refused || fileOf(t, res, "notes.md").Refused {
		t.Fatalf("home %+v", res.Files)
	}
}

func TestGitReviewBigFiles(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"big.txt": reviewLines(4000, "old"), "small.txt": "a\n", "z.txt": "z\n"})
	r.write("big.txt", reviewLines(4000, "new"))
	r.write("small.txt", "b\n")
	r.write("z.txt", "zz\n")
	r.write("huge-new.txt", reviewLines(5000, "fresh"))
	res := r.review(proto.ReviewUncommitted, "")
	if f := fileOf(t, res, "big.txt"); !f.Big || len(f.Hunks) != 0 || f.Added != 4000 || f.Deleted != 4000 {
		t.Fatalf("big %+v", f)
	}
	if f := fileOf(t, res, "huge-new.txt"); !f.Big || len(f.Hunks) != 0 || f.Added != 5000 {
		t.Fatalf("big new %+v", f)
	}
	for _, p := range []string{"small.txt", "z.txt"} {
		if f := fileOf(t, res, p); f.Big || len(f.Hunks) != 1 {
			t.Fatalf("%s %+v", p, f)
		}
	}
	// asked for on its own, it comes
	alone := r.review(proto.ReviewCommit, res.Base.Hash, "big.txt")
	if len(alone.Files) != 1 || alone.Files[0].Big || len(alone.Files[0].Hunks) == 0 {
		t.Fatalf("alone %+v", alone.Files)
	}
	if alone := r.review(proto.ReviewUncommitted, "", "huge-new.txt"); alone.Files[0].Big || len(alone.Files[0].Hunks[0].Lines) != 5000 {
		t.Fatalf("new alone %+v", alone.Files[0].Big)
	}

	// a full page: the files after it come without their hunks, to be asked for
	saved := reviewPage
	t.Cleanup(func() { reviewPage = saved })
	reviewPage = reviewBudget{left: 8, fileBytes: 1 << 20, fileLines: 1 << 20}
	r.write("big.txt", reviewLines(4000, "old"))
	res = r.review(proto.ReviewUncommitted, "")
	if f := fileOf(t, res, "small.txt"); f.Big || len(f.Hunks) != 1 {
		t.Fatalf("first on a small page %+v", f)
	}
	if f := fileOf(t, res, "z.txt"); !f.Big || len(f.Hunks) != 0 || f.Added != 1 {
		t.Fatalf("after a full page %+v", f)
	}
	if f := fileOf(t, res, "huge-new.txt"); !f.Big {
		t.Fatalf("untracked after a full page %+v", f)
	}
}

func TestGitReviewTypeChange(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"a.txt": "alpha\n", "link": "plain file\n", "z.txt": "zed\n"})
	// a file that became a symlink: the patch has two sections for it, the deletion and then the creation
	if err := os.Remove(filepath.Join(r.dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(r.dir, "link")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	r.write("z.txt", "zed changed\n")
	wantLink := [][]string{{"-plain file"}, {"+a.txt", `\ No newline at end of file`}}
	linkHunks := func(f proto.GitReviewFile) [][]string {
		var out [][]string
		for _, h := range f.Hunks {
			out = append(out, h.Lines)
		}
		return out
	}
	res := r.review(proto.ReviewUncommitted, "")
	if f := fileOf(t, res, "link"); f.Status != "type_changed" || f.Big || !slices.EqualFunc(linkHunks(f), wantLink, slices.Equal) {
		t.Fatalf("type change %+v", f)
	}
	// the file after it keeps its hunks
	if f := fileOf(t, res, "z.txt"); f.Big || len(f.Hunks) != 1 || !slices.Equal(f.Hunks[0].Lines, []string{"-zed", "+zed changed"}) {
		t.Fatalf("after a type change %+v", f)
	}
	// asked for on its own, it has both halves
	if alone := r.review(proto.ReviewUncommitted, "", "link"); len(alone.Files) != 1 || !slices.EqualFunc(linkHunks(alone.Files[0]), wantLink, slices.Equal) {
		t.Fatalf("alone %+v", alone.Files)
	}

	// both halves count against the one file's share: three lines over a share of two make it Big
	saved := reviewPage
	t.Cleanup(func() { reviewPage = saved })
	reviewPage = reviewBudget{left: 1 << 20, fileBytes: 1 << 20, fileLines: 2}
	res = r.review(proto.ReviewUncommitted, "")
	if f := fileOf(t, res, "link"); !f.Big || len(f.Hunks) != 0 {
		t.Fatalf("type change over its share %+v", f)
	}
	if f := fileOf(t, res, "z.txt"); f.Big || len(f.Hunks) != 1 {
		t.Fatalf("after a big type change %+v", f)
	}
}

func TestGitReviewGeneratedAndConflicts(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{".gitattributes": "*.pb.go linguist-generated\n", "api.pb.go": "package api\n", "a.txt": "base\n"})
	r.write("api.pb.go", "package api\n\n// regenerated\n")
	r.write("hand.go", "package api\n")
	res := r.review(proto.ReviewUncommitted, "")
	if !fileOf(t, res, "api.pb.go").Generated || fileOf(t, res, "hand.go").Generated {
		t.Fatalf("generated %+v", res.Files)
	}

	// a conflict: the file with its markers, as modified
	r.git("checkout", "-q", "--", "api.pb.go")
	r.git("switch", "-q", "-c", "side")
	r.write("a.txt", "side\n")
	r.git("commit", "-q", "-am", "Side")
	r.git("switch", "-q", "main")
	r.write("a.txt", "main\n")
	r.git("commit", "-q", "-am", "Main")
	if _, err := git(context.Background(), r.dir, "merge", "-q", "side"); err == nil {
		t.Fatal("the merge did not conflict")
	}
	res = r.review(proto.ReviewUncommitted, "")
	f := fileOf(t, res, "a.txt")
	if f.Status != "modified" || len(f.Hunks) != 1 || !slices.Contains(f.Hunks[0].Lines, "+<<<<<<< HEAD") {
		t.Fatalf("conflict %+v in %q", f, pathsOf(res))
	}
	if n := strings.Count(strings.Join(pathsOf(res), "\n"), "a.txt"); n != 1 {
		t.Fatalf("a.txt listed %d times", n)
	}
}

func TestGitReviewBranchPair(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"shared.txt": "base\n", "keep.txt": "keep\n"})
	r.git("switch", "-q", "-c", "release")
	r.write("release.txt", "from release\n")
	r.git("add", "release.txt")
	r.git("commit", "-q", "-m", "Release commit")

	r.git("switch", "-q", "-c", "feature")
	r.write("shared.txt", "feature change\n")
	r.write("feat.txt", "new feature\n")
	r.git("add", "shared.txt", "feat.txt")
	r.git("commit", "-q", "-m", "Feature commit")

	// Switch back to main and make an unrelated working-tree edit; branch pair must ignore it.
	r.git("switch", "-q", "main")
	r.write("dirty.txt", "uncommitted on main\n")

	res, err := r.svc.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd:    r.dir,
		Scope:  proto.ReviewBranch,
		Base:   "release",
		Target: "feature",
	})
	if err != nil {
		t.Fatalf("gitReview branch pair: %v", err)
	}
	if res.Base.Ref != "release" {
		t.Fatalf("base ref = %q, want release", res.Base.Ref)
	}
	if res.Target == nil || res.Target.Ref != "feature" || res.Target.Working {
		t.Fatalf("target = %+v, want feature branch target", res.Target)
	}
	wantPaths := []string{"feat.txt", "shared.txt"}
	if got := pathsOf(res); !slices.Equal(got, wantPaths) {
		t.Fatalf("paths = %v, want %v", got, wantPaths)
	}

	if _, err := r.svc.GitReview(context.Background(), proto.GitReviewRequest{
		Cwd:    r.dir,
		Scope:  proto.ReviewBranch,
		Base:   "release",
		Target: "no-such-branch",
	}); err == nil {
		t.Fatal("expected error for unknown target branch")
	}
}

func TestGitReviewLiveCarry(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"z-tracked.txt": "before\n"})
	r.write("a-carry.txt", "original\n")
	r.git("add", "a-carry.txt")
	base := r.git("commit-tree", r.git("write-tree"), "-p", "HEAD", "-m", "Checkpoint")
	r.git("reset", "-q", "HEAD", "--", "a-carry.txt")
	r.deps.checkpointRefs = func(context.Context, string, string) ([]CheckpointRef, error) {
		return []CheckpointRef{NewCheckpointRef("checkpoint", base, 1)}, nil
	}
	r.write("z-tracked.txt", "after\n")
	for _, body := range []string{"original", "edited"} {
		t.Run(body, func(t *testing.T) {
			r.write("a-carry.txt", body+"\n")
			res, err := r.svc.GitReview(context.Background(), proto.GitReviewRequest{
				Cwd: r.dir, Scope: proto.ReviewTurn, Session: "session", Base: base, Live: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if body == "original" {
				if slices.Contains(pathsOf(res), "a-carry.txt") {
					t.Fatal("unchanged checkpoint file included")
				}
			} else if f := fileOf(t, res, "a-carry.txt"); !f.Untracked || len(f.Hunks) != 1 || !slices.Contains(f.Hunks[0].Lines, "+edited") {
				t.Fatalf("carry %+v", f)
			}
			if z := fileOf(t, res, "z-tracked.txt"); z.Big || len(z.Hunks) != 1 || !slices.Contains(z.Hunks[0].Lines, "+after") {
				t.Fatalf("tracked %+v", z)
			}
		})
	}
}

func TestGitReviewPatchOrder(t *testing.T) {
	files := map[string]string{"notes b/x.txt": "old\n", "x.txt": "old\n", "z.txt": "old\n"}
	r := newTestReviewRepo(t, files)
	for path := range files {
		r.write(path, path+"\n")
	}
	r.write(".git/order", "z.txt\nx.txt\n")
	r.git("config", "diff.orderFile", ".git/order")
	res := r.review(proto.ReviewUncommitted, "")
	for path := range files {
		if f := fileOf(t, res, path); f.Big || len(f.Hunks) != 1 || !slices.Contains(f.Hunks[0].Lines, "+"+path) {
			t.Errorf("%s %+v", path, f)
		}
	}
	defer func(saved reviewBudget) { reviewPage = saved }(reviewPage)
	reviewPage.left = len("-old\n+z.txt\n-old\n")
	res = r.review(proto.ReviewUncommitted, "")
	if z := fileOf(t, res, "z.txt"); z.Big || len(z.Hunks) != 1 {
		t.Errorf("first section %+v", z)
	}
	for _, path := range []string{"x.txt", "notes b/x.txt"} {
		if f := fileOf(t, res, path); !f.Big || len(f.Hunks) != 0 {
			t.Errorf("partial or unread section %+v", f)
		}
	}
}

func TestGitReviewUnexpectedSection(t *testing.T) {
	r := newTestReviewRepo(t, map[string]string{"notes b/x.txt": "old\n", "x.txt": "old\n"})
	r.write("notes b/x.txt", "unexpected\n")
	r.write("x.txt", "expected\n")
	files := []proto.GitReviewFile{{Path: "x.txt", Added: 1, Deleted: 1}}
	page := reviewPage
	if err := r.svc.reviewHunks(context.Background(), r.dir, "HEAD", "", nil, nil, files, &page); err != nil {
		t.Fatal(err)
	}
	if f := files[0]; f.Big || len(f.Hunks) != 1 || !slices.Contains(f.Hunks[0].Lines, "+expected") {
		t.Fatalf("wrong section %+v", f)
	}
}

func TestGitReviewCollidingRenameHeaders(t *testing.T) {
	// Two renames (old -> notes b/x.txt, old b/notes -> x.txt) share the exact Git header
	// "diff --git a/old b/notes b/x.txt"; likewise binary renames and a rename colliding with an in-place edit.
	r := newTestReviewRepo(t, map[string]string{
		"old":         reviewLines(10, "alpha"),
		"old b/notes": reviewLines(10, "beta"),
		"a b/c":       "before-inplace\n",
		"a":           reviewLines(10, "gamma"),
		"bin":         "\x89PNG\x00\x01" + strings.Repeat("A", 64),
		"bin b/sub":   "\x89PNG\x00\x02" + strings.Repeat("B", 64),
	})
	if err := os.Remove(filepath.Join(r.dir, "old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(r.dir, "old b", "notes")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(r.dir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(r.dir, "bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(r.dir, "bin b", "sub")); err != nil {
		t.Fatal(err)
	}
	r.write("notes b/x.txt", reviewLines(10, "alpha")+"first-rename\n")
	r.write("x.txt", reviewLines(10, "beta")+"second-rename\n")
	r.write("a b/c", "after-inplace\n")
	r.write("c b/a b/c", reviewLines(10, "gamma")+"rename-over-edit-header\n")
	r.write("sub b/img.png", "\x89PNG\x00\x01"+strings.Repeat("A", 64)+"X")
	r.write("img.png", "\x89PNG\x00\x02"+strings.Repeat("B", 64)+"Y")
	r.git("add", "-A")

	res := r.review(proto.ReviewUncommitted, "")
	checkText := func(path, wantLine string) {
		t.Helper()
		f := fileOf(t, res, path)
		if f.Big || len(f.Hunks) != 1 || !slices.Contains(f.Hunks[0].Lines, wantLine) {
			t.Errorf("%s: got %+v, want single hunk containing %q", path, f, wantLine)
		}
		if f.Revision == "" {
			t.Errorf("%s: missing revision on resolved section", path)
		}
	}
	checkText("notes b/x.txt", "+first-rename")
	checkText("x.txt", "+second-rename")
	checkText("a b/c", "+after-inplace")
	checkText("c b/a b/c", "+rename-over-edit-header")
	for _, binPath := range []string{"sub b/img.png", "img.png"} {
		f := fileOf(t, res, binPath)
		if !f.Binary || f.Revision == "" {
			t.Errorf("%s: got Binary=%v Revision=%q, want Binary=true and non-empty Revision", binPath, f.Binary, f.Revision)
		}
	}
}

// lineStreamReader yields one line per Read call so bufio.Reader cannot read ahead past a stop boundary.
type lineStreamReader struct {
	lines []string
	idx   int
	off   int
}

func (r *lineStreamReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.lines) {
		return 0, io.EOF
	}
	cur := r.lines[r.idx]
	n := copy(p, cur[r.off:])
	r.off += n
	if r.off >= len(cur) {
		r.idx++
		r.off = 0
	}
	return n, nil
}

func TestParseReviewPatchStopsAfterAllOrderFilesSeen(t *testing.T) {
	t.Run("stops_at_first_unlisted_header", func(t *testing.T) {
		lines := []string{
			"diff --git a/a.txt b/a.txt\n",
			"index 1111111..aaaaaaa 100644\n",
			"--- a/a.txt\n",
			"+++ b/a.txt\n",
			"@@ -1 +1 @@\n",
			"-old-a\n",
			"+new-a\n",
			"diff --git a/unlisted.txt b/unlisted.txt\n",
			"index 2222222..bbbbbbb 100644\n",
			"--- a/unlisted.txt\n",
			"+++ b/unlisted.txt\n",
			"@@ -1 +1 @@\n",
			"-should-never-read\n",
			"+should-never-read\n",
		}
		files := []proto.GitReviewFile{{Path: "a.txt", Status: "modified", Added: 1, Deleted: 1}}
		sr := &lineStreamReader{lines: lines}
		page := reviewPage
		parseReviewPatch(sr, []*proto.GitReviewFile{&files[0]}, &page)
		if files[0].Big || files[0].Revision != "aaaaaaa" || len(files[0].Hunks) != 1 || !slices.Contains(files[0].Hunks[0].Lines, "+new-a") {
			t.Fatalf("listed file mismatch: %+v", files[0])
		}
		if sr.idx != 8 {
			t.Fatalf("read %d lines, want 8 (stopped immediately at first unlisted diff header)", sr.idx)
		}
	})

	t.Run("reads_both_type_changed_sections_before_stopping", func(t *testing.T) {
		lines := []string{
			"diff --git a/tc b/x b/tc b/x\n",
			"deleted file mode 100644\n",
			"index 1111111..0000000\n",
			"--- a/tc b/x\t\n",
			"+++ /dev/null\n",
			"@@ -1 +0,0 @@\n",
			"-old-regular\n",
			"diff --git a/tc b/x b/tc b/x\n",
			"new file mode 120000\n",
			"index 0000000..ccccccc\n",
			"--- /dev/null\n",
			"+++ b/tc b/x\t\n",
			"@@ -0,0 +1 @@\n",
			"+link-target\n",
			"diff --git a/tc b/x b/tc b/x\n",
			"similarity index 90%\n",
			"rename from tc\n",
			"rename to x b/tc b/x\n",
			"@@ -1 +1 @@\n",
			"-unlisted-body\n",
		}
		files := []proto.GitReviewFile{{Path: "tc b/x", Status: "type_changed", Added: 1, Deleted: 1}}
		sr := &lineStreamReader{lines: lines}
		page := reviewPage
		parseReviewPatch(sr, []*proto.GitReviewFile{&files[0]}, &page)
		if files[0].Big || files[0].Revision != "ccccccc" || len(files[0].Hunks) != 2 {
			t.Fatalf("type_changed file mismatch: %+v", files[0])
		}
		if !slices.Contains(files[0].Hunks[0].Lines, "-old-regular") || !slices.Contains(files[0].Hunks[1].Lines, "+link-target") {
			t.Fatalf("unexpected type_changed hunks: %+v", files[0].Hunks)
		}
		if sr.idx != 15 {
			t.Fatalf("read %d lines, want 15 (stopped right at 3rd header after both type_changed halves)", sr.idx)
		}
	})

	t.Run("stops_after_mode_only_ambiguous_file", func(t *testing.T) {
		lines := []string{
			"diff --git a/m b/x b/m b/x\n",
			"old mode 100644\n",
			"new mode 100755\n",
			"diff --git a/unlisted b/unlisted\n",
			"index 1111111..2222222 100644\n",
		}
		files := []proto.GitReviewFile{{Path: "m b/x", Status: "modified"}}
		sr := &lineStreamReader{lines: lines}
		page := reviewPage
		parseReviewPatch(sr, []*proto.GitReviewFile{&files[0]}, &page)
		if sr.idx != 4 {
			t.Fatalf("read %d lines, want 4 (stopped at unlisted header after mode-only file)", sr.idx)
		}
	})
}

func TestParseReviewPatchDisambiguation(t *testing.T) {
	t.Run("unlisted_colliding_header_cannot_hijack_single_listed_file", func(t *testing.T) {
		patch := strings.Join([]string{
			"diff --git a/old b/notes b/x.txt",
			"similarity index 80%",
			"rename from old b/notes",
			"rename to x.txt",
			"index 1111111..2222222 100644",
			"--- a/old b/notes\t",
			"+++ b/x.txt",
			"@@ -1 +1 @@",
			"-unlisted-old",
			"+unlisted-new",
			"diff --git a/old b/notes b/x.txt",
			"similarity index 80%",
			"rename from old",
			"rename to notes b/x.txt",
			"index 3333333..4444444 100644",
			"--- a/old",
			"+++ b/notes b/x.txt\t",
			"@@ -1 +1 @@",
			"-listed-old",
			"+listed-new",
			"",
		}, "\n")
		files := []proto.GitReviewFile{{Path: "notes b/x.txt", OldPath: "old", Status: "renamed", Added: 1, Deleted: 1}}
		page := reviewPage
		parseReviewPatch(strings.NewReader(patch), []*proto.GitReviewFile{&files[0]}, &page)
		if files[0].Big || files[0].Revision != "4444444" || len(files[0].Hunks) != 1 || !slices.Contains(files[0].Hunks[0].Lines, "+listed-new") {
			t.Fatalf("listed file got wrong data: %+v", files[0])
		}
	})

	t.Run("three_way_collision_with_unlisted_middle_section", func(t *testing.T) {
		patch := strings.Join([]string{
			"diff --git a/old b/notes b/x b/y",
			"similarity index 80%",
			"rename from old",
			"rename to notes b/x b/y",
			"index 1111111..aaaaaaa 100644",
			"--- a/old",
			"+++ b/notes b/x b/y\t",
			"@@ -1 +1 @@",
			"-a",
			"+first",
			"diff --git a/old b/notes b/x b/y",
			"similarity index 80%",
			"rename from old b/notes b/x",
			"rename to y",
			"index 2222222..bbbbbbb 100644",
			"--- a/old b/notes b/x\t",
			"+++ b/y",
			"@@ -1 +1 @@",
			"-b",
			"+intruder",
			"diff --git a/old b/notes b/x b/y",
			"similarity index 80%",
			"rename from old b/notes",
			"rename to x b/y",
			"index 3333333..ccccccc 100644",
			"--- a/old b/notes\t",
			"+++ b/x b/y\t",
			"@@ -1 +1 @@",
			"-c",
			"+second",
			"",
		}, "\n")
		files := []proto.GitReviewFile{
			{Path: "notes b/x b/y", OldPath: "old", Status: "renamed", Added: 1, Deleted: 1},
			{Path: "x b/y", OldPath: "old b/notes", Status: "renamed", Added: 1, Deleted: 1},
		}
		page := reviewPage
		parseReviewPatch(strings.NewReader(patch), []*proto.GitReviewFile{&files[0], &files[1]}, &page)
		if files[0].Revision != "aaaaaaa" || len(files[0].Hunks) != 1 || !slices.Contains(files[0].Hunks[0].Lines, "+first") {
			t.Fatalf("first file mismatch: %+v", files[0])
		}
		if files[1].Revision != "ccccccc" || len(files[1].Hunks) != 1 || !slices.Contains(files[1].Hunks[0].Lines, "+second") {
			t.Fatalf("second file mismatch: %+v", files[1])
		}
	})

	t.Run("unresolved_collision_falls_back_to_big_without_misassignment", func(t *testing.T) {
		patch := strings.Join([]string{
			"diff --git a/old b/notes b/x.txt",
			"@@ -1 +1 @@",
			"-ambiguous",
			"+ambiguous",
			"",
		}, "\n")
		files := []proto.GitReviewFile{
			{Path: "notes b/x.txt", OldPath: "old", Status: "renamed", Added: 1, Deleted: 1},
			{Path: "x.txt", OldPath: "old b/notes", Status: "renamed", Added: 1, Deleted: 1},
		}
		page := reviewPage
		parseReviewPatch(strings.NewReader(patch), []*proto.GitReviewFile{&files[0], &files[1]}, &page)
		for i, f := range files {
			if !f.Big || len(f.Hunks) != 0 {
				t.Fatalf("file %d should stay Big without hunks, got %+v", i, f)
			}
		}
	})

	t.Run("type_changed_colliding_with_rename", func(t *testing.T) {
		patch := strings.Join([]string{
			"diff --git a/tc b/x b/tc b/x",
			"deleted file mode 100644",
			"index 1111111..0000000",
			"--- a/tc b/x\t",
			"+++ /dev/null",
			"@@ -1 +0,0 @@",
			"-old-file",
			"diff --git a/tc b/x b/tc b/x",
			"new file mode 120000",
			"index 0000000..2222222",
			"--- /dev/null",
			"+++ b/tc b/x\t",
			"@@ -0,0 +1 @@",
			"+new-link",
			"diff --git a/tc b/x b/tc b/x",
			"similarity index 80%",
			"rename from tc",
			"rename to x b/tc b/x",
			"index 3333333..4444444 100644",
			"--- a/tc",
			"+++ b/x b/tc b/x\t",
			"@@ -1 +1 @@",
			"-old-ren",
			"+new-ren",
			"",
		}, "\n")
		files := []proto.GitReviewFile{
			{Path: "tc b/x", Status: "type_changed", Added: 1, Deleted: 1},
			{Path: "x b/tc b/x", OldPath: "tc", Status: "renamed", Added: 1, Deleted: 1},
		}
		page := reviewPage
		parseReviewPatch(strings.NewReader(patch), []*proto.GitReviewFile{&files[0], &files[1]}, &page)
		if files[0].Revision != "2222222" || len(files[0].Hunks) != 2 {
			t.Fatalf("type_changed mismatch: %+v", files[0])
		}
		if files[1].Revision != "4444444" || len(files[1].Hunks) != 1 || !slices.Contains(files[1].Hunks[0].Lines, "+new-ren") {
			t.Fatalf("colliding rename mismatch: %+v", files[1])
		}
	})

	t.Run("type_changed_deleted_before_patch_followed_by_colliding_rename", func(t *testing.T) {
		// If a listed type_changed file becomes a plain deletion before git diff runs, its single deletion section
		// can be followed immediately by a colliding rename sharing the exact same diff --git header.
		patch := strings.Join([]string{
			"diff --git a/tc b/x b/tc b/x",
			"deleted file mode 100644",
			"index 1111111..0000000",
			"--- a/tc b/x\t",
			"+++ /dev/null",
			"@@ -1 +0,0 @@",
			"-old-file",
			"diff --git a/tc b/x b/tc b/x",
			"similarity index 80%",
			"rename from tc",
			"rename to x b/tc b/x",
			"index 3333333..4444444 100644",
			"--- a/tc",
			"+++ b/x b/tc b/x\t",
			"@@ -1 +1 @@",
			"-old-ren",
			"+new-ren",
			"",
		}, "\n")
		files := []proto.GitReviewFile{
			{Path: "tc b/x", Status: "type_changed", Added: 0, Deleted: 1},
			{Path: "x b/tc b/x", OldPath: "tc", Status: "renamed", Added: 1, Deleted: 1},
		}
		page := reviewPage
		parseReviewPatch(strings.NewReader(patch), []*proto.GitReviewFile{&files[0], &files[1]}, &page)
		if files[0].Revision != "" || len(files[0].Hunks) != 1 || !slices.Equal(files[0].Hunks[0].Lines, []string{"-old-file"}) {
			t.Fatalf("deleted type_changed should keep only its deletion hunk, got %+v", files[0])
		}
		if files[1].Big || files[1].Revision != "4444444" || len(files[1].Hunks) != 1 || !slices.Contains(files[1].Hunks[0].Lines, "+new-ren") {
			t.Fatalf("colliding rename should not be consumed as type_changed continuation, got %+v", files[1])
		}
	})

	t.Run("type_changed_deleted_followed_by_unlisted_colliding_rename_stops_early", func(t *testing.T) {
		lines := []string{
			"diff --git a/tc b/x b/tc b/x\n",
			"deleted file mode 100644\n",
			"index 1111111..0000000\n",
			"--- a/tc b/x\t\n",
			"+++ /dev/null\n",
			"@@ -1 +0,0 @@\n",
			"-old-file\n",
			"diff --git a/tc b/x b/tc b/x\n",
			"similarity index 80%\n",
			"rename from tc\n",
			"rename to x b/tc b/x\n",
			"index 3333333..4444444 100644\n",
			"--- a/tc\n",
			"+++ b/x b/tc b/x\t\n",
			"@@ -1 +1 @@\n",
			"-should-never-read\n",
			"+should-never-read\n",
		}
		files := []proto.GitReviewFile{{Path: "tc b/x", Status: "type_changed", Added: 0, Deleted: 1}}
		sr := &lineStreamReader{lines: lines}
		page := reviewPage
		parseReviewPatch(sr, []*proto.GitReviewFile{&files[0]}, &page)
		if files[0].Revision != "" || len(files[0].Hunks) != 1 || !slices.Equal(files[0].Hunks[0].Lines, []string{"-old-file"}) {
			t.Fatalf("deleted type_changed got polluted by unlisted colliding rename: %+v", files[0])
		}
		if sr.idx != 10 {
			t.Fatalf("read %d lines, want 10 (stopped on rename from after rejecting continuation)", sr.idx)
		}
	})

	t.Run("rename_as_addition_colliding_with_rename", func(t *testing.T) {
		patch := strings.Join([]string{
			"diff --git a/a b/c b/a b/c",
			"new file mode 100644",
			"index 0000000..aaaaaaa",
			"--- /dev/null",
			"+++ b/a b/c\t",
			"@@ -0,0 +1 @@",
			"+as-addition",
			"diff --git a/a b/c b/a b/c",
			"similarity index 80%",
			"rename from a",
			"rename to c b/a b/c",
			"index 1111111..bbbbbbb 100644",
			"--- a/a",
			"+++ b/c b/a b/c\t",
			"@@ -1 +1 @@",
			"-old",
			"+as-rename",
			"",
		}, "\n")
		files := []proto.GitReviewFile{
			{Path: "a b/c", OldPath: "excluded-old", Status: "renamed", Added: 1, Deleted: 0},
			{Path: "c b/a b/c", OldPath: "a", Status: "renamed", Added: 1, Deleted: 1},
		}
		page := reviewPage
		parseReviewPatch(strings.NewReader(patch), []*proto.GitReviewFile{&files[0], &files[1]}, &page)
		if files[0].Revision != "aaaaaaa" || len(files[0].Hunks) != 1 || !slices.Contains(files[0].Hunks[0].Lines, "+as-addition") {
			t.Fatalf("rename-as-add mismatch: %+v", files[0])
		}
		if files[1].Revision != "bbbbbbb" || len(files[1].Hunks) != 1 || !slices.Contains(files[1].Hunks[0].Lines, "+as-rename") {
			t.Fatalf("colliding rename mismatch: %+v", files[1])
		}
	})
}

func TestRapidParseReviewPatchCollisionsAndEarlyStop(t *testing.T) {
	type patchItem struct {
		file    proto.GitReviewFile
		listed  bool
		rev     string
		marker  string
		section []string
	}
	suffixTab := func(p string) string {
		if strings.Contains(p, " ") {
			return "\t"
		}
		return ""
	}
	rapid.Check(t, func(rt *rapid.T) {
		nGroups := rapid.IntRange(1, 3).Draw(rt, "groups")
		var items []patchItem
		for g := 0; g < nGroups; g++ {
			pfx := fmt.Sprintf("g%d", g)
			// Build a 3-way colliding header: "diff --git a/<pfx> b/mid b/tail b/end"
			// plus an optional in-place colliding file "<pfx> b/mid" vs rename "<pfx> -> mid b/<pfx> b/mid".
			rev1 := fmt.Sprintf("%07x", g*10+1)
			rev2 := fmt.Sprintf("%07x", g*10+2)
			rev3 := fmt.Sprintf("%07x", g*10+3)
			rev4 := fmt.Sprintf("%07x", g*10+4)
			bin1 := rapid.Bool().Draw(rt, fmt.Sprintf("bin_%d", g))
			tcKind := rapid.Bool().Draw(rt, fmt.Sprintf("tc_%d", g))

			makeRename := func(oldP, newP, rev, mark string, binary, listed bool) patchItem {
				f := proto.GitReviewFile{Path: newP, OldPath: oldP, Status: "renamed", Binary: binary}
				hdr := diffHeaderLine(oldP, newP)
				lines := []string{
					hdr + "\n",
					"similarity index 80%\n",
					"rename from " + diffHeaderPart("", oldP) + "\n",
					"rename to " + diffHeaderPart("", newP) + "\n",
					fmt.Sprintf("index 1000000..%s 100644\n", rev),
				}
				if binary {
					lines = append(lines, fmt.Sprintf("Binary files %s and %s differ\n", diffHeaderPart("a/", oldP), diffHeaderPart("b/", newP)))
				} else {
					f.Added, f.Deleted = 1, 1
					lines = append(lines,
						"--- "+diffHeaderPart("a/", oldP)+suffixTab(oldP)+"\n",
						"+++ "+diffHeaderPart("b/", newP)+suffixTab(newP)+"\n",
						"@@ -1 +1 @@\n",
						"-old-"+mark+"\n",
						"+"+mark+"\n",
					)
				}
				return patchItem{file: f, listed: listed, rev: rev, marker: "+" + mark, section: lines}
			}

			items = append(items,
				makeRename(pfx, fmt.Sprintf("mid_%d b/tail_%d b/end_%d", g, g, g), rev1, pfx+"-r1", bin1, true),
				makeRename(fmt.Sprintf("%s b/mid_%d", pfx, g), fmt.Sprintf("tail_%d b/end_%d", g, g), rev2, pfx+"-r2", false, true),
				// 3rd colliding rename is unlisted (e.g., truncated past maxReviewFiles).
				makeRename(fmt.Sprintf("%s b/mid_%d b/tail_%d", pfx, g, g), fmt.Sprintf("end_%d", g), rev3, pfx+"-unlisted", false, false),
			)

			// In-place file (modified or 2-section type_changed) colliding with rename "<pfx> -> mid_<g> b/<pfx> b/mid_<g>".
			inPlacePath := fmt.Sprintf("%s b/mid_%d", pfx, g)
			if tcKind {
				f := proto.GitReviewFile{Path: inPlacePath, Status: "type_changed", Added: 1, Deleted: 1}
				hdr := diffHeaderLine("", inPlacePath)
				lines := []string{
					hdr + "\n",
					"deleted file mode 100644\n",
					"index 1000000..0000000\n",
					"--- " + diffHeaderPart("a/", inPlacePath) + "\t\n",
					"+++ /dev/null\n",
					"@@ -1 +0,0 @@\n",
					"-del-" + pfx + "\n",
					hdr + "\n",
					"new file mode 120000\n",
					fmt.Sprintf("index 0000000..%s\n", rev4),
					"--- /dev/null\n",
					"+++ " + diffHeaderPart("b/", inPlacePath) + "\t\n",
					"@@ -0,0 +1 @@\n",
					"+" + pfx + "-tc\n",
				}
				items = append(items, patchItem{file: f, listed: true, rev: rev4, marker: "+" + pfx + "-tc", section: lines})
			} else {
				f := proto.GitReviewFile{Path: inPlacePath, Status: "modified", Added: 1, Deleted: 1}
				hdr := diffHeaderLine("", inPlacePath)
				lines := []string{
					hdr + "\n",
					fmt.Sprintf("index 1000000..%s 100644\n", rev4),
					"--- " + diffHeaderPart("a/", inPlacePath) + "\t\n",
					"+++ " + diffHeaderPart("b/", inPlacePath) + "\t\n",
					"@@ -1 +1 @@\n",
					"-old-" + pfx + "\n",
					"+" + pfx + "-mod\n",
				}
				items = append(items, patchItem{file: f, listed: true, rev: rev4, marker: "+" + pfx + "-mod", section: lines})
			}
			items = append(items, makeRename(pfx, fmt.Sprintf("mid_%d b/%s b/mid_%d", g, pfx, g), fmt.Sprintf("%07x", g*10+5), pfx+"-col", false, true))
		}

		// Permute all sections arbitrarily.
		perm := rapid.Permutation(items).Draw(rt, "perm")
		var stream []string
		lastListedEnd := 0
		for _, it := range perm {
			stream = append(stream, it.section...)
			if it.listed {
				lastListedEnd = len(stream)
			}
		}
		// Append a trailing unlisted section whose body must never be read.
		stream = append(stream,
			"diff --git a/trailing-unlisted b/trailing-unlisted\n",
			"index 9999999..8888888 100644\n",
			"--- a/trailing-unlisted\n",
			"+++ b/trailing-unlisted\n",
			"@@ -1 +1 @@\n",
			"-must-not-read\n",
			"+must-not-read\n",
		)

		var files []proto.GitReviewFile
		var want []patchItem
		for _, it := range items {
			if it.listed {
				files = append(files, it.file)
				want = append(want, it)
			}
		}
		order := make([]*proto.GitReviewFile, len(files))
		for i := range files {
			order[i] = &files[i]
		}
		sr := &lineStreamReader{lines: stream}
		page := reviewPage
		parseReviewPatch(sr, order, &page)

		for i, w := range want {
			got := files[i]
			if got.Revision != w.rev {
				rt.Fatalf("file %q (%s): revision=%q want %q", got.Path, got.OldPath, got.Revision, w.rev)
			}
			if w.file.Binary {
				if !got.Binary {
					rt.Fatalf("binary file %q lost Binary flag", got.Path)
				}
				continue
			}
			if got.Big {
				rt.Fatalf("file %q unexpectedly marked Big", got.Path)
			}
			found := false
			for _, h := range got.Hunks {
				if slices.Contains(h.Lines, w.marker) {
					found = true
				}
			}
			if !found {
				rt.Fatalf("file %q (%s) missing expected marker %q in hunks %+v", got.Path, got.OldPath, w.marker, got.Hunks)
			}
		}
		// Must stop right on the first non-continuation diff header after the last listed section.
		if sr.idx != lastListedEnd+1 {
			rt.Fatalf("read %d lines, want %d (stopped at first unlisted header after last listed section)", sr.idx, lastListedEnd+1)
		}
	})
}
