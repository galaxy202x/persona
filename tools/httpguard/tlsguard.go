// tlsguard.go enforces safe crypto/tls.Config usage across top-level
// extensions/ using Go's AST parser and a shrink-only baseline ratchet. It is
// independent of the HTTP client, context, body, transport and server guards.
//
// The guard keys every check on the import path "crypto/tls", never on field
// names alone, so same-shaped options such as websocket.AcceptOptions are not
// mistaken for TLS configuration. It tracks tls.Config values through local
// assignments and block-scoped control flow so an explicit, unconditional
// peer-verification callback suppresses the insecure-skip-verify finding,
// while a callback set on only one branch does not.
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

const (
	// KindTLSInsecureSkipVerify classifies a crypto/tls.Config that
	// disables certificate verification without a custom verification callback.
	KindTLSInsecureSkipVerify FindingKind = "tls_config_insecure_skip_verify"
	// KindTLSWeakVersion classifies a crypto/tls.Config that pins a TLS
	// 1.0/1.1 (or SSL 3.0) protocol version.
	KindTLSWeakVersion FindingKind = "tls_config_weak_protocol_version"
)

// TLSBaselineFilename is the shrink-only baseline for insecure TLS
// findings.
const TLSBaselineFilename = "insecure_tls_baseline.json"

// TLSGuardBaselinePath is the repository-relative path used by the baseline
// ratchet and by `git show` base comparisons.
const TLSGuardBaselinePath = "tools/httpguard/" + TLSBaselineFilename

const tlsBaselineDescription = "Shrink-only baseline of crypto/tls.Config settings in extensions/ non-test Go code that disable certificate verification (InsecureSkipVerify: true) without a non-nil VerifyPeerCertificate or VerifyConnection callback, or pin weak protocol versions (MinVersion/MaxVersion tls.VersionSSL30/VersionTLS10/VersionTLS11 or 0x0300/0x0301/0x0302). Counts may stay the same or decrease, never increase; files not listed allow 0. Verify peers with pinned RootCAs, VerifyPeerCertificate or VerifyConnection, and set MinVersion to tls.VersionTLS12 or newer."

// tlsGuard version constants are the numeric protocol values defined by
// crypto/tls.
const (
	tlsGuardVersionSSL30 = 0x0300
	tlsVersionTLS10      = 0x0301
	tlsVersionTLS11      = 0x0302
)

// tlsImports records the local names bound to the "crypto/tls" package.
type tlsImports struct {
	aliases map[string]bool
	dot     bool
}

// tlsGuardState is the flow-sensitive state of one tracked tls.Config value
// (identified by a local name or a selector chain such as tr.TLSClientConfig)
// within one block.
type tlsGuardState struct {
	insecure       bool
	insecureLine   int
	insecureOffset int
	detail         string
	callback       bool
}

type tlsGuardStates map[string]*tlsGuardState

func (in tlsGuardStates) clone() tlsGuardStates {
	out := make(tlsGuardStates, len(in))
	for key, st := range in {
		cp := *st
		out[key] = &cp
	}
	return out
}

// tlsAnalyzer holds mutable local state for one function declaration,
// function literal or package-level GenDecl. Each top-level declaration gets
// a fresh analyzer so variables never leak across functions.
type tlsAnalyzer struct {
	fset     *token.FileSet
	relPath  string
	imports  tlsImports
	findings []Finding
	emitted  map[string]bool
	scopes   []map[string]bool
}

// ScanTLSFile parses a single Go source buffer and returns every unsafe
// crypto/tls.Config setting.
func ScanTLSFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return scanTLSAST(fset, relPath, file), nil
}

// ScanTLSExtensionsDir walks extensions/ under repoRoot and returns
// findings for all non-test Go files, mirroring ScanExtensionsDir's traversal.
func ScanTLSExtensionsDir(repoRoot string) ([]Finding, int, error) {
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
		fileFindings, err := ScanTLSFile(rel, src)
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

// EvaluateTLSBaseline compares scanned findings against the baseline.
// Every over-baseline file is a blocking problem; a file that improved below
// its baseline is also blocking until the baseline is tightened so the
// allowance cannot silently become slack.
func EvaluateTLSBaseline(findings []Finding, baseline map[string]int) []string {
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
				"%s: found %d unsafe crypto/tls.Config setting(s), baseline allows %d (%s); verify peers with pinned RootCAs, VerifyPeerCertificate or VerifyConnection and use tls.VersionTLS12 or newer",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_TLSGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, TLSBaselineFilename,
			))
		}
	}
	return problems
}

func collectTLSImports(file *ast.File) tlsImports {
	imports := tlsImports{aliases: map[string]bool{}}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath != "crypto/tls" {
			continue
		}
		if spec.Name == nil {
			imports.aliases["tls"] = true
			continue
		}
		switch spec.Name.Name {
		case "_":
		case ".":
			imports.dot = true
		default:
			imports.aliases[spec.Name.Name] = true
		}
	}
	return imports
}

func scanTLSAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	imports := collectTLSImports(file)
	if len(imports.aliases) == 0 && !imports.dot {
		return nil
	}

	var findings []Finding
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			a := newTLSAnalyzer(fset, relPath, imports)
			a.bindFieldList(d.Recv)
			a.bindFieldList(d.Type.Params)
			a.bindFieldList(d.Type.Results)
			a.processBlock(d.Body, tlsGuardStates{}, true)
			findings = append(findings, a.findings...)
		case *ast.GenDecl:
			if d.Tok != token.VAR && d.Tok != token.CONST {
				continue
			}
			a := newTLSAnalyzer(fset, relPath, imports)
			states := tlsGuardStates{}
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				a.bindValueSpec(vs)
				for i, name := range vs.Names {
					var value ast.Expr
					switch {
					case i < len(vs.Values):
						value = vs.Values[i]
					case len(vs.Values) == 1:
						value = vs.Values[0]
					}
					if value != nil {
						a.handleValue(value, name.Name, states)
					}
				}
			}
			a.flushStates(states)
			findings = append(findings, a.findings...)
		}
	}
	return findings
}

func newTLSAnalyzer(fset *token.FileSet, relPath string, imports tlsImports) *tlsAnalyzer {
	return &tlsAnalyzer{
		fset:    fset,
		relPath: relPath,
		imports: imports,
		emitted: map[string]bool{},
		scopes:  []map[string]bool{map[string]bool{}},
	}
}

func (a *tlsAnalyzer) pushScope() {
	a.scopes = append(a.scopes, map[string]bool{})
}

func (a *tlsAnalyzer) popScope() {
	a.scopes = a.scopes[:len(a.scopes)-1]
}

func (a *tlsAnalyzer) lookup(name string) bool {
	for i := len(a.scopes) - 1; i >= 0; i-- {
		if isTLS, ok := a.scopes[i][name]; ok {
			return isTLS
		}
	}
	return false
}

func (a *tlsAnalyzer) define(name string, isTLS bool) {
	a.scopes[len(a.scopes)-1][name] = isTLS
}

func (a *tlsAnalyzer) bind(name string, isTLS bool) {
	for i := len(a.scopes) - 1; i >= 0; i-- {
		if _, ok := a.scopes[i][name]; ok {
			a.scopes[i][name] = isTLS
			return
		}
	}
	a.define(name, isTLS)
}

// bindFieldList binds named parameters and results whose type is
// crypto/tls.Config or *crypto/tls.Config.
func (a *tlsAnalyzer) bindFieldList(fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		if !a.imports.isConfigType(field.Type) {
			continue
		}
		for _, name := range field.Names {
			a.define(name.Name, true)
		}
	}
}

// bindValueSpec binds a local or package-level var whose declared type or
// initializer is a crypto/tls.Config.
func (a *tlsAnalyzer) bindValueSpec(vs *ast.ValueSpec) {
	declared := a.imports.isConfigType(vs.Type)
	for i, name := range vs.Names {
		isTLS := declared
		if !isTLS {
			value := ast.Expr(nil)
			if i < len(vs.Values) {
				value = vs.Values[i]
			} else if len(vs.Values) == 1 {
				value = vs.Values[0]
			}
			if value != nil {
				isTLS = a.inferredConfig(value)
			}
		}
		a.define(name.Name, isTLS)
	}
}

// processBlock walks a block in source order with its own variable scope. The
// incoming map is the enclosing block's flow state. Risky changes introduced in
// a nested block are propagated conservatively back to it; inherited keys are
// never reported merely because a nested block ends. root marks a function or
// closure body, whose end is a real reporting boundary.
func (a *tlsAnalyzer) processBlock(b *ast.BlockStmt, incoming tlsGuardStates, root bool) {
	if b == nil {
		return
	}
	a.processStatementList(b.List, incoming, root)
}

// processStatementList processes one child scope and merges its result back
// into parent. It returns the child state for clause-specific callers.
func (a *tlsAnalyzer) processStatementList(list []ast.Stmt, parent tlsGuardStates, root bool) tlsGuardStates {
	child := parent.clone()
	a.pushScope()
	for _, stmt := range list {
		if a.processStmt(stmt, child) {
			break
		}
	}
	a.popScope()
	a.finishChildScope(parent, child, root)
	return child
}

// finishChildScope applies block-exit semantics. At a function/closure body
// end every still-unsafe state is reported. For a nested block, variables
// created inside it are checked when their scope ends; variables inherited
// from the enclosing block are never reported at block end, and only an unsafe
// child state (insecure without a callback, including a callback cleared to nil)
// is propagated. A callback set conditionally never whitelists the parent.
func (a *tlsAnalyzer) finishChildScope(parent, child tlsGuardStates, root bool) {
	if root {
		for _, st := range child {
			a.emitRisk("", st)
		}
		return
	}
	for key, st := range child {
		if st == nil {
			continue
		}
		inherited := tlsGuardIsSelectorKey(key) || parent[key] != nil || a.hasOuterName(tlsGuardRootName(key))
		if !inherited {
			if st.insecure && !st.callback {
				a.emitRisk(key, st)
			}
			continue
		}
		if st.insecure && !st.callback {
			p := parent[key]
			if p == nil {
				cp := *st
				parent[key] = &cp
				continue
			}
			p.insecure = true
			p.callback = false
			if st.insecureLine != 0 {
				p.insecureLine = st.insecureLine
				p.insecureOffset = st.insecureOffset
				p.detail = st.detail
			}
		}
	}
}

func (a *tlsAnalyzer) hasOuterName(name string) bool {
	if name == "" {
		return false
	}
	for i := len(a.scopes) - 1; i >= 0; i-- {
		if _, ok := a.scopes[i][name]; ok {
			return true
		}
	}
	return false
}

// bindRangeVar declares a range Key/Value identifier in the current scope.
// Without type information the value is conservatively treated as a non-TLS
// variable; assignments through it are still handled when it resolves to a
// tracked tls.Config elsewhere.
func (a *tlsAnalyzer) bindRangeVar(expr ast.Expr) {
	ident, ok := expr.(*ast.Ident)
	if !ok || ident.Name == "_" {
		return
	}
	a.define(ident.Name, false)
}

func tlsGuardIsSelectorKey(key string) bool {
	return strings.Contains(key, ".")
}

func tlsGuardRootName(key string) string {
	if i := strings.IndexByte(key, '.'); i >= 0 {
		return key[:i]
	}
	return key
}

// processStmt walks one statement. It returns true when the statement
// terminates its block (an early return), so later statements are unreachable.
func (a *tlsAnalyzer) processStmt(stmt ast.Stmt, states tlsGuardStates) bool {
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		a.processBlock(s, states, false)
	case *ast.AssignStmt:
		a.processAssign(s, states)
	case *ast.DeclStmt:
		a.processDecl(s, states)
	case *ast.LabeledStmt:
		return a.processStmt(s.Stmt, states)
	case *ast.IfStmt:
		a.processIfStmt(s, states, false)
	case *ast.ForStmt:
		// The loop header declares variables scoped to the whole statement;
		// push a scope so an init variable shadows an outer name only here and
		// never leaks into statements after the loop.
		a.pushScope()
		child := states.clone()
		if s.Init != nil {
			a.processStmt(s.Init, child)
		}
		a.scanNested(s.Cond)
		a.processBlock(s.Body, child, false)
		if s.Post != nil {
			a.processStmt(s.Post, child)
		}
		a.popScope()
		a.finishChildScope(states, child, false)
	case *ast.RangeStmt:
		a.pushScope()
		child := states.clone()
		a.bindRangeVar(s.Key)
		a.bindRangeVar(s.Value)
		a.scanNested(s.X)
		a.processBlock(s.Body, child, false)
		a.popScope()
		a.finishChildScope(states, child, false)
	case *ast.SwitchStmt:
		a.pushScope()
		if s.Init != nil {
			a.processStmt(s.Init, states)
		}
		a.scanNested(s.Tag)
		a.processCaseClauses(s.Body, states)
		a.popScope()
	case *ast.TypeSwitchStmt:
		a.pushScope()
		if s.Init != nil {
			a.processStmt(s.Init, states)
		}
		a.processStmt(s.Assign, states)
		a.processCaseClauses(s.Body, states)
		a.popScope()
	case *ast.SelectStmt:
		a.processSelectClauses(s.Body, states)
	case *ast.ReturnStmt:
		for _, expr := range s.Results {
			a.scanNested(expr)
		}
		// An early return leaves the function on this path; report any active
		// insecure config that lacks a callback before propagating the state.
		for _, st := range states {
			a.emitRisk("", st)
		}
		return true
	case *ast.ExprStmt:
		a.scanNested(s.X)
	case *ast.GoStmt:
		a.scanNested(s.Call)
	case *ast.DeferStmt:
		a.scanNested(s.Call)
	case *ast.SendStmt:
		a.scanNested(s.Chan)
		a.scanNested(s.Value)
	case *ast.IncDecStmt, *ast.BranchStmt, *ast.EmptyStmt:
		// No expressions that construct a config.
	default:
		// Fall back to a nested literal scan so future statement kinds are
		// still checked.
		a.scanNode(stmt)
	}
	return false
}

// processIfStmt analyzes an if statement. conditional marks an else-if node,
// whose init runs only on a non-taken path of its parent and therefore must
// stay isolated from the enclosing state. A top-level init runs unconditionally
// before the condition, so its updates to an existing outer config are synced
// back; a short declaration that shadows the outer name is never merged back.
func (a *tlsAnalyzer) processIfStmt(s *ast.IfStmt, states tlsGuardStates, conditional bool) {
	a.pushScope()
	child := states.clone()
	shadowed := map[string]bool{}
	if s.Init != nil {
		a.collectShortDeclNames(s.Init, shadowed)
		a.processStmt(s.Init, child)
		if !conditional {
			for key := range states {
				if shadowed[tlsGuardRootName(key)] {
					continue
				}
				if st := child[key]; st != nil {
					cp := *st
					states[key] = &cp
				}
			}
		}
	}
	a.scanNested(s.Cond)
	a.processBlock(s.Body, child, false)
	if s.Else != nil {
		switch elseStmt := s.Else.(type) {
		case *ast.BlockStmt:
			a.processBlock(elseStmt, child, false)
		case *ast.IfStmt:
			a.processIfStmt(elseStmt, child, true)
		}
	}
	a.popScope()
	// Shadowed init variables are local to this if scope: report a risky local
	// state on exit, but never overwrite the outer config state.
	for key, st := range child {
		if shadowed[tlsGuardRootName(key)] {
			a.emitRisk(key, st)
			delete(child, key)
		}
	}
	a.finishChildScope(states, child, false)
}

// collectShortDeclNames records simple names bound by := in the top-level
// if-init statement only. It must not descend into nested function literals:
// a same-named local inside a callback body is not an if-init shadow binding.
func (a *tlsAnalyzer) collectShortDeclNames(stmt ast.Stmt, names map[string]bool) {
	assign, ok := stmt.(*ast.AssignStmt)
	if !ok || assign.Tok != token.DEFINE {
		return
	}
	for _, lhs := range assign.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
			names[id.Name] = true
		}
	}
}

func (a *tlsAnalyzer) processCaseClauses(body *ast.BlockStmt, states tlsGuardStates) {
	if body == nil {
		return
	}
	for _, stmt := range body.List {
		clause, ok := stmt.(*ast.CaseClause)
		if !ok {
			a.processStmt(stmt, states)
			continue
		}
		for _, expr := range clause.List {
			a.scanNested(expr)
		}
		a.processStatementList(clause.Body, states, false)
	}
}

func (a *tlsAnalyzer) processSelectClauses(body *ast.BlockStmt, states tlsGuardStates) {
	if body == nil {
		return
	}
	for _, stmt := range body.List {
		clause, ok := stmt.(*ast.CommClause)
		if !ok {
			a.processStmt(stmt, states)
			continue
		}
		list := make([]ast.Stmt, 0, len(clause.Body)+1)
		if clause.Comm != nil {
			list = append(list, clause.Comm)
		}
		list = append(list, clause.Body...)
		a.processStatementList(list, states, false)
	}
}

func (a *tlsAnalyzer) processDecl(stmt *ast.DeclStmt, states tlsGuardStates) {
	gen, ok := stmt.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		a.bindValueSpec(vs)
		for i, name := range vs.Names {
			var value ast.Expr
			switch {
			case i < len(vs.Values):
				value = vs.Values[i]
			case len(vs.Values) == 1:
				value = vs.Values[0]
			}
			if value != nil {
				a.handleValue(value, name.Name, states)
			}
		}
	}
}

func tlsGuardRHSAt(stmt *ast.AssignStmt, index int) ast.Expr {
	if index < len(stmt.Rhs) {
		return stmt.Rhs[index]
	}
	if len(stmt.Rhs) == 1 {
		return stmt.Rhs[0]
	}
	return nil
}

func (a *tlsAnalyzer) processAssign(stmt *ast.AssignStmt, states tlsGuardStates) {
	for i, lhs := range stmt.Lhs {
		a.processLHS(lhs, tlsGuardRHSAt(stmt, i), stmt.Tok, states)
	}
}

func (a *tlsAnalyzer) processLHS(lhs ast.Expr, rhs ast.Expr, tok token.Token, states tlsGuardStates) {
	switch left := lhs.(type) {
	case *ast.Ident:
		isTLS := a.inferredConfig(rhs)
		if tok == token.DEFINE {
			a.define(left.Name, isTLS)
		} else {
			a.bind(left.Name, isTLS)
		}
		if !isTLS {
			if st := states[left.Name]; st != nil {
				a.emitRisk(left.Name, st)
				delete(states, left.Name)
			}
			a.scanNested(rhs)
			return
		}
		// Replace any previous state for this name before seeding from the RHS.
		if st := states[left.Name]; st != nil {
			a.emitRisk(left.Name, st)
		}
		delete(states, left.Name)
		if lit, ok := tlsGuardConfigLiteral(rhs); ok && a.imports.isConfigType(lit.Type) {
			a.analyzeLiteral(lit, left.Name, states)
			a.scanFuncLits(lit)
			return
		}
		if rhsIdent, ok := unwrapParen(rhs).(*ast.Ident); ok {
			if old := states[rhsIdent.Name]; old != nil {
				cp := *old
				states[left.Name] = &cp
			}
		}
		a.scanNested(rhs)
	case *ast.SelectorExpr:
		field := left.Sel.Name
		// `tr.TLSClientConfig = &tls.Config{...}` replaces the whole config.
		if field == "TLSClientConfig" {
			key, chainOK := tlsGuardExprKey(left)
			if !chainOK {
				// A call/index-rooted chain (e.g. getTr().TLSClientConfig) has no
				// stable identity; report the literal directly and never merge it
				// into a shared key that another object could reuse.
				if lit, ok := tlsGuardConfigLiteral(rhs); ok && a.imports.isConfigType(lit.Type) {
					a.analyzeLiteral(lit, "", nil)
					a.scanFuncLits(lit)
				} else {
					a.scanNested(rhs)
				}
				return
			}
			if st := states[key]; st != nil {
				a.emitRisk(key, st)
				delete(states, key)
			}
			if lit, ok := tlsGuardConfigLiteral(rhs); ok && a.imports.isConfigType(lit.Type) {
				a.analyzeLiteral(lit, key, states)
				a.scanFuncLits(lit)
				return
			}
			a.scanNested(rhs)
			return
		}
		key, ok := a.selectorConfigKey(left.X)
		if !ok {
			a.scanNested(rhs)
			return
		}
		switch field {
		case "InsecureSkipVerify":
			st := a.stateFor(key, states)
			switch {
			case isTrueBool(rhs):
				st.insecure = true
				st.insecureLine = a.fset.Position(left.Pos()).Line
				st.insecureOffset = a.fset.Position(left.Pos()).Offset
				st.detail = fmt.Sprintf(
					"crypto/tls.Config field assignment %s.%s = true; verify peers with pinned RootCAs, VerifyPeerCertificate or VerifyConnection instead",
					key, field)
			case tlsGuardIsFalse(rhs):
				st.insecure = false
				st.insecureLine = 0
				st.insecureOffset = 0
				st.detail = ""
			}
		case "VerifyPeerCertificate", "VerifyConnection":
			st := a.stateFor(key, states)
			st.callback = tlsGuardIsRealCallback(rhs)
		case "MinVersion", "MaxVersion":
			if label, weak := a.imports.weakVersion(rhs); weak {
				a.addFinding(a.fset.Position(left.Pos()).Line, KindTLSWeakVersion, fmt.Sprintf(
					"crypto/tls.Config field assignment %s.%s = %s; use tls.VersionTLS12 or newer",
					key, field, label))
			}
		default:
			a.scanNested(rhs)
		}
	default:
		a.scanNested(rhs)
	}
}

// selectorConfigKey resolves the receiver of a tls.Config field assignment to
// a stable key: a tracked local name (cfg) or a transport's TLSClientConfig
// selector chain (tr.TLSClientConfig).
func (a *tlsAnalyzer) selectorConfigKey(expr ast.Expr) (string, bool) {
	switch x := unwrapParen(expr).(type) {
	case *ast.Ident:
		if a.lookup(x.Name) {
			return x.Name, true
		}
	case *ast.SelectorExpr:
		if x.Sel.Name == "TLSClientConfig" {
			if key, ok := tlsGuardExprKey(x); ok {
				return key, true
			}
		}
	}
	return "", false
}

func (a *tlsAnalyzer) stateFor(key string, states tlsGuardStates) *tlsGuardState {
	st := states[key]
	if st == nil {
		st = &tlsGuardState{}
		states[key] = st
	}
	return st
}

// handleValue binds a value to a config key when it is a direct tls.Config
// literal, and otherwise scans nested literals as unbound.
func (a *tlsAnalyzer) handleValue(expr ast.Expr, key string, states tlsGuardStates) {
	if lit, ok := tlsGuardConfigLiteral(expr); ok && a.imports.isConfigType(lit.Type) {
		a.analyzeLiteral(lit, key, states)
		a.scanFuncLits(lit)
		return
	}
	a.scanNested(expr)
}

// scanNested reports tls.Config literals that are not directly bound to a
// tracked key (function arguments, return values, fields of another literal).
func (a *tlsAnalyzer) scanNested(expr ast.Expr) {
	if expr == nil {
		return
	}
	a.scanNode(expr)
}

func (a *tlsAnalyzer) scanNode(node ast.Node) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if fn, ok := n.(*ast.FuncLit); ok {
			a.scanFuncLit(fn)
			return false
		}
		lit, ok := n.(*ast.CompositeLit)
		if !ok || !a.imports.isConfigType(lit.Type) {
			return true
		}
		a.analyzeLiteral(lit, "", nil)
		// Keep descending into the literal's fields: a nested function literal
		// (e.g. GetConfigForClient) may construct another insecure tls.Config.
		// The FuncLit branch above gives each closure its own analyzer.
		return true
	})
}

// scanFuncLits analyzes function literals nested inside an already-bound
// composite literal. The literal itself is handled by analyzeLiteral, so this
// only descends into closure bodies to avoid double-reporting it.
func (a *tlsAnalyzer) scanFuncLits(node ast.Node) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if fn, ok := n.(*ast.FuncLit); ok {
			a.scanFuncLit(fn)
			return false
		}
		return true
	})
}

// analyzeLiteral inspects one tls.Config composite literal. When key is
// non-empty the result is stored as flow state for later field assignments;
// otherwise an insecure literal without a verification callback is reported
// immediately.
func (a *tlsAnalyzer) analyzeLiteral(lit *ast.CompositeLit, key string, states tlsGuardStates) {
	line := a.fset.Position(lit.Pos()).Line
	insecure := false
	hasCallback := false
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			// Positional fields cannot be mapped safely to tls.Config fields;
			// real code always uses keyed literals.
			continue
		}
		field, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch field.Name {
		case "InsecureSkipVerify":
			if isTrueBool(kv.Value) {
				insecure = true
			}
		case "VerifyPeerCertificate", "VerifyConnection":
			if tlsGuardIsRealCallback(kv.Value) {
				hasCallback = true
			}
		case "MinVersion", "MaxVersion":
			if label, weak := a.imports.weakVersion(kv.Value); weak {
				a.addFinding(line, KindTLSWeakVersion, fmt.Sprintf(
					"crypto/tls.Config literal sets %s to %s; use tls.VersionTLS12 or newer",
					field.Name, label))
			}
		}
	}

	detail := "crypto/tls.Config literal sets InsecureSkipVerify: true; verify peers with pinned RootCAs, VerifyPeerCertificate or VerifyConnection instead"
	if key != "" && states != nil {
		st := a.stateFor(key, states)
		st.insecure = insecure
		st.callback = hasCallback
		if insecure {
			st.insecureLine = line
			st.insecureOffset = a.fset.Position(lit.Pos()).Offset
			st.detail = detail
		} else {
			st.insecureLine = 0
			st.insecureOffset = 0
			st.detail = ""
		}
		return
	}
	if insecure && !hasCallback {
		a.addFinding(line, KindTLSInsecureSkipVerify, detail)
	}
}

// flushStates reports every config state that still disables verification
// without a callback at the end of a block.
func (a *tlsAnalyzer) flushStates(states tlsGuardStates) {
	for key, st := range states {
		a.emitRisk(key, st)
	}
}

func (a *tlsAnalyzer) emitRisk(key string, st *tlsGuardState) {
	if st == nil || !st.insecure || st.callback || st.insecureLine == 0 {
		return
	}
	// Include the source offset so two distinct insecure literals or
	// assignments on the same line are counted separately.
	dedup := fmt.Sprintf("%d:%d:%s", st.insecureLine, st.insecureOffset, st.detail)
	if a.emitted[dedup] {
		return
	}
	a.emitted[dedup] = true
	a.addFinding(st.insecureLine, KindTLSInsecureSkipVerify, st.detail)
}

// scanFuncLit analyzes a function literal with fresh local state. The parent
// analyzer never shares its scope stack or findings with the closure.
func (a *tlsAnalyzer) scanFuncLit(lit *ast.FuncLit) {
	if lit.Type == nil || lit.Body == nil {
		return
	}
	child := newTLSAnalyzer(a.fset, a.relPath, a.imports)
	child.bindFieldList(lit.Type.Params)
	child.bindFieldList(lit.Type.Results)
	child.processBlock(lit.Body, tlsGuardStates{}, true)
	a.findings = append(a.findings, child.findings...)
}

func (a *tlsAnalyzer) addFinding(line int, kind FindingKind, detail string) {
	a.findings = append(a.findings, Finding{
		File:   a.relPath,
		Line:   line,
		Kind:   kind,
		Detail: detail,
	})
}

// tlsGuardConfigLiteral unwraps parentheses and a leading address-of to find
// the composite literal constructed by an expression such as &tls.Config{}.
func tlsGuardConfigLiteral(expr ast.Expr) (*ast.CompositeLit, bool) {
	switch e := unwrapParen(expr).(type) {
	case *ast.CompositeLit:
		return e, true
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return tlsGuardConfigLiteral(e.X)
		}
	}
	return nil, false
}

// inferredConfig reports whether an expression constructs or aliases a value
// whose static type is crypto/tls.Config or *crypto/tls.Config.
func (a *tlsAnalyzer) inferredConfig(expr ast.Expr) bool {
	switch e := unwrapParen(expr).(type) {
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return a.inferredConfig(e.X)
		}
	case *ast.CompositeLit:
		return a.imports.isConfigType(e.Type)
	case *ast.CallExpr:
		if fun, ok := e.Fun.(*ast.Ident); ok && fun.Name == "new" && len(e.Args) == 1 {
			return a.imports.isConfigType(e.Args[0])
		}
	case *ast.Ident:
		return a.lookup(e.Name)
	}
	return false
}

// isConfigType reports whether a type expression names crypto/tls.Config
// under the file's import aliases (including a pointer or parenthesized form).
// The pkg.Obj == nil checks reject a local variable that shadows the package.
func (im tlsImports) isConfigType(expr ast.Expr) bool {
	switch t := unwrapParen(expr).(type) {
	case *ast.StarExpr:
		return im.isConfigType(t.X)
	case *ast.SelectorExpr:
		pkg, ok := t.X.(*ast.Ident)
		return ok && pkg.Obj == nil && im.aliases[pkg.Name] && t.Sel.Name == "Config"
	case *ast.Ident:
		return im.dot && t.Obj == nil && t.Name == "Config"
	}
	return false
}

// weakVersion recognizes tls.VersionSSL30/TLS10/TLS11 under any import alias,
// their dot-imported names, and the raw protocol literals 0x0300/0x0301/0x0302.
func (im tlsImports) weakVersion(expr ast.Expr) (string, bool) {
	switch e := unwrapParen(expr).(type) {
	case *ast.SelectorExpr:
		if name, ok := im.versionSelector(e); ok {
			return "tls." + name, true
		}
	case *ast.Ident:
		if im.dot && e.Obj == nil && isWeakVersionName(e.Name) {
			return e.Name, true
		}
	case *ast.BasicLit:
		if e.Kind == token.INT {
			if value, err := strconv.ParseInt(e.Value, 0, 64); err == nil {
				switch value {
				case tlsGuardVersionSSL30:
					return "0x0300 (SSL 3.0)", true
				case tlsVersionTLS10:
					return "0x0301 (TLS 1.0)", true
				case tlsVersionTLS11:
					return "0x0302 (TLS 1.1)", true
				}
			}
		}
	}
	return "", false
}

func (im tlsImports) versionSelector(e *ast.SelectorExpr) (string, bool) {
	if !isWeakVersionName(e.Sel.Name) {
		return "", false
	}
	pkg, ok := e.X.(*ast.Ident)
	if !ok || pkg.Obj != nil || !im.aliases[pkg.Name] {
		return "", false
	}
	return e.Sel.Name, true
}

func isWeakVersionName(name string) bool {
	return name == "VersionSSL30" || name == "VersionTLS10" || name == "VersionTLS11"
}

func isTrueBool(expr ast.Expr) bool {
	ident, ok := unwrapParen(expr).(*ast.Ident)
	return ok && ident.Name == "true" && ident.Obj == nil
}

func tlsGuardIsFalse(expr ast.Expr) bool {
	ident, ok := unwrapParen(expr).(*ast.Ident)
	return ok && ident.Name == "false" && ident.Obj == nil
}

// tlsGuardIsRealCallback reports whether a verification callback value performs
// actual peer verification. A nil value is absent, and an inline function whose
// body is empty or only `return nil` does no checking (a no-op callback) and
// must not whitelist InsecureSkipVerify. A named function, selector or call
// cannot be inspected from source, so it is treated as real conservatively.
func tlsGuardIsRealCallback(expr ast.Expr) bool {
	if tlsGuardIsNilIdent(expr) {
		return false
	}
	fn, ok := unwrapParen(expr).(*ast.FuncLit)
	if !ok {
		return true
	}
	return !tlsGuardIsTrivialCallbackBody(fn.Body)
}

func tlsGuardIsTrivialCallbackBody(body *ast.BlockStmt) bool {
	if body == nil || len(body.List) == 0 {
		return true
	}
	if len(body.List) != 1 {
		return false
	}
	ret, ok := body.List[0].(*ast.ReturnStmt)
	if !ok {
		return false
	}
	switch len(ret.Results) {
	case 0:
		return true
	case 1:
		return tlsGuardIsNilIdent(ret.Results[0])
	default:
		return false
	}
}

// tlsGuardIsNilIdent reports whether expr is nil, tolerating parentheses such
// as (nil). The shared isNilIdent helper does not unwrap parentheses.
func tlsGuardIsNilIdent(expr ast.Expr) bool {
	ident, ok := unwrapParen(expr).(*ast.Ident)
	return ok && ident.Name == "nil"
}

// tlsGuardExprKey renders an identifier/selector chain as a stable state key.
// It returns ok=false for chains that root in a call, index or other
// expression, because two such expressions must not be merged into one key.
func tlsGuardExprKey(expr ast.Expr) (string, bool) {
	switch e := unwrapParen(expr).(type) {
	case *ast.Ident:
		return e.Name, true
	case *ast.SelectorExpr:
		base, ok := tlsGuardExprKey(e.X)
		if !ok {
			return "", false
		}
		return base + "." + e.Sel.Name, true
	}
	return "", false
}
