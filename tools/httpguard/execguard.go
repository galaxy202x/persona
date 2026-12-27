// execguard.go enforces context propagation on subprocess launches across
// top-level extensions/ using Go's AST parser and a shrink-only baseline
// ratchet. It is independent of the outbound HTTP and body guards in this
// package.
package httpguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// KindNoContextExecCommand classifies an os/exec.Command call that does not
// bind a context.Context.
const KindNoContextExecCommand FindingKind = "os_exec_command_without_context"

// ExecBaselineFilename is the shrink-only baseline for context-less exec calls.
const ExecBaselineFilename = "noctx_exec_baseline.json"

// ExecBaselinePath is the repository-relative baseline path read at a base ref.
const ExecBaselinePath = "tools/httpguard/" + ExecBaselineFilename

const execBaselineDescription = "Shrink-only baseline of os/exec.Command calls without a context in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Use exec.CommandContext(ctx, ...) instead."

// execAnalyzer collects os/exec.Command calls while keeping block and function
// scopes separate so a local shadow of the imported package name is not
// mistaken for the package selector.
type execAnalyzer struct {
	fset    *token.FileSet
	relPath string

	// aliases maps every import name bound to path "os/exec" (default "exec",
	// explicit aliases and the dot import handled separately).
	aliases map[string]bool
	dot     bool

	// scopes is the scope chain; the last map is the current scope.
	scopes   []map[string]bool
	findings []Finding
}

// ScanExecFile parses a single Go source buffer and returns every
// os/exec.Command call that omits a context.
func ScanExecFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return scanExecAST(fset, relPath, file), nil
}

// ScanExecExtensionsDir walks extensionsDir under repoRoot and returns
// findings for all non-test Go files, mirroring ScanExtensionsDir's rules.
func ScanExecExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	var findings []Finding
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
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		checked++
		fileFindings, err := ScanExecFile(rel, src)
		if err != nil {
			return err
		}
		findings = append(findings, fileFindings...)
		return nil
	})
	if err != nil {
		return nil, checked, err
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		return findings[i].Kind < findings[j].Kind
	})
	return findings, checked, nil
}

// EvaluateExecBaseline compares scanned findings against the baseline. Only a
// count above its baseline is a blocking problem: cleaning calls up never
// fails the gate, matching the repository's "only a rise fails" ratchet rule.
// A file below its baseline produces a non-blocking notice that the baseline
// can be tightened with UPDATE_EXECGUARD_BASELINE=1.
func EvaluateExecBaseline(findings []Finding, baseline map[string]int) (problems []string, notices []string) {
	actual := CountByFile(findings)
	byFile := make(map[string][]Finding)
	for _, f := range findings {
		byFile[f.File] = append(byFile[f.File], f)
	}

	seen := make(map[string]bool, len(actual)+len(baseline))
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
				"%s: found %d context-less os/exec.Command call(s), baseline allows %d (%s); use exec.CommandContext(ctx, ...) so cancellation stops the subprocess",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_EXECGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, ExecBaselineFilename,
			))
		}
	}
	return problems, notices
}

func scanExecAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	a := &execAnalyzer{
		fset:    fset,
		relPath: relPath,
		aliases: map[string]bool{},
		scopes:  []map[string]bool{map[string]bool{}},
	}
	a.collectImports(file)

	// Package-level declarations live in the outermost scope. Only top-level
	// functions are registered here: a method's receiver name belongs to the
	// method's own scope, so registering it at package scope would wrongly
	// shadow the os/exec alias for every unrelated function in the file.
	// Package-level values can likewise shadow an imported alias.
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				a.declare(d.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range vs.Names {
					a.declare(name.Name)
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
	return a.findings
}

func (a *execAnalyzer) collectImports(file *ast.File) {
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

func (a *execAnalyzer) pushScope() {
	a.scopes = append(a.scopes, map[string]bool{})
}

func (a *execAnalyzer) popScope() {
	a.scopes = a.scopes[:len(a.scopes)-1]
}

func (a *execAnalyzer) declare(name string) {
	if name == "" || name == "_" {
		return
	}
	a.scopes[len(a.scopes)-1][name] = true
}

// shadowed reports whether name is declared in the current or an enclosing
// function/block scope. Package-level declarations sit in the root scope.
func (a *execAnalyzer) shadowed(name string) bool {
	for i := len(a.scopes) - 1; i >= 0; i-- {
		if a.scopes[i][name] {
			return true
		}
	}
	return false
}

func (a *execAnalyzer) declareFieldList(list *ast.FieldList) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		for _, name := range field.Names {
			a.declare(name.Name)
		}
	}
}

// scanFunction establishes the function scope (receiver, parameters and named
// results) before walking its body. The body block gets a nested scope.
func (a *execAnalyzer) scanFunction(recv *ast.FieldList, params, results *ast.FieldList, body *ast.BlockStmt) {
	a.pushScope()
	a.declareFieldList(recv)
	a.declareFieldList(params)
	a.declareFieldList(results)
	a.walk(body)
	a.popScope()
}

// walk traverses a node in source order, keeping block scopes, local
// declarations and function-literal scopes independent.
func (a *execAnalyzer) walk(n ast.Node) {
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
			// Parameters and results belong to the literal's own scope; the
			// scope chain keeps captured outer names visible while new names
			// never leak back to the enclosing function.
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
					a.declare(ident.Name)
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
		}
		return true
	})
}

func (a *execAnalyzer) handleAssign(stmt *ast.AssignStmt) {
	// Calls in the RHS are evaluated against the pre-assignment scope, so the
	// new names are declared only after the RHS is traversed.
	for _, rhs := range stmt.Rhs {
		a.walk(rhs)
	}
	for _, lhs := range stmt.Lhs {
		a.walk(lhs)
		if ident, ok := lhs.(*ast.Ident); ok && stmt.Tok == token.DEFINE {
			a.declare(ident.Name)
		}
	}
}

func (a *execAnalyzer) handleDeclStmt(stmt *ast.DeclStmt) {
	gen, ok := stmt.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		// Initializers are evaluated before the names enter scope.
		for _, value := range vs.Values {
			a.walk(value)
		}
		for _, name := range vs.Names {
			a.declare(name.Name)
		}
	}
}

func (a *execAnalyzer) handleRange(stmt *ast.RangeStmt) {
	a.walk(stmt.X)
	a.pushScope()
	if key, ok := stmt.Key.(*ast.Ident); ok {
		a.declare(key.Name)
	}
	if value, ok := stmt.Value.(*ast.Ident); ok {
		a.declare(value.Name)
	}
	a.walk(stmt.Body)
	a.popScope()
}

func (a *execAnalyzer) checkCall(call *ast.CallExpr) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if fun.Sel.Name != "Command" {
			return
		}
		pkg, ok := fun.X.(*ast.Ident)
		if !ok || a.shadowed(pkg.Name) || !a.aliases[pkg.Name] {
			return
		}
		a.addFinding(call, "os/exec.Command runs a subprocess without a context; use exec.CommandContext(ctx, ...) so cancellation stops the process")
	case *ast.Ident:
		if !a.dot || fun.Name != "Command" || a.shadowed("Command") {
			return
		}
		a.addFinding(call, "os/exec.Command (dot import) runs a subprocess without a context; use CommandContext(ctx, ...)")
	}
}

func (a *execAnalyzer) addFinding(call *ast.CallExpr, detail string) {
	a.findings = append(a.findings, Finding{
		File:   a.relPath,
		Line:   a.fset.Position(call.Pos()).Line,
		Kind:   KindNoContextExecCommand,
		Detail: detail,
	})
}
