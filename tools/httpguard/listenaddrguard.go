// listenaddrguard.go enforces that extension listeners bind to loopback
// addresses unless an extension explicitly owns a network-facing service.
// It recognizes net.Listen, net.ListenConfig.Listen, http.ListenAndServe and
// http.ListenAndServeTLS, keyed http.Server.Addr fields, and assignments to
// srv.Addr on a provably http.Server value.
//
// The scanner follows the file's real net, net/http and fmt import aliases,
// dot imports and lexical shadowing. It keeps abstract address values through
// local assignments, net.JoinHostPort and simple fmt.Sprintf constructions,
// merges branch paths conservatively, and never writes a value observed
// inside a closure back to an outer scope.
package httpguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	// ListenAddrGuardKindWildcard classifies a listener bound to an unspecified host.
	ListenAddrGuardKindWildcard FindingKind = "listenaddrguard_wildcard_listen"

	// ListenAddrGuardBaselineFilename is the shrink-only baseline file name.
	ListenAddrGuardBaselineFilename = "wildcard_listen_baseline.json"

	// ListenAddrGuardBaselinePath is the repository-relative baseline path.
	ListenAddrGuardBaselinePath = "tools/httpguard/" + ListenAddrGuardBaselineFilename

	listenAddrGuardUpdateEnv = "UPDATE_LISTENADDRGUARD_BASELINE"
)

const listenAddrGuardBaselineDescription = "Shrink-only baseline of wildcard or empty-host listeners in extensions/ non-test Go code: net.Listen and net.ListenConfig.Listen for TCP/UDP/IP networks, http.ListenAndServe/ListenAndServeTLS, http.Server literals with Addr, and proven http.Server Addr assignments. Loopback addresses (127.0.0.0/8, ::1 and localhost) and runtime-only configuration or function parameters without a wildcard fallback are allowed. Entries here are deliberately retained for explicitly network-facing services, avoided directories or open-PR collisions. Counts may stay the same or decrease, never increase; files not listed allow 0."

type listenAddrGuardAddressClass int

const (
	listenAddrGuardAddressUnknown listenAddrGuardAddressClass = iota
	listenAddrGuardAddressWildcard
	listenAddrGuardAddressLoopback
	listenAddrGuardAddressOther
)

type listenAddrGuardAddress struct {
	class listenAddrGuardAddressClass
	text  string
	known bool
}

type listenAddrGuardServerType int

const (
	listenAddrGuardTypeUnknown listenAddrGuardServerType = iota
	listenAddrGuardTypeHTTPServer
	listenAddrGuardTypeNetListenConfig
)

type listenAddrGuardScope struct {
	parent  *listenAddrGuardScope
	objects map[*ast.Object]bool
	names   map[string]*ast.Object
}

type listenAddrGuardImports struct {
	names map[string]string
	dot   map[string]bool
}

type listenAddrGuardFlow struct {
	fset    *token.FileSet
	relPath string

	imports listenAddrGuardImports

	constIndex      map[string]listenAddrGuardAddress
	ambiguousConsts map[string]bool

	findings []Finding
	seen     map[string]bool

	scope *listenAddrGuardScope

	values map[*ast.Object]listenAddrGuardAddress
	types  map[*ast.Object]listenAddrGuardServerType
	fields map[*ast.Object]map[string]listenAddrGuardAddress
}

// ListenAddrGuardScanFile parses one Go source buffer and returns every
// wildcard-listener finding.
func ListenAddrGuardScanFile(relPath string, src []byte) ([]Finding, error) {
	return listenAddrGuardScanFile(relPath, src, nil, nil)
}

func listenAddrGuardScanFile(relPath string, src []byte, constIndex map[string]listenAddrGuardAddress, ambiguousConsts map[string]bool) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return listenAddrGuardScanAST(fset, relPath, file, constIndex, ambiguousConsts), nil
}

// ListenAddrGuardScanExtensionsDir walks extensions/ under repoRoot and
// returns findings for all non-test Go files, excluding testdata directories.
func ListenAddrGuardScanExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	filesByDir := map[string][]string{}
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
		dir := filepath.ToSlash(filepath.Dir(rel))
		filesByDir[dir] = append(filesByDir[dir], rel)
		checked++
		return nil
	})
	if err != nil {
		return nil, checked, err
	}

	var dirs []string
	for dir := range filesByDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)

	var findings []Finding
	for _, dir := range dirs {
		constIndex, ambiguousConsts, err := listenAddrGuardBuildConstIndex(repoRoot, filesByDir[dir])
		if err != nil {
			return nil, checked, err
		}
		for _, rel := range filesByDir[dir] {
			src, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
			if err != nil {
				return nil, checked, err
			}
			fileFindings, err := listenAddrGuardScanFile(rel, src, constIndex, ambiguousConsts)
			if err != nil {
				return nil, checked, err
			}
			findings = append(findings, fileFindings...)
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

// ListenAddrGuardEvaluateBaseline compares findings with a shrink-only
// baseline. Both excess findings and stale allowance are blocking.
func ListenAddrGuardEvaluateBaseline(findings []Finding, baseline map[string]int) []string {
	actual := CountByFile(findings)
	byFile := make(map[string][]Finding)
	for _, finding := range findings {
		byFile[finding.File] = append(byFile[finding.File], finding)
	}

	seen := make(map[string]bool, len(actual)+len(baseline))
	var files []string
	for file := range actual {
		seen[file] = true
		files = append(files, file)
	}
	for file := range baseline {
		if !seen[file] {
			files = append(files, file)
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
			for _, finding := range byFile[file] {
				details = append(details, finding.String())
			}
			problems = append(problems, fmt.Sprintf(
				"%s: found %d wildcard listener(s), baseline allows %d (%s); bind loopback (127.0.0.1 or ::1) unless the service is explicitly network-facing and recorded in %s",
				file, got, limit, strings.Join(details, "; "), ListenAddrGuardBaselineFilename,
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_LISTENADDRGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, ListenAddrGuardBaselineFilename,
			))
		}
	}
	return problems
}

func listenAddrGuardScanAST(fset *token.FileSet, relPath string, file *ast.File, constIndex map[string]listenAddrGuardAddress, ambiguousConsts map[string]bool) []Finding {
	if constIndex == nil {
		constIndex = map[string]listenAddrGuardAddress{}
	}
	if ambiguousConsts == nil {
		ambiguousConsts = map[string]bool{}
	}
	flow := listenAddrGuardNewFlow(fset, relPath, constIndex, ambiguousConsts)
	flow.listenAddrGuardCollectImports(file)
	flow.listenAddrGuardBuildLocalConstIndex(file)

	// Package-level functions occupy the file scope even when declared after
	// the current function. Local identifiers still obey declaration order.
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name != nil && fn.Name.Obj != nil {
			flow.listenAddrGuardDeclareObject(fn.Name.Obj, fn.Name.Name, listenAddrGuardAddress{}, listenAddrGuardTypeUnknown)
		}
	}

	// Package-level declarations are analyzed before functions so forward
	// references to var types and constant values are available.
	for _, decl := range file.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok {
			flow.listenAddrGuardScanGenDecl(gen, true)
		}
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			flow.listenAddrGuardScanFuncDecl(fn)
		}
	}
	return flow.findings
}

func listenAddrGuardNewFlow(fset *token.FileSet, relPath string, constIndex map[string]listenAddrGuardAddress, ambiguousConsts map[string]bool) *listenAddrGuardFlow {
	if constIndex == nil {
		constIndex = map[string]listenAddrGuardAddress{}
	}
	if ambiguousConsts == nil {
		ambiguousConsts = map[string]bool{}
	}
	return &listenAddrGuardFlow{
		fset:    fset,
		relPath: relPath,
		imports: listenAddrGuardImports{
			names: map[string]string{},
			dot:   map[string]bool{},
		},
		constIndex:      constIndex,
		ambiguousConsts: ambiguousConsts,
		seen:            map[string]bool{},
		values:          map[*ast.Object]listenAddrGuardAddress{},
		types:           map[*ast.Object]listenAddrGuardServerType{},
		fields:          map[*ast.Object]map[string]listenAddrGuardAddress{},
		scope: &listenAddrGuardScope{
			objects: map[*ast.Object]bool{},
			names:   map[string]*ast.Object{},
		},
	}
}

type listenAddrGuardConstRef struct {
	flow          *listenAddrGuardFlow
	name          string
	value         ast.Expr
	resolved      listenAddrGuardAddress
	resolvedKnown bool
}

func listenAddrGuardBuildConstIndex(repoRoot string, relPaths []string) (map[string]listenAddrGuardAddress, map[string]bool, error) {
	index := map[string]listenAddrGuardAddress{}
	ambiguous := map[string]bool{}
	var refs []listenAddrGuardConstRef

	for _, rel := range relPaths {
		src, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			return nil, nil, err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, rel, src, 0)
		if err != nil {
			return nil, nil, fmt.Errorf("parse %s: %w", rel, err)
		}
		flow := listenAddrGuardNewFlow(fset, rel, index, ambiguous)
		flow.listenAddrGuardCollectImports(file)
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				valueSpec, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range valueSpec.Names {
					if name == nil || name.Name == "_" || i >= len(valueSpec.Values) {
						continue
					}
					refs = append(refs, listenAddrGuardConstRef{
						flow:  flow,
						name:  name.Name,
						value: valueSpec.Values[i],
					})
				}
			}
		}
	}

	// First pass: resolve forward references to a fixed point. Each definition
	// keeps only its latest value; intermediate values of one expression must
	// not be mistaken for multiple conflicting definitions.
	for round := 0; round <= len(refs); round++ {
		changed := false
		for i := range refs {
			value := refs[i].flow.listenAddrGuardEvalExpr(refs[i].value)
			if !value.known {
				continue
			}
			refs[i].resolved = value
			refs[i].resolvedKnown = true
			old, ok := index[refs[i].name]
			if !ok || old.class != value.class || old.text != value.text {
				changed = true
				index[refs[i].name] = value
			}
		}
		if !changed {
			break
		}
	}

	// Compare final values per source definition. Build-tag-exclusive files
	// can legitimately define the same name differently.
	valuesByName := map[string][]listenAddrGuardAddress{}
	for _, ref := range refs {
		if !ref.resolvedKnown {
			continue
		}
		valuesByName[ref.name] = append(valuesByName[ref.name], ref.resolved)
	}
	for name, values := range valuesByName {
		distinct := map[string]listenAddrGuardAddress{}
		for _, value := range values {
			distinct[fmt.Sprintf("%d:%s", value.class, value.text)] = value
		}
		if len(distinct) > 1 {
			ambiguous[name] = true
		}
	}

	// Second pass: rebuild the index with ambiguous names blocked. Derived
	// constants that depend on an ambiguous name become unknown and are not
	// restored from stale candidate values.
	finalIndex := map[string]listenAddrGuardAddress{}
	for _, ref := range refs {
		ref.flow.constIndex = finalIndex
	}
	for round := 0; round <= len(refs); round++ {
		changed := false
		for _, ref := range refs {
			if ambiguous[ref.name] {
				continue
			}
			value := ref.flow.listenAddrGuardEvalExpr(ref.value)
			if !value.known {
				if _, ok := finalIndex[ref.name]; ok {
					delete(finalIndex, ref.name)
					changed = true
				}
				continue
			}
			old, ok := finalIndex[ref.name]
			if !ok || old.class != value.class || old.text != value.text {
				changed = true
				finalIndex[ref.name] = value
			}
		}
		if !changed {
			break
		}
	}

	return finalIndex, ambiguous, nil
}

func (f *listenAddrGuardFlow) listenAddrGuardBuildLocalConstIndex(file *ast.File) {
	var refs []listenAddrGuardConstRef
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			valueSpec, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range valueSpec.Names {
				if name == nil || name.Name == "_" || i >= len(valueSpec.Values) {
					continue
				}
				refs = append(refs, listenAddrGuardConstRef{
					flow:  f,
					name:  name.Name,
					value: valueSpec.Values[i],
				})
			}
		}
	}

	for round := 0; round <= len(refs); round++ {
		changed := false
		for _, ref := range refs {
			if f.ambiguousConsts[ref.name] {
				delete(f.constIndex, ref.name)
				continue
			}
			value := f.listenAddrGuardEvalExpr(ref.value)
			if !value.known {
				if _, ok := f.constIndex[ref.name]; ok {
					delete(f.constIndex, ref.name)
					changed = true
				}
				continue
			}
			old, ok := f.constIndex[ref.name]
			if !ok || old.class != value.class || old.text != value.text {
				changed = true
				f.constIndex[ref.name] = value
			}
		}
		if !changed {
			break
		}
	}
}

func (f *listenAddrGuardFlow) listenAddrGuardCollectImports(file *ast.File) {
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		switch importPath {
		case "crypto/tls", "fmt", "net", "net/http":
		default:
			continue
		}

		name := filepath.Base(importPath)
		if spec.Name != nil {
			switch spec.Name.Name {
			case "_":
				continue
			case ".":
				f.imports.dot[importPath] = true
				continue
			default:
				name = spec.Name.Name
			}
		}
		f.imports.names[name] = importPath
	}
}

func (f *listenAddrGuardFlow) listenAddrGuardScanGenDecl(decl *ast.GenDecl, packageLevel bool) {
	for _, spec := range decl.Specs {
		valueSpec, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}

		values := make([]listenAddrGuardAddress, len(valueSpec.Values))
		for i, value := range valueSpec.Values {
			f.listenAddrGuardWalkExpr(value)
			values[i] = f.listenAddrGuardEvalExpr(value)
		}

		explicitType := f.listenAddrGuardTypeFromAST(valueSpec.Type)
		for i, name := range valueSpec.Names {
			if name == nil || name.Name == "_" || name.Obj == nil {
				continue
			}
			value := listenAddrGuardAddress{}
			if i < len(values) {
				value = values[i]
			} else if !packageLevel && len(valueSpec.Values) == 0 && listenAddrGuardIsStringType(valueSpec.Type) {
				// Local string variables have the known empty-string zero value.
				// Package-level variables stay unknown because init() may assign them.
				value = listenAddrGuardClassifyAddress("")
			}
			serverType := explicitType
			if serverType == listenAddrGuardTypeUnknown && i < len(valueSpec.Values) {
				serverType = f.listenAddrGuardInferType(valueSpec.Values[i])
			}
			f.listenAddrGuardDeclareObject(name.Obj, name.Name, value, serverType)
		}
	}
}

func (f *listenAddrGuardFlow) listenAddrGuardScanFuncDecl(fn *ast.FuncDecl) {
	saved := f.listenAddrGuardTakeSnapshot()

	f.listenAddrGuardPushScope()
	if fn.Recv != nil {
		f.listenAddrGuardAddFieldList(fn.Recv, false)
	}
	if fn.Type.Params != nil {
		f.listenAddrGuardAddFieldList(fn.Type.Params, false)
	}
	if fn.Type.Results != nil {
		f.listenAddrGuardAddFieldList(fn.Type.Results, true)
	}
	if fn.Body != nil {
		f.listenAddrGuardWalkBlock(fn.Body)
	}
	f.listenAddrGuardPopScope()

	f.listenAddrGuardRestoreState(saved)
}

func (f *listenAddrGuardFlow) listenAddrGuardAddFieldList(fields *ast.FieldList, namedResults bool) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		serverType := f.listenAddrGuardTypeFromAST(field.Type)
		for _, name := range field.Names {
			if name == nil || name.Name == "_" || name.Obj == nil {
				continue
			}
			value := listenAddrGuardAddress{}
			if namedResults && listenAddrGuardIsStringType(field.Type) {
				value = listenAddrGuardClassifyAddress("")
			}
			f.listenAddrGuardDeclareObject(name.Obj, name.Name, value, serverType)
		}
	}
}

func listenAddrGuardIsStringType(expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == "string"
}

func (f *listenAddrGuardFlow) listenAddrGuardPushScope() {
	f.scope = &listenAddrGuardScope{
		parent:  f.scope,
		objects: map[*ast.Object]bool{},
		names:   map[string]*ast.Object{},
	}
}

func (f *listenAddrGuardFlow) listenAddrGuardPopScope() {
	if f.scope == nil || f.scope.parent == nil {
		return
	}
	for obj := range f.scope.objects {
		delete(f.values, obj)
		delete(f.types, obj)
	}
	f.scope = f.scope.parent
}

func (f *listenAddrGuardFlow) listenAddrGuardDeclareObject(obj *ast.Object, name string, value listenAddrGuardAddress, serverType listenAddrGuardServerType) {
	if obj == nil {
		return
	}
	f.scope.objects[obj] = true
	f.scope.names[name] = obj
	f.values[obj] = value
	f.types[obj] = serverType
}

func (f *listenAddrGuardFlow) listenAddrGuardLookupObject(obj *ast.Object) *listenAddrGuardScope {
	if obj == nil {
		return nil
	}
	for scope := f.scope; scope != nil; scope = scope.parent {
		if scope.objects[obj] {
			return scope
		}
	}
	return nil
}

func (f *listenAddrGuardFlow) listenAddrGuardLookupName(name string) *ast.Object {
	for scope := f.scope; scope != nil; scope = scope.parent {
		if obj := scope.names[name]; obj != nil {
			return obj
		}
	}
	return nil
}

func (f *listenAddrGuardFlow) listenAddrGuardWalkBlock(block *ast.BlockStmt) {
	if block == nil {
		return
	}
	f.listenAddrGuardPushScope()
	defer f.listenAddrGuardPopScope()
	for _, stmt := range block.List {
		f.listenAddrGuardWalkStmt(stmt)
	}
}

func (f *listenAddrGuardFlow) listenAddrGuardWalkStmt(stmt ast.Stmt) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		f.listenAddrGuardWalkBlock(s)
	case *ast.ExprStmt:
		f.listenAddrGuardWalkExpr(s.X)
	case *ast.ReturnStmt:
		for _, expr := range s.Results {
			f.listenAddrGuardWalkExpr(expr)
		}
	case *ast.AssignStmt:
		f.listenAddrGuardWalkAssign(s)
	case *ast.DeclStmt:
		if gen, ok := s.Decl.(*ast.GenDecl); ok {
			f.listenAddrGuardScanGenDecl(gen, false)
		}
	case *ast.IfStmt:
		f.listenAddrGuardWalkIf(s)
	case *ast.ForStmt:
		f.listenAddrGuardWalkFor(s)
	case *ast.RangeStmt:
		f.listenAddrGuardWalkRange(s)
	case *ast.SwitchStmt:
		f.listenAddrGuardWalkSwitch(s)
	case *ast.TypeSwitchStmt:
		f.listenAddrGuardWalkTypeSwitch(s)
	case *ast.SelectStmt:
		f.listenAddrGuardWalkSelect(s)
	case *ast.GoStmt:
		f.listenAddrGuardWalkExpr(s.Call)
	case *ast.DeferStmt:
		f.listenAddrGuardWalkExpr(s.Call)
	case *ast.SendStmt:
		f.listenAddrGuardWalkExpr(s.Chan)
		f.listenAddrGuardWalkExpr(s.Value)
	case *ast.IncDecStmt:
		f.listenAddrGuardWalkExpr(s.X)
	case *ast.LabeledStmt:
		f.listenAddrGuardWalkStmt(s.Stmt)
	case *ast.BranchStmt:
	case *ast.EmptyStmt:
	default:
		// Keep unknown statement nodes covered while still isolating closures.
		f.listenAddrGuardWalkNode(stmt)
	}
}

func (f *listenAddrGuardFlow) listenAddrGuardWalkNode(node ast.Node) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if n == nil {
			return true
		}
		if lit, ok := n.(*ast.FuncLit); ok {
			f.listenAddrGuardAnalyzeFuncLit(lit)
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			f.listenAddrGuardCheckCall(call)
		}
		if composite, ok := n.(*ast.CompositeLit); ok {
			f.listenAddrGuardCheckComposite(composite)
		}
		return true
	})
}

func (f *listenAddrGuardFlow) listenAddrGuardWalkExpr(expr ast.Expr) {
	f.listenAddrGuardWalkNode(expr)
}

func (f *listenAddrGuardFlow) listenAddrGuardWalkAssign(stmt *ast.AssignStmt) {
	values := make([]listenAddrGuardAddress, len(stmt.Rhs))
	for i, rhs := range stmt.Rhs {
		f.listenAddrGuardWalkExpr(rhs)
		values[i] = f.listenAddrGuardEvalExpr(rhs)
	}

	for i, lhs := range stmt.Lhs {
		f.listenAddrGuardWalkExpr(lhs)
		value := listenAddrGuardAddress{}
		if i < len(values) {
			value = values[i]
		}

		switch target := lhs.(type) {
		case *ast.Ident:
			if target.Name == "_" || target.Obj == nil {
				continue
			}
			rhsExpr := listenAddrGuardRHSAt(stmt.Rhs, i)
			switch stmt.Tok {
			case token.DEFINE:
				// In a short declaration with at least one new name, an existing
				// object in the same scope can be reused. Its old field cache must
				// not survive the new initializer.
				delete(f.fields, target.Obj)
				serverType := f.listenAddrGuardInferType(rhsExpr)
				f.listenAddrGuardDeclareObject(target.Obj, target.Name, value, serverType)
			case token.ASSIGN:
				if scope := f.listenAddrGuardLookupObject(target.Obj); scope != nil {
					f.values[target.Obj] = value
					if serverType := f.listenAddrGuardInferType(rhsExpr); serverType != listenAddrGuardTypeUnknown {
						f.types[target.Obj] = serverType
					}
					// The previous server object's field cache no longer describes
					// the value assigned to the variable.
					delete(f.fields, target.Obj)
				} else {
					f.listenAddrGuardDeclareObject(target.Obj, target.Name, value, f.listenAddrGuardInferType(rhsExpr))
				}
			case token.ADD_ASSIGN:
				if f.listenAddrGuardLookupObject(target.Obj) != nil {
					old := f.values[target.Obj]
					f.values[target.Obj] = listenAddrGuardConcatAddress(old, value)
				}
			}
		case *ast.SelectorExpr:
			f.listenAddrGuardCheckAddrAssignment(target, stmt, i, value)
		}
	}
}

func listenAddrGuardRHSAt(rhs []ast.Expr, index int) ast.Expr {
	if index < len(rhs) {
		return rhs[index]
	}
	return nil
}

func (f *listenAddrGuardFlow) listenAddrGuardCheckAddrAssignment(sel *ast.SelectorExpr, stmt *ast.AssignStmt, index int, rhsValue listenAddrGuardAddress) {
	if sel.Sel == nil || sel.Sel.Name != "Addr" {
		return
	}
	if f.listenAddrGuardTypeOfExpr(sel.X) != listenAddrGuardTypeHTTPServer {
		return
	}

	old := f.listenAddrGuardFieldValue(sel)
	value := rhsValue
	switch stmt.Tok {
	case token.ASSIGN:
	case token.ADD_ASSIGN:
		value = listenAddrGuardConcatAddress(old, rhsValue)
	default:
		return
	}
	f.listenAddrGuardSetField(sel, value)
	if value.class != listenAddrGuardAddressWildcard {
		return
	}

	pos := sel.Sel.Pos()
	if index < len(stmt.Rhs) {
		pos = stmt.Rhs[index].Pos()
	}
	f.listenAddrGuardAddFinding(pos, fmt.Sprintf("srv.Addr assignment %q", value.text))
}

func (f *listenAddrGuardFlow) listenAddrGuardFieldObject(sel *ast.SelectorExpr) *ast.Object {
	ident, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil
	}
	return ident.Obj
}

func (f *listenAddrGuardFlow) listenAddrGuardFieldValue(sel *ast.SelectorExpr) listenAddrGuardAddress {
	obj := f.listenAddrGuardFieldObject(sel)
	if obj == nil || f.fields == nil {
		return listenAddrGuardAddress{}
	}
	return f.fields[obj][sel.Sel.Name]
}

func (f *listenAddrGuardFlow) listenAddrGuardSetField(sel *ast.SelectorExpr, value listenAddrGuardAddress) {
	obj := f.listenAddrGuardFieldObject(sel)
	if obj == nil || sel.Sel == nil {
		return
	}
	if f.fields == nil {
		f.fields = map[*ast.Object]map[string]listenAddrGuardAddress{}
	}
	if f.fields[obj] == nil {
		f.fields[obj] = map[string]listenAddrGuardAddress{}
	}
	f.fields[obj][sel.Sel.Name] = value
}

func listenAddrGuardConcatAddress(left, right listenAddrGuardAddress) listenAddrGuardAddress {
	if !left.known {
		return listenAddrGuardAddress{}
	}
	if right.known {
		return listenAddrGuardClassifyAddress(left.text + right.text)
	}
	// An unknown right operand may supply the host when the left side is only
	// the empty string. A colon or known host prefix already fixes the host.
	if strings.TrimSpace(left.text) == "" {
		return listenAddrGuardAddress{}
	}
	return listenAddrGuardClassifyAddress(left.text)
}

type listenAddrGuardSnapshot struct {
	values map[*ast.Object]listenAddrGuardAddress
	types  map[*ast.Object]listenAddrGuardServerType
	fields map[*ast.Object]map[string]listenAddrGuardAddress
}

func (f *listenAddrGuardFlow) listenAddrGuardTakeSnapshot() listenAddrGuardSnapshot {
	return listenAddrGuardSnapshot{
		values: listenAddrGuardCloneValues(f.values),
		types:  listenAddrGuardCloneTypes(f.types),
		fields: listenAddrGuardCloneFields(f.fields),
	}
}

func (f *listenAddrGuardFlow) listenAddrGuardRestoreState(state listenAddrGuardSnapshot) {
	f.values = listenAddrGuardCloneValues(state.values)
	f.types = listenAddrGuardCloneTypes(state.types)
	f.fields = listenAddrGuardCloneFields(state.fields)
}

func listenAddrGuardMergeSnapshots(states ...listenAddrGuardSnapshot) listenAddrGuardSnapshot {
	var valueMaps []map[*ast.Object]listenAddrGuardAddress
	var typeMaps []map[*ast.Object]listenAddrGuardServerType
	var fieldMaps []map[*ast.Object]map[string]listenAddrGuardAddress
	for _, state := range states {
		valueMaps = append(valueMaps, state.values)
		typeMaps = append(typeMaps, state.types)
		fieldMaps = append(fieldMaps, state.fields)
	}
	return listenAddrGuardSnapshot{
		values: listenAddrGuardMergeMaps(valueMaps...),
		types:  listenAddrGuardMergeTypeMaps(typeMaps...),
		fields: listenAddrGuardMergeFields(fieldMaps...),
	}
}

func listenAddrGuardDeleteScopeObjects(state listenAddrGuardSnapshot, scope *listenAddrGuardScope) {
	if scope == nil {
		return
	}
	for obj := range scope.objects {
		delete(state.values, obj)
		delete(state.types, obj)
		delete(state.fields, obj)
	}
}

func listenAddrGuardStatesEqual(a, b listenAddrGuardSnapshot) bool {
	return listenAddrGuardAddressesEqualMaps(a.values, b.values) &&
		listenAddrGuardTypesEqualMaps(a.types, b.types) &&
		listenAddrGuardFieldsEqualMaps(a.fields, b.fields)
}

func listenAddrGuardAddressesEqualMaps(a, b map[*ast.Object]listenAddrGuardAddress) bool {
	if len(a) != len(b) {
		return false
	}
	for obj, av := range a {
		bv, ok := b[obj]
		if !ok || av.class != bv.class || av.text != bv.text || av.known != bv.known {
			return false
		}
	}
	return true
}

func listenAddrGuardTypesEqualMaps(a, b map[*ast.Object]listenAddrGuardServerType) bool {
	if len(a) != len(b) {
		return false
	}
	for obj, av := range a {
		if bv, ok := b[obj]; !ok || av != bv {
			return false
		}
	}
	return true
}

func listenAddrGuardFieldsEqualMaps(a, b map[*ast.Object]map[string]listenAddrGuardAddress) bool {
	if len(a) != len(b) {
		return false
	}
	for obj, af := range a {
		bf, ok := b[obj]
		if !ok || len(af) != len(bf) {
			return false
		}
		for field, av := range af {
			bv, ok := bf[field]
			if !ok || av.class != bv.class || av.text != bv.text || av.known != bv.known {
				return false
			}
		}
	}
	return true
}

func (f *listenAddrGuardFlow) listenAddrGuardWalkIf(stmt *ast.IfStmt) {
	f.listenAddrGuardPushScope()
	branchScope := f.scope
	if stmt.Init != nil {
		f.listenAddrGuardWalkStmt(stmt.Init)
	}
	f.listenAddrGuardWalkExpr(stmt.Cond)
	base := f.listenAddrGuardTakeSnapshot()

	var states []listenAddrGuardSnapshot
	f.listenAddrGuardRestoreState(base)
	f.listenAddrGuardWalkBlock(stmt.Body)
	states = append(states, f.listenAddrGuardTakeSnapshot())

	if stmt.Else != nil {
		f.listenAddrGuardRestoreState(base)
		switch elseStmt := stmt.Else.(type) {
		case *ast.BlockStmt:
			f.listenAddrGuardWalkBlock(elseStmt)
		case *ast.IfStmt:
			f.listenAddrGuardWalkIf(elseStmt)
		}
		states = append(states, f.listenAddrGuardTakeSnapshot())
	} else {
		// When there is no else, the unchanged path is possible.
		states = append(states, base)
	}

	merged := listenAddrGuardMergeSnapshots(states...)
	listenAddrGuardDeleteScopeObjects(merged, branchScope)
	f.listenAddrGuardPopScope()
	f.listenAddrGuardRestoreState(merged)
}

func (f *listenAddrGuardFlow) listenAddrGuardWalkFor(stmt *ast.ForStmt) {
	f.listenAddrGuardPushScope()
	loopScope := f.scope
	if stmt.Init != nil {
		f.listenAddrGuardWalkStmt(stmt.Init)
	}
	f.listenAddrGuardWalkExpr(stmt.Cond)
	base := f.listenAddrGuardTakeSnapshot()

	state := base
	var final listenAddrGuardSnapshot
	for round := 0; round < 16; round++ {
		f.listenAddrGuardRestoreState(state)
		f.listenAddrGuardWalkBlock(stmt.Body)
		body := f.listenAddrGuardTakeSnapshot()

		if stmt.Post != nil {
			f.listenAddrGuardRestoreState(body)
			f.listenAddrGuardWalkStmt(stmt.Post)
		}
		next := f.listenAddrGuardTakeSnapshot()
		final = next
		if listenAddrGuardStatesEqual(state, next) {
			break
		}
		state = next
	}

	// The loop may execute zero times, so keep the pre-body state too.
	merged := listenAddrGuardMergeSnapshots(base, final)
	listenAddrGuardDeleteScopeObjects(merged, loopScope)
	f.listenAddrGuardPopScope()
	f.listenAddrGuardRestoreState(merged)
}

func (f *listenAddrGuardFlow) listenAddrGuardWalkRange(stmt *ast.RangeStmt) {
	f.listenAddrGuardPushScope()
	loopScope := f.scope
	f.listenAddrGuardWalkExpr(stmt.X)
	if key, ok := stmt.Key.(*ast.Ident); ok && key.Name != "_" && key.Obj != nil {
		f.listenAddrGuardDeclareObject(key.Obj, key.Name, listenAddrGuardAddress{}, listenAddrGuardTypeUnknown)
	}
	if value, ok := stmt.Value.(*ast.Ident); ok && value.Name != "_" && value.Obj != nil {
		f.listenAddrGuardDeclareObject(value.Obj, value.Name, listenAddrGuardAddress{}, listenAddrGuardTypeUnknown)
	}
	base := f.listenAddrGuardTakeSnapshot()

	state := base
	var final listenAddrGuardSnapshot
	for round := 0; round < 16; round++ {
		f.listenAddrGuardRestoreState(state)
		f.listenAddrGuardWalkBlock(stmt.Body)
		next := f.listenAddrGuardTakeSnapshot()
		final = next
		if listenAddrGuardStatesEqual(state, next) {
			break
		}
		state = next
	}

	merged := listenAddrGuardMergeSnapshots(base, final)
	listenAddrGuardDeleteScopeObjects(merged, loopScope)
	f.listenAddrGuardPopScope()
	f.listenAddrGuardRestoreState(merged)
}

func (f *listenAddrGuardFlow) listenAddrGuardWalkSwitch(stmt *ast.SwitchStmt) {
	f.listenAddrGuardPushScope()
	switchScope := f.scope
	if stmt.Init != nil {
		f.listenAddrGuardWalkStmt(stmt.Init)
	}
	f.listenAddrGuardWalkExpr(stmt.Tag)
	base := f.listenAddrGuardTakeSnapshot()

	var states []listenAddrGuardSnapshot
	hasDefault := false
	for _, item := range stmt.Body.List {
		clause, ok := item.(*ast.CaseClause)
		if !ok {
			continue
		}
		if len(clause.List) == 0 {
			hasDefault = true
		}
		f.listenAddrGuardRestoreState(base)
		f.listenAddrGuardPushScope()
		for _, expr := range clause.List {
			f.listenAddrGuardWalkExpr(expr)
		}
		for _, bodyStmt := range clause.Body {
			f.listenAddrGuardWalkStmt(bodyStmt)
		}
		f.listenAddrGuardPopScope()
		states = append(states, f.listenAddrGuardTakeSnapshot())
	}
	if !hasDefault {
		// Without default, an unmatched switch value leaves state unchanged.
		states = append(states, base)
	}

	merged := listenAddrGuardMergeSnapshots(states...)
	listenAddrGuardDeleteScopeObjects(merged, switchScope)
	f.listenAddrGuardPopScope()
	f.listenAddrGuardRestoreState(merged)
}

func (f *listenAddrGuardFlow) listenAddrGuardWalkTypeSwitch(stmt *ast.TypeSwitchStmt) {
	f.listenAddrGuardPushScope()
	switchScope := f.scope
	if stmt.Init != nil {
		f.listenAddrGuardWalkStmt(stmt.Init)
	}
	if assign, ok := stmt.Assign.(*ast.AssignStmt); ok {
		f.listenAddrGuardWalkAssign(assign)
	} else if exprStmt, ok := stmt.Assign.(*ast.ExprStmt); ok {
		f.listenAddrGuardWalkExpr(exprStmt.X)
	} else {
		f.listenAddrGuardWalkStmt(stmt.Assign)
	}
	base := f.listenAddrGuardTakeSnapshot()

	var states []listenAddrGuardSnapshot
	hasDefault := false
	for _, item := range stmt.Body.List {
		clause, ok := item.(*ast.CaseClause)
		if !ok {
			continue
		}
		if len(clause.List) == 0 {
			hasDefault = true
		}
		f.listenAddrGuardRestoreState(base)
		f.listenAddrGuardPushScope()
		for _, expr := range clause.List {
			f.listenAddrGuardWalkExpr(expr)
		}
		for _, bodyStmt := range clause.Body {
			f.listenAddrGuardWalkStmt(bodyStmt)
		}
		f.listenAddrGuardPopScope()
		states = append(states, f.listenAddrGuardTakeSnapshot())
	}
	if !hasDefault {
		states = append(states, base)
	}

	merged := listenAddrGuardMergeSnapshots(states...)
	listenAddrGuardDeleteScopeObjects(merged, switchScope)
	f.listenAddrGuardPopScope()
	f.listenAddrGuardRestoreState(merged)
}

func (f *listenAddrGuardFlow) listenAddrGuardWalkSelect(stmt *ast.SelectStmt) {
	base := f.listenAddrGuardTakeSnapshot()
	var states []listenAddrGuardSnapshot
	hasDefault := false
	for _, item := range stmt.Body.List {
		clause, ok := item.(*ast.CommClause)
		if !ok {
			continue
		}
		if clause.Comm == nil {
			hasDefault = true
		}
		f.listenAddrGuardRestoreState(base)
		f.listenAddrGuardPushScope()
		if clause.Comm != nil {
			f.listenAddrGuardWalkStmt(clause.Comm)
		}
		for _, bodyStmt := range clause.Body {
			f.listenAddrGuardWalkStmt(bodyStmt)
		}
		f.listenAddrGuardPopScope()
		states = append(states, f.listenAddrGuardTakeSnapshot())
	}
	if !hasDefault {
		states = append(states, base)
	}
	f.listenAddrGuardRestoreState(listenAddrGuardMergeSnapshots(states...))
}

func (f *listenAddrGuardFlow) listenAddrGuardAnalyzeFuncLit(lit *ast.FuncLit) {
	saved := f.listenAddrGuardTakeSnapshot()

	f.listenAddrGuardPushScope()
	if lit.Type != nil {
		f.listenAddrGuardAddFieldList(lit.Type.Params, false)
		f.listenAddrGuardAddFieldList(lit.Type.Results, true)
	}
	f.listenAddrGuardWalkBlock(lit.Body)
	f.listenAddrGuardPopScope()

	// Writes inside a closure are analyzed for findings but never mutate the
	// outer frame's concrete values.
	f.listenAddrGuardRestoreState(saved)
}

func (f *listenAddrGuardFlow) listenAddrGuardCheckComposite(lit *ast.CompositeLit) {
	if !f.listenAddrGuardIsHTTPType(lit.Type) {
		return
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok || key.Name != "Addr" {
			continue
		}
		address := f.listenAddrGuardEvalExpr(kv.Value)
		if address.class != listenAddrGuardAddressWildcard {
			continue
		}
		f.listenAddrGuardAddFinding(kv.Value.Pos(), fmt.Sprintf("http.Server Addr %q", address.text))
	}
}

func (f *listenAddrGuardFlow) listenAddrGuardCheckCall(call *ast.CallExpr) {
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		switch {
		case f.listenAddrGuardIsPackageSelector(fn.X, "net") && (fn.Sel.Name == "Listen" || fn.Sel.Name == "ListenPacket"):
			f.listenAddrGuardCheckNetListen(call, 0, 1)
		case f.listenAddrGuardIsPackageSelector(fn.X, "crypto/tls") && fn.Sel.Name == "Listen":
			f.listenAddrGuardCheckNetListen(call, 0, 1)
		case f.listenAddrGuardIsPackageSelector(fn.X, "net/http") && fn.Sel.Name == "ListenAndServe":
			f.listenAddrGuardCheckHTTPListen(call, 0, "http.ListenAndServe")
		case f.listenAddrGuardIsPackageSelector(fn.X, "net/http") && fn.Sel.Name == "ListenAndServeTLS":
			f.listenAddrGuardCheckHTTPListen(call, 0, "http.ListenAndServeTLS")
		case (fn.Sel.Name == "Listen" || fn.Sel.Name == "ListenPacket") && f.listenAddrGuardTypeOfExpr(fn.X) == listenAddrGuardTypeNetListenConfig:
			f.listenAddrGuardCheckNetListen(call, 1, 2)
		}
	case *ast.Ident:
		switch {
		case f.listenAddrGuardIsDotImported("net", fn.Name) && (fn.Name == "Listen" || fn.Name == "ListenPacket"):
			f.listenAddrGuardCheckNetListen(call, 0, 1)
		case f.listenAddrGuardIsDotImported("crypto/tls", fn.Name) && fn.Name == "Listen":
			f.listenAddrGuardCheckNetListen(call, 0, 1)
		case f.listenAddrGuardIsDotImported("net/http", fn.Name) && fn.Name == "ListenAndServe":
			f.listenAddrGuardCheckHTTPListen(call, 0, "ListenAndServe")
		case f.listenAddrGuardIsDotImported("net/http", fn.Name) && fn.Name == "ListenAndServeTLS":
			f.listenAddrGuardCheckHTTPListen(call, 0, "ListenAndServeTLS")
		}
	}
}

func (f *listenAddrGuardFlow) listenAddrGuardCheckNetListen(call *ast.CallExpr, networkIndex, addressIndex int) {
	if len(call.Args) <= addressIndex {
		return
	}
	network := listenAddrGuardAddress{}
	if networkIndex < len(call.Args) {
		network = f.listenAddrGuardEvalExpr(call.Args[networkIndex])
	}
	if !listenAddrGuardIsTCPNetwork(network) {
		return
	}
	address := f.listenAddrGuardEvalExpr(call.Args[addressIndex])
	if address.class != listenAddrGuardAddressWildcard {
		return
	}
	f.listenAddrGuardAddFinding(call.Args[addressIndex].Pos(), fmt.Sprintf("net.Listen(%q, %q)", network.text, address.text))
}

func (f *listenAddrGuardFlow) listenAddrGuardCheckHTTPListen(call *ast.CallExpr, addressIndex int, sink string) {
	if len(call.Args) <= addressIndex {
		return
	}
	address := f.listenAddrGuardEvalExpr(call.Args[addressIndex])
	if address.class != listenAddrGuardAddressWildcard {
		return
	}
	f.listenAddrGuardAddFinding(call.Args[addressIndex].Pos(), fmt.Sprintf("%s(%q)", sink, address.text))
}

func (f *listenAddrGuardFlow) listenAddrGuardIsPackageSelector(expr ast.Expr, importPath string) bool {
	ident, ok := expr.(*ast.Ident)
	if !ok {
		return false
	}
	if ident.Obj != nil && f.listenAddrGuardLookupObject(ident.Obj) != nil {
		return false
	}
	if f.listenAddrGuardLookupName(ident.Name) != nil {
		return false
	}
	return f.imports.names[ident.Name] == importPath
}

func (f *listenAddrGuardFlow) listenAddrGuardIsDotImported(importPath, name string) bool {
	if f.listenAddrGuardLookupName(name) != nil {
		return false
	}
	return f.imports.dot[importPath]
}

func (f *listenAddrGuardFlow) listenAddrGuardIsHTTPType(expr ast.Expr) bool {
	return f.listenAddrGuardTypeFromAST(expr) == listenAddrGuardTypeHTTPServer
}

func (f *listenAddrGuardFlow) listenAddrGuardTypeFromAST(expr ast.Expr) listenAddrGuardServerType {
	for {
		switch t := expr.(type) {
		case *ast.ParenExpr:
			expr = t.X
		case *ast.StarExpr:
			expr = t.X
		case *ast.SelectorExpr:
			if f.listenAddrGuardIsPackageSelector(t.X, "net/http") && t.Sel.Name == "Server" {
				return listenAddrGuardTypeHTTPServer
			}
			if f.listenAddrGuardIsPackageSelector(t.X, "net") && t.Sel.Name == "ListenConfig" {
				return listenAddrGuardTypeNetListenConfig
			}
			return listenAddrGuardTypeUnknown
		case *ast.Ident:
			if f.listenAddrGuardIsDotImported("net/http", t.Name) && t.Name == "Server" {
				return listenAddrGuardTypeHTTPServer
			}
			if f.listenAddrGuardIsDotImported("net", t.Name) && t.Name == "ListenConfig" {
				return listenAddrGuardTypeNetListenConfig
			}
			return listenAddrGuardTypeUnknown
		default:
			return listenAddrGuardTypeUnknown
		}
	}
}

func (f *listenAddrGuardFlow) listenAddrGuardTypeOfExpr(expr ast.Expr) listenAddrGuardServerType {
	switch e := expr.(type) {
	case *ast.Ident:
		if e.Obj != nil {
			return f.types[e.Obj]
		}
	case *ast.ParenExpr:
		return f.listenAddrGuardTypeOfExpr(e.X)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return f.listenAddrGuardTypeOfExpr(e.X)
		}
	case *ast.CompositeLit:
		return f.listenAddrGuardTypeFromAST(e.Type)
	case *ast.CallExpr:
		if ident, ok := e.Fun.(*ast.Ident); ok && ident.Name == "new" && f.listenAddrGuardLookupName("new") == nil && len(e.Args) == 1 {
			return f.listenAddrGuardTypeFromAST(e.Args[0])
		}
	case *ast.TypeAssertExpr:
		return f.listenAddrGuardTypeFromAST(e.Type)
	}
	return listenAddrGuardTypeUnknown
}

func (f *listenAddrGuardFlow) listenAddrGuardInferType(expr ast.Expr) listenAddrGuardServerType {
	return f.listenAddrGuardTypeOfExpr(expr)
}

func (f *listenAddrGuardFlow) listenAddrGuardEvalExpr(expr ast.Expr) listenAddrGuardAddress {
	switch e := expr.(type) {
	case nil:
		return listenAddrGuardAddress{}
	case *ast.ParenExpr:
		return f.listenAddrGuardEvalExpr(e.X)
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			if raw, err := strconv.Unquote(e.Value); err == nil {
				return listenAddrGuardClassifyAddress(raw)
			}
		}
		return listenAddrGuardAddress{}
	case *ast.Ident:
		if e.Obj != nil && f.listenAddrGuardLookupObject(e.Obj) != nil {
			if value, ok := f.values[e.Obj]; ok {
				return value
			}
		}
		if obj := f.listenAddrGuardLookupName(e.Name); obj != nil {
			if value, ok := f.values[obj]; ok {
				return value
			}
		}
		if f.ambiguousConsts[e.Name] {
			return listenAddrGuardAddress{}
		}
		if value, ok := f.constIndex[e.Name]; ok {
			return value
		}
		return listenAddrGuardAddress{}
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return listenAddrGuardAddress{}
		}
		left := f.listenAddrGuardEvalExpr(e.X)
		right := f.listenAddrGuardEvalExpr(e.Y)
		return listenAddrGuardConcatAddress(left, right)
	case *ast.CallExpr:
		return f.listenAddrGuardEvalCall(e)
	case *ast.SelectorExpr:
		if value := f.listenAddrGuardFieldValue(e); value.known {
			return value
		}
		return f.listenAddrGuardEvalSelector(e)
	case *ast.TypeAssertExpr:
		return f.listenAddrGuardEvalExpr(e.X)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return f.listenAddrGuardEvalExpr(e.X)
		}
	}
	return listenAddrGuardAddress{}
}

func (f *listenAddrGuardFlow) listenAddrGuardEvalSelector(sel *ast.SelectorExpr) listenAddrGuardAddress {
	if ident, ok := sel.X.(*ast.Ident); ok && f.listenAddrGuardIsPackageSelector(ident, "net") {
		switch sel.Sel.Name {
		case "IPv4zero":
			return listenAddrGuardClassifyAddress("0.0.0.0")
		case "IPv6zero":
			return listenAddrGuardClassifyAddress("::")
		case "IPv4loopback":
			return listenAddrGuardClassifyAddress("127.0.0.1")
		case "IPv6loopback":
			return listenAddrGuardClassifyAddress("::1")
		}
	}
	return listenAddrGuardAddress{}
}

func (f *listenAddrGuardFlow) listenAddrGuardEvalCall(call *ast.CallExpr) listenAddrGuardAddress {
	if f.listenAddrGuardIsNetFunc(call, "JoinHostPort") {
		host := listenAddrGuardAddress{}
		if len(call.Args) > 0 {
			host = f.listenAddrGuardEvalExpr(call.Args[0])
		}
		switch host.class {
		case listenAddrGuardAddressWildcard:
			return listenAddrGuardClassifyAddress(":0")
		case listenAddrGuardAddressLoopback:
			return listenAddrGuardClassifyAddress("127.0.0.1:0")
		case listenAddrGuardAddressOther:
			return host
		default:
			if host.known {
				return host
			}
			return listenAddrGuardAddress{}
		}
	}
	if f.listenAddrGuardIsFmtSprintf(call) {
		return f.listenAddrGuardEvalSprintf(call)
	}
	return listenAddrGuardAddress{}
}

func (f *listenAddrGuardFlow) listenAddrGuardIsNetFunc(call *ast.CallExpr, name string) bool {
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		return fn.Sel.Name == name && f.listenAddrGuardIsPackageSelector(fn.X, "net")
	case *ast.Ident:
		return fn.Name == name && f.listenAddrGuardIsDotImported("net", fn.Name)
	}
	return false
}

func (f *listenAddrGuardFlow) listenAddrGuardIsFmtSprintf(call *ast.CallExpr) bool {
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		return fn.Sel.Name == "Sprintf" && f.listenAddrGuardIsPackageSelector(fn.X, "fmt")
	case *ast.Ident:
		return fn.Name == "Sprintf" && f.listenAddrGuardIsDotImported("fmt", fn.Name)
	}
	return false
}

func (f *listenAddrGuardFlow) listenAddrGuardEvalSprintf(call *ast.CallExpr) listenAddrGuardAddress {
	if len(call.Args) == 0 {
		return listenAddrGuardAddress{}
	}
	format := f.listenAddrGuardEvalExpr(call.Args[0])
	if !format.known || format.text == "" {
		return listenAddrGuardAddress{}
	}

	args := make([]listenAddrGuardAddress, len(call.Args)-1)
	for i, arg := range call.Args[1:] {
		args[i] = f.listenAddrGuardEvalExpr(arg)
	}

	var builder strings.Builder
	argIndex := 0
	runes := []rune(format.text)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '%' {
			builder.WriteRune(runes[i])
			continue
		}
		if i+1 < len(runes) && runes[i+1] == '%' {
			builder.WriteByte('%')
			i++
			continue
		}

		j := i + 1
		for j < len(runes) && !listenAddrGuardIsFormatVerb(runes[j]) {
			j++
		}
		if j >= len(runes) {
			builder.WriteRune('%')
			continue
		}
		verb := runes[j]
		switch verb {
		case 's', 'v':
			if argIndex < len(args) && args[argIndex].known {
				builder.WriteString(args[argIndex].text)
			} else {
				// An unknown host is not evidence of a wildcard. Use a neutral
				// numeric placeholder so the port verb cannot decide the host.
				builder.WriteByte('0')
			}
			argIndex++
		default:
			// Numeric and width verbs carry the port or another non-host value.
			builder.WriteByte('0')
			if argIndex < len(args) {
				argIndex++
			}
		}
		i = j
	}

	text := builder.String()
	if scheme := strings.Index(text, "://"); scheme >= 0 {
		text = text[scheme+3:]
	}
	return listenAddrGuardClassifyAddress(text)
}

func listenAddrGuardIsFormatVerb(r rune) bool {
	switch r {
	case 'v', 's', 'T', 't', 'b', 'c', 'd', 'o', 'O', 'x', 'X', 'U', 'e', 'E', 'f', 'F', 'g', 'G', 'p', 'q', 'w':
		return true
	default:
		return false
	}
}

func listenAddrGuardClassifyAddress(raw string) listenAddrGuardAddress {
	value := listenAddrGuardClassifyAddressKnown(raw)
	value.known = true
	return value
}

func listenAddrGuardClassifyAddressKnown(raw string) listenAddrGuardAddress {
	text := strings.TrimSpace(raw)
	if text == "" {
		return listenAddrGuardAddress{class: listenAddrGuardAddressWildcard, text: text}
	}

	host := text
	if parsedHost, _, err := net.SplitHostPort(text); err == nil {
		host = parsedHost
	} else {
		host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	}

	if ip := net.ParseIP(host); ip != nil {
		switch {
		case ip.IsUnspecified():
			return listenAddrGuardAddress{class: listenAddrGuardAddressWildcard, text: text}
		case ip.IsLoopback():
			return listenAddrGuardAddress{class: listenAddrGuardAddressLoopback, text: text}
		default:
			return listenAddrGuardAddress{class: listenAddrGuardAddressOther, text: text}
		}
	}

	switch strings.ToLower(host) {
	case "localhost":
		return listenAddrGuardAddress{class: listenAddrGuardAddressLoopback, text: text}
	case "", "0.0.0.0", "::", "*":
		return listenAddrGuardAddress{class: listenAddrGuardAddressWildcard, text: text}
	default:
		return listenAddrGuardAddress{class: listenAddrGuardAddressUnknown, text: text}
	}
}

func listenAddrGuardIsTCPNetwork(address listenAddrGuardAddress) bool {
	switch strings.ToLower(strings.TrimSpace(address.text)) {
	case "tcp", "tcp4", "tcp6", "udp", "udp4", "udp6", "ip", "ip4", "ip6":
		return true
	default:
		return false
	}
}

func (f *listenAddrGuardFlow) listenAddrGuardAddFinding(pos token.Pos, detail string) {
	position := f.fset.Position(pos)
	key := fmt.Sprintf("%d:%d:%s", position.Offset, position.Line, detail)
	if f.seen[key] {
		return
	}
	f.seen[key] = true
	f.findings = append(f.findings, Finding{
		File:   f.relPath,
		Line:   position.Line,
		Kind:   ListenAddrGuardKindWildcard,
		Detail: detail,
	})
}

func listenAddrGuardCloneValues(in map[*ast.Object]listenAddrGuardAddress) map[*ast.Object]listenAddrGuardAddress {
	out := make(map[*ast.Object]listenAddrGuardAddress, len(in))
	for obj, value := range in {
		out[obj] = value
	}
	return out
}

func listenAddrGuardCloneTypes(in map[*ast.Object]listenAddrGuardServerType) map[*ast.Object]listenAddrGuardServerType {
	out := make(map[*ast.Object]listenAddrGuardServerType, len(in))
	for obj, value := range in {
		out[obj] = value
	}
	return out
}

func listenAddrGuardCloneFields(in map[*ast.Object]map[string]listenAddrGuardAddress) map[*ast.Object]map[string]listenAddrGuardAddress {
	out := make(map[*ast.Object]map[string]listenAddrGuardAddress, len(in))
	for obj, fields := range in {
		copied := make(map[string]listenAddrGuardAddress, len(fields))
		for name, value := range fields {
			copied[name] = value
		}
		out[obj] = copied
	}
	return out
}

func listenAddrGuardMergeFields(maps ...map[*ast.Object]map[string]listenAddrGuardAddress) map[*ast.Object]map[string]listenAddrGuardAddress {
	out := map[*ast.Object]map[string]listenAddrGuardAddress{}
	for _, state := range maps {
		for obj, fields := range state {
			if out[obj] == nil {
				out[obj] = map[string]listenAddrGuardAddress{}
			}
			for name, value := range fields {
				existing, ok := out[obj][name]
				if !ok {
					out[obj][name] = value
					continue
				}
				out[obj][name] = listenAddrGuardMergeAddress(existing, value)
			}
		}
	}
	return out
}

func listenAddrGuardMergeMaps(maps ...map[*ast.Object]listenAddrGuardAddress) map[*ast.Object]listenAddrGuardAddress {
	out := map[*ast.Object]listenAddrGuardAddress{}
	for _, state := range maps {
		for obj, value := range state {
			existing, ok := out[obj]
			if !ok {
				out[obj] = value
				continue
			}
			out[obj] = listenAddrGuardMergeAddress(existing, value)
		}
	}
	return out
}

func listenAddrGuardMergeTypeMaps(maps ...map[*ast.Object]listenAddrGuardServerType) map[*ast.Object]listenAddrGuardServerType {
	out := map[*ast.Object]listenAddrGuardServerType{}
	for _, state := range maps {
		for obj, value := range state {
			existing, ok := out[obj]
			if !ok || existing == listenAddrGuardTypeUnknown {
				out[obj] = value
				continue
			}
			if value != listenAddrGuardTypeUnknown && value != existing {
				out[obj] = listenAddrGuardTypeUnknown
			}
		}
	}
	return out
}

func listenAddrGuardMergeAddress(a, b listenAddrGuardAddress) listenAddrGuardAddress {
	if a.class == listenAddrGuardAddressWildcard || b.class == listenAddrGuardAddressWildcard {
		text := a.text
		if text == "" {
			text = b.text
		}
		return listenAddrGuardAddress{class: listenAddrGuardAddressWildcard, text: text, known: true}
	}
	if a.known && b.known && a.class == b.class {
		return a
	}
	return listenAddrGuardAddress{}
}
