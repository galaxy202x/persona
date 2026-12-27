// copyguard.go enforces bounded io.Copy and io.CopyBuffer consumption of HTTP
// request/response bodies across top-level extensions/ using Go's AST parser
// and a shrink-only baseline ratchet. It is independent of httpguard.go,
// bodyguard.go, ctxguard.go, and serverguard.go.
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

// KindUnboundedBodyCopy classifies an io.Copy or io.CopyBuffer call whose
// source is an unbound HTTP request/response Body.
const KindUnboundedBodyCopy FindingKind = "unbounded_http_body_copy"

// BodyCopyBaselineFilename is the shrink-only baseline for unbounded body
// copy findings.
const BodyCopyBaselineFilename = "unbounded_body_copy_baseline.json"

const bodyCopyBaselineDescription = "Shrink-only baseline of unbounded io.Copy/io.CopyBuffer calls on HTTP request/response bodies in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Bound the source with io.CopyN, io.LimitReader, or http.MaxBytesReader before copying."

// copySym is a lexically bound identifier. Its id stays stable across scope
// snapshots so a shadowed receiver (for example an inner `r := other`) gets a
// distinct Body-field key from the outer `r`.
type copySym struct {
	id     int
	origin bodyOrigin
}

// copyFlow is the per-function source-order analyzer. It tracks direct *.Body
// selectors, local aliases of them, and bounded reassignment of Body fields.
// Any wrapper call other than the recognized bounded readers is treated as an
// opaque transform: only a direct Body selector or a local variable directly
// assigned from one is considered an unbounded source.
type copyFlow struct {
	fset    *token.FileSet
	relPath string

	ioAliases   map[string]bool
	httpAliases map[string]bool
	dotIO       bool
	dotHTTP     bool

	findings   []Finding
	nextSymID  int
	scopes     []map[string]*copySym
	fieldState map[string]bodyFieldState
}

// ScanBodyCopyFile parses a single Go source buffer and returns every
// unbounded HTTP body io.Copy/io.CopyBuffer finding.
func ScanBodyCopyFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return scanCopyAST(fset, relPath, file), nil
}

// ScanBodyCopyExtensionsDir walks extensions/ under repoRoot and returns
// findings for all non-test Go files, mirroring ScanBodyExtensionsDir's rules.
func ScanBodyCopyExtensionsDir(repoRoot string) ([]Finding, int, error) {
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
		fileFindings, err := ScanBodyCopyFile(rel, src)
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

// EvaluateBodyCopyBaseline compares scanned findings against the baseline.
// Every over-baseline file is a blocking problem; a file that improved below
// its baseline is also blocking until the baseline is tightened so the
// allowance cannot silently become slack.
func EvaluateBodyCopyBaseline(findings []Finding, baseline map[string]int) []string {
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
				"%s: found %d unbounded HTTP body copy call(s), baseline allows %d (%s); bound the source with io.CopyN, io.LimitReader, or http.MaxBytesReader",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_BODY_COPY_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, BodyCopyBaselineFilename,
			))
		}
	}
	return problems
}

func scanCopyAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	// Import aliases are file-wide and read-only; each declaration gets its
	// own flow state so a Body reassignment in one function cannot leak into
	// another function in the same file.
	base := &copyFlow{
		fset:        fset,
		relPath:     relPath,
		ioAliases:   map[string]bool{},
		httpAliases: map[string]bool{},
	}
	base.collectImports(file)

	var findings []Finding
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			flow := base.freshFlow()
			flow.registerFieldList(d.Recv)
			flow.registerFieldList(d.Type.Params)
			flow.walkFunctionBody(d.Body)
			findings = append(findings, flow.findings...)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				flow := base.freshFlow()
				for _, value := range vs.Values {
					flow.walk(value)
				}
				findings = append(findings, flow.findings...)
			}
		}
	}
	return findings
}

// freshFlow returns a flow that shares the file-wide import aliases but
// starts with empty assignment state and a single function scope.
func (f *copyFlow) freshFlow() *copyFlow {
	return &copyFlow{
		fset:        f.fset,
		relPath:     f.relPath,
		ioAliases:   f.ioAliases,
		httpAliases: f.httpAliases,
		dotIO:       f.dotIO,
		dotHTTP:     f.dotHTTP,
		nextSymID:   1,
		fieldState:  map[string]bodyFieldState{},
		scopes:      []map[string]*copySym{map[string]*copySym{}},
	}
}

func (f *copyFlow) collectImports(file *ast.File) {
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		switch importPath {
		case "io":
			f.addAlias(alias, "io", &f.dotIO, f.ioAliases)
		case "net/http":
			f.addAlias(alias, "http", &f.dotHTTP, f.httpAliases)
		}
	}
}

func (f *copyFlow) addAlias(explicit, def string, dot *bool, aliases map[string]bool) {
	switch explicit {
	case ".":
		*dot = true
	case "_", "":
		if explicit == "" {
			aliases[def] = true
		}
	default:
		aliases[explicit] = true
	}
}

// registerFieldList binds receiver and parameter names in the function root
// scope so their Body selectors carry stable receiver identities.
func (f *copyFlow) registerFieldList(fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		for _, name := range field.Names {
			if name.Name == "_" {
				continue
			}
			f.defineRoot(name.Name, bodyOrigin{kind: bodyOriginOther})
		}
	}
}

func (f *copyFlow) defineRoot(name string, origin bodyOrigin) *copySym {
	sym := &copySym{id: f.nextSymID, origin: origin}
	f.nextSymID++
	f.scopes[0][name] = sym
	return sym
}

// define creates a fresh symbol in the current scope, shadowing any outer one.
func (f *copyFlow) define(name string, origin bodyOrigin) *copySym {
	sym := &copySym{id: f.nextSymID, origin: origin}
	f.nextSymID++
	f.scopes[len(f.scopes)-1][name] = sym
	return sym
}

// resolve returns the nearest visible binding for a name.
func (f *copyFlow) resolve(name string) (*copySym, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if sym, ok := f.scopes[i][name]; ok {
			return sym, true
		}
	}
	return nil, false
}

// assign updates an existing binding reached through the scope chain.
func (f *copyFlow) assign(name string, origin bodyOrigin) {
	if sym, ok := f.resolve(name); ok {
		sym.origin = origin
		return
	}
	f.define(name, origin)
}

func (f *copyFlow) resolveByID(id int) (*copySym, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		for _, sym := range f.scopes[i] {
			if sym.id == id {
				return sym, true
			}
		}
	}
	return nil, false
}

// walkFunctionBody scans the root statements of a function or function
// literal. Root-level assignments stay visible to later root statements.
func (f *copyFlow) walkFunctionBody(body *ast.BlockStmt) {
	for _, stmt := range body.List {
		f.walk(stmt)
	}
}

// walk traverses a node in source order. It owns scoping constructs so branch
// writes are isolated and conservatively merged, and it owns declaration
// statements (var/const) that do not go through AssignStmt.
func (f *copyFlow) walk(n ast.Node) {
	if n == nil {
		return
	}
	ast.Inspect(n, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.BlockStmt:
			f.withBranch(func() {
				for _, stmt := range x.List {
					f.walk(stmt)
				}
			})
			return false
		case *ast.IfStmt:
			f.evalIf(x)
			return false
		case *ast.ForStmt:
			f.withBranch(func() {
				f.walk(x.Init)
				f.walk(x.Cond)
				f.walk(x.Body)
				f.walk(x.Post)
			})
			return false
		case *ast.RangeStmt:
			f.withBranch(func() {
				f.walk(x.X)
				f.declareRangeVars(x.Key, x.Value)
				f.walk(x.Body)
			})
			return false
		case *ast.SwitchStmt:
			f.evalSwitch(func() {
				f.walk(x.Init)
				f.walk(x.Tag)
			}, x.Body)
			return false
		case *ast.TypeSwitchStmt:
			f.evalSwitch(func() {
				f.walk(x.Init)
				f.walk(x.Assign)
			}, x.Body)
			return false
		case *ast.SelectStmt:
			f.evalSelect(x.Body)
			return false
		case *ast.DeclStmt:
			f.handleDecl(x.Decl)
			return false
		case *ast.AssignStmt:
			f.handleAssign(x)
			return false
		case *ast.CallExpr:
			f.checkCopy(x)
		case *ast.FuncLit:
			f.scanFuncLit(x)
			return false
		}
		return true
	})
}

// declareRangeVars binds range key/value identifiers in the current branch.
func (f *copyFlow) declareRangeVars(key, value ast.Expr) {
	for _, expr := range []ast.Expr{key, value} {
		if ident, ok := expr.(*ast.Ident); ok && ident.Name != "_" {
			f.define(ident.Name, bodyOrigin{kind: bodyOriginOther})
		}
	}
}

// handleDecl registers var/const ValueSpec names from their initializers.
// Initializer expressions are walked first so copy calls inside them are
// checked before the new alias is bound.
func (f *copyFlow) handleDecl(decl ast.Decl) {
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
			if name.Name == "_" {
				continue
			}
			var rhs ast.Expr
			if i < len(vs.Values) {
				rhs = vs.Values[i]
			}
			f.define(name.Name, f.originOf(rhs))
		}
	}
}

// flowState is an independent snapshot of the alias scopes and Body-field
// state at one program point.
type flowState struct {
	scopes     []map[string]*copySym
	fieldState map[string]bodyFieldState
}

func cloneScopes(in []map[string]*copySym) []map[string]*copySym {
	out := make([]map[string]*copySym, len(in))
	for i, scope := range in {
		out[i] = make(map[string]*copySym, len(scope))
		for name, sym := range scope {
			cp := *sym
			out[i][name] = &cp
		}
	}
	return out
}

func (s *flowState) clone() *flowState {
	return &flowState{scopes: cloneScopes(s.scopes), fieldState: cloneFieldState(s.fieldState)}
}

func (s *flowState) symIDs() map[int]bool {
	ids := map[int]bool{}
	for _, scope := range s.scopes {
		for _, sym := range scope {
			ids[sym.id] = true
		}
	}
	return ids
}

func (f *copyFlow) snapshot() *flowState {
	return &flowState{scopes: cloneScopes(f.scopes), fieldState: cloneFieldState(f.fieldState)}
}

func (f *copyFlow) restore(state *flowState) {
	f.scopes = cloneScopes(state.scopes)
	f.fieldState = cloneFieldState(state.fieldState)
}

// mergeState conservatively joins a branch result into the live parent state.
// Alias/field symbols owned by a symbol declared inside the branch are ignored
// for aliases; an unbounded Body field or alias on any branch propagates.
// Bounded/replaced writes never clear an unbounded parent mark.
func (f *copyFlow) mergeState(child *flowState, outerIDs map[int]bool) {
	for _, scope := range child.scopes {
		for _, csym := range scope {
			if !outerIDs[csym.id] {
				continue
			}
			psym, found := f.resolveByID(csym.id)
			if !found {
				continue
			}
			if psym.origin.kind == bodyOriginBody || csym.origin.kind == bodyOriginBody {
				bodyKey := psym.origin.bodyKey
				if bodyKey == "" {
					bodyKey = csym.origin.bodyKey
				}
				psym.origin = bodyOrigin{kind: bodyOriginBody, bodyKey: bodyKey}
			}
		}
	}
	for key, state := range child.fieldState {
		if state == bodyFieldUnbounded {
			f.fieldState[key] = state
		}
	}
}

// withBranch isolates a single non-exclusive nested block (standalone blocks,
// loop bodies) and conservatively merges its result on exit.
func (f *copyFlow) withBranch(scan func()) {
	outer := f.snapshot()
	outerIDs := outer.symIDs()
	f.restore(outer)
	scan()
	child := f.snapshot()
	f.restore(outer)
	f.mergeState(child, outerIDs)
}

// evalIf evaluates the shared init/condition first, then starts then and else
// from the same pre-branch snapshot so a write in one arm cannot leak into the
// other. All arm results are merged conservatively into the outer state.
func (f *copyFlow) evalIf(x *ast.IfStmt) {
	outer := f.snapshot()
	outerIDs := outer.symIDs()

	f.restore(outer.clone())
	f.walk(x.Init)
	f.walk(x.Cond)
	common := f.snapshot()

	f.restore(common.clone())
	for _, stmt := range x.Body.List {
		f.walk(stmt)
	}
	thenEnd := f.snapshot()

	var elseEnd *flowState
	if x.Else != nil {
		f.restore(common.clone())
		switch e := x.Else.(type) {
		case *ast.BlockStmt:
			for _, stmt := range e.List {
				f.walk(stmt)
			}
		case *ast.IfStmt:
			f.evalIf(e)
		}
		elseEnd = f.snapshot()
	}

	f.restore(outer)
	f.mergeState(common, outerIDs)
	f.mergeState(thenEnd, outerIDs)
	if elseEnd != nil {
		f.mergeState(elseEnd, outerIDs)
	}
}

// evalSwitch evaluates every case from the same pre-switch snapshot. The
// single exception is a case ending in fallthrough, which inherits the prior
// case's terminal state for the next case. All case results are merged after
// the switch so any unbounded path remains visible afterwards.
func (f *copyFlow) evalSwitch(pre func(), body *ast.BlockStmt) {
	outer := f.snapshot()
	outerIDs := outer.symIDs()

	f.restore(outer.clone())
	pre()
	common := f.snapshot()

	var ends []*flowState
	next := common
	for _, stmt := range body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		f.restore(next.clone())
		for _, expr := range cc.List {
			f.walk(expr)
		}
		for _, cstmt := range cc.Body {
			f.walk(cstmt)
		}
		end := f.snapshot()
		ends = append(ends, end)
		if caseFallthroughs(cc) {
			// The next case is reachable both directly from common and via
			// fallthrough. Start from common and join only its effects that
			// survive fallthrough: common symbols (not this case's local
			// bindings) and unbounded Body state. Common state is preserved,
			// so the direct-entry path cannot be hidden by a bounded wrap.
			commonIDs := common.symIDs()
			f.restore(common.clone())
			f.mergeState(end, commonIDs)
			next = f.snapshot()
		} else {
			next = common
		}
	}

	f.restore(outer)
	f.mergeState(common, outerIDs)
	for _, end := range ends {
		f.mergeState(end, outerIDs)
	}
}

func caseFallthroughs(cc *ast.CaseClause) bool {
	for i := len(cc.Body) - 1; i >= 0; i-- {
		switch stmt := cc.Body[i].(type) {
		case *ast.EmptyStmt:
			continue
		case *ast.LabeledStmt:
			branch, ok := stmt.Stmt.(*ast.BranchStmt)
			return ok && branch.Tok == token.FALLTHROUGH
		case *ast.BranchStmt:
			return stmt.Tok == token.FALLTHROUGH
		default:
			return false
		}
	}
	return false
}

// evalSelect evaluates each communication clause from the same pre-select
// snapshot; clauses are mutually exclusive and merged after the select.
func (f *copyFlow) evalSelect(body *ast.BlockStmt) {
	outer := f.snapshot()
	outerIDs := outer.symIDs()
	common := outer

	var ends []*flowState
	for _, stmt := range body.List {
		cc, ok := stmt.(*ast.CommClause)
		if !ok {
			continue
		}
		f.restore(common.clone())
		if cc.Comm != nil {
			f.walk(cc.Comm)
		}
		for _, cstmt := range cc.Body {
			f.walk(cstmt)
		}
		ends = append(ends, f.snapshot())
	}

	f.restore(outer)
	for _, end := range ends {
		f.mergeState(end, outerIDs)
	}
}

func cloneFieldState(in map[string]bodyFieldState) map[string]bodyFieldState {
	out := make(map[string]bodyFieldState, len(in))
	for key, state := range in {
		out[key] = state
	}
	return out
}

func (f *copyFlow) handleAssign(stmt *ast.AssignStmt) {
	// Calls in RHS are evaluated against the pre-assignment state.
	for _, rhs := range stmt.Rhs {
		f.walk(rhs)
	}
	for _, lhs := range stmt.Lhs {
		f.walk(lhs)
	}

	for i, lhs := range stmt.Lhs {
		var rhs ast.Expr
		if i < len(stmt.Rhs) {
			rhs = stmt.Rhs[i]
		}
		switch left := lhs.(type) {
		case *ast.Ident:
			origin := f.originOf(rhs)
			if stmt.Tok == token.DEFINE {
				f.define(left.Name, origin)
			} else {
				f.assign(left.Name, origin)
			}
		case *ast.SelectorExpr:
			if left.Sel.Name == "Body" {
				f.setBodyField(left, rhs)
			}
		}
	}
}

// receiverKey keys Body-field state by the resolved receiver symbol so
// shadowed receivers do not share state. Unresolved or chained receivers fall
// back to their rendered spelling.
func (f *copyFlow) receiverKey(sel *ast.SelectorExpr) string {
	if ident, ok := sel.X.(*ast.Ident); ok {
		if sym, found := f.resolve(ident.Name); found {
			return "sym:" + strconv.Itoa(sym.id)
		}
	}
	return selectorKey(sel)
}

func (f *copyFlow) setBodyField(sel *ast.SelectorExpr, rhs ast.Expr) {
	rhs = stripParens(rhs)
	key := f.receiverKey(sel)
	switch {
	case rhs == nil:
		f.fieldState[key] = bodyFieldReplaced
	case f.isBoundedWrapper(rhs):
		f.fieldState[key] = bodyFieldBounded
	case isBodySelector(rhs):
		f.fieldState[key] = bodyFieldUnbounded
	default:
		// Assigned a different reader (bytes.NewReader, os.Open, ...): no
		// longer the HTTP body, so copies through it are not flagged.
		f.fieldState[key] = bodyFieldReplaced
	}
}

func (f *copyFlow) originOf(expr ast.Expr) bodyOrigin {
	expr = stripParens(expr)
	if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Body" {
		return bodyOrigin{kind: bodyOriginBody, bodyKey: selectorKey(sel)}
	}
	if call, ok := expr.(*ast.CallExpr); ok && f.isBoundedWrapper(call) {
		return bodyOrigin{kind: bodyOriginBounded}
	}
	return bodyOrigin{kind: bodyOriginOther}
}

func (f *copyFlow) checkCopy(call *ast.CallExpr) {
	name := f.copyCallName(call.Fun)
	if name == "" || len(call.Args) < 2 {
		return
	}
	// io.Copy(dst, src) and io.CopyBuffer(dst, src, buf) take the source as
	// the second argument.
	src := stripParens(call.Args[1])
	line := f.fset.Position(call.Pos()).Line

	if sel, ok := src.(*ast.SelectorExpr); ok && sel.Sel.Name == "Body" {
		key := f.receiverKey(sel)
		if state := f.fieldState[key]; state == bodyFieldBounded || state == bodyFieldReplaced {
			return
		}
		f.addFinding(line, "io."+name+" on "+selectorKey(sel)+" without a size limit; use io.CopyN, io.LimitReader, or http.MaxBytesReader")
		return
	}

	if ident, ok := src.(*ast.Ident); ok {
		sym, found := f.resolve(ident.Name)
		if !found || sym.origin.kind != bodyOriginBody {
			return
		}
		// The alias captures the reader value; field reassignment on the
		// receiver does not retroactively bound that value.
		f.addFinding(line, "io."+name+" on alias "+ident.Name+" of "+sym.origin.bodyKey+" without a size limit")
	}
}

func (f *copyFlow) addFinding(line int, detail string) {
	f.findings = append(f.findings, Finding{
		File:   f.relPath,
		Line:   line,
		Kind:   KindUnboundedBodyCopy,
		Detail: detail,
	})
}

// copyCallName returns "Copy" or "CopyBuffer" for a recognized io package
// call. It matches those two names exactly so io.CopyN is never flagged.
func (f *copyFlow) copyCallName(fun ast.Expr) string {
	switch fn := fun.(type) {
	case *ast.SelectorExpr:
		switch {
		case f.isPkgSelector(fn, f.ioAliases, "Copy"):
			return "Copy"
		case f.isPkgSelector(fn, f.ioAliases, "CopyBuffer"):
			return "CopyBuffer"
		}
	case *ast.Ident:
		if f.dotIO && fn.Obj == nil && (fn.Name == "Copy" || fn.Name == "CopyBuffer") {
			return fn.Name
		}
	}
	return ""
}

func (f *copyFlow) isBoundedWrapper(expr ast.Expr) bool {
	call, ok := stripParens(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return f.isPkgSelector(fun, f.ioAliases, "LimitReader") ||
			f.isPkgSelector(fun, f.httpAliases, "MaxBytesReader")
	case *ast.Ident:
		if fun.Obj != nil {
			return false
		}
		return (f.dotIO && fun.Name == "LimitReader") ||
			(f.dotHTTP && fun.Name == "MaxBytesReader")
	}
	return false
}

func (f *copyFlow) isPkgSelector(sel *ast.SelectorExpr, aliases map[string]bool, name string) bool {
	ident, ok := sel.X.(*ast.Ident)
	return ok && ident.Obj == nil && aliases[ident.Name] && sel.Sel.Name == name
}

func (f *copyFlow) scanFuncLit(lit *ast.FuncLit) {
	child := f.freshFlow()
	if lit.Type != nil {
		child.registerFieldList(lit.Type.Params)
	}
	child.walkFunctionBody(lit.Body)
	f.findings = append(f.findings, child.findings...)
}
