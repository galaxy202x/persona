// xssguard.go implements a cross-extension AST gate for high-confidence
// cross-site scripting sinks: unsafe html/template trust casts, text/template
// rendering into HTML HTTP responses, and unescaped dynamic writes into
// text/html responses. It only trusts real import paths and resolves local
// shadowing through go/ast object resolution.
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

// xssGuardBaselineFilename is the shrink-only baseline for XSS sinks.
const xssGuardBaselineFilename = "insecure_xss_baseline.json"

// xssGuardBaselinePath is the repository-relative baseline path.
const xssGuardBaselinePath = "tools/httpguard/" + xssGuardBaselineFilename

// xssGuardBaselineDescription explains the baseline in its JSON header.
const xssGuardBaselineDescription = "Shrink-only baseline of high-confidence XSS sinks in extensions/ non-test Go code: html/template trust casts of dynamic values (template.HTML/JS/JSStr/CSS/HTMLAttr/URL/Srcset), text/template execution into a text/html HTTP response writer (directly or through a buffer flushed to it), and unescaped dynamic fmt/io/Write output into a text/html response. Counts may stay the same or decrease, never increase; files not listed allow 0. Prefer html/template autoescaping, html.EscapeString/url.QueryEscape/url.PathEscape, or json.Marshal at the sink. Entries retained here are intentional trust boundaries (for example HTML serialized by an HTML parser/renderer) or live in avoided/open-PR directories."

const (
	xssGuardHTMLTemplatePath = "html/template"
	xssGuardTextTemplatePath = "text/template"
	xssGuardNetHTTPPath      = "net/http"
	xssGuardHTMLPath         = "html"
	xssGuardURLPath          = "net/url"
	xssGuardJSONPath         = "encoding/json"
	xssGuardFmtPath          = "fmt"
	xssGuardIOPath           = "io"
)

// Finding kinds reported by the XSS gate.
const (
	xssGuardKindUnsafeTrustCast  FindingKind = "xss_unsafe_template_trust_cast"
	xssGuardKindTextTemplateHTML FindingKind = "xss_text_template_html_response"
	xssGuardKindUnescapedWrite   FindingKind = "xss_unescaped_html_response_write"
)

const (
	xssGuardTemplateText = "text"
	xssGuardTemplateHTML = "html"
)

// xssGuardTrustFuncs are html/template conversion constructors that mark a
// string as already-safe content of a specific context.
var xssGuardTrustFuncs = map[string]bool{
	"HTML":     true,
	"JS":       true,
	"JSStr":    true,
	"CSS":      true,
	"HTMLAttr": true,
	"URL":      true,
	"Srcset":   true,
}

// xssGuardStringEscapeFuncs are the real package functions the gate treats as
// HTML-safe encoders. The package path is part of the key so a same-named
// helper in another package is never trusted.
var xssGuardStringEscapeFuncs = map[string]map[string]bool{
	xssGuardHTMLPath:         {"EscapeString": true},
	xssGuardHTMLTemplatePath: {"HTMLEscapeString": true},
	xssGuardURLPath:          {"QueryEscape": true, "PathEscape": true},
	xssGuardJSONPath:         {"Marshal": true},
}

// xssGuardNumericTypes are built-in integer/bool type names that cannot carry
// HTML markup when formatted.
var xssGuardNumericTypes = map[string]bool{
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"uintptr": true, "byte": true, "rune": true,
	"float32": true, "float64": true, "complex64": true, "complex128": true,
	"bool": true,
}

// xssGuardImportInfo records the real import aliases and dot imports of a file.
type xssGuardImportInfo struct {
	aliases map[string]string
	dot     map[string]bool
}

// xssGuardPackageIndex holds package-level constant and template-variable
// information shared by files in one directory/package.
type xssGuardPackageIndex struct {
	// stringConsts maps a package-level string constant name to its evaluated
	// value. The value is stored so callers can reason about constants that
	// define response headers (for example a Content-Type literal).
	stringConsts map[string]string
	templates    map[string]string
}

// xssGuardVarCat is the flow-sensitive safety category of a local variable.
type xssGuardVarCat int

const (
	xssCatUnknown xssGuardVarCat = iota
	xssCatStatic
	xssCatEscaped
	xssCatNumeric
	xssCatBuffer
	xssCatWriter
)

// xssGuardAnalyzer carries per-file state and the accumulated findings.
type xssGuardAnalyzer struct {
	fset     *token.FileSet
	relPath  string
	file     *ast.File
	imp      xssGuardImportInfo
	pkg      *xssGuardPackageIndex
	findings []Finding
}

// xssGuardScanFile parses one source buffer and returns XSS findings. The
// scanner only uses same-file declarations for static constant resolution;
// directory scans supply cross-file package constants and template vars.
func xssGuardScanFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	imp := xssGuardCollectImports(file)
	idx := xssGuardBuildPackageIndex([]*ast.File{file})
	a := &xssGuardAnalyzer{
		fset: fset, relPath: relPath, file: file, imp: imp, pkg: idx,
	}
	a.scan()
	return a.findings, nil
}

// xssGuardScanExtensionsDir walks repoRoot/extensions and returns findings for
// every non-test Go file outside testdata and other skipped directories.
func xssGuardScanExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	type parsedFile struct {
		relPath string
		dir     string
		fset    *token.FileSet
		file    *ast.File
	}
	byDir := map[string][]*parsedFile{}
	var checked int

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
		dir := filepath.Dir(p)
		byDir[dir] = append(byDir[dir], &parsedFile{relPath: rel, dir: dir, fset: fset, file: file})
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
		astFiles := make([]*ast.File, 0, len(files))
		for _, pf := range files {
			astFiles = append(astFiles, pf.file)
		}
		idx := xssGuardBuildPackageIndex(astFiles)
		for _, pf := range files {
			imp := xssGuardCollectImports(pf.file)
			a := &xssGuardAnalyzer{
				fset: pf.fset, relPath: pf.relPath, file: pf.file, imp: imp, pkg: idx,
			}
			a.scan()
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

// xssGuardCollectImports records every import alias and dot import by path.
func xssGuardCollectImports(file *ast.File) xssGuardImportInfo {
	info := xssGuardImportInfo{aliases: map[string]string{}, dot: map[string]bool{}}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if spec.Name == nil {
			base := path
			if i := strings.LastIndex(base, "/"); i >= 0 {
				base = base[i+1:]
			}
			info.aliases[base] = path
			continue
		}
		switch spec.Name.Name {
		case "_":
			continue
		case ".":
			info.dot[path] = true
		default:
			info.aliases[spec.Name.Name] = path
		}
	}
	return info
}

// xssGuardIsPackageSelector reports whether X resolves to the named import.
// A non-nil Obj means the qualifier is shadowed by a local/package declaration.
func (imp xssGuardImportInfo) xssGuardIsPackageSelector(x *ast.Ident, path string) bool {
	if x == nil || x.Obj != nil {
		return false
	}
	return imp.aliases[x.Name] == path
}

// xssGuardBuildPackageIndex collects package-level string constants and
// template variables across one package directory.
func xssGuardBuildPackageIndex(files []*ast.File) *xssGuardPackageIndex {
	idx := &xssGuardPackageIndex{
		stringConsts: map[string]string{},
		templates:    map[string]string{},
	}
	// First pass: record raw constant expressions and template declarations.
	type rawConst struct {
		expr ast.Expr
	}
	constExprs := map[string]ast.Expr{}
	for _, file := range files {
		imp := xssGuardCollectImports(file)
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			switch gen.Tok {
			case token.CONST:
				for _, spec := range gen.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						expr := xssGuardSpecValue(vs, i)
						if expr == nil {
							continue
						}
						if vs.Type != nil && !xssGuardTypeNameIsString(vs.Type) {
							continue
						}
						constExprs[name.Name] = expr
					}
				}
			case token.VAR:
				for _, spec := range gen.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						expr := xssGuardSpecValue(vs, i)
						kind := ""
						if expr != nil {
							kind = xssGuardClassifyTemplateExpr(expr, imp)
						}
						if kind == "" {
							kind = xssGuardTemplateTypeKind(vs.Type, imp)
						}
						if kind != "" {
							idx.templates[name.Name] = kind
						}
					}
				}
			}
		}
	}
	// Fixed-point evaluation so constant expressions may reference other
	// package-level string constants (including forward/cross-file refs).
	values := map[string]string{}
	for round := 0; round <= len(constExprs); round++ {
		grew := false
		for name, expr := range constExprs {
			if _, done := values[name]; done {
				continue
			}
			if v, ok := xssGuardEvalConstString(expr, values); ok {
				values[name] = v
				grew = true
			}
		}
		if !grew {
			break
		}
	}
	for name, v := range values {
		idx.stringConsts[name] = v
	}
	return idx
}

// xssGuardEvalConstString evaluates a package-level constant expression made
// of string literals, parentheses, concatenation and references to other
// already-evaluated package constants.
func xssGuardEvalConstString(expr ast.Expr, values map[string]string) (string, bool) {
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
	case *ast.ParenExpr:
		return xssGuardEvalConstString(e.X, values)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		l, lok := xssGuardEvalConstString(e.X, values)
		r, rok := xssGuardEvalConstString(e.Y, values)
		if !lok || !rok {
			return "", false
		}
		return l + r, true
	case *ast.Ident:
		if v, ok := values[e.Name]; ok {
			return v, true
		}
	}
	return "", false
}

// xssGuardSpecValue returns the i-th value expression of a ValueSpec, matching
// names to values by index when present.
func xssGuardSpecValue(vs *ast.ValueSpec, i int) ast.Expr {
	if len(vs.Values) == 0 {
		return nil
	}
	if len(vs.Values) == len(vs.Names) {
		if i < len(vs.Values) {
			return vs.Values[i]
		}
		return nil
	}
	// A single multi-valued expression (e.g. template.Must(...)) applies to all.
	if len(vs.Values) == 1 {
		return vs.Values[0]
	}
	return nil
}

func xssGuardTypeNameIsString(t ast.Expr) bool {
	id, ok := t.(*ast.Ident)
	return ok && id.Name == "string"
}

// xssGuardIsStaticStringExpr recognizes string literals, parenthesized
// concatenations of them, and package/local string constants reachable through
// the optional analyzer.
func xssGuardIsStaticStringExpr(expr ast.Expr, a *xssGuardAnalyzer) bool {
	_, ok := xssGuardStaticStringValue(expr, a)
	return ok
}

func xssGuardStaticStringValue(expr ast.Expr, a *xssGuardAnalyzer) (string, bool) {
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
	case *ast.ParenExpr:
		return xssGuardStaticStringValue(e.X, a)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		l, lok := xssGuardStaticStringValue(e.X, a)
		r, rok := xssGuardStaticStringValue(e.Y, a)
		if !lok || !rok {
			return "", false
		}
		return l + r, true
	case *ast.Ident:
		if a != nil {
			// Same-file const objects (package-level or local) resolve first.
			if e.Obj != nil && e.Obj.Kind == ast.Con {
				if v, ok := a.xssGuardConstString(e); ok {
					return v, true
				}
			}
			// Cross-file package constants are unresolved by the parser and
			// have Obj == nil. A non-nil Obj marks a local shadowing variable,
			// which must never be treated as a package constant.
			if e.Obj == nil && a.pkg != nil {
				if v, ok := a.pkg.stringConsts[e.Name]; ok {
					return v, true
				}
			}
		}
		return "", false
	}
	return "", false
}

// xssGuardConstString resolves a constant identifier declared in this file.
func (a *xssGuardAnalyzer) xssGuardConstString(id *ast.Ident) (string, bool) {
	if id == nil || id.Obj == nil || id.Obj.Kind != ast.Con {
		return "", false
	}
	vs, ok := id.Obj.Decl.(*ast.ValueSpec)
	if !ok {
		return "", false
	}
	for i, name := range vs.Names {
		if name.Name != id.Name {
			continue
		}
		expr := xssGuardSpecValue(vs, i)
		if expr == nil {
			return "", false
		}
		if vs.Type != nil && !xssGuardTypeNameIsString(vs.Type) {
			return "", false
		}
		// Resolve references to other package constants through the index;
		// Obj.Kind == Con guarantees this identifier itself is a constant,
		// never a shadowing dynamic variable.
		values := map[string]string{}
		if a.pkg != nil {
			values = a.pkg.stringConsts
		}
		if v, ok := xssGuardEvalConstString(expr, values); ok {
			return v, true
		}
	}
	return "", false
}

func (a *xssGuardAnalyzer) xssGuardStaticString(expr ast.Expr) (string, bool) {
	return xssGuardStaticStringValue(expr, a)
}

// scan runs file-wide rule (a) and per-function rules (b)/(c).
func (a *xssGuardAnalyzer) scan() {
	a.scanTrustCasts()
	for _, decl := range a.file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			ctx := a.xssGuardNewFuncCtx(d.Type, d.Body)
			ctx.xssGuardWalkBlock(d.Body, ctx.xssGuardParamEnv(d.Type))
		case *ast.GenDecl:
			// Package-level variable initializers may contain handler
			// closures (for example var h = http.HandlerFunc(func(...){...})).
			ast.Inspect(d, func(n ast.Node) bool {
				if lit, ok := n.(*ast.FuncLit); ok {
					a.xssGuardAnalyzeFuncLit(lit)
					return false
				}
				return true
			})
		}
	}
}

// xssGuardAnalyzeFuncLit analyzes a closure as an independent function with
// its own writer/header state; nested function literals do not leak state
// into the enclosing context.
func (a *xssGuardAnalyzer) xssGuardAnalyzeFuncLit(lit *ast.FuncLit) {
	if lit == nil || lit.Body == nil {
		return
	}
	ctx := a.xssGuardNewFuncCtx(lit.Type, lit.Body)
	ctx.xssGuardWalkBlock(lit.Body, ctx.xssGuardParamEnv(lit.Type))
}

// xssGuardScanTrustCasts implements rule (a).
func (a *xssGuardAnalyzer) scanTrustCasts() {
	ast.Inspect(a.file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		var fnName string
		isHTMLTemplate := false
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			if id, ok := fun.X.(*ast.Ident); ok && a.imp.xssGuardIsPackageSelector(id, xssGuardHTMLTemplatePath) {
				if xssGuardTrustFuncs[fun.Sel.Name] {
					fnName = fun.Sel.Name
					isHTMLTemplate = true
				}
			}
		case *ast.Ident:
			if fun.Obj == nil && a.imp.dot[xssGuardHTMLTemplatePath] && xssGuardTrustFuncs[fun.Name] {
				fnName = fun.Name
				isHTMLTemplate = true
			}
		}
		if !isHTMLTemplate {
			return true
		}
		if xssGuardIsStaticStringExpr(call.Args[0], a) {
			return true
		}
		a.addFinding(call.Pos(), xssGuardKindUnsafeTrustCast,
			fmt.Sprintf("html/template.%s converts a dynamic string to trusted HTML context", fnName))
		return true
	})
}

// xssGuardFuncCtx is one analyzed function body.
type xssGuardFuncCtx struct {
	a               *xssGuardAnalyzer
	body            *ast.BlockStmt
	writers         map[string]bool
	headerVars      map[string]bool
	templates       map[string]string
	buffers         map[string]bool
	flush           map[string]bool
	textTmplBuffers map[string]bool
	servesHTML      *bool
}

// xssGuardInspectNoLit walks a function body but does not descend into nested
// function literals, which are analyzed as independent contexts.
func xssGuardInspectNoLit(node ast.Node, fn func(ast.Node) bool) {
	ast.Inspect(node, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		return fn(n)
	})
}

func (a *xssGuardAnalyzer) xssGuardNewFuncCtx(ft *ast.FuncType, body *ast.BlockStmt) *xssGuardFuncCtx {
	ctx := &xssGuardFuncCtx{
		a:               a,
		body:            body,
		writers:         map[string]bool{},
		headerVars:      map[string]bool{},
		templates:       map[string]string{},
		buffers:         map[string]bool{},
		flush:           map[string]bool{},
		textTmplBuffers: map[string]bool{},
	}
	for _, field := range ft.Params.List {
		for _, name := range field.Names {
			if xssGuardIsResponseWriterType(field.Type, a.imp) {
				ctx.writers[name.Name] = true
			}
			if kind := xssGuardTemplateTypeKind(field.Type, a.imp); kind != "" {
				ctx.templates[name.Name] = kind
			}
		}
	}
	// Collect writer aliases, buffer variables and template variables from
	// assignments and declarations. Nested function literals are excluded.
	xssGuardInspectNoLit(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || i >= len(node.Rhs) {
					continue
				}
				rhs := node.Rhs[i]
				if wid, ok := xssGuardUnwrapIdent(rhs); ok && ctx.writers[wid.Name] {
					ctx.writers[id.Name] = true
				}
				if xssGuardIsBufferExpr(rhs) {
					ctx.buffers[id.Name] = true
				}
				if kind := xssGuardClassifyTemplateExpr(rhs, a.imp); kind != "" {
					ctx.templates[id.Name] = kind
				}
			}
		case *ast.DeclStmt:
			gen, ok := node.Decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				break
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					expr := xssGuardSpecValue(vs, i)
					if expr != nil && xssGuardIsBufferExpr(expr) {
						ctx.buffers[name.Name] = true
					} else if expr == nil && xssGuardTypeNameIs(vs.Type, "Buffer", "Builder") {
						ctx.buffers[name.Name] = true
					}
					if expr != nil {
						if kind := xssGuardClassifyTemplateExpr(expr, a.imp); kind != "" {
							ctx.templates[name.Name] = kind
						}
					}
					if kind := xssGuardTemplateTypeKind(vs.Type, a.imp); kind != "" {
						ctx.templates[name.Name] = kind
					}
				}
			}
		}
		return true
	})
	// Second pass: header maps obtained from a response writer, after writer
	// aliases above are known.
	xssGuardInspectNoLit(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || i >= len(node.Rhs) {
					continue
				}
				if xssGuardIsResponseHeaderCall(node.Rhs[i], ctx.writers) {
					ctx.headerVars[id.Name] = true
				}
			}
		case *ast.DeclStmt:
			gen, ok := node.Decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				return true
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if expr := xssGuardSpecValue(vs, i); expr != nil &&
						xssGuardIsResponseHeaderCall(expr, ctx.writers) {
						ctx.headerVars[name.Name] = true
					}
				}
			}
		}
		return true
	})
	// Buffer -> ResponseWriter flushes, computed once for rule (b).
	xssGuardInspectNoLit(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		// A buffer that is the target of a text/template execution is owned by
		// rule (b); rule (c) only deduplicates a pure read of exactly that
		// buffer.
		if (sel.Sel.Name == "Execute" || sel.Sel.Name == "ExecuteTemplate") && len(call.Args) > 0 {
			if recv, ok := sel.X.(*ast.Ident); ok && ctx.xssGuardTemplateKindOf(recv) == xssGuardTemplateText {
				if buf, ok := xssGuardUnwrapIdent(call.Args[0]); ok && ctx.buffers[buf.Name] {
					ctx.textTmplBuffers[buf.Name] = true
				}
			}
		}
		// b.WriteTo(w)
		if sel.Sel.Name == "WriteTo" && len(call.Args) == 1 {
			if buf, ok := sel.X.(*ast.Ident); ok && ctx.buffers[buf.Name] {
				if w, ok := xssGuardUnwrapIdent(call.Args[0]); ok && ctx.writers[w.Name] {
					ctx.flush[buf.Name] = true
				}
			}
		}
		// Method calls on the writer: w.Write(b.Bytes()), w.Write([]byte(...)).
		if w, ok := sel.X.(*ast.Ident); ok && ctx.writers[w.Name] {
			for _, arg := range call.Args {
				xssGuardMarkBufferReads(arg, ctx)
			}
		}
		// Function calls whose first argument is the writer: io.Copy(w,b),
		// io.WriteString(w, b.String()), fmt.Fprint*(w, b.String()).
		if len(call.Args) >= 1 {
			if w, ok := xssGuardUnwrapIdent(call.Args[0]); ok && ctx.writers[w.Name] {
				for _, arg := range call.Args[1:] {
					xssGuardMarkBufferReads(arg, ctx)
				}
			}
		}
		return true
	})
	return ctx
}

// xssGuardIsResponseHeaderCall reports whether expr is w.Header() for a known
// response writer (including a writer alias).
func xssGuardIsResponseHeaderCall(expr ast.Expr, writers map[string]bool) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Header" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && writers[id.Name]
}

// xssGuardTemplateKindOf resolves a template variable's kind from local
// assignments/parameters or, only when the identifier resolves to a
// package-level variable, the package index. A local that shadows a
// same-named package-level template must not inherit its kind.
func (ctx *xssGuardFuncCtx) xssGuardTemplateKindOf(recv *ast.Ident) string {
	if recv == nil {
		return ""
	}
	if kind := ctx.templates[recv.Name]; kind != "" {
		return kind
	}
	if !ctx.a.xssGuardResolvesPackageLevel(recv) {
		return ""
	}
	if ctx.a.pkg != nil {
		return ctx.a.pkg.templates[recv.Name]
	}
	return ""
}

// xssGuardResolvesPackageLevel reports whether ident is unresolved by the
// per-file parser (cross-file package-level) or resolves to a ValueSpec
// declared directly in a file-level GenDecl.
func (a *xssGuardAnalyzer) xssGuardResolvesPackageLevel(id *ast.Ident) bool {
	if id == nil {
		return false
	}
	if id.Obj == nil {
		return true
	}
	vs, ok := id.Obj.Decl.(*ast.ValueSpec)
	if !ok {
		return false
	}
	for _, decl := range a.file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			if candidate, ok := spec.(*ast.ValueSpec); ok && candidate == vs {
				return true
			}
		}
	}
	return false
}

// xssGuardPureTextBufferRead reports whether expr is exactly a Bytes() or
// String() read of a buffer that was written by a text/template execution.
// A read embedded in a concatenation or any larger expression returns false,
// so additional dynamic content is still reported by rule (c).
func (ctx *xssGuardFuncCtx) xssGuardPureTextBufferRead(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || !ctx.textTmplBuffers[id.Name] {
		return false
	}
	return sel.Sel.Name == "Bytes" || sel.Sel.Name == "String"
}

// xssGuardMarkBufferReads marks every known buffer whose Bytes()/String()
// value is read inside expr as flushed to the response writer.
func xssGuardMarkBufferReads(expr ast.Expr, ctx *xssGuardFuncCtx) {
	if expr == nil {
		return
	}
	if id, ok := xssGuardUnwrapIdent(expr); ok && ctx.buffers[id.Name] {
		ctx.flush[id.Name] = true
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || !ctx.buffers[id.Name] {
			return true
		}
		if sel.Sel.Name == "Bytes" || sel.Sel.Name == "String" {
			ctx.flush[id.Name] = true
		}
		return true
	})
}

func xssGuardIsResponseWriterType(expr ast.Expr, imp xssGuardImportInfo) bool {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return xssGuardIsResponseWriterType(t.X, imp)
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		return ok && imp.xssGuardIsPackageSelector(id, xssGuardNetHTTPPath) && t.Sel.Name == "ResponseWriter"
	case *ast.Ident:
		return t.Name == "ResponseWriter" && imp.dot[xssGuardNetHTTPPath] && t.Obj == nil
	}
	return false
}

func xssGuardIsBufferExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return xssGuardIsBufferExpr(e.X)
		}
		return false
	case *ast.CompositeLit:
		return xssGuardTypeNameIs(e.Type, "Buffer", "Builder")
	case *ast.CallExpr:
		switch fun := e.Fun.(type) {
		case *ast.SelectorExpr:
			if id, ok := fun.X.(*ast.Ident); ok && (id.Name == "bytes" || id.Name == "strings") {
				return fun.Sel.Name == "NewBuffer" || fun.Sel.Name == "NewBufferString"
			}
		}
	}
	return false
}

// xssGuardUnwrapIdent returns the identifier behind a trivial reference such
// as &w or w (a unary address-of is common when passing a buffer to Execute).
func xssGuardUnwrapIdent(expr ast.Expr) (*ast.Ident, bool) {
	switch e := expr.(type) {
	case *ast.Ident:
		return e, true
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return xssGuardUnwrapIdent(e.X)
		}
	}
	return nil, false
}

func xssGuardTypeNameIs(expr ast.Expr, names ...string) bool {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		for _, n := range names {
			if t.Sel.Name == n {
				return true
			}
		}
	case *ast.Ident:
		for _, n := range names {
			if t.Name == n {
				return true
			}
		}
	}
	return false
}

// xssGuardTemplateTypeKind resolves an explicit *template.Template field or
// parameter type to the template package that declared it.
func xssGuardTemplateTypeKind(expr ast.Expr, imp xssGuardImportInfo) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return xssGuardTemplateTypeKind(t.X, imp)
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		if !ok || id.Obj != nil || t.Sel.Name != "Template" {
			return ""
		}
		switch imp.aliases[id.Name] {
		case xssGuardTextTemplatePath:
			return xssGuardTemplateText
		case xssGuardHTMLTemplatePath:
			return xssGuardTemplateHTML
		}
	}
	return ""
}

// xssGuardTemplateConstructorNames are package-level template constructors.
var xssGuardTemplateConstructorNames = map[string]bool{
	"New": true, "Must": true, "ParseFiles": true, "ParseFS": true, "ParseGlob": true,
}

// xssGuardClassifyTemplateExpr returns "text" or "html" when the expression
// constructs a template from one of the template packages.
func xssGuardClassifyTemplateExpr(expr ast.Expr, imp xssGuardImportInfo) string {
	kind := ""
	ast.Inspect(expr, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			id, ok := fun.X.(*ast.Ident)
			if !ok || id.Obj != nil || !xssGuardTemplateConstructorNames[fun.Sel.Name] {
				return true
			}
			switch imp.aliases[id.Name] {
			case xssGuardTextTemplatePath:
				kind = xssGuardTemplateText
			case xssGuardHTMLTemplatePath:
				kind = xssGuardTemplateHTML
			}
		case *ast.Ident:
			if fun.Obj != nil || !xssGuardTemplateConstructorNames[fun.Name] {
				return true
			}
			if imp.dot[xssGuardTextTemplatePath] {
				kind = xssGuardTemplateText
			} else if imp.dot[xssGuardHTMLTemplatePath] {
				kind = xssGuardTemplateHTML
			}
		}
		return true
	})
	return kind
}

// xssGuardWalkBlock walks statements in order with branch-merged variable
// categories. It treats function literals as nested independent functions.
func (ctx *xssGuardFuncCtx) xssGuardWalkBlock(block *ast.BlockStmt, env map[string]xssGuardVarCat) {
	if block == nil {
		return
	}
	for _, stmt := range block.List {
		ctx.xssGuardWalkStmt(stmt, env)
	}
}

func (ctx *xssGuardFuncCtx) xssGuardWalkStmt(stmt ast.Stmt, env map[string]xssGuardVarCat) {
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		ctx.xssGuardWalkBlock(s, env)
	case *ast.AssignStmt:
		for _, rhs := range s.Rhs {
			ctx.xssGuardCheckExprCalls(rhs, env)
		}
		ctx.xssGuardBindAssign(s, env)
	case *ast.DeclStmt:
		gen, ok := s.Decl.(*ast.GenDecl)
		if !ok {
			return
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, v := range vs.Values {
				ctx.xssGuardCheckExprCalls(v, env)
			}
			ctx.xssGuardBindValueSpec(vs, env)
		}
	case *ast.ExprStmt:
		ctx.xssGuardCheckExprCalls(s.X, env)
	case *ast.ReturnStmt:
		for _, e := range s.Results {
			ctx.xssGuardCheckExprCalls(e, env)
		}
	case *ast.GoStmt:
		ctx.xssGuardCheckExprCalls(s.Call, env)
	case *ast.DeferStmt:
		ctx.xssGuardCheckExprCalls(s.Call, env)
	case *ast.SendStmt:
		ctx.xssGuardCheckExprCalls(s.Chan, env)
		ctx.xssGuardCheckExprCalls(s.Value, env)
	case *ast.IfStmt:
		if s.Init != nil {
			ctx.xssGuardWalkStmt(s.Init, env)
		}
		ctx.xssGuardCheckExprCalls(s.Cond, env)
		thenEnv := xssGuardCloneEnv(env)
		ctx.xssGuardWalkBlock(s.Body, thenEnv)
		var elseEnv map[string]xssGuardVarCat
		if s.Else != nil {
			elseEnv = xssGuardCloneEnv(env)
			ctx.xssGuardWalkStmt(s.Else, elseEnv)
		} else {
			elseEnv = xssGuardCloneEnv(env)
		}
		xssGuardMergeEnv(env, thenEnv, elseEnv)
	case *ast.ForStmt:
		outer := xssGuardCloneEnv(env)
		initEnv := xssGuardCloneEnv(env)
		initDeclared := map[string]bool{}
		if s.Init != nil {
			ctx.xssGuardWalkStmt(s.Init, initEnv)
			initDeclared = xssGuardLoopInitDeclaredNames(s.Init)
		}
		ctx.xssGuardCheckExprCalls(s.Cond, initEnv)
		bodyEnv := xssGuardCloneEnv(initEnv)
		// Loop back-edge: variables assigned in the body or post statement are
		// tainted before analyzing the body only when an assignment RHS is
		// unsafe. A value always produced by an encoder stays safe.
		for name := range ctx.xssGuardLoopTaint(initEnv, s.Body, s.Post) {
			bodyEnv[name] = xssCatUnknown
		}
		ctx.xssGuardWalkBlock(s.Body, bodyEnv)
		if s.Post != nil {
			ctx.xssGuardWalkStmt(s.Post, bodyEnv)
		}
		// The init state represents zero iterations; join it with the state
		// after a body iteration. Init-declared names are scoped to the loop and
		// shadow outer names, so restore or drop them before writing back.
		merged := xssGuardCloneEnv(initEnv)
		xssGuardMergeEnv(merged, initEnv, bodyEnv)
		for name := range initDeclared {
			if orig, ok := outer[name]; ok {
				merged[name] = orig
			} else {
				delete(merged, name)
			}
		}
		for name := range env {
			delete(env, name)
		}
		for name, cat := range merged {
			env[name] = cat
		}
	case *ast.RangeStmt:
		ctx.xssGuardCheckExprCalls(s.X, env)
		rangeNames := xssGuardRangeLHSNames(s)
		bodyEnv := xssGuardCloneEnv(env)
		// Range elements are dynamic. Seed the names before the loop fixed-point
		// analysis so a copy chain from a range variable into another carried
		// variable is tainted across iterations.
		for name := range rangeNames {
			bodyEnv[name] = xssCatUnknown
		}
		for name := range ctx.xssGuardLoopTaint(bodyEnv, s.Body) {
			bodyEnv[name] = xssCatUnknown
		}
		ctx.xssGuardWalkBlock(s.Body, bodyEnv)
		if s.Tok == token.DEFINE {
			// A short declaration introduces loop-local names that shadow any
			// outer names; restore the outer category so the loop state does
			// not leak after the range.
			for name := range rangeNames {
				if orig, ok := env[name]; ok {
					bodyEnv[name] = orig
				} else {
					delete(bodyEnv, name)
				}
			}
		}
		xssGuardMergeEnv(env, env, bodyEnv)
	case *ast.SwitchStmt:
		if s.Init != nil {
			ctx.xssGuardWalkStmt(s.Init, env)
		}
		ctx.xssGuardCheckExprCalls(s.Tag, env)
		ctx.xssGuardWalkCases(s.Body, env)
	case *ast.TypeSwitchStmt:
		if s.Init != nil {
			ctx.xssGuardWalkStmt(s.Init, env)
		}
		if assign, ok := s.Assign.(*ast.AssignStmt); ok {
			ctx.xssGuardWalkStmt(assign, env)
		}
		ctx.xssGuardWalkCases(s.Body, env)
	case *ast.SelectStmt:
		// A select always chooses one communication case, so join only the
		// case states; the pre-select state is not a fallthrough path.
		var branches []map[string]xssGuardVarCat
		for _, comm := range s.Body.List {
			clause, ok := comm.(*ast.CommClause)
			if !ok {
				continue
			}
			branchEnv := xssGuardCloneEnv(env)
			if clause.Comm != nil {
				ctx.xssGuardWalkStmt(clause.Comm, branchEnv)
			}
			ctx.xssGuardWalkBlock(&ast.BlockStmt{List: clause.Body}, branchEnv)
			branches = append(branches, branchEnv)
		}
		if len(branches) > 0 {
			joined := xssGuardCloneEnv(branches[0])
			for _, branch := range branches[1:] {
				xssGuardMergeEnv(joined, joined, branch)
			}
			for name, cat := range joined {
				env[name] = cat
			}
		}
	case *ast.LabeledStmt:
		ctx.xssGuardWalkStmt(s.Stmt, env)
	case *ast.IncDecStmt:
		ctx.xssGuardCheckExprCalls(s.X, env)
	default:
		ast.Inspect(stmt, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok {
				ctx.xssGuardAnalyzeFuncLit(fl)
				return false
			}
			if call, ok := n.(*ast.CallExpr); ok {
				ctx.xssGuardCheckCall(call, env)
			}
			return true
		})
	}
}

func (ctx *xssGuardFuncCtx) xssGuardWalkCases(body *ast.BlockStmt, env map[string]xssGuardVarCat) {
	if body == nil {
		return
	}
	merged := xssGuardCloneEnv(env)
	for _, stmt := range body.List {
		clause, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		branchEnv := xssGuardCloneEnv(env)
		for _, expr := range clause.List {
			ctx.xssGuardCheckExprCalls(expr, branchEnv)
		}
		ctx.xssGuardWalkBlock(&ast.BlockStmt{List: clause.Body}, branchEnv)
		xssGuardMergeEnv(merged, branchEnv, merged)
	}
	xssGuardMergeEnv(env, merged, env)
}

// xssGuardAnalyzeFuncLit analyzes a nested closure with its own writer params.
func (ctx *xssGuardFuncCtx) xssGuardAnalyzeFuncLit(lit *ast.FuncLit) {
	ctx.a.xssGuardAnalyzeFuncLit(lit)
}

// xssGuardParamEnv seeds parameter categories so numeric/bool arguments are
// known safe while string/request-derived parameters stay unknown.
func (ctx *xssGuardFuncCtx) xssGuardParamEnv(ft *ast.FuncType) map[string]xssGuardVarCat {
	env := map[string]xssGuardVarCat{}
	if ft == nil || ft.Params == nil {
		return env
	}
	for _, field := range ft.Params.List {
		cat := xssCatUnknown
		if xssGuardIsResponseWriterType(field.Type, ctx.a.imp) {
			cat = xssCatWriter
		} else if id, ok := field.Type.(*ast.Ident); ok && xssGuardNumericTypes[id.Name] {
			cat = xssCatNumeric
		}
		for _, name := range field.Names {
			env[name.Name] = cat
		}
	}
	return env
}

func xssGuardCloneEnv(in map[string]xssGuardVarCat) map[string]xssGuardVarCat {
	out := make(map[string]xssGuardVarCat, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// xssGuardMergeEnv joins two path states into dst. A name is safe only when
// both paths agree it is a safe category; a name introduced on only one path
// or unknown on either path becomes unknown.
func xssGuardMergeEnv(dst map[string]xssGuardVarCat, a, b map[string]xssGuardVarCat) {
	names := map[string]bool{}
	for k := range a {
		names[k] = true
	}
	for k := range b {
		names[k] = true
	}
	for name := range names {
		ca, oa := a[name]
		cb, ob := b[name]
		if !oa || !ob || !xssGuardIsSafeCat(ca) || !xssGuardIsSafeCat(cb) {
			dst[name] = xssCatUnknown
			continue
		}
		// Prefer escaped over static when both are safe.
		if ca == xssCatEscaped || cb == xssCatEscaped {
			dst[name] = xssCatEscaped
		} else {
			dst[name] = ca
		}
	}
}

func xssGuardIsSafeCat(c xssGuardVarCat) bool {
	return c == xssCatStatic || c == xssCatEscaped || c == xssCatNumeric
}

// xssGuardLoopTaint returns names assigned in the loop body/post whose value
// expression is not known-safe. Such variables can carry an unsafe value from
// a previous iteration and must be pre-tainted before analyzing the body.
// Nested function literals are excluded.
// xssGuardLoopAssignment is one loop-body/post binding. A nil rhs marks a
// secondary result of a multi-valued call, which is always untrusted.
type xssGuardLoopAssignment struct {
	name string
	rhs  ast.Expr
}

// xssGuardLoopTaint returns names assigned in the loop body/post whose value
// can become unsafe across iterations. It runs to a fixed point so multi-hop
// copy chains (a = b; b = untrusted) propagate taint backwards. Nested function
// literals are excluded.
func (ctx *xssGuardFuncCtx) xssGuardLoopTaint(env map[string]xssGuardVarCat, nodes ...ast.Node) map[string]bool {
	work := xssGuardCloneEnv(env)
	tainted := map[string]bool{}
	for {
		var assigns []xssGuardLoopAssignment
		for _, node := range nodes {
			if node == nil {
				continue
			}
			xssGuardInspectNoLit(node, func(n ast.Node) bool {
				switch a := n.(type) {
				case *ast.AssignStmt:
					multiReturn := len(a.Lhs) > 1 && len(a.Rhs) == 1
					for i, lhs := range a.Lhs {
						id, ok := lhs.(*ast.Ident)
						if !ok {
							continue
						}
						if multiReturn && i > 0 {
							assigns = append(assigns, xssGuardLoopAssignment{name: id.Name})
							continue
						}
						var rhs ast.Expr
						switch {
						case i < len(a.Rhs):
							rhs = a.Rhs[i]
						case len(a.Rhs) == 1:
							rhs = a.Rhs[0]
						}
						assigns = append(assigns, xssGuardLoopAssignment{name: id.Name, rhs: rhs})
					}
				case *ast.DeclStmt:
					gen, ok := a.Decl.(*ast.GenDecl)
					if !ok {
						return true
					}
					for _, spec := range gen.Specs {
						vs, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						multiReturn := len(vs.Names) > 1 && len(vs.Values) == 1
						for i, name := range vs.Names {
							if multiReturn && i > 0 {
								assigns = append(assigns, xssGuardLoopAssignment{name: name.Name})
								continue
							}
							assigns = append(assigns, xssGuardLoopAssignment{
								name: name.Name,
								rhs:  xssGuardSpecValue(vs, i),
							})
						}
					}
				}
				return true
			})
		}

		changed := false
		for _, a := range assigns {
			if tainted[a.name] {
				continue
			}
			unsafe := a.rhs == nil || !ctx.xssGuardExprSafe(a.rhs, work)
			if unsafe {
				tainted[a.name] = true
				work[a.name] = xssCatUnknown
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return tainted
}

// xssGuardRangeLHSNames returns the key/value identifiers introduced by a
// range statement; their elements are dynamic and must not be trusted.
func xssGuardRangeLHSNames(r *ast.RangeStmt) map[string]bool {
	names := map[string]bool{}
	for _, expr := range []ast.Expr{r.Key, r.Value} {
		if id, ok := expr.(*ast.Ident); ok && id.Name != "_" {
			names[id.Name] = true
		}
	}
	return names
}

// xssGuardLoopInitDeclaredNames returns names newly declared by a for-loop
// init statement. Such names are scoped to the for statement and shadow outer
// names, so their state must not be merged into the enclosing scope.
func xssGuardLoopInitDeclaredNames(stmt ast.Stmt) map[string]bool {
	names := map[string]bool{}
	switch s := stmt.(type) {
	case *ast.AssignStmt:
		if s.Tok != token.DEFINE {
			return names
		}
		for _, lhs := range s.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
				names[id.Name] = true
			}
		}
	case *ast.DeclStmt:
		gen, ok := s.Decl.(*ast.GenDecl)
		if !ok {
			return names
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, name := range vs.Names {
				if name.Name != "_" {
					names[name.Name] = true
				}
			}
		}
	}
	return names
}

func (ctx *xssGuardFuncCtx) xssGuardBindAssign(s *ast.AssignStmt, env map[string]xssGuardVarCat) {
	// A single multi-valued call such as b, err := json.Marshal(...) binds one
	// result per left-hand name. Only the first result may inherit the call's
	// category; every later result (typically error) is unknown.
	multiReturn := len(s.Lhs) > 1 && len(s.Rhs) == 1
	for i, lhs := range s.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok {
			continue
		}
		var cat xssGuardVarCat
		switch {
		case multiReturn && i > 0:
			cat = xssCatUnknown
		case i < len(s.Rhs):
			cat = ctx.xssGuardClassify(s.Rhs[i], env)
		case len(s.Rhs) == 1:
			cat = ctx.xssGuardClassify(s.Rhs[0], env)
		default:
			cat = xssCatUnknown
		}
		env[id.Name] = cat
		if cat == xssCatWriter {
			ctx.writers[id.Name] = true
		}
		if cat == xssCatBuffer {
			ctx.buffers[id.Name] = true
		}
		if i < len(s.Rhs) {
			if kind := xssGuardClassifyTemplateExpr(s.Rhs[i], ctx.a.imp); kind != "" {
				ctx.templates[id.Name] = kind
			}
		}
	}
}

// xssGuardBindValueSpec binds a var declaration. A tuple declaration from a
// single multi-valued call (var n, err = strconv.Atoi(q)) gives only the first
// name the call's inferred category; later results are unknown.
func (ctx *xssGuardFuncCtx) xssGuardBindValueSpec(vs *ast.ValueSpec, env map[string]xssGuardVarCat) {
	multiReturn := len(vs.Names) > 1 && len(vs.Values) == 1
	for i, name := range vs.Names {
		var cat xssGuardVarCat
		switch {
		case multiReturn && i > 0:
			cat = xssCatUnknown
		default:
			expr := xssGuardSpecValue(vs, i)
			cat = ctx.xssGuardClassify(expr, env)
		}
		env[name.Name] = cat
	}
}

// xssGuardClassify infers a variable category from its defining expression.
func (ctx *xssGuardFuncCtx) xssGuardClassify(expr ast.Expr, env map[string]xssGuardVarCat) xssGuardVarCat {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			return xssCatStatic
		}
		return xssCatNumeric
	case *ast.Ident:
		if ctx.writers[e.Name] {
			return xssCatWriter
		}
		if ctx.buffers[e.Name] {
			return xssCatBuffer
		}
		if c, ok := env[e.Name]; ok {
			return c
		}
		return xssCatUnknown
	case *ast.ParenExpr:
		return ctx.xssGuardClassify(e.X, env)
	case *ast.CompositeLit:
		if xssGuardTypeNameIs(e.Type, "Buffer", "Builder") {
			return xssCatBuffer
		}
		return xssCatUnknown
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			if ctx.xssGuardExprSafe(e.X, env) && ctx.xssGuardExprSafe(e.Y, env) {
				return xssCatStatic
			}
		}
		if xssGuardIsNumericBinary(e.Op) {
			if ctx.xssGuardExprSafe(e.X, env) && ctx.xssGuardExprSafe(e.Y, env) {
				return xssCatNumeric
			}
		}
		return xssCatUnknown
	case *ast.CallExpr:
		if xssGuardIsEscapeCall(e, ctx.a.imp) {
			return xssCatEscaped
		}
		if xssGuardIsBufferExpr(e) {
			return xssCatBuffer
		}
		if xssGuardClassifyTemplateExpr(e, ctx.a.imp) != "" {
			return xssCatUnknown
		}
		if xssGuardNumericCall(e, ctx.a.imp) {
			return xssCatNumeric
		}
		return xssCatUnknown
	}
	return xssCatUnknown
}

func xssGuardIsNumericBinary(op token.Token) bool {
	switch op {
	case token.ADD, token.SUB, token.MUL, token.QUO, token.REM, token.AND, token.OR, token.XOR, token.SHL, token.SHR, token.AND_NOT:
		return true
	}
	return false
}

// xssGuardCheckExprCalls inspects every call nested in an expression statement.
func (ctx *xssGuardFuncCtx) xssGuardCheckExprCalls(expr ast.Expr, env map[string]xssGuardVarCat) {
	if expr == nil {
		return
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		if fl, ok := n.(*ast.FuncLit); ok {
			ctx.xssGuardAnalyzeFuncLit(fl)
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		ctx.xssGuardCheckCall(call, env)
		return true
	})
}

// xssGuardCheckCall applies rules (b) and (c) to one call.
func (ctx *xssGuardFuncCtx) xssGuardCheckCall(call *ast.CallExpr, env map[string]xssGuardVarCat) {
	// Rules (b) and (c) only apply inside a function that serves text/html.
	if !ctx.xssGuardServesHTML() {
		return
	}
	a := ctx.a

	// Dot imports expose package functions as bare identifiers; selectors are
	// the normal import path. Resolve the package path and function name for
	// the sink helpers first.
	var pkgPath, fnName string
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if id, ok := fun.X.(*ast.Ident); ok {
			switch {
			case a.imp.xssGuardIsPackageSelector(id, xssGuardFmtPath):
				pkgPath, fnName = xssGuardFmtPath, fun.Sel.Name
			case a.imp.xssGuardIsPackageSelector(id, xssGuardIOPath):
				pkgPath, fnName = xssGuardIOPath, fun.Sel.Name
			}
		}
		if fnName == "" {
			// Rule (b) and writer.Write are selector methods on local values.
			ctx.xssGuardCheckMethodCall(fun, call, env)
			return
		}
	case *ast.Ident:
		if fun.Obj == nil {
			switch {
			case a.imp.dot[xssGuardFmtPath] && xssGuardFmtSinkNames[fun.Name]:
				pkgPath, fnName = xssGuardFmtPath, fun.Name
			case a.imp.dot[xssGuardIOPath] && fun.Name == "WriteString":
				pkgPath, fnName = xssGuardIOPath, fun.Name
			}
		}
		if pkgPath == "" {
			return
		}
	default:
		return
	}

	switch pkgPath {
	case xssGuardFmtPath:
		ctx.xssGuardCheckFmtCall(call, env, fnName)
	case xssGuardIOPath:
		if fnName == "WriteString" && len(call.Args) >= 2 &&
			ctx.xssGuardIsResponseWriterArg(call.Args[0], env) &&
			!ctx.xssGuardPureTextBufferRead(call.Args[1]) &&
			!ctx.xssGuardExprSafe(call.Args[1], env) {
			a.addFinding(call.Args[1].Pos(), xssGuardKindUnescapedWrite,
				"io.WriteString writes dynamic content to a text/html response without HTML escaping")
		}
	}
}

// xssGuardFmtSinkNames are the fmt writer functions handled by rule (c).
var xssGuardFmtSinkNames = map[string]bool{
	"Fprint": true, "Fprintln": true, "Fprintf": true,
}

// xssGuardCheckFmtCall checks fmt.Fprint/Fprintln/Fprintf writes to a writer.
// When method is empty the call came through a dot import.
func (ctx *xssGuardFuncCtx) xssGuardCheckFmtCall(call *ast.CallExpr, env map[string]xssGuardVarCat, method string) {
	a := ctx.a
	name := method
	if name == "" {
		if id, ok := call.Fun.(*ast.Ident); ok {
			name = id.Name
		}
	}
	if len(call.Args) < 1 || !ctx.xssGuardIsResponseWriterArg(call.Args[0], env) {
		return
	}
	switch name {
	case "Fprint", "Fprintln":
		for _, arg := range call.Args[1:] {
			if ctx.xssGuardPureTextBufferRead(arg) {
				continue
			}
			if !ctx.xssGuardExprSafe(arg, env) {
				a.addFinding(arg.Pos(), xssGuardKindUnescapedWrite,
					fmt.Sprintf("fmt.%s writes dynamic content to a text/html response without HTML escaping", name))
			}
		}
	case "Fprintf":
		if len(call.Args) >= 2 {
			if unsafe := ctx.xssGuardFprintfUnsafe(call.Args[1], call.Args[2:], env); unsafe {
				a.addFinding(call.Pos(), xssGuardKindUnescapedWrite,
					"fmt.Fprintf writes dynamic content to a text/html response without HTML escaping")
			}
		}
	}
}

// xssGuardCheckMethodCall handles template Execute and ResponseWriter.Write.
func (ctx *xssGuardFuncCtx) xssGuardCheckMethodCall(fun *ast.SelectorExpr, call *ast.CallExpr, env map[string]xssGuardVarCat) {
	a := ctx.a

	// Rule (b): text/template Execute/ExecuteTemplate into the response writer.
	if fun.Sel.Name == "Execute" || fun.Sel.Name == "ExecuteTemplate" {
		if recv, ok := fun.X.(*ast.Ident); ok {
			kind := ctx.xssGuardTemplateKindOf(recv)
			if kind == xssGuardTemplateText {
				if len(call.Args) > 0 {
					arg := call.Args[0]
					if ctx.xssGuardIsResponseWriterArg(arg, env) {
						a.addFinding(call.Pos(), xssGuardKindTextTemplateHTML,
							"text/template executed directly into an http.ResponseWriter in a text/html handler")
						return
					}
					if buf, ok := xssGuardUnwrapIdent(arg); ok && ctx.flush[buf.Name] {
						a.addFinding(call.Pos(), xssGuardKindTextTemplateHTML,
							"text/template executed into a buffer flushed to an http.ResponseWriter in a text/html handler")
						return
					}
				}
			}
		}
	}

	// Rule (c): w.Write(payload). Both []byte(...) conversions and a bare
	// []byte value (for example b := []byte(r.URL.Path); w.Write(b)) are
	// checked.
	if fun.Sel.Name == "Write" {
		if w, ok := fun.X.(*ast.Ident); ok && ctx.xssGuardIsWriterName(w.Name, env) {
			if len(call.Args) == 1 {
				arg := call.Args[0]
				payload := arg
				if converted, ok := xssGuardByteSlicePayload(arg); ok {
					payload = converted
				}
				if ctx.xssGuardPureTextBufferRead(payload) {
					return
				}
				if !ctx.xssGuardExprSafe(payload, env) {
					a.addFinding(payload.Pos(), xssGuardKindUnescapedWrite,
						"ResponseWriter.Write emits unescaped dynamic content into a text/html response")
				}
			}
		}
	}
}

func (ctx *xssGuardFuncCtx) xssGuardIsWriterName(name string, env map[string]xssGuardVarCat) bool {
	if ctx.writers[name] {
		return true
	}
	return env[name] == xssCatWriter
}

func (ctx *xssGuardFuncCtx) xssGuardIsResponseWriterArg(expr ast.Expr, env map[string]xssGuardVarCat) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return ctx.xssGuardIsWriterName(e.Name, env)
	case *ast.SelectorExpr:
		// Tolerate wrapped writer expressions such as w.ResponseWriter.
		if id, ok := e.X.(*ast.Ident); ok && ctx.xssGuardIsWriterName(id.Name, env) {
			return e.Sel.Name == "ResponseWriter"
		}
	}
	return false
}

func xssGuardByteSlicePayload(expr ast.Expr) (ast.Expr, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	if _, ok := call.Fun.(*ast.ArrayType); !ok || len(call.Args) != 1 {
		return nil, false
	}
	return call.Args[0], true
}

// xssGuardServesHTML reports whether the function statically sets the
// *response* Content-Type header to a value containing text/html
// (case-insensitive). Request headers (r.Header) and nested closures are
// excluded.
func (ctx *xssGuardFuncCtx) xssGuardServesHTML() bool {
	if ctx.servesHTML != nil {
		return *ctx.servesHTML
	}
	value := false
	xssGuardInspectNoLit(ctx.body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if len(node.Args) < 2 {
				return true
			}
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Set" && sel.Sel.Name != "Add") {
				return true
			}
			if !ctx.xssGuardIsResponseHeaderReceiver(sel.X) {
				return true
			}
			key, kok := ctx.a.xssGuardStaticString(node.Args[0])
			val, vok := ctx.a.xssGuardStaticString(node.Args[1])
			if kok && vok && xssGuardIsHTMLContentType(key, val) {
				value = true
			}
		case *ast.AssignStmt:
			// Direct map-index write: w.Header()["Content-Type"] = ...
			// or h["Content-Type"] = ... where h is a response header map.
			if len(node.Lhs) != 1 || len(node.Rhs) != 1 {
				return true
			}
			idx, ok := node.Lhs[0].(*ast.IndexExpr)
			if !ok || !ctx.xssGuardIsResponseHeaderReceiver(idx.X) {
				return true
			}
			key, kok := ctx.a.xssGuardStaticString(idx.Index)
			val, vok := xssGuardStaticStringOrSlice(node.Rhs[0], ctx.a)
			if kok && vok && xssGuardIsHTMLContentType(key, val) {
				value = true
			}
		}
		return true
	})
	ctx.servesHTML = &value
	return value
}

// xssGuardIsHTMLContentType checks a header key/value pair for text/html.
func xssGuardIsHTMLContentType(key, val string) bool {
	return strings.EqualFold(strings.TrimSpace(key), "Content-Type") &&
		strings.Contains(strings.ToLower(val), "text/html")
}

// xssGuardIsResponseHeaderReceiver reports whether a header operation targets
// the response writer's header map, either directly (w.Header()) or through a
// tracked alias (h := w.Header()).
func (ctx *xssGuardFuncCtx) xssGuardIsResponseHeaderReceiver(expr ast.Expr) bool {
	if xssGuardIsResponseHeaderCall(expr, ctx.writers) {
		return true
	}
	if id, ok := expr.(*ast.Ident); ok && ctx.headerVars[id.Name] {
		return true
	}
	return false
}

// xssGuardStaticStringOrSlice evaluates a static string or a []string{...}
// composite literal (common for indexed header assignment).
func xssGuardStaticStringOrSlice(expr ast.Expr, a *xssGuardAnalyzer) (string, bool) {
	if v, ok := a.xssGuardStaticString(expr); ok {
		return v, true
	}
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return "", false
	}
	var parts []string
	for _, elt := range lit.Elts {
		v, ok := a.xssGuardStaticString(elt)
		if !ok {
			return "", false
		}
		parts = append(parts, v)
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, ","), true
}

// xssGuardFprintfUnsafe parses the format verbs and reports whether any
// argument that reaches the response is not known-safe. A dynamic format
// string is itself emitted and is reported when unsafe. Explicit [n] indices and
// * width/precision are handled conservatively by checking every argument;
// arguments left over after the verbs are also emitted by fmt.
func (ctx *xssGuardFuncCtx) xssGuardFprintfUnsafe(formatExpr ast.Expr, args []ast.Expr, env map[string]xssGuardVarCat) bool {
	format, ok := ctx.a.xssGuardStaticString(formatExpr)
	if !ok {
		// The format expression is dynamic: its rendered text is written as
		// the body. r.URL.Path and similar request values must be caught.
		if !ctx.xssGuardExprSafe(formatExpr, env) {
			return true
		}
		for _, arg := range args {
			if !ctx.xssGuardArgSafe(arg, env) {
				return true
			}
		}
		return false
	}

	// Explicit argument indices and dynamic width/precision make positional
	// mapping unreliable; check every argument conservatively.
	if xssGuardFormatUsesIndexOrStar(format) {
		for _, arg := range args {
			if !ctx.xssGuardArgSafe(arg, env) {
				return true
			}
		}
		return false
	}

	argIdx := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		if i+1 < len(format) && format[i+1] == '%' {
			i++
			continue
		}
		j := i + 1
		// flags
		for j < len(format) && strings.ContainsRune("+-# 0", rune(format[j])) {
			j++
		}
		// width
		for j < len(format) && format[j] >= '0' && format[j] <= '9' {
			j++
		}
		if j < len(format) && format[j] == '.' {
			j++
			for j < len(format) && format[j] >= '0' && format[j] <= '9' {
				j++
			}
		}
		if j >= len(format) {
			break
		}
		verb := format[j]
		i = j
		// Every verb that renders the argument value must receive a known-safe
		// argument; numeric/bool verbs are not exempt, since an invalid value
		// such as a string under %d is emitted as %!d(string=...). %T prints
		// only the type and is skipped.
		if verb != 'T' && argIdx < len(args) && !ctx.xssGuardArgSafe(args[argIdx], env) {
			return true
		}
		argIdx++
	}
	// Extra arguments are appended to the output as %!(EXTRA ...).
	for ; argIdx < len(args); argIdx++ {
		if !ctx.xssGuardArgSafe(args[argIdx], env) {
			return true
		}
	}
	return false
}

// xssGuardArgSafe treats a known buffer read as owned by the template rule and
// otherwise applies the normal expression-safety check.
func (ctx *xssGuardFuncCtx) xssGuardArgSafe(arg ast.Expr, env map[string]xssGuardVarCat) bool {
	if ctx.xssGuardPureTextBufferRead(arg) {
		return true
	}
	return ctx.xssGuardExprSafe(arg, env)
}

// xssGuardFormatUsesIndexOrStar reports whether the format uses explicit
// [n] argument indices or a dynamic * width/precision. Indices may appear in
// the positions fmt tolerates (after flags, width or precision), so each
// position is checked conservatively.
func xssGuardFormatUsesIndexOrStar(format string) bool {
	hasIndex := func(pos int) bool {
		return pos < len(format) && format[pos] == '[' &&
			strings.IndexByte(format[pos:], ']') >= 0
	}
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		if i+1 < len(format) && format[i+1] == '%' {
			i++
			continue
		}
		j := i + 1
		// Flags come first in the format spec.
		for j < len(format) && strings.ContainsRune("+-# 0", rune(format[j])) {
			j++
		}
		// Explicit argument index right after the flags.
		if hasIndex(j) {
			return true
		}
		// Dynamic width.
		if j < len(format) && format[j] == '*' {
			return true
		}
		for j < len(format) && format[j] >= '0' && format[j] <= '9' {
			j++
		}
		// Index may follow a numeric width, e.g. %10[2]s.
		if hasIndex(j) {
			return true
		}
		// Precision, possibly dynamic.
		if j < len(format) && format[j] == '.' {
			j++
			// Index may directly follow the dot, e.g. %. [1]*s.
			if hasIndex(j) {
				return true
			}
			if j < len(format) && format[j] == '*' {
				return true
			}
			for j < len(format) && format[j] >= '0' && format[j] <= '9' {
				j++
			}
			// Index may follow the precision, e.g. %.2[2]s.
			if hasIndex(j) {
				return true
			}
		}
		i = j
	}
	return false
}

// xssGuardExprSafe reports whether an expression is static, encoded, numeric
// or otherwise known not to introduce HTML markup.
func (ctx *xssGuardFuncCtx) xssGuardExprSafe(expr ast.Expr, env map[string]xssGuardVarCat) bool {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			return true
		}
		return e.Kind == token.INT || e.Kind == token.FLOAT || e.Kind == token.CHAR
	case *ast.ParenExpr:
		return ctx.xssGuardExprSafe(e.X, env)
	case *ast.Ident:
		if c := env[e.Name]; xssGuardIsSafeCat(c) {
			return true
		}
		if ctx.writers[e.Name] || ctx.buffers[e.Name] {
			return false
		}
		// Static string resolution safely distinguishes same-file constants
		// (Obj.Kind == Con), cross-file package constants (Obj == nil) and
		// shadowing dynamic variables (Obj.Kind == Var, which it rejects).
		if xssGuardIsStaticStringExpr(e, ctx.a) {
			return true
		}
		// Predeclared boolean constants (parser leaves Obj nil).
		if e.Obj == nil && (e.Name == "true" || e.Name == "false") {
			return true
		}
		return false
	case *ast.BinaryExpr:
		switch e.Op {
		case token.ADD:
			return ctx.xssGuardExprSafe(e.X, env) && ctx.xssGuardExprSafe(e.Y, env)
		default:
			if xssGuardIsNumericBinary(e.Op) {
				return ctx.xssGuardExprSafe(e.X, env) && ctx.xssGuardExprSafe(e.Y, env)
			}
			return false
		}
	case *ast.CallExpr:
		if xssGuardIsEscapeCall(e, ctx.a.imp) {
			return true
		}
		return xssGuardNumericCall(e, ctx.a.imp)
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			return ctx.xssGuardExprSafe(e.X, env)
		}
		if xssGuardIsNumericUnary(e.Op) {
			return ctx.xssGuardExprSafe(e.X, env)
		}
		return false
	}
	return false
}

func xssGuardIsNumericUnary(op token.Token) bool {
	switch op {
	case token.ADD, token.SUB, token.XOR:
		return true
	}
	return false
}

// xssGuardIsEscapeCall recognizes real html/url/json encoder calls.
func xssGuardIsEscapeCall(call *ast.CallExpr, imp xssGuardImportInfo) bool {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		id, ok := fun.X.(*ast.Ident)
		if !ok {
			return false
		}
		for path, names := range xssGuardStringEscapeFuncs {
			if imp.xssGuardIsPackageSelector(id, path) && names[fun.Sel.Name] {
				return true
			}
		}
	case *ast.Ident:
		if fun.Obj != nil {
			return false
		}
		for path, names := range xssGuardStringEscapeFuncs {
			if imp.dot[path] && names[fun.Name] {
				return true
			}
		}
	}
	return false
}

// xssGuardNumericCall recognizes numeric-producing helpers and conversions.
func xssGuardNumericCall(call *ast.CallExpr, imp xssGuardImportInfo) bool {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if fun.Obj != nil {
			return false
		}
		if xssGuardNumericTypes[fun.Name] {
			return true
		}
		if fun.Name == "len" || fun.Name == "cap" {
			return true
		}
	case *ast.SelectorExpr:
		id, ok := fun.X.(*ast.Ident)
		if !ok || id.Obj != nil {
			return false
		}
		switch imp.aliases[id.Name] {
		case "strconv":
			switch fun.Sel.Name {
			case "Itoa", "FormatInt", "FormatUint", "ParseInt", "ParseUint", "Atoi":
				return true
			}
		}
	}
	return false
}

// addFinding records a finding at the given position.
func (a *xssGuardAnalyzer) addFinding(pos token.Pos, kind FindingKind, detail string) {
	a.findings = append(a.findings, Finding{
		File:   a.relPath,
		Line:   a.fset.Position(pos).Line,
		Kind:   kind,
		Detail: detail,
	})
}

// xssGuardEvaluateBaseline compares findings with the baseline and returns
// blocking problems and non-blocking improvement notices.
func xssGuardEvaluateBaseline(findings []Finding, baseline map[string]int) (problems []string, notices []string) {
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
				"%s: found %d XSS sink(s), baseline allows %d (%s); escape dynamic output or use html/template autoescaping",
				file, got, limit, strings.Join(details, "; ")))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten tools/httpguard/%s with UPDATE_XSSGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, xssGuardBaselineFilename))
		}
	}
	return problems, notices
}
