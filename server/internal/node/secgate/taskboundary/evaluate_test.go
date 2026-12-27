package taskboundary_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/proto"
)

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEvaluateInactiveConstraintsAllowsAll(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, bc := range []*proto.BoundaryConstraints{nil, {}} {
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, "Write", "", mustJSON(t, map[string]any{"file_path": filepath.Join(cwd, "a.go")}), nil, nil)
		if dec.Denied() {
			t.Fatalf("inactive constraints denied Write: %s", dec.Reason())
		}
		decBash := taskboundary.Evaluate(bc, home, cwd, cwd, "Bash", "", mustJSON(t, map[string]any{"command": "git push origin main"}), nil, nil)
		if decBash.Denied() {
			t.Fatalf("inactive constraints denied Bash: %s", decBash.Reason())
		}
	}
}

func TestEvaluateNoFileWritesEnforced(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	bc := &proto.BoundaryConstraints{NoFileWrites: true}

	for _, tool := range []string{"Write", "Edit", "MultiEdit", "NotebookEdit", "write_file", "edit_file", "apply_patch"} {
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, tool, "", mustJSON(t, map[string]any{"file_path": filepath.Join(cwd, "a.go")}), nil, nil)
		if !dec.Denied() || dec.Code() != "no_file_writes" {
			t.Fatalf("tool %s: got denied=%v code=%q, want denied/no_file_writes", tool, dec.Denied(), dec.Code())
		}
	}
	for _, cmd := range []string{"echo hi > a.txt", "touch a.txt", "rm -f a.txt", "git commit -m x", "sed -i 's/a/b/' a.txt", `if then; "unclosed`} {
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if !dec.Denied() || dec.Code() != "no_file_writes" {
			t.Fatalf("bash %q: got denied=%v code=%q, want denied/no_file_writes", cmd, dec.Denied(), dec.Code())
		}
	}
	if dec := taskboundary.Evaluate(bc, home, cwd, cwd, "PowerShell", "", mustJSON(t, map[string]any{"command": "Get-Location"}), nil, nil); !dec.Denied() {
		t.Fatal("PowerShell must fail closed under no_file_writes")
	}

	// Legitimate read operations pass.
	for _, tool := range []string{"Read", "Glob", "Grep", "mcp__persona__report_to_supervisor"} {
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, tool, "", mustJSON(t, map[string]any{"file_path": filepath.Join(cwd, "a.go")}), nil, nil)
		if dec.Denied() {
			t.Fatalf("read tool %s unexpectedly denied: %s", tool, dec.Reason())
		}
	}
	for _, cmd := range []string{"git status", "git diff", "ls -la"} {
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if dec.Denied() {
			t.Fatalf("readonly bash %q unexpectedly denied: %s", cmd, dec.Reason())
		}
	}
}

func TestEvaluateWritableRootsAndSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink test")
	}
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	secret := filepath.Join(home, "secret")
	for _, dir := range []string{allowed, secret} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	secretFile := filepath.Join(secret, "token.txt")
	if err := os.WriteFile(secretFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(allowed, "escape_dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretFile, filepath.Join(allowed, "escape_file")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(secret, "new_secret.txt"), filepath.Join(allowed, "dangling_escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(secretFile, filepath.Join(allowed, "hardlink_secret")); err != nil {
		t.Fatal(err)
	}

	bc := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}

	// Allowed in-root writes.
	if dec := taskboundary.Evaluate(bc, home, repo, repo, "Write", "", mustJSON(t, map[string]any{"file_path": filepath.Join(allowed, "ok.go")}), nil, nil); dec.Denied() {
		t.Fatalf("in-root Write denied: %s", dec.Reason())
	}
	if dec := taskboundary.Evaluate(bc, home, repo, allowed, "Edit", "", mustJSON(t, map[string]any{"file_path": "nested/ok.go"}), nil, nil); dec.Denied() {
		t.Fatalf("relative in-root Edit denied: %s", dec.Reason())
	}
	if dec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", mustJSON(t, map[string]any{"command": "echo ok > " + filepath.Join(allowed, "out.txt")}), nil, nil); dec.Denied() {
		t.Fatalf("in-root Bash redirect denied: %s", dec.Reason())
	}
	if dec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", mustJSON(t, map[string]any{"command": "git status"}), nil, nil); dec.Denied() {
		t.Fatalf("readonly Bash denied under writable_roots: %s", dec.Reason())
	}

	// Out-of-bounds and symlink/hardlink escape writes must be denied.
	deniedPaths := []struct {
		name string
		path string
	}{
		{"outside_abs", filepath.Join(secret, "pwn.txt")},
		{"sibling_traversal", filepath.Join(allowed, "..", "outside.go")},
		{"existing_file_symlink", filepath.Join(allowed, "escape_file")},
		{"dir_symlink_child", filepath.Join(allowed, "escape_dir", "pwn.txt")},
		{"dangling_symlink", filepath.Join(allowed, "dangling_escape")},
		{"hardlink_escape", filepath.Join(allowed, "hardlink_secret")},
	}
	for _, tc := range deniedPaths {
		t.Run("write_"+tc.name, func(t *testing.T) {
			dec := taskboundary.Evaluate(bc, home, repo, repo, "Write", "", mustJSON(t, map[string]any{"file_path": tc.path}), nil, nil)
			if !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("Write(%q): got denied=%v code=%q, want denied/writable_roots", tc.path, dec.Denied(), dec.Code())
			}
		})
	}

	// Shell escapes must be denied.
	deniedShell := []string{
		"echo pwn > " + filepath.Join(secret, "pwn.txt"),
		"echo pwn > " + filepath.Join(allowed, "dangling_escape"),
		"echo pwn > " + filepath.Join(allowed, "escape_dir", "pwn.txt"),
		"cd " + secret + " && touch pwn.txt",
		"OUT=" + secret + "/pwn.txt; echo pwn > \"$OUT\"",
		"bash -c 'echo pwn > " + filepath.Join(secret, "pwn.txt") + "'",
		"ln -s " + secret + " " + filepath.Join(allowed, "newlink"),
	}
	for _, cmd := range deniedShell {
		dec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if !dec.Denied() || dec.Code() != "writable_roots" {
			t.Fatalf("Bash(%q): got denied=%v code=%q, want denied/writable_roots", cmd, dec.Denied(), dec.Code())
		}
	}
}

func TestEvaluateNoGitPushMergeEnforced(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	bc := &proto.BoundaryConstraints{NoGitPushMerge: true}

	denied := []string{
		"git push origin main",
		"git -C /tmp/repo push --force",
		"/usr/bin/git push",
		"git merge feature",
		"git -C /tmp/repo merge --no-ff dev",
		"git -c alias.p=push p origin main",
		"gh pr merge 123",
		"ghx pr merge 123 --repo nwverse/persona",
		"gh api -X PUT repos/o/r/pulls/123/merge",
		"ghx api -XPUT /repos/o/r/pulls/123/merge",
		"gh api --method=PUT repos/o/r/pulls/123/merge",
		"gh api repos/o/r/pulls/123/merge -f merge_method=squash",
		"gh api -X PUT repos/o/r/pulls/123/update-branch",
		"ghx api -XPUT /repos/o/r/pulls/123/update-branch",
		"gh api repos/o/r/pulls/123/update-branch -f expected_head_sha=abc",
		"gh api -X PUT repos/o/r/pulls/123/update-branch?foo=bar",
		"gh api -X POST repos/o/r/pulls/123/update",
		"gh pr update-branch 123",
		"ghx pr update-branch --repo nwverse/persona",
		"gh api repos/o/r/merges -f base=main -f head=feat",
		"gh api -X PATCH repos/o/r/git/refs/heads/main -f sha=abc",
		"glab api -X PUT projects/1/merge_requests/5/merge",
		`gh api graphql -f query='mutation { mergePullRequest(input:{pullRequestId:"1"}) { clientMutationId } }'`,
		"echo ok && git push origin HEAD",
		"bash -c 'git push origin main'",
		"eval 'git merge main'",
		"env -S 'git push origin main'",
		`CMD=push; git "$CMD" origin main`,
		`git "$UNKNOWN_SUBCMD" origin main`,
		`if then; git push "unclosed`,
	}
	for _, cmd := range denied {
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if !dec.Denied() || dec.Code() != "no_git_push_merge" {
			t.Fatalf("Bash(%q): got denied=%v code=%q, want denied/no_git_push_merge", cmd, dec.Denied(), dec.Code())
		}
	}

	allowed := []string{
		"git status",
		"git diff HEAD",
		"git log -n 5",
		"git fetch origin main",
		`git commit -m "clarify git push and merge guidance"`,
		"gh api repos/o/r/pulls/123",
		"gh api -X GET repos/o/r/pulls/123/merge",
		"gh api -X GET repos/o/r/pulls/123/update-branch",
		"gh api -X POST repos/o/r/pulls/123/comments -f body=hi",
		"go test ./...",
	}
	for _, cmd := range allowed {
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if dec.Denied() {
			t.Fatalf("safe Bash(%q) unexpectedly denied: %s", cmd, dec.Reason())
		}
	}
}

func TestEvaluateNoOutwardSendAndDeniedTools(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	bc := &proto.BoundaryConstraints{
		NoOutwardSend: true,
		DeniedTools:   []string{"WebFetch", "custom_danger"},
	}

	for _, tool := range []string{"WebFetch", "webfetch", "mcp__persona__custom_danger", "mcp__persona__mail_send", "mcp__persona__a2a_send"} {
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, tool, "", mustJSON(t, map[string]any{}), nil, nil)
		if !dec.Denied() {
			t.Fatalf("tool %s must be denied", tool)
		}
	}
	for _, cmd := range []string{
		"curl -X POST https://example.test/hook -d 'hi'",
		"curl -XPOST https://example.test/hook",
		"curl -XPUT https://example.test/item",
		"curl -XDELETE https://example.test/item",
		"curl -sXPOST https://example.test/hook",
		"curl --data-raw secret https://example.test",
		"wget --post-data=hi https://example.test",
		"gh pr create --title x --body y",
		"ghx issue comment 1 --body hi",
		"gh api -XPUT repos/o/r/pulls/1/merge",
		"sendmail user@example.test",
		"git push origin main",
		"bash -c 'curl -d x https://example.test'",
	} {
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if !dec.Denied() || dec.Code() != "no_outward_send" {
			t.Fatalf("outward Bash(%q): got denied=%v code=%q, want denied/no_outward_send", cmd, dec.Denied(), dec.Code())
		}
	}
	for _, cmd := range []string{
		"git status",
		"go test ./...",
		"gh issue view 38920 --repo nwverse/persona",
		"curl -XGET https://example.test/status",
		"curl -XHEAD https://example.test/status",
		"curl -sS https://example.test/status",
	} {
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if dec.Denied() {
			t.Fatalf("safe Bash(%q) unexpectedly denied under no_outward_send: %s", cmd, dec.Reason())
		}
	}
}

func TestEvaluateSortAndUniqOutputOperands(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	allowed := filepath.Join(cwd, "docs")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{allowed, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	inFile := filepath.Join(cwd, "input.txt")
	if err := os.WriteFile(inFile, []byte("b\na\na\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rootBC := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}
	deniedOutside := []string{
		"sort -o " + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort -o" + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort --output=" + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort --output " + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort --o " + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort --ou " + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort --out " + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort --outp " + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort --outpu " + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort --o=" + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort --out=" + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort --outpu=" + filepath.Join(outside, "out.txt") + " " + inFile,
		"sort --compress-program=sh " + inFile,
		"sort --comp=sh " + inFile,
		"sort --temporary-directory=" + outside + " " + inFile,
		"sort --temp " + outside + " " + inFile,
		"sort -T " + outside + " " + inFile,
		"sort --unknown-flag " + inFile,
		"sort -ruo " + filepath.Join(outside, "out.txt") + " " + inFile,
		"uniq " + inFile + " " + filepath.Join(outside, "out.txt"),
		"uniq -c " + inFile + " " + filepath.Join(outside, "out.txt"),
		"uniq -f 1 " + inFile + " " + filepath.Join(outside, "out.txt"),
	}
	for _, cmd := range deniedOutside {
		dec := taskboundary.Evaluate(rootBC, home, cwd, cwd, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if !dec.Denied() || dec.Code() != "writable_roots" {
			t.Fatalf("Bash(%q) under writable_roots: got denied=%v code=%q, want denied/writable_roots", cmd, dec.Denied(), dec.Code())
		}
	}

	allowedInside := []string{
		"sort -o " + filepath.Join(allowed, "sorted.txt") + " " + inFile,
		"sort --output=" + filepath.Join(allowed, "sorted.txt") + " " + inFile,
		"sort --out " + filepath.Join(allowed, "sorted.txt") + " " + inFile,
		"sort --out=" + filepath.Join(allowed, "sorted.txt") + " " + inFile,
		"sort --o=" + filepath.Join(allowed, "sorted.txt") + " " + inFile,
		"sort --reverse --unique --out " + filepath.Join(allowed, "sorted.txt") + " " + inFile,
		"uniq " + inFile + " " + filepath.Join(allowed, "uniq.txt"),
		"sort -u " + inFile,
		"uniq -c " + inFile,
	}
	for _, cmd := range allowedInside {
		dec := taskboundary.Evaluate(rootBC, home, cwd, cwd, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if dec.Denied() {
			t.Fatalf("safe Bash(%q) under writable_roots unexpectedly denied: %s", cmd, dec.Reason())
		}
	}

	noWriteBC := &proto.BoundaryConstraints{NoFileWrites: true}
	for _, cmd := range []string{
		"sort -o " + filepath.Join(allowed, "sorted.txt") + " " + inFile,
		"sort --out " + filepath.Join(allowed, "sorted.txt") + " " + inFile,
		"sort --out=" + filepath.Join(allowed, "sorted.txt") + " " + inFile,
		"uniq " + inFile + " " + filepath.Join(allowed, "uniq.txt"),
	} {
		dec := taskboundary.Evaluate(noWriteBC, home, cwd, cwd, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if !dec.Denied() || dec.Code() != "no_file_writes" {
			t.Fatalf("Bash(%q) under no_file_writes: got denied=%v code=%q, want denied/no_file_writes", cmd, dec.Denied(), dec.Code())
		}
	}
}

func TestEvaluatePascalCasePathsAndShellArgv(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	outside := filepath.Join(home, "outside")
	for _, dir := range []string{allowed, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	rootBC := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}
	for _, tc := range []struct {
		name  string
		tool  string
		input map[string]any
	}{
		{"write_file Path inside", "write_file", map[string]any{"Path": filepath.Join(allowed, "a.go")}},
		{"edit_file FilePath inside", "edit_file", map[string]any{"FilePath": filepath.Join(allowed, "b.go")}},
		{"notebook_edit NotebookPath inside", "notebook_edit", map[string]any{"NotebookPath": filepath.Join(allowed, "c.ipynb")}},
		{"run_command command_line readonly", "run_command", map[string]any{"command_line": "git status"}},
		{"run_command commandLine readonly", "run_command", map[string]any{"commandLine": "git diff"}},
		{"shell bash -lc argv readonly", "shell", map[string]any{"command": []string{"bash", "-lc", "git status"}}},
		{"shell /bin/sh -c argv in-root write", "shell", map[string]any{"command": []string{"/bin/sh", "-c", "echo ok > " + filepath.Join(allowed, "out.txt")}}},
	} {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			dec := taskboundary.Evaluate(rootBC, home, repo, repo, tc.tool, "", mustJSON(t, tc.input), nil, nil)
			if dec.Denied() {
				t.Fatalf("%s unexpectedly denied: %s", tc.name, dec.Reason())
			}
		})
	}

	for _, tc := range []struct {
		name  string
		tool  string
		input map[string]any
	}{
		{"write_file Path outside", "write_file", map[string]any{"Path": filepath.Join(outside, "a.go")}},
		{"edit_file FilePath outside", "edit_file", map[string]any{"FilePath": filepath.Join(outside, "b.go")}},
		{"notebook_edit NotebookPath outside", "notebook_edit", map[string]any{"NotebookPath": filepath.Join(outside, "c.ipynb")}},
		{"shell bash -lc argv outside write", "shell", map[string]any{"command": []string{"bash", "-lc", "echo pwn > " + filepath.Join(outside, "pwn.txt")}}},
		{"shell non-shell argv fails closed", "shell", map[string]any{"command": []string{"python3", "-c", "print(1)"}}},
	} {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			dec := taskboundary.Evaluate(rootBC, home, repo, repo, tc.tool, "", mustJSON(t, tc.input), nil, nil)
			if !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("%s: got denied=%v code=%q, want denied/writable_roots", tc.name, dec.Denied(), dec.Code())
			}
		})
	}

	noWriteBC := &proto.BoundaryConstraints{NoFileWrites: true}
	if dec := taskboundary.Evaluate(noWriteBC, home, repo, repo, "shell", "", mustJSON(t, map[string]any{"command": []string{"bash", "-lc", "git status"}}), nil, nil); dec.Denied() {
		t.Fatalf("readonly shell argv under no_file_writes unexpectedly denied: %s", dec.Reason())
	}
	if dec := taskboundary.Evaluate(noWriteBC, home, repo, repo, "shell", "", mustJSON(t, map[string]any{"command": []string{"bash", "-lc", "touch x"}}), nil, nil); !dec.Denied() || dec.Code() != "no_file_writes" {
		t.Fatalf("writing shell argv under no_file_writes: got denied=%v code=%q, want denied/no_file_writes", dec.Denied(), dec.Code())
	}
}

func TestEvaluateEquivalentWritableRoots(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink root equivalence test")
	}
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	outside := filepath.Join(home, "outside")
	for _, dir := range []string{allowed, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkToAllowed := filepath.Join(home, "allowed-link")
	if err := os.Symlink(allowed, linkToAllowed); err != nil {
		t.Fatal(err)
	}
	linkToRepo := filepath.Join(home, "repo-link")
	if err := os.Symlink(repo, linkToRepo); err != nil {
		t.Fatal(err)
	}
	regularFile := filepath.Join(home, "not-a-dir.txt")
	if err := os.WriteFile(regularFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	loopA := filepath.Join(home, "loop-a")
	loopB := filepath.Join(home, "loop-b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}

	inTarget := filepath.Join(allowed, "out.txt")
	outTarget := filepath.Join(outside, "escape.txt")

	for _, tc := range []struct {
		name       string
		sessionCwd string
		roots      []string
	}{
		{"symlink alias and real path", repo, []string{linkToAllowed, allowed}},
		{"tilde path and expanded absolute path", repo, []string{"~/repo/allowed", allowed}},
		{"relative dot via symlink cwd and real repo path", linkToRepo, []string{".", repo}},
		{"relative path under home and tilde path", home, []string{"repo/allowed", "~/repo/allowed"}},
	} {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			bc := &proto.BoundaryConstraints{WritableRoots: tc.roots}
			if dec := taskboundary.Evaluate(bc, home, tc.sessionCwd, tc.sessionCwd, "Write", "", mustJSON(t, map[string]any{"file_path": inTarget}), nil, nil); dec.Denied() {
				t.Fatalf("Evaluate(in-root) unexpectedly denied for roots %v: %s", tc.roots, dec.Reason())
			}
			if dec := taskboundary.CheckTransferPath(bc, home, tc.sessionCwd, inTarget); dec.Denied() {
				t.Fatalf("CheckTransferPath(in-root) unexpectedly denied for roots %v: %s", tc.roots, dec.Reason())
			}
			if dec := taskboundary.Evaluate(bc, home, tc.sessionCwd, tc.sessionCwd, "Write", "", mustJSON(t, map[string]any{"file_path": outTarget}), nil, nil); !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("Evaluate(outside) got denied=%v code=%q, want denied/writable_roots", dec.Denied(), dec.Code())
			}
			if dec := taskboundary.CheckTransferPath(bc, home, tc.sessionCwd, outTarget); !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("CheckTransferPath(outside) got denied=%v code=%q, want denied/writable_roots", dec.Denied(), dec.Code())
			}
		})
	}

	// Any single unresolvable/non-directory root must still fail closed even when paired with a valid root.
	for _, tc := range []struct {
		name  string
		roots []string
	}{
		{"valid root plus regular file", []string{allowed, regularFile}},
		{"valid root plus symlink loop", []string{allowed, loopA}},
	} {
		t.Run("fail_closed_"+tc.name, func(t *testing.T) {
			bc := &proto.BoundaryConstraints{WritableRoots: tc.roots}
			if dec := taskboundary.Evaluate(bc, home, repo, repo, "Write", "", mustJSON(t, map[string]any{"file_path": inTarget}), nil, nil); !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("Evaluate(%s) got denied=%v code=%q, want denied/writable_roots", tc.name, dec.Denied(), dec.Code())
			}
			if dec := taskboundary.CheckTransferPath(bc, home, repo, inTarget); !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("CheckTransferPath(%s) got denied=%v code=%q, want denied/writable_roots", tc.name, dec.Denied(), dec.Code())
			}
		})
	}
}
