// dialguard.go enforces context propagation on bare network dial calls across
// top-level extensions/ using Go's AST parser and a shrink-only baseline
// ratchet. It is independent of httpguard.go, ctxguard.go and bodyguard.go.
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

// KindNoContextDial classifies a network dial call that omits context
// propagation (net.Dial, net.DialTimeout, tls.Dial, tls.DialWithDialer, or a
// net/tls Dialer.Dial without a context).
const KindNoContextDial FindingKind = "net_dial_without_context"

// DialBaselineFilename is the shrink-only baseline for no-context dial findings.
const DialBaselineFilename = "noctx_dial_baseline.json"

const dialBaselineDescription = "Shrink-only baseline of context-free network dial calls (net.Dial, net.DialTimeout, tls.Dial, tls.DialWithDialer and net/tls Dialer.Dial) in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Use net.Dialer.DialContext(ctx, network, address) or tls.Dialer.DialContext(ctx, network, address) instead. Static local Unix-domain socket dials (network \"unix\", \"unixgram\" or \"unixpacket\") are local IPC and are not counted."

// dialerKind names the package that owns a concrete Dialer type.
type dialerKind string

const (
	dialerNet dialerKind = "net"
	dialerTLS dialerKind = "crypto/tls"
)

// dialFlow tracks net/crypto/tls import aliases and the concrete net.Dialer /
// tls.Dialer values bound to function-local names so bare Dial calls can be
// distinguished from context-aware DialContext and from unrelated types.
type dialFlow struct {
	fset       *token.FileSet
	relPath    string
	netAliases map[string]bool
	tlsAliases map[string]bool
	scopes     []map[string]dialerKind
	findings   []Finding
}

// ScanDialFile parses a single Go source buffer and returns every context-free
// network dial finding.
func ScanDialFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return scanDialAST(fset, relPath, file), nil
}

// ScanDialExtensionsDir walks extensions/ under repoRoot and returns findings
// for all non-test Go files, mirroring ScanCtxExtensionsDir's traversal rules.
func ScanDialExtensionsDir(repoRoot string) ([]Finding, int, error) {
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
		fileFindings, err := ScanDialFile(rel, src)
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

// EvaluateDialBaseline compares scanned findings against the baseline. Every
// over-baseline file is a blocking problem; a file that improved below its
// baseline is also blocking until the baseline is tightened so the allowance
// cannot silently become slack or leave stale entries.
func EvaluateDialBaseline(findings []Finding, baseline map[string]int) []string {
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

	var problems []string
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
				"%s: found %d context-free network dial call(s), baseline allows %d (%s); use net.Dialer.DialContext(ctx, network, address) or tls.Dialer.DialContext(ctx, network, address) instead",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_DIALGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, DialBaselineFilename,
			))
		}
	}
	return problems
}

func scanDialAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	flow := &dialFlow{
		fset:       fset,
		relPath:    relPath,
		netAliases: map[string]bool{},
		tlsAliases: map[string]bool{},
		scopes:     []map[string]dialerKind{map[string]dialerKind{}},
	}
	flow.collectImports(file)

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		flow.walkFuncDecl(fn)
	}
	return flow.findings
}

func (f *dialFlow) collectImports(file *ast.File) {
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		switch importPath {
		case "net":
			f.registerImport(spec, "net", f.netAliases)
		case "crypto/tls":
			f.registerImport(spec, "tls", f.tlsAliases)
		}
	}
}

// registerImport records the package name an import binds to. Default names and
// explicit aliases are tracked; blank (_) and dot (.) imports bind no package
// qualifier and are intentionally ignored.
func (f *dialFlow) registerImport(spec *ast.ImportSpec, defaultName string, aliases map[string]bool) {
	if spec.Name == nil {
		aliases[defaultName] = true
		return
	}
	switch spec.Name.Name {
	case "_", ".":
		return
	default:
		aliases[spec.Name.Name] = true
	}
}

func (f *dialFlow) pushScope() {
	f.scopes = append(f.scopes, map[string]dialerKind{})
}

func (f *dialFlow) popScope() {
	f.scopes = f.scopes[:len(f.scopes)-1]
}

func (f *dialFlow) lookup(name string) (dialerKind, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if kind, ok := f.scopes[i][name]; ok {
			return kind, true
		}
	}
	return "", false
}

func (f *dialFlow) define(name string, kind dialerKind) {
	f.scopes[len(f.scopes)-1][name] = kind
}

func (f *dialFlow) assign(name string, kind dialerKind) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if _, ok := f.scopes[i][name]; ok {
			f.scopes[i][name] = kind
			return
		}
	}
	f.define(name, kind)
}

// walkFuncDecl opens the function body scope, registers its receiver,
// parameters and named results (including non-dialer ones as shadowing
// bindings), and walks the body in source order.
func (f *dialFlow) walkFuncDecl(fn *ast.FuncDecl) {
	f.pushScope()
	f.registerFieldList(fn.Recv)
	f.registerFieldList(fn.Type.Params)
	f.registerFieldList(fn.Type.Results)
	for _, stmt := range fn.Body.List {
		f.walk(stmt)
	}
	f.popScope()
}

// walkFuncLit opens a scope for a function literal and registers its
// parameters and named results.
func (f *dialFlow) walkFuncLit(lit *ast.FuncLit) {
	f.pushScope()
	f.registerFieldList(lit.Type.Params)
	f.registerFieldList(lit.Type.Results)
	for _, stmt := range lit.Body.List {
		f.walk(stmt)
	}
	f.popScope()
}

// registerFieldList binds every named field in the current scope. Concrete
// net/tls Dialer types get their kind; every other type is recorded as an
// explicit empty kind so a same-named parameter or result shadows an outer
// Dialer binding instead of being looked through. Blank identifiers (_) are
// skipped because they cannot be referenced.
func (f *dialFlow) registerFieldList(fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		kind, _ := f.dialerTypeKind(field.Type)
		for _, name := range field.Names {
			if name.Name == "_" {
				continue
			}
			f.define(name.Name, kind)
		}
	}
}

// currentScope returns the top-most scope map (the scope currently being
// entered), used to tell a same-block redeclaration from a new shadow.
func (f *dialFlow) currentScope() map[string]dialerKind {
	return f.scopes[len(f.scopes)-1]
}

// walk traverses a node in source order, owning block and control-flow scopes,
// short declarations, assignments and function literals.
func (f *dialFlow) walk(n ast.Node) {
	ast.Inspect(n, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.BlockStmt:
			f.pushScope()
			for _, stmt := range x.List {
				f.walk(stmt)
			}
			f.popScope()
			return false
		case *ast.IfStmt:
			f.walkIf(x)
			return false
		case *ast.ForStmt:
			f.walkFor(x)
			return false
		case *ast.RangeStmt:
			f.walkRange(x)
			return false
		case *ast.SwitchStmt:
			f.walkSwitch(x)
			return false
		case *ast.TypeSwitchStmt:
			f.walkTypeSwitch(x)
			return false
		case *ast.CaseClause:
			f.walkCaseClause(x)
			return false
		case *ast.CommClause:
			f.walkCommClause(x)
			return false
		case *ast.FuncLit:
			f.walkFuncLit(x)
			return false
		case *ast.AssignStmt:
			f.handleAssign(x)
			return false
		case *ast.DeclStmt:
			f.handleDecl(x.Decl)
			return false
		case *ast.CallExpr:
			f.checkCall(x)
		}
		return true
	})
}

// walkIf isolates the init/condition variables to the if statement scope,
// covering both the then block and the else chain.
func (f *dialFlow) walkIf(x *ast.IfStmt) {
	f.pushScope()
	if x.Init != nil {
		f.walk(x.Init)
	}
	f.walk(x.Cond)
	f.walk(x.Body)
	if x.Else != nil {
		f.walk(x.Else)
	}
	f.popScope()
}

// walkFor isolates the init/post variables to the for statement scope.
func (f *dialFlow) walkFor(x *ast.ForStmt) {
	f.pushScope()
	if x.Init != nil {
		f.walk(x.Init)
	}
	if x.Cond != nil {
		f.walk(x.Cond)
	}
	if x.Post != nil {
		f.walk(x.Post)
	}
	f.walk(x.Body)
	f.popScope()
}

// walkRange evaluates the range expression in the outer scope, then binds the
// iteration variables in a scope that ends with the loop body. They are
// recorded as unknown so they shadow any outer same-named Dialer.
func (f *dialFlow) walkRange(x *ast.RangeStmt) {
	f.walk(x.X)
	f.pushScope()
	f.bindRangeName(x.Key, x.Tok)
	f.bindRangeName(x.Value, x.Tok)
	f.walk(x.Body)
	f.popScope()
}

// walkSwitch isolates the switch init/tag scope from the outer block.
func (f *dialFlow) walkSwitch(x *ast.SwitchStmt) {
	f.pushScope()
	if x.Init != nil {
		f.walk(x.Init)
	}
	if x.Tag != nil {
		f.walk(x.Tag)
	}
	f.walk(x.Body)
	f.popScope()
}

// walkTypeSwitch isolates the type-switch init and its guard variable. The
// guard is bound as unknown via the assignment handling, so it shadows outer
// Dialer names even though its concrete type is the case-specific type.
func (f *dialFlow) walkTypeSwitch(x *ast.TypeSwitchStmt) {
	f.pushScope()
	if x.Init != nil {
		f.walk(x.Init)
	}
	f.walk(x.Assign)
	f.walk(x.Body)
	f.popScope()
}

// walkCaseClause gives each switch case clause its own scope so short
// declarations cannot leak into sibling cases or after the switch.
func (f *dialFlow) walkCaseClause(x *ast.CaseClause) {
	f.pushScope()
	for _, expr := range x.List {
		f.walk(expr)
	}
	for _, stmt := range x.Body {
		f.walk(stmt)
	}
	f.popScope()
}

// walkCommClause gives each select communication clause its own scope.
func (f *dialFlow) walkCommClause(x *ast.CommClause) {
	f.pushScope()
	if x.Comm != nil {
		f.walk(x.Comm)
	}
	for _, stmt := range x.Body {
		f.walk(stmt)
	}
	f.popScope()
}

func (f *dialFlow) bindRangeName(expr ast.Expr, tok token.Token) {
	ident, ok := expr.(*ast.Ident)
	if !ok || ident.Name == "_" {
		return
	}
	if tok == token.DEFINE {
		f.define(ident.Name, "")
		return
	}
	// Plain assignment to pre-declared range variables: preserve a known
	// concrete Dialer type rather than clearing it.
	kind, found := f.lookup(ident.Name)
	if !found {
		f.define(ident.Name, "")
		return
	}
	f.assign(ident.Name, kind)
}

func (f *dialFlow) handleAssign(stmt *ast.AssignStmt) {
	// Calls on the RHS are evaluated before the new binding takes effect.
	for _, rhs := range stmt.Rhs {
		f.walk(rhs)
	}
	for _, lhs := range stmt.Lhs {
		f.walk(lhs)
	}

	for i, lhs := range stmt.Lhs {
		ident, ok := lhs.(*ast.Ident)
		if !ok {
			continue
		}
		var rhs ast.Expr
		if i < len(stmt.Rhs) {
			rhs = stmt.Rhs[i]
		}
		f.bindIdent(ident.Name, rhs, stmt.Tok)
	}
}

// bindIdent records the type of an assigned name without erasing a known
// concrete Dialer type. Go's static type system guarantees that a variable
// declared as net.Dialer/tls.Dialer can only be reassigned an assignable value,
// so an RHS this analyzer cannot recognize (a constructor call, a helper
// result) keeps the variable's existing concrete kind. A short declaration in
// the same block redeclares an existing name and follows the same rule; a name
// that is genuinely new in the current scope shadows outer bindings and is
// recorded as unknown ("") when its type cannot be resolved.
func (f *dialFlow) bindIdent(name string, rhs ast.Expr, tok token.Token) {
	inferred, recognized := f.dialerKindOf(rhs)
	if tok == token.DEFINE {
		if existing, ok := f.currentScope()[name]; ok {
			if !recognized && existing != "" {
				inferred = existing
			}
			f.currentScope()[name] = inferred
			return
		}
		f.define(name, inferred)
		return
	}
	if !recognized {
		if existing, found := f.lookup(name); found && existing != "" {
			inferred = existing
		}
	}
	f.assign(name, inferred)
}

func (f *dialFlow) handleDecl(decl ast.Decl) {
	gen, ok := decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for _, value := range vs.Values {
			f.walk(value)
		}
		for i, name := range vs.Names {
			var kind dialerKind
			if vs.Type != nil {
				if k, ok := f.dialerTypeKind(vs.Type); ok {
					kind = k
				}
			} else if i < len(vs.Values) {
				if k, ok := f.dialerKindOf(vs.Values[i]); ok {
					kind = k
				}
			}
			f.define(name.Name, kind)
		}
	}
}

// checkCall flags a bare Dial call on a net/tls package function or a concrete
// net/tls Dialer value. DialContext is a different selector name and never
// matches here.
func (f *dialFlow) checkCall(call *ast.CallExpr) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}

	if pkg, networkIndex, ok := f.packageDial(sel); ok {
		if isLocalUnixNetwork(call, networkIndex) {
			return
		}
		f.addFinding(call, fmt.Sprintf(
			"%s.%s omits context.Context; use %s.DialContext(ctx, network, address)",
			pkg, sel.Sel.Name, pkg,
		))
		return
	}

	// Only a bare Dial method on a concrete Dialer value is in scope;
	// DialContext and unrelated method names are left to other guards.
	if sel.Sel.Name != "Dial" {
		return
	}

	kind, ok := f.receiverDialerKind(sel.X)
	if !ok {
		return
	}
	if isLocalUnixNetwork(call, 0) {
		return
	}
	f.addFinding(call, fmt.Sprintf(
		"%s.Dialer.Dial omits context.Context; use DialContext(ctx, network, address)",
		kind,
	))
}

// packageDial recognizes <netAlias>.Dial/DialTimeout and <tlsAlias>.Dial/
// DialWithDialer. An identifier with an object is a local shadow, not the
// imported package qualifier.
func (f *dialFlow) packageDial(sel *ast.SelectorExpr) (dialerKind, int, bool) {
	ident, ok := sel.X.(*ast.Ident)
	if !ok || ident.Obj != nil {
		return "", 0, false
	}
	switch {
	case f.netAliases[ident.Name]:
		switch sel.Sel.Name {
		case "Dial", "DialTimeout":
			return dialerNet, 0, true
		}
	case f.tlsAliases[ident.Name]:
		switch sel.Sel.Name {
		case "Dial":
			return dialerTLS, 0, true
		case "DialWithDialer":
			return dialerTLS, 1, true
		}
	}
	return "", 0, false
}

// receiverDialerKind resolves a direct Dialer composite literal or a
// function-local name bound to a concrete net/tls Dialer. Fields, method
// results and interface values (e.g. xproxy.Dialer) are not resolvable without
// type information and are intentionally ignored to avoid false positives.
func (f *dialFlow) receiverDialerKind(expr ast.Expr) (dialerKind, bool) {
	if kind, ok := f.dialerKindOf(expr); ok {
		return kind, true
	}
	ident, ok := unwrapParen(expr).(*ast.Ident)
	if !ok {
		return "", false
	}
	kind, found := f.lookup(ident.Name)
	if !found || kind == "" {
		return "", false
	}
	return kind, true
}

// dialerKindOf recognizes net/tls Dialer composite literals (with optional &),
// parenthesized expressions and new(net.Dialer) / new(tls.Dialer).
func (f *dialFlow) dialerKindOf(expr ast.Expr) (dialerKind, bool) {
	expr = unwrapParen(expr)
	switch e := expr.(type) {
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return f.dialerKindOf(e.X)
		}
	case *ast.CompositeLit:
		return f.dialerTypeKind(e.Type)
	case *ast.CallExpr:
		if id, ok := e.Fun.(*ast.Ident); ok && id.Name == "new" && len(e.Args) == 1 {
			return f.dialerTypeKind(e.Args[0])
		}
	}
	return "", false
}

func (f *dialFlow) dialerTypeKind(expr ast.Expr) (dialerKind, bool) {
	expr = unwrapParen(expr)
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok || ident.Obj != nil || sel.Sel.Name != "Dialer" {
		return "", false
	}
	switch {
	case f.netAliases[ident.Name]:
		return dialerNet, true
	case f.tlsAliases[ident.Name]:
		return dialerTLS, true
	}
	return "", false
}

func (f *dialFlow) addFinding(call *ast.CallExpr, detail string) {
	f.findings = append(f.findings, Finding{
		File:   f.relPath,
		Line:   f.fset.Position(call.Pos()).Line,
		Kind:   KindNoContextDial,
		Detail: detail,
	})
}

// isLocalUnixNetwork reports whether the call statically dials a Unix-domain
// socket. These are local IPC endpoints (for example a local node.sock), not
// network egress, and are typically bounded by a dial timeout. A non-literal or
// unknown network is treated conservatively and still flagged.
func isLocalUnixNetwork(call *ast.CallExpr, networkIndex int) bool {
	if networkIndex < 0 || networkIndex >= len(call.Args) {
		return false
	}
	lit, ok := call.Args[networkIndex].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	network, err := strconv.Unquote(lit.Value)
	if err != nil {
		return false
	}
	switch network {
	case "unix", "unixgram", "unixpacket":
		return true
	default:
		return false
	}
}

func unwrapParen(expr ast.Expr) ast.Expr {
	for {
		paren, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = paren.X
	}
}
