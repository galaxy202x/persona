// dbcloseguard.go enforces that every *sql.Rows returned by Query/QueryContext,
// every *sql.Tx returned by Begin/BeginTx and every *sql.Stmt returned by
// Prepare/PrepareContext in extensions/ non-test Go code is released on every
// reachable path. It is an independent gate: it only creates new,
// dbCloseGuard-prefixed symbols and never modifies the existing guards.
//
// The analyzer is deliberately syntactic. It anchors on the real
// database/sql import (and direct jackc/pgx types when present), resolves
// handles stored in parameters, locals, struct fields and same-package helper
// results, and tracks each resource across branches, switches and selects with
// a conservative worst-path join. A resource is considered released only when
// a Close/Rollback/Commit call, an unconditional deferred call, a return value
// transfer or a struct-field transfer is statically visible.
//
// A Close deferred inside a loop body is reported separately: the defer does
// not run until the enclosing function returns, so every iteration keeps its
// row set alive. Callers should close rows at the end of each iteration.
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
	"sort"
	"strconv"
	"strings"
)

// DBCloseGuardFindingKind classifies a SQL resource lifecycle violation.
type DBCloseGuardFindingKind string

const (
	// DBCloseGuardKindRowsLeak: Query/QueryContext rows are not closed.
	DBCloseGuardKindRowsLeak DBCloseGuardFindingKind = "unclosed_sql_rows"
	// DBCloseGuardKindTxLeak: a transaction is not rolled back or committed.
	DBCloseGuardKindTxLeak DBCloseGuardFindingKind = "unclosed_sql_transaction"
	// DBCloseGuardKindStmtLeak: a prepared statement is not closed.
	DBCloseGuardKindStmtLeak DBCloseGuardFindingKind = "unclosed_sql_statement"
	// DBCloseGuardKindLoopDefer: Close/Rollback deferred inside a loop body.
	DBCloseGuardKindLoopDefer DBCloseGuardFindingKind = "sql_close_deferred_in_loop"
)

// DBCloseGuardFinding describes one unreleased SQL resource.
type DBCloseGuardFinding struct {
	File   string
	Line   int
	Kind   DBCloseGuardFindingKind
	Detail string
}

func (f DBCloseGuardFinding) String() string {
	return fmt.Sprintf("%s:%d: %s (%s)", f.File, f.Line, f.Kind, f.Detail)
}

// DBCloseGuardBaselineFilename is the shrink-only baseline for this gate.
const DBCloseGuardBaselineFilename = "unclosed_sql_baseline.json"

// DBCloseGuardBaselinePath is the repository-relative baseline path used by
// git show when comparing against the base revision in tests.
const DBCloseGuardBaselinePath = "tools/httpguard/" + DBCloseGuardBaselineFilename

const dbCloseGuardBaselineDescription = "Shrink-only baseline of unreleased database/sql rows, transactions and prepared statements in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Close every rows/stmt with defer rows.Close() after checking the error, defer tx.Rollback() after Begin, and release the resource on every early-return path (or transfer ownership via return or a struct field). Do not defer Close inside a loop body; close each row set at the end of its iteration."

// DBCloseGuardBaseline is the on-disk shrink-only baseline JSON format.
type DBCloseGuardBaseline struct {
	Description string         `json:"description"`
	Files       map[string]int `json:"files"`
}

// dbCloseGuardKind classifies a SQL handle kind.
type dbCloseGuardKind int

const (
	dbCloseGuardOther dbCloseGuardKind = iota
	dbCloseGuardStruct
	dbCloseGuardDB
	dbCloseGuardTx
	dbCloseGuardRows
	dbCloseGuardStmt
)

// dbCloseGuardState is the lifecycle state of one tracked resource value.
type dbCloseGuardState int

const (
	dbCloseGuardOpen dbCloseGuardState = iota
	dbCloseGuardClosed
	dbCloseGuardTransferred
)

// dbCloseGuardImports records the aliases bound to the SQL packages a file
// imports. Driver registrations such as modernc.org/sqlite do not define
// resource types and therefore are not tracked.
type dbCloseGuardImports struct {
	sql    map[string]bool
	pgx    map[string]bool
	pool   map[string]bool
	dotSQL bool
	dotPGX bool
}

func dbCloseGuardFileImports(file *ast.File) *dbCloseGuardImports {
	imp := &dbCloseGuardImports{
		sql:  map[string]bool{},
		pgx:  map[string]bool{},
		pool: map[string]bool{},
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
		case "database/sql":
			switch alias {
			case ".":
				imp.dotSQL = true
			case "_":
			default:
				if alias == "" {
					alias = "sql"
				}
				imp.sql[alias] = true
			}
		case "github.com/jackc/pgx/v5", "github.com/jackc/pgx/v4":
			switch alias {
			case ".":
				imp.dotPGX = true
			case "_":
			default:
				if alias == "" {
					alias = "pgx"
				}
				imp.pgx[alias] = true
			}
		case "github.com/jackc/pgx/v5/pgxpool", "github.com/jackc/pgx/v4/pgxpool":
			switch alias {
			case "_":
			default:
				if alias == "" {
					alias = "pgxpool"
				}
				imp.pool[alias] = true
			}
		}
	}
	return imp
}

// dbCloseGuardFieldInfo is a struct field, method result or function result
// type that can be followed through selector expressions.
type dbCloseGuardFieldInfo struct {
	kind       dbCloseGuardKind
	structName string
}

// dbCloseGuardOwner records parameter indexes a helper demonstrably releases
// on its unconditional path.
type dbCloseGuardOwner struct {
	params map[int]bool
}

// dbCloseGuardPkgIndex is the per-directory type index shared by the files of
// one package so fields declared in a sibling file still resolve.
type dbCloseGuardPkgIndex struct {
	structs map[string]map[string]dbCloseGuardFieldInfo
	methods map[string]dbCloseGuardFieldInfo
	funcs   map[string]dbCloseGuardFieldInfo
	owners  map[string]*dbCloseGuardOwner
}

func dbCloseGuardNewPkgIndex() *dbCloseGuardPkgIndex {
	return &dbCloseGuardPkgIndex{
		structs: map[string]map[string]dbCloseGuardFieldInfo{},
		methods: map[string]dbCloseGuardFieldInfo{},
		funcs:   map[string]dbCloseGuardFieldInfo{},
		owners:  map[string]*dbCloseGuardOwner{},
	}
}

// dbCloseGuardSym is a lexical binding. ids links the binding to the one or
// more resource values it may hold after a branch merge.
type dbCloseGuardSym struct {
	id         int
	kind       dbCloseGuardKind
	ids        []int
	structName string
}

func dbCloseGuardSymIDs(sym *dbCloseGuardSym) []int {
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

func dbCloseGuardUnionIDs(a, b []int) []int {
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

// dbCloseGuardValue is one distinct resource value produced by a SQL call.
type dbCloseGuardValue struct {
	id       int
	state    dbCloseGuardState
	kind     dbCloseGuardKind
	line     int
	name     string
	external bool
}

// dbCloseGuardFlow is the per-function source-order analyzer.
type dbCloseGuardFlow struct {
	fset    *token.FileSet
	relPath string
	idx     *dbCloseGuardPkgIndex
	imp     *dbCloseGuardImports

	findings []DBCloseGuardFinding
	nextID   int
	scopes   []map[string]*dbCloseGuardSym
	values   map[int]*dbCloseGuardValue
	reported map[int]bool
	named    map[string]bool

	// errResponse maps an error result name to the resource ids paired with
	// it by a multi-return producer call.
	errResponse map[string][]int
	// suppressed is branch-local: ids on the non-nil-error guard path.
	suppressed map[int]bool
	// executed is false for a function literal that is only stored/passed.
	executed bool
	// deferred is true for a literal invoked by a defer statement. Its body
	// only runs when the enclosing function returns, so closing inside a
	// loop is still the delayed-release pattern.
	deferred bool
	// loopDepth is the number of enclosing loop bodies currently analyzed.
	loopDepth int
}

// ScanDBCloseGuardFile parses one Go source buffer and returns every SQL
// resource lifecycle finding it contains.
func ScanDBCloseGuardFile(relPath string, src []byte) ([]DBCloseGuardFinding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	imp := dbCloseGuardFileImports(file)
	idx := dbCloseGuardBuildIndex([]*ast.File{file}, map[*ast.File]*dbCloseGuardImports{file: imp})
	return dbCloseGuardScanAST(fset, relPath, file, imp, idx), nil
}

// ScanDBCloseGuardExtensionsDir walks extensions/ under repoRoot and returns
// findings for all non-test Go files. Files in the same directory share one
// type index so struct fields declared in a sibling file resolve.
func ScanDBCloseGuardExtensionsDir(repoRoot string) ([]DBCloseGuardFinding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	var findings []DBCloseGuardFinding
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
			if dbCloseGuardSkipDirs[d.Name()] {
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
		imports := map[*ast.File]*dbCloseGuardImports{}
		for _, pf := range files {
			parsed = append(parsed, pf.file)
			imports[pf.file] = dbCloseGuardFileImports(pf.file)
		}
		idx := dbCloseGuardBuildIndex(parsed, imports)
		for _, pf := range files {
			findings = append(findings, dbCloseGuardScanAST(pf.fset, pf.rel, pf.file, imports[pf.file], idx)...)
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

// CountDBCloseGuardByFile aggregates findings per repository-relative path.
func CountDBCloseGuardByFile(findings []DBCloseGuardFinding) map[string]int {
	counts := map[string]int{}
	for _, f := range findings {
		counts[f.File]++
	}
	return counts
}

// EvaluateDBCloseGuardBaseline compares findings against the baseline. Any
// file above its limit is blocking; a file that improved below its baseline is
// also reported so the baseline is tightened in the same change.
func EvaluateDBCloseGuardBaseline(findings []DBCloseGuardFinding, baseline map[string]int) []string {
	actual := CountDBCloseGuardByFile(findings)
	byFile := map[string][]DBCloseGuardFinding{}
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
				"%s: found %d unreleased SQL resource finding(s), baseline allows %d (%s); close rows/stmt with defer after the error check, defer tx.Rollback(), and cover every return path or transfer ownership",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_DBCLOSE_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, DBCloseGuardBaselineFilename,
			))
		}
	}
	return problems
}

// EvaluateDBCloseGuardBaselineDelta enforces the shrink-only ratchet on the
// baseline file itself: counts may stay equal or decrease, never rise.
func EvaluateDBCloseGuardBaselineDelta(prev, next map[string]int) []string {
	var files []string
	for f := range next {
		files = append(files, f)
	}
	sort.Strings(files)

	var problems []string
	for _, file := range files {
		if next[file] > prev[file] {
			problems = append(problems, fmt.Sprintf(
				"%s: shrink-only baseline may not rise from %d to %d",
				file, prev[file], next[file],
			))
		}
	}
	return problems
}

// LoadDBCloseGuardBaseline parses the baseline JSON file.
func LoadDBCloseGuardBaseline(path string) (DBCloseGuardBaseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return DBCloseGuardBaseline{}, err
	}
	var b DBCloseGuardBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return DBCloseGuardBaseline{}, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	for file, n := range b.Files {
		if n <= 0 {
			return DBCloseGuardBaseline{}, fmt.Errorf("baseline %s: non-positive count %d for %s (delete clean entries instead)", path, n, file)
		}
	}
	return b, nil
}

var dbCloseGuardSkipDirs = map[string]bool{
	".git": true, ".venv": true, "build": true, "dist": true,
	"node_modules": true, "testdata": true, "vendor": true, "venv": true,
}

// ---- imports, types and package index --------------------------------------

func dbCloseGuardIsResource(k dbCloseGuardKind) bool {
	return k == dbCloseGuardRows || k == dbCloseGuardTx || k == dbCloseGuardStmt
}

func dbCloseGuardClassifyType(expr ast.Expr, imp *dbCloseGuardImports) dbCloseGuardFieldInfo {
	expr = dbCloseGuardUnparen(expr)
	switch t := expr.(type) {
	case *ast.Ellipsis:
		return dbCloseGuardClassifyType(t.Elt, imp)
	case *ast.StarExpr:
		return dbCloseGuardClassifyType(t.X, imp)
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok && id.Obj == nil {
			if imp != nil && imp.sql[id.Name] {
				switch t.Sel.Name {
				case "DB", "Conn":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardDB}
				case "Tx":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardTx}
				case "Rows":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardRows}
				case "Stmt":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardStmt}
				case "Row":
					// QueryRow returns a single row with no Close method.
					return dbCloseGuardFieldInfo{kind: dbCloseGuardOther}
				}
			}
			if imp != nil && imp.pgx[id.Name] {
				switch t.Sel.Name {
				case "Tx":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardTx}
				case "Rows":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardRows}
				case "Conn", "Row":
					if t.Sel.Name == "Conn" {
						return dbCloseGuardFieldInfo{kind: dbCloseGuardDB}
					}
				}
			}
			if imp != nil && imp.pool[id.Name] && t.Sel.Name == "Pool" {
				return dbCloseGuardFieldInfo{kind: dbCloseGuardDB}
			}
		}
	case *ast.Ident:
		if imp != nil {
			if imp.dotSQL {
				switch t.Name {
				case "DB", "Conn":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardDB}
				case "Tx":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardTx}
				case "Rows":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardRows}
				case "Stmt":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardStmt}
				}
			}
			if imp.dotPGX {
				switch t.Name {
				case "Tx":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardTx}
				case "Rows":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardRows}
				case "Conn":
					return dbCloseGuardFieldInfo{kind: dbCloseGuardDB}
				}
			}
		}
		if t.Name != "nil" && !dbCloseGuardIsBuiltinTypeName(t.Name) {
			return dbCloseGuardFieldInfo{kind: dbCloseGuardStruct, structName: t.Name}
		}
	}
	return dbCloseGuardFieldInfo{kind: dbCloseGuardOther}
}

func dbCloseGuardIsBuiltinTypeName(name string) bool {
	switch name {
	case "bool", "string", "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
		"float32", "float64", "complex64", "complex128", "byte", "rune",
		"error", "any":
		return true
	}
	return false
}

func dbCloseGuardReceiverName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return dbCloseGuardReceiverName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return ""
}

func dbCloseGuardBuildIndex(files []*ast.File, imports map[*ast.File]*dbCloseGuardImports) *dbCloseGuardPkgIndex {
	idx := dbCloseGuardNewPkgIndex()
	for _, file := range files {
		imp := imports[file]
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
					fields := map[string]dbCloseGuardFieldInfo{}
					for _, field := range st.Fields.List {
						info := dbCloseGuardClassifyType(field.Type, imp)
						if len(field.Names) == 0 {
							// Embedded field: key it by the type's last name so
							// the concrete handle is still discoverable.
							if info.structName != "" {
								fields[info.structName] = info
							}
							if info.kind != dbCloseGuardOther && info.kind != dbCloseGuardStruct {
								fields[dbCloseGuardTypeName(field.Type)] = info
							}
							continue
						}
						for _, n := range field.Names {
							fields[n.Name] = info
						}
					}
					idx.structs[name] = fields
				}
			case *ast.FuncDecl:
				info := dbCloseGuardFirstResult(d.Type.Results, imp)
				key := d.Name.Name
				if d.Recv != nil && len(d.Recv.List) > 0 {
					if recvName := dbCloseGuardReceiverName(d.Recv.List[0].Type); recvName != "" {
						key = recvName + "." + d.Name.Name
						idx.methods[key] = info
					}
				} else {
					idx.funcs[key] = info
				}
				if owner := dbCloseGuardOwnerParams(d, imp); owner != nil {
					idx.owners[key] = owner
				}
			}
		}
	}
	return idx
}

func dbCloseGuardTypeName(expr ast.Expr) string {
	switch t := dbCloseGuardUnparen(expr).(type) {
	case *ast.StarExpr:
		return dbCloseGuardTypeName(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.Ident:
		return t.Name
	case *ast.Ellipsis:
		return dbCloseGuardTypeName(t.Elt)
	}
	return ""
}

func dbCloseGuardFirstResult(fl *ast.FieldList, imp *dbCloseGuardImports) dbCloseGuardFieldInfo {
	if fl == nil || len(fl.List) == 0 {
		return dbCloseGuardFieldInfo{kind: dbCloseGuardOther}
	}
	return dbCloseGuardClassifyType(fl.List[0].Type, imp)
}

// dbCloseGuardOwnerParams returns the parameter indexes of SQL resources the
// function demonstrably releases on its unconditional top-level path. Only a
// top-level defer (directly, through an alias, or inside a top-level deferred
// closure) counts; a conditional close is not proof of ownership.
func dbCloseGuardOwnerParams(fn *ast.FuncDecl, imp *dbCloseGuardImports) *dbCloseGuardOwner {
	if fn.Type.Params == nil || fn.Body == nil {
		return nil
	}
	paramIndex := map[string]int{}
	paramKind := map[string]dbCloseGuardKind{}
	idx := 0
	for _, field := range fn.Type.Params.List {
		info := dbCloseGuardClassifyType(field.Type, imp)
		for _, name := range field.Names {
			if dbCloseGuardIsResource(info.kind) && name.Name != "_" {
				paramIndex[name.Name] = idx
				paramKind[name.Name] = info.kind
			}
			idx++
		}
	}
	if len(paramIndex) == 0 {
		return nil
	}

	// Top-level aliases such as r := rows.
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
		rhs, ok := dbCloseGuardUnparen(assign.Rhs[0]).(*ast.Ident)
		if !ok {
			continue
		}
		if _, isParam := paramIndex[rhs.Name]; isParam {
			aliasParam[lhs.Name] = rhs.Name
		}
	}

	closed := map[int]bool{}
	markCall := func(call *ast.CallExpr) {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return
		}
		switch sel.Sel.Name {
		case "Close", "Rollback", "Commit":
		default:
			return
		}
		recv, ok := dbCloseGuardUnparen(sel.X).(*ast.Ident)
		if !ok {
			return
		}
		if pi, ok := paramIndex[recv.Name]; ok {
			closed[pi] = true
			return
		}
		if pname, ok := aliasParam[recv.Name]; ok {
			closed[paramIndex[pname]] = true
		}
	}

	var inspectDeferredBody func(body *ast.BlockStmt)
	inspectDeferredBody = func(body *ast.BlockStmt) {
		if body == nil {
			return
		}
		for _, stmt := range body.List {
			switch s := stmt.(type) {
			case *ast.ExprStmt:
				if call, ok := s.X.(*ast.CallExpr); ok {
					markCall(call)
				}
			case *ast.AssignStmt:
				for _, rhs := range s.Rhs {
					if call, ok := dbCloseGuardUnparen(rhs).(*ast.CallExpr); ok {
						markCall(call)
					}
				}
			case *ast.DeferStmt:
				if lit, ok := dbCloseGuardUnparen(s.Call.Fun).(*ast.FuncLit); ok {
					inspectDeferredBody(lit.Body)
				} else {
					markCall(s.Call)
				}
			}
		}
	}

	earlyExit := false
	for _, stmt := range fn.Body.List {
		if deferStmt, ok := stmt.(*ast.DeferStmt); ok && !earlyExit {
			if lit, ok := dbCloseGuardUnparen(deferStmt.Call.Fun).(*ast.FuncLit); ok {
				inspectDeferredBody(lit.Body)
			} else {
				markCall(deferStmt.Call)
			}
			continue
		}
		if !earlyExit {
			// An unconditional synchronous close (for example a helper that
			// ends with rows.Close()) also proves ownership.
			if expr, ok := stmt.(*ast.ExprStmt); ok {
				if call, ok := expr.X.(*ast.CallExpr); ok {
					markCall(call)
				}
			}
		}
		if dbCloseGuardCanEarlyExit(stmt, paramIndex) {
			earlyExit = true
		}
	}

	if len(closed) == 0 {
		return nil
	}
	return &dbCloseGuardOwner{params: closed}
}

func dbCloseGuardCanEarlyExit(stmt ast.Stmt, paramNames map[string]int) bool {
	switch s := stmt.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.IfStmt:
		return !dbCloseGuardIsNilParamGuard(s, paramNames)
	case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		return true
	default:
		return false
	}
}

func dbCloseGuardIsNilParamGuard(stmt *ast.IfStmt, paramNames map[string]int) bool {
	if stmt.Init != nil || stmt.Else != nil || stmt.Body == nil || len(stmt.Body.List) != 1 {
		return false
	}
	ret, ok := stmt.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 0 {
		return false
	}
	bin, ok := dbCloseGuardUnparen(stmt.Cond).(*ast.BinaryExpr)
	if !ok || bin.Op != token.EQL {
		return false
	}
	x, xOK := dbCloseGuardUnparen(bin.X).(*ast.Ident)
	y, yOK := dbCloseGuardUnparen(bin.Y).(*ast.Ident)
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

// ---- per-file scan ----------------------------------------------------------

func dbCloseGuardScanAST(fset *token.FileSet, relPath string, file *ast.File, imp *dbCloseGuardImports, idx *dbCloseGuardPkgIndex) []DBCloseGuardFinding {
	base := &dbCloseGuardFlow{
		fset:    fset,
		relPath: relPath,
		idx:     idx,
		imp:     imp,
	}
	var findings []DBCloseGuardFinding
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
					if origin.kind == dbCloseGuardOther {
						info := dbCloseGuardClassifyType(vs.Type, imp)
						if info.kind == dbCloseGuardStruct {
							origin = dbCloseGuardSym{kind: dbCloseGuardStruct, structName: info.structName}
						} else if info.kind != dbCloseGuardOther {
							origin = dbCloseGuardSym{kind: info.kind}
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

func (f *dbCloseGuardFlow) freshFlow() *dbCloseGuardFlow {
	return &dbCloseGuardFlow{
		fset:        f.fset,
		relPath:     f.relPath,
		idx:         f.idx,
		imp:         f.imp,
		nextID:      1,
		scopes:      []map[string]*dbCloseGuardSym{map[string]*dbCloseGuardSym{}},
		values:      map[int]*dbCloseGuardValue{},
		reported:    map[int]bool{},
		named:       map[string]bool{},
		errResponse: map[string][]int{},
		suppressed:  map[int]bool{},
		executed:    true,
	}
}

// ---- scopes and values ------------------------------------------------------

func (f *dbCloseGuardFlow) pushScope() {
	f.scopes = append(f.scopes, map[string]*dbCloseGuardSym{})
}

func (f *dbCloseGuardFlow) popScope() {
	f.scopes = f.scopes[:len(f.scopes)-1]
}

func (f *dbCloseGuardFlow) resolve(name string) (*dbCloseGuardSym, bool) {
	for i := len(f.scopes) - 1; i >= 0; i-- {
		if sym, ok := f.scopes[i][name]; ok {
			return sym, true
		}
	}
	return nil, false
}

func (f *dbCloseGuardFlow) currentScopeHas(name string) bool {
	if len(f.scopes) == 0 {
		return false
	}
	_, ok := f.scopes[len(f.scopes)-1][name]
	return ok
}

func (f *dbCloseGuardFlow) define(name string, sym dbCloseGuardSym) *dbCloseGuardSym {
	sym.id = f.nextID
	f.nextID++
	s := &sym
	f.scopes[len(f.scopes)-1][name] = s
	return s
}

func (f *dbCloseGuardFlow) assign(name string, sym dbCloseGuardSym) {
	if existing, ok := f.resolve(name); ok {
		if dbCloseGuardIsResource(existing.kind) {
			for _, id := range dbCloseGuardSymIDs(existing) {
				if f.valueIDReferencedElsewhere(id, existing.id) {
					continue
				}
				f.finalizeValue(id, "reassigned without being closed")
			}
		}
		existing.kind = sym.kind
		existing.ids = append([]int(nil), sym.ids...)
		existing.structName = sym.structName
		return
	}
	f.define(name, sym)
}

func (f *dbCloseGuardFlow) valueIDReferencedElsewhere(id, excludeSymID int) bool {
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

func (f *dbCloseGuardFlow) registerFieldList(fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		info := dbCloseGuardClassifyType(field.Type, f.imp)
		for _, name := range field.Names {
			if name.Name == "_" {
				continue
			}
			sym := f.define(name.Name, dbCloseGuardSym{kind: info.kind, structName: info.structName})
			// Parameters are owned by the caller; track the id so close calls
			// and returns resolve, but never report an unclosed parameter.
			if dbCloseGuardIsResource(info.kind) {
				sym.ids = []int{f.newValue(name.Name, 0, true, info.kind)}
			}
		}
	}
}

func (f *dbCloseGuardFlow) registerNamedResults(fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		info := dbCloseGuardClassifyType(field.Type, f.imp)
		for _, name := range field.Names {
			if name.Name == "_" {
				continue
			}
			f.named[name.Name] = true
			sym := f.define(name.Name, dbCloseGuardSym{kind: info.kind, structName: info.structName})
			if dbCloseGuardIsResource(info.kind) {
				sym.ids = []int{f.newValue(name.Name, 0, true, info.kind)}
			}
		}
	}
}

func (f *dbCloseGuardFlow) newValue(name string, line int, external bool, kind dbCloseGuardKind) int {
	id := f.nextID
	f.nextID++
	f.values[id] = &dbCloseGuardValue{
		id: id, state: dbCloseGuardOpen, kind: kind, line: line,
		name: name, external: external,
	}
	return id
}

func (f *dbCloseGuardFlow) cloneValues() map[int]*dbCloseGuardValue {
	out := make(map[int]*dbCloseGuardValue, len(f.values))
	for id, v := range f.values {
		cp := *v
		out[id] = &cp
	}
	return out
}

func (f *dbCloseGuardFlow) cloneValuesOf(in map[int]*dbCloseGuardValue) map[int]*dbCloseGuardValue {
	out := make(map[int]*dbCloseGuardValue, len(in))
	for id, v := range in {
		cp := *v
		out[id] = &cp
	}
	return out
}

func (f *dbCloseGuardFlow) cloneScopes() []map[string]*dbCloseGuardSym {
	return dbCloseGuardCloneScopes(f.scopes)
}

func dbCloseGuardCloneScopes(in []map[string]*dbCloseGuardSym) []map[string]*dbCloseGuardSym {
	out := make([]map[string]*dbCloseGuardSym, len(in))
	for i, s := range in {
		cp := make(map[string]*dbCloseGuardSym, len(s))
		for name, sym := range s {
			v := *sym
			v.ids = append([]int(nil), sym.ids...)
			cp[name] = &v
		}
		out[i] = cp
	}
	return out
}

func (f *dbCloseGuardFlow) cloneSuppressed() map[int]bool {
	out := map[int]bool{}
	for id := range f.suppressed {
		out[id] = true
	}
	return out
}

func (f *dbCloseGuardFlow) cloneErrResponse() map[string][]int {
	return dbCloseGuardCloneErrResponse(f.errResponse)
}

func dbCloseGuardCloneErrResponse(in map[string][]int) map[string][]int {
	out := make(map[string][]int, len(in))
	for name, ids := range in {
		out[name] = append([]int(nil), ids...)
	}
	return out
}

func (f *dbCloseGuardFlow) mergeErrResponse(branches ...map[string][]int) {
	for _, branch := range branches {
		for name, ids := range branch {
			f.errResponse[name] = dbCloseGuardUnionIDs(f.errResponse[name], ids)
		}
	}
}

// mergeValues joins branch states. Worst path wins: a value still open on any
// path stays open. Values created only inside a branch are unioned in.
func (f *dbCloseGuardFlow) mergeValues(branches ...map[int]*dbCloseGuardValue) {
	for _, b := range branches {
		for id, bv := range b {
			cur, ok := f.values[id]
			if !ok {
				cp := *bv
				f.values[id] = &cp
				continue
			}
			if bv.state == dbCloseGuardOpen || cur.state == dbCloseGuardOpen {
				cur.state = dbCloseGuardOpen
				continue
			}
			if bv.state == dbCloseGuardClosed || cur.state == dbCloseGuardClosed {
				cur.state = dbCloseGuardClosed
				continue
			}
			cur.state = dbCloseGuardTransferred
		}
	}
}

// mergeOuterScopes folds outer-symbol mutations from branch scopes back.
// Symbols declared inside a branch are dropped.
func (f *dbCloseGuardFlow) mergeOuterScopes(pre []map[string]*dbCloseGuardSym, branches ...[]map[string]*dbCloseGuardSym) {
	ids := map[int]bool{}
	for _, scope := range pre {
		for _, sym := range scope {
			ids[sym.id] = true
		}
	}
	for id := range ids {
		var merged *dbCloseGuardSym
		for _, br := range branches {
			if sym, ok := dbCloseGuardFindSym(br, id); ok {
				cp := *sym
				cp.ids = append([]int(nil), sym.ids...)
				if merged == nil {
					merged = &cp
				} else if dbCloseGuardIsResource(cp.kind) {
					merged.kind = cp.kind
					merged.ids = dbCloseGuardUnionIDs(merged.ids, cp.ids)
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

func dbCloseGuardFindSym(scopes []map[string]*dbCloseGuardSym, id int) (*dbCloseGuardSym, bool) {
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

func (f *dbCloseGuardFlow) walk(n ast.Node) {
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
			f.scanFuncLit(x, false, false, nil)
			return false
		case *ast.GoStmt:
			if lit, ok := dbCloseGuardUnparen(x.Call.Fun).(*ast.FuncLit); ok {
				for _, arg := range x.Call.Args {
					f.walkBound(arg)
				}
				f.scanFuncLit(lit, true, false, x.Call.Args)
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
			if lit, ok := dbCloseGuardUnparen(x.Fun).(*ast.FuncLit); ok {
				for _, arg := range x.Args {
					f.walkBound(arg)
				}
				f.scanFuncLit(lit, true, false, x.Args)
				return false
			}
			f.checkCall(x)
		}
		return true
	})
}

func (f *dbCloseGuardFlow) walkBound(n ast.Node) {
	f.walk(n)
}

func (f *dbCloseGuardFlow) walkBlock(block *ast.BlockStmt) {
	f.pushScope()
	for _, stmt := range block.List {
		f.walk(stmt)
	}
	f.popScope()
}

func (f *dbCloseGuardFlow) walkIf(stmt *ast.IfStmt) {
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
	guard := f.analyzeErrorGuard(stmt.Cond)

	f.scopes = dbCloseGuardCloneScopes(initScopes)
	f.values = f.cloneValuesOf(initValues)
	f.suppressed = dbCloseGuardUnionBool(initSuppressed, guard.thenInvalid)
	f.errResponse = dbCloseGuardCloneErrResponse(initErrResponse)
	if stmt.Body != nil {
		f.walk(stmt.Body)
	}
	thenScopes := f.cloneScopes()
	thenValues := f.cloneValues()
	thenErrResponse := f.cloneErrResponse()

	f.scopes = dbCloseGuardCloneScopes(initScopes)
	f.values = f.cloneValuesOf(initValues)
	f.suppressed = dbCloseGuardUnionBool(initSuppressed, guard.elseInvalid)
	f.errResponse = dbCloseGuardCloneErrResponse(initErrResponse)
	if stmt.Else != nil {
		f.walk(stmt.Else)
	}
	elseScopes := f.cloneScopes()
	elseValues := f.cloneValues()
	elseErrResponse := f.cloneErrResponse()
	f.suppressed = initSuppressed
	f.errResponse = dbCloseGuardCloneErrResponse(initErrResponse)

	f.popScope()
	exits := []dbCloseGuardExitState{{values: thenValues, invalid: guard.thenInvalid}}
	if stmt.Else != nil {
		exits = append(exits, dbCloseGuardExitState{values: elseValues, invalid: guard.elseInvalid})
	} else {
		// The implicit fallthrough is the condition-false path, which is the
		// error path for an `err == nil` success guard.
		exits = append(exits, dbCloseGuardExitState{values: initValues, invalid: guard.elseInvalid})
	}
	f.values = map[int]*dbCloseGuardValue{}
	f.mergeIgnoring(exits)
	f.errResponse = dbCloseGuardCloneErrResponse(initErrResponse)
	f.mergeErrResponse(thenErrResponse, elseErrResponse)
	f.scopes = preScopes
	f.mergeOuterScopes(preScopes, thenScopes, elseScopes)
}

// dbCloseGuardErrGuard identifies the branch on which paired resources are
// invalid because the error is non-nil. thenInvalid applies to the then body;
// elseInvalid applies to the else body (or the implicit fallthrough).
type dbCloseGuardErrGuard struct {
	thenInvalid map[int]bool
	elseInvalid map[int]bool
}

func (f *dbCloseGuardFlow) analyzeErrorGuard(cond ast.Expr) *dbCloseGuardErrGuard {
	g := &dbCloseGuardErrGuard{
		thenInvalid: map[int]bool{},
		elseInvalid: map[int]bool{},
	}
	switch e := dbCloseGuardUnparen(cond).(type) {
	case *ast.BinaryExpr:
		if e.Op == token.LAND {
			left := f.analyzeErrorGuard(e.X)
			right := f.analyzeErrorGuard(e.Y)
			for id := range left.thenInvalid {
				g.thenInvalid[id] = true
			}
			for id := range right.thenInvalid {
				g.thenInvalid[id] = true
			}
			for id := range left.elseInvalid {
				g.elseInvalid[id] = true
			}
			for id := range right.elseInvalid {
				g.elseInvalid[id] = true
			}
			return g
		}
		if name, ok := dbCloseGuardNilComparison(e); ok {
			ids := f.errResponse[name]
			switch e.Op {
			case token.NEQ: // err != nil: then is the error path
				for _, id := range ids {
					g.thenInvalid[id] = true
				}
			case token.EQL: // err == nil: else/fallthrough is the error path
				for _, id := range ids {
					g.elseInvalid[id] = true
				}
			}
		}
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Is" && len(e.Args) >= 1 {
			if id, ok := dbCloseGuardUnparen(e.Args[0]).(*ast.Ident); ok {
				for _, rid := range f.errResponse[id.Name] {
					g.thenInvalid[rid] = true
				}
			}
		}
	}
	return g
}

func dbCloseGuardNilComparison(bin *ast.BinaryExpr) (string, bool) {
	x, xOK := dbCloseGuardUnparen(bin.X).(*ast.Ident)
	y, yOK := dbCloseGuardUnparen(bin.Y).(*ast.Ident)
	if !xOK || !yOK {
		return "", false
	}
	switch {
	case x.Name != "nil" && y.Name == "nil":
		return x.Name, true
	case x.Name == "nil" && y.Name != "nil":
		return y.Name, true
	}
	return "", false
}

func dbCloseGuardUnionBool(a, b map[int]bool) map[int]bool {
	out := map[int]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// dbCloseGuardExitState is one branch exit with the resource ids invalid on
// that path (nil handle on the error branch).
type dbCloseGuardExitState struct {
	values  map[int]*dbCloseGuardValue
	invalid map[int]bool
}

// mergeIgnoring joins branch states while ignoring resource ids that are
// invalid on a branch (for example a nil handle on the non-nil-error path).
func (f *dbCloseGuardFlow) mergeIgnoring(exits []dbCloseGuardExitState) {
	for _, ex := range exits {
		for id, bv := range ex.values {
			if ex.invalid[id] {
				continue
			}
			cur, ok := f.values[id]
			if !ok {
				cp := *bv
				f.values[id] = &cp
				continue
			}
			if bv.state == dbCloseGuardOpen || cur.state == dbCloseGuardOpen {
				cur.state = dbCloseGuardOpen
				continue
			}
			if bv.state == dbCloseGuardClosed || cur.state == dbCloseGuardClosed {
				cur.state = dbCloseGuardClosed
				continue
			}
			cur.state = dbCloseGuardTransferred
		}
	}
}

func (f *dbCloseGuardFlow) walkFor(stmt *ast.ForStmt) {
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

	f.scopes = dbCloseGuardCloneScopes(initScopes)
	f.values = f.cloneValuesOf(initValues)
	f.loopDepth++
	if stmt.Body != nil {
		f.walk(stmt.Body)
	}
	f.loopDepth--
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

func (f *dbCloseGuardFlow) walkRange(stmt *ast.RangeStmt) {
	preScopes := f.cloneScopes()
	preValues := f.cloneValues()

	f.pushScope()
	f.walk(stmt.X)
	f.defineRangeVar(stmt.Key)
	f.defineRangeVar(stmt.Value)
	f.loopDepth++
	if stmt.Body != nil {
		f.walk(stmt.Body)
	}
	f.loopDepth--
	bodyScopes := f.cloneScopes()
	bodyValues := f.cloneValues()
	f.popScope()

	f.values = f.cloneValuesOf(preValues)
	f.mergeValues(preValues, bodyValues)
	f.scopes = preScopes
	f.mergeOuterScopes(preScopes, bodyScopes)
}

func (f *dbCloseGuardFlow) defineRangeVar(expr ast.Expr) {
	if ident, ok := expr.(*ast.Ident); ok && ident.Name != "_" {
		f.define(ident.Name, dbCloseGuardSym{kind: dbCloseGuardOther})
	}
}

func (f *dbCloseGuardFlow) walkSwitch(stmt *ast.SwitchStmt) {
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
	clauses := dbCloseGuardCaseClauses(stmt.Body)

	exitValues, exitScopes := f.walkClauses(commonScopes, commonValues, clauses)
	if !dbCloseGuardHasDefault(clauses) {
		exitValues = append(exitValues, commonValues)
		exitScopes = append(exitScopes, commonScopes)
	}

	f.popScope()
	f.values = map[int]*dbCloseGuardValue{}
	f.mergeValues(exitValues...)
	mergedScopes := dbCloseGuardCloneScopes(outerScopes)
	for _, scopes := range exitScopes {
		mergedScopes = dbCloseGuardMergeScopeList(mergedScopes, outerScopes, scopes)
	}
	f.scopes = mergedScopes
}

func (f *dbCloseGuardFlow) walkTypeSwitch(stmt *ast.TypeSwitchStmt) {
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
	clauses := dbCloseGuardCaseClauses(stmt.Body)

	exitValues, exitScopes := f.walkClauses(commonScopes, commonValues, clauses)
	if !dbCloseGuardHasDefault(clauses) {
		exitValues = append(exitValues, commonValues)
		exitScopes = append(exitScopes, commonScopes)
	}

	f.popScope()
	f.values = map[int]*dbCloseGuardValue{}
	f.mergeValues(exitValues...)
	mergedScopes := dbCloseGuardCloneScopes(outerScopes)
	for _, scopes := range exitScopes {
		mergedScopes = dbCloseGuardMergeScopeList(mergedScopes, outerScopes, scopes)
	}
	f.scopes = mergedScopes
}

func (f *dbCloseGuardFlow) walkClauses(commonScopes []map[string]*dbCloseGuardSym, commonValues map[int]*dbCloseGuardValue, clauses []*ast.CaseClause) ([]map[int]*dbCloseGuardValue, [][]map[string]*dbCloseGuardSym) {
	var exitValues []map[int]*dbCloseGuardValue
	var exitScopes [][]map[string]*dbCloseGuardSym
	var carriedValues map[int]*dbCloseGuardValue
	var carriedScopes []map[string]*dbCloseGuardSym
	prevFallthrough := false

	for _, clause := range clauses {
		f.scopes = dbCloseGuardCloneScopes(commonScopes)
		f.values = f.cloneValuesOf(commonValues)
		for _, expr := range clause.List {
			f.walk(expr)
		}
		if prevFallthrough {
			f.values = f.cloneValuesOf(commonValues)
			f.mergeValues(carriedValues)
			f.scopes = dbCloseGuardMergeScopeList(dbCloseGuardCloneScopes(commonScopes), commonScopes, carriedScopes)
		}

		f.pushScope()
		for _, stmt := range clause.Body {
			f.walk(stmt)
		}
		endValues := f.cloneValues()
		endScopes := f.cloneScopes()
		f.popScope()

		if dbCloseGuardTerminator(clause.Body) == token.FALLTHROUGH {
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

func dbCloseGuardCaseClauses(body *ast.BlockStmt) []*ast.CaseClause {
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

func dbCloseGuardHasDefault(clauses []*ast.CaseClause) bool {
	for _, clause := range clauses {
		if clause.List == nil {
			return true
		}
	}
	return false
}

func dbCloseGuardTerminator(body []ast.Stmt) token.Token {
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

func dbCloseGuardMergeScopeList(merged []map[string]*dbCloseGuardSym, common []map[string]*dbCloseGuardSym, branch []map[string]*dbCloseGuardSym) []map[string]*dbCloseGuardSym {
	ids := map[int]bool{}
	for _, scope := range common {
		for _, sym := range scope {
			ids[sym.id] = true
		}
	}
	for id := range ids {
		cur, curOK := dbCloseGuardFindSym(merged, id)
		br, brOK := dbCloseGuardFindSym(branch, id)
		if !brOK || !curOK {
			continue
		}
		if dbCloseGuardIsResource(br.kind) {
			cur.kind = br.kind
			cur.ids = dbCloseGuardUnionIDs(cur.ids, br.ids)
			cur.structName = br.structName
		}
	}
	return merged
}

func (f *dbCloseGuardFlow) walkSelect(stmt *ast.SelectStmt) {
	commonScopes := f.cloneScopes()
	commonValues := f.cloneValues()

	var exitValues []map[int]*dbCloseGuardValue
	var exitScopes [][]map[string]*dbCloseGuardSym
	for _, comm := range stmt.Body.List {
		clause, ok := comm.(*ast.CommClause)
		if !ok {
			continue
		}
		f.scopes = dbCloseGuardCloneScopes(commonScopes)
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
	f.values = map[int]*dbCloseGuardValue{}
	f.mergeValues(exitValues...)
	merged := dbCloseGuardCloneScopes(commonScopes)
	for _, scopes := range exitScopes {
		merged = dbCloseGuardMergeScopeList(merged, commonScopes, scopes)
	}
	f.scopes = merged
}

// ---- assignments and declarations -----------------------------------------

func (f *dbCloseGuardFlow) handleAssign(stmt *ast.AssignStmt) {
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
			rhs = stmt.Rhs[0]
		}
		switch left := lhs.(type) {
		case *ast.Ident:
			if left.Name == "_" {
				if call, ok := dbCloseGuardUnparen(rhs).(*ast.CallExpr); ok {
					if kind, ok := f.producerKind(call); ok && f.originOf(rhs, i).kind == kind {
						line := f.fset.Position(call.Pos()).Line
						f.addFinding(line, dbCloseGuardFindingKind(kind), "resource from "+f.producerLabel(call)+" is discarded with the blank identifier and cannot be released")
					}
				}
				continue
			}
			origin := f.originOf(rhs, i)
			sym := f.bindOrigin(origin, f.callLine(rhs), left.Name)
			if stmt.Tok == token.DEFINE && f.currentScopeHas(left.Name) {
				// Short declaration redeclares a variable in the same block;
				// Go reuses the binding, so the previous resource must be gone.
				f.assign(left.Name, sym)
			} else if stmt.Tok == token.DEFINE {
				f.define(left.Name, sym)
			} else {
				f.assign(left.Name, sym)
			}
		case *ast.SelectorExpr:
			f.handleSelectorAssign(left, rhs, i)
		}
		f.recordErrorResult(stmt)
	}
}

func (f *dbCloseGuardFlow) recordErrorResult(stmt *ast.AssignStmt) {
	if len(stmt.Rhs) == 1 && len(stmt.Lhs) >= 2 {
		call, ok := dbCloseGuardUnparen(stmt.Rhs[0]).(*ast.CallExpr)
		if ok {
			if kind, isProducer := f.producerKind(call); isProducer {
				name := f.resourceLHSName(stmt.Lhs[0])
				errName := f.errLHSName(stmt.Lhs[1])
				if name != "" && errName != "" {
					if sym, found := f.resolve(name); found && sym.kind == kind {
						if ids := dbCloseGuardSymIDs(sym); len(ids) > 0 {
							f.errResponse[errName] = dbCloseGuardUnionIDs(f.errResponse[errName], ids)
							return
						}
					}
				}
			}
		}
	}

	// Reassigning the error name to a non-producer value breaks the pairing.
	for i, lhs := range stmt.Lhs {
		name, ok := lhs.(*ast.Ident)
		if !ok {
			continue
		}
		if _, tracked := f.errResponse[name.Name]; !tracked {
			continue
		}
		if i < len(stmt.Rhs) {
			if rhs, ok := dbCloseGuardUnparen(stmt.Rhs[i]).(*ast.Ident); ok && rhs.Name == name.Name {
				continue
			}
		}
		delete(f.errResponse, name.Name)
	}
}

func (f *dbCloseGuardFlow) resourceLHSName(expr ast.Expr) string {
	id, ok := expr.(*ast.Ident)
	if !ok {
		return ""
	}
	return id.Name
}

func (f *dbCloseGuardFlow) errLHSName(expr ast.Expr) string {
	id, ok := expr.(*ast.Ident)
	if !ok || id.Name == "_" {
		return ""
	}
	return id.Name
}

func (f *dbCloseGuardFlow) handleDecl(decl ast.Decl) {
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
		info := dbCloseGuardClassifyType(vs.Type, f.imp)
		for i, name := range vs.Names {
			if name.Name == "_" {
				continue
			}
			var rhs ast.Expr
			if i < len(vs.Values) {
				rhs = vs.Values[i]
			}
			origin := f.originOf(rhs, i)
			if origin.kind == dbCloseGuardOther && rhs == nil && info.kind != dbCloseGuardOther {
				f.define(name.Name, dbCloseGuardSym{kind: info.kind, structName: info.structName})
				continue
			}
			if origin.kind == dbCloseGuardOther {
				if info.kind == dbCloseGuardStruct {
					origin = dbCloseGuardSym{kind: dbCloseGuardStruct, structName: info.structName}
				} else if info.kind != dbCloseGuardOther {
					origin = dbCloseGuardSym{kind: info.kind}
				}
			}
			sym := f.bindOrigin(origin, f.callLine(rhs), name.Name)
			f.define(name.Name, sym)
		}
	}
}

// handleSelectorAssign treats assignment of a tracked resource to a struct
// field (for example s.stmt = stmt) as an ownership transfer: the struct
// outlives the function and the receiver is responsible for release.
func (f *dbCloseGuardFlow) handleSelectorAssign(sel *ast.SelectorExpr, rhs ast.Expr, idx int) {
	origin := f.originOf(rhs, idx)
	if !dbCloseGuardIsResource(origin.kind) {
		return
	}
	for _, id := range dbCloseGuardSymIDs(&origin) {
		f.markTransferred(id)
	}
}

// ---- origins and receiver resolution ---------------------------------------

func (f *dbCloseGuardFlow) bindOrigin(origin dbCloseGuardSym, line int, name string) dbCloseGuardSym {
	if dbCloseGuardIsResource(origin.kind) && len(origin.ids) == 0 {
		origin.ids = []int{f.newValue(name, line, false, origin.kind)}
	}
	return origin
}

func (f *dbCloseGuardFlow) callLine(expr ast.Expr) int {
	if call, ok := dbCloseGuardUnparen(expr).(*ast.CallExpr); ok {
		return f.fset.Position(call.Pos()).Line
	}
	return 0
}

func (f *dbCloseGuardFlow) producerLabel(call *ast.CallExpr) string {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		return sel.Sel.Name
	}
	if id, ok := call.Fun.(*ast.Ident); ok {
		return id.Name
	}
	return "SQL call"
}

func (f *dbCloseGuardFlow) originOf(expr ast.Expr, idx int) dbCloseGuardSym {
	if expr == nil {
		return dbCloseGuardSym{kind: dbCloseGuardOther}
	}
	expr = dbCloseGuardUnparen(expr)
	switch e := expr.(type) {
	case *ast.Ident:
		if sym, ok := f.resolve(e.Name); ok {
			return *sym
		}
	case *ast.SelectorExpr:
		if info, ok := f.selectorFieldInfo(e); ok {
			return f.symFromInfo(info)
		}
	case *ast.CallExpr:
		return f.callOrigin(e, idx)
	case *ast.CompositeLit:
		return f.symFromInfo(dbCloseGuardClassifyType(e.Type, f.imp))
	case *ast.StarExpr:
		return f.originOf(e.X, idx)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return f.originOf(e.X, idx)
		}
	}
	return dbCloseGuardSym{kind: dbCloseGuardOther}
}

func (f *dbCloseGuardFlow) symFromInfo(info dbCloseGuardFieldInfo) dbCloseGuardSym {
	if info.kind == dbCloseGuardStruct {
		return dbCloseGuardSym{kind: dbCloseGuardStruct, structName: info.structName}
	}
	if info.kind != dbCloseGuardOther {
		return dbCloseGuardSym{kind: info.kind}
	}
	return dbCloseGuardSym{kind: dbCloseGuardOther}
}

func (f *dbCloseGuardFlow) callOrigin(call *ast.CallExpr, idx int) dbCloseGuardSym {
	if idx != 0 {
		return dbCloseGuardSym{kind: dbCloseGuardOther}
	}
	if kind, ok := f.producerKind(call); ok {
		return dbCloseGuardSym{kind: kind}
	}
	if info, ok := f.calleeResultInfo(call); ok {
		return f.symFromInfo(info)
	}
	return dbCloseGuardSym{kind: dbCloseGuardOther}
}

// producerKind reports whether the call is a Query/Begin/Prepare producer and
// which resource it yields, based on the statically resolved receiver kind.
func (f *dbCloseGuardFlow) producerKind(call *ast.CallExpr) (dbCloseGuardKind, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return dbCloseGuardOther, false
	}
	recvKind := f.receiverKind(sel.X)
	switch sel.Sel.Name {
	case "Query", "QueryContext":
		if recvKind == dbCloseGuardDB || recvKind == dbCloseGuardTx || recvKind == dbCloseGuardStmt {
			return dbCloseGuardRows, true
		}
	case "Begin", "BeginTx":
		if recvKind == dbCloseGuardDB {
			return dbCloseGuardTx, true
		}
	case "Prepare", "PrepareContext":
		if recvKind == dbCloseGuardDB || recvKind == dbCloseGuardTx {
			return dbCloseGuardStmt, true
		}
	}
	return dbCloseGuardOther, false
}

func (f *dbCloseGuardFlow) receiverKind(expr ast.Expr) dbCloseGuardKind {
	expr = dbCloseGuardUnparen(expr)
	switch e := expr.(type) {
	case *ast.Ident:
		if sym, ok := f.resolve(e.Name); ok {
			return sym.kind
		}
	case *ast.SelectorExpr:
		if info, ok := f.selectorFieldInfo(e); ok {
			return info.kind
		}
	case *ast.CallExpr:
		if info, ok := f.calleeResultInfo(e); ok {
			return info.kind
		}
	case *ast.StarExpr:
		return f.receiverKind(e.X)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return f.receiverKind(e.X)
		}
	}
	return dbCloseGuardOther
}

func (f *dbCloseGuardFlow) selectorFieldInfo(sel *ast.SelectorExpr) (dbCloseGuardFieldInfo, bool) {
	structName, ok := f.receiverStructName(sel.X)
	if !ok || structName == "" {
		return dbCloseGuardFieldInfo{}, false
	}
	fields := f.idx.structs[structName]
	if fields == nil {
		return dbCloseGuardFieldInfo{}, false
	}
	info, exists := fields[sel.Sel.Name]
	return info, exists
}

func (f *dbCloseGuardFlow) receiverStructName(expr ast.Expr) (string, bool) {
	expr = dbCloseGuardUnparen(expr)
	switch e := expr.(type) {
	case *ast.Ident:
		sym, found := f.resolve(e.Name)
		if !found || sym.kind != dbCloseGuardStruct || sym.structName == "" {
			return "", false
		}
		return sym.structName, true
	case *ast.SelectorExpr:
		if parent, ok := f.receiverStructName(e.X); ok {
			if info, exists := f.idx.structs[parent][e.Sel.Name]; exists &&
				info.kind == dbCloseGuardStruct && info.structName != "" {
				return info.structName, true
			}
		}
	case *ast.CallExpr:
		if info, found := f.calleeResultInfo(e); found && info.kind == dbCloseGuardStruct {
			return info.structName, true
		}
	case *ast.StarExpr:
		return f.receiverStructName(e.X)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return f.receiverStructName(e.X)
		}
	}
	return "", false
}

func (f *dbCloseGuardFlow) calleeResultInfo(call *ast.CallExpr) (dbCloseGuardFieldInfo, bool) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if structName, ok := f.receiverStructName(fun.X); ok && structName != "" {
			if info, exists := f.idx.methods[structName+"."+fun.Sel.Name]; exists {
				return info, true
			}
		}
	case *ast.Ident:
		if fun.Obj == nil || fun.Obj.Kind == ast.Fun {
			if info, exists := f.idx.funcs[fun.Name]; exists {
				return info, true
			}
		}
	}
	return dbCloseGuardFieldInfo{}, false
}

func (f *dbCloseGuardFlow) ownerKey(call *ast.CallExpr) (string, bool) {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if fun.Obj == nil || fun.Obj.Kind == ast.Fun {
			if _, ok := f.idx.owners[fun.Name]; ok {
				return fun.Name, true
			}
		}
	case *ast.SelectorExpr:
		if structName, ok := f.receiverStructName(fun.X); ok && structName != "" {
			key := structName + "." + fun.Sel.Name
			if _, ok := f.idx.owners[key]; ok {
				return key, true
			}
		}
	}
	return "", false
}

// ---- close detection and ownership -----------------------------------------

func (f *dbCloseGuardFlow) checkExprStmt(expr ast.Expr) {
	call, ok := dbCloseGuardUnparen(expr).(*ast.CallExpr)
	if !ok {
		return
	}
	if lit, ok := dbCloseGuardUnparen(call.Fun).(*ast.FuncLit); ok {
		for _, arg := range call.Args {
			f.walkBound(arg)
		}
		f.scanFuncLit(lit, true, false, call.Args)
		return
	}
	f.checkCall(call)
}

func (f *dbCloseGuardFlow) checkCall(call *ast.CallExpr) {
	ids := f.closeTargetIDs(call)
	if f.deferred && f.loopDepth > 0 && len(ids) > 0 {
		f.reportLoopDefer(call, ids)
	}
	for _, id := range ids {
		f.markClosed(id)
	}
	f.checkOwnership(call)
}

func (f *dbCloseGuardFlow) checkOwnership(call *ast.CallExpr) {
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
		for _, id := range dbCloseGuardSymIDs(&origin) {
			f.markTransferred(id)
		}
	}
}

// closeTargetIDs resolves rows.Close(), stmt.Close(), tx.Rollback() and
// tx.Commit() receivers to tracked resource ids.
func (f *dbCloseGuardFlow) closeTargetIDs(call *ast.CallExpr) []int {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	switch sel.Sel.Name {
	case "Close", "Rollback", "Commit":
	default:
		return nil
	}
	recv := dbCloseGuardUnparen(sel.X)
	if ident, ok := recv.(*ast.Ident); ok {
		if sym, found := f.resolve(ident.Name); found && dbCloseGuardIsResource(sym.kind) {
			// Rollback/Commit only apply to transactions; Close applies to
			// rows and statements. Avoid cross-kind false matches.
			for _, id := range dbCloseGuardSymIDs(sym) {
				if f.closeMatchesKind(sel.Sel.Name, id) {
					return dbCloseGuardSymIDs(sym)
				}
			}
		}
	}
	return nil
}

func (f *dbCloseGuardFlow) closeMatchesKind(method string, id int) bool {
	v := f.values[id]
	if v == nil {
		return true
	}
	switch method {
	case "Close":
		return v.kind == dbCloseGuardRows || v.kind == dbCloseGuardStmt
	case "Rollback", "Commit":
		return v.kind == dbCloseGuardTx
	}
	return false
}

func (f *dbCloseGuardFlow) markClosed(id int) {
	if v := f.values[id]; v != nil && v.state == dbCloseGuardOpen {
		v.state = dbCloseGuardClosed
	}
}

func (f *dbCloseGuardFlow) markTransferred(id int) {
	if v := f.values[id]; v != nil && v.state == dbCloseGuardOpen {
		v.state = dbCloseGuardTransferred
	}
}

func (f *dbCloseGuardFlow) finalizeValue(id int, reason string) {
	if f.reported[id] {
		return
	}
	v := f.values[id]
	if v == nil || v.external {
		return
	}
	if v.state == dbCloseGuardOpen {
		f.reported[id] = true
		f.addFinding(v.line, dbCloseGuardFindingKind(v.kind), dbCloseGuardLabel(v)+" "+reason)
	}
}

func dbCloseGuardLabel(v *dbCloseGuardValue) string {
	if v.name != "" {
		return dbCloseGuardKindName(v.kind) + " " + v.name
	}
	return dbCloseGuardKindName(v.kind)
}

func dbCloseGuardFindingKind(k dbCloseGuardKind) DBCloseGuardFindingKind {
	switch k {
	case dbCloseGuardTx:
		return DBCloseGuardKindTxLeak
	case dbCloseGuardStmt:
		return DBCloseGuardKindStmtLeak
	default:
		return DBCloseGuardKindRowsLeak
	}
}

func dbCloseGuardKindName(k dbCloseGuardKind) string {
	switch k {
	case dbCloseGuardRows:
		return "rows"
	case dbCloseGuardTx:
		return "transaction"
	case dbCloseGuardStmt:
		return "prepared statement"
	}
	return "SQL resource"
}

func (f *dbCloseGuardFlow) handleDefer(stmt *ast.DeferStmt) {
	if stmt.Call == nil {
		return
	}
	if lit, ok := dbCloseGuardUnparen(stmt.Call.Fun).(*ast.FuncLit); ok {
		for _, arg := range stmt.Call.Args {
			f.walkBound(arg)
		}
		f.scanFuncLit(lit, true, true, stmt.Call.Args)
		return
	}
	ids := f.closeTargetIDs(stmt.Call)
	if len(ids) > 0 {
		if f.loopDepth > 0 {
			f.reportLoopDefer(stmt.Call, ids)
		}
		for _, id := range ids {
			f.markClosed(id)
		}
		return
	}
	f.walk(stmt.Call)
}

func (f *dbCloseGuardFlow) reportLoopDefer(call *ast.CallExpr, ids []int) {
	line := f.fset.Position(call.Pos()).Line
	seen := map[int]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		v := f.values[id]
		kind := dbCloseGuardRows
		name := ""
		if v != nil {
			kind = v.kind
			name = v.name
		}
		detail := fmt.Sprintf("deferred release of %s%s inside a loop body keeps the resource alive until the enclosing function returns; close it at the end of each iteration",
			dbCloseGuardKindName(kind), dbCloseGuardNameSuffix(name))
		f.addFinding(line, DBCloseGuardKindLoopDefer, detail)
	}
}

func dbCloseGuardNameSuffix(name string) string {
	if name == "" {
		return ""
	}
	return " " + name
}

func (f *dbCloseGuardFlow) handleReturn(stmt *ast.ReturnStmt) {
	for i, res := range stmt.Results {
		f.walkBound(res)
		origin := f.originOf(res, i)
		for _, id := range dbCloseGuardSymIDs(&origin) {
			f.markTransferred(id)
		}
	}
	if len(stmt.Results) == 0 {
		for name := range f.named {
			if sym, found := f.resolve(name); found && dbCloseGuardIsResource(sym.kind) {
				for _, id := range dbCloseGuardSymIDs(sym) {
					f.markTransferred(id)
				}
			}
		}
	}
	f.reportOpenOnReturn(stmt.Pos())
}

func (f *dbCloseGuardFlow) reportOpenOnReturn(pos token.Pos) {
	if !f.executed {
		return
	}
	line := f.fset.Position(pos).Line
	for id, v := range f.values {
		if f.reported[id] || f.suppressed[id] || v.external {
			continue
		}
		if v.state != dbCloseGuardOpen {
			continue
		}
		f.reported[id] = true
		f.addFinding(line, dbCloseGuardFindingKind(v.kind), dbCloseGuardReturnDetail(v))
	}
}

func dbCloseGuardReturnDetail(v *dbCloseGuardValue) string {
	switch v.kind {
	case dbCloseGuardTx:
		return "transaction " + dbCloseGuardNameSuffix(v.name) + " is not rolled back or committed on this return path"
	case dbCloseGuardStmt:
		return "prepared statement " + dbCloseGuardNameSuffix(v.name) + " is not closed on this return path"
	case dbCloseGuardRows:
		return "rows " + dbCloseGuardNameSuffix(v.name) + " are not closed on this return path"
	}
	return "SQL resource " + dbCloseGuardNameSuffix(v.name) + " is not released on this return path"
}

// ---- function literals ------------------------------------------------------

func (f *dbCloseGuardFlow) scanFuncLit(lit *ast.FuncLit, executed, deferred bool, args []ast.Expr) {
	paramSlots := dbCloseGuardFuncParamSlots(lit.Type.Params)
	argOrigins := make([]dbCloseGuardSym, len(args))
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
		if dbCloseGuardIsResource(origin.kind) && len(origin.ids) == 0 {
			origin = f.bindOrigin(origin, f.callLine(arg), name)
		}
		argOrigins[i] = origin
	}

	child := f.freshFlow()
	child.executed = executed
	child.deferred = deferred
	child.loopDepth = f.loopDepth
	child.scopes = dbCloseGuardCloneScopes(f.scopes)
	child.values = f.cloneValues()
	child.errResponse = f.cloneErrResponse()
	child.nextID = f.nextID
	child.pushScope()
	if lit.Type != nil {
		child.registerFieldList(lit.Type.Params)
		child.registerNamedResults(lit.Type.Results)
	}
	dbCloseGuardBindClosureArgs(child, paramSlots, args, argOrigins, lastSlot)
	child.walk(lit.Body)
	child.popScope()

	for id, v := range child.values {
		if f.values[id] == nil {
			if v.state == dbCloseGuardOpen && !v.external {
				child.addFinding(v.line, dbCloseGuardFindingKind(v.kind), dbCloseGuardReturnDetail(v)+" in closure")
				child.reported[id] = true
			}
			continue
		}
		if !executed {
			continue
		}
		parent := f.values[id]
		if v.state == dbCloseGuardOpen {
			parent.state = dbCloseGuardOpen
		} else if parent.state == dbCloseGuardOpen {
			parent.state = v.state
		}
	}
	for id := range child.reported {
		f.reported[id] = true
	}
	f.nextID = child.nextID
	f.findings = append(f.findings, child.findings...)
}

func dbCloseGuardBindClosureArgs(child *dbCloseGuardFlow, slots []dbCloseGuardFuncParamSlot, args []ast.Expr, origins []dbCloseGuardSym, lastVariadic int) {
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
			sym.ids = dbCloseGuardUnionIDs(sym.ids, origin.ids)
		} else {
			sym.ids = append([]int(nil), origin.ids...)
		}
		for _, oldID := range oldIDs {
			if !dbCloseGuardIDInSlice(oldID, sym.ids) {
				delete(child.values, oldID)
			}
		}
	}
}

type dbCloseGuardFuncParamSlot struct {
	name     string
	variadic bool
}

func dbCloseGuardFuncParamSlots(fl *ast.FieldList) []dbCloseGuardFuncParamSlot {
	if fl == nil {
		return nil
	}
	var out []dbCloseGuardFuncParamSlot
	for _, field := range fl.List {
		_, variadic := field.Type.(*ast.Ellipsis)
		for _, name := range field.Names {
			out = append(out, dbCloseGuardFuncParamSlot{name: name.Name, variadic: variadic})
		}
	}
	return out
}

func dbCloseGuardIDInSlice(id int, ids []int) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

// finalizeRoot reports every still-open value owned by the root function.
func (f *dbCloseGuardFlow) finalizeRoot() {
	for id, v := range f.values {
		if f.reported[id] || v.external {
			continue
		}
		if v.state != dbCloseGuardOpen {
			continue
		}
		f.reported[id] = true
		f.addFinding(v.line, dbCloseGuardFindingKind(v.kind), "is not released on every return path")
	}
}

func (f *dbCloseGuardFlow) addFinding(line int, kind DBCloseGuardFindingKind, detail string) {
	f.findings = append(f.findings, DBCloseGuardFinding{
		File:   f.relPath,
		Line:   line,
		Kind:   kind,
		Detail: detail,
	})
}

// dbCloseGuardUnparen strips parenthesis nodes.
func dbCloseGuardUnparen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}
