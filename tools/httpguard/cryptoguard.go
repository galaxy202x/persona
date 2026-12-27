// cryptoguard.go enforces weak-crypto and insecure-randomness invariants across
// top-level extensions/ using Go's AST parser and a shrink-only baseline
// ratchet. It is independent of the HTTP client, TLS, permission, command and
// timer guards in this package.
//
// The guard resolves every package selector against the file's real import
// paths (crypto/des, crypto/rc4, crypto/md5, crypto/sha1, math/rand and
// math/rand/v2), honors aliases and dot imports, and walks a layered lexical
// scope chain so a local variable, parameter or nested closure that shadows a
// package name is never mistaken for the standard library package.
//
// Three classes are reported:
//
//   - broken ciphers: importing or calling crypto/des or crypto/rc4;
//   - weak hashes: referencing crypto/md5 or crypto/sha1 New/Sum constructors
//     (including passing the constructor as a value, as crypto/hmac does for
//     OAuth1 HMAC-SHA1);
//   - insecure randomness: calling math/rand or math/rand/v2 package functions,
//     or methods on a math/rand.Rand derived from rand.New, inside a
//     security-sensitive context. Context comes from the enclosing function
//     name or the assigned LHS variable/field name, tokenized on camelCase and
//     snake_case boundaries against a fixed set of security roots.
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

const (
	// CryptoGuardKindBrokenCipher classifies an import or use of crypto/des or crypto/rc4.
	CryptoGuardKindBrokenCipher FindingKind = "cryptoguard_broken_cipher"
	// CryptoGuardKindWeakHash classifies a crypto/md5 or crypto/sha1 New/Sum reference.
	CryptoGuardKindWeakHash FindingKind = "cryptoguard_weak_hash"
	// CryptoGuardKindInsecureRand classifies a math/rand call in a security-sensitive context.
	CryptoGuardKindInsecureRand FindingKind = "cryptoguard_insecure_rand"
)

// CryptoGuardBaselineFilename is the shrink-only baseline for weak-crypto findings.
const CryptoGuardBaselineFilename = "weak_crypto_baseline.json"

// CryptoGuardBaselinePath is the repository-relative path used by the ratchet.
const CryptoGuardBaselinePath = "tools/httpguard/" + CryptoGuardBaselineFilename

// cryptoGuardUpdateEnv regenerates the baseline when set to "1".
const cryptoGuardUpdateEnv = "UPDATE_CRYPTOGUARD_BASELINE"

const cryptoGuardBaselineDescription = "Shrink-only baseline of weak cryptography in extensions/ non-test Go code: imports or uses of crypto/des and crypto/rc4 (broken ciphers); references to crypto/md5 or crypto/sha1 New/Sum (weak hashes used for signatures, authentication, file checksums or stable IDs); and math/rand or math/rand/v2 calls in security-sensitive contexts (function or assigned variable/field names containing token, secret, nonce, session, csrf, password/passwd, apikey, bearer, salt, otp, challenge, verify, auth, credential, signature or signing). Third-party protocol requirements (for example OAuth1 HMAC-SHA1 or a vendor file MD5 field) and stable persisted identifier hashes are recorded here. Counts may stay the same or decrease, never increase; files not listed allow 0. New security code should use crypto/rand and crypto/sha256."

// cryptoGuardPackagePaths groups the import paths this guard recognizes.
var (
	cryptoGuardBrokenCipherPaths = map[string]bool{
		"crypto/des": true,
		"crypto/rc4": true,
	}
	cryptoGuardWeakHashPaths = map[string]bool{
		"crypto/md5":  true,
		"crypto/sha1": true,
	}
	cryptoGuardRandPaths = map[string]bool{
		"math/rand":    true,
		"math/rand/v2": true,
	}
)

// cryptoGuardDefaultNames maps an import path to the identifier its package
// declares (math/rand/v2 declares "rand", not "v2").
var cryptoGuardDefaultNames = map[string]string{
	"crypto/des":   "des",
	"crypto/rc4":   "rc4",
	"crypto/md5":   "md5",
	"crypto/sha1":  "sha1",
	"math/rand":    "rand",
	"math/rand/v2": "rand",
}

// cryptoGuardRandMethods are the methods exposed by math/rand.Rand (v1 and v2).
// Only a receiver proven to derive from rand.New is considered.
var cryptoGuardRandMethods = map[string]bool{
	"Read": true, "Int": true, "Int32": true, "Int64": true,
	"IntN": true, "Int32N": true, "Int64N": true, "Uint": true,
	"UintN": true, "Uint32N": true, "Uint64N": true,
	"Intn": true, "Int31": true, "Int63": true, "Int31n": true, "Int63n": true,
	"Uint32": true, "Uint64": true, "Float32": true,
	"Float64": true, "N": true, "Text": true, "NormFloat64": true,
	"ExpFloat64": true, "Perm": true, "Shuffle": true, "Seed": true,
}

// cryptoGuardSecurityRoots are word roots that mark a context security-sensitive.
var cryptoGuardSecurityRoots = map[string]bool{
	"token": true, "secret": true, "nonce": true, "session": true,
	"csrf": true, "password": true, "passwd": true, "apikey": true,
	"bearer": true, "salt": true, "otp": true, "challenge": true,
	"verify": true, "auth": true, "credential": true, "signature": true,
	"signing": true,
}

// cryptoGuardImports records the local names bound to target import paths.
type cryptoGuardImports struct {
	// names maps a normal or aliased local identifier to its import path.
	names map[string]string
	// dot records paths imported with a "." spec.
	dot map[string]bool
	// broken records the line of each crypto/des or crypto/rc4 import.
	broken map[string]int
}

// cryptoGuardScope is one lexical scope: names declared directly in it and the
// subset known to hold a math/rand.Rand derived from rand.New.
type cryptoGuardScope struct {
	declared    map[string]bool
	randDerived map[string]bool
}

// cryptoGuardCallContext carries the destination names of the assignment the
// current expression belongs to. It never crosses a function literal boundary.
type cryptoGuardCallContext struct {
	lhs []string
}

// cryptoGuardAnalyzer holds mutable state for one parsed file.
type cryptoGuardAnalyzer struct {
	fset      *token.FileSet
	relPath   string
	imports   cryptoGuardImports
	findings  []Finding
	seen      map[string]bool
	scopes    []*cryptoGuardScope
	funcNames []string
	parents   map[ast.Node]ast.Node
}

// ScanCryptoGuardFile parses a single Go source buffer and returns every
// weak-crypto or insecure-randomness finding.
func ScanCryptoGuardFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return cryptoGuardScanAST(fset, relPath, file), nil
}

// ScanCryptoGuardExtensionsDir walks extensions/ under repoRoot and returns
// findings for all non-test Go files, matching the other extension guards.
func ScanCryptoGuardExtensionsDir(repoRoot string) ([]Finding, int, error) {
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
		fileFindings, err := ScanCryptoGuardFile(rel, src)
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

// EvaluateCryptoGuardBaseline compares scanned findings against the baseline.
// A file above its allowance is blocking; a file below its allowance is also
// blocking until the baseline is tightened so slack cannot accumulate.
func EvaluateCryptoGuardBaseline(findings []Finding, baseline map[string]int) []string {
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
				"%s: found %d weak-crypto/insecure-randomness finding(s), baseline allows %d (%s); use crypto/rand and crypto/sha256 for security code and record only unavoidable protocol or stable-ID hashes",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			problems = append(problems, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with %s=1 go -C tools test ./httpguard",
				file, limit, got, CryptoGuardBaselineFilename, cryptoGuardUpdateEnv,
			))
		}
	}
	return problems
}

func cryptoGuardCollectImports(fset *token.FileSet, file *ast.File) cryptoGuardImports {
	info := cryptoGuardImports{
		names:  map[string]string{},
		dot:    map[string]bool{},
		broken: map[string]int{},
	}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if !cryptoGuardBrokenCipherPaths[importPath] &&
			!cryptoGuardWeakHashPaths[importPath] &&
			!cryptoGuardRandPaths[importPath] {
			continue
		}
		if cryptoGuardBrokenCipherPaths[importPath] {
			info.broken[importPath] = fset.Position(spec.Pos()).Line
		}
		if spec.Name == nil {
			if defaultName, ok := cryptoGuardDefaultNames[importPath]; ok {
				info.names[defaultName] = importPath
			}
			continue
		}
		switch spec.Name.Name {
		case "_":
			// Blank import binds no identifier; the broken import is still reported.
		case ".":
			info.dot[importPath] = true
		default:
			info.names[spec.Name.Name] = importPath
		}
	}
	return info
}

func cryptoGuardScanAST(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	imports := cryptoGuardCollectImports(fset, file)
	a := &cryptoGuardAnalyzer{
		fset:    fset,
		relPath: relPath,
		imports: imports,
		seen:    map[string]bool{},
		scopes:  []*cryptoGuardScope{cryptoGuardNewScope()},
		parents: cryptoGuardBuildParents(file),
	}
	// An import of a broken cipher is itself a finding even if the package is
	// only blank-imported or referenced indirectly.
	for path, line := range imports.broken {
		a.addFinding(line, CryptoGuardKindBrokenCipher,
			fmt.Sprintf("imports %s: broken cipher; use a modern AEAD such as AES-GCM instead", path))
	}
	// Package-level var/const declarations are bound first so function bodies
	// can resolve their names and rand.Rand derivations regardless of source
	// order. Function declarations are analyzed in a second pass.
	var funcs []*ast.FuncDecl
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok == token.VAR || d.Tok == token.CONST {
				a.analyzeGenDecl(d)
			}
		case *ast.FuncDecl:
			if d.Body != nil {
				funcs = append(funcs, d)
			}
		}
	}
	for _, d := range funcs {
		a.analyzeFuncDecl(d)
	}
	return a.findings
}

func cryptoGuardNewScope() *cryptoGuardScope {
	return &cryptoGuardScope{
		declared:    map[string]bool{},
		randDerived: map[string]bool{},
	}
}

func (a *cryptoGuardAnalyzer) pushScope() {
	a.scopes = append(a.scopes, cryptoGuardNewScope())
}

func (a *cryptoGuardAnalyzer) popScope() {
	a.scopes = a.scopes[:len(a.scopes)-1]
}

func (a *cryptoGuardAnalyzer) declare(name string) {
	if name == "" || name == "_" {
		return
	}
	a.scopes[len(a.scopes)-1].declared[name] = true
}

func (a *cryptoGuardAnalyzer) lookupDeclared(name string) bool {
	for i := len(a.scopes) - 1; i >= 0; i-- {
		if a.scopes[i].declared[name] {
			return true
		}
	}
	return false
}

func (a *cryptoGuardAnalyzer) markRandDerived(name string) {
	if name == "" || name == "_" {
		return
	}
	a.scopes[len(a.scopes)-1].randDerived[name] = true
}

// lookupRandDerived resolves the name against the nearest scope that declares
// it. A declaration in an inner scope shadows an outer rand-derived binding,
// so the search stops there instead of leaking the outer provenance.
func (a *cryptoGuardAnalyzer) lookupRandDerived(name string) bool {
	for i := len(a.scopes) - 1; i >= 0; i-- {
		scope := a.scopes[i]
		if scope.declared[name] {
			return scope.randDerived[name]
		}
	}
	return false
}

// setRandDerived updates provenance at the nearest scope declaring name. When
// derived is false the flag is removed, so a non-rand.New reassignment clears
// stale derivation. For a fresh := declaration the name was declared in the
// current scope and is updated there.
func (a *cryptoGuardAnalyzer) setRandDerived(name string, derived bool) {
	if name == "" || name == "_" {
		return
	}
	for i := len(a.scopes) - 1; i >= 0; i-- {
		scope := a.scopes[i]
		if scope.declared[name] {
			if derived {
				scope.randDerived[name] = true
			} else {
				delete(scope.randDerived, name)
			}
			return
		}
	}
	if derived {
		a.markRandDerived(name)
	}
}

// resolvePkg reports the import path bound to a package qualifier identifier.
// A name declared by any enclosing scope shadows the import and resolves to
// the local declaration instead.
func (a *cryptoGuardAnalyzer) resolvePkg(ident *ast.Ident) (string, bool) {
	if ident == nil || a.lookupDeclared(ident.Name) {
		return "", false
	}
	path, ok := a.imports.names[ident.Name]
	return path, ok
}

func (a *cryptoGuardAnalyzer) currentFuncName() string {
	if len(a.funcNames) == 0 {
		return ""
	}
	return a.funcNames[len(a.funcNames)-1]
}

func (a *cryptoGuardAnalyzer) analyzeFuncDecl(d *ast.FuncDecl) {
	a.pushScope()
	a.bindFieldList(d.Recv)
	a.bindFieldList(d.Type.Params)
	a.bindFieldList(d.Type.Results)
	a.funcNames = append(a.funcNames, d.Name.Name)
	a.processBlock(d.Body)
	a.funcNames = a.funcNames[:len(a.funcNames)-1]
	a.popScope()
}

// analyzeFuncLit gives a function literal its own child scope while keeping
// the enclosing scope chain visible for shadowing resolution. Bindings made
// inside the closure are popped and never leak to the outer function or to
// sibling closures.
func (a *cryptoGuardAnalyzer) analyzeFuncLit(lit *ast.FuncLit, assignedName string) {
	if lit.Type == nil || lit.Body == nil {
		return
	}
	a.pushScope()
	a.bindFieldList(lit.Type.Params)
	a.bindFieldList(lit.Type.Results)
	name := assignedName
	if name == "" {
		// An unnamed function literal is evaluated in its enclosing function,
		// so it inherits that function's security context; its local bindings
		// still stay isolated in the child scope.
		name = a.currentFuncName()
	}
	a.funcNames = append(a.funcNames, name)
	a.processBlock(lit.Body)
	a.funcNames = a.funcNames[:len(a.funcNames)-1]
	a.popScope()
}

// bindFieldList declares receiver/parameter/result names and marks those
// statically typed as math/rand.Rand as derived RNGs.
func (a *cryptoGuardAnalyzer) bindFieldList(fields *ast.FieldList) {
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		randType := a.isRandType(field.Type)
		for _, name := range field.Names {
			a.declare(name.Name)
			if randType {
				a.markRandDerived(name.Name)
			}
		}
	}
}

// isRandType reports whether a type expression is math/rand.Rand under the
// file's import aliases (including a pointer).
func (a *cryptoGuardAnalyzer) isRandType(expr ast.Expr) bool {
	switch t := unwrapParen(expr).(type) {
	case *ast.StarExpr:
		return a.isRandType(t.X)
	case *ast.SelectorExpr:
		pkg, ok := t.X.(*ast.Ident)
		if !ok {
			return false
		}
		path, ok := a.resolvePkg(pkg)
		return ok && cryptoGuardRandPaths[path] && t.Sel.Name == "Rand"
	case *ast.Ident:
		if t.Name != "Rand" || a.lookupDeclared(t.Name) {
			return false
		}
		return a.imports.dot["math/rand"] || a.imports.dot["math/rand/v2"]
	}
	return false
}

func (a *cryptoGuardAnalyzer) processBlock(b *ast.BlockStmt) {
	if b == nil {
		return
	}
	a.processList(b.List)
}

func (a *cryptoGuardAnalyzer) processList(list []ast.Stmt) {
	a.pushScope()
	for _, stmt := range list {
		a.processStmt(stmt)
	}
	a.popScope()
}

func (a *cryptoGuardAnalyzer) processStmt(stmt ast.Stmt) {
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		a.processBlock(s)
	case *ast.AssignStmt:
		a.processAssign(s)
	case *ast.DeclStmt:
		a.processDecl(s)
	case *ast.LabeledStmt:
		a.processStmt(s.Stmt)
	case *ast.IfStmt:
		a.processIf(s)
	case *ast.ForStmt:
		a.processFor(s)
	case *ast.RangeStmt:
		a.processRange(s)
	case *ast.SwitchStmt:
		a.processSwitch(s)
	case *ast.TypeSwitchStmt:
		a.processTypeSwitch(s)
	case *ast.SelectStmt:
		a.processSelect(s)
	case *ast.ReturnStmt:
		for _, expr := range s.Results {
			a.walkExpr(expr, nil)
		}
	case *ast.ExprStmt:
		a.walkExpr(s.X, nil)
	case *ast.GoStmt:
		a.walkExpr(s.Call, nil)
	case *ast.DeferStmt:
		a.walkExpr(s.Call, nil)
	case *ast.SendStmt:
		a.walkExpr(s.Chan, nil)
		a.walkExpr(s.Value, nil)
	case *ast.IncDecStmt:
		a.walkExpr(s.X, nil)
	default:
		a.walkNode(stmt)
	}
}

func (a *cryptoGuardAnalyzer) processAssign(stmt *ast.AssignStmt) {
	// Calls nested in the LHS (for example m[rand.Intn(3)] = ...) are still
	// analyzed, but never inherit the LHS name as their assignment context.
	for _, lhs := range stmt.Lhs {
		a.walkExpr(lhs, nil)
	}

	// With a 1:1 LHS/RHS mapping each RHS only inherits its own destination
	// name; a multi-return RHS (single call) is evaluated against every LHS.
	oneToOne := len(stmt.Lhs) == len(stmt.Rhs)
	allNames := cryptoGuardLHSNames(stmt.Lhs)
	for i, rhs := range stmt.Rhs {
		var ctx *cryptoGuardCallContext
		if oneToOne {
			ctx = &cryptoGuardCallContext{lhs: cryptoGuardTargetNames(stmt.Lhs[i])}
		} else {
			ctx = &cryptoGuardCallContext{lhs: allNames}
		}
		a.walkExpr(rhs, ctx)
	}

	// Snapshot every RHS provenance before updating any LHS so a multi-variable
	// swap such as a, b = b, a cannot observe a partially updated binding.
	derived := make([]bool, len(stmt.Lhs))
	for i := range stmt.Lhs {
		derived[i] = a.rhsDerivedAt(stmt.Rhs, i)
	}
	for i, lhs := range stmt.Lhs {
		ident, ok := lhs.(*ast.Ident)
		if !ok {
			continue
		}
		if stmt.Tok == token.DEFINE {
			a.declare(ident.Name)
		}
		a.setRandDerived(ident.Name, derived[i])
	}
}

// rhsDerivedAt reports whether the RHS at index i derives a math/rand source.
// It accepts both a direct rand.New(...) call and an identifier alias of an
// already-derived variable. Any other value (r = nil, r = safe(), ...) reports
// false so reassignment clears stale provenance.
func (a *cryptoGuardAnalyzer) rhsDerivedAt(rhs []ast.Expr, i int) bool {
	if i >= len(rhs) {
		return false
	}
	expr := rhs[i]
	if call := cryptoGuardAsCall(expr); call != nil && a.exprIsRandNew(call) {
		return true
	}
	if ident, ok := unwrapParen(expr).(*ast.Ident); ok && a.lookupRandDerived(ident.Name) {
		return true
	}
	return false
}

func (a *cryptoGuardAnalyzer) processDecl(stmt *ast.DeclStmt) {
	gen, ok := stmt.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	a.processGenDeclSpecs(gen)
}

func (a *cryptoGuardAnalyzer) analyzeGenDecl(gen *ast.GenDecl) {
	a.processGenDeclSpecs(gen)
}

func (a *cryptoGuardAnalyzer) processGenDeclSpecs(gen *ast.GenDecl) {
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		oneToOne := len(vs.Names) == len(vs.Values)
		var allNames []string
		for _, name := range vs.Names {
			allNames = append(allNames, name.Name)
		}
		for i, value := range vs.Values {
			var ctx *cryptoGuardCallContext
			if oneToOne {
				ctx = &cryptoGuardCallContext{lhs: []string{vs.Names[i].Name}}
			} else {
				ctx = &cryptoGuardCallContext{lhs: allNames}
			}
			a.walkExpr(value, ctx)
		}
		for i, name := range vs.Names {
			a.declare(name.Name)
			a.setRandDerived(name.Name, a.rhsDerivedAt(vs.Values, i))
		}
	}
}

func (a *cryptoGuardAnalyzer) processIf(s *ast.IfStmt) {
	a.pushScope()
	if s.Init != nil {
		a.processStmt(s.Init)
	}
	a.walkExpr(s.Cond, nil)
	a.processBlock(s.Body)
	if s.Else != nil {
		switch elseStmt := s.Else.(type) {
		case *ast.BlockStmt:
			a.processBlock(elseStmt)
		case *ast.IfStmt:
			a.processIf(elseStmt)
		}
	}
	a.popScope()
}

func (a *cryptoGuardAnalyzer) processFor(s *ast.ForStmt) {
	a.pushScope()
	if s.Init != nil {
		a.processStmt(s.Init)
	}
	a.walkExpr(s.Cond, nil)
	a.processBlock(s.Body)
	if s.Post != nil {
		a.processStmt(s.Post)
	}
	a.popScope()
}

func (a *cryptoGuardAnalyzer) processRange(s *ast.RangeStmt) {
	a.pushScope()
	// The range expression is evaluated in the enclosing scope, so analyze it
	// before the key/value names are declared (otherwise a range variable that
	// shares a package name would shadow the qualifier in s.X).
	a.walkExpr(s.X, nil)
	a.walkExpr(s.Key, nil)
	a.walkExpr(s.Value, nil)
	if key, ok := s.Key.(*ast.Ident); ok && key.Name != "_" {
		if s.Tok == token.DEFINE {
			a.declare(key.Name)
		} else {
			// Assignment to an existing variable: range values are not
			// rand.New-derived, so clear any stale provenance.
			a.setRandDerived(key.Name, false)
		}
	}
	if value, ok := s.Value.(*ast.Ident); ok && value.Name != "_" {
		if s.Tok == token.DEFINE {
			a.declare(value.Name)
		} else {
			a.setRandDerived(value.Name, false)
		}
	}
	a.processBlock(s.Body)
	a.popScope()
}

func (a *cryptoGuardAnalyzer) processSwitch(s *ast.SwitchStmt) {
	a.pushScope()
	if s.Init != nil {
		a.processStmt(s.Init)
	}
	a.walkExpr(s.Tag, nil)
	a.processCaseClauses(s.Body)
	a.popScope()
}

func (a *cryptoGuardAnalyzer) processTypeSwitch(s *ast.TypeSwitchStmt) {
	a.pushScope()
	if s.Init != nil {
		a.processStmt(s.Init)
	}
	a.processStmt(s.Assign)
	a.processCaseClauses(s.Body)
	a.popScope()
}

func (a *cryptoGuardAnalyzer) processSelect(s *ast.SelectStmt) {
	for _, stmt := range s.Body.List {
		clause, ok := stmt.(*ast.CommClause)
		if !ok {
			continue
		}
		a.pushScope()
		if clause.Comm != nil {
			a.processStmt(clause.Comm)
		}
		a.processList(clause.Body)
		a.popScope()
	}
}

func (a *cryptoGuardAnalyzer) processCaseClauses(body *ast.BlockStmt) {
	if body == nil {
		return
	}
	for _, stmt := range body.List {
		clause, ok := stmt.(*ast.CaseClause)
		if !ok {
			a.processStmt(stmt)
			continue
		}
		for _, expr := range clause.List {
			a.walkExpr(expr, nil)
		}
		a.processList(clause.Body)
	}
}

// walkNode descends into statement nodes the switch above does not enumerate,
// still isolating function literals.
func (a *cryptoGuardAnalyzer) walkNode(node ast.Node) {
	if node == nil {
		return
	}
	a.inspect(node, nil)
}

func (a *cryptoGuardAnalyzer) walkExpr(expr ast.Expr, ctx *cryptoGuardCallContext) {
	if expr == nil {
		return
	}
	a.inspect(expr, ctx)
}

func (a *cryptoGuardAnalyzer) inspect(node ast.Node, ctx *cryptoGuardCallContext) {
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			a.analyzeFuncLit(n, "")
			return false
		case *ast.CompositeLit:
			a.walkCompositeLit(n, ctx)
			return false
		case *ast.CallExpr:
			a.handleCall(n, ctx)
		case *ast.SelectorExpr:
			a.handleSelector(n)
		case *ast.Ident:
			a.handleDotImportIdent(n)
		}
		return true
	})
}

// walkCompositeLit adds keyed field names (for example Token in
// Config{Token: rand.Text()}) to the assignment context of their values.
func (a *cryptoGuardAnalyzer) walkCompositeLit(lit *ast.CompositeLit, ctx *cryptoGuardCallContext) {
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			// Keys may themselves contain calls (e.g. map[rand.Intn(3)]int).
			a.walkExpr(kv.Key, nil)
			child := &cryptoGuardCallContext{}
			if ctx != nil {
				child.lhs = append(child.lhs, ctx.lhs...)
			}
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name != "" {
				child.lhs = append(child.lhs, key.Name)
			}
			a.walkExpr(kv.Value, child)
			continue
		}
		a.walkExpr(elt, ctx)
	}
}

// handleSelector reports weak-hash constructor references and any broken
// cipher selector. A selector such as sha1.New is visited once whether it is
// called or passed as a value to hmac.New.
func (a *cryptoGuardAnalyzer) handleSelector(sel *ast.SelectorExpr) {
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return
	}
	path, ok := a.resolvePkg(pkg)
	if !ok {
		return
	}
	line := a.fset.Position(sel.Pos()).Line
	switch {
	case cryptoGuardBrokenCipherPaths[path]:
		a.addFinding(line, CryptoGuardKindBrokenCipher, fmt.Sprintf(
			"uses %s.%s; broken cipher, use a modern AEAD such as AES-GCM", path, sel.Sel.Name))
	case cryptoGuardWeakHashPaths[path] && cryptoGuardWeakHashConstructor(sel.Sel.Name):
		a.addFinding(line, CryptoGuardKindWeakHash, fmt.Sprintf(
			"references %s.%s; weak hash, use crypto/sha256 for security or identity hashes unless a third-party protocol requires it",
			path, sel.Sel.Name))
	}
}

func cryptoGuardWeakHashConstructor(name string) bool {
	return name == "New" || name == "Sum"
}

// handleCall reports math/rand package calls and methods on rand.New-derived
// receivers that occur in a security-sensitive context.
func (a *cryptoGuardAnalyzer) handleCall(call *ast.CallExpr, ctx *cryptoGuardCallContext) {
	fun, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		// Dot-imported package functions are bare identifiers.
		if ident, isIdent := call.Fun.(*ast.Ident); isIdent && !a.lookupDeclared(ident.Name) {
			a.handleDotImportCall(call, ident.Name, ctx)
		}
		return
	}

	if pkg, ok := fun.X.(*ast.Ident); ok {
		if path, resolved := a.resolvePkg(pkg); resolved {
			switch {
			case cryptoGuardRandPaths[path]:
				a.handleRandCall(call, path, fun.Sel.Name, ctx)
			case cryptoGuardWeakHashPaths[path] && cryptoGuardWeakHashConstructor(fun.Sel.Name):
				// Reported once by handleSelector for the constructor reference.
			case cryptoGuardBrokenCipherPaths[path]:
				// Reported once by handleSelector for the selector use.
			}
			return
		}
	}

	// Method call on a local or inline rand.New-derived receiver.
	if cryptoGuardRandMethods[fun.Sel.Name] && a.receiverIsRand(fun.X) {
		a.handleRandCall(call, "math/rand", fun.Sel.Name, ctx)
	}
}

// handleDotImportCall recognizes a bare function call from a dot import of
// math/rand or a broken cipher. Weak-hash constructors are reported once from
// handleDotImportIdent, which also covers them being passed as values.
func (a *cryptoGuardAnalyzer) handleDotImportCall(call *ast.CallExpr, name string, ctx *cryptoGuardCallContext) {
	line := a.fset.Position(call.Pos()).Line
	for path := range a.imports.dot {
		switch {
		case cryptoGuardRandPaths[path] && cryptoGuardRandFunctionName(path, name):
			a.handleRandCall(call, path, name, ctx)
		case cryptoGuardBrokenCipherPaths[path]:
			a.addFinding(line, CryptoGuardKindBrokenCipher, fmt.Sprintf(
				"calls dot-imported %s.%s; broken cipher, use a modern AEAD such as AES-GCM", path, name))
		}
	}
}

// handleDotImportIdent reports a bare dot-imported weak-hash constructor,
// whether it is called (Sum(b)) or passed as a value (hmac.New(New, key)).
// Identifiers that name a selector field, composite key or declaration are
// not package references and are skipped.
func (a *cryptoGuardAnalyzer) handleDotImportIdent(ident *ast.Ident) {
	if ident == nil || !cryptoGuardWeakHashConstructor(ident.Name) {
		return
	}
	if a.lookupDeclared(ident.Name) {
		return
	}
	parent := a.parents[ident]
	switch p := parent.(type) {
	case *ast.SelectorExpr:
		if p.Sel == ident {
			return
		}
	case *ast.KeyValueExpr:
		if p.Key == ident {
			return
		}
	case *ast.ValueSpec, *ast.Field:
		return
	case *ast.AssignStmt:
		for _, lhs := range p.Lhs {
			if lhs == ident {
				return
			}
		}
	}
	for path := range a.imports.dot {
		if !cryptoGuardWeakHashPaths[path] {
			continue
		}
		line := a.fset.Position(ident.Pos()).Line
		a.addFinding(line, CryptoGuardKindWeakHash, fmt.Sprintf(
			"references dot-imported %s.%s; weak hash, use crypto/sha256 unless a third-party protocol requires it",
			path, ident.Name))
	}
}

// cryptoGuardBuildParents maps each AST node to its immediate parent. It lets
// value-position dot-import references be distinguished from field and
// declaration names without an unresolved type checker.
func cryptoGuardBuildParents(file *ast.File) map[ast.Node]ast.Node {
	parents := map[ast.Node]ast.Node{}
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			return true
		}
		switch v := n.(type) {
		case *ast.SelectorExpr:
			parents[v.X] = v
			parents[v.Sel] = v
		case *ast.KeyValueExpr:
			parents[v.Key] = v
			parents[v.Value] = v
		case *ast.CallExpr:
			parents[v.Fun] = v
			for _, arg := range v.Args {
				parents[arg] = v
			}
		case *ast.CompositeLit:
			for _, elt := range v.Elts {
				parents[elt] = v
			}
		case *ast.ReturnStmt:
			for _, r := range v.Results {
				parents[r] = v
			}
		case *ast.ValueSpec:
			for _, name := range v.Names {
				parents[name] = v
			}
			for _, value := range v.Values {
				parents[value] = v
			}
		case *ast.Field:
			for _, name := range v.Names {
				parents[name] = v
			}
		case *ast.AssignStmt:
			for _, lhs := range v.Lhs {
				parents[lhs] = v
			}
			for _, rhs := range v.Rhs {
				parents[rhs] = v
			}
		case *ast.ExprStmt:
			parents[v.X] = v
		}
		return true
	})
	return parents
}

func cryptoGuardRandFunctionName(path, name string) bool {
	switch name {
	case "Read", "Int", "Int32", "Int64", "IntN", "Int32N", "Int64N",
		"Uint", "UintN", "Uint32N", "Uint64N",
		"Intn", "Int31", "Int63", "Int31n", "Int63n", "Uint32", "Uint64",
		"Float32", "Float64", "N", "Text", "NormFloat64", "ExpFloat64",
		"Perm", "Shuffle", "Seed", "New", "NewSource", "NewPCG":
		return true
	}
	return false
}

func cryptoGuardRandConstructor(name string) bool {
	return name == "New" || name == "NewSource" || name == "NewPCG"
}

func (a *cryptoGuardAnalyzer) handleRandCall(call *ast.CallExpr, path, fn string, ctx *cryptoGuardCallContext) {
	// Constructors build a source/RNG but do not generate a value; the derived
	// instance methods are checked when they are called, and skipping them also
	// avoids cascading findings for nested rand.New(rand.NewSource(...)).
	if cryptoGuardRandConstructor(fn) {
		return
	}
	sensitive, reason := a.randCallSensitive(call, ctx)
	if !sensitive {
		return
	}
	line := a.fset.Position(call.Pos()).Line
	a.addFinding(line, CryptoGuardKindInsecureRand, fmt.Sprintf(
		"uses %s.%s in a security-sensitive context (%s); use crypto/rand for tokens, secrets, nonces and identifiers",
		path, fn, reason))
}

// randCallSensitive decides context from the enclosing function name, the
// assigned LHS names/fields, and the destination buffer of rand.Read.
func (a *cryptoGuardAnalyzer) randCallSensitive(call *ast.CallExpr, ctx *cryptoGuardCallContext) (bool, string) {
	var reasons []string
	if name := a.currentFuncName(); cryptoGuardNameSensitive(name) {
		reasons = append(reasons, "function "+name)
	}
	if ctx != nil {
		for _, name := range ctx.lhs {
			if cryptoGuardNameSensitive(name) {
				reasons = append(reasons, "assigned value "+name)
			}
		}
	}
	if fn := cryptoGuardCallFuncName(call); fn == "Read" && len(call.Args) > 0 {
		for _, name := range cryptoGuardTargetNames(call.Args[0]) {
			if cryptoGuardNameSensitive(name) {
				reasons = append(reasons, "read buffer "+name)
			}
		}
	}
	if len(reasons) == 0 {
		return false, ""
	}
	return true, strings.Join(reasons, ", ")
}

// receiverIsRand reports whether a method receiver is a local derived from
// rand.New or the inline result of rand.New.
func (a *cryptoGuardAnalyzer) receiverIsRand(expr ast.Expr) bool {
	switch e := unwrapParen(expr).(type) {
	case *ast.Ident:
		return a.lookupRandDerived(e.Name)
	case *ast.CallExpr:
		return a.exprIsRandNew(e)
	}
	return false
}

// cryptoGuardAsCall unwraps a parenthesized call expression; non-calls return nil.
func cryptoGuardAsCall(expr ast.Expr) *ast.CallExpr {
	switch e := unwrapParen(expr).(type) {
	case *ast.CallExpr:
		return e
	}
	return nil
}

func (a *cryptoGuardAnalyzer) exprIsRandNew(call *ast.CallExpr) bool {
	if call == nil {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	path, resolved := a.resolvePkg(pkg)
	return resolved && cryptoGuardRandPaths[path] && sel.Sel.Name == "New"
}

func cryptoGuardLHSNames(lhs []ast.Expr) []string {
	var names []string
	for _, expr := range lhs {
		names = append(names, cryptoGuardTargetNames(expr)...)
	}
	return names
}

// cryptoGuardCallFuncName returns the called function's final name for both
// selector calls (rand.Read) and dot-imported bare calls (Read).
func cryptoGuardCallFuncName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return fun.Sel.Name
	case *ast.Ident:
		return fun.Name
	}
	return ""
}

// cryptoGuardTargetNames renders a variable/field target chain as its root
// identifier and selector fields, e.g. "resp.Nonce[:]" -> ["resp", "Nonce"].
// Index expressions and calls (such as make) are not descended into, so an
// index variable or buffer length cannot be mistaken for the destination name.
func cryptoGuardTargetNames(expr ast.Expr) []string {
	switch e := unwrapParen(expr).(type) {
	case *ast.Ident:
		if e.Name == "_" {
			return nil
		}
		return []string{e.Name}
	case *ast.SelectorExpr:
		return append(cryptoGuardTargetNames(e.X), e.Sel.Name)
	case *ast.IndexExpr:
		return cryptoGuardTargetNames(e.X)
	case *ast.IndexListExpr:
		return cryptoGuardTargetNames(e.X)
	case *ast.SliceExpr:
		return cryptoGuardTargetNames(e.X)
	}
	return nil
}

// cryptoGuardNameSensitive tokenizes an identifier on camelCase, acronym and
// snake_case boundaries and matches a security root. Whole-word and
// plural forms are accepted; "author" therefore does not match "auth".
func cryptoGuardNameSensitive(name string) bool {
	if name == "" {
		return false
	}
	words := cryptoGuardSplitWords(name)
	if len(words) == 0 {
		return false
	}
	joined := strings.Join(words, "")
	for _, word := range words {
		if cryptoGuardRootMatchesWord(word) {
			return true
		}
	}
	// Handles a compound root that stays one word after splitting, e.g. "apikey".
	return cryptoGuardSecurityRoots[joined]
}

func cryptoGuardRootMatchesWord(word string) bool {
	if cryptoGuardSecurityRoots[word] {
		return true
	}
	// Plural forms: tokens, secrets, nonces, sessions, credentials, ...
	if strings.HasSuffix(word, "s") {
		stem := word[:len(word)-1]
		if cryptoGuardSecurityRoots[stem] {
			return true
		}
	}
	return false
}

func cryptoGuardSplitWords(name string) []string {
	var words []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, strings.ToLower(cur.String()))
			cur.Reset()
		}
	}
	runes := []rune(name)
	for i, r := range runes {
		switch {
		case r == '_' || r == '-' || r == '.':
			flush()
		case r >= '0' && r <= '9':
			flush()
			cur.WriteRune(r)
			flush()
		case cryptoGuardUnicodeUpper(r):
			if cur.Len() > 0 {
				prev := runes[i-1]
				// Boundary before an uppercase letter when the previous char is
				// lowercase/digit, or when this starts a trailing acronym
				// (e.g. "HTTPServer" -> HTTP, Server).
				if cryptoGuardUnicodeLower(prev) || (i+1 < len(runes) && cryptoGuardUnicodeLower(runes[i+1]) && cryptoGuardUnicodeUpper(prev)) {
					flush()
				}
			}
			cur.WriteRune(r)
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return words
}

func cryptoGuardUnicodeUpper(r rune) bool {
	return r >= 'A' && r <= 'Z'
}

func cryptoGuardUnicodeLower(r rune) bool {
	return r >= 'a' && r <= 'z'
}

func (a *cryptoGuardAnalyzer) addFinding(line int, kind FindingKind, detail string) {
	key := fmt.Sprintf("%d:%s:%s", line, kind, detail)
	if a.seen[key] {
		return
	}
	a.seen[key] = true
	a.findings = append(a.findings, Finding{
		File:   a.relPath,
		Line:   line,
		Kind:   kind,
		Detail: detail,
	})
}
