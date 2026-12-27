// goroutineguard.go detects cross-extension goroutine lifecycle leaks and
// asynchronous lifetime misuse with a Go AST parser and a shrink-only baseline
// ratchet. It is independent of ctxguard.go (context propagation on HTTP/exec/
// dial calls) and timerguard.go (timer Stop/drain hygiene).
package httpguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// GoroutineGuardKindInfiniteLoopNoExit classifies a goroutine that runs an
// unconditional infinite loop with no reachable stop path.
const GoroutineGuardKindInfiniteLoopNoExit FindingKind = "goroutineguard_infinite_loop_no_exit"

// GoroutineGuardKindHandlerCapturesHTTP classifies a goroutine started inside an
// HTTP handler that directly touches the handler's ResponseWriter or request
// context after the handler may return.
const GoroutineGuardKindHandlerCapturesHTTP FindingKind = "goroutineguard_handler_go_captures_http"

// GoroutineGuardKindBlockingSendNoSelect classifies a goroutine started inside an
// HTTP handler or loop body that performs a bare blocking channel send without
// a select/cancellation escape.
const GoroutineGuardKindBlockingSendNoSelect FindingKind = "goroutineguard_blocking_send_no_select"

// GoroutineGuardBaselineFilename is the shrink-only baseline for goroutine
// lifecycle findings.
const GoroutineGuardBaselineFilename = "goroutine_leak_baseline.json"

const goroutineGuardBaselineDescription = "Shrink-only baseline of cross-extension goroutine lifecycle leaks in extensions/ non-test Go code: unconditional infinite loops without a reachable exit, handler goroutines capturing the ResponseWriter or request context, and bare blocking channel sends without a select/cancellation escape. Counts may stay the same or decrease, never increase; files not listed allow 0. Stop goroutines with a context/done channel or select, detach request lifetime with context.WithoutCancel, synchronize with WaitGroup.Wait before the handler returns, and prefer buffered one-shot channels."

// goroutineGuardImportSet records aliases under which a file imports the real
// net/http and context packages. A local identifier shadowing a package name
// is ignored through ast.Ident.Obj.
type goroutineGuardImportSet struct {
	httpAliases   map[string]bool
	httpDotImport bool
	ctxAliases    map[string]bool
	ctxDotImport  bool
}

func goroutineGuardParseImports(file *ast.File) *goroutineGuardImportSet {
	imp := &goroutineGuardImportSet{
		httpAliases: map[string]bool{},
		ctxAliases:  map[string]bool{},
	}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := ""
		if spec.Name != nil {
			name = spec.Name.Name
		}
		switch importPath {
		case "net/http":
			switch name {
			case "_":
			case ".":
				imp.httpDotImport = true
			case "":
				imp.httpAliases["http"] = true
			default:
				imp.httpAliases[name] = true
			}
		case "context":
			switch name {
			case "_":
			case ".":
				imp.ctxDotImport = true
			case "":
				imp.ctxAliases["context"] = true
			default:
				imp.ctxAliases[name] = true
			}
		}
	}
	return imp
}

// goroutineGuardPackageIdent reports whether ident is the real net/http package
// qualifier. A locally shadowed name carries a non-nil ast.Object and is
// rejected.
func (imp *goroutineGuardImportSet) httpPackageIdent(ident *ast.Ident) bool {
	if ident == nil || ident.Obj != nil {
		return false
	}
	return imp.httpAliases[ident.Name]
}

func (imp *goroutineGuardImportSet) contextPackageIdent(ident *ast.Ident) bool {
	if ident == nil || ident.Obj != nil {
		return false
	}
	return imp.ctxAliases[ident.Name]
}

func goroutineGuardIsResponseWriterType(expr ast.Expr, imp *goroutineGuardImportSet) bool {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		if x, ok := t.X.(*ast.Ident); ok && imp.httpPackageIdent(x) && t.Sel.Name == "ResponseWriter" {
			return true
		}
	case *ast.Ident:
		if imp.httpDotImport && t.Obj == nil && t.Name == "ResponseWriter" {
			return true
		}
	}
	return false
}

func goroutineGuardIsRequestType(expr ast.Expr, imp *goroutineGuardImportSet) bool {
	star, ok := expr.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch t := star.X.(type) {
	case *ast.SelectorExpr:
		if x, ok := t.X.(*ast.Ident); ok && imp.httpPackageIdent(x) && t.Sel.Name == "Request" {
			return true
		}
	case *ast.Ident:
		if imp.httpDotImport && t.Obj == nil && t.Name == "Request" {
			return true
		}
	}
	return false
}

// goroutineGuardHandlerInfo binds the handler's named parameters to their
// ast.Object identities so closure shadowing is resolved precisely.
type goroutineGuardHandlerInfo struct {
	responseWriter *ast.Object
	request        *ast.Object
}

func goroutineGuardResolveHandlerInfo(ft *ast.FuncType, imp *goroutineGuardImportSet) (*goroutineGuardHandlerInfo, bool) {
	if ft == nil || ft.Params == nil || len(ft.Params.List) != 2 {
		return nil, false
	}
	rwField := ft.Params.List[0]
	reqField := ft.Params.List[1]
	if !goroutineGuardIsResponseWriterType(rwField.Type, imp) || !goroutineGuardIsRequestType(reqField.Type, imp) {
		return nil, false
	}
	// Unnamed parameters cannot be referenced by a closure, so there is
	// nothing to bind for capture analysis.
	if len(rwField.Names) != 1 || len(reqField.Names) != 1 {
		return nil, false
	}
	if rwField.Names[0].Obj == nil || reqField.Names[0].Obj == nil {
		return nil, false
	}
	return &goroutineGuardHandlerInfo{
		responseWriter: rwField.Names[0].Obj,
		request:        reqField.Names[0].Obj,
	}, true
}

// goroutineGuardHelper is a same-package top-level function that a bare
// `go helper(...)` call can resolve to, including functions declared in another
// non-test file of the package directory.
type goroutineGuardHelper struct {
	decl *ast.FuncDecl
	file *ast.File
	fset *token.FileSet
	rel  string
	imp  *goroutineGuardImportSet
}

type goroutineGuardParentBuilder struct {
	stack   []ast.Node
	parents map[ast.Node]ast.Node
}

func (b *goroutineGuardParentBuilder) Visit(node ast.Node) ast.Visitor {
	if node == nil {
		if n := len(b.stack); n > 0 {
			b.stack = b.stack[:n-1]
		}
		return nil
	}
	if n := len(b.stack); n > 0 {
		b.parents[node] = b.stack[n-1]
	}
	b.stack = append(b.stack, node)
	return b
}

type goroutineGuardFileAnalyzer struct {
	rel      string
	fset     *token.FileSet
	file     *ast.File
	imp      *goroutineGuardImportSet
	helpers  map[string]*goroutineGuardHelper
	parents  map[ast.Node]ast.Node
	findings []Finding
}

// GoroutineGuardScanFile parses a single Go source buffer and returns every
// goroutine lifecycle finding. Same-file helper functions are resolved; for
// cross-file helper resolution use GoroutineGuardScanExtensionsDir.
func GoroutineGuardScanFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	helpers := goroutineGuardIndexHelpers(file, fset, relPath)
	a := goroutineGuardNewAnalyzer(relPath, fset, file, helpers)
	a.analyze()
	return a.findings, nil
}

func goroutineGuardIndexHelpers(file *ast.File, fset *token.FileSet, rel string) map[string]*goroutineGuardHelper {
	helpers := map[string]*goroutineGuardHelper{}
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Recv != nil || fd.Name == nil {
			continue
		}
		helpers[fd.Name.Name] = &goroutineGuardHelper{
			decl: fd,
			file: file,
			fset: fset,
			rel:  rel,
			imp:  goroutineGuardParseImports(file),
		}
	}
	return helpers
}

func goroutineGuardNewAnalyzer(rel string, fset *token.FileSet, file *ast.File, helpers map[string]*goroutineGuardHelper) *goroutineGuardFileAnalyzer {
	parents := map[ast.Node]ast.Node{}
	builder := &goroutineGuardParentBuilder{parents: parents}
	ast.Walk(builder, file)
	return &goroutineGuardFileAnalyzer{
		rel:     rel,
		fset:    fset,
		file:    file,
		imp:     goroutineGuardParseImports(file),
		helpers: helpers,
		parents: parents,
	}
}

func (a *goroutineGuardFileAnalyzer) analyze() {
	handlers := map[ast.Node]*goroutineGuardHandlerInfo{}
	for _, decl := range a.file.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok {
			if info, ok := goroutineGuardResolveHandlerInfo(fd.Type, a.imp); ok {
				handlers[fd] = info
			}
		}
	}
	ast.Inspect(a.file, func(node ast.Node) bool {
		if fl, ok := node.(*ast.FuncLit); ok {
			if info, ok := goroutineGuardResolveHandlerInfo(fl.Type, a.imp); ok {
				handlers[fl] = info
			}
		}
		if gs, ok := node.(*ast.GoStmt); ok {
			a.handleGoStmt(gs, handlers)
		}
		return true
	})
}

func (a *goroutineGuardFileAnalyzer) add(pos token.Pos, kind FindingKind, detail string) {
	a.findings = append(a.findings, Finding{
		File:   a.rel,
		Line:   a.fset.Position(pos).Line,
		Kind:   kind,
		Detail: detail,
	})
}

// goroutineGuardOwnerFunc returns the innermost function declaration or
// literal that lexically contains a node.
func (a *goroutineGuardFileAnalyzer) goroutineGuardOwnerFunc(node ast.Node) ast.Node {
	cur := a.parents[node]
	for cur != nil {
		switch cur.(type) {
		case *ast.FuncDecl, *ast.FuncLit:
			return cur
		}
		cur = a.parents[cur]
	}
	return nil
}

func (a *goroutineGuardFileAnalyzer) goroutineGuardInsideLoop(gs *ast.GoStmt, owner ast.Node) bool {
	cur := a.parents[gs]
	for cur != nil && cur != owner {
		switch cur.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			return true
		}
		cur = a.parents[cur]
	}
	return false
}

// goroutineGuardEnclosingLoop returns the innermost for/range enclosing the
// go statement within its owner function.
func (a *goroutineGuardFileAnalyzer) goroutineGuardEnclosingLoop(gs *ast.GoStmt, owner ast.Node) ast.Node {
	cur := a.parents[gs]
	for cur != nil && cur != owner {
		switch cur.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			return cur
		}
		cur = a.parents[cur]
	}
	return nil
}

// goroutineGuardNodeInside reports whether descendant is nested under ancestor
// according to the parent map.
func (a *goroutineGuardFileAnalyzer) goroutineGuardNodeInside(descendant, ancestor ast.Node) bool {
	cur := descendant
	for cur != nil {
		if cur == ancestor {
			return true
		}
		cur = a.parents[cur]
	}
	return false
}

// goroutineGuardChannelSharedAcrossLoop reports whether a loop-launched
// goroutine sends to a channel created outside the loop (shared by all
// iterations). A channel declared inside the loop is fresh per iteration.
func (a *goroutineGuardFileAnalyzer) goroutineGuardChannelSharedAcrossLoop(gs *ast.GoStmt, inLoop bool, mk *goroutineGuardChanMake) bool {
	if !inLoop {
		return false
	}
	owner := a.goroutineGuardOwnerFunc(gs)
	loop := a.goroutineGuardEnclosingLoop(gs, owner)
	if loop == nil || mk == nil || mk.decl == nil {
		return true
	}
	return !a.goroutineGuardNodeInside(mk.decl, loop)
}

func (a *goroutineGuardFileAnalyzer) goroutineGuardEnclosingBlock(node ast.Node) *ast.BlockStmt {
	cur := a.parents[node]
	for cur != nil {
		if b, ok := cur.(*ast.BlockStmt); ok {
			return b
		}
		cur = a.parents[cur]
	}
	return nil
}

func (a *goroutineGuardFileAnalyzer) goroutineGuardOwnerBody(owner ast.Node) *ast.BlockStmt {
	switch o := owner.(type) {
	case *ast.FuncDecl:
		return o.Body
	case *ast.FuncLit:
		return o.Body
	}
	return nil
}

func (a *goroutineGuardFileAnalyzer) handleGoStmt(gs *ast.GoStmt, handlers map[ast.Node]*goroutineGuardHandlerInfo) {
	call := gs.Call
	fun := call.Fun
	if paren, ok := fun.(*ast.ParenExpr); ok {
		fun = paren.X
	}
	owner := a.goroutineGuardOwnerFunc(gs)
	handler := handlers[owner]
	inLoop := a.goroutineGuardInsideLoop(gs, owner)
	ownerBody := a.goroutineGuardOwnerBody(owner)
	var rwObjects, ctxObjects map[*ast.Object]bool
	if handler != nil {
		rwObjects, ctxObjects = a.goroutineGuardHandlerUnsafeObjects(gs, ownerBody, handler)
	}

	switch launched := fun.(type) {
	case *ast.FuncLit:
		// Rule a: an unconditional infinite loop inside the goroutine closure.
		for _, loop := range goroutineGuardUnconditionalLoops(launched.Body) {
			if goroutineGuardLoopIsBlockingServer(loop.stmt) {
				continue
			}
			a.add(loop.stmt.Pos(), GoroutineGuardKindInfiniteLoopNoExit,
				"goroutine runs an unconditional infinite loop without return, labeled break, or ctx/done/stop/quit exit")
		}
		if handler != nil {
			if !a.goroutineGuardWaitGroupSynchronizes(gs, owner, launched) {
				a.goroutineGuardHandlerCaptureFindings(gs, launched, handler, rwObjects, ctxObjects)
			}
		}
		if handler != nil || inLoop {
			a.goroutineGuardBlockingSendFindings(gs, launched.Body, ownerBody, inLoop)
		}
	case *ast.Ident:
		// Rule b: a helper invoked from a handler may receive the handler's
		// ResponseWriter or request context as an argument.
		if handler != nil {
			a.goroutineGuardCallArgsCaptureFindings(gs, handler, rwObjects, ctxObjects)
		}
		// A local variable/parameter named like the helper shadows the
		// package-level function and must not be resolved across files.
		if launched.Obj != nil && (launched.Obj.Kind == ast.Var || launched.Obj.Kind == ast.Con) {
			return
		}
		helper, ok := a.helpers[launched.Name]
		if !ok || helper.decl.Body == nil {
			return
		}
		if goroutineGuardHelperHasUnconditionalLoop(helper) {
			loopLine := goroutineGuardHelperLoopLine(helper)
			a.add(gs.Pos(), GoroutineGuardKindInfiniteLoopNoExit, fmt.Sprintf(
				"goroutine calls same-package helper %s (loop near line %d) that contains an unconditional infinite loop without a reachable exit",
				launched.Name, loopLine))
		}
	case *ast.SelectorExpr:
		// Rule b: same argument capture applies to method-style launches.
		if handler != nil {
			a.goroutineGuardCallArgsCaptureFindings(gs, handler, rwObjects, ctxObjects)
		}
	}
}

// goroutineGuardHandlerUnsafeObjects collects handler-scope aliases of the
// ResponseWriter and of values derived from r.Context() that are declared
// before the goroutine launch. It does not descend into function literals.
func (a *goroutineGuardFileAnalyzer) goroutineGuardHandlerUnsafeObjects(gs *ast.GoStmt, body *ast.BlockStmt, handler *goroutineGuardHandlerInfo) (map[*ast.Object]bool, map[*ast.Object]bool) {
	rw := map[*ast.Object]bool{handler.responseWriter: true}
	ctx := map[*ast.Object]bool{}
	if body == nil {
		return rw, ctx
	}
	ast.Inspect(body, func(node ast.Node) bool {
		if _, isFunc := node.(*ast.FuncLit); isFunc {
			return false
		}
		var lhs []*ast.Ident
		var rhs []ast.Expr
		switch x := node.(type) {
		case *ast.AssignStmt:
			for i := range x.Lhs {
				if id, ok := x.Lhs[i].(*ast.Ident); ok {
					lhs = append(lhs, id)
				}
				if i < len(x.Rhs) {
					rhs = append(rhs, x.Rhs[i])
				}
			}
		case *ast.ValueSpec:
			for i, id := range x.Names {
				lhs = append(lhs, id)
				if i < len(x.Values) {
					rhs = append(rhs, x.Values[i])
				}
			}
		default:
			return true
		}
		for i, id := range lhs {
			if id.Obj == nil || id.Obj.Pos() >= gs.Pos() {
				continue
			}
			if i >= len(rhs) {
				continue
			}
			switch a.goroutineGuardClassifyUnsafeExpr(rhs[i], handler, rw, ctx) {
			case "rw":
				rw[id.Obj] = true
			case "ctx":
				ctx[id.Obj] = true
			}
		}
		return true
	})
	return rw, ctx
}

// goroutineGuardClassifyUnsafeExpr classifies an expression as the handler
// ResponseWriter ("rw"), a request-context value ("ctx"), or neither ("").
// context.WithoutCancel(...) is a detached lifetime and is safe.
func (a *goroutineGuardFileAnalyzer) goroutineGuardClassifyUnsafeExpr(expr ast.Expr, handler *goroutineGuardHandlerInfo, rw, ctx map[*ast.Object]bool) string {
	switch e := expr.(type) {
	case *ast.Ident:
		if e.Obj == nil {
			return ""
		}
		if e.Obj == handler.responseWriter || rw[e.Obj] {
			return "rw"
		}
		if ctx[e.Obj] {
			return "ctx"
		}
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		if sel.Sel.Name == "WithoutCancel" {
			if pkg, ok := sel.X.(*ast.Ident); ok && a.imp.contextPackageIdent(pkg) {
				return ""
			}
		}
		if sel.Sel.Name == "Context" {
			if recv, ok := sel.X.(*ast.Ident); ok && recv.Obj == handler.request {
				return "ctx"
			}
		}
	}
	return ""
}

// goroutineGuardCallArgsCaptureFindings flags unsafe handler values passed as
// arguments to a `go helper(...)` / `go obj.m(...)` call.
func (a *goroutineGuardFileAnalyzer) goroutineGuardCallArgsCaptureFindings(gs *ast.GoStmt, handler *goroutineGuardHandlerInfo, rw, ctx map[*ast.Object]bool) {
	for _, arg := range gs.Call.Args {
		kind := a.goroutineGuardClassifyUnsafeExpr(arg, handler, rw, ctx)
		switch kind {
		case "rw":
			a.add(arg.Pos(), GoroutineGuardKindHandlerCapturesHTTP,
				"goroutine started in HTTP handler receives the handler ResponseWriter as an argument; it is invalid after the handler returns")
		case "ctx":
			a.add(arg.Pos(), GoroutineGuardKindHandlerCapturesHTTP,
				"goroutine started in HTTP handler receives the request context as an argument; it is canceled when the handler returns; use context.WithoutCancel(r.Context()) or WaitGroup synchronization")
		}
	}
}

// ---------------------------------------------------------------------------
// Rule a: unconditional infinite loops and their exit paths.
// ---------------------------------------------------------------------------

func goroutineGuardIsUnconditionalInfiniteLoop(loop *ast.ForStmt) bool {
	if loop.Cond == nil {
		return true // `for { }` / `for ; ; { }`
	}
	ident, ok := loop.Cond.(*ast.Ident)
	return ok && ident.Name == "true" && ident.Obj == nil
}

// goroutineGuardLoop describes a detected unconditional infinite loop and the
// label declared on its enclosing LabeledStmt, if any.
type goroutineGuardLoop struct {
	stmt  *ast.ForStmt
	label string
}

// goroutineGuardLoopLabels maps every labeled breakable construct (for/range
// loops, switches, type switches and selects) to its label. The parser stores
// labels on the enclosing ast.LabeledStmt, not on the construct itself.
func goroutineGuardLoopLabels(root ast.Node) map[ast.Node]string {
	labels := map[ast.Node]string{}
	if root == nil {
		return labels
	}
	ast.Inspect(root, func(node ast.Node) bool {
		if _, isFunc := node.(*ast.FuncLit); isFunc {
			return false
		}
		labeled, ok := node.(*ast.LabeledStmt)
		if !ok {
			return true
		}
		switch labeled.Stmt.(type) {
		case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			labels[labeled.Stmt] = labeled.Label.Name
		}
		return true
	})
	return labels
}

// goroutineGuardUnconditionalLoops returns unconditional infinite loops in a
// function body. Function literals nested inside are separate goroutines and
// are not descended into.
func goroutineGuardUnconditionalLoops(body *ast.BlockStmt) []goroutineGuardLoop {
	if body == nil {
		return nil
	}
	labels := goroutineGuardLoopLabels(body)
	var loops []goroutineGuardLoop
	ast.Inspect(body, func(node ast.Node) bool {
		if _, isFunc := node.(*ast.FuncLit); isFunc {
			return false
		}
		if loop, ok := node.(*ast.ForStmt); ok {
			if goroutineGuardIsUnconditionalInfiniteLoop(loop) &&
				!goroutineGuardLoopHasExit(loop, labels[loop], labels) {
				loops = append(loops, goroutineGuardLoop{stmt: loop, label: labels[loop]})
			}
		}
		return true
	})
	return loops
}

type goroutineGuardBreakFrame struct {
	node  ast.Node
	label string
}

// goroutineGuardLoopHasExit reports whether the loop body contains a path that
// terminates this loop: a return, a break targeting the loop, or a cancellation
// select whose branch leaves the loop. A break inside an intervening
// switch/select/nested loop targets that construct instead.
func goroutineGuardLoopHasExit(loop *ast.ForStmt, loopLabel string, labels map[ast.Node]string) bool {
	if loop == nil || loop.Body == nil {
		return false
	}
	var frames []goroutineGuardBreakFrame
	exit := false

	var walk func(stmts []ast.Stmt)
	walk = func(stmts []ast.Stmt) {
		for _, stmt := range stmts {
			switch s := stmt.(type) {
			case *ast.ReturnStmt:
				exit = true
				return
			case *ast.BranchStmt:
				if s.Tok != token.BREAK {
					continue
				}
				if goroutineGuardBreakExitsLoop(s.Label, loopLabel, frames) {
					exit = true
					return
				}
			case *ast.BlockStmt:
				walk(s.List)
				if exit {
					return
				}
			case *ast.IfStmt:
				walk(goroutineGuardStmts(s.Init))
				walk(s.Body.List)
				if exit {
					return
				}
				switch e := s.Else.(type) {
				case *ast.BlockStmt:
					walk(e.List)
				case *ast.IfStmt:
					walk(goroutineGuardStmts(e))
				}
				if exit {
					return
				}
			case *ast.ForStmt:
				frames = append(frames, goroutineGuardBreakFrame{node: s, label: labels[s]})
				walk(goroutineGuardStmts(s.Init))
				walk(s.Body.List)
				walk(goroutineGuardStmts(s.Post))
				frames = frames[:len(frames)-1]
				if exit {
					return
				}
			case *ast.RangeStmt:
				frames = append(frames, goroutineGuardBreakFrame{node: s, label: labels[s]})
				walk(s.Body.List)
				frames = frames[:len(frames)-1]
				if exit {
					return
				}
			case *ast.SwitchStmt:
				frames = append(frames, goroutineGuardBreakFrame{node: s, label: labels[s]})
				walk(goroutineGuardStmts(s.Init))
				walk(goroutineGuardCaseBodies(s.Body))
				frames = frames[:len(frames)-1]
				if exit {
					return
				}
			case *ast.TypeSwitchStmt:
				frames = append(frames, goroutineGuardBreakFrame{node: s, label: labels[s]})
				walk(goroutineGuardStmts(s.Init))
				walk(goroutineGuardCaseBodies(s.Body))
				frames = frames[:len(frames)-1]
				if exit {
					return
				}
			case *ast.SelectStmt:
				frames = append(frames, goroutineGuardBreakFrame{node: s, label: labels[s]})
				for _, comm := range s.Body.List {
					clause, ok := comm.(*ast.CommClause)
					if !ok {
						continue
					}
					// The communication itself may be a send/receive but never
					// a loop exit statement; only the clause body can return
					// or break to the enclosing loop.
					walk(clause.Body)
					if exit {
						frames = frames[:len(frames)-1]
						return
					}
				}
				frames = frames[:len(frames)-1]
			case *ast.LabeledStmt:
				walk(goroutineGuardStmts(s.Stmt))
				if exit {
					return
				}
			}
		}
	}
	walk(loop.Body.List)
	return exit
}

func goroutineGuardBreakExitsLoop(label *ast.Ident, loopLabel string, frames []goroutineGuardBreakFrame) bool {
	if label != nil && label.Name != "" {
		if label.Name == loopLabel {
			return true
		}
		// A label naming a nested construct targets that construct; any other
		// label leaves this loop (an outer label).
		for _, f := range frames {
			if f.label == label.Name {
				return false
			}
		}
		return true
	}
	// The loop itself is not on the frame stack, so an unlabeled break exits
	// it only when no nested for/range/switch/select is the innermost target.
	return len(frames) == 0
}

func goroutineGuardStmts(stmt ast.Stmt) []ast.Stmt {
	if stmt == nil {
		return nil
	}
	if block, ok := stmt.(*ast.BlockStmt); ok {
		return block.List
	}
	return []ast.Stmt{stmt}
}

func goroutineGuardCaseBodies(body *ast.BlockStmt) []ast.Stmt {
	if body == nil {
		return nil
	}
	var out []ast.Stmt
	for _, item := range body.List {
		clause, ok := item.(*ast.CaseClause)
		if !ok {
			continue
		}
		out = append(out, clause.Body...)
	}
	return out
}

// goroutineGuardServeNames are net/http server calls that block on a
// listener/server and return when it is closed. A loop dominated by one is a
// serving loop rather than an unbounded worker spin.
var goroutineGuardServeNames = map[string]bool{
	"Serve":             true,
	"ServeTLS":          true,
	"ListenAndServe":    true,
	"ListenAndServeTLS": true,
}

// goroutineGuardLoopIsBlockingServer reports whether the loop body invokes a
// Serve/ListenAndServe family call outside a nested function literal.
func goroutineGuardLoopIsBlockingServer(loop *ast.ForStmt) bool {
	found := false
	ast.Inspect(loop.Body, func(node ast.Node) bool {
		if found {
			return false
		}
		if _, isFunc := node.(*ast.FuncLit); isFunc {
			return false
		}
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if ok && goroutineGuardServeNames[sel.Sel.Name] {
			found = true
			return false
		}
		return true
	})
	return found
}

func goroutineGuardHelperHasUnconditionalLoop(helper *goroutineGuardHelper) bool {
	for _, loop := range goroutineGuardUnconditionalLoops(helper.decl.Body) {
		if !goroutineGuardLoopIsBlockingServer(loop.stmt) {
			return true
		}
	}
	return false
}

func goroutineGuardHelperLoopLine(helper *goroutineGuardHelper) int {
	for _, loop := range goroutineGuardUnconditionalLoops(helper.decl.Body) {
		if !goroutineGuardLoopIsBlockingServer(loop.stmt) {
			return helper.fset.Position(loop.stmt.Pos()).Line
		}
	}
	return 0
}

// ---------------------------------------------------------------------------
// Rule b: handler goroutines capturing ResponseWriter / request context.
// ---------------------------------------------------------------------------

// goroutineGuardDeferredDoneObjects returns WaitGroup objects whose Done is
// deferred directly on the closure trunk. A deferred Done runs after the whole
// closure body, including every captured HTTP access.
func goroutineGuardDeferredDoneObjects(closure *ast.FuncLit) map[*ast.Object]bool {
	out := map[*ast.Object]bool{}
	if closure == nil || closure.Body == nil {
		return out
	}
	for _, stmt := range closure.Body.List {
		ds, ok := stmt.(*ast.DeferStmt)
		if !ok {
			continue
		}
		sel, ok := ds.Call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Done" {
			continue
		}
		if ident, ok := sel.X.(*ast.Ident); ok && ident.Obj != nil {
			out[ident.Obj] = true
		}
	}
	return out
}

// goroutineGuardWaitGroupSynchronizes reports whether the handler waits for the
// goroutine on the same WaitGroup before the handler returns. Accepted forms:
// a direct `wg.Wait()` statement later in the goroutine's enclosing block with
// no return path in between, or an unconditional `defer wg.Wait()` on the
// handler trunk. The goroutine must defer `wg.Done()` so Done runs after every
// captured access; a plain early `wg.Done()` can make Wait return before the
// closure finishes using the captured writer/context.
func (a *goroutineGuardFileAnalyzer) goroutineGuardWaitGroupSynchronizes(gs *ast.GoStmt, owner ast.Node, closure *ast.FuncLit) bool {
	wgObjects := goroutineGuardDeferredDoneObjects(closure)
	if len(wgObjects) == 0 {
		return false
	}

	body := a.goroutineGuardOwnerBody(owner)
	if body != nil {
		// Only an unconditional `defer wg.Wait()` on the handler's main trunk
		// joins the goroutine safely. A defer nested in an if/for/select branch
		// is not guaranteed to run. An early return before its registration
		// also defeats it.
		for _, stmt := range body.List {
			if goroutineGuardTrunkContainsReturn(stmt) {
				return false
			}
			if ds, ok := stmt.(*ast.DeferStmt); ok && goroutineGuardCallWaitsOn(ds.Call, wgObjects) {
				return true
			}
		}
	}

	// A direct `wg.Wait()` is accepted only when no return path (including a
	// return nested in a conditional branch) can skip it between the `go`
	// statement and the wait.
	block := a.goroutineGuardEnclosingBlock(gs)
	if block == nil {
		return false
	}
	seenGo := false
	for _, stmt := range block.List {
		if stmt == gs {
			seenGo = true
			continue
		}
		if !seenGo {
			continue
		}
		if goroutineGuardTrunkContainsReturn(stmt) {
			return false
		}
		if expr, ok := stmt.(*ast.ExprStmt); ok {
			if call, ok := expr.X.(*ast.CallExpr); ok && goroutineGuardCallWaitsOn(call, wgObjects) {
				return true
			}
		}
	}
	return false
}

// goroutineGuardTrunkContainsReturn reports whether a statement contains a
// return that can leave the enclosing function. Returns inside nested function
// literals belong to that function and are ignored.
func goroutineGuardTrunkContainsReturn(stmt ast.Stmt) bool {
	if stmt == nil {
		return false
	}
	found := false
	var walk func(stmts []ast.Stmt)
	walk = func(stmts []ast.Stmt) {
		for _, s := range stmts {
			switch x := s.(type) {
			case *ast.ReturnStmt:
				found = true
				return
			case *ast.BlockStmt:
				walk(x.List)
			case *ast.IfStmt:
				walk(goroutineGuardStmts(x.Init))
				walk(x.Body.List)
				switch e := x.Else.(type) {
				case *ast.BlockStmt:
					walk(e.List)
				case *ast.IfStmt:
					walk(goroutineGuardStmts(e))
				}
			case *ast.ForStmt:
				walk(goroutineGuardStmts(x.Init))
				walk(x.Body.List)
				walk(goroutineGuardStmts(x.Post))
			case *ast.RangeStmt:
				walk(x.Body.List)
			case *ast.SwitchStmt:
				walk(goroutineGuardStmts(x.Init))
				walk(goroutineGuardCaseBodies(x.Body))
			case *ast.TypeSwitchStmt:
				walk(goroutineGuardStmts(x.Init))
				walk(goroutineGuardCaseBodies(x.Body))
			case *ast.SelectStmt:
				for _, comm := range x.Body.List {
					if clause, ok := comm.(*ast.CommClause); ok {
						walk(clause.Body)
					}
				}
			case *ast.LabeledStmt:
				walk(goroutineGuardStmts(x.Stmt))
			}
			if found {
				return
			}
		}
	}
	walk([]ast.Stmt{stmt})
	return found
}

func goroutineGuardCallWaitsOn(call *ast.CallExpr, objects map[*ast.Object]bool) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Wait" {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok || ident.Obj == nil {
		return false
	}
	return objects[ident.Obj]
}

// goroutineGuardHandlerCaptureFindings flags uses of the handler's
// ResponseWriter, request context, handler-scope aliases, and closure
// parameters bound to unsafe arguments inside the goroutine literal.
// Shadowing is resolved by ast.Object identity, so closure-local variables
// with the same name do not match.
func (a *goroutineGuardFileAnalyzer) goroutineGuardHandlerCaptureFindings(gs *ast.GoStmt, closure *ast.FuncLit, handler *goroutineGuardHandlerInfo, rw, ctx map[*ast.Object]bool) {
	// Bind named closure parameters to the corresponding launch arguments so
	// `go func(rw http.ResponseWriter){...}(w)` is detected.
	call := gs.Call
	if closure.Type != nil && closure.Type.Params != nil {
		argIdx := 0
		for _, field := range closure.Type.Params.List {
			count := len(field.Names)
			if count == 0 {
				count = 1 // unnamed parameter still consumes one argument
			}
			for j := 0; j < count; j++ {
				if argIdx >= len(call.Args) {
					break
				}
				if j < len(field.Names) && field.Names[j].Obj != nil {
					switch a.goroutineGuardClassifyUnsafeExpr(call.Args[argIdx], handler, rw, ctx) {
					case "rw":
						rw[field.Names[j].Obj] = true
					case "ctx":
						ctx[field.Names[j].Obj] = true
					}
				}
				argIdx++
			}
		}
	}

	// Spans of context.WithoutCancel arguments; a request context derived
	// through WithoutCancel has an independent lifetime and is allowed.
	var detachedSpans [][2]token.Pos
	ast.Inspect(closure.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "WithoutCancel" {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && a.imp.contextPackageIdent(pkg) {
			for _, arg := range call.Args {
				detachedSpans = append(detachedSpans, [2]token.Pos{arg.Pos(), arg.End()})
			}
		}
		return true
	})

	var rwLine token.Pos
	var ctxLine token.Pos
	ast.Inspect(closure.Body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.Ident:
			if goroutineGuardInsideDetachedSpan(n, detachedSpans) {
				break
			}
			if rw[n.Obj] && rwLine == token.NoPos {
				rwLine = n.Pos()
			}
			if ctx[n.Obj] && ctxLine == token.NoPos {
				ctxLine = n.Pos()
			}
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Context" {
				return true
			}
			recv, ok := sel.X.(*ast.Ident)
			if !ok || recv.Obj != handler.request {
				return true
			}
			if goroutineGuardInsideDetachedSpan(n, detachedSpans) {
				return true
			}
			if ctxLine == token.NoPos {
				ctxLine = n.Pos()
			}
		}
		return true
	})

	if rwLine != token.NoPos {
		a.add(rwLine, GoroutineGuardKindHandlerCapturesHTTP,
			"goroutine started in HTTP handler directly captures the handler ResponseWriter; it is invalid after the handler returns")
	}
	if ctxLine != token.NoPos {
		a.add(ctxLine, GoroutineGuardKindHandlerCapturesHTTP,
			"goroutine started in HTTP handler reads the request context (directly or via an alias/argument), which is canceled when the handler returns; use context.WithoutCancel(r.Context()) or context.Background()/TODO(), or wait with WaitGroup before returning")
	}
}

func goroutineGuardInsideDetachedSpan(node ast.Node, spans [][2]token.Pos) bool {
	if node == nil {
		return false
	}
	for _, span := range spans {
		if span[0] <= node.Pos() && node.End() <= span[1] {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Rule c: bare blocking channel sends.
// ---------------------------------------------------------------------------

type goroutineGuardSend struct {
	stmt    *ast.SendStmt
	chanObj *ast.Object
}

// goroutineGuardChanMake records a local `make(chan T, cap)` binding.
type goroutineGuardChanMake struct {
	capacity int      // literal capacity when statically known, otherwise 0
	capExpr  ast.Expr // raw capacity expression; nil for an unbuffered make
	buffered bool
	decl     ast.Node // LHS identifier declaring the channel
}

// goroutineGuardBlockingSendFindings reports bare `ch <- v` sends in the
// goroutine closure that are not protected by a select and are not a provably
// safe buffered hand-off. Recognized safe shapes:
//
//   - a buffered semaphore acquired with `ch <-` and released by a receive
//     (`<-ch`) in the same goroutine;
//   - a buffered channel whose total bare sends across the owning function's
//     goroutines fit a literal capacity. This static count is only trusted
//     when the goroutine is not launched in a loop, because one syntactic go
//     site inside a loop runs once per iteration;
//   - a `make(chan T, len(X))` fan-in launched by one goroutine per element of
//     the same `range X`, with one send per goroutine.
func (a *goroutineGuardFileAnalyzer) goroutineGuardBlockingSendFindings(gs *ast.GoStmt, closureBody, ownerBody *ast.BlockStmt, inLoop bool) {
	if closureBody == nil {
		return
	}
	makers := map[*ast.Object]*goroutineGuardChanMake{}
	if ownerBody != nil {
		goroutineGuardCollectChanMakers(ownerBody, makers)
	}
	goroutineGuardCollectChanMakers(closureBody, makers)

	sends := goroutineGuardBareSends(closureBody)
	closureSends := map[*ast.Object]int{}
	for _, send := range sends {
		if send.chanObj != nil {
			closureSends[send.chanObj]++
		}
	}
	receiveCounts := goroutineGuardChannelReceiveCounts(closureBody)
	ownerSends := goroutineGuardOwnerBareSendCounts(ownerBody)
	owner := a.goroutineGuardOwnerFunc(gs)

	for _, send := range sends {
		if send.chanObj == nil {
			// A selector channel (e.g. s.ch) cannot be proven locally buffered;
			// keep the conservative finding.
			a.add(send.stmt.Pos(), GoroutineGuardKindBlockingSendNoSelect,
				"goroutine performs a bare blocking channel send outside a select; add a ctx.Done()/done-channel/default/timeout escape or use a buffered channel")
			continue
		}
		obj := send.chanObj
		mk, local := makers[obj]
		if local && mk.buffered {
			// Semaphore acquire/release pair: every acquisition send must be
			// matched by at least as many receives (including the deferred
			// release literal). A 2-send/1-receive closure still blocks.
			if closureSends[obj] > 0 && receiveCounts[obj] >= closureSends[obj] {
				continue
			}
			// Literal capacity covering every send launched per iteration.
			// Inside a loop the same go site runs once per iteration. The count
			// is trustworthy only for a channel declared in the innermost loop
			// (fresh per iteration) with no nested repeated loop around the go.
			if mk.capacity > 0 &&
				!a.goroutineGuardChannelSharedAcrossLoop(gs, inLoop, mk) &&
				ownerSends[obj] <= mk.capacity {
				continue
			}
			// len(X) fan-in: the innermost loop must itself be `range X`, there
			// must be a single launch site, and the closure sends once. A
			// nested loop between the range and the go multiplies launches.
			if lenArg, ok := goroutineGuardLenExpr(mk.capExpr); ok &&
				closureSends[obj] == 1 && ownerSends[obj] == 1 {
				if rng, isRange := a.goroutineGuardEnclosingLoop(gs, owner).(*ast.RangeStmt); isRange &&
					goroutineGuardExprEqual(a.fset, lenArg, rng.X) {
					continue
				}
			}
		}
		a.add(send.stmt.Pos(), GoroutineGuardKindBlockingSendNoSelect,
			"goroutine performs a bare blocking channel send outside a select; add a ctx.Done()/done-channel/default/timeout escape or use a buffered channel")
	}
}

// goroutineGuardChannelReceiveCounts counts channel receives anywhere in the
// closure, including inside a deferred release function literal.
func goroutineGuardChannelReceiveCounts(body *ast.BlockStmt) map[*ast.Object]int {
	out := map[*ast.Object]int{}
	if body == nil {
		return out
	}
	ast.Inspect(body, func(node ast.Node) bool {
		recv, ok := node.(*ast.UnaryExpr)
		if !ok || recv.Op != token.ARROW {
			return true
		}
		if ident, ok := recv.X.(*ast.Ident); ok && ident.Obj != nil {
			out[ident.Obj]++
		}
		return true
	})
	return out
}

// goroutineGuardOwnerBareSendCounts counts bare (non-select) sends to each
// channel across the goroutine literals directly launched by ownerBody.
func goroutineGuardOwnerBareSendCounts(ownerBody *ast.BlockStmt) map[*ast.Object]int {
	counts := map[*ast.Object]int{}
	if ownerBody == nil {
		return counts
	}
	ast.Inspect(ownerBody, func(node ast.Node) bool {
		if gs, ok := node.(*ast.GoStmt); ok {
			if fl, ok := gs.Call.Fun.(*ast.FuncLit); ok && fl.Body != nil {
				for _, send := range goroutineGuardBareSends(fl.Body) {
					if send.chanObj != nil {
						counts[send.chanObj]++
					}
				}
			}
		}
		if _, isFunc := node.(*ast.FuncLit); isFunc {
			// Nested goroutines belong to the closure, not to the owner.
			return false
		}
		return true
	})
	return counts
}

func goroutineGuardCollectChanMakers(body *ast.BlockStmt, makers map[*ast.Object]*goroutineGuardChanMake) {
	ast.Inspect(body, func(node ast.Node) bool {
		if _, isFunc := node.(*ast.FuncLit); isFunc {
			return false
		}
		switch n := node.(type) {
		case *ast.AssignStmt:
			for i, rhs := range n.Rhs {
				if i >= len(n.Lhs) {
					continue
				}
				ident, ok := n.Lhs[i].(*ast.Ident)
				if !ok || ident.Obj == nil {
					continue
				}
				if mk, ok := goroutineGuardParseChanMake(rhs); ok {
					mk.decl = ident
					makers[ident.Obj] = mk
				}
			}
		case *ast.ValueSpec:
			for i, value := range n.Values {
				if i >= len(n.Names) {
					continue
				}
				if mk, ok := goroutineGuardParseChanMake(value); ok {
					mk.decl = n.Names[i]
					makers[n.Names[i].Obj] = mk
				}
			}
		}
		return true
	})
}

// goroutineGuardParseChanMake parses a `make(chan T[, cap])` expression.
func goroutineGuardParseChanMake(expr ast.Expr) (*goroutineGuardChanMake, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	fun, ok := call.Fun.(*ast.Ident)
	if !ok || fun.Name != "make" || fun.Obj != nil {
		return nil, false
	}
	if len(call.Args) < 1 {
		return nil, false
	}
	if _, isChan := call.Args[0].(*ast.ChanType); !isChan {
		return nil, false
	}
	mk := &goroutineGuardChanMake{}
	if len(call.Args) >= 2 {
		mk.capExpr = call.Args[1]
		if lit, ok := call.Args[1].(*ast.BasicLit); ok && lit.Kind == token.INT {
			// A literal zero (or negative) capacity is an unbuffered channel;
			// only a positive literal proves a buffer.
			if capacity, err := strconv.Atoi(lit.Value); err == nil && capacity > 0 {
				mk.buffered = true
				mk.capacity = capacity
			}
		} else {
			// A non-literal capacity expression (constant, len(...), ...) is
			// assumed positive; structural fan-in/semaphore checks still apply.
			mk.buffered = true
		}
	}
	return mk, true
}

// goroutineGuardLenExpr returns the argument of a `len(x)` capacity expression.
func goroutineGuardLenExpr(expr ast.Expr) (ast.Expr, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil, false
	}
	fun, ok := call.Fun.(*ast.Ident)
	if !ok || fun.Name != "len" || fun.Obj != nil {
		return nil, false
	}
	return call.Args[0], true
}

func goroutineGuardExprEqual(fset *token.FileSet, x, y ast.Expr) bool {
	var bx, by strings.Builder
	if err := printer.Fprint(&bx, fset, x); err != nil {
		return false
	}
	if err := printer.Fprint(&by, fset, y); err != nil {
		return false
	}
	return bx.String() == by.String()
}

// goroutineGuardBareSends returns send statements that are not the
// communication clause of a select. Sends in a select case body are still
// blocking and are reported.
func goroutineGuardBareSends(body *ast.BlockStmt) []*goroutineGuardSend {
	var out []*goroutineGuardSend
	var walkStmt func(stmt ast.Stmt, inSelect bool)

	recordSend := func(send *ast.SendStmt, inSelect bool) {
		if inSelect {
			return
		}
		info := &goroutineGuardSend{stmt: send}
		if ident, ok := send.Chan.(*ast.Ident); ok {
			info.chanObj = ident.Obj
		}
		out = append(out, info)
	}

	walkStmt = func(stmt ast.Stmt, inSelect bool) {
		switch s := stmt.(type) {
		case *ast.SendStmt:
			recordSend(s, inSelect)
		case *ast.BlockStmt:
			for _, inner := range s.List {
				walkStmt(inner, inSelect)
			}
		case *ast.IfStmt:
			walkStmt(s.Init, inSelect)
			for _, inner := range s.Body.List {
				walkStmt(inner, inSelect)
			}
			switch e := s.Else.(type) {
			case *ast.BlockStmt:
				for _, inner := range e.List {
					walkStmt(inner, inSelect)
				}
			case *ast.IfStmt:
				walkStmt(e, inSelect)
			}
		case *ast.ForStmt:
			walkStmt(s.Init, inSelect)
			for _, inner := range s.Body.List {
				walkStmt(inner, inSelect)
			}
			walkStmt(s.Post, inSelect)
		case *ast.RangeStmt:
			for _, inner := range s.Body.List {
				walkStmt(inner, inSelect)
			}
		case *ast.SwitchStmt:
			walkStmt(s.Init, inSelect)
			goroutineGuardWalkCaseBodies(s.Body, inSelect, walkStmt)
		case *ast.TypeSwitchStmt:
			walkStmt(s.Init, inSelect)
			goroutineGuardWalkCaseBodies(s.Body, inSelect, walkStmt)
		case *ast.SelectStmt:
			for _, comm := range s.Body.List {
				clause, ok := comm.(*ast.CommClause)
				if !ok {
					continue
				}
				// The clause communication (including `case ch <- v`) is
				// protected by the select.
				walkStmt(clause.Comm, true)
				for _, inner := range clause.Body {
					walkStmt(inner, false)
				}
			}
		case *ast.LabeledStmt:
			walkStmt(s.Stmt, inSelect)
		case *ast.GoStmt:
			// A nested goroutine is analyzed when its own GoStmt is visited;
			// do not treat its closure sends as the current closure's.
			return
		case *ast.DeferStmt:
			return
		}
	}

	for _, stmt := range body.List {
		walkStmt(stmt, false)
	}
	return out
}

func goroutineGuardWalkCaseBodies(body *ast.BlockStmt, inSelect bool, walk func(ast.Stmt, bool)) {
	if body == nil {
		return
	}
	for _, item := range body.List {
		clause, ok := item.(*ast.CaseClause)
		if !ok {
			continue
		}
		for _, inner := range clause.Body {
			walk(inner, inSelect)
		}
	}
}

// ---------------------------------------------------------------------------
// Directory scan and baseline evaluation.
// ---------------------------------------------------------------------------

// GoroutineGuardFindRepoRoot walks upward from the working directory until it
// finds the repository root (the directory containing both extensions/ and
// tools/httpguard/). os.Getwd keeps this working under -trimpath.
func GoroutineGuardFindRepoRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	dir := wd
	for {
		if goroutineGuardIsDir(filepath.Join(dir, "extensions")) &&
			goroutineGuardIsDir(filepath.Join(dir, "tools", "httpguard")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return wd
		}
		dir = parent
	}
}

func goroutineGuardIsDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// GoroutineGuardScanExtensionsDir walks extensions/ under repoRoot and returns
// findings for all non-test Go files. Helper functions declared in other
// non-test files of the same package directory are resolved.
func GoroutineGuardScanExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	type parsedFile struct {
		rel  string
		path string
		fset *token.FileSet
		file *ast.File
	}
	byDir := map[string][]parsedFile{}
	checked := 0

	err := filepath.WalkDir(extRoot, func(path string, d fs.DirEntry, walkErr error) error {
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
		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, rel, src, 0)
		if err != nil {
			return err
		}
		checked++
		dir := filepath.Dir(rel)
		byDir[dir] = append(byDir[dir], parsedFile{rel: rel, path: path, fset: fset, file: file})
		return nil
	})
	if err != nil {
		return nil, checked, err
	}

	var findings []Finding
	dirs := make([]string, 0, len(byDir))
	for dir := range byDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		files := byDir[dir]
		helpers := map[string]*goroutineGuardHelper{}
		for _, pf := range files {
			for name, helper := range goroutineGuardIndexHelpers(pf.file, pf.fset, pf.rel) {
				helpers[name] = helper
			}
		}
		for _, pf := range files {
			a := goroutineGuardNewAnalyzer(pf.rel, pf.fset, pf.file, helpers)
			a.analyze()
			findings = append(findings, a.findings...)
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

// GoroutineGuardEvaluateBaseline compares scanned findings against the
// shrink-only baseline. Over-baseline files block. Files that improved below
// their baseline are returned as non-blocking notices, matching the package's
// EvaluateBaseline contract: a count under its allowance merges, and the
// baseline can be tightened later with the update variable.
func GoroutineGuardEvaluateBaseline(findings []Finding, baseline map[string]int) (problems []string, notices []string) {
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
				"%s: found %d goroutine lifecycle finding(s), baseline allows %d (%s); stop the goroutine with a context/done channel or select, detach request lifetime with context.WithoutCancel, or synchronize it with WaitGroup.Wait before returning",
				file, got, limit, strings.Join(details, "; ")))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_GOROUTINEGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, GoroutineGuardBaselineFilename))
		}
	}
	return problems, notices
}

// GoroutineGuardBaselineDelta enforces the per-key shrink-only ratchet against
// a previous baseline. No key may be added and no count may rise. When the
// baseline file did not exist at the base ref, the introducing ratchet starts
// free and callers skip the delta.
func GoroutineGuardBaselineDelta(prev, next map[string]int) []string {
	var problems []string
	var keys []string
	for file := range next {
		keys = append(keys, file)
	}
	sort.Strings(keys)
	for _, file := range keys {
		before, existed := prev[file]
		if !existed {
			problems = append(problems, fmt.Sprintf(
				"%s: new baseline key %q is not allowed by the shrink-only ratchet; keep the finding fixed instead of adding a new allowance",
				GoroutineGuardBaselineFilename, file))
			continue
		}
		if next[file] > before {
			problems = append(problems, fmt.Sprintf(
				"%s: baseline count for %s may not rise from %d to %d",
				GoroutineGuardBaselineFilename, file, before, next[file]))
		}
	}
	return problems
}
