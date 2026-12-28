package archguard

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	modulePath = "github.com/nwverse/persona/server/"
	guardDoc   = `see docs/server/architecture.md "Contract packages"`
)

// Keep RULE and its counts on one line for merge_assistant_root.py. The domain
// and Assistant rules already carry a specific fix and a working example.
func guardDiagnostic(test, finding, fix string) string {
	if rule, advice, ok := strings.Cut(finding, ". FIX "); ok {
		finding, _, _ = strings.Cut(rule, ". WHY ")
		fix = advice
	}
	name, _, _ := strings.Cut(test, "/")
	return "Violated: " + finding + "\nFix: " + fix + ". Never raise baselines." +
		"\nVerify: cd server && CI_BASE_SHA=origin/main go test -count=1 ./internal/archguard -run '^" + name + "$'"
}

func TestGuardDiagnostic(t *testing.T) {
	rule := assistantRootMessage(assistantRootKeys[0], "internal/assistant gained example.go")
	got := guardDiagnostic("TestAssistantRootOnlyShrinks", rule, "")
	if !strings.HasPrefix(got, "Violated: RULE assistant-root-files internal/assistant gained example.go\nFix: ") ||
		!strings.Contains(got, "internal/assistant/<component>") ||
		!strings.HasSuffix(got, "Never raise baselines.\nVerify: cd server && CI_BASE_SHA=origin/main go test -count=1 ./internal/archguard -run '^TestAssistantRootOnlyShrinks$'") {
		t.Error(got)
	}
	got = guardDiagnostic("TestRootPackageSizeOnlyShrinks/hub", "internal/hub grew", "Move the handler")
	if !strings.Contains(got, "Fix: Move the handler.") || !strings.HasSuffix(got, "'^TestRootPackageSizeOnlyShrinks$'") {
		t.Error(got)
	}
}

// readList reads a testdata list: one entry per line, `#` starts a comment, blank lines skipped.
func readList(t *testing.T, name string) []string {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if line := listLine(sc.Text()); line != "" {
			out = append(out, line)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// listLines reads a list's text as readList reads its file.
func listLines(text string) []string {
	var out []string
	for _, raw := range strings.Split(text, "\n") {
		if line := listLine(raw); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func testdataAtBase(t *testing.T, base, name string) (string, bool) {
	t.Helper()
	if base == "" {
		return "", false
	}
	path := "server/internal/archguard/testdata/" + name
	text, found := gitBlobs(t, base, []string{path})[path]
	return text, found
}

// listLine is a list's line without its comment, its fields joined by one space; "" when nothing is left.
func listLine(line string) string {
	if i := strings.Index(line, "#"); i >= 0 {
		line = line[:i]
	}
	return strings.Join(strings.Fields(line), " ")
}

// importGraph is what go list says of the packages under internal/, the listed contracts and libraries, and every
// package they reach, by import path. It is read once per test binary, for every guard that asks who depends on what.
type importGraph map[string]graphPackage

type graphPackage struct {
	ImportPath string
	Standard   bool
	Imports    []string // the import paths in its files; ImportMap has those that name another package
	ImportMap  map[string]string
}

var importGraphOnce = sync.OnceValues(func() (importGraph, error) {
	args := []string{"list", "-deps", "-json=ImportPath,Standard,Imports,ImportMap", importPath("internal/...")}
	for _, name := range []string{"contracts.txt", "libraries.txt"} {
		text, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			return nil, err
		}
		for _, p := range listLines(string(text)) {
			args = append(args, importPath(p))
		}
	}
	var stderr bytes.Buffer
	cmd := exec.Command("go", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w %s", strings.Join(args, " "), err, stderr.String())
	}
	graph := importGraph{}
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p graphPackage
		if err := dec.Decode(&p); err == io.EOF {
			return graph, nil
		} else if err != nil {
			return nil, err
		}
		graph[p.ImportPath] = p
	}
})

func serverImportGraph(t *testing.T) importGraph {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go tool:", err)
	}
	graph, err := importGraphOnce()
	if err != nil {
		t.Fatal(err)
	}
	return graph
}

// deps are the import paths of roots and of every package they reach, sorted. A root go list did not name is an error:
// a guard must not pass because it looked at nothing.
func (g importGraph) deps(roots ...string) ([]string, error) {
	seen := map[string]bool{}
	for next := roots; len(next) > 0; {
		path := next[len(next)-1]
		next = next[:len(next)-1]
		if seen[path] || path == "C" || path == "unsafe" {
			continue
		}
		p, ok := g[path]
		if !ok {
			return nil, fmt.Errorf("go list names no package %s", path)
		}
		seen[path] = true
		for _, imp := range p.Imports {
			if to, ok := p.ImportMap[imp]; ok {
				imp = to
			}
			next = append(next, imp)
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// nonStandardDeps are the deps of a listed package outside the standard library.
func (g importGraph) nonStandardDeps(t *testing.T, pkg string) []string {
	t.Helper()
	deps, err := g.deps(importPath(pkg))
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(deps, func(p string) bool { return g[p].Standard })
}

// tree are the packages of the server at root and below it (paths under the module), sorted.
func (g importGraph) tree(root string) []string {
	var out []string
	for _, path := range slices.Sorted(maps.Keys(g)) {
		if rel, ok := strings.CutPrefix(path, modulePath); ok && under(rel, root) {
			out = append(out, path)
		}
	}
	return out
}

func TestImportGraph(t *testing.T) {
	g := importGraph{
		"m/a":        {ImportPath: "m/a", Imports: []string{"m/b", "x", "unsafe", "C"}, ImportMap: map[string]string{"x": "vendor/x"}},
		"m/b":        {ImportPath: "m/b", Imports: []string{"m/c"}},
		"m/c":        {ImportPath: "m/c"},
		"m/d":        {ImportPath: "m/d", Imports: []string{"m/a"}},
		"m/e":        {ImportPath: "m/e", Imports: []string{"m/none"}},
		"vendor/x":   {ImportPath: "vendor/x", Standard: true},
		"other/only": {ImportPath: "other/only"},
	}
	if got, err := g.deps("m/a"); err != nil || !slices.Equal(got, []string{"m/a", "m/b", "m/c", "vendor/x"}) {
		t.Errorf("deps of m/a = %v, %v", got, err)
	}
	if got, err := g.deps("m/b", "other/only"); err != nil || !slices.Equal(got, []string{"m/b", "m/c", "other/only"}) {
		t.Errorf("deps of m/b and other/only = %v, %v", got, err)
	}
	for _, root := range []string{"m/none", "m/e"} {
		if got, err := g.deps(root); err == nil {
			t.Errorf("deps of %s = %v, want an error: go list named no m/none", root, got)
		}
	}
}

// importPath is a listed package's import path: a path under the module, or a full one for the SDK's contracts
// (github.com/…/sdk/go/wire, another module).
func importPath(p string) string {
	if strings.Contains(strings.SplitN(p, "/", 2)[0], ".") {
		return p
	}
	return modulePath + p
}

// under says whether rel (a path under the module) is pkg or one of its subpackages.
func under(rel, pkg string) bool { return rel == pkg || strings.HasPrefix(rel, pkg+"/") }

// Every contract package depends on nothing but the standard library and other contract packages: the parts can
// share them without importing each other's code.
func TestContractsArePure(t *testing.T) {
	t.Parallel()
	contracts := readList(t, "contracts.txt")
	graph := serverImportGraph(t)
	for _, c := range contracts {
		for _, dep := range graph.nonStandardDeps(t, c) {
			rel, ok := strings.CutPrefix(dep, modulePath)
			switch {
			case !ok && slices.Contains(contracts, dep): // the SDK's contract (checked pure as a listed package itself)
			case !ok:
				t.Errorf("contract package %s depends on %s, outside the standard library: a contract holds only types and "+
					"constants; keep the code that needs it in the part that uses it; %s", c, dep, guardDoc)
			case rel != c && !slices.Contains(contracts, rel):
				t.Errorf("contract package %s depends on %s, which is no contract: define the type or constant it borrows in "+
					"a contract package (the business package can alias it: type X = kbwire.X) and move any logic into "+
					"the part that uses it; %s", c, rel, guardDoc)
			}
		}
	}
	// Every *wire package is a contract, and is listed.
	for _, p := range graph.tree("internal") {
		rel, _ := strings.CutPrefix(p, modulePath)
		if strings.HasSuffix(rel, "wire") && !slices.Contains(contracts, rel) {
			t.Errorf("%s looks like a contract package but testdata/contracts.txt does not list it: list it (and keep it "+
				"pure) or rename it; %s", rel, guardDoc)
		}
	}
}

// The parts and the packages they are made of (their roots; everything those import counts too).
//
// Wave 10 (#33387, approved Plan C) makes internal/node the single device-plane namespace: every
// execution domain and local executor was re-homed there and the former top-level roots are gone, so
// the lists below name only internal/node paths. The shared contract roots internal/taskworkspace and
// internal/preview stay plane-neutral (the "contracts" part below); only their /local executors are
// device-plane. internal/usagemeter is the Shared pure classifier and internal/usagemeter/local is a
// dual-host collector (linked by both the manager and the node) that Wave 10 deliberately leaves at
// top level, so neither is added to the strict node/local sets.
var (
	hubPart     = []string{"internal/hub", "internal/hubedge"}
	managerPart = []string{"internal/assistant", "internal/devices", "internal/extmgr", "internal/manager"}
	// executionDomains are the internal/node homes the execution import graph recognizes.
	executionDomains = []string{
		"internal/node/agentexec", "internal/node/sessionexec", "internal/node/hooks", "internal/node/execpolicy",
		"internal/node/machineops",
	}
	// strictExecutionDomains is the standalone Agent-execution family whose code must
	// stay free of node-root and manager imports and typed in its payloads. machineops
	// is a device-plane domain home in executionDomains, but its pre-move scope was not
	// this strict whole-domain check (machineops/local was only an import-graph local
	// executor); including its CLI, MCP and sibling node-domain adapters here would
	// newly reject them.
	strictExecutionDomains = []string{
		"internal/node/agentexec", "internal/node/sessionexec", "internal/node/hooks", "internal/node/execpolicy",
	}
	// localExecutors are the /local executors of the plane-neutral taskworkspace and
	// preview contract roots, plus machineops/local. The shared contract roots stay
	// neutral.
	localExecutors = []string{
		"internal/node/taskworkspace/local",
		"internal/node/preview/local",
		"internal/node/machineops/local",
	}
	nodePart = slices.Concat([]string{"internal/node"}, executionDomains, localExecutors)
	// dualHostCollectors are device-local collector leaves linked by both the standalone node
	// and the manager process (which embeds the local node). Wave 10 (#33387 Plan C) keeps them at
	// their top-level paths in W10-2 instead of moving them under internal/node/<domain>. The
	// link-level registry is depguard.DualHostCollectors; this comment pins the plane classification.
	dualHostCollectors = []string{"internal/usagemeter/local"}
)

// The parts import each other only through the contract packages: the hub imports no manager or node package, a
// manager no hub package, the node neither.
func TestPartsStayApart(t *testing.T) {
	t.Parallel()
	rules := []struct {
		part      string
		roots     []string
		forbidden []string
		instead   string
	}{
		{"hub", hubPart, append(slices.Clone(managerPart), nodePart...),
			"the hub only relays: move the code into the manager and reach it over the bus (assistantwire, devicewire, extwire)"},
		{"manager", managerPart, slices.Concat(hubPart, localExecutors),
			"use the shared contracts and send local operations to the node through the hub"},
		{"contracts", []string{"internal/taskworkspace", "internal/preview"}, nodePart,
			"keep shared workspace and frame contracts independent of local execution"},
		{"node", nodePart, append(slices.Clone(hubPart), managerPart...),
			"the node talks to its manager only through the node protocol (proto, nodeproto, devicewire): use those types instead"},
	}
	allowed := readList(t, "boundary_allowed.txt")
	used := map[string]bool{}
	graph := serverImportGraph(t)
	for _, r := range rules {
		for _, root := range r.roots {
			// Include adapters even before the composition root wires them in. Both execution
			// domains and local executors are checked as trees.
			pkgs := []string{importPath(root)}
			if slices.Contains(executionDomains, root) || slices.Contains(localExecutors, root) {
				pkgs = graph.tree(root)
			}
			deps, err := graph.deps(pkgs...)
			if err != nil {
				t.Fatal(err)
			}
			for _, dep := range deps {
				rel, ok := strings.CutPrefix(dep, modulePath)
				if !ok {
					continue
				}
				for _, f := range r.forbidden {
					if !under(rel, f) {
						continue
					}
					if entry := r.part + " " + rel; slices.Contains(allowed, entry) {
						used[entry] = true
						continue
					}
					t.Errorf("%s (the %s) depends on %s: %s; %s", root, r.part, rel, r.instead, guardDoc)
				}
			}
		}
	}
	for _, a := range allowed {
		if !used[a] {
			t.Errorf("testdata/boundary_allowed.txt lists %q, which no longer happens: delete the line", a)
		}
	}
}
