package httpguard

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// regexGuardWriteTree creates a temporary extensions/ tree from package
// sources keyed by extension-relative path and returns the repository root.
func regexGuardWriteTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, src := range files {
		p := filepath.Join(root, "extensions", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func regexGuardScanTree(t *testing.T, files map[string]string) []regexGuardFinding {
	t.Helper()
	root := regexGuardWriteTree(t, files)
	findings, checked, err := regexGuardScanExtensionsDir(root)
	if err != nil {
		t.Fatalf("regexGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no files checked in temp tree")
	}
	return findings
}

func regexGuardKinds(findings []regexGuardFinding) []string {
	out := make([]string, 0, len(findings))
	for _, f := range findings {
		out = append(out, f.Kind)
	}
	return out
}

func regexGuardCountKind(findings []regexGuardFinding, kind string) int {
	n := 0
	for _, f := range findings {
		if f.Kind == kind {
			n++
		}
	}
	return n
}

func TestRegexGuardStaticPatternsAreSafe(t *testing.T) {
	src := map[string]string{
		"pkg/a.go": `package pkg

import (
	"regexp"
	re "regexp"
	. "regexp"
)

const whole = ` + "`a(b)+`" + `
const parts = "a" + "b"

var pkgConstRe = regexp.MustCompile(whole)
var concatRe = regexp.MustCompile("x" + parts + ` + "`y`" + `)
var quoteRe = regexp.MustCompile("pre" + regexp.QuoteMeta("user") + "post")
var quoteOnlyRe = re.MustCompile(regexp.QuoteMeta("user"))

func localConst() *regexp.Regexp {
	const p = "local" + "const"
	return MustCompile(p)
}

func concatLocal() *regexp.Regexp {
	const p = "a"
	return MustCompile(p + "b")
}
`,
	}
	if findings := regexGuardScanTree(t, src); len(findings) != 0 {
		t.Fatalf("expected no findings for static patterns, got %v", findings)
	}
}

func TestRegexGuardCrossFilePackageConst(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import "regexp"

const pattern = "from-a" + "x"
`,
		"pkg/b.go": `package pkg

import "regexp"

var re = regexp.MustCompile(pattern)

func f() *regexp.Regexp { return regexp.MustCompile(pattern + "!") }
`,
	}
	if findings := regexGuardScanTree(t, files); len(findings) != 0 {
		t.Fatalf("expected cross-file const resolution, got %v", findings)
	}
}

func TestRegexGuardDynamicMustCompile(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import "regexp"

var globalSource = "x"

func fromParam(pattern string) *regexp.Regexp {
	return regexp.MustCompile(pattern)
}

func fromLocalVar() *regexp.Regexp {
	p := "x"
	return regexp.MustCompile(p)
}

func fromCall() *regexp.Regexp {
	return regexp.MustCompile(globalSource)
}

var packageVarRe = regexp.MustCompile(globalSource)

func viaQuoteMeta(pattern string) *regexp.Regexp {
	return regexp.MustCompile("a" + regexp.QuoteMeta(pattern) + "b")
}
`,
	}
	findings := regexGuardScanTree(t, files)
	// Three function bodies plus the package-level var are dynamic; the
	// QuoteMeta template is safe.
	if got := regexGuardCountKind(findings, regexGuardKindDynamicMustCompile); got != 4 {
		t.Fatalf("expected 4 dynamic findings, got %d: %v", got, findings)
	}
}

func TestRegexGuardCompileWithoutMustIsSafe(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import "regexp"

func f(pattern string) (*regexp.Regexp, error) {
	return regexp.Compile(pattern)
}

func g(pattern string) (*regexp.Regexp, error) {
	return regexp.CompilePOSIX(pattern)
}
`,
	}
	if findings := regexGuardScanTree(t, files); len(findings) != 0 {
		t.Fatalf("Compile returns an error and must not be reported, got %v", findings)
	}
}

func TestRegexGuardImportAliasAndDot(t *testing.T) {
	files := map[string]string{
		"alias/a.go": `package alias

import re "regexp"

func f(p string) *re.Regexp { return re.MustCompile(p) }
`,
		"dot/a.go": `package dot

import . "regexp"

func f(p string) *Regexp { return MustCompile(p) }
`,
	}
	findings := regexGuardScanTree(t, files)
	if got := regexGuardCountKind(findings, regexGuardKindDynamicMustCompile); got != 2 {
		t.Fatalf("expected alias and dot dynamic findings, got %d: %v", got, findings)
	}
}

func TestRegexGuardLocalShadowIsNotRegexp(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import "regexp"

type fake struct{}

func (fake) MustCompile(string) int { return 0 }

func shadowedParam(regexp string) int {
	return regexp.MustCompile("a")
}

func shadowedLocal() int {
	regexp := fake{}
	return regexp.MustCompile("a")
}

func aliasShadow() int {
	re := fake{}
	return re.MustCompile("a")
}

var _ = regexp.MustCompile("still-regexp")
`,
	}
	// The final literal call is safe, so the whole tree must report nothing:
	// every MustCompile on a shadowed receiver is a different package.
	if findings := regexGuardScanTree(t, files); len(findings) != 0 {
		t.Fatalf("shadowed identifiers must not resolve to regexp, got %v", findings)
	}
}

func TestRegexGuardLoopCompileStatic(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import "regexp"

func f(items []string) {
	for _, s := range items {
		_ = regexp.MustCompile("a(" + "b)")
		_ = regexp.MatchString("x", s)
	}
}
`,
	}
	findings := regexGuardScanTree(t, files)
	if got := regexGuardCountKind(findings, regexGuardKindLoopCompile); got != 2 {
		t.Fatalf("expected 2 loop findings, got %d: %v", got, findings)
	}
	if got := regexGuardCountKind(findings, regexGuardKindDynamicMustCompile); got != 0 {
		t.Fatalf("static patterns must not be dynamic findings, got %v", findings)
	}
}

func TestRegexGuardLoopConstAndPOSIX(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import "regexp"

const p = "a+"

func f(n int) {
	for i := 0; i < n; i++ {
		_ = regexp.Compile(p)
		_ = regexp.MustCompilePOSIX("b")
	}
}
`,
	}
	findings := regexGuardScanTree(t, files)
	if got := regexGuardCountKind(findings, regexGuardKindLoopCompile); got != 2 {
		t.Fatalf("expected 2 loop findings, got %d: %v", got, findings)
	}
}

func TestRegexGuardDynamicPatternInLoopIsOnlyDynamic(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import "regexp"

func f(items []string, p string) {
	for _, s := range items {
		_ = s
		_ = regexp.MustCompile(p)
	}
}
`,
	}
	findings := regexGuardScanTree(t, files)
	if got := regexGuardCountKind(findings, regexGuardKindDynamicMustCompile); got != 1 {
		t.Fatalf("expected 1 dynamic finding, got %v", findings)
	}
	if got := regexGuardCountKind(findings, regexGuardKindLoopCompile); got != 0 {
		t.Fatalf("dynamic pattern is not a hoistable loop finding, got %v", findings)
	}
}

func TestRegexGuardLoopClosurePolicy(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import (
	"regexp"
	"sync"
)

func definedOnly(items []string) {
	for range items {
		fn := func() { _ = regexp.MustCompile("defined") }
		_ = fn
	}
}

func immediatelyInvoked(items []string) {
	for range items {
		func() { _ = regexp.MustCompile("iife") }()
	}
}

func onceDo(items []string, once sync.Once) {
	for range items {
		once.Do(func() { _ = regexp.MustCompile("once") })
	}
}

func quoteMetaTemplate(items []string) {
	for _, tag := range items {
		_ = regexp.MustCompile("a" + regexp.QuoteMeta(tag))
	}
}
`,
	}
	findings := regexGuardScanTree(t, files)
	// Only the immediately invoked literal runs each iteration. The defined
	// closure, sync.Once.Do and the QuoteMeta-varying template are excluded.
	if got := regexGuardCountKind(findings, regexGuardKindLoopCompile); got != 1 {
		t.Fatalf("expected exactly 1 loop finding (IIFE), got %d: %v", got, findings)
	}
	for _, f := range findings {
		if !strings.Contains(f.Detail, "iife") {
			t.Fatalf("unexpected finding: %v", f)
		}
	}
}

func TestRegexGuardRangeVarShadowsPackageConst(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import "regexp"

const p = "static"

func f(items []string) {
	for _, p := range items {
		_ = regexp.MustCompile(p)
	}
}
`,
	}
	findings := regexGuardScanTree(t, files)
	if got := regexGuardCountKind(findings, regexGuardKindDynamicMustCompile); got != 1 {
		t.Fatalf("range variable must shadow the package const: %v", findings)
	}
	if got := regexGuardCountKind(findings, regexGuardKindLoopCompile); got != 0 {
		t.Fatalf("dynamic range variable is not a static loop pattern: %v", findings)
	}
}

func TestRegexGuardPackageLevelCompileIsNotLoop(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import "regexp"

var re = regexp.MustCompile("static")

var onceRe = func() *regexp.Regexp { return regexp.MustCompile("init") }()
`,
	}
	if findings := regexGuardScanTree(t, files); len(findings) != 0 {
		t.Fatalf("package-level initializers are not loop findings: %v", findings)
	}
}

func TestRegexGuardBaselineDelta(t *testing.T) {
	prev := map[string]int{"extensions/a/x.go": 2, "extensions/b/y.go": 1, "extensions/c/z.go": 1}
	next := map[string]int{
		"extensions/a/x.go": 1, // shrink allowed
		"extensions/b/y.go": 1, // equal allowed
		// extensions/c/z.go removed entirely: allowed.
	}
	if problems := regexGuardBaselineDelta(prev, next); len(problems) != 0 {
		t.Fatalf("shrink/equal/removal should be allowed: %v", problems)
	}

	raised := map[string]int{"extensions/a/x.go": 3}
	if problems := regexGuardBaselineDelta(prev, raised); len(problems) != 1 ||
		!strings.Contains(problems[0], "may not rise") {
		t.Fatalf("expected a rise problem, got %v", problems)
	}

	newKey := map[string]int{"extensions/new.go": 1}
	if problems := regexGuardBaselineDelta(prev, newKey); len(problems) != 1 ||
		!strings.Contains(problems[0], "new baseline key") {
		t.Fatalf("expected a new-key problem, got %v", problems)
	}
}

func TestRegexGuardEvaluateBaseline(t *testing.T) {
	findings := []regexGuardFinding{
		{File: "extensions/a/x.go", Line: 1, Kind: regexGuardKindDynamicMustCompile},
		{File: "extensions/a/x.go", Line: 2, Kind: regexGuardKindLoopCompile},
	}
	problems, notices := regexGuardEvaluateBaseline(findings, map[string]int{
		"extensions/a/x.go": 1,
		"extensions/b/y.go": 3,
	})
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/a/x.go") {
		t.Fatalf("expected one over-limit problem, got %v", problems)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "extensions/b/y.go") {
		t.Fatalf("expected one stale notice, got %v", notices)
	}
}

func TestRegexGuardLoadBaselineAtBaseSHA(t *testing.T) {
	root := t.TempDir()
	baselineRel := filepath.Join("tools", "httpguard", regexGuardBaselineFilename)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, baselineRel)), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(regexGuardBaseline{Description: "d", Files: map[string]int{"extensions/a/x.go": 1}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, baselineRel), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "guard@example.invalid")
	run("config", "user.name", "Regex Guard Test")
	run("add", baselineRel)
	run("commit", "-qm", "baseline")
	sha, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(regexGuardBaseSHAEnv, strings.TrimSpace(string(sha)))

	b, ok, err := regexGuardLoadBaselineAtBase(root)
	if err != nil {
		t.Fatalf("load BASE_SHA baseline: %v", err)
	}
	if !ok {
		t.Fatal("expected BASE_SHA baseline to load")
	}
	if b.Files["extensions/a/x.go"] != 1 {
		t.Fatalf("unexpected baseline: %+v", b.Files)
	}
}

func TestRegexGuardLoadBaselineAtBaseMissingIsIntroducingPR(t *testing.T) {
	root := t.TempDir()
	// Not a git repository and no base file: the introducing PR has no prior
	// baseline and delta enforcement is skipped.
	_, ok, err := regexGuardLoadBaselineAtBase(root)
	if err != nil {
		t.Fatalf("missing baseline should not be a parse error: %v", err)
	}
	if ok {
		t.Fatal("missing base baseline must report absent")
	}
}

// TestRegexGuardExtensionsBaseline scans the real extensions/ tree and enforces
// the shrink-only baseline. Set UPDATE_REGEXGUARD_BASELINE=1 to regenerate it;
// regeneration refuses to raise counts versus the file or BASE_SHA.
func TestRegexGuardExtensionsBaseline(t *testing.T) {
	repoRoot := regexGuardFindRepoRoot(t)
	findings, checked, err := regexGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("regexGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no non-test Go files under extensions/ were checked")
	}

	baselinePath := filepath.Join(repoRoot, regexGuardBaselinePath)
	actual := regexGuardCountByFile(findings)

	if os.Getenv(regexGuardUpdateEnv) == "1" {
		if prev, err := regexGuardLoadBaseline(baselinePath); err == nil {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
		}
		prev, ok, err := regexGuardLoadBaselineAtBase(repoRoot)
		if err != nil {
			t.Fatalf("load base baseline: %v", err)
		}
		if ok {
			for _, problem := range regexGuardBaselineDelta(prev.Files, actual) {
				t.Fatalf("refusing to write a rising baseline vs base: %s", problem)
			}
		}
		baseline := regexGuardBaseline{Description: regexGuardBaselineDescription, Files: actual}
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselinePath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s with %d finding(s) across %d file(s)",
			regexGuardBaselineFilename, len(findings), len(actual))
		return
	}

	baseline, err := regexGuardLoadBaseline(baselinePath)
	if err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}
	t.Logf("checked %d non-test Go files under extensions/: %d finding(s) across %d file(s)",
		checked, len(findings), len(actual))

	prev, ok, err := regexGuardLoadBaselineAtBase(repoRoot)
	if err != nil {
		t.Fatalf("load base baseline: %v", err)
	}
	if ok {
		for _, problem := range regexGuardBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := regexGuardEvaluateBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Log(notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

// parseRegexGuardFile parses a single Go source into a regexGuardFile for
// white-box index/analyzer tests.
func parseRegexGuardFile(t *testing.T, src string) *regexGuardFile {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return &regexGuardFile{
		rel:  "pkg/x.go",
		fset: fset,
		file: file,
		imp:  regexGuardCollectImports(file),
	}
}

func regexGuardFirstFuncDecl(file *ast.File) *ast.FuncDecl {
	for _, decl := range file.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok {
			return fd
		}
	}
	return nil
}

func TestRegexGuardMultiValueConstPackageIndex(t *testing.T) {
	pf := parseRegexGuardFile(t, `package pkg

const (
	a, b = "first", "second"
	c, d
)
`)
	idx := regexGuardBuildPkgIndex([]*regexGuardFile{pf})
	want := map[string]string{"a": "first", "b": "second", "c": "first", "d": "second"}
	for name, value := range want {
		if got := idx.consts[name]; got != value {
			t.Errorf("const %s = %q, want %q", name, got, value)
		}
	}
}

func TestRegexGuardLocalMultiValueConst(t *testing.T) {
	a := &regexGuardAnalyzer{scopes: []map[string]regexGuardScopeEntry{{}}}
	names := []*ast.Ident{{Name: "a"}, {Name: "b"}}
	values := []ast.Expr{
		&ast.BasicLit{Kind: token.STRING, Value: `"first"`},
		&ast.BasicLit{Kind: token.STRING, Value: `"second"`},
	}
	a.declareConst(names, values)
	for name, want := range map[string]string{"a": "first", "b": "second"} {
		got, ok := a.lookupConst(name)
		if !ok || got != want {
			t.Errorf("local const %s = (%q,%v), want %q", name, got, ok, want)
		}
	}
}

func TestRegexGuardLocalConstImplicitValues(t *testing.T) {
	pf := parseRegexGuardFile(t, `package pkg

func f() {
	const (
		a, b = "first", "second"
		c, d
	)
	_ = a
	_ = b
	_ = c
	_ = d
}
`)
	fd := regexGuardFirstFuncDecl(pf.file)
	gd := fd.Body.List[0].(*ast.DeclStmt).Decl.(*ast.GenDecl)
	a := &regexGuardAnalyzer{
		imp:    pf.imp,
		idx:    &regexGuardPkgIndex{consts: map[string]string{}},
		scopes: []map[string]regexGuardScopeEntry{{}},
	}
	a.walkDecl(gd, 0)
	for name, want := range map[string]string{"a": "first", "b": "second", "c": "first", "d": "second"} {
		got, ok := a.lookupConst(name)
		if !ok || got != want {
			t.Errorf("local const %s = (%q,%v), want %q", name, got, ok, want)
		}
	}
}

// TestRegexGuardLocalSyncOnceObjects verifies local variables, short
// declarations and parameters typed sync.Once are resolved through their AST
// object and recognized as one-time Do receivers.
func TestRegexGuardLocalSyncOnceObjects(t *testing.T) {
	pf := parseRegexGuardFile(t, `package pkg

import "sync"

func f(items []string, paramOnce sync.Once) {
	var varOnce sync.Once
	shortOnce := sync.Once{}
	for range items {
		varOnce.Do(func() {})
		shortOnce.Do(func() {})
		paramOnce.Do(func() {})
	}
}
`)
	idx := regexGuardBuildPkgIndex([]*regexGuardFile{pf})
	a := &regexGuardAnalyzer{
		fset:        pf.fset,
		file:        pf.file,
		imp:         pf.imp,
		idx:         idx,
		scopes:      []map[string]regexGuardScopeEntry{{}},
		onceObjects: map[*ast.Object]bool{},
	}
	fd := regexGuardFirstFuncDecl(pf.file)
	a.walkFuncDecl(fd)

	calls := 0
	ast.Inspect(pf.file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, isSel := call.Fun.(*ast.SelectorExpr)
		if !isSel || sel.Sel.Name != "Do" {
			return true
		}
		calls++
		if !a.isSyncOnceDoCall(call) {
			t.Errorf("line %d: expected local sync.Once.Do to be recognized", pf.fset.Position(call.Pos()).Line)
		}
		return true
	})
	if calls != 3 {
		t.Fatalf("expected 3 Do calls, got %d", calls)
	}
}

// TestRegexGuardNonStandardSyncImportNotOnce ensures a third-party import whose
// path base is "sync" is not mistaken for the standard library sync package.
func TestRegexGuardNonStandardSyncImportNotOnce(t *testing.T) {
	pf := parseRegexGuardFile(t, `package pkg

import mysync "example.com/foo/sync"

func f(items []string) {
	var once mysync.Once
	for range items {
		once.Do(func() {})
	}
}
`)
	if pf.imp.syncAliases["mysync"] {
		t.Fatal("non-standard example.com/foo/sync must not register a sync alias")
	}
	idx := regexGuardBuildPkgIndex([]*regexGuardFile{pf})
	a := &regexGuardAnalyzer{
		fset:        pf.fset,
		file:        pf.file,
		imp:         pf.imp,
		idx:         idx,
		scopes:      []map[string]regexGuardScopeEntry{{}},
		onceObjects: map[*ast.Object]bool{},
	}
	fd := regexGuardFirstFuncDecl(pf.file)
	a.walkFuncDecl(fd)
	ast.Inspect(pf.file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, isSel := call.Fun.(*ast.SelectorExpr); isSel && sel.Sel.Name == "Do" {
			if a.isSyncOnceDoCall(call) {
				t.Fatal("non-standard sync-like receiver must not be treated as sync.Once")
			}
		}
		return true
	})
}

func TestRegexGuardForCondAndPostAreLoop(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import "regexp"

func f(s string, n int) {
	for regexp.MatchString("a", s) {
		_ = n
	}
	for i := 0; i < 1; i = n {
		_ = i
	}
	for i := 0; i < n; regexp.MatchString("b", s) {
		_ = i
	}
}
`,
	}
	findings := regexGuardScanTree(t, files)
	if got := regexGuardCountKind(findings, regexGuardKindLoopCompile); got != 2 {
		t.Fatalf("expected cond and post compile findings (2), got %d: %v", got, findings)
	}
}

func TestRegexGuardLoadBaselineAtBaseInvalidJSON(t *testing.T) {
	root := t.TempDir()
	baselineRel := filepath.Join("tools", "httpguard", regexGuardBaselineFilename)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, baselineRel)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, baselineRel), []byte("{not valid json"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "guard@example.invalid")
	run("config", "user.name", "Regex Guard Test")
	run("add", baselineRel)
	run("commit", "-qm", "bad baseline")
	sha, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(regexGuardBaseSHAEnv, strings.TrimSpace(string(sha)))

	_, ok, err := regexGuardLoadBaselineAtBase(root)
	if err == nil {
		t.Fatal("expected malformed base baseline to return an error")
	}
	if ok {
		t.Fatal("malformed baseline must not be reported as loaded")
	}
}

// TestRegexGuardOnceDoClosureInnerLoop is entered at the non-loop depth zero:
// a for loop compiled inside sync.Once.Do still runs its regexp compile on
// every iteration, so it must be reported even though the Once closure itself
// runs once.
func TestRegexGuardOnceDoClosureInnerLoop(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import (
	"regexp"
	"sync"
)

type W struct {
	once sync.Once
}

func (w *W) run() {
	for i := 0; i < 2; i++ {
		w.once.Do(func() {
			for j := 0; j < 2; j++ {
				_ = regexp.MustCompile("pattern")
			}
		})
	}
}
`,
	}
	findings := regexGuardScanTree(t, files)
	if got := regexGuardCountKind(findings, regexGuardKindLoopCompile); got != 1 {
		t.Fatalf("expected the compile inside the Once closure loop reported once, got %d: %v", got, findings)
	}
}

// TestRegexGuardCanonicalLazyReWrapperAllowed recognizes the platform's
// lazyre primitive (server/internal/lazyre and its verbatim extension copies):
// the one-time compile of the constructor src inside once.Do is the sanctioned
// wrapper, and package-level lazyre.New("literal") call sites are the supported
// pattern. Neither yields a finding.
func TestRegexGuardCanonicalLazyReWrapperAllowed(t *testing.T) {
	files := map[string]string{
		"widget/internal/lazyre/lazyre.go": `package lazyre

import (
	"regexp"
	"sync"
)

type Regexp struct {
	src   string
	once  sync.Once
	rx    *regexp.Regexp
	gate  *gate
}

func New(src string) *Regexp {
	r := &Regexp{src: src}
	return r
}

func (r *Regexp) Regexp() *regexp.Regexp {
	r.once.Do(func() {
		r.rx = regexp.MustCompile(r.src)
	})
	return r.rx
}
`,
		"widget/internal/widget/widget.go": `package widget

import "github.com/nwverse/persona-extensions/extensions/widget/internal/lazyre"

var refRE = lazyre.New(` + "`^$`" + `)

func Use(s string) bool { return refRE.MatchString(s) }
`,
	}
	if findings := regexGuardScanTree(t, files); len(findings) != 0 {
		t.Fatalf("canonical lazyre wrapper and package-level literal New must be allowed, got %v", findings)
	}
}

// TestRegexGuardNonCanonicalOnceClosureStillDynamic keeps the exemption
// narrow: a sync.Once closure that compiles a dynamic field in a package that
// does not define the canonical New constructor is still a dynamic compile.
func TestRegexGuardNonCanonicalOnceClosureStillDynamic(t *testing.T) {
	files := map[string]string{
		"pkg/a.go": `package pkg

import (
	"regexp"
	"sync"
)

type Cache struct {
	pattern string
	once    sync.Once
	rx      *regexp.Regexp
}

func (c *Cache) get() *regexp.Regexp {
	c.once.Do(func() {
		c.rx = regexp.MustCompile(c.pattern)
	})
	return c.rx
}
`,
	}
	findings := regexGuardScanTree(t, files)
	if got := regexGuardCountKind(findings, regexGuardKindDynamicMustCompile); got != 1 {
		t.Fatalf("expected the non-canonical dynamic Once compile reported, got %d: %v", got, findings)
	}
}
