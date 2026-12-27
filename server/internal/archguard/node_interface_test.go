package archguard

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A package under internal/node has only left the root if it owns its state. One that asks the root back for a lock, a
// field and the next field through an interface moved its files and nothing else (docs/server/architecture.md "The node
// root package"). Two tests hold the interfaces those packages declare:
//
//   - TestNodeInterfaceWidthOnlyShrinks holds the methods of each to testdata/node_interface_width.txt, which only
//     falls, and one no line knows to nodeInterfaceCap;
//   - TestNodeInterfaceEscapesOnlyShrink allows a method that takes or releases a lock, a sync lock in a signature and
//     an any result only where testdata/node_interface_escapes.txt lists it, and that list only loses lines.
//
// Both read the source with go/parser, every file whatever its build constraints. Which of these interfaces the root
// implements takes the type checker on every platform to answer, since the adapters are often built in place, so every
// interface the root could implement is held: a package's own small ports are in the baseline too, at the cost of a
// longer file. Unexported names count, because an exported function that takes one lets the root implement it (the w122
// ports do); an interface with an unexported method does not, because no other package can implement it.
//
// A width is the whole method set. The methods of an embedded interface that internal/node declares are folded in, so
// embedding a new port in a known interface is growth; an interface from elsewhere counts as one.

const (
	nodeInterfaceDir = "internal/node"
	// nodeInterfaceCap is what an interface the baseline does not know takes. Three in four of the interfaces here were
	// at or under it when the ratchet landed.
	nodeInterfaceCap    = 10
	nodeEscapesBaseline = "node_interface_escapes.txt"
	nodeEscapesUpdate   = "NODE_INTERFACE_ESCAPES_UPDATE"
	nodeEscapesLower    = "python3 scripts/ci/lower_baselines.py --only node-interface-escapes"
	nodeInterfaceDoc    = `see docs/server/architecture.md "The node root package"`
	nodeInterfaceWhy    = "a package that borrows the root's lock or reads its fields through an interface moved its files " +
		"and left its state behind"
	nodeInterfaceFix = "move the state the methods reach into the package that uses it, or pass the one value it needs"
)

var nodeInterfaceWidths = widthRatchet{
	dir: nodeInterfaceDir, baseline: "node_interface_width.txt", update: "NODE_INTERFACE_WIDTH_UPDATE",
	lower:   "python3 scripts/ci/lower_baselines.py --only node-interface-width",
	measure: measureNodeInterfaces, cap: nodeInterfaceCap, newcomer: "an interface",
	rule: "node-interface", why: nodeInterfaceWhy, fix: nodeInterfaceFix,
	good: "server/internal/node/netdiag (it declares no interface back to the root)", doc: nodeInterfaceDoc,
	subject: func(key string) string { return nodeInterfaceDir + "/" + key },
	key:     regexp.MustCompile(`^[a-z][a-z0-9_]*(?:/[a-z0-9_]+)*\.[A-Za-z_][A-Za-z0-9_]*$`),
	keyIs:   "<package path under internal/node>.<Interface>",
	line:    regexp.MustCompile(`^([a-z][a-z0-9_/]*\.[A-Za-z0-9_]+)([ \t]+)([0-9]+)`),
}

// A nodeInterface is one declared interface, its build variants merged.
type nodeInterface struct {
	methods map[string]bool
	embeds  map[string]bool // keys of interfaces under internal/node, or an outside one as written
	escapes map[string]bool // "<key>.<method> <kind>", as testdata/node_interface_escapes.txt writes them
}

// readNodeInterfaces are the interfaces declared at top level in files (paths relative to internal/node), by key.
func readNodeInterfaces(files map[string][]byte) (map[string]*nodeInterface, error) {
	out := map[string]*nodeInterface{}
	for name, src := range files {
		if !bytes.Contains(src, []byte("interface")) {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		imports := nodeImports(f)
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts := spec.(*ast.TypeSpec)
				it, ok := ts.Type.(*ast.InterfaceType)
				if !ok {
					continue
				}
				key := path.Dir(name) + "." + ts.Name.Name
				if out[key] == nil {
					out[key] = &nodeInterface{map[string]bool{}, map[string]bool{}, map[string]bool{}}
				}
				out[key].add(key, path.Dir(name), it, imports)
			}
		}
	}
	return out, nil
}

func (i *nodeInterface) add(key, dir string, it *ast.InterfaceType, imports map[string]string) {
	for _, field := range it.Methods.List {
		if len(field.Names) == 0 {
			name := hostWidthTypeName(field.Type)
			if namesLockType(field.Type, imports) {
				i.escapes[key+"."+name+" lock-type"] = true
			}
			if pkg, typ, ok := strings.Cut(name, "."); !ok {
				name = dir + "." + name
			} else if at, ok := strings.CutPrefix(imports[pkg], "github.com/nwverse/persona/server/"+nodeInterfaceDir+"/"); ok {
				name = at + "." + typ
			}
			i.embeds[name] = true
			continue
		}
		for _, n := range field.Names {
			i.methods[n.Name] = true
			for _, kind := range methodEscapes(n.Name, field.Type.(*ast.FuncType), imports) {
				i.escapes[key+"."+n.Name+" "+kind] = true
			}
		}
	}
}

// nodeImports are a file's imports, the import path by the name the file uses.
func nodeImports(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(p)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		out[name] = p
	}
	return out
}

// lockMethodName is a name that takes or releases a lock: the word Lock or Unlock in it (ProcLock, RUnlock, TryLock).
// Clock and Blocked are other words, and a …Locked method says its caller holds the lock already.
var lockMethodName = regexp.MustCompile(`(?:Lock|Unlock)(?:$|[^a-z])`)

func methodEscapes(name string, fn *ast.FuncType, imports map[string]string) []string {
	var kinds []string
	if lockMethodName.MatchString(name) {
		kinds = append(kinds, "lock-method")
	}
	if namesLockType(fn, imports) {
		kinds = append(kinds, "lock-type")
	}
	if fn.Results != nil && slices.ContainsFunc(fn.Results.List, func(f *ast.Field) bool { return holdsAny(f.Type) }) {
		kinds = append(kinds, "any-result")
	}
	return kinds
}

// namesLockType says whether n mentions sync.Mutex, sync.RWMutex or sync.Locker, behind a pointer or in a func too.
func namesLockType(n ast.Node, imports map[string]string) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			pkg, ok := sel.X.(*ast.Ident)
			found = found || ok && imports[pkg.Name] == "sync" &&
				slices.Contains([]string{"Mutex", "RWMutex", "Locker"}, sel.Sel.Name)
		}
		return !found
	})
	return found
}

// holdsAny says whether a result's type is any or a container of it. A func result is a type of its own: its any
// parameters are what the package passes in, not what it gets back.
func holdsAny(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncType:
			return false
		case *ast.Ident:
			found = found || x.Name == "any"
		case *ast.InterfaceType:
			found = found || len(x.Methods.List) == 0
		}
		return !found
	})
	return found
}

// heldNodeInterfaces are the interfaces another package can implement, each with its whole method set.
func heldNodeInterfaces(all map[string]*nodeInterface) map[string][]string {
	held := map[string][]string{}
	for key := range all {
		methods, seen := map[string]bool{}, map[string]bool{}
		var fold func(key string)
		fold = func(key string) {
			if seen[key] {
				return
			}
			seen[key] = true
			if all[key] == nil {
				methods[key] = true // from outside internal/node, or a type constraint
				return
			}
			maps.Copy(methods, all[key].methods)
			for e := range all[key].embeds {
				fold(e)
			}
		}
		fold(key)
		names := slices.Sorted(maps.Keys(methods))
		if !slices.ContainsFunc(names, func(n string) bool { return !strings.Contains(n, ".") && !ast.IsExported(n) }) {
			held[key] = names
		}
	}
	return held
}

func measureNodeInterfaces(files map[string][]byte) ([]hostSurface, error) {
	all, err := readNodeInterfaces(files)
	if err != nil {
		return nil, err
	}
	held := heldNodeInterfaces(all)
	var out []hostSurface
	for _, key := range slices.Sorted(maps.Keys(held)) {
		out = append(out, hostSurface{key: key, methods: held[key]})
	}
	slices.SortStableFunc(out, func(a, b hostSurface) int { return len(b.methods) - len(a.methods) })
	return out, nil
}

// nodeInterfaceEscapes are the escapes of the held interfaces, sorted, each at the interface that declares it.
func nodeInterfaceEscapes(files map[string][]byte) ([]string, error) {
	all, err := readNodeInterfaces(files)
	if err != nil {
		return nil, err
	}
	var out []string
	for key := range heldNodeInterfaces(all) {
		out = append(out, slices.Collect(maps.Keys(all[key].escapes))...)
	}
	slices.Sort(out)
	return out, nil
}

// nodeEscapeProblems are the escapes now that no line lists, with a merge base the ones it did not have, and the lines
// the merge base's list lacks (baseList nil: the change that adds the list).
func nodeEscapeProblems(now, list, base, baseList []string, hasBase bool) []string {
	message := func(what string) string {
		return "RULE node-interface-escape " + what + ". WHY " + nodeInterfaceWhy + ". FIX " + nodeInterfaceFix + ". " +
			nodeInterfaceDoc
	}
	var problems []string
	for _, e := range now {
		if !slices.Contains(list, e) {
			problems = append(problems, message(nodeInterfaceDir+"/"+e+" is new"))
		} else if hasBase && !slices.Contains(base, e) {
			problems = append(problems, message(fmt.Sprintf("%s/%s is back since the merge base, on a line left in testdata/%s",
				nodeInterfaceDir, e, nodeEscapesBaseline)))
		}
	}
	for _, line := range list {
		if baseList != nil && !slices.Contains(baseList, line) {
			problems = append(problems, message(fmt.Sprintf("testdata/%s adds the line %q: it only loses lines",
				nodeEscapesBaseline, line)))
		}
	}
	return problems
}

func TestNodeInterfaceWidthOnlyShrinks(t *testing.T) {
	nodeInterfaceWidths.check(t, "Narrow the interface")
}

func TestNodeInterfaceEscapesOnlyShrink(t *testing.T) {
	files := readHostWidthFiles(t, filepath.Join(serverDir, filepath.FromSlash(nodeInterfaceDir)))
	now, err := nodeInterfaceEscapes(files)
	if err != nil {
		t.Fatal(err)
	}
	text := readTestdata(t, nodeEscapesBaseline)
	if os.Getenv(nodeEscapesUpdate) != "" {
		text = keepListed(text, now)
		if err := os.WriteFile(filepath.Join("testdata", nodeEscapesBaseline), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	list := listLines(text)
	var base, baseList []string
	mergeBase := domainMergeBase(t)
	if mergeBase != "" {
		if base, err = nodeInterfaceEscapes(subpackageFilesAt(t, mergeBase, nodeInterfaceDir, files)); err != nil {
			t.Fatal(err)
		}
		if before, ok := testdataAtBase(t, mergeBase, nodeEscapesBaseline); ok {
			baseList = append([]string{}, listLines(before)...)
		}
	}
	for _, line := range list {
		if !slices.Contains(now, line) {
			t.Logf("notice: testdata/%s lists %s, which is gone: %s drops it", nodeEscapesBaseline, line, nodeEscapesLower)
		}
	}
	for _, p := range nodeEscapeProblems(now, list, base, baseList, mergeBase != "") {
		t.Error(guardDiagnostic(t.Name(), p, nodeInterfaceFix))
	}
}

// keepListed is a list's text without the entries that are not in now; comments and layout stay.
func keepListed(text string, now []string) string {
	return strings.Join(slices.DeleteFunc(strings.Split(text, "\n"), func(raw string) bool {
		line := listLine(raw)
		return line != "" && !slices.Contains(now, line)
	}), "\n")
}
