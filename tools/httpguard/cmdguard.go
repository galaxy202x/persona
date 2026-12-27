// cmdguard.go enforces a narrow command-injection contract across top-level
// extensions/: a shell interpreter (sh, bash, cmd, PowerShell, ...) must never
// receive a dynamically constructed script through its -c/-Command flag.
//
// It is independent of the context-propagation guard in execguard.go: this
// file only reasons about shell-script concatenation, never about whether a
// context was passed. It reuses the package-wide Finding, Baseline and
// shrink-only ratchet helpers from httpguard.go.
//
// All declarations introduced here carry the CmdGuard/cmdGuard prefix so they
// cannot collide with this package's other guards or with in-flight PRs.
package httpguard

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// KindCmdGuardDynamicShellCommand classifies a shell -c/-Command invocation
// whose script argument is not a compile-time string constant.
const KindCmdGuardDynamicShellCommand FindingKind = "exec_dynamic_shell_command"

// CmdGuardBaselineFilename is the shrink-only baseline for dynamic shell
// scripts.
const CmdGuardBaselineFilename = "insecure_exec_baseline.json"

// CmdGuardBaselinePath is the repository-relative baseline path read at a base ref.
const CmdGuardBaselinePath = "tools/httpguard/" + CmdGuardBaselineFilename

const cmdGuardBaselineDescription = "Shrink-only baseline of shell interpreter invocations (-c/-Command) whose script argument is not a compile-time string constant in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Pass a literal script with $1 positional parameters for variables, or use exec.CommandContext(ctx, binary, args...) with an argument array."

// cmdGuardShellFamily identifies the command-line dialect of a shell binary.
type cmdGuardShellFamily int

const (
	cmdGuardShellNone cmdGuardShellFamily = iota
	cmdGuardShellUnix
	cmdGuardShellCmd
	cmdGuardShellPowerShell
)

// cmdGuardBinding records one name in a scope. A constant binding carries its
// evaluated string value; a variable/parameter binding is not static.
type cmdGuardBinding struct {
	isConst bool
	value   string
}

// cmdGuardAnalyzer collects shell-script injection findings for one Go file,
// keeping block/function scopes separate so a local shadow of the imported
// os/exec name is not mistaken for the package selector.
type cmdGuardAnalyzer struct {
	fset    *token.FileSet
	relPath string

	aliases map[string]bool
	dot     bool

	// scopes is the scope chain; the last map is the current scope.
	scopes []map[string]cmdGuardBinding

	// pkgConsts maps every string constant declared in the same package
	// (across files) to its evaluated value. It is built from the package's
	// non-test files and keyed by name only: an ast.Ident.Obj lookup must NOT
	// be used to gate cross-file constants, because the parser leaves Obj nil
	// for references resolved in another file.
	pkgConsts map[string]string

	findings []Finding
}

// CmdGuardScanFile parses a single Go source buffer and returns every dynamic
// shell-command finding. Package-level constants declared in the same file are
// available; cross-file constants require CmdGuardScanPackage.
func CmdGuardScanFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	pkgConsts := cmdGuardCollectFileConsts(file)
	a := cmdGuardNewAnalyzer(fset, relPath, pkgConsts)
	a.scanFile(file)
	return a.findings, nil
}

// CmdGuardScanPackage scans every non-test Go file of one package directory,
// making package-level string constants declared in one file resolvable in the
// others. The dirRel path is repository-relative (e.g. "extensions/ats").
func CmdGuardScanPackage(dirRel string, files map[string][]byte) ([]Finding, error) {
	// Two passes: collect every package-level constant expression first, then
	// evaluate with references across files resolved.
	rawConsts := map[string]ast.Expr{}
	parsed := map[string]*ast.File{}
	fset := token.NewFileSet()
	for _, name := range sortedCmdGuardKeys(files) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, files[name], 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s/%s: %w", dirRel, name, err)
		}
		parsed[name] = file
		for n, expr := range cmdGuardFileConstExprs(file) {
			rawConsts[n] = expr
		}
	}
	pkgConsts := map[string]string{}
	for name, expr := range rawConsts {
		if value, ok := cmdGuardEvalConstExpr(expr, rawConsts, map[string]bool{name: true}); ok {
			pkgConsts[name] = value
		}
	}

	var findings []Finding
	for _, name := range sortedCmdGuardKeys(parsed) {
		rel := dirRel + "/" + name
		a := cmdGuardNewAnalyzer(fset, rel, pkgConsts)
		a.scanFile(parsed[name])
		findings = append(findings, a.findings...)
	}
	sortCmdGuardFindings(findings)
	return findings, nil
}

// CmdGuardScanExtensionsDir walks the extensions directory under repoRoot and
// returns findings for all non-test Go files, mirroring ScanExecExtensionsDir.
// Files are grouped by package directory so cross-file constants resolve.
func CmdGuardScanExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	type pkgFiles struct {
		dir   string
		files map[string][]byte
	}
	byDir := map[string]*pkgFiles{}
	var dirs []string
	checked := 0

	err := filepath.WalkDir(extRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		dirRel := filepath.ToSlash(filepath.Dir(rel))
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		checked++
		pkg, ok := byDir[dirRel]
		if !ok {
			pkg = &pkgFiles{dir: dirRel, files: map[string][]byte{}}
			byDir[dirRel] = pkg
			dirs = append(dirs, dirRel)
		}
		pkg.files[name] = src
		return nil
	})
	if err != nil {
		return nil, checked, err
	}

	var findings []Finding
	slices.Sort(dirs)
	for _, dirRel := range dirs {
		pkgFindings, err := CmdGuardScanPackage(dirRel, byDir[dirRel].files)
		if err != nil {
			return nil, checked, err
		}
		findings = append(findings, pkgFindings...)
	}
	sortCmdGuardFindings(findings)
	return findings, checked, nil
}

// CmdGuardEvaluateBaseline compares scanned findings against the baseline.
// Only a count above its baseline is blocking; improving below baseline yields
// a non-blocking tighten notice.
func CmdGuardEvaluateBaseline(findings []Finding, baseline map[string]int) (problems []string, notices []string) {
	actual := CountByFile(findings)
	byFile := map[string][]Finding{}
	for _, f := range findings {
		byFile[f.File] = append(byFile[f.File], f)
	}

	seen := map[string]bool{}
	var files []string
	for f := range actual {
		seen[f] = true
		files = append(files, f)
	}
	for f := range baseline {
		if !seen[f] {
			files = append(files, f)
		}
	}
	slices.Sort(files)

	for _, file := range files {
		got := actual[file]
		limit := baseline[file]
		switch {
		case got > limit:
			var details []string
			for _, f := range byFile[file] {
				details = append(details, f.String())
			}
			problems = append(problems, fmt.Sprintf(
				"%s: found %d dynamic shell script invocation(s), baseline allows %d (%s); keep the script a static literal and pass variables as $1 positional arguments, or pass an argument array to exec.CommandContext",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_CMDGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, CmdGuardBaselineFilename,
			))
		}
	}
	return problems, notices
}

// CmdGuardFindRepoRoot walks upward from the current working directory until
// it finds the repository root (the directory containing both extensions/ and
// tools/httpguard/). Using os.Getwd keeps the lookup working under -trimpath
// and regardless of where the test binary is launched from.
func CmdGuardFindRepoRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	dir := wd
	for {
		if isDir(filepath.Join(dir, "extensions")) && isDir(filepath.Join(dir, "tools", "httpguard")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return wd
		}
		dir = parent
	}
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func cmdGuardNewAnalyzer(fset *token.FileSet, relPath string, pkgConsts map[string]string) *cmdGuardAnalyzer {
	return &cmdGuardAnalyzer{
		fset:      fset,
		relPath:   relPath,
		aliases:   map[string]bool{},
		scopes:    []map[string]cmdGuardBinding{{}},
		pkgConsts: pkgConsts,
	}
}

func (a *cmdGuardAnalyzer) scanFile(file *ast.File) {
	a.collectImports(file)

	// Package-level declarations live in the outermost scope. Methods are
	// excluded: a receiver name must not shadow the package alias for unrelated
	// functions (see execguard.go for the same reasoning).
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				a.declare(d.Name.Name, cmdGuardBinding{})
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				// Package-level constants resolve through pkgConsts (which
				// spans files); do not register them here, or an unevaluated
				// binding would shadow that table. Only variables and funcs
				// bind in the root scope for shadowing.
				if d.Tok == token.CONST {
					continue
				}
				for _, name := range vs.Names {
					a.declare(name.Name, cmdGuardBinding{})
				}
			}
		}
	}

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				a.scanFunction(d.Recv, d.Type.Params, d.Type.Results, d.Body)
			}
		case *ast.GenDecl:
			// Package-level variable initializers may launch a shell.
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, value := range vs.Values {
					a.walk(value)
				}
			}
		}
	}
}

func (a *cmdGuardAnalyzer) collectImports(file *ast.File) {
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath != "os/exec" {
			continue
		}
		if spec.Name == nil {
			a.aliases["exec"] = true
			continue
		}
		switch spec.Name.Name {
		case "_":
		case ".":
			a.dot = true
		default:
			a.aliases[spec.Name.Name] = true
		}
	}
}

func (a *cmdGuardAnalyzer) pushScope() {
	a.scopes = append(a.scopes, map[string]cmdGuardBinding{})
}

func (a *cmdGuardAnalyzer) popScope() {
	a.scopes = a.scopes[:len(a.scopes)-1]
}

func (a *cmdGuardAnalyzer) declare(name string, binding cmdGuardBinding) {
	if name == "" || name == "_" {
		return
	}
	a.scopes[len(a.scopes)-1][name] = binding
}

// shadowed reports whether name is bound by a local/function/block scope.
func (a *cmdGuardAnalyzer) shadowed(name string) bool {
	for i := len(a.scopes) - 1; i >= 0; i-- {
		if _, ok := a.scopes[i][name]; ok {
			return true
		}
	}
	return false
}

func (a *cmdGuardAnalyzer) declareFieldList(list *ast.FieldList) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		for _, name := range field.Names {
			a.declare(name.Name, cmdGuardBinding{})
		}
	}
}

func (a *cmdGuardAnalyzer) scanFunction(recv, params, results *ast.FieldList, body *ast.BlockStmt) {
	a.pushScope()
	a.declareFieldList(recv)
	a.declareFieldList(params)
	a.declareFieldList(results)
	a.walk(body)
	a.popScope()
}

// walk traverses a node in source order, keeping block, function-literal and
// control-statement scopes independent.
func (a *cmdGuardAnalyzer) walk(n ast.Node) {
	ast.Inspect(n, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.BlockStmt:
			a.pushScope()
			for _, stmt := range x.List {
				a.walk(stmt)
			}
			a.popScope()
			return false
		case *ast.FuncLit:
			a.pushScope()
			a.declareFieldList(x.Type.Params)
			a.declareFieldList(x.Type.Results)
			a.walk(x.Body)
			a.popScope()
			return false
		case *ast.AssignStmt:
			a.handleAssign(x)
			return false
		case *ast.DeclStmt:
			a.handleDeclStmt(x)
			return false
		case *ast.RangeStmt:
			a.handleRange(x)
			return false
		case *ast.ForStmt:
			a.pushScope()
			if x.Init != nil {
				a.walk(x.Init)
			}
			if x.Cond != nil {
				a.walk(x.Cond)
			}
			a.walk(x.Body)
			if x.Post != nil {
				a.walk(x.Post)
			}
			a.popScope()
			return false
		case *ast.IfStmt:
			a.pushScope()
			if x.Init != nil {
				a.walk(x.Init)
			}
			a.walk(x.Cond)
			a.walk(x.Body)
			if x.Else != nil {
				a.walk(x.Else)
			}
			a.popScope()
			return false
		case *ast.SwitchStmt:
			a.pushScope()
			if x.Init != nil {
				a.walk(x.Init)
			}
			if x.Tag != nil {
				a.walk(x.Tag)
			}
			a.walk(x.Body)
			a.popScope()
			return false
		case *ast.TypeSwitchStmt:
			a.pushScope()
			if x.Init != nil {
				a.walk(x.Init)
			}
			a.walk(x.Assign)
			if guard, ok := x.Assign.(*ast.AssignStmt); ok {
				if ident, ok := guard.Lhs[0].(*ast.Ident); ok {
					a.declare(ident.Name, cmdGuardBinding{})
				}
			}
			a.walk(x.Body)
			a.popScope()
			return false
		case *ast.CaseClause:
			a.pushScope()
			for _, expr := range x.List {
				a.walk(expr)
			}
			for _, stmt := range x.Body {
				a.walk(stmt)
			}
			a.popScope()
			return false
		case *ast.CallExpr:
			a.checkCall(x)
		case *ast.CompositeLit:
			a.checkCmdLiteral(x)
		}
		return true
	})
}

func (a *cmdGuardAnalyzer) handleAssign(stmt *ast.AssignStmt) {
	// RHS is evaluated against the pre-assignment scope.
	for _, rhs := range stmt.Rhs {
		a.walk(rhs)
	}
	for _, lhs := range stmt.Lhs {
		a.walk(lhs)
		if ident, ok := lhs.(*ast.Ident); ok && stmt.Tok == token.DEFINE {
			a.declare(ident.Name, cmdGuardBinding{})
		}
	}
}

func (a *cmdGuardAnalyzer) handleDeclStmt(stmt *ast.DeclStmt) {
	gen, ok := stmt.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for _, value := range vs.Values {
			a.walk(value)
		}
		isConst := gen.Tok == token.CONST
		for i, name := range vs.Names {
			binding := cmdGuardBinding{}
			if isConst && i < len(vs.Values) {
				if value, ok := a.evalLocalConst(vs.Values[i]); ok {
					binding = cmdGuardBinding{isConst: true, value: value}
				}
			}
			a.declare(name.Name, binding)
		}
	}
}

func (a *cmdGuardAnalyzer) handleRange(stmt *ast.RangeStmt) {
	a.walk(stmt.X)
	a.pushScope()
	if key, ok := stmt.Key.(*ast.Ident); ok {
		a.declare(key.Name, cmdGuardBinding{})
	}
	if value, ok := stmt.Value.(*ast.Ident); ok {
		a.declare(value.Name, cmdGuardBinding{})
	}
	a.walk(stmt.Body)
	a.popScope()
}

// isExecSelector reports whether a selector expression resolves to the
// imported os/exec package under the current scope shadowing.
func (a *cmdGuardAnalyzer) isExecSelector(sel *ast.SelectorExpr) bool {
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return !a.shadowed(pkg.Name) && a.aliases[pkg.Name]
}

func (a *cmdGuardAnalyzer) checkCall(call *ast.CallExpr) {
	var nameArgIndex int
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if !a.isExecSelector(fun) {
			return
		}
		switch fun.Sel.Name {
		case "Command":
			nameArgIndex = 0
		case "CommandContext":
			nameArgIndex = 1
		default:
			return
		}
	case *ast.Ident:
		if !a.dot || a.shadowed(fun.Name) {
			return
		}
		switch fun.Name {
		case "Command":
			nameArgIndex = 0
		case "CommandContext":
			nameArgIndex = 1
		default:
			return
		}
	default:
		return
	}

	if nameArgIndex >= len(call.Args) {
		return
	}
	nameExpr := cmdGuardUnparen(call.Args[nameArgIndex])
	name, ok := a.staticString(nameExpr)
	if !ok {
		// The binary is a variable or otherwise not statically known; do not
		// guess that it is a shell. This keeps the guard zero-false-positive on
		// the common exec.CommandContext(ctx, bin, args...) pattern.
		return
	}
	args := call.Args[nameArgIndex+1:]
	a.inspectShellArgs(name, args, call.Pos())
}

// checkCmdLiteral flags &exec.Cmd{Path: "/bin/sh", Args: []string{..., dyn}}.
func (a *cmdGuardAnalyzer) checkCmdLiteral(lit *ast.CompositeLit) {
	if !a.isCmdType(lit.Type) {
		return
	}

	var pathExpr, argsExpr ast.Expr
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch key.Name {
		case "Path":
			pathExpr = kv.Value
		case "Args":
			argsExpr = kv.Value
		}
	}

	// The executable may come from Path or, when Path is empty, from Args[0]
	// (argv[0]) as os/exec does when Path is unset.
	name := ""
	if pathExpr != nil {
		if v, ok := a.staticString(cmdGuardUnparen(pathExpr)); ok {
			name = v
		}
	}

	var argExprs []ast.Expr
	if argsLit, ok := argsExpr.(*ast.CompositeLit); ok {
		argExprs = argsLit.Elts
	}
	if name == "" && len(argExprs) > 0 {
		if v, ok := a.staticString(cmdGuardUnparen(argExprs[0])); ok {
			name = v
		}
	}
	if name == "" {
		return
	}
	// Cmd.Args includes argv[0] (the command name), whereas inspectShellArgs
	// expects the arguments after the executable, matching exec.Command's
	// variadic args. Strip argv[0] so an "env" argv[0] is not mistaken for the
	// first real command token (which would resolve to no shell family).
	shellArgs := argExprs
	if len(argExprs) > 0 {
		shellArgs = argExprs[1:]
	}
	a.inspectShellArgs(name, shellArgs, lit.Pos())
}

func (a *cmdGuardAnalyzer) isCmdType(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name == "Cmd" && a.isExecSelector(t)
	case *ast.Ident:
		return a.dot && t.Name == "Cmd" && !a.shadowed(t.Name)
	default:
		return false
	}
}

// inspectShellArgs resolves the shell family (including an "env" prefix) and
// reports a dynamic script following a command flag.
func (a *cmdGuardAnalyzer) inspectShellArgs(name string, args []ast.Expr, fallbackPos token.Pos) {
	family := cmdGuardShellFamilyOf(name)
	shellArgs := args

	if family == cmdGuardShellNone {
		if cmdGuardBaseName(name) != "env" {
			return
		}
		// env may carry its own options (-i, -u VAR, -C DIR, -S STRING) and
		// NAME=value assignments (e.g. SHELL=/bin/bash). Skip all of them and
		// classify only the first real command token. Later arguments belong
		// to that command and must not be scanned for another shell word: an
		// ssh remote command line can end in a token such as "cmd".
		for i := 0; i < len(args); {
			tok, ok := a.staticString(cmdGuardUnparen(args[i]))
			if !ok {
				// A non-static token cannot be an assignment or option; skip
				// it best-effort and keep looking for a static command.
				i++
				continue
			}
			switch {
			case tok == "--":
				i++
			case strings.Contains(tok, "="):
				// Environment assignment, e.g. SHELL=/bin/bash. Its basename
				// must not be mistaken for the executable.
				i++
			case strings.HasPrefix(tok, "-"):
				if cmdGuardEnvOptionConsumesValue(tok) {
					i += 2 // option plus its separate value
				} else {
					i++
				}
			default:
				family = cmdGuardShellFamilyOf(tok)
				shellArgs = args[i+1:]
				i = len(args)
			}
		}
		if family == cmdGuardShellNone {
			return
		}
	}

	for i, arg := range shellArgs {
		tok, ok := a.staticString(cmdGuardUnparen(arg))
		if !ok {
			continue
		}
		nextIsScript, found := cmdGuardCommandFlag(family, tok)
		if !found {
			continue
		}
		if !nextIsScript || i+1 >= len(shellArgs) {
			return
		}
		scriptExpr := cmdGuardUnparen(shellArgs[i+1])
		if a.isStaticScript(scriptExpr) {
			// A literal or constant script, including one that receives
			// variables through $1 positional parameters, is safe.
			return
		}
		pos := scriptExpr.Pos()
		if pos == token.NoPos {
			pos = fallbackPos
		}
		a.findings = append(a.findings, Finding{
			File:   a.relPath,
			Line:   a.fset.Position(pos).Line,
			Kind:   KindCmdGuardDynamicShellCommand,
			Detail: "shell command flag is followed by a non-constant script argument; keep the script static and pass data through $1 positional arguments, or use an argument array",
		})
		return
	}
}

// isStaticScript reports whether the script expression is a pure string
// literal or a reference to a string constant (local or package-wide).
func (a *cmdGuardAnalyzer) isStaticScript(expr ast.Expr) bool {
	switch x := expr.(type) {
	case *ast.BasicLit:
		return x.Kind == token.STRING
	case *ast.Ident:
		_, ok := a.constValue(x.Name)
		return ok
	default:
		// Binary concatenation, calls (fmt.Sprintf), variables, selectors
		// and slice spreads are all dynamic.
		return false
	}
}

// constValue resolves a constant name through the scope chain and then the
// package-wide (cross-file) constant table. It deliberately does not consult
// ast.Ident.Obj: cross-file constant references have a nil Obj in a
// single-file parse.
func (a *cmdGuardAnalyzer) constValue(name string) (string, bool) {
	for i := len(a.scopes) - 1; i >= 0; i-- {
		if binding, ok := a.scopes[i][name]; ok {
			if binding.isConst {
				return binding.value, true
			}
			return "", false
		}
	}
	if value, ok := a.pkgConsts[name]; ok {
		return value, true
	}
	return "", false
}

func (a *cmdGuardAnalyzer) evalLocalConst(expr ast.Expr) (string, bool) {
	return a.evalConstWith(expr, map[string]ast.Expr{}, map[string]bool{})
}

func (a *cmdGuardAnalyzer) evalConstWith(expr ast.Expr, raw map[string]ast.Expr, visiting map[string]bool) (string, bool) {
	switch x := expr.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(x.Value)
		if err != nil {
			return "", false
		}
		return value, true
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		left, ok := a.evalConstWith(x.X, raw, visiting)
		if !ok {
			return "", false
		}
		right, ok := a.evalConstWith(x.Y, raw, visiting)
		if !ok {
			return "", false
		}
		return left + right, true
	case *ast.Ident:
		if value, ok := a.constValue(x.Name); ok {
			return value, true
		}
		if rawExpr, ok := raw[x.Name]; ok && !visiting[x.Name] {
			visiting[x.Name] = true
			defer delete(visiting, x.Name)
			return a.evalConstWith(rawExpr, raw, visiting)
		}
		return "", false
	default:
		return "", false
	}
}

// cmdGuardCollectFileConsts builds the same-file package constant table used
// by the single-file entry point.
func cmdGuardCollectFileConsts(file *ast.File) map[string]string {
	raw := cmdGuardFileConstExprs(file)
	out := map[string]string{}
	for name, expr := range raw {
		if value, ok := cmdGuardEvalConstExpr(expr, raw, map[string]bool{name: true}); ok {
			out[name] = value
		}
	}
	return out
}

func cmdGuardFileConstExprs(file *ast.File) map[string]ast.Expr {
	out := map[string]ast.Expr{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i < len(vs.Values) {
					out[name.Name] = vs.Values[i]
				}
			}
		}
	}
	return out
}

// cmdGuardEvalConstExpr evaluates a compile-time string constant expression
// (string literals and + concatenation of constants).
func cmdGuardEvalConstExpr(expr ast.Expr, raw map[string]ast.Expr, visiting map[string]bool) (string, bool) {
	switch x := expr.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(x.Value)
		if err != nil {
			return "", false
		}
		return value, true
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		left, ok := cmdGuardEvalConstExpr(x.X, raw, visiting)
		if !ok {
			return "", false
		}
		right, ok := cmdGuardEvalConstExpr(x.Y, raw, visiting)
		if !ok {
			return "", false
		}
		return left + right, true
	case *ast.Ident:
		rawExpr, ok := raw[x.Name]
		if !ok || visiting[x.Name] {
			return "", false
		}
		visiting[x.Name] = true
		defer delete(visiting, x.Name)
		return cmdGuardEvalConstExpr(rawExpr, raw, visiting)
	default:
		return "", false
	}
}

func cmdGuardBaseName(p string) string {
	return path.Base(strings.ReplaceAll(p, "\\", "/"))
}

// cmdGuardShellFamilyOf maps a binary name or path to its shell dialect.
func cmdGuardShellFamilyOf(name string) cmdGuardShellFamily {
	base := strings.ToLower(cmdGuardBaseName(name))
	base = strings.TrimSuffix(base, ".exe")
	switch base {
	case "sh", "bash", "zsh", "dash", "ksh", "ash":
		return cmdGuardShellUnix
	case "cmd":
		return cmdGuardShellCmd
	case "powershell", "pwsh":
		return cmdGuardShellPowerShell
	default:
		return cmdGuardShellNone
	}
}

// cmdGuardCommandFlag reports whether token is the shell's command-string
// flag and whether the script is the following argument.
func cmdGuardCommandFlag(family cmdGuardShellFamily, token string) (scriptIsNext bool, found bool) {
	switch family {
	case cmdGuardShellUnix:
		if !strings.HasPrefix(token, "-") || strings.HasPrefix(token, "--") || len(token) < 2 {
			return false, false
		}
		rest := token[1:]
		// A single-dash cluster of letters (e.g. -c, -lc, -ec, -ce, -cl,
		// -cx) may combine c with other options. POSIX shells still take the
		// command string from the next argument whenever the cluster contains
		// c; the remainder after c is not an inline script. A token carrying
		// '=' (e.g. an attached -o value) is not such a cluster.
		if strings.Contains(rest, "=") || !cmdGuardAllLetters(rest) {
			return false, false
		}
		if strings.IndexByte(rest, 'c') < 0 {
			return false, false
		}
		return true, true
	case cmdGuardShellCmd:
		t := strings.ToLower(token)
		if t == "/c" || t == "//c" {
			return true, true
		}
		return false, false
	case cmdGuardShellPowerShell:
		t := strings.ToLower(strings.TrimLeft(token, "-"))
		switch t {
		case "command", "encodedcommand", "c", "ec", "enc":
			return true, true
		default:
			return false, false
		}
	default:
		return false, false
	}
}

// cmdGuardAllLetters reports whether s consists solely of ASCII letters.
func cmdGuardAllLetters(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

// cmdGuardEnvOptionConsumesValue reports whether the exact env option token
// takes its value as the following argument. Attached forms (-uNAME, --unset=x)
// are skipped as a single token instead.
func cmdGuardEnvOptionConsumesValue(token string) bool {
	switch token {
	case "-u", "--unset", "-C", "--chdir", "-S", "--split-string":
		return true
	default:
		return false
	}
}

func cmdGuardUnparen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func (a *cmdGuardAnalyzer) staticString(expr ast.Expr) (string, bool) {
	expr = cmdGuardUnparen(expr)
	switch x := expr.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(x.Value)
		if err != nil {
			return "", false
		}
		return value, true
	case *ast.Ident:
		return a.constValue(x.Name)
	default:
		return "", false
	}
}

func sortCmdGuardFindings(findings []Finding) {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		return findings[i].Kind < findings[j].Kind
	})
}

func sortedCmdGuardKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// --- baseline-at-base read (shrink-only anti-rise) ---

// cmdGuardReadBaselineAtBase reads the baseline from the full repository path
// at baseRef. A missing base commit, git failure, unreadable file or invalid
// JSON fails closed; only a base tree confirmed not to contain the file yields
// ok=false (the PR introducing the ratchet).
func cmdGuardReadBaselineAtBase(repoRoot, baseRef string) (Baseline, bool, error) {
	baseRef = strings.TrimSpace(baseRef)
	if baseRef == "" {
		return Baseline{}, false, nil
	}
	if err := cmdGuardGit(repoRoot, "cat-file", "-e", baseRef+"^{commit}"); err != nil {
		return Baseline{}, false, fmt.Errorf("base ref %q does not resolve to a commit: %w", baseRef, err)
	}

	list, err := cmdGuardGitOutput(repoRoot, "ls-tree", baseRef, "--", CmdGuardBaselinePath)
	if err != nil {
		return Baseline{}, false, fmt.Errorf("git ls-tree %s -- %s failed: %w", baseRef, CmdGuardBaselinePath, err)
	}
	if len(strings.TrimSpace(list)) == 0 {
		return Baseline{}, false, nil
	}

	raw, err := cmdGuardGitOutput(repoRoot, "show", baseRef+":"+CmdGuardBaselinePath)
	if err != nil {
		return Baseline{}, false, fmt.Errorf("baseline exists at %s:%s but cannot be read: %w", baseRef, CmdGuardBaselinePath, err)
	}
	var b Baseline
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		return Baseline{}, false, fmt.Errorf("parse baseline at %s:%s: %w", baseRef, CmdGuardBaselinePath, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, true, nil
}

func cmdGuardGit(repoRoot string, args ...string) error {
	_, err := cmdGuardGitOutput(repoRoot, args...)
	return err
}

func cmdGuardGitOutput(repoRoot string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", repoRoot}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}
