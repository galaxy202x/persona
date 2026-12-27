// streamguard.go enforces bounded streaming, XML/CSV decoding and form parsing
// of HTTP request/response bodies across top-level extensions/ using Go's AST
// parser and a shrink-only baseline ratchet. It is independent of
// httpguard.go, bodyguard.go, copyguard.go and serverguard.go.
//
// Unlike the io.ReadAll/io.Copy guards, a bufio/xml/csv reader accepts any
// io.Reader, so this analyzer only treats a source as an HTTP body when its
// receiver is statically known to be *http.Request or *http.Response (a
// function parameter or a value produced by http.Get/Head/Post or Client.Do).
// That keeps mail parsers (for example *gomessage.Entity.Body and
// MultipartReader), zip parts and plain files out of scope.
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

// Finding kinds reported by the stream/form body guard.
const (
	KindUnboundedStreamBody FindingKind = "unbounded_http_body_stream_reader"
	KindUnboundedFormBody   FindingKind = "unbounded_http_form_read"
)

// StreamBaselineFilename is the shrink-only baseline for stream/form body
// findings.
const StreamBaselineFilename = "unbounded_stream_body_baseline.json"

// StreamBaselinePath is the repository-relative path of the baseline, used by
// git show when comparing against the base revision in tests.
const StreamBaselinePath = "tools/httpguard/" + StreamBaselineFilename

const streamBaselineDescription = "Shrink-only baseline of unbounded streaming/decoding/form reads of HTTP request/response bodies (bufio.NewScanner/NewReader/NewReaderSize, encoding/xml.NewDecoder, encoding/csv.NewReader, and http.Request.ParseForm/ParseMultipartForm/MultipartReader) in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Bound the body with http.MaxBytesReader or io.LimitReader before reading."

// streamKind classifies the HTTP role of a lexical symbol.
type streamKind int

const (
	streamOther streamKind = iota
	streamRequest
	streamResponse
	streamWriter
	streamClient
	streamBody
)

// streamSym is a lexically bound identifier. Its id stays stable across
// branch snapshots so a shadowed receiver keeps a distinct Body-field key.
type streamSym struct {
	id      int
	kind    streamKind
	bodyKey string
	bounded bool
}

// streamBodyState describes whether a tracked request/response Body field is
// known to be bounded on the current path.
type streamBodyState int

const (
	streamBodyUnbounded streamBodyState = iota
	streamBodyBounded
	streamBodyReplaced
)

// streamFlow is the per-function source-order analyzer.
type streamFlow struct {
	fset    *token.FileSet
	relPath string

	bufioAliases   map[string]bool
	xmlAliases     map[string]bool
	csvAliases     map[string]bool
	ioAliases      map[string]bool
	httpAliases    map[string]bool
	extAliases     map[string]bool
	stringsAliases map[string]bool
	bytesAliases   map[string]bool

	dotBufio   bool
	dotXML     bool
	dotCSV     bool
	dotIO      bool
	dotHTTP    bool
	dotExt     bool
	dotStrings bool
	dotBytes   bool

	findings  []Finding
	nextSymID int
	scopes    []map[string]*streamSym
	field     map[string]streamBodyState
}

// ScanStreamFile parses a single Go source buffer and returns every unbounded
// HTTP body stream/form finding.
func ScanStreamFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return scanStreamAST(fset, relPath, file), nil
}

// ScanStreamExtensionsDir walks extensions/ under repoRoot and returns
// findings for all non-test Go files, mirroring the other guards' traversal.
func ScanStreamExtensionsDir(repoRoot string) ([]Finding, int, error) {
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
		fileFindings, err := ScanStreamFile(rel, src)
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

// EvaluateStreamBaseline compares scanned findings against the baseline.
// Every over-baseline file is a blocking problem; a file that improved below
// its baseline is also blocking until the baseline is tightened.
func EvaluateStreamBaseline(findings []Finding, baseline map[string]int) []string {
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
				"%s: found %d unbounded HTTP body stream/form read(s), baseline allows %d (%s); bound the body with http.MaxBytesReader or io.LimitReader before streaming/decoding/parsing the form",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_STREAM_GUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, StreamBaselineFilename,
			))
		}
	}
	return problems
}

func scanStreamAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	base := &streamFlow{
		fset:           fset,
		relPath:        relPath,
		bufioAliases:   map[string]bool{},
		xmlAliases:     map[string]bool{},
		csvAliases:     map[string]bool{},
		ioAliases:      map[string]bool{},
		httpAliases:    map[string]bool{},
		extAliases:     map[string]bool{},
		stringsAliases: map[string]bool{},
		bytesAliases:   map[string]bool{},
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
			flow.walk(d.Body)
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
				for i, name := range vs.Names {
					if name.Name == "_" {
						continue
					}
					var rhs ast.Expr
					if i < len(vs.Values) {
						rhs = vs.Values[i]
					}
					flow.define(name.Name, flow.originOf(rhs, i))
				}
				findings = append(findings, flow.findings...)
			}
		}
	}
	return findings
}

func (f *streamFlow) freshFlow() *streamFlow {
	return &streamFlow{
		fset:           f.fset,
		relPath:        f.relPath,
		bufioAliases:   f.bufioAliases,
		xmlAliases:     f.xmlAliases,
		csvAliases:     f.csvAliases,
		ioAliases:      f.ioAliases,
		httpAliases:    f.httpAliases,
		extAliases:     f.extAliases,
		stringsAliases: f.stringsAliases,
		bytesAliases:   f.bytesAliases,
		dotBufio:       f.dotBufio,
		dotXML:         f.dotXML,
		dotCSV:         f.dotCSV,
		dotIO:          f.dotIO,
		dotHTTP:        f.dotHTTP,
		dotExt:         f.dotExt,
		dotStrings:     f.dotStrings,
		dotBytes:       f.dotBytes,
		nextSymID:      1,
		scopes:         []map[string]*streamSym{map[string]*streamSym{}},
		field:          map[string]streamBodyState{},
	}
}

func (f *streamFlow) collectImports(file *ast.File) {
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
		case "bufio":
			f.addAlias(alias, "bufio", &f.dotBufio, f.bufioAliases)
		case "encoding/xml":
			f.addAlias(alias, "xml", &f.dotXML, f.xmlAliases)
		case "encoding/csv":
			f.addAlias(alias, "csv", &f.dotCSV, f.csvAliases)
		case "io":
			f.addAlias(alias, "io", &f.dotIO, f.ioAliases)
		case "net/http":
			f.addAlias(alias, "http", &f.dotHTTP, f.httpAliases)
		case "github.com/nwverse/persona/sdk/go/ext":
			f.addAlias(alias, "ext", &f.dotExt, f.extAliases)
		case "strings":
			f.addAlias(alias, "strings", &f.dotStrings, f.stringsAliases)
		case "bytes":
			f.addAlias(alias, "bytes", &f.dotBytes, f.bytesAliases)
		}
	}
}

func (f *streamFlow) addAlias(explicit, def string, dot *bool, aliases map[string]bool) {
	switch explicit {
	case ".":
		*dot = true
	case "_":
	case "":
		aliases[def] = true
	default:
		aliases[explicit] = true
	}
}

// ---- lexical scopes and symbol identity ---------------------------------

func (f *streamFlow) pushScope() {
	f.scopes = append(f.scopes, map[string]*streamSym{})
}

func (f *streamFlow) popScope() {
	f.scopes = f.scopes[:len(f.scopes)-1]
}

func (f *streamFlow) define(name string, origin streamSym) *streamSym {
	sym := &streamSym{id: f.nextSymID, kind: origin.kind, bodyKey: origin.bodyKey, bounded: origin.bounded}
	f.nextSymID++
	f.scopes[len(f.scopes)-1][name] = sym
	return sym
}

func (f *streamFlow) assign(name string, origin streamSym, rhs ast.Expr) {
	sym, found := f.resolve(name)
	if !found {
		f.define(name, origin)
		return
	}

	switch sym.kind {
	case streamRequest, streamResponse:
		// WithContext/Clone return a handle that shares the same Body, so the
		// existing bound state stays valid.
		if f.isSameBodyTransform(rhs, sym) {
			return
		}
		// The handle now denotes a different request/response, or an unknown
		// value that could wrap one. The previous Body's bound mark is keyed by
		// symbol id and must not carry over; fail closed to unbounded.
		f.field[f.symFieldKey(sym)] = streamBodyUnbounded
		if origin.kind != streamOther {
			sym.kind = origin.kind
			sym.bodyKey = origin.bodyKey
			sym.bounded = origin.bounded
		}
		return
	case streamBody:
		switch {
		case origin.kind == streamBody:
			sym.kind = streamBody
			sym.bodyKey = origin.bodyKey
			sym.bounded = origin.bounded
		case f.isProvenMemoryBody(rhs):
			// Reassigned to a statically in-memory reader (strings/bytes): no
			// longer an HTTP body.
			sym.kind = streamOther
			sym.bodyKey = ""
			sym.bounded = false
		default:
			// Unknown wrapper around the previous body: keep it tracked as an
			// unbounded HTTP body rather than silently downgrading.
			sym.kind = streamBody
			sym.bounded = false
		}
		return
	case streamClient, streamWriter:
		// An unmodeled helper (for example client = guardRedirects(client))
		// commonly returns the same client/writer; preserve the role.
		if origin.kind == streamOther {
			return
		}
	}

	sym.kind = origin.kind
	sym.bodyKey = origin.bodyKey
	sym.bounded = origin.bounded
}

// isSameBodyTransform reports whether rhs is req.WithContext(ctx) or
// req.Clone(...), which share the underlying Body with the receiver symbol.
func (f *streamFlow) isSameBodyTransform(expr ast.Expr, sym *streamSym) bool {
	call, ok := stripParens(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if sel.Sel.Name != "WithContext" && sel.Sel.Name != "Clone" {
		return false
	}
	recv, ok := stripParens(sel.X).(*ast.Ident)
	if !ok {
		return false
	}
	recvSym, found := f.resolve(recv.Name)
	return found && recvSym.id == sym.id
}

func (f *streamFlow) resolve(name string) (*streamSym, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if sym, ok := f.scopes[i][name]; ok {
			return sym, true
		}
	}
	return nil, false
}

func (f *streamFlow) findByID(id int) (*streamSym, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		for _, sym := range f.scopes[i] {
			if sym.id == id {
				return sym, true
			}
		}
	}
	return nil, false
}

func (f *streamFlow) symFieldKey(sym *streamSym) string {
	return "sym:" + strconv.Itoa(sym.id)
}

// registerFieldList binds receiver and parameter names with their statically
// known net/http roles.
func (f *streamFlow) registerFieldList(fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		kind := f.httpTypeKind(field.Type)
		for _, name := range field.Names {
			if name.Name == "_" {
				continue
			}
			sym := f.define(name.Name, streamSym{kind: kind})
			if kind == streamRequest || kind == streamResponse {
				f.field[f.symFieldKey(sym)] = streamBodyUnbounded
			}
		}
	}
}

// httpTypeKind maps a net/http type reference (optionally pointer/ellipsis)
// to its stream role. Any other type, including mail entities, is streamOther.
func (f *streamFlow) httpTypeKind(expr ast.Expr) streamKind {
	switch t := expr.(type) {
	case *ast.Ellipsis:
		return f.httpTypeKind(t.Elt)
	case *ast.StarExpr:
		return f.httpTypeKind(t.X)
	case *ast.SelectorExpr:
		if !f.isHTTPPkg(t.X) {
			return streamOther
		}
		switch t.Sel.Name {
		case "Request":
			return streamRequest
		case "Response":
			return streamResponse
		case "ResponseWriter":
			return streamWriter
		case "Client":
			return streamClient
		}
	}
	return streamOther
}

func (f *streamFlow) isHTTPPkg(expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Obj == nil && f.httpAliases[ident.Name]
}

// ---- snapshots and joins --------------------------------------------------

type streamScope = map[string]*streamSym

func (f *streamFlow) cloneScopes() []streamScope {
	out := make([]streamScope, len(f.scopes))
	for i, s := range f.scopes {
		cp := make(streamScope, len(s))
		for name, sym := range s {
			v := *sym
			cp[name] = &v
		}
		out[i] = cp
	}
	return out
}

func (f *streamFlow) cloneField() map[string]streamBodyState {
	out := make(map[string]streamBodyState, len(f.field))
	for k, v := range f.field {
		out[k] = v
	}
	return out
}

// joinFieldState is the worst-case join across mutually exclusive paths: an
// unbounded body on any path keeps the join unbounded; otherwise any bounded
// path makes the join bounded; replaced-only joins as replaced. A missing key
// for a known HTTP receiver is treated as unbounded, because a Body starts
// unbounded until wrapped.
func joinFieldState(a, b map[string]streamBodyState) map[string]streamBodyState {
	out := make(map[string]streamBodyState)
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	for k := range keys {
		av, aOK := a[k]
		bv, bOK := b[k]
		if !aOK {
			av = streamBodyUnbounded
		}
		if !bOK {
			bv = streamBodyUnbounded
		}
		switch {
		case av == streamBodyUnbounded || bv == streamBodyUnbounded:
			out[k] = streamBodyUnbounded
		case av == streamBodyBounded || bv == streamBodyBounded:
			out[k] = streamBodyBounded
		default:
			out[k] = streamBodyReplaced
		}
	}
	return out
}

func joinAllFieldState(maps ...map[string]streamBodyState) map[string]streamBodyState {
	if len(maps) == 0 {
		return map[string]streamBodyState{}
	}
	out := maps[0]
	for _, m := range maps[1:] {
		out = joinFieldState(out, m)
	}
	return out
}

// joinSym merges the same lexical symbol across branches. The reader remains
// unsafe when any path still exposes an unbounded HTTP body; if every path
// either bounds it or replaces it with a non-HTTP reader it is safe.
func joinSym(a, b *streamSym) *streamSym {
	if a == nil {
		return cloneSym(b)
	}
	if b == nil {
		return cloneSym(a)
	}
	aUnsafe := a.kind == streamBody && !a.bounded
	bUnsafe := b.kind == streamBody && !b.bounded
	key := firstBodyKey(a.bodyKey, b.bodyKey)
	if aUnsafe || bUnsafe {
		return &streamSym{id: a.id, kind: streamBody, bodyKey: key, bounded: false}
	}
	if a.kind == streamBody || b.kind == streamBody {
		return &streamSym{id: a.id, kind: streamBody, bodyKey: key, bounded: true}
	}
	if a.kind == b.kind {
		return &streamSym{id: a.id, kind: a.kind}
	}
	return &streamSym{id: a.id, kind: streamOther}
}

func firstBodyKey(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func cloneSym(sym *streamSym) *streamSym {
	if sym == nil {
		return &streamSym{kind: streamOther}
	}
	cp := *sym
	return &cp
}

// mergeOuterScopes folds branch-local symbol states back into the outer
// scopes. Symbols declared inside the branch (not present in pre) are dropped.
func (f *streamFlow) mergeOuterScopes(pre, a, b []streamScope) {
	ids := map[int]bool{}
	for _, scope := range pre {
		for _, sym := range scope {
			ids[sym.id] = true
		}
	}
	out := f.cloneScopesOf(pre)
	for id := range ids {
		sa, aOK := findSymInScopes(a, id)
		sb, bOK := findSymInScopes(b, id)
		var merged *streamSym
		switch {
		case aOK && bOK:
			merged = joinSym(sa, sb)
		case aOK:
			merged = cloneSym(sa)
		case bOK:
			merged = cloneSym(sb)
		default:
			merged = nil
		}
		if merged == nil {
			continue
		}
		if existing, found := findSymInScopes(out, id); found {
			existing.kind = merged.kind
			existing.bodyKey = merged.bodyKey
			existing.bounded = merged.bounded
		}
	}
	f.scopes = out
}

func (f *streamFlow) cloneScopesOf(in []streamScope) []streamScope {
	out := make([]streamScope, len(in))
	for i, s := range in {
		cp := make(streamScope, len(s))
		for name, sym := range s {
			v := *sym
			cp[name] = &v
		}
		out[i] = cp
	}
	return out
}

func findSymInScopes(scopes []streamScope, id int) (*streamSym, bool) {
	for i := len(scopes) - 1; i >= 0; i-- {
		for _, sym := range scopes[i] {
			if sym.id == id {
				return sym, true
			}
		}
	}
	return nil, false
}

// ---- AST traversal with branch-sensitive state ---------------------------

func (f *streamFlow) walk(n ast.Node) {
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
		case *ast.CallExpr:
			f.checkCall(x)
		case *ast.FuncLit:
			f.scanFuncLit(x)
			return false
		}
		return true
	})
}

func (f *streamFlow) walkBlock(block *ast.BlockStmt) {
	f.pushScope()
	for _, stmt := range block.List {
		f.walk(stmt)
	}
	f.popScope()
}

func (f *streamFlow) walkIf(stmt *ast.IfStmt) {
	preScopes := f.cloneScopes()

	f.pushScope()
	if stmt.Init != nil {
		f.walk(stmt.Init)
	}
	if stmt.Cond != nil {
		f.walk(stmt.Cond)
	}
	initScopes := f.cloneScopes()
	initFields := f.cloneField()

	// Then arm starts from the shared init state.
	f.scopes = f.cloneScopesOf(initScopes)
	f.field = f.cloneFieldOf(initFields)
	f.walk(stmt.Body)
	thenScopes := f.cloneScopes()
	thenFields := f.cloneField()

	// Else arm starts from the same snapshot; with no else the implicit path
	// keeps the init state.
	f.scopes = f.cloneScopesOf(initScopes)
	f.field = f.cloneFieldOf(initFields)
	if stmt.Else != nil {
		f.walk(stmt.Else)
	}
	elseScopes := f.cloneScopes()
	elseFields := f.cloneField()

	f.popScope() // drop the if-init scope

	// init statements run unconditionally and are already the common starting
	// point of both arms; joining the two arm states covers every path.
	f.field = joinFieldState(thenFields, elseFields)
	f.mergeOuterScopes(preScopes, thenScopes, elseScopes)
}

func (f *streamFlow) cloneFieldOf(in map[string]streamBodyState) map[string]streamBodyState {
	out := make(map[string]streamBodyState, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (f *streamFlow) walkFor(stmt *ast.ForStmt) {
	preScopes := f.cloneScopes()

	f.pushScope()
	if stmt.Init != nil {
		f.walk(stmt.Init)
	}
	if stmt.Cond != nil {
		f.walk(stmt.Cond)
	}
	initScopes := f.cloneScopes()
	initFields := f.cloneField()

	f.scopes = f.cloneScopesOf(initScopes)
	f.field = f.cloneFieldOf(initFields)
	if stmt.Body != nil {
		f.walk(stmt.Body)
	}
	if stmt.Post != nil {
		f.walk(stmt.Post)
	}
	bodyScopes := f.cloneScopes()
	bodyFields := f.cloneField()

	f.popScope()
	// The loop may run zero times, so the init state is a reachable exit.
	f.field = joinFieldState(initFields, bodyFields)
	f.mergeOuterScopes(preScopes, initScopes, bodyScopes)
}

func (f *streamFlow) walkRange(stmt *ast.RangeStmt) {
	preScopes := f.cloneScopes()
	preFields := f.cloneField()

	f.pushScope()
	f.walk(stmt.X)
	f.declareRangeVar(stmt.Key)
	f.declareRangeVar(stmt.Value)
	if stmt.Body != nil {
		f.walk(stmt.Body)
	}
	bodyScopes := f.cloneScopes()
	bodyFields := f.cloneField()
	f.popScope()

	f.field = joinFieldState(preFields, bodyFields)
	f.mergeOuterScopes(preScopes, preScopes, bodyScopes)
}

func (f *streamFlow) declareRangeVar(expr ast.Expr) {
	if ident, ok := expr.(*ast.Ident); ok && ident.Name != "_" {
		f.define(ident.Name, streamSym{kind: streamOther})
	}
}

func (f *streamFlow) walkSwitch(stmt *ast.SwitchStmt) {
	outerScopes := f.cloneScopes()
	commonScopes, commonFields := f.switchCommon(stmt.Init, stmt.Tag)
	clauses := switchCaseClauses(stmt.Body)
	exitFields, exitScopes := f.walkClauses(commonScopes, commonFields, clauses)

	if !switchHasDefault(clauses) {
		// The no-match path keeps the common state.
		exitFields = append(exitFields, commonFields)
		exitScopes = append(exitScopes, commonScopes)
	}

	f.popScope() // drop the switch-init scope
	f.field = joinAllFieldState(exitFields...)
	merged := f.cloneScopesOf(outerScopes)
	for _, scopes := range exitScopes {
		merged = mergeScopeList(merged, outerScopes, scopes)
	}
	f.scopes = merged
}

func (f *streamFlow) walkTypeSwitch(stmt *ast.TypeSwitchStmt) {
	outerScopes := f.cloneScopes()
	f.pushScope()
	if stmt.Init != nil {
		f.walk(stmt.Init)
	}
	if stmt.Assign != nil {
		f.walk(stmt.Assign)
	}
	commonScopes := f.cloneScopes()
	commonFields := f.cloneField()
	clauses := switchCaseClauses(stmt.Body)
	exitFields, exitScopes := f.walkClauses(commonScopes, commonFields, clauses)
	if !switchHasDefault(clauses) {
		exitFields = append(exitFields, commonFields)
		exitScopes = append(exitScopes, commonScopes)
	}
	f.popScope() // drop the type-switch scope
	f.field = joinAllFieldState(exitFields...)
	merged := f.cloneScopesOf(outerScopes)
	for _, scopes := range exitScopes {
		merged = mergeScopeList(merged, outerScopes, scopes)
	}
	f.scopes = merged
}

func (f *streamFlow) switchCommon(init ast.Stmt, tag ast.Expr) ([]streamScope, map[string]streamBodyState) {
	f.pushScope()
	if init != nil {
		f.walk(init)
	}
	if tag != nil {
		f.walk(tag)
	}
	return f.cloneScopes(), f.cloneField()
}

func (f *streamFlow) walkClauses(commonScopes []streamScope, commonFields map[string]streamBodyState, clauses []*ast.CaseClause) ([]map[string]streamBodyState, [][]streamScope) {
	var exitFields []map[string]streamBodyState
	var exitScopes [][]streamScope
	var carriedFields map[string]streamBodyState
	var carriedScopes []streamScope
	prevFallthrough := false

	for _, clause := range clauses {
		// Case expression lists are evaluated from the common snapshot.
		f.scopes = f.cloneScopesOf(commonScopes)
		f.field = f.cloneFieldOf(commonFields)
		for _, expr := range clause.List {
			f.walk(expr)
		}

		// A case is reachable directly from the pre-switch common state, and,
		// when the previous case ends in fallthrough, from that case's
		// terminal state. Join both entries: a bounded wrap on the
		// fallthrough path must not hide the unbounded direct-entry path.
		if prevFallthrough {
			f.field = joinFieldState(commonFields, carriedFields)
			f.scopes = mergeScopeList(f.cloneScopesOf(commonScopes), commonScopes, carriedScopes)
		} else {
			f.scopes = f.cloneScopesOf(commonScopes)
			f.field = f.cloneFieldOf(commonFields)
		}

		f.pushScope() // case-local scope
		for _, stmt := range clause.Body {
			f.walk(stmt)
		}
		endFields := f.cloneField()
		f.popScope()
		endScopes := f.cloneScopes()

		if clauseTerminator(clause.Body) == token.FALLTHROUGH {
			carriedFields = endFields
			carriedScopes = endScopes
			prevFallthrough = true
			continue
		}
		prevFallthrough = false
		exitFields = append(exitFields, endFields)
		exitScopes = append(exitScopes, endScopes)
	}
	return exitFields, exitScopes
}

// mergeScopeList folds outer-symbol states from one branch scope chain into
// the accumulated merged chain.
func mergeScopeList(merged []streamScope, common []streamScope, branch []streamScope) []streamScope {
	ids := map[int]bool{}
	for _, scope := range common {
		for _, sym := range scope {
			ids[sym.id] = true
		}
	}
	for id := range ids {
		cur, curOK := findSymInScopes(merged, id)
		br, brOK := findSymInScopes(branch, id)
		if !brOK {
			continue
		}
		var joined *streamSym
		if curOK {
			joined = joinSym(cur, br)
		} else {
			joined = cloneSym(br)
		}
		if curOK {
			cur.kind = joined.kind
			cur.bodyKey = joined.bodyKey
			cur.bounded = joined.bounded
		}
	}
	return merged
}

func switchCaseClauses(body *ast.BlockStmt) []*ast.CaseClause {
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

func switchHasDefault(clauses []*ast.CaseClause) bool {
	for _, clause := range clauses {
		if clause.List == nil {
			return true
		}
	}
	return false
}

// clauseTerminator returns the control token of the clause's final
// meaningful statement. Trailing empty statements and labels are skipped so a
// label or semicolon cannot hide fallthrough.
func clauseTerminator(body []ast.Stmt) token.Token {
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

func (f *streamFlow) walkSelect(stmt *ast.SelectStmt) {
	commonScopes := f.cloneScopes()
	commonFields := f.cloneField()

	var exitFields []map[string]streamBodyState
	var exitScopes [][]streamScope
	for _, comm := range stmt.Body.List {
		clause, ok := comm.(*ast.CommClause)
		if !ok {
			continue
		}
		f.scopes = f.cloneScopesOf(commonScopes)
		f.field = f.cloneFieldOf(commonFields)
		f.pushScope()
		if clause.Comm != nil {
			f.walk(clause.Comm)
		}
		for _, s := range clause.Body {
			f.walk(s)
		}
		exitFields = append(exitFields, f.cloneField())
		exitScopes = append(exitScopes, f.cloneScopes())
		f.popScope()
	}
	f.field = joinAllFieldState(exitFields...)
	merged := f.cloneScopesOf(commonScopes)
	for _, scopes := range exitScopes {
		merged = mergeScopeList(merged, commonScopes, scopes)
	}
	f.scopes = merged
}

func (f *streamFlow) handleDecl(decl ast.Decl) {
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
		kind := streamOther
		if vs.Type != nil {
			kind = f.httpTypeKind(vs.Type)
		}
		for i, name := range vs.Names {
			if name.Name == "_" {
				continue
			}
			var rhs ast.Expr
			if i < len(vs.Values) {
				rhs = vs.Values[i]
			}
			origin := f.originOf(rhs, i)
			if origin.kind == streamOther && kind != streamOther {
				origin = streamSym{kind: kind}
			}
			f.define(name.Name, origin)
		}
	}
}

func (f *streamFlow) handleAssign(stmt *ast.AssignStmt) {
	// RHS calls are evaluated against the pre-assignment state.
	for _, rhs := range stmt.Rhs {
		f.walk(rhs)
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
			// A multi-return call such as resp, err := client.Do(req).
			rhs = stmt.Rhs[0]
		}
		switch left := lhs.(type) {
		case *ast.Ident:
			if left.Name == "_" {
				continue
			}
			origin := f.originOf(rhs, i)
			if stmt.Tok == token.DEFINE {
				f.define(left.Name, origin)
			} else {
				f.assign(left.Name, origin, rhs)
			}
		case *ast.SelectorExpr:
			if left.Sel.Name == "Body" {
				f.setBodyField(left, rhs, i)
			}
		}
	}
}

// setBodyField updates the state of an HTTP receiver's Body field. Non-HTTP
// receivers (mail entities, zip parts, ...) are ignored entirely.
func (f *streamFlow) setBodyField(sel *ast.SelectorExpr, rhs ast.Expr, index int) {
	sym, _, ok := f.httpBodyReceiver(sel.X)
	if !ok {
		return
	}
	key := f.symFieldKey(sym)
	origin := f.originOf(rhs, index)
	switch origin.kind {
	case streamBody:
		if origin.bounded {
			f.field[key] = streamBodyBounded
		} else {
			f.field[key] = streamBodyUnbounded
		}
	case streamRequest, streamResponse:
		f.field[key] = streamBodyUnbounded
	default:
		// Only statically proven in-memory sources (strings/bytes readers,
		// http.NoBody) are safe replacements. Any unknown wrapper or value
		// could still expose the HTTP body, so fail closed to unbounded.
		if f.isProvenMemoryBody(rhs) {
			f.field[key] = streamBodyReplaced
		} else {
			f.field[key] = streamBodyUnbounded
		}
	}
}

// isProvenMemoryBody reports whether expr is a statically known in-memory,
// non-network reader: http.NoBody, strings.NewReader, bytes.NewReader/Buffer/
// BufferString, optionally wrapped in io.NopCloser. It deliberately rejects
// arbitrary identifiers or calls, including unknown reader parameters and
// HTTP Body selectors, because those may still be network-backed.
func (f *streamFlow) isProvenMemoryBody(expr ast.Expr) bool {
	expr = stripParens(expr)
	switch e := expr.(type) {
	case *ast.SelectorExpr:
		return f.isHTTPPkg(e.X) && e.Sel.Name == "NoBody"
	case *ast.CallExpr:
		switch fun := e.Fun.(type) {
		case *ast.SelectorExpr:
			switch {
			case f.isPkgSelector(fun, f.ioAliases, "NopCloser"):
				return len(e.Args) == 1 && f.isProvenMemoryBody(e.Args[0])
			case f.isPkgSelector(fun, f.stringsAliases, "NewReader"):
				return true
			case f.isPkgSelector(fun, f.bytesAliases, "NewReader"),
				f.isPkgSelector(fun, f.bytesAliases, "NewBuffer"),
				f.isPkgSelector(fun, f.bytesAliases, "NewBufferString"):
				return true
			}
		case *ast.Ident:
			if fun.Obj != nil {
				return false
			}
			switch {
			case f.dotStrings && fun.Name == "NewReader":
				return true
			case f.dotBytes && (fun.Name == "NewReader" || fun.Name == "NewBuffer" || fun.Name == "NewBufferString"):
				return true
			case f.dotIO && fun.Name == "NopCloser" && len(e.Args) == 1:
				return f.isProvenMemoryBody(e.Args[0])
			}
		}
	}
	return false
}

// httpBodyReceiver returns the symbol for a selector base whose static type is
// *http.Request or *http.Response.
func (f *streamFlow) httpBodyReceiver(expr ast.Expr) (*streamSym, string, bool) {
	expr = stripParens(expr)
	ident, ok := expr.(*ast.Ident)
	if !ok {
		return nil, "", false
	}
	sym, found := f.resolve(ident.Name)
	if !found {
		return nil, "", false
	}
	if sym.kind != streamRequest && sym.kind != streamResponse {
		return nil, "", false
	}
	return sym, ident.Name + ".Body", true
}

// originOf derives the role of an RHS expression for assignment index idx.
func (f *streamFlow) originOf(expr ast.Expr, idx int) streamSym {
	if expr == nil {
		return streamSym{kind: streamOther}
	}
	expr = stripParens(expr)
	switch e := expr.(type) {
	case *ast.Ident:
		if sym, ok := f.resolve(e.Name); ok {
			return *sym
		}
		return streamSym{kind: streamOther}
	case *ast.SelectorExpr:
		if e.Sel.Name == "Body" {
			if sym, label, ok := f.httpBodyReceiver(e.X); ok {
				return f.bodyOrigin(sym, label)
			}
		}
		return streamSym{kind: streamOther}
	case *ast.CallExpr:
		return f.callOrigin(e, idx)
	case *ast.CompositeLit:
		if f.httpTypeKind(e.Type) == streamClient {
			return streamSym{kind: streamClient}
		}
		return streamSym{kind: streamOther}
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return f.originOf(e.X, idx)
		}
	}
	return streamSym{kind: streamOther}
}

func (f *streamFlow) bodyOrigin(sym *streamSym, label string) streamSym {
	switch f.field[f.symFieldKey(sym)] {
	case streamBodyBounded:
		return streamSym{kind: streamBody, bodyKey: label, bounded: true}
	case streamBodyReplaced:
		return streamSym{kind: streamOther}
	default:
		return streamSym{kind: streamBody, bodyKey: label, bounded: false}
	}
}

func (f *streamFlow) callOrigin(call *ast.CallExpr, idx int) streamSym {
	if f.isBoundWrapper(call) {
		key := f.firstBodyLabel(call.Args)
		return streamSym{kind: streamBody, bodyKey: key, bounded: true}
	}
	if inner := f.transparentReaderArg(call); inner != nil {
		return f.originOf(inner, 0)
	}
	if idx == 0 {
		if f.isResponseProducer(call) {
			return streamSym{kind: streamResponse}
		}
		if f.isHTTPNewClient(call) {
			return streamSym{kind: streamClient}
		}
	}
	return streamSym{kind: streamOther}
}

func (f *streamFlow) firstBodyLabel(args []ast.Expr) string {
	if len(args) == 0 {
		return ""
	}
	if sel, ok := stripParens(args[0]).(*ast.SelectorExpr); ok && sel.Sel.Name == "Body" {
		if _, label, ok := f.httpBodyReceiver(sel.X); ok {
			return label
		}
	}
	if ident, ok := stripParens(args[0]).(*ast.Ident); ok {
		if sym, found := f.resolve(ident.Name); found && sym.kind == streamBody {
			return sym.bodyKey
		}
	}
	return ""
}

// isResponseProducer recognizes http.Get/Head/Post/PostForm and
// (*http.Client).Do (including http.DefaultClient), whose first result is an
// *http.Response.
func (f *streamFlow) isResponseProducer(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if f.isHTTPPkg(sel.X) {
		switch sel.Sel.Name {
		case "Get", "Head", "Post", "PostForm":
			return true
		}
	}
	if sel.Sel.Name == "Do" && f.isHTTPClientExpr(sel.X) {
		return true
	}
	return false
}

func (f *streamFlow) isHTTPNewClient(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && f.isHTTPPkg(sel.X) && sel.Sel.Name == "NewClient"
}

func (f *streamFlow) isHTTPClientExpr(expr ast.Expr) bool {
	expr = stripParens(expr)
	if sel, ok := expr.(*ast.SelectorExpr); ok {
		if f.isHTTPPkg(sel.X) && sel.Sel.Name == "DefaultClient" {
			return true
		}
	}
	if ident, ok := expr.(*ast.Ident); ok {
		if sym, found := f.resolve(ident.Name); found && sym.kind == streamClient {
			return true
		}
	}
	return false
}

// ---- sink checks ----------------------------------------------------------

func (f *streamFlow) checkCall(call *ast.CallExpr) {
	f.checkStreamReader(call)
	f.checkFormRead(call)
}

func (f *streamFlow) checkStreamReader(call *ast.CallExpr) {
	name := f.readerSinkName(call.Fun)
	if name == "" || len(call.Args) == 0 {
		return
	}
	state, isHTTP, label := f.resolveReaderSource(call.Args[0])
	if !isHTTP || state == streamBodyBounded || state == streamBodyReplaced {
		return
	}
	line := f.fset.Position(call.Pos()).Line
	f.addFinding(line, KindUnboundedStreamBody,
		name+" on "+label+" without a total byte limit; wrap the body with http.MaxBytesReader or io.LimitReader")
}

// readerSinkName returns the qualified constructor name for the supported
// streaming/decoding readers, or "" for any other call.
func (f *streamFlow) readerSinkName(fun ast.Expr) string {
	switch fn := fun.(type) {
	case *ast.SelectorExpr:
		switch {
		case f.isPkgSelector(fn, f.bufioAliases, "NewScanner"):
			return "bufio.NewScanner"
		case f.isPkgSelector(fn, f.bufioAliases, "NewReader"):
			return "bufio.NewReader"
		case f.isPkgSelector(fn, f.bufioAliases, "NewReaderSize"):
			return "bufio.NewReaderSize"
		case f.isPkgSelector(fn, f.xmlAliases, "NewDecoder"):
			return "xml.NewDecoder"
		case f.isPkgSelector(fn, f.csvAliases, "NewReader"):
			return "csv.NewReader"
		}
	case *ast.Ident:
		if fn.Obj == nil {
			switch {
			case f.dotBufio && fn.Name == "NewScanner":
				return "bufio.NewScanner"
			case f.dotBufio && fn.Name == "NewReader":
				return "bufio.NewReader"
			case f.dotBufio && fn.Name == "NewReaderSize":
				return "bufio.NewReaderSize"
			case f.dotXML && fn.Name == "NewDecoder":
				return "xml.NewDecoder"
			case f.dotCSV && fn.Name == "NewReader":
				return "csv.NewReader"
			}
		}
	}
	return ""
}

// resolveReaderSource classifies a reader constructor argument. It peels
// non-limiting wrappers (parentheses, io.NopCloser, bufio readers) so the
// underlying HTTP body is found, and reports bounded/replaced state when the
// body is proven HTTP.
func (f *streamFlow) resolveReaderSource(expr ast.Expr) (streamBodyState, bool, string) {
	for {
		expr = stripParens(expr)
		if call, ok := expr.(*ast.CallExpr); ok {
			if f.isBoundWrapper(call) {
				return streamBodyBounded, true, f.firstBodyLabel(call.Args)
			}
			if inner := f.transparentReaderArg(call); inner != nil {
				expr = inner
				continue
			}
		}
		break
	}

	if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Body" {
		if sym, label, ok := f.httpBodyReceiver(sel.X); ok {
			return f.field[f.symFieldKey(sym)], true, label
		}
		return streamBodyUnbounded, false, ""
	}
	if ident, ok := expr.(*ast.Ident); ok {
		if sym, found := f.resolve(ident.Name); found && sym.kind == streamBody {
			state := streamBodyUnbounded
			if sym.bounded {
				state = streamBodyBounded
			}
			return state, true, "alias " + ident.Name + " of " + sym.bodyKey
		}
	}
	return streamBodyUnbounded, false, ""
}

func (f *streamFlow) checkFormRead(call *ast.CallExpr) {
	name, recv := f.formMethod(call.Fun)
	if name == "" {
		return
	}
	ident, ok := stripParens(recv).(*ast.Ident)
	if !ok {
		return
	}
	sym, found := f.resolve(ident.Name)
	if !found || sym.kind != streamRequest {
		// Only *http.Request has these methods in scope; mail/header entities
		// and other types with a same-named method are not HTTP requests.
		return
	}
	key := f.symFieldKey(sym)
	if f.field[key] == streamBodyBounded || f.field[key] == streamBodyReplaced {
		return
	}
	line := f.fset.Position(call.Pos()).Line
	f.addFinding(line, KindUnboundedFormBody,
		name+" on *http.Request "+ident.Name+" without http.MaxBytesReader applied to Body")
}

func (f *streamFlow) formMethod(fun ast.Expr) (string, ast.Expr) {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return "", nil
	}
	switch sel.Sel.Name {
	case "ParseForm", "ParseMultipartForm", "MultipartReader":
		return sel.Sel.Name, sel.X
	}
	return "", nil
}

// isBoundWrapper recognizes readers that enforce a byte cap: io.LimitReader,
// http.MaxBytesReader and the SDK ext.ReadBounded helper.
func (f *streamFlow) isBoundWrapper(expr ast.Expr) bool {
	call, ok := stripParens(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return f.isPkgSelector(fun, f.ioAliases, "LimitReader") ||
			f.isPkgSelector(fun, f.httpAliases, "MaxBytesReader") ||
			f.isPkgSelector(fun, f.extAliases, "ReadBounded")
	case *ast.Ident:
		if fun.Obj != nil {
			return false
		}
		return (f.dotIO && fun.Name == "LimitReader") ||
			(f.dotHTTP && fun.Name == "MaxBytesReader") ||
			(f.dotExt && fun.Name == "ReadBounded")
	}
	return false
}

// transparentReaderArg returns the wrapped reader for constructors that add
// buffering but do not enforce a total byte limit, or nil otherwise.
func (f *streamFlow) transparentReaderArg(call *ast.CallExpr) ast.Expr {
	if len(call.Args) == 0 {
		return nil
	}
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if f.isPkgSelector(fun, f.ioAliases, "NopCloser") ||
			f.isPkgSelector(fun, f.bufioAliases, "NewReader") ||
			f.isPkgSelector(fun, f.bufioAliases, "NewReaderSize") {
			return call.Args[0]
		}
	case *ast.Ident:
		if fun.Obj == nil && ((f.dotIO && fun.Name == "NopCloser") ||
			(f.dotBufio && (fun.Name == "NewReader" || fun.Name == "NewReaderSize"))) {
			return call.Args[0]
		}
	}
	return nil
}

func (f *streamFlow) isPkgSelector(sel *ast.SelectorExpr, aliases map[string]bool, name string) bool {
	ident, ok := sel.X.(*ast.Ident)
	return ok && ident.Obj == nil && aliases[ident.Name] && sel.Sel.Name == name
}

func (f *streamFlow) scanFuncLit(lit *ast.FuncLit) {
	child := f.freshFlow()
	// Inherit the outer bindings and Body state, and continue symbol ids from
	// the parent so closure parameters do not collide with outer symbols.
	child.scopes = f.cloneScopes()
	child.field = f.cloneField()
	child.nextSymID = f.nextSymID
	child.pushScope()
	if lit.Type != nil {
		child.registerFieldList(lit.Type.Params)
	}
	child.walk(lit.Body)
	child.popScope()
	f.findings = append(f.findings, child.findings...)
	f.nextSymID = child.nextSymID
	f.field = joinFieldState(f.field, child.field)
	for _, scope := range child.scopes {
		for _, sym := range scope {
			if outer, found := f.findByID(sym.id); found && (sym.kind == streamBody) {
				joined := joinSym(outer, sym)
				outer.kind = joined.kind
				outer.bodyKey = joined.bodyKey
				outer.bounded = joined.bounded
			}
		}
	}
}

func (f *streamFlow) addFinding(line int, kind FindingKind, detail string) {
	f.findings = append(f.findings, Finding{
		File:   f.relPath,
		Line:   line,
		Kind:   kind,
		Detail: detail,
	})
}
