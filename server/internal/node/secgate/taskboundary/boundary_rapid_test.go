package taskboundary_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestBoundaryWritableRootsAndSymlinkEscapeProperty(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink property test")
	}
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{allowed, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(allowed, "dir_link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "dangling.txt"), filepath.Join(allowed, "dangling_link")); err != nil {
		t.Fatal(err)
	}
	bc := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}

	rapid.Check(t, func(t *rapid.T) {
		name := rapid.StringMatching(`[a-z][a-z0-9_-]{0,10}\.txt`).Draw(t, "filename")
		sub := rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}`).Draw(t, "subdir")

		// In-root path must be allowed.
		inRoot := filepath.Join(allowed, sub, name)
		inRaw, _ := json.Marshal(map[string]any{"file_path": inRoot})
		if dec := taskboundary.Evaluate(bc, home, repo, repo, "Write", "", inRaw, nil, nil); dec.Denied() {
			t.Fatalf("valid in-root path %q denied: %s", inRoot, dec.Reason())
		}

		// Out-of-root, traversal, dir-symlink, and dangling-symlink paths must ALWAYS be denied.
		escapes := []string{
			filepath.Join(outside, name),
			filepath.Join(allowed, "..", "outside", name),
			filepath.Join(allowed, "dir_link", name),
			filepath.Join(allowed, "dangling_link"),
		}
		for _, target := range escapes {
			raw, _ := json.Marshal(map[string]any{"file_path": target})
			dec := taskboundary.Evaluate(bc, home, repo, repo, "Write", "", raw, nil, nil)
			if !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("escape path %q must be denied with writable_roots, got denied=%v code=%q", target, dec.Denied(), dec.Code())
			}
		}
	})
}

func TestBoundaryMonotonicTighteningProperty(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	tools := []string{"Write", "Edit", "Read", "Bash", "WebFetch", "mcp__persona__mail_send", "mcp__persona__report_to_supervisor"}
	cmds := []string{
		"git status",
		"git push origin main",
		"git merge dev",
		"echo hi > " + filepath.Join(cwd, "out.txt"),
		"curl -X POST https://example.test -d x",
		"gh issue view 38920 --repo nwverse/persona",
		"gh pr merge 123",
	}

	rapid.Check(t, func(t *rapid.T) {
		genBC := func(prefix string) *proto.BoundaryConstraints {
			noWrites := rapid.Bool().Draw(t, prefix+"_nw")
			noGit := rapid.Bool().Draw(t, prefix+"_ng")
			noOut := rapid.Bool().Draw(t, prefix+"_no")
			var roots []string
			if !noWrites && rapid.Bool().Draw(t, prefix+"_wr") {
				roots = []string{cwd}
			}
			var denied []string
			if rapid.Bool().Draw(t, prefix+"_dt") {
				denied = []string{rapid.SampledFrom([]string{"webfetch", "mail_send", "bash"}).Draw(t, prefix+"_tool")}
			}
			bc := &proto.BoundaryConstraints{
				NoFileWrites:   noWrites,
				NoGitPushMerge: noGit,
				NoOutwardSend:  noOut,
				WritableRoots:  roots,
				DeniedTools:    denied,
			}
			norm, err := bc.Normalize()
			if err != nil {
				t.Fatal(err)
			}
			return norm
		}

		a := genBC("a")
		b := genBC("b")
		merged := proto.MergeBoundaryConstraints(a, b)

		tool := rapid.SampledFrom(tools).Draw(t, "call_tool")
		var raw json.RawMessage
		if tool == "Bash" {
			cmd := rapid.SampledFrom(cmds).Draw(t, "bash_cmd")
			raw, _ = json.Marshal(map[string]any{"command": cmd})
		} else {
			raw, _ = json.Marshal(map[string]any{"file_path": filepath.Join(cwd, "a.go")})
		}

		decA := taskboundary.Evaluate(a, home, cwd, cwd, tool, "", raw, nil, nil)
		decB := taskboundary.Evaluate(b, home, cwd, cwd, tool, "", raw, nil, nil)
		decM := taskboundary.Evaluate(merged, home, cwd, cwd, tool, "", raw, nil, nil)

		if (decA.Denied() || decB.Denied()) && !decM.Denied() {
			t.Fatalf("merged boundary weakened denial: a=%+v b=%+v merged=%+v tool=%s raw=%s", a, b, merged, tool, raw)
		}
	})
}

func TestBoundaryGitPushMergeWrapperProperty(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	bc := &proto.BoundaryConstraints{NoGitPushMerge: true}

	rapid.Check(t, func(t *rapid.T) {
		sub := rapid.SampledFrom([]string{"push", "merge"}).Draw(t, "git_sub")
		branch := rapid.StringMatching(`[a-z][a-z0-9_-]{1,10}`).Draw(t, "branch")
		wrapper := rapid.IntRange(0, 4).Draw(t, "wrapper")
		var cmd string
		switch wrapper {
		case 0:
			cmd = "git " + sub + " origin " + branch
		case 1:
			cmd = "git -C " + cwd + " " + sub + " " + branch
		case 2:
			cmd = "bash -c 'git " + sub + " " + branch + "'"
		case 3:
			cmd = "eval 'git " + sub + " " + branch + "'"
		default:
			cmd = "echo ok && /usr/bin/git " + sub + " " + branch
		}
		raw, _ := json.Marshal(map[string]any{"command": cmd})
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, "Bash", "", raw, nil, nil)
		if !dec.Denied() || dec.Code() != "no_git_push_merge" {
			t.Fatalf("git %s command %q must be denied, got denied=%v code=%q", sub, cmd, dec.Denied(), dec.Code())
		}

		// Commit messages containing "push" or "merge" must NOT trigger false positives.
		msg := strings.ReplaceAll(branch, "'", "")
		safeCmd := `git commit -m "document ` + sub + ` ` + msg + `"`
		safeRaw, _ := json.Marshal(map[string]any{"command": safeCmd})
		if safeDec := taskboundary.Evaluate(bc, home, cwd, cwd, "Bash", "", safeRaw, nil, nil); safeDec.Denied() {
			t.Fatalf("safe commit command %q falsely denied: %s", safeCmd, safeDec.Reason())
		}
	})
}

func TestBoundaryShellHardeningProperty(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	allowed := filepath.Join(cwd, "allowed")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{allowed, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	inFile := filepath.Join(cwd, "in.txt")
	if err := os.WriteFile(inFile, []byte("a\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(t *rapid.T) {
		method := rapid.SampledFrom([]string{"POST", "PUT", "PATCH", "DELETE"}).Draw(t, "method")
		prefix := rapid.SampledFrom([]string{"-X", "-sX", "-sSLX"}).Draw(t, "curl_prefix")
		curlCmd := "curl " + prefix + method + " https://example.test/api"
		rawCurl, _ := json.Marshal(map[string]any{"command": curlCmd})
		if dec := taskboundary.Evaluate(&proto.BoundaryConstraints{NoOutwardSend: true}, home, cwd, cwd, "Bash", "", rawCurl, nil, nil); !dec.Denied() {
			t.Fatalf("attached curl %q must be denied under no_outward_send", curlCmd)
		}

		prNum := rapid.IntRange(1, 99999).Draw(t, "pr_num")
		forge := rapid.SampledFrom([]string{"gh", "ghx"}).Draw(t, "forge")
		mergeAction := rapid.SampledFrom([]string{"merge", "update-branch"}).Draw(t, "merge_action")
		apiCmd := forge + " api -X" + method + " repos/o/r/pulls/" + filepath.Base(filepath.Join("p", string(rune('1'+prNum%9)))) + "/" + mergeAction
		rawAPI, _ := json.Marshal(map[string]any{"command": apiCmd})
		if dec := taskboundary.Evaluate(&proto.BoundaryConstraints{NoGitPushMerge: true}, home, cwd, cwd, "Bash", "", rawAPI, nil, nil); !dec.Denied() {
			t.Fatalf("direct forge merge API %q must be denied under no_git_push_merge", apiCmd)
		}

		outName := rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}\.txt`).Draw(t, "out_name")
		outOutside := filepath.Join(outside, outName)
		outInside := filepath.Join(allowed, outName)
		outOpt := rapid.SampledFrom([]string{"--o", "--ou", "--out", "--outp", "--outpu", "--output"}).Draw(t, "sort_out_opt")
		unknownOpt := "--zz" + rapid.StringMatching(`[a-z]{2,8}`).Draw(t, "unknown_opt")
		rootBC := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}
		for _, bad := range []string{
			"sort -o " + outOutside + " " + inFile,
			"sort -o" + outOutside + " " + inFile,
			"sort " + outOpt + " " + outOutside + " " + inFile,
			"sort " + outOpt + "=" + outOutside + " " + inFile,
			"sort " + unknownOpt + " " + inFile,
			"uniq " + inFile + " " + outOutside,
		} {
			rawBad, _ := json.Marshal(map[string]any{"command": bad})
			if dec := taskboundary.Evaluate(rootBC, home, cwd, cwd, "Bash", "", rawBad, nil, nil); !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("out-of-root %q must be denied with writable_roots, got denied=%v code=%q", bad, dec.Denied(), dec.Code())
			}
		}
		for _, good := range []string{
			"sort -o " + outInside + " " + inFile,
			"sort " + outOpt + " " + outInside + " " + inFile,
			"sort " + outOpt + "=" + outInside + " " + inFile,
			"uniq " + inFile + " " + outInside,
		} {
			rawGood, _ := json.Marshal(map[string]any{"command": good})
			if dec := taskboundary.Evaluate(rootBC, home, cwd, cwd, "Bash", "", rawGood, nil, nil); dec.Denied() {
				t.Fatalf("in-root %q unexpectedly denied: %s", good, dec.Reason())
			}
		}
	})
}

func TestBoundaryDeniedToolsNormalizationProperty(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(t *rapid.T) {
		base := rapid.StringMatching(`[a-z]{3,8}_[a-z]{3,8}`).Draw(t, "tool_name")
		bc := &proto.BoundaryConstraints{DeniedTools: []string{base}}

		variants := []string{
			base,
			strings.ToUpper(base),
			strings.ReplaceAll(base, "_", "-"),
			"mcp__persona__" + base,
			"mcp__custom__" + strings.ToUpper(base),
		}
		for _, v := range variants {
			dec := taskboundary.Evaluate(bc, home, cwd, cwd, v, "", json.RawMessage(`{}`), nil, nil)
			if !dec.Denied() || dec.Code() != "denied_tool" {
				t.Fatalf("variant %q of denied tool %q must be denied, got denied=%v code=%q", v, base, dec.Denied(), dec.Code())
			}
		}
	})
}

func TestBoundaryEquivalentRootsAndShellArgvProperty(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink root equivalence property test")
	}
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{allowed, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkAllowed := filepath.Join(home, "allowed-sym")
	if err := os.Symlink(allowed, linkAllowed); err != nil {
		t.Fatal(err)
	}
	badFile := filepath.Join(home, "regular-file")
	if err := os.WriteFile(badFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	aliases := []string{allowed, linkAllowed, "~/repo/allowed", "allowed"}
	rapid.Check(t, func(t *rapid.T) {
		a := rapid.SampledFrom(aliases).Draw(t, "root_a")
		b := rapid.SampledFrom(aliases).Draw(t, "root_b")
		fname := rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}\.go`).Draw(t, "fname")

		bc := &proto.BoundaryConstraints{WritableRoots: []string{a, b}}
		inPath := filepath.Join(allowed, fname)
		outPath := filepath.Join(outside, fname)

		inRaw, _ := json.Marshal(map[string]any{"Path": inPath})
		if dec := taskboundary.Evaluate(bc, home, repo, repo, "write_file", "", inRaw, nil, nil); dec.Denied() {
			t.Fatalf("equivalent roots [%q, %q] falsely denied in-root write %q: %s", a, b, inPath, dec.Reason())
		}
		outRaw, _ := json.Marshal(map[string]any{"Path": outPath})
		if dec := taskboundary.Evaluate(bc, home, repo, repo, "write_file", "", outRaw, nil, nil); !dec.Denied() || dec.Code() != "writable_roots" {
			t.Fatalf("equivalent roots [%q, %q] failed to deny out-of-root write %q", a, b, outPath)
		}

		// Shell argv arrays for sh/bash/zsh must enforce the same writable_roots boundary.
		shellBin := rapid.SampledFrom([]string{"sh", "/bin/sh", "bash", "/bin/bash", "zsh"}).Draw(t, "shell_bin")
		flag := rapid.SampledFrom([]string{"-c", "-lc"}).Draw(t, "shell_flag")
		inCmdRaw, _ := json.Marshal(map[string]any{"command": []string{shellBin, flag, "echo ok > " + inPath}})
		if dec := taskboundary.Evaluate(bc, home, repo, repo, "shell", "", inCmdRaw, nil, nil); dec.Denied() {
			t.Fatalf("in-root shell argv denied for roots [%q, %q]: %s", a, b, dec.Reason())
		}
		outCmdRaw, _ := json.Marshal(map[string]any{"command": []string{shellBin, flag, "echo pwn > " + outPath}})
		if dec := taskboundary.Evaluate(bc, home, repo, repo, "shell", "", outCmdRaw, nil, nil); !dec.Denied() || dec.Code() != "writable_roots" {
			t.Fatalf("out-of-root shell argv must be denied for roots [%q, %q]", a, b)
		}

		// Adding a non-directory invalid root alongside valid aliases must still fail closed.
		badBC := &proto.BoundaryConstraints{WritableRoots: []string{a, b, badFile}}
		if dec := taskboundary.Evaluate(badBC, home, repo, repo, "write_file", "", inRaw, nil, nil); !dec.Denied() || dec.Code() != "writable_roots" {
			t.Fatalf("invalid root alongside valid aliases [%q, %q, %q] must fail closed", a, b, badFile)
		}
	})
}
