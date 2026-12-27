package httpguard

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Rule identifiers reported by the regex safety gate. They are part of the
// public baseline vocabulary and must stay stable.
const (
	regexGuardKindDynamicMustCompile = "regexguard_dynamic_must_compile"
	regexGuardKindLoopCompile        = "regexguard_loop_compile"
)

const (
	regexGuardBaselineFilename = "regex_safety_baseline.json"
	regexGuardBaselinePath     = "tools/httpguard/" + regexGuardBaselineFilename
	regexGuardUpdateEnv        = "UPDATE_REGEXGUARD_BASELINE"
	regexGuardBaseSHAEnv       = "BASE_SHA"
)

const regexGuardBaselineDescription = "Shrink-only baseline of regexp calls in extensions/ non-test Go code. " +
	"regexguard_dynamic_must_compile: regexp.MustCompile/MustCompilePOSIX receives an argument that is neither a " +
	"compile-time constant string nor a template made only of constants and regexp.QuoteMeta values; such a pattern " +
	"can panic at runtime. regexguard_loop_compile: a static pattern is compiled repeatedly inside a for/range loop; " +
	"hoist it to a package-level *regexp.Regexp. Counts may stay the same or decrease, never increase; files not listed " +
	"allow 0. sync.Once.Do one-time initializers and function literals that are only defined are not loop findings."

// regexGuardFinding is one regex safety problem.
type regexGuardFinding struct {
	File   string
	Line   int
	Kind   string
	Detail string
}

func (f regexGuardFinding) String() string {
	return fmt.Sprintf("%s:%d: %s (%s)", f.File, f.Line, f.Kind, f.Detail)
}

// regexGuardBaseline is the on-disk shrink-only JSON format.
type regexGuardBaseline struct {
	Description string         `json:"description"`
	Files       map[string]int `json:"files"`
}

// regexGuardImports records which local names bind to the real regexp and
// sync packages. Only an explicit import path of "regexp" counts; aliases
// and dot imports are honored.
type regexGuardImports struct {
	regexpAliases map[string]bool
	regexpDot     bool
	syncAliases   map[string]bool
}

// regexGuardFile is one parsed Go file together with its import bindings.
type regexGuardFile struct {
	rel  string
	src  []byte
	fset *token.FileSet
	file *ast.File
	imp  regexGuardImports
}

// regexGuardPkgIndex holds package-wide constant values and sync.Once typed
// declarations resolved from every non-test file in one package directory.
type regexGuardPkgIndex struct {
	constRaw      map[string]ast.Expr
	consts        map[string]string
	onceVars      map[string]bool
	onceFields    map[string]bool
	lazyReWrapper bool
}

type regexGuardScopeEntry struct {
	value    string
	constant bool
}

// regexGuardWalkerMode selects the traversal policy. The dynamic pass visits
// every function literal because a later invocation can panic; the loop pass
// only descends into immediately invoked literals.
type regexGuardWalkerMode int

const (
	regexGuardModeDynamic regexGuardWalkerMode = iota
	regexGuardModeLoop
)

type regexGuardAnalyzer struct {
	fset        *token.FileSet
	rel         string
	src         []byte
	file        *ast.File
	imp         regexGuardImports
	idx         *regexGuardPkgIndex
	mode        regexGuardWalkerMode
	findings    []regexGuardFinding
	scopes      []map[string]regexGuardScopeEntry
	onceObjects map[*ast.Object]bool
	// onceClosureDepth counts nested sync.Once.Do closures currently being
	// traversed, so the canonical lazyre wrapper sink can be recognized.
	onceClosureDepth int
}

// regexGuardMustCompileFuncs are the panicking package-level compilers.
var regexGuardMustCompileFuncs = map[string]bool{
	"MustCompile":      true,
	"MustCompilePOSIX": true,
}

// regexGuardLoopFuncs are the package-level regexp functions that compile a
// pattern on every call and therefore should not run inside a hot loop with a
// static pattern.
var regexGuardLoopFuncs = map[string]bool{
	"Compile":          true,
	"CompilePOSIX":     true,
	"MustCompile":      true,
	"MustCompilePOSIX": true,
	"Match":            true,
	"MatchString":      true,
	"MatchReader":      true,
}

// regexGuardScanExtensionsDir walks extensions/ and scans every non-test Go
// file for dynamic MustCompile patterns and loop recompilation.
func regexGuardScanExtensionsDir(repoRoot string) ([]regexGuardFinding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	var files []*regexGuardFile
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
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, rel, src, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}
		checked++
		files = append(files, &regexGuardFile{
			rel:  rel,
			src:  src,
			fset: fset,
			file: file,
			imp:  regexGuardCollectImports(file),
		})
		return nil
	})
	if err != nil {
		return nil, checked, err
	}

	// Group by directory and package name so same-package constants and
	// sync.Once fields resolve across files.
	groups := map[string][]*regexGuardFile{}
	for _, pf := range files {
		dir := filepath.Dir(pf.rel)
		pkg := ""
		if pf.file.Name != nil {
			pkg = pf.file.Name.Name
		}
		key := dir + "\x00" + pkg
		groups[key] = append(groups[key], pf)
	}
	indexes := map[string]*regexGuardPkgIndex{}
	for key, group := range groups {
		indexes[key] = regexGuardBuildPkgIndex(group)
	}

	var findings []regexGuardFinding
	for _, pf := range files {
		dir := filepath.Dir(pf.rel)
		pkg := ""
		if pf.file.Name != nil {
			pkg = pf.file.Name.Name
		}
		idx := indexes[dir+"\x00"+pkg]
		findings = append(findings, regexGuardAnalyzeFile(pf, idx, regexGuardModeDynamic)...)
		findings = append(findings, regexGuardAnalyzeFile(pf, idx, regexGuardModeLoop)...)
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

// regexGuardCollectImports resolves the real "regexp" and "sync" import
// bindings, including explicit aliases and dot imports.
func regexGuardCollectImports(file *ast.File) regexGuardImports {
	imp := regexGuardImports{
		regexpAliases: map[string]bool{},
		syncAliases:   map[string]bool{},
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		switch path {
		case "regexp":
			if spec.Name == nil {
				imp.regexpAliases["regexp"] = true
				continue
			}
			switch spec.Name.Name {
			case "_":
			case ".":
				imp.regexpDot = true
			default:
				imp.regexpAliases[spec.Name.Name] = true
			}
		case "sync":
			if spec.Name == nil {
				imp.syncAliases["sync"] = true
				continue
			}
			switch spec.Name.Name {
			case "_":
			case ".":
				imp.syncAliases["sync"] = true
			default:
				imp.syncAliases[spec.Name.Name] = true
			}
		}
		// Only the exact standard-library import paths count. A third-party
		// path whose base is "sync" (e.g. example.com/x/sync) is not sync.Once.
	}
	return imp
}

// regexGuardBuildPkgIndex collects package constants, sync.Once package
// variables and sync.Once struct fields, then evaluates constants to a fixed
// point so forward and cross-file references resolve.
func regexGuardBuildPkgIndex(files []*regexGuardFile) *regexGuardPkgIndex {
	idx := &regexGuardPkgIndex{
		constRaw:   map[string]ast.Expr{},
		consts:     map[string]string{},
		onceVars:   map[string]bool{},
		onceFields: map[string]bool{},
	}
	for _, pf := range files {
		imp := pf.imp
		for _, decl := range pf.file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			switch gd.Tok {
			case token.CONST:
				// Missing values on a later spec reuse the previous spec's
				// expression list, matched by index (Go implicit repetition).
				var lastValues []ast.Expr
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					values := vs.Values
					if len(values) > 0 {
						lastValues = values
					} else {
						values = lastValues
					}
					for i, name := range vs.Names {
						if name == nil || name.Name == "" || i >= len(values) {
							continue
						}
						idx.constRaw[name.Name] = values[i]
					}
				}
			case token.VAR:
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					if regexGuardValueSpecIsOnce(vs, imp) {
						for _, name := range vs.Names {
							if name != nil {
								idx.onceVars[name.Name] = true
							}
						}
					}
				}
			case token.TYPE:
				for _, spec := range gd.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok || st.Fields == nil {
						continue
					}
					for _, field := range st.Fields.List {
						if regexGuardTypeIsSyncOnce(field.Type, imp) {
							for _, name := range field.Names {
								if name != nil {
									idx.onceFields[name.Name] = true
								}
							}
						}
					}
				}
			}
		}
	}

	// The canonical lazy regexp wrapper (server/internal/lazyre and its
	// verbatim extension copies) compiles its constructor's src once.
	idx.lazyReWrapper = regexGuardDetectLazyReWrapper(files)
	for {
		progress := false
		for name, expr := range idx.constRaw {
			if _, known := idx.consts[name]; known {
				continue
			}
			if val, ok := regexGuardEvalConst(expr, idx.consts); ok {
				idx.consts[name] = val
				progress = true
			}
		}
		if !progress {
			break
		}
	}
	return idx
}

// regexGuardDetectLazyReWrapper reports whether the package implements the
// platform's canonical lazy regexp wrapper: a package-level New(src string)
// constructor returns a pointer to a struct carrying the pattern in a src
// field and a sync.Once, and a Regexp method compiles that src inside once.Do.
// server/internal/lazyre defines it and extension copies are ported verbatim
// (extensions/<id>/internal/lazyre); package-level lazyre.New("literal") is
// the sanctioned replacement for regexp.MustCompile at package scope.
func regexGuardDetectLazyReWrapper(files []*regexGuardFile) bool {
	hasConstructor := false
	hasOnceCompile := false
	for _, pf := range files {
		for _, decl := range pf.file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			if fd.Recv == nil && fd.Name != nil && fd.Name.Name == "New" &&
				regexGuardLazyReNewSignature(fd) {
				hasConstructor = true
			}
			if regexGuardLazyReMethodCompilesSrc(fd, pf.imp) {
				hasOnceCompile = true
			}
		}
	}
	return hasConstructor && hasOnceCompile
}

// regexGuardLazyReNewSignature checks the wrapper constructor shape
// func New(src string) *T.
func regexGuardLazyReNewSignature(fd *ast.FuncDecl) bool {
	if fd.Type == nil || fd.Type.Params == nil || len(fd.Type.Params.List) != 1 {
		return false
	}
	param := fd.Type.Params.List[0]
	if len(param.Names) != 1 || !regexGuardIsStringType(param.Type) {
		return false
	}
	if fd.Type.Results == nil || len(fd.Type.Results.List) != 1 {
		return false
	}
	_, ok := fd.Type.Results.List[0].Type.(*ast.StarExpr)
	return ok
}

func regexGuardIsStringType(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == "string"
}

// regexGuardLazyReMethodCompilesSrc reports a receiver method whose
// sync.Once.Do closure compiles that receiver's src field with the real
// regexp package.
func regexGuardLazyReMethodCompilesSrc(fd *ast.FuncDecl, imp regexGuardImports) bool {
	if fd.Recv == nil || len(fd.Recv.List) == 0 || len(fd.Recv.List[0].Names) == 0 {
		return false
	}
	recv := fd.Recv.List[0].Names[0].Name
	// matchRegexpCall only reads the import bindings and identifier objects.
	probe := &regexGuardAnalyzer{imp: imp}
	found := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found {
			return !found
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel == nil || sel.Sel.Name != "Do" {
			return true
		}
		onceSel, ok := sel.X.(*ast.SelectorExpr)
		if !ok || onceSel.Sel == nil || onceSel.Sel.Name != "once" {
			return true
		}
		base, ok := onceSel.X.(*ast.Ident)
		if !ok || base.Name != recv {
			return true
		}
		for _, arg := range call.Args {
			lit, ok := arg.(*ast.FuncLit)
			if !ok {
				continue
			}
			ast.Inspect(lit.Body, func(n2 ast.Node) bool {
				cc, ok := n2.(*ast.CallExpr)
				if !ok || found {
					return !found
				}
				name, matched := probe.matchRegexpCall(cc)
				if !matched || (name != "MustCompile" && name != "MustCompilePOSIX") {
					return true
				}
				if len(cc.Args) == 0 {
					return true
				}
				src, ok := cc.Args[0].(*ast.SelectorExpr)
				if !ok || src.Sel == nil || src.Sel.Name != "src" {
					return true
				}
				if b, ok := src.X.(*ast.Ident); ok && b.Name == recv {
					found = true
				}
				return !found
			})
		}
		return !found
	})
	return found
}

// regexGuardTypeIsSyncOnce reports whether a type expression is sync.Once or
// *sync.Once using the file's real sync import binding.
func regexGuardTypeIsSyncOnce(expr ast.Expr, imp regexGuardImports) bool {
	switch t := expr.(type) {
	case *ast.StarExpr:
		sel, ok := t.X.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		return regexGuardSelectorIsSyncOnce(sel, imp)
	case *ast.SelectorExpr:
		return regexGuardSelectorIsSyncOnce(t, imp)
	default:
		return false
	}
}

func regexGuardSelectorIsSyncOnce(sel *ast.SelectorExpr, imp regexGuardImports) bool {
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Obj != nil {
		return false
	}
	return sel.Sel != nil && sel.Sel.Name == "Once" && imp.syncAliases[id.Name]
}

// regexGuardValueSpecIsOnce reports whether a value spec is typed or
// constructed as sync.Once / *sync.Once.
func regexGuardValueSpecIsOnce(vs *ast.ValueSpec, imp regexGuardImports) bool {
	if vs.Type != nil && regexGuardTypeIsSyncOnce(vs.Type, imp) {
		return true
	}
	for _, v := range vs.Values {
		switch e := v.(type) {
		case *ast.CompositeLit:
			if regexGuardTypeIsSyncOnce(e.Type, imp) {
				return true
			}
		case *ast.UnaryExpr:
			if e.Op == token.AND {
				if cl, ok := e.X.(*ast.CompositeLit); ok && regexGuardTypeIsSyncOnce(cl.Type, imp) {
					return true
				}
			}
		}
	}
	return false
}

// regexGuardEvalConst evaluates a string constant expression made of string
// literals, constant identifiers and "+" concatenation.
func regexGuardEvalConst(expr ast.Expr, consts map[string]string) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(e.Value)
		if err != nil {
			return "", false
		}
		return v, true
	case *ast.Ident:
		if e.Name == "" {
			return "", false
		}
		v, ok := consts[e.Name]
		return v, ok
	case *ast.ParenExpr:
		return regexGuardEvalConst(e.X, consts)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		l, ok := regexGuardEvalConst(e.X, consts)
		if !ok {
			return "", false
		}
		r, ok := regexGuardEvalConst(e.Y, consts)
		if !ok {
			return "", false
		}
		return l + r, true
	default:
		return "", false
	}
}

func regexGuardAnalyzeFile(pf *regexGuardFile, idx *regexGuardPkgIndex, mode regexGuardWalkerMode) []regexGuardFinding {
	a := &regexGuardAnalyzer{
		fset:        pf.fset,
		rel:         pf.rel,
		src:         pf.src,
		file:        pf.file,
		imp:         pf.imp,
		idx:         idx,
		mode:        mode,
		scopes:      []map[string]regexGuardScopeEntry{},
		onceObjects: map[*ast.Object]bool{},
	}
	for _, decl := range pf.file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				a.walkFuncDecl(d)
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			// Package-level variables may be sync.Once receivers, and their
			// initializers may call MustCompile.
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				if regexGuardValueSpecIsOnce(vs, a.imp) {
					for _, name := range vs.Names {
						if name != nil && name.Obj != nil {
							a.onceObjects[name.Obj] = true
						}
					}
				}
				for _, v := range vs.Values {
					a.walkExpr(v, 0)
				}
			}
		}
	}
	return a.findings
}

func (a *regexGuardAnalyzer) pushScope() {
	a.scopes = append(a.scopes, map[string]regexGuardScopeEntry{})
}

func (a *regexGuardAnalyzer) popScope() {
	if len(a.scopes) > 0 {
		a.scopes = a.scopes[:len(a.scopes)-1]
	}
}

func (a *regexGuardAnalyzer) currentScope() map[string]regexGuardScopeEntry {
	if len(a.scopes) == 0 {
		return nil
	}
	return a.scopes[len(a.scopes)-1]
}

// declareConst evaluates and records constant names in the current scope,
// pairing each name with its value expression by index. A name without a
// matching expression is recorded as non-constant rather than misassigned.
func (a *regexGuardAnalyzer) declareConst(names []*ast.Ident, values []ast.Expr) {
	scope := a.currentScope()
	if scope == nil {
		return
	}
	for i, name := range names {
		if name == nil || name.Name == "" {
			continue
		}
		entry := regexGuardScopeEntry{}
		if i < len(values) && values[i] != nil {
			value, ok := a.evalExpr(values[i])
			entry.value = value
			entry.constant = ok
		}
		scope[name.Name] = entry
	}
}

// declareNonConst shadows any outer constant with a runtime binding.
func (a *regexGuardAnalyzer) declareNonConst(names []*ast.Ident) {
	scope := a.currentScope()
	if scope == nil {
		return
	}
	for _, name := range names {
		if name == nil || name.Name == "" {
			continue
		}
		scope[name.Name] = regexGuardScopeEntry{constant: false}
	}
}

// declareRuntimeIdents records a range variable as a non-constant binding so
// it shadows same-named package constants in the loop body.
func (a *regexGuardAnalyzer) declareRuntimeIdents(expr ast.Expr) {
	id, ok := expr.(*ast.Ident)
	if !ok || id.Name == "" || id.Name == "_" {
		return
	}
	scope := a.currentScope()
	if scope != nil {
		scope[id.Name] = regexGuardScopeEntry{constant: false}
	}
}

func (a *regexGuardAnalyzer) declareParams(ft *ast.FuncType) {
	if ft == nil {
		return
	}
	scope := a.currentScope()
	if scope == nil {
		return
	}
	add := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			if regexGuardTypeIsSyncOnce(field.Type, a.imp) {
				for _, name := range field.Names {
					if name != nil {
						if name.Obj != nil {
							a.onceObjects[name.Obj] = true
						}
					}
				}
			}
			for _, name := range field.Names {
				if name != nil && name.Name != "" {
					scope[name.Name] = regexGuardScopeEntry{constant: false}
				}
			}
		}
	}
	add(ft.Params)
	add(ft.Results)
}

// lookupConst resolves a name through lexical scopes then the package index.
// A non-constant binding in an inner scope shadows outer constants.
func (a *regexGuardAnalyzer) lookupConst(name string) (string, bool) {
	for i := len(a.scopes) - 1; i >= 0; i-- {
		if entry, ok := a.scopes[i][name]; ok {
			if entry.constant {
				return entry.value, true
			}
			return "", false
		}
	}
	if a.idx != nil {
		if v, ok := a.idx.consts[name]; ok {
			return v, true
		}
	}
	return "", false
}

func (a *regexGuardAnalyzer) evalExpr(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(e.Value)
		if err != nil {
			return "", false
		}
		return v, true
	case *ast.Ident:
		return a.lookupConst(e.Name)
	case *ast.ParenExpr:
		return a.evalExpr(e.X)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		l, ok := a.evalExpr(e.X)
		if !ok {
			return "", false
		}
		r, ok := a.evalExpr(e.Y)
		if !ok {
			return "", false
		}
		return l + r, true
	default:
		return "", false
	}
}

// staticTemplate reports whether a pattern argument is a compile-time string
// constant or a concatenation of constants and regexp.QuoteMeta calls.
func (a *regexGuardAnalyzer) staticTemplate(expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	if _, ok := a.evalExpr(expr); ok {
		return true
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return a.staticTemplate(e.X)
	case *ast.BinaryExpr:
		return e.Op == token.ADD && a.staticTemplate(e.X) && a.staticTemplate(e.Y)
	case *ast.CallExpr:
		if name, ok := a.matchRegexpCall(e); ok && name == "QuoteMeta" {
			return true
		}
	}
	return false
}

// matchRegexpCall returns the regexp package function name when the call's
// receiver genuinely resolves to the real regexp import. A non-nil Ident.Obj
// means the package alias was shadowed by a local declaration.
func (a *regexGuardAnalyzer) matchRegexpCall(call *ast.CallExpr) (string, bool) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		id, ok := fun.X.(*ast.Ident)
		if !ok || id.Obj != nil {
			return "", false
		}
		if !a.imp.regexpAliases[id.Name] {
			return "", false
		}
		return fun.Sel.Name, true
	case *ast.Ident:
		if !a.imp.regexpDot || fun.Obj != nil {
			return "", false
		}
		return fun.Name, true
	default:
		return "", false
	}
}

func (a *regexGuardAnalyzer) exprText(expr ast.Expr) string {
	var b strings.Builder
	if err := printer.Fprint(&b, a.fset, expr); err != nil {
		return "<unprintable expression>"
	}
	return b.String()
}

func (a *regexGuardAnalyzer) addFinding(call *ast.CallExpr, kind, detail string) {
	a.findings = append(a.findings, regexGuardFinding{
		File:   a.rel,
		Line:   a.fset.Position(call.Pos()).Line,
		Kind:   kind,
		Detail: detail,
	})
}

func (a *regexGuardAnalyzer) walkFuncDecl(fd *ast.FuncDecl) {
	a.pushScope()
	defer a.popScope()
	if fd.Recv != nil {
		for _, field := range fd.Recv.List {
			if regexGuardTypeIsSyncOnce(field.Type, a.imp) {
				for _, name := range field.Names {
					if name != nil {
						if name.Obj != nil {
							a.onceObjects[name.Obj] = true
						}
					}
				}
			}
			for _, name := range field.Names {
				if name != nil && name.Name != "" {
					a.currentScope()[name.Name] = regexGuardScopeEntry{constant: false}
				}
			}
		}
	}
	a.declareParams(fd.Type)
	a.walkBlock(fd.Body, 0)
}

func (a *regexGuardAnalyzer) walkFuncLit(lit *ast.FuncLit, depth int) {
	a.pushScope()
	defer a.popScope()
	a.declareParams(lit.Type)
	a.walkBlock(lit.Body, depth)
}

func (a *regexGuardAnalyzer) walkBlock(block *ast.BlockStmt, depth int) {
	if block == nil {
		return
	}
	a.pushScope()
	defer a.popScope()
	for _, stmt := range block.List {
		a.walkStmt(stmt, depth)
	}
}

func (a *regexGuardAnalyzer) walkStmt(stmt ast.Stmt, depth int) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		a.walkBlock(s, depth)
	case *ast.ExprStmt:
		a.walkExpr(s.X, depth)
	case *ast.ReturnStmt:
		for _, e := range s.Results {
			a.walkExpr(e, depth)
		}
	case *ast.GoStmt:
		a.walkExpr(s.Call, depth)
	case *ast.DeferStmt:
		a.walkExpr(s.Call, depth)
	case *ast.SendStmt:
		a.walkExpr(s.Chan, depth)
		a.walkExpr(s.Value, depth)
	case *ast.IncDecStmt:
		a.walkExpr(s.X, depth)
	case *ast.AssignStmt:
		for _, e := range s.Lhs {
			a.walkExpr(e, depth)
		}
		for _, e := range s.Rhs {
			a.walkExpr(e, depth)
		}
		if s.Tok == token.DEFINE {
			names := regexGuardIdents(s.Lhs)
			a.declareNonConst(names)
			// A short declaration initialized from sync.Once{} is a once.
			if len(names) == len(s.Rhs) {
				for i, name := range names {
					if name != nil && regexGuardValueIsOnceExpr(s.Rhs[i], a.imp) {
						if name.Obj != nil {
							a.onceObjects[name.Obj] = true
						}
					}
				}
			}
		}
	case *ast.DeclStmt:
		a.walkDecl(s.Decl, depth)
	case *ast.IfStmt:
		a.pushScope()
		if s.Init != nil {
			a.walkStmt(s.Init, depth)
		}
		a.walkExpr(s.Cond, depth)
		a.walkBlock(s.Body, depth)
		if s.Else != nil {
			a.walkStmt(s.Else, depth)
		}
		a.popScope()
	case *ast.ForStmt:
		a.pushScope()
		if s.Init != nil {
			a.walkStmt(s.Init, depth)
		}
		// Cond and Post run once per iteration, so they are inside the loop
		// depth just like the body; Init runs only once before the loop.
		a.walkExpr(s.Cond, depth+1)
		a.walkBlock(s.Body, depth+1)
		if s.Post != nil {
			a.walkStmt(s.Post, depth+1)
		}
		a.popScope()
	case *ast.RangeStmt:
		// The range expression is evaluated before the iteration variables
		// are bound, so inspect it in the outer scope first.
		a.walkExpr(s.X, depth)
		a.pushScope()
		a.declareRuntimeIdents(s.Key)
		a.declareRuntimeIdents(s.Value)
		a.walkBlock(s.Body, depth+1)
		a.popScope()
	case *ast.SwitchStmt:
		a.pushScope()
		if s.Init != nil {
			a.walkStmt(s.Init, depth)
		}
		if s.Tag != nil {
			a.walkExpr(s.Tag, depth)
		}
		a.walkBlock(s.Body, depth)
		a.popScope()
	case *ast.TypeSwitchStmt:
		a.pushScope()
		if s.Init != nil {
			a.walkStmt(s.Init, depth)
		}
		if s.Assign != nil {
			a.walkStmt(s.Assign, depth)
		}
		a.walkBlock(s.Body, depth)
		a.popScope()
	case *ast.SelectStmt:
		a.walkBlock(s.Body, depth)
	case *ast.CaseClause:
		for _, e := range s.List {
			a.walkExpr(e, depth)
		}
		for _, body := range s.Body {
			a.walkStmt(body, depth)
		}
	case *ast.CommClause:
		if s.Comm != nil {
			a.walkStmt(s.Comm, depth)
		}
		for _, body := range s.Body {
			a.walkStmt(body, depth)
		}
	case *ast.LabeledStmt:
		a.walkStmt(s.Stmt, depth)
	case *ast.BranchStmt:
		// no expression to inspect
	case *ast.EmptyStmt:
	case *ast.BadStmt:
		// parser reported a malformed statement; nothing safe to analyze
	default:
		// Defensive fallback: inspect any expression nodes the statement
		// exposes through ast.Inspect, but never descend into a function
		// literal that is only defined in loop mode.
		a.walkUnknownStmt(s, depth)
	}
}

func (a *regexGuardAnalyzer) walkDecl(decl ast.Decl, depth int) {
	gd, ok := decl.(*ast.GenDecl)
	if !ok {
		return
	}
	switch gd.Tok {
	case token.CONST:
		var lastValues []ast.Expr
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			values := vs.Values
			if len(values) > 0 {
				lastValues = values
			} else {
				values = lastValues
			}
			a.declareConst(vs.Names, values)
		}
	case token.VAR:
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			a.declareNonConst(vs.Names)
			if regexGuardValueSpecIsOnce(vs, a.imp) {
				for _, name := range vs.Names {
					if name != nil {
						if name.Obj != nil {
							a.onceObjects[name.Obj] = true
						}
					}
				}
			}
			for _, v := range vs.Values {
				a.walkExpr(v, depth)
			}
		}
	case token.TYPE, token.IMPORT:
		// types and imports carry no call sites to analyze
	}
}

func (a *regexGuardAnalyzer) walkExpr(expr ast.Expr, depth int) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *ast.CallExpr:
		a.walkCall(e, depth)
	case *ast.FuncLit:
		// A literal encountered as a value or argument is only defined here.
		// The dynamic pass still inspects its body because the closure may be
		// invoked later; the loop pass skips it unless it is immediately
		// invoked, which walkCall handles on the call Fun side.
		if a.mode == regexGuardModeDynamic {
			a.walkFuncLit(e, depth)
		}
	case *ast.BinaryExpr:
		a.walkExpr(e.X, depth)
		a.walkExpr(e.Y, depth)
	case *ast.UnaryExpr:
		a.walkExpr(e.X, depth)
	case *ast.ParenExpr:
		a.walkExpr(e.X, depth)
	case *ast.SelectorExpr:
		a.walkExpr(e.X, depth)
	case *ast.IndexExpr:
		a.walkExpr(e.X, depth)
		a.walkExpr(e.Index, depth)
	case *ast.IndexListExpr:
		a.walkExpr(e.X, depth)
		for _, idx := range e.Indices {
			a.walkExpr(idx, depth)
		}
	case *ast.SliceExpr:
		a.walkExpr(e.X, depth)
		a.walkExpr(e.Low, depth)
		a.walkExpr(e.High, depth)
		a.walkExpr(e.Max, depth)
	case *ast.StarExpr:
		a.walkExpr(e.X, depth)
	case *ast.CompositeLit:
		a.walkExpr(e.Type, depth)
		for _, elt := range e.Elts {
			a.walkExpr(elt, depth)
		}
	case *ast.KeyValueExpr:
		a.walkExpr(e.Key, depth)
		a.walkExpr(e.Value, depth)
	case *ast.TypeAssertExpr:
		a.walkExpr(e.X, depth)
	case *ast.ArrayType:
		a.walkExpr(e.Len, depth)
	case *ast.MapType, *ast.ChanType, *ast.StructType, *ast.InterfaceType, *ast.FuncType:
		// Type expressions contain no runtime calls; skip.
	case *ast.Ident, *ast.BasicLit, *ast.Ellipsis:
		// leaves
	default:
		// Unknown expression node: fall back to inspection of nested calls
		// while respecting loop-mode closure policy.
		a.walkUnknownExpr(e, depth)
	}
}

func (a *regexGuardAnalyzer) walkCall(call *ast.CallExpr, depth int) {
	onceCall := a.isSyncOnceDoCall(call)
	if name, ok := a.matchRegexpCall(call); ok {
		if len(call.Args) > 0 {
			arg := call.Args[0]
			if a.mode == regexGuardModeDynamic &&
				regexGuardMustCompileFuncs[name] && !a.staticTemplate(arg) &&
				!a.isLazyReWrapperCompile(arg) {
				a.addFinding(call, regexGuardKindDynamicMustCompile,
					fmt.Sprintf("regexp.%s pattern is not a compile-time constant string or QuoteMeta template: %s",
						name, a.exprText(arg)))
			}
			// The loop rule only applies to a fully static pattern, because the
			// fix is hoisting one package-level *regexp.Regexp. A template that
			// varies per iteration through QuoteMeta is not hoistable.
			if a.mode == regexGuardModeLoop && depth > 0 &&
				regexGuardLoopFuncs[name] {
				if _, static := a.evalExpr(arg); static {
					a.addFinding(call, regexGuardKindLoopCompile,
						fmt.Sprintf("regexp.%s recompiles a static pattern inside a loop; hoist it to a package-level precompiled regexp: %s",
							name, a.exprText(arg)))
				}
			}
		}
	}

	// Walk the function expression. An immediately invoked function literal
	// runs on this execution path, so its body is analyzed in loop mode too.
	fun := call.Fun
	if paren, ok := fun.(*ast.ParenExpr); ok {
		fun = paren.X
	}
	if lit, ok := fun.(*ast.FuncLit); ok {
		a.walkFuncLit(lit, depth)
	} else {
		a.walkExpr(call.Fun, depth)
	}

	for _, arg := range call.Args {
		if onceCall {
			if lit, ok := arg.(*ast.FuncLit); ok {
				// sync.Once.Do runs the closure exactly once, so the enclosing
				// loop depth does not apply. Enter at depth 0: a for loop inside
				// the closure still compiles on every iteration and is flagged.
				a.onceClosureDepth++
				a.walkFuncLit(lit, 0)
				a.onceClosureDepth--
				continue
			}
		}
		a.walkExpr(arg, depth)
	}
}

// isLazyReWrapperCompile recognizes the canonical lazyre wrapper's one-time
// compile of its constructor-provided src field inside sync.Once.Do. The
// wrapper is the platform-sanctioned lazy compiler; package-level New calls
// pass static literals. See regexGuardDetectLazyReWrapper.
func (a *regexGuardAnalyzer) isLazyReWrapperCompile(arg ast.Expr) bool {
	if a.onceClosureDepth == 0 || a.idx == nil || !a.idx.lazyReWrapper {
		return false
	}
	sel, ok := arg.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "src" {
		return false
	}
	_, ok = sel.X.(*ast.Ident)
	return ok
}

// isSyncOnceDoCall reports whether call is a sync.Once.Do invocation on a
// receiver typed sync.Once, a pointer to it, or a known package struct field.
func (a *regexGuardAnalyzer) isSyncOnceDoCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "Do" {
		return false
	}
	x := sel.X
	if paren, ok := x.(*ast.ParenExpr); ok {
		x = paren.X
	}
	switch r := x.(type) {
	case *ast.Ident:
		if r.Obj != nil {
			// A resolved declaration in this file: only accept a tracked
			// sync.Once object (local var, parameter, receiver or same-file
			// package var). This correctly rejects a non-once shadow.
			return a.onceObjects[r.Obj]
		}
		// The parser does not resolve a package-level identifier across
		// files, so fall back to the package-wide sync.Once name index.
		return a.idx != nil && a.idx.onceVars[r.Name]
	case *ast.SelectorExpr:
		// Package index records every struct field declared sync.Once in the
		// package, which covers receiver fields such as p.closeOnce.
		if r.Sel != nil && a.idx != nil && a.idx.onceFields[r.Sel.Name] {
			return true
		}
	case *ast.UnaryExpr:
		if r.Op == token.AND {
			if cl, ok := r.X.(*ast.CompositeLit); ok && regexGuardTypeIsSyncOnce(cl.Type, a.imp) {
				return true
			}
		}
	}
	return false
}

func (a *regexGuardAnalyzer) walkUnknownStmt(stmt ast.Stmt, depth int) {
	ast.Inspect(stmt, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.FuncLit:
			// do not descend through ast.Inspect in loop mode; the caller's
			// own traversal handles known statements. This fallback only sees
			// nodes we did not model, so inspect expressions conservatively.
			return a.mode == regexGuardModeDynamic
		case *ast.CallExpr:
			// Re-dispatch through the typed call walker if we hit an
			// unmodeled statement; avoid double counting only by relying on
			// the fact that known statement kinds are handled above.
			if call, ok := n.(*ast.CallExpr); ok {
				a.walkCall(call, depth)
			}
		}
		return true
	})
}

func (a *regexGuardAnalyzer) walkUnknownExpr(expr ast.Expr, depth int) {
	ast.Inspect(expr, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			a.walkCall(call, depth)
		}
		if _, ok := n.(*ast.FuncLit); ok && a.mode == regexGuardModeLoop {
			// ast.Inspect already descends; skip its body by returning false.
			return false
		}
		return true
	})
}

func regexGuardIdents(exprs []ast.Expr) []*ast.Ident {
	var out []*ast.Ident
	for _, e := range exprs {
		if id, ok := e.(*ast.Ident); ok {
			out = append(out, id)
		}
	}
	return out
}

func regexGuardValueIsOnceExpr(expr ast.Expr, imp regexGuardImports) bool {
	switch e := expr.(type) {
	case *ast.CompositeLit:
		return regexGuardTypeIsSyncOnce(e.Type, imp)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			if cl, ok := e.X.(*ast.CompositeLit); ok {
				return regexGuardTypeIsSyncOnce(cl.Type, imp)
			}
		}
	}
	return false
}

// regexGuardCountByFile aggregates findings per repository-relative file.
func regexGuardCountByFile(findings []regexGuardFinding) map[string]int {
	counts := map[string]int{}
	for _, f := range findings {
		counts[f.File]++
	}
	return counts
}

// regexGuardLoadBaseline parses the baseline JSON file.
func regexGuardLoadBaseline(path string) (regexGuardBaseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return regexGuardBaseline{}, err
	}
	var b regexGuardBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return regexGuardBaseline{}, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	for file, n := range b.Files {
		if n <= 0 {
			return regexGuardBaseline{}, fmt.Errorf("baseline %s: non-positive count %d for %s (delete clean entries instead)", path, n, file)
		}
	}
	return b, nil
}

// regexGuardEvaluateBaseline returns blocking problems for files above their
// baseline and non-blocking notices for files that improved.
func regexGuardEvaluateBaseline(findings []regexGuardFinding, baseline map[string]int) (problems []string, notices []string) {
	actual := regexGuardCountByFile(findings)
	byFile := map[string][]regexGuardFinding{}
	for _, f := range findings {
		byFile[f.File] = append(byFile[f.File], f)
	}

	seen := map[string]bool{}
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
				"%s: found %d regex safety finding(s), baseline allows %d (%s); hoist static regexps to package level or handle regexp.Compile errors",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with %s=1 go -C tools test ./httpguard",
				file, limit, got, regexGuardBaselineFilename, regexGuardUpdateEnv,
			))
		}
	}
	return problems, notices
}

// regexGuardBaselineDelta enforces the shrink-only ratchet against a previous
// baseline: no new keys and no raised counts. Removed keys and lower counts
// are allowed.
func regexGuardBaselineDelta(prev, next map[string]int) []string {
	var problems []string
	for file, got := range next {
		old, exists := prev[file]
		if !exists {
			problems = append(problems, fmt.Sprintf(
				"%s: new baseline key is not allowed in an existing baseline; fix the finding or keep it tracked only in the introducing PR",
				file,
			))
			continue
		}
		if got > old {
			problems = append(problems, fmt.Sprintf(
				"%s: shrink-only baseline may not rise from %d to %d",
				file, old, got,
			))
		}
	}
	sort.Strings(problems)
	return problems
}

// regexGuardFindRepoRoot locates the repository root from the test working
// directory (tools/httpguard under -trimpath).
func regexGuardFindRepoRoot(t interface {
	Helper()
	Fatalf(string, ...any)
}) string {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "extensions")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "tools", "httpguard")); err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate repository root from %q", wd)
		}
		dir = parent
	}
}

// regexGuardLoadBaselineAtBase reads the baseline from a base ref. BASE_SHA is
// the task-supported knob; CI_BASE_SHA and BASE_REF are fallbacks. A missing
// file means this is the introducing PR. A present but malformed baseline is an
// error and must not be silently ignored, because that would disable the
// shrink-only comparison.
func regexGuardLoadBaselineAtBase(repoRoot string) (regexGuardBaseline, bool, error) {
	var refs []string
	if sha := strings.TrimSpace(os.Getenv(regexGuardBaseSHAEnv)); sha != "" {
		refs = append(refs, sha)
	}
	if sha := strings.TrimSpace(os.Getenv("CI_BASE_SHA")); sha != "" {
		refs = append(refs, sha)
	}
	if ref := strings.TrimSpace(os.Getenv("BASE_REF")); ref != "" {
		refs = append(refs, ref)
	}
	refs = append(refs, "upstream/main", "origin/main")

	for _, ref := range refs {
		out, err := exec.Command("git", "-C", repoRoot, "show", ref+":"+regexGuardBaselinePath).Output()
		if err != nil {
			// Ref or file does not exist here; try the next candidate.
			continue
		}
		var b regexGuardBaseline
		if err := json.Unmarshal(out, &b); err != nil {
			return regexGuardBaseline{}, false, fmt.Errorf("parse base baseline at %s: %w", ref, err)
		}
		if b.Files == nil {
			b.Files = map[string]int{}
		}
		return b, true, nil
	}
	return regexGuardBaseline{}, false, nil
}
