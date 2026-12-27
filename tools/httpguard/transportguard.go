// transportguard.go enforces that every self-built net/http.Transport composite
// literal under top-level extensions/ bounds its TLS handshake with a positive
// TLSHandshakeTimeout. A zero (the Go default) or negative value makes the
// transport wait forever on a half-open TLS handshake and can pin a worker
// goroutine. It is independent of httpguard.go, execguard.go and the other guards.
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

// KindUnboundedTransportHandshake classifies a self-built http.Transport literal
// whose TLSHandshakeTimeout is missing, zero, negative or not statically positive.
const KindUnboundedTransportHandshake FindingKind = "http_transport_without_handshake_timeout"

// TransportBaselineFilename is the shrink-only baseline for unbounded transports.
const TransportBaselineFilename = "unbounded_transport_baseline.json"

// TransportBaselinePath is the repository-relative baseline path read at a base ref.
const TransportBaselinePath = "tools/httpguard/" + TransportBaselineFilename

const transportBaselineDescription = "Shrink-only baseline of self-built net/http.Transport composite literals in extensions/ non-test Go code that do not set a positive TLSHandshakeTimeout. Counts may stay the same or decrease, never increase; files not listed allow 0. Use http.DefaultTransport.(*http.Transport).Clone() or set TLSHandshakeTimeout to a positive duration. Do not add a whole-request Client.Timeout to streaming or WebSocket transports; bound only the handshake. Entries here are extensions deliberately left untouched (avoided directories or open-PR collisions)."

// transportAnalyzer tracks net/http and time import aliases and lexical scopes
// while keeping each block's direct statements independent so a timeout
// assigned inside a branch cannot clear a transport created without one in the
// outer block.
type transportAnalyzer struct {
	fset    *token.FileSet
	relPath string

	// aliases maps every import name bound to path "net/http" (default "http",
	// explicit aliases); dot is the separate dot-import case.
	aliases map[string]bool
	dot     bool

	// timeAliases maps import names bound to path "time"; timeDot is the
	// dot-import case.
	timeAliases map[string]bool
	timeDot     bool

	// scopes is the lexical scope chain; the last map is the current scope.
	scopes []map[string]bool

	// blocks is the chain of block frames currently being walked. Each frame
	// tracks the transports directly declared in that block and their latest
	// guaranteed timeout state.
	blocks []*transportBlockFrame

	findings []Finding
}

// transportState is the per-variable verdict for one transport literal bound in
// a block. safe=false at drain means the literal must be reported. locked means a
// control-flow/use/overwrite/bad-write event made a later straight-line
// assignment unable to guarantee a positive timeout on every path.
type transportState struct {
	line   int
	detail string
	safe   bool
	locked bool
}

type transportBlockFrame struct {
	vars map[string]*transportState
}

// ScanTransportFile parses a single Go source buffer and returns every
// http.Transport literal missing a provably positive TLSHandshakeTimeout.
func ScanTransportFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return scanTransportAST(fset, relPath, file), nil
}

// ScanTransportExtensionsDir walks extensions/ under repoRoot and returns
// findings for all non-test Go files, mirroring ScanExecExtensionsDir's rules.
func ScanTransportExtensionsDir(repoRoot string) ([]Finding, int, error) {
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
		fileFindings, err := ScanTransportFile(rel, src)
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

// EvaluateTransportBaseline compares scanned findings against the baseline.
// Only a count above its baseline is a blocking problem: cleaning calls up never
// fails the gate, matching the repository's "only a rise fails" ratchet rule.
// A file below its baseline produces a non-blocking notice that the baseline can
// be tightened with UPDATE_TRANSPORTGUARD_BASELINE=1.
func EvaluateTransportBaseline(findings []Finding, baseline map[string]int) (problems []string, notices []string) {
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
				"%s: found %d self-built http.Transport literal(s) without a positive TLSHandshakeTimeout, baseline allows %d (%s); clone http.DefaultTransport or set TLSHandshakeTimeout to a positive duration (handshake only, never a whole-request timeout for streaming/WebSocket)",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_TRANSPORTGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, TransportBaselineFilename,
			))
		}
	}
	return problems, notices
}

func scanTransportAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	a := &transportAnalyzer{
		fset:        fset,
		relPath:     relPath,
		aliases:     map[string]bool{},
		timeAliases: map[string]bool{},
		scopes:      []map[string]bool{map[string]bool{}},
	}
	a.collectImports(file)

	// Package-level declarations live in the outermost scope. Only top-level
	// functions are registered here: a method's receiver belongs to the method's
	// own scope, so registering it at package scope would wrongly shadow the
	// net/http alias for unrelated functions in the file. Package-level values
	// and types can likewise shadow the imported qualifier.
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				a.declare(d.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.ValueSpec:
					for _, name := range s.Names {
						a.declare(name.Name)
					}
				case *ast.TypeSpec:
					a.declare(s.Name.Name)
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
			// Package-level initializers are evaluated in the root scope and
			// cannot be cleared by an assignment in a function block.
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, value := range vs.Values {
					a.walkExpr(value, "")
				}
			}
		}
	}
	sort.SliceStable(a.findings, func(i, j int) bool {
		if a.findings[i].Line != a.findings[j].Line {
			return a.findings[i].Line < a.findings[j].Line
		}
		return a.findings[i].Kind < a.findings[j].Kind
	})
	return a.findings
}

func (a *transportAnalyzer) collectImports(file *ast.File) {
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		switch importPath {
		case "net/http":
			if spec.Name == nil {
				a.aliases["http"] = true
				continue
			}
			switch spec.Name.Name {
			case "_":
			case ".":
				a.dot = true
			default:
				a.aliases[spec.Name.Name] = true
			}
		case "time":
			if spec.Name == nil {
				a.timeAliases["time"] = true
				continue
			}
			switch spec.Name.Name {
			case "_":
			case ".":
				a.timeDot = true
			default:
				a.timeAliases[spec.Name.Name] = true
			}
		}
	}
}

func (a *transportAnalyzer) pushScope() {
	a.scopes = append(a.scopes, map[string]bool{})
}

func (a *transportAnalyzer) popScope() {
	a.scopes = a.scopes[:len(a.scopes)-1]
}

func (a *transportAnalyzer) declare(name string) {
	if name == "" || name == "_" {
		return
	}
	a.scopes[len(a.scopes)-1][name] = true
}

// shadowed reports whether name is declared in the current or an enclosing
// function/block scope. Package-level declarations sit in the root scope.
func (a *transportAnalyzer) shadowed(name string) bool {
	for i := len(a.scopes) - 1; i >= 0; i-- {
		if a.scopes[i][name] {
			return true
		}
	}
	return false
}

func (a *transportAnalyzer) declareFieldList(list *ast.FieldList) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		for _, name := range field.Names {
			a.declare(name.Name)
		}
	}
}

func (a *transportAnalyzer) scanFunction(recv, params, results *ast.FieldList, body *ast.BlockStmt) {
	a.pushScope()
	a.declareFieldList(recv)
	a.declareFieldList(params)
	a.declareFieldList(results)
	a.walkBlock(body)
	a.popScope()
}

// walkBlock processes a block's direct statements in source order. Each block
// gets its own frame, so an assignment inside a nested branch cannot clear a
// transport created in an outer block.
func (a *transportAnalyzer) walkBlock(block *ast.BlockStmt) {
	if block == nil {
		return
	}
	a.pushScope()
	frame := &transportBlockFrame{vars: map[string]*transportState{}}
	a.blocks = append(a.blocks, frame)
	for _, stmt := range block.List {
		a.walkStmt(stmt)
	}
	a.drainFrame(frame)
	a.blocks = a.blocks[:len(a.blocks)-1]
	a.popScope()
}

func (a *transportAnalyzer) currentFrame() *transportBlockFrame {
	if len(a.blocks) == 0 {
		return nil
	}
	return a.blocks[len(a.blocks)-1]
}

// compromisePending marks every not-yet-safe transport in the current block as
// locked. It is called before control flow that may skip a later straight-line
// timeout assignment (branches, loops, early return, ...).
func (a *transportAnalyzer) compromisePending() {
	frame := a.currentFrame()
	if frame == nil {
		return
	}
	for _, st := range frame.vars {
		if !st.safe {
			st.locked = true
		}
	}
}

func (a *transportAnalyzer) walkStmt(stmt ast.Stmt) {
	switch x := stmt.(type) {
	case *ast.BlockStmt:
		a.walkBlock(x)
	case *ast.IfStmt:
		a.pushScope()
		if x.Init != nil {
			a.walkStmt(x.Init)
		}
		a.compromisePending()
		a.walkExpr(x.Cond, "")
		a.walkBlock(x.Body)
		if x.Else != nil {
			a.walkStmt(x.Else)
		}
		a.popScope()
	case *ast.ForStmt:
		a.pushScope()
		if x.Init != nil {
			a.walkStmt(x.Init)
		}
		a.compromisePending()
		a.walkExpr(x.Cond, "")
		a.walkBlock(x.Body)
		if x.Post != nil {
			a.walkStmt(x.Post)
		}
		a.popScope()
	case *ast.RangeStmt:
		a.walkExpr(x.X, "")
		a.pushScope()
		a.bindRangeName(x.Key)
		a.bindRangeName(x.Value)
		a.compromisePending()
		a.walkBlock(x.Body)
		a.popScope()
	case *ast.SwitchStmt:
		a.pushScope()
		if x.Init != nil {
			a.walkStmt(x.Init)
		}
		a.compromisePending()
		a.walkExpr(x.Tag, "")
		a.walkBlock(x.Body)
		a.popScope()
	case *ast.TypeSwitchStmt:
		a.pushScope()
		if x.Init != nil {
			a.walkStmt(x.Init)
		}
		a.walkStmt(x.Assign)
		a.compromisePending()
		a.walkBlock(x.Body)
		a.popScope()
	case *ast.SelectStmt:
		a.compromisePending()
		a.walkBlock(x.Body)
	case *ast.CaseClause:
		a.walkCaseClause(x.List, x.Body)
	case *ast.CommClause:
		a.walkCommClause(x.Comm, x.Body)
	case *ast.AssignStmt:
		a.handleAssign(x)
	case *ast.DeclStmt:
		a.handleDecl(x.Decl)
	case *ast.LabeledStmt:
		a.walkStmt(x.Stmt)
	case *ast.ExprStmt:
		a.walkExpr(x.X, "")
	case *ast.ReturnStmt:
		a.compromisePending()
		for _, expr := range x.Results {
			a.walkExpr(expr, "")
		}
	case *ast.GoStmt:
		a.walkExpr(x.Call, "")
	case *ast.DeferStmt:
		a.walkExpr(x.Call, "")
	case *ast.SendStmt:
		a.walkExpr(x.Chan, "")
		a.walkExpr(x.Value, "")
	case *ast.IncDecStmt:
		a.walkExpr(x.X, "")
	case *ast.BranchStmt:
		a.compromisePending()
	default:
		// Covers any statement shape not explicitly listed: inspect its
		// expressions while still owning nested blocks and function literals.
		a.inspectStatement(stmt)
	}
}

func (a *transportAnalyzer) bindRangeName(expr ast.Expr) {
	if ident, ok := expr.(*ast.Ident); ok && ident.Name != "_" {
		a.declare(ident.Name)
	}
}

func (a *transportAnalyzer) walkCaseClause(list []ast.Expr, body []ast.Stmt) {
	a.pushScope()
	frame := &transportBlockFrame{vars: map[string]*transportState{}}
	a.blocks = append(a.blocks, frame)
	for _, expr := range list {
		a.walkExpr(expr, "")
	}
	for _, stmt := range body {
		a.walkStmt(stmt)
	}
	a.drainFrame(frame)
	a.blocks = a.blocks[:len(a.blocks)-1]
	a.popScope()
}

// walkCommClause handles one select clause as its own implicit block: the
// communication assignment (including its short declaration) and the clause
// body share one scope and frame, so a variable bound by `case x := <-ch` does
// not leak into sibling clauses or the default clause.
func (a *transportAnalyzer) walkCommClause(comm ast.Stmt, body []ast.Stmt) {
	a.pushScope()
	frame := &transportBlockFrame{vars: map[string]*transportState{}}
	a.blocks = append(a.blocks, frame)
	if comm != nil {
		a.walkStmt(comm)
	}
	for _, stmt := range body {
		a.walkStmt(stmt)
	}
	a.drainFrame(frame)
	a.blocks = a.blocks[:len(a.blocks)-1]
	a.popScope()
}

// inspectStatement is a fallback that walks expressions but intercepts nested
// blocks and function literals so their scopes stay independent.
func (a *transportAnalyzer) inspectStatement(stmt ast.Stmt) {
	ast.Inspect(stmt, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.BlockStmt:
			a.walkBlock(x)
			return false
		case *ast.FuncLit:
			a.walkFuncLit(x)
			return false
		case *ast.CompositeLit:
			if a.isTransportType(x.Type) {
				a.handleTransportLit(x, "")
				return false
			}
		}
		return true
	})
}

func (a *transportAnalyzer) walkFuncLit(lit *ast.FuncLit) {
	a.pushScope()
	a.declareFieldList(lit.Type.Params)
	a.declareFieldList(lit.Type.Results)
	a.walkBlock(lit.Body)
	a.popScope()
}

func (a *transportAnalyzer) handleAssign(stmt *ast.AssignStmt) {
	// The RHS is evaluated before a short declaration binds its names.
	for i, rhs := range stmt.Rhs {
		bind := ""
		if i < len(stmt.Lhs) {
			if ident, ok := stmt.Lhs[i].(*ast.Ident); ok {
				bind = ident.Name
			}
		}
		a.walkExpr(rhs, bind)
	}

	// A short declaration binds its LHS names only after the RHS is evaluated.
	if stmt.Tok == token.DEFINE {
		for _, lhs := range stmt.Lhs {
			if ident, ok := lhs.(*ast.Ident); ok {
				a.declare(ident.Name)
			}
		}
		return
	}

	if stmt.Tok != token.ASSIGN || len(stmt.Lhs) != 1 || len(stmt.Rhs) != 1 {
		return
	}

	// An assignment to the handshake field updates the tracked state in the
	// current block. It is restricted to the top frame so a branch assignment
	// cannot affect an outer declaration.
	if sel, ok := stmt.Lhs[0].(*ast.SelectorExpr); ok && sel.Sel.Name == "TLSHandshakeTimeout" {
		if ident, ok := sel.X.(*ast.Ident); ok {
			if st := a.stateFor(ident.Name); st != nil {
				sign, known := a.durationSign(stmt.Rhs[0])
				switch {
				case known && sign > 0 && !st.locked:
					st.safe = true
				default:
					st.locked = true
					st.safe = false
					st.detail = transportProblemDetailAt(stmt.Rhs[0], a.durationSign)
				}
			}
		}
		return
	}

	// A plain assignment to an identifier overwrites the bound transport. If
	// the RHS is itself a transport literal it has already replaced the state;
	// otherwise the previous literal may have escaped or been used, so keep it
	// flagged rather than letting a later field write clear it.
	if ident, ok := stmt.Lhs[0].(*ast.Ident); ok {
		if _, isLit := unwrapUnaryParen(stmt.Rhs[0]).(*ast.CompositeLit); !isLit {
			if st := a.stateFor(ident.Name); st != nil {
				st.locked = true
				st.safe = false
				st.detail = "transport variable is reassigned or passed elsewhere before TLSHandshakeTimeout is guaranteed positive"
			}
		}
	}
}

// stateFor returns the state for name in the current block frame. Field writes
// only affect the block that directly contains the assignment.
func (a *transportAnalyzer) stateFor(name string) *transportState {
	frame := a.currentFrame()
	if frame == nil {
		return nil
	}
	return frame.vars[name]
}

// noteUse marks an unsafe transport as compromised when its identifier is read
// or passed anywhere (RHS, call argument, return value, ...) before a safe
// timeout has been guaranteed. It searches block frames so a use inside a
// nested branch also compromises an outer declaration.
func (a *transportAnalyzer) noteUse(name string) {
	for i := len(a.blocks) - 1; i >= 0; i-- {
		if st := a.blocks[i].vars[name]; st != nil {
			if !st.safe {
				st.locked = true
			}
			return
		}
	}
}

func (a *transportAnalyzer) handleDecl(decl ast.Decl) {
	gen, ok := decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gen.Specs {
		switch s := spec.(type) {
		case *ast.ValueSpec:
			for i, value := range s.Values {
				bind := ""
				if i < len(s.Names) {
					bind = s.Names[i].Name
				}
				a.walkExpr(value, bind)
			}
			for _, name := range s.Names {
				a.declare(name.Name)
			}
		case *ast.TypeSpec:
			a.declare(s.Name.Name)
		}
	}
}

// walkExpr inspects an expression. When the expression root is itself a
// net/http.Transport literal, bind names the variable it is assigned to so a
// later same-block field assignment can clear it. Nested literals (for example
// inside &http.Client{Transport: ...}) cannot be reassigned through the client
// and are reported immediately.
func (a *transportAnalyzer) walkExpr(expr ast.Expr, bind string) {
	if expr == nil {
		return
	}
	if lit, ok := unwrapUnaryParen(expr).(*ast.CompositeLit); ok && a.isTransportType(lit.Type) {
		a.handleTransportLit(lit, bind)
		return
	}
	ast.Inspect(expr, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.FuncLit:
			a.walkFuncLit(x)
			return false
		case *ast.CompositeLit:
			if a.isTransportType(x.Type) {
				a.handleTransportLit(x, "")
				return false
			}
		case *ast.Ident:
			a.noteUse(x.Name)
		}
		return true
	})
}

func unwrapUnaryParen(expr ast.Expr) ast.Expr {
	expr = unwrapParen(expr)
	if unary, ok := expr.(*ast.UnaryExpr); ok && unary.Op == token.AND {
		expr = unary.X
	}
	return unwrapParen(expr)
}

// isTransportType reports whether expr names net/http.Transport through the
// default import, an explicit alias or a dot import. A same-named local,
// parameter, receiver, package-level declaration or non-net/http qualifier is
// not the imported type and is ignored.
func (a *transportAnalyzer) isTransportType(expr ast.Expr) bool {
	switch t := unwrapParen(expr).(type) {
	case *ast.SelectorExpr:
		if t.Sel.Name != "Transport" {
			return false
		}
		ident, ok := t.X.(*ast.Ident)
		if !ok {
			return false
		}
		if !a.aliases[ident.Name] || a.shadowed(ident.Name) {
			return false
		}
		return true
	case *ast.Ident:
		return a.dot && t.Name == "Transport" && !a.shadowed("Transport")
	default:
		return false
	}
}

// handleTransportLit evaluates the literal, records or emits its finding, and
// always recurses into the literal's field expressions so a transport nested in
// a closure or other field is not swallowed by the outer literal.
func (a *transportAnalyzer) handleTransportLit(lit *ast.CompositeLit, bind string) {
	sign, known, present := a.handshakeTimeoutSign(lit)
	safe := present && known && sign > 0
	detail := transportProblemDetail(sign, known, present)
	line := a.fset.Position(lit.Pos()).Line

	// Recurse into every field expression before returning so nested
	// function literals and composites are scanned independently.
	for _, elt := range lit.Elts {
		a.walkExpr(elt, "")
	}

	if bind != "" {
		if frame := a.currentFrame(); frame != nil {
			// Replacing an existing binding drops its state from the frame. If
			// the previous literal was still unsafe, emit it now so reassignment
			// to a bounded literal cannot silently swallow the earlier finding.
			if prev := frame.vars[bind]; prev != nil && !prev.safe {
				a.addFinding(prev.line, prev.detail)
			}
			frame.vars[bind] = &transportState{line: line, detail: detail, safe: safe}
			return
		}
	}
	if !safe {
		a.addFinding(line, detail)
	}
}

// drainFrame emits every transport state still unsafe at block end.
func (a *transportAnalyzer) drainFrame(frame *transportBlockFrame) {
	var pending []*transportState
	for _, st := range frame.vars {
		if !st.safe {
			pending = append(pending, st)
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		return pending[i].line < pending[j].line
	})
	for _, st := range pending {
		a.addFinding(st.line, st.detail)
	}
}

func (a *transportAnalyzer) addFinding(line int, detail string) {
	a.findings = append(a.findings, Finding{
		File:   a.relPath,
		Line:   line,
		Kind:   KindUnboundedTransportHandshake,
		Detail: detail,
	})
}

func transportProblemDetail(sign int, known, present bool) string {
	if !present {
		return "http.Transport literal does not set TLSHandshakeTimeout; add TLSHandshakeTimeout: 10 * time.Second (handshake bound only; do not add a whole-request Client.Timeout for streaming or WebSocket transports)"
	}
	if !known {
		return "http.Transport literal TLSHandshakeTimeout value cannot be proven positive; use a positive constant duration such as 10 * time.Second"
	}
	switch {
	case sign == 0:
		return "http.Transport literal sets TLSHandshakeTimeout to a zero duration, which means never timeout; use a positive duration such as 10 * time.Second"
	case sign < 0:
		return "http.Transport literal sets TLSHandshakeTimeout to a negative duration; use a positive duration such as 10 * time.Second"
	default:
		return "http.Transport literal TLSHandshakeTimeout value cannot be proven positive; use a positive constant duration such as 10 * time.Second"
	}
}

// transportProblemDetailAt renders the detail for a later field assignment value.
func transportProblemDetailAt(expr ast.Expr, signOf func(ast.Expr) (int, bool)) string {
	sign, known := signOf(expr)
	if !known {
		return "http.Transport TLSHandshakeTimeout was later overwritten with a value that cannot be proven positive; keep a positive constant duration such as 10 * time.Second"
	}
	if sign == 0 {
		return "http.Transport TLSHandshakeTimeout was later overwritten to zero, which means never timeout; keep a positive duration such as 10 * time.Second"
	}
	return "http.Transport TLSHandshakeTimeout was later overwritten to a negative duration; keep a positive duration such as 10 * time.Second"
}

// handshakeTimeoutSign returns the static sign of the TLSHandshakeTimeout field,
// whether its value is statically known, and whether the field is present.
func (a *transportAnalyzer) handshakeTimeoutSign(lit *ast.CompositeLit) (sign int, known bool, present bool) {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok || key.Name != "TLSHandshakeTimeout" {
			continue
		}
		s, known := a.durationSign(kv.Value)
		return s, known, true
	}
	return 0, false, false
}

// durationSign evaluates the sign of a static duration expression: -1, 0 or +1.
// known is false when the expression cannot be evaluated from source alone (a
// variable, an ambiguous subtraction, a call other than time.Duration(...),
// etc.), so the caller fails closed rather than assuming a positive timeout.
func (a *transportAnalyzer) durationSign(expr ast.Expr) (sign int, known bool) {
	switch e := unwrapParen(expr).(type) {
	case *ast.BasicLit:
		if e.Kind == token.INT {
			value, err := strconv.ParseInt(e.Value, 0, 64)
			if err != nil {
				return 0, false
			}
			switch {
			case value < 0:
				return -1, true
			case value > 0:
				return 1, true
			default:
				return 0, true
			}
		}
		if e.Kind == token.FLOAT {
			value, err := strconv.ParseFloat(e.Value, 64)
			if err != nil {
				return 0, false
			}
			switch {
			case value < 0:
				return -1, true
			case value > 0:
				return 1, true
			default:
				return 0, true
			}
		}
		return 0, false
	case *ast.UnaryExpr:
		s, ok := a.durationSign(e.X)
		if !ok {
			return 0, false
		}
		if e.Op == token.SUB {
			return -s, true
		}
		if e.Op == token.ADD {
			return s, true
		}
		return 0, false
	case *ast.BinaryExpr:
		l, lok := a.durationSign(e.X)
		r, rok := a.durationSign(e.Y)
		if !lok || !rok {
			return 0, false
		}
		switch e.Op {
		case token.MUL:
			return l * r, true
		case token.ADD:
			switch {
			case l == 0:
				return r, true
			case r == 0:
				return l, true
			case l == r:
				return l, true
			default:
				return 0, false
			}
		case token.SUB:
			switch {
			case r == 0:
				return l, true
			case l == 0:
				return -r, true
			case l == 1 && r == -1:
				return 1, true
			case l == -1 && r == 1:
				return -1, true
			default:
				// Same-sign operands (1-1 or -1-(-1)) need magnitudes to
				// determine the result, so fail closed.
				return 0, false
			}
		default:
			return 0, false
		}
	case *ast.SelectorExpr:
		if a.isTimeSelector(e) {
			switch e.Sel.Name {
			case "Nanosecond", "Microsecond", "Millisecond", "Second", "Minute", "Hour":
				return 1, true
			default:
				return 0, false
			}
		}
		return 0, false
	case *ast.Ident:
		// Dot-imported time unit constants. A shadowed name is a local value and
		// cannot be trusted.
		if a.timeDot && !a.shadowed(e.Name) {
			switch e.Name {
			case "Nanosecond", "Microsecond", "Millisecond", "Second", "Minute", "Hour":
				return 1, true
			}
		}
		// A bare identifier is a named constant or variable whose value is not
		// resolved without type information, so fail closed.
		return 0, false
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Duration" || len(e.Args) != 1 || !a.isTimeSelector(sel) {
			return 0, false
		}
		return a.durationSign(e.Args[0])
	default:
		return 0, false
	}
}

// isTimeSelector reports whether sel is qualified by an unshadowed alias of the
// time package (default "time" or an explicit import alias).
func (a *transportAnalyzer) isTimeSelector(sel *ast.SelectorExpr) bool {
	ident, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return a.timeAliases[ident.Name] && !a.shadowed(ident.Name)
}
