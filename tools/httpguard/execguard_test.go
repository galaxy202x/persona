package httpguard

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtensionsNoNewNoCtxExec scans the real extensions/ tree and enforces
// the shrink-only baseline. Set UPDATE_EXECGUARD_BASELINE=1 to regenerate the
// baseline; new files and raised counts are refused.
func TestExtensionsNoNewNoCtxExec(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	findings, checked, err := ScanExecExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanExecExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_EXECGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: execBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(ExecBaselineFilename); err == nil {
			// Shrink-only update: refuse to add unlisted files or raise counts.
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
		if err := os.WriteFile(ExecBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(ExecBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d context-less exec.Command call(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	// If a git base ref already carries the baseline, verify it only shrank.
	if prev, ok := loadExecBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := EvaluateExecBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Logf("notice: %s", notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

// readExecBaselineAtBase reads the baseline from the full repository path at
// baseRef. A missing base commit, a git failure, a present-but-unreadable file
// or invalid JSON all return an error so the caller fails closed; only a base
// tree confirmed not to contain the file yields ok=false (the PR introducing
// the ratchet).
func readExecBaselineAtBase(repoRoot, baseRef string) (Baseline, bool, error) {
	baseRef = strings.TrimSpace(baseRef)
	if baseRef == "" {
		return Baseline{}, false, nil
	}

	// The base commit must resolve; an unknown ref must not be mistaken for an
	// absent baseline.
	if err := exec.Command("git", "-C", repoRoot, "cat-file", "-e", baseRef+"^{commit}").Run(); err != nil {
		return Baseline{}, false, fmt.Errorf("base ref %q does not resolve to a commit: %w", baseRef, err)
	}

	// Decide presence from the tree so a partial clone (blob:none) does not
	// need to fetch the blob just to answer "does the path exist".
	tree := exec.Command("git", "-C", repoRoot, "ls-tree", baseRef, "--", ExecBaselinePath)
	listing, err := tree.Output()
	if err != nil {
		return Baseline{}, false, fmt.Errorf("git ls-tree %s -- %s failed: %w", baseRef, ExecBaselinePath, err)
	}
	if len(strings.TrimSpace(string(listing))) == 0 {
		// Confirmed absent from the base tree (e.g. the PR introducing the ratchet).
		return Baseline{}, false, nil
	}

	raw, err := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+ExecBaselinePath).Output()
	if err != nil {
		return Baseline{}, false, fmt.Errorf("baseline exists at %s:%s but cannot be read: %w", baseRef, ExecBaselinePath, err)
	}
	var b Baseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return Baseline{}, false, fmt.Errorf("parse baseline at %s:%s: %w", baseRef, ExecBaselinePath, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, true, nil
}

func loadExecBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	b, ok, err := readExecBaselineAtBase(repoRoot, os.Getenv("CI_BASE_SHA"))
	if err != nil {
		t.Fatalf("read base baseline: %v", err)
	}
	return b, ok
}

func TestPlantedNoContextExecCommand(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "default exec import",
			src: `package p

import "os/exec"

func f() {
	_ = exec.Command("/bin/sh", "-c", "hi")
}
`,
		},
		{
			name: "explicit package alias",
			src: `package p

import osexec "os/exec"

func f() {
	_ = osexec.Command("/bin/sh")
}
`,
		},
		{
			name: "dot import",
			src: `package p

import . "os/exec"

func f() {
	_ = Command("/bin/sh")
}
`,
		},
		{
			name: "call inside function literal",
			src: `package p

import "os/exec"

func f() {
	go func() {
		_ = exec.Command("/bin/sh")
	}()
}
`,
		},
		{
			name: "package-level variable initializer",
			src: `package p

import "os/exec"

var cmd = exec.Command("/bin/sh")
`,
		},
		{
			name: "package-level variable group initializer",
			src: `package p

import "os/exec"

var (
	cmd  = exec.Command("/bin/sh")
	also = exec.Command("/bin/ls")
)
`,
		},
		{
			name: "multiple calls in one function",
			src: `package p

import "os/exec"

func f() {
	_ = exec.Command("one")
	_ = exec.Command("two")
}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanExecFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanExecFile: %v", err)
			}
			if len(findings) == 0 {
				t.Fatalf("expected at least one finding, got none")
			}
			for _, finding := range findings {
				if finding.Kind != KindNoContextExecCommand {
					t.Fatalf("kind = %q, want %q", finding.Kind, KindNoContextExecCommand)
				}
				if !strings.Contains(finding.Detail, "CommandContext") {
					t.Fatalf("detail must point at CommandContext: %q", finding.Detail)
				}
			}
		})
	}

	// Exact counts for the cases that should produce a fixed number.
	countCases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "two package-level calls",
			src: `package p

import "os/exec"

var (
	a = exec.Command("a")
	b = exec.Command("b")
)
`,
			want: 2,
		},
	}
	for _, tc := range countCases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanExecFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanExecFile: %v", err)
			}
			if len(findings) != tc.want {
				t.Fatalf("got %d findings, want %d: %v", len(findings), tc.want, findings)
			}
		})
	}
}

func TestPlantedContextExecAllowed(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "CommandContext with default import",
			src: `package p

import (
	"context"
	"os/exec"
)

func f(ctx context.Context) {
	_ = exec.CommandContext(ctx, "/bin/sh")
}
`,
		},
		{
			name: "CommandContext with explicit alias",
			src: `package p

import (
	"context"
	osexec "os/exec"
)

func f(ctx context.Context) {
	_ = osexec.CommandContext(ctx, "/bin/sh")
}
`,
		},
		{
			name: "CommandContext with dot import",
			src: `package p

import (
	"context"
	. "os/exec"
)

func f(ctx context.Context) {
	_ = CommandContext(ctx, "/bin/sh")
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
	_ = exec.Command("/bin/sh")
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
	_ = exec.Command("/bin/sh")
}
`,
		},
		{
			name: "receiver named exec shadows package inside its method",
			src: `package p

import "os/exec"

type runner struct{}

func (exec runner) Command(string) int {
	return exec.Command("/bin/sh")
}
`,
		},
		{
			name: "non-os-exec package with same name",
			src: `package p

import "example.com/fake/exec"

func f() {
	_ = exec.Command("/bin/sh")
}
`,
		},
		{
			name: "different selector method",
			src: `package p

import "os/exec"

func f() {
	_ = exec.CommandContext
}
`,
		},
		{
			name: "dot import shadowed by local Command",
			src: `package p

import . "os/exec"

func f() {
	Command := func(string) {}
	Command("/bin/sh")
}
`,
		},
		{
			name: "comments and strings only",
			src: `package p

// exec.Command is forbidden without a context.
const note = "exec.Command(\"sh\")"
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanExecFile("extensions/planted/safe.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanExecFile: %v", err)
			}
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %v", findings)
			}
		})
	}
}

func TestExecScopeIsolation(t *testing.T) {
	src := `package p

import "os/exec"

func outer() {
	{
		exec := fakeRunner{}
		_ = exec.Command("inside-block")
	}
	_ = exec.Command("after-block")
}

func withLiteral() {
	_ = func(exec fakeRunner) {
		_ = exec.Command("literal-param")
	}
	_ = exec.Command("after-literal")
}

func capturesOuter() {
	_ = func() {
		_ = exec.Command("captured-outer")
	}
}
`
	findings, err := ScanExecFile("extensions/planted/scopes.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanExecFile: %v", err)
	}

	lines := map[int]bool{}
	for _, finding := range findings {
		lines[finding.Line] = true
	}

	lineOf := func(marker string) int {
		for i, line := range strings.Split(src, "\n") {
			if strings.Contains(line, marker) {
				return i + 1
			}
		}
		t.Fatalf("marker %q not found in source", marker)
		return 0
	}

	// Calls that resolve to the imported package must be reported.
	for _, marker := range []string{"after-block", "after-literal", "captured-outer"} {
		if !lines[lineOf(marker)] {
			t.Errorf("expected finding for %q at line %d; got lines %v", marker, lineOf(marker), lines)
		}
	}
	// Shadowing inside a block or a function literal parameter must not be
	// reported and must not leak into the surrounding scope.
	for _, marker := range []string{"inside-block", "literal-param"} {
		if lines[lineOf(marker)] {
			t.Errorf("shadowed call %q at line %d was reported; got lines %v", marker, lineOf(marker), lines)
		}
	}
	if len(lines) != 3 {
		t.Fatalf("expected exactly 3 findings, got %d: %v", len(lines), findings)
	}
}

func TestExecMethodReceiverShadow(t *testing.T) {
	// The receiver itself is named exec, so the call inside its method resolves
	// to the receiver and must not be reported. The call is really present in
	// the method body, which keeps this case non-hollow.
	shadowed := `package p

import "os/exec"

type runner struct{}

func (exec runner) Command(string) int {
	return exec.Command("/bin/sh")
}
`
	findings, err := ScanExecFile("extensions/planted/recv.go", []byte(shadowed))
	if err != nil {
		t.Fatalf("ScanExecFile: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("receiver named exec must shadow the package inside its method, got %v", findings)
	}

	// A receiver with any other name does not mask the imported package, and
	// method bodies are still scanned.
	imported := `package p

import "os/exec"

type runner struct{}

func (r runner) Run() {
	_ = exec.Command("/bin/sh")
}
`
	findings, err = ScanExecFile("extensions/planted/recv.go", []byte(imported))
	if err != nil {
		t.Fatalf("ScanExecFile: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected one finding for exec.Command in a differently named receiver method, got %v", findings)
	}
}

func TestExecMethodsDoNotRegisterPackageScope(t *testing.T) {
	// A method named exec must not shadow the os/exec alias for unrelated
	// top-level functions.
	defaultImport := `package p

import "os/exec"

type T struct{}

func (t T) exec() {}

func f() {
	_ = exec.Command("x")
}
`
	findings, err := ScanExecFile("extensions/planted/methods.go", []byte(defaultImport))
	if err != nil {
		t.Fatalf("ScanExecFile: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("method exec leaked into package scope: got %v", findings)
	}

	// Likewise, a method named Command must not shadow a dot-imported Command
	// for free functions (methods are reached through a receiver selector).
	dotImport := `package p

import . "os/exec"

type T struct{}

func (t T) Command() {}

func g() {
	Command("x")
}
`
	findings, err = ScanExecFile("extensions/planted/methods.go", []byte(dotImport))
	if err != nil {
		t.Fatalf("ScanExecFile: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("method Command leaked into dot-import scope: got %v", findings)
	}
}

func TestExecExtensionsDirSkipsTestFilesAndVendoredDirs(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "extensions", "sample")
	if err := os.MkdirAll(filepath.Join(dir, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}

	nonTest := `package sample

import "os/exec"

func Run() {
	_ = exec.Command("sh")
}
`
	testFile := `package sample

import "os/exec"

func TestRun() {
	_ = exec.Command("sh")
}
`
	vendored := `package vendor

import "os/exec"

func Run() {
	_ = exec.Command("sh")
}
`
	files := map[string]string{
		filepath.Join(dir, "run.go"):           nonTest,
		filepath.Join(dir, "run_test.go"):      testFile,
		filepath.Join(dir, "vendor", "run.go"): vendored,
	}
	for path, src := range files {
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	findings, checked, err := ScanExecExtensionsDir(root)
	if err != nil {
		t.Fatalf("ScanExecExtensionsDir: %v", err)
	}
	if checked != 1 {
		t.Fatalf("checked = %d, want only the non-test file outside vendor", checked)
	}
	if len(findings) != 1 {
		t.Fatalf("expected exactly one finding from run.go, got %v", findings)
	}
	if findings[0].File != "extensions/sample/run.go" {
		t.Fatalf("finding file = %q, want extensions/sample/run.go", findings[0].File)
	}
}

func TestExecBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/ats/node.go":        1,
		"extensions/enkeep-memory/x.go": 2,
	}

	exact := []Finding{
		{File: "extensions/ats/node.go", Line: 657, Kind: KindNoContextExecCommand, Detail: "sh"},
		{File: "extensions/enkeep-memory/x.go", Line: 10, Kind: KindNoContextExecCommand, Detail: "a"},
		{File: "extensions/enkeep-memory/x.go", Line: 20, Kind: KindNoContextExecCommand, Detail: "b"},
	}
	problems, notices := EvaluateExecBaseline(exact, baseline)
	if len(problems) != 0 || len(notices) != 0 {
		t.Fatalf("exact baseline match failed: problems=%v notices=%v", problems, notices)
	}

	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/tool.go", Line: 12, Kind: KindNoContextExecCommand, Detail: "sh",
	})
	problems, notices = EvaluateExecBaseline(unlisted, baseline)
	if len(problems) != 1 || len(notices) != 0 ||
		!strings.Contains(problems[0], "extensions/new/tool.go") ||
		!strings.Contains(problems[0], "baseline allows 0") ||
		!strings.Contains(problems[0], "CommandContext") {
		t.Fatalf("unlisted file regression not caught: problems=%v notices=%v", problems, notices)
	}

	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/enkeep-memory/x.go", Line: 40, Kind: KindNoContextExecCommand, Detail: "c",
	})
	problems, notices = EvaluateExecBaseline(grown, baseline)
	if len(problems) != 1 || len(notices) != 0 ||
		!strings.Contains(problems[0], "extensions/enkeep-memory/x.go") ||
		!strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: problems=%v notices=%v", problems, notices)
	}

	// Cleaning calls up (got < limit) must pass: only a rise is blocking.
	shrunk := exact[2:]
	problems, notices = EvaluateExecBaseline(shrunk, baseline)
	if len(problems) != 0 {
		t.Fatalf("improvement below baseline must not fail: %v", problems)
	}
	if len(notices) != 2 {
		t.Fatalf("expected two non-blocking tighten notices, got %v", notices)
	}
	var sawA, sawB bool
	for _, n := range notices {
		switch {
		case strings.Contains(n, "extensions/ats/node.go") && strings.Contains(n, "1 -> 0"):
			sawA = true
		case strings.Contains(n, "extensions/enkeep-memory/x.go") && strings.Contains(n, "2 -> 1"):
			sawB = true
		}
		if !strings.Contains(n, ExecBaselineFilename) {
			t.Errorf("tighten notice must name the baseline file: %s", n)
		}
		if !strings.Contains(n, "UPDATE_EXECGUARD_BASELINE=1") {
			t.Errorf("tighten notice must name the update command: %s", n)
		}
	}
	if !sawA || !sawB {
		t.Fatalf("missing shrink guidance: ats=%v enkeep=%v in %v", sawA, sawB, notices)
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

// initExecBaseRepo builds a throwaway git repository with one commit containing
// the given files and disables hooks so the test is hermetic.
func initExecBaseRepo(t *testing.T, files map[string]string) string {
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

func TestReadExecBaselineAtBase(t *testing.T) {
	validBaseline := `{"description":"d","files":{"extensions/a.go":1}}`
	dir := initExecBaseRepo(t, map[string]string{
		ExecBaselinePath: validBaseline,
		"README.md":      "readme",
	})

	// The full repository path must resolve the baseline (the old bug looked at
	// <base>:noctx_exec_baseline.json and never found it).
	b, ok, err := readExecBaselineAtBase(dir, "HEAD")
	if err != nil || !ok {
		t.Fatalf("valid base read: ok=%v err=%v", ok, err)
	}
	if got := b.Files["extensions/a.go"]; got != 1 {
		t.Fatalf("parsed count = %d, want 1", got)
	}

	// A base tree confirmed not to contain the file is a benign introduction.
	absent := initExecBaseRepo(t, map[string]string{"README.md": "readme"})
	if _, ok, err := readExecBaselineAtBase(absent, "HEAD"); err != nil || ok {
		t.Fatalf("absent baseline: ok=%v err=%v, want ok=false err=nil", ok, err)
	}

	// A base ref that does not resolve must fail closed.
	if _, _, err := readExecBaselineAtBase(dir, "no-such-ref"); err == nil {
		t.Fatal("unknown base ref must fail closed")
	}

	// Invalid JSON in a present baseline must fail closed.
	invalid := initExecBaseRepo(t, map[string]string{
		ExecBaselinePath: "{not valid json",
	})
	if _, _, err := readExecBaselineAtBase(invalid, "HEAD"); err == nil ||
		!strings.Contains(err.Error(), "parse baseline") {
		t.Fatalf("invalid baseline JSON must fail closed, got %v", err)
	}

	// A non-git directory is a git error and must fail closed.
	if _, _, err := readExecBaselineAtBase(t.TempDir(), "HEAD"); err == nil {
		t.Fatal("non-git directory must fail closed")
	}

	// An empty ref means "no base requested" and is skipped quietly.
	if _, ok, err := readExecBaselineAtBase(dir, "  "); err != nil || ok {
		t.Fatalf("empty ref: ok=%v err=%v", ok, err)
	}
}

func TestLoadExecBaselineAtBaseWrapper(t *testing.T) {
	dir := initExecBaseRepo(t, map[string]string{
		ExecBaselinePath: `{"files":{"extensions/a.go":2}}`,
	})
	t.Setenv("CI_BASE_SHA", "HEAD")
	b, ok := loadExecBaselineAtBase(t, dir)
	if !ok || b.Files["extensions/a.go"] != 2 {
		t.Fatalf("wrapper valid read: ok=%v files=%v", ok, b.Files)
	}

	absent := initExecBaseRepo(t, map[string]string{"README.md": "x"})
	t.Setenv("CI_BASE_SHA", "HEAD")
	if _, ok := loadExecBaselineAtBase(t, absent); ok {
		t.Fatal("wrapper must report absent baseline without failing")
	}
}

// TestLoadExecBaselineAtBaseFailClosed runs the wrapper in a subprocess against
// a malformed base baseline, because t.Fatalf cannot be caught in-process.
func TestLoadExecBaselineAtBaseFailClosed(t *testing.T) {
	if os.Getenv("EXECGUARD_BASE_HELPER") == "1" {
		dir := os.Getenv("EXECGUARD_BASE_REPO")
		loadExecBaselineAtBase(t, dir)
		return
	}

	dir := initExecBaseRepo(t, map[string]string{
		ExecBaselinePath: "{broken",
	})
	cmd := exec.Command(os.Args[0], "-test.run=^TestLoadExecBaselineAtBaseFailClosed$")
	cmd.Env = append(os.Environ(),
		"EXECGUARD_BASE_HELPER=1",
		"EXECGUARD_BASE_REPO="+dir,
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
