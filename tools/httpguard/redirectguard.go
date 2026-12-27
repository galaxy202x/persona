// redirectguard.go enforces two high-certainty HTTP redirect-credential
// invariants across top-level extensions/ using Go's AST parser and a
// shrink-only baseline ratchet. It is independent of the other httpguard
// checks (plain client literals, TLS, transport, bodies, ...).
//
//  1. redirectguard_unsafe_check_redirect: a custom CheckRedirect callback
//     that copies or sets sensitive authentication headers on the redirected
//     request without proving same-origin / anti-downgrade policy and without
//     directly returning http.ErrUseLastResponse.
//  2. redirectguard_custom_auth_unprotected_redirect: a request carrying a
//     credential header that can reach a redirect target, sent through an
//     http.Client with no safe redirect policy (http.DefaultClient, a bare
//     &http.Client{}, or an unresolved client struct field/constructor).
//     Custom vendor credential headers are copied unconditionally; net/http
//     also keeps Authorization, Cookie and Proxy-Authorization on
//     same-domain and subdomain redirects regardless of scheme or port. An
//     ext.NewRedirectCheck policy that allows cross-origin redirects is
//     recognized as stripping the standard headers, so only custom headers
//     remain findings. Requests whose URL is statically loopback are exempt.
//
// The analysis is package-aware: all non-test files in one directory and
// package are indexed together so struct fields (e.g. c.httpClient),
// constructors (e.g. newClient() returning a configured *http.Client) and
// package-level constants are resolved regardless of declaration order or
// which file they live in. Local scope, branch merges, loops, closures and
// pointer/value receivers are handled conservatively; a client is only
// considered protected when the safe policy is visible on every merged path.
package httpguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	// RedirectGuardKindUnsafeCheckRedirect classifies a custom CheckRedirect
	// callback that propagates sensitive headers without an origin/scheme guard.
	RedirectGuardKindUnsafeCheckRedirect FindingKind = "redirectguard_unsafe_check_redirect"
	// RedirectGuardKindCustomAuthUnprotected classifies a custom credential
	// header sent through a client without a safe redirect policy.
	RedirectGuardKindCustomAuthUnprotected FindingKind = "redirectguard_custom_auth_unprotected_redirect"
)

const (
	// RedirectGuardBaselineFilename is the shrink-only baseline for redirect
	// credential findings.
	RedirectGuardBaselineFilename = "insecure_redirect_baseline.json"
	// RedirectGuardBaselinePath is the repository-relative baseline path.
	RedirectGuardBaselinePath = "tools/httpguard/" + RedirectGuardBaselineFilename
	// redirectGuardUpdateEnv regenerates the baseline when set to "1".
	redirectGuardUpdateEnv = "UPDATE_REDIRECTGUARD_BASELINE"
)

const redirectGuardBaselineDescription = "Shrink-only baseline of redirect credential leaks in extensions/ non-test Go code. (1) redirectguard_unsafe_check_redirect: a custom CheckRedirect callback that copies/sets Authorization, Proxy-Authorization, Cookie or custom credential headers onto the next request without a preceding same-origin scheme+host+port check (==/!= or strings.EqualFold) that aborts on mismatch, or a direct http.ErrUseLastResponse return; host-only, Hostname()-only or scheme-only checks are insufficient. (2) redirectguard_custom_auth_unprotected_redirect: a credential header that can reach a redirect target sent through an http.Client with no safe CheckRedirect. Custom vendor headers (X-API-Key, X-Auth-Token, Private-Token, Api-Key, X-Access-Token, X-Token and the same vendor variants) are copied unconditionally, and Authorization, Cookie and Proxy-Authorization survive same-domain and subdomain redirects regardless of scheme or port; an ext.NewRedirectCheck policy that allows cross-origin redirects strips those standard headers, so only custom headers remain findings. Static loopback calls are excluded. Counts may stay the same or decrease, never increase; files not listed allow 0. Use ext.NoRedirectCheck, ext.NewSafeHTTPClient, ext.CloneNoRedirectClient, a default-deny ext.NewRedirectCheck policy, or an explicit same-origin scheme+host+port guard. Entries here are extensions deliberately left untouched (avoided directories or open-PR collisions). Regenerate with UPDATE_REDIRECTGUARD_BASELINE=1 go -C tools test ./httpguard."

// redirectGuardSafety is the resolved redirect policy of an http.Client value.
type redirectGuardSafety int

const (
	// redirectGuardUnknown means the policy could not be proven. It is never
	// treated as a positive finding on its own.
	redirectGuardUnknown redirectGuardSafety = iota
	// redirectGuardSafe means a non-following or origin/scheme-checked policy
	// is visible.
	redirectGuardSafe
	// redirectGuardMissing means the client has no CheckRedirect (nil) or is
	// http.DefaultClient / a bare http.Client literal.
	redirectGuardMissing
	// redirectGuardUnsafe means a custom CheckRedirect exists but is not a
	// proven refusal/origin guard.
	redirectGuardUnsafe
	// redirectGuardSensitiveStripped means an ext.NewRedirectCheck policy that
	// permits cross-origin redirects: the policy deletes Authorization, Cookie
	// and Proxy-Authorization on cross-origin hops, but custom credential
	// headers are not removed and still count as findings.
	redirectGuardSensitiveStripped
)

// redirectGuardSafetyRank orders policies from best to worst for conservative
// aggregation across multiple initialization/return paths.
func redirectGuardSafetyRank(s redirectGuardSafety) int {
	switch s {
	case redirectGuardSafe:
		return 0
	case redirectGuardSensitiveStripped:
		return 1
	case redirectGuardUnsafe:
		return 2
	case redirectGuardMissing:
		return 3
	default:
		return -1
	}
}

// redirectGuardImportInfo records the local names bound to "net/http".
type redirectGuardImportInfo struct {
	aliases map[string]bool
	dot     bool
}

// redirectGuardFile is one parsed Go source file with its import aliases.
type redirectGuardFile struct {
	rel  string
	dir  string
	pkg  string
	fset *token.FileSet
	file *ast.File
	imp  redirectGuardImportInfo
}

// redirectGuardField describes one struct field relevant to HTTP clients.
type redirectGuardField struct {
	httpClient bool
}

// redirectGuardStruct is the package-level type information for one struct.
type redirectGuardStruct struct {
	fields map[string]*redirectGuardField
}

// redirectGuardFunc is a package-level function or method declaration.
type redirectGuardFunc struct {
	decl     *ast.FuncDecl
	file     *redirectGuardFile
	recvType string // "" for a free function; the receiver type name otherwise
	key      string
}

// redirectGuardConst is a package-level constant expression.
type redirectGuardConst struct {
	expr      ast.Expr
	file      *redirectGuardFile
	ambiguous bool // same name declared more than once in the package
}

// redirectGuardVar is a package-level variable initializer (often an
// ext.NewRedirectCheck policy value reused as CheckRedirect). ambiguous marks
// a duplicate declaration; mutated marks a later reassignment, so the initial
// value must not be trusted.
type redirectGuardVar struct {
	expr      ast.Expr
	file      *redirectGuardFile
	spec      *ast.ValueSpec
	ambiguous bool
	mutated   bool
}

// redirectGuardPkg is the cross-file index for one directory/package.
type redirectGuardPkg struct {
	dir     string
	pkg     string
	files   []*redirectGuardFile
	structs map[string]*redirectGuardStruct
	funcs   map[string]*redirectGuardFunc
	consts  map[string]*redirectGuardConst
	vars    map[string]*redirectGuardVar

	// fieldSafety aggregates every visible initialization/assignment of an
	// http.Client-typed struct field across the package.
	fieldSafety map[string]map[string]redirectGuardSafety
	// funcByDecl maps a FuncDecl pointer to its indexed function.
	funcByDecl map[*ast.FuncDecl]*redirectGuardFunc
	// funcSafety memoizes the safety of the client a constructor returns.
	funcSafety map[string]redirectGuardSafety
	funcBusy   map[string]bool
}

// redirectGuardClientVal is the flow state for one client expression key.
type redirectGuardClientVal struct {
	safety redirectGuardSafety
	line   int
	detail string
}

// redirectGuardReqVal is the flow state for one *http.Request value.
type redirectGuardReqVal struct {
	headers map[string]int // canonical custom header name -> set line
	urlExpr ast.Expr
	urlText string // evaluated static URL when known
	urlOK   bool
	line    int
}

// redirectGuardFlow is the mutable state carried through one function body.
type redirectGuardFlow struct {
	clients map[string]*redirectGuardClientVal
	reqs    map[string]*redirectGuardReqVal
	// fnVars maps a local name to the function value assigned to it
	// (e.g. check := ext.NewRedirectCheck(policy)).
	fnVars map[string]ast.Expr
}

func redirectGuardNewFlow() *redirectGuardFlow {
	return &redirectGuardFlow{
		clients: map[string]*redirectGuardClientVal{},
		reqs:    map[string]*redirectGuardReqVal{},
		fnVars:  map[string]ast.Expr{},
	}
}

func (f *redirectGuardFlow) clone() *redirectGuardFlow {
	cp := redirectGuardNewFlow()
	for k, v := range f.clients {
		vv := *v
		cp.clients[k] = &vv
	}
	for k, v := range f.reqs {
		vv := &redirectGuardReqVal{
			headers: map[string]int{},
			urlExpr: v.urlExpr,
			urlText: v.urlText,
			urlOK:   v.urlOK,
			line:    v.line,
		}
		for h, ln := range v.headers {
			vv.headers[h] = ln
		}
		cp.reqs[k] = vv
	}
	for k, v := range f.fnVars {
		cp.fnVars[k] = v
	}
	return cp
}

// redirectGuardAnalyzer performs source-order, flow-sensitive analysis of one
// function body. Closures get a fresh analyzer and never write state back.
type redirectGuardAnalyzer struct {
	pf       *redirectGuardFile
	pkg      *redirectGuardPkg
	imp      redirectGuardImportInfo
	findings []Finding
	emitted  map[string]bool

	currentFunc  *ast.FuncDecl
	receiverType string
	receiverName string
	// paramTypes maps a parameter/receiver root name to its same-package
	// struct type name (e.g. c -> "client", hc -> "http.Client").
	paramTypes map[string]string
}

// RedirectGuardScanFile parses one Go source buffer and returns every
// redirect-credential finding visible without cross-file package context.
// Struct fields and constructors defined in sibling files are resolved when
// scanning the whole extensions tree; single-file scans still cover
// literals, direct callbacks and http.DefaultClient.
func RedirectGuardScanFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	pf := &redirectGuardFile{
		rel:  relPath,
		dir:  filepath.ToSlash(filepath.Dir(relPath)),
		pkg:  file.Name.Name,
		fset: fset,
		file: file,
		imp:  redirectGuardParseImports(file),
	}
	pkg := redirectGuardBuildPkg([]*redirectGuardFile{pf})
	an := redirectGuardNewAnalyzer(pf, pkg)
	an.analyzeFile()
	return an.findings, nil
}

// RedirectGuardScanSources analyzes several virtual files that share one
// directory/package, enabling cross-file tests without touching the tree.
// Map keys are repository-relative file paths; values are source bytes.
func RedirectGuardScanSources(sources map[string]string) ([]Finding, error) {
	var pfs []*redirectGuardFile
	for rel, src := range sources {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, rel, []byte(src), 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", rel, err)
		}
		pf := &redirectGuardFile{
			rel:  rel,
			dir:  filepath.ToSlash(filepath.Dir(rel)),
			pkg:  file.Name.Name,
			fset: fset,
			file: file,
			imp:  redirectGuardParseImports(file),
		}
		pfs = append(pfs, pf)
	}
	pkg := redirectGuardBuildPkg(pfs)
	var findings []Finding
	for _, pf := range pfs {
		an := redirectGuardNewAnalyzer(pf, pkg)
		an.analyzeFile()
		findings = append(findings, an.findings...)
	}
	redirectGuardSortFindings(findings)
	return findings, nil
}

// RedirectGuardScanExtensionsDir walks extensions/ under repoRoot and returns
// findings for every non-test Go file, aggregating each directory/package.
func RedirectGuardScanExtensionsDir(repoRoot string) ([]Finding, int, error) {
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
		files = append(files, parsed{rel: rel, dir: filepath.ToSlash(filepath.Dir(rel)), pkg: file.Name.Name, file: file, fset: fset})
		return nil
	})
	if err != nil {
		return nil, checked, err
	}

	groups := map[string][]*redirectGuardFile{}
	for _, pf := range files {
		key := pf.dir + "\x00" + pf.pkg
		rf := &redirectGuardFile{rel: pf.rel, dir: pf.dir, pkg: pf.pkg, fset: pf.fset, file: pf.file, imp: redirectGuardParseImports(pf.file)}
		groups[key] = append(groups[key], rf)
	}

	var findings []Finding
	for _, group := range groups {
		pkg := redirectGuardBuildPkg(group)
		for _, pf := range group {
			an := redirectGuardNewAnalyzer(pf, pkg)
			an.analyzeFile()
			findings = append(findings, an.findings...)
		}
	}
	redirectGuardSortFindings(findings)
	return findings, checked, nil
}

// RedirectGuardEvaluateBaseline compares scanned findings with the baseline.
// Over-limit files are blocking; improved files are non-blocking notices.
func RedirectGuardEvaluateBaseline(findings []Finding, baseline map[string]int) (problems []string, notices []string) {
	actual := CountByFile(findings)
	byFile := map[string][]Finding{}
	for _, f := range findings {
		byFile[f.File] = append(byFile[f.File], f)
	}

	seen := map[string]bool{}
	var names []string
	for f := range actual {
		seen[f] = true
		names = append(names, f)
	}
	for f := range baseline {
		if !seen[f] {
			names = append(names, f)
		}
	}
	slices.Sort(names)

	for _, file := range names {
		got := actual[file]
		limit := baseline[file]
		switch {
		case got > limit:
			var details []string
			for _, f := range byFile[file] {
				details = append(details, f.String())
			}
			problems = append(problems, fmt.Sprintf(
				"%s: found %d insecure redirect credential usage(s), baseline allows %d (%s); use ext.NoRedirectCheck, ext.NewSafeHTTPClient, ext.CloneNoRedirectClient, or a same-origin/anti-downgrade CheckRedirect guard",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten tools/httpguard/%s with %s=1 go -C tools test ./httpguard",
				file, limit, got, RedirectGuardBaselineFilename, redirectGuardUpdateEnv,
			))
		}
	}
	return problems, notices
}

// redirectGuardMergeBaseline builds the regenerated baseline from actual
// counts while enforcing the shrink-only rule: a file that has findings where
// the previous baseline allowed none (or more than before) is refused.
func redirectGuardMergeBaseline(prev, actual map[string]int) (map[string]int, error) {
	merged := map[string]int{}
	for file, got := range actual {
		if got > prev[file] {
			return nil, fmt.Errorf("refusing to raise baseline for %s (%d -> %d); fix the redirect credential issue instead", file, prev[file], got)
		}
		merged[file] = got
	}
	return merged, nil
}

func redirectGuardSortFindings(findings []Finding) {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		return findings[i].Kind < findings[j].Kind
	})
}

// ---- imports / type resolution -------------------------------------------

func redirectGuardParseImports(file *ast.File) redirectGuardImportInfo {
	im := redirectGuardImportInfo{aliases: map[string]bool{}}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != "net/http" {
			continue
		}
		if spec.Name == nil {
			im.aliases["http"] = true
			continue
		}
		switch spec.Name.Name {
		case "_":
		case ".":
			im.dot = true
		default:
			im.aliases[spec.Name.Name] = true
		}
	}
	return im
}

// isHTTPPackage reports whether expr is a non-shadowed identifier bound to the
// net/http import under this file's alias/dot import.
func (im redirectGuardImportInfo) isHTTPPackage(expr ast.Expr) bool {
	id, ok := unwrapParen(expr).(*ast.Ident)
	if !ok || id.Obj != nil {
		return false
	}
	return im.aliases[id.Name]
}

// isHTTPSelector reports whether expr is <httpPkg>.<sel> under this import.
func (im redirectGuardImportInfo) isHTTPSelector(expr ast.Expr, sel string) bool {
	se, ok := unwrapParen(expr).(*ast.SelectorExpr)
	return ok && se.Sel.Name == sel && im.isHTTPPackage(se.X)
}

// isHTTPClientType reports whether typ names net/http.Client or
// *net/http.Client under the file's import alias/dot import.
func (im redirectGuardImportInfo) isHTTPClientType(typ ast.Expr) bool {
	switch t := unwrapParen(typ).(type) {
	case *ast.StarExpr:
		return im.isHTTPClientType(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name == "Client" && im.isHTTPPackage(t.X)
	case *ast.Ident:
		return im.dot && t.Obj == nil && t.Name == "Client"
	}
	return false
}

func redirectGuardNewAnalyzer(pf *redirectGuardFile, pkg *redirectGuardPkg) *redirectGuardAnalyzer {
	return &redirectGuardAnalyzer{
		pf:      pf,
		pkg:     pkg,
		imp:     pf.imp,
		emitted: map[string]bool{},
	}
}

// ---- package index -------------------------------------------------------

func redirectGuardBuildPkg(files []*redirectGuardFile) *redirectGuardPkg {
	pkg := &redirectGuardPkg{
		dir:         files[0].dir,
		pkg:         files[0].pkg,
		files:       files,
		structs:     map[string]*redirectGuardStruct{},
		funcs:       map[string]*redirectGuardFunc{},
		consts:      map[string]*redirectGuardConst{},
		vars:        map[string]*redirectGuardVar{},
		fieldSafety: map[string]map[string]redirectGuardSafety{},
		funcByDecl:  map[*ast.FuncDecl]*redirectGuardFunc{},
		funcSafety:  map[string]redirectGuardSafety{},
		funcBusy:    map[string]bool{},
	}
	for _, pf := range files {
		for _, decl := range pf.file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch sp := spec.(type) {
					case *ast.ValueSpec:
						if d.Tok == token.CONST {
							for i, name := range sp.Names {
								var expr ast.Expr
								switch {
								case i < len(sp.Values):
									expr = sp.Values[i]
								case len(sp.Values) == 1:
									expr = sp.Values[0]
								}
								if expr != nil {
									if existing, exists := pkg.consts[name.Name]; exists {
										// Duplicate package-level const: refuse to guess which value.
										existing.ambiguous = true
									} else {
										pkg.consts[name.Name] = &redirectGuardConst{expr: expr, file: pf}
									}
								}
							}
						} else if d.Tok == token.VAR && len(sp.Values) > 0 {
							for i, name := range sp.Names {
								var expr ast.Expr
								switch {
								case i < len(sp.Values):
									expr = sp.Values[i]
								case len(sp.Values) == 1:
									expr = sp.Values[0]
								}
								if expr != nil {
									if existing, exists := pkg.vars[name.Name]; exists {
										// Duplicate package-level declaration:
										// never guess which value wins.
										existing.ambiguous = true
									} else {
										pkg.vars[name.Name] = &redirectGuardVar{expr: expr, file: pf, spec: sp}
									}
								}
							}
						}
					case *ast.TypeSpec:
						if d.Tok != token.TYPE {
							continue
						}
						ts, ok := sp.Type.(*ast.StructType)
						if !ok || sp.Name == nil {
							continue
						}
						st := &redirectGuardStruct{fields: map[string]*redirectGuardField{}}
						for _, f := range ts.Fields.List {
							if len(f.Names) == 0 {
								// Embedded field: use the type name.
								if id := redirectGuardTypeName(f.Type); id != "" {
									st.fields[id] = &redirectGuardField{httpClient: pf.imp.isHTTPClientType(f.Type)}
								}
								continue
							}
							for _, n := range f.Names {
								st.fields[n.Name] = &redirectGuardField{httpClient: pf.imp.isHTTPClientType(f.Type)}
							}
						}
						if _, exists := pkg.structs[sp.Name.Name]; !exists {
							pkg.structs[sp.Name.Name] = st
						}
					}
				}
			case *ast.FuncDecl:
				if d.Name == nil || d.Body == nil {
					continue
				}
				recvType := redirectGuardReceiverType(d.Recv)
				key := d.Name.Name
				if recvType != "" {
					key = recvType + "." + d.Name.Name
				}
				if _, exists := pkg.funcs[key]; !exists {
					fn := &redirectGuardFunc{decl: d, file: pf, recvType: recvType, key: key}
					pkg.funcs[key] = fn
					pkg.funcByDecl[d] = fn
				}
			}
		}
	}

	// A package-level policy variable reassigned anywhere in the package
	// (including init) can no longer be trusted to its initial value.
	pkg.indexVarMutations(files)

	// Populate struct-field client safety from constructor literals across
	// the package. This is the cross-file resolution the red lines call out
	// for c.client *http.Client and newClient() constructors. Method-field
	// assignments are attributed later during function analysis where the
	// receiver type is known precisely.
	for _, pf := range files {
		ast.Inspect(pf.file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.CompositeLit); ok {
				pkg.recordCompositeClientFields(pf, lit)
			}
			return true
		})
	}
	return pkg
}

// redirectGuardSamePkgStructType returns the same-package struct name named by
// a field type (possibly pointer), or "" for external/http types.
func redirectGuardSamePkgStructType(pkg *redirectGuardPkg, typ ast.Expr) string {
	name := redirectGuardTypeName(typ)
	if name == "" {
		return ""
	}
	if _, ok := pkg.structs[name]; ok {
		return name
	}
	return ""
}

func redirectGuardTypeName(e ast.Expr) string {
	switch t := unwrapParen(e).(type) {
	case *ast.StarExpr:
		return redirectGuardTypeName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return t.Sel.Name
	}
	return ""
}

func redirectGuardReceiverType(fl *ast.FieldList) string {
	if fl == nil || len(fl.List) == 0 || len(fl.List[0].Names) == 0 {
		return ""
	}
	return redirectGuardTypeName(fl.List[0].Type)
}

// recordCompositeClientFields attributes http.Client field initializers in a
// same-package struct literal (e.g. &client{http: &http.Client{...}}).
func (pkg *redirectGuardPkg) recordCompositeClientFields(pf *redirectGuardFile, lit *ast.CompositeLit) {
	typeName := redirectGuardTypeName(lit.Type)
	if typeName == "" || !redirectGuardStructHasHTTPClientField(pkg, typeName) {
		return
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		st := pkg.structs[typeName]
		field, ok := st.fields[key.Name]
		if !ok || !field.httpClient {
			continue
		}
		safety := redirectGuardClassifyClientExprStatic(pf, pkg, kv.Value, nil)
		pkg.recordFieldSafety(typeName, key.Name, safety)
	}
}

func redirectGuardStructHasHTTPClientField(pkg *redirectGuardPkg, typeName string) bool {
	st := pkg.structs[typeName]
	if st == nil {
		return false
	}
	for _, f := range st.fields {
		if f.httpClient {
			return true
		}
	}
	return false
}

func (pkg *redirectGuardPkg) recordFieldSafety(typeName, field string, safety redirectGuardSafety) {
	if safety == redirectGuardUnknown {
		return
	}
	byField := pkg.fieldSafety[typeName]
	if byField == nil {
		byField = map[string]redirectGuardSafety{}
		pkg.fieldSafety[typeName] = byField
	}
	prev := byField[field]
	// Aggregate conservatively: the worst policy across every visible
	// initialization/assignment wins (missing > unsafe > stripped > safe).
	if redirectGuardSafetyRank(safety) > redirectGuardSafetyRank(prev) {
		byField[field] = safety
	}
}

// redirectGuardRHSAt returns RHS for LHS index i, tolerating one-to-many.
func redirectGuardRHSAt(stmt *ast.AssignStmt, i int) ast.Expr {
	if i < len(stmt.Rhs) {
		return stmt.Rhs[i]
	}
	if len(stmt.Rhs) == 1 {
		return stmt.Rhs[0]
	}
	return nil
}

// ---- safety classification ----------------------------------------------

// redirectGuardTypeContext maps selector roots (method receiver and typed
// parameters) to their same-package struct types for one analyzed function.
type redirectGuardTypeContext struct {
	receiverName string
	receiverType string
	paramTypes   map[string]string
}

func (tc *redirectGuardTypeContext) resolveRoot(id *ast.Ident) (string, bool) {
	if tc == nil || id == nil {
		return "", false
	}
	if tc.receiverType != "" && id.Name == tc.receiverName {
		return tc.receiverType, true
	}
	if tn, ok := tc.paramTypes[id.Name]; ok {
		return tn, true
	}
	return "", false
}

func (a *redirectGuardAnalyzer) typeContext() *redirectGuardTypeContext {
	return &redirectGuardTypeContext{
		receiverName: a.receiverName,
		receiverType: a.receiverType,
		paramTypes:   a.paramTypes,
	}
}

// redirectGuardClassifyClientExprStatic classifies a client expression using
// package index and an optional local flow. flow may be nil during the
// package-wide field scan.
func redirectGuardClassifyClientExprStatic(pf *redirectGuardFile, pkg *redirectGuardPkg, expr ast.Expr, flow *redirectGuardFlow) redirectGuardSafety {
	return redirectGuardClassifyClientExpr(pf, pkg, expr, flow, nil, map[string]bool{})
}

func redirectGuardClassifyClientExpr(pf *redirectGuardFile, pkg *redirectGuardPkg, expr ast.Expr, flow *redirectGuardFlow, tc *redirectGuardTypeContext, busy map[string]bool) redirectGuardSafety {
	switch e := unwrapParen(expr).(type) {
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return redirectGuardClassifyClientExpr(pf, pkg, e.X, flow, tc, busy)
		}
		return redirectGuardUnknown
	case *ast.Ident:
		if pf.imp.dot && e.Name == "DefaultClient" && e.Obj == nil {
			return redirectGuardMissing
		}
		if flow != nil {
			if v := flow.clients[e.Name]; v != nil {
				return v.safety
			}
		}
		// A bare identifier that names a package-level *http.Client var is not
		// resolvable to a literal here; stay unknown (never a false positive).
		return redirectGuardUnknown
	case *ast.SelectorExpr:
		if pf.imp.isHTTPSelector(e, "DefaultClient") {
			return redirectGuardMissing
		}
		if pf.imp.isHTTPPackage(e.X) {
			// http.Client is a type, not a value.
			return redirectGuardUnknown
		}
		// Struct field access such as c.httpClient.
		if flow != nil {
			if v := flow.clients[redirectGuardExprKey(e)]; v != nil {
				return v.safety
			}
		}
		// Prefer the precise receiver/parameter type so two structs that both
		// declare an httpClient field are never merged.
		if root, ok := unwrapParen(e.X).(*ast.Ident); ok {
			if typeName, ok := tc.resolveRoot(root); ok {
				if byField := pkg.fieldSafety[typeName]; byField != nil {
					if s, ok := byField[e.Sel.Name]; ok {
						return s
					}
				}
			}
		}
		if typeName, ok := redirectGuardRootReceiverType(pf, pkg, e); ok {
			if byField := pkg.fieldSafety[typeName]; byField != nil {
				if s, ok := byField[e.Sel.Name]; ok {
					return s
				}
			}
		}
		return redirectGuardUnknown
	case *ast.CompositeLit:
		if pf.imp.isHTTPClientType(e.Type) {
			return redirectGuardClassifyClientLiteral(pf, pkg, e, flow, busy)
		}
		// Same-package struct literal (e.g. &client{http: ...}): find its field.
		if typeName := redirectGuardTypeName(e.Type); typeName != "" {
			return redirectGuardClassifyStructLiteral(pf, pkg, typeName, e, flow, tc, busy)
		}
		return redirectGuardUnknown
	case *ast.CallExpr:
		return redirectGuardClassifyClientCall(pf, pkg, e, flow, busy)
	}
	return redirectGuardUnknown
}

func redirectGuardClassifyClientLiteral(pf *redirectGuardFile, pkg *redirectGuardPkg, lit *ast.CompositeLit, flow *redirectGuardFlow, busy map[string]bool) redirectGuardSafety {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok || key.Name != "CheckRedirect" {
			continue
		}
		return redirectGuardCallbackSafety(pf, pkg, kv.Value, flow, busy)
	}
	// No CheckRedirect field: nil policy => default redirect following.
	if len(lit.Elts) > 0 {
		// Positional literal: net/http.Client field 2 is CheckRedirect.
		hasKeyed := false
		for _, elt := range lit.Elts {
			if _, ok := elt.(*ast.KeyValueExpr); ok {
				hasKeyed = true
			}
		}
		if !hasKeyed && len(lit.Elts) >= 2 {
			if redirectGuardExprIsNil(lit.Elts[1]) {
				return redirectGuardMissing
			}
			return redirectGuardCallbackSafety(pf, pkg, lit.Elts[1], flow, busy)
		}
	}
	return redirectGuardMissing
}

func redirectGuardClassifyStructLiteral(pf *redirectGuardFile, pkg *redirectGuardPkg, typeName string, lit *ast.CompositeLit, flow *redirectGuardFlow, tc *redirectGuardTypeContext, busy map[string]bool) redirectGuardSafety {
	st := pkg.structs[typeName]
	if st == nil {
		return redirectGuardUnknown
	}
	var worst redirectGuardSafety
	found := false
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		field := st.fields[key.Name]
		if field == nil || !field.httpClient {
			continue
		}
		found = true
		s := redirectGuardClassifyClientExpr(pf, pkg, kv.Value, flow, tc, busy)
		if s == redirectGuardUnknown {
			continue
		}
		if redirectGuardSafetyRank(s) > redirectGuardSafetyRank(worst) {
			worst = s
		}
	}
	if found && worst != redirectGuardUnknown {
		return worst
	}
	return redirectGuardUnknown
}

func redirectGuardClassifyClientCall(pf *redirectGuardFile, pkg *redirectGuardPkg, call *ast.CallExpr, flow *redirectGuardFlow, busy map[string]bool) redirectGuardSafety {
	// ext.NewSafeHTTPClient / ext.CloneNoRedirectClient are always guarded.
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && pf.imp.isHTTPPackage(sel.X) {
		// net/http helpers do not construct clients safely.
		return redirectGuardUnknown
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if pkgName, ok := redirectGuardExternalPackageName(pf, sel.X); ok && pkgName == "ext" {
			switch sel.Sel.Name {
			case "NewSafeHTTPClient", "CloneNoRedirectClient":
				return redirectGuardSafe
			case "NewRedirectCheck":
				// Returns a CheckRedirect function, not a client; the policy is
				// evaluated when the value is used as CheckRedirect.
				return redirectGuardUnknown
			}
		}
	}
	// Same-package constructor call. Resolve through parser object identity
	// (handles receiver methods and shadowing) with a name fallback.
	var fn *redirectGuardFunc
	switch f := call.Fun.(type) {
	case *ast.Ident:
		fn = redirectGuardFuncForIdent(pkg, f)
	case *ast.SelectorExpr:
		// Method value call, e.g. a.httpClient(...). The receiver type is not
		// available at this package-level classification, so require a unique
		// method name to avoid cross-type attribution.
		fn = redirectGuardLookupFuncByName(pkg, f.Sel.Name)
	}
	if fn == nil {
		return redirectGuardUnknown
	}
	return pkg.resolveFuncSafety(fn.key, pf, busy)
}

// redirectGuardExternalPackageName resolves the local qualifier of an imported
// package other than net/http (best effort via import path suffix).
func redirectGuardExternalPackageName(pf *redirectGuardFile, expr ast.Expr) (string, bool) {
	id, ok := unwrapParen(expr).(*ast.Ident)
	if !ok || id.Obj != nil {
		return "", false
	}
	for _, spec := range pf.file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := filepath.Base(path)
		local := name
		if spec.Name != nil {
			if spec.Name.Name == "." || spec.Name.Name == "_" {
				continue
			}
			local = spec.Name.Name
		}
		if local == id.Name && (strings.HasSuffix(path, "/ext") || name == "ext") {
			return "ext", true
		}
	}
	return "", false
}

// redirectGuardExtRedirectCheckSafe inspects the ext.RedirectPolicy literal
// passed to ext.NewRedirectCheck. The zero value denies cross-origin
// redirects. When AllowCrossOrigin is enabled, the shared primitive only
// strips Authorization, Cookie, Proxy-Authorization and Referer, so custom
// credential headers survive; the policy is accepted here only when a
// CheckTarget is present and itself enforces an aborting same-origin guard.
// A policy supplied through a non-literal value cannot be proven restrictive
// and is treated as unsafe.
func redirectGuardExtRedirectCheckSafe(pf *redirectGuardFile, pkg *redirectGuardPkg, call *ast.CallExpr, flow *redirectGuardFlow, busy map[string]bool) bool {
	return redirectGuardExtRedirectCheckSafety(pf, pkg, call, flow, busy) == redirectGuardSafe
}

// redirectGuardExtRedirectCheckSafety classifies an ext.NewRedirectCheck
// literal. A default-deny policy is fully safe. A policy that may allow
// cross-origin redirects is only safe for the standard credential headers:
// NewRedirectCheck deletes Authorization, Cookie and Proxy-Authorization on
// every cross-origin hop, but custom vendor headers survive. A restrictive
// CheckTarget proven to enforce same origin upgrades the policy to fully safe.
func redirectGuardExtRedirectCheckSafety(pf *redirectGuardFile, pkg *redirectGuardPkg, call *ast.CallExpr, flow *redirectGuardFlow, busy map[string]bool) redirectGuardSafety {
	if len(call.Args) == 0 {
		return redirectGuardSafe
	}
	lit, ok := unwrapParen(call.Args[0]).(*ast.CompositeLit)
	if !ok {
		return redirectGuardUnsafe
	}
	allowPresent := false
	allowValue := false
	allowKnown := false
	var checkTarget ast.Expr
	checkTargetSet := false
	var positional []ast.Expr
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			positional = append(positional, elt)
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		switch key.Name {
		case "AllowCrossOrigin":
			allowPresent = true
			allowValue, allowKnown = redirectGuardBoolValue(kv.Value)
		case "CheckTarget":
			checkTarget = kv.Value
			checkTargetSet = true
		}
	}
	// Accept unkeyed literals following ext.RedirectPolicy's field order
	// (MaxRedirects, AllowCrossOrigin, AllowCrossOriginHead,
	// ErrorOnTooMany, ErrorOnReject, CheckTarget).
	if !allowPresent && len(positional) >= 2 {
		allowPresent = true
		allowValue, allowKnown = redirectGuardBoolValue(positional[1])
	}
	if !checkTargetSet && len(positional) >= 6 {
		checkTarget = positional[5]
	}
	// An unset field (zero value) or a literal false provably denies
	// cross-origin redirects. Any other value -- literal true, a variable or
	// a call -- may permit them. The shared policy still strips the standard
	// credential headers on such hops, so only custom headers remain exposed;
	// a proven restrictive CheckTarget makes the whole policy safe.
	if !allowPresent || (allowKnown && !allowValue) {
		return redirectGuardSafe
	}
	if checkTarget != nil && redirectGuardCheckTargetSafe(pf, pkg, checkTarget, busy) {
		return redirectGuardSafe
	}
	return redirectGuardSensitiveStripped
}

// redirectGuardBoolValue resolves a literal true/false identifier. known is
// false for any non-literal expression (variable, call, etc.).
func redirectGuardBoolValue(expr ast.Expr) (value bool, known bool) {
	id, ok := unwrapParen(expr).(*ast.Ident)
	if !ok {
		return false, false
	}
	switch id.Name {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// redirectGuardCheckTargetSafe resolves a CheckTarget function value and
// requires the same aborting origin guard the gate accepts elsewhere.
func redirectGuardCheckTargetSafe(pf *redirectGuardFile, pkg *redirectGuardPkg, value ast.Expr, busy map[string]bool) bool {
	switch v := unwrapParen(value).(type) {
	case *ast.FuncLit:
		if v.Body == nil {
			return false
		}
		return redirectGuardCallbackBodySafe(pf, pkg, v.Body, v.Type.Params, nil, busy)
	case *ast.Ident:
		if fn := redirectGuardFuncForIdent(pkg, v); fn != nil {
			return redirectGuardNamedFuncSafe(fn.file, pkg, fn, busy)
		}
	case *ast.SelectorExpr:
		if fn := redirectGuardLookupFuncByName(pkg, v.Sel.Name); fn != nil {
			return redirectGuardNamedFuncSafe(fn.file, pkg, fn, busy)
		}
	}
	return false
}

// resolveFuncSafety computes the safety of the *http.Client a constructor
// returns, lazily and with cycle protection.
func (pkg *redirectGuardPkg) resolveFuncSafety(key string, caller *redirectGuardFile, busy map[string]bool) redirectGuardSafety {
	if s, ok := pkg.funcSafety[key]; ok {
		return s
	}
	if pkg.funcBusy[key] || busy[key] {
		return redirectGuardUnknown
	}
	fn := pkg.funcs[key]
	if fn == nil {
		return redirectGuardUnknown
	}
	pkg.funcBusy[key] = true
	defer delete(pkg.funcBusy, key)

	// Only results whose declared type is an http.Client or a same-package
	// struct carrying one matter; an accompanying error result must not be
	// mistaken for an unresolved client path.
	var clientResultIdx map[int]bool
	if fn.decl.Type != nil && fn.decl.Type.Results != nil {
		clientResultIdx = map[int]bool{}
		pos := 0
		for _, field := range fn.decl.Type.Results.List {
			count := len(field.Names)
			if count == 0 {
				count = 1
			}
			for k := 0; k < count; k++ {
				if redirectGuardResultIsClientType(fn.file, pkg, field.Type) {
					clientResultIdx[pos] = true
				}
				pos++
			}
		}
	}
	if len(clientResultIdx) == 0 {
		pkg.funcSafety[key] = redirectGuardUnknown
		return redirectGuardUnknown
	}

	// Analyze the body with a local flow so `c := &http.Client{...}; return c`
	// resolves, then inspect every top-level return (not returns nested in a
	// CheckRedirect closure).
	an := redirectGuardNewAnalyzer(fn.file, pkg)
	an.receiverType = fn.recvType
	an.receiverName = redirectGuardReceiverName(fn.decl.Recv)
	an.paramTypes = map[string]string{}
	flow := redirectGuardNewFlow()
	an.bindParams(fn.decl.Type, flow)
	an.processBlock(fn.decl.Body, flow, true)

	worst := redirectGuardSafe
	sawClientReturn := false
	hasUnknown := false
	ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		for i, r := range ret.Results {
			if !clientResultIdx[i] {
				continue
			}
			s := redirectGuardClassifyClientExpr(fn.file, pkg, r, flow, an.typeContext(), busy)
			sawClientReturn = true
			switch s {
			case redirectGuardMissing:
				worst = redirectGuardMissing
			case redirectGuardUnsafe:
				if worst != redirectGuardMissing {
					worst = redirectGuardUnsafe
				}
			case redirectGuardSensitiveStripped:
				if worst == redirectGuardSafe {
					worst = redirectGuardSensitiveStripped
				}
			case redirectGuardUnknown:
				hasUnknown = true
			}
		}
		return true
	})
	if !sawClientReturn {
		worst = redirectGuardUnknown
	}
	// An unresolved return path prevents a fully safe aggregate. A definite
	// unsafe/missing result still wins, and a stripping result is a concrete
	// policy state that is preserved rather than collapsed to unknown.
	if hasUnknown && worst == redirectGuardSafe {
		worst = redirectGuardUnknown
	}
	pkg.funcSafety[key] = worst
	return worst
}

// redirectGuardResultIsClientType reports whether a declared result type is
// net/http.Client (or a pointer to it) or a same-package struct that has an
// http.Client-typed field.
func redirectGuardResultIsClientType(pf *redirectGuardFile, pkg *redirectGuardPkg, typ ast.Expr) bool {
	if pf.imp.isHTTPClientType(typ) {
		return true
	}
	if tn := redirectGuardSamePkgStructType(pkg, typ); tn != "" {
		return redirectGuardStructHasHTTPClientField(pkg, tn)
	}
	return false
}

// redirectGuardRootReceiverType resolves the struct type behind a selector
// root inside the currently analyzed method, using the enclosing FuncDecl.
func redirectGuardRootReceiverType(pf *redirectGuardFile, pkg *redirectGuardPkg, sel *ast.SelectorExpr) (string, bool) {
	root, ok := unwrapParen(sel.X).(*ast.Ident)
	if !ok {
		return "", false
	}
	_ = root
	// If the field name exists on exactly one http-client struct, attribute it.
	var match string
	count := 0
	for typeName, st := range pkg.structs {
		if f, ok := st.fields[sel.Sel.Name]; ok && f.httpClient {
			match = typeName
			count++
		}
	}
	if count == 1 {
		return match, true
	}
	return "", false
}

// ---- callback policy (rule a) -------------------------------------------

// redirectGuardCallbackIsSafe reports whether a CheckRedirect value enforces a
// non-following or origin/scheme-safe policy.
func redirectGuardCallbackIsSafe(pf *redirectGuardFile, pkg *redirectGuardPkg, value ast.Expr, flow *redirectGuardFlow, busy map[string]bool) bool {
	return redirectGuardCallbackSafety(pf, pkg, value, flow, busy) == redirectGuardSafe
}

// redirectGuardCallbackSafety classifies a CheckRedirect value. It is
// tri-state so an ext policy that strips standard credential headers can be
// distinguished from a fully proven origin guard.
func redirectGuardCallbackSafety(pf *redirectGuardFile, pkg *redirectGuardPkg, value ast.Expr, flow *redirectGuardFlow, busy map[string]bool) redirectGuardSafety {
	switch v := unwrapParen(value).(type) {
	case *ast.FuncLit:
		if redirectGuardCallbackBodySafe(pf, pkg, v.Body, v.Type.Params, flow, busy) {
			return redirectGuardSafe
		}
		return redirectGuardUnsafe
	case *ast.Ident:
		// Local func variable (check := ...) takes precedence.
		if flow != nil {
			if fnExpr, ok := flow.fnVars[v.Name]; ok {
				key := "fnvar:" + v.Name
				if busy[key] {
					// Cyclic local alias chain: cannot prove safety.
					return redirectGuardUnsafe
				}
				busy[key] = true
				defer delete(busy, key)
				return redirectGuardCallbackSafety(pf, pkg, fnExpr, flow, busy)
			}
		}
		if fn := redirectGuardFuncForIdent(pkg, v); fn != nil {
			if redirectGuardNamedFuncSafe(fn.file, pkg, fn, busy) {
				return redirectGuardSafe
			}
			return redirectGuardUnsafe
		}
		if vv, ok := redirectGuardPackageVar(pkg, v); ok {
			key := "var:" + v.Name
			if busy[key] {
				return redirectGuardUnsafe
			}
			busy[key] = true
			defer delete(busy, key)
			// Package-level initializers cannot see the caller's local
			// fnVars; pass nil so a same-named local cannot mask the value.
			return redirectGuardCallbackSafety(vv.file, pkg, vv.expr, nil, busy)
		}
		// ext.NoRedirectCheck is a selector value, handled below; a bare
		// shadowed local that is not a function cannot be proven safe.
		return redirectGuardUnsafe
	case *ast.SelectorExpr:
		if pf.imp.isHTTPSelector(v.X, "ErrUseLastResponse") {
			// Not a function value, but harmless.
			return redirectGuardSafe
		}
		if name, ok := redirectGuardExternalPackageName(pf, v.X); ok && name == "ext" {
			if v.Sel.Name == "NoRedirectCheck" {
				return redirectGuardSafe
			}
		}
		// Same-package method value receiver.Method.
		if fn := pkg.funcs[v.Sel.Name]; fn != nil {
			if redirectGuardNamedFuncSafe(pf, pkg, fn, busy) {
				return redirectGuardSafe
			}
			return redirectGuardUnsafe
		}
		return redirectGuardUnsafe
	case *ast.CallExpr:
		// ext.NewRedirectCheck(policy) is safe only when the policy denies
		// cross-origin redirects or its CheckTarget enforces that.
		if sel, ok := v.Fun.(*ast.SelectorExpr); ok {
			if name, ok := redirectGuardExternalPackageName(pf, sel.X); ok && name == "ext" && sel.Sel.Name == "NewRedirectCheck" {
				return redirectGuardExtRedirectCheckSafety(pf, pkg, v, flow, busy)
			}
			if fn := redirectGuardLookupFuncByName(pkg, sel.Sel.Name); fn != nil {
				if redirectGuardNamedFuncSafe(pf, pkg, fn, busy) {
					return redirectGuardSafe
				}
				return redirectGuardUnsafe
			}
		}
		if id, ok := v.Fun.(*ast.Ident); ok && id.Obj == nil {
			if fn := pkg.funcs[id.Name]; fn != nil {
				if redirectGuardNamedFuncSafe(pf, pkg, fn, busy) {
					return redirectGuardSafe
				}
				return redirectGuardUnsafe
			}
		}
	}
	return redirectGuardUnsafe
}

func redirectGuardNamedFuncSafe(pf *redirectGuardFile, pkg *redirectGuardPkg, fn *redirectGuardFunc, busy map[string]bool) bool {
	key := fn.key
	if busy[key] {
		return false
	}
	busy[key] = true
	defer delete(busy, key)
	body := fn.decl.Body
	params := fn.decl.Type.Params
	// Reuse body safety with the function's own import context and a nil flow.
	return redirectGuardCallbackBodySafe(fn.file, pkg, body, params, nil, busy)
}

// redirectGuardCallbackBodySafe implements the two accepted protections:
// every return directly yields http.ErrUseLastResponse, or the body performs
// same-origin / anti-downgrade validation against the previous request.
func redirectGuardCallbackBodySafe(pf *redirectGuardFile, pkg *redirectGuardPkg, body *ast.BlockStmt, params *ast.FieldList, flow *redirectGuardFlow, busy map[string]bool) bool {
	if body == nil {
		return false
	}
	if redirectGuardAllReturnsRefuse(pf, body) {
		return true
	}
	// Safety requires the guard to actually control the redirect result: a
	// copy not dominated by an aborting origin guard, or a comparison merely
	// computed for its value, is unsafe.
	return redirectGuardCallbackOriginSafe(pf, pkg, body, params, flow, busy)
}

// redirectGuardCallbackOriginSafe reports whether every path that continues
// the redirect has passed an effective same-origin guard, or a validation
// helper whose error is checked and aborts the redirect.
func redirectGuardCallbackOriginSafe(pf *redirectGuardFile, pkg *redirectGuardPkg, body *ast.BlockStmt, params *ast.FieldList, flow *redirectGuardFlow, busy map[string]bool) bool {
	if body == nil {
		return false
	}
	reqName, viaName := redirectGuardParamNames(params)
	if reqName == "" {
		reqName = "req"
	}
	if viaName == "" {
		viaName = "via"
	}
	copies, guardedEnd := redirectGuardCallbackAnalysis(pf, pkg, body, reqName, viaName, flow, busy)
	if len(copies) > 0 {
		return false
	}
	if guardedEnd {
		return true
	}
	return redirectGuardValidatorErrorAborts(pf, pkg, body, flow, busy)
}

// redirectGuardValidatorErrorAborts recognizes the separate-statement helper
// pattern:
//
//	err := check(req, via)
//	if err != nil { return err }
//
// where the helper is a same-package validator or an ext.NewRedirectCheck
// value. Merely calling a validator without checking its error is not enough.
func redirectGuardValidatorErrorAborts(pf *redirectGuardFile, pkg *redirectGuardPkg, body *ast.BlockStmt, flow *redirectGuardFlow, busy map[string]bool) bool {
	errVars := map[string]bool{}
	recordCall := func(lhs []ast.Expr, rhs []ast.Expr) {
		for i, r := range rhs {
			call, ok := unwrapParen(r).(*ast.CallExpr)
			if !ok || !redirectGuardCallValidates(pf, pkg, call, flow, busy) {
				continue
			}
			if i < len(lhs) {
				if id, ok := unwrapParen(lhs[i]).(*ast.Ident); ok {
					errVars[id.Name] = true
				}
			}
		}
	}
	for _, stmt := range body.List {
		switch s := stmt.(type) {
		case *ast.AssignStmt:
			recordCall(s.Lhs, s.Rhs)
		case *ast.DeclStmt:
			if gen, ok := s.Decl.(*ast.GenDecl); ok {
				for _, spec := range gen.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						recordCall(redirectGuardIdentExprs(vs.Names), vs.Values)
					}
				}
			}
		case *ast.IfStmt:
			if s.Body != nil && redirectGuardBlockReturns(s.Body) && s.Cond != nil &&
				redirectGuardValidatorConditionRejects(s.Cond, errVars) {
				return true
			}
		}
	}
	return false
}

func redirectGuardIdentExprs(names []*ast.Ident) []ast.Expr {
	out := make([]ast.Expr, len(names))
	for i, n := range names {
		out[i] = n
	}
	return out
}

func redirectGuardParamNames(fl *ast.FieldList) (req, via string) {
	if fl == nil {
		return "", ""
	}
	idx := 0
	for _, field := range fl.List {
		for _, name := range field.Names {
			if idx == 0 {
				req = name.Name
			} else if idx == 1 {
				via = name.Name
			}
			idx++
		}
	}
	return req, via
}

// redirectGuardAllReturnsRefuse reports whether every return in the body
// (not descending into nested function literals) directly returns
// http.ErrUseLastResponse.
func redirectGuardAllReturnsRefuse(pf *redirectGuardFile, body *ast.BlockStmt) bool {
	var rets []*ast.ReturnStmt
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if r, ok := n.(*ast.ReturnStmt); ok {
			rets = append(rets, r)
		}
		return true
	})
	if len(rets) == 0 {
		return false
	}
	for _, r := range rets {
		if len(r.Results) != 1 || !redirectGuardIsErrUseLastResponse(pf, r.Results[0]) {
			return false
		}
	}
	return true
}

func redirectGuardIsErrUseLastResponse(pf *redirectGuardFile, expr ast.Expr) bool {
	return pf.imp.isHTTPSelector(expr, "ErrUseLastResponse")
}

// redirectGuardIsURLSelector reports whether x is root.URL or
// viaName[index].URL.
func redirectGuardIsURLSelector(x ast.Expr, root string, prev bool) bool {
	sel, ok := unwrapParen(x).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "URL" {
		return false
	}
	if prev {
		return redirectGuardIsViaIndex(sel.X, root)
	}
	id, ok := unwrapParen(sel.X).(*ast.Ident)
	return ok && id.Name == root
}

// redirectGuardURLComponent classifies a target or previous URL field as
// scheme, hostport (URL.Host including the port), host (Hostname() without a
// port) or port (URL.Port()).
func redirectGuardURLComponent(expr ast.Expr, root string, prev bool) (string, bool) {
	e := unwrapParen(expr)
	if call, ok := e.(*ast.CallExpr); ok {
		if sel, ok := unwrapParen(call.Fun).(*ast.SelectorExpr); ok &&
			redirectGuardIsURLSelector(sel.X, root, prev) {
			switch sel.Sel.Name {
			case "Hostname":
				return "host", true
			case "Port":
				return "port", true
			}
		}
		return "", false
	}
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || !redirectGuardIsURLSelector(sel.X, root, prev) {
		return "", false
	}
	switch sel.Sel.Name {
	case "Scheme":
		return "scheme", true
	case "Host":
		return "hostport", true
	case "Port":
		return "port", true
	}
	return "", false
}

// redirectGuardOriginProof is a recognized origin predicate. Components
// lists the URL pieces it covers; complete means scheme plus host and port.
type redirectGuardOriginProof struct {
	found    bool
	mismatch bool
	complete bool
	comps    map[string]bool
}

// redirectGuardOriginComplete reports whether the covered components prove a
// full origin: equal scheme and host (URL.Host) or host plus port.
func redirectGuardOriginComplete(comps map[string]bool) bool {
	if !comps["scheme"] {
		return false
	}
	if comps["hostport"] {
		return true
	}
	return comps["host"] && comps["port"]
}

// redirectGuardAnalyzeOrigin evaluates an origin comparison condition and
// enforces the polarity/composition rules: a mismatch rejection may use OR
// composition and a positive same-origin guard may use AND composition.
func redirectGuardAnalyzeOrigin(pf *redirectGuardFile, expr ast.Expr, reqName, viaName string) *redirectGuardOriginProof {
	switch e := unwrapParen(expr).(type) {
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			if p := redirectGuardAnalyzeOrigin(pf, e.X, reqName, viaName); p != nil {
				p.mismatch = !p.mismatch
				return p
			}
		}
	case *ast.BinaryExpr:
		if comp, mismatch, ok := redirectGuardOriginAtomic(pf, e, reqName, viaName); ok {
			return &redirectGuardOriginProof{found: true, mismatch: mismatch, comps: map[string]bool{comp: true}}
		}
		if comp, mismatch, ok := redirectGuardEqualFoldOrigin(pf, e, reqName, viaName); ok {
			return &redirectGuardOriginProof{found: true, mismatch: mismatch, comps: map[string]bool{comp: true}}
		}
		if e.Op == token.LOR || e.Op == token.LAND {
			lp := redirectGuardAnalyzeOrigin(pf, e.X, reqName, viaName)
			rp := redirectGuardAnalyzeOrigin(pf, e.Y, reqName, viaName)
			if lp == nil && rp == nil {
				return nil
			}
			if e.Op == token.LOR {
				// OR rejection is safe only when every recognized side is a
				// mismatch comparison; a same-origin disjunct can be true on
				// a match and must not count as rejection.
				if (lp != nil && !lp.mismatch) || (rp != nil && !rp.mismatch) {
					return nil
				}
				comps := map[string]bool{}
				if lp != nil {
					for c := range lp.comps {
						comps[c] = true
					}
				}
				if rp != nil {
					for c := range rp.comps {
						comps[c] = true
					}
				}
				return &redirectGuardOriginProof{found: true, mismatch: true, comps: comps, complete: redirectGuardOriginComplete(comps)}
			}
			// AND positive guard is safe only when every recognized side is a
			// same-origin comparison; a mismatch disjunct can fail to reject.
			if (lp != nil && lp.mismatch) || (rp != nil && rp.mismatch) {
				return nil
			}
			comps := map[string]bool{}
			if lp != nil {
				for c := range lp.comps {
					comps[c] = true
				}
			}
			if rp != nil {
				for c := range rp.comps {
					comps[c] = true
				}
			}
			return &redirectGuardOriginProof{found: true, mismatch: false, comps: comps, complete: redirectGuardOriginComplete(comps)}
		}
	case *ast.CallExpr:
		if redirectGuardSameOriginCall(pf, e, reqName, viaName) {
			comps := map[string]bool{"scheme": true, "hostport": true, "host": true, "port": true}
			return &redirectGuardOriginProof{found: true, mismatch: false, complete: true, comps: comps}
		}
		if comp, ok := redirectGuardEqualFoldHostCallComponent(pf, e, reqName, viaName); ok {
			return &redirectGuardOriginProof{found: true, mismatch: false, comps: map[string]bool{comp: true}}
		}
	}
	return nil
}

// redirectGuardOriginAtomic recognizes an ==/!= comparison of the same URL
// component on target and previous requests.
func redirectGuardOriginAtomic(pf *redirectGuardFile, bin *ast.BinaryExpr, reqName, viaName string) (string, bool, bool) {
	if bin.Op != token.EQL && bin.Op != token.NEQ {
		return "", false, false
	}
	tc1, ok1 := redirectGuardURLComponent(bin.X, reqName, false)
	pc1, ok2 := redirectGuardURLComponent(bin.Y, viaName, true)
	if ok1 && ok2 && tc1 == pc1 {
		return tc1, bin.Op == token.NEQ, true
	}
	tc2, ok3 := redirectGuardURLComponent(bin.X, viaName, true)
	pc2, ok4 := redirectGuardURLComponent(bin.Y, reqName, false)
	if ok3 && ok4 && tc2 == pc2 {
		return tc2, bin.Op == token.NEQ, true
	}
	return "", false, false
}

// redirectGuardEqualFoldOrigin recognizes strings.EqualFold(...) compared to
// true/false and returns the covered component and mismatch polarity.
func redirectGuardEqualFoldOrigin(pf *redirectGuardFile, bin *ast.BinaryExpr, reqName, viaName string) (string, bool, bool) {
	var call *ast.CallExpr
	var lit *ast.Ident
	if c, ok := unwrapParen(bin.X).(*ast.CallExpr); ok && redirectGuardEqualFoldHostCall(pf, c, reqName, viaName) {
		call = c
		if id, ok := unwrapParen(bin.Y).(*ast.Ident); ok {
			lit = id
		}
	} else if c, ok := unwrapParen(bin.Y).(*ast.CallExpr); ok && redirectGuardEqualFoldHostCall(pf, c, reqName, viaName) {
		call = c
		if id, ok := unwrapParen(bin.X).(*ast.Ident); ok {
			lit = id
		}
	}
	if call == nil || lit == nil {
		return "", false, false
	}
	comp, ok := redirectGuardEqualFoldHostCallComponent(pf, call, reqName, viaName)
	if !ok {
		return "", false, false
	}
	switch lit.Name {
	case "true":
		return comp, bin.Op == token.NEQ, true
	case "false":
		return comp, bin.Op == token.EQL, true
	}
	return "", false, false
}

// redirectGuardIsViaIndex reports whether expr is viaName[index] (any index,
// including len(via)-1).
func redirectGuardIsViaIndex(expr ast.Expr, viaName string) bool {
	idx, ok := unwrapParen(expr).(*ast.IndexExpr)
	if !ok {
		return false
	}
	id, ok := unwrapParen(idx.X).(*ast.Ident)
	return ok && id.Name == viaName
}

// redirectGuardCallValidates resolves a call to a validation helper.
func redirectGuardCallValidates(pf *redirectGuardFile, pkg *redirectGuardPkg, call *ast.CallExpr, flow *redirectGuardFlow, busy map[string]bool) bool {
	// Local func variable bound to ext.NewRedirectCheck or a helper.
	if id, ok := call.Fun.(*ast.Ident); ok {
		if flow != nil {
			if fnExpr, ok := flow.fnVars[id.Name]; ok {
				if redirectGuardFuncValueValidates(pf, pkg, fnExpr, busy) {
					return true
				}
			}
		}
		if fn := redirectGuardFuncForIdent(pkg, id); fn != nil {
			return redirectGuardNamedFuncValidates(fn.file, pkg, fn, busy)
		}
		if vv, ok := redirectGuardPackageVar(pkg, id); ok {
			return redirectGuardFuncValueValidates(vv.file, pkg, vv.expr, busy)
		}
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if name, ok := redirectGuardExternalPackageName(pf, sel.X); ok && name == "ext" && sel.Sel.Name == "NewRedirectCheck" {
			return redirectGuardExtRedirectCheckSafe(pf, pkg, call, flow, busy)
		}
		if fn := redirectGuardLookupFuncByName(pkg, sel.Sel.Name); fn != nil {
			return redirectGuardNamedFuncValidates(fn.file, pkg, fn, busy)
		}
	}
	return false
}

func redirectGuardFuncValueValidates(pf *redirectGuardFile, pkg *redirectGuardPkg, expr ast.Expr, busy map[string]bool) bool {
	switch v := unwrapParen(expr).(type) {
	case *ast.FuncLit:
		return redirectGuardCallbackOriginSafe(pf, pkg, v.Body, v.Type.Params, nil, busy)
	case *ast.CallExpr:
		if sel, ok := v.Fun.(*ast.SelectorExpr); ok {
			if name, ok := redirectGuardExternalPackageName(pf, sel.X); ok && name == "ext" && sel.Sel.Name == "NewRedirectCheck" {
				return redirectGuardExtRedirectCheckSafe(pf, pkg, v, nil, busy)
			}
		}
	case *ast.Ident:
		if fn := redirectGuardFuncForIdent(pkg, v); fn != nil {
			return redirectGuardNamedFuncValidates(fn.file, pkg, fn, busy)
		}
		if vv, ok := redirectGuardPackageVar(pkg, v); ok {
			return redirectGuardFuncValueValidates(vv.file, pkg, vv.expr, busy)
		}
	}
	return false
}

func redirectGuardNamedFuncValidates(pf *redirectGuardFile, pkg *redirectGuardPkg, fn *redirectGuardFunc, busy map[string]bool) bool {
	key := fn.key
	if busy[key] {
		return false
	}
	busy[key] = true
	defer delete(busy, key)
	return redirectGuardCallbackOriginSafe(fn.file, pkg, fn.decl.Body, fn.decl.Type.Params, nil, busy)
}

// ---- header detection ---------------------------------------------------

// redirectGuardSensitiveHeadersForCheckRedirect are headers whose explicit
// re-copy into the next request inside a CheckRedirect can leak credentials.
var redirectGuardSensitiveHeadersForCheckRedirect = map[string]bool{
	"authorization":       true,
	"proxy-authorization": true,
	"cookie":              true,
	"x-api-key":           true,
	"x-auth-token":        true,
	"private-token":       true,
	"api-key":             true,
	"x-access-token":      true,
}

// redirectGuardCustomAuthHeaders are custom credential headers net/http does
// not strip during redirects: copyHeaders keeps every non-sensitive header
// regardless of host or scheme.
var redirectGuardCustomAuthHeaders = map[string]bool{
	"x-api-key":      true,
	"x-auth-token":   true,
	"private-token":  true,
	"api-key":        true,
	"x-access-token": true,
	"x-token":        true,
}

// redirectGuardStdlibRetainedHeaders are the standard credential headers
// copyHeaders treats as sensitive but still copies when the redirect target is
// the same host or a subdomain. The decision uses only the host name
// (shouldCopyHeaderOnRedirect -> isDomainOrSubdomain on Hostname), so a port
// change or an HTTPS downgrade does not break the match: example.com keeps
// these headers on https://sub.example.com:8443 and even on the plain-HTTP
// equivalent. A permissive CheckRedirect therefore cannot be treated as safe
// merely because the standard library strips them for unrelated domains.
var redirectGuardStdlibRetainedHeaders = map[string]bool{
	"authorization":       true,
	"cookie":              true,
	"proxy-authorization": true,
}

// redirectGuardHeaderName normalizes a canonical header key from a literal.
func redirectGuardHeaderName(expr ast.Expr) (string, bool) {
	lit, ok := unwrapParen(expr).(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	name, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(name)), true
}

// redirectGuardResolveHeaderName resolves a header-name argument that may be
// a string literal or a package-level string constant.
func redirectGuardResolveHeaderName(pkg *redirectGuardPkg, expr ast.Expr) (string, bool) {
	if name, ok := redirectGuardHeaderName(expr); ok {
		return name, true
	}
	if pkg != nil {
		if text, ok := redirectGuardEvalString(pkg, expr, map[string]bool{}); ok && text != "" {
			return strings.ToLower(strings.TrimSpace(text)), true
		}
	}
	return "", false
}

// redirectGuardCallbackSensitiveHeader is the union used inside a
// CheckRedirect callback: the stdlib-sensitive headers (Authorization,
// Proxy-Authorization, Cookie) plus every custom credential header rule (b)
// recognises, including vendor token spellings.
func redirectGuardCallbackSensitiveHeader(pkg *redirectGuardPkg, name string) bool {
	if redirectGuardSensitiveHeadersForCheckRedirect[name] {
		return true
	}
	return redirectGuardIsCustomAuthHeader(name)
}

// redirectGuardIsCustomAuthHeader reports whether a header name is a
// non-stdlib credential header. The curated set is the task's high-certainty
// list; a few unambiguous vendor spellings already used in extensions/ are
// included so the gate also protects those clients.
func redirectGuardIsCustomAuthHeader(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if redirectGuardCustomAuthHeaders[n] {
		return true
	}
	switch {
	case strings.HasSuffix(n, "-api-key"), strings.HasSuffix(n, "-apikey"), strings.HasSuffix(n, "-access-key"):
		return true
	case strings.HasSuffix(n, "-auth-token"), strings.HasSuffix(n, "-access-token"):
		return true
	case strings.Contains(n, "private-token"):
		return true
	case strings.HasSuffix(n, "-webapi-key"):
		return true
	case strings.HasSuffix(n, "-token"):
		// Vendor token headers such as X-Emby-Token. Auth scope/request-id
		// headers do not end in -token and stay out.
		return true
	case strings.HasSuffix(n, "-auth"):
		// Vendor credential headers such as X-Sentry-Auth.
		return true
	}
	return false
}

// redirectGuardIsRuleBCredentialHeader reports whether a request header can
// reach a redirect target without a safe CheckRedirect. Custom credential
// headers are always copied by net/http; the standard credential headers are
// copied to same-domain and subdomain targets even across scheme or port
// changes.
func redirectGuardIsRuleBCredentialHeader(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	return redirectGuardIsCustomAuthHeader(n) || redirectGuardStdlibRetainedHeaders[n]
}

// redirectGuardCallbackCopyInfo describes sensitive header propagation inside
// a CheckRedirect body.
type redirectGuardCopyInfo struct {
	line   int
	detail string
}

// redirectGuardCopiesInNode scans one node for explicit sensitive-header
// propagation (Set/Add/SetCanonical, map-index writes, range copies and
// whole-map replacement from a prior request).
func redirectGuardCopiesInNode(pf *redirectGuardFile, pkg *redirectGuardPkg, node ast.Node, reqName, viaName string) []redirectGuardCopyInfo {
	var copies []redirectGuardCopyInfo
	if node == nil {
		return copies
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok &&
				redirectGuardIsReqHeaderMethod(sel, reqName) &&
				(sel.Sel.Name == "Set" || sel.Sel.Name == "Add" || sel.Sel.Name == "SetCanonical") &&
				len(call.Args) >= 1 {
				if name, ok := redirectGuardResolveHeaderName(pkg, call.Args[0]); ok &&
					redirectGuardCallbackSensitiveHeader(pkg, name) {
					copies = append(copies, redirectGuardCopyInfo{
						line:   pf.fset.Position(call.Pos()).Line,
						detail: fmt.Sprintf("%s.Header.%s copies sensitive header %q in CheckRedirect", reqName, sel.Sel.Name, name),
					})
				}
			}
			// req.SetBasicAuth and req.AddCookie write Authorization and
			// Cookie directly on the request, outside the Header setter.
			if direct, ok := call.Fun.(*ast.SelectorExpr); ok {
				if rid, ok := unwrapParen(direct.X).(*ast.Ident); ok && rid.Name == reqName {
					switch direct.Sel.Name {
					case "SetBasicAuth":
						if len(call.Args) >= 2 {
							copies = append(copies, redirectGuardCopyInfo{
								line:   pf.fset.Position(call.Pos()).Line,
								detail: fmt.Sprintf("%s.SetBasicAuth sets the authorization header in CheckRedirect", reqName),
							})
						}
					case "AddCookie":
						if len(call.Args) >= 1 {
							copies = append(copies, redirectGuardCopyInfo{
								line:   pf.fset.Position(call.Pos()).Line,
								detail: fmt.Sprintf("%s.AddCookie sets the cookie header in CheckRedirect", reqName),
							})
						}
					}
				}
			}
			return true
		}
		rng, ok := n.(*ast.RangeStmt)
		if ok && redirectGuardIsViaHeaderExpr(rng.X, viaName) {
			copies = append(copies, redirectGuardCopyInfo{
				line:   pf.fset.Position(rng.Pos()).Line,
				detail: fmt.Sprintf("ranges over %s[].Header to copy headers into the redirect request", viaName),
			})
			return true
		}
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) == 0 || len(as.Rhs) == 0 {
			return true
		}
		if idx, ok := unwrapParen(as.Lhs[0]).(*ast.IndexExpr); ok {
			if hs, ok := unwrapParen(idx.X).(*ast.SelectorExpr); ok && hs.Sel.Name == "Header" {
				if rid, ok := unwrapParen(hs.X).(*ast.Ident); ok && rid.Name == reqName {
					if name, ok := redirectGuardResolveHeaderName(pkg, idx.Index); ok &&
						redirectGuardCallbackSensitiveHeader(pkg, name) {
						copies = append(copies, redirectGuardCopyInfo{
							line:   pf.fset.Position(as.Pos()).Line,
							detail: fmt.Sprintf("%s.Header[%q] assigns a sensitive header in CheckRedirect", reqName, name),
						})
					}
				}
			}
			return true
		}
		lhs, ok := unwrapParen(as.Lhs[0]).(*ast.SelectorExpr)
		if !ok || lhs.Sel.Name != "Header" {
			return true
		}
		id, ok := unwrapParen(lhs.X).(*ast.Ident)
		if !ok || id.Name != reqName {
			return true
		}
		if redirectGuardExprReferencesViaHeader(as.Rhs[0], viaName) {
			copies = append(copies, redirectGuardCopyInfo{
				line:   pf.fset.Position(as.Pos()).Line,
				detail: fmt.Sprintf("%s.Header is replaced from a prior request header map in CheckRedirect", reqName),
			})
		}
		return true
	})
	return copies
}

// redirectGuardCallbackAnalysis walks the callback body in source order and
// returns only copies not dominated by an aborting same-origin host check,
// together with whether such a guard dominates the end of the body. A copy
// that appears before the check, or on the check's reject branch, is
// unguarded even if a check exists later in the function.
func redirectGuardCallbackAnalysis(pf *redirectGuardFile, pkg *redirectGuardPkg, body *ast.BlockStmt, reqName, viaName string, flow *redirectGuardFlow, busy map[string]bool) (copies []redirectGuardCopyInfo, guardedEnd bool) {
	if body == nil {
		return nil, false
	}
	var out []redirectGuardCopyInfo
	var walk func(list []ast.Stmt, guarded bool) bool
	walk = func(list []ast.Stmt, guarded bool) bool {
		for _, stmt := range list {
			switch s := stmt.(type) {
			case *ast.IfStmt:
				// The init may itself contain a copy before the condition; it
				// is safe only when an earlier dominating guard already ran.
				if s.Init != nil && !guarded {
					out = append(out, redirectGuardCopiesInNode(pf, pkg, s.Init, reqName, viaName)...)
				}
				info := redirectGuardOriginGuardInfo(pf, pkg, s, reqName, viaName, flow, busy)
				bodyGuarded, elseGuarded := guarded, guarded
				after := guarded
				if info.found {
					if info.mismatch {
						// Condition true means cross-origin: the body is the
						// reject path and the else (or fall-through) is safe.
						bodyGuarded = false
						elseGuarded = true
						if redirectGuardBlockReturns(s.Body) {
							after = true
						}
					} else {
						// Condition true means same-origin: the else branch is
						// the reject path. An inverted `if host == same { return }`
						// must not protect code that runs after the statement.
						bodyGuarded = true
						elseGuarded = false
						if s.Else != nil && redirectGuardElseBranchTerminates(s.Else) {
							after = true
						}
					}
				}
				if s.Body != nil {
					walk(s.Body.List, bodyGuarded)
				}
				if s.Else != nil {
					switch e := s.Else.(type) {
					case *ast.BlockStmt:
						walk(e.List, elseGuarded)
					case *ast.IfStmt:
						walk([]ast.Stmt{e}, elseGuarded)
					}
				}
				guarded = after
			case *ast.BlockStmt:
				guarded = walk(s.List, guarded)
			case *ast.ForStmt:
				if s.Init != nil && !guarded {
					out = append(out, redirectGuardCopiesInNode(pf, pkg, s.Init, reqName, viaName)...)
				}
				if s.Body != nil {
					walk(s.Body.List, guarded)
				}
				if s.Post != nil && !guarded {
					out = append(out, redirectGuardCopiesInNode(pf, pkg, s.Post, reqName, viaName)...)
				}
			case *ast.RangeStmt:
				if !guarded && redirectGuardIsViaHeaderExpr(s.X, viaName) {
					out = append(out, redirectGuardCopyInfo{
						line:   pf.fset.Position(s.Pos()).Line,
						detail: fmt.Sprintf("ranges over %s[].Header to copy headers into the redirect request", viaName),
					})
				}
				if s.Body != nil {
					walk(s.Body.List, guarded)
				}
			case *ast.SwitchStmt:
				redirectGuardWalkSwitch(s.Body, guarded, walk)
			case *ast.TypeSwitchStmt:
				redirectGuardWalkSwitch(s.Body, guarded, walk)
			default:
				copies := redirectGuardCopiesInNode(pf, pkg, stmt, reqName, viaName)
				if len(copies) > 0 && !guarded {
					out = append(out, copies...)
				}
			}
		}
		return guarded
	}
	guardedEnd = walk(body.List, false)
	return out, guardedEnd
}

// redirectGuardUnguardedCallbackCopies returns the copies not dominated by an
// aborting origin guard.
func redirectGuardUnguardedCallbackCopies(pf *redirectGuardFile, pkg *redirectGuardPkg, body *ast.BlockStmt, reqName, viaName string, flow *redirectGuardFlow, busy map[string]bool) []redirectGuardCopyInfo {
	copies, _ := redirectGuardCallbackAnalysis(pf, pkg, body, reqName, viaName, flow, busy)
	return copies
}

func redirectGuardWalkSwitch(body *ast.BlockStmt, guarded bool, walk func([]ast.Stmt, bool) bool) {
	if body == nil {
		return
	}
	for _, stmt := range body.List {
		if cc, ok := stmt.(*ast.CaseClause); ok {
			walk(cc.Body, guarded)
		} else {
			walk([]ast.Stmt{stmt}, guarded)
		}
	}
}

// redirectGuardOriginGuardInfo describes an if statement that validates the
// redirect origin and whether its condition is true on a cross-origin
// mismatch. The caller uses the polarity to decide which branch is the reject
// path and whether code after the statement is dominated by the guard.
type redirectGuardOriginCheck struct {
	found    bool
	mismatch bool
	// validator marks an init-bound validator call that enforces origin
	// internally; its condition polarity is still checked separately.
	validator bool
}

func redirectGuardOriginGuardInfo(pf *redirectGuardFile, pkg *redirectGuardPkg, s *ast.IfStmt, reqName, viaName string, flow *redirectGuardFlow, busy map[string]bool) redirectGuardOriginCheck {
	// Canonical validating-helper guard:
	//   if err := check(req, via); err != nil { return err }
	// The init call binds the validation error; the condition must still be a
	// real reject-on-error test. A weakened condition such as
	// `err != nil && reject` must not be accepted.
	if s.Init != nil {
		if errVars := redirectGuardInitValidatorErrorVars(pf, pkg, s.Init, flow, busy); len(errVars) > 0 {
			if s.Cond == nil || redirectGuardValidatorConditionRejects(s.Cond, errVars) {
				return redirectGuardOriginCheck{found: true, mismatch: true, validator: true}
			}
		}
	}
	if s.Cond != nil {
		if proof := redirectGuardAnalyzeOrigin(pf, s.Cond, reqName, viaName); proof != nil && proof.complete {
			return redirectGuardOriginCheck{found: true, mismatch: proof.mismatch}
		}
	}
	return redirectGuardOriginCheck{}
}

// redirectGuardInitValidatorErrorVars returns the identifiers bound to the
// error result of a validation call in an if init statement.
func redirectGuardInitValidatorErrorVars(pf *redirectGuardFile, pkg *redirectGuardPkg, init ast.Stmt, flow *redirectGuardFlow, busy map[string]bool) map[string]bool {
	vars := map[string]bool{}
	add := func(lhs []ast.Expr, rhs []ast.Expr) {
		for i, r := range rhs {
			call, ok := unwrapParen(r).(*ast.CallExpr)
			if !ok || !redirectGuardCallValidates(pf, pkg, call, flow, busy) {
				continue
			}
			if i < len(lhs) {
				if id, ok := unwrapParen(lhs[i]).(*ast.Ident); ok && id.Name != "_" {
					vars[id.Name] = true
				}
			}
		}
	}
	switch x := init.(type) {
	case *ast.AssignStmt:
		add(x.Lhs, x.Rhs)
	case *ast.DeclStmt:
		if gen, ok := x.Decl.(*ast.GenDecl); ok {
			for _, spec := range gen.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					add(redirectGuardIdentExprs(vs.Names), vs.Values)
				}
			}
		}
	}
	return vars
}

// redirectGuardValidatorConditionRejects reports whether a condition rejects
// whenever a validator error is non-nil. AND composition with an unrelated
// boolean weakens the test and is rejected; OR composition is accepted.
func redirectGuardValidatorConditionRejects(expr ast.Expr, errVars map[string]bool) bool {
	switch e := unwrapParen(expr).(type) {
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			return redirectGuardValidatorErrorIs(e.X, errVars, true)
		}
	case *ast.BinaryExpr:
		if ok, reject := redirectGuardValidatorErrorTest(e, errVars); ok {
			return reject
		}
		if e.Op == token.LOR {
			return redirectGuardValidatorConditionRejects(e.X, errVars) ||
				redirectGuardValidatorConditionRejects(e.Y, errVars)
		}
		if e.Op == token.LAND {
			return redirectGuardValidatorConditionRejects(e.X, errVars) &&
				redirectGuardValidatorConditionRejects(e.Y, errVars)
		}
	}
	return false
}

// redirectGuardValidatorErrorTest recognizes err != nil / err == nil.
func redirectGuardValidatorErrorTest(bin *ast.BinaryExpr, errVars map[string]bool) (bool, bool) {
	id, ok := redirectGuardErrorIdent(bin, errVars)
	if !ok {
		return false, false
	}
	if !redirectGuardExprIsNil(bin.X) && !redirectGuardExprIsNil(bin.Y) {
		return false, false
	}
	_ = id
	return true, bin.Op == token.NEQ
}

func redirectGuardErrorIdent(bin *ast.BinaryExpr, errVars map[string]bool) (*ast.Ident, bool) {
	for _, side := range []ast.Expr{bin.X, bin.Y} {
		if id, ok := unwrapParen(side).(*ast.Ident); ok && errVars[id.Name] {
			return id, true
		}
	}
	return nil, false
}

// redirectGuardValidatorErrorIs handles `!(err == nil)` style tests.
func redirectGuardValidatorErrorIs(expr ast.Expr, errVars map[string]bool, _ bool) bool {
	bin, ok := unwrapParen(expr).(*ast.BinaryExpr)
	if !ok {
		return false
	}
	if ok, reject := redirectGuardValidatorErrorTest(bin, errVars); ok {
		// Inside NOT, the inner test must be the success test err == nil so
		// that negation yields rejection; err != nil negated means success.
		return !reject
	}
	return false
}

// redirectGuardElseBranchTerminates reports whether an else block/chain
// unconditionally rejects the redirect with a non-nil error return.
func redirectGuardElseBranchTerminates(e ast.Stmt) bool {
	if e == nil {
		return false
	}
	return redirectGuardStmtRejects(e)
}

// redirectGuardBlockReturns reports whether every path through the block
// ends in a non-nil error return. A single-arm `if` whose body returns does
// not terminate the block (its fall-through path continues), and
// `return nil` permits the redirect rather than rejecting it.
func redirectGuardBlockReturns(b *ast.BlockStmt) bool {
	if b == nil {
		return false
	}
	for _, stmt := range b.List {
		if redirectGuardStmtRejects(stmt) {
			return true
		}
	}
	return false
}

// redirectGuardStmtRejects reports whether a statement unconditionally
// rejects the redirect on every path it can take.
func redirectGuardStmtRejects(stmt ast.Stmt) bool {
	switch s := stmt.(type) {
	case *ast.ReturnStmt:
		return len(s.Results) == 1 && !redirectGuardExprIsNil(s.Results[0])
	case *ast.BlockStmt:
		return redirectGuardBlockReturns(s)
	case *ast.IfStmt:
		// Both arms must reject; a missing else leaves a continuing path.
		return s.Else != nil &&
			redirectGuardBlockReturns(s.Body) &&
			redirectGuardElseBranchTerminates(s.Else)
	}
	return false
}

// redirectGuardEqualFoldHostCall recognizes strings.EqualFold(hostA, hostB)
// where the arguments are target/previous host components.
func redirectGuardEqualFoldHostCall(pf *redirectGuardFile, call *ast.CallExpr, reqName, viaName string) bool {
	_, ok := redirectGuardEqualFoldHostCallComponent(pf, call, reqName, viaName)
	return ok
}

// redirectGuardEqualFoldHostCallComponent returns the URL component compared by
// strings.EqualFold (host for Hostname(), hostport for URL.Host).
func redirectGuardEqualFoldHostCallComponent(pf *redirectGuardFile, call *ast.CallExpr, reqName, viaName string) (string, bool) {
	if len(call.Args) != 2 {
		return "", false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "EqualFold" {
		return "", false
	}
	pkgID, ok := unwrapParen(sel.X).(*ast.Ident)
	if !ok || pkgID.Obj != nil {
		return "", false
	}
	// Only the strings package under its real import alias; accept any alias
	// that imports "strings".
	if !redirectGuardImportsPath(pf, pkgID.Name, "strings") {
		return "", false
	}
	a, b := call.Args[0], call.Args[1]
	comp1, ok1 := redirectGuardEqualFoldArgComponent(a, b, reqName, viaName)
	if ok1 {
		return comp1, true
	}
	comp2, ok2 := redirectGuardEqualFoldArgComponent(b, a, reqName, viaName)
	if ok2 {
		return comp2, true
	}
	return "", false
}

// redirectGuardEqualFoldArgComponent checks arg x is the target component and
// arg y the previous component of the same kind.
func redirectGuardEqualFoldArgComponent(x, y ast.Expr, reqName, viaName string) (string, bool) {
	tc, tok := redirectGuardURLComponent(x, reqName, false)
	pc, pok := redirectGuardURLComponent(y, viaName, true)
	if tok && pok && tc == pc {
		return tc, true
	}
	return "", false
}

// redirectGuardSameOriginCall recognizes ext.SameOrigin(req.URL, via[i].URL).
func redirectGuardSameOriginCall(pf *redirectGuardFile, call *ast.CallExpr, reqName, viaName string) bool {
	if len(call.Args) != 2 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "SameOrigin" {
		return false
	}
	if name, ok := redirectGuardExternalPackageName(pf, sel.X); !ok || name != "ext" {
		return false
	}
	reqURL := func(e ast.Expr) bool {
		us, ok := unwrapParen(e).(*ast.SelectorExpr)
		if !ok || us.Sel.Name != "URL" {
			return false
		}
		id, ok := unwrapParen(us.X).(*ast.Ident)
		return ok && id.Name == reqName
	}
	viaURL := func(e ast.Expr) bool {
		us, ok := unwrapParen(e).(*ast.SelectorExpr)
		if !ok || us.Sel.Name != "URL" {
			return false
		}
		return redirectGuardIsViaIndex(us.X, viaName)
	}
	return (reqURL(call.Args[0]) && viaURL(call.Args[1])) ||
		(reqURL(call.Args[1]) && viaURL(call.Args[0]))
}

func redirectGuardImportsPath(pf *redirectGuardFile, alias, want string) bool {
	for _, spec := range pf.file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != want {
			continue
		}
		if spec.Name == nil && alias == filepath.Base(want) {
			return true
		}
		if spec.Name != nil && spec.Name.Name == alias {
			return true
		}
	}
	return false
}

// redirectGuardIsHostComponent reports req.URL.Host / Hostname() (not Scheme).
func redirectGuardIsHostComponent(expr ast.Expr, reqName string) bool {
	e := unwrapParen(expr)
	if call, ok := e.(*ast.CallExpr); ok {
		return redirectGuardIsHostComponent(call.Fun, reqName)
	}
	se, ok := e.(*ast.SelectorExpr)
	if !ok || (se.Sel.Name != "Host" && se.Sel.Name != "Hostname") {
		return false
	}
	urlSel, ok := unwrapParen(se.X).(*ast.SelectorExpr)
	if !ok || urlSel.Sel.Name != "URL" {
		return false
	}
	id, ok := unwrapParen(urlSel.X).(*ast.Ident)
	return ok && id.Name == reqName
}

// redirectGuardIsPrevHostComponent reports via[i].URL.Host / Hostname().
func redirectGuardIsPrevHostComponent(expr ast.Expr, viaName string) bool {
	e := unwrapParen(expr)
	if call, ok := e.(*ast.CallExpr); ok {
		return redirectGuardIsPrevHostComponent(call.Fun, viaName)
	}
	se, ok := e.(*ast.SelectorExpr)
	if !ok || (se.Sel.Name != "Host" && se.Sel.Name != "Hostname") {
		return false
	}
	urlSel, ok := unwrapParen(se.X).(*ast.SelectorExpr)
	if !ok || urlSel.Sel.Name != "URL" {
		return false
	}
	return redirectGuardIsViaIndex(urlSel.X, viaName)
}

func redirectGuardIsReqHeaderMethod(sel *ast.SelectorExpr, reqName string) bool {
	headerSel, ok := unwrapParen(sel.X).(*ast.SelectorExpr)
	if !ok || headerSel.Sel.Name != "Header" {
		return false
	}
	id, ok := unwrapParen(headerSel.X).(*ast.Ident)
	return ok && id.Name == reqName
}

func redirectGuardIsViaHeaderExpr(expr ast.Expr, viaName string) bool {
	switch e := unwrapParen(expr).(type) {
	case *ast.SelectorExpr:
		if e.Sel.Name != "Header" {
			return false
		}
		return redirectGuardIsViaIndex(e.X, viaName)
	case *ast.CallExpr:
		// via[i].Header.Clone()
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Clone" {
			return redirectGuardIsViaHeaderExpr(sel.X, viaName)
		}
	}
	return false
}

func redirectGuardExprReferencesViaHeader(expr ast.Expr, viaName string) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		se, ok := n.(*ast.SelectorExpr)
		if ok && se.Sel.Name == "Header" && redirectGuardIsViaIndex(se.X, viaName) {
			found = true
			return false
		}
		return true
	})
	return found
}

// ---- analyzer body --------------------------------------------------------

func (a *redirectGuardAnalyzer) analyzeFile() {
	// Function bodies are analyzed first with their local flow so callbacks
	// can resolve local helper variables (check := ext.NewRedirectCheck(...)).
	for _, decl := range a.pf.file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			a.currentFunc = d
			a.receiverType = redirectGuardReceiverType(d.Recv)
			a.receiverName = redirectGuardReceiverName(d.Recv)
			a.paramTypes = map[string]string{}
			flow := redirectGuardNewFlow()
			a.bindParams(d.Type, flow)
			a.processBlock(d.Body, flow, true)
		}
	}
	// Package-level var/const clients are not inside a function flow; scan
	// those declarations directly. Named package-level helpers resolve via
	// the package index. Function-local callbacks were already covered above.
	a.analyzePackageLevelCheckRedirect()
}

// analyzePackageLevelCheckRedirect inspects CheckRedirect values in package
// level GenDecls (var/const initializers), which have no enclosing function
// flow.
func (a *redirectGuardAnalyzer) analyzePackageLevelCheckRedirect() {
	for _, decl := range a.pf.file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		ast.Inspect(gen, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.KeyValueExpr:
				if key, ok := node.Key.(*ast.Ident); ok && key.Name == "CheckRedirect" {
					a.inspectCheckRedirectValue(node.Value)
				}
			}
			return true
		})
	}
}

func redirectGuardReceiverName(fl *ast.FieldList) string {
	if fl == nil || len(fl.List) == 0 || len(fl.List[0].Names) == 0 {
		return ""
	}
	return fl.List[0].Names[0].Name
}

func (a *redirectGuardAnalyzer) bindParams(ft *ast.FuncType, flow *redirectGuardFlow) {
	if ft == nil || ft.Params == nil {
		return
	}
	for _, field := range ft.Params.List {
		isReq := a.imp.isHTTPRequestType(field.Type)
		isClient := a.imp.isHTTPClientType(field.Type)
		structType := ""
		if tn := redirectGuardSamePkgStructType(a.pkg, field.Type); tn != "" {
			structType = tn
		}
		for _, name := range field.Names {
			if name.Name == "_" || name.Name == "" {
				continue
			}
			if isReq {
				flow.reqs[name.Name] = &redirectGuardReqVal{headers: map[string]int{}}
			}
			if isClient {
				// A parameter client's policy is resolved at the call site;
				// leave unknown here rather than guessing.
				flow.clients[name.Name] = &redirectGuardClientVal{safety: redirectGuardUnknown}
			}
			if structType != "" {
				a.paramTypes[name.Name] = structType
			}
		}
	}
}

func (im redirectGuardImportInfo) isHTTPRequestType(typ ast.Expr) bool {
	switch t := unwrapParen(typ).(type) {
	case *ast.StarExpr:
		return im.isHTTPRequestType(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name == "Request" && im.isHTTPPackage(t.X)
	case *ast.Ident:
		return im.dot && t.Obj == nil && t.Name == "Request"
	}
	return false
}

// processBlock processes a statement list. It returns the (possibly merged)
// flow for caller branch handling.
func (a *redirectGuardAnalyzer) processBlock(b *ast.BlockStmt, flow *redirectGuardFlow, root bool) *redirectGuardFlow {
	if b == nil {
		return flow
	}
	cur := flow
	for _, stmt := range b.List {
		if a.processStmt(stmt, cur) {
			break
		}
	}
	return cur
}

func (a *redirectGuardAnalyzer) processStmt(stmt ast.Stmt, flow *redirectGuardFlow) bool {
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		a.processBlock(s, flow, false)
	case *ast.AssignStmt:
		a.processAssign(s, flow)
	case *ast.DeclStmt:
		a.processDecl(s, flow)
	case *ast.IfStmt:
		a.processIf(s, flow)
	case *ast.ForStmt:
		child := flow.clone()
		if s.Init != nil {
			a.processStmt(s.Init, child)
		}
		if s.Cond != nil {
			a.walkExpr(s.Cond, child)
		}
		a.processBlock(s.Body, child, false)
		if s.Post != nil {
			a.processStmt(s.Post, child)
		}
		a.mergeLoop(flow, child)
	case *ast.RangeStmt:
		child := flow.clone()
		a.walkExpr(s.X, child)
		a.bindRangeVar(s.Key, child)
		a.bindRangeVar(s.Value, child)
		a.processBlock(s.Body, child, false)
		a.mergeLoop(flow, child)
	case *ast.SwitchStmt:
		a.processSwitch(s.Body, flow)
	case *ast.TypeSwitchStmt:
		if s.Assign != nil {
			a.processStmt(s.Assign, flow)
		}
		a.processSwitch(s.Body, flow)
	case *ast.CaseClause:
		for _, e := range s.List {
			a.walkExpr(e, flow)
		}
		a.processBlock(&ast.BlockStmt{List: s.Body}, flow, false)
	case *ast.ExprStmt:
		a.walkExpr(s.X, flow)
	case *ast.ReturnStmt:
		for _, e := range s.Results {
			a.walkExpr(e, flow)
		}
	case *ast.GoStmt:
		a.walkExpr(s.Call, flow)
	case *ast.DeferStmt:
		a.walkExpr(s.Call, flow)
	case *ast.SendStmt:
		a.walkExpr(s.Chan, flow)
		a.walkExpr(s.Value, flow)
	case *ast.LabeledStmt:
		a.processStmt(s.Stmt, flow)
	case *ast.BranchStmt, *ast.IncDecStmt, *ast.EmptyStmt:
		// No new clients/requests.
	default:
		a.walkExpr(stmt, flow)
	}
	return false
}

// mergeLoop conservatively merges loop-body effects: only safety decreases and
// newly observed headers matter; clients initialized before the loop stay.
func (a *redirectGuardAnalyzer) mergeLoop(parent, child *redirectGuardFlow) {
	for key, cv := range child.clients {
		pv := parent.clients[key]
		if pv == nil {
			continue
		}
		// Only definite worsening policies (stripped/unsafe/missing) may
		// replace the loop-back state. A Safe or Unknown child must never
		// upgrade an Unknown parent to Safe by rank.
		switch cv.safety {
		case redirectGuardSensitiveStripped, redirectGuardUnsafe, redirectGuardMissing:
		default:
			continue
		}
		if redirectGuardSafetyRank(cv.safety) > redirectGuardSafetyRank(pv.safety) {
			pv.safety = cv.safety
		}
	}
	for key, rv := range child.reqs {
		pv := parent.reqs[key]
		if pv == nil {
			continue
		}
		for h, ln := range rv.headers {
			if _, ok := pv.headers[h]; !ok {
				pv.headers[h] = ln
			}
		}
	}
}

func (a *redirectGuardAnalyzer) processIf(s *ast.IfStmt, flow *redirectGuardFlow) {
	if s.Init != nil {
		a.processStmt(s.Init, flow)
	}
	if s.Cond != nil {
		a.walkExpr(s.Cond, flow)
	}
	base := flow.clone()
	thenFlow := base.clone()
	a.processBlock(s.Body, thenFlow, false)

	// A missing else is an implicit else: the parent state is the path that
	// runs when the condition is false.
	elseFlow := base.clone()
	if s.Else != nil {
		switch e := s.Else.(type) {
		case *ast.BlockStmt:
			a.processBlock(e, elseFlow, false)
		case *ast.IfStmt:
			a.processIf(e, elseFlow)
		}
	}
	// Merge all paths conservatively with the shared safety merge.
	a.mergeFlows(flow, thenFlow, elseFlow)
}

// mergeFlows merges branch states into parent. Every branch starts from the
// same pre-statement snapshot, so a missing binding in a branch is "unknown"
// rather than silently dropped. Client safety is combined with the shared
// conservative merge; request header facts are unioned.
func (a *redirectGuardAnalyzer) mergeFlows(parent *redirectGuardFlow, branches ...*redirectGuardFlow) {
	keys := map[string]bool{}
	for _, b := range branches {
		for k := range b.clients {
			keys[k] = true
		}
		for k := range b.reqs {
			keys[k] = true
		}
	}
	for k := range keys {
		if _, isClient := parent.clients[k]; isClient || redirectGuardHasClientKey(branches, k) {
			// Seed from the first branch so all-Safe paths stay Safe; a
			// missing binding in any later branch is the unknown/implicit
			// path and merges conservatively.
			merged := redirectGuardUnknown
			have := false
			var detail string
			for _, b := range branches {
				s := redirectGuardUnknown
				if v, ok := b.clients[k]; ok && v != nil {
					s = v.safety
					if detail == "" {
						detail = v.detail
					}
				}
				if !have {
					merged = s
					have = true
				} else {
					merged = redirectGuardMergeSafety(merged, s)
				}
			}
			parent.clients[k] = &redirectGuardClientVal{safety: merged, detail: detail}
		}
		// Union header facts across branches.
		dst := parent.reqs[k]
		for _, b := range branches {
			rv := b.reqs[k]
			if rv == nil {
				continue
			}
			if dst == nil {
				dst = &redirectGuardReqVal{headers: map[string]int{}}
			}
			if dst.urlExpr == nil {
				dst.urlExpr = rv.urlExpr
				dst.urlText = rv.urlText
				dst.urlOK = rv.urlOK
			}
			for h, ln := range rv.headers {
				dst.headers[h] = ln
			}
		}
		if dst != nil {
			parent.reqs[k] = dst
		}
	}
}

func redirectGuardHasClientKey(branches []*redirectGuardFlow, key string) bool {
	for _, b := range branches {
		if _, ok := b.clients[key]; ok {
			return true
		}
	}
	return false
}

func redirectGuardMergeSafety(a, b redirectGuardSafety) redirectGuardSafety {
	// Safe only when both branches prove safe.
	if a == redirectGuardSafe && b == redirectGuardSafe {
		return redirectGuardSafe
	}
	if a == redirectGuardUnknown || b == redirectGuardUnknown {
		// If the other branch is unsafe/missing, that wins; a concrete
		// stripping result is preserved as well so custom headers are still
		// reported. A safe result cannot clear an unresolved path.
		if a == redirectGuardMissing || a == redirectGuardUnsafe {
			return a
		}
		if b == redirectGuardMissing || b == redirectGuardUnsafe {
			return b
		}
		if a == redirectGuardSensitiveStripped || b == redirectGuardSensitiveStripped {
			return redirectGuardSensitiveStripped
		}
		return redirectGuardUnknown
	}
	// Both branches resolve to a known policy: the worst one wins. A
	// stripping policy is weaker than a fully safe origin guard but stronger
	// than an unsafe/missing policy, so safe+stripped merges to stripped.
	if redirectGuardSafetyRank(a) >= redirectGuardSafetyRank(b) {
		return a
	}
	return b
}

func (a *redirectGuardAnalyzer) processSwitch(body *ast.BlockStmt, flow *redirectGuardFlow) {
	if body == nil {
		return
	}
	// Every case is analyzed from the same pre-switch snapshot, independently.
	base := flow.clone()
	var branches []*redirectGuardFlow
	hasDefault := false
	for _, stmt := range body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			// Non-case statements (rare) run unconditionally; fold into base.
			a.processStmt(stmt, base)
			continue
		}
		if cc.List == nil {
			hasDefault = true
		}
		caseFlow := base.clone()
		a.processBlock(&ast.BlockStmt{List: cc.Body}, caseFlow, false)
		branches = append(branches, caseFlow)
	}
	// Without a default, the pre-switch state is also a possible path.
	if !hasDefault {
		branches = append(branches, base.clone())
	}
	a.mergeFlows(flow, branches...)
}

func (a *redirectGuardAnalyzer) bindRangeVar(expr ast.Expr, flow *redirectGuardFlow) {
	id, ok := unwrapParen(expr).(*ast.Ident)
	if !ok || id.Name == "_" {
		return
	}
	// Range vars are not http requests/clients; drop any stale binding shadow.
	delete(flow.clients, id.Name)
	delete(flow.reqs, id.Name)
}

func (a *redirectGuardAnalyzer) processDecl(stmt *ast.DeclStmt, flow *redirectGuardFlow) {
	gen, ok := stmt.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, name := range vs.Names {
			value := redirectGuardRHSAtValueSpec(vs, i)
			if value == nil {
				continue
			}
			a.bindValue(name.Name, value, flow)
			a.walkExpr(value, flow)
		}
	}
}

func redirectGuardRHSAtValueSpec(vs *ast.ValueSpec, i int) ast.Expr {
	if i < len(vs.Values) {
		return vs.Values[i]
	}
	if len(vs.Values) == 1 {
		return vs.Values[0]
	}
	return nil
}

func (a *redirectGuardAnalyzer) processAssign(stmt *ast.AssignStmt, flow *redirectGuardFlow) {
	for i, lhs := range stmt.Lhs {
		rhs := redirectGuardRHSAt(stmt, i)
		a.bindLHS(lhs, rhs, stmt.Tok, flow)
		if rhs != nil {
			a.walkExpr(rhs, flow)
		}
	}
}

func (a *redirectGuardAnalyzer) bindLHS(lhs ast.Expr, rhs ast.Expr, tok token.Token, flow *redirectGuardFlow) {
	switch left := lhs.(type) {
	case *ast.Ident:
		name := left.Name
		// Remember local function values (check := ext.NewRedirectCheck(...),
		// check := helper, fn := func...). These are resolved inside callbacks.
		if rhs != nil && a.isFunctionValue(rhs) {
			flow.fnVars[name] = rhs
		}
		// CheckRedirect field assignment: cl.CheckRedirect = fn is handled via
		// SelectorExpr below. Here bind whole client/request values.
		if call, ok := unwrapParen(rhs).(*ast.CallExpr); ok {
			if a.isNewRequestCall(call) {
				req := &redirectGuardReqVal{headers: map[string]int{}, urlExpr: redirectGuardRequestURLArg(call), line: a.line(rhs)}
				redirectGuardEvalRequestURL(a.pkg, req)
				flow.reqs[name] = req
				return
			}
		}
		safety := redirectGuardClassifyClientExpr(a.pf, a.pkg, rhs, flow, a.typeContext(), map[string]bool{})
		if safety != redirectGuardUnknown {
			flow.clients[name] = &redirectGuardClientVal{safety: safety, line: a.line(rhs)}
			return
		}
		if reqKey := a.requestKeyFromExpr(rhs, flow); reqKey != "" {
			if src := flow.reqs[reqKey]; src != nil {
				cp := &redirectGuardReqVal{headers: map[string]int{}, urlExpr: src.urlExpr, urlText: src.urlText, urlOK: src.urlOK, line: src.line}
				for h, ln := range src.headers {
					cp.headers[h] = ln
				}
				flow.reqs[name] = cp
			}
			return
		}
		// Reassigning (or shadow-redeclaring) an existing name to an
		// unresolvable value must drop any stale client/request verdict;
		// otherwise an old "safe" could mask a later unknown/unsafe value.
		if tok == token.ASSIGN || tok == token.DEFINE {
			delete(flow.clients, name)
			delete(flow.reqs, name)
		}
	case *ast.IndexExpr:
		// req.Header["X-Auth-Token"] = value: a direct map-index credential
		// write on the request header map. Header-name resolution mirrors the
		// Header.Set call path.
		if headerSel, ok := unwrapParen(left.X).(*ast.SelectorExpr); ok && headerSel.Sel.Name == "Header" {
			if reqID, ok := unwrapParen(headerSel.X).(*ast.Ident); ok {
				if name, ok := redirectGuardResolveHeaderName(a.pkg, left.Index); ok &&
					redirectGuardIsRuleBCredentialHeader(name) {
					req := flow.reqs[reqID.Name]
					if req == nil {
						req = &redirectGuardReqVal{headers: map[string]int{}}
						flow.reqs[reqID.Name] = req
					}
					req.headers[name] = a.line(left)
				}
			}
		}
	case *ast.SelectorExpr:
		// client.CheckRedirect = <policy>
		if left.Sel.Name == "CheckRedirect" {
			key := redirectGuardExprKey(left.X)
			safety := redirectGuardCallbackSafety(a.pf, a.pkg, rhs, flow, map[string]bool{})
			if key != "" {
				flow.clients[key] = &redirectGuardClientVal{safety: safety, line: a.line(rhs)}
			}
			a.inspectCheckRedirectValueWithFlow(rhs, flow)
			return
		}
		// c.httpClient = <client>
		if a.isHTTPClientField(left) {
			key := redirectGuardExprKey(left)
			safety := redirectGuardClassifyClientExpr(a.pf, a.pkg, rhs, flow, a.typeContext(), map[string]bool{})
			if safety == redirectGuardUnknown {
				// A parameter/client passed in: leave unknown unless package
				// summary has a value.
				if tn, ok := a.receiverTypeOf(left.X); ok {
					if byField := a.pkg.fieldSafety[tn]; byField != nil {
						if s, ok := byField[left.Sel.Name]; ok {
							safety = s
						}
					}
				}
			}
			flow.clients[key] = &redirectGuardClientVal{safety: safety, line: a.line(rhs)}
			if tn, ok := a.receiverTypeOf(left.X); ok {
				a.pkg.recordFieldSafety(tn, left.Sel.Name, safety)
			}
			return
		}
	}
}

// isFunctionValue reports whether an expression is statically a function
// value (literal, function identifier, method/selector value, or the
// ext.NewRedirectCheck constructor call).
func (a *redirectGuardAnalyzer) isFunctionValue(expr ast.Expr) bool {
	switch e := unwrapParen(expr).(type) {
	case *ast.FuncLit:
		return true
	case *ast.Ident:
		if e.Obj != nil {
			_, ok := e.Obj.Decl.(*ast.FuncDecl)
			return ok
		}
		return redirectGuardLookupFuncByName(a.pkg, e.Name) != nil
	case *ast.SelectorExpr:
		return true
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
			if name, ok := redirectGuardExternalPackageName(a.pf, sel.X); ok && name == "ext" && sel.Sel.Name == "NewRedirectCheck" {
				return true
			}
		}
	}
	return false
}

func (a *redirectGuardAnalyzer) bindValue(name string, value ast.Expr, flow *redirectGuardFlow) {
	if call, ok := unwrapParen(value).(*ast.CallExpr); ok && a.isNewRequestCall(call) {
		req := &redirectGuardReqVal{headers: map[string]int{}, urlExpr: redirectGuardRequestURLArg(call), line: a.line(value)}
		redirectGuardEvalRequestURL(a.pkg, req)
		flow.reqs[name] = req
		return
	}
	safety := redirectGuardClassifyClientExpr(a.pf, a.pkg, value, flow, a.typeContext(), map[string]bool{})
	if safety != redirectGuardUnknown {
		flow.clients[name] = &redirectGuardClientVal{safety: safety, line: a.line(value)}
	}
}

func redirectGuardIsRequestConstructorName(name string) bool {
	return name == "NewRequest" || name == "NewRequestWithContext"
}

func (a *redirectGuardAnalyzer) isNewRequestCall(call *ast.CallExpr) bool {
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		return a.imp.isHTTPPackage(f.X) && redirectGuardIsRequestConstructorName(f.Sel.Name)
	case *ast.Ident:
		return a.imp.dot && f.Obj == nil && redirectGuardIsRequestConstructorName(f.Name)
	}
	return false
}

func (a *redirectGuardAnalyzer) requestKeyFromExpr(expr ast.Expr, flow *redirectGuardFlow) string {
	// req = req.WithContext(ctx) etc.
	call, ok := unwrapParen(expr).(*ast.CallExpr)
	if !ok {
		if id, ok := unwrapParen(expr).(*ast.Ident); ok {
			if _, exists := flow.reqs[id.Name]; exists {
				return id.Name
			}
		}
		return ""
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if id, ok := unwrapParen(sel.X).(*ast.Ident); ok {
		if _, exists := flow.reqs[id.Name]; exists {
			return id.Name
		}
	}
	return ""
}

func (a *redirectGuardAnalyzer) isHTTPClientField(sel *ast.SelectorExpr) bool {
	tn, ok := a.receiverTypeOf(sel.X)
	if !ok {
		// Fall back to package struct lookup by field name.
		for _, st := range a.pkg.structs {
			if f, ok := st.fields[sel.Sel.Name]; ok && f.httpClient {
				return true
			}
		}
		return false
	}
	st := a.pkg.structs[tn]
	if st == nil {
		return false
	}
	f := st.fields[sel.Sel.Name]
	return f != nil && f.httpClient
}

// receiverTypeOf resolves the same-package struct type behind a selector root
// (the method receiver or a typed parameter).
func (a *redirectGuardAnalyzer) receiverTypeOf(expr ast.Expr) (string, bool) {
	id, ok := unwrapParen(expr).(*ast.Ident)
	if !ok {
		return "", false
	}
	// Receiver and parameter identifiers carry a resolved object, so do not
	// reject Obj != nil here; the name mapping below is the binding.
	if a.receiverType != "" && id.Name == a.receiverName {
		return a.receiverType, true
	}
	if tn, ok := a.paramTypes[id.Name]; ok {
		return tn, true
	}
	return "", false
}

// walkExpr inspects expressions for header writes, CheckRedirect literals and
// Do sinks. Function literals are analyzed in isolation.
func (a *redirectGuardAnalyzer) walkExpr(node ast.Node, flow *redirectGuardFlow) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if fn, ok := n.(*ast.FuncLit); ok {
			a.analyzeClosure(fn, flow)
			return false
		}
		switch x := n.(type) {
		case *ast.KeyValueExpr:
			if key, ok := x.Key.(*ast.Ident); ok && key.Name == "CheckRedirect" {
				a.inspectCheckRedirectValueWithFlow(x.Value, flow)
			}
		case *ast.CallExpr:
			a.handleCall(x, flow)
		case *ast.CompositeLit:
			a.handleClientLiteral(x, flow)
		case *ast.SelectorExpr:
			a.handleSelector(x, flow)
		}
		return true
	})
}

func (a *redirectGuardAnalyzer) handleClientLiteral(lit *ast.CompositeLit, flow *redirectGuardFlow) {
	if !a.imp.isHTTPClientType(lit.Type) {
		return
	}
	// A bare literal not assigned here still participates in CheckRedirect
	// analysis via its field value; rule (b) needs a Do sink and binding, so
	// nothing extra is recorded unless its CheckRedirect is unsafe.
}

func (a *redirectGuardAnalyzer) handleSelector(sel *ast.SelectorExpr, flow *redirectGuardFlow) {
	// http.DefaultClient used directly as a value; classify at sink time.
	_ = sel
}

func (a *redirectGuardAnalyzer) handleCall(call *ast.CallExpr, flow *redirectGuardFlow) {
	// req.Header.Set("X", v) / Add / SetCanonical.
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if headerSel, ok := unwrapParen(sel.X).(*ast.SelectorExpr); ok && headerSel.Sel.Name == "Header" {
			if reqID, ok := unwrapParen(headerSel.X).(*ast.Ident); ok {
				if (sel.Sel.Name == "Set" || sel.Sel.Name == "Add" || sel.Sel.Name == "SetCanonical") && len(call.Args) >= 1 {
					if name, ok := redirectGuardResolveHeaderName(a.pkg, call.Args[0]); ok && redirectGuardIsRuleBCredentialHeader(name) {
						a.recordReqCredentialHeader(flow, reqID.Name, name, a.line(call))
					}
				}
			}
		}
		// req.SetBasicAuth(user, pass) writes Authorization; req.AddCookie
		// writes Cookie. Both are direct methods on *http.Request.
		if reqID, ok := unwrapParen(sel.X).(*ast.Ident); ok {
			switch sel.Sel.Name {
			case "SetBasicAuth":
				if len(call.Args) >= 2 {
					a.recordReqCredentialHeader(flow, reqID.Name, "authorization", a.line(call))
				}
			case "AddCookie":
				if len(call.Args) >= 1 {
					a.recordReqCredentialHeader(flow, reqID.Name, "cookie", a.line(call))
				}
			}
		}
		// client.Do(req)
		if sel.Sel.Name == "Do" && len(call.Args) == 1 {
			a.handleDo(call, sel, flow)
			return
		}
	}
	// Range over via headers inside CheckRedirect is handled by callback scan.
}

// recordReqCredentialHeader records a credential header set on a request,
// creating the flow request entry when the request was not constructed in a
// tracked NewRequest call.
func (a *redirectGuardAnalyzer) recordReqCredentialHeader(flow *redirectGuardFlow, reqID, name string, line int) {
	req := flow.reqs[reqID]
	if req == nil {
		req = &redirectGuardReqVal{headers: map[string]int{}}
		flow.reqs[reqID] = req
	}
	req.headers[name] = line
}

func (a *redirectGuardAnalyzer) handleDo(call *ast.CallExpr, sel *ast.SelectorExpr, flow *redirectGuardFlow) {
	reqExpr := call.Args[0]
	reqKey := redirectGuardReqKey(reqExpr, flow)
	req := flow.reqs[reqKey]
	if req == nil || len(req.headers) == 0 {
		return
	}
	// Loopback-static request: exempt from rule (b).
	if req.urlOK && redirectGuardIsLoopbackURL(req.urlText) {
		return
	}
	clientExpr := sel.X
	safety := redirectGuardClassifyClientExpr(a.pf, a.pkg, clientExpr, flow, a.typeContext(), map[string]bool{})
	if safety == redirectGuardSafe {
		return
	}
	headers := redirectGuardSortedHeaders(req.headers)
	detail := fmt.Sprintf(
		"request sends credential header(s) %s through %s without a safe CheckRedirect; net/http copies custom credential headers unconditionally and keeps Authorization, Cookie and Proxy-Authorization for same-domain and subdomain redirects regardless of scheme or port. Use ext.NoRedirectCheck/ext.NewSafeHTTPClient or an origin+scheme guard that aborts on mismatch",
		strings.Join(headers, ", "), redirectGuardClientDescription(clientExpr),
	)
	if safety == redirectGuardSensitiveStripped {
		// The ext policy deletes the standard credential headers on cross-origin
		// hops; only vendor/custom headers survive, so filter those out.
		custom := headers[:0]
		for _, h := range headers {
			if !redirectGuardStdlibRetainedHeaders[h] {
				custom = append(custom, h)
			}
		}
		if len(custom) == 0 {
			return
		}
		headers = custom
		detail = fmt.Sprintf(
			"request sends custom credential header(s) %s through %s; the ext redirect policy strips Authorization, Cookie and Proxy-Authorization on cross-origin hops but does not strip these headers, and net/http copies them unconditionally. Use ext.NoRedirectCheck/ext.NewSafeHTTPClient or an origin+scheme guard that aborts on mismatch",
			strings.Join(headers, ", "), redirectGuardClientDescription(clientExpr),
		)
	} else if safety == redirectGuardUnknown {
		// Unknown client policy: only report when it is a positively known default
		// or an http.Client struct/field that the package summary proves unguarded.
		if !a.clientKnownUnguarded(clientExpr) {
			return
		}
	}
	line := a.line(call)
	dedup := fmt.Sprintf("%d:%s:%s", line, strings.Join(headers, ","), redirectGuardExprKey(clientExpr))
	if a.emitted[dedup] {
		return
	}
	a.emitted[dedup] = true
	a.addFinding(line, RedirectGuardKindCustomAuthUnprotected, detail)
}

// clientKnownUnguarded reports whether an unknown client expression is a bare
// http.Client literal/default or an http-client struct field whose package
// summary proves no safe initialization.
func (a *redirectGuardAnalyzer) clientKnownUnguarded(expr ast.Expr) bool {
	switch e := unwrapParen(expr).(type) {
	case *ast.SelectorExpr:
		if a.imp.isHTTPSelector(e, "DefaultClient") {
			return true
		}
		if tn, ok := a.receiverTypeOf(e.X); ok {
			if byField := a.pkg.fieldSafety[tn]; byField != nil {
				if s, ok := byField[e.Sel.Name]; ok {
					return s == redirectGuardMissing || s == redirectGuardUnsafe
				}
			}
		}
		// Unique struct field fallback.
		if tn, ok := redirectGuardRootReceiverType(a.pf, a.pkg, e); ok {
			if byField := a.pkg.fieldSafety[tn]; byField != nil {
				if s, ok := byField[e.Sel.Name]; ok {
					return s == redirectGuardMissing || s == redirectGuardUnsafe
				}
			}
		}
	}
	return false
}

func redirectGuardClientDescription(expr ast.Expr) string {
	switch e := unwrapParen(expr).(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		if pkg, ok := unwrapParen(e.X).(*ast.Ident); ok {
			return pkg.Name + "." + e.Sel.Name
		}
		if root, ok := unwrapParen(e.X).(*ast.Ident); ok {
			return root.Name + "." + e.Sel.Name
		}
		return e.Sel.Name
	case *ast.CompositeLit:
		return "http.Client literal"
	case *ast.CallExpr:
		return "client constructor call"
	}
	return "http.Client"
}

func redirectGuardReqKey(expr ast.Expr, flow *redirectGuardFlow) string {
	switch e := unwrapParen(expr).(type) {
	case *ast.Ident:
		if _, ok := flow.reqs[e.Name]; ok {
			return e.Name
		}
	case *ast.CallExpr:
		// req.WithContext / req.Clone returns a new request; find receiver.
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
			if id, ok := unwrapParen(sel.X).(*ast.Ident); ok {
				if _, ok := flow.reqs[id.Name]; ok {
					return id.Name
				}
			}
		}
	}
	return ""
}

// analyzeClosure gives a function literal its own isolated analyzer, sharing
// only the immutable package index. Outer flow is read for client safety but
// never written back.
func (a *redirectGuardAnalyzer) analyzeClosure(fn *ast.FuncLit, outer *redirectGuardFlow) {
	if fn.Body == nil {
		return
	}
	child := redirectGuardNewAnalyzer(a.pf, a.pkg)
	child.currentFunc = a.currentFunc
	child.receiverType = a.receiverType
	child.receiverName = a.receiverName
	child.paramTypes = a.paramTypes
	flow := redirectGuardNewFlow()
	// Inherit read-only client and local-func facts from the outer scope for
	// safety checks; closure writes never propagate back.
	for k, v := range outer.clients {
		vv := *v
		flow.clients[k] = &vv
	}
	for k, v := range outer.fnVars {
		flow.fnVars[k] = v
	}
	child.bindFuncLitParams(fn.Type, flow)
	child.processBlock(fn.Body, flow, true)
	a.findings = append(a.findings, child.findings...)
}

func (a *redirectGuardAnalyzer) bindFuncLitParams(ft *ast.FuncType, flow *redirectGuardFlow) {
	a.bindParams(ft, flow)
}

func (a *redirectGuardAnalyzer) inspectCheckRedirectValue(value ast.Expr) {
	a.inspectCheckRedirectValueWithFlow(value, nil)
}

func (a *redirectGuardAnalyzer) inspectCheckRedirectValueWithFlow(value ast.Expr, flow *redirectGuardFlow) {
	switch v := unwrapParen(value).(type) {
	case *ast.FuncLit:
		if v.Body == nil {
			return
		}
		a.inspectCallbackBody(v.Body, v.Type.Params, v.Pos(), flow)
	case *ast.Ident:
		// A local function variable (check := func...) takes precedence over
		// a package-level function of the same name.
		if flow != nil {
			seen := map[string]bool{}
			cur := v
			for cur != nil && flow.fnVars[cur.Name] != nil && !seen[cur.Name] {
				seen[cur.Name] = true
				switch fe := unwrapParen(flow.fnVars[cur.Name]).(type) {
				case *ast.FuncLit:
					if fe.Body != nil {
						a.inspectCallbackBody(fe.Body, fe.Type.Params, fe.Pos(), flow)
					}
					return
				case *ast.Ident:
					cur = fe
					continue
				default:
					// A constructor call/selector value has no local body to
					// scan; its policy is classified elsewhere.
					return
				}
			}
			// A cycle through local aliases must not fall back to the
			// original identifier or a same-named package-level function.
			if cur != nil && seen[cur.Name] {
				return
			}
			if cur != nil {
				v = cur
			}
		}
		if fn := redirectGuardFuncForIdent(a.pkg, v); fn != nil {
			a.inspectNamedCallback(fn)
			return
		}
		if vv, ok := redirectGuardPackageVar(a.pkg, v); ok {
			if fe, ok := unwrapParen(vv.expr).(*ast.FuncLit); ok && fe.Body != nil {
				target := redirectGuardNewAnalyzer(vv.file, a.pkg)
				target.emitted = a.emitted
				target.inspectCallbackBody(fe.Body, fe.Type.Params, fe.Pos(), nil)
				a.findings = append(a.findings, target.findings...)
			}
		}
	case *ast.SelectorExpr:
		if fn := redirectGuardLookupFuncByName(a.pkg, v.Sel.Name); fn != nil {
			a.inspectNamedCallback(fn)
		}
	}
}

// inspectNamedCallback analyzes a named CheckRedirect function using the file
// that declares it, so findings carry that file's path and FileSet positions.
func (a *redirectGuardAnalyzer) inspectNamedCallback(fn *redirectGuardFunc) {
	target := redirectGuardNewAnalyzer(fn.file, a.pkg)
	// Share the de-duplication set so a callback referenced from several
	// clients is reported once.
	target.emitted = a.emitted
	target.inspectCallbackBody(fn.decl.Body, fn.decl.Type.Params, fn.decl.Pos(), nil)
	a.findings = append(a.findings, target.findings...)
}

// redirectGuardFuncForIdent resolves an identifier naming a package-level
// function/method to its index entry. Parser object identity wins so a local
// variable shadowing a function name is not mistaken for it.
func redirectGuardFuncForIdent(pkg *redirectGuardPkg, id *ast.Ident) *redirectGuardFunc {
	if id.Obj != nil {
		if fd, ok := id.Obj.Decl.(*ast.FuncDecl); ok {
			if fn := pkg.funcByDecl[fd]; fn != nil {
				return fn
			}
		}
		// A local var/const/type shadows the package-level name.
		return nil
	}
	return redirectGuardLookupFuncByName(pkg, id.Name)
}

// redirectGuardPackageVar resolves an identifier naming a package-level
// variable initializer. Object identity distinguishes a local shadow; when
// the parser did not resolve the object (cross-file references) the package
// index by name is used.
// indexVarMutations marks package-level variables reassigned with a plain
// assignment in any package file. Short declarations (:=) are local bindings
// and do not mutate the package variable; parser object identity excludes
// local shadows, and unresolved cross-file identifiers are treated as
// package-level writes conservatively.
func (pkg *redirectGuardPkg) indexVarMutations(files []*redirectGuardFile) {
	for _, pf := range files {
		ast.Inspect(pf.file, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok || as.Tok != token.ASSIGN {
				return true
			}
			for _, lhs := range as.Lhs {
				id, ok := unwrapParen(lhs).(*ast.Ident)
				if !ok {
					continue
				}
				v := pkg.vars[id.Name]
				if v == nil {
					continue
				}
				if id.Obj != nil {
					vs, ok := id.Obj.Decl.(*ast.ValueSpec)
					if !ok || vs != v.spec {
						// A local binding or another declaration shadows it.
						continue
					}
				}
				v.mutated = true
			}
			return true
		})
	}
}

func redirectGuardPackageVar(pkg *redirectGuardPkg, id *ast.Ident) (*redirectGuardVar, bool) {
	usable := func(v *redirectGuardVar) bool {
		return v != nil && !v.ambiguous && !v.mutated
	}
	if id.Obj != nil {
		vs, ok := id.Obj.Decl.(*ast.ValueSpec)
		if !ok {
			return nil, false
		}
		v := pkg.vars[id.Name]
		if usable(v) && v.spec == vs {
			return v, true
		}
		return nil, false
	}
	v := pkg.vars[id.Name]
	if usable(v) {
		return v, true
	}
	return nil, false
}

// redirectGuardLookupFuncByName finds a package-level func or method by its
// short name when exactly one exists.
func redirectGuardLookupFuncByName(pkg *redirectGuardPkg, name string) *redirectGuardFunc {
	if fn, ok := pkg.funcs[name]; ok {
		return fn
	}
	var match *redirectGuardFunc
	count := 0
	for key, fn := range pkg.funcs {
		if key == name || strings.HasSuffix(key, "."+name) {
			match = fn
			count++
		}
	}
	if count == 1 {
		return match
	}
	return nil
}

func (a *redirectGuardAnalyzer) inspectCallbackBody(body *ast.BlockStmt, params *ast.FieldList, pos token.Pos, flow *redirectGuardFlow) {
	reqName, viaName := redirectGuardParamNames(params)
	if reqName == "" {
		reqName = "req"
	}
	if viaName == "" {
		viaName = "via"
	}
	copies := redirectGuardUnguardedCallbackCopies(a.pf, a.pkg, body, reqName, viaName, flow, map[string]bool{})
	if len(copies) == 0 {
		return
	}
	a.emitCallbackFindings(pos, copies)
}

func (a *redirectGuardAnalyzer) emitCallbackFindings(pos token.Pos, copies []redirectGuardCopyInfo) {
	for _, c := range copies {
		line := c.line
		dedup := fmt.Sprintf("%d:%s", line, c.detail)
		if a.emitted[dedup] {
			continue
		}
		a.emitted[dedup] = true
		a.addFinding(line, RedirectGuardKindUnsafeCheckRedirect, c.detail+" without a preceding same-origin Host/Hostname check (or direct http.ErrUseLastResponse)")
	}
}

func (a *redirectGuardAnalyzer) addFinding(line int, kind FindingKind, detail string) {
	a.findings = append(a.findings, Finding{
		File:   a.pf.rel,
		Line:   line,
		Kind:   kind,
		Detail: detail,
	})
}

func (a *redirectGuardAnalyzer) line(n ast.Node) int {
	return a.pf.fset.Position(n.Pos()).Line
}

func redirectGuardExprKey(expr ast.Expr) string {
	switch e := unwrapParen(expr).(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		if base := redirectGuardExprKey(e.X); base != "" {
			return base + "." + e.Sel.Name
		}
	}
	return ""
}

// ---- URL static loopback -------------------------------------------------

func redirectGuardRequestURLArg(call *ast.CallExpr) ast.Expr {
	// NewRequest(method, url, body): arg 1. NewRequestWithContext(ctx, method, url, body): arg 2.
	name := ""
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		name = f.Sel.Name
	case *ast.Ident:
		name = f.Name
	}
	if name == "NewRequestWithContext" {
		if len(call.Args) >= 3 {
			return call.Args[2]
		}
		return nil
	}
	if len(call.Args) >= 2 {
		return call.Args[1]
	}
	return nil
}

func redirectGuardEvalRequestURL(pkg *redirectGuardPkg, req *redirectGuardReqVal) {
	if req == nil || req.urlExpr == nil {
		return
	}
	text, ok := redirectGuardEvalString(pkg, req.urlExpr, map[string]bool{})
	if ok {
		req.urlText = text
		req.urlOK = true
	}
}

// redirectGuardEvalString evaluates a static string expression using package
// constants, repeatedly resolving identifiers and concatenation (fixed point).
func redirectGuardEvalString(pkg *redirectGuardPkg, expr ast.Expr, busy map[string]bool) (string, bool) {
	switch e := unwrapParen(expr).(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			if err == nil {
				return s, true
			}
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			l, lok := redirectGuardEvalString(pkg, e.X, busy)
			r, rok := redirectGuardEvalString(pkg, e.Y, busy)
			if lok && rok {
				return l + r, true
			}
		}
	case *ast.Ident:
		if busy[e.Name] {
			return "", false
		}
		c, ok := pkg.consts[e.Name]
		if !ok || c.ambiguous {
			return "", false
		}
		busy[e.Name] = true
		defer delete(busy, e.Name)
		// Const expression lives in another file; evaluate with its package.
		return redirectGuardEvalString(pkg, c.expr, busy)
	case *ast.CallExpr:
		// strings.TrimSpace("...") etc. are not needed for loopback static
		// URLs; only accept a direct string literal.
		return "", false
	}
	return "", false
}

// redirectGuardIsLoopbackURL reports whether a static URL/host string points
// only at the local machine (127.0.0.0/8, ::1, localhost).
func redirectGuardIsLoopbackURL(raw string) bool {
	if raw == "" {
		return false
	}
	host := raw
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		host = u.Hostname()
	} else if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	}
	host = strings.TrimSpace(strings.ToLower(host))
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func redirectGuardSortedHeaders(headers map[string]int) []string {
	out := make([]string, 0, len(headers))
	for h := range headers {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

func redirectGuardExprIsNil(expr ast.Expr) bool {
	id, ok := unwrapParen(expr).(*ast.Ident)
	return ok && id.Name == "nil"
}

// receiverName/currentFunc are attached to the analyzer during analysis.
// (Defined as fields via embedding-friendly additions below.)
var _ = redirectGuardUnknown
