// Package httpguard enforces safe file and directory permission bits across
// top-level extensions/ using Go's AST parser and a shrink-only baseline
// ratchet. This file is the standalone permguard platform gate; every symbol
// introduced here carries the PermGuard/permGuard prefix so it cannot collide
// with the other httpguard guards.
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

// PermGuardBaselineFilename is the shrink-only baseline for this gate.
const PermGuardBaselineFilename = "insecure_file_perm_baseline.json"

const permGuardBaselineDescription = "Shrink-only baseline of insecure filesystem permission bits in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. It covers (1) world-writable permissions (perm & 002) on os.WriteFile, os.OpenFile that creates the file, os.Chmod, os.Mkdir, os.MkdirAll and pluginkit.WriteFileAtomic, and (2) group/other-readable permissions (perm & 077) on paths that name credentials, tokens, sessions, cookies, keys or databases. Tighten regular sensitive files to 0600 and sensitive directories to 0700. Entries here are extensions deliberately left untouched (avoided directories or open-PR collisions). Regenerate with UPDATE_PERMGUARD_BASELINE=1 go -C tools test ./httpguard."

// Finding kinds emitted by the permguard gate.
const (
	// PermGuardKindWorldWritable marks a call granting world-write access.
	PermGuardKindWorldWritable FindingKind = "world_writable_file_perm"
	// PermGuardKindSensitiveFile marks a group/other-readable sensitive path.
	PermGuardKindSensitiveFile FindingKind = "insecure_sensitive_file_perm"
)

// permGuardOSFlags is a small table of stable os.O_* flag values used to
// decide whether a statically known flag set excludes O_CREATE. Detection of
// O_CREATE itself is done by identifier name and does not depend on these
// platform values.
var permGuardOSFlags = map[string]int64{
	"O_RDONLY": 0x0,
	"O_WRONLY": 0x1,
	"O_RDWR":   0x2,
	"O_APPEND": 0x400,
	"O_CREATE": 0x40,
	"O_EXCL":   0x80,
	"O_TRUNC":  0x200,
	"O_SYNC":   0x1000,
}

// permGuardSink describes one permission-taking call.
type permGuardSink struct {
	// pathIdx is the argument index holding the file/directory path.
	pathIdx int
	// permIdx is the argument index holding the permission mode.
	permIdx int
	// flagsIdx is the argument index holding open flags (-1 when absent).
	flagsIdx int
	// openFile is true for os.OpenFile, whose create semantics gate reporting.
	openFile bool
}

func permGuardOSSink(name string) (permGuardSink, bool) {
	switch name {
	case "WriteFile":
		return permGuardSink{pathIdx: 0, permIdx: 2}, true
	case "OpenFile":
		return permGuardSink{pathIdx: 0, permIdx: 2, flagsIdx: 1, openFile: true}, true
	case "Chmod":
		return permGuardSink{pathIdx: 0, permIdx: 1}, true
	case "Mkdir":
		return permGuardSink{pathIdx: 0, permIdx: 1}, true
	case "MkdirAll":
		return permGuardSink{pathIdx: 0, permIdx: 1}, true
	}
	return permGuardSink{}, false
}

// ScanPermGuardFile parses a single Go source buffer and returns every
// insecure permission finding. Package-level consts declared in the same file
// are available for mode evaluation.
func ScanPermGuardFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return permGuardScanParsedFile(fset, relPath, file, nil), nil
}

// ScanPermGuardExtensionsDir walks repoRoot/extensions and returns findings
// for all non-test Go files. Package-level consts declared anywhere in the
// same directory/package are shared so cross-file const modes resolve.
func ScanPermGuardExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")

	type parsed struct {
		rel  string
		dir  string
		pkg  string
		file *ast.File
		fset *token.FileSet
	}
	var files []parsed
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
		files = append(files, parsed{
			rel:  rel,
			dir:  filepath.ToSlash(filepath.Dir(rel)),
			pkg:  file.Name.Name,
			file: file,
			fset: fset,
		})
		return nil
	})
	if err != nil {
		return nil, checked, err
	}

	// Build merged const entries per directory/package. Each entry keeps the
	// import info of the file that defines it so qualifier validation stays
	// file-correct even when a const is referenced from another file.
	type pkgKey struct{ dir, pkg string }
	constEntries := map[pkgKey]map[string]permGuardConstEntry{}
	for _, pf := range files {
		key := pkgKey{pf.dir, pf.pkg}
		if constEntries[key] == nil {
			constEntries[key] = map[string]permGuardConstEntry{}
		}
		info := permGuardParseImports(pf.file)
		for name, expr := range permGuardFileConstExprs(pf.file) {
			if _, exists := constEntries[key][name]; !exists {
				constEntries[key][name] = permGuardConstEntry{expr: expr, info: info}
			}
		}
	}

	var findings []Finding
	for _, pf := range files {
		key := pkgKey{pf.dir, pf.pkg}
		pkgConsts := permGuardNewConstEval(constEntries[key])
		fileFindings := permGuardScanParsedFile(pf.fset, pf.rel, pf.file, pkgConsts)
		findings = append(findings, fileFindings...)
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

// permGuardConstEntry is one package-level const expression together with
// the import info of the file that declares it.
type permGuardConstEntry struct {
	expr ast.Expr
	info permGuardImportInfo
}

// permGuardConstEval resolves package-level const expressions lazily.
type permGuardConstEval struct {
	entries  map[string]permGuardConstEntry
	cache    map[string]int64
	strCache map[string]string
	busy     map[string]bool
}

func permGuardNewConstEval(entries map[string]permGuardConstEntry) *permGuardConstEval {
	return &permGuardConstEval{
		entries:  entries,
		cache:    map[string]int64{},
		strCache: map[string]string{},
		busy:     map[string]bool{},
	}
}

func (e *permGuardConstEval) entry(name string) (permGuardConstEntry, bool) {
	ent, ok := e.entries[name]
	return ent, ok
}

func (e *permGuardConstEval) lookup(name string) (int64, bool) {
	if v, ok := e.cache[name]; ok {
		return v, true
	}
	ent, ok := e.entries[name]
	if !ok || e.busy[name] {
		return 0, false
	}
	e.busy[name] = true
	defer delete(e.busy, name)
	v, known := permGuardEval(ent.expr, &ent.info, e, nil, 0)
	if known {
		e.cache[name] = v
	}
	return v, known
}

// lookupString evaluates a package-level string constant (including simple
// concatenation), used to recover path literals declared in another file.
func (e *permGuardConstEval) lookupString(name string) (string, bool) {
	if v, ok := e.strCache[name]; ok {
		return v, true
	}
	ent, ok := e.entries[name]
	if !ok || e.busy[name] {
		return "", false
	}
	e.busy[name] = true
	defer delete(e.busy, name)
	v, known := permGuardEvalString(ent.expr, &ent.info, e, 0)
	if known {
		e.strCache[name] = v
	}
	return v, known
}

// permGuardImportInfo records the resolved qualifier names for the os,
// io/fs and pluginkit packages plus dot-import flags.
type permGuardImportInfo struct {
	osAliases map[string]bool
	fsAliases map[string]bool
	pkAliases map[string]bool
	dotOS     bool
	dotFS     bool
	dotPK     bool
}

func permGuardParseImports(file *ast.File) permGuardImportInfo {
	info := permGuardImportInfo{
		osAliases: map[string]bool{},
		fsAliases: map[string]bool{},
		pkAliases: map[string]bool{},
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		var alias string
		dot := false
		switch {
		case spec.Name == nil:
			switch path {
			case "os":
				alias = "os"
			case "io/fs":
				alias = "fs"
			case "github.com/nwverse/persona-extensions/pluginkit":
				alias = "pluginkit"
			}
		case spec.Name.Name == ".":
			dot = true
		case spec.Name.Name == "_":
			continue
		default:
			alias = spec.Name.Name
		}
		switch path {
		case "os":
			if dot {
				info.dotOS = true
			} else if alias != "" {
				info.osAliases[alias] = true
			}
		case "io/fs":
			if dot {
				info.dotFS = true
			} else if alias != "" {
				info.fsAliases[alias] = true
			}
		case "github.com/nwverse/persona-extensions/pluginkit":
			if dot {
				info.dotPK = true
			} else if alias != "" {
				info.pkAliases[alias] = true
			}
		}
	}
	return info
}

func permGuardScanParsedFile(fset *token.FileSet, relPath string, file *ast.File, pkgConsts *permGuardConstEval) []Finding {
	info := permGuardParseImports(file)
	if len(info.osAliases) == 0 && len(info.pkAliases) == 0 &&
		!info.dotOS && !info.dotPK {
		return nil
	}
	if pkgConsts == nil {
		pkgConsts = permGuardNewConstEval(permGuardFileConstEntries(file, info))
	}

	a := &permGuardAnalyzer{
		fset:   fset,
		rel:    relPath,
		info:   info,
		consts: pkgConsts,
	}

	// Package-level var initializers are scanned with no function-local env.
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, val := range vs.Values {
				a.checkExpr(val, nil)
			}
		}
	}

	// Each function gets its own lexical environment seeded with its
	// receiver, parameters and named results as unknown bindings.
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		env := permGuardNewEnv(nil)
		env.writes = permGuardCollectWrites(fn)
		permGuardBindFieldList(fn.Recv, env)
		permGuardBindFieldList(fn.Type.Params, env)
		permGuardBindFieldList(fn.Type.Results, env)
		for _, stmt := range fn.Body.List {
			a.scanStmt(stmt, env)
		}
	}

	return a.findings
}

// permGuardBindFieldList declares every name in a receiver/parameter/result
// field list as an unknown binding in the current environment.
func permGuardBindFieldList(fl *ast.FieldList, env *permGuardEnv) {
	if fl == nil {
		return
	}
	for _, field := range fl.List {
		for _, name := range field.Names {
			if name.Name != "_" {
				env.declare(name.Name, permGuardBinding{}, name.Obj)
			}
		}
	}
}

// permGuardBinding is the immutable snapshot of a local name at the point it
// was declared or assigned. The value is evaluated immediately against the
// pre-assignment environment so a later rebinding cannot change the snapshot
// held by another name copied from this one (for example `b := a` followed by
// `a = 0o666`), and a self-referential RHS (`mode = mode | 0o066`) resolves
// from the previous value instead of recursing into itself.
type permGuardBinding struct {
	val       int64
	valKnown  bool
	hasCreate bool
	atoms     permGuardPathAtoms
	// root is the stable identity of the binding across branch/closure
	// copies. A newly declared binding is its own root; clones preserve the
	// root. Touched sets key on root so a same-named shadow declared inside a
	// branch (for example `if mode := ...`) cannot invalidate an outer
	// binding of the same name.
	root *permGuardBinding
	// obj is the parser object identity of the declaration. It links a
	// binding to assignment targets and lets the analysis tell a same-scope
	// short declaration that reassigns an existing variable (`mode, x := ...`)
	// from a genuine same-named shadow in a nested block.
	obj *ast.Object
	// synthetic marks a closure-local placeholder conservatively created for
	// a captured binding that may be written after the closure literal.
	synthetic bool
	// source/sourceFrame identify the real captured binding and its owning
	// lexical frame behind a synthetic placeholder.
	source      *permGuardBinding
	sourceFrame *permGuardEnv
	// copied marks a binding copied into a control-flow clone frame. A short
	// declaration in that frame must create a fresh shadow rather than be
	// treated as a same-scope reassignment of the copy.
	copied bool
}

// invalidateValue drops the current value while preserving identity/flags.
func (b *permGuardBinding) invalidateValue() {
	b.val = 0
	b.valKnown = false
	b.hasCreate = false
	b.atoms = permGuardPathAtoms{}
}

// permGuardEnv is one lexical scope frame. Lookup walks the parent chain.
type permGuardEnv struct {
	parent  *permGuardEnv
	vars    map[string]*permGuardBinding
	touched map[*permGuardBinding]bool
	// closure marks frames belonging to a function literal.
	closure bool
	// closureRoot identifies the function literal scope owning a frame.
	// Frames of nested literals have a different root, so a write that
	// crosses this identity is a capture write and is invalidated conservatively.
	closureRoot *permGuardEnv
	// writes maps each declared object to its latest write position anywhere
	// in the enclosing function. A closure captures only objects whose latest
	// write is after the literal, so a value assigned before the closure is
	// not washed away.
	writes map[*ast.Object]permGuardWriteInfo
}

func permGuardNewEnv(parent *permGuardEnv) *permGuardEnv {
	return &permGuardEnv{parent: parent, vars: map[string]*permGuardBinding{}}
}

// child returns a nested lexical frame (a bare block or branch body). It
// inherits the enclosing construct's touched set, closure flag and writes.
func (e *permGuardEnv) child() *permGuardEnv {
	return &permGuardEnv{
		parent:      e,
		vars:        map[string]*permGuardBinding{},
		touched:     e.touched,
		closure:     e.closure,
		closureRoot: e.closureRoot,
		writes:      e.writes,
	}
}

// declare introduces a name in the current frame, shadowing any outer name.
func (e *permGuardEnv) declare(name string, b permGuardBinding, obj *ast.Object) {
	if name == "" || name == "_" {
		return
	}
	bp := &b
	bp.root = bp
	bp.obj = obj
	e.vars[name] = bp
}

func (e *permGuardEnv) lookup(name string) (*permGuardBinding, *permGuardEnv, bool) {
	for f := e; f != nil; f = f.parent {
		if b, ok := f.vars[name]; ok {
			return b, f, true
		}
	}
	return nil, nil, false
}

// lookupRoot finds the binding in this chain with the given stable root.
func (e *permGuardEnv) lookupRoot(root *permGuardBinding) (*permGuardBinding, bool) {
	for f := e; f != nil; f = f.parent {
		for _, b := range f.vars {
			if b.root == root {
				return b, true
			}
		}
	}
	return nil, false
}

// assign updates the nearest existing binding in place so its identity stays
// stable, records its root in the owning construct's touched set, and applies
// closure-capture semantics. It returns false when the name is not declared
// in the chain.
func (e *permGuardEnv) assign(name string, b permGuardBinding) bool {
	if name == "" || name == "_" {
		return false
	}
	var f *permGuardEnv
	var old *permGuardBinding
	for cur := e; cur != nil; cur = cur.parent {
		if found, ok := cur.vars[name]; ok {
			f, old = cur, found
			break
		}
	}
	if old == nil {
		return false
	}

	// A synthetic placeholder stands in for a captured binding that may be
	// written after the closure literal. A nested closure must not write its
	// own concrete value back into the outer scope: the closure may run later
	// or not at all, so invalidate the real captured binding (function frame or
	// enclosing closure frame alike) and keep the new value only in this
	// closure's own placeholder for flow-sensitive reads inside its body.
	if e.closure && old.synthetic {
		// Propagate invalidation through every nested synthetic source until
		// the real function/branch binding is reached, so outer snapshots are
		// not left stale.
		cur := old
		for cur != nil && cur.synthetic {
			src := cur.source
			sf := cur.sourceFrame
			if src != nil {
				src.invalidateValue()
				if sf != nil && sf.touched != nil {
					sf.touched[src.root] = true
				}
			}
			cur = src
		}
		// Keep the new value in this closure's own placeholder only when it is
		// a local of the same literal; a cross-closure write invalidates it.
		if permGuardSameClosure(f, e) {
			permGuardCopyBindingValue(old, b)
		} else {
			old.invalidateValue()
		}
		if f.touched != nil {
			f.touched[old.root] = true
		}
		return true
	}

	// A write whose owning frame belongs to a different closure literal (or
	// to the enclosing function/branch frame) is a capture write: invalidate
	// that live copy. Only a local of the same closure literal is updated in
	// place without crossing the closure boundary.
	if e.closure && !permGuardSameClosure(f, e) {
		old.invalidateValue()
		if f.touched != nil {
			f.touched[old.root] = true
		}
		return true
	}

	permGuardCopyBindingValue(old, b)
	if f.touched != nil {
		f.touched[old.root] = true
	}
	return true
}

// permGuardSameClosure reports whether the frame owning a binding belongs to
// the same function literal as the current environment.
func permGuardSameClosure(frame, env *permGuardEnv) bool {
	if frame == nil || env == nil || !env.closure {
		return false
	}
	return frame.closureRoot != nil && frame.closureRoot == env.closureRoot
}

func permGuardCopyBindingValue(dst *permGuardBinding, b permGuardBinding) {
	dst.val = b.val
	dst.valKnown = b.valKnown
	dst.hasCreate = b.hasCreate
	dst.atoms = b.atoms
}

// cloneWith deep-copies the whole environment chain and assigns the same
// touched set to every copied frame. A fresh touched set isolates one
// control-flow construct.
func (e *permGuardEnv) cloneWith(touched map[*permGuardBinding]bool) *permGuardEnv {
	if e == nil {
		e = permGuardNewEnv(nil)
	}
	c := &permGuardEnv{
		vars:        map[string]*permGuardBinding{},
		touched:     touched,
		closure:     e.closure,
		closureRoot: e.closureRoot,
		writes:      e.writes,
	}
	for name, b := range e.vars {
		cp := *b
		cp.copied = true
		c.vars[name] = &cp
	}
	if e.parent != nil {
		c.parent = e.parent.cloneWith(touched)
	}
	return c
}

// closureEnv creates the scope of a nested function literal. It keeps the
// direct outer environment in its parent chain and installs a synthetic
// shadow only for a captured binding whose object is written after this
// literal. A write inside the closure body stays unknown (a read may precede
// it); a write after the closure completes uses the assigned RHS value when
// statically known, so a risky value bound by a same-statement assignment is
// still reported. A value assigned before the closure is already reflected in
// the current snapshot and is kept; a same-named shadow with a different
// object is unrelated and is not touched.
func (e *permGuardEnv) closureEnv(lit *ast.FuncLit, eval func(ast.Expr) permGuardBinding) *permGuardEnv {
	if e == nil {
		e = permGuardNewEnv(nil)
	}
	litPos := lit.Pos()
	var bodyEnd token.Pos
	if lit.Body != nil {
		bodyEnd = lit.Body.End()
	}
	c := &permGuardEnv{
		parent:  e,
		vars:    map[string]*permGuardBinding{},
		touched: e.touched,
		closure: true,
		writes:  e.writes,
	}
	c.closureRoot = c
	seen := map[string]bool{}
	for cur := e; cur != nil; cur = cur.parent {
		for name, b := range cur.vars {
			if seen[name] {
				continue
			}
			seen[name] = true
			if b.obj == nil {
				continue
			}
			w, ok := e.writes[b.obj]
			if !ok || w.pos <= litPos {
				continue
			}
			sh := &permGuardBinding{
				obj:         b.obj,
				synthetic:   true,
				source:      b,
				sourceFrame: cur,
			}
			sh.root = sh
			// A write outside this literal completes after the closure is
			// created; use its known assigned value. A statement starting
			// inside the body may run after a read, so leave it unknown.
			insideBody := w.start >= litPos && (bodyEnd == token.NoPos || w.start <= bodyEnd)
			if !insideBody && w.rhs != nil && eval != nil {
				if v := eval(w.rhs); v.valKnown {
					permGuardCopyBindingValue(sh, v)
				}
			}
			c.vars[name] = sh
		}
	}
	return c
}

// permGuardAnalyzer walks one function body statement by statement so local
// bindings reflect assignments that precede each sink call.
type permGuardAnalyzer struct {
	fset     *token.FileSet
	rel      string
	info     permGuardImportInfo
	consts   *permGuardConstEval
	findings []Finding
}

// permGuardBranchEnv creates an isolated copy for one control-flow construct
// together with a fresh touched set keyed by binding identity.
func permGuardBranchEnv(env *permGuardEnv) (*permGuardEnv, map[*permGuardBinding]bool) {
	touched := map[*permGuardBinding]bool{}
	return env.cloneWith(touched), touched
}

// snapshot evaluates an RHS expression against the current environment before
// the target binding is updated. The returned snapshot is immutable and is
// what later reads of the name resolve to.
func (a *permGuardAnalyzer) snapshot(expr ast.Expr, env *permGuardEnv) permGuardBinding {
	if expr == nil {
		return permGuardBinding{}
	}
	val, known := permGuardEval(expr, &a.info, a.consts, env, 0)
	return permGuardBinding{
		val:       val,
		valKnown:  known,
		hasCreate: permGuardExprRefsOSCreate(expr, a.info, env, a.consts, 0),
		atoms:     permGuardExprAtoms(expr, env, a.consts, 0),
	}
}

// finishBranch invalidates every outer binding touched by this construct,
// matched by stable binding identity so a same-named shadow declared inside
// the construct does not invalidate an outer binding. When the construct is
// nested, the identity is merged into the enclosing touched set so the outer
// merge invalidates it too. Bindings declared inside the construct are not
// found in the start environment and are left untouched.
func (a *permGuardAnalyzer) finishBranch(env *permGuardEnv, touched map[*permGuardBinding]bool) {
	for root := range touched {
		b, ok := env.lookupRoot(root)
		if !ok {
			continue
		}
		b.invalidateValue()
		if env.touched != nil {
			env.touched[root] = true
		}
	}
}

func (a *permGuardAnalyzer) scanBlock(block *ast.BlockStmt, env *permGuardEnv) {
	if block == nil {
		return
	}
	child := env.child()
	for _, stmt := range block.List {
		a.scanStmt(stmt, child)
	}
}

func (a *permGuardAnalyzer) scanStmt(stmt ast.Stmt, env *permGuardEnv) {
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		a.scanBlock(s, env)

	case *ast.DeclStmt:
		gen, ok := s.Decl.(*ast.GenDecl)
		if !ok || (gen.Tok != token.VAR && gen.Tok != token.CONST) {
			return
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			// Initializer calls are evaluated before the new bindings exist.
			for _, value := range vs.Values {
				a.checkExpr(value, env)
			}
			// Snapshot every initializer before introducing any name so a
			// multi-name declaration reads the pre-declaration environment.
			snaps := make([]permGuardBinding, len(vs.Names))
			if len(vs.Values) == len(vs.Names) {
				for i := range vs.Names {
					snaps[i] = a.snapshot(vs.Values[i], env)
				}
			}
			for i, name := range vs.Names {
				env.declare(name.Name, snaps[i], name.Obj)
			}
		}

	case *ast.AssignStmt:
		// Calls and nested closures inside assignment targets (for example
		// `m[key()] = ...` or `m[func() ...]() = ...`) are evaluated before
		// the RHS and must be scanned too.
		for _, lhs := range s.Lhs {
			a.checkExpr(lhs, env)
		}
		// RHS calls run against the pre-assignment environment.
		for _, rhs := range s.Rhs {
			a.checkExpr(rhs, env)
		}
		compound := s.Tok != token.ASSIGN && s.Tok != token.DEFINE
		if compound {
			// Compound assignment cannot be folded to one constant value.
			for _, lhs := range s.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					env.assign(id.Name, permGuardBinding{})
				}
			}
			return
		}
		// Evaluate every RHS snapshot before updating any LHS so swaps such as
		// `a, b = b, a` see the old values. A count mismatch (multi-return)
		// leaves every target unknown.
		snaps := make([]permGuardBinding, len(s.Lhs))
		if len(s.Rhs) == len(s.Lhs) {
			for i, lhs := range s.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
					snaps[i] = a.snapshot(s.Rhs[i], env)
				}
			}
		}
		for i, lhs := range s.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			if s.Tok == token.DEFINE {
				// A short declaration that names an existing variable in the
				// same block reassigns it (`mode, x := ...`). A name that only
				// exists as a branch-clone copy (or absent from this frame) is
				// a genuine shadow declaration.
				if existing, ok := env.vars[id.Name]; ok && !existing.copied {
					env.assign(id.Name, snaps[i])
				} else {
					env.declare(id.Name, snaps[i], id.Obj)
				}
			} else if !env.assign(id.Name, snaps[i]) {
				env.declare(id.Name, snaps[i], id.Obj)
			}
		}

	case *ast.ExprStmt:
		a.checkExpr(s.X, env)
	case *ast.ReturnStmt:
		for _, r := range s.Results {
			a.checkExpr(r, env)
		}
	case *ast.GoStmt:
		a.checkExpr(s.Call, env)
	case *ast.DeferStmt:
		a.checkExpr(s.Call, env)
	case *ast.SendStmt:
		a.checkExpr(s.Chan, env)
		a.checkExpr(s.Value, env)
	case *ast.IncDecStmt:
		// The target expression can itself contain a call or closure.
		a.checkExpr(s.X, env)
		if id, ok := s.X.(*ast.Ident); ok {
			env.assign(id.Name, permGuardBinding{})
		}
	case *ast.LabeledStmt:
		a.scanStmt(s.Stmt, env)

	case *ast.IfStmt:
		a.scanIf(s, env)
	case *ast.ForStmt:
		a.scanFor(s, env)
	case *ast.RangeStmt:
		a.scanRange(s, env)
	case *ast.SwitchStmt:
		a.scanSwitch(s, env)
	case *ast.TypeSwitchStmt:
		a.scanTypeSwitch(s, env)
	case *ast.SelectStmt:
		a.scanSelect(s, env)
	case *ast.BranchStmt:
		// Jump statements carry no permission call.
	}
}

func (a *permGuardAnalyzer) scanIf(s *ast.IfStmt, env *permGuardEnv) {
	initEnv, touched := permGuardBranchEnv(env)
	if s.Init != nil {
		a.scanStmt(s.Init, initEnv)
	}
	a.checkExpr(s.Cond, initEnv)
	// Then and else derive independently from the init scope so the init
	// bindings (for example `m := ...`) are visible in both branches while
	// neither branch's assignments leak into the other.
	thenEnv := initEnv.cloneWith(touched)
	a.scanBlock(s.Body, thenEnv)
	if s.Else != nil {
		elseEnv := initEnv.cloneWith(touched)
		a.scanStmt(s.Else, elseEnv)
	}
	a.finishBranch(env, touched)
}

func (a *permGuardAnalyzer) scanFor(s *ast.ForStmt, env *permGuardEnv) {
	br, touched := permGuardBranchEnv(env)
	if s.Init != nil {
		a.scanStmt(s.Init, br)
	}
	a.checkExpr(s.Cond, br)
	a.scanBlock(s.Body, br)
	if s.Post != nil {
		a.scanStmt(s.Post, br)
	}
	a.finishBranch(env, touched)
}

func (a *permGuardAnalyzer) scanRange(s *ast.RangeStmt, env *permGuardEnv) {
	br, touched := permGuardBranchEnv(env)
	a.checkExpr(s.X, br)
	// Targets can be index/selector expressions containing nested calls or
	// closures; scan them before assigning iteration values.
	for _, target := range []ast.Expr{s.Key, s.Value} {
		a.checkExpr(target, br)
	}
	for _, expr := range []ast.Expr{s.Key, s.Value} {
		id, ok := expr.(*ast.Ident)
		if !ok || id.Name == "_" {
			continue
		}
		if s.Tok == token.ASSIGN {
			// `for mode = range ...` writes an existing outer binding; mark it
			// unknown and let the loop merge invalidate it after the loop.
			if !br.assign(id.Name, permGuardBinding{}) {
				br.declare(id.Name, permGuardBinding{}, id.Obj)
			}
		} else {
			// `for mode := range ...` introduces an opaque iteration value.
			br.declare(id.Name, permGuardBinding{}, id.Obj)
		}
	}
	a.scanBlock(s.Body, br)
	a.finishBranch(env, touched)
}

func (a *permGuardAnalyzer) scanSwitch(s *ast.SwitchStmt, env *permGuardEnv) {
	br, touched := permGuardBranchEnv(env)
	if s.Init != nil {
		a.scanStmt(s.Init, br)
	}
	if s.Tag != nil {
		a.checkExpr(s.Tag, br)
	}
	for _, item := range s.Body.List {
		cc, ok := item.(*ast.CaseClause)
		if !ok {
			continue
		}
		// Each case gets an isolated copy of the switch scope so an outer
		// assignment in one case cannot leak into a sibling case.
		caseEnv := br.cloneWith(touched)
		for _, expr := range cc.List {
			a.checkExpr(expr, caseEnv)
		}
		for _, stmt := range cc.Body {
			a.scanStmt(stmt, caseEnv)
		}
	}
	a.finishBranch(env, touched)
}

func (a *permGuardAnalyzer) scanTypeSwitch(s *ast.TypeSwitchStmt, env *permGuardEnv) {
	br, touched := permGuardBranchEnv(env)
	if s.Init != nil {
		a.scanStmt(s.Init, br)
	}
	if s.Assign != nil {
		a.scanStmt(s.Assign, br)
	}
	for _, item := range s.Body.List {
		cc, ok := item.(*ast.CaseClause)
		if !ok {
			continue
		}
		caseEnv := br.cloneWith(touched)
		for _, stmt := range cc.Body {
			a.scanStmt(stmt, caseEnv)
		}
	}
	a.finishBranch(env, touched)
}

func (a *permGuardAnalyzer) scanSelect(s *ast.SelectStmt, env *permGuardEnv) {
	br, touched := permGuardBranchEnv(env)
	for _, item := range s.Body.List {
		cc, ok := item.(*ast.CommClause)
		if !ok {
			continue
		}
		caseEnv := br.cloneWith(touched)
		if cc.Comm != nil {
			a.scanStmt(cc.Comm, caseEnv)
		}
		for _, stmt := range cc.Body {
			a.scanStmt(stmt, caseEnv)
		}
	}
	a.finishBranch(env, touched)
}

// checkExpr finds sink calls inside one expression using the current
// environment. A nested function literal is scanned in an isolated clone and
// is not descended into by the outer inspector.
func (a *permGuardAnalyzer) checkExpr(expr ast.Expr, env *permGuardEnv) {
	if expr == nil {
		return
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		if n == nil {
			return true
		}
		if lit, ok := n.(*ast.FuncLit); ok {
			a.scanFuncLit(lit, env)
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		a.checkCall(call, env)
		return true
	})
}

func (a *permGuardAnalyzer) scanFuncLit(lit *ast.FuncLit, env *permGuardEnv) {
	closure := env.closureEnv(lit, func(expr ast.Expr) permGuardBinding {
		return a.snapshot(expr, env)
	})
	permGuardBindFieldList(lit.Type.Params, closure)
	permGuardBindFieldList(lit.Type.Results, closure)
	if lit.Body != nil {
		for _, stmt := range lit.Body.List {
			a.scanStmt(stmt, closure)
		}
	}
}

// permGuardCollectWrites maps each local object to the latest source position
// at which it is assigned anywhere in the function. Object identity keeps a
// same-scope short declaration that reassigns an existing variable
// (`mode, x := ...`, sharing the existing object) distinct from a same-named
// shadow in a nested block (a new object). The latest position lets closure
// analysis unknownize a capture only when a write can occur after the literal.
// permGuardWriteInfo records the latest assignment to one object in the
// enclosing function. pos is the end of the enclosing statement so a closure
// literal in an RHS is evaluated before that rebind is treated as a future
// write; rhs carries the simple assigned expression when statically known.
type permGuardWriteInfo struct {
	start token.Pos
	pos   token.Pos
	rhs   ast.Expr
}

func permGuardCollectWrites(fn *ast.FuncDecl) map[*ast.Object]permGuardWriteInfo {
	out := map[*ast.Object]permGuardWriteInfo{}
	if fn == nil || fn.Body == nil {
		return out
	}
	record := func(id *ast.Ident, start, end token.Pos, rhs ast.Expr) {
		if id == nil || id.Obj == nil {
			return
		}
		if end >= out[id.Obj].pos {
			out[id.Obj] = permGuardWriteInfo{start: start, pos: end, rhs: rhs}
		}
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			// `:=` reuses the object of an existing variable in the same
			// scope while a new shadow gets a new object. End positions order
			// an RHS closure before its enclosing rebind.
			simple := s.Tok == token.ASSIGN || s.Tok == token.DEFINE
			for i, lhs := range s.Lhs {
				id, _ := lhs.(*ast.Ident)
				var rhs ast.Expr
				if simple && len(s.Rhs) == len(s.Lhs) {
					rhs = s.Rhs[i]
				}
				record(id, s.Pos(), s.End(), rhs)
			}
		case *ast.IncDecStmt:
			if id, ok := s.X.(*ast.Ident); ok {
				record(id, s.Pos(), s.End(), nil)
			}
		case *ast.RangeStmt:
			if id, ok := s.Key.(*ast.Ident); ok {
				record(id, s.Pos(), s.End(), nil)
			}
			if id, ok := s.Value.(*ast.Ident); ok {
				record(id, s.Pos(), s.End(), nil)
			}
		}
		return true
	})
	return out
}

// checkCall evaluates one recognized permission-taking call against the
// current lexical/flow environment and records any findings.
func (a *permGuardAnalyzer) checkCall(call *ast.CallExpr, env *permGuardEnv) {
	pkg, fn, recognized := permGuardResolveCall(call.Fun, a.info)
	if !recognized {
		return
	}
	sink, ok := permGuardOSSink(fn)
	if pkg == "pluginkit" {
		if fn != "WriteFileAtomic" {
			return
		}
		sink = permGuardSink{pathIdx: 0, permIdx: 2}
	} else if !ok {
		return
	}
	if sink.pathIdx >= len(call.Args) || sink.permIdx >= len(call.Args) {
		return
	}

	pathAtoms := permGuardExprAtoms(call.Args[sink.pathIdx], env, a.consts, 0)
	pathText := permGuardAtomsText(pathAtoms)
	permVal, permKnown := permGuardEval(call.Args[sink.permIdx], &a.info, a.consts, env, 0)

	// OpenFile create semantics. World-writable is reported when O_CREATE is
	// statically present, or when creation cannot be excluded while the mode is
	// explicitly non-zero. The sensitive rule is stricter and always requires
	// a statically present O_CREATE. Both flag checks read the same current
	// local value table as the permission evaluation.
	hasCreate := false
	flagsKnown := true
	if sink.openFile && sink.flagsIdx < len(call.Args) {
		flagsExpr := call.Args[sink.flagsIdx]
		hasCreate = permGuardExprRefsOSCreate(flagsExpr, a.info, env, a.consts, 0)
		_, flagsKnown = permGuardEval(flagsExpr, &a.info, a.consts, env, 0)
	}

	worldEligible := !sink.openFile
	sensitiveEligible := !sink.openFile
	if sink.openFile {
		switch {
		case hasCreate:
			worldEligible = true
			sensitiveEligible = true
		case flagsKnown:
			// Flags resolve without O_CREATE: creation is excluded.
			worldEligible = false
			sensitiveEligible = false
		default:
			// Unknown flags: creation cannot be excluded.
			worldEligible = permKnown && permVal != 0
			sensitiveEligible = false
		}
	}

	if permKnown && permVal&0o002 != 0 && worldEligible {
		a.findings = append(a.findings, Finding{
			File:   a.rel,
			Line:   a.fset.Position(call.Pos()).Line,
			Kind:   PermGuardKindWorldWritable,
			Detail: fmt.Sprintf("%s.%s(%s) grants world-writable mode %s (perm & 002)", pkg, fn, pathText, permGuardOctal(permVal)),
		})
	}

	if permKnown && permVal&0o077 != 0 && sensitiveEligible &&
		permGuardPathSensitive(pathAtoms) && !permGuardIsPublicArtifact(pathAtoms) {
		a.findings = append(a.findings, Finding{
			File:   a.rel,
			Line:   a.fset.Position(call.Pos()).Line,
			Kind:   PermGuardKindSensitiveFile,
			Detail: fmt.Sprintf("%s.%s(%s) grants group/other access to a sensitive path with mode %s (perm & 077); restrict to 0600 for files or 0700 for directories", pkg, fn, pathText, permGuardOctal(permVal)),
		})
	}
}

// permGuardResolveCall maps a call function expression to its package and
// function name, honoring default names, custom aliases and dot imports.
func permGuardResolveCall(fun ast.Expr, info permGuardImportInfo) (pkg, fn string, ok bool) {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		ident, isIdent := f.X.(*ast.Ident)
		if !isIdent || ident.Obj != nil {
			return "", "", false
		}
		if info.osAliases[ident.Name] {
			if _, ok := permGuardOSSink(f.Sel.Name); ok {
				return "os", f.Sel.Name, true
			}
		}
		if info.pkAliases[ident.Name] && f.Sel.Name == "WriteFileAtomic" {
			return "pluginkit", f.Sel.Name, true
		}
	case *ast.Ident:
		if f.Obj != nil {
			return "", "", false
		}
		if info.dotOS {
			if _, known := permGuardOSSink(f.Name); known {
				return "os", f.Name, true
			}
		}
		if info.dotPK && f.Name == "WriteFileAtomic" {
			return "pluginkit", f.Name, true
		}
	}
	return "", "", false
}

// permGuardExprRefsOSCreate walks an expression for an os.O_CREATE selector
// (or dot-imported O_CREATE identifier), following the current local binding
// and package-level const definitions so aliased flags resolve at the call
// site. It shares the same flow-sensitive environment as permGuardEval.
func permGuardExprRefsOSCreate(expr ast.Expr, info permGuardImportInfo, env *permGuardEnv, consts *permGuardConstEval, depth int) bool {
	if expr == nil || depth > 32 {
		return false
	}
	switch e := expr.(type) {
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok && id.Obj == nil &&
			info.osAliases[id.Name] && e.Sel.Name == "O_CREATE" {
			return true
		}
		return permGuardExprRefsOSCreate(e.X, info, env, consts, depth+1)
	case *ast.Ident:
		if env != nil {
			if binding, _, ok := env.lookup(e.Name); ok {
				// A function-local name never falls back to a same-named
				// package constant. Read its immutable snapshot.
				return binding.hasCreate
			}
		}
		if consts != nil {
			if ent, ok := consts.entry(e.Name); ok {
				return permGuardExprRefsOSCreate(ent.expr, ent.info, nil, consts, depth+1)
			}
		}
		if e.Obj == nil && info.dotOS && e.Name == "O_CREATE" {
			return true
		}
		return false
	case *ast.BinaryExpr:
		return permGuardExprRefsOSCreate(e.X, info, env, consts, depth+1) ||
			permGuardExprRefsOSCreate(e.Y, info, env, consts, depth+1)
	case *ast.ParenExpr:
		return permGuardExprRefsOSCreate(e.X, info, env, consts, depth+1)
	case *ast.CallExpr:
		for _, arg := range e.Args {
			if permGuardExprRefsOSCreate(arg, info, env, consts, depth+1) {
				return true
			}
		}
	}
	return false
}

// permGuardEval statically evaluates an integer mode/flags expression. The
// second return is false when any operand cannot be resolved, in which case
// callers must not report. The qualifier/dot-import info of the file that
// defines the expression is required so same-named constants or conversions
// from unrelated packages are not mistaken for os/io-fs values.
func permGuardEval(expr ast.Expr, info *permGuardImportInfo, consts *permGuardConstEval, env *permGuardEnv, depth int) (int64, bool) {
	if expr == nil || depth > 32 {
		return 0, false
	}
	if info == nil {
		info = &permGuardImportInfo{}
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.INT {
			return 0, false
		}
		v, err := strconv.ParseInt(e.Value, 0, 64)
		if err != nil {
			return 0, false
		}
		return v, true
	case *ast.ParenExpr:
		return permGuardEval(e.X, info, consts, env, depth+1)
	case *ast.CallExpr:
		// os.FileMode(...) / fs.FileMode(...) conversion wrapper, also under
		// a custom alias or dot import; unrelated X.FileMode is not evaluated.
		switch f := e.Fun.(type) {
		case *ast.SelectorExpr:
			if f.Sel.Name != "FileMode" {
				return 0, false
			}
			id, ok := f.X.(*ast.Ident)
			if !ok || id.Obj != nil || (!info.osAliases[id.Name] && !info.fsAliases[id.Name]) {
				return 0, false
			}
		case *ast.Ident:
			if f.Name != "FileMode" || f.Obj != nil || (!info.dotOS && !info.dotFS) {
				return 0, false
			}
		default:
			return 0, false
		}
		if len(e.Args) != 1 {
			return 0, false
		}
		return permGuardEval(e.Args[0], info, consts, env, depth+1)
	case *ast.SelectorExpr:
		id, ok := e.X.(*ast.Ident)
		if !ok || id.Obj != nil {
			return 0, false
		}
		if info.osAliases[id.Name] {
			if v, ok := permGuardOSFlags[e.Sel.Name]; ok {
				return v, true
			}
			if e.Sel.Name == "ModePerm" {
				return 0o777, true
			}
		}
		if info.fsAliases[id.Name] && e.Sel.Name == "ModePerm" {
			return 0o777, true
		}
		return 0, false
	case *ast.Ident:
		// A function-local binding never falls back to a same-named package
		// const or dot-imported constant. Read its immutable snapshot; an
		// unknown snapshot stays unknown.
		if env != nil {
			if binding, _, ok := env.lookup(e.Name); ok {
				return binding.val, binding.valKnown
			}
		}
		if consts != nil {
			if v, ok := consts.lookup(e.Name); ok {
				return v, true
			}
		}
		// Dot-imported os/fs constants.
		if info.dotOS {
			if v, ok := permGuardOSFlags[e.Name]; ok {
				return v, true
			}
			if e.Name == "ModePerm" {
				return 0o777, true
			}
		}
		if info.dotFS && e.Name == "ModePerm" {
			return 0o777, true
		}
		return 0, false
	case *ast.BinaryExpr:
		lv, lok := permGuardEval(e.X, info, consts, env, depth+1)
		rv, rok := permGuardEval(e.Y, info, consts, env, depth+1)
		if !lok || !rok {
			return 0, false
		}
		switch e.Op {
		case token.OR:
			return lv | rv, true
		case token.AND:
			return lv & rv, true
		case token.XOR:
			return lv ^ rv, true
		case token.ADD:
			return lv + rv, true
		case token.SUB:
			return lv - rv, true
		case token.SHL:
			return lv << rv, true
		}
		return 0, false
	case *ast.UnaryExpr:
		v, ok := permGuardEval(e.X, info, consts, env, depth+1)
		if !ok {
			return 0, false
		}
		switch e.Op {
		case token.XOR:
			return ^v, true
		case token.SUB:
			return -v, true
		}
		return 0, false
	}
	return 0, false
}

// permGuardFileConstExprs returns package-level const expressions declared in
// one file, keyed by name.
func permGuardFileConstExprs(file *ast.File) map[string]ast.Expr {
	out := map[string]ast.Expr{}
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
				if i < len(vs.Values) && vs.Values[i] != nil {
					out[name.Name] = vs.Values[i]
				}
			}
		}
	}
	return out
}

// permGuardFileConstEntries maps const names to their expression and the
// import info of the file that declares them.
func permGuardFileConstEntries(file *ast.File, info permGuardImportInfo) map[string]permGuardConstEntry {
	out := map[string]permGuardConstEntry{}
	for name, expr := range permGuardFileConstExprs(file) {
		out[name] = permGuardConstEntry{expr: expr, info: info}
	}
	return out
}

// permGuardPathAtoms is the structured result of inspecting a path argument:
// literal string fragments (which may contain "/" or "\\" separators) and
// identifier/field name tokens. Generic path-constructor function names are
// deliberately absent so a trailing "Join" can never corrupt a basename check.
type permGuardPathAtoms struct {
	literals []string
	words    []string
}

func permGuardExprAtoms(expr ast.Expr, env *permGuardEnv, consts *permGuardConstEval, depth int) permGuardPathAtoms {
	var a permGuardPathAtoms
	if expr == nil || depth > 32 {
		return a
	}
	add := func(x permGuardPathAtoms) {
		a.literals = append(a.literals, x.literals...)
		a.words = append(a.words, x.words...)
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			if s, err := strconv.Unquote(e.Value); err == nil {
				a.literals = append(a.literals, s)
			}
		}
	case *ast.ParenExpr:
		add(permGuardExprAtoms(e.X, env, consts, depth+1))
	case *ast.BinaryExpr:
		add(permGuardExprAtoms(e.X, env, consts, depth+1))
		add(permGuardExprAtoms(e.Y, env, consts, depth+1))
	case *ast.Ident:
		// Always keep the identifier word: the parser leaves package-level
		// const/var references with Obj == nil, so dropping it would lose
		// cross-file names such as a sibling-file tokenFile constant.
		a.words = append(a.words, e.Name)
		if env != nil {
			if binding, _, ok := env.lookup(e.Name); ok {
				// Read the immutable atoms snapshot from declaration/assignment.
				add(binding.atoms)
			} else if consts != nil {
				if s, ok := consts.lookupString(e.Name); ok {
					a.literals = append(a.literals, s)
				}
			}
		} else if consts != nil {
			if s, ok := consts.lookupString(e.Name); ok {
				a.literals = append(a.literals, s)
			}
		}
	case *ast.SelectorExpr:
		add(permGuardExprAtoms(e.X, env, consts, depth+1))
		a.words = append(a.words, e.Sel.Name)
	case *ast.CallExpr:
		// Only arguments carry path data. Constructor function names such as
		// Join/Clean/Abs/Dir/Base/Sprintf are intentionally not collected.
		for _, arg := range e.Args {
			add(permGuardExprAtoms(arg, env, consts, depth+1))
		}
	case *ast.IndexExpr:
		add(permGuardExprAtoms(e.X, env, consts, depth+1))
		add(permGuardExprAtoms(e.Index, env, consts, depth+1))
	case *ast.StarExpr:
		add(permGuardExprAtoms(e.X, env, consts, depth+1))
	}
	return a
}

func permGuardAtomsText(a permGuardPathAtoms) string {
	parts := make([]string, 0, len(a.literals)+len(a.words))
	parts = append(parts, a.literals...)
	parts = append(parts, a.words...)
	return strings.Join(parts, " ")
}

// permGuardEvalString evaluates a string constant expression (literal,
// parenthesized or simple concatenation), following package-level constants.
func permGuardEvalString(expr ast.Expr, info *permGuardImportInfo, consts *permGuardConstEval, depth int) (string, bool) {
	if expr == nil || depth > 32 {
		return "", false
	}
	if info == nil {
		info = &permGuardImportInfo{}
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.ParenExpr:
		return permGuardEvalString(e.X, info, consts, depth+1)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		l, lok := permGuardEvalString(e.X, info, consts, depth+1)
		r, rok := permGuardEvalString(e.Y, info, consts, depth+1)
		if !lok || !rok {
			return "", false
		}
		return l + r, true
	case *ast.Ident:
		if consts != nil {
			return consts.lookupString(e.Name)
		}
		return "", false
	}
	return "", false
}

// permGuardWords splits a path string into lowercase word tokens, honoring
// separators and camelCase boundaries.
func permGuardWords(text string) []string {
	var words []string
	var cur []rune
	runes := []rune(text)

	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = nil
		}
	}
	for i, r := range runes {
		isAlpha := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if !isAlpha && !isDigit {
			flush()
			continue
		}
		if isAlpha && r >= 'A' && r <= 'Z' && len(cur) > 0 {
			prev := cur[len(cur)-1]
			prevLower := prev >= 'a' && prev <= 'z'
			prevDigit := prev >= '0' && prev <= '9'
			// Boundary before an uppercase when the previous rune is a
			// lowercase letter/digit, or when this uppercase starts the
			// last capital of an acronym followed by a lowercase.
			nextLower := i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
			if prevLower || prevDigit || (prev >= 'A' && prev <= 'Z' && nextLower) {
				flush()
			}
		}
		if isAlpha {
			if r >= 'A' && r <= 'Z' {
				r += 'a' - 'A'
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

// permGuardSensitiveKeywords are exact word matches after tokenization. The
// list follows the high-confidence contract: standalone "key" is deliberately
// absent because it commonly names cache/worktree keys rather than secrets;
// key material is matched via api_key/private_key/privkey and the .key/.pem
// extensions instead.
var permGuardSensitiveKeywords = map[string]bool{
	"token":       true,
	"tokens":      true,
	"secret":      true,
	"secrets":     true,
	"cred":        true,
	"creds":       true,
	"credential":  true,
	"credentials": true,
	"auth":        true,
	"oauth":       true,
	"cookie":      true,
	"cookies":     true,
	"session":     true,
	"sessions":    true,
	"password":    true,
	"passwd":      true,
	"privkey":     true,
	"sqlite":      true,
	"sqlite3":     true,
}

// permGuardSensitiveCompounds are separator-stripped substrings matched on the
// normalized path (e.g. api_key -> apikey).
var permGuardSensitiveCompounds = []string{
	"apikey",
	"privatekey",
	"privkey",
	"password",
	"passwd",
	"credentials",
}

// permGuardPublicSegments mark non-sensitive public/test/asset path segments
// that suppress the sensitive finding.
// permGuardPublicExts are documentation/image/metadata extensions that hold
// public artifacts rather than credentials.
var permGuardPublicExts = map[string]bool{
	".md": true, ".markdown": true, ".rst": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".svg": true, ".webp": true, ".ico": true, ".bmp": true,
	".pdf": true, ".html": true, ".css": true,
}

// permGuardPathSensitive reports whether any literal fragment, path segment
// or identifier word names a credential, secret, token, session, cookie, key or
// database by segment/word boundary. Each literal fragment is checked
// independently so a trailing constructor name can never mask a basename.
func permGuardPathSensitive(atoms permGuardPathAtoms) bool {
	var joined strings.Builder
	for _, lit := range atoms.literals {
		joined.WriteString(lit)
		joined.WriteByte(' ')
	}
	for _, word := range atoms.words {
		joined.WriteString(word)
		joined.WriteByte(' ')
	}
	lowerJoined := strings.ToLower(joined.String())
	normalized := strings.NewReplacer("_", "", "-", "", ".", "", " ", "", "/", "", "\\", "").Replace(lowerJoined)

	for _, compound := range permGuardSensitiveCompounds {
		if strings.Contains(normalized, compound) {
			return true
		}
	}

	for _, lit := range atoms.literals {
		lower := strings.ToLower(lit)
		clean := strings.ReplaceAll(lower, "\\", "/")
		base := permGuardBaseName(clean)
		switch {
		case strings.HasSuffix(base, ".pem"),
			strings.HasSuffix(base, ".key"),
			strings.HasSuffix(base, ".db"),
			strings.HasSuffix(base, ".sqlite"),
			strings.HasSuffix(base, ".sqlite3"):
			return true
		}
		for _, seg := range strings.Split(clean, "/") {
			if seg == "state.json" || seg == "store.json" {
				return true
			}
		}
		for _, word := range permGuardWords(lit) {
			if permGuardSensitiveKeywords[word] {
				return true
			}
		}
	}

	for _, raw := range atoms.words {
		for _, word := range permGuardWords(raw) {
			if permGuardSensitiveKeywords[word] {
				return true
			}
		}
	}
	return false
}

// permGuardLastLiteralBase returns the basename of the final path literal.
// Identifiers without a literal do not yield a filename for extension checks.
func permGuardLastLiteralBase(atoms permGuardPathAtoms) string {
	for i := len(atoms.literals) - 1; i >= 0; i-- {
		if base := strings.ToLower(permGuardBaseName(atoms.literals[i])); base != "" {
			return base
		}
	}
	return ""
}

// permGuardIsPublicArtifact suppresses findings only when the file itself is
// intrinsically public: documentation, images or a README/SKILL-style name.
// A parent directory such as cache, export, report, test or assets never
// exempts an explicitly sensitive filename (for example token.json inside a
// cache directory is still a real leak); test fixtures are excluded at the
// directory/file walker level instead.
func permGuardIsPublicArtifact(atoms permGuardPathAtoms) bool {
	base := permGuardLastLiteralBase(atoms)
	if base == "" {
		return false
	}
	if ext := filepath.Ext(base); ext != "" && permGuardPublicExts[ext] {
		return true
	}
	for _, prefix := range []string{"readme", "skill", "changelog", "license", "notice"} {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	return false
}

func permGuardBaseName(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		p = p[i+1:]
	}
	return p
}

func permGuardOctal(v int64) string {
	return fmt.Sprintf("0o%03o", v&0o7777)
}

// permGuardEvaluateBaseline compares findings against the shrink-only
// baseline. Over-baseline files block; files that improved below baseline
// also block until the baseline is tightened with UPDATE_PERMGUARD_BASELINE=1.
func permGuardEvaluateBaseline(findings []Finding, baseline map[string]int) []string {
	actual := CountByFile(findings)
	byFile := map[string][]Finding{}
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
				"%s: found %d insecure file-permission finding(s), baseline allows %d (%s); tighten sensitive files to 0600, sensitive directories to 0700 and never use world-writable modes",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_PERMGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, PermGuardBaselineFilename,
			))
		}
	}
	return problems
}
