// Origin guard enforces cross-site origin validation for WebSocket upgrades and
// CORS credential configuration across top-level extensions/, using Go's AST
// parser and a shrink-only baseline ratchet.
//
// The guard only reports high-confidence patterns that are reachable from an
// HTTP handler: an always-allow gorilla CheckOrigin, the coder/nhooyr WebSocket
// AcceptOptions that skip verification or allow every origin pattern, wildcard
// Access-Control-Allow-Origin together with credentials, and unchecked reflection
// of the request Origin header into Access-Control-Allow-Origin. Static origins,
// explicit allowlists, same-origin checks and loopback exemptions are allowed.
package httpguard

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// OriginGuardKind classifies a single unsafe origin-handling finding.
type OriginGuardKind string

const (
	OriginGuardKindGorillaAlwaysAllow OriginGuardKind = "originguard_gorilla_checkorigin_always_allow"
	OriginGuardKindWebSocketInsecure  OriginGuardKind = "originguard_websocket_insecure_skip_verify"
	OriginGuardKindWebSocketWildcard  OriginGuardKind = "originguard_websocket_wildcard_origin_pattern"
	OriginGuardKindCORSWildcardCreds  OriginGuardKind = "originguard_cors_wildcard_with_credentials"
	OriginGuardKindCORSReflected      OriginGuardKind = "originguard_cors_reflected_origin_unchecked"
)

const (
	// OriginGuardBaselineFilename is the shrink-only baseline file name.
	OriginGuardBaselineFilename = "insecure_origin_baseline.json"
	// OriginGuardBaselinePath is the repository-relative baseline path.
	OriginGuardBaselinePath = "tools/httpguard/" + OriginGuardBaselineFilename

	// originGuardUpdateEnv regenerates the baseline when set to "1".
	originGuardUpdateEnv = "UPDATE_ORIGINGUARD_BASELINE"

	// originGuardGorillaPath is the gorilla WebSocket import path.
	originGuardGorillaPath = "github.com/gorilla/websocket"
	// originGuardNhooyrPath is the nhooyr WebSocket import path (the coder fork).
	originGuardNhooyrPath = "nhooyr.io/websocket"
	// originGuardCoderPath is the coder WebSocket import path.
	originGuardCoderPath = "github.com/coder/websocket"

	originGuardACAO = "access-control-allow-origin"
	originGuardACAC = "access-control-allow-credentials"
)

const originGuardBaselineDescription = "Shrink-only baseline of unsafe cross-origin handling in extensions/ non-test Go code: gorilla websocket.Upgrader CheckOrigin callbacks that unconditionally allow every origin, coder/nhooyr websocket AcceptOptions with InsecureSkipVerify=true or a wildcard OriginPatterns entry, and CORS handlers that combine Access-Control-Allow-Credentials with a wildcard Access-Control-Allow-Origin or reflect the request Origin without same-origin, allowlist or loopback validation. Static wildcard origins without credentials, literal false verification and explicit origin allowlists are allowed. Entries here are deliberately retained for avoided directories or open-PR collisions. Counts may stay the same or decrease, never increase; files not listed allow 0."

// OriginGuardScanFile parses one Go source buffer and returns every high-confidence
// origin-handling finding. The directoryConsts map optionally resolves package-level
// string constants declared in sibling files of the same package directory.
func OriginGuardScanFile(relPath string, src []byte, directoryConsts map[string]string) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	a := originGuardNewAnalyzer(fset, relPath, file, directoryConsts)
	return a.scan(), nil
}

// OriginGuardScanExtensionsDir walks repoRoot/extensions and returns findings for
// all non-test Go files outside testdata/vendor-like directories.
func OriginGuardScanExtensionsDir(repoRoot string) ([]Finding, int, error) {
	type originGuardFile struct {
		rel string
		abs string
		dir string
		src []byte
	}
	var files []originGuardFile
	extRoot := filepath.Join(repoRoot, "extensions")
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
		files = append(files, originGuardFile{
			rel: filepath.ToSlash(rel),
			abs: p,
			dir: filepath.ToSlash(filepath.Dir(rel)),
		})
		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	// First pass: read and parse every file and collect package-level string
	// constants per directory so header names declared in sibling files resolve.
	parsed := make(map[string]*ast.File, len(files))
	dirConsts := make(map[string]map[string]string)
	fset := token.NewFileSet()
	for i := range files {
		src, err := os.ReadFile(files[i].abs)
		if err != nil {
			return nil, len(files), err
		}
		files[i].src = src
		file, err := parser.ParseFile(fset, files[i].rel, src, 0)
		if err != nil {
			return nil, len(files), fmt.Errorf("parse %s: %w", files[i].rel, err)
		}
		parsed[files[i].rel] = file
		if dirConsts[files[i].dir] == nil {
			dirConsts[files[i].dir] = map[string]string{}
		}
		originGuardCollectTopLevelConsts(file, dirConsts[files[i].dir])
	}

	var findings []Finding
	for _, gf := range files {
		a := originGuardNewAnalyzer(fset, gf.rel, parsed[gf.rel], dirConsts[gf.dir])
		findings = append(findings, a.scan()...)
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
	return findings, len(files), nil
}

// OriginGuardEvaluateBaseline reports files whose actual finding count exceeds the
// baseline. Files that improved below the baseline are not errors.
func OriginGuardEvaluateBaseline(findings []Finding, baseline map[string]int) []string {
	actual := CountByFile(findings)
	byFile := make(map[string][]Finding)
	for _, f := range findings {
		byFile[f.File] = append(byFile[f.File], f)
	}
	var problems []string
	for file, got := range actual {
		limit := baseline[file]
		if got <= limit {
			continue
		}
		var details []string
		for _, f := range byFile[file] {
			details = append(details, f.String())
		}
		problems = append(problems, fmt.Sprintf(
			"%s: found %d unsafe cross-origin handling(s), baseline allows %d (%s); enforce origin validation instead of skipping checks",
			file, got, limit, strings.Join(details, "; "),
		))
	}
	sort.Strings(problems)
	return problems
}

// originGuardLoadBaselineAtBase reads the baseline from a base ref for the
// shrink-only delta check.
func originGuardLoadBaselineAtBase(repoRoot, baseRef string) (Baseline, bool) {
	baseRef = strings.TrimSpace(baseRef)
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := originGuardGitShow(repoRoot, baseRef+":"+OriginGuardBaselinePath)
	out, err := cmd.Output()
	if err != nil {
		return Baseline{}, false
	}
	var baseline Baseline
	if err := json.Unmarshal(out, &baseline); err != nil {
		return Baseline{}, false
	}
	if baseline.Files == nil {
		baseline.Files = map[string]int{}
	}
	return baseline, true
}

func originGuardGitShow(repoRoot, spec string) *exec.Cmd {
	return exec.Command("git", "-C", repoRoot, "show", spec)
}

// originGuardImportSet maps local import aliases to their real import paths.
type originGuardImportSet struct {
	names map[string]string
	dot   map[string]bool
}

func originGuardNewImportSet() *originGuardImportSet {
	return &originGuardImportSet{names: map[string]string{}, dot: map[string]bool{}}
}

func (s *originGuardImportSet) collect(file *ast.File) {
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if !originGuardIsWebSocketPath(path) && path != "net/http" {
			continue
		}
		name := filepath.Base(path)
		if spec.Name == nil {
			s.names[name] = path
			continue
		}
		switch spec.Name.Name {
		case "_":
			continue
		case ".":
			s.dot[path] = true
		default:
			s.names[spec.Name.Name] = path
		}
	}
}

func originGuardIsWebSocketPath(path string) bool {
	return path == originGuardGorillaPath || path == originGuardNhooyrPath || path == originGuardCoderPath
}

// selectorPath reports whether selector X is an unshadowed selector on the
// import with the given path. An import selector identifier is never resolved
// to an ast.Object by the parser, while a local variable of the same name is.
func (s *originGuardImportSet) selectorPath(sel *ast.SelectorExpr, path string) bool {
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Obj != nil {
		return false
	}
	return s.names[id.Name] == path
}

type originGuardAnalyzer struct {
	fset          *token.FileSet
	relPath       string
	file          *ast.File
	imports       *originGuardImportSet
	dirConsts     map[string]string
	constValues   map[*ast.Object]ast.Expr
	varValues     map[*ast.Object]ast.Expr
	assignValues  map[*ast.Object]ast.Expr
	assignHistory map[*ast.Object][]ast.Expr
	funcDecls     map[*ast.Object]*ast.FuncDecl
	findings      []Finding
}

func originGuardNewAnalyzer(fset *token.FileSet, relPath string, file *ast.File, dirConsts map[string]string) *originGuardAnalyzer {
	a := &originGuardAnalyzer{
		fset:          fset,
		relPath:       relPath,
		file:          file,
		imports:       originGuardNewImportSet(),
		dirConsts:     dirConsts,
		constValues:   map[*ast.Object]ast.Expr{},
		varValues:     map[*ast.Object]ast.Expr{},
		assignValues:  map[*ast.Object]ast.Expr{},
		assignHistory: map[*ast.Object][]ast.Expr{},
		funcDecls:     map[*ast.Object]*ast.FuncDecl{},
	}
	a.imports.collect(file)
	a.indexDeclarations()
	return a
}

func (a *originGuardAnalyzer) line(pos token.Pos) int {
	return a.fset.Position(pos).Line
}

func (a *originGuardAnalyzer) add(pos token.Pos, kind OriginGuardKind, detail string) {
	a.findings = append(a.findings, Finding{
		File:   a.relPath,
		Line:   a.line(pos),
		Kind:   FindingKind(kind),
		Detail: detail,
	})
}

// scan runs every family of checks over the file.
func (a *originGuardAnalyzer) scan() []Finding {
	a.scanWebSocketUpgraders()
	for _, decl := range a.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		a.scanCORSBoundFunc(fn.Type.Params, fn.Body)
	}
	// Handlers commonly arrive as function literals (http.HandlerFunc(...)).
	ast.Inspect(a.file, func(n ast.Node) bool {
		lit, ok := n.(*ast.FuncLit)
		if !ok || lit.Body == nil {
			return true
		}
		a.scanCORSBoundFunc(lit.Type.Params, lit.Body)
		return true
	})
	return a.findings
}

// ---- constants -------------------------------------------------------------

// indexDeclarations records function declarations, CONST values (only token.CONST
// may be resolved as constants) and VAR/short-assignment initializers used to
// resolve callbacks, booleans and slices. Both package-level and function-local
// const/var declarations are indexed.
func (a *originGuardAnalyzer) indexDeclarations() {
	for _, decl := range a.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Obj != nil {
			a.funcDecls[fn.Name.Obj] = fn
		}
	}
	ast.Inspect(a.file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.GenDecl:
			for _, spec := range node.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if name.Obj == nil || i >= len(vs.Values) {
						continue
					}
					if node.Tok == token.CONST {
						a.constValues[name.Obj] = vs.Values[i]
					} else {
						a.varValues[name.Obj] = vs.Values[i]
						a.assignHistory[name.Obj] = append(a.assignHistory[name.Obj], vs.Values[i])
					}
				}
			}
		case *ast.AssignStmt:
			if len(node.Rhs) == 1 && len(node.Lhs) > 1 {
				// Multi-return assignment such as `err, skip = getConfig()`:
				// every LHS receives one result of the single call. Record that
				// call for each target so a boolean target is treated as a
				// non-static value rather than keeping a stale earlier literal.
				for _, lhs := range node.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok || id.Obj == nil {
						continue
					}
					a.assignValues[id.Obj] = node.Rhs[0]
					a.assignHistory[id.Obj] = append(a.assignHistory[id.Obj], node.Rhs[0])
				}
			} else {
				for i, lhs := range node.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok || id.Obj == nil || i >= len(node.Rhs) {
						continue
					}
					a.assignValues[id.Obj] = node.Rhs[i]
					a.assignHistory[id.Obj] = append(a.assignHistory[id.Obj], node.Rhs[i])
				}
			}
		}
		return true
	})
}

// originGuardLatestValueBefore returns the most recent initializer/assignment
// of obj that precedes pos in source order, giving an order-aware view of local
// variables for a field assignment.
func (a *originGuardAnalyzer) originGuardLatestValueBefore(obj *ast.Object, pos token.Pos) ast.Expr {
	var latest ast.Expr
	for _, rhs := range a.assignHistory[obj] {
		if rhs.Pos() < pos {
			latest = rhs
		}
	}
	if latest == nil {
		if rhs, ok := a.varValues[obj]; ok && rhs.Pos() < pos {
			return rhs
		}
	}
	return latest
}

// originGuardPriorValues returns every initializer/assignment of obj that
// precedes the use site, in source order.
func (a *originGuardAnalyzer) originGuardPriorValues(obj *ast.Object, pos token.Pos) []ast.Expr {
	var out []ast.Expr
	for _, rhs := range a.assignHistory[obj] {
		if rhs.Pos() < pos {
			out = append(out, rhs)
		}
	}
	if len(out) == 0 {
		if rhs, ok := a.varValues[obj]; ok {
			out = append(out, rhs)
		}
	}
	return out
}

// originGuardIsAllowlistObject reports whether a declared variable is an
// explicit map/slice allowlist (including make(...)) rather than an arbitrary
// scalar that merely compares equal to the origin.
func (a *originGuardAnalyzer) originGuardIsAllowlistObject(obj *ast.Object) bool {
	if obj == nil {
		return false
	}
	for _, expr := range []ast.Expr{a.varValues[obj], a.assignValues[obj], a.constValues[obj]} {
		if originGuardIsContainerLiteral(expr) {
			return true
		}
	}
	// Explicitly typed declarations and function parameters such as
	// `var allowed map[string]bool` or `allowedOrigins []string` carry their
	// container type on the declaration even without an initializer.
	switch decl := obj.Decl.(type) {
	case *ast.Field:
		if originGuardIsContainerType(decl.Type) {
			return true
		}
	case *ast.ValueSpec:
		if originGuardIsContainerType(decl.Type) {
			return true
		}
	}
	return false
}

// originGuardIsContainerType reports whether a declared type is a map or
// slice/array, including a parenthesized form.
func originGuardIsContainerType(expr ast.Expr) bool {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.MapType, *ast.ArrayType:
			return true
		default:
			return false
		}
	}
}

func originGuardIsContainerLiteral(expr ast.Expr) bool {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.CompositeLit:
			switch e.Type.(type) {
			case *ast.MapType, *ast.ArrayType:
				return true
			default:
				return false
			}
		case *ast.CallExpr:
			if id, ok := e.Fun.(*ast.Ident); ok && (id.Name == "make" || id.Name == "append") {
				return true
			}
			return false
		default:
			return false
		}
	}
}

func originGuardCollectTopLevelConsts(file *ast.File, into map[string]string) {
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
				if i >= len(vs.Values) {
					continue
				}
				if val, ok := originGuardConstString(vs.Values[i], nil); ok {
					into[name.Name] = val
				}
			}
		}
	}
}

func (a *originGuardAnalyzer) constString(expr ast.Expr) (string, bool) {
	return a.resolveConstString(expr, map[*ast.Object]bool{})
}

func (a *originGuardAnalyzer) resolveConstString(expr ast.Expr, seen map[*ast.Object]bool) (string, bool) {
	return originGuardConstString(expr, func(id *ast.Ident) (string, bool) {
		// A resolved identifier must use its own CONST value; never fall back to a
		// same-named package constant through shadowing.
		if id.Obj != nil {
			if seen[id.Obj] {
				return "", false
			}
			seen[id.Obj] = true
			// Release the marker once this reference is resolved so the same
			// constant can appear twice in one expression (e.g. a + a) without
			// being mistaken for a recursive cycle.
			defer delete(seen, id.Obj)
			rhs, ok := a.constValues[id.Obj]
			if !ok {
				return "", false
			}
			return a.resolveConstString(rhs, seen)
		}
		// Unresolved bare identifier: a package-level constant from a sibling file.
		if a.dirConsts != nil {
			if v, ok := a.dirConsts[id.Name]; ok {
				return v, true
			}
		}
		return "", false
	})
}

func originGuardConstString(expr ast.Expr, resolve func(*ast.Ident) (string, bool)) (string, bool) {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return originGuardConstString(e.X, resolve)
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			return "", false
		}
		return s, true
	case *ast.Ident:
		if resolve != nil {
			return resolve(e)
		}
		return "", false
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		l, lok := originGuardConstString(e.X, resolve)
		r, rok := originGuardConstString(e.Y, resolve)
		if lok && rok {
			return l + r, true
		}
	}
	return "", false
}

func originGuardConstBool(expr ast.Expr, a *originGuardAnalyzer) (bool, bool) {
	return a.resolveConstBool(expr, map[*ast.Object]bool{})
}

func (a *originGuardAnalyzer) resolveConstBool(expr ast.Expr, seen map[*ast.Object]bool) (bool, bool) {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return a.resolveConstBool(e.X, seen)
	case *ast.Ident:
		// true/false are predeclared identifiers; only trust them when the parser
		// did not resolve a shadowing local of the same name.
		if e.Obj == nil {
			switch e.Name {
			case "true":
				return true, true
			case "false":
				return false, true
			}
		}
		if e.Obj != nil {
			if seen[e.Obj] {
				return false, false
			}
			seen[e.Obj] = true
			// See resolveConstString: allow repeated references in one expression
			// while still breaking genuine cycles.
			defer delete(seen, e.Obj)
			// Only a compile-time constant is provably immutable; a var or an
			// assignment may change at runtime.
			if rhs, ok := a.constValues[e.Obj]; ok {
				return a.resolveConstBool(rhs, seen)
			}
		}
	}
	return false, false
}

// ---- WebSocket checks ------------------------------------------------------

func (a *originGuardAnalyzer) scanWebSocketUpgraders() {
	upgraders := map[*ast.Object]bool{}
	acceptOpts := map[*ast.Object]bool{}

	// Pre-index variables so assignment sites can be resolved.
	ast.Inspect(a.file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if name.Obj == nil {
					continue
				}
				// A zero-value declaration such as `var opts websocket.AcceptOptions`
				// carries its type in node.Type and no initializer.
				if node.Type != nil && a.isGorillaUpgraderType(node.Type) {
					upgraders[name.Obj] = true
				}
				if node.Type != nil && a.isAcceptOptionsType(node.Type) {
					acceptOpts[name.Obj] = true
				}
				if i < len(node.Values) {
					if a.isGorillaUpgraderType(node.Values[i]) {
						upgraders[name.Obj] = true
					}
					if a.isAcceptOptionsType(node.Values[i]) {
						acceptOpts[name.Obj] = true
					}
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || id.Obj == nil || i >= len(node.Rhs) {
					continue
				}
				if a.isGorillaUpgraderType(node.Rhs[i]) {
					upgraders[id.Obj] = true
				}
				if a.isAcceptOptionsType(node.Rhs[i]) {
					acceptOpts[id.Obj] = true
				}
			}
		}
		return true
	})

	ast.Inspect(a.file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			switch {
			case a.isGorillaUpgraderLit(node.Type):
				if expr, ok := originGuardKeyValue(node, "CheckOrigin"); ok && a.callbackAlwaysAllows(expr) {
					a.add(node.Pos(), OriginGuardKindGorillaAlwaysAllow,
						"gorilla websocket.Upgrader CheckOrigin unconditionally allows every origin")
				}
			case a.isAcceptOptionsLit(node.Type):
				a.checkAcceptOptionsLiteral(node, nil)
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok || i >= len(node.Rhs) {
					continue
				}
				id, ok := sel.X.(*ast.Ident)
				if !ok || id.Obj == nil {
					continue
				}
				switch sel.Sel.Name {
				case "CheckOrigin":
					if upgraders[id.Obj] && a.callbackAlwaysAllows(node.Rhs[i]) {
						a.add(node.Pos(), OriginGuardKindGorillaAlwaysAllow,
							"gorilla websocket.Upgrader CheckOrigin assignment unconditionally allows every origin")
					}
				case "InsecureSkipVerify":
					if acceptOpts[id.Obj] {
						if v, known := a.optionBoolValue(node.Rhs[i], node.Pos()); known && v {
							a.add(node.Pos(), OriginGuardKindWebSocketInsecure,
								"websocket AcceptOptions InsecureSkipVerify=true disables origin verification")
						}
					}
				case "OriginPatterns":
					if acceptOpts[id.Obj] {
						a.checkPatternAssignment(node, id.Obj, node.Rhs[i])
					}
				}
			}
		}
		return true
	})
}

// isGorillaUpgraderType reports whether an expression constructs a gorilla
// Upgrader value or pointer to one.
func (a *originGuardAnalyzer) isGorillaUpgraderType(expr ast.Expr) bool {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.UnaryExpr:
			if e.Op != token.AND {
				return false
			}
			expr = e.X
		case *ast.CompositeLit:
			expr = e.Type
		case *ast.CallExpr:
			if id, ok := e.Fun.(*ast.Ident); ok && id.Name == "new" && len(e.Args) == 1 {
				expr = e.Args[0]
				continue
			}
			return false
		default:
			_, ok := a.gorillaUpgraderSelector(expr)
			return ok
		}
	}
}

// isAcceptOptionsType reports whether an expression constructs a coder/nhooyr
// AcceptOptions value or pointer to one.
func (a *originGuardAnalyzer) isAcceptOptionsType(expr ast.Expr) bool {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.UnaryExpr:
			if e.Op != token.AND {
				return false
			}
			expr = e.X
		case *ast.CompositeLit:
			expr = e.Type
		case *ast.CallExpr:
			if id, ok := e.Fun.(*ast.Ident); ok && id.Name == "new" && len(e.Args) == 1 {
				expr = e.Args[0]
				continue
			}
			return false
		default:
			_, ok := a.acceptOptionsSelector(expr)
			return ok
		}
	}
}

func (a *originGuardAnalyzer) gorillaUpgraderSelector(expr ast.Expr) (*ast.SelectorExpr, bool) {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.StarExpr:
			expr = e.X
		case *ast.SelectorExpr:
			if e.Sel.Name == "Upgrader" && (a.imports.selectorPath(e, originGuardGorillaPath)) {
				return e, true
			}
			return nil, false
		case *ast.Ident:
			if a.imports.dot[originGuardGorillaPath] && e.Name == "Upgrader" && e.Obj == nil {
				return nil, true
			}
			return nil, false
		default:
			return nil, false
		}
	}
}

func (a *originGuardAnalyzer) isGorillaUpgraderLit(expr ast.Expr) bool {
	if _, ok := a.gorillaUpgraderSelector(expr); ok {
		return true
	}
	return false
}

func (a *originGuardAnalyzer) isAcceptOptionsLit(expr ast.Expr) bool {
	_, ok := a.acceptOptionsSelector(expr)
	return ok
}

func (a *originGuardAnalyzer) acceptOptionsSelector(expr ast.Expr) (*ast.SelectorExpr, bool) {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.StarExpr:
			expr = e.X
		case *ast.SelectorExpr:
			if e.Sel.Name == "AcceptOptions" &&
				(a.imports.selectorPath(e, originGuardCoderPath) ||
					a.imports.selectorPath(e, originGuardNhooyrPath)) {
				return e, true
			}
			return nil, false
		case *ast.Ident:
			if (a.imports.dot[originGuardCoderPath] || a.imports.dot[originGuardNhooyrPath]) &&
				e.Name == "AcceptOptions" && e.Obj == nil {
				return nil, true
			}
			return nil, false
		default:
			return nil, false
		}
	}
}

// checkAcceptOptionsLiteral inspects keyed fields of an AcceptOptions literal.
func (a *originGuardAnalyzer) checkAcceptOptionsLiteral(lit *ast.CompositeLit, owner *ast.Object) {
	if expr, ok := originGuardKeyValue(lit, "InsecureSkipVerify"); ok {
		if v, known := a.optionBoolValue(expr, expr.Pos()); known && v {
			a.add(lit.Pos(), OriginGuardKindWebSocketInsecure,
				"websocket AcceptOptions InsecureSkipVerify=true disables origin verification")
		}
	}
	if expr, ok := originGuardKeyValue(lit, "OriginPatterns"); ok {
		a.checkOriginPatternsValue(expr, owner, expr.Pos())
	}
}

// optionBoolValue resolves a boolean option value expression at a use site to
// a constant, following the most recent preceding assignment in source order.
func (a *originGuardAnalyzer) optionBoolValue(expr ast.Expr, pos token.Pos) (bool, bool) {
	return a.resolveBoolAt(expr, pos, map[*ast.Object]bool{})
}

func (a *originGuardAnalyzer) resolveBoolAt(expr ast.Expr, pos token.Pos, seen map[*ast.Object]bool) (bool, bool) {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
			continue
		case *ast.Ident:
			if e.Obj == nil {
				switch e.Name {
				case "true":
					return true, true
				case "false":
					return false, true
				}
			}
			if e.Obj != nil {
				if seen[e.Obj] {
					return false, false
				}
				seen[e.Obj] = true
				defer delete(seen, e.Obj)
				if rhs, ok := a.constValues[e.Obj]; ok {
					return a.resolveBoolAt(rhs, pos, seen)
				}
				// A local may be reassigned across branches. It is a constant
				// only when every reaching assignment is static and agrees; a
				// single non-static assignment (e.g. skip = isDev()) makes the
				// value unknown and must not be ignored in favor of an earlier
				// literal.
				var values []bool
				for _, rhs := range a.originGuardPriorValues(e.Obj, pos) {
					v, ok := a.resolveBoolAt(rhs, pos, seen)
					if !ok {
						return false, false
					}
					values = append(values, v)
				}
				if len(values) > 0 {
					first := values[0]
					for _, v := range values[1:] {
						if v != first {
							return false, false
						}
					}
					return first, true
				}
			}
		case *ast.BasicLit:
			if e.Value == "true" {
				return true, true
			}
			if e.Value == "false" {
				return false, true
			}
		}
		return false, false
	}
}

func (a *originGuardAnalyzer) checkOriginPatternsValue(expr ast.Expr, owner *ast.Object, pos token.Pos) {
	patterns := a.stringSliceValue(expr, pos)
	for _, p := range patterns {
		if p == "*" {
			a.add(pos, OriginGuardKindWebSocketWildcard,
				`websocket AcceptOptions OriginPatterns contains "*", allowing every origin`)
			return
		}
	}
}

func (a *originGuardAnalyzer) checkPatternAssignment(stmt *ast.AssignStmt, owner *ast.Object, expr ast.Expr) {
	a.checkOriginPatternsValue(expr, owner, stmt.Pos())
}

// stringSliceValue deterministically expands a []string literal or a named
// local/package slice to its string elements, using the latest preceding
// assignment at the use site.
func (a *originGuardAnalyzer) stringSliceValue(expr ast.Expr, pos token.Pos) []string {
	if values := a.sliceLiteralStrings(expr); values != nil {
		return values
	}
	id, ok := expr.(*ast.Ident)
	if !ok || id.Obj == nil {
		return nil
	}
	if rhs := a.originGuardLatestValueBefore(id.Obj, pos); rhs != nil {
		if values := a.sliceLiteralStrings(rhs); values != nil {
			return values
		}
	}
	if rhs, ok := a.varValues[id.Obj]; ok {
		return a.sliceLiteralStrings(rhs)
	}
	return nil
}

func (a *originGuardAnalyzer) sliceLiteralStrings(expr ast.Expr) []string {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.CompositeLit:
			if e.Type != nil {
				if _, ok := e.Type.(*ast.ArrayType); !ok {
					return nil
				}
			}
			var out []string
			for _, elt := range e.Elts {
				if s, ok := a.constString(elt); ok {
					out = append(out, s)
				}
			}
			return out
		default:
			return nil
		}
	}
}

// callbackAlwaysAllows reports whether a CheckOrigin callback is provably
// unconditionally true: a function literal or a named function/variable whose
// body returns only the literal true.
func (a *originGuardAnalyzer) callbackAlwaysAllows(expr ast.Expr) bool {
	return a.callbackAlwaysAllowsAt(expr, expr.Pos())
}

func (a *originGuardAnalyzer) callbackAlwaysAllowsAt(expr ast.Expr, pos token.Pos) bool {
	return a.callbackAllowsSeen(expr, pos, map[*ast.Object]bool{})
}

func (a *originGuardAnalyzer) callbackAllowsSeen(expr ast.Expr, pos token.Pos, seen map[*ast.Object]bool) bool {
	resolve := func(id *ast.Ident) (bool, bool) {
		return a.resolveConstBool(id, map[*ast.Object]bool{})
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return a.callbackAllowsSeen(e.X, pos, seen)
	case *ast.FuncLit:
		return originGuardBlockAlwaysAllows(e.Body, resolve)
	case *ast.Ident:
		// Same-file function declarations resolve to an object.
		if fn := a.funcDecls[e.Obj]; fn != nil {
			return originGuardBlockAlwaysAllows(fn.Body, resolve)
		}
		if e.Obj == nil {
			if fn := a.findNamedFunc(e.Name); fn != nil {
				return originGuardBlockAlwaysAllows(fn.Body, resolve)
			}
			return false
		}
		if seen[e.Obj] {
			return false
		}
		seen[e.Obj] = true
		// Release after this reference resolves so the same callback can be
		// assigned (and reached) more than once without a repeated reference
		// being mistaken for a cycle; genuine cycles still fail via seen.
		defer delete(seen, e.Obj)
		// Local/global variable holding a function literal or another name. Every
		// reaching assignment must resolve to an always-allow callback.
		values := a.originGuardPriorValues(e.Obj, pos)
		if len(values) == 0 {
			if rhs := a.variableExpr(e.Obj); rhs != nil {
				values = []ast.Expr{rhs}
			}
		}
		if len(values) > 0 {
			for _, rhs := range values {
				if !a.callbackAllowsSeen(rhs, pos, seen) {
					return false
				}
			}
			return true
		}
	}
	return false
}

func (a *originGuardAnalyzer) findNamedFunc(name string) *ast.FuncDecl {
	for _, decl := range a.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == name {
			return fn
		}
	}
	return nil
}

func (a *originGuardAnalyzer) variableExpr(obj *ast.Object) ast.Expr {
	for _, values := range []map[*ast.Object]ast.Expr{a.constValues, a.varValues, a.assignValues} {
		if rhs, ok := values[obj]; ok {
			return rhs
		}
	}
	return nil
}

// originGuardBlockAlwaysAllows walks a function body without descending into
// nested function literals. Every return must yield an unshadowed true, a
// parenthesized true, or a constant boolean that resolves to true.
func originGuardBlockAlwaysAllows(block *ast.BlockStmt, resolve func(*ast.Ident) (bool, bool)) bool {
	if block == nil {
		return false
	}
	hasReturn := false
	allTrue := true
	var walk func(stmts []ast.Stmt)
	walk = func(stmts []ast.Stmt) {
		for _, stmt := range stmts {
			switch s := stmt.(type) {
			case *ast.ReturnStmt:
				hasReturn = true
				if len(s.Results) != 1 || !originGuardReturnIsTrue(s.Results[0], resolve) {
					allTrue = false
				}
			case *ast.BlockStmt:
				walk(s.List)
			case *ast.IfStmt:
				walk(s.Body.List)
				if s.Else != nil {
					switch e := s.Else.(type) {
					case *ast.BlockStmt:
						walk(e.List)
					case *ast.IfStmt:
						walk([]ast.Stmt{e})
					}
				}
			case *ast.ForStmt:
				walk(s.Body.List)
			case *ast.RangeStmt:
				walk(s.Body.List)
			case *ast.SwitchStmt:
				for _, c := range s.Body.List {
					if b, ok := c.(*ast.CaseClause); ok {
						walk(b.Body)
					}
				}
			case *ast.TypeSwitchStmt:
				for _, c := range s.Body.List {
					if b, ok := c.(*ast.CaseClause); ok {
						walk(b.Body)
					}
				}
			case *ast.SelectStmt:
				for _, c := range s.Body.List {
					if b, ok := c.(*ast.CommClause); ok {
						walk(b.Body)
					}
				}
			case *ast.LabeledStmt:
				walk([]ast.Stmt{s.Stmt})
			}
		}
	}
	walk(block.List)
	return hasReturn && allTrue
}

func originGuardReturnIsTrue(expr ast.Expr, resolve func(*ast.Ident) (bool, bool)) bool {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.Ident:
			if e.Obj == nil {
				return e.Name == "true"
			}
			if resolve != nil {
				if v, ok := resolve(e); ok {
					return v
				}
			}
			return false
		default:
			return false
		}
	}
}

// originGuardKeyValue returns the value of a keyed composite literal field.
func originGuardKeyValue(lit *ast.CompositeLit, key string) (ast.Expr, bool) {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		k, ok := kv.Key.(*ast.Ident)
		if ok && k.Name == key {
			return kv.Value, true
		}
	}
	return nil, false
}

// ---- CORS dataflow --------------------------------------------------------

type originGuardCORSState struct {
	validated map[string]bool
	origins   map[*ast.Object]string
	hosts     map[*ast.Object]string
	headers   map[*ast.Object]bool
	requests  map[*ast.Object]bool
	writers   map[*ast.Object]bool
	// credsTrue and wildcard track whether the current flow path has written
	// Access-Control-Allow-Credentials=true and a wildcard Allow-Origin. They
	// are carried through branches so the pair is only reported when both are
	// reachable on the same path, covering either write order while avoiding
	// false positives across mutually exclusive if/else branches.
	credsTrue bool
	wildcard  bool
	// pathCond is the conjunction of branch-condition polarities enclosing the
	// current path (key -> required truthiness). credsGuards/wildcardGuards are
	// the pathCond snapshot under which each flag was written, so a later branch
	// that contradicts a guard can discard that flag instead of pairing values
	// set only on the opposite mutually exclusive path.
	pathCond       map[string]bool
	credsGuards    map[string]bool
	wildcardGuards map[string]bool
}

func originGuardNewCORSState() *originGuardCORSState {
	return &originGuardCORSState{
		validated:      map[string]bool{},
		origins:        map[*ast.Object]string{},
		hosts:          map[*ast.Object]string{},
		headers:        map[*ast.Object]bool{},
		requests:       map[*ast.Object]bool{},
		writers:        map[*ast.Object]bool{},
		pathCond:       map[string]bool{},
		credsGuards:    map[string]bool{},
		wildcardGuards: map[string]bool{},
	}
}

func originGuardCloneBoolMap(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (s *originGuardCORSState) clone() *originGuardCORSState {
	c := originGuardNewCORSState()
	for k, v := range s.validated {
		c.validated[k] = v
	}
	for k, v := range s.origins {
		c.origins[k] = v
	}
	for k, v := range s.hosts {
		c.hosts[k] = v
	}
	for k, v := range s.headers {
		c.headers[k] = v
	}
	for k, v := range s.requests {
		c.requests[k] = v
	}
	for k, v := range s.writers {
		c.writers[k] = v
	}
	c.credsTrue = s.credsTrue
	c.wildcard = s.wildcard
	c.pathCond = originGuardCloneBoolMap(s.pathCond)
	c.credsGuards = originGuardCloneBoolMap(s.credsGuards)
	c.wildcardGuards = originGuardCloneBoolMap(s.wildcardGuards)
	return c
}

// enterCondition records the polarity of a branch condition on the current
// path and drops header flags that were only established under a condition
// contradictory to this one (for example creds set in `if cond` when entering
// `if !cond`).
func (s *originGuardCORSState) enterCondition(key string, polarity bool) {
	if key == "" {
		return
	}
	s.pathCond[key] = polarity
	if s.guardsContradicted(s.credsGuards) {
		s.credsTrue = false
		s.credsGuards = map[string]bool{}
	}
	if s.guardsContradicted(s.wildcardGuards) {
		s.wildcard = false
		s.wildcardGuards = map[string]bool{}
	}
}

func (s *originGuardCORSState) guardsContradicted(guards map[string]bool) bool {
	for key, polarity := range guards {
		if current, ok := s.pathCond[key]; ok && current != polarity {
			return true
		}
	}
	return false
}

// adoptFlags copies credential/wildcard facts from another state when this
// state does not already carry them, retaining the source condition guards.
func (s *originGuardCORSState) adoptFlags(from *originGuardCORSState) {
	if !s.credsTrue && from.credsTrue {
		s.credsTrue = true
		s.credsGuards = originGuardCloneBoolMap(from.credsGuards)
	}
	if !s.wildcard && from.wildcard {
		s.wildcard = true
		s.wildcardGuards = originGuardCloneBoolMap(from.wildcardGuards)
	}
}

// relaxGuards updates a flag's guards when it is written again on the current
// path: the guards become the intersection with the enclosing branch
// conditions. A write on an unguarded main path therefore clears a stale
// branch polarity instead of carrying it forever.
func originGuardRelaxGuards(guards, pathCond map[string]bool) map[string]bool {
	out := map[string]bool{}
	for key, polarity := range guards {
		if current, ok := pathCond[key]; ok && current == polarity {
			out[key] = polarity
		}
	}
	return out
}

// invalidateConditionVariable drops condition keys that mention a reassigned
// identifier. A condition variable rebound after a branch no longer denotes
// the value the earlier guards were based on, so its polarity must not be
// carried into later branches.
func (s *originGuardCORSState) invalidateConditionVariable(name string) {
	drop := func(m map[string]bool) {
		for key := range m {
			if originGuardKeyMentions(key, name) {
				delete(m, key)
			}
		}
	}
	drop(s.pathCond)
	drop(s.credsGuards)
	drop(s.wildcardGuards)
}

func originGuardKeyMentions(key, name string) bool {
	if key == name {
		return true
	}
	pattern := `(?:^|[^A-Za-z0-9_])` + regexp.QuoteMeta(name) + `(?:[^A-Za-z0-9_]|$)`
	matched, err := regexp.MatchString(pattern, key)
	return err == nil && matched
}

// originGuardConditionPolarity canonicalizes an if/switch condition and returns
// its key plus the polarity that holds when the branch is entered. A leading
// logical not flips the polarity while sharing the same key.
func originGuardConditionPolarity(expr ast.Expr) (string, bool) {
	polarity := true
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.UnaryExpr:
			if e.Op != token.NOT {
				return originGuardCanonicalExpr(expr), true
			}
			polarity = !polarity
			expr = e.X
		default:
			return originGuardCanonicalExpr(expr), polarity
		}
	}
}

func originGuardCanonicalExpr(expr ast.Expr) string {
	var buf strings.Builder
	if err := format.Node(&buf, token.NewFileSet(), expr); err != nil {
		return ""
	}
	return buf.String()
}

// merge combines reachable branch states conservatively: a key is validated or
// an origin binding survives only when every reachable branch agrees.
func (s *originGuardCORSState) merge(others ...*originGuardCORSState) *originGuardCORSState {
	merged := s.clone()
	for _, o := range others {
		for k := range merged.validated {
			if !o.validated[k] {
				delete(merged.validated, k)
			}
		}
		for k, v := range merged.origins {
			if o.origins[k] != v {
				delete(merged.origins, k)
			}
		}
		for k, v := range merged.hosts {
			if o.hosts[k] != v {
				delete(merged.hosts, k)
			}
		}
		for k := range merged.headers {
			if !o.headers[k] {
				delete(merged.headers, k)
			}
		}
		for k := range merged.requests {
			if !o.requests[k] {
				delete(merged.requests, k)
			}
		}
		for k := range merged.writers {
			if !o.writers[k] {
				delete(merged.writers, k)
			}
		}
	}
	// Path polarity survives only when every reachable branch agrees on it,
	// which drops a condition added by the if/else branches and restores the
	// outer path context after the merge.
	merged.pathCond = originGuardIntersectBoolMaps(originGuardAllStates(s, others...), func(st *originGuardCORSState) map[string]bool {
		return st.pathCond
	})
	// A flag exists after the merge when any reachable branch set it; its
	// guards are the condition keys common to every branch that set it, so a
	// condition satisfied only on one branch keeps that polarity guard.
	merged.credsTrue, merged.credsGuards = originGuardMergeCondFlag(s, others,
		func(st *originGuardCORSState) bool { return st.credsTrue },
		func(st *originGuardCORSState) map[string]bool { return st.credsGuards })
	merged.wildcard, merged.wildcardGuards = originGuardMergeCondFlag(s, others,
		func(st *originGuardCORSState) bool { return st.wildcard },
		func(st *originGuardCORSState) map[string]bool { return st.wildcardGuards })
	return merged
}

func originGuardAllStates(first *originGuardCORSState, rest ...*originGuardCORSState) []*originGuardCORSState {
	return append([]*originGuardCORSState{first}, rest...)
}

// originGuardIntersectBoolMaps keeps only keys present with the same polarity
// in every state's map.
func originGuardIntersectBoolMaps(states []*originGuardCORSState, pick func(*originGuardCORSState) map[string]bool) map[string]bool {
	out := originGuardCloneBoolMap(pick(states[0]))
	for _, st := range states[1:] {
		other := pick(st)
		for key, value := range out {
			if got, ok := other[key]; !ok || got != value {
				delete(out, key)
			}
		}
	}
	return out
}

// originGuardMergeCondFlag OR-merges a header flag across reachable branches
// and intersects the condition guards of the branches that set it.
func originGuardMergeCondFlag(first *originGuardCORSState, rest []*originGuardCORSState,
	present func(*originGuardCORSState) bool, guards func(*originGuardCORSState) map[string]bool) (bool, map[string]bool) {
	var setting []*originGuardCORSState
	if present(first) {
		setting = append(setting, first)
	}
	for _, st := range rest {
		if present(st) {
			setting = append(setting, st)
		}
	}
	if len(setting) == 0 {
		return false, map[string]bool{}
	}
	merged := originGuardCloneBoolMap(guards(setting[0]))
	for _, st := range setting[1:] {
		other := guards(st)
		for key, value := range merged {
			if got, ok := other[key]; !ok || got != value {
				delete(merged, key)
			}
		}
	}
	return true, merged
}

type originGuardCORSFn struct {
	a      *originGuardAnalyzer
	params *ast.FieldList
	body   *ast.BlockStmt
	state  *originGuardCORSState
}

func (a *originGuardAnalyzer) scanCORSBoundFunc(params *ast.FieldList, body *ast.BlockStmt) {
	if body == nil {
		return
	}
	ctx := &originGuardCORSFn{
		a:      a,
		params: params,
		body:   body,
		state:  originGuardNewCORSState(),
	}
	ctx.indexParams()
	ctx.collectHeaderAliases(body)
	ctx.walkBlock(body.List, ctx.state)
}

// collectHeaderAliases records local variables bound to a response Header() map.
func (c *originGuardCORSFn) collectHeaderAliases(body *ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || id.Obj == nil || i >= len(node.Rhs) {
					continue
				}
				if call, ok := node.Rhs[i].(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Header" {
						c.state.headers[id.Obj] = true
					}
				}
			}
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if name.Obj == nil || i >= len(node.Values) {
					continue
				}
				if call, ok := node.Values[i].(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Header" {
						c.state.headers[name.Obj] = true
					}
				}
			}
		}
		return true
	})
}

func (c *originGuardCORSFn) indexParams() {
	if c.params == nil {
		return
	}
	for _, field := range c.params.List {
		for _, name := range field.Names {
			if name.Obj == nil {
				continue
			}
			switch c.typeName(field.Type) {
			case "Request":
				c.state.requests[name.Obj] = true
			case "ResponseWriter":
				c.state.writers[name.Obj] = true
			}
		}
	}
}

// typeName resolves a net/http parameter type to its unqualified name.
func (c *originGuardCORSFn) typeName(expr ast.Expr) string {
	for {
		switch t := expr.(type) {
		case *ast.StarExpr:
			expr = t.X
		case *ast.ParenExpr:
			expr = t.X
		case *ast.SelectorExpr:
			if id, ok := t.X.(*ast.Ident); ok && c.a.imports.names[id.Name] != "net/http" {
				return ""
			}
			return t.Sel.Name
		case *ast.Ident:
			return t.Name
		default:
			return ""
		}
	}
}

// applyHeaderWrite records a response header write on the current flow state
// and evaluates the wildcard-origin/credentials pairing. Both Set/Add calls
// and []string index writes route here. The pairing is only reported when both
// values have been written on the same reachable path, in either order.
func (c *originGuardCORSFn) applyHeaderWrite(name string, value ast.Expr, state *originGuardCORSState, pos token.Pos) {
	switch name {
	case originGuardACAC:
		if c.headerValueIsTrue(value) {
			if !state.credsTrue {
				state.credsTrue = true
				state.credsGuards = originGuardCloneBoolMap(state.pathCond)
			} else {
				// A repeated write on the current path supersedes a stale
				// branch polarity (e.g. an unconditional rewrite on main).
				state.credsGuards = originGuardRelaxGuards(state.credsGuards, state.pathCond)
			}
			if state.wildcard {
				c.a.add(pos, OriginGuardKindCORSWildcardCreds,
					"Access-Control-Allow-Credentials=\"true\" is set together with Access-Control-Allow-Origin=\"*\"")
			}
		}
	case originGuardACAO:
		c.checkACAOValue(name, value, state, pos)
	}
}

// headerValueIsTrue accepts a scalar "true" or a []string{"true"} value.
func (c *originGuardCORSFn) headerValueIsTrue(value ast.Expr) bool {
	for _, element := range originGuardValueElements(value) {
		if v, known := c.a.constString(element); known && strings.EqualFold(strings.TrimSpace(v), "true") {
			return true
		}
	}
	return false
}

// headerCallName resolves a header Set/Add call to its canonical header name.
func (c *originGuardCORSFn) headerCallName(call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Set" && sel.Sel.Name != "Add") {
		return "", false
	}
	if !c.isResponseHeaderReceiver(sel.X) {
		return "", false
	}
	if len(call.Args) < 1 {
		return "", false
	}
	name, ok := c.a.constString(call.Args[0])
	if !ok {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(name)), true
}

// isResponseHeaderReceiver reports whether expr denotes a response http.Header
// map: an h := w.Header() alias, a w.Header() method call, or a w.Header field
// on a parameter known to be an http.ResponseWriter. A request r.Header field is
// deliberately excluded.
func (c *originGuardCORSFn) isResponseHeaderReceiver(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		if c.state.headers[e.Obj] {
			return true
		}
		// A writer parameter is not itself a header map; only its Header() call is.
		return false
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Header" {
			return false
		}
		return true
	case *ast.SelectorExpr:
		if e.Sel.Name != "Header" {
			return false
		}
		if id, ok := e.X.(*ast.Ident); ok && c.state.writers[id.Obj] {
			return true
		}
		return false
	}
	return false
}

func (c *originGuardCORSFn) headerIndexWrite(stmt *ast.AssignStmt) (name string, value ast.Expr, ok bool) {
	for i, lhs := range stmt.Lhs {
		idx, ok := lhs.(*ast.IndexExpr)
		if !ok || !c.isResponseHeaderReceiver(idx.X) {
			continue
		}
		nm, known := c.a.constString(idx.Index)
		if !known {
			continue
		}
		var rhs ast.Expr
		if i < len(stmt.Rhs) {
			rhs = stmt.Rhs[i]
		}
		return strings.ToLower(strings.TrimSpace(nm)), rhs, true
	}
	return "", nil, false
}

// originGuardLoopExits reports whether the loop body contains an unlabeled
// break that exits this loop. Breaks nested inside another for/range/switch/
// select are absorbed by that inner construct and do not count.
func originGuardLoopExits(body *ast.BlockStmt) bool {
	if body == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			// Skip the subtree: a break here targets the inner construct.
			return false
		case *ast.BranchStmt:
			b := n.(*ast.BranchStmt)
			if b.Tok == token.BREAK && b.Label == nil {
				found = true
			}
		}
		return !found
	})
	return found
}

func (c *originGuardCORSFn) walkBlock(stmts []ast.Stmt, state *originGuardCORSState) (end *originGuardCORSState, terminates bool) {
	cur := state
	for _, stmt := range stmts {
		var term bool
		cur, term = c.walkStmt(stmt, cur)
		if term {
			return cur, true
		}
	}
	return cur, false
}

func (c *originGuardCORSFn) walkStmt(stmt ast.Stmt, state *originGuardCORSState) (*originGuardCORSState, bool) {
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		end, term := c.walkBlock(s.List, state)
		return end, term
	case *ast.AssignStmt:
		c.handleAssign(s, state)
		return state, false
	case *ast.ExprStmt:
		if call, ok := s.X.(*ast.CallExpr); ok {
			c.handleHeaderCall(call, state)
		}
		return state, false
	case *ast.DeclStmt:
		if gen, ok := s.Decl.(*ast.GenDecl); ok {
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					c.bindValue(name.Obj, vs.Values[i], state)
				}
			}
		}
		return state, false
	case *ast.IfStmt:
		return c.handleIf(s, state)
	case *ast.ForStmt:
		// Loop init/body/post share a scoped state; clone so bindings and
		// validation discovered inside the loop never leak to the outer block.
		loopState := state.clone()
		if s.Init != nil {
			loopState, _ = c.walkStmt(s.Init, loopState)
		}
		// Init runs once even when the condition is false (zero iterations), so
		// its header writes are reachable after the loop.
		state.adoptFlags(loopState)
		bodyEnd, bodyTerm := c.walkBlock(s.Body.List, loopState.clone())
		hasBreak := originGuardLoopExits(s.Body)
		if !bodyTerm || hasBreak {
			if !bodyTerm && s.Post != nil {
				bodyEnd, _ = c.walkStmt(s.Post, bodyEnd)
			}
			// A normal fall-through or a break that exits this loop carries the
			// body writes to the code after the loop.
			state.adoptFlags(bodyEnd)
		}
		// If every body path terminates and no break exits this loop, only the
		// zero-iteration path reaches afterwards and body writes did not run.
		return state, false
	case *ast.RangeStmt:
		bodyEnd, bodyTerm := c.walkBlock(s.Body.List, state.clone())
		if !bodyTerm || originGuardLoopExits(s.Body) {
			state.adoptFlags(bodyEnd)
		}
		return state, false
	case *ast.SwitchStmt:
		return c.handleSwitch(s.Body, state)
	case *ast.TypeSwitchStmt:
		return c.handleSwitch(s.Body, state)
	case *ast.ReturnStmt:
		return state, true
	case *ast.BranchStmt:
		if s.Tok == token.BREAK || s.Tok == token.CONTINUE {
			return state, false
		}
		return state, true
	case *ast.LabeledStmt:
		return c.walkStmt(s.Stmt, state)
	case *ast.GoStmt:
		// Goroutines may write headers; inspect the call for a direct Set.
		c.handleHeaderCall(s.Call, state)
		return state, false
	case *ast.DeferStmt:
		c.handleHeaderCall(s.Call, state)
		return state, false
	case *ast.SendStmt:
		return state, false
	default:
		// Fall back to a shallow expression walk for header calls in statements
		// not modeled above, without control-flow guarantees.
		ast.Inspect(stmt, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				c.handleHeaderCall(call, state)
			}
			return true
		})
		return state, false
	}
}

func (c *originGuardCORSFn) handleIf(s *ast.IfStmt, state *originGuardCORSState) (*originGuardCORSState, bool) {
	if s.Init != nil {
		state, _ = c.walkStmt(s.Init, state)
	}
	trueKeys, falseKeys := originGuardConditionKeys(s.Cond, state, c.a)
	condKey, condPolarity := originGuardConditionPolarity(s.Cond)
	thenState := state.clone()
	thenState.enterCondition(condKey, condPolarity)
	for _, k := range trueKeys {
		thenState.validated[k] = true
	}
	thenEnd, thenTerm := c.walkBlock(s.Body.List, thenState)

	var elseEnd *originGuardCORSState
	elseTerm := false
	hasElse := s.Else != nil
	if hasElse {
		elseState := state.clone()
		elseState.enterCondition(condKey, !condPolarity)
		for _, k := range falseKeys {
			elseState.validated[k] = true
		}
		switch e := s.Else.(type) {
		case *ast.BlockStmt:
			elseEnd, elseTerm = c.walkBlock(e.List, elseState)
		case *ast.IfStmt:
			elseEnd, elseTerm = c.handleIf(e, elseState)
		}
	} else {
		// Implicit else: the condition was false, so falseKeys hold.
		elseState := state.clone()
		elseState.enterCondition(condKey, !condPolarity)
		for _, k := range falseKeys {
			elseState.validated[k] = true
		}
		elseEnd = elseState
	}

	var reachable []*originGuardCORSState
	if !thenTerm {
		reachable = append(reachable, thenEnd)
	}
	if !(hasElse && elseTerm) {
		reachable = append(reachable, elseEnd)
	}
	if len(reachable) == 0 {
		return state, true
	}
	if len(reachable) == 1 {
		return reachable[0], false
	}
	merged := reachable[0].merge(reachable[1:]...)
	return merged, false
}

func (c *originGuardCORSFn) handleSwitch(body *ast.BlockStmt, state *originGuardCORSState) (*originGuardCORSState, bool) {
	if body == nil {
		return state, false
	}
	var ends []*originGuardCORSState
	hasDefault := false
	for _, stmt := range body.List {
		clause, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		if clause.List == nil {
			hasDefault = true
		}
		// Each clause gets an independent clone so bindings made in one case
		// cannot leak into another or into the code after the switch.
		clauseState := state.clone()
		// `case e1, e2` matches when any expression is true (OR semantics), so a
		// key is proven in the body only when every expression validates it:
		// intersect the per-expression true-key sets rather than union them.
		var proven []string
		haveExpr := false
		for _, caseExpr := range clause.List {
			keys, _ := originGuardConditionKeys(caseExpr, clauseState, c.a)
			if !haveExpr {
				proven = keys
				haveExpr = true
			} else {
				proven = originGuardIntersectKeySets(proven, keys)
			}
		}
		for _, key := range proven {
			clauseState.validated[key] = true
		}
		end, term := c.walkBlock(clause.Body, clauseState)
		if !term {
			ends = append(ends, end)
		}
	}
	// Without a default clause an unmatched value skips every case and reaches
	// the code after the switch, so the pre-switch state is always a path.
	if !hasDefault {
		ends = append(ends, state)
	}
	if len(ends) == 0 {
		// A default clause exists and every clause terminates; nothing reaches
		// the code after the switch.
		return state, true
	}
	merged := ends[0]
	for _, e := range ends[1:] {
		merged = merged.merge(e)
	}
	return merged, false
}

// handleAssign tracks header aliases, origin bindings and header index writes.
func (c *originGuardCORSFn) handleAssign(stmt *ast.AssignStmt, state *originGuardCORSState) {
	for i, lhs := range stmt.Lhs {
		var rhs ast.Expr
		if i < len(stmt.Rhs) {
			rhs = stmt.Rhs[i]
		}
		switch l := lhs.(type) {
		case *ast.Ident:
			if l.Obj == nil {
				continue
			}
			// Rebinding a condition variable invalidates guards keyed on it;
			// its later value is a new condition even if the name is unchanged.
			state.invalidateConditionVariable(l.Name)
			c.bindValue(l.Obj, rhs, state)
		case *ast.IndexExpr:
			if name, value, ok := c.headerIndexWrite(stmt); ok {
				c.applyHeaderWrite(name, value, state, stmt.Pos())
				return
			}
		}
	}
}

func (c *originGuardCORSFn) bindValue(obj *ast.Object, rhs ast.Expr, state *originGuardCORSState) {
	if obj == nil || rhs == nil {
		return
	}
	// Header alias: h := w.Header()
	if call, ok := rhs.(*ast.CallExpr); ok {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Header" {
			state.headers[obj] = true
			return
		}
	}
	// Request header alias: h := r.Header
	if sel, ok := rhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Header" {
		if id, ok := sel.X.(*ast.Ident); ok && state.requests[id.Obj] {
			// Treat request header reads as origin sources through Get anyway.
			return
		}
	}
	// u, err := url.Parse(origin): bind the parsed URL to the origin key so u.Host
	// comparisons count as same-origin checks. Check this before generic origin
	// binding because Parse itself propagates the origin key.
	if call, ok := rhs.(*ast.CallExpr); ok {
		if hostKey := originGuardParseHostKey(call, state, c.a); hostKey != "" {
			state.hosts[obj] = hostKey
			return
		}
	}
	if keys := originGuardExpressionKeys(rhs, state, c.a); len(keys) > 0 {
		if len(keys) == 1 {
			state.origins[obj] = keys[0]
		}
		return
	}
}

func (c *originGuardCORSFn) handleHeaderCall(call *ast.CallExpr, state *originGuardCORSState) {
	name, ok := c.headerCallName(call)
	if !ok || len(call.Args) < 2 {
		return
	}
	c.applyHeaderWrite(name, call.Args[1], state, call.Pos())
}

func (c *originGuardCORSFn) checkACAOValue(name string, value ast.Expr, state *originGuardCORSState, pos token.Pos) {
	if name != originGuardACAO {
		return
	}
	// Header map index assignments often use a []string literal.
	for _, element := range originGuardValueElements(value) {
		if literal, ok := c.a.constString(element); ok {
			if literal == "*" {
				if !state.wildcard {
					state.wildcard = true
					state.wildcardGuards = originGuardCloneBoolMap(state.pathCond)
				} else {
					state.wildcardGuards = originGuardRelaxGuards(state.wildcardGuards, state.pathCond)
				}
				if state.credsTrue {
					c.a.add(pos, OriginGuardKindCORSWildcardCreds,
						"Access-Control-Allow-Origin=\"*\" is set together with Access-Control-Allow-Credentials=\"true\"")
				}
			}
			continue
		}
		keys := originGuardExpressionKeys(element, state, c.a)
		if len(keys) == 0 {
			continue
		}
		validated := true
		for _, key := range keys {
			if !state.validated[key] {
				validated = false
			}
		}
		if validated {
			continue
		}
		c.a.add(pos, OriginGuardKindCORSReflected,
			"Access-Control-Allow-Origin reflects the request Origin without same-origin, allowlist or loopback validation")
	}
}

// originGuardValueElements unwraps a []string composite literal value into its
// elements; scalar expressions are returned unchanged.
func originGuardValueElements(value ast.Expr) []ast.Expr {
	for {
		switch e := value.(type) {
		case *ast.ParenExpr:
			value = e.X
		case *ast.CompositeLit:
			if e.Type == nil {
				return e.Elts
			}
			if _, ok := e.Type.(*ast.ArrayType); ok {
				return e.Elts
			}
			return []ast.Expr{value}
		default:
			return []ast.Expr{value}
		}
	}
}

// ---- origin expression keys ------------------------------------------------

// originGuardExpressionKeys returns the canonical origin keys denoted by expr.
func originGuardExpressionKeys(expr ast.Expr, state *originGuardCORSState, a *originGuardAnalyzer) []string {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
			continue
		case *ast.Ident:
			if e.Obj == nil {
				return nil
			}
			if key, ok := state.origins[e.Obj]; ok {
				return []string{key}
			}
			if key, ok := state.hosts[e.Obj]; ok {
				return []string{key}
			}
			return nil
		case *ast.SelectorExpr:
			if e.Sel.Name == "Host" {
				if id, ok := e.X.(*ast.Ident); ok {
					if key, ok := state.hosts[id.Obj]; ok {
						return []string{key}
					}
					if key, ok := state.origins[id.Obj]; ok {
						return []string{key}
					}
				}
				if call, ok := e.X.(*ast.CallExpr); ok {
					if key := originGuardParseHostKey(call, state, a); key != "" {
						return []string{key}
					}
				}
			}
			return nil
		case *ast.CallExpr:
			if key := originGuardOriginGetKey(e, state, a); key != "" {
				return []string{key}
			}
			if key := originGuardParseHostKey(e, state, a); key != "" {
				return []string{key}
			}
			return nil
		case *ast.IndexExpr:
			if key := originGuardHeaderIndexKey(e, state, a); key != "" {
				return []string{key}
			}
			return nil
		default:
			return nil
		}
	}
}

func originGuardRequestKey(obj *ast.Object) string {
	if obj == nil {
		return ""
	}
	return "req:" + strconv.Itoa(int(obj.Pos()))
}

func originGuardOriginGetKey(call *ast.CallExpr, state *originGuardCORSState, a *originGuardAnalyzer) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Get" || len(call.Args) < 1 {
		return ""
	}
	name, ok := a.constString(call.Args[0])
	if !ok || !strings.EqualFold(name, "Origin") {
		return ""
	}
	if key := originGuardHeaderReceiverRequestKey(sel.X, state); key != "" {
		return key
	}
	// Fall back to a stable key for any Header.Get("Origin") receiver.
	return "req:unknown"
}

func originGuardHeaderIndexKey(idx *ast.IndexExpr, state *originGuardCORSState, a *originGuardAnalyzer) string {
	name, ok := a.constString(idx.Index)
	if !ok || !strings.EqualFold(name, "Origin") {
		return ""
	}
	if key := originGuardHeaderReceiverRequestKey(idx.X, state); key != "" {
		return key
	}
	return "req:unknown"
}

// originGuardHeaderReceiverRequestKey derives the request key from r.Header,
// r.Header.Get or a tracked request-header alias.
func originGuardHeaderReceiverRequestKey(expr ast.Expr, state *originGuardCORSState) string {
	switch e := expr.(type) {
	case *ast.SelectorExpr:
		if e.Sel.Name != "Header" {
			return ""
		}
		if id, ok := e.X.(*ast.Ident); ok && state.requests[id.Obj] {
			return originGuardRequestKey(id.Obj)
		}
		if id, ok := e.X.(*ast.Ident); ok {
			return originGuardRequestKey(id.Obj)
		}
	case *ast.Ident:
		if state.requests[e.Obj] {
			return originGuardRequestKey(e.Obj)
		}
	}
	return ""
}

func originGuardParseHostKey(call *ast.CallExpr, state *originGuardCORSState, a *originGuardAnalyzer) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Parse" {
		return ""
	}
	// url.Parse is recognized regardless of import alias via the selector name.
	if len(call.Args) != 1 {
		return ""
	}
	keys := originGuardExpressionKeys(call.Args[0], state, a)
	if len(keys) == 1 {
		return keys[0]
	}
	return ""
}

// ---- condition validation -------------------------------------------------

// originGuardConditionKeys returns the origin keys validated when the condition
// evaluates true and when it evaluates false.
func originGuardConditionKeys(cond ast.Expr, state *originGuardCORSState, a *originGuardAnalyzer) (trueKeys, falseKeys []string) {
	switch e := cond.(type) {
	case *ast.ParenExpr:
		return originGuardConditionKeys(e.X, state, a)
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			t, f := originGuardConditionKeys(e.X, state, a)
			return f, t
		}
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND:
			// True implies both operands hold (union of validations); false may
			// come from either operand, so only keys validated on both false
			// sides are guaranteed.
			lt, lf := originGuardConditionKeys(e.X, state, a)
			rt, rf := originGuardConditionKeys(e.Y, state, a)
			return originGuardMergeKeySets(lt, rt), originGuardIntersectKeySets(lf, rf)
		case token.LOR:
			// True may come from either operand, so only keys validated on both
			// true sides are guaranteed; false implies both operands hold.
			lt, lf := originGuardConditionKeys(e.X, state, a)
			rt, rf := originGuardConditionKeys(e.Y, state, a)
			return originGuardIntersectKeySets(lt, rt), originGuardMergeKeySets(lf, rf)
		case token.EQL:
			return originGuardComparisonKeys(e, state, a, true)
		case token.NEQ:
			t, f := originGuardComparisonKeys(e, state, a, false)
			return f, t
		}
	case *ast.IndexExpr:
		if originGuardIndexIsAllowlist(e, state, a) {
			if keys := originGuardExpressionKeys(e.Index, state, a); len(keys) > 0 {
				return keys, nil
			}
		}
	case *ast.CallExpr:
		if keys := originGuardValidatorCallKeys(e, state, a); len(keys) > 0 {
			return keys, nil
		}
	}
	return nil, nil
}

func originGuardComparisonKeys(e *ast.BinaryExpr, state *originGuardCORSState, a *originGuardAnalyzer, equal bool) (trueKeys, falseKeys []string) {
	lkeys := originGuardExpressionKeys(e.X, state, a)
	rkeys := originGuardExpressionKeys(e.Y, state, a)
	if len(lkeys) == 0 && len(rkeys) == 0 {
		return nil, nil
	}
	// One side must denote the origin; the other must be an allow/same-host target.
	var originKeys []string
	if len(lkeys) > 0 && originGuardIsAllowTarget(e.Y, state, a) {
		originKeys = lkeys
	} else if len(rkeys) > 0 && originGuardIsAllowTarget(e.X, state, a) {
		originKeys = rkeys
	}
	if len(originKeys) == 0 {
		return nil, nil
	}
	return originKeys, nil
}

// originGuardIsAllowTarget reports whether expr is a concrete same-origin,
// loopback or explicit allowlist comparison target rather than an arbitrary
// variable or a broad scheme prefix.
func originGuardIsAllowTarget(expr ast.Expr, state *originGuardCORSState, a *originGuardAnalyzer) bool {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
			continue
		case *ast.CallExpr:
			// strings.ToLower/TrimSpace(r.Host) etc.
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "ToLower" ||
				sel.Sel.Name == "ToUpper" || sel.Sel.Name == "TrimSpace") && len(e.Args) == 1 {
				return originGuardIsAllowTarget(e.Args[0], state, a)
			}
			return false
		case *ast.SelectorExpr:
			if e.Sel.Name == "Host" {
				return true
			}
			return false
		case *ast.BasicLit:
			if e.Kind != token.STRING {
				return false
			}
			v, err := strconv.Unquote(e.Value)
			if err != nil {
				return false
			}
			return originGuardIsConcreteOriginLiteral(v)
		case *ast.Ident:
			if e.Name == "" || e.Name == "true" || e.Name == "false" || e.Name == "nil" {
				return false
			}
			// An explicit map/slice allowlist is a valid target.
			if a.originGuardIsAllowlistObject(e.Obj) {
				return true
			}
			// A constant or initialized scalar that resolves to one concrete
			// origin/host literal is an explicit single-entry allowlist; an
			// unresolvable arbitrary variable is not.
			if value, ok := a.originGuardStringValue(e); ok {
				return originGuardIsConcreteOriginLiteral(value)
			}
			return false
		case *ast.CompositeLit:
			return originGuardIsContainerLiteral(expr)
		case *ast.IndexExpr:
			return originGuardIndexIsAllowlist(e, state, a)
		default:
			return false
		}
	}
}

// originGuardStringValue resolves a string constant or a string variable's
// literal initializer to its value.
func (a *originGuardAnalyzer) originGuardStringValue(id *ast.Ident) (string, bool) {
	if id.Obj != nil {
		if rhs, ok := a.constValues[id.Obj]; ok {
			return a.constString(rhs)
		}
		if rhs := a.variableExpr(id.Obj); rhs != nil {
			return a.constString(rhs)
		}
		return "", false
	}
	return a.constString(id)
}

// originGuardIsConcreteOriginLiteral accepts a full origin or a concrete host
// (loopback or dotted), but rejects scheme-only prefixes such as "https://".
func originGuardIsConcreteOriginLiteral(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || v == "*" {
		return false
	}
	if originGuardIsLoopbackLiteral(v) {
		return true
	}
	host := v
	if strings.Contains(v, "://") {
		u, err := url.Parse(v)
		if err != nil || u.Host == "" {
			return false
		}
		host = u.Host
	}
	host = strings.SplitN(host, ":", 2)[0]
	if host == "" || host == "*" {
		return false
	}
	return strings.Contains(host, ".") || originGuardIsLoopbackLiteral(host)
}

func originGuardIsLoopbackLiteral(v string) bool {
	switch strings.ToLower(v) {
	case "localhost", "127.0.0.1", "::1", "[::1]", "127.0.0.0":
		return true
	}
	return strings.HasPrefix(v, "127.") || strings.HasPrefix(strings.ToLower(v), "localhost:") ||
		strings.HasPrefix(v, "127.0.0.1:") || strings.HasPrefix(v, "[::1]")
}

// originGuardValidatorCallKeys recognizes explicit origin validators:
// equality/prefix/contains checks against same-origin, loopback or allowlist
// targets, allowlist membership helpers and same-origin/allow functions.
func originGuardValidatorCallKeys(call *ast.CallExpr, state *originGuardCORSState, a *originGuardAnalyzer) []string {
	name := originGuardCallName(call)
	lower := strings.ToLower(name)

	// String comparisons against a precise same-origin or loopback target.
	switch lower {
	case "equalfold", "equal", "compare":
		if len(call.Args) == 2 {
			if keys := originGuardComparedKeys(call.Args[0], call.Args[1], state, a); len(keys) > 0 {
				return keys
			}
			if keys := originGuardComparedKeys(call.Args[1], call.Args[0], state, a); len(keys) > 0 {
				return keys
			}
		}
	case "hasprefix":
		// Only a precise loopback prefix validates; arbitrary scheme/domain
		// prefixes and HasSuffix/Contains substring checks do not.
		if len(call.Args) == 2 {
			if lit, ok := call.Args[1].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if v, err := strconv.Unquote(lit.Value); err == nil && originGuardIsLoopbackNeedle(v) {
					if keys := originGuardExpressionKeys(call.Args[0], state, a); len(keys) > 0 {
						return keys
					}
				}
			}
		}
	case "contains":
		// slices.Contains(allowlist, origin) is membership validation. The
		// strings.Contains(origin, needle) form is a substring check and is
		// deliberately not accepted as origin validation.
		if len(call.Args) == 2 && len(originGuardExpressionKeys(call.Args[0], state, a)) == 0 {
			if keys := originGuardExpressionKeys(call.Args[1], state, a); len(keys) > 0 &&
				originGuardContainerArg(call.Args[0], a) {
				return keys
			}
		}
	}

	// Only functions explicitly about origin/CORS/same-origin/loopback may
	// validate; a generic name containing "check"/"valid"/"allow" (e.g.
	// checkAuth) must not be treated as an origin guard.
	recognized := strings.Contains(lower, "origin") || strings.Contains(lower, "cors") ||
		strings.Contains(lower, "sameorigin") || strings.Contains(lower, "loopback")
	if !recognized {
		return nil
	}
	var keys []string
	for _, arg := range call.Args {
		keys = append(keys, originGuardExpressionKeys(arg, state, a)...)
		if id, ok := arg.(*ast.Ident); ok && state.requests[id.Obj] {
			keys = append(keys, originGuardRequestKey(id.Obj))
		}
	}
	return originGuardDedupeKeys(keys)
}

// originGuardContainerArg reports whether an argument is a known map/slice
// allowlist (slices.Contains / map membership).
func originGuardContainerArg(expr ast.Expr, a *originGuardAnalyzer) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return a.originGuardIsAllowlistObject(e.Obj)
	case *ast.CompositeLit:
		return originGuardIsContainerLiteral(e)
	case *ast.CallExpr:
		if id, ok := e.Fun.(*ast.Ident); ok && id.Name == "make" {
			return true
		}
	}
	return false
}

// originGuardComparedKeys returns origin keys when one side is the origin and the
// other is a same-origin, loopback or explicit allowlist target.
func originGuardComparedKeys(originExpr, targetExpr ast.Expr, state *originGuardCORSState, a *originGuardAnalyzer) []string {
	keys := originGuardExpressionKeys(originExpr, state, a)
	if len(keys) == 0 {
		return nil
	}
	if originGuardIsAllowTarget(targetExpr, state, a) {
		return keys
	}
	return nil
}

// originGuardIndexIsAllowlist reports whether an index expression indexes an
// explicit map/slice allowlist (rather than a string or arbitrary value).
func originGuardIndexIsAllowlist(idx *ast.IndexExpr, state *originGuardCORSState, a *originGuardAnalyzer) bool {
	switch x := idx.X.(type) {
	case *ast.Ident:
		return a.originGuardIsAllowlistObject(x.Obj)
	case *ast.CompositeLit:
		return originGuardIsContainerLiteral(x)
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "make" {
			return true
		}
	}
	return false
}

// originGuardIsLoopbackNeedle reports whether a HasPrefix needle is a precise
// loopback origin/host prefix. The trailing ":" is a host boundary so that a
// bare "http://localhost" cannot match "http://localhost.evil.com", and a bare
// "127." cannot match arbitrary 127.x addresses. Only the port-bearing forms
// are accepted.
func originGuardIsLoopbackNeedle(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	switch {
	case strings.HasPrefix(v, "http://localhost:") ||
		strings.HasPrefix(v, "https://localhost:"):
		return true
	case strings.HasPrefix(v, "127.0.0.1:") ||
		strings.HasPrefix(v, "http://127.0.0.1:") ||
		strings.HasPrefix(v, "https://127.0.0.1:"):
		return true
	case strings.HasPrefix(v, "[::1]:") ||
		strings.HasPrefix(v, "http://[::1]:") ||
		strings.HasPrefix(v, "https://[::1]:"):
		return true
	default:
		return false
	}
}

func originGuardCallName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

func originGuardMergeKeySets(a, b []string) []string {
	return originGuardDedupeKeys(append(append([]string{}, a...), b...))
}

func originGuardIntersectKeySets(a, b []string) []string {
	set := map[string]bool{}
	for _, k := range a {
		set[k] = true
	}
	var out []string
	for _, k := range b {
		if set[k] {
			out = append(out, k)
		}
	}
	return originGuardDedupeKeys(out)
}

func originGuardDedupeKeys(keys []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range keys {
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
