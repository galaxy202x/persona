// Package httpguard enforces cross-extension cookie attribute invariants in
// top-level extensions/ using Go's AST parser and a shrink-only baseline ratchet.
//
// cookieguard.go is self-contained: every top-level symbol declared here carries
// the cookieGuard/CookieGuard prefix so it cannot collide with the other guards.
package httpguard

import (
	"encoding/json"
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
	"time"
)

// CookieGuardKind identifies one cookie-attribute violation. The string values
// are stable machine-facing rule ids.
type CookieGuardKind string

const (
	CookieGuardMissingHttpOnly    CookieGuardKind = "cookieguard_missing_httponly"
	CookieGuardMissingSameSite    CookieGuardKind = "cookieguard_missing_samesite"
	CookieGuardHeaderMissingFlags CookieGuardKind = "cookieguard_set_cookie_header_missing_flags"
	cookieGuardBaselineFilename                   = "insecure_cookie_baseline.json"
	cookieGuardBaselineRelPath                    = "tools/httpguard/insecure_cookie_baseline.json"
	cookieGuardUpdateEnv                          = "UPDATE_COOKIEGUARD_BASELINE"
	cookieGuardBaseSHAEnv                         = "BASE_SHA"
)

// CookieGuardFinding is one cookie-attribute problem.
type CookieGuardFinding struct {
	File   string
	Line   int
	Kind   CookieGuardKind
	Detail string
}

func (f CookieGuardFinding) String() string {
	return fmt.Sprintf("%s:%d: %s (%s)", f.File, f.Line, f.Kind, f.Detail)
}

// CookieGuardBaseline is the on-disk shrink-only baseline format.
type CookieGuardBaseline struct {
	Description string         `json:"description"`
	Files       map[string]int `json:"files"`
}

var cookieGuardSkipDirs = map[string]bool{
	".git":         true,
	".venv":        true,
	"build":        true,
	"dist":         true,
	"node_modules": true,
	"testdata":     true,
	"vendor":       true,
	"venv":         true,
}

// ScanFile parses one Go source buffer and returns cookie-attribute findings.
func CookieGuardScanFile(relPath string, src []byte) ([]CookieGuardFinding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	a := cookieGuardNewAnalyzer(fset, relPath, file)
	a.cookieGuardAnalyze()
	sort.Slice(a.findings, func(i, j int) bool {
		if a.findings[i].File != a.findings[j].File {
			return a.findings[i].File < a.findings[j].File
		}
		if a.findings[i].Line != a.findings[j].Line {
			return a.findings[i].Line < a.findings[j].Line
		}
		if a.findings[i].Kind != a.findings[j].Kind {
			return a.findings[i].Kind < a.findings[j].Kind
		}
		return a.findings[i].Detail < a.findings[j].Detail
	})
	return a.findings, nil
}

// ScanExtensionsDir walks extensions/ under repoRoot and returns findings for
// every non-test Go file, plus the number of files checked.
func CookieGuardScanExtensionsDir(repoRoot string) ([]CookieGuardFinding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	var findings []CookieGuardFinding
	checked := 0
	err := filepath.WalkDir(extRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if cookieGuardSkipDirs[d.Name()] {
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
		fileFindings, err := CookieGuardScanFile(rel, src)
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
		if findings[i].Kind != findings[j].Kind {
			return findings[i].Kind < findings[j].Kind
		}
		return findings[i].Detail < findings[j].Detail
	})
	return findings, checked, nil
}

// CountByFile aggregates findings per repository-relative path.
func CookieGuardCountByFile(findings []CookieGuardFinding) map[string]int {
	counts := make(map[string]int)
	for _, f := range findings {
		counts[f.File]++
	}
	return counts
}

// LoadBaseline reads and validates the baseline JSON.
func CookieGuardLoadBaseline(path string) (CookieGuardBaseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return CookieGuardBaseline{}, err
	}
	var b CookieGuardBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return CookieGuardBaseline{}, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	for file, n := range b.Files {
		if n <= 0 {
			return CookieGuardBaseline{}, fmt.Errorf("baseline %s: non-positive count %d for %s (delete clean entries instead)", path, n, file)
		}
	}
	return b, nil
}

// EvaluateBaseline compares actual findings against allowed per-file counts.
// Files above their limit block; files below it produce a tightening notice.
func CookieGuardEvaluateBaseline(findings []CookieGuardFinding, baseline map[string]int) (problems []string, notices []string) {
	actual := CookieGuardCountByFile(findings)
	byFile := make(map[string][]CookieGuardFinding)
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
				"%s: found %d insecure cookie attribute(s), baseline allows %d (%s); set HttpOnly: true and an explicit SameSite (Lax/Strict; None requires Secure: true), or write Set-Cookie with matching attributes. Tighten tools/httpguard/%s with %s=1 go -C tools test ./httpguard",
				file, got, limit, strings.Join(details, "; "), cookieGuardBaselineFilename, cookieGuardUpdateEnv,
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten tools/httpguard/%s with %s=1 go -C tools test ./httpguard",
				file, limit, got, cookieGuardBaselineFilename, cookieGuardUpdateEnv,
			))
		}
	}
	return problems, notices
}

// BaselineDelta enforces the shrink-only ratchet against a previously committed
// baseline: no new keys may be added and no existing count may rise.
func CookieGuardBaselineDelta(prev, next map[string]int) []string {
	var files []string
	for f := range next {
		files = append(files, f)
	}
	slices.Sort(files)

	var problems []string
	for _, file := range files {
		old, existed := prev[file]
		if !existed {
			problems = append(problems, fmt.Sprintf(
				"%s: new baseline key %q is not allowed in a shrink-only cookie baseline; fix the finding instead of recording it",
				cookieGuardBaselineFilename, file,
			))
			continue
		}
		if next[file] > old {
			problems = append(problems, fmt.Sprintf(
				"%s: shrink-only baseline may not rise for %s (%d -> %d)",
				cookieGuardBaselineFilename, file, old, next[file],
			))
		}
	}
	return problems
}

// ---------------------------------------------------------------------------
// AST analysis
// ---------------------------------------------------------------------------

const (
	cookieGuardTriUnknown = iota
	cookieGuardTriTrue
	cookieGuardTriFalse
)

type cookieGuardSameSite int

const (
	cookieGuardSameDefault cookieGuardSameSite = iota // omitted or SameSiteDefaultMode
	cookieGuardSameLax
	cookieGuardSameStrict
	cookieGuardSameNone
	cookieGuardSameUnknown // dynamic / not provable
)

// cookieGuardCookie is the flow-sensitive state of one local cookie value.
type cookieGuardCookie struct {
	name        string
	hasName     bool
	httpOnly    int
	secure      int
	sameSite    cookieGuardSameSite
	maxAge      int
	hasMaxAge   bool
	expiresPast bool
	pointer     bool
}

type cookieGuardReceiverKind int

const (
	cookieGuardReceiverUnknown cookieGuardReceiverKind = iota
	cookieGuardReceiverWriter
	cookieGuardReceiverRequest
	cookieGuardReceiverCookie
)

type cookieGuardAnalyzer struct {
	file    *ast.File
	fset    *token.FileSet
	relPath string
	// aliases maps the local package name to its import path for net/http.
	aliases map[string]bool
	dotHTTP bool
	// constValues resolves package-local/function-local const expressions by object.
	constValues map[*ast.Object]ast.Expr
	findings    []CookieGuardFinding
}

func cookieGuardNewAnalyzer(fset *token.FileSet, relPath string, file *ast.File) *cookieGuardAnalyzer {
	a := &cookieGuardAnalyzer{
		file:        file,
		fset:        fset,
		relPath:     relPath,
		aliases:     map[string]bool{},
		constValues: map[*ast.Object]ast.Expr{},
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != "net/http" {
			continue
		}
		if spec.Name == nil {
			a.aliases["http"] = true
			continue
		}
		switch spec.Name.Name {
		case "_":
		case ".":
			a.dotHTTP = true
		default:
			a.aliases[spec.Name.Name] = true
		}
	}
	// Only genuine constants participate in constant folding. A mutable var
	// (even one initialized to true) must not be folded, because later
	// assignments can change it to false.
	ast.Inspect(file, func(n ast.Node) bool {
		gen, ok := n.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			return true
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if name.Obj == nil {
					continue
				}
				if len(vs.Values) == len(vs.Names) && i < len(vs.Values) {
					a.constValues[name.Obj] = vs.Values[i]
				} else if len(vs.Values) == 1 {
					a.constValues[name.Obj] = vs.Values[0]
				}
			}
		}
		return true
	})
	return a
}

// cookieGuardIsHTTPSelector reports whether sel.X is a package qualifier bound to net/http.
// A local identifier that shadows the package name carries a resolved Obj and is
// therefore excluded, which is the local-shadowing requirement.
func (a *cookieGuardAnalyzer) cookieGuardIsHTTPSelector(expr ast.Expr, selName string) (*ast.SelectorExpr, bool) {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != selName {
		return nil, false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Obj != nil || !a.aliases[id.Name] {
		return nil, false
	}
	return sel, true
}

func (a *cookieGuardAnalyzer) cookieGuardIsHTTPType(expr ast.Expr, typeName string) bool {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name == typeName && a.cookieGuardIsHTTPPkgIdent(t.X)
	case *ast.Ident:
		return a.dotHTTP && t.Name == typeName && t.Obj == nil
	default:
		return false
	}
}

func (a *cookieGuardAnalyzer) cookieGuardIsHTTPPkgIdent(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Obj == nil && a.aliases[id.Name]
}

func (a *cookieGuardAnalyzer) cookieGuardAnalyze() {
	for _, decl := range a.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		kinds := a.cookieGuardBuildReceiverKinds(fn.Recv, fn.Type.Params)
		state := a.cookieGuardSeedParams(fn.Type.Params, kinds)
		a.cookieGuardProcessBlock(fn.Body.List, state, kinds)
	}
}

// cookieGuardBuildReceiverKinds classifies function parameters/receiver types for header
// receiver resolution and cookie parameter seeding.
func (a *cookieGuardAnalyzer) cookieGuardBuildReceiverKinds(recv, params *ast.FieldList) map[*ast.Object]cookieGuardReceiverKind {
	kinds := map[*ast.Object]cookieGuardReceiverKind{}
	add := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			kind := a.cookieGuardClassifyType(field.Type)
			for _, name := range field.Names {
				if name.Obj != nil {
					kinds[name.Obj] = kind
				}
			}
		}
	}
	add(recv)
	add(params)
	return kinds
}

func (a *cookieGuardAnalyzer) cookieGuardClassifyType(expr ast.Expr) cookieGuardReceiverKind {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return a.cookieGuardClassifyType(t.X)
	case *ast.SelectorExpr:
		if !a.cookieGuardIsHTTPPkgIdent(t.X) {
			return cookieGuardReceiverUnknown
		}
		switch t.Sel.Name {
		case "ResponseWriter":
			return cookieGuardReceiverWriter
		case "Request":
			return cookieGuardReceiverRequest
		case "Cookie":
			return cookieGuardReceiverCookie
		}
	case *ast.Ident:
		if a.dotHTTP && t.Obj == nil {
			switch t.Name {
			case "ResponseWriter":
				return cookieGuardReceiverWriter
			case "Request":
				return cookieGuardReceiverRequest
			case "Cookie":
				return cookieGuardReceiverCookie
			}
		}
	}
	return cookieGuardReceiverUnknown
}

func (a *cookieGuardAnalyzer) cookieGuardSeedParams(params *ast.FieldList, kinds map[*ast.Object]cookieGuardReceiverKind) map[*ast.Object]*cookieGuardCookie {
	state := map[*ast.Object]*cookieGuardCookie{}
	if params == nil {
		return state
	}
	for _, field := range params.List {
		isCookie, isPointer := a.cookieGuardCookieType(field.Type)
		if !isCookie {
			continue
		}
		for _, name := range field.Names {
			if name.Obj != nil {
				state[name.Obj] = &cookieGuardCookie{pointer: isPointer}
			}
		}
	}
	return state
}

func (a *cookieGuardAnalyzer) cookieGuardAnalyzeFuncLit(lit *ast.FuncLit, outer map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) {
	fkinds := a.cookieGuardBuildReceiverKinds(nil, lit.Type.Params)
	// Inherit outer receiver kinds for header root resolution in closures.
	for obj, kind := range kinds {
		if _, ok := fkinds[obj]; !ok {
			fkinds[obj] = kind
		}
	}
	state := cookieGuardCloneState(outer)
	// Parameters shadow outer names and must overwrite, never merge into,
	// captured outer cookie state (merging would erase the outer cookie fields).
	for obj, cookie := range a.cookieGuardSeedParams(lit.Type.Params, fkinds) {
		state[obj] = cookie
	}
	a.cookieGuardProcessBlock(lit.Body.List, state, fkinds)
}

// cookieGuardProcessBlock walks statements in order and returns the merged state after the
// block. The state map is mutated as statements execute; branching statements
// clone it first and merge conservatively.
func (a *cookieGuardAnalyzer) cookieGuardProcessBlock(stmts []ast.Stmt, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) map[*ast.Object]*cookieGuardCookie {
	for _, stmt := range stmts {
		state = a.cookieGuardProcessStmt(stmt, state, kinds)
	}
	return state
}

func (a *cookieGuardAnalyzer) cookieGuardProcessStmt(stmt ast.Stmt, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) map[*ast.Object]*cookieGuardCookie {
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		return a.cookieGuardProcessBlock(s.List, state, kinds)
	case *ast.ExprStmt:
		a.cookieGuardScanExpr(s.X, state, kinds)
		return state
	case *ast.AssignStmt:
		a.cookieGuardProcessAssign(s, state, kinds)
		for _, rhs := range s.Rhs {
			a.cookieGuardScanExpr(rhs, state, kinds)
		}
		return state
	case *ast.DeclStmt:
		if vs, ok := s.Decl.(*ast.GenDecl); ok {
			for _, spec := range vs.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok {
					a.cookieGuardProcessValueSpec(v, state)
					for _, val := range v.Values {
						a.cookieGuardScanExpr(val, state, kinds)
					}
				}
			}
		}
		return state
	case *ast.ReturnStmt:
		for _, r := range s.Results {
			a.cookieGuardScanExpr(r, state, kinds)
		}
		return state
	case *ast.IfStmt:
		if s.Init != nil {
			state = a.cookieGuardProcessStmt(s.Init, state, kinds)
		}
		a.cookieGuardScanExpr(s.Cond, state, kinds)
		thenState := a.cookieGuardProcessBlock(s.Body.List, cookieGuardCloneState(state), kinds)
		if s.Else != nil {
			var elseState map[*ast.Object]*cookieGuardCookie
			if block, ok := s.Else.(*ast.BlockStmt); ok {
				elseState = a.cookieGuardProcessBlock(block.List, cookieGuardCloneState(state), kinds)
			} else {
				elseState = a.cookieGuardProcessStmt(s.Else, cookieGuardCloneState(state), kinds)
			}
			// Every path executes one of the two branches, so merge the branches
			// directly; each clone already carries unchanged state from base.
			return cookieGuardMergeStates(thenState, elseState)
		}
		// Without else, falling through the condition leaves the base state.
		return cookieGuardMergeStates(state, thenState)
	case *ast.ForStmt:
		if s.Init != nil {
			state = a.cookieGuardProcessStmt(s.Init, state, kinds)
		}
		if s.Cond != nil {
			a.cookieGuardScanExpr(s.Cond, state, kinds)
		}
		body := a.cookieGuardProcessBlock(s.Body.List, cookieGuardCloneState(state), kinds)
		if s.Post != nil {
			body = a.cookieGuardProcessStmt(s.Post, body, kinds)
		}
		return cookieGuardMergeStates(state, body)
	case *ast.RangeStmt:
		if s.Key != nil {
			a.cookieGuardBindRangeVar(s.Key, state)
		}
		if s.Value != nil {
			a.cookieGuardBindRangeVar(s.Value, state)
		}
		a.cookieGuardScanExpr(s.X, state, kinds)
		body := a.cookieGuardProcessBlock(s.Body.List, cookieGuardCloneState(state), kinds)
		return cookieGuardMergeStates(state, body)
	case *ast.SwitchStmt:
		if s.Init != nil {
			state = a.cookieGuardProcessStmt(s.Init, state, kinds)
		}
		if s.Tag != nil {
			a.cookieGuardScanExpr(s.Tag, state, kinds)
		}
		return a.cookieGuardProcessCaseClauses(s.Body, state, kinds)
	case *ast.TypeSwitchStmt:
		if s.Init != nil {
			state = a.cookieGuardProcessStmt(s.Init, state, kinds)
		}
		if s.Assign != nil {
			state = a.cookieGuardProcessStmt(s.Assign, state, kinds)
		}
		return a.cookieGuardProcessCaseClauses(s.Body, state, kinds)
	case *ast.SelectStmt:
		merged := cookieGuardCloneState(state)
		for _, comm := range s.Body.List {
			clause, ok := comm.(*ast.CommClause)
			if !ok {
				continue
			}
			branch := cookieGuardCloneState(state)
			if clause.Comm != nil {
				branch = a.cookieGuardProcessStmt(clause.Comm, branch, kinds)
			}
			branch = a.cookieGuardProcessBlock(clause.Body, branch, kinds)
			merged = cookieGuardMergeStates(merged, branch)
		}
		return merged
	case *ast.GoStmt:
		a.cookieGuardScanExpr(s.Call, state, kinds)
		return state
	case *ast.DeferStmt:
		a.cookieGuardScanExpr(s.Call, state, kinds)
		return state
	case *ast.SendStmt:
		a.cookieGuardScanExpr(s.Chan, state, kinds)
		a.cookieGuardScanExpr(s.Value, state, kinds)
		return state
	case *ast.IncDecStmt:
		a.cookieGuardScanExpr(s.X, state, kinds)
		return state
	case *ast.LabeledStmt:
		return a.cookieGuardProcessStmt(s.Stmt, state, kinds)
	case *ast.BranchStmt:
		return state
	default:
		// Fallback: still inspect expressions in any unhandled statement type.
		ast.Inspect(stmt, func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok {
				a.cookieGuardAnalyzeFuncLit(lit, state, kinds)
				return false
			}
			if call, ok := n.(*ast.CallExpr); ok {
				a.cookieGuardHandleCall(call, state, kinds)
			}
			return true
		})
		return state
	}
}

func (a *cookieGuardAnalyzer) cookieGuardProcessCaseClauses(body *ast.BlockStmt, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) map[*ast.Object]*cookieGuardCookie {
	if body == nil {
		return state
	}
	merged := cookieGuardCloneState(state)
	for _, item := range body.List {
		clause, ok := item.(*ast.CaseClause)
		if !ok {
			continue
		}
		branch := cookieGuardCloneState(state)
		for _, expr := range clause.List {
			a.cookieGuardScanExpr(expr, branch, kinds)
		}
		branch = a.cookieGuardProcessBlock(clause.Body, branch, kinds)
		merged = cookieGuardMergeStates(merged, branch)
	}
	return merged
}

func (a *cookieGuardAnalyzer) cookieGuardBindRangeVar(expr ast.Expr, state map[*ast.Object]*cookieGuardCookie) {
	id, ok := expr.(*ast.Ident)
	if !ok || id.Obj == nil {
		return
	}
	if _, exists := state[id.Obj]; !exists {
		state[id.Obj] = &cookieGuardCookie{}
	}
}

func (a *cookieGuardAnalyzer) cookieGuardProcessAssign(s *ast.AssignStmt, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) {
	// Equal-length pairing supports `a, b := c1, c2` / `a, b = lit1, lit2`.
	if len(s.Rhs) == len(s.Lhs) && len(s.Lhs) > 0 {
		for i, lhs := range s.Lhs {
			a.cookieGuardAssignTarget(lhs, s.Rhs[i], state)
		}
		return
	}
	// A single multi-result call (`c1, c2 = f()`) cannot be a cookie literal;
	// drop provable identity for every target.
	if len(s.Rhs) == 1 && len(s.Lhs) > 1 {
		for _, lhs := range s.Lhs {
			a.cookieGuardInvalidateCookieTarget(lhs, state)
		}
		return
	}
	// Defensive fallback for malformed/unusual assignment shapes.
	for _, lhs := range s.Lhs {
		a.cookieGuardInvalidateCookieTarget(lhs, state)
	}
}

func (a *cookieGuardAnalyzer) cookieGuardAssignTarget(lhs ast.Expr, rhs ast.Expr, state map[*ast.Object]*cookieGuardCookie) {
	switch target := lhs.(type) {
	case *ast.Ident:
		if target.Obj == nil {
			return
		}
		if cookie, known := a.cookieGuardCookieFromRHS(rhs, state); known {
			state[target.Obj] = cookie
			return
		}
		if existing, ok := state[target.Obj]; ok {
			// Reassignment to an unknown value clears name/fields but keeps object.
			*existing = cookieGuardCookie{pointer: existing.pointer}
		}
	case *ast.SelectorExpr:
		a.cookieGuardAssignCookieField(target, rhs, state)
	}
}

func (a *cookieGuardAnalyzer) cookieGuardInvalidateCookieTarget(expr ast.Expr, state map[*ast.Object]*cookieGuardCookie) {
	if sel, ok := expr.(*ast.SelectorExpr); ok {
		a.cookieGuardAssignCookieField(sel, nil, state)
		return
	}
	if id, ok := expr.(*ast.Ident); ok && id.Obj != nil {
		if existing, ok := state[id.Obj]; ok {
			*existing = cookieGuardCookie{pointer: existing.pointer}
		}
	}
}

// cookieGuardCookieFromRHS builds cookie state from a literal, new(), or an alias.
func (a *cookieGuardAnalyzer) cookieGuardCookieFromRHS(rhs ast.Expr, state map[*ast.Object]*cookieGuardCookie) (*cookieGuardCookie, bool) {
	switch v := rhs.(type) {
	case *ast.CompositeLit:
		if a.cookieGuardIsHTTPType(v.Type, "Cookie") {
			return a.cookieGuardCookieFromLit(v), true
		}
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			if lit, ok := v.X.(*ast.CompositeLit); ok && a.cookieGuardIsHTTPType(lit.Type, "Cookie") {
				c := a.cookieGuardCookieFromLit(lit)
				c.pointer = true
				return c, true
			}
		}
	case *ast.CallExpr:
		if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "new" && len(v.Args) == 1 && a.cookieGuardIsHTTPType(v.Args[0], "Cookie") {
			return &cookieGuardCookie{pointer: true}, true
		}
	case *ast.Ident:
		if v.Obj != nil {
			if src, ok := state[v.Obj]; ok {
				// A pointer cookie (`c := &http.Cookie{}`) is shared by an
				// alias; a value cookie is copied, matching Go assignment.
				if src.pointer {
					return src, true
				}
				clone := *src
				return &clone, true
			}
		}
	}
	return nil, false
}

// cookieGuardCookieType unwraps an optional pointer and reports whether the
// expression is an http.Cookie type and whether it is a pointer.
func (a *cookieGuardAnalyzer) cookieGuardCookieType(expr ast.Expr) (isCookie bool, isPointer bool) {
	if star, ok := expr.(*ast.StarExpr); ok {
		isPointer = true
		expr = star.X
	}
	return a.cookieGuardIsHTTPType(expr, "Cookie"), isPointer
}

func (a *cookieGuardAnalyzer) cookieGuardProcessValueSpec(vs *ast.ValueSpec, state map[*ast.Object]*cookieGuardCookie) {
	typeIsCookie, typeIsPointer := a.cookieGuardCookieType(vs.Type)
	for i, name := range vs.Names {
		if name.Obj == nil {
			continue
		}
		if len(vs.Values) == len(vs.Names) && i < len(vs.Values) {
			if cookie, ok := a.cookieGuardCookieFromRHS(vs.Values[i], state); ok {
				state[name.Obj] = cookie
				continue
			}
		} else if len(vs.Values) == 1 {
			if cookie, ok := a.cookieGuardCookieFromRHS(vs.Values[0], state); ok {
				state[name.Obj] = cookie
				continue
			}
		}
		if typeIsCookie {
			state[name.Obj] = &cookieGuardCookie{pointer: typeIsPointer}
		}
	}
}

func (a *cookieGuardAnalyzer) cookieGuardAssignCookieField(sel *ast.SelectorExpr, rhs ast.Expr, state map[*ast.Object]*cookieGuardCookie) {
	root, ok := sel.X.(*ast.Ident)
	if !ok || root.Obj == nil {
		return
	}
	c, exists := state[root.Obj]
	if !exists {
		// Lazily track field writes on anything that looks like a Cookie field.
		if !cookieGuardIsCookieField(sel.Sel.Name) {
			return
		}
		c = &cookieGuardCookie{}
		state[root.Obj] = c
	}
	if rhs == nil {
		// Multi-value reset: field unknown.
		switch sel.Sel.Name {
		case "HttpOnly":
			c.httpOnly = cookieGuardTriUnknown
		case "Secure":
			c.secure = cookieGuardTriUnknown
		case "SameSite":
			c.sameSite = cookieGuardSameUnknown
		case "Name":
			c.hasName = false
		case "MaxAge":
			c.hasMaxAge = false
		}
		return
	}
	switch sel.Sel.Name {
	case "Name":
		if s, ok := a.cookieGuardEvalString(rhs); ok {
			c.name = s
			c.hasName = true
		} else {
			c.hasName = false
		}
	case "HttpOnly":
		if b, ok := a.cookieGuardEvalBool(rhs); ok {
			if b {
				c.httpOnly = cookieGuardTriTrue
			} else {
				c.httpOnly = cookieGuardTriFalse
			}
		} else {
			c.httpOnly = cookieGuardTriUnknown
		}
	case "Secure":
		if b, ok := a.cookieGuardEvalBool(rhs); ok {
			if b {
				c.secure = cookieGuardTriTrue
			} else {
				c.secure = cookieGuardTriFalse
			}
		} else {
			c.secure = cookieGuardTriUnknown
		}
	case "SameSite":
		c.sameSite = a.cookieGuardEvalSameSite(rhs)
	case "MaxAge":
		if n, ok := a.cookieGuardEvalInt(rhs); ok {
			c.maxAge = int(n)
			c.hasMaxAge = true
			// Keep MaxAge and Expires independent; do not dirty expiresPast.
		} else {
			c.hasMaxAge = false
		}
	case "Expires":
		if past, ok := a.cookieGuardEvalExpiresPast(rhs); ok {
			c.expiresPast = past
		}
	}
}

func cookieGuardIsCookieField(name string) bool {
	switch name {
	case "Name", "Value", "Path", "Domain", "Expires", "MaxAge", "Secure", "HttpOnly", "SameSite", "Partitioned", "Raw":
		return true
	}
	return false
}

// cookieGuardScanExpr walks an expression for sink calls. It does not descend into nested
// function literals; those are analyzed as separate function scopes.
func (a *cookieGuardAnalyzer) cookieGuardScanExpr(expr ast.Expr, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) {
	if expr == nil {
		return
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			a.cookieGuardAnalyzeFuncLit(lit, state, kinds)
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			a.cookieGuardHandleCall(call, state, kinds)
		}
		return true
	})
}

func (a *cookieGuardAnalyzer) cookieGuardHandleCall(call *ast.CallExpr, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if sel, ok := a.cookieGuardIsHTTPSelector(fun, "SetCookie"); ok {
			_ = sel
			a.cookieGuardHandleSetCookie(call, state)
			return
		}
		a.cookieGuardHandleHeaderWrite(call, fun, state, kinds)
	case *ast.Ident:
		if a.dotHTTP && fun.Name == "SetCookie" && fun.Obj == nil {
			a.cookieGuardHandleSetCookie(call, state)
		}
	}
}

func (a *cookieGuardAnalyzer) cookieGuardHandleSetCookie(call *ast.CallExpr, state map[*ast.Object]*cookieGuardCookie) {
	if len(call.Args) < 2 {
		return
	}
	cookie := a.cookieGuardResolveCookieArg(call.Args[1], state)
	if cookie == nil {
		return
	}
	line := a.fset.Position(call.Pos()).Line
	if cookieGuardIsDeletion(cookie) {
		return
	}
	cls := cookieGuardClassifyName(cookie)
	a.cookieGuardCheckHttpOnly(cookie, cls, line)
	a.cookieGuardCheckSameSite(cookie, line)
}

func (a *cookieGuardAnalyzer) cookieGuardResolveCookieArg(arg ast.Expr, state map[*ast.Object]*cookieGuardCookie) *cookieGuardCookie {
	switch v := arg.(type) {
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return a.cookieGuardResolveCookieArg(v.X, state)
		}
	case *ast.Ident:
		if v.Obj == nil {
			return nil
		}
		if c, ok := state[v.Obj]; ok {
			return c
		}
	case *ast.CompositeLit:
		if a.cookieGuardIsHTTPType(v.Type, "Cookie") {
			return a.cookieGuardCookieFromLit(v)
		}
	case *ast.CallExpr:
		if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "new" && len(v.Args) == 1 && a.cookieGuardIsHTTPType(v.Args[0], "Cookie") {
			return &cookieGuardCookie{pointer: true}
		}
	}
	return nil
}

func (a *cookieGuardAnalyzer) cookieGuardCheckHttpOnly(c *cookieGuardCookie, cls cookieGuardNameClass, line int) {
	if cls.csrf || cls.ui {
		return
	}
	if c.httpOnly == cookieGuardTriTrue {
		return
	}
	explicitFalse := c.httpOnly == cookieGuardTriFalse
	if !explicitFalse && !cls.sensitive {
		// Unknown / non-sensitive name and no explicit opt-out: avoid false positives.
		return
	}
	name := c.name
	if !c.hasName {
		name = "<dynamic>"
	}
	reason := "HttpOnly is not provably true"
	if explicitFalse {
		reason = "HttpOnly is explicitly set to false"
	}
	a.findings = append(a.findings, CookieGuardFinding{
		File:   a.relPath,
		Line:   line,
		Kind:   CookieGuardMissingHttpOnly,
		Detail: fmt.Sprintf("cookie %q for %s; %s; add HttpOnly: true", name, cls.cookieGuardLabel(), reason),
	})
}

func (a *cookieGuardAnalyzer) cookieGuardCheckSameSite(c *cookieGuardCookie, line int) {
	switch c.sameSite {
	case cookieGuardSameLax, cookieGuardSameStrict:
		return
	case cookieGuardSameNone:
		if c.secure != cookieGuardTriTrue {
			a.findings = append(a.findings, CookieGuardFinding{
				File:   a.relPath,
				Line:   line,
				Kind:   CookieGuardMissingSameSite,
				Detail: fmt.Sprintf("SameSite=None requires Secure: true (cookie %q); Secure is not provably true", cookieGuardDisplayName(c)),
			})
		}
	default:
		a.findings = append(a.findings, CookieGuardFinding{
			File:   a.relPath,
			Line:   line,
			Kind:   CookieGuardMissingSameSite,
			Detail: fmt.Sprintf("cookie %q does not set an explicit SameSite=Lax or SameSite=Strict (unset/DefaultMode/dynamic); set SameSite explicitly", cookieGuardDisplayName(c)),
		})
	}
}

// cookieGuardHandleHeaderWrite detects w.Header().Add/Set("Set-Cookie", value).
func (a *cookieGuardAnalyzer) cookieGuardHandleHeaderWrite(call *ast.CallExpr, fun *ast.SelectorExpr, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) {
	if fun.Sel.Name != "Add" && fun.Sel.Name != "Set" {
		return
	}
	hdrCall, ok := fun.X.(*ast.CallExpr)
	if !ok {
		return
	}
	hdrSel, ok := hdrCall.Fun.(*ast.SelectorExpr)
	if !ok || hdrSel.Sel.Name != "Header" {
		return
	}
	// Exclude request headers: r.Header() must never be treated as a response.
	if a.cookieGuardHeaderReceiverIsRequest(hdrSel.X, kinds) {
		return
	}
	if len(call.Args) < 2 {
		return
	}
	key, ok := a.cookieGuardEvalString(call.Args[0])
	if !ok || !strings.EqualFold(strings.TrimSpace(key), "Set-Cookie") {
		return
	}
	valueExpr := call.Args[1]
	line := a.fset.Position(call.Pos()).Line

	// Form 1: direct cookie variable / c.String().
	if id, sel, ok := cookieGuardStringerCookie(valueExpr); ok {
		if id.Obj == nil {
			return
		}
		c, tracked := state[id.Obj]
		if !tracked {
			return
		}
		_ = sel
		if cookieGuardIsDeletion(c) {
			return
		}
		cls := cookieGuardClassifyName(c)
		if !cls.sensitive || cls.csrf || cls.ui {
			return
		}
		a.cookieGuardCheckHeaderCookieState(c, line)
		return
	}

	// Form 2: static or concatenated header string.
	skeleton := cookieGuardConcatString(valueExpr, a.cookieGuardEvalString)
	if skeleton == "" {
		return
	}
	name, attrs, present, deletion := cookieGuardParseSetCookie(skeleton)
	if deletion {
		return
	}
	cls := cookieGuardClassifyName(&cookieGuardCookie{name: name, hasName: name != ""})
	if !cls.sensitive || cls.csrf || cls.ui {
		return
	}
	a.cookieGuardCheckHeaderAttributes(name, attrs, present, line)
}

func cookieGuardStringerCookie(expr ast.Expr) (*ast.Ident, *ast.SelectorExpr, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil, nil, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "String" {
		return nil, nil, false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil, nil, false
	}
	return id, sel, true
}

func (a *cookieGuardAnalyzer) cookieGuardHeaderReceiverIsRequest(root ast.Expr, kinds map[*ast.Object]cookieGuardReceiverKind) bool {
	id, ok := root.(*ast.Ident)
	if !ok {
		// Selector receivers such as resp.Header() are response-side; only named
		// request roots are excluded.
		return false
	}
	if id.Obj != nil {
		if kind, ok := kinds[id.Obj]; ok {
			// An explicit response-writer type wins even if the identifier is
			// named "r" or "req"; only a known request type is excluded.
			if kind == cookieGuardReceiverWriter {
				return false
			}
			if kind == cookieGuardReceiverRequest {
				return true
			}
		}
	}
	name := strings.ToLower(id.Name)
	switch {
	case name == "r" || name == "req" || name == "request" || name == "httpreq" || strings.HasPrefix(name, "req") || strings.Contains(name, "request"):
		// A writer named like a request is disambiguated by its explicit type above.
		return true
	}
	return false
}

func (a *cookieGuardAnalyzer) cookieGuardCheckHeaderCookieState(c *cookieGuardCookie, line int) {
	var missing []string
	if c.httpOnly != cookieGuardTriTrue {
		cls := cookieGuardClassifyName(c)
		if !cls.csrf && !cls.ui && (c.httpOnly == cookieGuardTriFalse || cls.sensitive) {
			missing = append(missing, "HttpOnly")
		}
	}
	switch c.sameSite {
	case cookieGuardSameLax, cookieGuardSameStrict:
	case cookieGuardSameNone:
		if c.secure != cookieGuardTriTrue {
			missing = append(missing, "SameSite=None needs Secure")
		}
	default:
		missing = append(missing, "SameSite")
	}
	if len(missing) > 0 {
		a.findings = append(a.findings, CookieGuardFinding{
			File:   a.relPath,
			Line:   line,
			Kind:   CookieGuardHeaderMissingFlags,
			Detail: fmt.Sprintf("Set-Cookie header for %q is missing %s", cookieGuardDisplayName(c), strings.Join(missing, ", ")),
		})
	}
}

func (a *cookieGuardAnalyzer) cookieGuardCheckHeaderAttributes(name string, attrs map[string]string, present map[string]bool, line int) {
	var problems []string
	if !present["httponly"] {
		problems = append(problems, "HttpOnly")
	}
	switch {
	case !present["samesite"]:
		problems = append(problems, "SameSite")
	default:
		value := strings.ToLower(strings.TrimSpace(attrs["samesite"]))
		switch value {
		case "lax", "strict":
			// valid
		case "none":
			if !present["secure"] {
				problems = append(problems, "Secure (required for SameSite=None)")
			}
		default:
			problems = append(problems, fmt.Sprintf("valid SameSite value (got %q)", value))
		}
	}
	if len(problems) > 0 {
		a.findings = append(a.findings, CookieGuardFinding{
			File:   a.relPath,
			Line:   line,
			Kind:   CookieGuardHeaderMissingFlags,
			Detail: fmt.Sprintf("Set-Cookie header for %q is missing/invalid %s", name, strings.Join(problems, ", ")),
		})
	}
}

// ---------------------------------------------------------------------------
// Constant / literal evaluation
// ---------------------------------------------------------------------------

func (a *cookieGuardAnalyzer) cookieGuardEvalString(expr ast.Expr) (string, bool) {
	return a.cookieGuardEvalStringSeen(expr, map[*ast.Object]bool{})
}

func (a *cookieGuardAnalyzer) cookieGuardEvalStringSeen(expr ast.Expr, seen map[*ast.Object]bool) (string, bool) {
	switch v := expr.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			s, err := strconv.Unquote(v.Value)
			if err == nil {
				return s, true
			}
		}
	case *ast.Ident:
		if decl, ok := a.cookieGuardConstExpr(v, seen); ok {
			return a.cookieGuardEvalStringSeen(decl, seen)
		}
	}
	return "", false
}

// cookieGuardConstExpr resolves a constant identifier. The visited map breaks cyclic
// const references (which are invalid Go but must not make the scanner loop).
func (a *cookieGuardAnalyzer) cookieGuardConstExpr(id *ast.Ident, seen map[*ast.Object]bool) (ast.Expr, bool) {
	if id.Obj == nil || id.Obj.Kind != ast.Con {
		return nil, false
	}
	if seen[id.Obj] {
		return nil, false
	}
	decl, ok := a.constValues[id.Obj]
	if !ok {
		return nil, false
	}
	seen[id.Obj] = true
	return decl, true
}

func (a *cookieGuardAnalyzer) cookieGuardEvalBool(expr ast.Expr) (bool, bool) {
	return a.cookieGuardEvalBoolSeen(expr, map[*ast.Object]bool{})
}

func (a *cookieGuardAnalyzer) cookieGuardEvalBoolSeen(expr ast.Expr, seen map[*ast.Object]bool) (bool, bool) {
	switch v := expr.(type) {
	case *ast.Ident:
		if v.Name == "true" {
			return true, true
		}
		if v.Name == "false" {
			return false, true
		}
		if decl, ok := a.cookieGuardConstExpr(v, seen); ok {
			return a.cookieGuardEvalBoolSeen(decl, seen)
		}
	case *ast.UnaryExpr:
		if v.Op == token.NOT {
			if b, ok := a.cookieGuardEvalBoolSeen(v.X, seen); ok {
				return !b, true
			}
		}
	case *ast.BinaryExpr:
		switch v.Op {
		case token.LAND, token.LOR:
			lb, lok := a.cookieGuardEvalBoolSeen(v.X, seen)
			rb, rok := a.cookieGuardEvalBoolSeen(v.Y, seen)
			if lok && rok {
				if v.Op == token.LAND {
					return lb && rb, true
				}
				return lb || rb, true
			}
		}
	}
	return false, false
}

func (a *cookieGuardAnalyzer) cookieGuardEvalInt(expr ast.Expr) (int64, bool) {
	return a.cookieGuardEvalIntSeen(expr, map[*ast.Object]bool{})
}

func (a *cookieGuardAnalyzer) cookieGuardEvalIntSeen(expr ast.Expr, seen map[*ast.Object]bool) (int64, bool) {
	switch v := expr.(type) {
	case *ast.BasicLit:
		if v.Kind == token.INT {
			n, err := strconv.ParseInt(v.Value, 0, 64)
			if err == nil {
				return n, true
			}
		}
	case *ast.Ident:
		if decl, ok := a.cookieGuardConstExpr(v, seen); ok {
			return a.cookieGuardEvalIntSeen(decl, seen)
		}
	case *ast.SelectorExpr:
		// time.January..time.December are int constants used by time.Date.
		if month, ok := cookieGuardMonthConstants[v.Sel.Name]; ok {
			return int64(month), true
		}
	case *ast.UnaryExpr:
		if n, ok := a.cookieGuardEvalIntSeen(v.X, seen); ok {
			switch v.Op {
			case token.SUB:
				return -n, true
			case token.ADD:
				return n, true
			}
		}
	case *ast.BinaryExpr:
		// Only the simple arithmetic needed for MaxAge constants.
		ln, lok := a.cookieGuardEvalIntSeen(v.X, seen)
		rn, rok := a.cookieGuardEvalIntSeen(v.Y, seen)
		if lok && rok {
			switch v.Op {
			case token.ADD:
				return ln + rn, true
			case token.SUB:
				return ln - rn, true
			case token.MUL:
				return ln * rn, true
			}
		}
	}
	return 0, false
}

func (a *cookieGuardAnalyzer) cookieGuardEvalSameSite(expr ast.Expr) cookieGuardSameSite {
	return a.cookieGuardEvalSameSiteSeen(expr, map[*ast.Object]bool{})
}

func (a *cookieGuardAnalyzer) cookieGuardEvalSameSiteSeen(expr ast.Expr, seen map[*ast.Object]bool) cookieGuardSameSite {
	switch v := expr.(type) {
	case *ast.SelectorExpr:
		if a.cookieGuardIsHTTPPkgIdent(v.X) {
			switch v.Sel.Name {
			case "SameSiteDefaultMode":
				return cookieGuardSameDefault
			case "SameSiteLaxMode":
				return cookieGuardSameLax
			case "SameSiteStrictMode":
				return cookieGuardSameStrict
			case "SameSiteNoneMode":
				return cookieGuardSameNone
			}
		}
	case *ast.Ident:
		if a.dotHTTP {
			switch v.Name {
			case "SameSiteDefaultMode":
				return cookieGuardSameDefault
			case "SameSiteLaxMode":
				return cookieGuardSameLax
			case "SameSiteStrictMode":
				return cookieGuardSameStrict
			case "SameSiteNoneMode":
				return cookieGuardSameNone
			}
		}
		if decl, ok := a.cookieGuardConstExpr(v, seen); ok {
			return a.cookieGuardEvalSameSiteSeen(decl, seen)
		}
	}
	return cookieGuardSameUnknown
}

func (a *cookieGuardAnalyzer) cookieGuardEvalExpiresPast(expr ast.Expr) (bool, bool) {
	// time.Time{} is the zero value. net/http ignores a zero Expires (it emits
	// no Expires attribute), so it must NOT be treated as a deletion.
	if lit, ok := expr.(*ast.CompositeLit); ok {
		switch t := lit.Type.(type) {
		case *ast.SelectorExpr:
			if t.Sel.Name == "Time" {
				return false, true
			}
		case *ast.Ident:
			if t.Name == "Time" {
				return false, true
			}
		}
	}
	// time.Unix(sec, nsec) with a constant second in the past.
	if call, ok := expr.(*ast.CallExpr); ok {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			switch sel.Sel.Name {
			case "Unix":
				if len(call.Args) >= 1 {
					if sec, ok := a.cookieGuardEvalInt(call.Args[0]); ok {
						return sec < time.Now().Unix(), true
					}
				}
			case "Date":
				// time.Date(year, month, day, hour, min, sec, nsec, loc).
				if len(call.Args) >= 7 {
					values := make([]int64, 7)
					for i := 0; i < 7; i++ {
						n, ok := a.cookieGuardEvalInt(call.Args[i])
						if !ok {
							return false, false
						}
						values[i] = n
					}
					t := time.Date(
						int(values[0]), time.Month(values[1]), int(values[2]),
						int(values[3]), int(values[4]), int(values[5]), int(values[6]),
						time.UTC,
					)
					return t.Before(time.Now()), true
				}
			}
		}
	}
	return false, false
}

// cookieGuardCookieFromLit evaluates a keyed (or positional) http.Cookie composite literal.
func (a *cookieGuardAnalyzer) cookieGuardCookieFromLit(lit *ast.CompositeLit) *cookieGuardCookie {
	c := &cookieGuardCookie{}
	fieldOrder := []string{
		"Name", "Value", "Quoted", "Path", "Domain", "Expires", "RawExpires",
		"MaxAge", "Secure", "HttpOnly", "SameSite", "Partitioned", "Raw", "Unparsed",
	}
	keyed := false
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		keyed = true
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		a.cookieGuardApplyLiteralField(c, key.Name, kv.Value)
	}
	if keyed {
		return c
	}
	for i, elt := range lit.Elts {
		if i >= len(fieldOrder) {
			break
		}
		a.cookieGuardApplyLiteralField(c, fieldOrder[i], elt)
	}
	return c
}

func (a *cookieGuardAnalyzer) cookieGuardApplyLiteralField(c *cookieGuardCookie, name string, expr ast.Expr) {
	switch name {
	case "Name":
		if s, ok := a.cookieGuardEvalString(expr); ok {
			c.name = s
			c.hasName = true
		}
	case "HttpOnly":
		if b, ok := a.cookieGuardEvalBool(expr); ok {
			if b {
				c.httpOnly = cookieGuardTriTrue
			} else {
				c.httpOnly = cookieGuardTriFalse
			}
		}
	case "Secure":
		if b, ok := a.cookieGuardEvalBool(expr); ok {
			if b {
				c.secure = cookieGuardTriTrue
			} else {
				c.secure = cookieGuardTriFalse
			}
		}
	case "SameSite":
		c.sameSite = a.cookieGuardEvalSameSite(expr)
	case "MaxAge":
		if n, ok := a.cookieGuardEvalInt(expr); ok {
			c.maxAge = int(n)
			c.hasMaxAge = true
			// MaxAge is tracked independently; it must not overwrite Expires.
		}
	case "Expires":
		if past, ok := a.cookieGuardEvalExpiresPast(expr); ok {
			c.expiresPast = past
		}
	}
}

func cookieGuardIsDeletion(c *cookieGuardCookie) bool {
	if c == nil {
		return false
	}
	if c.hasMaxAge {
		// RFC 6265: Max-Age takes precedence over Expires. A negative MaxAge
		// deletes the cookie now; a positive MaxAge keeps it alive regardless of
		// a past Expires. MaxAge 0 means the attribute was omitted in Go's
		// struct representation, so Expires still applies.
		if c.maxAge < 0 {
			return true
		}
		if c.maxAge > 0 {
			return false
		}
	}
	return c.expiresPast
}

func cookieGuardDisplayName(c *cookieGuardCookie) string {
	if c == nil || !c.hasName || c.name == "" {
		return "<dynamic>"
	}
	return c.name
}

// ---------------------------------------------------------------------------
// Name classification
// ---------------------------------------------------------------------------

type cookieGuardNameClass struct {
	sensitive bool
	csrf      bool
	ui        bool
}

func (c cookieGuardNameClass) cookieGuardLabel() string {
	switch {
	case c.csrf:
		return "CSRF double-submit cookie"
	case c.ui:
		return "UI preference cookie"
	case c.sensitive:
		return "credential/session cookie"
	default:
		return "cookie"
	}
}

var cookieGuardSensitiveKeywords = []string{
	"session", "sess", "sid", "auth", "token", "jwt", "oauth", "state",
	"nonce", "login", "refresh", "credential", "password", "passwd", "pwd",
	"secret", "apikey", "ticket", "sessionid",
}

var cookieGuardUIKeywords = []string{
	"theme", "appearance", "colorscheme", "color_scheme", "locale", "language",
	"lang", "preference", "pref", "ui", "display", "layout", "sidebar",
	"collapsed", "font", "view", "dismissed", "onboarding",
}

var cookieGuardSessionNameWhitelist = map[string]bool{
	"jsessionid":        true, // Java Servlet containers
	"phpsessid":         true, // PHP sessions
	"aspsessionid":      true, // Classic ASP
	"asp_sessionid":     true,
	"asp.net_sessionid": true,
}

// cookieGuardMonthConstants mirrors time.January..time.December.
var cookieGuardMonthConstants = map[string]int{
	"January": 1, "February": 2, "March": 3, "April": 4, "May": 5, "June": 6,
	"July": 7, "August": 8, "September": 9, "October": 10, "November": 11, "December": 12,
}

func cookieGuardClassifyName(c *cookieGuardCookie) cookieGuardNameClass {
	var cls cookieGuardNameClass
	if c == nil || !c.hasName {
		return cls
	}
	name := strings.ToLower(c.name)
	if strings.Contains(name, "csrf") || strings.Contains(name, "xsrf") {
		cls.csrf = true
	}
	for _, kw := range cookieGuardUIKeywords {
		if cookieGuardKeywordMatch(name, kw) {
			cls.ui = true
			break
		}
	}
	if cookieGuardSessionNameWhitelist[name] {
		cls.sensitive = true
	}
	for _, kw := range cookieGuardSensitiveKeywords {
		if cookieGuardKeywordMatch(name, kw) {
			cls.sensitive = true
			break
		}
	}
	if cls.sensitive {
		// A high-confidence credential/session name wins over an incidental UI
		// substring (for example "session_pref" must not be treated as a mere
		// preference cookie).
		cls.ui = false
	}
	return cls
}

// cookieGuardKeywordMatch is a boundary-aware substring test. Short tokens such
// as "sid" or "auth" must be bounded by non-alphanumerics (so "author" does not
// match "auth"); longer session-style tokens may be followed by common suffixes
// such as "id"/"token" (so "sessionid" matches "session").
func cookieGuardKeywordMatch(name, kw string) bool {
	if kw == "sid" {
		return cookieGuardBoundedMatch(name, "sid")
	}
	for start := 0; ; {
		rel := strings.Index(name[start:], kw)
		if rel < 0 {
			return false
		}
		idx := start + rel
		if idx == 0 || !cookieGuardIsAlnum(name[idx-1]) {
			after := idx + len(kw)
			if after == len(name) || !cookieGuardIsAlnum(name[after]) {
				return true
			}
			rest := name[after:]
			for _, suffix := range []string{"id", "ids", "token", "tokens", "key", "keys", "secret", "hash", "value", "data", "auth", "code", "cookie"} {
				if strings.HasPrefix(rest, suffix) {
					return true
				}
			}
		}
		start = idx + len(kw)
	}
}

func cookieGuardBoundedMatch(name, kw string) bool {
	for start := 0; ; {
		rel := strings.Index(name[start:], kw)
		if rel < 0 {
			return false
		}
		idx := start + rel
		beforeOK := idx == 0 || !cookieGuardIsAlnum(name[idx-1])
		after := idx + len(kw)
		afterOK := after == len(name) || !cookieGuardIsAlnum(name[after])
		if beforeOK && afterOK {
			return true
		}
		start = idx + len(kw)
	}
}

func cookieGuardIsAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

// ---------------------------------------------------------------------------
// Set-Cookie header string parsing
// ---------------------------------------------------------------------------

// cookieGuardConcatString reconstructs the literal skeleton of a string
// expression built with +. Dynamic operands are replaced with empty text so the
// static cookie name/attributes around them remain visible.
func cookieGuardConcatString(expr ast.Expr, eval func(ast.Expr) (string, bool)) string {
	var b strings.Builder
	var walk func(ast.Expr)
	walk = func(e ast.Expr) {
		switch v := e.(type) {
		case *ast.BasicLit:
			if v.Kind == token.STRING {
				if s, err := strconv.Unquote(v.Value); err == nil {
					b.WriteString(s)
				}
			}
		case *ast.Ident:
			if s, ok := eval(v); ok {
				b.WriteString(s)
			}
		case *ast.BinaryExpr:
			if v.Op == token.ADD {
				walk(v.X)
				walk(v.Y)
			}
		case *ast.CallExpr:
			// fmt.Sprintf("session=%s; HttpOnly", tok): recover the format
			// skeleton from its first argument; format verbs stay visible.
			if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && len(v.Args) > 0 {
				walk(v.Args[0])
			}
		}
	}
	walk(expr)
	return b.String()
}

func cookieGuardParseSetCookie(header string) (name string, attrs map[string]string, present map[string]bool, deletion bool) {
	attrs = map[string]string{}
	present = map[string]bool{}
	header = strings.TrimSpace(header)
	if header == "" {
		return
	}
	parts := strings.Split(header, ";")
	first := strings.TrimSpace(parts[0])
	if eq := strings.IndexByte(first, '='); eq >= 0 {
		name = strings.TrimSpace(first[:eq])
	} else {
		name = first
	}
	for _, raw := range parts[1:] {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		key := raw
		val := ""
		if eq := strings.IndexByte(raw, '='); eq >= 0 {
			key = strings.TrimSpace(raw[:eq])
			val = strings.TrimSpace(raw[eq+1:])
		}
		lkey := strings.ToLower(key)
		present[lkey] = true
		// Keep the original value case: Expires is parsed with exact layouts.
		attrs[lkey] = val
	}
	maxAgeWins := false
	if mc, ok := attrs["max-age"]; ok {
		if n, err := strconv.Atoi(strings.TrimSpace(mc)); err == nil {
			if n <= 0 {
				// Max-Age=0/negative deletes the cookie now.
				deletion = true
			} else {
				// A positive Max-Age takes precedence over Expires.
				maxAgeWins = true
			}
		}
	}
	if !maxAgeWins {
		if exp, ok := attrs["expires"]; ok && cookieGuardExpiresIsPast(exp) {
			deletion = true
		}
	}
	return
}

func cookieGuardExpiresIsPast(value string) bool {
	layouts := []string{
		time.RFC1123,
		time.RFC1123Z,
		"Mon, 02-Jan-2006 15:04:05 MST",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04:05Z",
		time.RFC3339,
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, value); err == nil {
			return t.Before(time.Now())
		}
	}
	if n, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Unix(n, 0).Before(time.Now())
	}
	return false
}

// ---------------------------------------------------------------------------
// State cloning / merging
// ---------------------------------------------------------------------------

func cookieGuardCloneState(in map[*ast.Object]*cookieGuardCookie) map[*ast.Object]*cookieGuardCookie {
	out := make(map[*ast.Object]*cookieGuardCookie, len(in))
	// Aliases of the same pointer cookie must keep sharing one cloned state
	// within the branch, so clone each distinct underlying cookie once.
	cloned := map[*cookieGuardCookie]*cookieGuardCookie{}
	for obj, c := range in {
		cp, ok := cloned[c]
		if !ok {
			copy := *c
			cp = &copy
			cloned[c] = cp
		}
		out[obj] = cp
	}
	return out
}

// cookieGuardMergeStates conservatively merges alternative paths.
//
// Each object is merged independently. If the object is missing from any path
// (for example a branch-local value or a branch that did not carry it), the
// merged result degrades to an unknown cookie so a field set on one path can
// never survive across a path that never set it. Objects that aliased one
// pointer in the base stay aliased after merging only when they still share the
// same pointer in every branch; a reassignment of one alias breaks the group.
//
// The work is driven by a name-sorted object list so map iteration order can
// never change the result.
func cookieGuardMergeStates(base map[*ast.Object]*cookieGuardCookie, branches ...map[*ast.Object]*cookieGuardCookie) map[*ast.Object]*cookieGuardCookie {
	paths := make([]map[*ast.Object]*cookieGuardCookie, 0, len(branches)+1)
	paths = append(paths, base)
	paths = append(paths, branches...)

	objectSet := map[*ast.Object]bool{}
	for _, p := range paths {
		for obj := range p {
			objectSet[obj] = true
		}
	}
	objects := make([]*ast.Object, 0, len(objectSet))
	for obj := range objectSet {
		objects = append(objects, obj)
	}
	slices.SortFunc(objects, func(a, b *ast.Object) int {
		if a.Name != b.Name {
			return strings.Compare(a.Name, b.Name)
		}
		return 0
	})

	merged := make(map[*ast.Object]*cookieGuardCookie, len(objects))
	for _, obj := range objects {
		allPresent := true
		var cur *cookieGuardCookie
		for _, p := range paths {
			c, ok := p[obj]
			if !ok {
				allPresent = false
				break
			}
			if cur == nil {
				cur = cookieGuardCloneCookie(c)
			} else {
				cookieGuardMergeCookieInto(cur, c)
			}
		}
		if !allPresent {
			// Missing on at least one path: do not carry any provable state.
			merged[obj] = &cookieGuardCookie{}
		} else {
			merged[obj] = cur
		}
	}

	// Preserve aliasing only when the objects share one pointer in the base and
	// in every branch (a reassignment in any branch breaks the alias).
	baseGroups := map[*cookieGuardCookie][]*ast.Object{}
	for _, obj := range objects {
		if c, ok := base[obj]; ok {
			baseGroups[c] = append(baseGroups[c], obj)
		}
	}
	for _, members := range baseGroups {
		if len(members) < 2 {
			continue
		}
		stillAliased := true
		for _, br := range branches {
			ptr, ok := br[members[0]]
			if !ok {
				stillAliased = false
				break
			}
			for _, member := range members[1:] {
				other, ok := br[member]
				if !ok || other != ptr {
					stillAliased = false
					break
				}
			}
			if !stillAliased {
				break
			}
		}
		if stillAliased {
			shared := merged[members[0]]
			for _, member := range members[1:] {
				merged[member] = shared
			}
		}
	}
	return merged
}

func cookieGuardCloneCookie(c *cookieGuardCookie) *cookieGuardCookie {
	cp := *c
	return &cp
}

func cookieGuardMergeCookieInto(cur, other *cookieGuardCookie) {
	cur.httpOnly = cookieGuardMergeTri(cur.httpOnly, other.httpOnly)
	cur.secure = cookieGuardMergeTri(cur.secure, other.secure)
	if cur.sameSite == cookieGuardSameUnknown || other.sameSite == cookieGuardSameUnknown {
		cur.sameSite = cookieGuardSameUnknown
	} else if cur.sameSite != other.sameSite {
		cur.sameSite = cookieGuardSameUnknown
	}
	if !(cur.hasName && other.hasName && cur.name == other.name) {
		cur.hasName = false
	}
	if !(cur.hasMaxAge && other.hasMaxAge && cur.maxAge == other.maxAge) {
		cur.hasMaxAge = false
	}
	// Deletion is only provable when every path deletes the cookie.
	cur.expiresPast = cur.expiresPast && other.expiresPast
	if other.pointer {
		cur.pointer = true
	}
}

// cookieGuardMergeTri conservatively merges two boolean-provenance states.
// An explicit false is sticky: if any path disables the flag, the merged
// state stays false so a non-sensitive name with an explicit HttpOnly:false is
// still reported. True survives only when every path is true.
func cookieGuardMergeTri(a, b int) int {
	if a == cookieGuardTriFalse || b == cookieGuardTriFalse {
		return cookieGuardTriFalse
	}
	if a == cookieGuardTriTrue && b == cookieGuardTriTrue {
		return cookieGuardTriTrue
	}
	return cookieGuardTriUnknown
}
