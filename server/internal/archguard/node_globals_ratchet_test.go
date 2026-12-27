package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// node_globals.txt locks what the node root still owns, and the two catch-all packages code left it for:
//   - state_fields counts the fields that hold shared state in every struct of internal/node's own files, wherever the
//     struct is declared (top level, nested, in a function): maps, slices, sync.Mutex, sync.RWMutex and sync.Map, also
//     behind a pointer, in an array or under a type the root names. An embedded field counts once and each name in a
//     multi-name field counts separately. Wrapping a Node field in another root struct therefore changes nothing;
//     moving the state to the package that owns it does. A type another package names is not looked into.
//   - mutable_globals counts non-test top-level var names in every .go file directly in
//     internal/node. Constants do not count. A var with one name and one initializer is treated
//     as read-only only for regexp.MustCompile, errors.New and sync.Pool values; a sync.Pool
//     declared without an initializer is also excluded. Every other package var counts,
//     including function values and maps, because Go does not enforce that they stay read-only.
//   - nodekit_files and runtimeextras_files count the non-test .go files under each package, its subpackages included:
//     neither is a domain, so a root file that moves there has not found its owner.
//
// Build tags are deliberately ignored: the AST counter sees every root source file, so adding
// an OS-specific declaration cannot hide growth behind a build constraint.
var nodeGlobalsKeys = []string{"state_fields", "mutable_globals", "nodekit_files", "runtimeextras_files"}

const nodeGlobalsBaseline = "node_globals.txt"

// nodeCatchAlls are the packages under internal/node that hold no domain, each with a <name>_files line.
var nodeCatchAlls = []string{"nodekit", "runtimeextras"}

// countNodeGlobals counts the root's files and the files of its subpackages (readHostWidthFiles); fields are the
// state fields behind the count, "<declaration>.<field>", for a message to name the ones a change added.
func countNodeGlobals(root, sub map[string][]byte) (counts map[string]int, fields, problems []string) {
	counts, problems = countPackageRootGlobals(root, "", "", "mutable_globals")
	fields, fieldProblems := stateFields(root)
	problems = append(problems, fieldProblems...)
	counts["state_fields"] = len(fields)
	for _, pkg := range nodeCatchAlls {
		counts[pkg+"_files"] = 0
		for name := range sub {
			if strings.HasPrefix(name, pkg+"/") {
				counts[pkg+"_files"]++
			}
		}
	}
	return counts, fields, problems
}

// stateFields are the struct fields in files' non-test sources that hold shared state, sorted.
func stateFields(files map[string][]byte) (fields, problems []string) {
	var parsed []*ast.File
	types := map[string][]ast.Expr{} // each top-level type's definitions, one per build variant
	for name, src := range files {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		parsed = append(parsed, f)
		for _, decl := range f.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.TYPE {
				for _, spec := range gen.Specs {
					ts := spec.(*ast.TypeSpec)
					types[ts.Name.Name] = append(types[ts.Name.Name], ts.Type)
				}
			}
		}
	}
	// A type named over another named type needs that one resolved first, so go round until nothing changes.
	named := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for name, defs := range types {
			if !named[name] && slices.ContainsFunc(defs, func(e ast.Expr) bool { return holdsState(e, named) }) {
				named[name], changed = true, true
			}
		}
	}
	for _, f := range parsed {
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				fields = append(fields, stateFieldsIn(fn, fn.Name.Name, named)...)
				continue
			}
			for _, spec := range decl.(*ast.GenDecl).Specs {
				owner := ""
				switch s := spec.(type) {
				case *ast.TypeSpec:
					owner = s.Name.Name
				case *ast.ValueSpec:
					owner = s.Names[0].Name
				}
				fields = append(fields, stateFieldsIn(spec, owner, named)...)
			}
		}
	}
	slices.Sort(fields)
	return fields, problems
}

func stateFieldsIn(n ast.Node, owner string, named map[string]bool) []string {
	var fields []string
	ast.Inspect(n, func(n ast.Node) bool {
		st, ok := n.(*ast.StructType)
		if !ok {
			return true
		}
		for _, field := range st.Fields.List {
			if !holdsState(field.Type, named) {
				continue
			}
			if len(field.Names) == 0 {
				fields = append(fields, owner+"."+hostWidthTypeName(field.Type))
			}
			for _, name := range field.Names {
				fields = append(fields, owner+"."+name.Name)
			}
		}
		return true
	})
	return fields
}

// holdsState says whether a field of type e is one state_fields counts; named are the root's own types that are.
func holdsState(e ast.Expr, named map[string]bool) bool {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return holdsState(x.X, named)
	case *ast.StarExpr:
		return holdsState(x.X, named)
	case *ast.MapType:
		return true
	case *ast.ArrayType:
		return x.Len == nil || holdsState(x.Elt, named)
	case *ast.Ident:
		return named[x.Name]
	case *ast.SelectorExpr:
		pkg, ok := x.X.(*ast.Ident)
		return ok && pkg.Name == "sync" && slices.Contains([]string{"Mutex", "RWMutex", "Map"}, x.Sel.Name)
	}
	return false
}

// countPackageRootGlobals is the shared AST rule for the node and assistant/hub root ratchets: fields of the
// one top-level structType declaration (skipped when structType is "") and mutable non-test package vars.
// Build tags are deliberately ignored.
func countPackageRootGlobals(files map[string][]byte, structType, fieldsKey, globalsKey string) (map[string]int, []string) {
	counts := map[string]int{}
	var problems []string
	structs := 0
	for name, src := range files {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			switch gen.Tok {
			case token.TYPE:
				for _, spec := range gen.Specs {
					typeSpec := spec.(*ast.TypeSpec)
					if structType == "" || typeSpec.Name.Name != structType {
						continue
					}
					if st, ok := typeSpec.Type.(*ast.StructType); ok {
						structs++
						counts[fieldsKey] += countStructFieldNames(st)
					}
				}
			case token.VAR:
				for _, spec := range gen.Specs {
					counts[globalsKey] += countMutablePackageGlobal(spec.(*ast.ValueSpec))
				}
			}
		}
	}
	if structType != "" && structs != 1 {
		problems = append(problems, fmt.Sprintf("found %d top-level %s struct declarations, want exactly one", structs, structType))
	}
	return counts, problems
}

func countStructFieldNames(st *ast.StructType) int {
	total := 0
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			total++
			continue
		}
		total += len(field.Names)
	}
	return total
}

func countMutablePackageGlobal(spec *ast.ValueSpec) int {
	if len(spec.Names) == 1 && spec.Names[0].Name == "_" {
		return 0
	}
	if isReadOnlyPackageGlobal(spec) {
		return 0
	}
	total := 0
	for _, name := range spec.Names {
		if name.Name != "_" {
			total++
		}
	}
	return total
}

func isReadOnlyPackageGlobal(spec *ast.ValueSpec) bool {
	if len(spec.Names) != 1 {
		return false
	}
	if len(spec.Values) == 0 && isSyncPoolType(spec.Type) {
		return true
	}
	if len(spec.Values) != 1 {
		return false
	}
	switch value := spec.Values[0].(type) {
	case *ast.CallExpr:
		selector, ok := value.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := selector.X.(*ast.Ident)
		if !ok {
			return false
		}
		return pkg.Name == "regexp" && selector.Sel.Name == "MustCompile" ||
			pkg.Name == "errors" && selector.Sel.Name == "New"
	case *ast.CompositeLit:
		return isSyncPoolType(value.Type)
	case *ast.UnaryExpr:
		if value.Op != token.AND {
			return false
		}
		lit, ok := value.X.(*ast.CompositeLit)
		return ok && isSyncPoolType(lit.Type)
	}
	return false
}

func isSyncPoolType(expr ast.Expr) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == "sync" && selector.Sel.Name == "Pool"
}

// nodeGlobalsProblems holds counts to the baseline, and with a merge base to its counts and its baseline too. A key the
// merge base's baseline lacks is one the change adds; its count there still holds it.
func nodeGlobalsProblems(counts, limits, baseCounts, baseLimits map[string]int) []string {
	var problems []string
	for _, key := range nodeGlobalsKeys {
		if limit := limits[key]; counts[key] > limit {
			problems = append(problems, fmt.Sprintf("%s is %d, above its baseline %d", key, counts[key], limit))
		}
		if baseCounts != nil && counts[key] > baseCounts[key] {
			problems = append(problems, fmt.Sprintf("%s rose from %d at the merge base to %d", key, baseCounts[key], counts[key]))
		}
		if was, ok := baseLimits[key]; ok && limits[key] > was {
			problems = append(problems, fmt.Sprintf("%s baseline rose from %d to %d", key, was, limits[key]))
		}
	}
	return problems
}

func TestNodeGlobalsOnlyShrinks(t *testing.T) {
	dir := filepath.Join(serverDir, "internal", "node")
	files, sub := readRootGoFiles(t, dir), readHostWidthFiles(t, dir)
	counts, fields, problems := countNodeGlobals(files, sub)
	if len(problems) != 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	limits, problems := parseRootBaseline(nodeGlobalsBaseline, readTestdata(t, nodeGlobalsBaseline), nodeGlobalsKeys)
	if len(problems) != 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	if os.Getenv("NODE_GLOBALS_UPDATE") != "" {
		text := lowerRootCounts(readTestdata(t, nodeGlobalsBaseline), counts)
		if err := os.WriteFile(filepath.Join("testdata", nodeGlobalsBaseline), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		limits, problems = parseRootBaseline(nodeGlobalsBaseline, text, nodeGlobalsKeys)
		if len(problems) != 0 {
			t.Fatal(strings.Join(problems, "; "))
		}
	}
	var baseCounts, baseLimits map[string]int
	if mergeBase := domainMergeBase(t); mergeBase != "" {
		var baseFields, baseProblems []string
		baseCounts, baseFields, baseProblems = countNodeGlobals(rootFilesAt(t, mergeBase, "internal/node", maps.Clone(files)),
			subpackageFilesAt(t, mergeBase, "internal/node", sub))
		if len(baseProblems) != 0 {
			t.Fatalf("the merge-base Node package: %s", strings.Join(baseProblems, "; "))
		}
		if gained := hostWidthGained(fields, baseFields); len(gained) != 0 {
			t.Logf("state fields the merge base lacks: %s", strings.Join(gained, ", "))
		}
		if text, ok := testdataAtBase(t, mergeBase, nodeGlobalsBaseline); ok {
			// Only the lines both baselines have are compared, so the keys that differ are no problem here.
			baseLimits, _ = parseRootBaseline(nodeGlobalsBaseline, text, nodeGlobalsKeys)
		}
	}
	t.Logf("internal/node: %v", counts)
	for _, problem := range nodeGlobalsProblems(counts, limits, baseCounts, baseLimits) {
		t.Error(guardDiagnostic(t.Name(), "RULE node-globals-only-shrinks "+problem,
			"Put the state, the test seam or the file in the domain package that owns it (docs/server/architecture.md "+
				`"The node root package")`))
	}
}

func plantedNodeFiles() (root, sub map[string][]byte) {
	return map[string][]byte{
		"node.go": []byte(`package node

import (
	"errors"
	"regexp"
	"sync"
)

type Node struct {
	a, b   map[string]int
	mu     sync.Mutex
	plain  int
	owned  assistantState
	routes book
	sync.RWMutex
}

type assistantState struct {
	seen  *[]string
	locks [2]sync.Mutex
	nested struct{ live sync.Map }
	once  sync.Once
	key   [16]byte
}

type book index
type index map[string]string

func rows() { _ = []struct{ args []string; name string }{} }

var expression = regexp.MustCompile("x")
var errExample = errors.New("x")
var pool = &sync.Pool{}
var zeroPool sync.Pool
var mutable int
var first, second string
var _ = errors.New("blank")
`),
		"node_test.go": []byte("package node\n\ntype fake struct{ calls []string }\n"),
	}, map[string][]byte{
		"nodekit/clip.go":       []byte("package nodekit\n"),
		"nodekit/sub/more.go":   []byte("package sub\n"),
		"runtimeextras/args.go": []byte("package runtimeextras\n"),
		"secgate/gate.go":       []byte("package secgate\n\ntype Gate struct{ open map[string]bool }\n"),
	}
}

func TestPlantedNodeGlobalsGrowth(t *testing.T) {
	root, sub := plantedNodeFiles()
	counts, fields, problems := countNodeGlobals(root, sub)
	if len(problems) != 0 {
		t.Fatal(strings.Join(problems, "; "))
	}
	if want := []string{"Node.a", "Node.b", "Node.mu", "Node.routes", "Node.sync.RWMutex", "assistantState.live",
		"assistantState.locks", "assistantState.seen", "rows.args"}; !slices.Equal(fields, want) {
		t.Fatalf("state fields\n got %q\nwant %q", fields, want)
	}
	if want := map[string]int{"state_fields": 9, "mutable_globals": 3, "nodekit_files": 2,
		"runtimeextras_files": 1}; !maps.Equal(counts, want) {
		t.Fatalf("counts %v, want %v", counts, want)
	}
	if problems := nodeGlobalsProblems(counts, counts, counts, counts); len(problems) != 0 {
		t.Fatalf("a tree at its baseline failed: %q", problems)
	}
	for _, key := range nodeGlobalsKeys {
		higher := maps.Clone(counts)
		higher[key]++
		for _, problems := range [][]string{
			nodeGlobalsProblems(higher, counts, nil, nil),
			nodeGlobalsProblems(higher, higher, counts, nil),
			nodeGlobalsProblems(counts, higher, counts, counts),
		} {
			if len(problems) != 1 || !strings.HasPrefix(problems[0], key+" ") {
				t.Errorf("expected only %s to fail, got %q", key, problems)
			}
		}
	}
}

// The changes the old count of Node's own fields let through, each on the planted tree at its baseline.
func TestPlantedNodeStateCannotHide(t *testing.T) {
	root, sub := plantedNodeFiles()
	limits, _, _ := countNodeGlobals(root, sub)
	for name, c := range map[string]struct {
		root, sub map[string]string
		key       string
	}{
		"a map in a struct Node already holds": {key: "state_fields", root: map[string]string{
			"wrap.go": "package node\n\ntype wrapped struct{ byID map[string]int }\n"}},
		"a slice in a build variant": {key: "state_fields", root: map[string]string{
			"node_windows.go": "//go:build windows\n\npackage node\n\ntype winState struct{ handles []uintptr }\n"}},
		"a file in nodekit": {key: "nodekit_files", sub: map[string]string{
			"nodekit/parking.go": "package nodekit\n"}},
		"a file in runtimeextras": {key: "runtimeextras_files", sub: map[string]string{
			"runtimeextras/parking.go": "package runtimeextras\n"}},
	} {
		counts, _, problems := countNodeGlobals(plus(root, c.root), plus(sub, c.sub))
		if len(problems) != 0 {
			t.Fatal(strings.Join(problems, "; "))
		}
		got := nodeGlobalsProblems(counts, limits, nil, nil)
		if len(got) != 1 || !strings.HasPrefix(got[0], c.key+" ") {
			t.Errorf("%s: expected only %s to fail, got %q", name, c.key, got)
		}
	}
}
