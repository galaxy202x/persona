// rescloseguard.go enforces that every *http.Response returned by
// net/http.Get/Head/Post/PostForm or by (*http.Client).Do has its Body closed
// (directly, through a deferred closure, or by ownership transfer) across
// top-level extensions/ using Go's AST parser and a shrink-only baseline
// ratchet. It is independent of httpguard.go, bodyguard.go, copyguard.go,
// archiveguard.go, transportguard.go and streamguard.go.
//
// The analyzer is deliberately syntactic: it resolves net/http clients stored
// in parameters, locals and struct fields (including fields declared in
// sibling files of the same package), tracks each response value across
// branches, switches and selects with a conservative worst-path join, and
// only treats a response as safe when a close call or an ownership transfer is
// statically visible.
package httpguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// KindResCloseBodyLeak classifies a response body that is never closed on at
// least one reachable path.
const KindResCloseBodyLeak FindingKind = "unclosed_http_response_body"

// ResCloseBaselineFilename is the shrink-only baseline for unclosed response
// body findings.
const ResCloseBaselineFilename = "unclosed_response_body_baseline.json"

// ResCloseBaselinePath is the repository-relative path of the baseline, used
// by git show when comparing against the base revision in tests.
const ResCloseBaselinePath = "tools/httpguard/" + ResCloseBaselineFilename

const resCloseBaselineDescription = "Shrink-only baseline of *http.Response bodies returned by net/http.Get/Head/Post/PostForm or (*http.Client).Do that are not closed in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Close every body with defer resp.Body.Close() after checking the transport error, or transfer ownership to a function that closes it."

// resCloseState describes the lifecycle of one distinct response value.
type resCloseState int

const (
	resCloseOpen resCloseState = iota
	resCloseClosed
	resCloseTransferred
)

// resCloseTypeClass classifies a syntactic type reference relevant to this
// guard.
type resCloseTypeClass int

const (
	resCloseClassOther resCloseTypeClass = iota
	resCloseClassClient
	resCloseClassResponse
	resCloseClassStruct
)

// resCloseFieldInfo describes a struct field, method result or function result
// type that can be followed through selector expressions.
type resCloseFieldInfo struct {
	class      resCloseTypeClass
	structName string
}

// resCloseOwner is a function/method that explicitly closes the Body of one of
// its *http.Response parameters.
type resCloseOwner struct {
	params map[int]bool
}

// resClosePkgIndex is the per-package type index built from every non-test Go
// file in a directory. It lets a method receiver or struct field declared in
// another file still resolve to *http.Client, and records closing helpers.
type resClosePkgIndex struct {
	structs map[string]map[string]resCloseFieldInfo
	methods map[string]resCloseFieldInfo
	funcs   map[string]resCloseFieldInfo
	owners  map[string]*resCloseOwner
}

func resCloseNewPkgIndex() *resClosePkgIndex {
	return &resClosePkgIndex{
		structs: map[string]map[string]resCloseFieldInfo{},
		methods: map[string]resCloseFieldInfo{},
		funcs:   map[string]resCloseFieldInfo{},
		owners:  map[string]*resCloseOwner{},
	}
}

// resCloseSymKind classifies a lexical symbol.
type resCloseSymKind int

const (
	resCloseSymOther resCloseSymKind = iota
	resCloseSymClient
	resCloseSymResponse
	resCloseSymBody
	resCloseSymStruct
)

// resCloseSym is a lexical binding. ids links a response/body symbol to the
// one or more tracked response values it may hold after a branch merge;
// structName links a struct-typed symbol to the index.
type resCloseSym struct {
	id         int
	kind       resCloseSymKind
	ids        []int
	structName string
}

// resCloseSymIDs returns the distinct response value ids bound to a symbol.
func resCloseSymIDs(sym *resCloseSym) []int {
	if sym == nil {
		return nil
	}
	seen := map[int]bool{}
	var out []int
	for _, id := range sym.ids {
		if id != 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// resCloseUnionIDs merges two possible-value sets.
func resCloseUnionIDs(a, b []int) []int {
	seen := map[int]bool{}
	var out []int
	for _, id := range append(append([]int(nil), a...), b...) {
		if id != 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// resCloseValue is one distinct response value produced by an HTTP call.
type resCloseValue struct {
	id       int
	state    resCloseState
	line     int
	name     string
	unnamed  bool
	external bool
}

// resCloseFlow is the per-function source-order analyzer.
type resCloseFlow struct {
	fset    *token.FileSet
	relPath string
	idx     *resClosePkgIndex

	httpAliases map[string]bool
	dotHTTP     bool
	extAliases  map[string]bool
	dotExt      bool

	findings   []Finding
	nextID     int
	scopes     []map[string]*resCloseSym
	values     map[int]*resCloseValue
	reported   map[int]bool
	named      map[string]bool
	boundDepth int

	// errResponse maps an error result name (for example "err") to response
	// value ids produced by calls paired with that error. A reassignment inside
	// a branch can leave several possible ids, so the value is a set.
	errResponse map[string][]int
	// suppressed is branch-local: response ids on a transport-error guard path.
	suppressed map[int]bool
	// executed is false for a function literal that is only stored or passed.
	executed bool
}

// ScanResCloseFile parses a single Go source buffer and returns every
// unclosed HTTP response body finding.
func ScanResCloseFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	aliases := resCloseFileImports(file)
	idx := resCloseBuildIndex([]*ast.File{file}, map[*ast.File]map[string]bool{file: aliases})
	return resCloseScanAST(fset, relPath, file, idx), nil
}

// ScanResCloseExtensionsDir walks extensions/ under repoRoot and returns
// findings for all non-test Go files, mirroring the other guards' traversal.
// Files in the same package share one type index so struct fields declared in
// sibling files resolve.
func ScanResCloseExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	var findings []Finding
	checked := 0

	type pkgFile struct {
		rel  string
		file *ast.File
		fset *token.FileSet
	}
	pkgFiles := map[string][]pkgFile{}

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
		dir := filepath.ToSlash(filepath.Dir(rel))
		fset := token.NewFileSet()
		file, perr := parser.ParseFile(fset, rel, src, 0)
		if perr != nil {
			return fmt.Errorf("parse %s: %w", rel, perr)
		}
		pkgFiles[dir] = append(pkgFiles[dir], pkgFile{rel: rel, file: file, fset: fset})
		return nil
	})
	if err != nil {
		return nil, checked, err
	}

	for _, files := range pkgFiles {
		parsed := make([]*ast.File, 0, len(files))
		imports := map[*ast.File]map[string]bool{}
		for _, pf := range files {
			parsed = append(parsed, pf.file)
			imports[pf.file] = resCloseFileImports(pf.file)
		}
		idx := resCloseBuildIndex(parsed, imports)
		for _, pf := range files {
			findings = append(findings, resCloseScanAST(pf.fset, pf.rel, pf.file, idx)...)
		}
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

// EvaluateResCloseBaseline compares scanned findings against the baseline.
// Every over-baseline file is a blocking problem; a file that improved below
// its baseline is also blocking until the baseline is tightened.
func EvaluateResCloseBaseline(findings []Finding, baseline map[string]int) []string {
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
	sort.Strings(files)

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
				"%s: found %d unclosed HTTP response body finding(s), baseline allows %d (%s); defer resp.Body.Close() after the transport error or transfer ownership to a closing helper",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_RESCLOSE_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, ResCloseBaselineFilename,
			))
		}
	}
	return problems
}

// ---- imports and package type index ----------------------------------------

func resCloseFileImports(file *ast.File) map[string]bool {
	aliases := map[string]bool{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		switch path {
		case "net/http":
			switch alias {
			case ".":
				aliases[".http"] = true
			case "_":
			case "":
				aliases["http"] = true
			default:
				aliases[alias] = true
			}
		case "github.com/nwverse/persona/sdk/go/ext":
			switch alias {
			case ".":
				aliases[".ext"] = true
			case "_":
			case "":
				aliases["ext"] = true
			default:
				aliases[alias] = true
			}
		}
	}
	return aliases
}

// resCloseBuildIndex merges struct fields, methods, top-level functions and
// closing-helper signatures of every file in a package.
func resCloseBuildIndex(files []*ast.File, imports map[*ast.File]map[string]bool) *resClosePkgIndex {
	idx := resCloseNewPkgIndex()
	for _, file := range files {
		aliases := imports[file]
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok || st.Fields == nil {
						continue
					}
					name := ts.Name.Name
					fields := map[string]resCloseFieldInfo{}
					for _, field := range st.Fields.List {
						info := resCloseClassifyType(field.Type, aliases)
						for _, n := range field.Names {
							fields[n.Name] = info
						}
					}
					idx.structs[name] = fields
				}
			case *ast.FuncDecl:
				info := resCloseFirstResult(d.Type.Results, aliases)
				key := d.Name.Name
				if d.Recv != nil && len(d.Recv.List) > 0 {
					if recvName := resCloseReceiverName(d.Recv.List[0].Type); recvName != "" {
						key = recvName + "." + d.Name.Name
						idx.methods[key] = info
					}
				} else {
					idx.funcs[key] = info
				}
				if owner := resCloseOwnerParams(d, aliases); owner != nil {
					idx.owners[key] = owner
				}
			}
		}
	}
	return idx
}

func resCloseReceiverName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return resCloseReceiverName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return ""
}

func resCloseFirstResult(fl *ast.FieldList, aliases map[string]bool) resCloseFieldInfo {
	if fl == nil || len(fl.List) == 0 {
		return resCloseFieldInfo{class: resCloseClassOther}
	}
	return resCloseClassifyType(fl.List[0].Type, aliases)
}

// resCloseOwnerParams returns the parameter indexes of *http.Response that
// the function demonstrably takes ownership of and closes on every path. To
// stay fail-closed it accepts only an unconditional defer at the function's
// top level (directly, through a top-level Body alias, or inside a top-level
// deferred closure whose own body closes the parameter unconditionally). A
// close guarded by an if/for/switch branch is not proof of ownership: the
// helper may still return without closing on another path.
func resCloseOwnerParams(fn *ast.FuncDecl, aliases map[string]bool) *resCloseOwner {
	if fn.Type.Params == nil || fn.Body == nil {
		return nil
	}
	paramNames := map[string]int{}
	idx := 0
	for _, field := range fn.Type.Params.List {
		info := resCloseClassifyType(field.Type, aliases)
		for _, name := range field.Names {
			if info.class == resCloseClassResponse && name.Name != "_" {
				paramNames[name.Name] = idx
			}
			idx++
		}
	}
	if len(paramNames) == 0 {
		return nil
	}

	// Top-level Body aliases only; an alias declared inside a branch is not
	// unconditional ownership.
	aliasParam := map[string]string{}
	for _, stmt := range fn.Body.List {
		assign, ok := stmt.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			continue
		}
		lhs, ok := assign.Lhs[0].(*ast.Ident)
		if !ok {
			continue
		}
		sel, ok := resCloseUnparen(assign.Rhs[0]).(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Body" {
			continue
		}
		base, ok := resCloseUnparen(sel.X).(*ast.Ident)
		if !ok {
			continue
		}
		if _, isParam := paramNames[base.Name]; isParam {
			aliasParam[lhs.Name] = base.Name
		}
	}

	closed := map[int]bool{}
	markCloseCall := func(call *ast.CallExpr) {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Close" {
			return
		}
		recv := resCloseUnparen(sel.X)
		switch r := recv.(type) {
		case *ast.Ident:
			if pi, isParam := paramNames[r.Name]; isParam {
				closed[pi] = true
				return
			}
			if pname, isAlias := aliasParam[r.Name]; isAlias {
				closed[paramNames[pname]] = true
			}
		case *ast.SelectorExpr:
			if r.Sel.Name != "Body" {
				return
			}
			if base, ok := resCloseUnparen(r.X).(*ast.Ident); ok {
				if pi, isParam := paramNames[base.Name]; isParam {
					closed[pi] = true
				}
			}
		}
	}

	// inspectDeferredBody examines only the direct statements of a deferred
	// closure. Nested blocks/branches are not descended into, so a conditional
	// close inside the closure is ignored.
	var inspectDeferredBody func(body *ast.BlockStmt)
	inspectDeferredBody = func(body *ast.BlockStmt) {
		if body == nil {
			return
		}
		for _, stmt := range body.List {
			switch s := stmt.(type) {
			case *ast.ExprStmt:
				if call, ok := s.X.(*ast.CallExpr); ok {
					markCloseCall(call)
				}
			case *ast.AssignStmt:
				for _, rhs := range s.Rhs {
					if call, ok := resCloseUnparen(rhs).(*ast.CallExpr); ok {
						markCloseCall(call)
					}
				}
			case *ast.DeferStmt:
				if lit, ok := resCloseUnparen(s.Call.Fun).(*ast.FuncLit); ok {
					inspectDeferredBody(lit.Body)
				} else {
					markCloseCall(s.Call)
				}
			}
		}
	}

	// A defer only proves ownership when it is registered before any possible
	// early return. The sole exception is the defensive nil-response guard,
	// `if resp == nil { return }`, which precedes the deferred close on the
	// non-nil response path.
	earlyExit := false
	for _, stmt := range fn.Body.List {
		if deferStmt, ok := stmt.(*ast.DeferStmt); ok && !earlyExit {
			if lit, ok := resCloseUnparen(deferStmt.Call.Fun).(*ast.FuncLit); ok {
				inspectDeferredBody(lit.Body)
			} else {
				markCloseCall(deferStmt.Call)
			}
			continue
		}
		if resCloseCanEarlyExit(stmt, paramNames) {
			earlyExit = true
		}
	}

	if len(closed) == 0 {
		return nil
	}
	return &resCloseOwner{params: closed}
}

// resCloseCanEarlyExit reports whether a top-level statement can leave the
// function before a later defer is registered. A plain nil-parameter guard is
// exempt because it returns only when the response does not exist.
func resCloseCanEarlyExit(stmt ast.Stmt, paramNames map[string]int) bool {
	switch s := stmt.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.IfStmt:
		return !resCloseIsNilParamGuard(s, paramNames)
	case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		return true
	default:
		return false
	}
}

func resCloseIsNilParamGuard(stmt *ast.IfStmt, paramNames map[string]int) bool {
	if stmt.Init != nil || stmt.Else != nil || stmt.Body == nil || len(stmt.Body.List) != 1 {
		return false
	}
	ret, ok := stmt.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 0 {
		return false
	}
	bin, ok := resCloseUnparen(stmt.Cond).(*ast.BinaryExpr)
	if !ok || bin.Op != token.EQL {
		return false
	}
	x, xOK := resCloseUnparen(bin.X).(*ast.Ident)
	y, yOK := resCloseUnparen(bin.Y).(*ast.Ident)
	if !xOK || !yOK {
		return false
	}
	if y.Name == "nil" {
		_, ok = paramNames[x.Name]
		return ok
	}
	if x.Name == "nil" {
		_, ok = paramNames[y.Name]
		return ok
	}
	return false
}

func resCloseClassifyType(expr ast.Expr, aliases map[string]bool) resCloseFieldInfo {
	expr = resCloseUnparen(expr)
	switch t := expr.(type) {
	case *ast.Ellipsis:
		return resCloseClassifyType(t.Elt, aliases)
	case *ast.StarExpr:
		return resCloseClassifyType(t.X, aliases)
	case *ast.SelectorExpr:
		if resCloseIsHTTPAlias(t.X, aliases) {
			switch t.Sel.Name {
			case "Client":
				return resCloseFieldInfo{class: resCloseClassClient}
			case "Response":
				return resCloseFieldInfo{class: resCloseClassResponse}
			}
		}
	case *ast.Ident:
		if t.Name == "Client" && aliases[".http"] {
			return resCloseFieldInfo{class: resCloseClassClient}
		}
		if t.Name == "Response" && aliases[".http"] {
			return resCloseFieldInfo{class: resCloseClassResponse}
		}
		// go/parser resolves same-package named types and sets Obj; do not
		// require Obj == nil here. Primitive/built-in names are excluded.
		if t.Name != "nil" && !resCloseIsBuiltinTypeName(t.Name) {
			return resCloseFieldInfo{class: resCloseClassStruct, structName: t.Name}
		}
	}
	return resCloseFieldInfo{class: resCloseClassOther}
}

func resCloseIsBuiltinTypeName(name string) bool {
	switch name {
	case "bool", "string", "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
		"float32", "float64", "complex64", "complex128", "byte", "rune",
		"error", "any":
		return true
	}
	return false
}

func resCloseIsHTTPAlias(expr ast.Expr, aliases map[string]bool) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Obj == nil && aliases[id.Name]
}

// ---- per-file scan ----------------------------------------------------------

func resCloseScanAST(fset *token.FileSet, relPath string, file *ast.File, idx *resClosePkgIndex) []Finding {
	base := &resCloseFlow{
		fset:        fset,
		relPath:     relPath,
		idx:         idx,
		httpAliases: map[string]bool{},
		extAliases:  map[string]bool{},
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		switch path {
		case "net/http":
			switch alias {
			case ".":
				base.dotHTTP = true
			case "_":
			case "":
				base.httpAliases["http"] = true
			default:
				base.httpAliases[alias] = true
			}
		case "github.com/nwverse/persona/sdk/go/ext":
			switch alias {
			case ".":
				base.dotExt = true
			case "_":
			case "":
				base.extAliases["ext"] = true
			default:
				base.extAliases[alias] = true
			}
		}
	}
	// Do not skip a file that does not import net/http itself: it may call
	// Do on a client field whose type is declared in a sibling file of the
	// same package. The package index resolves those fields.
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
			flow.registerNamedResults(d.Type.Results)
			flow.walk(d.Body)
			flow.finalizeRoot()
			findings = append(findings, flow.findings...)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				flow := base.freshFlow()
				for _, value := range vs.Values {
					flow.walkBound(value)
				}
				for i, name := range vs.Names {
					if name.Name == "_" {
						continue
					}
					var rhs ast.Expr
					if i < len(vs.Values) {
						rhs = vs.Values[i]
					}
					origin := flow.originOf(rhs, i)
					if origin.kind == resCloseSymOther {
						info := resCloseClassifyType(vs.Type, flow.fileAliases())
						switch info.class {
						case resCloseClassClient:
							origin = resCloseSym{kind: resCloseSymClient}
						case resCloseClassResponse:
							origin = resCloseSym{kind: resCloseSymResponse}
						case resCloseClassStruct:
							origin = resCloseSym{kind: resCloseSymStruct, structName: info.structName}
						}
					}
					sym := flow.bindOrigin(origin, flow.callLine(rhs), name.Name)
					flow.define(name.Name, sym)
				}
				flow.finalizeRoot()
				findings = append(findings, flow.findings...)
			}
		}
	}
	return findings
}

func (f *resCloseFlow) freshFlow() *resCloseFlow {
	return &resCloseFlow{
		fset:        f.fset,
		relPath:     f.relPath,
		idx:         f.idx,
		httpAliases: f.httpAliases,
		dotHTTP:     f.dotHTTP,
		extAliases:  f.extAliases,
		dotExt:      f.dotExt,
		nextID:      1,
		scopes:      []map[string]*resCloseSym{map[string]*resCloseSym{}},
		values:      map[int]*resCloseValue{},
		reported:    map[int]bool{},
		named:       map[string]bool{},
		errResponse: map[string][]int{},
		suppressed:  map[int]bool{},
		executed:    true,
	}
}

func (f *resCloseFlow) fileAliases() map[string]bool {
	out := map[string]bool{}
	for a := range f.httpAliases {
		out[a] = true
	}
	if f.dotHTTP {
		out[".http"] = true
	}
	return out
}

// ---- scopes and values ------------------------------------------------------

func (f *resCloseFlow) pushScope() {
	f.scopes = append(f.scopes, map[string]*resCloseSym{})
}

func (f *resCloseFlow) popScope() {
	f.scopes = f.scopes[:len(f.scopes)-1]
}

func (f *resCloseFlow) resolve(name string) (*resCloseSym, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if sym, ok := f.scopes[i][name]; ok {
			return sym, true
		}
	}
	return nil, false
}

func (f *resCloseFlow) define(name string, sym resCloseSym) *resCloseSym {
	sym.id = f.nextID
	f.nextID++
	s := &sym
	f.scopes[len(f.scopes)-1][name] = s
	return s
}

func (f *resCloseFlow) assign(name string, sym resCloseSym) {
	if existing, ok := f.resolve(name); ok {
		if existing.kind == resCloseSymResponse {
			for _, id := range resCloseSymIDs(existing) {
				// Another live alias (for example alias := resp followed by
				// alias = nil) still owns the response id, so overwriting this
				// name must not finalize it. Only when no other symbol in the
				// current scope chain references the id is it truly replaced.
				if f.valueIDReferencedElsewhere(id, existing.id) {
					continue
				}
				f.finalizeValue(id)
			}
		}
		existing.kind = sym.kind
		existing.ids = append([]int(nil), sym.ids...)
		existing.structName = sym.structName
		return
	}
	f.define(name, sym)
}

// valueIDReferencedElsewhere reports whether a symbol other than excludeSymID
// still binds the given response value id in the current scope chain.
func (f *resCloseFlow) valueIDReferencedElsewhere(id, excludeSymID int) bool {
	for _, scope := range f.scopes {
		for _, sym := range scope {
			if sym.id == excludeSymID {
				continue
			}
			for _, other := range sym.ids {
				if other == id {
					return true
				}
			}
		}
	}
	return false
}

func (f *resCloseFlow) registerFieldList(fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		info := resCloseClassifyType(field.Type, f.fileAliases())
		kind := resCloseSymOther
		switch info.class {
		case resCloseClassClient:
			kind = resCloseSymClient
		case resCloseClassResponse:
			kind = resCloseSymResponse
		case resCloseClassStruct:
			kind = resCloseSymStruct
		}
		for _, name := range field.Names {
			if name.Name == "_" {
				continue
			}
			sym := f.define(name.Name, resCloseSym{kind: kind, structName: info.structName})
			// Parameters are owned by the caller: an unclosed response
			// parameter is not a leak in this function, but its value id is
			// tracked so close calls and returns resolve.
			if kind == resCloseSymResponse {
				sym.ids = []int{f.newValue(name.Name, 0, true, true)}
			}
		}
	}
}

func (f *resCloseFlow) registerNamedResults(fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		info := resCloseClassifyType(field.Type, f.fileAliases())
		kind := resCloseSymOther
		switch info.class {
		case resCloseClassClient:
			kind = resCloseSymClient
		case resCloseClassResponse:
			kind = resCloseSymResponse
		case resCloseClassStruct:
			kind = resCloseSymStruct
		}
		for _, name := range field.Names {
			if name.Name == "_" {
				continue
			}
			f.named[name.Name] = true
			sym := f.define(name.Name, resCloseSym{
				kind:       kind,
				structName: info.structName,
			})
			if info.class == resCloseClassResponse {
				sym.ids = []int{f.newValue(name.Name, 0, false, true)}
			}
		}
	}
}

func (f *resCloseFlow) newValue(name string, line int, unnamed, external bool) int {
	id := f.nextID
	f.nextID++
	f.values[id] = &resCloseValue{
		id: id, state: resCloseOpen, line: line, name: name,
		unnamed: unnamed, external: external,
	}
	return id
}

func (f *resCloseFlow) cloneValues() map[int]*resCloseValue {
	out := make(map[int]*resCloseValue, len(f.values))
	for id, v := range f.values {
		cp := *v
		out[id] = &cp
	}
	return out
}

func (f *resCloseFlow) cloneScopes() []map[string]*resCloseSym {
	out := make([]map[string]*resCloseSym, len(f.scopes))
	for i, s := range f.scopes {
		cp := make(map[string]*resCloseSym, len(s))
		for name, sym := range s {
			v := *sym
			v.ids = append([]int(nil), sym.ids...)
			cp[name] = &v
		}
		out[i] = cp
	}
	return out
}

func (f *resCloseFlow) cloneScopesOf(in []map[string]*resCloseSym) []map[string]*resCloseSym {
	out := make([]map[string]*resCloseSym, len(in))
	for i, s := range in {
		cp := make(map[string]*resCloseSym, len(s))
		for name, sym := range s {
			v := *sym
			v.ids = append([]int(nil), sym.ids...)
			cp[name] = &v
		}
		out[i] = cp
	}
	return out
}

func (f *resCloseFlow) cloneSuppressed() map[int]bool {
	out := make(map[int]bool, len(f.suppressed))
	for id := range f.suppressed {
		out[id] = true
	}
	return out
}

func (f *resCloseFlow) cloneErrResponse() map[string][]int {
	return resCloseCloneErrResponse(f.errResponse)
}

func resCloseCloneErrResponse(in map[string][]int) map[string][]int {
	out := make(map[string][]int, len(in))
	for name, ids := range in {
		out[name] = append([]int(nil), ids...)
	}
	return out
}

func (f *resCloseFlow) mergeErrResponse(branches ...map[string][]int) {
	for _, branch := range branches {
		for name, ids := range branch {
			f.errResponse[name] = resCloseUnionIDs(f.errResponse[name], ids)
		}
	}
}

func (f *resCloseFlow) cloneValuesOf(in map[int]*resCloseValue) map[int]*resCloseValue {
	out := make(map[int]*resCloseValue, len(in))
	for id, v := range in {
		cp := *v
		out[id] = &cp
	}
	return out
}

// mergeValues joins branch states. Worst path wins: a value still open on any
// path remains open. Values created only inside a branch are unioned in so
// leaks on that path are not lost.
func (f *resCloseFlow) mergeValues(branches ...map[int]*resCloseValue) {
	for _, b := range branches {
		for id, bv := range b {
			cur, ok := f.values[id]
			if !ok {
				cp := *bv
				f.values[id] = &cp
				continue
			}
			if bv.state == resCloseOpen || cur.state == resCloseOpen {
				cur.state = resCloseOpen
				continue
			}
			if bv.state == resCloseClosed || cur.state == resCloseClosed {
				cur.state = resCloseClosed
				continue
			}
			cur.state = resCloseTransferred
		}
	}
}

// mergeOuterScopes folds outer-symbol mutations from branch scopes back.
// Symbols declared inside a branch are dropped.
func (f *resCloseFlow) mergeOuterScopes(pre []map[string]*resCloseSym, branches ...[]map[string]*resCloseSym) {
	ids := map[int]bool{}
	for _, scope := range pre {
		for _, sym := range scope {
			ids[sym.id] = true
		}
	}
	for id := range ids {
		var merged *resCloseSym
		for _, br := range branches {
			if sym, ok := resCloseFindSym(br, id); ok {
				cp := *sym
				cp.ids = append([]int(nil), sym.ids...)
				if merged == nil {
					merged = &cp
				} else if cp.kind == resCloseSymResponse || cp.kind == resCloseSymClient {
					merged.kind = cp.kind
					merged.ids = resCloseUnionIDs(merged.ids, cp.ids)
					merged.structName = cp.structName
				}
			}
		}
		if merged == nil {
			continue
		}
		for _, scope := range f.scopes {
			for _, sym := range scope {
				if sym.id == id {
					sym.kind = merged.kind
					sym.ids = append([]int(nil), merged.ids...)
					sym.structName = merged.structName
				}
			}
		}
	}
}

func resCloseFindSym(scopes []map[string]*resCloseSym, id int) (*resCloseSym, bool) {
	for i := len(scopes) - 1; i >= 0; i-- {
		for _, sym := range scopes[i] {
			if sym.id == id {
				return sym, true
			}
		}
	}
	return nil, false
}

// ---- AST traversal ----------------------------------------------------------

func (f *resCloseFlow) walk(n ast.Node) {
	if n == nil {
		return
	}
	ast.Inspect(n, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.BlockStmt:
			f.walkBlock(x)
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
		case *ast.SelectStmt:
			f.walkSelect(x)
			return false
		case *ast.AssignStmt:
			f.handleAssign(x)
			return false
		case *ast.DeclStmt:
			f.handleDecl(x.Decl)
			return false
		case *ast.FuncLit:
			// A literal reached here is not known to execute: it may be
			// stored, passed as a callback or never called.
			f.scanFuncLit(x, false, nil)
			return false
		case *ast.GoStmt:
			if lit, ok := resCloseUnparen(x.Call.Fun).(*ast.FuncLit); ok {
				for _, arg := range x.Call.Args {
					f.walkBound(arg)
				}
				f.scanFuncLit(lit, true, x.Call.Args)
				return false
			}
			f.walk(x.Call)
			return false
		case *ast.DeferStmt:
			f.handleDefer(x)
			return false
		case *ast.ReturnStmt:
			f.handleReturn(x)
			return false
		case *ast.ExprStmt:
			f.checkExprStmt(x.X)
			return false
		case *ast.CallExpr:
			// Immediately invoked function expression: the body runs now, so
			// its close effect is valid for the outer response.
			if lit, ok := resCloseUnparen(x.Fun).(*ast.FuncLit); ok {
				for _, arg := range x.Args {
					f.walkBound(arg)
				}
				f.scanFuncLit(lit, true, x.Args)
				return false
			}
			f.checkCall(x, false)
		}
		return true
	})
}

// walkBound walks an RHS/return expression whose top-level producer result
// is bound, so the producer is not reported as discarded. Close calls inside
// are still recognized.
func (f *resCloseFlow) walkBound(n ast.Node) {
	f.boundDepth++
	f.walk(n)
	f.boundDepth--
}

func (f *resCloseFlow) walkBlock(block *ast.BlockStmt) {
	f.pushScope()
	for _, stmt := range block.List {
		f.walk(stmt)
	}
	f.popScope()
}

func (f *resCloseFlow) walkIf(stmt *ast.IfStmt) {
	preScopes := f.cloneScopes()

	f.pushScope()
	if stmt.Init != nil {
		f.walk(stmt.Init)
	}
	if stmt.Cond != nil {
		f.walk(stmt.Cond)
	}
	initScopes := f.cloneScopes()
	initValues := f.cloneValues()
	initSuppressed := f.cloneSuppressed()
	initErrResponse := f.cloneErrResponse()

	f.scopes = f.cloneScopesOf(initScopes)
	f.values = f.cloneValuesOf(initValues)
	f.suppressed = f.cloneSuppressed()
	f.errResponse = resCloseCloneErrResponse(initErrResponse)
	f.markTransportErrorGuard(stmt.Cond)
	if stmt.Body != nil {
		f.walk(stmt.Body)
	}
	thenScopes := f.cloneScopes()
	thenValues := f.cloneValues()
	thenErrResponse := f.cloneErrResponse()

	f.scopes = f.cloneScopesOf(initScopes)
	f.values = f.cloneValuesOf(initValues)
	f.suppressed = initSuppressed
	f.errResponse = resCloseCloneErrResponse(initErrResponse)
	if stmt.Else != nil {
		f.walk(stmt.Else)
	}
	elseScopes := f.cloneScopes()
	elseValues := f.cloneValues()
	elseErrResponse := f.cloneErrResponse()
	f.suppressed = initSuppressed
	f.errResponse = resCloseCloneErrResponse(initErrResponse)

	f.popScope()
	// Only the arm exit states are reachable after the if. With no else the
	// implicit fallthrough exit is the init state. Joining those exits (not
	// the pre-if state, which is merely the common starting point) avoids
	// reporting a body closed on every arm.
	exits := []map[int]*resCloseValue{thenValues}
	if stmt.Else != nil {
		exits = append(exits, elseValues)
	} else {
		exits = append(exits, initValues)
	}
	f.values = map[int]*resCloseValue{}
	f.mergeValues(exits...)
	f.errResponse = resCloseCloneErrResponse(initErrResponse)
	f.mergeErrResponse(thenErrResponse, elseErrResponse)
	f.scopes = preScopes
	f.mergeOuterScopes(preScopes, thenScopes, elseScopes)
}

func (f *resCloseFlow) walkFor(stmt *ast.ForStmt) {
	preScopes := f.cloneScopes()
	preValues := f.cloneValues()

	f.pushScope()
	if stmt.Init != nil {
		f.walk(stmt.Init)
	}
	if stmt.Cond != nil {
		f.walk(stmt.Cond)
	}
	initScopes := f.cloneScopes()
	initValues := f.cloneValues()

	f.scopes = f.cloneScopesOf(initScopes)
	f.values = f.cloneValuesOf(initValues)
	if stmt.Body != nil {
		f.walk(stmt.Body)
	}
	if stmt.Post != nil {
		f.walk(stmt.Post)
	}
	bodyScopes := f.cloneScopes()
	bodyValues := f.cloneValues()

	f.popScope()
	f.values = f.cloneValuesOf(preValues)
	// Loop may execute zero times: init state is also an exit path.
	f.mergeValues(initValues, bodyValues)
	f.scopes = preScopes
	f.mergeOuterScopes(preScopes, initScopes, bodyScopes)
}

func (f *resCloseFlow) walkRange(stmt *ast.RangeStmt) {
	preScopes := f.cloneScopes()
	preValues := f.cloneValues()

	f.pushScope()
	f.walk(stmt.X)
	f.defineRangeVar(stmt.Key)
	f.defineRangeVar(stmt.Value)
	if stmt.Body != nil {
		f.walk(stmt.Body)
	}
	bodyScopes := f.cloneScopes()
	bodyValues := f.cloneValues()
	f.popScope()

	f.values = f.cloneValuesOf(preValues)
	f.mergeValues(preValues, bodyValues)
	f.scopes = preScopes
	f.mergeOuterScopes(preScopes, bodyScopes)
}

func (f *resCloseFlow) defineRangeVar(expr ast.Expr) {
	if ident, ok := expr.(*ast.Ident); ok && ident.Name != "_" {
		f.define(ident.Name, resCloseSym{kind: resCloseSymOther})
	}
}

func (f *resCloseFlow) walkSwitch(stmt *ast.SwitchStmt) {
	outerScopes := f.cloneScopes()

	f.pushScope()
	if stmt.Init != nil {
		f.walk(stmt.Init)
	}
	if stmt.Tag != nil {
		f.walk(stmt.Tag)
	}
	commonScopes := f.cloneScopes()
	commonValues := f.cloneValues()
	clauses := resCloseCaseClauses(stmt.Body)

	exitValues, exitScopes := f.walkClauses(commonScopes, commonValues, clauses)
	if !resCloseHasDefault(clauses) {
		exitValues = append(exitValues, commonValues)
		exitScopes = append(exitScopes, commonScopes)
	}

	f.popScope()
	f.values = map[int]*resCloseValue{}
	f.mergeValues(exitValues...)
	mergedScopes := f.cloneScopesOf(outerScopes)
	for _, scopes := range exitScopes {
		mergedScopes = resCloseMergeScopeList(mergedScopes, outerScopes, scopes)
	}
	f.scopes = mergedScopes
}

func (f *resCloseFlow) walkTypeSwitch(stmt *ast.TypeSwitchStmt) {
	outerScopes := f.cloneScopes()

	f.pushScope()
	if stmt.Init != nil {
		f.walk(stmt.Init)
	}
	if stmt.Assign != nil {
		f.walk(stmt.Assign)
	}
	commonScopes := f.cloneScopes()
	commonValues := f.cloneValues()
	clauses := resCloseCaseClauses(stmt.Body)

	exitValues, exitScopes := f.walkClauses(commonScopes, commonValues, clauses)
	if !resCloseHasDefault(clauses) {
		exitValues = append(exitValues, commonValues)
		exitScopes = append(exitScopes, commonScopes)
	}

	f.popScope()
	f.values = map[int]*resCloseValue{}
	f.mergeValues(exitValues...)
	mergedScopes := f.cloneScopesOf(outerScopes)
	for _, scopes := range exitScopes {
		mergedScopes = resCloseMergeScopeList(mergedScopes, outerScopes, scopes)
	}
	f.scopes = mergedScopes
}

func (f *resCloseFlow) walkClauses(commonScopes []map[string]*resCloseSym, commonValues map[int]*resCloseValue, clauses []*ast.CaseClause) ([]map[int]*resCloseValue, [][]map[string]*resCloseSym) {
	var exitValues []map[int]*resCloseValue
	var exitScopes [][]map[string]*resCloseSym
	var carriedValues map[int]*resCloseValue
	var carriedScopes []map[string]*resCloseSym
	prevFallthrough := false

	for _, clause := range clauses {
		f.scopes = f.cloneScopesOf(commonScopes)
		f.values = f.cloneValuesOf(commonValues)
		for _, expr := range clause.List {
			f.walk(expr)
		}
		if prevFallthrough {
			f.values = f.cloneValuesOf(commonValues)
			f.mergeValues(carriedValues)
			f.scopes = resCloseMergeScopeList(f.cloneScopesOf(commonScopes), commonScopes, carriedScopes)
		}

		f.pushScope()
		for _, stmt := range clause.Body {
			f.walk(stmt)
		}
		endValues := f.cloneValues()
		endScopes := f.cloneScopes()
		f.popScope()

		if resCloseTerminator(clause.Body) == token.FALLTHROUGH {
			carriedValues = endValues
			carriedScopes = endScopes
			prevFallthrough = true
			continue
		}
		prevFallthrough = false
		exitValues = append(exitValues, endValues)
		exitScopes = append(exitScopes, endScopes)
	}
	return exitValues, exitScopes
}

func resCloseCaseClauses(body *ast.BlockStmt) []*ast.CaseClause {
	if body == nil {
		return nil
	}
	var out []*ast.CaseClause
	for _, stmt := range body.List {
		if clause, ok := stmt.(*ast.CaseClause); ok {
			out = append(out, clause)
		}
	}
	return out
}

func resCloseHasDefault(clauses []*ast.CaseClause) bool {
	for _, clause := range clauses {
		if clause.List == nil {
			return true
		}
	}
	return false
}

func resCloseTerminator(body []ast.Stmt) token.Token {
	for i := len(body) - 1; i >= 0; i-- {
		stmt := body[i]
		if _, ok := stmt.(*ast.EmptyStmt); ok {
			continue
		}
		if labeled, ok := stmt.(*ast.LabeledStmt); ok {
			stmt = labeled.Stmt
		}
		if branch, ok := stmt.(*ast.BranchStmt); ok {
			return branch.Tok
		}
		return token.ILLEGAL
	}
	return token.ILLEGAL
}

// resCloseMergeScopeList folds one branch scope chain's outer-symbol state
// into merged. Only symbols present in common (the switch/select outer scope)
// are updated; branch-local symbols are dropped.
func resCloseMergeScopeList(merged []map[string]*resCloseSym, common []map[string]*resCloseSym, branch []map[string]*resCloseSym) []map[string]*resCloseSym {
	ids := map[int]bool{}
	for _, scope := range common {
		for _, sym := range scope {
			ids[sym.id] = true
		}
	}
	for id := range ids {
		cur, curOK := resCloseFindSym(merged, id)
		br, brOK := resCloseFindSym(branch, id)
		if !brOK || !curOK {
			continue
		}
		if br.kind == resCloseSymResponse || br.kind == resCloseSymClient {
			cur.kind = br.kind
			cur.ids = resCloseUnionIDs(cur.ids, br.ids)
			cur.structName = br.structName
		}
	}
	return merged
}

func (f *resCloseFlow) walkSelect(stmt *ast.SelectStmt) {
	commonScopes := f.cloneScopes()
	commonValues := f.cloneValues()

	var exitValues []map[int]*resCloseValue
	var exitScopes [][]map[string]*resCloseSym
	for _, comm := range stmt.Body.List {
		clause, ok := comm.(*ast.CommClause)
		if !ok {
			continue
		}
		f.scopes = f.cloneScopesOf(commonScopes)
		f.values = f.cloneValuesOf(commonValues)
		f.pushScope()
		if clause.Comm != nil {
			f.walk(clause.Comm)
		}
		for _, s := range clause.Body {
			f.walk(s)
		}
		exitValues = append(exitValues, f.cloneValues())
		exitScopes = append(exitScopes, f.cloneScopes())
		f.popScope()
	}
	f.values = map[int]*resCloseValue{}
	f.mergeValues(exitValues...)
	merged := f.cloneScopesOf(commonScopes)
	for _, scopes := range exitScopes {
		merged = resCloseMergeScopeList(merged, commonScopes, scopes)
	}
	f.scopes = merged
}

// ---- assignments and declarations -----------------------------------------

func (f *resCloseFlow) handleAssign(stmt *ast.AssignStmt) {
	// RHS calls are evaluated against pre-assignment state; producer reports
	// are suppressed because the top-level result is bound.
	for _, rhs := range stmt.Rhs {
		f.walkBound(rhs)
	}
	for _, lhs := range stmt.Lhs {
		f.walk(lhs)
	}

	for i, lhs := range stmt.Lhs {
		rhs := ast.Expr(nil)
		switch {
		case len(stmt.Rhs) == len(stmt.Lhs) && i < len(stmt.Rhs):
			rhs = stmt.Rhs[i]
		case len(stmt.Rhs) == 1:
			// Multi-return call such as resp, err := client.Do(req).
			rhs = stmt.Rhs[0]
		}
		switch left := lhs.(type) {
		case *ast.Ident:
			if left.Name == "_" {
				// Only a producer result discarded at its own result index
				// (for example `_, err := client.Do(req)`) is a leak. A blank
				// at the error position (`resp, _ := client.Do(req)`) or an
				// assignment of an existing response (`_ = resp`) is not.
				if call, ok := resCloseUnparen(rhs).(*ast.CallExpr); ok &&
					f.isHTTPProducer(call) &&
					f.originOf(rhs, i).kind == resCloseSymResponse {
					line := f.fset.Position(call.Pos()).Line
					f.newValue("_", line, true, false)
					f.addFinding(line, "response from "+f.producerLabelCall(call)+" is discarded with the blank identifier and cannot be closed")
				}
				continue
			}
			origin := f.originOf(rhs, i)
			sym := f.bindOrigin(origin, f.callLine(rhs), left.Name)
			if stmt.Tok == token.DEFINE {
				f.define(left.Name, sym)
			} else {
				f.assign(left.Name, sym)
			}
		case *ast.SelectorExpr:
			f.handleSelectorAssign(left, rhs, i)
		}
		f.recordHTTPErrorResult(stmt)
	}
}

func (f *resCloseFlow) recordHTTPErrorResult(stmt *ast.AssignStmt) {
	if len(stmt.Rhs) == 1 && len(stmt.Lhs) >= 2 {
		call, ok := resCloseUnparen(stmt.Rhs[0]).(*ast.CallExpr)
		if ok && f.originOf(call, 0).kind == resCloseSymResponse {
			respName, respOK := stmt.Lhs[0].(*ast.Ident)
			errName, errOK := stmt.Lhs[1].(*ast.Ident)
			if respOK && errOK && errName.Name != "_" {
				if sym, found := f.resolve(respName.Name); found && sym.kind == resCloseSymResponse {
					ids := resCloseSymIDs(sym)
					if len(ids) > 0 {
						f.errResponse[errName.Name] = resCloseUnionIDs(f.errResponse[errName.Name], ids)
						return
					}
				}
			}
		}
	}

	// Reassigning the error name to a non-response-producing value breaks the
	// association with the earlier response.
	for i, lhs := range stmt.Lhs {
		name, ok := lhs.(*ast.Ident)
		if !ok {
			continue
		}
		if _, tracked := f.errResponse[name.Name]; !tracked {
			continue
		}
		if i < len(stmt.Rhs) {
			if rhs, ok := resCloseUnparen(stmt.Rhs[i]).(*ast.Ident); ok && rhs.Name == name.Name {
				continue
			}
		}
		delete(f.errResponse, name.Name)
	}
}

// markTransportErrorGuard suppresses response ids paired with a non-nil error
// on the guard's then-branch. A transport error has no valid response body to
// close, even though the analyzer tracks the response result. The comparison
// may be one conjunct of an AND condition or an errors.Is check.
func (f *resCloseFlow) markTransportErrorGuard(cond ast.Expr) {
	switch e := resCloseUnparen(cond).(type) {
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND:
			f.markTransportErrorGuard(e.X)
			f.markTransportErrorGuard(e.Y)
		case token.NEQ:
			f.markErrorComparison(e)
		}
	case *ast.CallExpr:
		f.markErrorIsCall(e)
	}
}

func (f *resCloseFlow) markErrorIsCall(call *ast.CallExpr) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Is" || len(call.Args) < 1 {
		return
	}
	id, ok := resCloseUnparen(call.Args[0]).(*ast.Ident)
	if !ok {
		return
	}
	for _, respID := range f.errResponse[id.Name] {
		f.suppressed[respID] = true
	}
}

func (f *resCloseFlow) markErrorComparison(bin *ast.BinaryExpr) {
	x, xOK := resCloseUnparen(bin.X).(*ast.Ident)
	y, yOK := resCloseUnparen(bin.Y).(*ast.Ident)
	if !xOK || !yOK {
		return
	}
	var errName string
	switch {
	case x.Name != "nil" && y.Name == "nil":
		errName = x.Name
	case x.Name == "nil" && y.Name != "nil":
		errName = y.Name
	default:
		return
	}
	for _, respID := range f.errResponse[errName] {
		f.suppressed[respID] = true
	}
}

func (f *resCloseFlow) handleDecl(decl ast.Decl) {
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
			f.walkBound(value)
		}
		info := resCloseClassifyType(vs.Type, f.fileAliases())
		for i, name := range vs.Names {
			if name.Name == "_" {
				continue
			}
			var rhs ast.Expr
			if i < len(vs.Values) {
				rhs = vs.Values[i]
			}
			origin := f.originOf(rhs, i)
			if origin.kind == resCloseSymOther && rhs == nil && info.class != resCloseClassOther {
				// Typed declaration without an initializer: no value yet.
				sym := f.symFromInfo(info)
				f.define(name.Name, sym)
				continue
			}
			if origin.kind == resCloseSymOther {
				switch info.class {
				case resCloseClassClient:
					origin = resCloseSym{kind: resCloseSymClient}
				case resCloseClassResponse:
					origin = resCloseSym{kind: resCloseSymResponse}
				case resCloseClassStruct:
					origin = resCloseSym{kind: resCloseSymStruct, structName: info.structName}
				}
			}
			sym := f.bindOrigin(origin, f.callLine(rhs), name.Name)
			f.define(name.Name, sym)
		}
	}
}

func (f *resCloseFlow) handleSelectorAssign(sel *ast.SelectorExpr, rhs ast.Expr, idx int) {
	if sel.Sel.Name != "Body" {
		return
	}
	base, ok := resCloseUnparen(sel.X).(*ast.Ident)
	if !ok {
		return
	}
	sym, found := f.resolve(base.Name)
	if !found || sym.kind != resCloseSymResponse {
		return
	}
	targetIDs := resCloseSymIDs(sym)

	// http.MaxBytesReader wraps the same underlying Body and its Close
	// forwards to it, so replacing resp.Body with that wrapper does not leak
	// the original response. Only the exact wrapper over this response is
	// exempt; non-forwarding wrappers such as io.NopCloser still count as an
	// overwrite and are reported.
	if call, ok := resCloseUnparen(rhs).(*ast.CallExpr); ok && f.isMaxBytesReaderCall(call) && len(call.Args) >= 2 {
		if wrapped := f.bodyValueIDs(call.Args[1]); resCloseIDsOverlap(wrapped, targetIDs) {
			return
		}
	}

	for _, id := range targetIDs {
		if cur := f.values[id]; cur != nil && cur.state == resCloseOpen {
			f.finalizeValue(id)
		}
	}
}

// isMaxBytesReaderCall recognizes net/http.MaxBytesReader under the file's
// import alias or a dot import.
func (f *resCloseFlow) isMaxBytesReaderCall(call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return f.isHTTPPkg(fun.X) && fun.Sel.Name == "MaxBytesReader"
	case *ast.Ident:
		return f.dotHTTP && fun.Name == "MaxBytesReader"
	}
	return false
}

// resCloseIDsOverlap reports whether two response-id sets share any id.
func resCloseIDsOverlap(a, b []int) bool {
	seen := map[int]bool{}
	for _, id := range a {
		seen[id] = true
	}
	for _, id := range b {
		if seen[id] {
			return true
		}
	}
	return false
}

// bindOrigin turns a call/expression origin into a concrete symbol. A truly
// new HTTP producer (no existing value id) creates a fresh response value;
// referencing an existing response alias (for example r2 := resp or out = resp)
// shares the original value id so closing through either name affects the same
// response lifecycle.
func (f *resCloseFlow) bindOrigin(origin resCloseSym, line int, name string) resCloseSym {
	if origin.kind == resCloseSymResponse && len(origin.ids) == 0 {
		origin.ids = []int{f.newValue(name, line, false, false)}
	}
	return origin
}

func (f *resCloseFlow) callLine(expr ast.Expr) int {
	if call, ok := resCloseUnparen(expr).(*ast.CallExpr); ok {
		return f.fset.Position(call.Pos()).Line
	}
	return 0
}

func (f *resCloseFlow) producerLabel(expr ast.Expr) string {
	call, ok := resCloseUnparen(expr).(*ast.CallExpr)
	if !ok {
		return "HTTP call"
	}
	return f.producerLabelCall(call)
}

// originOf derives the symbol role of an RHS expression at multi-return index
// idx.
func (f *resCloseFlow) originOf(expr ast.Expr, idx int) resCloseSym {
	if expr == nil {
		return resCloseSym{kind: resCloseSymOther}
	}
	expr = resCloseUnparen(expr)
	switch e := expr.(type) {
	case *ast.Ident:
		if sym, ok := f.resolve(e.Name); ok {
			return *sym
		}
	case *ast.SelectorExpr:
		if e.Sel.Name == "Body" {
			if ids := f.bodyValueIDs(e); len(ids) > 0 {
				return resCloseSym{kind: resCloseSymBody, ids: ids}
			}
		}
		if info, ok := f.selectorFieldInfo(e); ok {
			return f.symFromInfo(info)
		}
	case *ast.CallExpr:
		return f.callOrigin(e, idx)
	case *ast.CompositeLit:
		return f.symFromInfo(resCloseClassifyType(e.Type, f.fileAliases()))
	case *ast.StarExpr:
		// Pointer dereference, e.g. direct := *client.
		return f.originOf(e.X, idx)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return f.originOf(e.X, idx)
		}
	}
	return resCloseSym{kind: resCloseSymOther}
}

func (f *resCloseFlow) symFromInfo(info resCloseFieldInfo) resCloseSym {
	switch info.class {
	case resCloseClassClient:
		return resCloseSym{kind: resCloseSymClient}
	case resCloseClassResponse:
		return resCloseSym{kind: resCloseSymResponse}
	case resCloseClassStruct:
		return resCloseSym{kind: resCloseSymStruct, structName: info.structName}
	}
	return resCloseSym{kind: resCloseSymOther}
}

func (f *resCloseFlow) callOrigin(call *ast.CallExpr, idx int) resCloseSym {
	if idx == 0 {
		if f.isHTTPProducer(call) {
			return resCloseSym{kind: resCloseSymResponse}
		}
		if f.isHTTPClientConstructor(call) {
			return resCloseSym{kind: resCloseSymClient}
		}
		if info, ok := f.calleeResultInfo(call); ok {
			return f.symFromInfo(info)
		}
	}
	return resCloseSym{kind: resCloseSymOther}
}

func (f *resCloseFlow) isHTTPClientConstructor(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if f.isHTTPPkg(sel.X) && sel.Sel.Name == "NewClient" {
		return true
	}
	if f.isExtPkg(sel.X) {
		switch sel.Sel.Name {
		case "NewSafeHTTPClient", "CloneNoRedirectClient":
			return true
		}
	}
	return false
}

// selectorFieldInfo resolves a struct field selector (c.http, c.api.x).
func (f *resCloseFlow) selectorFieldInfo(sel *ast.SelectorExpr) (resCloseFieldInfo, bool) {
	_, structName, ok := f.receiverStructName(sel.X)
	if !ok {
		return resCloseFieldInfo{}, false
	}
	fields := f.idx.structs[structName]
	if fields == nil {
		return resCloseFieldInfo{}, false
	}
	info, exists := fields[sel.Sel.Name]
	return info, exists
}

// receiverStructName resolves the struct type name of a receiver expression,
// following local variables, parameters, nested fields and calls.
func (f *resCloseFlow) receiverStructName(expr ast.Expr) (string, string, bool) {
	expr = resCloseUnparen(expr)
	switch e := expr.(type) {
	case *ast.Ident:
		sym, found := f.resolve(e.Name)
		if !found || sym.kind != resCloseSymStruct || sym.structName == "" {
			return "", "", false
		}
		return e.Name, sym.structName, true
	case *ast.SelectorExpr:
		if _, parentStruct, pok := f.receiverStructName(e.X); pok {
			if info, exists := f.idx.structs[parentStruct][e.Sel.Name]; exists &&
				info.class == resCloseClassStruct && info.structName != "" {
				return e.Sel.Name, info.structName, true
			}
		}
	case *ast.CallExpr:
		if info, found := f.calleeResultInfo(e); found && info.class == resCloseClassStruct {
			return "", info.structName, true
		}
	case *ast.StarExpr:
		return f.receiverStructName(e.X)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return f.receiverStructName(e.X)
		}
	}
	return "", "", false
}

func (f *resCloseFlow) calleeResultInfo(call *ast.CallExpr) (resCloseFieldInfo, bool) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if _, structName, ok := f.receiverStructName(fun.X); ok && structName != "" {
			if info, exists := f.idx.methods[structName+"."+fun.Sel.Name]; exists {
				return info, true
			}
		}
	case *ast.Ident:
		// The parser may resolve a same-package function to an Obj with Kind
		// Fun; a variable/type of the same name must not be treated as that
		// function.
		if fun.Obj == nil || fun.Obj.Kind == ast.Fun {
			if info, exists := f.idx.funcs[fun.Name]; exists {
				return info, true
			}
		}
	}
	return resCloseFieldInfo{}, false
}

// ownerKey resolves a call to its indexed closing-helper key, if any.
func (f *resCloseFlow) ownerKey(call *ast.CallExpr) (string, bool) {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if fun.Obj == nil || fun.Obj.Kind == ast.Fun {
			if _, ok := f.idx.owners[fun.Name]; ok {
				return fun.Name, true
			}
		}
	case *ast.SelectorExpr:
		if _, structName, ok := f.receiverStructName(fun.X); ok && structName != "" {
			key := structName + "." + fun.Sel.Name
			if _, ok := f.idx.owners[key]; ok {
				return key, true
			}
		}
	}
	return "", false
}

func (f *resCloseFlow) isHTTPPkg(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Obj == nil && f.httpAliases[id.Name]
}

func (f *resCloseFlow) isExtPkg(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Obj == nil && f.extAliases[id.Name]
}

func (f *resCloseFlow) isHTTPProducer(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if ok && f.isHTTPPkg(sel.X) {
		switch sel.Sel.Name {
		case "Get", "Head", "Post", "PostForm":
			return true
		}
	}
	if ok && sel.Sel.Name == "Do" && f.isHTTPClientExpr(sel.X) {
		return true
	}
	if id, ok := call.Fun.(*ast.Ident); ok && id.Obj == nil && f.dotHTTP {
		switch id.Name {
		case "Get", "Head", "Post", "PostForm":
			return true
		}
	}
	return false
}

func (f *resCloseFlow) producerLabelCall(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if f.isHTTPPkg(fun.X) {
			return "http." + fun.Sel.Name
		}
		if fun.Sel.Name == "Do" {
			return "client.Do"
		}
	case *ast.Ident:
		if f.dotHTTP {
			return "http." + fun.Name
		}
	}
	return "HTTP response call"
}

// isHTTPClientExpr decides whether an expression statically denotes an
// *http.Client: http.DefaultClient, a tracked client symbol, a client-typed
// struct field (possibly through nested fields or a client-returning method),
// a client constructor call or a composite literal.
func (f *resCloseFlow) isHTTPClientExpr(expr ast.Expr) bool {
	expr = resCloseUnparen(expr)
	switch e := expr.(type) {
	case *ast.SelectorExpr:
		if f.isHTTPPkg(e.X) && e.Sel.Name == "DefaultClient" {
			return true
		}
		if _, structName, ok := f.receiverStructName(e.X); ok {
			if info, exists := f.idx.structs[structName][e.Sel.Name]; exists &&
				info.class == resCloseClassClient {
				return true
			}
		}
	case *ast.Ident:
		if sym, found := f.resolve(e.Name); found && sym.kind == resCloseSymClient {
			return true
		}
	case *ast.CallExpr:
		if f.isHTTPClientConstructor(e) {
			return true
		}
		if info, ok := f.calleeResultInfo(e); ok && info.class == resCloseClassClient {
			return true
		}
	case *ast.CompositeLit:
		if resCloseClassifyType(e.Type, f.fileAliases()).class == resCloseClassClient {
			return true
		}
	case *ast.StarExpr:
		return f.isHTTPClientExpr(e.X)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return f.isHTTPClientExpr(e.X)
		}
	}
	return false
}

func (f *resCloseFlow) bodyValueIDs(expr ast.Expr) []int {
	sel, ok := resCloseUnparen(expr).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Body" {
		return nil
	}
	base, ok := resCloseUnparen(sel.X).(*ast.Ident)
	if !ok {
		return nil
	}
	sym, found := f.resolve(base.Name)
	if !found {
		return nil
	}
	if sym.kind == resCloseSymBody || sym.kind == resCloseSymResponse {
		return resCloseSymIDs(sym)
	}
	return nil
}

func (f *resCloseFlow) checkExprStmt(expr ast.Expr) {
	call, ok := resCloseUnparen(expr).(*ast.CallExpr)
	if !ok {
		return
	}
	if lit, ok := resCloseUnparen(call.Fun).(*ast.FuncLit); ok {
		for _, arg := range call.Args {
			f.walkBound(arg)
		}
		f.scanFuncLit(lit, true, call.Args)
		return
	}
	f.checkCall(call, false)
}

// checkCall recognizes close calls, ownership transfers to closing helpers,
// and discarded producer calls in expression position.
func (f *resCloseFlow) checkCall(call *ast.CallExpr, bound bool) {
	for _, id := range f.closeTargetValueIDs(call) {
		f.markClosed(id)
	}
	f.checkOwnership(call)
	if !bound && f.boundDepth == 0 && f.isHTTPProducer(call) {
		f.addFinding(f.fset.Position(call.Pos()).Line,
			"response from "+f.producerLabelCall(call)+" is discarded without closing Body")
	}
}

// checkOwnership marks response arguments transferred when the callee is a
// function/method statically proven to close that parameter's Body.
func (f *resCloseFlow) checkOwnership(call *ast.CallExpr) {
	key, ok := f.ownerKey(call)
	if !ok {
		return
	}
	owner := f.idx.owners[key]
	if owner == nil {
		return
	}
	for i, arg := range call.Args {
		if !owner.params[i] {
			continue
		}
		origin := f.originOf(arg, i)
		for _, id := range resCloseSymIDs(&origin) {
			f.markTransferred(id)
		}
	}
}

// closeTargetValueIDs resolves resp.Body.Close() and bodyAlias.Close() to all
// response value ids the receiver may denote after a branch merge.
func (f *resCloseFlow) closeTargetValueIDs(call *ast.CallExpr) []int {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Close" {
		return nil
	}
	recv := resCloseUnparen(sel.X)
	if ids := f.bodyValueIDs(recv); len(ids) > 0 {
		return ids
	}
	if ident, ok := recv.(*ast.Ident); ok {
		if sym, found := f.resolve(ident.Name); found && sym.kind == resCloseSymBody {
			return resCloseSymIDs(sym)
		}
	}
	return nil
}

func (f *resCloseFlow) markClosed(id int) {
	if v := f.values[id]; v != nil && v.state == resCloseOpen {
		v.state = resCloseClosed
	}
}

func (f *resCloseFlow) markTransferred(id int) {
	if v := f.values[id]; v != nil && v.state == resCloseOpen {
		v.state = resCloseTransferred
	}
}

func (f *resCloseFlow) finalizeValue(id int) {
	if f.reported[id] {
		return
	}
	v := f.values[id]
	if v == nil || v.external || v.unnamed {
		return
	}
	if v.state == resCloseOpen {
		f.reported[id] = true
		f.addFinding(v.line, "response body of "+f.valueLabel(v)+" is reassigned/overwritten without being closed")
	}
}

func (f *resCloseFlow) valueLabel(v *resCloseValue) string {
	if v.name != "" {
		return v.name
	}
	return "the HTTP response"
}

// handleDefer recognizes both defer resp.Body.Close() and defer func(){ ... }().
func (f *resCloseFlow) handleDefer(stmt *ast.DeferStmt) {
	if stmt.Call == nil {
		return
	}
	if lit, ok := resCloseUnparen(stmt.Call.Fun).(*ast.FuncLit); ok {
		// The deferred literal runs when the enclosing function returns.
		for _, arg := range stmt.Call.Args {
			f.walkBound(arg)
		}
		f.scanFuncLit(lit, true, stmt.Call.Args)
		return
	}
	for _, id := range f.closeTargetValueIDs(stmt.Call) {
		f.markClosed(id)
	}
	if len(f.closeTargetValueIDs(stmt.Call)) > 0 {
		return
	}
	f.walk(stmt.Call)
}

func (f *resCloseFlow) handleReturn(stmt *ast.ReturnStmt) {
	for i, res := range stmt.Results {
		f.walkBound(res)
		origin := f.originOf(res, i)
		for _, id := range resCloseSymIDs(&origin) {
			f.markTransferred(id)
		}
	}
	if len(stmt.Results) == 0 {
		// Bare return: named result variables carry the response.
		for name := range f.named {
			if sym, found := f.resolve(name); found && sym.kind == resCloseSymResponse {
				for _, id := range resCloseSymIDs(sym) {
					f.markTransferred(id)
				}
			}
		}
	}
	f.reportOpenResponsesOnReturn(stmt.Pos())
}

func (f *resCloseFlow) reportOpenResponsesOnReturn(pos token.Pos) {
	if !f.executed {
		return
	}
	line := f.fset.Position(pos).Line
	for id, v := range f.values {
		if f.reported[id] || f.suppressed[id] || v.external || v.unnamed {
			continue
		}
		if v.state != resCloseOpen {
			continue
		}
		f.reported[id] = true
		f.addFinding(line, "response body of "+f.valueLabel(v)+" is not closed before an early return")
	}
}

// ---- function literals ------------------------------------------------------

// scanFuncLit analyzes a function literal. When executed is true the literal
// is guaranteed to run (a deferred call, an immediately invoked function
// expression, or a go statement), so close/transfer effects on captured
// response ids are merged back to the parent. A literal that is merely defined,
// stored or passed as a callback (executed == false) must not prove the outer
// response was closed: its close effects stay local. In both cases a response
// produced inside the closure is checked for a leak.
func (f *resCloseFlow) scanFuncLit(lit *ast.FuncLit, executed bool, args []ast.Expr) {
	paramSlots := resCloseFuncParamSlots(lit.Type.Params)
	argOrigins := make([]resCloseSym, len(args))
	lastSlot := -1
	if len(paramSlots) > 0 && paramSlots[len(paramSlots)-1].variadic {
		lastSlot = len(paramSlots) - 1
	}
	for i, arg := range args {
		name := ""
		if i < len(paramSlots) {
			name = paramSlots[i].name
		} else if lastSlot >= 0 {
			name = paramSlots[lastSlot].name
		}
		origin := f.originOf(arg, i)
		if origin.kind == resCloseSymResponse && len(origin.ids) == 0 {
			origin = f.bindOrigin(origin, f.callLine(arg), name)
		}
		argOrigins[i] = origin
	}

	child := f.freshFlow()
	child.executed = executed
	// Inherit outer bindings and response state, continuing symbol ids so
	// closure parameters do not collide with outer symbols.
	child.scopes = f.cloneScopes()
	child.values = f.cloneValues()
	child.errResponse = f.cloneErrResponse()
	child.nextID = f.nextID
	child.pushScope()
	if lit.Type != nil {
		child.registerFieldList(lit.Type.Params)
		child.registerNamedResults(lit.Type.Results)
	}
	f.bindClosureArgs(child, paramSlots, args, argOrigins, lastSlot)
	child.walk(lit.Body)
	child.popScope()

	// Values created inside the closure that are absent from the parent are
	// owned by the closure and reported here.
	for id, v := range child.values {
		if f.values[id] == nil {
			if v.state == resCloseOpen && !v.external && !v.unnamed {
				child.addFinding(v.line, "response body of "+child.valueLabel(v)+" is not closed in closure")
				child.reported[id] = true
			}
			continue
		}
		if !executed {
			// A non-executed literal cannot close a captured response on the
			// outer path; do not propagate its close state.
			continue
		}
		parent := f.values[id]
		if v.state == resCloseOpen {
			parent.state = resCloseOpen
		} else if parent.state == resCloseOpen {
			parent.state = v.state
		}
	}
	for id := range child.reported {
		f.reported[id] = true
	}
	f.nextID = child.nextID
	f.findings = append(f.findings, child.findings...)
}

// bindClosureArgs connects call arguments to the corresponding closure
// parameters. Without this, an argument such as resp would be represented by
// a new external parameter id and the closure's Close would not affect the
// parent response.
func (f *resCloseFlow) bindClosureArgs(child *resCloseFlow, slots []resCloseFuncParamSlot, args []ast.Expr, origins []resCloseSym, lastVariadic int) {
	for i, origin := range origins {
		if len(origin.ids) == 0 {
			continue
		}
		slotIndex := i
		if slotIndex >= len(slots) {
			if lastVariadic < 0 {
				continue
			}
			slotIndex = lastVariadic
		}
		slot := slots[slotIndex]
		if slot.name == "" {
			continue
		}
		sym, found := child.resolve(slot.name)
		if !found {
			continue
		}
		oldIDs := append([]int(nil), sym.ids...)
		sym.kind = origin.kind
		if i >= len(slots) && lastVariadic >= 0 {
			sym.ids = resCloseUnionIDs(sym.ids, origin.ids)
		} else {
			sym.ids = append([]int(nil), origin.ids...)
		}
		for _, oldID := range oldIDs {
			if !resCloseIDInSlice(oldID, sym.ids) {
				delete(child.values, oldID)
			}
		}
	}
}

type resCloseFuncParamSlot struct {
	name     string
	variadic bool
}

func resCloseFuncParamSlots(fl *ast.FieldList) []resCloseFuncParamSlot {
	if fl == nil {
		return nil
	}
	var out []resCloseFuncParamSlot
	for _, field := range fl.List {
		_, variadic := field.Type.(*ast.Ellipsis)
		for _, name := range field.Names {
			out = append(out, resCloseFuncParamSlot{name: name.Name, variadic: variadic})
		}
	}
	return out
}

func resCloseIDInSlice(id int, ids []int) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

// finalizeRoot reports every still-open value owned by the root function.
func (f *resCloseFlow) finalizeRoot() {
	for id, v := range f.values {
		if f.reported[id] || v.unnamed || v.external {
			continue
		}
		if v.state != resCloseOpen {
			continue
		}
		f.reported[id] = true
		f.addFinding(v.line, "response body of "+f.valueLabel(v)+" is not closed")
	}
}

func (f *resCloseFlow) addFinding(line int, detail string) {
	f.findings = append(f.findings, Finding{
		File:   f.relPath,
		Line:   line,
		Kind:   KindResCloseBodyLeak,
		Detail: detail,
	})
}

// resCloseUnparen strips parenthesis nodes.
func resCloseUnparen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}
