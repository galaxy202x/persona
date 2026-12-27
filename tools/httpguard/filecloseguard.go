// filecloseguard.go enforces that file handles returned by os.Open,
// os.OpenFile and os.Create are closed (directly or through a deferred
// closure) or ownership is transferred (returned, stored in a host slot or
// global, or handed to a function that takes ownership) across top-level
// extensions/ using Go's AST parser and a shrink-only baseline ratchet.
//
// It is independent of rescloseguard.go (http.Response bodies), tempguard.go
// (CreateTemp) and every other guard in this package. Every package-level
// symbol introduced here carries the fileCloseGuard / FileCloseGuard prefix so
// it cannot collide with sibling guards.
//
// The analyzer is deliberately syntactic and flow-sensitive within a function:
// it keeps a lexical scope chain, tracks each open allocation by its producer
// call position, snapshots all RHS values (including host slots) before
// updating LHS, and joins mutually exclusive branches conservatively. Direct
// close/escape flags are combined with AND across branch exits so a close on
// one branch cannot bleach a leak on another.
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

// FileCloseGuardKindUnclosedFile is the finding kind for an os file handle that
// is not closed and whose ownership does not leave the analyzed function.
const FileCloseGuardKindUnclosedFile FindingKind = "unclosed_file_handle"

// FileCloseGuardBaselineFilename is the shrink-only baseline for unclosed
// file handles.
const FileCloseGuardBaselineFilename = "unclosed_file_baseline.json"

// FileCloseGuardBaselinePath is the repository-relative baseline path.
const FileCloseGuardBaselinePath = "tools/httpguard/" + FileCloseGuardBaselineFilename

// FileCloseGuardBaselineDescription documents the baseline in its JSON file.
const FileCloseGuardBaselineDescription = "Shrink-only baseline of os.Open/os.OpenFile/os.Create handles that are not closed and not ownership-transferred in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Close every handle with defer f.Close() after checking the open error, or transfer ownership to a function that closes it. CreateTemp is intentionally excluded because tempguard owns it."

// FileCloseGuardFinding describes one unclosed os file handle.
type FileCloseGuardFinding struct {
	File   string
	Line   int
	Kind   FindingKind
	Detail string

	allocID token.Pos // producer call position; used for internal dedup
}

// String renders the finding in the same form as the other guards.
func (f FileCloseGuardFinding) String() string {
	return fmt.Sprintf("%s:%d: %s (%s)", f.File, f.Line, f.Kind, f.Detail)
}

// FileCloseGuardBaseline is the on-disk shrink-only baseline JSON format.
type FileCloseGuardBaseline struct {
	Description string         `json:"description"`
	Files       map[string]int `json:"files"`
}

// fileCloseGuardAlloc is one producer allocation, keyed by the producer call
// position (call.Pos()).
type fileCloseGuardAlloc struct {
	id          token.Pos
	line        int
	producer    string
	external    bool // owned by a caller (parameter/result); never reported here
	closed      bool // direct/deferred close observed on every joined path
	transferred bool // returned or passed to an ownership-taking function
	escaped     bool // currently held in a host slot/global on the current path
	orphaned    bool // overwritten/unreachable on some surviving branch path
	reported    bool
}

// fileCloseGuardScope maps a local name to the allocation ids it may currently
// bind. A name can bind several ids after a branch join (possible aliases).
type fileCloseGuardScope map[string][]token.Pos

// fileCloseGuardFlow is the per-function source-order analyzer.
type fileCloseGuardFlow struct {
	fset       *token.FileSet
	relPath    string
	idx        *fileCloseGuardIndex
	importPath string

	osAliases     map[string]bool
	dotOS         bool
	ioAliases     map[string]bool
	importAliases map[string]string // alias (or ".") -> import path

	findings     []FileCloseGuardFinding
	reported     map[token.Pos]bool
	namedResults map[string]bool
	paramNames   map[string]bool
	scopes       []fileCloseGuardScope
	slots        map[string][]token.Pos
	allocs       map[token.Pos]*fileCloseGuardAlloc
	// fileErr maps a paired error variable name to the latest producer
	// allocation bound to it (for example "err" -> f in f, err := os.Open).
	// Reusing one err name for several opens keeps only the newest allocation,
	// so an error guard mutes just the handle from the failed open.
	fileErr map[string]token.Pos
	// suppressed is branch-local: an allocation whose open error is known
	// non-nil on this path is nil there and must not be reported.
	suppressed map[token.Pos]bool
	// outerIDs are allocations owned by an enclosing function flow when this
	// flow analyzes a function literal; the child never reports them itself.
	outerIDs map[token.Pos]bool
	// captureDepth is the scope depth at which a function literal's body starts;
	// resolve() records bindings owned below it as real outer captures.
	captureDepth int
	captured     map[token.Pos]bool
	capturedName map[string]bool
	// hostNames are local names that alias an escaping host (parameter, global,
	// or another host alias). Slots rooted at these names escape; slots rooted
	// at ordinary local variables do not. hostDepth records the scope depth at
	// which each alias was declared so an inner shadow cannot reuse the mark.
	hostNames map[string]bool
	hostDepth map[string]int
	// paramDepth records the scope depth of parameter/named-result bindings.
	paramDepth map[string]int
	// closureCaptures maps a function literal position to the outer handles it
	// actually references.
	closureCaptures map[token.Pos][]token.Pos
	// closureVars maps a local variable bound to a function literal to the
	// outer handles that literal captures, so returning/calling the variable
	// can propagate ownership.
	closureVars map[string][]token.Pos
	types       map[string]string // local name -> declared/base type name
	nextSynth   int
}

// fileCloseGuardOwnerSig records which parameter positions an owner function
// closes and which receiver paths it closes. variadic is the variadic parameter
// index (-1 when none). receiver is true for a direct recv.Close() call;
// recvFields holds dotted receiver field paths closed through
// recv.field.Close() (for example "f" or "inner.f").
type fileCloseGuardOwnerSig struct {
	closed     map[int]bool
	variadic   int
	receiver   bool
	recvFields map[string]bool
}

// fileCloseGuardIndex is the package-wide ownership index built from every
// non-test Go file under extensions/. It lets a call to a same-package or
// imported function that takes and closes a file parameter count as ownership
// transfer, matching only the arguments the function actually closes. It is
// intentionally conservative: only functions that visibly Close a file
// parameter are registered.
type fileCloseGuardIndex struct {
	// owners keyed by import path, then function name.
	owners map[string]map[string]fileCloseGuardOwnerSig
	// methods keyed by import path, receiver type name, method name.
	methods map[string]map[string]map[string]fileCloseGuardOwnerSig
	// globals keyed by import path, then package-level variable name.
	globals map[string]map[string]bool
}

// fileCloseGuardSource is one parsed extension file retained for the index
// pass.
type fileCloseGuardSource struct {
	relPath    string
	dirRel     string
	importPath string
	fset       *token.FileSet
	file       *ast.File
}

// ---- public entry points ----------------------------------------------------

// FileCloseGuardScanFile parses a single Go source buffer and returns every
// unclosed os file handle finding. The ownership index is built from the file
// itself so focused unit tests with local owner helpers work standalone.
func FileCloseGuardScanFile(relPath string, src []byte) ([]FileCloseGuardFinding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	aliases, dotOS := fileCloseGuardImportAliases(file, "os")
	ioAliases := fileCloseGuardImportAliasesSet(file, "io")
	importAliases := fileCloseGuardImportPaths(file)
	idx := fileCloseGuardBuildIndexFromFiles([]*ast.File{file})
	fl := fileCloseGuardNewFlow(fset, relPath, idx, aliases, dotOS, ioAliases, importAliases)
	fl.scanFile(file)
	return fl.findings, nil
}

// FileCloseGuardScanExtensionsDir walks extensionsDir under repoRoot and
// returns findings for all non-test Go files outside testdata/.
func FileCloseGuardScanExtensionsDir(repoRoot string) ([]FileCloseGuardFinding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	sources, err := fileCloseGuardCollectSources(repoRoot, extRoot)
	if err != nil {
		return nil, 0, err
	}
	idx := fileCloseGuardBuildIndex(sources, repoRoot)

	var findings []FileCloseGuardFinding
	checked := 0
	for _, src := range sources {
		aliases, dotOS := fileCloseGuardImportAliases(src.file, "os")
		ioAliases := fileCloseGuardImportAliasesSet(src.file, "io")
		importAliases := fileCloseGuardImportPaths(src.file)
		fl := fileCloseGuardNewFlow(src.fset, src.relPath, idx, aliases, dotOS, ioAliases, importAliases)
		fl.importPath = src.importPath
		fl.scanFile(src.file)
		findings = append(findings, fl.findings...)
		checked++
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

// FileCloseGuardCountByFile aggregates findings per repository-relative path.
func FileCloseGuardCountByFile(findings []FileCloseGuardFinding) map[string]int {
	counts := make(map[string]int)
	for _, f := range findings {
		counts[f.File]++
	}
	return counts
}

// FileCloseGuardEvaluateBaseline checks scanned findings against baseline
// counts. Files above their limit are problems; files below are notices.
func FileCloseGuardEvaluateBaseline(findings []FileCloseGuardFinding, baseline map[string]int) (problems []string, notices []string) {
	actual := FileCloseGuardCountByFile(findings)
	byFile := make(map[string][]FileCloseGuardFinding)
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
				"%s: found %d unclosed os file handle(s), baseline allows %d (%s); close with defer f.Close() after the error check or transfer ownership",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_FILECLOSEGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, FileCloseGuardBaselineFilename,
			))
		}
	}
	return problems, notices
}

// FileCloseGuardRepoRoot walks up from the test working directory until it
// finds the repository root (a directory containing extensions/ and
// tools/httpguard). It works under -trimpath because os.Getwd is unaffected by
// trimmed source paths.
func FileCloseGuardRepoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return filepath.Join("..", "..")
	}
	for {
		if fileCloseGuardIsRepoRoot(dir) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	// go test normally runs with cwd tools/httpguard; the relative fallback
	// keeps older checkouts working too.
	return filepath.Join("..", "..")
}

func fileCloseGuardIsRepoRoot(dir string) bool {
	if info, err := os.Stat(filepath.Join(dir, "extensions")); err != nil || !info.IsDir() {
		return false
	}
	if info, err := os.Stat(filepath.Join(dir, "tools", "httpguard")); err != nil || !info.IsDir() {
		return false
	}
	return true
}

// ---- imports ---------------------------------------------------------------

// fileCloseGuardImportAliases returns the set of names bound to package path
// (e.g. "os") plus whether it is dot-imported.
func fileCloseGuardImportAliases(file *ast.File, path string) (map[string]bool, bool) {
	aliases := map[string]bool{}
	dot := false
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath != path {
			continue
		}
		if spec.Name == nil {
			aliases[path] = true
			continue
		}
		switch spec.Name.Name {
		case "_":
			// Blank import binds no usable name.
		case ".":
			dot = true
		default:
			aliases[spec.Name.Name] = true
		}
	}
	return aliases, dot
}

func fileCloseGuardImportAliasesSet(file *ast.File, path string) map[string]bool {
	aliases, _ := fileCloseGuardImportAliases(file, path)
	return aliases
}

// fileCloseGuardImportPaths maps every imported package alias (or ".") to its
// import path for owner-function resolution.
func fileCloseGuardImportPaths(file *ast.File) map[string]string {
	out := map[string]string{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if spec.Name != nil {
			switch spec.Name.Name {
			case "_":
				continue
			case ".":
				out["."] = path
				continue
			default:
				out[spec.Name.Name] = path
				continue
			}
		}
		out[filepath.Base(path)] = path
	}
	return out
}

// ---- index building --------------------------------------------------------

func fileCloseGuardNewIndex() *fileCloseGuardIndex {
	return &fileCloseGuardIndex{
		owners:  map[string]map[string]fileCloseGuardOwnerSig{},
		methods: map[string]map[string]map[string]fileCloseGuardOwnerSig{},
		globals: map[string]map[string]bool{},
	}
}

// fileCloseGuardCollectSources parses every non-test Go file under extRoot,
// excluding testdata and the shared skip directories.
func fileCloseGuardCollectSources(repoRoot, extRoot string) ([]fileCloseGuardSource, error) {
	var out []fileCloseGuardSource
	err := filepath.WalkDir(extRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if fileCloseGuardSkipDirs[d.Name()] {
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
		file, perr := parser.ParseFile(fset, rel, src, 0)
		if perr != nil {
			return perr
		}
		dirRel := filepath.ToSlash(filepath.Dir(rel))
		out = append(out, fileCloseGuardSource{
			relPath: rel, dirRel: dirRel, fset: fset, file: file,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

var fileCloseGuardSkipDirs = map[string]bool{
	".git": true, ".venv": true, "build": true, "dist": true,
	"node_modules": true, "testdata": true, "vendor": true, "venv": true,
}

// fileCloseGuardBuildIndex builds the ownership/global index from collected
// sources. It resolves each package's import path from the nearest go.mod.
func fileCloseGuardBuildIndex(sources []fileCloseGuardSource, repoRoot string) *fileCloseGuardIndex {
	idx := fileCloseGuardNewIndex()
	moduleRoots := fileCloseGuardFindModuleRoots(sources, repoRoot)
	for i := range sources {
		s := &sources[i]
		s.importPath = fileCloseGuardImportPathFor(s.dirRel, moduleRoots)
		fileCloseGuardIndexFile(idx, s.file, s.importPath)
	}
	return idx
}

// fileCloseGuardBuildIndexFromFiles builds an index for standalone ScanFile
// use. Each file is treated as belonging to the same package ("").
func fileCloseGuardBuildIndexFromFiles(files []*ast.File) *fileCloseGuardIndex {
	idx := fileCloseGuardNewIndex()
	for _, f := range files {
		fileCloseGuardIndexFile(idx, f, "")
	}
	return idx
}

type fileCloseGuardModuleRoot struct {
	dir    string // slash path relative to repo root, e.g. extensions/steam
	module string
}

func fileCloseGuardFindModuleRoots(sources []fileCloseGuardSource, repoRoot string) []fileCloseGuardModuleRoot {
	seen := map[string]bool{}
	var roots []fileCloseGuardModuleRoot
	for _, s := range sources {
		dir := s.dirRel
		for {
			if seen[dir] {
				break
			}
			seen[dir] = true
			goMod := filepath.Join(repoRoot, filepath.FromSlash(dir), "go.mod")
			if module, ok := fileCloseGuardReadModule(goMod); ok {
				roots = append(roots, fileCloseGuardModuleRoot{dir: dir, module: module})
				break
			}
			parent := filepath.Dir(dir)
			if parent == "." || parent == dir {
				break
			}
			dir = parent
		}
	}
	sort.Slice(roots, func(i, j int) bool { return len(roots[i].dir) > len(roots[j].dir) })
	return roots
}

// fileCloseGuardReadModule parses the `module <path>` line of a go.mod file.
func fileCloseGuardReadModule(absPath string) (string, bool) {
	raw, err := os.ReadFile(absPath)
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module ")), true
		}
	}
	return "", false
}

// fileCloseGuardImportPathFor returns the import path of a package directory.
func fileCloseGuardImportPathFor(dirRel string, roots []fileCloseGuardModuleRoot) string {
	for _, r := range roots {
		if dirRel == r.dir || strings.HasPrefix(dirRel, r.dir+"/") {
			rest := strings.TrimPrefix(dirRel, r.dir)
			return strings.TrimSuffix(r.module+rest, "/")
		}
	}
	return dirRel
}

// fileCloseGuardIndexFile records owner functions/methods and globals in one
// file.
func fileCloseGuardIndexFile(idx *fileCloseGuardIndex, file *ast.File, importPath string) {
	osAliases, _ := fileCloseGuardImportAliases(file, "os")
	ioAliases := fileCloseGuardImportAliasesSet(file, "io")

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			fileCloseGuardIndexFunc(idx, d, importPath, osAliases, ioAliases)
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range vs.Names {
					if name.Name == "_" {
						continue
					}
					if idx.globals[importPath] == nil {
						idx.globals[importPath] = map[string]bool{}
					}
					idx.globals[importPath][name.Name] = true
				}
			}
		}
	}
}

func fileCloseGuardIndexFunc(idx *fileCloseGuardIndex, fn *ast.FuncDecl, importPath string, osAliases, ioAliases map[string]bool) {
	if fn.Body == nil || fn.Type == nil || fn.Type.Params == nil {
		return
	}
	// Flatten parameters in declaration order so indices match call arguments.
	paramIndex := map[string]int{}
	paramFile := map[string]bool{}
	variadic := -1
	pos := 0
	for _, field := range fn.Type.Params.List {
		fileLike := fileCloseGuardIsFileType(field.Type, osAliases, ioAliases)
		_, isVariadic := field.Type.(*ast.Ellipsis)
		if isVariadic {
			variadic = pos
		}
		for _, name := range field.Names {
			if name.Name != "_" && name.Name != "" {
				paramIndex[name.Name] = pos
				if fileLike {
					paramFile[name.Name] = true
				}
			}
			pos++
		}
		if len(field.Names) == 0 {
			// Unnamed parameter (`func f(*os.File)`) still occupies an argument
			// position and must advance the index of following parameters.
			pos++
		}
	}
	recvName := ""
	if fn.Recv != nil && len(fn.Recv.List) > 0 && len(fn.Recv.List[0].Names) > 0 {
		recvName = fn.Recv.List[0].Names[0].Name
	}
	closedIndices, recvDirect, recvFields := fileCloseGuardUnconditionalCloses(fn.Body, paramFile, paramIndex, recvName)
	if len(closedIndices) == 0 && !recvDirect && len(recvFields) == 0 {
		return
	}
	sig := fileCloseGuardOwnerSig{
		closed:     closedIndices,
		variadic:   variadic,
		receiver:   recvDirect,
		recvFields: recvFields,
	}
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		recvType := fileCloseGuardTypeName(fn.Recv.List[0].Type)
		if recvType != "" {
			if idx.methods[importPath] == nil {
				idx.methods[importPath] = map[string]map[string]fileCloseGuardOwnerSig{}
			}
			if idx.methods[importPath][recvType] == nil {
				idx.methods[importPath][recvType] = map[string]fileCloseGuardOwnerSig{}
			}
			idx.methods[importPath][recvType][fn.Name.Name] = sig
		}
		return
	}
	if idx.owners[importPath] == nil {
		idx.owners[importPath] = map[string]fileCloseGuardOwnerSig{}
	}
	idx.owners[importPath][fn.Name.Name] = sig
}

// fileCloseGuardOwnerCloseCtx carries the parameter/alias resolution used by
// unconditional owner detection.
type fileCloseGuardOwnerCloseCtx struct {
	paramIndex map[string]int
	fileParams map[string]bool
	recvName   string
	// bindings is the single mutable name -> canonical parameter name map.
	// It is seeded with every parameter and later overwritten or removed by
	// assignments and shadowing declarations; resolution never falls back to
	// paramIndex, because a parameter may have been reassigned.
	bindings   map[string]string
	closed     map[int]bool
	recvDirect bool
	recvFields map[string]bool
}

// fileCloseGuardNewOwnerCtx seeds bindings with every parameter name mapped
// to itself.
func fileCloseGuardNewOwnerCtx(paramIndex map[string]int, fileParams map[string]bool, recvName string) *fileCloseGuardOwnerCloseCtx {
	bindings := make(map[string]string, len(paramIndex))
	for name := range paramIndex {
		bindings[name] = name
	}
	return &fileCloseGuardOwnerCloseCtx{
		paramIndex: paramIndex,
		fileParams: fileParams,
		recvName:   recvName,
		bindings:   bindings,
		closed:     map[int]bool{},
		recvFields: map[string]bool{},
	}
}

// fileCloseGuardUnconditionalCloses returns the file parameter positions and
// receiver paths that are closed on every normal path. A close guarded by an
// if/switch/select branch is not proof of ownership; only top-level
// statements, top-level defers and direct range-loop closes count.
func fileCloseGuardUnconditionalCloses(body *ast.BlockStmt, fileParams map[string]bool, paramIndex map[string]int, recvName string) (map[int]bool, bool, map[string]bool) {
	ctx := fileCloseGuardNewOwnerCtx(paramIndex, fileParams, recvName)
	if body == nil {
		return ctx.closed, false, ctx.recvFields
	}
	// Aliases are recorded in statement order while scanning: a reassignment
	// after a close must not retroactively change which parameter that close
	// targeted (for example x := a; x.Close(); x = b).

	// Pre-scan every straight-line top-level close target in a throwaway
	// context so a nil guard can be exempted only when it guards the very file
	// parameter that is closed. The authoritative ctx is rebuilt by the ordered
	// pass below and never inherits the pre-scan's results.
	preCtx := fileCloseGuardNewOwnerCtx(paramIndex, fileParams, recvName)
	for _, stmt := range body.List {
		fileCloseGuardScanOwnerStmt(stmt, preCtx)
	}

	earlyExit := false
	for _, stmt := range body.List {
		if !earlyExit {
			fileCloseGuardScanOwnerStmt(stmt, ctx)
		}
		if fileCloseGuardOwnerStmtCanExit(stmt, paramIndex, fileParams, preCtx) {
			earlyExit = true
		}
	}
	return ctx.closed, ctx.recvDirect, ctx.recvFields
}

// fileCloseGuardScanOwnerStmt inspects one straight-line statement for an
// unconditional Close call.
func fileCloseGuardScanOwnerStmt(stmt ast.Stmt, ctx *fileCloseGuardOwnerCloseCtx) {
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		if call, ok := s.X.(*ast.CallExpr); ok {
			fileCloseGuardClassifyOwnerClose(call, ctx)
		}
	case *ast.AssignStmt:
		// Go evaluates every RHS before assigning any LHS, so close calls in
		// the RHS must be classified against the pre-assignment aliases; only
		// then update aliases for the next statement.
		for _, rhs := range s.Rhs {
			if call, ok := fileCloseGuardUnparen(rhs).(*ast.CallExpr); ok {
				fileCloseGuardClassifyOwnerClose(call, ctx)
			}
		}
		fileCloseGuardUpdateOwnerAlias(s, ctx)
	case *ast.DeclStmt:
		fileCloseGuardUpdateOwnerDeclAlias(s, ctx)
	case *ast.DeferStmt:
		if lit, ok := fileCloseGuardUnparen(s.Call.Fun).(*ast.FuncLit); ok && lit.Body != nil {
			// Only the deferred closure's direct statements count; a branch
			// inside it is conditional. Alias assignments inside the closure must
			// not leak into the statements following the defer.
			deferCtx := fileCloseGuardCloneOwnerCtx(ctx)
			for _, inner := range lit.Body.List {
				fileCloseGuardScanOwnerStmt(inner, deferCtx)
			}
			// recvDirect is a bool copied into the clone; propagate a receiver
			// close found inside the deferred closure back to the owner.
			if deferCtx.recvDirect {
				ctx.recvDirect = true
			}
		} else {
			fileCloseGuardClassifyOwnerClose(s.Call, ctx)
		}
	case *ast.LabeledStmt:
		if rangeStmt, ok := s.Stmt.(*ast.RangeStmt); ok {
			fileCloseGuardScanRangeClose(rangeStmt, ctx, s.Label.Name)
		}
	case *ast.RangeStmt:
		fileCloseGuardScanRangeClose(s, ctx, "")
		// A plain for-loop body may execute zero times, so its closes are not
		// unconditional and must not be accepted here.
	}
}

// fileCloseGuardCloneOwnerCtx copies the mutable binding table while sharing
// the closed-target maps, so closes inside a nested scan still count but
// binding assignments cannot leak back into the enclosing statement list.
func fileCloseGuardCloneOwnerCtx(ctx *fileCloseGuardOwnerCloseCtx) *fileCloseGuardOwnerCloseCtx {
	cp := *ctx
	cp.bindings = fileCloseGuardCloneStringMap(ctx.bindings)
	return &cp
}

// fileCloseGuardUpdateOwnerAlias records, overwrites or drops aliases for
// every simple identifier on the LHS of an assignment. It runs in statement
// order, after RHS calls have been classified. An RHS that does not resolve to
// an owner name (for example a call such as otherFile() or the multi-value
// result of os.Open) drops any previous alias for that LHS so a later Close
// cannot be attributed to an earlier parameter.
func fileCloseGuardUpdateOwnerAlias(stmt *ast.AssignStmt, ctx *fileCloseGuardOwnerCloseCtx) {
	// Resolve every RHS against the pre-assignment alias table first: Go
	// evaluates all RHS before writing any LHS (important for swaps such as
	// x, y = y, x).
	rhsResolved := make([]string, len(stmt.Rhs))
	rhsIsName := make([]bool, len(stmt.Rhs))
	for i, rhs := range stmt.Rhs {
		if ident, ok := fileCloseGuardUnparen(rhs).(*ast.Ident); ok {
			rhsIsName[i] = true
			rhsResolved[i] = fileCloseGuardResolveOwnerName(ident.Name, ctx)
		}
	}
	if len(stmt.Rhs) == 1 {
		// A single multi-value RHS feeds every LHS (x, err = os.Open(...)).
		for _, lhs := range stmt.Lhs {
			ident, ok := lhs.(*ast.Ident)
			if !ok || ident.Name == "_" || ident.Name == "" {
				continue
			}
			fileCloseGuardAssignOwnerAlias(ident.Name, rhsIsName[0], rhsResolved[0], ctx)
		}
		return
	}
	if len(stmt.Lhs) != len(stmt.Rhs) {
		// Invalid shape for real Go; conservatively drop every simple target.
		for _, lhs := range stmt.Lhs {
			if ident, ok := lhs.(*ast.Ident); ok && ident.Name != "_" && ident.Name != "" {
				delete(ctx.bindings, ident.Name)
			}
		}
		return
	}
	for i, lhs := range stmt.Lhs {
		ident, ok := lhs.(*ast.Ident)
		if !ok || ident.Name == "_" || ident.Name == "" {
			continue
		}
		fileCloseGuardAssignOwnerAlias(ident.Name, rhsIsName[i], rhsResolved[i], ctx)
	}
}

// fileCloseGuardAssignOwnerAlias points name at the pre-resolved owner name,
// or removes name's stale alias when the RHS was not an owner identifier.
func fileCloseGuardAssignOwnerAlias(name string, isName bool, resolved string, ctx *fileCloseGuardOwnerCloseCtx) {
	if isName && resolved != "" {
		ctx.bindings[name] = resolved
		return
	}
	delete(ctx.bindings, name)
}

// fileCloseGuardUpdateOwnerDeclAlias records var bindings through the current
// binding chain (`x := a; var y = x` also points at a). All RHS expressions are
// resolved as a snapshot before any binding changes. A declaration without an
// initializer shadows a same-named parameter/range variable and removes its
// old binding; a non-owner or multi-value producer RHS removes the binding too.
func fileCloseGuardUpdateOwnerDeclAlias(stmt *ast.DeclStmt, ctx *fileCloseGuardOwnerCloseCtx) {
	gen, ok := stmt.Decl.(*ast.GenDecl)
	if !ok || gen.Tok != token.VAR {
		return
	}
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		names := vs.Names
		// Snapshot every RHS against the pre-declaration bindings.
		rhsIsName := make([]bool, len(vs.Values))
		rhsResolved := make([]string, len(vs.Values))
		for i, rhs := range vs.Values {
			if ident, ok := fileCloseGuardUnparen(rhs).(*ast.Ident); ok {
				rhsIsName[i] = true
				rhsResolved[i] = fileCloseGuardResolveOwnerName(ident.Name, ctx)
			}
		}
		if len(vs.Values) == 0 {
			// `var x *os.File` shadows any same-named outer binding.
			for _, name := range names {
				delete(ctx.bindings, name.Name)
			}
			continue
		}
		if len(vs.Values) == 1 {
			// One multi-value RHS feeds every declared name (for example
			// `var x, err = os.Open(...)`); a non-identifier cannot be an owner.
			for _, name := range names {
				fileCloseGuardAssignOwnerAlias(name.Name, rhsIsName[0], rhsResolved[0], ctx)
			}
			continue
		}
		if len(names) != len(vs.Values) {
			// Invalid shape for real Go; conservatively drop all bindings.
			for _, name := range names {
				delete(ctx.bindings, name.Name)
			}
			continue
		}
		for i, name := range names {
			fileCloseGuardAssignOwnerAlias(name.Name, rhsIsName[i], rhsResolved[i], ctx)
		}
	}
}

// fileCloseGuardScanRangeClose handles `for _, f := range fs { f.Close() }`
// where fs is a file parameter (or its top-level alias). outerLabel is the
// label of an enclosing labeled range statement, if any. Alias assignments
// inside the loop body are scanned in an isolated copy and do not leak into
// the outer owner context.
func fileCloseGuardScanRangeClose(stmt *ast.RangeStmt, ctx *fileCloseGuardOwnerCloseCtx, outerLabel string) {
	source, ok := fileCloseGuardUnparen(stmt.X).(*ast.Ident)
	if !ok {
		return
	}
	sourceName := fileCloseGuardResolveOwnerName(source.Name, ctx)
	if sourceName == "" {
		return
	}
	value, ok := stmt.Value.(*ast.Ident)
	if !ok || value.Name == "_" {
		return
	}
	loopCtx := fileCloseGuardCloneOwnerCtx(ctx)
	loopCtx.bindings[value.Name] = sourceName
	if stmt.Body != nil {
		for _, inner := range stmt.Body.List {
			// A return or a branch that leaves this range before the close
			// means the close is not guaranteed on every iteration.
			if fileCloseGuardOwnerStmtExitsRange(inner, outerLabel) {
				break
			}
			fileCloseGuardScanOwnerStmt(inner, loopCtx)
		}
	}
	if loopCtx.recvDirect {
		ctx.recvDirect = true
	}
}

// fileCloseGuardOwnerStmtExitsRange reports whether a range-body statement can
// leave the outer range loop before a later Close. A return or goto exits the
// function/loop regardless of nesting. An unlabeled break/continue only
// targets the outer range when no inner for/range/switch/select encloses it;
// a break/continue inside an inner loop or switch targets that inner node.
// fallthrough only applies to an inner switch and never leaves the range.
// A break/continue carrying outerLabel targets the outer range.
func fileCloseGuardOwnerStmtExitsRange(stmt ast.Stmt, outerLabel string) bool {
	v := &fileCloseGuardRangeExitVisitor{outerLabel: outerLabel, innerLabels: map[string]bool{}}
	ast.Inspect(stmt, func(n ast.Node) bool {
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		if labeled, ok := n.(*ast.LabeledStmt); ok {
			v.innerLabels[labeled.Label.Name] = true
		}
		return true
	})
	ast.Walk(v, stmt)
	return v.found
}

type fileCloseGuardRangeExitVisitor struct {
	outerLabel  string
	innerLabels map[string]bool
	found       bool
	stack       []ast.Node
}

func (v *fileCloseGuardRangeExitVisitor) Visit(n ast.Node) ast.Visitor {
	if v.found {
		return nil
	}
	if n == nil {
		if len(v.stack) > 0 {
			v.stack = v.stack[:len(v.stack)-1]
		}
		return v
	}
	if _, isLit := n.(*ast.FuncLit); isLit {
		return nil
	}
	v.stack = append(v.stack, n)
	switch s := n.(type) {
	case *ast.ReturnStmt:
		v.found = true
		return nil
	case *ast.BranchStmt:
		switch s.Tok {
		case token.GOTO:
			v.found = true
		case token.BREAK:
			if v.branchTargetsOuter(s.Label, true) {
				v.found = true
			}
		case token.CONTINUE:
			if v.branchTargetsOuter(s.Label, false) {
				v.found = true
			}
		case token.FALLTHROUGH:
			// Switch-only control transfer; it cannot leave the outer range.
		}
		if v.found {
			return nil
		}
	}
	return v
}

// branchTargetsOuter reports whether a break/continue leaves the outer range.
// breakable controls which inner node kinds count as a local target: breaks
// bind to loops and switch/select, continues only to for/range loops.
func (v *fileCloseGuardRangeExitVisitor) branchTargetsOuter(label *ast.Ident, breakable bool) bool {
	if label != nil {
		name := label.Name
		if name == v.outerLabel {
			return true
		}
		if v.innerLabels[name] {
			return false
		}
		// The label is neither the outer range nor declared inside this
		// statement; fail conservatively for parser-only analysis.
		return true
	}
	for _, node := range v.stack {
		switch node.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			return false
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			if breakable {
				return false
			}
		}
	}
	return true
}

func fileCloseGuardClassifyOwnerClose(call *ast.CallExpr, ctx *fileCloseGuardOwnerCloseCtx) {
	sel, ok := fileCloseGuardUnparen(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Close" {
		return
	}
	switch recv := fileCloseGuardUnparen(sel.X).(type) {
	case *ast.Ident:
		if name := fileCloseGuardResolveOwnerName(recv.Name, ctx); name != "" {
			if i, ok := ctx.paramIndex[name]; ok && ctx.fileParams[name] {
				ctx.closed[i] = true
				return
			}
		}
		if ctx.recvName != "" && recv.Name == ctx.recvName {
			ctx.recvDirect = true
		}
	case *ast.SelectorExpr:
		if root, path, rooted := fileCloseGuardReceiverChain(recv, ctx.recvName); rooted && root == ctx.recvName {
			ctx.recvFields[path] = true
		}
	}
}

// fileCloseGuardResolveOwnerName resolves a name through the mutable binding
// table. Parameters are seeded as self-bindings, and any reassignment or
// shadowing replaces or removes the binding, so resolution never falls back
// to paramIndex and cannot resurrect an overwritten parameter name.
func fileCloseGuardResolveOwnerName(name string, ctx *fileCloseGuardOwnerCloseCtx) string {
	if target, ok := ctx.bindings[name]; ok {
		return target
	}
	return ""
}

// fileCloseGuardReceiverChain returns the root identifier and dotted field
// path of a selector chain rooted at recvName.
func fileCloseGuardReceiverChain(expr *ast.SelectorExpr, recvName string) (root, path string, rooted bool) {
	path = expr.Sel.Name
	cur := expr.X
	for {
		switch e := fileCloseGuardUnparen(cur).(type) {
		case *ast.Ident:
			if e.Name == recvName {
				return e.Name, path, true
			}
			return "", "", false
		case *ast.SelectorExpr:
			path = e.Sel.Name + "." + path
			cur = e.X
		default:
			return "", "", false
		}
	}
}

// fileCloseGuardOwnerStmtCanExit mirrors rescloseguard: a return, a non-nil
// guard if, or a switch/select means later closes are not unconditional. The
// sole exception is `if <fileParam> == nil { return }` guarding the very file
// parameter that is subsequently closed; a guard on err or on another
// parameter is not an exception.
func fileCloseGuardOwnerStmtCanExit(stmt ast.Stmt, paramIndex map[string]int, fileParams map[string]bool, preCtx *fileCloseGuardOwnerCloseCtx) bool {
	switch s := stmt.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.IfStmt:
		return !fileCloseGuardOwnerIsNilParamGuard(s, paramIndex, fileParams, preCtx)
	case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		return true
	}
	return false
}

func fileCloseGuardOwnerIsNilParamGuard(stmt *ast.IfStmt, paramIndex map[string]int, fileParams map[string]bool, preCtx *fileCloseGuardOwnerCloseCtx) bool {
	if stmt.Init != nil || stmt.Else != nil || stmt.Body == nil || len(stmt.Body.List) != 1 {
		return false
	}
	ret, ok := stmt.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 0 {
		return false
	}
	bin, ok := fileCloseGuardUnparen(stmt.Cond).(*ast.BinaryExpr)
	if !ok || bin.Op != token.EQL {
		return false
	}
	x, xOK := fileCloseGuardUnparen(bin.X).(*ast.Ident)
	y, yOK := fileCloseGuardUnparen(bin.Y).(*ast.Ident)
	if !xOK || !yOK || (x.Name != "nil" && y.Name != "nil") {
		return false
	}
	name := x.Name
	if name == "nil" {
		name = y.Name
	}
	if !fileParams[name] {
		return false
	}
	// The guard must protect the exact parameter that is closed, and it must
	// be the only closed file parameter: `if a == nil { return }; a.Close();
	// b.Close()` is not unconditional ownership of both parameters.
	if preCtx == nil || len(preCtx.closed) != 1 {
		return false
	}
	// A receiver close (s.f.Close() or s.Close()) is another ownership target;
	// the parameter nil guard alone does not make that path unconditional.
	if preCtx.recvDirect || len(preCtx.recvFields) != 0 {
		return false
	}
	idx, isParam := paramIndex[name]
	return isParam && preCtx.closed[idx]
}

// takesArg reports whether owner signature closes argument position i. The
// variadic tail is covered only when the variadic parameter itself is
// proven closed (for example a range over the slice); closing an earlier
// fixed parameter must not authorize arbitrary variadic arguments.
func (sig fileCloseGuardOwnerSig) takesArg(i int) bool {
	if sig.closed[i] {
		return true
	}
	return sig.variadic >= 0 && sig.closed[sig.variadic] && i >= sig.variadic
}

// fileCloseGuardIsFileType reports whether a parameter/result type is a
// tracked file or closer type.
func fileCloseGuardIsFileType(expr ast.Expr, osAliases, ioAliases map[string]bool) bool {
	switch t := expr.(type) {
	case *ast.Ellipsis:
		return fileCloseGuardIsFileType(t.Elt, osAliases, ioAliases)
	case *ast.StarExpr:
		return fileCloseGuardIsFileType(t.X, osAliases, ioAliases)
	case *ast.SelectorExpr:
		if x, ok := t.X.(*ast.Ident); ok {
			if x.Name != "" && osAliases[x.Name] && t.Sel.Name == "File" {
				return true
			}
			if x.Name != "" && ioAliases[x.Name] && t.Sel.Name == "Closer" {
				return true
			}
		}
	case *ast.Ident:
		if t.Name == "File" {
			return true
		}
		if t.Name == "Closer" && len(ioAliases) > 0 {
			return true
		}
	}
	return false
}

// fileCloseGuardTypeName returns the base type name of a receiver expression
// (stripping pointer and generics).
func fileCloseGuardTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return fileCloseGuardTypeName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return fileCloseGuardTypeName(t.X)
	case *ast.IndexListExpr:
		return fileCloseGuardTypeName(t.X)
	case *ast.CompositeLit:
		return fileCloseGuardTypeName(t.Type)
	}
	return ""
}

// ---- flow construction -----------------------------------------------------

func fileCloseGuardNewFlow(fset *token.FileSet, relPath string, idx *fileCloseGuardIndex, osAliases map[string]bool, dotOS bool, ioAliases map[string]bool, importAliases map[string]string) *fileCloseGuardFlow {
	return &fileCloseGuardFlow{
		fset:            fset,
		relPath:         relPath,
		idx:             idx,
		osAliases:       osAliases,
		dotOS:           dotOS,
		ioAliases:       ioAliases,
		importAliases:   importAliases,
		scopes:          []fileCloseGuardScope{fileCloseGuardScope{}},
		slots:           map[string][]token.Pos{},
		allocs:          map[token.Pos]*fileCloseGuardAlloc{},
		types:           map[string]string{},
		namedResults:    map[string]bool{},
		paramNames:      map[string]bool{},
		reported:        map[token.Pos]bool{},
		fileErr:         map[string]token.Pos{},
		suppressed:      map[token.Pos]bool{},
		captureDepth:    -1,
		hostNames:       map[string]bool{},
		hostDepth:       map[string]int{},
		paramDepth:      map[string]int{},
		closureCaptures: map[token.Pos][]token.Pos{},
		closureVars:     map[string][]token.Pos{},
	}
}

// fileCloseGuardFunctionFlow returns a fresh per-function flow that shares the
// file-level imports and index.
func (fl *fileCloseGuardFlow) fileCloseGuardFunctionFlow() *fileCloseGuardFlow {
	nf := fileCloseGuardNewFlow(fl.fset, fl.relPath, fl.idx, fl.osAliases, fl.dotOS, fl.ioAliases, fl.importAliases)
	nf.importPath = fl.importPath
	return nf
}

func (fl *fileCloseGuardFlow) pushScope() {
	fl.scopes = append(fl.scopes, fileCloseGuardScope{})
}

func (fl *fileCloseGuardFlow) popScope() {
	if len(fl.scopes) > 1 {
		fl.scopes = fl.scopes[:len(fl.scopes)-1]
	}
}

// resolve returns the ids bound to name and the scope depth that owns it.
func (fl *fileCloseGuardFlow) resolve(name string) ([]token.Pos, int, bool) {
	for i := len(fl.scopes) - 1; i >= 0; i-- {
		if ids, ok := fl.scopes[i][name]; ok {
			if fl.captureDepth >= 0 && i < fl.captureDepth {
				if fl.captured == nil {
					fl.captured = map[token.Pos]bool{}
				}
				if fl.capturedName == nil {
					fl.capturedName = map[string]bool{}
				}
				for _, id := range ids {
					fl.captured[id] = true
				}
				fl.capturedName[name] = true
			}
			return append([]token.Pos(nil), ids...), i, true
		}
	}
	return nil, -1, false
}

func (fl *fileCloseGuardFlow) define(name string, ids []token.Pos) {
	if name == "_" || name == "" {
		return
	}
	fl.scopes[len(fl.scopes)-1][name] = append([]token.Pos(nil), ids...)
}

// assign replaces an existing binding. It reports false when the name is not
// declared anywhere (a package global or unresolved identifier).
func (fl *fileCloseGuardFlow) assign(name string, ids []token.Pos) bool {
	for i := len(fl.scopes) - 1; i >= 0; i-- {
		if _, ok := fl.scopes[i][name]; ok {
			fl.scopes[i][name] = append([]token.Pos(nil), ids...)
			return true
		}
	}
	return false
}

func (fl *fileCloseGuardFlow) registerFileParam(name string, typ ast.Expr, namedResult bool) {
	if name == "_" || name == "" {
		return
	}
	if namedResult {
		fl.namedResults[name] = true
	} else {
		// Receiver and parameters are externally owned hosts: storing a handle
		// into their fields/slices/maps is a real escape.
		fl.paramNames[name] = true
	}
	if !fileCloseGuardIsFileType(typ, fl.osAliases, fl.ioAliases) {
		fl.types[name] = fileCloseGuardTypeName(typ)
		// Bind non-file parameters/results too: assignments and returns must
		// resolve them instead of mistaking them for package globals. Empty ids
		// are fine; the name only needs to exist in the scope chain.
		fl.define(name, nil)
		fl.paramDepth[name] = len(fl.scopes) - 1
		return
	}
	id := token.Pos(-fl.nextSynth - 1)
	fl.nextSynth++
	fl.allocs[id] = &fileCloseGuardAlloc{id: id, external: true, producer: "parameter"}
	fl.define(name, []token.Pos{id})
	fl.types[name] = fileCloseGuardTypeName(typ)
	fl.paramDepth[name] = len(fl.scopes) - 1
}

// ---- cloning and branch merging -------------------------------------------

func (fl *fileCloseGuardFlow) cloneScopes() []fileCloseGuardScope {
	return fileCloseGuardCloneScopesIn(fl.scopes)
}

func (fl *fileCloseGuardFlow) cloneSlots() map[string][]token.Pos {
	return fileCloseGuardCloneSlotsMap(fl.slots)
}

func (fl *fileCloseGuardFlow) cloneAllocs() map[token.Pos]*fileCloseGuardAlloc {
	return fl.cloneAllocsOf(fl.allocs)
}

func fileCloseGuardCloneScopesIn(in []fileCloseGuardScope) []fileCloseGuardScope {
	out := make([]fileCloseGuardScope, len(in))
	for i, s := range in {
		cp := make(fileCloseGuardScope, len(s))
		for name, ids := range s {
			cp[name] = append([]token.Pos(nil), ids...)
		}
		out[i] = cp
	}
	return out
}

func fileCloseGuardCloneSlotsMap(in map[string][]token.Pos) map[string][]token.Pos {
	out := make(map[string][]token.Pos, len(in))
	for k, ids := range in {
		out[k] = append([]token.Pos(nil), ids...)
	}
	return out
}

func (fl *fileCloseGuardFlow) cloneAllocsOf(in map[token.Pos]*fileCloseGuardAlloc) map[token.Pos]*fileCloseGuardAlloc {
	out := make(map[token.Pos]*fileCloseGuardAlloc, len(in))
	for id, a := range in {
		cp := *a
		out[id] = &cp
	}
	return out
}

func fileCloseGuardUnionIDs(a, b []token.Pos) []token.Pos {
	seen := map[token.Pos]bool{}
	var out []token.Pos
	for _, id := range append(append([]token.Pos(nil), a...), b...) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// fileCloseGuardBranchState captures one mutually exclusive branch exit.
type fileCloseGuardBranchState struct {
	scopes      []fileCloseGuardScope
	allocs      map[token.Pos]*fileCloseGuardAlloc
	slots       map[string][]token.Pos
	suppressed  map[token.Pos]bool
	fileErr     map[string]token.Pos
	hostNames   map[string]bool
	hostDepth   map[string]int
	closureVars map[string][]token.Pos
}

func (fl *fileCloseGuardFlow) branchState() fileCloseGuardBranchState {
	return fileCloseGuardBranchState{
		scopes:      fl.cloneScopes(),
		allocs:      fl.cloneAllocs(),
		slots:       fl.cloneSlots(),
		suppressed:  fl.cloneSuppressed(),
		fileErr:     fileCloseGuardCloneErrMap(fl.fileErr),
		hostNames:   fileCloseGuardCloneStringBoolMap(fl.hostNames),
		hostDepth:   fileCloseGuardCloneIntMap(fl.hostDepth),
		closureVars: fileCloseGuardCloneIDMap(fl.closureVars),
	}
}

func fileCloseGuardCloneIDMap(in map[string][]token.Pos) map[string][]token.Pos {
	out := make(map[string][]token.Pos, len(in))
	for k, v := range in {
		out[k] = append([]token.Pos(nil), v...)
	}
	return out
}

func fileCloseGuardCloneIntMap(in map[string]int) map[string]int {
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func fileCloseGuardCloneErrMap(in map[string]token.Pos) map[string]token.Pos {
	out := make(map[string]token.Pos, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// fileCloseGuardBlockTerminates reports whether a block ends in a statement
// that never returns to its caller (currently return / panic-style exits).
func fileCloseGuardBlockTerminates(block *ast.BlockStmt) bool {
	if block == nil || len(block.List) == 0 {
		return false
	}
	return fileCloseGuardStmtTerminates(block.List[len(block.List)-1])
}

// fileCloseGuardStmtTerminates reports whether a statement terminates its
// function path. An if statement terminates only when both arms do.
func fileCloseGuardStmtTerminates(stmt ast.Stmt) bool {
	switch s := stmt.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BlockStmt:
		return fileCloseGuardBlockTerminates(s)
	case *ast.IfStmt:
		if s.Else == nil {
			return false
		}
		return fileCloseGuardBlockTerminates(s.Body) && fileCloseGuardStmtTerminates(s.Else)
	case *ast.ExprStmt:
		call, ok := s.X.(*ast.CallExpr)
		if !ok {
			return false
		}
		switch f := fileCloseGuardUnparen(call.Fun).(type) {
		case *ast.Ident:
			return f.Name == "panic"
		case *ast.SelectorExpr:
			if f.Sel.Name == "Fatal" || f.Sel.Name == "Fatalf" || f.Sel.Name == "Exit" {
				return true
			}
		}
	}
	return false
}

func (fl *fileCloseGuardFlow) cloneSuppressed() map[token.Pos]bool {
	out := make(map[token.Pos]bool, len(fl.suppressed))
	for id := range fl.suppressed {
		out[id] = true
	}
	return out
}

// mergeBranch combines mutually exclusive branch exits. Pre-existing
// allocations keep their pre-state as the uncovered (implicit) path and each
// boolean flag is AND-joined across exits. Allocations created inside a branch
// are unioned in. Outer scope bindings are unioned as possible aliases;
// branch-local declarations are dropped by restoring the pre scope chain.
// Findings are emitted live while walking each branch and deduplicated by
// allocation id through fl.reported.
func (fl *fileCloseGuardFlow) mergeBranch(preScopes []fileCloseGuardScope, preAllocs map[token.Pos]*fileCloseGuardAlloc, preSlots map[string][]token.Pos, baseSuppressed map[token.Pos]bool, preFileErr map[string]token.Pos, preHostNames map[string]bool, preHostDepth map[string]int, preClosureVars map[string][]token.Pos, exits ...fileCloseGuardBranchState) {
	// Collect every allocation seen in the pre-state or any branch exit.
	idSet := map[token.Pos]bool{}
	for id := range preAllocs {
		idSet[id] = true
	}
	for _, ex := range exits {
		for id := range ex.allocs {
			idSet[id] = true
		}
	}
	// Every exit here is a live fallthrough path: callers filter out branches
	// that terminate with return/panic. A handle is disposed on a path when it
	// is closed, transferred out, stored in an escaping host, or is nil because
	// the paired open error is non-nil. Combine the per-path dispositions with
	// AND so a close on one arm cannot bleach a leak on another.
	if len(exits) == 0 {
		// All arms terminate; the code after the conditional is unreachable.
		fl.allocs = fl.cloneAllocsOf(preAllocs)
	}
	for id := range idSet {
		base, inPre := preAllocs[id]
		var merged fileCloseGuardAlloc
		if inPre {
			merged = *base
		} else {
			for _, ex := range exits {
				if a, ok := ex.allocs[id]; ok {
					merged = *a
					break
				}
			}
		}
		disposedAll := true
		foundExit := false
		for _, ex := range exits {
			a, ok := ex.allocs[id]
			if !ok {
				continue
			}
			foundExit = true
			disposed := a.closed || a.transferred || a.escaped ||
				ex.suppressed[id] || baseSuppressed[id]
			disposedAll = disposedAll && disposed
		}
		if !foundExit && inPre {
			disposedAll = base.closed || base.transferred || base.escaped || baseSuppressed[id]
		}
		// Path-level orphaning: if a pre-existing handle is overwritten on some
		// surviving arm and is no longer reachable through any name or slot on
		// that arm, it leaked there. A later join-wide close of the merged alias
		// must not bleach that path.
		orphaned := merged.orphaned
		if inPre {
			for _, ex := range exits {
				a, ok := ex.allocs[id]
				if !ok {
					continue
				}
				disposed := a.closed || a.transferred || a.escaped ||
					ex.suppressed[id] || baseSuppressed[id]
				if disposed {
					continue
				}
				if !fileCloseGuardAllocReachable(id, ex) {
					orphaned = true
				}
			}
		}
		// Collapse the three disposition flags into one joined "safe" bit. The
		// individual categories are irrelevant after the path join; what matters
		// is whether every surviving path disposed the handle.
		merged.closed = disposedAll
		merged.transferred = false
		merged.escaped = false
		merged.orphaned = orphaned
		fl.allocs[id] = &merged
	}

	mergedSlots := fileCloseGuardCloneSlotsMap(preSlots)
	for _, ex := range exits {
		for k, ids := range ex.slots {
			mergedSlots[k] = fileCloseGuardUnionIDs(mergedSlots[k], ids)
		}
	}
	fl.slots = mergedSlots

	mergedScopes := fileCloseGuardCloneScopesIn(preScopes)
	for _, ex := range exits {
		for depth := 0; depth < len(preScopes) && depth < len(ex.scopes); depth++ {
			for name, ids := range ex.scopes[depth] {
				if _, ok := preScopes[depth][name]; !ok {
					continue
				}
				mergedScopes[depth][name] = fileCloseGuardUnionIDs(mergedScopes[depth][name], ids)
			}
		}
	}
	fl.scopes = mergedScopes
	// Error-guard suppression is branch-local; restore the set active before
	// this conditional so an outer guard's suppression survives nested ones.
	fl.suppressed = fileCloseGuardCloneBoolMap(baseSuppressed)
	// Restore the error mapping to the pre-conditional state, then apply arm
	// mappings in order so a conditional reassignment is reflected afterwards.
	// Keep an error pairing only when every surviving exit pairs that err
	// name with the same allocation. Conditional reuse of one err variable
	// with different opens must not let the last branch overwrite the mapping
	// and mute an outer handle.
	errNames := map[string]bool{}
	for name := range preFileErr {
		errNames[name] = true
	}
	for _, ex := range exits {
		for name := range ex.fileErr {
			errNames[name] = true
		}
	}
	mergedErr := map[string]token.Pos{}
	for name := range errNames {
		var id token.Pos
		have := false
		same := true
		for _, ex := range exits {
			got, ok := ex.fileErr[name]
			if !ok {
				same = false
				break
			}
			if !have {
				id = got
				have = true
			} else if got != id {
				same = false
				break
			}
		}
		if same && have {
			mergedErr[name] = id
		}
	}
	fl.fileErr = mergedErr

	// Host aliases and closure variables survive the join only when present
	// with the same meaning on every surviving exit (intersection), so a
	// reassignment inside one arm cannot bleach another arm's local state.
	if len(exits) == 0 {
		fl.hostNames = fileCloseGuardCloneStringBoolMap(preHostNames)
		fl.hostDepth = fileCloseGuardCloneIntMap(preHostDepth)
		fl.closureVars = fileCloseGuardCloneIDMap(preClosureVars)
		return
	}
	// Host aliases and closure variables survive the join only when present
	// with the same meaning on every surviving exit (intersection). The
	// intersection starts from exits[0], not the pre-conditional state: a
	// variable first bound on every arm (for example `var cb func(); if c {
	// cb = close1 } else { cb = close2 }`) must still survive the join.
	base := exits[0]
	mergedHosts := map[string]bool{}
	mergedHostDepth := map[string]int{}
	for name, depth := range base.hostDepth {
		if !base.hostNames[name] {
			continue
		}
		all := true
		for _, ex := range exits[1:] {
			if !ex.hostNames[name] || ex.hostDepth[name] != depth {
				all = false
				break
			}
		}
		if all {
			mergedHosts[name] = true
			mergedHostDepth[name] = depth
		}
	}
	fl.hostNames = mergedHosts
	fl.hostDepth = mergedHostDepth

	mergedClosures := map[string][]token.Pos{}
	for name, ids0 := range base.closureVars {
		common := append([]token.Pos(nil), ids0...)
		for _, ex := range exits[1:] {
			ids, ok := ex.closureVars[name]
			if !ok {
				common = nil
				break
			}
			common = fileCloseGuardIntersectIDs(common, ids)
		}
		mergedClosures[name] = common
	}
	fl.closureVars = mergedClosures
}

// fileCloseGuardIntersectIDs returns the id set present in both slices.
func fileCloseGuardIntersectIDs(a, b []token.Pos) []token.Pos {
	seen := map[token.Pos]bool{}
	for _, id := range b {
		seen[id] = true
	}
	var out []token.Pos
	for _, id := range a {
		if seen[id] {
			out = append(out, id)
		}
	}
	return out
}

func fileCloseGuardCloneBoolMap(in map[token.Pos]bool) map[token.Pos]bool {
	out := make(map[token.Pos]bool, len(in))
	for id, v := range in {
		out[id] = v
	}
	return out
}

func fileCloseGuardCloneStringBoolMap(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for id, v := range in {
		out[id] = v
	}
	return out
}

// fileCloseGuardAllocReachable reports whether a handle is still bound to a
// name or stored in a slot on one branch exit.
func fileCloseGuardAllocReachable(id token.Pos, ex fileCloseGuardBranchState) bool {
	for _, scope := range ex.scopes {
		for _, ids := range scope {
			for _, bound := range ids {
				if bound == id {
					return true
				}
			}
		}
	}
	for _, ids := range ex.slots {
		for _, bound := range ids {
			if bound == id {
				return true
			}
		}
	}
	return false
}

// ---- file / function entry ------------------------------------------------

func (fl *fileCloseGuardFlow) scanFile(file *ast.File) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			// Package-level var initializers that open files store them in
			// globals; record the sink without treating them as function-local
			// leaks.
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, value := range vs.Values {
					ids := fl.evalExpr(value)
					for _, id := range ids {
						if a := fl.allocs[id]; a != nil {
							a.escaped = true
						}
						for _, name := range vs.Names {
							fl.slots[name.Name] = fileCloseGuardUnionIDs(fl.slots[name.Name], []token.Pos{id})
						}
					}
				}
			}
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			fn := fl.fileCloseGuardFunctionFlow()
			fn.analyzeFunc(d.Type, d.Body, d.Recv)
			fl.findings = append(fl.findings, fn.findings...)
		}
	}
}

func (fl *fileCloseGuardFlow) analyzeFunc(typ *ast.FuncType, body *ast.BlockStmt, recv *ast.FieldList) {
	fl.pushScope()
	if recv != nil {
		for _, field := range recv.List {
			for _, name := range field.Names {
				fl.registerFileParam(name.Name, field.Type, false)
			}
		}
	}
	if typ != nil && typ.Params != nil {
		for _, field := range typ.Params.List {
			for _, name := range field.Names {
				fl.registerFileParam(name.Name, field.Type, false)
			}
		}
	}
	if typ != nil && typ.Results != nil {
		for _, field := range typ.Results.List {
			for _, name := range field.Names {
				fl.registerFileParam(name.Name, field.Type, true)
			}
		}
	}
	fl.walkBlock(body)
	fl.popScope()
	fl.finalizeRoot()
}

// ---- statement walker ------------------------------------------------------

func (fl *fileCloseGuardFlow) walkStmt(stmt ast.Stmt) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		fl.walkBlock(s)
	case *ast.IfStmt:
		fl.walkIf(s)
	case *ast.ForStmt:
		fl.walkFor(s)
	case *ast.RangeStmt:
		fl.walkRange(s)
	case *ast.SwitchStmt:
		fl.walkSwitch(s)
	case *ast.TypeSwitchStmt:
		fl.walkTypeSwitch(s)
	case *ast.SelectStmt:
		fl.walkSelect(s)
	case *ast.AssignStmt:
		fl.handleAssign(s)
	case *ast.DeclStmt:
		fl.handleDecl(s.Decl)
	case *ast.IncDecStmt:
		fl.evalExpr(s.X)
	case *ast.ReturnStmt:
		fl.handleReturn(s)
	case *ast.DeferStmt:
		fl.handleDefer(s)
	case *ast.GoStmt:
		fl.handleGo(s)
	case *ast.ExprStmt:
		fl.evalExpr(s.X)
	case *ast.LabeledStmt:
		fl.walkStmt(s.Stmt)
	case *ast.BranchStmt:
		// break/continue/fallthrough do not change allocation state.
	case *ast.SendStmt:
		fl.evalExpr(s.Chan)
		fl.evalExpr(s.Value)
	case *ast.EmptyStmt:
	default:
		// Catch nested calls inside statements not modeled explicitly.
		ast.Inspect(stmt, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				fl.evalCall(call)
			}
			return true
		})
	}
}

func (fl *fileCloseGuardFlow) walkBlock(block *ast.BlockStmt) {
	if block == nil {
		return
	}
	fl.pushScope()
	for _, stmt := range block.List {
		fl.walkStmt(stmt)
	}
	fl.popScope()
}

// ---- branches --------------------------------------------------------------

func (fl *fileCloseGuardFlow) walkIf(stmt *ast.IfStmt) {
	preScopes := fl.cloneScopes()
	preAllocs := fl.cloneAllocs()
	preSlots := fl.cloneSlots()
	preSuppressed := fl.cloneSuppressed()
	preFileErr := fileCloseGuardCloneErrMap(fl.fileErr)
	preHostNames := fileCloseGuardCloneStringBoolMap(fl.hostNames)
	preHostDepth := fileCloseGuardCloneIntMap(fl.hostDepth)
	preClosureVars := fileCloseGuardCloneIDMap(fl.closureVars)

	fl.pushScope()
	if stmt.Init != nil {
		fl.walkStmt(stmt.Init)
	}
	if stmt.Cond != nil {
		fl.evalExpr(stmt.Cond)
	}
	initScopes := fl.cloneScopes()
	initAllocs := fl.cloneAllocs()
	initSlots := fl.cloneSlots()
	initSuppressed := fl.cloneSuppressed()
	initFileErr := fileCloseGuardCloneErrMap(fl.fileErr)
	initHostNames := fileCloseGuardCloneStringBoolMap(fl.hostNames)
	initHostDepth := fileCloseGuardCloneIntMap(fl.hostDepth)
	initClosureVars := fileCloseGuardCloneIDMap(fl.closureVars)
	thenErr, elseErr := fileCloseGuardErrorGuardNames(stmt.Cond)
	// An errors.Is(err, target) call (including under !) is only true when err
	// is non-nil; apply it on the then branch unless the condition also admits
	// the err == nil success path through an OR.
	if !fileCloseGuardHasNilEquality(stmt.Cond, token.EQL) {
		for name := range fileCloseGuardErrorsIsNames(stmt.Cond) {
			thenErr[name] = true
		}
	}

	fl.scopes = fileCloseGuardCloneScopesIn(initScopes)
	fl.allocs = fl.cloneAllocsOf(initAllocs)
	fl.slots = fileCloseGuardCloneSlotsMap(initSlots)
	fl.suppressed = fileCloseGuardCloneBoolMap(initSuppressed)
	fl.fileErr = fileCloseGuardCloneErrMap(initFileErr)
	fl.hostNames = fileCloseGuardCloneStringBoolMap(initHostNames)
	fl.hostDepth = fileCloseGuardCloneIntMap(initHostDepth)
	fl.closureVars = fileCloseGuardCloneIDMap(initClosureVars)
	fl.suppressErrorHandles(thenErr)
	fl.walkBlock(stmt.Body)
	thenState := fl.branchState()

	fl.scopes = fileCloseGuardCloneScopesIn(initScopes)
	fl.allocs = fl.cloneAllocsOf(initAllocs)
	fl.slots = fileCloseGuardCloneSlotsMap(initSlots)
	fl.suppressed = fileCloseGuardCloneBoolMap(initSuppressed)
	fl.fileErr = fileCloseGuardCloneErrMap(initFileErr)
	fl.hostNames = fileCloseGuardCloneStringBoolMap(initHostNames)
	fl.hostDepth = fileCloseGuardCloneIntMap(initHostDepth)
	fl.closureVars = fileCloseGuardCloneIDMap(initClosureVars)
	if stmt.Else != nil {
		fl.suppressErrorHandles(elseErr)
		fl.walkStmt(stmt.Else)
	}
	elseState := fl.branchState()

	fl.popScope()

	// Only arms that can fall through to after the if are exits. A branch that
	// returns/panics is already disposed on its own path and must not participate
	// in the post-if AND join.
	var exits []fileCloseGuardBranchState
	if !fileCloseGuardBlockTerminates(stmt.Body) {
		exits = append(exits, thenState)
	}
	if stmt.Else != nil {
		if !fileCloseGuardStmtTerminates(stmt.Else) {
			exits = append(exits, elseState)
		}
	} else {
		// Implicit fallthrough path. For `err == nil` with no else, the
		// uncovered path is the error path and is suppressed; otherwise it is
		// the success path carrying the init state.
		implicitSuppressed := fileCloseGuardCloneBoolMap(initSuppressed)
		for errName, id := range initFileErr {
			if elseErr[errName] {
				implicitSuppressed[id] = true
			}
		}
		exits = append(exits, fileCloseGuardBranchState{
			scopes: initScopes, allocs: initAllocs, slots: initSlots,
			suppressed: implicitSuppressed, fileErr: initFileErr,
			hostNames:   fileCloseGuardCloneStringBoolMap(initHostNames),
			hostDepth:   fileCloseGuardCloneIntMap(initHostDepth),
			closureVars: fileCloseGuardCloneIDMap(initClosureVars),
		})
	}
	fl.mergeBranch(preScopes, preAllocs, preSlots, preSuppressed, preFileErr, preHostNames, preHostDepth, preClosureVars, exits...)
}

// fileCloseGuardErrorGuardNames classifies an if condition into error names
// that are non-nil on the then branch (err != nil / bare err) or on the else
// branch (err == nil). When err != nil, the paired file handle is nil.
func fileCloseGuardErrorGuardNames(cond ast.Expr) (thenErr, elseErr map[string]bool) {
	thenErr = map[string]bool{}
	elseErr = map[string]bool{}
	switch c := fileCloseGuardUnparen(cond).(type) {
	case *ast.Ident:
		if c.Name != "" && c.Name != "nil" {
			thenErr[c.Name] = true
		}
	case *ast.BinaryExpr:
		if c.Op != token.NEQ && c.Op != token.EQL {
			return
		}
		left, leftOK := c.X.(*ast.Ident)
		right, rightOK := c.Y.(*ast.Ident)
		if !leftOK || !rightOK {
			return
		}
		var errName, nilSide string
		switch {
		case right.Name == "nil":
			errName = left.Name
		case left.Name == "nil":
			errName = right.Name
		default:
			return
		}
		if errName == "" || errName == nilSide {
			return
		}
		if c.Op == token.NEQ {
			thenErr[errName] = true
		} else {
			elseErr[errName] = true
		}
	}
	return thenErr, elseErr
}

// fileCloseGuardHasNilEquality reports whether cond compares an identifier
// with nil using op (typically ==). Used to avoid treating an OR-ed success
// condition as an error-only branch.
func fileCloseGuardHasNilEquality(cond ast.Expr, op token.Token) bool {
	found := false
	ast.Inspect(cond, func(n ast.Node) bool {
		bin, ok := n.(*ast.BinaryExpr)
		if !ok || bin.Op != op {
			return true
		}
		if fileCloseGuardIsNilIdent(bin.X) || fileCloseGuardIsNilIdent(bin.Y) {
			found = true
		}
		return true
	})
	return found
}

func fileCloseGuardIsNilIdent(e ast.Expr) bool {
	ident, ok := e.(*ast.Ident)
	return ok && ident.Name == "nil"
}

// fileCloseGuardErrorsIsNames returns the first-argument identifiers of
// errors.Is-style calls in cond (for example errors.Is(err, target)).
func fileCloseGuardErrorsIsNames(cond ast.Expr) map[string]bool {
	names := map[string]bool{}
	ast.Inspect(cond, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := fileCloseGuardUnparen(call.Fun).(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Is" {
			return true
		}
		if ident, ok := call.Args[0].(*ast.Ident); ok && ident.Name != "" {
			names[ident.Name] = true
		}
		return true
	})
	return names
}

func (fl *fileCloseGuardFlow) suppressErrorHandles(names map[string]bool) {
	for errName, id := range fl.fileErr {
		if names[errName] {
			fl.suppressed[id] = true
		}
	}
}

func (fl *fileCloseGuardFlow) walkFor(stmt *ast.ForStmt) {
	preScopes := fl.cloneScopes()
	preAllocs := fl.cloneAllocs()
	preSlots := fl.cloneSlots()
	preSuppressed := fl.cloneSuppressed()
	preFileErr := fileCloseGuardCloneErrMap(fl.fileErr)
	preHostNames := fileCloseGuardCloneStringBoolMap(fl.hostNames)
	preHostDepth := fileCloseGuardCloneIntMap(fl.hostDepth)
	preClosureVars := fileCloseGuardCloneIDMap(fl.closureVars)

	fl.pushScope()
	if stmt.Init != nil {
		fl.walkStmt(stmt.Init)
	}
	if stmt.Cond != nil {
		fl.evalExpr(stmt.Cond)
	}
	initScopes := fl.cloneScopes()
	initAllocs := fl.cloneAllocs()
	initSlots := fl.cloneSlots()
	initSuppressed := fl.cloneSuppressed()
	initFileErr := fileCloseGuardCloneErrMap(fl.fileErr)
	initHostNames := fileCloseGuardCloneStringBoolMap(fl.hostNames)
	initHostDepth := fileCloseGuardCloneIntMap(fl.hostDepth)
	initClosureVars := fileCloseGuardCloneIDMap(fl.closureVars)

	fl.scopes = fileCloseGuardCloneScopesIn(initScopes)
	fl.allocs = fl.cloneAllocsOf(initAllocs)
	fl.slots = fileCloseGuardCloneSlotsMap(initSlots)
	fl.hostNames = fileCloseGuardCloneStringBoolMap(initHostNames)
	fl.hostDepth = fileCloseGuardCloneIntMap(initHostDepth)
	fl.closureVars = fileCloseGuardCloneIDMap(initClosureVars)
	if stmt.Body != nil {
		fl.walkBlock(stmt.Body)
	}
	if stmt.Post != nil {
		fl.walkStmt(stmt.Post)
	}
	bodyState := fl.branchState()

	fl.popScope()
	// The loop may execute zero times, so the init state is also an exit path.
	implicit := fileCloseGuardBranchState{
		scopes: initScopes, allocs: initAllocs, slots: initSlots,
		suppressed: initSuppressed, fileErr: initFileErr,
		hostNames:   fileCloseGuardCloneStringBoolMap(initHostNames),
		hostDepth:   fileCloseGuardCloneIntMap(initHostDepth),
		closureVars: fileCloseGuardCloneIDMap(initClosureVars),
	}
	fl.mergeBranch(preScopes, preAllocs, preSlots, preSuppressed, preFileErr, preHostNames, preHostDepth, preClosureVars, implicit, bodyState)
}

func (fl *fileCloseGuardFlow) walkRange(stmt *ast.RangeStmt) {
	preScopes := fl.cloneScopes()
	preAllocs := fl.cloneAllocs()
	preSlots := fl.cloneSlots()
	preSuppressed := fl.cloneSuppressed()
	preFileErr := fileCloseGuardCloneErrMap(fl.fileErr)
	preHostNames := fileCloseGuardCloneStringBoolMap(fl.hostNames)
	preHostDepth := fileCloseGuardCloneIntMap(fl.hostDepth)
	preClosureVars := fileCloseGuardCloneIDMap(fl.closureVars)

	fl.pushScope()
	// The range expression is evaluated before Key/Value are declared.
	rangeIDs := fl.evalExpr(stmt.X)
	// A range value element can be a file handle from a local/global slice or
	// map; bind it so `for _, f := range files { f.Close() }` is recognized.
	fl.rangeVar(stmt.Key, stmt.Tok, nil)
	fl.rangeVar(stmt.Value, stmt.Tok, rangeIDs)
	if stmt.Body != nil {
		fl.walkBlock(stmt.Body)
	}
	bodyState := fl.branchState()
	fl.popScope()
	implicit := fileCloseGuardBranchState{
		scopes: preScopes, allocs: preAllocs, slots: preSlots,
		suppressed: preSuppressed, fileErr: preFileErr,
		hostNames:   fileCloseGuardCloneStringBoolMap(preHostNames),
		hostDepth:   fileCloseGuardCloneIntMap(preHostDepth),
		closureVars: fileCloseGuardCloneIDMap(preClosureVars),
	}
	fl.mergeBranch(preScopes, preAllocs, preSlots, preSuppressed, preFileErr, preHostNames, preHostDepth, preClosureVars, implicit, bodyState)
}

func (fl *fileCloseGuardFlow) rangeVar(expr ast.Expr, tok token.Token, ids []token.Pos) {
	ident, ok := expr.(*ast.Ident)
	if !ok || ident.Name == "_" {
		return
	}
	if tok == token.ASSIGN {
		// Assignment to an existing variable clears its derived binding; old
		// allocation records remain tracked independently.
		fl.assign(ident.Name, ids)
		return
	}
	fl.define(ident.Name, ids)
}

func (fl *fileCloseGuardFlow) walkSwitch(stmt *ast.SwitchStmt) {
	preScopes := fl.cloneScopes()
	preAllocs := fl.cloneAllocs()
	preSlots := fl.cloneSlots()
	preSuppressed := fl.cloneSuppressed()
	preFileErr := fileCloseGuardCloneErrMap(fl.fileErr)
	preHostNames := fileCloseGuardCloneStringBoolMap(fl.hostNames)
	preHostDepth := fileCloseGuardCloneIntMap(fl.hostDepth)
	preClosureVars := fileCloseGuardCloneIDMap(fl.closureVars)

	fl.pushScope()
	if stmt.Init != nil {
		fl.walkStmt(stmt.Init)
	}
	if stmt.Tag != nil {
		fl.evalExpr(stmt.Tag)
	}
	common := fl.branchState()
	clauses := fileCloseGuardCaseClauses(stmt.Body)

	var exits []fileCloseGuardBranchState
	for _, clause := range clauses {
		fl.scopes = fileCloseGuardCloneScopesIn(common.scopes)
		fl.allocs = fl.cloneAllocsOf(common.allocs)
		fl.slots = fileCloseGuardCloneSlotsMap(common.slots)
		fl.suppressed = fileCloseGuardCloneBoolMap(common.suppressed)
		fl.fileErr = fileCloseGuardCloneErrMap(common.fileErr)
		fl.hostNames = fileCloseGuardCloneStringBoolMap(common.hostNames)
		fl.hostDepth = fileCloseGuardCloneIntMap(common.hostDepth)
		fl.closureVars = fileCloseGuardCloneIDMap(common.closureVars)
		for _, expr := range clause.List {
			fl.evalExpr(expr)
		}
		fl.pushScope()
		for _, body := range clause.Body {
			fl.walkStmt(body)
		}
		fl.popScope()
		if !fileCloseGuardStmtListTerminates(clause.Body) {
			exits = append(exits, fl.branchState())
		}
	}
	if !fileCloseGuardHasDefault(clauses) {
		exits = append(exits, common)
	}
	fl.popScope()
	fl.mergeBranch(preScopes, preAllocs, preSlots, preSuppressed, preFileErr, preHostNames, preHostDepth, preClosureVars, exits...)
}

func (fl *fileCloseGuardFlow) walkTypeSwitch(stmt *ast.TypeSwitchStmt) {
	preScopes := fl.cloneScopes()
	preAllocs := fl.cloneAllocs()
	preSlots := fl.cloneSlots()
	preSuppressed := fl.cloneSuppressed()
	preFileErr := fileCloseGuardCloneErrMap(fl.fileErr)
	preHostNames := fileCloseGuardCloneStringBoolMap(fl.hostNames)
	preHostDepth := fileCloseGuardCloneIntMap(fl.hostDepth)
	preClosureVars := fileCloseGuardCloneIDMap(fl.closureVars)

	fl.pushScope()
	if stmt.Init != nil {
		fl.walkStmt(stmt.Init)
	}
	if stmt.Assign != nil {
		switch assign := stmt.Assign.(type) {
		case *ast.AssignStmt:
			for _, rhs := range assign.Rhs {
				fl.evalExpr(rhs)
			}
		case *ast.ExprStmt:
			fl.evalExpr(assign.X)
		}
	}
	common := fl.branchState()
	clauses := fileCloseGuardCaseClauses(stmt.Body)

	var exits []fileCloseGuardBranchState
	for _, clause := range clauses {
		fl.scopes = fileCloseGuardCloneScopesIn(common.scopes)
		fl.allocs = fl.cloneAllocsOf(common.allocs)
		fl.slots = fileCloseGuardCloneSlotsMap(common.slots)
		fl.suppressed = fileCloseGuardCloneBoolMap(common.suppressed)
		fl.fileErr = fileCloseGuardCloneErrMap(common.fileErr)
		fl.hostNames = fileCloseGuardCloneStringBoolMap(common.hostNames)
		fl.hostDepth = fileCloseGuardCloneIntMap(common.hostDepth)
		fl.closureVars = fileCloseGuardCloneIDMap(common.closureVars)
		for _, expr := range clause.List {
			fl.evalExpr(expr)
		}
		fl.pushScope()
		for _, body := range clause.Body {
			fl.walkStmt(body)
		}
		fl.popScope()
		if !fileCloseGuardStmtListTerminates(clause.Body) {
			exits = append(exits, fl.branchState())
		}
	}
	if !fileCloseGuardHasDefault(clauses) {
		exits = append(exits, common)
	}
	fl.popScope()
	fl.mergeBranch(preScopes, preAllocs, preSlots, preSuppressed, preFileErr, preHostNames, preHostDepth, preClosureVars, exits...)
}

func (fl *fileCloseGuardFlow) walkSelect(stmt *ast.SelectStmt) {
	preScopes := fl.cloneScopes()
	preAllocs := fl.cloneAllocs()
	preSlots := fl.cloneSlots()
	preSuppressed := fl.cloneSuppressed()
	preFileErr := fileCloseGuardCloneErrMap(fl.fileErr)
	preHostNames := fileCloseGuardCloneStringBoolMap(fl.hostNames)
	preHostDepth := fileCloseGuardCloneIntMap(fl.hostDepth)
	preClosureVars := fileCloseGuardCloneIDMap(fl.closureVars)

	common := fl.branchState()
	var exits []fileCloseGuardBranchState
	for _, comm := range stmt.Body.List {
		clause, ok := comm.(*ast.CommClause)
		if !ok {
			continue
		}
		fl.scopes = fileCloseGuardCloneScopesIn(common.scopes)
		fl.allocs = fl.cloneAllocsOf(common.allocs)
		fl.slots = fileCloseGuardCloneSlotsMap(common.slots)
		fl.suppressed = fileCloseGuardCloneBoolMap(common.suppressed)
		fl.fileErr = fileCloseGuardCloneErrMap(common.fileErr)
		fl.hostNames = fileCloseGuardCloneStringBoolMap(common.hostNames)
		fl.hostDepth = fileCloseGuardCloneIntMap(common.hostDepth)
		fl.closureVars = fileCloseGuardCloneIDMap(common.closureVars)
		fl.pushScope()
		if clause.Comm != nil {
			fl.walkStmt(clause.Comm)
		}
		for _, body := range clause.Body {
			fl.walkStmt(body)
		}
		fl.popScope()
		if !fileCloseGuardStmtListTerminates(clause.Body) {
			exits = append(exits, fl.branchState())
		}
	}
	fl.mergeBranch(preScopes, preAllocs, preSlots, preSuppressed, preFileErr, preHostNames, preHostDepth, preClosureVars, exits...)
}

// fileCloseGuardStmtListTerminates reports whether a clause body ends in a
// terminating statement (return/panic-style).
func fileCloseGuardStmtListTerminates(body []ast.Stmt) bool {
	if len(body) == 0 {
		return false
	}
	return fileCloseGuardStmtTerminates(body[len(body)-1])
}

func fileCloseGuardCaseClauses(body *ast.BlockStmt) []*ast.CaseClause {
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

func fileCloseGuardHasDefault(clauses []*ast.CaseClause) bool {
	for _, clause := range clauses {
		if clause.List == nil {
			return true
		}
	}
	return false
}

// ---- assignments ------------------------------------------------------------

func (fl *fileCloseGuardFlow) handleAssign(stmt *ast.AssignStmt) {
	// Snapshot every RHS value against pre-assignment state, including host
	// slot reads, before mutating any LHS. This makes f, g = g, f swap correctly.
	rhsIDs := make([][]token.Pos, len(stmt.Rhs))
	for i, rhs := range stmt.Rhs {
		rhsIDs[i] = fl.evalExpr(rhs)
	}
	// Pair a producer allocation with its error result (always LHS index 1).
	// The map is keyed by error name, so reusing one err variable keeps only
	// the latest open; when err is reassigned to anything else the old pairing
	// is dropped so a later `if err != nil` cannot mute the earlier handle.
	producerErrName := ""
	if len(stmt.Rhs) == 1 {
		if call, ok := fileCloseGuardUnparen(stmt.Rhs[0]).(*ast.CallExpr); ok {
			if _, isProducer := fl.fileProducer(call); isProducer && len(stmt.Lhs) >= 2 && len(rhsIDs[0]) > 0 {
				if errIdent, ok := stmt.Lhs[1].(*ast.Ident); ok && errIdent.Name != "_" {
					fl.fileErr[errIdent.Name] = rhsIDs[0][0]
					producerErrName = errIdent.Name
				}
			}
		}
	}
	for _, lhs := range stmt.Lhs {
		ident, ok := lhs.(*ast.Ident)
		if !ok || ident.Name == "_" || ident.Name == producerErrName {
			continue
		}
		if _, paired := fl.fileErr[ident.Name]; paired {
			delete(fl.fileErr, ident.Name)
		}
	}
	// Index/selector expressions on LHS may contain nested producer calls;
	// evaluate them before applying updates.
	for _, lhs := range stmt.Lhs {
		switch l := lhs.(type) {
		case *ast.IndexExpr:
			fl.evalExpr(l.Index)
		case *ast.SelectorExpr:
			fl.evalExpr(l.X)
		}
	}

	for i, lhs := range stmt.Lhs {
		var ids []token.Pos
		switch {
		case len(stmt.Rhs) == len(stmt.Lhs) && i < len(rhsIDs):
			ids = rhsIDs[i]
		case len(stmt.Rhs) == 1 && i == 0:
			// Single multi-return call; result index 0 is the file handle for
			// os.Open/OpenFile/Create.
			ids = rhsIDs[0]
		default:
			ids = nil
		}
		rhsExpr := fileCloseGuardRHSAt(stmt.Rhs, i)
		freshProducer := false
		if rhsExpr != nil {
			if call, ok := fileCloseGuardUnparen(rhsExpr).(*ast.CallExpr); ok {
				if _, isProd := fl.fileProducer(call); isProd {
					freshProducer = true
				}
			}
		}
		fl.bindLHS(lhs, ids, stmt.Tok, freshProducer, rhsExpr)
		if ident, ok := lhs.(*ast.Ident); ok {
			fl.bindClosureVar(ident.Name, rhsExpr)
		}
		if root := fileCloseGuardSlotKey(lhs); root != "" {
			if lit := fileCloseGuardCompositeLit(rhsExpr); lit != nil {
				fl.bindLiteralSlots(root, lit)
			}
		}
		if left, ok := lhs.(*ast.Ident); ok && stmt.Tok == token.DEFINE {
			if rhsExpr != nil {
				if t := fl.inferExprType(rhsExpr); t != "" {
					fl.types[left.Name] = t
				}
			}
		}
	}
}

// fileCloseGuardRHSAt returns the RHS expression corresponding to LHS index i.
func fileCloseGuardRHSAt(rhs []ast.Expr, i int) ast.Expr {
	if i < len(rhs) {
		return rhs[i]
	}
	if len(rhs) == 1 {
		return rhs[0]
	}
	return nil
}

// inferExprType best-effort infers a named value type from composite literals
// and address-of expressions, used to resolve method owner calls.
func (fl *fileCloseGuardFlow) inferExprType(expr ast.Expr) string {
	switch e := fileCloseGuardUnparen(expr).(type) {
	case *ast.CompositeLit:
		if t := fileCloseGuardTypeName(e.Type); t != "" {
			return t
		}
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return fileCloseGuardTypeName(e.X)
		}
	case *ast.CallExpr:
		// Constructors such as NewCleaner() are not resolvable without types;
		// leave unknown.
	}
	return ""
}

func (fl *fileCloseGuardFlow) bindLHS(lhs ast.Expr, ids []token.Pos, tok token.Token, freshProducer bool, rhsExpr ast.Expr) {
	switch left := lhs.(type) {
	case *ast.Ident:
		if left.Name == "_" {
			// A freshly produced handle discarded at its result position can
			// never be closed. A bare `_ = existingHandle` is just a read.
			if freshProducer {
				for _, id := range ids {
					fl.markDiscarded(id)
				}
			}
			return
		}
		if tok == token.DEFINE {
			fl.define(left.Name, ids)
			fl.markHostAlias(left.Name, rhsExpr)
		} else if fl.assign(left.Name, ids) {
			fl.markHostAlias(left.Name, rhsExpr)
		} else {
			// Unresolved bare name is a package global (or an outer symbol not
			// modeled); storing there transfers ownership.
			fl.storeGlobal(left.Name, ids)
		}
	case *ast.SelectorExpr, *ast.IndexExpr, *ast.StarExpr:
		fl.storeSlot(left, ids)
	default:
		// Unsupported LHS; nested calls were evaluated above.
	}
}

// markHostAlias records a local name as an escaping host when its initializer
// reads from a parameter, global or another escaping-host alias. Ordinary
// local variables (including local composite literals) stay non-escaping and
// clear any stale host mark from a previous assignment.
func (fl *fileCloseGuardFlow) markHostAlias(name string, expr ast.Expr) {
	if name == "" || name == "_" {
		return
	}
	root := fileCloseGuardExpressionRoot(expr)
	if root == "" || !fl.rootIsEscapingHost(root) {
		delete(fl.hostNames, name)
		delete(fl.hostDepth, name)
		return
	}
	fl.hostNames[name] = true
	if _, depth, found := fl.resolve(name); found {
		fl.hostDepth[name] = depth
	} else {
		fl.hostDepth[name] = len(fl.scopes) - 1
	}
}

// rootIsEscapingHost reports whether the root identifier resolves to a
// parameter/result, a host alias declared at its own scope depth, or a package
// global. A same-named local in an inner scope shadows all of these.
func (fl *fileCloseGuardFlow) rootIsEscapingHost(root string) bool {
	if _, depth, found := fl.resolve(root); found {
		// Only real parameters/receivers are external hosts. Named results
		// are covered by handleReturn, so storing into a result slot must not
		// itself mark the handle as escaped.
		if fl.paramNames[root] {
			if pd, ok := fl.paramDepth[root]; ok && depth == pd {
				return true
			}
		}
		if hd, ok := fl.hostDepth[root]; ok && depth == hd && fl.hostNames[root] {
			return true
		}
		return false
	}
	return fl.globalName(root)
}

func (fl *fileCloseGuardFlow) globalName(name string) bool {
	if fl.idx == nil || fl.idx.globals == nil {
		return false
	}
	return fl.idx.globals[fl.importPath][name]
}

// fileCloseGuardFuncLit unwraps parentheses to a function literal.
func fileCloseGuardFuncLit(expr ast.Expr) *ast.FuncLit {
	lit, ok := fileCloseGuardUnparen(expr).(*ast.FuncLit)
	if !ok {
		return nil
	}
	return lit
}

// bindClosureVar records the outer handles captured by a closure stored in a
// named variable, or clears a previous binding when reassigned.
func (fl *fileCloseGuardFlow) bindClosureVar(name string, rhs ast.Expr) {
	if name == "" || name == "_" {
		return
	}
	if lit := fileCloseGuardFuncLit(rhs); lit != nil {
		fl.closureVars[name] = append([]token.Pos(nil), fl.closureCaptures[lit.Pos()]...)
		return
	}
	delete(fl.closureVars, name)
}

func fileCloseGuardExpressionRoot(expr ast.Expr) string {
	switch e := fileCloseGuardUnparen(expr).(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return fileCloseGuardExpressionRoot(e.X)
	case *ast.IndexExpr:
		return fileCloseGuardExpressionRoot(e.X)
	case *ast.StarExpr:
		return fileCloseGuardExpressionRoot(e.X)
	default:
		return ""
	}
}

func (fl *fileCloseGuardFlow) storeGlobal(name string, ids []token.Pos) {
	fl.storeSlot(&ast.Ident{Name: name}, ids)
}

// storeSlot writes ids into a host slot and invalidates the previous contents
// of that slot and any descendant slots, preserving sibling slots.
func (fl *fileCloseGuardFlow) storeSlot(expr ast.Expr, ids []token.Pos) {
	key := fileCloseGuardSlotKey(expr)
	if key == "" {
		return
	}
	fl.writeSlot(key, ids)
}

// writeSlot updates an already-rendered slot key.
func (fl *fileCloseGuardFlow) writeSlot(key string, ids []token.Pos) {
	fl.invalidateSlot(key)
	if len(ids) > 0 {
		fl.slots[key] = fileCloseGuardUnionIDs(fl.slots[key], ids)
	}
	// Only slots rooted at an escaping host transfer ownership. A slot rooted
	// at an ordinary local variable keeps the handle local to the function.
	if fl.slotEscapes(key) {
		for _, id := range ids {
			fl.setSlotEscape(id)
		}
	}
}

// slotEscapes reports whether a slot path is rooted at a parameter, global or
// a local alias of such a host.
func (fl *fileCloseGuardFlow) slotEscapes(key string) bool {
	root := fileCloseGuardSlotRoot(key)
	if root == "" {
		return false
	}
	return fl.rootIsEscapingHost(root)
}

func fileCloseGuardSlotRoot(key string) string {
	key = strings.TrimPrefix(key, "*")
	if i := strings.IndexAny(key, ".["); i >= 0 {
		return key[:i]
	}
	return key
}

// invalidateSlot removes old contents of key and its descendant slots. The old
// allocation records are retained so an orphaned handle can still be reported.
func (fl *fileCloseGuardFlow) invalidateSlot(key string) {
	for oldKey, oldIDs := range fl.slots {
		if oldKey != key && !strings.HasPrefix(oldKey, key+".") && !strings.HasPrefix(oldKey, key+"[") {
			continue
		}
		delete(fl.slots, oldKey)
		for _, id := range oldIDs {
			fl.refreshSlotEscape(id)
		}
	}
}

func (fl *fileCloseGuardFlow) setSlotEscape(id token.Pos) {
	if a := fl.allocs[id]; a != nil {
		a.escaped = true
	}
}

func (fl *fileCloseGuardFlow) refreshSlotEscape(id token.Pos) {
	a := fl.allocs[id]
	if a == nil || a.transferred {
		return
	}
	for key, ids := range fl.slots {
		if !fl.slotEscapes(key) {
			continue
		}
		for _, other := range ids {
			if other == id {
				a.escaped = true
				return
			}
		}
	}
	a.escaped = false
}

// fileCloseGuardSlotKey renders a host-slot expression as a canonical path.
func fileCloseGuardSlotKey(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		base := fileCloseGuardSlotKey(e.X)
		if base == "" {
			return ""
		}
		return base + "." + e.Sel.Name
	case *ast.IndexExpr:
		base := fileCloseGuardSlotKey(e.X)
		if base == "" {
			return ""
		}
		return base + "[" + fileCloseGuardExprKey(e.Index) + "]"
	case *ast.StarExpr:
		return "*" + fileCloseGuardSlotKey(e.X)
	case *ast.ParenExpr:
		return fileCloseGuardSlotKey(e.X)
	default:
		return ""
	}
}

func fileCloseGuardExprKey(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.BasicLit:
		return e.Value
	case *ast.Ident:
		return e.Name
	case *ast.ParenExpr:
		return fileCloseGuardExprKey(e.X)
	default:
		return fmt.Sprintf("%p", expr)
	}
}

// fileCloseGuardValueAt returns the initializer corresponding to a declared
// name index. A single multi-return value covers every name.
func fileCloseGuardValueAt(values []ast.Expr, i int) ast.Expr {
	if i < len(values) {
		return values[i]
	}
	if len(values) == 1 {
		return values[0]
	}
	return nil
}

// fileCloseGuardCompositeLit unwraps parentheses and the address-of operator
// to reach a composite literal (for example &Store{f: fh}).
func fileCloseGuardCompositeLit(expr ast.Expr) *ast.CompositeLit {
	switch e := fileCloseGuardUnparen(expr).(type) {
	case *ast.CompositeLit:
		return e
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			if lit, ok := fileCloseGuardUnparen(e.X).(*ast.CompositeLit); ok {
				return lit
			}
		}
	}
	return nil
}

// bindLiteralSlots records element ids of a composite literal under the slot
// paths rooted at its destination name, for example s.f for &Store{f: f}.
// It does not mark the literal itself as escaped; the root host classification
// decides whether the slots escape.
func (fl *fileCloseGuardFlow) bindLiteralSlots(prefix string, lit *ast.CompositeLit) {
	if prefix == "" || lit == nil {
		return
	}
	for i, elt := range lit.Elts {
		switch v := elt.(type) {
		case *ast.KeyValueExpr:
			fl.bindLiteralValue(fl.literalKeyPath(prefix, v.Key, i), v.Value)
		default:
			fl.bindLiteralValue(fmt.Sprintf("%s[%d]", prefix, i), elt)
		}
	}
}

func (fl *fileCloseGuardFlow) bindLiteralValue(key string, value ast.Expr) {
	if lit := fileCloseGuardCompositeLit(value); lit != nil {
		fl.bindLiteralSlots(key, lit)
		return
	}
	ids := fl.evalExpr(value)
	if len(ids) > 0 {
		fl.writeSlot(key, ids)
	}
}

// literalKeyPath renders a struct field as a selector suffix and a map key as
// an index suffix, matching fileCloseGuardSlotKey output.
func (fl *fileCloseGuardFlow) literalKeyPath(prefix string, key ast.Expr, index int) string {
	switch k := key.(type) {
	case *ast.Ident:
		return prefix + "." + k.Name
	default:
		return prefix + "[" + fileCloseGuardExprKey(key) + "]"
	}
}

func (fl *fileCloseGuardFlow) handleDecl(decl ast.Decl) {
	gen, ok := decl.(*ast.GenDecl)
	if !ok || gen.Tok != token.VAR {
		return
	}
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		rhsIDs := make([][]token.Pos, len(vs.Values))
		for i, value := range vs.Values {
			rhsIDs[i] = fl.evalExpr(value)
		}
		producerErrName := ""
		if len(vs.Values) == 1 && len(vs.Names) >= 2 {
			if call, ok := fileCloseGuardUnparen(vs.Values[0]).(*ast.CallExpr); ok {
				if _, isProducer := fl.fileProducer(call); isProducer && len(rhsIDs[0]) > 0 {
					if errName := vs.Names[1].Name; errName != "_" {
						fl.fileErr[errName] = rhsIDs[0][0]
						producerErrName = errName
					}
				}
			}
		}
		for _, name := range vs.Names {
			// A var declaration that reuses a paired error name without a
			// producer call breaks the old pairing.
			if name.Name != producerErrName {
				if _, paired := fl.fileErr[name.Name]; paired {
					delete(fl.fileErr, name.Name)
				}
			}
		}
		for i, name := range vs.Names {
			var ids []token.Pos
			switch {
			case len(vs.Values) == len(vs.Names) && i < len(rhsIDs):
				ids = rhsIDs[i]
			case len(vs.Values) == 1 && i == 0:
				ids = rhsIDs[0]
			}
			// Register every declared name (even without an initializer) so
			// later `f, err = os.Open(...)` assignments resolve locally instead
			// of being mistaken for a global store.
			fl.define(name.Name, ids)
			fl.markHostAlias(name.Name, fileCloseGuardValueAt(vs.Values, i))
			fl.bindClosureVar(name.Name, fileCloseGuardValueAt(vs.Values, i))
			if root := name.Name; root != "" && root != "_" {
				if lit := fileCloseGuardCompositeLit(fileCloseGuardValueAt(vs.Values, i)); lit != nil {
					fl.bindLiteralSlots(root, lit)
				}
			}
			if vs.Type != nil {
				fl.types[name.Name] = fileCloseGuardTypeName(vs.Type)
			} else if i < len(vs.Values) {
				if t := fl.inferExprType(vs.Values[i]); t != "" {
					fl.types[name.Name] = t
				}
			}
		}
	}
}

// ---- returns / defer / go --------------------------------------------------

func (fl *fileCloseGuardFlow) handleReturn(stmt *ast.ReturnStmt) {
	if len(stmt.Results) == 0 {
		// Bare return: named result variables carry any file handle.
		for name := range fl.namedResults {
			if ids, _, ok := fl.resolve(name); ok {
				ids = fl.returnedContainerIDs(&ast.Ident{Name: name}, ids)
				for _, id := range ids {
					fl.markTransferred(id)
				}
			}
		}
	}
	for _, result := range stmt.Results {
		if lit, ok := fileCloseGuardUnparen(result).(*ast.FuncLit); ok {
			// A returned closure owns every outer handle it captures.
			fl.scanFuncLit(lit, false, true, nil)
			continue
		}
		ids := fl.evalExpr(result)
		ids = fl.returnedContainerIDs(result, ids)
		if ident, ok := fileCloseGuardUnparen(result).(*ast.Ident); ok {
			for _, id := range fl.closureVars[ident.Name] {
				ids = fileCloseGuardUnionIDs(ids, []token.Pos{id})
			}
		}
		for _, id := range ids {
			fl.markTransferred(id)
		}
	}
	fl.reportOpen("is not closed on this return path")
}

// returnedContainerIDs adds file ids stored in slots rooted at a returned
// container variable, for example returning a local struct after fields were
// assigned. Selector/index results already read their exact slot, so they do
// not pull in sibling fields.
func (fl *fileCloseGuardFlow) returnedContainerIDs(expr ast.Expr, ids []token.Pos) []token.Pos {
	ident, ok := fileCloseGuardUnparen(expr).(*ast.Ident)
	if !ok || ident.Name == "_" {
		return ids
	}
	for key, slotIDs := range fl.slots {
		if fileCloseGuardSlotRoot(key) != ident.Name {
			continue
		}
		ids = fileCloseGuardUnionIDs(ids, slotIDs)
	}
	return ids
}

func (fl *fileCloseGuardFlow) handleDefer(stmt *ast.DeferStmt) {
	if stmt.Call == nil {
		return
	}
	if lit, ok := fileCloseGuardUnparen(stmt.Call.Fun).(*ast.FuncLit); ok {
		for _, arg := range stmt.Call.Args {
			fl.evalExpr(arg)
		}
		// The deferred literal runs when the enclosing function returns, so
		// its captured Close is a real close of the outer handle.
		fl.scanFuncLit(lit, true, false, stmt.Call.Args)
		return
	}
	// defer f.Close() / defer closeFile(f): process like a normal call so both
	// direct Close and owner transfers are recognized.
	fl.evalCall(stmt.Call)
}

func (fl *fileCloseGuardFlow) handleGo(stmt *ast.GoStmt) {
	if lit, ok := fileCloseGuardUnparen(stmt.Call.Fun).(*ast.FuncLit); ok {
		for _, arg := range stmt.Call.Args {
			fl.evalExpr(arg)
		}
		// A goroutine is not guaranteed to close the handle before the
		// enclosing function returns, so do not propagate its close to the
		// outer allocation. The literal is still analyzed for its own leaks.
		fl.scanFuncLit(lit, false, false, stmt.Call.Args)
		return
	}
	fl.evalCall(stmt.Call)
}

// ---- expressions and calls -------------------------------------------------

// evalExpr returns the primary file allocation ids represented by expr. It
// also registers producer allocations and applies close/ownership effects.
func (fl *fileCloseGuardFlow) evalExpr(expr ast.Expr) []token.Pos {
	if expr == nil {
		return nil
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return fl.evalExpr(e.X)
	case *ast.Ident:
		ids, _, _ := fl.resolve(e.Name)
		return ids
	case *ast.SelectorExpr:
		fl.evalExpr(e.X)
		key := fileCloseGuardSlotKey(e)
		if key != "" {
			return append([]token.Pos(nil), fl.slots[key]...)
		}
		return nil
	case *ast.IndexExpr:
		fl.evalExpr(e.X)
		fl.evalExpr(e.Index)
		key := fileCloseGuardSlotKey(e)
		if key != "" {
			return append([]token.Pos(nil), fl.slots[key]...)
		}
		return nil
	case *ast.StarExpr:
		fl.evalExpr(e.X)
		key := fileCloseGuardSlotKey(e)
		if key != "" {
			return append([]token.Pos(nil), fl.slots[key]...)
		}
		return nil
	case *ast.CallExpr:
		return fl.evalCall(e)
	case *ast.CompositeLit:
		// A literal alone is a local value: its elements must not be marked
		// escaped merely by being stored in it. Return the contained ids so a
		// return/transfer sinks them; assignment binding creates rooted slots.
		var ids []token.Pos
		for _, elt := range e.Elts {
			switch v := elt.(type) {
			case *ast.KeyValueExpr:
				// Keys may contain nested producer calls; scan them.
				fl.evalExpr(v.Key)
				ids = append(ids, fl.evalExpr(v.Value)...)
			default:
				ids = append(ids, fl.evalExpr(elt)...)
			}
		}
		return ids
	case *ast.KeyValueExpr:
		fl.evalExpr(e.Key)
		return fl.evalExpr(e.Value)
	case *ast.FuncLit:
		// A literal merely reached as a value is not known to execute; do not
		// let its body close an outer handle. It does not escape on its own
		// unless a return statement marks it.
		fl.scanFuncLit(e, false, false, nil)
		return nil
	case *ast.UnaryExpr:
		return fl.evalExpr(e.X)
	case *ast.BinaryExpr:
		fl.evalExpr(e.X)
		fl.evalExpr(e.Y)
		return nil
	case *ast.TypeAssertExpr:
		fl.evalExpr(e.X)
		return nil
	case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.StructType, *ast.InterfaceType, *ast.FuncType:
		return nil
	default:
		// Fall back to walking children so nested producer calls are seen.
		var ids []token.Pos
		ast.Inspect(e, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				ids = append(ids, fl.evalCall(call)...)
			}
			return true
		})
		return ids
	}
}

// evalCall evaluates a call, returning the primary file ids (for a producer).
func (fl *fileCloseGuardFlow) evalCall(call *ast.CallExpr) []token.Pos {
	if call == nil {
		return nil
	}
	// Immediately invoked function literal: the body runs now, so its close
	// effect on a captured outer handle is valid.
	if lit, ok := fileCloseGuardUnparen(call.Fun).(*ast.FuncLit); ok {
		fl.scanFuncLit(lit, true, false, call.Args)
		return nil
	}
	// Producer: os.Open / os.OpenFile / os.Create (and dot-imported names).
	if producer, ok := fl.fileProducer(call); ok {
		id := call.Pos()
		if _, exists := fl.allocs[id]; !exists {
			fl.allocs[id] = &fileCloseGuardAlloc{
				id: id, line: fl.fset.Position(id).Line, producer: producer,
			}
		}
		return []token.Pos{id}
	}

	// Direct method close: f.Close(), including wrapper.Close() that owns the
	// file held in one of the receiver's slots.
	if sel, ok := fileCloseGuardUnparen(call.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "Close" {
		ids := fl.closeReceiverIDs(sel.X)
		for _, id := range ids {
			if a := fl.allocs[id]; a != nil {
				a.closed = true
			}
		}
		for _, arg := range call.Args {
			fl.evalExpr(arg)
		}
		return nil
	}

	// Ownership-taking function? Only the parameter positions the callee
	// visibly closes are transferred; other arguments are merely read.
	if sig, ok := fl.ownerSignature(call); ok {
		if sel, ok := fileCloseGuardUnparen(call.Fun).(*ast.SelectorExpr); ok {
			fl.evalExpr(sel.X)
			prefix := fileCloseGuardSlotKey(sel.X)
			if sig.receiver {
				// A direct recv.Close() conventionally disposes every file the
				// receiver owns.
				for _, id := range fl.closeReceiverIDs(sel.X) {
					if a := fl.allocs[id]; a != nil {
						a.closed = true
					}
				}
			}
			// Field-specific closes only cover the named slots (and descendants).
			for field := range sig.recvFields {
				key := prefix + "." + field
				for slotKey, slotIDs := range fl.slots {
					if slotKey != key && !strings.HasPrefix(slotKey, key+".") && !strings.HasPrefix(slotKey, key+"[") {
						continue
					}
					for _, id := range slotIDs {
						if a := fl.allocs[id]; a != nil {
							a.closed = true
						}
					}
				}
			}
		}
		for i, arg := range call.Args {
			ids := fl.evalExpr(arg)
			if sig.takesArg(i) {
				for _, id := range ids {
					if a := fl.allocs[id]; a != nil {
						a.transferred = true
					}
				}
			}
		}
		return nil
	}

	// Any other call (io.ReadAll, bufio.NewScanner, fmt.Fprint*, ...) does not
	// take ownership: evaluate arguments so nested producers are registered
	// but do not mark them escaped.
	fl.evalExpr(call.Fun)
	for _, arg := range call.Args {
		fl.evalExpr(arg)
	}
	return nil
}

// closeReceiverIDs returns the file ids reachable from a Close receiver: the
// receiver binding itself plus every file stored under a slot rooted at it
// (for example store.Close() closing store.f).
func (fl *fileCloseGuardFlow) closeReceiverIDs(expr ast.Expr) []token.Pos {
	ids := fl.evalExpr(expr)
	base := fileCloseGuardSlotKey(expr)
	if base != "" {
		for key, slotIDs := range fl.slots {
			if key == base || strings.HasPrefix(key, base+".") || strings.HasPrefix(key, base+"[") {
				ids = fileCloseGuardUnionIDs(ids, slotIDs)
			}
		}
	}
	return ids
}

// fileProducer identifies os.Open/OpenFile/Create with the file's os import
// aliases (default, custom alias or dot import), respecting local shadowing.
func (fl *fileCloseGuardFlow) fileProducer(call *ast.CallExpr) (string, bool) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		ident, ok := fun.X.(*ast.Ident)
		if !ok || !fl.osAliases[ident.Name] {
			return "", false
		}
		if _, _, shadowed := fl.resolve(ident.Name); shadowed {
			return "", false
		}
		switch fun.Sel.Name {
		case "Open", "OpenFile", "Create":
			return "os." + fun.Sel.Name, true
		}
	case *ast.Ident:
		if !fl.dotOS {
			return "", false
		}
		if _, _, shadowed := fl.resolve(fun.Name); shadowed {
			return "", false
		}
		switch fun.Name {
		case "Open", "OpenFile", "Create":
			return fun.Name, true
		}
	}
	return "", false
}

// fileCloseGuardNonOwningStdlib lists stdlib helpers that consume a file
// (or reader/writer) without closing it. They must never be treated as
// ownership transfer.
var fileCloseGuardNonOwningStdlib = map[string]bool{
	"io.ReadAll": true, "io.Copy": true, "io.CopyBuffer": true,
	"io.ReadFull": true, "io.WriteString": true,
	"bufio.NewScanner": true, "bufio.NewReader": true, "bufio.NewReaderSize": true,
	"bufio.NewWriter": true, "bufio.NewWriterSize": true,
	"json.NewDecoder": true, "json.NewEncoder": true,
	"xml.NewDecoder": true, "csv.NewReader": true,
	"fmt.Fprint": true, "fmt.Fprintf": true, "fmt.Fprintln": true,
	"fmt.Fscan": true, "fmt.Fscanf": true, "fmt.Fscanln": true,
	"os.Stat": true, "os.Fstat": true, "os.ReadFile": true,
}

// ownerSignature reports the parameter positions of a callee that takes
// ownership of a file handle. Known non-owning stdlib calls are excluded.
func (fl *fileCloseGuardFlow) ownerSignature(call *ast.CallExpr) (fileCloseGuardOwnerSig, bool) {
	fun := fileCloseGuardUnparen(call.Fun)
	none := fileCloseGuardOwnerSig{}
	if fl.idx == nil {
		return none, false
	}
	switch f := fun.(type) {
	case *ast.Ident:
		// A name bound to a local variable is a function value, not an indexed
		// package/owner function.
		if _, _, local := fl.resolve(f.Name); local {
			return none, false
		}
		if fileCloseGuardBareNameIsNonOwning(f.Name) {
			return none, false
		}
		if sig, ok := fl.idx.owners[fl.importPath][f.Name]; ok {
			return sig, true
		}
		// Dot-imported package owner.
		if fl.importAliases["."] != "" {
			if sig, ok := fl.idx.owners[fl.importAliases["."]][f.Name]; ok {
				return sig, true
			}
		}
	case *ast.SelectorExpr:
		pkg, ok := f.X.(*ast.Ident)
		if !ok {
			return none, false
		}
		// Method call on a value of known type.
		if typ, known := fl.types[pkg.Name]; known && typ != "" && fl.idx != nil {
			if sig, ok := fl.idx.methods[fl.importPath][typ][f.Sel.Name]; ok {
				return sig, true
			}
			for importPath, byType := range fl.idx.methods {
				if byType[typ] == nil || !fl.packageImports(importPath) {
					continue
				}
				if sig, ok := byType[typ][f.Sel.Name]; ok {
					return sig, true
				}
			}
		}
		importPath := fl.importPathForAlias(pkg.Name)
		if importPath == "" {
			return none, false
		}
		if fileCloseGuardNonOwningStdlib[importPath+"."+f.Sel.Name] {
			return none, false
		}
		if sig, ok := fl.idx.owners[importPath][f.Sel.Name]; ok {
			return sig, true
		}
	}
	return none, false
}

func fileCloseGuardBareNameIsNonOwning(name string) bool {
	for qualified := range fileCloseGuardNonOwningStdlib {
		if strings.HasSuffix(qualified, "."+name) {
			return true
		}
	}
	return false
}

// importPathForAlias resolves a package alias used in the current file.
func (fl *fileCloseGuardFlow) importPathForAlias(alias string) string {
	if fl.importAliases == nil {
		return ""
	}
	return fl.importAliases[alias]
}

func (fl *fileCloseGuardFlow) packageImports(importPath string) bool {
	for _, path := range fl.importAliases {
		if path == importPath {
			return true
		}
	}
	return false
}

// ---- closures --------------------------------------------------------------

// scanFuncLit analyzes a function literal. When executed is true (deferred
// closure or immediately invoked), close/transfer effects on captured outer
// allocations are propagated. When escapes is true the literal itself is
// returned and owns any captured outer handles, so those handles transfer to
// the caller. A literal merely stored/passed is analyzed for its own leaks but
// cannot close an outer handle on the caller's path.
func (fl *fileCloseGuardFlow) scanFuncLit(lit *ast.FuncLit, executed, escapes bool, args []ast.Expr) {
	if lit == nil || lit.Body == nil || lit.Type == nil {
		return
	}
	parentAllocs := fl.cloneAllocs()
	closureDepth := len(fl.scopes)

	child := fileCloseGuardNewFlow(fl.fset, fl.relPath, fl.idx, fl.osAliases, fl.dotOS, fl.ioAliases, fl.importAliases)
	child.importPath = fl.importPath
	child.scopes = fl.cloneScopes()
	child.slots = fl.cloneSlots()
	child.allocs = fl.cloneAllocs()
	child.types = fileCloseGuardCloneStringMap(fl.types)
	child.paramNames = fileCloseGuardCloneStringBoolMap(fl.paramNames)
	child.paramDepth = fileCloseGuardCloneIntMap(fl.paramDepth)
	child.hostNames = fileCloseGuardCloneStringBoolMap(fl.hostNames)
	child.hostDepth = fileCloseGuardCloneIntMap(fl.hostDepth)
	child.closureVars = fileCloseGuardCloneIDMap(fl.closureVars)
	child.nextSynth = fl.nextSynth
	// Bindings in scopes below closureDepth belong to the enclosing function;
	// resolve() only records names found there, so a closure that does not
	// reference an outer handle cannot bleach it.
	child.captureDepth = closureDepth
	child.outerIDs = make(map[token.Pos]bool, len(parentAllocs))
	for id := range parentAllocs {
		child.outerIDs[id] = true
	}
	child.pushScope()

	if lit.Type.Params != nil {
		for _, field := range lit.Type.Params.List {
			for _, name := range field.Names {
				child.registerFileParam(name.Name, field.Type, false)
			}
		}
	}
	if lit.Type.Results != nil {
		for _, field := range lit.Type.Results.List {
			for _, name := range field.Names {
				child.registerFileParam(name.Name, field.Type, true)
			}
		}
	}
	child.bindLiteralArgs(lit.Type.Params, args)
	child.walkBlock(lit.Body)
	child.popScope()
	child.finalizeClosure(parentAllocs)

	// Findings produced entirely inside the literal are always real.
	fl.findings = append(fl.findings, child.findings...)

	// A nested literal created inside this one (for example
	// once.Do(func(){ f.Close() })) is part of this closure's own captures.
	// Propagate its real outer references so an outer returned closure is not
	// treated as unrelated to the handles its nested closure reaches.
	if fl.captureDepth >= 0 {
		if fl.captured == nil {
			fl.captured = map[token.Pos]bool{}
		}
		if fl.capturedName == nil {
			fl.capturedName = map[string]bool{}
		}
		for id := range child.captured {
			fl.captured[id] = true
		}
		for name := range child.capturedName {
			fl.capturedName[name] = true
		}
	}

	captured := fl.closureCapturedIDs(child)
	fl.closureCaptures[lit.Pos()] = captured
	if escapes {
		// The returned closure owns exactly the outer handles its body actually
		// references; an unrelated `return func() {}` must not release them.
		for _, id := range captured {
			if pa := fl.allocs[id]; pa != nil {
				pa.transferred = true
			}
		}
	}
	if !executed {
		return
	}
	// Propagate close/transfer effects on captured outer allocations. Only
	// ids owned at a scope depth below closureDepth are outer captures; a
	// closure-local parameter shares no id with the parent.
	for _, id := range captured {
		ca := child.allocs[id]
		pa := fl.allocs[id]
		if ca == nil || pa == nil {
			continue
		}
		if ca.closed {
			pa.closed = true
		}
		if ca.transferred {
			pa.transferred = true
		}
		if ca.escaped {
			pa.escaped = true
		}
	}
}

// closureCapturedIDs returns the outer allocation ids the literal body actually
// references, including file ids reachable through a captured host slot. Names
// shadowed by a closure-local declaration are not captured.
func (fl *fileCloseGuardFlow) closureCapturedIDs(child *fileCloseGuardFlow) []token.Pos {
	seen := map[token.Pos]bool{}
	var ids []token.Pos
	add := func(id token.Pos) {
		if id != token.NoPos && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for id := range child.captured {
		add(id)
	}
	for key, slotIDs := range child.slots {
		root := fileCloseGuardSlotRoot(key)
		if root == "" || !child.capturedName[root] {
			continue
		}
		for _, id := range slotIDs {
			add(id)
		}
	}
	return ids
}

func (fl *fileCloseGuardFlow) bindLiteralArgs(params *ast.FieldList, args []ast.Expr) {
	if params == nil || len(args) == 0 {
		return
	}
	names := fileCloseGuardParamNames(params)
	for i, arg := range args {
		if i >= len(names) {
			break
		}
		ids := fl.evalExpr(arg)
		fl.assign(names[i], ids)
	}
}

func fileCloseGuardParamNames(params *ast.FieldList) []string {
	var names []string
	for _, field := range params.List {
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	return names
}

func fileCloseGuardCloneStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// finalizeClosure reports allocations created inside the literal that remain
// open. Outer (captured) allocations are reported by the parent based on the
// propagated effect, so they are skipped here.
func (fl *fileCloseGuardFlow) finalizeClosure(parent map[token.Pos]*fileCloseGuardAlloc) {
	for id, a := range fl.allocs {
		if a.external || fl.reported[id] {
			continue
		}
		if _, outer := parent[id]; outer {
			continue
		}
		if a.closed || a.transferred || a.escaped {
			continue
		}
		a.reported = true
		fl.addFinding(a, "opened inside a function literal and not closed")
	}
}

// ---- finalize / findings ---------------------------------------------------

func (fl *fileCloseGuardFlow) markDiscarded(id token.Pos) {
	a := fl.allocs[id]
	if a == nil || a.external || a.closed || a.transferred || a.escaped {
		return
	}
	a.reported = true
	fl.addFinding(a, "result is discarded with the blank identifier and cannot be closed")
}

func (fl *fileCloseGuardFlow) markTransferred(id token.Pos) {
	if a := fl.allocs[id]; a != nil {
		a.transferred = true
	}
}

func (fl *fileCloseGuardFlow) reportOpen(reason string) {
	for id, a := range fl.allocs {
		if a.external || a.reported || fl.reported[id] || fl.suppressed[id] || fl.outerIDs[id] {
			continue
		}
		// An orphaned allocation is leaked on at least one path regardless of
		// the joined alias's later close/transfer.
		if a.orphaned {
			a.reported = true
			fl.addFinding(a, reason)
			continue
		}
		if a.closed || a.transferred || a.escaped {
			continue
		}
		a.reported = true
		fl.addFinding(a, reason)
	}
}

func (fl *fileCloseGuardFlow) finalizeRoot() {
	fl.reportOpen("is not closed before the function returns")
}

func (fl *fileCloseGuardFlow) addFinding(a *fileCloseGuardAlloc, reason string) {
	if fl.reported[a.id] {
		return
	}
	fl.reported[a.id] = true
	line := a.line
	if line == 0 {
		line = fl.fset.Position(a.id).Line
	}
	fl.findings = append(fl.findings, FileCloseGuardFinding{
		File:    fl.relPath,
		Line:    line,
		Kind:    FileCloseGuardKindUnclosedFile,
		Detail:  fmt.Sprintf("%s file handle (opened at line %d) %s", a.producer, line, reason),
		allocID: a.id,
	})
}

func fileCloseGuardUnparen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}
