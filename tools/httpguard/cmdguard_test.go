package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestCmdGuardExtensionsBaseline scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_CMDGUARD_BASELINE=1 to
// regenerate the baseline; new files and raised counts are refused.
func TestCmdGuardExtensionsBaseline(t *testing.T) {
	repoRoot := CmdGuardFindRepoRoot()
	if !isDir(filepath.Join(repoRoot, "extensions")) {
		t.Fatalf("repo root %q does not contain extensions/", repoRoot)
	}
	findings, checked, err := CmdGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("CmdGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	baselinePath := filepath.Join(repoRoot, CmdGuardBaselinePath)
	var baseline Baseline
	if os.Getenv("UPDATE_CMDGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: cmdGuardBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(baselinePath); err == nil {
			// Shrink-only update: refuse new files or raised counts.
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
			baseline.Description = prev.Description
		}
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselinePath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(baselinePath)
		if err != nil {
			t.Fatalf("LoadBaseline(%s): %v", baselinePath, err)
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d dynamic shell script invocation(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	// If a git base ref already carries the baseline, verify it only shrank.
	if prev, ok := cmdGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := CmdGuardEvaluateBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Logf("notice: %s", notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func cmdGuardScanSrc(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := CmdGuardScanFile("extensions/planted/bad.go", []byte(src))
	if err != nil {
		t.Fatalf("CmdGuardScanFile: %v", err)
	}
	return findings
}

// TestCmdGuardPlantedDynamicShell covers every interpreter, flag and import
// form that must be blocked when the script is not a compile-time constant.
func TestCmdGuardPlantedDynamicShell(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "default exec import sh -c parameter",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("/bin/sh", "-c", command)
}
`,
			want: 1,
		},
		{
			name: "explicit alias",
			src: `package p

import osexec "os/exec"

func f(command string) {
	_ = osexec.Command("sh", "-c", command)
}
`,
			want: 1,
		},
		{
			name: "dot import",
			src: `package p

import . "os/exec"

func f(command string) {
	_ = Command("sh", "-c", command)
}
`,
			want: 1,
		},
		{
			name: "CommandContext with bash -lc",
			src: `package p

import (
	"context"
	"os/exec"
)

func f(ctx context.Context, command string) {
	_ = exec.CommandContext(ctx, "bash", "-lc", command)
}
`,
			want: 1,
		},
		{
			name: "absolute bash path",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("/usr/bin/bash", "-c", command)
}
`,
			want: 1,
		},
		{
			name: "zsh and dash",
			src: `package p

import "os/exec"

func f(a, b string) {
	_ = exec.Command("zsh", "-c", a)
	_ = exec.Command("dash", "-c", b)
}
`,
			want: 2,
		},
		{
			name: "fmt.Sprintf script",
			src: `package p

import (
	"fmt"
	"os/exec"
)

func f(name string) {
	_ = exec.Command("sh", "-c", fmt.Sprintf("echo %s", name))
}
`,
			want: 1,
		},
		{
			name: "plus concatenation at call site",
			src: `package p

import "os/exec"

func f(name string) {
	_ = exec.Command("sh", "-c", "echo " + name)
}
`,
			want: 1,
		},
		{
			name: "non-constant local variable",
			src: `package p

import "os/exec"

func f(name string) {
	script := "echo " + name
	_ = exec.Command("sh", "-c", script)
}
`,
			want: 1,
		},
		{
			name: "combined short flag -ec",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("sh", "-ec", command)
}
`,
			want: 1,
		},
		{
			name: "combined short flag -ce takes script as next arg",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("bash", "-ce", command)
}
`,
			want: 1,
		},
		{
			name: "combined short flag -cl takes script as next arg",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("sh", "-cl", command)
}
`,
			want: 1,
		},
		{
			name: "combined short flag -cx takes script as next arg",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("dash", "-cx", command)
}
`,
			want: 1,
		},
		{
			name: "windows cmd /c",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("cmd", "/c", command)
}
`,
			want: 1,
		},
		{
			name: "windows cmd.exe /C",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("cmd.exe", "/C", command)
}
`,
			want: 1,
		},
		{
			name: "powershell -Command",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("pwsh", "-Command", command)
}
`,
			want: 1,
		},
		{
			name: "powershell -EncodedCommand",
			src: `package p

import "os/exec"

func f(encoded string) {
	_ = exec.Command("powershell", "-EncodedCommand", encoded)
}
`,
			want: 1,
		},
		{
			name: "env prefix sh -c",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("env", "sh", "-c", command)
}
`,
			want: 1,
		},
		{
			name: "env with options then bash -lc",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("env", "-i", "/bin/bash", "-lc", command)
}
`,
			want: 1,
		},
		{
			name: "env assignment before cmd /c is not a shell itself",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("env", "SHELL=/bin/bash", "cmd", "/c", command)
}
`,
			want: 1,
		},
		{
			name: "env options and assignment before cmd /c",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("env", "-i", "-u", "PATH", "SHELL=/bin/bash", "cmd", "/c", command)
}
`,
			want: 1,
		},
		{
			name: "env -u value skipped before shell",
			src: `package p

import "os/exec"

func f(command string) {
	_ = exec.Command("env", "-u", "SHELL", "sh", "-c", command)
}
`,
			want: 1,
		},
		{
			name: "exec.Cmd struct literal",
			src: `package p

import "os/exec"

func f(command string) {
	cmd := &exec.Cmd{Path: "/bin/sh", Args: []string{"sh", "-c", command}}
	_ = cmd
}
`,
			want: 1,
		},
		{
			name: "exec.Cmd literal without ampersand",
			src: `package p

import "os/exec"

func f(command string) {
	cmd := exec.Cmd{Path: "bash", Args: []string{"bash", "-c", command}}
	_ = cmd
}
`,
			want: 1,
		},
		{
			name: "dot import Cmd literal",
			src: `package p

import . "os/exec"

func f(command string) {
	cmd := &Cmd{Path: "sh", Args: []string{"sh", "-c", command}}
	_ = cmd
}
`,
			want: 1,
		},
		{
			name: "env Cmd literal with Path and argv0",
			src: `package p

import "os/exec"

func f(command string) {
	cmd := &exec.Cmd{Path: "/usr/bin/env", Args: []string{"env", "sh", "-c", command}}
	_ = cmd
}
`,
			want: 1,
		},
		{
			name: "env Cmd literal with only Args and assignment",
			src: `package p

import "os/exec"

func f(command string) {
	cmd := &exec.Cmd{Args: []string{"env", "SHELL=/bin/bash", "cmd", "/c", command}}
	_ = cmd
}
`,
			want: 1,
		},
		{
			name: "package-level var initializer",
			src: `package p

import "os/exec"

var command = "echo hi"
var cmd = exec.Command("sh", "-c", command)
`,
			want: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := cmdGuardScanSrc(t, tc.src)
			if len(findings) != tc.want {
				t.Fatalf("got %d findings, want %d: %v", len(findings), tc.want, findings)
			}
			for _, finding := range findings {
				if finding.Kind != KindCmdGuardDynamicShellCommand {
					t.Fatalf("kind = %q, want %q", finding.Kind, KindCmdGuardDynamicShellCommand)
				}
				if finding.File != "extensions/planted/bad.go" {
					t.Fatalf("file = %q", finding.File)
				}
				if !strings.Contains(finding.Detail, "constant") {
					t.Fatalf("detail should explain the constant requirement: %q", finding.Detail)
				}
			}
		})
	}
}

// TestCmdGuardAllowed covers the safe forms that must not be reported.
func TestCmdGuardAllowed(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "literal script with dollar-one positional argument",
			src: `package p

import "os/exec"

func f(userValue string) {
	_ = exec.Command("sh", "-c", "printf %s \"$1\"", "_", userValue)
}
`,
		},
		{
			name: "literal script and multiple positional args",
			src: `package p

import (
	"context"
	"os/exec"
)

func f(ctx context.Context, a, b string) {
	_ = exec.CommandContext(ctx, "/bin/sh", "-c", "echo \"$1 $2\"", "_", a, b)
}
`,
		},
		{
			name: "function-local const script",
			src: `package p

import "os/exec"

func f() {
	const script = "echo hello"
	_ = exec.Command("sh", "-c", script)
}
`,
		},
		{
			name: "package-level const script in same file",
			src: `package p

import "os/exec"

const script = "echo hello"

func f() {
	_ = exec.Command("bash", "-lc", script)
}
`,
		},
		{
			name: "const shell name and literal script",
			src: `package p

import "os/exec"

const shell = "/bin/sh"

func f() {
	_ = exec.Command(shell, "-c", "echo ok")
}
`,
		},
		{
			name: "static env sh -c",
			src: `package p

import "os/exec"

func f() {
	_ = exec.Command("env", "sh", "-c", "echo ok")
}
`,
		},
		{
			name: "combined -ce with static literal script",
			src: `package p

import "os/exec"

func f() {
	_ = exec.Command("bash", "-ce", "echo ok")
}
`,
		},
		{
			name: "combined -cl with constant script",
			src: `package p

import "os/exec"

const script = "echo ok"

func f() {
	_ = exec.Command("sh", "-cl", script)
}
`,
		},
		{
			name: "env assignment before static cmd /c",
			src: `package p

import "os/exec"

func f() {
	_ = exec.Command("env", "SHELL=/bin/bash", "cmd", "/c", "echo ok")
}
`,
		},
		{
			name: "env assignment followed by ssh is not a shell invocation",
			src: `package p

import "os/exec"

func f(spec string) {
	_ = exec.Command("env", "SHELL=/bin/bash", "ssh", "-c", spec, "host", "cmd")
}
`,
		},
		{
			name: "static exec.Cmd literal with dollar-one",
			src: `package p

import "os/exec"

func f(userValue string) {
	cmd := &exec.Cmd{Path: "/bin/sh", Args: []string{"sh", "-c", "printf %s \"$1\"", "_", userValue}}
	_ = cmd
}
`,
		},
		{
			name: "env Cmd literal with static script",
			src: `package p

import "os/exec"

func f() {
	cmd := &exec.Cmd{Path: "/usr/bin/env", Args: []string{"env", "sh", "-c", "echo ok"}}
	_ = cmd
}
`,
		},
		{
			name: "env Cmd literal for ssh is not a shell invocation",
			src: `package p

import "os/exec"

func f(spec string) {
	cmd := &exec.Cmd{Args: []string{"env", "SHELL=/bin/bash", "ssh", "-c", spec, "host", "cmd"}}
	_ = cmd
}
`,
		},
		{
			name: "fixed git command with user argument",
			src: `package p

import (
	"context"
	"os/exec"
)

func f(ctx context.Context, arg string) {
	_ = exec.CommandContext(ctx, "git", "status", arg)
}
`,
		},
		{
			name: "git -c config is not a shell flag",
			src: `package p

import "os/exec"

func f() {
	_ = exec.Command("git", "-c", "user.name=ATS", "status")
}
`,
		},
		{
			name: "variable binary with argument slice",
			src: `package p

import (
	"context"
	"os/exec"
)

func f(ctx context.Context, bin string, args []string) {
	_ = exec.CommandContext(ctx, bin, args...)
}
`,
		},
		{
			name: "sqlite3 -cmd is not a shell",
			src: `package p

import "os/exec"

func f(db string) {
	_ = exec.Command("sqlite3", "-readonly", "-cmd", ".timeout 3000", db)
}
`,
		},
		{
			name: "non-os-exec package with same name",
			src: `package p

import "example.com/fake/exec"

func f(command string) {
	_ = exec.Command("/bin/sh", "-c", command)
}
`,
		},
		{
			name: "local variable shadows exec",
			src: `package p

import "os/exec"

type fakeRunner struct{}

func (fakeRunner) Command(string) int { return 0 }

func f() {
	exec := fakeRunner{}
	_ = exec.Command("/bin/sh", "-c", "x")
}
`,
		},
		{
			name: "parameter shadows exec",
			src: `package p

import "os/exec"

type runner interface {
	Command(string) int
}

func f(exec runner) {
	_ = exec.Command("/bin/sh", "-c", "x")
}
`,
		},
		{
			name: "receiver named exec shadows package in method",
			src: `package p

import "os/exec"

type runner struct{}

func (exec runner) Command(string) int {
	return exec.Command("/bin/sh")
}
`,
		},
		{
			name: "dot import shadowed by local Command",
			src: `package p

import . "os/exec"

func f() {
	Command := func(string) {}
	Command("sh", "-c", "x")
}
`,
		},
		{
			name: "method named Command does not shadow dot import",
			src: `package p

import . "os/exec"

type T struct{}

func (t T) Command() {}

func g() {
	Command("sh", "-c", "x")
}
`,
		},
		{
			name: "comments and strings only",
			src: `package p

// exec.Command("sh", "-c", dynamic) is forbidden.
const note = "exec.Command(\"sh\", \"-c\", x)"
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := cmdGuardScanSrc(t, tc.src)
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %v", findings)
			}
		})
	}
}

// TestCmdGuardCrossFileConst verifies package-level string constants declared
// in another file resolve (the parser leaves Ident.Obj nil across files).
func TestCmdGuardCrossFileConst(t *testing.T) {
	files := map[string][]byte{
		"a.go": []byte(`package p

const guardScript = "printf %s \"$1\""
const guardShell = "/bin/sh"

var dynamicScript = "echo"
`),
		"b.go": []byte(`package p

import "os/exec"

func safe(user string) {
	_ = exec.Command(guardShell, "-c", guardScript, "_", user)
}

func unsafe() {
	_ = exec.Command("sh", "-c", dynamicScript)
}
`),
	}
	findings, err := CmdGuardScanPackage("extensions/planted", files)
	if err != nil {
		t.Fatalf("CmdGuardScanPackage: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected only the package-var script to be flagged, got %v", findings)
	}
	if findings[0].Kind != KindCmdGuardDynamicShellCommand {
		t.Fatalf("kind = %q", findings[0].Kind)
	}
	if !strings.Contains(findings[0].File, "b.go") {
		t.Fatalf("finding should be in b.go, got %q", findings[0].File)
	}
}

// TestCmdGuardScopeIsolation ensures a local shadow of the package alias does
// not leak into surrounding scopes.
func TestCmdGuardScopeIsolation(t *testing.T) {
	src := `package p

import "os/exec"

type fake struct{}

func (fake) Command(string, ...string) int { return 0 }

func outer(command string) {
	{
		exec := fake{}
		_ = exec.Command("sh", "-c", command)
	}
	_ = exec.Command("/bin/sh", "-c", command)
}

func withLiteral(command string) {
	_ = func(exec fake) {
		_ = exec.Command("sh", "-c", command)
	}
	_ = exec.Command("/bin/sh", "-c", command)
}
`
	findings := cmdGuardScanSrc(t, src)
	if len(findings) != 2 {
		t.Fatalf("expected exactly 2 findings outside shadowed scopes, got %d: %v", len(findings), findings)
	}
	for _, f := range findings {
		if f.Line < 1 {
			t.Fatalf("bad line %d", f.Line)
		}
	}
}

func TestCmdGuardBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/ats/node.go":        1,
		"extensions/enkeep-memory/x.go": 2,
	}
	exact := []Finding{
		{File: "extensions/ats/node.go", Line: 667, Kind: KindCmdGuardDynamicShellCommand, Detail: "sh"},
		{File: "extensions/enkeep-memory/x.go", Line: 10, Kind: KindCmdGuardDynamicShellCommand, Detail: "a"},
		{File: "extensions/enkeep-memory/x.go", Line: 20, Kind: KindCmdGuardDynamicShellCommand, Detail: "b"},
	}

	problems, notices := CmdGuardEvaluateBaseline(exact, baseline)
	if len(problems) != 0 || len(notices) != 0 {
		t.Fatalf("exact match failed: problems=%v notices=%v", problems, notices)
	}

	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/tool.go", Line: 12, Kind: KindCmdGuardDynamicShellCommand, Detail: "sh",
	})
	problems, _ = CmdGuardEvaluateBaseline(unlisted, baseline)
	if len(problems) != 1 ||
		!strings.Contains(problems[0], "extensions/new/tool.go") ||
		!strings.Contains(problems[0], "baseline allows 0") {
		t.Fatalf("unlisted regression not caught: %v", problems)
	}

	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/enkeep-memory/x.go", Line: 40, Kind: KindCmdGuardDynamicShellCommand, Detail: "c",
	})
	problems, _ = CmdGuardEvaluateBaseline(grown, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: %v", problems)
	}

	shrunk := exact[2:]
	problems, notices = CmdGuardEvaluateBaseline(shrunk, baseline)
	if len(problems) != 0 {
		t.Fatalf("improvement below baseline must not fail: %v", problems)
	}
	if len(notices) != 2 {
		t.Fatalf("expected two tighten notices, got %v", notices)
	}
	for _, n := range notices {
		if !strings.Contains(n, CmdGuardBaselineFilename) || !strings.Contains(n, "UPDATE_CMDGUARD_BASELINE=1") {
			t.Fatalf("notice must name baseline and update command: %s", n)
		}
	}

	if delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/ats/node.go":        1,
		"extensions/enkeep-memory/x.go": 1,
	}); len(delta) != 0 {
		t.Fatalf("shrinking baseline rejected: %v", delta)
	}
	delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/ats/node.go": 2,
		"extensions/new/tool.go": 1,
	})
	if len(delta) != 2 {
		t.Fatalf("baseline rise/new entry not caught: %v", delta)
	}
}

// initCmdGuardBaseRepo builds a throwaway git repo with one commit.
func initCmdGuardBaseRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.name", "test")
	run("config", "user.email", "test@example.com")
	run("config", "core.hooksPath", "/dev/null")
	for path, content := range files {
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		run("add", "--", path)
	}
	run("commit", "-q", "-m", "base")
	return dir
}

func TestCmdGuardReadBaselineAtBase(t *testing.T) {
	valid := `{"description":"d","files":{"extensions/a.go":1}}`
	dir := initCmdGuardBaseRepo(t, map[string]string{
		CmdGuardBaselinePath: valid,
		"README.md":          "readme",
	})

	b, ok, err := cmdGuardReadBaselineAtBase(dir, "HEAD")
	if err != nil || !ok {
		t.Fatalf("valid base read: ok=%v err=%v", ok, err)
	}
	if b.Files["extensions/a.go"] != 1 {
		t.Fatalf("parsed count = %d", b.Files["extensions/a.go"])
	}

	absent := initCmdGuardBaseRepo(t, map[string]string{"README.md": "readme"})
	if _, ok, err := cmdGuardReadBaselineAtBase(absent, "HEAD"); err != nil || ok {
		t.Fatalf("absent baseline: ok=%v err=%v, want false/nil", ok, err)
	}

	if _, _, err := cmdGuardReadBaselineAtBase(dir, "no-such-ref"); err == nil {
		t.Fatal("unknown base ref must fail closed")
	}

	invalid := initCmdGuardBaseRepo(t, map[string]string{CmdGuardBaselinePath: "{not json"})
	if _, _, err := cmdGuardReadBaselineAtBase(invalid, "HEAD"); err == nil ||
		!strings.Contains(err.Error(), "parse baseline") {
		t.Fatalf("invalid JSON must fail closed, got %v", err)
	}

	if _, _, err := cmdGuardReadBaselineAtBase(t.TempDir(), "HEAD"); err == nil {
		t.Fatal("non-git directory must fail closed")
	}

	if _, ok, err := cmdGuardReadBaselineAtBase(dir, "  "); err != nil || ok {
		t.Fatalf("empty ref: ok=%v err=%v", ok, err)
	}
}

func cmdGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	b, ok, err := cmdGuardReadBaselineAtBase(repoRoot, os.Getenv("CI_BASE_SHA"))
	if err != nil {
		t.Fatalf("read base baseline: %v", err)
	}
	return b, ok
}

// TestCmdGuardLoadBaselineAtBaseFailClosed runs the wrapper in a subprocess
// against malformed JSON because t.Fatalf cannot be caught in-process.
func TestCmdGuardLoadBaselineAtBaseFailClosed(t *testing.T) {
	if os.Getenv("CMDGUARD_BASE_HELPER") == "1" {
		dir := os.Getenv("CMDGUARD_BASE_REPO")
		cmdGuardLoadBaselineAtBase(t, dir)
		return
	}

	dir := initCmdGuardBaseRepo(t, map[string]string{CmdGuardBaselinePath: "{broken"})
	cmd := exec.Command(os.Args[0], "-test.run=^TestCmdGuardLoadBaselineAtBaseFailClosed$")
	cmd.Env = append(os.Environ(),
		"CMDGUARD_BASE_HELPER=1",
		"CMDGUARD_BASE_REPO="+dir,
		"CI_BASE_SHA=HEAD",
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected wrapper to fail closed on invalid JSON; output:\n%s", out)
	}
	if !strings.Contains(string(out), "parse baseline") {
		t.Fatalf("expected parse-baseline failure, got:\n%s", out)
	}
}

// TestCmdGuardFindRepoRoot uses os.Getwd and must locate the checkout.
func TestCmdGuardFindRepoRoot(t *testing.T) {
	root := CmdGuardFindRepoRoot()
	if !isDir(filepath.Join(root, "extensions")) {
		t.Fatalf("root %q missing extensions/", root)
	}
	if !isDir(filepath.Join(root, "tools", "httpguard")) {
		t.Fatalf("root %q missing tools/httpguard", root)
	}
}
