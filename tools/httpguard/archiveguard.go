// archiveguard.go enforces bounded decompression of archive readers across
// top-level extensions/ using Go's AST parser and a shrink-only baseline
// ratchet. It is independent of httpguard.go, bodyguard.go, copyguard.go,
// ctxguard.go, dialguard.go, execguard.go, serverguard.go and tlsguard.go.
//
// The guard tracks readers returned by compress/gzip, compress/zlib and
// compress/flate NewReader, and by archive/zip (*zip.File).Open, together
// with local aliases of those values. Passing such a reader straight into
// io.ReadAll, io.Copy or io.CopyBuffer without a recognized bound is reported.
// Bounds recognized as safe are io.LimitReader, io.CopyN, ext.ReadBounded and
// the pluginkit bounded decompression helpers.
package httpguard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// KindUnboundedArchiveRead classifies an unbounded ReadAll/Copy/CopyBuffer
// call fed by an archive reader.
const KindUnboundedArchiveRead FindingKind = "unbounded_archive_read"

// ArchiveBaselineFilename is the shrink-only baseline for unbounded archive
// decompression findings.
const ArchiveBaselineFilename = "unbounded_archive_baseline.json"

// ArchiveBaselinePath is the repository-relative location of the baseline,
// used with git cat-file/ls-tree when comparing against the base revision.
const ArchiveBaselinePath = "tools/httpguard/" + ArchiveBaselineFilename

const archiveBaselineDescription = "Shrink-only baseline of unbounded archive decompression calls in extensions/ non-test Go code: gzip/zlib/flate NewReader and archive/zip (*zip.File).Open readers passed unbound to io.ReadAll, io.Copy or io.CopyBuffer. Counts may stay the same or decrease, never increase; files not listed allow 0. Bound the stream with io.LimitReader, io.CopyN, ext.ReadBounded, or the pluginkit GunzipBytesBounded/GunzipBounded/ReadZipFileBounded helpers."

const (
	importIO        = "io"
	importGzip      = "compress/gzip"
	importZlib      = "compress/zlib"
	importFlate     = "compress/flate"
	importZip       = "archive/zip"
	importExt       = "github.com/nwverse/persona/sdk/go/ext"
	importPluginkit = "github.com/nwverse/persona-extensions/pluginkit"
)

// arcKind is the flow origin of a local symbol.
type arcKind int

const (
	arcOther   arcKind = iota // not an archive reader (params, plain values, ...)
	arcArchive                // unwrapped archive reader
	arcBounded                // produced by a recognized bounded reader wrapper
)

// arcSym is a lexically bound identifier. The id stays stable across branch
// snapshots so an outer symbol reassigned inside a block merges back by id.
type arcSym struct {
	id    int
	kind  arcKind
	label string
}

// importSet records the explicit package aliases (default name or alias) and
// dot-import state for one import path.
type importSet struct {
	names map[string]bool
	dot   bool
}

// archiveFlow is the per-file/per-function source-order analyzer.
type archiveFlow struct {
	fset    *token.FileSet
	relPath string

	imports map[string]*importSet

	findings  []Finding
	nextSymID int
	// scopes[0] is the package-level scope (globals and plain function names);
	// the last scope is the current lexical (function/block) scope.
	scopes []map[string]*arcSym
}

// ScanArchiveFile parses a single Go source buffer and returns every
// unbounded archive decompression finding.
func ScanArchiveFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return scanArchiveAST(fset, relPath, file), nil
}

// ScanArchiveExtensionsDir walks extensions/ under repoRoot and returns
// findings for all non-test Go files.
func ScanArchiveExtensionsDir(repoRoot string) ([]Finding, int, error) {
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
		fileFindings, err := ScanArchiveFile(rel, src)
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

// EvaluateArchiveBaseline compares scanned findings against the shrink-only
// baseline. A file above its allowance is a blocking problem; a file below its
// allowance is only a non-blocking notice so unrelated cleanup PRs do not
// fail until the baseline is tightened.
func EvaluateArchiveBaseline(findings []Finding, baseline map[string]int) (problems []string, notices []string) {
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
				"%s: found %d unbounded archive decompression call(s), baseline allows %d (%s); bound the reader with io.LimitReader, io.CopyN, ext.ReadBounded, or pluginkit.GunzipBytesBounded/ReadZipFileBounded",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_ARCHIVE_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, ArchiveBaselineFilename,
			))
		}
	}
	return problems, notices
}

// scanArchiveAST builds file-wide import aliases and package-level origins,
// then analyzes each function/method in an isolated flow.
func scanArchiveAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	base := &archiveFlow{
		fset:    fset,
		relPath: relPath,
		imports: map[string]*importSet{},
	}
	base.collectImports(file)
	pkgScope := base.collectPackageScope(file)

	var findings []Finding
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			flow := base.freshFlow(pkgScope)
			flow.registerFieldList(d.Recv)
			flow.registerFieldList(d.Type.Params)
			flow.registerFieldList(d.Type.Results)
			flow.walkFunctionBody(d.Body)
			findings = append(findings, flow.findings...)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				flow := base.freshFlow(pkgScope)
				for _, value := range vs.Values {
					flow.walk(value)
				}
				findings = append(findings, flow.findings...)
			}
		}
	}
	return findings
}

func (f *archiveFlow) collectImports(file *ast.File) {
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if !knownArchiveImport(importPath) {
			continue
		}
		set := f.imports[importPath]
		if set == nil {
			set = &importSet{names: map[string]bool{}}
			f.imports[importPath] = set
		}
		alias := ""
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		switch alias {
		case ".":
			set.dot = true
		case "_":
			// Blank import: no callable names.
		case "":
			set.names[defaultImportName(importPath)] = true
		default:
			set.names[alias] = true
		}
	}
}

func knownArchiveImport(path string) bool {
	switch path {
	case importIO, importGzip, importZlib, importFlate, importZip, importExt, importPluginkit:
		return true
	}
	return false
}

func defaultImportName(path string) string {
	switch path {
	case importIO:
		return "io"
	case importGzip:
		return "gzip"
	case importZlib:
		return "zlib"
	case importFlate:
		return "flate"
	case importZip:
		return "zip"
	case importExt:
		return "ext"
	case importPluginkit:
		return "pluginkit"
	}
	return ""
}

// collectPackageScope evaluates top-level value specifications and registers
// plain (non-method) function names. Method names are not package-level
// identifiers, so only d.Recv == nil declarations are registered here.
func (f *archiveFlow) collectPackageScope(file *ast.File) map[string]*arcSym {
	scope := map[string]*arcSym{}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if name.Name == "_" {
						continue
					}
					kind, label := arcOther, ""
					if i < len(vs.Values) {
						kind, label = f.originOf(vs.Values[i])
					}
					scope[name.Name] = &arcSym{id: f.nextSymID, kind: kind, label: label}
					f.nextSymID++
				}
			}
		case *ast.FuncDecl:
			if d.Recv != nil || d.Name == nil {
				continue
			}
			scope[d.Name.Name] = &arcSym{id: f.nextSymID, kind: arcOther}
			f.nextSymID++
		}
	}
	return scope
}

func (f *archiveFlow) freshFlow(pkgScope map[string]*arcSym) *archiveFlow {
	pkg := make(map[string]*arcSym, len(pkgScope))
	for name, sym := range pkgScope {
		cp := *sym
		pkg[name] = &cp
	}
	return &archiveFlow{
		fset:      f.fset,
		relPath:   f.relPath,
		imports:   f.imports,
		nextSymID: f.nextSymID,
		scopes:    []map[string]*arcSym{pkg, map[string]*arcSym{}},
	}
}

func (f *archiveFlow) registerFieldList(fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		for _, name := range field.Names {
			if name.Name == "_" {
				continue
			}
			f.defineRoot(name.Name, arcOther, "")
		}
	}
}

func (f *archiveFlow) defineRoot(name string, kind arcKind, label string) *arcSym {
	sym := &arcSym{id: f.nextSymID, kind: kind, label: label}
	f.nextSymID++
	f.rootScope()[name] = sym
	return sym
}

func (f *archiveFlow) rootScope() map[string]*arcSym {
	return f.scopes[len(f.scopes)-1]
}

func (f *archiveFlow) define(name string, kind arcKind, label string) *arcSym {
	sym := &arcSym{id: f.nextSymID, kind: kind, label: label}
	f.nextSymID++
	f.rootScope()[name] = sym
	return sym
}

func (f *archiveFlow) resolve(name string) (*arcSym, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if sym, ok := f.scopes[i][name]; ok {
			return sym, true
		}
	}
	return nil, false
}

func (f *archiveFlow) assign(name string, kind arcKind, label string) {
	if sym, ok := f.resolve(name); ok {
		sym.kind = kind
		sym.label = label
		return
	}
	f.define(name, kind, label)
}

func (f *archiveFlow) resolveByID(id int) (*arcSym, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		for _, sym := range f.scopes[i] {
			if sym.id == id {
				return sym, true
			}
		}
	}
	return nil, false
}

func (f *archiveFlow) walkFunctionBody(body *ast.BlockStmt) {
	for _, stmt := range body.List {
		f.walk(stmt)
	}
}

// walk traverses a node in source order, owning lexical scopes so branch
// writes stay isolated and are conservatively merged.
func (f *archiveFlow) walk(n ast.Node) {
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
			f.checkSink(x)
		case *ast.FuncLit:
			f.scanFuncLit(x)
			return false
		}
		return true
	})
}

func (f *archiveFlow) declareRangeVars(key, value ast.Expr) {
	for _, expr := range []ast.Expr{key, value} {
		if ident, ok := expr.(*ast.Ident); ok && ident.Name != "_" {
			f.define(ident.Name, arcOther, "")
		}
	}
}

func (f *archiveFlow) handleDecl(decl ast.Decl) {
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
			kind, label := f.originOf(rhs)
			f.define(name.Name, kind, label)
		}
	}
}

func (f *archiveFlow) handleAssign(stmt *ast.AssignStmt) {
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
		kind, label := f.originOf(rhs)
		if stmt.Tok == token.DEFINE {
			f.define(ident.Name, kind, label)
		} else {
			f.assign(ident.Name, kind, label)
		}
	}
}

// arcState is an independent snapshot of the lexical symbol scopes at one
// program point.
type arcState struct {
	scopes []map[string]*arcSym
}

func (s *arcState) clone() *arcState {
	return &arcState{scopes: cloneArcScopes(s.scopes)}
}

func (s *arcState) symIDs() map[int]bool {
	ids := map[int]bool{}
	for _, scope := range s.scopes {
		for _, sym := range scope {
			ids[sym.id] = true
		}
	}
	return ids
}

func (f *archiveFlow) snapshot() *arcState {
	return &arcState{scopes: cloneArcScopes(f.scopes)}
}

func (f *archiveFlow) restore(state *arcState) {
	f.scopes = cloneArcScopes(state.scopes)
}

// mergeState conservatively joins a branch result into the live parent state.
// Symbols declared inside the branch are ignored; an archive origin on any
// path propagates, while bounded/replaced writes never clear an unbounded
// parent mark.
func (f *archiveFlow) mergeState(child *arcState, outerIDs map[int]bool) {
	for _, scope := range child.scopes {
		for _, csym := range scope {
			if !outerIDs[csym.id] {
				continue
			}
			psym, found := f.resolveByID(csym.id)
			if !found {
				continue
			}
			psym.kind, psym.label = joinKinds(psym.kind, psym.label, csym.kind, csym.label)
		}
	}
}

// withBranch isolates a single non-exclusive nested block (standalone blocks,
// loop bodies) and conservatively merges its result on exit.
func (f *archiveFlow) withBranch(scan func()) {
	outer := f.snapshot()
	outerIDs := outer.symIDs()
	f.restore(outer)
	scan()
	child := f.snapshot()
	f.restore(outer)
	f.mergeState(child, outerIDs)
}

// evalIf evaluates the shared init/condition first, then scans then and else
// from the same pre-branch snapshot so a write in one arm cannot leak into the
// other. All arm results merge conservatively into the outer state.
func (f *archiveFlow) evalIf(x *ast.IfStmt) {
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

	var elseEnd *arcState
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

// evalSwitch evaluates every case from the same pre-switch snapshot. The single
// exception is a case ending in fallthrough, which inherits the prior case's
// terminal state for the next case. All case results merge after the switch so
// any unbounded path remains visible afterwards.
func (f *archiveFlow) evalSwitch(pre func(), body *ast.BlockStmt) {
	outer := f.snapshot()
	outerIDs := outer.symIDs()

	f.restore(outer.clone())
	pre()
	common := f.snapshot()

	var ends []*arcState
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
			// bindings). Common state is preserved, so the direct-entry path
			// cannot be hidden by a bounded wrap.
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

// evalSelect evaluates each communication clause from the same pre-select
// snapshot; clauses are mutually exclusive and merge after the select.
func (f *archiveFlow) evalSelect(body *ast.BlockStmt) {
	outer := f.snapshot()
	outerIDs := outer.symIDs()
	common := outer

	var ends []*arcState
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

// joinKinds implements the conservative "only rise" lattice: archive wins
// over bounded, bounded wins over other; labels prefer an archive description.
func joinKinds(aKind arcKind, aLabel string, bKind arcKind, bLabel string) (arcKind, string) {
	rank := func(k arcKind) int {
		switch k {
		case arcArchive:
			return 2
		case arcBounded:
			return 1
		default:
			return 0
		}
	}
	if rank(bKind) > rank(aKind) {
		return bKind, bLabel
	}
	if rank(aKind) > rank(bKind) {
		return aKind, aLabel
	}
	label := aLabel
	if label == "" {
		label = bLabel
	}
	return aKind, label
}

// originOf classifies an expression as an archive reader, a bounded wrapper,
// or something else.
func (f *archiveFlow) originOf(expr ast.Expr) (arcKind, string) {
	expr = stripParens(expr)
	switch e := expr.(type) {
	case *ast.Ident:
		if sym, ok := f.resolve(e.Name); ok {
			return sym.kind, sym.label
		}
		return arcOther, ""
	case *ast.CallExpr:
		if label, ok := f.archiveConstructor(e); ok {
			return arcArchive, label
		}
		if f.isBoundedWrapper(e) {
			return arcBounded, ""
		}
		return arcOther, ""
	}
	return arcOther, ""
}

// archiveConstructor recognizes gzip/zlib/flate NewReader and archive/zip
// (*zip.File).Open calls.
func (f *archiveFlow) archiveConstructor(call *ast.CallExpr) (string, bool) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		ident, ok := fun.X.(*ast.Ident)
		if !ok || ident.Obj != nil {
			// Method call on a value (f.Open) is handled below; package
			// selectors must resolve to an import (Obj == nil).
			if fun.Sel.Name == "Open" && f.imports[importZip] != nil {
				return "archive/zip (*zip.File).Open reader", true
			}
			return "", false
		}
		for _, path := range []string{importGzip, importZlib, importFlate} {
			set := f.imports[path]
			if set != nil && set.names[ident.Name] && fun.Sel.Name == "NewReader" {
				return ident.Name + ".NewReader reader", true
			}
		}
		if fun.Sel.Name == "Open" && f.imports[importZip] != nil {
			return "archive/zip (*zip.File).Open reader", true
		}
	case *ast.Ident:
		// Dot imports of compress/{gzip,zlib,flate}.
		for _, path := range []string{importGzip, importZlib, importFlate} {
			set := f.imports[path]
			if set != nil && set.dot && fun.Name == "NewReader" && fun.Obj == nil {
				return defaultImportName(path) + ".NewReader reader", true
			}
		}
	}
	return "", false
}

func (f *archiveFlow) isBoundedWrapper(expr ast.Expr) bool {
	call, ok := stripParens(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		ident, ok := fun.X.(*ast.Ident)
		if !ok || ident.Obj != nil {
			return false
		}
		if f.isImportedName(ident.Name, importIO) && fun.Sel.Name == "LimitReader" {
			return true
		}
		if f.isImportedName(ident.Name, importExt) && fun.Sel.Name == "ReadBounded" {
			return true
		}
		if f.isImportedName(ident.Name, importPluginkit) {
			switch fun.Sel.Name {
			case "GunzipBounded", "GunzipBytesBounded", "ReadZipFileBounded":
				return true
			}
		}
	case *ast.Ident:
		if fun.Obj != nil {
			return false
		}
		if set := f.imports[importIO]; set != nil && set.dot && fun.Name == "LimitReader" {
			return true
		}
		if set := f.imports[importExt]; set != nil && set.dot && fun.Name == "ReadBounded" {
			return true
		}
		if set := f.imports[importPluginkit]; set != nil && set.dot {
			switch fun.Name {
			case "GunzipBounded", "GunzipBytesBounded", "ReadZipFileBounded":
				return true
			}
		}
	}
	return false
}

func (f *archiveFlow) isImportedName(name, path string) bool {
	set := f.imports[path]
	return set != nil && set.names[name]
}

// sinkCallName returns ReadAll/Copy/CopyBuffer for recognized io calls.
// io.CopyN is intentionally excluded: it is itself a bounded consumer.
func (f *archiveFlow) sinkCallName(call *ast.CallExpr) (name string, srcArg int, ok bool) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		ident, isIdent := fun.X.(*ast.Ident)
		if !isIdent || ident.Obj != nil {
			return "", 0, false
		}
		if !f.isImportedName(ident.Name, importIO) {
			return "", 0, false
		}
		switch fun.Sel.Name {
		case "ReadAll":
			return "ReadAll", 0, true
		case "Copy", "CopyBuffer":
			return fun.Sel.Name, 1, true
		}
	case *ast.Ident:
		set := f.imports[importIO]
		if set == nil || !set.dot || fun.Obj != nil {
			return "", 0, false
		}
		switch fun.Name {
		case "ReadAll":
			return "ReadAll", 0, true
		case "Copy", "CopyBuffer":
			return fun.Name, 1, true
		}
	}
	return "", 0, false
}

func (f *archiveFlow) checkSink(call *ast.CallExpr) {
	name, srcArg, ok := f.sinkCallName(call)
	if !ok || len(call.Args) <= srcArg {
		return
	}
	src := stripParens(call.Args[srcArg])

	// An explicitly bounded wrapper at the call site is safe.
	if f.isBoundedWrapper(src) {
		return
	}

	kind, label := f.originOf(src)
	if kind != arcArchive {
		return
	}
	line := f.fset.Position(call.Pos()).Line
	if label == "" {
		label = "archive reader"
	}
	target := label
	if ident, ok := src.(*ast.Ident); ok {
		target = fmt.Sprintf("alias %s of %s", ident.Name, label)
	}
	f.findings = append(f.findings, Finding{
		File: f.relPath,
		Line: line,
		Kind: KindUnboundedArchiveRead,
		Detail: fmt.Sprintf(
			"io.%s on %s without a size limit; wrap it with io.LimitReader, io.CopyN, ext.ReadBounded, or pluginkit.GunzipBytesBounded/ReadZipFileBounded",
			name, target,
		),
	})
}

func (f *archiveFlow) scanFuncLit(lit *ast.FuncLit) {
	// Closures capture enclosing bindings; clone the current scope stack and
	// append a fresh function scope for the literal's parameters/results.
	child := &archiveFlow{
		fset:      f.fset,
		relPath:   f.relPath,
		imports:   f.imports,
		nextSymID: f.nextSymID,
		scopes:    append(cloneArcScopes(f.scopes), map[string]*arcSym{}),
	}
	if lit.Type != nil {
		child.registerFieldList(lit.Type.Params)
		child.registerFieldList(lit.Type.Results)
	}
	child.walkFunctionBody(lit.Body)
	f.nextSymID = child.nextSymID
	f.findings = append(f.findings, child.findings...)
}

func cloneArcScopes(scopes []map[string]*arcSym) []map[string]*arcSym {
	out := make([]map[string]*arcSym, 0, len(scopes))
	for _, scope := range scopes {
		cp := make(map[string]*arcSym, len(scope))
		for name, sym := range scope {
			v := *sym
			cp[name] = &v
		}
		out = append(out, cp)
	}
	return out
}

// readArchiveBaselineAtBase resolves the base revision and reads the baseline
// from that tree. It fail-closes when the base ref is not a commit or the
// baseline blob exists but cannot be read or parsed. The third result is
// false only when git ls-tree confirms the baseline path is absent at base
// (the PR introducing the ratchet); blob:none partial clones are supported
// because ls-tree reads the tree rather than blob content.
func readArchiveBaselineAtBase(repoRoot, baseRef string) (Baseline, bool, error) {
	baseRef = strings.TrimSpace(baseRef)
	if baseRef == "" {
		return Baseline{}, false, nil
	}
	if err := gitRun(repoRoot, "cat-file", "-e", baseRef+"^{commit}"); err != nil {
		return Baseline{}, false, fmt.Errorf("base revision %q is not a commit: %w", baseRef, err)
	}

	lsOut, err := exec.Command("git", "-C", repoRoot, "ls-tree", baseRef, "--", ArchiveBaselinePath).Output()
	if err != nil {
		return Baseline{}, false, fmt.Errorf("git ls-tree %s at %s: %w", ArchiveBaselinePath, baseRef, err)
	}
	if len(bytes.TrimSpace(lsOut)) == 0 {
		return Baseline{}, false, nil
	}

	raw, err := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+ArchiveBaselinePath).Output()
	if err != nil {
		return Baseline{}, false, fmt.Errorf("read %s at %s: %w", ArchiveBaselinePath, baseRef, err)
	}
	var b Baseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return Baseline{}, false, fmt.Errorf("parse %s at %s: %w", ArchiveBaselinePath, baseRef, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, true, nil
}

func gitRun(repoRoot string, args ...string) error {
	cmd := exec.Command("git", append([]string{"-C", repoRoot}, args...)...)
	return cmd.Run()
}
