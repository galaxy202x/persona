// timerguard.go enforces timer resource-lifecycle invariants across top-level
// extensions/ using Go's AST parser and a shrink-only baseline ratchet. It
// tracks three classes of risk:
//
//   - time.Tick calls, whose underlying timer can never be stopped;
//   - time.NewTicker / time.NewTimer values that are neither Stop()ped nor
//     transferred out of the function (returned, passed onward, stored into a
//     field/index/channel or a package-level variable);
//   - time.After calls inside a loop body, where every iteration allocates a
//     timer that can only be reclaimed after its duration elapses.
//
// The analyzer is deliberately syntactic and scope aware: it resolves the
// "time" package through the file's actual imports and never treats a local
// parameter or variable named "time" as the package. Function literals get an
// independent scope and an independent loop depth, so an outer for loop does
// not taint non-loop code inside a closure.
//
// It is independent of the other guards in this package; every package-level
// symbol it introduces carries the timerGuard/TimerGuard prefix.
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

// TimerGuardKindTimerTick classifies a time.Tick call. The returned channel
// cannot be closed or stopped, so the underlying timer leaks for the process
// lifetime.
const TimerGuardKindTimerTick FindingKind = "time_tick_unstoppable"

// TimerGuardKindTimerUnstopped classifies a time.NewTicker / time.NewTimer
// value that is never Stop()ped and never escapes its declaring function.
const TimerGuardKindTimerUnstopped FindingKind = "timer_without_stop_or_escape"

// TimerGuardKindTimerAfterInLoop classifies a time.After call textually inside
// a for/range body (including select branches inside that loop).
const TimerGuardKindTimerAfterInLoop FindingKind = "time_after_inside_loop"

// TimerGuardBaselineFilename is the shrink-only baseline for timer findings.
const TimerGuardBaselineFilename = "timer_leak_baseline.json"

// TimerGuardBaselinePath is the repository-relative baseline path used by git
// show when comparing against the base revision in tests.
const TimerGuardBaselinePath = "tools/httpguard/" + TimerGuardBaselineFilename

const timerGuardBaselineDescription = "Shrink-only baseline of timer resource leaks in extensions/ non-test Go code: time.Tick calls (never stoppable), time.NewTicker/time.NewTimer values that are neither Stop()ped nor transferred out, and time.After calls inside loop bodies. Counts may stay the same or decrease, never increase; files not listed allow 0. Replace time.Tick with time.NewTicker + Stop, Stop every NewTicker/NewTimer on all paths (including defer and aliases), and reuse a NewTimer with Stop/Reset instead of time.After in loops."

// timerGuardAlloc is one distinct NewTicker/NewTimer allocation.
type timerGuardAlloc struct {
	id      int
	kind    string // "ticker" or "timer"
	line    int
	stopped bool
	escaped bool
}

// timerGuardBinding is the lexical binding of a local name to the timer
// allocation ids currently reachable through it. Aliases share ids. The
// stopped/escaped flags are binding level so a Stop or transfer textually
// before a later reassignment still applies to the allocations bound to the
// name afterwards (conservative "stopped on some path" semantics).
// timerGuardBinding is the lexical binding of a local name to the timer
// allocation ids currently reachable through it. Aliases share ids.
//
// stopped/escaped describe a direct Stop/transfer of the value at this point
// in the current straight-line path; they are reset when the name is
// reassigned because a direct call applies only to the value present then.
// closureStopped/closureEscaped describe a stop/transfer inside a captured
// function literal, which reads the variable at invocation/return time and so
// still applies to a later reassigned value.
type timerGuardBinding struct {
	timers         []int
	slots          map[string][]int // composite host field/index path -> owned timer ids
	group          int              // shared host alias group id; 0 = not a tracked host
	ownerDepth     int              // closure nesting depth of the scope declaring this name
	stopped        bool
	escaped        bool
	closureStopped bool
	closureEscaped bool
}

// timerGuardBindingState is an immutable snapshot used to isolate mutually
// exclusive branches and union their results afterwards.
type timerGuardBindingState struct {
	timers         []int
	slots          map[string][]int
	group          int
	ownerDepth     int
	stopped        bool
	escaped        bool
	closureStopped bool
	closureEscaped bool
}

func (b *timerGuardBinding) timerGuardState() timerGuardBindingState {
	return timerGuardBindingState{
		timers:         append([]int(nil), b.timers...),
		slots:          timerGuardCopySlots(b.slots),
		group:          b.group,
		ownerDepth:     b.ownerDepth,
		stopped:        b.stopped,
		escaped:        b.escaped,
		closureStopped: b.closureStopped,
		closureEscaped: b.closureEscaped,
	}
}

func (b *timerGuardBinding) timerGuardRestore(st timerGuardBindingState) {
	b.timers = append([]int(nil), st.timers...)
	// Preserve the nil-vs-empty sentinel: nil marks an untracked external host
	// (parameter/receiver/package variable) while an empty non-nil map marks a
	// tracked local composite literal.
	b.slots = timerGuardCopySlots(st.slots)
	b.group = st.group
	b.ownerDepth = st.ownerDepth
	b.stopped = st.stopped
	b.escaped = st.escaped
	b.closureStopped = st.closureStopped
	b.closureEscaped = st.closureEscaped
}

// timerGuardLocalType records a local type declaration at its source position.
// The position lets alias chains resolve at the declaration site, so a later
// same-named type cannot retroactively change an earlier alias.
type timerGuardLocalType struct {
	expr ast.Expr
	pos  token.Pos
}

// timerGuardScope is one lexical scope (function, block, if/for/switch/select
// clause). A nil parent is the function scope.
type timerGuardScope struct {
	parent       *timerGuardScope
	vars         map[string]*timerGuardBinding
	types        map[string]timerGuardLocalType // local TypeSpecs shadow package names
	closureDepth int                            // nesting depth of the function literal owning this scope (0 = ordinary function)
}

func timerGuardNewScope(parent *timerGuardScope) *timerGuardScope {
	depth := 0
	if parent != nil {
		depth = parent.closureDepth
	}
	return &timerGuardScope{
		parent:       parent,
		vars:         map[string]*timerGuardBinding{},
		types:        map[string]timerGuardLocalType{},
		closureDepth: depth,
	}
}

func (s *timerGuardScope) lookup(name string) *timerGuardBinding {
	for sc := s; sc != nil; sc = sc.parent {
		if b, ok := sc.vars[name]; ok {
			return b
		}
	}
	return nil
}

// lookupType walks local scopes for a type declaration visible before
// beforePos (NoPos matches any). It returns the declaration, its owning scope
// and its position so alias chains resolve at their declaration site.
func (s *timerGuardScope) lookupType(name string, beforePos token.Pos) (timerGuardLocalType, *timerGuardScope, bool) {
	for sc := s; sc != nil; sc = sc.parent {
		if lt, ok := sc.types[name]; ok && (beforePos == token.NoPos || lt.pos < beforePos) {
			return lt, sc, true
		}
	}
	return timerGuardLocalType{}, nil, false
}

func (s *timerGuardScope) declareType(name string, typ ast.Expr, pos token.Pos) {
	s.types[name] = timerGuardLocalType{expr: typ, pos: pos}
}

func (s *timerGuardScope) declare(name string) *timerGuardBinding {
	b := &timerGuardBinding{ownerDepth: s.closureDepth}
	s.vars[name] = b
	return b
}

// timerGuardAnalyzer holds per-file state.
type timerGuardAnalyzer struct {
	fset      *token.FileSet
	relPath   string
	aliases   map[string]bool // names bound to stdlib "time" by import
	dotImport bool
	pkgDecls  map[string]bool // package-level names (shadow dot imports)

	allocs    map[*ast.CallExpr]int
	allocList []*timerGuardAlloc
	nextID    int

	// hostGroups ties pointer/value aliases of one composite host so field
	// writes and escapes through any alias are seen by every alias.
	nextHostGroup int
	hostGroups    map[int][]*timerGuardBinding

	// typeDefs maps locally declared named types to their underlying type
	// expression, so named slice/map/pointer composite literals are recognized
	// as reference hosts. pkgTypes covers sibling files in the same package.
	typeDefs map[string]ast.Expr
	pkgTypes map[string]ast.Expr

	// closureDepth is >0 while walking a function-literal body, so stops and
	// escapes inside it are attributed to captured-variable closure semantics.
	closureDepth int

	findings []Finding
}

func timerGuardNewAnalyzer(fset *token.FileSet, relPath string, file *ast.File) *timerGuardAnalyzer {
	a := &timerGuardAnalyzer{
		fset:       fset,
		relPath:    relPath,
		aliases:    map[string]bool{},
		pkgDecls:   map[string]bool{},
		allocs:     map[*ast.CallExpr]int{},
		hostGroups: map[int][]*timerGuardBinding{},
		typeDefs:   map[string]ast.Expr{},
	}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath != "time" {
			continue
		}
		if spec.Name == nil {
			a.aliases["time"] = true
			continue
		}
		switch spec.Name.Name {
		case "_":
		case ".":
			a.dotImport = true
		default:
			a.aliases[spec.Name.Name] = true
		}
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			a.pkgDecls[d.Name.Name] = true
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch sp := spec.(type) {
				case *ast.ValueSpec:
					for _, name := range sp.Names {
						a.pkgDecls[name.Name] = true
					}
				case *ast.TypeSpec:
					a.typeDefs[sp.Name.Name] = sp.Type
				}
			}
		}
	}
	return a
}

// ScanTimerGuardFile parses a single Go source buffer and returns every timer
// lifecycle finding it contains.
func ScanTimerGuardFile(relPath string, src []byte) ([]Finding, error) {
	return scanTimerGuardFile(relPath, src, nil)
}

// scanTimerGuardFile parses one file. pkgTypes optionally supplies type
// declarations from sibling files of the same package for named-type
// resolution; nil restricts resolution to types declared in this file.
func scanTimerGuardFile(relPath string, src []byte, pkgTypes map[string]ast.Expr) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	if !timerGuardFileUsesTime(file) {
		return nil, nil
	}
	a := timerGuardNewAnalyzer(fset, relPath, file)
	a.pkgTypes = pkgTypes
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		a.walkFunc(fd)
	}
	return a.timerGuardFindings(), nil
}

// timerGuardPackageTypes parses the non-test Go files in dir and returns the
// merged named-type declarations for same-package resolution.
func timerGuardPackageTypes(dir string) map[string]ast.Expr {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	types := map[string]ast.Expr{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil || file.Name == nil {
			continue
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name != nil {
					if _, exists := types[ts.Name.Name]; !exists {
						types[ts.Name.Name] = ts.Type
					}
				}
			}
		}
	}
	if len(types) == 0 {
		return nil
	}
	return types
}

// timerGuardFileUsesTime reports whether the file imports the standard "time"
// package at all. Without it there is nothing this guard can attribute.
func timerGuardFileUsesTime(file *ast.File) bool {
	for _, spec := range file.Imports {
		if p, err := strconv.Unquote(spec.Path.Value); err == nil && p == "time" {
			return true
		}
	}
	return false
}

// ScanTimerGuardExtensionsDir walks extensions/ and scans every non-test Go
// file outside testdata/, mirroring ScanExtensionsDir's traversal rules.
func ScanTimerGuardExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	var findings []Finding
	checked := 0
	pkgCache := map[string]map[string]ast.Expr{}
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
		dir := filepath.Dir(p)
		pkgTypes, ok := pkgCache[dir]
		if !ok {
			pkgTypes = timerGuardPackageTypes(dir)
			pkgCache[dir] = pkgTypes
		}
		fileFindings, err := scanTimerGuardFile(rel, src, pkgTypes)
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

// TimerGuardFindRepoRoot walks upward from the current working directory until
// it finds the repository root (the directory containing both extensions/ and
// tools/httpguard/). os.Getwd keeps this working under -trimpath and regardless
// of the directory the test binary was launched from.
func TimerGuardFindRepoRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	dir := wd
	for {
		if timerGuardIsDir(filepath.Join(dir, "extensions")) &&
			timerGuardIsDir(filepath.Join(dir, "tools", "httpguard")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return wd
		}
		dir = parent
	}
}

func timerGuardIsDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// EvaluateTimerGuardBaseline compares scanned findings against the baseline.
// Every over-baseline file is blocking; a file improved below its baseline is
// also blocking until the baseline is tightened so allowance cannot become
// slack.
func EvaluateTimerGuardBaseline(findings []Finding, baseline map[string]int) []string {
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
				"%s: found %d timer leak finding(s), baseline allows %d (%s); stop every NewTicker/NewTimer, avoid time.Tick, and replace time.After in loops with a reusable timer",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_TIMERGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, TimerGuardBaselineFilename,
			))
		}
	}
	return problems
}

func (a *timerGuardAnalyzer) position(n ast.Node) int {
	return a.fset.Position(n.Pos()).Line
}

// timeCallName resolves the name of a time package call under the current
// lexical scope. It returns ok=false when the root identifier is a local
// shadow (parameter, local, range variable, etc.) rather than the import.
func (a *timerGuardAnalyzer) timeCallName(fun ast.Expr, scope *timerGuardScope) (string, bool) {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		root, ok := f.X.(*ast.Ident)
		if !ok {
			return "", false
		}
		if scope.lookup(root.Name) != nil {
			return "", false
		}
		if !a.aliases[root.Name] {
			return "", false
		}
		return f.Sel.Name, true
	case *ast.Ident:
		if !a.dotImport || scope.lookup(f.Name) != nil || a.pkgDecls[f.Name] {
			return "", false
		}
		switch f.Name {
		case "After", "NewTicker", "NewTimer", "Tick":
			return f.Name, true
		}
	}
	return "", false
}

func (a *timerGuardAnalyzer) walkFunc(fd *ast.FuncDecl) {
	scope := timerGuardNewScope(nil)
	if fd.Recv != nil {
		for _, field := range fd.Recv.List {
			for _, name := range field.Names {
				scope.declare(name.Name)
			}
		}
	}
	if fd.Type.Params != nil {
		for _, field := range fd.Type.Params.List {
			for _, name := range field.Names {
				scope.declare(name.Name)
			}
		}
	}
	if fd.Type.Results != nil {
		for _, field := range fd.Type.Results.List {
			for _, name := range field.Names {
				scope.declare(name.Name)
			}
		}
	}
	a.walkBlock(fd.Body, scope, 0)
}

func (a *timerGuardAnalyzer) walkBlock(block *ast.BlockStmt, parent *timerGuardScope, loopDepth int) {
	if block == nil {
		return
	}
	scope := timerGuardNewScope(parent)
	for _, stmt := range block.List {
		a.walkStmt(stmt, scope, loopDepth)
	}
}

func (a *timerGuardAnalyzer) walkStmt(stmt ast.Stmt, scope *timerGuardScope, loopDepth int) {
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		a.walkBlock(s, scope, loopDepth)

	case *ast.EmptyStmt:

	case *ast.LabeledStmt:
		a.walkStmt(s.Stmt, scope, loopDepth)

	case *ast.ExprStmt:
		a.walkExpr(s.X, scope, loopDepth)

	case *ast.SendStmt:
		a.walkExpr(s.Chan, scope, loopDepth)
		a.markValueEscaped(s.Value, scope)
		a.walkExpr(s.Value, scope, loopDepth)

	case *ast.IncDecStmt:
		a.walkExpr(s.X, scope, loopDepth)

	case *ast.AssignStmt:
		a.walkAssign(s, scope, loopDepth)

	case *ast.DeclStmt:
		if gen, ok := s.Decl.(*ast.GenDecl); ok {
			a.walkGenDecl(gen, scope, loopDepth)
		}

	case *ast.ReturnStmt:
		for _, r := range s.Results {
			a.markValueEscaped(r, scope)
			a.walkExpr(r, scope, loopDepth)
		}

	case *ast.GoStmt:
		a.walkExpr(s.Call, scope, loopDepth)

	case *ast.DeferStmt:
		a.walkExpr(s.Call, scope, loopDepth)

	case *ast.BranchStmt:

	case *ast.IfStmt:
		child := timerGuardNewScope(scope)
		if s.Init != nil {
			a.walkStmt(s.Init, child, loopDepth)
		}
		if s.Cond != nil {
			a.walkExpr(s.Cond, child, loopDepth)
		}
		// Then and else are mutually exclusive: each starts from the state
		// after init/cond, and their resulting timer sets are unioned so a
		// branch assignment is not wiped by the other branch.
		snap := a.snapshotVisible(child)
		groupSnap := a.snapshotGroups()
		var branches []map[*timerGuardBinding]timerGuardBindingState

		a.restoreSnapshot(snap)
		a.restoreGroups(groupSnap)
		a.walkBlock(s.Body, child, loopDepth)
		branches = append(branches, a.collectSnapshot(child, snap))

		if s.Else != nil {
			a.restoreSnapshot(snap)
			a.restoreGroups(groupSnap)
			switch elseStmt := s.Else.(type) {
			case *ast.BlockStmt:
				a.walkBlock(elseStmt, child, loopDepth)
			case *ast.IfStmt:
				a.walkStmt(elseStmt, child, loopDepth)
			}
			branches = append(branches, a.collectSnapshot(child, snap))
		} else {
			// No else: the condition-false path leaves the pre-branch state.
			branches = append(branches, snap)
		}
		a.mergeBranches(snap, branches)
		a.restoreGroups(groupSnap)
		for b := range snap {
			a.ensureGroupMember(b)
		}

	case *ast.ForStmt:
		child := timerGuardNewScope(scope)
		if s.Init != nil {
			a.walkStmt(s.Init, child, loopDepth)
		}
		if s.Cond != nil {
			a.walkExpr(s.Cond, child, loopDepth)
		}
		a.walkBlock(s.Body, child, loopDepth+1)
		if s.Post != nil {
			a.walkStmt(s.Post, child, loopDepth+1)
		}

	case *ast.RangeStmt:
		child := timerGuardNewScope(scope)
		if s.Key != nil {
			if id, ok := s.Key.(*ast.Ident); ok && id.Name != "_" {
				child.declare(id.Name)
			}
		}
		if s.Value != nil {
			if id, ok := s.Value.(*ast.Ident); ok && id.Name != "_" {
				child.declare(id.Name)
			}
		}
		a.walkExpr(s.X, child, loopDepth)
		a.walkBlock(s.Body, child, loopDepth+1)

	case *ast.SwitchStmt:
		child := timerGuardNewScope(scope)
		if s.Init != nil {
			a.walkStmt(s.Init, child, loopDepth)
		}
		if s.Tag != nil {
			a.walkExpr(s.Tag, child, loopDepth)
		}
		a.walkCaseClauses(s.Body, child, loopDepth)

	case *ast.TypeSwitchStmt:
		child := timerGuardNewScope(scope)
		if s.Init != nil {
			a.walkStmt(s.Init, child, loopDepth)
		}
		if s.Assign != nil {
			a.walkStmt(s.Assign, child, loopDepth)
		}
		a.walkCaseClauses(s.Body, child, loopDepth)

	case *ast.SelectStmt:
		if s.Body != nil {
			// Select cases are mutually exclusive: isolate each from the
			// pre-select state and union their timer sets afterwards.
			snap := a.snapshotVisible(scope)
			groupSnap := a.snapshotGroups()
			var branches []map[*timerGuardBinding]timerGuardBindingState
			hasDefault := false
			for _, comm := range s.Body.List {
				clause, ok := comm.(*ast.CommClause)
				if !ok {
					continue
				}
				if clause.Comm == nil {
					hasDefault = true
				}
				a.restoreSnapshot(snap)
				a.restoreGroups(groupSnap)
				child := timerGuardNewScope(scope)
				if clause.Comm != nil {
					a.walkStmt(clause.Comm, child, loopDepth)
				}
				a.walkBlockList(clause.Body, child, loopDepth)
				branches = append(branches, a.collectSnapshot(child, snap))
			}
			if !hasDefault {
				// No default: a select with no ready case retains state.
				branches = append(branches, snap)
			}
			a.mergeBranches(snap, branches)
			a.restoreGroups(groupSnap)
			for b := range snap {
				a.ensureGroupMember(b)
			}
		}
	}
}

func (a *timerGuardAnalyzer) walkBlockList(list []ast.Stmt, scope *timerGuardScope, loopDepth int) {
	for _, stmt := range list {
		a.walkStmt(stmt, scope, loopDepth)
	}
}

func (a *timerGuardAnalyzer) walkCaseClauses(body *ast.BlockStmt, parent *timerGuardScope, loopDepth int) {
	if body == nil {
		return
	}
	// Cases are mutually exclusive: isolate each from the pre-switch state and
	// union the results back afterwards.
	snap := a.snapshotVisible(parent)
	groupSnap := a.snapshotGroups()
	var branches []map[*timerGuardBinding]timerGuardBindingState
	hasDefault := false
	for _, stmt := range body.List {
		clause, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		if clause.List == nil {
			hasDefault = true
		}
		a.restoreSnapshot(snap)
		a.restoreGroups(groupSnap)
		scope := timerGuardNewScope(parent)
		for _, expr := range clause.List {
			a.walkExpr(expr, scope, loopDepth)
		}
		a.walkBlockList(clause.Body, scope, loopDepth)
		branches = append(branches, a.collectSnapshot(scope, snap))
	}
	if !hasDefault {
		// No default: the no-match path retains the pre-switch state.
		branches = append(branches, snap)
	}
	a.mergeBranches(snap, branches)
	a.restoreGroups(groupSnap)
	for b := range snap {
		a.ensureGroupMember(b)
	}
}

func (a *timerGuardAnalyzer) walkGenDecl(gen *ast.GenDecl, scope *timerGuardScope, loopDepth int) {
	for _, spec := range gen.Specs {
		if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name != nil {
			// Record local type shadowing in the current lexical scope.
			scope.declareType(ts.Name.Name, ts.Type, ts.Pos())
			continue
		}
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		// Fully traverse initializers at the current loop depth so time.Tick,
		// in-loop time.After and nested constructors are all observed. This runs
		// before the names are declared, matching the initializer scope.
		for _, value := range vs.Values {
			a.walkExpr(value, scope, loopDepth)
		}
		for i, name := range vs.Names {
			if name.Name == "_" {
				continue
			}
			binding := scope.declare(name.Name)
			if i < len(vs.Values) {
				a.bindValue(vs.Values[i], binding, scope)
			}
		}
	}
}

// applyRHS installs an RHS host shape on a target binding, joining an alias
// group when the RHS is an alias or creating one for a fresh composite host.
func (a *timerGuardAnalyzer) applyRHS(b *timerGuardBinding, st timerGuardRHSState) {
	b.slots = timerGuardCopySlots(st.slots)
	if st.group != 0 {
		a.joinHostGroup(b, st.group)
	} else if b.slots != nil && st.hostRef {
		// Only reference-typed hosts (pointer, slice, map) share identity; a
		// bare value struct/array copy keeps an independent slot map.
		a.newHostGroup(b)
	} else {
		b.group = 0
	}
}

// bindValue associates a freshly declared name (including var declarations)
// with the timer ids and host shape of its initializer.
func (a *timerGuardAnalyzer) bindValue(expr ast.Expr, binding *timerGuardBinding, scope *timerGuardScope) {
	st := a.timerGuardRHSState(expr, scope)
	a.applyRHS(binding, st)
	for _, id := range st.ids {
		a.bindAlloc(binding, id)
	}
}

// timerIDsInExpr returns every timer allocation id reachable as the value of
// expr: a constructor call, a timer-holding local identifier, or timers nested
// inside a composite literal (struct field, slice or map element). Parentheses
// and address/dereference wrappers are followed.
func (a *timerGuardAnalyzer) timerIDsInExpr(expr ast.Expr, scope *timerGuardScope) []int {
	seen := map[int]bool{}
	var ids []int
	add := func(id int) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	// The root expression itself may be a bare constructor or an alias ident.
	switch root := timerGuardUnwrap(expr).(type) {
	case *ast.CallExpr:
		if id, ok := a.timerAllocID(root, scope); ok {
			add(id)
		}
	case *ast.Ident:
		if b := scope.lookup(root.Name); b != nil {
			for _, id := range b.timers {
				add(id)
			}
		}
	}
	// Plus timers nested inside a composite literal's slots.
	for _, slot := range a.timerSlotMap(expr, "", scope) {
		for _, id := range slot {
			add(id)
		}
	}
	return ids
}

// timerSlotMap maps each composite-literal field/index path to the timer ids
// nested at that slot. It returns nil when expr contains no composite literal,
// and an empty non-nil map for a composite literal without timers (so the host
// is still tracked for later slot writes).
func (a *timerGuardAnalyzer) timerSlotMap(expr ast.Expr, prefix string, scope *timerGuardScope) map[string][]int {
	var slots map[string][]int
	var walk func(e ast.Expr, path string)
	walk = func(e ast.Expr, path string) {
		switch x := timerGuardUnwrap(e).(type) {
		case *ast.CompositeLit:
			if slots == nil {
				slots = map[string][]int{}
			}
			isMap := false
			if _, ok := x.Type.(*ast.MapType); ok {
				isMap = true
			}
			for idx, elt := range x.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					key := timerGuardSlotKey(kv.Key, isMap)
					walk(kv.Value, timerGuardJoinPath(path, key))
				} else {
					walk(elt, fmt.Sprintf("%s[%d]", path, idx))
				}
			}
		case *ast.Ident:
			if path == "" {
				return
			}
			if b := scope.lookup(x.Name); b != nil {
				if ids := timerGuardUniqueIDs(b.timers); len(ids) > 0 {
					slots[path] = append(slots[path], ids...)
				}
			}
		case *ast.CallExpr:
			if path == "" {
				return
			}
			if id, ok := a.timerAllocID(x, scope); ok {
				slots[path] = append(slots[path], id)
			}
		}
	}
	walk(expr, prefix)
	return slots
}

func timerGuardJoinPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	if strings.HasPrefix(key, "[") {
		return prefix + key
	}
	return prefix + "." + key
}

// timerGuardSlotKey renders a composite-literal key: struct fields are bare
// names, map keys are bracketed expressions matching index-assignment paths.
func timerGuardSlotKey(key ast.Expr, isMap bool) string {
	if id, ok := key.(*ast.Ident); ok && !isMap {
		return id.Name
	}
	return "[" + timerGuardIndexText(key) + "]"
}

// timerGuardIndexText renders an index expression for path matching. Literals
// keep their source text (including quotes); identifiers use the name; other
// expressions fall back to a position-unique token.
func timerGuardIndexText(e ast.Expr) string {
	switch k := e.(type) {
	case *ast.BasicLit:
		return k.Value
	case *ast.Ident:
		return k.Name
	}
	return fmt.Sprintf("@%d", e.Pos())
}

// timerGuardRootPath resolves an LHS selector/index expression to its root
// identifier and a field/index path, e.g. h.timer -> (h, timer),
// h.a[0] -> (h, a[0]).
func timerGuardRootPath(lhs ast.Expr) (root string, path string, ok bool) {
	switch l := lhs.(type) {
	case *ast.Ident:
		return l.Name, "", true
	case *ast.SelectorExpr:
		switch x := l.X.(type) {
		case *ast.Ident:
			return x.Name, l.Sel.Name, true
		default:
			if r, base, good := timerGuardRootPath(x); good {
				return r, timerGuardJoinPath(base, l.Sel.Name), true
			}
		}
	case *ast.IndexExpr:
		if r, base, good := timerGuardRootPath(l.X); good {
			return r, base + "[" + timerGuardIndexText(l.Index) + "]", true
		}
	case *ast.IndexListExpr:
		if r, base, good := timerGuardRootPath(l.X); good {
			p := base
			for _, idx := range l.Indices {
				p += "[" + timerGuardIndexText(idx) + "]"
			}
			return r, p, true
		}
	}
	return "", "", false
}

// timerGuardRHSState is the pre-assignment snapshot of one RHS value: its
// flat timer ids and, for a composite/alias host, its relative slot map.
type timerGuardRHSState struct {
	ids     []int
	slots   map[string][]int
	group   int
	hostRef bool // the host is reference-typed (pointer/slice/map), so aliases share it
}

// timerGuardRHSState captures ids and slots of an RHS expression before any
// LHS is updated. An identifier copies the referenced host's slots so aliases
// (h2 := h1) and swaps (h1, h2 = h2, h1) preserve field ownership.
func (a *timerGuardAnalyzer) timerGuardRHSState(expr ast.Expr, scope *timerGuardScope) timerGuardRHSState {
	st := timerGuardRHSState{ids: a.timerIDsInExpr(expr, scope)}
	var slots map[string][]int
	group := 0
	hostRef := false
	// Peel parentheses and &/* operators while tracking pointer depth so
	// (&H{}) and *(&H{}) resolve to the underlying composite literal.
	core, ptrDepth := timerGuardPeelHost(expr)
	if lit, ok := core.(*ast.CompositeLit); ok && ptrDepth >= 0 {
		slots = a.timerSlotMap(expr, "", scope)
		if ptrDepth > 0 {
			hostRef = true
		} else {
			hostRef = a.timerGuardTypeIsReference(lit.Type, scope, lit.Pos(), map[string]bool{})
		}
	} else if id, ok := timerGuardUnwrap(expr).(*ast.Ident); ok {
		// Copy the nil-versus-empty sentinel too: an empty local composite
		// host has a non-nil zero-length map and must stay tracked through an
		// alias, whereas an external host keeps a nil map and escapes.
		if b := scope.lookup(id.Name); b != nil {
			if b.slots != nil {
				slots = timerGuardCopySlots(b.slots)
			}
			group = b.group
			hostRef = group != 0
		}
	}
	st.slots = timerGuardCopySlots(slots)
	st.group = group
	st.hostRef = hostRef
	return st
}

// timerGuardPeelHost strips parentheses and "&"/"*" operators from a host
// expression, returning the underlying expression and the net pointer depth
// (& adds one, * subtracts one). Other unary operators stop the peel.
func timerGuardPeelHost(expr ast.Expr) (ast.Expr, int) {
	cur := expr
	depth := 0
	for {
		switch e := cur.(type) {
		case *ast.ParenExpr:
			cur = e.X
		case *ast.UnaryExpr:
			switch e.Op {
			case token.AND:
				depth++
				cur = e.X
			case token.MUL:
				depth--
				cur = e.X
			default:
				return cur, depth
			}
		case *ast.StarExpr:
			// Dereference in expression position (also represented by StarExpr).
			depth--
			cur = e.X
		default:
			return cur, depth
		}
	}
}

// timerGuardTypeIsReference reports whether a composite literal type is
// reference-typed (slice, map or pointer). Named types are resolved through
// local/package aliases and definition chains. Local aliases are resolved at
// their declaration site (declaration scope and position), so a later or inner
// same-named type cannot retroactively change them. Once a name resolves at
// package level, recursive resolution drops the local scope. A struct or fixed
// array returns false.
func (a *timerGuardAnalyzer) timerGuardTypeIsReference(t ast.Expr, scope *timerGuardScope, beforePos token.Pos, seen map[string]bool) bool {
	switch typ := timerGuardUnparen(t).(type) {
	case *ast.MapType:
		return true
	case *ast.ArrayType:
		return typ.Len == nil // slice (no length) vs fixed array
	case *ast.StarExpr:
		return true
	case *ast.Ident:
		name := typ.Name
		if seen[name] {
			return false
		}
		seen[name] = true
		if lt, declScope, ok := scope.lookupType(name, beforePos); ok {
			return a.timerGuardTypeIsReference(lt.expr, declScope, lt.pos, seen)
		}
		if def := a.typeDefs[name]; def != nil {
			return a.timerGuardTypeIsReference(def, nil, token.NoPos, seen)
		}
		if def := a.pkgTypes[name]; def != nil {
			return a.timerGuardTypeIsReference(def, nil, token.NoPos, seen)
		}
		return false // external or unknown named type: conservative value copy
	default:
		return false
	}
}

// timerGuardUnparen strips only parentheses, preserving an outer "&" so the
// address-of detection can still see it.
func timerGuardUnparen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

// newHostGroup assigns a fresh alias-group id to a tracked composite host.
func (a *timerGuardAnalyzer) newHostGroup(b *timerGuardBinding) int {
	a.nextHostGroup++
	id := a.nextHostGroup
	b.group = id
	a.hostGroups[id] = []*timerGuardBinding{b}
	return id
}

// joinHostGroup links an alias binding to the referenced host group.
func (a *timerGuardAnalyzer) joinHostGroup(b *timerGuardBinding, id int) {
	if id == 0 {
		b.group = 0
		return
	}
	b.group = id
	for _, m := range a.hostGroups[id] {
		if m == b {
			return
		}
	}
	a.hostGroups[id] = append(a.hostGroups[id], b)
}

// syncHostGroup propagates the host's current slots and timer set to every
// live alias in the same group, so a field write through one pointer alias is
// visible through the others (including the variable later returned).
func (a *timerGuardAnalyzer) syncHostGroup(src *timerGuardBinding) {
	id := src.group
	if id == 0 {
		return
	}
	for _, member := range a.hostGroups[id] {
		if member == nil || member.group != id {
			continue
		}
		member.slots = timerGuardCopySlots(src.slots)
		member.timers = append([]int(nil), src.timers...)
	}
}

// propagateGroupState applies an existing stop/escape state on any live group
// alias to timers newly written into a shared slot. A closure or earlier
// transfer covers the value present when it runs, including later writes.
func (a *timerGuardAnalyzer) propagateGroupState(b *timerGuardBinding, ids []int) {
	if len(ids) == 0 {
		return
	}
	escaped := b.escaped || b.closureEscaped
	stopped := b.stopped || b.closureStopped
	if b.group != 0 {
		for _, m := range a.hostGroups[b.group] {
			if m == nil || m.group != b.group {
				continue
			}
			escaped = escaped || m.escaped || m.closureEscaped
			stopped = stopped || m.stopped || m.closureStopped
		}
	}
	if escaped {
		for _, id := range ids {
			a.markAllocEscaped(id)
		}
	}
	if stopped {
		for _, id := range ids {
			a.markAllocStopped(id)
		}
	}
}

// groupTimerIDs unions timer ids currently reachable through any live alias.
func (a *timerGuardAnalyzer) groupTimerIDs(b *timerGuardBinding) []int {
	seen := map[int]bool{}
	var ids []int
	add := func(xs []int) {
		for _, id := range xs {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	add(b.timers)
	if b.group != 0 {
		for _, member := range a.hostGroups[b.group] {
			if member != nil && member.group == b.group {
				add(member.timers)
			}
		}
	}
	return ids
}

func timerGuardCopySlots(in map[string][]int) map[string][]int {
	if in == nil {
		return nil
	}
	out := make(map[string][]int, len(in))
	for k, ids := range in {
		out[k] = append([]int(nil), ids...)
	}
	return out
}

func timerGuardUniqueIDs(ids []int) []int {
	seen := map[int]bool{}
	out := []int{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// timerGuardSlotUnion returns the set of ids currently held by every slot.
func timerGuardSlotUnion(slots map[string][]int) map[int]bool {
	set := map[int]bool{}
	for _, ids := range slots {
		for _, id := range ids {
			set[id] = true
		}
	}
	return set
}

// timerGuardRecomputeTimers rebuilds the aggregate timer set from the current
// slots plus any flat (non-slot) ids. oldSlotUnion is the union of slots before
// the caller changed one path, so ids detached by an overwrite are dropped.
func timerGuardRecomputeTimers(b *timerGuardBinding, oldSlotUnion map[int]bool) {
	newSlotUnion := timerGuardSlotUnion(b.slots)
	agg := map[int]bool{}
	for _, id := range b.timers {
		if !oldSlotUnion[id] {
			agg[id] = true // flat/alias id not owned by any slot
		}
	}
	for id := range newSlotUnion {
		agg[id] = true
	}
	b.timers = make([]int, 0, len(agg))
	for id := range agg {
		b.timers = append(b.timers, id)
	}
	sort.Ints(b.timers)
}

// assignHostSlot writes an RHS into a tracked composite-host field/index. It
// removes the targeted slot together with any nested child slots (for example
// overwriting h.sub also drops h.sub.timer), then mounts the RHS nested slots
// under the target path. Sibling slots are preserved. Untracked/parameter/
// package hosts are treated as an ownership transfer out of the function.
func (a *timerGuardAnalyzer) assignHostSlot(lhs ast.Expr, st timerGuardRHSState, scope *timerGuardScope) {
	root, path, ok := timerGuardRootPath(lhs)
	if !ok {
		for _, id := range st.ids {
			a.markAllocEscaped(id)
		}
		return
	}
	b := scope.lookup(root)
	if b == nil || b.slots == nil {
		for _, id := range st.ids {
			a.markAllocEscaped(id)
		}
		return
	}
	oldSlotUnion := timerGuardSlotUnion(b.slots)
	for slotPath := range b.slots {
		if slotPath == path ||
			strings.HasPrefix(slotPath, path+".") ||
			strings.HasPrefix(slotPath, path+"[") {
			delete(b.slots, slotPath)
		}
	}
	if len(st.slots) > 0 {
		for relPath, ids := range st.slots {
			mounted := timerGuardJoinPath(path, relPath)
			b.slots[mounted] = timerGuardUniqueIDs(append(b.slots[mounted], ids...))
		}
	} else if len(st.ids) > 0 {
		b.slots[path] = timerGuardUniqueIDs(st.ids)
	}
	timerGuardRecomputeTimers(b, oldSlotUnion)
	// Newly written timers inherit stop/escape state already held by an alias.
	a.propagateGroupState(b, st.ids)
	// Keep every pointer alias of the same host in sync with this write.
	a.syncHostGroup(b)
}

// bindAlloc links an allocation id to a binding and propagates any state the
// binding already acquired (Stop/transfer before the allocation was bound).
func (a *timerGuardAnalyzer) bindAlloc(binding *timerGuardBinding, id int) {
	for _, existing := range binding.timers {
		if existing == id {
			return
		}
	}
	binding.timers = append(binding.timers, id)
	if binding.stopped || binding.closureStopped {
		a.markAllocStopped(id)
	}
	if binding.escaped || binding.closureEscaped {
		a.markAllocEscaped(id)
	}
}

func (a *timerGuardAnalyzer) stopBinding(b *timerGuardBinding) {
	b.stopped = true
	for _, id := range b.timers {
		a.markAllocStopped(id)
	}
}

// closureStopBinding records that a captured closure stops the variable's
// current and future values when the closure runs.
func (a *timerGuardAnalyzer) closureStopBinding(b *timerGuardBinding) {
	b.closureStopped = true
	for _, id := range b.timers {
		a.markAllocStopped(id)
	}
}

func (a *timerGuardAnalyzer) escapeBinding(b *timerGuardBinding) {
	if b.ownerDepth < a.closureDepth {
		b.closureEscaped = true
	} else {
		b.escaped = true
	}
	// Escape through any alias of the shared host exempts every timer
	// currently reachable through the alias group.
	for _, id := range a.groupTimerIDs(b) {
		a.markAllocEscaped(id)
	}
}

// snapshotVisible captures the state of every binding reachable from scope.
func (a *timerGuardAnalyzer) snapshotVisible(scope *timerGuardScope) map[*timerGuardBinding]timerGuardBindingState {
	snap := map[*timerGuardBinding]timerGuardBindingState{}
	for s := scope; s != nil; s = s.parent {
		for _, b := range s.vars {
			if _, ok := snap[b]; !ok {
				snap[b] = b.timerGuardState()
			}
		}
	}
	return snap
}

func (a *timerGuardAnalyzer) restoreSnapshot(snap map[*timerGuardBinding]timerGuardBindingState) {
	for b, st := range snap {
		b.timerGuardRestore(st)
	}
}

// collectSnapshot returns the current state of the bindings in snap after
// walking one branch.
func (a *timerGuardAnalyzer) collectSnapshot(scope *timerGuardScope, snap map[*timerGuardBinding]timerGuardBindingState) map[*timerGuardBinding]timerGuardBindingState {
	out := map[*timerGuardBinding]timerGuardBindingState{}
	for s := scope; s != nil; s = s.parent {
		for _, b := range s.vars {
			if _, ok := snap[b]; ok {
				out[b] = b.timerGuardState()
			}
		}
	}
	return out
}

// snapshotGroups copies alias-group membership so a branch-local alias cannot
// leak into the registry used by a mutually exclusive branch.
func (a *timerGuardAnalyzer) snapshotGroups() map[int][]*timerGuardBinding {
	snap := make(map[int][]*timerGuardBinding, len(a.hostGroups))
	for id, members := range a.hostGroups {
		snap[id] = append([]*timerGuardBinding(nil), members...)
	}
	return snap
}

func (a *timerGuardAnalyzer) restoreGroups(snap map[int][]*timerGuardBinding) {
	a.hostGroups = make(map[int][]*timerGuardBinding, len(snap))
	for id, members := range snap {
		a.hostGroups[id] = append([]*timerGuardBinding(nil), members...)
	}
}

// ensureGroupMember registers a merged binding under its current group so
// post-branch alias synchronization still finds it.
func (a *timerGuardAnalyzer) ensureGroupMember(b *timerGuardBinding) {
	if b == nil || b.group == 0 {
		return
	}
	for _, m := range a.hostGroups[b.group] {
		if m == b {
			return
		}
	}
	a.hostGroups[b.group] = append(a.hostGroups[b.group], b)
}

// mergeBranches unions the per-branch states into the pre-branch bindings. A
// timer created in either mutually exclusive branch stays reachable, and a
// stop/escape seen on any branch covers the union (the conservative "some
// path" guarantee). Per-allocation marks already recorded during each branch
// remain authoritative.
func (a *timerGuardAnalyzer) mergeBranches(snap map[*timerGuardBinding]timerGuardBindingState, branches []map[*timerGuardBinding]timerGuardBindingState) {
	for b, before := range snap {
		idSet := map[int]bool{}
		addIDs := func(ids []int) {
			for _, id := range ids {
				idSet[id] = true
			}
		}
		slotSet := map[string]map[int]bool{}
		mergeSlot := func(path string, ids []int) {
			set := slotSet[path]
			if set == nil {
				set = map[int]bool{}
				slotSet[path] = set
			}
			for _, id := range ids {
				set[id] = true
			}
		}
		// Timer sets come only from the branch results. A branch that leaves a
		// binding untouched still carries the restored snapshot value, and an
		// explicit implicit branch (no else/default) represents the uncovered
		// path, so the pre-branch value is not unioned unconditionally.
		stopped := true
		escaped := true
		closureStopped := before.closureStopped
		closureEscaped := before.closureEscaped
		// The pre-branch slot map must not be carried into covered branches:
		// a branch may reassign the host to an untracked external value. With
		// branches present, non-nil slots come only from branch results (an
		// implicit no-else/default branch already carries the snapshot); the
		// no-branch fallback uses the pre-branch state.
		hasSlots := false
		if len(branches) == 0 {
			hasSlots = before.slots != nil
			addIDs(before.timers)
			for path, ids := range before.slots {
				mergeSlot(path, ids)
			}
			stopped = before.stopped
			escaped = before.escaped
		}
		for _, branch := range branches {
			st, ok := branch[b]
			if !ok {
				continue
			}
			if st.slots != nil {
				hasSlots = true
			}
			addIDs(st.timers)
			for path, ids := range st.slots {
				mergeSlot(path, ids)
			}
			// Direct stop/escape must hold on every mutually exclusive path;
			// one branch stopping its own timer must not whitewash a timer
			// created on another branch. Per-allocation marks recorded while
			// walking each branch remain authoritative; no cross-branch sweep
			// is applied here.
			stopped = stopped && st.stopped
			escaped = escaped && st.escaped
			closureStopped = closureStopped || st.closureStopped
			closureEscaped = closureEscaped || st.closureEscaped
		}
		ids := make([]int, 0, len(idSet))
		for id := range idSet {
			ids = append(ids, id)
		}
		sort.Ints(ids)
		mergedGroup := 0
		if len(branches) == 0 {
			mergedGroup = before.group
		} else {
			common := -1
			consistent := true
			for _, branch := range branches {
				st, ok := branch[b]
				if !ok {
					continue
				}
				if common == -1 {
					common = st.group
				} else if st.group != common {
					consistent = false
					break
				}
			}
			// Keep a group only when every covered path agrees on it; a branch
			// that reassigns a host to a different group (or to an external
			// host) must not let an old alias scan the other branch's timers.
			if consistent && common > 0 {
				mergedGroup = common
			}
		}
		b.timers = ids
		if !hasSlots {
			// No branch ever tracked this host as a local composite literal;
			// keep the nil sentinel so field/index writes escape.
			b.slots = nil
			b.group = 0
		} else {
			b.slots = map[string][]int{}
			for path, set := range slotSet {
				slotIDs := make([]int, 0, len(set))
				for id := range set {
					slotIDs = append(slotIDs, id)
				}
				sort.Ints(slotIDs)
				b.slots[path] = slotIDs
			}
			b.group = mergedGroup
		}
		b.stopped = stopped
		b.escaped = escaped
		b.closureStopped = closureStopped
		b.closureEscaped = closureEscaped
	}
}

func (a *timerGuardAnalyzer) walkAssign(s *ast.AssignStmt, scope *timerGuardScope, loopDepth int) {
	// Walk RHS/LHS first so nested calls (including direct constructor calls)
	// are classified and allocations exist before binding.
	for _, rhs := range s.Rhs {
		a.walkExpr(rhs, scope, loopDepth)
	}
	for _, lhs := range s.Lhs {
		a.walkExpr(lhs, scope, loopDepth)
	}

	// Snapshot every RHS value (timer ids and host slots) before mutating any
	// LHS. Go evaluates all RHS values before the assignments, so swaps such
	// as t, u = u, t or h1, h2 = h2, h1 resolve against pre-assignment state.
	rhsStates := make([]timerGuardRHSState, len(s.Rhs))
	for i := range s.Rhs {
		rhsStates[i] = a.timerGuardRHSState(s.Rhs[i], scope)
	}

	// := declares new locals in the current scope, but a name already declared
	// in this same scope is reused (multi-variable short declaration).
	if s.Tok == token.DEFINE {
		for i, lhs := range s.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			binding, declared := scope.vars[id.Name]
			if declared {
				// Short declaration reuses an existing name in this scope:
				// discard its previous value state (closure flags persist).
				binding.timers = nil
				binding.slots = nil
				binding.group = 0
				binding.stopped = false
				binding.escaped = false
			} else {
				binding = scope.declare(id.Name)
			}
			if i < len(rhsStates) {
				a.applyRHS(binding, rhsStates[i])
				for _, timerID := range rhsStates[i].ids {
					a.bindAlloc(binding, timerID)
				}
			}
		}
		return
	}

	// Plain assignment (=): propagate aliases, update host slots, or record
	// ownership transfer.
	for i, lhs := range s.Lhs {
		if i >= len(s.Rhs) {
			continue
		}
		// Assignments to the blank identifier discard a value; they neither
		// alias nor transfer ownership.
		if id, ok := lhs.(*ast.Ident); ok && id.Name == "_" {
			continue
		}
		st := rhsStates[i]
		switch l := lhs.(type) {
		case *ast.Ident:
			if existing := scope.lookup(l.Name); existing != nil {
				// A sequential assignment replaces the binding's current
				// timer set and host slots. Direct Stop/escape flags apply
				// only to the value present before the assignment and are
				// cleared for the new value; closure-captured semantics
				// persist because the closure reads the variable at run time.
				existing.timers = nil
				existing.stopped = false
				existing.escaped = false
				a.applyRHS(existing, st)
				for _, timerID := range st.ids {
					a.bindAlloc(existing, timerID)
				}
			} else if len(st.ids) > 0 {
				// Assignment to a package-level or otherwise non-local name:
				// ownership leaves the function.
				for _, timerID := range st.ids {
					a.markAllocEscaped(timerID)
				}
			}
		case *ast.SelectorExpr, *ast.IndexExpr, *ast.IndexListExpr:
			a.assignHostSlot(lhs, st, scope)
		case *ast.StarExpr:
			// Writing through a pointer transfers ownership out.
			for _, timerID := range st.ids {
				a.markAllocEscaped(timerID)
			}
		}
	}
}

// markValueEscaped marks a timer value as transferred out when it is passed
// as a call argument, returned, sent on a channel, or stored through a
// field/index. Only the timer itself counts: a selector such as t.C (the
// timer's channel) is not the timer and does not transfer ownership. Composite
// literals and nested calls are followed so holders like S{t: t} or
// wrap(t) still count.
func (a *timerGuardAnalyzer) markValueEscaped(expr ast.Expr, scope *timerGuardScope) {
	if expr == nil {
		return
	}
	switch e := timerGuardUnwrap(expr).(type) {
	case *ast.Ident:
		if b := scope.lookup(e.Name); b != nil {
			a.escapeBinding(b)
		}
	case *ast.CallExpr:
		if id, ok := a.timerAllocID(e, scope); ok {
			a.markAllocEscaped(id)
			return
		}
		for _, arg := range e.Args {
			a.markValueEscaped(arg, scope)
		}
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				a.markValueEscaped(kv.Value, scope)
			} else {
				a.markValueEscaped(elt, scope)
			}
		}
	}
}

func (a *timerGuardAnalyzer) walkExpr(expr ast.Expr, scope *timerGuardScope, loopDepth int) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *ast.CallExpr:
		a.handleCall(e, scope, loopDepth)
		a.walkExpr(e.Fun, scope, loopDepth)
		for _, arg := range e.Args {
			// Passing a timer into any call transfers ownership to that
			// function, which the guard treats as an escape.
			a.markValueEscaped(arg, scope)
			a.walkExpr(arg, scope, loopDepth)
		}

	case *ast.FuncLit:
		// Closures have an independent loop depth. The closure depth is set
		// before declaring parameters so locals are owned by this closure;
		// only bindings owned by an enclosing scope are treated as captured.
		a.closureDepth++
		fscope := timerGuardNewScope(scope)
		fscope.closureDepth = a.closureDepth
		if e.Type.Params != nil {
			for _, field := range e.Type.Params.List {
				for _, name := range field.Names {
					fscope.declare(name.Name)
				}
			}
		}
		if e.Type.Results != nil {
			for _, field := range e.Type.Results.List {
				for _, name := range field.Names {
					fscope.declare(name.Name)
				}
			}
		}
		a.walkBlock(e.Body, fscope, 0)
		a.closureDepth--

	case *ast.CompositeLit:
		if e.Type != nil {
			a.walkExpr(e.Type, scope, loopDepth)
		}
		for _, elt := range e.Elts {
			a.walkExpr(elt, scope, loopDepth)
		}

	case *ast.ParenExpr:
		a.walkExpr(e.X, scope, loopDepth)
	case *ast.UnaryExpr:
		a.walkExpr(e.X, scope, loopDepth)
	case *ast.BinaryExpr:
		a.walkExpr(e.X, scope, loopDepth)
		a.walkExpr(e.Y, scope, loopDepth)
	case *ast.KeyValueExpr:
		a.walkExpr(e.Key, scope, loopDepth)
		a.walkExpr(e.Value, scope, loopDepth)
	case *ast.IndexExpr:
		a.walkExpr(e.X, scope, loopDepth)
		a.walkExpr(e.Index, scope, loopDepth)
	case *ast.IndexListExpr:
		a.walkExpr(e.X, scope, loopDepth)
		for _, idx := range e.Indices {
			a.walkExpr(idx, scope, loopDepth)
		}
	case *ast.SliceExpr:
		a.walkExpr(e.X, scope, loopDepth)
		a.walkExpr(e.Low, scope, loopDepth)
		a.walkExpr(e.High, scope, loopDepth)
		a.walkExpr(e.Max, scope, loopDepth)
	case *ast.StarExpr:
		a.walkExpr(e.X, scope, loopDepth)
	case *ast.TypeAssertExpr:
		a.walkExpr(e.X, scope, loopDepth)
	case *ast.SelectorExpr:
		a.walkExpr(e.X, scope, loopDepth)
	case *ast.FuncType, *ast.ArrayType, *ast.MapType, *ast.ChanType,
		*ast.InterfaceType, *ast.StructType, *ast.Ident, *ast.BasicLit:
		// No value-producing subexpressions that need analysis here.
	default:
		// Fallback: inspect children generically without crossing a FuncLit
		// boundary with the caller's loop depth.
		ast.Inspect(expr, func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok {
				a.walkExpr(lit, scope, loopDepth)
				return false
			}
			if call, ok := n.(*ast.CallExpr); ok {
				a.handleCall(call, scope, loopDepth)
			}
			return true
		})
	}
}

func (a *timerGuardAnalyzer) handleCall(call *ast.CallExpr, scope *timerGuardScope, loopDepth int) {
	if name, ok := a.timeCallName(call.Fun, scope); ok {
		switch name {
		case "After":
			if loopDepth > 0 {
				a.addFinding(call, TimerGuardKindTimerAfterInLoop,
					"time.After is created inside a loop body; use a reusable time.NewTimer with Stop/Reset to avoid leaking one timer per iteration")
			}
		case "Tick":
			a.addFinding(call, TimerGuardKindTimerTick,
				"time.Tick cannot be stopped; use time.NewTicker and defer Stop")
		case "NewTicker", "NewTimer":
			kind := "ticker"
			if name == "NewTimer" {
				kind = "timer"
			}
			a.registerAlloc(call, kind)
			// A direct time.NewTicker(d).Stop() is recognized by the
			// Stop-selector branch below, whose receiver is this call.
		}
	}

	// <timer>.Stop() on a tracked local (including an alias or a shadowed name
	// resolved through the scope chain).
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Stop" {
		switch x := sel.X.(type) {
		case *ast.CallExpr:
			if id, ok := a.timerAllocID(x, scope); ok {
				a.markAllocStopped(id)
			}
		case *ast.Ident:
			if b := scope.lookup(x.Name); b != nil {
				if b.ownerDepth < a.closureDepth {
					a.closureStopBinding(b)
				} else {
					a.stopBinding(b)
				}
			}
		}
	}
}

func (a *timerGuardAnalyzer) registerAlloc(call *ast.CallExpr, kind string) int {
	if id, ok := a.allocs[call]; ok {
		return id
	}
	id := a.nextID
	a.nextID++
	a.allocs[call] = id
	a.allocList = append(a.allocList, &timerGuardAlloc{
		id:   id,
		kind: kind,
		line: a.position(call),
	})
	return id
}

// timerAllocID returns the allocation id for a time constructor call node,
// registering it if needed. It only resolves when the call is a real time
// package call under scope.
func (a *timerGuardAnalyzer) timerAllocID(call *ast.CallExpr, scope *timerGuardScope) (int, bool) {
	name, ok := a.timeCallName(call.Fun, scope)
	if !ok || (name != "NewTicker" && name != "NewTimer") {
		return 0, false
	}
	kind := "ticker"
	if name == "NewTimer" {
		kind = "timer"
	}
	return a.registerAlloc(call, kind), true
}

func (a *timerGuardAnalyzer) markAllocStopped(id int) {
	if al := a.allocByID(id); al != nil {
		al.stopped = true
	}
}

func (a *timerGuardAnalyzer) markAllocEscaped(id int) {
	if al := a.allocByID(id); al != nil {
		al.escaped = true
	}
}

func (a *timerGuardAnalyzer) allocByID(id int) *timerGuardAlloc {
	for _, al := range a.allocList {
		if al.id == id {
			return al
		}
	}
	return nil
}

func (a *timerGuardAnalyzer) addFinding(call *ast.CallExpr, kind FindingKind, detail string) {
	a.findings = append(a.findings, Finding{
		File:   a.relPath,
		Line:   a.position(call),
		Kind:   kind,
		Detail: detail,
	})
}

func (a *timerGuardAnalyzer) timerGuardFindings() []Finding {
	for _, al := range a.allocList {
		if al.stopped || al.escaped {
			continue
		}
		kind := TimerGuardKindTimerUnstopped
		constructor := "NewTicker"
		if al.kind == "timer" {
			constructor = "NewTimer"
		}
		detail := fmt.Sprintf("time.%s at line %d is never Stop()ped and does not leave the function; add defer t.Stop() or transfer ownership",
			constructor, al.line)
		a.findings = append(a.findings, Finding{
			File:   a.relPath,
			Line:   al.line,
			Kind:   kind,
			Detail: detail,
		})
	}
	sort.Slice(a.findings, func(i, j int) bool {
		if a.findings[i].Line != a.findings[j].Line {
			return a.findings[i].Line < a.findings[j].Line
		}
		return a.findings[i].Kind < a.findings[j].Kind
	})
	return a.findings
}

// timerGuardUnwrap removes parentheses and trivial pointer dereferences so an
// initializer like (*t) or (t) resolves to the underlying expression.
func timerGuardUnwrap(expr ast.Expr) ast.Expr {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.StarExpr:
			expr = e.X
		case *ast.UnaryExpr:
			if e.Op == token.AND {
				expr = e.X
			} else {
				return expr
			}
		default:
			return expr
		}
	}
}
