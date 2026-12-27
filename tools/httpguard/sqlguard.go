// sqlguard.go enforces that SQL execution calls across top-level extensions/
// receive a query string that is provably static, using Go's AST parser and a
// shrink-only baseline ratchet. Dynamic SQL built with fmt.Sprintf, string
// concatenation, builders or unproven variables is reported so callers bind
// values through placeholders (? or $1) instead of interpolating them.
//
// The guard is intentionally precise about receivers: a call is only treated
// as SQL execution when its receiver is statically known to be a
// database/sql (or common SQL driver-library) DB/Tx/Stmt/Conn value. This keeps
// url.Values.Query, os/exec and custom business methods with the same name
// out of scope.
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

// sqlGuardKindDynamicQuery classifies a SQL execution call whose query
// argument is not provably static.
const sqlGuardKindDynamicQuery FindingKind = "sql_dynamic_query"

// sqlGuardBaselineFilename is the shrink-only baseline for dynamic SQL calls.
const sqlGuardBaselineFilename = "sql_injection_baseline.json"

// sqlGuardBaselinePath is the repository-relative baseline path.
const sqlGuardBaselinePath = "tools/httpguard/" + sqlGuardBaselineFilename

const sqlGuardBaselineDescription = "Shrink-only baseline of SQL execution calls (Query/QueryContext/QueryRow/QueryRowContext/Exec/ExecContext/Prepare/PrepareContext) in extensions/ non-test Go code whose query argument is not a compile-time static string or a safe placeholder builder. Counts may stay the same or decrease, never increase; files not listed allow 0. Build the SQL text from literals/constants and bind values with ? or $1 placeholders."

// sqlGuardRecvKind identifies the SQL receiver type kind.
type sqlGuardRecvKind int

const (
	sqlGuardRecvNone sqlGuardRecvKind = iota
	sqlGuardRecvDB
	sqlGuardRecvTx
	sqlGuardRecvStmt
	sqlGuardRecvConn
)

// sqlGuardState describes whether a string value is a compile-time constant.
type sqlGuardState int

const (
	sqlGuardUnknown sqlGuardState = iota // dynamic or not provable
	sqlGuardStatic                       // provably constant text (value may be empty)
)

// sqlGuardBinding is one lexical variable binding.
type sqlGuardBinding struct {
	pos token.Pos

	state sqlGuardState
	value string // constant text when state is sqlGuardStatic

	// SQL receiver classification.
	recv       sqlGuardRecvKind
	structName string // named local struct type when the root is a struct
	pkgPath    string // imported package path of the SQL receiver type

	// strings.Builder / bytes.Buffer tracking.
	builder    bool
	builderPtr bool // binding is a *strings.Builder / *bytes.Buffer

	// Slice tracking for strings.Join(placeholders, ",").
	isSlice        bool
	sliceLocal     bool // constructed locally (empty/make/literal), not an external parameter
	sliceAllStatic bool
	sliceTainted   bool
	sliceValues    []string

	// pkgLevel marks a package-scope variable, which is globally mutable and
	// must never be treated as provably static dataflow.
	pkgLevel bool
}

// sqlGuardCopy is a restorable snapshot of a binding's dataflow fields.
type sqlGuardCopy struct {
	state          sqlGuardState
	value          string
	isSlice        bool
	sliceLocal     bool
	sliceAllStatic bool
	sliceTainted   bool
	sliceValues    []string
}

// sqlGuardScope is one lexical frame.
type sqlGuardScope struct {
	parent *sqlGuardScope
	vars   map[string]*sqlGuardBinding
}

// sqlGuardFlow describes how a statement list leaves its block.
type sqlGuardFlow uint8

const (
	sqlGuardFlowFallthrough sqlGuardFlow = iota
	sqlGuardFlowBreak
	sqlGuardFlowContinue
	sqlGuardFlowReturn
	// sqlGuardFlowTerminated means every path left the statement, but the
	// concrete jump target differs between branches (e.g. break in one arm,
	// continue in the other).
	sqlGuardFlowTerminated
)

// sqlGuardJumpTarget tracks break/continue exits collected while walking a
// loop or switch so their states can be merged after the construct.
type sqlGuardJumpTarget struct {
	kind      string // "loop", "switch", "select"
	label     string
	breaks    []map[*sqlGuardBinding]sqlGuardCopy
	continues []map[*sqlGuardBinding]sqlGuardCopy
}

// sqlGuardFieldInfo is a resolved struct field or function result type.
type sqlGuardFieldInfo struct {
	kind       sqlGuardRecvKind
	structName string
	isSlice    bool
	pkgPath    string // imported package path for package-qualified SQL types
}

// sqlGuardPkgIndex holds package-wide type information needed to resolve
// receivers declared in another file of the same package.
type sqlGuardPkgIndex struct {
	structs map[string]map[string]sqlGuardFieldInfo
	// embeds maps a struct name to embedded SQL receiver kind -> import path.
	embeds map[string]map[sqlGuardRecvKind]string
	// vars maps a package-level variable name to its declared type.
	vars map[string]sqlGuardFieldInfo
	// funcs maps package-level function names to their result types.
	// Methods are intentionally excluded (they are not bare callables).
	funcs  map[string][]sqlGuardFieldInfo
	consts map[string]string
}

type sqlGuardParsedFile struct {
	dir     string
	relPath string
	fset    *token.FileSet
	file    *ast.File
	aliases map[string]string
	dotSQL  map[string]bool
}

// sqlGuardAnalyzer walks one file with the package index shared by its dir.
type sqlGuardAnalyzer struct {
	fset    *token.FileSet
	relPath string
	file    *ast.File

	aliases map[string]string
	dotSQL  map[string]bool
	idx     *sqlGuardPkgIndex

	scopes       []*sqlGuardScope
	jumps        []*sqlGuardJumpTarget
	pendingLabel string
	findings     []Finding
}

// sqlGuardSQLTypePaths lists import paths that expose SQL DB/Tx/Stmt/Conn
// receivers. Driver-only packages register the driver and still show up in
// imports; receiver resolution remains type based.
var sqlGuardSQLTypePaths = map[string]bool{
	"database/sql":                    true,
	"github.com/jmoiron/sqlx":         true,
	"github.com/jackc/pgx/v5":         true,
	"github.com/jackc/pgx/v5/pgxpool": true,
}

var sqlGuardSQLDriverPaths = map[string]bool{
	"modernc.org/sqlite":             true,
	"github.com/mattn/go-sqlite3":    true,
	"github.com/go-sql-driver/mysql": true,
	"github.com/lib/pq":              true,
}

// sqlGuardCanonicalPkgName gives the declared package name when it differs
// from the import path's base segment (e.g. github.com/jackc/pgx/v5 declares
// package pgx, while the path base is v5).
var sqlGuardCanonicalPkgName = map[string]string{
	"database/sql":                    "sql",
	"github.com/jmoiron/sqlx":         "sqlx",
	"github.com/jackc/pgx/v5":         "pgx",
	"github.com/jackc/pgx/v5/pgxpool": "pgxpool",
}

// sqlGuardSQLTypeName maps a selector type name on a known SQL package to a
// receiver kind.
func sqlGuardSQLTypeName(path, name string) (sqlGuardRecvKind, bool) {
	switch path {
	case "database/sql":
		switch name {
		case "DB":
			return sqlGuardRecvDB, true
		case "Tx":
			return sqlGuardRecvTx, true
		case "Stmt":
			return sqlGuardRecvStmt, true
		case "Conn":
			return sqlGuardRecvConn, true
		case "DBTX":
			return sqlGuardRecvDB, true
		}
	case "github.com/jmoiron/sqlx":
		switch name {
		case "DB":
			return sqlGuardRecvDB, true
		case "Tx":
			return sqlGuardRecvTx, true
		case "Stmt":
			return sqlGuardRecvStmt, true
		}
	case "github.com/jackc/pgx/v5":
		switch name {
		case "Conn", "Pool":
			return sqlGuardRecvConn, true
		case "Tx":
			return sqlGuardRecvTx, true
		}
	case "github.com/jackc/pgx/v5/pgxpool":
		if name == "Pool" {
			return sqlGuardRecvDB, true
		}
	}
	return sqlGuardRecvNone, false
}

// sqlGuardSinkMethods is the set of SQL execution methods.
var sqlGuardSinkMethods = map[string]bool{
	"Query":           true,
	"QueryContext":    true,
	"QueryRow":        true,
	"QueryRowContext": true,
	"Exec":            true,
	"ExecContext":     true,
	"Prepare":         true,
	"PrepareContext":  true,
}

// sqlGuardQueryArgIndex returns the query argument position: context-aware
// methods take the context first, so the query is argument 1; otherwise 0.
func sqlGuardQueryArgIndex(method string) int {
	switch method {
	case "QueryContext", "QueryRowContext", "ExecContext", "PrepareContext":
		return 1
	default:
		return 0
	}
}

// sqlGuardPGXPaths are the pgx packages whose methods always take a context
// first and use a different Prepare signature.
var sqlGuardPGXPaths = map[string]bool{
	"github.com/jackc/pgx/v5":         true,
	"github.com/jackc/pgx/v5/pgxpool": true,
}

// sqlGuardQueryArgIndexFor resolves the query argument position for the
// receiver's package. database/sql and sqlx follow the Context-suffix rule;
// pgx always passes ctx first, and Prepare is (ctx, name, sql).
func sqlGuardQueryArgIndexFor(method, pkgPath string) int {
	if sqlGuardPGXPaths[pkgPath] {
		switch method {
		case "Prepare", "PrepareContext":
			return 2
		default:
			return 1
		}
	}
	return sqlGuardQueryArgIndex(method)
}

// SQLGuardScanFile parses a single Go source buffer and returns every dynamic
// SQL execution finding. It is exported for callers that already hold source;
// all other symbols stay package-internal.
func SQLGuardScanFile(relPath string, src []byte) ([]Finding, error) {
	return sqlGuardScanFile(relPath, src)
}

func sqlGuardScanFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	aliases, dotSQL := sqlGuardCollectImports(file)
	pf := &sqlGuardParsedFile{
		relPath: relPath, fset: fset, file: file, aliases: aliases, dotSQL: dotSQL,
	}
	indexes := sqlGuardBuildIndex([]*sqlGuardParsedFile{pf})
	return sqlGuardAnalyzeFile(fset, relPath, file, aliases, dotSQL, sqlGuardIdxFor(indexes, file.Name.Name)), nil
}

// sqlGuardScanExtensionsDir walks repoRoot/extensions and returns findings
// for all non-test Go files outside testdata and other skipped directories.
func sqlGuardScanExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	var parsed []*sqlGuardParsedFile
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
		aliases, dotSQL := sqlGuardCollectImports(file)
		parsed = append(parsed, &sqlGuardParsedFile{
			dir:     filepath.Dir(p),
			relPath: rel,
			fset:    fset,
			file:    file,
			aliases: aliases,
			dotSQL:  dotSQL,
		})
		return nil
	})
	if err != nil {
		return nil, checked, err
	}

	// Group by directory so package-wide struct/function/const resolution can
	// cross files of the same package.
	byDir := map[string][]*sqlGuardParsedFile{}
	for _, pf := range parsed {
		byDir[pf.dir] = append(byDir[pf.dir], pf)
	}

	var findings []Finding
	for _, files := range byDir {
		indexes := sqlGuardBuildIndex(files)
		for _, pf := range files {
			findings = append(findings, sqlGuardAnalyzeFile(
				pf.fset, pf.relPath, pf.file, pf.aliases, pf.dotSQL, sqlGuardIdxFor(indexes, pf.file.Name.Name))...)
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

// sqlGuardCollectImports maps every import alias to its import path and
// records dot imports of SQL packages.
func sqlGuardCollectImports(file *ast.File) (map[string]string, map[string]bool) {
	aliases := map[string]string{}
	dotSQL := map[string]bool{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		isSQL := sqlGuardSQLTypePaths[path] || sqlGuardSQLDriverPaths[path]
		if spec.Name == nil {
			// Default package name: derive from path base. Record every import
			// so fmt/strings/bytes helpers can be evaluated too.
			base := path
			if i := strings.LastIndex(base, "/"); i >= 0 {
				base = base[i+1:]
			}
			aliases[base] = path
			// Versioned paths such as pgx/v5 have a path base that is not the
			// declared package name; register the known canonical name too.
			if canonical, ok := sqlGuardCanonicalPkgName[path]; ok && canonical != base {
				aliases[canonical] = path
			}
			continue
		}
		switch spec.Name.Name {
		case "_":
			continue
		case ".":
			if isSQL {
				dotSQL[path] = true
			}
		default:
			aliases[spec.Name.Name] = path
		}
	}
	return aliases, dotSQL
}

// sqlGuardBuildIndex resolves package-wide struct fields, embedded SQL
// receivers, package variables, function result types and string constants
// from a directory's parsed files.
func sqlGuardBuildIndex(files []*sqlGuardParsedFile) map[string]*sqlGuardPkgIndex {
	out := map[string]*sqlGuardPkgIndex{}
	idxOf := func(pkg string) *sqlGuardPkgIndex {
		idx := out[pkg]
		if idx == nil {
			idx = &sqlGuardPkgIndex{
				structs: map[string]map[string]sqlGuardFieldInfo{},
				embeds:  map[string]map[sqlGuardRecvKind]string{},
				vars:    map[string]sqlGuardFieldInfo{},
				funcs:   map[string][]sqlGuardFieldInfo{},
				consts:  map[string]string{},
			}
			out[pkg] = idx
		}
		return idx
	}

	// rawConsts keeps const expressions for fixed-point evaluation.
	rawConsts := map[string]map[string]ast.Expr{}

	// Pass 1: types, struct fields/embeds, package vars and package funcs.
	for _, pf := range files {
		if pf.file.Name == nil {
			continue
		}
		pkg := pf.file.Name.Name
		idx := idxOf(pkg)
		if rawConsts[pkg] == nil {
			rawConsts[pkg] = map[string]ast.Expr{}
		}
		resolver := &sqlGuardTypeResolver{aliases: pf.aliases, dotSQL: pf.dotSQL}

		for _, decl := range pf.file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						st, ok := s.Type.(*ast.StructType)
						if !ok || s.Name == nil {
							continue
						}
						fields := map[string]sqlGuardFieldInfo{}
						embeds := map[sqlGuardRecvKind]string{}
						for _, f := range st.Fields.List {
							info := resolver.resolveFieldType(f.Type)
							if len(f.Names) == 0 {
								// Embedded field: key by type name and record a
								// promoted SQL receiver kind.
								if info.structName != "" {
									fields[info.structName] = info
								}
								if info.kind != sqlGuardRecvNone {
									fields[sqlGuardTypeName(info.kind)] = info
									embeds[info.kind] = info.pkgPath
								}
							} else {
								for _, name := range f.Names {
									if name.Name != "" {
										fields[name.Name] = info
									}
								}
							}
						}
						idx.structs[s.Name.Name] = fields
						if len(embeds) > 0 {
							idx.embeds[s.Name.Name] = embeds
						}
					case *ast.ValueSpec:
						if d.Tok == token.CONST {
							for i, name := range s.Names {
								if name == nil {
									continue
								}
								expr := sqlGuardValueSpecExpr(s, i)
								if expr != nil {
									rawConsts[pkg][name.Name] = expr
								}
							}
							continue
						}
						// Package-level var with an explicit type is recorded
						// now; untyped constructor results are inferred in pass 2.
						if s.Type != nil {
							for _, name := range s.Names {
								if name != nil {
									idx.vars[name.Name] = resolver.resolveFieldType(s.Type)
								}
							}
						}
					}
				}
			case *ast.FuncDecl:
				// Methods are not bare callables and must not populate the
				// package function index.
				if d.Recv != nil || d.Name == nil || d.Type.Results == nil {
					continue
				}
				var results []sqlGuardFieldInfo
				for _, f := range d.Type.Results.List {
					info := resolver.resolveFieldType(f.Type)
					for range f.Names {
						results = append(results, info)
					}
					if len(f.Names) == 0 {
						results = append(results, info)
					}
				}
				if len(results) > 0 {
					idx.funcs[d.Name.Name] = results
				}
			}
		}
	}

	// Pass 2: infer constructor types for untyped package vars and evaluate
	// constants to a fixed point so forward/cross-file references resolve.
	for _, pf := range files {
		if pf.file.Name == nil {
			continue
		}
		pkg := pf.file.Name.Name
		idx := idxOf(pkg)
		for _, decl := range pf.file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || vs.Type != nil || len(vs.Values) != 1 {
					continue
				}
				call, ok := vs.Values[0].(*ast.CallExpr)
				if !ok {
					continue
				}
				infos := sqlGuardInferPackageCall(pf.aliases, idx, call)
				for i, name := range vs.Names {
					if name == nil {
						continue
					}
					if i < len(infos) && infos[i].kind != sqlGuardRecvNone {
						idx.vars[name.Name] = infos[i]
					}
				}
			}
		}
	}
	for pkg, exprs := range rawConsts {
		idx := out[pkg]
		for changed := true; changed; {
			changed = false
			for name, expr := range exprs {
				if _, known := idx.consts[name]; known {
					continue
				}
				if val, ok := sqlGuardEvalConst(expr, idx.consts); ok {
					idx.consts[name] = val
					changed = true
				}
			}
		}
	}
	return out
}

// sqlGuardValueSpecExpr returns the single expression backing a const name
// in a value spec (the last value repeats for a multi-name spec).
func sqlGuardValueSpecExpr(s *ast.ValueSpec, i int) ast.Expr {
	if i < len(s.Values) {
		return s.Values[i]
	}
	if len(s.Values) == 1 {
		return s.Values[0]
	}
	return nil
}

// sqlGuardInferPackageCall resolves the first result type of a package-level
// constructor call using the file imports and the package func index.
func sqlGuardInferPackageCall(aliases map[string]string, idx *sqlGuardPkgIndex, call *ast.CallExpr) []sqlGuardFieldInfo {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := fun.X.(*ast.Ident); ok {
			if path := aliases[pkg.Name]; path != "" {
				if kind, ok := sqlGuardConstructorResult(path, fun.Sel.Name); ok {
					return []sqlGuardFieldInfo{{kind: kind, pkgPath: path}}
				}
			}
		}
	case *ast.Ident:
		if results, ok := idx.funcs[fun.Name]; ok {
			return results
		}
	}
	return nil
}

// sqlGuardIdxFor returns the index for the file's package, falling back to an
// empty index so single-file scans still work.
func sqlGuardIdxFor(index map[string]*sqlGuardPkgIndex, pkg string) *sqlGuardPkgIndex {
	if idx, ok := index[pkg]; ok {
		return idx
	}
	return &sqlGuardPkgIndex{
		structs: map[string]map[string]sqlGuardFieldInfo{},
		embeds:  map[string]map[sqlGuardRecvKind]string{},
		vars:    map[string]sqlGuardFieldInfo{},
		funcs:   map[string][]sqlGuardFieldInfo{},
		consts:  map[string]string{},
	}
}

// hasPackageFunc reports whether the current package declares a top-level
// function with the name, which would shadow the builtin of the same name.
func (a *sqlGuardAnalyzer) hasPackageFunc(name string) bool {
	_, ok := a.idx.funcs[name]
	return ok
}

// sqlGuardTypeName is only used to name embedded SQL fields.
func sqlGuardTypeName(k sqlGuardRecvKind) string {
	switch k {
	case sqlGuardRecvDB:
		return "DB"
	case sqlGuardRecvTx:
		return "Tx"
	case sqlGuardRecvStmt:
		return "Stmt"
	case sqlGuardRecvConn:
		return "Conn"
	}
	return ""
}

type sqlGuardTypeResolver struct {
	aliases map[string]string
	dotSQL  map[string]bool
}

// resolveFieldType classifies a field/result type as SQL or as a named local
// struct, stripping pointers and generics.
func (r *sqlGuardTypeResolver) resolveFieldType(expr ast.Expr) sqlGuardFieldInfo {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return r.resolveFieldType(t.X)
	case *ast.IndexExpr:
		return r.resolveFieldType(t.X)
	case *ast.IndexListExpr:
		return r.resolveFieldType(t.X)
	case *ast.SelectorExpr:
		if pkg, ok := t.X.(*ast.Ident); ok {
			if path := r.aliases[pkg.Name]; path != "" {
				if kind, ok := sqlGuardSQLTypeName(path, t.Sel.Name); ok {
					return sqlGuardFieldInfo{kind: kind, pkgPath: path}
				}
			}
		}
		return sqlGuardFieldInfo{}
	case *ast.Ident:
		for path := range r.dotSQL {
			if kind, ok := sqlGuardSQLTypeName(path, t.Name); ok {
				return sqlGuardFieldInfo{kind: kind, pkgPath: path}
			}
		}
		if t.Name == "" || t.Name == "string" {
			return sqlGuardFieldInfo{}
		}
		return sqlGuardFieldInfo{structName: t.Name}
	case *ast.ArrayType:
		// A nil length means a slice; a fixed array cannot be joined as a
		// placeholder list in this model.
		if t.Len == nil {
			return sqlGuardFieldInfo{isSlice: true}
		}
	case *ast.Ellipsis:
		return sqlGuardFieldInfo{isSlice: true}
	}
	return sqlGuardFieldInfo{}
}

// sqlGuardEvalConst evaluates a string constant expression from literals,
// constant identifiers and static + concatenation.
func sqlGuardEvalConst(expr ast.Expr, consts map[string]string) (string, bool) {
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
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		l, ok := sqlGuardEvalConst(e.X, consts)
		if !ok {
			return "", false
		}
		r, ok := sqlGuardEvalConst(e.Y, consts)
		if !ok {
			return "", false
		}
		return l + r, true
	case *ast.ParenExpr:
		return sqlGuardEvalConst(e.X, consts)
	}
	return "", false
}

func sqlGuardAnalyzeFile(fset *token.FileSet, relPath string, file *ast.File, aliases map[string]string, dotSQL map[string]bool, idx *sqlGuardPkgIndex) []Finding {
	a := &sqlGuardAnalyzer{
		fset:    fset,
		relPath: relPath,
		file:    file,
		aliases: aliases,
		dotSQL:  dotSQL,
		idx:     idx,
	}
	a.scopes = []*sqlGuardScope{{vars: map[string]*sqlGuardBinding{}}}

	// Seed package-level variables declared in sibling files of the same
	// package. Their position is invalid so they are visible everywhere.
	for name, info := range idx.vars {
		b := a.newBinding(token.NoPos, info)
		// Package globals are mutable from any function, so their string/slice
		// content is never treated as static; only receiver/type info is kept.
		b.pkgLevel = true
		b.state = sqlGuardUnknown
		a.root().vars[name] = b
	}

	// Declare package-level names of this file first so later uses resolve
	// regardless of declaration order.
	pkgVars := map[string]*sqlGuardBinding{}
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, name := range vs.Names {
				info := sqlGuardFieldInfo{}
				if vs.Type != nil {
					info = (&sqlGuardTypeResolver{aliases: aliases, dotSQL: dotSQL}).resolveFieldType(vs.Type)
				}
				b := a.newBinding(name.Pos(), info)
				b.pkgLevel = true
				if vs.Type != nil && a.isBuilderType(vs.Type) {
					b.builder = true
					b.builderPtr = a.isBuilderPointerType(vs.Type)
				}
				// A package-level var is globally mutable: its initializer is
				// not proof that the string stays static.
				b.state = sqlGuardUnknown
				b.sliceLocal = false
				a.root().vars[name.Name] = b
				pkgVars[name.Name] = b
			}
		}
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				a.analyzeFunc(d.Recv, d.Type.Params, d.Type.Results, d.Body)
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Values) == 0 {
					continue
				}
				// Walk initializers for any sink calls, but never propagate
				// static string content to a package-level binding.
				for _, v := range vs.Values {
					a.walkExpr(v)
				}
				if len(vs.Values) == 1 && len(vs.Names) > 1 {
					if call, ok := vs.Values[0].(*ast.CallExpr); ok {
						infos := a.inferCallResults(call)
						for i, name := range vs.Names {
							b := pkgVars[name.Name]
							if b != nil && i < len(infos) && infos[i].kind != sqlGuardRecvNone {
								b.recv = infos[i].kind
								b.structName = infos[i].structName
								b.pkgPath = infos[i].pkgPath
							}
						}
					}
					continue
				}
				if len(vs.Values) == len(vs.Names) {
					for i, name := range vs.Names {
						b := pkgVars[name.Name]
						if b == nil {
							continue
						}
						val := a.evalExpr(vs.Values[i])
						if val.recv != sqlGuardRecvNone {
							b.recv = val.recv
							b.structName = val.structName
							b.pkgPath = val.pkgPath
						}
						if val.builder {
							b.builder = true
						}
					}
				}
			}
		}
	}
	return a.findings
}

func (a *sqlGuardAnalyzer) root() *sqlGuardScope { return a.scopes[0] }

func (a *sqlGuardAnalyzer) current() *sqlGuardScope { return a.scopes[len(a.scopes)-1] }

func (a *sqlGuardAnalyzer) push() {
	a.scopes = append(a.scopes, &sqlGuardScope{parent: a.current(), vars: map[string]*sqlGuardBinding{}})
}

func (a *sqlGuardAnalyzer) pop() {
	a.scopes = a.scopes[:len(a.scopes)-1]
}

func (a *sqlGuardAnalyzer) newBinding(pos token.Pos, info sqlGuardFieldInfo) *sqlGuardBinding {
	return &sqlGuardBinding{
		pos:        pos,
		recv:       info.kind,
		structName: info.structName,
		pkgPath:    info.pkgPath,
		isSlice:    info.isSlice,
		state:      sqlGuardUnknown,
	}
}

// lookup resolves a name, respecting declaration position so a later
// declaration in the same block does not shadow an earlier use.
func (a *sqlGuardAnalyzer) lookup(name string, usePos token.Pos) *sqlGuardBinding {
	for sc := a.current(); sc != nil; sc = sc.parent {
		if b, ok := sc.vars[name]; ok && (!b.pos.IsValid() || b.pos < usePos) {
			return b
		}
	}
	return nil
}

func (a *sqlGuardAnalyzer) isBuilderType(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return a.isBuilderType(t.X)
	case *ast.SelectorExpr:
		pkg, ok := t.X.(*ast.Ident)
		if !ok {
			return false
		}
		path := a.aliases[pkg.Name]
		if path == "strings" && t.Sel.Name == "Builder" {
			return true
		}
		if path == "bytes" && t.Sel.Name == "Buffer" {
			return true
		}
	}
	return false
}

func (a *sqlGuardAnalyzer) analyzeFunc(recv *ast.FieldList, params, results *ast.FieldList, body *ast.BlockStmt) {
	a.push()
	if recv != nil {
		a.declareFieldList(recv, true)
	}
	a.declareFieldList(params, false)
	a.declareFieldList(results, false)
	a.walkStmt(body)
	// Package-level variables are globally mutable across functions; a
	// static value observed inside this function must not leak into the next
	// function analyzed in the same file. Receiver/type classification is
	// retained because it comes from the declaration, not dataflow.
	a.invalidatePackageBindings()
	a.pop()
}

// invalidatePackageBindings drops proven string/slice state from every
// package-scope binding.
func (a *sqlGuardAnalyzer) invalidatePackageBindings() {
	for _, b := range a.root().vars {
		a.invalidatePackageDataflow(b)
	}
}

// invalidatePackageDataflow keeps a package-level variable unprovable even
// when an assignment or branch merge inside a function appears static.
// Type/receiver classification is retained.
func (a *sqlGuardAnalyzer) invalidatePackageDataflow(b *sqlGuardBinding) {
	if b == nil || !b.pkgLevel {
		return
	}
	b.state = sqlGuardUnknown
	b.value = ""
	// Keep the declared slice shape (isSlice/recv/structName/pkgPath), but
	// discard any proof about its elements.
	b.sliceLocal = false
	b.sliceAllStatic = false
	b.sliceTainted = true
	b.sliceValues = nil
}

func (a *sqlGuardAnalyzer) declareFieldList(list *ast.FieldList, isReceiver bool) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		info := sqlGuardFieldInfo{}
		if field.Type != nil {
			info = (&sqlGuardTypeResolver{aliases: a.aliases, dotSQL: a.dotSQL}).resolveFieldType(field.Type)
		}
		for _, name := range field.Names {
			if name == nil || name.Name == "" {
				continue
			}
			b := a.newBinding(name.Pos(), info)
			if field.Type != nil && a.isBuilderType(field.Type) {
				b.builder = true
				b.builderPtr = a.isBuilderPointerType(field.Type)
			}
			a.current().vars[name.Name] = b
		}
		if isReceiver && len(field.Names) == 0 {
			// Unnamed receiver is not referenceable by name; nothing to bind.
		}
	}
}

// walkStmt traverses statements in source order, maintaining lexical scopes.
// It returns the flow that leaves the statement (break/continue/return when
// the statement unconditionally transfers control).
func (a *sqlGuardAnalyzer) walkStmt(s ast.Stmt) sqlGuardFlow {
	if s == nil {
		return sqlGuardFlowFallthrough
	}
	switch x := s.(type) {
	case *ast.BlockStmt:
		a.push()
		flow := a.walkStmtList(x.List)
		a.pop()
		return flow
	case *ast.DeclStmt:
		a.handleDecl(x.Decl)
	case *ast.AssignStmt:
		a.handleAssign(x)
	case *ast.IfStmt:
		return a.handleIf(x)
	case *ast.ForStmt:
		a.handleFor(x)
	case *ast.RangeStmt:
		a.handleRange(x)
	case *ast.SwitchStmt:
		a.handleSwitch(x)
	case *ast.TypeSwitchStmt:
		a.handleTypeSwitch(x)
	case *ast.SelectStmt:
		a.handleSelect(x)
	case *ast.CaseClause:
		a.push()
		for _, e := range x.List {
			a.walkExpr(e)
		}
		flow := a.walkStmtList(x.Body)
		a.pop()
		return flow
	case *ast.CommClause:
		a.push()
		if x.Comm != nil {
			a.walkStmt(x.Comm)
		}
		flow := a.walkStmtList(x.Body)
		a.pop()
		return flow
	case *ast.LabeledStmt:
		a.pendingLabel = x.Label.Name
		flow := a.walkStmt(x.Stmt)
		a.pendingLabel = ""
		return flow
	case *ast.ExprStmt:
		a.walkExpr(x.X)
	case *ast.ReturnStmt:
		for _, e := range x.Results {
			a.walkExpr(e)
		}
		return sqlGuardFlowReturn
	case *ast.GoStmt:
		a.walkExpr(x.Call)
	case *ast.DeferStmt:
		a.walkExpr(x.Call)
	case *ast.SendStmt:
		a.walkExpr(x.Chan)
		a.walkExpr(x.Value)
	case *ast.IncDecStmt:
		a.walkExpr(x.X)
		if id, ok := x.X.(*ast.Ident); ok {
			if b := a.lookup(id.Name, x.Pos()); b != nil {
				a.markUnknown(b)
			}
		}
	case *ast.BranchStmt:
		return a.handleBranch(x)
	case *ast.EmptyStmt:
		// nothing
	default:
		// Fallback: traverse any nested expressions/blocks without
		// duplicating scope handling for the statement types above.
		ast.Inspect(s, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				a.walkExpr(n)
				return false
			case *ast.FuncLit:
				a.walkExpr(n)
				return false
			}
			return true
		})
	}
	return sqlGuardFlowFallthrough
}

// handleBranch records a break/continue exit against its enclosing target
// and reports the flow so the caller stops walking unreachable statements.
func (a *sqlGuardAnalyzer) handleBranch(x *ast.BranchStmt) sqlGuardFlow {
	switch x.Tok {
	case token.BREAK:
		a.recordJump(x, sqlGuardFlowBreak)
		return sqlGuardFlowBreak
	case token.CONTINUE:
		a.recordJump(x, sqlGuardFlowContinue)
		return sqlGuardFlowContinue
	case token.FALLTHROUGH:
		// Explicit fallthrough enters the next case; the switch walker models
		// cases independently and conservatively.
		return sqlGuardFlowFallthrough
	}
	return sqlGuardFlowFallthrough
}

// recordJump stores a snapshot at a break/continue targeting the nearest
// compatible loop/switch/select.
func (a *sqlGuardAnalyzer) recordJump(x *ast.BranchStmt, flow sqlGuardFlow) {
	for i := len(a.jumps) - 1; i >= 0; i-- {
		t := a.jumps[i]
		if x.Label != nil {
			if t.label != x.Label.Name {
				continue
			}
		} else if flow == sqlGuardFlowContinue && t.kind != "loop" {
			continue
		}
		snap := a.snapshot()
		if flow == sqlGuardFlowBreak {
			t.breaks = append(t.breaks, snap)
		} else {
			t.continues = append(t.continues, snap)
		}
		return
	}
}

// pushJumpTarget registers the loop/switch that the next labeled statement
// (or current construct) may jump out of.
func (a *sqlGuardAnalyzer) pushJumpTarget(kind string) *sqlGuardJumpTarget {
	label := a.pendingLabel
	a.pendingLabel = ""
	target := &sqlGuardJumpTarget{kind: kind, label: label}
	a.jumps = append(a.jumps, target)
	return target
}

func (a *sqlGuardAnalyzer) popJumpTarget() {
	a.jumps = a.jumps[:len(a.jumps)-1]
}

func (a *sqlGuardAnalyzer) walkStmtList(list []ast.Stmt) sqlGuardFlow {
	// When the list contains a goto, a terminator such as return may be
	// followed by a label the goto jumps to; keep walking so that label's
	// break/continue is recorded.
	hasGoto := sqlGuardListContainsGoto(list)
	last := sqlGuardFlowFallthrough
	for _, st := range list {
		flow := a.walkStmt(st)
		last = flow
		if flow != sqlGuardFlowFallthrough && !hasGoto {
			return flow
		}
	}
	return last
}

func (a *sqlGuardAnalyzer) handleDecl(decl ast.Decl) {
	gd, ok := decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		var vals []sqlGuardVal
		for _, v := range vs.Values {
			a.walkExpr(v)
			vals = append(vals, a.evalExpr(v))
		}
		for i, name := range vs.Names {
			if name == nil || name.Name == "" {
				continue
			}
			info := sqlGuardFieldInfo{}
			if vs.Type != nil {
				info = (&sqlGuardTypeResolver{aliases: a.aliases, dotSQL: a.dotSQL}).resolveFieldType(vs.Type)
			}
			b := a.newBinding(name.Pos(), info)
			if vs.Type != nil && a.isBuilderType(vs.Type) {
				b.builder = true
				b.builderPtr = a.isBuilderPointerType(vs.Type)
				b.state = sqlGuardStatic
			} else if len(vals) > 0 && i < len(vals) {
				a.applyVal(b, vals[i])
			} else if vs.Type != nil && a.isStringType(vs.Type) {
				b.state = sqlGuardStatic
			}
			if info.isSlice && len(vals) == 0 {
				// A local var slice starts empty; only this function's writes
				// populate it, so element writes are provable.
				b.sliceLocal = true
				b.sliceAllStatic = true
			}
			a.current().vars[name.Name] = b
		}
	}
}

func (a *sqlGuardAnalyzer) isBuilderPointerType(expr ast.Expr) bool {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return false
	}
	return a.isBuilderType(star.X)
}

func (a *sqlGuardAnalyzer) isStringType(expr ast.Expr) bool {
	if id, ok := expr.(*ast.Ident); ok && id.Name == "string" {
		return true
	}
	return false
}

// handleAssign evaluates every RHS before writing any LHS so a multi-variable
// assignment sees the pre-assignment values, then updates existing bindings
// in the same frame or declares new ones.
func (a *sqlGuardAnalyzer) handleAssign(stmt *ast.AssignStmt) {
	// String += concatenates onto the current value; evaluate the RHS and
	// combine with the pre-assignment binding.
	if stmt.Tok == token.ADD_ASSIGN && len(stmt.Lhs) == 1 && len(stmt.Rhs) == 1 {
		if id, ok := stmt.Lhs[0].(*ast.Ident); ok {
			a.walkExpr(stmt.Rhs[0])
			rhs := a.evalExpr(stmt.Rhs[0])
			if b := a.lookup(id.Name, id.Pos()); b != nil {
				if b.state == sqlGuardStatic && rhs.state == sqlGuardStatic {
					b.state = sqlGuardStatic
					b.value += rhs.value
				} else {
					a.markUnknown(b)
				}
				a.invalidatePackageDataflow(b)
			}
			return
		}
	}

	vals := make([]sqlGuardVal, len(stmt.Rhs))
	for i, rhs := range stmt.Rhs {
		a.walkExpr(rhs)
		vals[i] = a.evalExpr(rhs)
	}

	// Multi-return call assigned to several names.
	if len(stmt.Rhs) == 1 && len(stmt.Lhs) > 1 {
		if call, ok := stmt.Rhs[0].(*ast.CallExpr); ok {
			infos := a.inferCallResults(call)
			for i := range stmt.Lhs {
				info := sqlGuardFieldInfo{}
				if i < len(infos) {
					info = infos[i]
				}
				a.writeLHS(stmt.Lhs[i], stmt.Tok, stmt.Pos(), info, sqlGuardVal{})
			}
			return
		}
	}

	for i, lhs := range stmt.Lhs {
		var v sqlGuardVal
		if i < len(vals) {
			v = vals[i]
		}
		info := sqlGuardFieldInfo{}
		a.writeLHS(lhs, stmt.Tok, stmt.Pos(), info, v)
	}
}

func (a *sqlGuardAnalyzer) writeLHS(lhs ast.Expr, tok token.Token, pos token.Pos, info sqlGuardFieldInfo, val sqlGuardVal) {
	switch x := lhs.(type) {
	case *ast.Ident:
		if x.Name == "_" {
			return
		}
		if tok == token.DEFINE {
			// := updates an existing name in the CURRENT frame (same block),
			// otherwise shadows an outer name with a new binding.
			if b, ok := a.current().vars[x.Name]; ok {
				a.applyVal(b, val)
				if info.kind != sqlGuardRecvNone {
					b.recv = info.kind
					b.structName = info.structName
					b.pkgPath = info.pkgPath
				}
				return
			}
			b := a.newBinding(x.Pos(), info)
			if val.builder {
				b.builder = true
			}
			a.applyVal(b, val)
			a.current().vars[x.Name] = b
			return
		}
		// Plain assignment walks the scope chain and mutates the found binding,
		// including outer variables written by a closure.
		if b := a.lookup(x.Name, pos); b != nil {
			a.applyVal(b, val)
			if info.kind != sqlGuardRecvNone {
				b.recv = info.kind
				b.structName = info.structName
				b.pkgPath = info.pkgPath
			}
			return
		}
		b := a.newBinding(x.Pos(), info)
		a.applyVal(b, val)
		a.current().vars[x.Name] = b
	case *ast.IndexExpr:
		// Track element writes such as ph[i] = "?". Any dynamic write taints the
		// slice permanently; a later static write must not make it static again.
		if id, ok := x.X.(*ast.Ident); ok {
			if b := a.lookup(id.Name, pos); b != nil {
				b.isSlice = true
				if val.state != sqlGuardStatic {
					b.sliceTainted = true
					b.sliceAllStatic = false
					b.sliceValues = nil
				} else if !b.sliceTainted {
					b.sliceAllStatic = true
				}
				// Element writes into a package-level slice cannot be proven
				// across functions.
				a.invalidatePackageDataflow(b)
			}
		}
	case *ast.SelectorExpr:
		// Struct field writes are not string bindings; ignore for SQL text.
	}
}

func (a *sqlGuardAnalyzer) applyVal(b *sqlGuardBinding, v sqlGuardVal) {
	b.state = v.state
	b.value = v.value
	if v.builder {
		b.builder = true
	}
	if v.builderPtr {
		b.builderPtr = true
	}
	if v.isSlice {
		b.isSlice = true
		b.sliceLocal = v.sliceLocal
		b.sliceTainted = !v.sliceAllStatic
		b.sliceAllStatic = v.sliceAllStatic
		b.sliceValues = append([]string(nil), v.sliceValues...)
	} else {
		// Reassignment to a non-slice expression (e.g. ph = strings.Split(...))
		// must discard any previously proven placeholder-slice state.
		b.sliceLocal = false
		b.sliceAllStatic = false
		b.sliceTainted = true
		b.sliceValues = nil
	}
	if v.recv != sqlGuardRecvNone {
		b.recv = v.recv
		b.structName = v.structName
		b.pkgPath = v.pkgPath
	}
	// A package-level variable is always globally mutable, even when this
	// assignment's RHS looks static.
	a.invalidatePackageDataflow(b)
}

func (a *sqlGuardAnalyzer) markUnknown(b *sqlGuardBinding) {
	b.state = sqlGuardUnknown
	b.value = ""
	b.sliceAllStatic = false
	b.sliceTainted = true
}

// snapshot copies dataflow fields of every binding on the scope chain.
func (a *sqlGuardAnalyzer) snapshot() map[*sqlGuardBinding]sqlGuardCopy {
	out := map[*sqlGuardBinding]sqlGuardCopy{}
	for sc := a.current(); sc != nil; sc = sc.parent {
		for _, b := range sc.vars {
			out[b] = sqlGuardCopy{
				state:          b.state,
				value:          b.value,
				isSlice:        b.isSlice,
				sliceLocal:     b.sliceLocal,
				sliceAllStatic: b.sliceAllStatic,
				sliceTainted:   b.sliceTainted,
				sliceValues:    append([]string(nil), b.sliceValues...),
			}
		}
	}
	return out
}

func (a *sqlGuardAnalyzer) restore(snap map[*sqlGuardBinding]sqlGuardCopy) {
	for b, c := range snap {
		b.state = c.state
		b.value = c.value
		b.isSlice = c.isSlice
		b.sliceLocal = c.sliceLocal
		b.sliceAllStatic = c.sliceAllStatic
		b.sliceTainted = c.sliceTainted
		b.sliceValues = append([]string(nil), c.sliceValues...)
	}
}

// equal reports whether two snapshots carry the same dataflow fields.
func (c sqlGuardCopy) equal(other sqlGuardCopy) bool {
	if c.state != other.state || c.value != other.value ||
		c.isSlice != other.isSlice || c.sliceLocal != other.sliceLocal ||
		c.sliceAllStatic != other.sliceAllStatic ||
		c.sliceTainted != other.sliceTainted || len(c.sliceValues) != len(other.sliceValues) {
		return false
	}
	for i := range c.sliceValues {
		if c.sliceValues[i] != other.sliceValues[i] {
			return false
		}
	}
	return true
}

// outerBindings returns all bindings currently visible on the scope chain.
// Loops capture this set before pushing their own frame so assignments to
// enclosing variables can be invalidated after the loop.
func (a *sqlGuardAnalyzer) outerBindings() map[*sqlGuardBinding]bool {
	out := map[*sqlGuardBinding]bool{}
	for sc := a.current(); sc != nil; sc = sc.parent {
		for _, b := range sc.vars {
			out[b] = true
		}
	}
	return out
}

// taintLoopCarried conservatively invalidates outer bindings that the loop
// body writes with a non-static expression before the body is walked. A loop
// can repeat, so a use before the first textual assignment may observe the
// value written on the previous iteration; without this pre-taint that
// back-edge could hide a dynamic query string. Static element writes (such as
// ph[i] = "?") are left to the precise element tracker.
//
// It returns whether the body unconditionally terminates, whether an
// unlabeled continue targets the loop owning the body list, the labels of
// reachable labeled continues, and whether the body contains a goto. The
// caller matches its own label against labeledContinues and the owning loop
// consumes (deletes) its label so it does not leak to an enclosing loop.
func (a *sqlGuardAnalyzer) taintLoopCarried(body *ast.BlockStmt, outer map[*sqlGuardBinding]bool) (terminated, selfContinue bool, labeledContinues map[string]bool, sawGoto bool) {
	if body == nil {
		return false, false, map[string]bool{}, false
	}
	return a.taintCarriedList(body.List, outer)
}

// sqlGuardListContainsGoto reports whether the list contains a goto outside
// function literals. A goto can jump to a label after a return/break, so a
// list containing one is analyzed conservatively without early truncation.
func sqlGuardListContainsGoto(list []ast.Stmt) bool {
	for _, st := range list {
		found := false
		ast.Inspect(st, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			if b, ok := n.(*ast.BranchStmt); ok && b.Tok == token.GOTO {
				found = true
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

// taintCarriedList inspects statements in order. It returns:
//   - terminated: whether the list unconditionally terminates;
//   - selfContinue: whether an unlabeled continue targets the loop owning
//     this list;
//   - labeledContinues: labels of reachable labeled continues;
//   - sawGoto: whether the subtree contains a goto.
func (a *sqlGuardAnalyzer) taintCarriedList(list []ast.Stmt, outer map[*sqlGuardBinding]bool) (terminated, selfContinue bool, labeledContinues map[string]bool, sawGoto bool) {
	listHasGoto := sqlGuardListContainsGoto(list)
	labeledContinues = map[string]bool{}
	for _, st := range list {
		t, sc, lc, g := a.taintCarriedStmt(st, outer, "")
		if sc {
			selfContinue = true
		}
		for label := range lc {
			labeledContinues[label] = true
		}
		if g {
			sawGoto = true
		}
		terminated = t
		// With a goto in this list, a terminator may be followed by a label
		// the goto jumps to; keep scanning instead of stopping.
		if t && !listHasGoto {
			return true, selfContinue, labeledContinues, sawGoto
		}
	}
	return terminated, selfContinue, labeledContinues, sawGoto
}

// mergeCarriedLabels unions two labeled-continue sets.
func mergeCarriedLabels(maps ...map[string]bool) map[string]bool {
	merged := map[string]bool{}
	for _, m := range maps {
		for label := range m {
			merged[label] = true
		}
	}
	return merged
}

// taintCarriedStmt inspects one statement. label is the name of the label
// directly wrapping this statement when it is a loop (so a labeled continue
// targeting that loop can be matched).
func (a *sqlGuardAnalyzer) taintCarriedStmt(st ast.Stmt, outer map[*sqlGuardBinding]bool, label string) (terminated, selfContinue bool, labeledContinues map[string]bool, sawGoto bool) {
	switch s := st.(type) {
	case *ast.BlockStmt:
		return a.taintCarriedList(s.List, outer)
	case *ast.IfStmt:
		if s.Init != nil {
			_, _, _, g := a.taintCarriedStmt(s.Init, outer, "")
			if g {
				sawGoto = true
			}
		}
		thenT, thenSC, thenLC, thenG := a.taintCarriedList(s.Body.List, outer)
		if s.Else == nil {
			return false, thenSC, thenLC, sawGoto || thenG
		}
		var elseT, elseSC, elseG bool
		var elseLC map[string]bool
		switch e := s.Else.(type) {
		case *ast.BlockStmt:
			elseT, elseSC, elseLC, elseG = a.taintCarriedList(e.List, outer)
		case *ast.IfStmt:
			elseT, elseSC, elseLC, elseG = a.taintCarriedStmt(e, outer, "")
		}
		return thenT && elseT, thenSC || elseSC, mergeCarriedLabels(thenLC, elseLC), sawGoto || thenG || elseG
	case *ast.ForStmt:
		var initGoto bool
		if s.Init != nil {
			_, _, _, g := a.taintCarriedStmt(s.Init, outer, "")
			initGoto = g
		}
		var innerT, innerSC, innerG bool
		innerLC := map[string]bool{}
		if s.Body != nil {
			innerT, innerSC, innerLC, innerG = a.taintCarriedList(s.Body.List, outer)
		}
		// The Post runs after normal completion, on a continue targeting this
		// loop (unlabeled or with this loop's label), or on goto.
		ownContinue := innerSC || innerLC[label]
		postGoto := false
		postLC := map[string]bool{}
		// Gate the nested Post on its own exit paths; an unconditional
		// break/return with no self continue and no goto means it never runs.
		if s.Post != nil && (!innerT || ownContinue || innerG) {
			_, _, postLC, postGoto = a.taintCarriedStmt(s.Post, outer, "")
		}
		// Consume the label of this loop: a continue targeting it (labeled or
		// unlabeled) must not propagate to an enclosing loop.
		delete(innerLC, label)
		for target := range postLC {
			innerLC[target] = true
		}
		return false, false, innerLC, initGoto || innerG || postGoto
	case *ast.RangeStmt:
		// An ASSIGN range writes existing outer targets before its body runs;
		// pre-taint them for back-edge analysis.
		if s.Tok == token.ASSIGN {
			a.applyRangeAssignment(s)
		}
		innerLC := map[string]bool{}
		var innerG bool
		if s.Body != nil {
			_, _, innerLC, innerG = a.taintCarriedList(s.Body.List, outer)
		}
		// Consume this range's label so its own labeled continues do not leak.
		delete(innerLC, label)
		return false, false, innerLC, innerG
	case *ast.SwitchStmt:
		sc, lc, g := a.taintCarriedClauses(s.Body, outer)
		return false, sc, lc, g
	case *ast.TypeSwitchStmt:
		sc, lc, g := a.taintCarriedClauses(s.Body, outer)
		return false, sc, lc, g
	case *ast.SelectStmt:
		var sc, g bool
		lc := map[string]bool{}
		if s.Body != nil {
			for _, cc := range s.Body.List {
				if clause, ok := cc.(*ast.CommClause); ok {
					_, csc, clc, cg := a.taintCarriedList(clause.Body, outer)
					if csc {
						sc = true
					}
					for target := range clc {
						lc[target] = true
					}
					if cg {
						g = true
					}
				}
			}
		}
		return false, sc, lc, g
	case *ast.LabeledStmt:
		return a.taintCarriedStmt(s.Stmt, outer, s.Label.Name)
	case *ast.AssignStmt:
		a.taintCarriedAssign(s, outer)
		return false, false, map[string]bool{}, false
	case *ast.IncDecStmt:
		if name := sqlGuardRootName(s.X); name != "" {
			if b := a.lookup(name, s.Pos()); b != nil && outer[b] && !b.isSlice {
				a.markUnknown(b)
			}
		}
		return false, false, map[string]bool{}, false
	case *ast.ReturnStmt:
		return true, false, map[string]bool{}, false
	case *ast.BranchStmt:
		switch s.Tok {
		case token.CONTINUE:
			if s.Label != nil {
				// A labeled continue only targets the loop carrying that
				// label; the owning loop consumes it by name.
				return true, false, map[string]bool{s.Label.Name: true}, false
			}
			// An unlabeled continue always targets the innermost loop owning
			// this statement list; the consuming loop discards it.
			return true, true, map[string]bool{}, false
		case token.BREAK:
			// A break leaves its own list unconditionally, so statements
			// after it are dead code. The enclosing For/Range discards this
			// flag when the break targets a nested loop.
			return true, false, map[string]bool{}, false
		case token.GOTO:
			// Goto can jump to a later label; mark the subtree and avoid
			// early truncation at the list level.
			return false, false, map[string]bool{}, true
		default:
			// fallthrough does not terminate the surrounding list for the
			// conservative scan.
			return false, false, map[string]bool{}, false
		}
	default:
		// Conservatively inspect nested expressions/statements in other
		// forms, but not function literals, which are walked on their own.
		var sawGoto bool
		ast.Inspect(st, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			if b, ok := n.(*ast.BranchStmt); ok && b.Tok == token.GOTO {
				sawGoto = true
			}
			if as, ok := n.(*ast.AssignStmt); ok {
				a.taintCarriedAssign(as, outer)
			}
			return true
		})
		return false, false, map[string]bool{}, sawGoto
	}
}

// taintCarriedClauses inspects each case body independently; a break only
// terminates its own clause, not the enclosing list.
func (a *sqlGuardAnalyzer) taintCarriedClauses(body *ast.BlockStmt, outer map[*sqlGuardBinding]bool) (selfContinue bool, labeledContinues map[string]bool, sawGoto bool) {
	labeledContinues = map[string]bool{}
	if body == nil {
		return false, labeledContinues, false
	}
	for _, stmt := range body.List {
		if cc, ok := stmt.(*ast.CaseClause); ok {
			_, sc, lc, g := a.taintCarriedList(cc.Body, outer)
			if sc {
				selfContinue = true
			}
			for label := range lc {
				labeledContinues[label] = true
			}
			if g {
				sawGoto = true
			}
		}
	}
	return selfContinue, labeledContinues, sawGoto
}

func (a *sqlGuardAnalyzer) taintCarriedAssign(st *ast.AssignStmt, outer map[*sqlGuardBinding]bool) {
	for i, lhs := range st.Lhs {
		name := sqlGuardRootName(lhs)
		if name == "" {
			continue
		}
		b := a.lookup(name, st.Pos())
		if b == nil || !outer[b] {
			continue
		}
		// Evaluate the matching RHS when aligned; otherwise assume non-static
		// for a multi-return assignment.
		dynamic := len(st.Rhs) != len(st.Lhs)
		if !dynamic && i < len(st.Rhs) {
			dynamic = a.evalExpr(st.Rhs[i]).state != sqlGuardStatic
		}
		if dynamic {
			if b.isSlice {
				b.sliceTainted = true
				b.sliceAllStatic = false
				b.sliceValues = nil
			} else {
				a.markUnknown(b)
			}
		}
	}
}

// sqlGuardRootName returns the root identifier of an LHS expression, unwrapping
// index/selector chains (e.g. ph[i], s.db.x).
func sqlGuardRootName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.IndexExpr:
		return sqlGuardRootName(x.X)
	case *ast.IndexListExpr:
		return sqlGuardRootName(x.X)
	case *ast.SelectorExpr:
		return sqlGuardRootName(x.X)
	case *ast.ParenExpr:
		return sqlGuardRootName(x.X)
	}
	return ""
}

func (a *sqlGuardAnalyzer) changedSince(before map[*sqlGuardBinding]sqlGuardCopy) map[*sqlGuardBinding]sqlGuardCopy {
	now := a.snapshot()
	changed := map[*sqlGuardBinding]sqlGuardCopy{}
	for b, c := range now {
		old, ok := before[b]
		if !ok || !old.equal(c) {
			changed[b] = c
		}
	}
	return changed
}

// mergeBranches combines the outcomes of mutually exclusive branches for
// bindings mutated in at least one branch. fullCover reports that every path
// assigns the binding (an else or default clause exists); when false the
// implicit path that leaves the binding at its baseline is also considered.
// A binding is static only when every possible path is static text (the
// constant may differ between branches).
func (a *sqlGuardAnalyzer) mergeBranches(before map[*sqlGuardBinding]sqlGuardCopy, branches []map[*sqlGuardBinding]sqlGuardCopy, fullCover bool) {
	affected := map[*sqlGuardBinding]bool{}
	for _, br := range branches {
		for b := range br {
			affected[b] = true
		}
	}
	for b := range affected {
		var candidates []sqlGuardCopy
		add := func(c sqlGuardCopy, ok bool) {
			if ok {
				candidates = append(candidates, c)
			}
		}
		base, hasBase := before[b]
		for _, br := range branches {
			if c, ok := br[b]; ok {
				candidates = append(candidates, c)
			} else {
				// This branch does not assign b, so it retains the baseline.
				add(base, hasBase)
			}
		}
		if !fullCover {
			add(base, hasBase)
		}
		if len(candidates) == 0 {
			continue
		}
		// Every path must be static text; the exact constant may differ
		// between branches (each branch still emits no dynamic data).
		allStatic := true
		for _, c := range candidates {
			if c.state != sqlGuardStatic {
				allStatic = false
				break
			}
		}
		if allStatic {
			b.state = sqlGuardStatic
			b.value = candidates[0].value
		} else {
			b.state = sqlGuardUnknown
			b.value = ""
		}
		allSliceStatic := true
		allLocal := true
		anySlice := false
		for _, c := range candidates {
			if c.isSlice {
				anySlice = true
				if !c.sliceLocal {
					allLocal = false
				}
				if c.sliceTainted || !c.sliceAllStatic {
					allSliceStatic = false
				}
			}
		}
		if anySlice {
			b.isSlice = true
			b.sliceLocal = allLocal
			b.sliceAllStatic = allSliceStatic && allLocal
			b.sliceTainted = !(allSliceStatic && allLocal)
			if !(allSliceStatic && allLocal) {
				b.sliceValues = nil
			}
		}
		// Package-scope variables are globally mutable and never become
		// provably static through branch merging.
		a.invalidatePackageDataflow(b)
	}
}

func (a *sqlGuardAnalyzer) handleIf(x *ast.IfStmt) sqlGuardFlow {
	a.push() // if-init scope shared by then and else
	if x.Init != nil {
		a.walkStmt(x.Init)
	}
	a.walkExpr(x.Cond)
	afterInit := a.snapshot()

	thenFlow := a.walkStmt(x.Body)
	thenChanged := a.changedSince(afterInit)
	a.restore(afterInit)

	var elseChanged map[*sqlGuardBinding]sqlGuardCopy
	elseFlow := sqlGuardFlowFallthrough
	if x.Else != nil {
		elseFlow = a.walkStmt(x.Else)
		elseChanged = a.changedSince(afterInit)
	}
	a.pop()

	// Keep one outcome per syntactic branch, even when empty, so a branch
	// that does not assign a binding still contributes the baseline.
	branches := []map[*sqlGuardBinding]sqlGuardCopy{thenChanged}
	if x.Else != nil {
		branches = append(branches, elseChanged)
	}
	// The baseline is the state after the if-init/condition; without else it
	// is also the implicit path when the condition is false.
	a.mergeBranches(afterInit, branches, x.Else != nil)

	// Both arms unconditionally transfer control. Same target keeps its
	// concrete flow (break/continue/return); different targets (e.g. break in
	// one arm and continue in the other) report a generic termination so the
	// enclosing construct still runs paths such as a for-loop Post.
	if x.Else != nil &&
		thenFlow != sqlGuardFlowFallthrough &&
		elseFlow != sqlGuardFlowFallthrough {
		if thenFlow == elseFlow {
			return thenFlow
		}
		return sqlGuardFlowTerminated
	}
	return sqlGuardFlowFallthrough
}

func (a *sqlGuardAnalyzer) handleFor(x *ast.ForStmt) {
	outer := a.outerBindings()
	loopLabel := a.pendingLabel
	a.push()
	if x.Init != nil {
		a.walkStmt(x.Init)
	}
	if x.Cond != nil {
		a.walkExpr(x.Cond)
	}
	beforeBody := a.snapshot()
	bodyTerminated, bodySelfContinue, bodyLabeled, bodyGoto := a.taintLoopCarried(x.Body, outer)
	// An unlabeled continue targets this loop; a labeled continue only does
	// when its label matches this loop's own label.
	bodyOwnContinue := bodySelfContinue || bodyLabeled[loopLabel]
	// Pre-taint Post only when it can actually run: either the body completes
	// normally, a continue targeting this loop is reachable, or a goto may
	// jump to a later label that reaches Post.
	if x.Post != nil && (!bodyTerminated || bodyOwnContinue || bodyGoto) {
		a.taintCarriedStmt(x.Post, outer, "")
	}
	target := a.pushJumpTarget("loop")
	bodyFlow := a.walkStmt(x.Body)
	// Post runs after normal completion, on continue and conservatively when
	// the body contains a goto; it does not run after an unconditional
	// break/return with no reachable continue/goto.
	if x.Post != nil &&
		(bodyFlow == sqlGuardFlowFallthrough ||
			len(target.continues) > 0 || bodyGoto) {
		a.walkStmt(x.Post)
	}
	normalExit := a.snapshot()
	a.popJumpTarget()
	a.mergeLoopExits(outer, beforeBody, target, normalExit)
	a.pop()
}

// mergeLoopExits combines the states reachable on loop exit paths (normal
// completion, break and continue+post) for outer bindings changed by the
// body. A binding stays static only when every exit path is static.
func (a *sqlGuardAnalyzer) mergeLoopExits(
	outer map[*sqlGuardBinding]bool,
	before map[*sqlGuardBinding]sqlGuardCopy,
	target *sqlGuardJumpTarget,
	normal map[*sqlGuardBinding]sqlGuardCopy,
) {
	// Every outer binding is a candidate: the loop may execute zero times,
	// leaving the before state in effect, and a break/continue exit can carry
	// a value different from the body-end state. Iterate the before snapshot so
	// a binding whose final state equals the baseline is still checked.
	for b := range before {
		if !outer[b] {
			continue
		}
		var candidates []sqlGuardCopy
		if c, ok := before[b]; ok {
			candidates = append(candidates, c)
		}
		if c, ok := normal[b]; ok {
			candidates = append(candidates, c)
		}
		for _, ex := range target.breaks {
			if c, ok := ex[b]; ok {
				candidates = append(candidates, c)
			}
		}
		for _, ex := range target.continues {
			if c, ok := ex[b]; ok {
				candidates = append(candidates, c)
			}
		}
		if len(candidates) == 0 {
			continue
		}

		allStringStatic := true
		anySlice := false
		allSliceStatic := true
		allLocal := true
		for _, c := range candidates {
			if c.state != sqlGuardStatic {
				allStringStatic = false
			}
			if c.isSlice {
				anySlice = true
				if !c.sliceLocal {
					allLocal = false
				}
				if c.sliceTainted || !c.sliceAllStatic {
					allSliceStatic = false
				}
			} else if b.isSlice {
				// A path that leaves the binding without a slice shape cannot
				// prove slice elements either.
				allSliceStatic = false
			}
		}

		if anySlice {
			b.isSlice = true
			b.sliceLocal = allLocal
			b.sliceAllStatic = allSliceStatic && allLocal
			b.sliceTainted = !(allSliceStatic && allLocal)
			if !(allSliceStatic && allLocal) {
				b.sliceValues = nil
			}
			b.state = sqlGuardUnknown
			b.value = ""
		} else if allStringStatic {
			b.state = sqlGuardStatic
			b.value = candidates[0].value
		} else {
			a.markUnknown(b)
		}
		a.invalidatePackageDataflow(b)
	}
}

// applyRangeAssignment updates existing targets of a range using assignment
// (=) rather than redeclaration (:=). The key is an integer index; only a
// value target that already held a static proof and comes from a fully static
// ranged slice may stay static, since zero iterations leave the prior value
// in effect. Index targets such as ph[0] receive either an index or a value
// and are only provable for the value position over a static slice.
func (a *sqlGuardAnalyzer) applyRangeAssignment(x *ast.RangeStmt) {
	valueStatic := a.evalExpr(x.X).sliceAllStatic
	for _, tgt := range []ast.Expr{x.Key, x.Value} {
		switch t := tgt.(type) {
		case *ast.Ident:
			if t.Name == "" || t.Name == "_" {
				continue
			}
			b := a.lookup(t.Name, x.Pos())
			if b == nil {
				continue
			}
			if tgt == x.Value && b.state == sqlGuardStatic && valueStatic {
				b.state = sqlGuardStatic
			} else {
				a.markUnknown(b)
			}
			a.invalidatePackageDataflow(b)
		case *ast.IndexExpr:
			name := sqlGuardRootName(t)
			if name == "" {
				continue
			}
			b := a.lookup(name, x.Pos())
			if b == nil {
				continue
			}
			b.isSlice = true
			if tgt == x.Value && valueStatic && b.sliceAllStatic {
				// Static element assignment from a fully static range.
			} else {
				b.sliceTainted = true
				b.sliceAllStatic = false
				b.sliceValues = nil
			}
			a.invalidatePackageDataflow(b)
		}
	}
}

func (a *sqlGuardAnalyzer) handleRange(x *ast.RangeStmt) {
	outer := a.outerBindings()
	rangeVal := a.evalExpr(x.X)
	a.walkExpr(x.X)
	beforeBody := a.snapshot()
	a.push()

	if x.Tok == token.ASSIGN {
		a.applyRangeAssignment(x)
	} else {
		if key, ok := x.Key.(*ast.Ident); ok && key.Name != "" {
			b := a.newBinding(key.Pos(), sqlGuardFieldInfo{})
			b.state = sqlGuardUnknown
			a.current().vars[key.Name] = b
		}
		if val, ok := x.Value.(*ast.Ident); ok && val.Name != "" {
			b := a.newBinding(val.Pos(), sqlGuardFieldInfo{})
			if rangeVal.sliceAllStatic {
				b.state = sqlGuardStatic
			}
			a.current().vars[val.Name] = b
		}
	}

	a.taintLoopCarried(x.Body, outer)
	target := a.pushJumpTarget("loop")
	a.walkStmt(x.Body)
	normalExit := a.snapshot()
	a.popJumpTarget()
	a.mergeLoopExits(outer, beforeBody, target, normalExit)
	a.pop()
}

func (a *sqlGuardAnalyzer) handleSwitch(x *ast.SwitchStmt) {
	a.push()
	if x.Init != nil {
		a.walkStmt(x.Init)
	}
	if x.Tag != nil {
		a.walkExpr(x.Tag)
	}
	afterInit := a.snapshot()
	var branches []map[*sqlGuardBinding]sqlGuardCopy
	hasDefault := false
	target := a.pushJumpTarget("switch")
	for _, stmt := range x.Body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			a.walkStmt(stmt)
			continue
		}
		if cc.List == nil {
			hasDefault = true
		}
		a.restore(afterInit)
		for _, e := range cc.List {
			a.walkExpr(e)
		}
		a.push()
		a.walkStmtList(cc.Body)
		a.pop()
		branches = append(branches, a.changedSince(afterInit))
	}
	// break inside a case exits with the state at the break, which may differ
	// from the case end state when statements follow the break.
	branches = append(branches, target.breaks...)
	a.popJumpTarget()
	a.pop()
	a.mergeBranches(afterInit, branches, hasDefault)
}

func (a *sqlGuardAnalyzer) handleTypeSwitch(x *ast.TypeSwitchStmt) {
	a.push()
	if x.Init != nil {
		a.walkStmt(x.Init)
	}
	a.walkStmt(x.Assign)
	afterInit := a.snapshot()
	var branches []map[*sqlGuardBinding]sqlGuardCopy
	hasDefault := false
	target := a.pushJumpTarget("switch")
	if body := x.Body; body != nil {
		for _, stmt := range body.List {
			cc, ok := stmt.(*ast.CaseClause)
			if !ok {
				continue
			}
			if cc.List == nil {
				hasDefault = true
			}
			a.restore(afterInit)
			a.push()
			for _, e := range cc.List {
				a.walkExpr(e)
			}
			a.walkStmtList(cc.Body)
			a.pop()
			branches = append(branches, a.changedSince(afterInit))
		}
	}
	branches = append(branches, target.breaks...)
	a.popJumpTarget()
	a.pop()
	a.mergeBranches(afterInit, branches, hasDefault)
}

func (a *sqlGuardAnalyzer) handleSelect(x *ast.SelectStmt) {
	before := a.snapshot()
	var branches []map[*sqlGuardBinding]sqlGuardCopy
	hasDefault := false
	target := a.pushJumpTarget("select")
	for _, stmt := range x.Body.List {
		cc, ok := stmt.(*ast.CommClause)
		if !ok {
			continue
		}
		if cc.Comm == nil {
			hasDefault = true
		}
		a.restore(before)
		a.push()
		if cc.Comm != nil {
			a.walkStmt(cc.Comm)
		}
		a.walkStmtList(cc.Body)
		a.pop()
		branches = append(branches, a.changedSince(before))
	}
	branches = append(branches, target.breaks...)
	a.popJumpTarget()
	a.mergeBranches(before, branches, hasDefault)
}

// analyzeFuncLit walks a function literal body in a fresh scope. Writes to
// captured outer bindings mutate the source bindings, so a closure that
// reassigns an outer query string invalidates its static value.
func (a *sqlGuardAnalyzer) analyzeFuncLit(lit *ast.FuncLit) {
	// Branches cannot cross a function boundary; isolate any enclosing loop
	// targets while walking the literal body.
	savedJumps := a.jumps
	a.jumps = nil
	a.push()
	if lit.Type != nil && lit.Type.Params != nil {
		a.declareFieldList(lit.Type.Params, false)
	}
	if lit.Type != nil && lit.Type.Results != nil {
		a.declareFieldList(lit.Type.Results, false)
	}
	a.walkStmt(lit.Body)
	a.pop()
	a.jumps = savedJumps
}

// sqlGuardVal is the evaluated shape of an expression.
type sqlGuardVal struct {
	state          sqlGuardState
	value          string
	recv           sqlGuardRecvKind
	structName     string
	pkgPath        string
	builder        bool
	builderPtr     bool
	isSlice        bool
	sliceLocal     bool
	sliceAllStatic bool
	sliceValues    []string
}

// walkExpr recursively visits expressions and performs call side effects
// (builder writes) and sink checks in source order.
func (a *sqlGuardAnalyzer) walkExpr(e ast.Expr) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *ast.CallExpr:
		a.walkExpr(x.Fun)
		for _, arg := range x.Args {
			a.walkExpr(arg)
		}
		a.handleCallSideEffects(x)
		safeWriter := a.handleBuilderWriters(x)
		a.handleBuilderEscape(x, safeWriter)
		a.handleSliceEscape(x)
		a.checkSink(x)
	case *ast.FuncLit:
		a.analyzeFuncLit(x)
	case *ast.BinaryExpr:
		a.walkExpr(x.X)
		a.walkExpr(x.Y)
	case *ast.UnaryExpr:
		a.walkExpr(x.X)
	case *ast.ParenExpr:
		a.walkExpr(x.X)
	case *ast.SelectorExpr:
		a.walkExpr(x.X)
	case *ast.IndexExpr:
		a.walkExpr(x.X)
		a.walkExpr(x.Index)
	case *ast.IndexListExpr:
		a.walkExpr(x.X)
		for _, idx := range x.Indices {
			a.walkExpr(idx)
		}
	case *ast.SliceExpr:
		a.walkExpr(x.X)
		a.walkExpr(x.Low)
		a.walkExpr(x.High)
		a.walkExpr(x.Max)
	case *ast.CompositeLit:
		a.walkExpr(x.Type)
		for _, elt := range x.Elts {
			a.walkExpr(elt)
		}
	case *ast.KeyValueExpr:
		a.walkExpr(x.Key)
		a.walkExpr(x.Value)
	case *ast.TypeAssertExpr:
		a.walkExpr(x.X)
	case *ast.StarExpr:
		a.walkExpr(x.X)
	case *ast.FuncType:
		// parameter types contain no call expressions
	default:
		// Ident, BasicLit, ArrayType, MapType, etc. have no child expressions.
	}
}

// handleCallSideEffects tracks strings.Builder/bytes.Buffer writes.
func (a *sqlGuardAnalyzer) handleCallSideEffects(call *ast.CallExpr) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	b := a.builderReceiver(sel.X)
	if b == nil || !b.builder {
		return
	}
	switch sel.Sel.Name {
	case "WriteString", "WriteRune", "WriteByte", "Write":
		for _, arg := range call.Args {
			if !sqlGuardStaticContentArg(a, arg) {
				b.state = sqlGuardUnknown
			}
		}
	case "Reset":
		b.state = sqlGuardStatic
	}
	// A package-level builder is globally mutable and never provably static.
	a.invalidatePackageDataflow(b)
}

// sqlGuardStaticContentArg reports whether a writer argument is literal
// content: string/rune/byte/integer literals or an expression already proven
// static. Char and integer literals (e.g. 'x', 65) are fixed text for
// WriteRune/WriteByte even though evalExpr only classifies strings.
func sqlGuardStaticContentArg(a *sqlGuardAnalyzer, e ast.Expr) bool {
	if lit, ok := e.(*ast.BasicLit); ok {
		switch lit.Kind {
		case token.STRING, token.CHAR, token.INT:
			return true
		}
	}
	return a.evalExpr(e).state == sqlGuardStatic
}

func (a *sqlGuardAnalyzer) builderReceiver(e ast.Expr) *sqlGuardBinding {
	switch x := e.(type) {
	case *ast.Ident:
		return a.lookup(x.Name, x.Pos())
	case *ast.ParenExpr:
		return a.builderReceiver(x.X)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return a.builderReceiver(x.X)
		}
	case *ast.SelectorExpr:
		// Track only direct named builder fields when resolvable; struct
		// field builders are not commonly used as SQL text.
		return nil
	}
	return nil
}

// handleBuilderEscape invalidates a builder when its address or a pointer
// builder is passed to an untracked call, because the callee can write through
// it outside the tracked method/function set. Safe writer calls are exempt
// (they are already analyzed by handleBuilderWriters).
func (a *sqlGuardAnalyzer) handleBuilderEscape(call *ast.CallExpr, safeWriter bool) {
	if safeWriter {
		return
	}
	for _, arg := range call.Args {
		isAddr := false
		if u, ok := arg.(*ast.UnaryExpr); ok && u.Op == token.AND {
			isAddr = true
		}
		b := a.builderReceiver(arg)
		if b == nil || !b.builder {
			continue
		}
		if isAddr || b.builderPtr {
			b.state = sqlGuardUnknown
		}
	}
}

// handleSliceEscape invalidates a locally constructed placeholder slice when
// it is passed to a callee not known to be read-only. The callee may overwrite
// elements, so a later strings.Join can no longer be proven static.
func (a *sqlGuardAnalyzer) handleSliceEscape(call *ast.CallExpr) {
	if a.sqlGuardSliceCalleeSafe(call) {
		return
	}
	for _, arg := range call.Args {
		name := sqlGuardSliceRootIdent(arg)
		if name == "" || name == "_" {
			continue
		}
		b := a.lookup(name, call.Pos())
		if b == nil || !b.isSlice || !b.sliceLocal {
			continue
		}
		b.sliceLocal = false
		b.sliceAllStatic = false
		b.sliceTainted = true
		b.sliceValues = nil
		if b.state == sqlGuardStatic {
			b.state = sqlGuardUnknown
		}
		a.invalidatePackageDataflow(b)
	}
}

// sqlGuardSliceRootIdent unwraps address and full-slice expressions such as
// &ph and ph[:] to the root slice identifier. It deliberately does not
// unwrap index expressions, which denote a single element.
func sqlGuardSliceRootIdent(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.ParenExpr:
		return sqlGuardSliceRootIdent(x.X)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return sqlGuardSliceRootIdent(x.X)
		}
	case *ast.SliceExpr:
		return sqlGuardSliceRootIdent(x.X)
	}
	return ""
}

// sqlGuardSliceCalleeSafe reports calls that cannot mutate a passed slice's
// elements and therefore do not invalidate its static-element proof.
func (a *sqlGuardAnalyzer) sqlGuardSliceCalleeSafe(call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		// append grows the slice without changing existing elements;
		// len/cap only read. copy is intentionally excluded because it
		// writes into the destination. A local/package shadow of the builtin
		// name is an unknown callee.
		switch fun.Name {
		case "append", "len", "cap":
			if a.lookup(fun.Name, fun.Pos()) != nil || a.hasPackageFunc(fun.Name) {
				return false
			}
			return true
		}
	case *ast.SelectorExpr:
		pkg, ok := fun.X.(*ast.Ident)
		if !ok || a.lookup(pkg.Name, pkg.Pos()) != nil {
			return false
		}
		switch a.aliases[pkg.Name] {
		case "strings":
			return fun.Sel.Name == "Join"
		case "fmt":
			return fun.Sel.Name == "Sprint" || fun.Sel.Name == "Sprintf" ||
				fun.Sel.Name == "Fprint" || fun.Sel.Name == "Fprintln" ||
				fun.Sel.Name == "Fprintf"
		}
	}
	return false
}

// handleBuilderWriters tracks writes through common package-level writer
// functions: fmt.Fprint/Fprintln/Fprintf and io.WriteString. It returns true
// when the call is a recognized writer whose content is all static; the caller
// then skips generic escape handling for that call.
func (a *sqlGuardAnalyzer) handleBuilderWriters(call *ast.CallExpr) bool {
	fun, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	pkg, isPkg := fun.X.(*ast.Ident)
	if !isPkg {
		return false
	}
	// A local shadow of the package name must not be treated as the package.
	if b := a.lookup(pkg.Name, pkg.Pos()); b != nil {
		return false
	}
	path := a.aliases[pkg.Name]
	b := a.builderReceiver(call.Args[0])
	if b == nil || !b.builder {
		return false
	}
	allStatic := true
	switch path {
	case "fmt":
		switch fun.Sel.Name {
		case "Fprint", "Fprintln":
			for _, arg := range call.Args[1:] {
				if !sqlGuardStaticContentArg(a, arg) {
					allStatic = false
				}
			}
		case "Fprintf":
			if a.evalFmtSprintf(fun.Sel.Name, call.Args).state != sqlGuardStatic {
				allStatic = false
			}
		default:
			return false
		}
	case "io":
		if fun.Sel.Name != "WriteString" || len(call.Args) < 2 {
			return false
		}
		if !sqlGuardStaticContentArg(a, call.Args[1]) {
			allStatic = false
		}
	default:
		return false
	}
	if !allStatic {
		b.state = sqlGuardUnknown
	}
	a.invalidatePackageDataflow(b)
	return allStatic
}

// checkSink reports a SQL execution call whose query argument is not static.
func (a *sqlGuardAnalyzer) checkSink(call *ast.CallExpr) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !sqlGuardSinkMethods[sel.Sel.Name] {
		return
	}
	info := a.resolveReceiver(sel.X, call.Pos())
	if info.kind == sqlGuardRecvNone && info.structName != "" {
		// Promoted method through an embedded SQL receiver, e.g.
		// type Store struct { *sql.DB }; s.Query(...).
		if promoted := a.sqlGuardEmbeddedInfo(info.structName, sel.Sel.Name); promoted.kind != sqlGuardRecvNone {
			info = promoted
		}
	}
	if info.kind == sqlGuardRecvNone {
		return
	}
	// A prepared *sql.Stmt already carries its SQL text from Prepare; its
	// Query/Exec arguments are bound parameters, not SQL, so there is no
	// query string to inspect here.
	if info.kind == sqlGuardRecvStmt {
		return
	}
	idx := sqlGuardQueryArgIndexFor(sel.Sel.Name, info.pkgPath)
	if idx >= len(call.Args) {
		return
	}
	q := a.evalExpr(call.Args[idx])
	if q.state == sqlGuardStatic {
		return
	}
	a.findings = append(a.findings, Finding{
		File:   a.relPath,
		Line:   a.fset.Position(call.Pos()).Line,
		Kind:   sqlGuardKindDynamicQuery,
		Detail: sel.Sel.Name + " receives a non-static SQL string; build the query from literals/constants and bind values with ? or $1 placeholders",
	})
}

// sqlGuardEmbeddedInfo returns the SQL receiver promoted from an embedded
// field, preferring a receiver that exposes a query string.
func (a *sqlGuardAnalyzer) sqlGuardEmbeddedInfo(structName, method string) sqlGuardFieldInfo {
	embeds := a.idx.embeds[structName]
	if len(embeds) == 0 {
		return sqlGuardFieldInfo{}
	}
	// Every sink method name is valid on the embedded receiver; Stmt is only
	// used as a fallback because its Query/Exec take bound parameters.
	preference := []sqlGuardRecvKind{
		sqlGuardRecvDB, sqlGuardRecvTx, sqlGuardRecvConn, sqlGuardRecvStmt,
	}
	for _, kind := range preference {
		if path, ok := embeds[kind]; ok && sqlGuardSinkMethods[method] {
			return sqlGuardFieldInfo{kind: kind, pkgPath: path}
		}
	}
	return sqlGuardFieldInfo{}
}

// resolveReceiver classifies a call receiver as a SQL DB/Tx/Stmt/Conn.
func (a *sqlGuardAnalyzer) resolveReceiver(expr ast.Expr, usePos token.Pos) sqlGuardFieldInfo {
	switch x := expr.(type) {
	case *ast.ParenExpr:
		return a.resolveReceiver(x.X, usePos)
	case *ast.Ident:
		if b := a.lookup(x.Name, usePos); b != nil {
			return sqlGuardFieldInfo{
				kind:       b.recv,
				structName: b.structName,
				pkgPath:    b.pkgPath,
			}
		}
		return sqlGuardFieldInfo{}
	case *ast.SelectorExpr:
		// Walk a chain such as s.db or a.b.db, resolving named struct fields.
		root, fields := a.selectorChain(x)
		if root == nil {
			return sqlGuardFieldInfo{}
		}
		b := a.lookup(root.Name, usePos)
		if b == nil || b.structName == "" {
			return sqlGuardFieldInfo{}
		}
		structName := b.structName
		var last sqlGuardFieldInfo
		for _, field := range fields {
			st, ok := a.idx.structs[structName]
			if !ok {
				return sqlGuardFieldInfo{}
			}
			info, ok := st[field]
			if !ok {
				return sqlGuardFieldInfo{}
			}
			last = info
			if info.structName != "" {
				structName = info.structName
				continue
			}
			break
		}
		return last
	case *ast.CallExpr:
		// A helper that returns a SQL receiver, e.g. openReadOnly(path).
		infos := a.inferCallResults(x)
		if len(infos) > 0 {
			return infos[0]
		}
	}
	return sqlGuardFieldInfo{}
}

// selectorChain splits a selector chain into its root identifier and fields.
func (a *sqlGuardAnalyzer) selectorChain(sel *ast.SelectorExpr) (*ast.Ident, []string) {
	var fields []string
	cur := ast.Expr(sel)
	for {
		s, ok := cur.(*ast.SelectorExpr)
		if !ok {
			break
		}
		fields = append([]string{s.Sel.Name}, fields...)
		cur = s.X
	}
	root, ok := cur.(*ast.Ident)
	if !ok {
		return nil, nil
	}
	return root, fields
}

// inferCallResults returns SQL/struct result kinds for a call based on known
// constructors, SQL receiver methods and same-package function signatures.
func (a *sqlGuardAnalyzer) inferCallResults(call *ast.CallExpr) []sqlGuardFieldInfo {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		// Package-level constructor: sql.Open, sqlx.Connect, pgxpool.New.
		// A local variable shadowing the package name wins.
		if pkg, ok := fun.X.(*ast.Ident); ok && a.lookup(pkg.Name, call.Pos()) == nil {
			if path := a.aliases[pkg.Name]; path != "" {
				if kind, ok := sqlGuardConstructorResult(path, fun.Sel.Name); ok {
					return []sqlGuardFieldInfo{{kind: kind, pkgPath: path}}
				}
			}
		}
		// Method on a SQL receiver: db.Begin, tx.Prepare, db.Conn.
		info := a.resolveReceiver(fun.X, call.Pos())
		if info.kind != sqlGuardRecvNone {
			if kind, ok := sqlGuardMethodResult(fun.Sel.Name); ok {
				return []sqlGuardFieldInfo{{kind: kind, pkgPath: info.pkgPath}}
			}
		}
	case *ast.Ident:
		if results, ok := a.idx.funcs[fun.Name]; ok {
			return results
		}
		// A dot-imported SQL package exposes constructors as bare names,
		// e.g. Connect(...) after . "github.com/jackc/pgx/v5".
		if a.lookup(fun.Name, call.Pos()) == nil {
			for path := range a.dotSQL {
				if kind, ok := sqlGuardConstructorResult(path, fun.Name); ok {
					return []sqlGuardFieldInfo{{kind: kind, pkgPath: path}}
				}
			}
		}
	}
	return nil
}

func sqlGuardConstructorResult(path, name string) (sqlGuardRecvKind, bool) {
	switch path {
	case "database/sql":
		switch name {
		case "Open", "OpenDB":
			return sqlGuardRecvDB, true
		}
	case "github.com/jmoiron/sqlx":
		switch name {
		case "Open", "Connect", "MustOpen", "NewDb":
			return sqlGuardRecvDB, true
		}
	case "github.com/jackc/pgx/v5":
		if name == "Connect" {
			return sqlGuardRecvConn, true
		}
	case "github.com/jackc/pgx/v5/pgxpool":
		if name == "New" || name == "NewWithConfig" {
			return sqlGuardRecvDB, true
		}
	}
	return sqlGuardRecvNone, false
}

func sqlGuardMethodResult(name string) (sqlGuardRecvKind, bool) {
	switch name {
	case "Begin", "BeginTx", "BeginTxFunc":
		return sqlGuardRecvTx, true
	case "Prepare", "PrepareContext":
		return sqlGuardRecvStmt, true
	case "Conn":
		return sqlGuardRecvConn, true
	}
	return sqlGuardRecvNone, false
}

// evalExpr classifies an expression as static text or not. It is pure: it
// reads bindings and never mutates them.
func (a *sqlGuardAnalyzer) evalExpr(e ast.Expr) sqlGuardVal {
	switch x := e.(type) {
	case nil:
		return sqlGuardVal{}
	case *ast.ParenExpr:
		return a.evalExpr(x.X)
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return sqlGuardVal{}
		}
		v, err := strconv.Unquote(x.Value)
		if err != nil {
			return sqlGuardVal{}
		}
		return sqlGuardVal{state: sqlGuardStatic, value: v}
	case *ast.Ident:
		return a.evalIdent(x)
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return sqlGuardVal{}
		}
		l := a.evalExpr(x.X)
		r := a.evalExpr(x.Y)
		if l.state == sqlGuardStatic && r.state == sqlGuardStatic {
			return sqlGuardVal{state: sqlGuardStatic, value: l.value + r.value}
		}
		return sqlGuardVal{}
	case *ast.CallExpr:
		return a.evalCall(x)
	case *ast.CompositeLit:
		return a.evalCompositeSlice(x)
	case *ast.UnaryExpr:
		// &strings.Builder{} / &bytes.Buffer{} are pointer builder values.
		if x.Op == token.AND {
			if lit, ok := x.X.(*ast.CompositeLit); ok && a.isBuilderType(lit.Type) {
				return sqlGuardVal{builder: true, builderPtr: true, state: sqlGuardStatic}
			}
		}
		return sqlGuardVal{}
	case *ast.IndexExpr:
		// Indexing a fully static []string yields a static element even with
		// a dynamic or integer index.
		return a.evalIndex(x.X, x.Index)
	case *ast.SelectorExpr:
		// A selector on a package constant is not same-package; treat unknown.
		return sqlGuardVal{}
	}
	return sqlGuardVal{}
}

func (a *sqlGuardAnalyzer) evalIdent(id *ast.Ident) sqlGuardVal {
	if b := a.lookup(id.Name, id.Pos()); b != nil {
		return sqlGuardVal{
			state:          b.state,
			value:          b.value,
			recv:           b.recv,
			structName:     b.structName,
			pkgPath:        b.pkgPath,
			builder:        b.builder,
			builderPtr:     b.builderPtr,
			isSlice:        b.isSlice,
			sliceLocal:     b.sliceLocal,
			sliceAllStatic: b.sliceLocal && !b.sliceTainted,
			sliceValues:    append([]string(nil), b.sliceValues...),
		}
	}
	if v, ok := a.idx.consts[id.Name]; ok {
		return sqlGuardVal{state: sqlGuardStatic, value: v}
	}
	return sqlGuardVal{}
}

func (a *sqlGuardAnalyzer) evalIndex(sliceExpr, _ ast.Expr) sqlGuardVal {
	slice := a.evalExpr(sliceExpr)
	if !slice.isSlice || !slice.sliceAllStatic {
		return sqlGuardVal{}
	}
	// Every element is a literal, so any constant integer or dynamic index
	// selects a static element.
	return sqlGuardVal{state: sqlGuardStatic}
}

// sqlGuardIsStringSliceType reports whether t is exactly []string and the
// builtin type name is not shadowed in the current scope.
func (a *sqlGuardAnalyzer) sqlGuardIsStringSliceType(t ast.Expr) bool {
	arr, ok := t.(*ast.ArrayType)
	if !ok || arr.Len != nil {
		return false
	}
	elt, ok := arr.Elt.(*ast.Ident)
	if !ok || elt.Name != "string" {
		return false
	}
	if a.lookup("string", t.Pos()) != nil {
		return false
	}
	return true
}

func (a *sqlGuardAnalyzer) evalCompositeSlice(lit *ast.CompositeLit) sqlGuardVal {
	// Only literal []string sets are placeholder lists. A named struct type
	// T{} or []byte{...} must not be mistaken for one.
	if !a.sqlGuardIsStringSliceType(lit.Type) {
		return sqlGuardVal{}
	}
	var values []string
	for _, elt := range lit.Elts {
		v := a.evalExpr(elt)
		if v.state != sqlGuardStatic {
			return sqlGuardVal{isSlice: true, sliceLocal: true}
		}
		values = append(values, v.value)
	}
	return sqlGuardVal{
		isSlice:        true,
		sliceLocal:     true,
		sliceAllStatic: true,
		sliceValues:    values,
		state:          sqlGuardStatic,
	}
}

func (a *sqlGuardAnalyzer) evalCall(call *ast.CallExpr) sqlGuardVal {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		// Method on a tracked builder, e.g. b.String().
		if b := a.builderReceiver(fun.X); b != nil && b.builder && fun.Sel.Name == "String" {
			return sqlGuardVal{state: b.state, value: b.value}
		}
		pkg, isPkg := fun.X.(*ast.Ident)
		if !isPkg {
			return sqlGuardVal{}
		}
		// If the name is shadowed by a local variable, it is a method call.
		if b := a.lookup(pkg.Name, pkg.Pos()); b != nil {
			if b.builder && fun.Sel.Name == "String" {
				return sqlGuardVal{state: b.state}
			}
			return sqlGuardVal{}
		}
		path := a.aliases[pkg.Name]
		switch path {
		case "fmt":
			if fun.Sel.Name == "Sprintf" || fun.Sel.Name == "Fprintf" {
				return a.evalFmtSprintf(fun.Sel.Name, call.Args)
			}
		case "strings":
			return a.evalStrings(fun.Sel.Name, call.Args)
		case "bytes":
			if fun.Sel.Name == "NewBuffer" || fun.Sel.Name == "NewBufferString" {
				v := sqlGuardVal{builder: true, state: sqlGuardStatic}
				if len(call.Args) > 0 && a.evalExpr(call.Args[0]).state != sqlGuardStatic {
					v.state = sqlGuardUnknown
				}
				return v
			}
		}
		// Single-return SQL constructors and receiver methods, e.g.
		// db := sql.OpenDB(conn). Multi-return calls are handled by the
		// assignment statement itself; this also covers direct use as an
		// argument or return value.
		if infos := a.inferCallResults(call); len(infos) > 0 && infos[0].kind != sqlGuardRecvNone {
			return sqlGuardVal{
				recv:       infos[0].kind,
				structName: infos[0].structName,
				pkgPath:    infos[0].pkgPath,
			}
		}
		return sqlGuardVal{}
	case *ast.Ident:
		switch fun.Name {
		case "make":
			// A local shadow or package-level helper of the builtin is not
			// the builtin.
			if a.lookup("make", fun.Pos()) != nil || a.hasPackageFunc("make") {
				return sqlGuardVal{}
			}
			// Only make([]string, n) is a placeholder list whose elements are
			// empty strings. make([]byte, ...), make([]int, ...) and maps/chans
			// are not SQL placeholder slices. The value is a slice, not a
			// string, so its string state stays unknown.
			if len(call.Args) >= 1 && a.sqlGuardIsStringSliceType(call.Args[0]) {
				return sqlGuardVal{
					isSlice:        true,
					sliceLocal:     true,
					sliceAllStatic: true,
				}
			}
			return sqlGuardVal{}
		case "append":
			if a.lookup("append", fun.Pos()) != nil || a.hasPackageFunc("append") {
				return sqlGuardVal{}
			}
			if len(call.Args) >= 1 {
				base := a.evalExpr(call.Args[0])
				allStatic := base.isSlice && base.sliceLocal && base.sliceAllStatic
				if call.Ellipsis.IsValid() {
					// append(s, x, more...): the middle arguments are appended
					// as individual elements and the last one is the spread
					// slice. Both must be static/proven.
					if len(call.Args) < 2 {
						allStatic = false
					} else {
						for _, arg := range call.Args[1 : len(call.Args)-1] {
							if a.evalExpr(arg).state != sqlGuardStatic {
								allStatic = false
							}
						}
						spread := a.evalExpr(call.Args[len(call.Args)-1])
						if !(spread.isSlice && spread.sliceLocal && spread.sliceAllStatic) {
							allStatic = false
						}
					}
				} else {
					for _, arg := range call.Args[1:] {
						if a.evalExpr(arg).state != sqlGuardStatic {
							allStatic = false
						}
					}
				}
				return sqlGuardVal{
					isSlice:        true,
					sliceLocal:     base.sliceLocal,
					sliceAllStatic: allStatic,
				}
			}
		}
		// Same-package helper calls (e.g. likeAnyTerm) are opaque; fail closed.
		if results, ok := a.idx.funcs[fun.Name]; ok && len(results) > 0 {
			info := results[0]
			if info.kind != sqlGuardRecvNone {
				return sqlGuardVal{
					recv:       info.kind,
					structName: info.structName,
					pkgPath:    info.pkgPath,
				}
			}
		}
	}
	return sqlGuardVal{}
}

// evalFmtSprintf models fmt.Sprintf and fmt.Fprintf only. Other fmt helpers
// (Errorf, Printf, ...) are deliberately not treated as static string
// builders. Fprintf's first argument is the writer, so its format starts at
// index 1.
func (a *sqlGuardAnalyzer) evalFmtSprintf(name string, args []ast.Expr) sqlGuardVal {
	if name != "Sprintf" && name != "Fprintf" {
		return sqlGuardVal{}
	}
	if name == "Fprintf" {
		if len(args) < 2 {
			return sqlGuardVal{}
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return sqlGuardVal{}
	}
	format := a.evalExpr(args[0])
	if format.state != sqlGuardStatic {
		return sqlGuardVal{}
	}
	for _, arg := range args[1:] {
		if !sqlGuardStaticContentArg(a, arg) {
			return sqlGuardVal{}
		}
	}
	return sqlGuardVal{state: sqlGuardStatic, value: format.value}
}

func (a *sqlGuardAnalyzer) evalStrings(name string, args []ast.Expr) sqlGuardVal {
	if len(args) == 0 {
		return sqlGuardVal{}
	}
	switch name {
	case "Repeat":
		// The count only changes the number of repeated static characters; it
		// never injects text, so a static first argument is enough.
		if a.evalExpr(args[0]).state == sqlGuardStatic {
			return sqlGuardVal{state: sqlGuardStatic}
		}
		return sqlGuardVal{}
	case "Join":
		if len(args) < 2 {
			return sqlGuardVal{}
		}
		sep := a.evalExpr(args[1])
		if sep.state != sqlGuardStatic {
			return sqlGuardVal{}
		}
		elems := a.evalExpr(args[0])
		if elems.isSlice && elems.sliceAllStatic {
			return sqlGuardVal{state: sqlGuardStatic}
		}
		return sqlGuardVal{}
	case "Replace":
		// Replace(s, old, new, n): the trailing count only bounds how many
		// replacements are made and never injects text, so it is not part of
		// the static-content check.
		if len(args) < 3 {
			return sqlGuardVal{}
		}
		for _, arg := range args[:3] {
			if a.evalExpr(arg).state != sqlGuardStatic {
				return sqlGuardVal{}
			}
		}
		return sqlGuardVal{state: sqlGuardStatic}
	case "ReplaceAll":
		if len(args) < 3 {
			return sqlGuardVal{}
		}
		for _, arg := range args[:3] {
			if a.evalExpr(arg).state != sqlGuardStatic {
				return sqlGuardVal{}
			}
		}
		return sqlGuardVal{state: sqlGuardStatic}
	case "TrimSpace", "Trim", "TrimPrefix", "TrimSuffix", "ToLower", "ToUpper",
		"TrimLeft", "TrimRight", "Title":
		// These transforms preserve staticness only when every input is static.
		for _, arg := range args {
			if a.evalExpr(arg).state != sqlGuardStatic {
				return sqlGuardVal{}
			}
		}
		return sqlGuardVal{state: sqlGuardStatic}
	}
	return sqlGuardVal{}
}

// sqlGuardEvaluateBaseline compares findings to the shrink-only baseline.
// A count above its limit is a blocking problem; an entry that improved below
// its limit is a non-blocking tightening notice.
func sqlGuardEvaluateBaseline(findings []Finding, baseline map[string]int) (problems []string, notices []string) {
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
				"%s: found %d dynamic SQL string(s), baseline allows %d (%s); build static SQL text and bind values with placeholders",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_SQLGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, sqlGuardBaselineFilename,
			))
		}
	}
	return problems, notices
}

// sqlGuardFindRepoRoot walks up from the test working directory until it finds
// the repository root. os.Getwd is used (not runtime.Caller) so the test stays
// green under -trimpath.
func sqlGuardFindRepoRoot(t interface {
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
