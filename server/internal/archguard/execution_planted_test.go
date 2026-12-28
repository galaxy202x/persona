package archguard

import (
	"go/parser"
	"go/token"
	"slices"
	"testing"
)

func TestPlantedExecutionImports(t *testing.T) {
	files := []goFile{
		{pkg: "internal/node/agentexec/pi", imports: []string{modulePath + "internal/node"}},
		{pkg: "internal/node/sessionexec", imports: []string{modulePath + "internal/bridge"}},
		{pkg: "internal/bridge", name: "bridge_windows.go", imports: []string{modulePath + "internal/nodecmd/localrpc"}},
		{pkg: "internal/node/hooks", test: true, imports: []string{modulePath + "internal/node/nodekit"}},
		{pkg: "internal/node/hooks/hookwire", imports: []string{modulePath + "internal/node"}},
		{pkg: "internal/node/execpolicy", imports: []string{modulePath + "internal/node", modulePath + "internal/assistant/jobs"}},
		{pkg: "internal/node/agentexec", imports: []string{modulePath + "internal/nodeproto", modulePath + "internal/sessionhost"}},
		{pkg: "internal/sessionhost", test: true, imports: []string{modulePath + "internal/node"}},
		{pkg: "internal/nodecmd", imports: []string{modulePath + "internal/node/agentexec", modulePath + "internal/node"}},
	}
	want := []string{
		"internal/node/agentexec/pi -> internal/node",
		"internal/node/sessionexec -> internal/bridge -> internal/nodecmd/localrpc",
		"internal/node/hooks -> internal/node/nodekit",
		"internal/node/hooks/hookwire -> internal/node",
		"internal/node/execpolicy -> internal/node",
		"internal/node/execpolicy -> internal/assistant/jobs",
	}
	if got := executionImportProblems(files); !slices.Equal(got, want) {
		t.Fatalf("forbidden paths = %v, want %v", got, want)
	}
}

func TestPlantedMachineopsKeepsTypedPayloadScope(t *testing.T) {
	// Plane recognition and the authoritative home-isolation graph cover machineops,
	// but the typed-payload ratchet keeps its pre-move scope: its CLI/MCP root was not
	// a strict execution domain, while machineops/local was a local executor.
	if !executionDomain("internal/node/machineops") {
		t.Fatal("executionDomain must recognize the machineops node home")
	}
	if strictExecutionDomain("internal/node/machineops") {
		t.Fatal("machineops root must not enter the strict typed-payload scope just by moving under internal/node")
	}
	if !strictExecutionDomain("internal/node/agentexec/codex") {
		t.Fatal("agentexec must remain in the strict typed-payload scope in its node home")
	}
}

func TestPlantedExecutionPayloads(t *testing.T) {
	const src = `package adapter
type payload = map[string](any)
type sender interface { Send([]map[string]interface{}) }
type envelope struct { Body map[string]any }
func typed() map[string]string { return map[string]string{} }
func send() { _ = map[string]any{} }
`
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, "adapter.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var lines []int
	for _, pos := range executionUntypedMaps(file) {
		lines = append(lines, set.Position(pos).Line)
	}
	if !slices.Equal(lines, []int{2, 3, 4, 6}) {
		t.Fatalf("untyped payloads on lines %v, want [2 3 4 6]", lines)
	}
}

// TestNodeExecutionHomesRecognition pins the single-path Wave 10 (#33387 Plan C)
// device-plane recognition: the internal/node/<domain> execution homes are recognized
// as device execution domains with the same no-node/manager-import edge, while the
// shared contract roots (taskworkspace/preview), the dual-host usagemeter/local and
// retired top-level roots are not promoted into the strict execution set.
func TestNodeExecutionHomesRecognition(t *testing.T) {
	for _, pkg := range []string{
		"internal/node/agentexec",
		"internal/node/agentexec/codex",
		"internal/node/sessionexec",
		"internal/node/hooks/hookreceipt",
		"internal/node/execpolicy",
		"internal/node/machineops",
	} {
		if !executionDomain(pkg) {
			t.Errorf("executionDomain(%q) = false, want true for the node home", pkg)
		}
	}
	for _, pkg := range []string{
		// larkgate is an ordinary node policy domain: nodePart still enforces the four-plane boundary, but it is
		// not one of the strict execution domains.
		"internal/node/larkgate",
		"internal/node/secgate", // ordinary node domain, not an executionDomain root
		"internal/taskworkspace",
		"internal/preview",
		"internal/usagemeter",
		"internal/usagemeter/local",
		"internal/node/agentexecutive", // segment look-alike
	} {
		if executionDomain(pkg) {
			t.Errorf("executionDomain(%q) = true, want false (ordinary node/contract/dual-host/look-alike)", pkg)
		}
	}
	for _, root := range retiredExecutionRoots {
		if executionDomain(root) {
			t.Errorf("retired top-level root %s must no longer be recognized", root)
		}
	}

	// A file under a node execution home that imports the node root or a manager
	// package must be reported.
	files := []goFile{
		{pkg: "internal/node/agentexec/codex", imports: []string{modulePath + "internal/node"}},
		{pkg: "internal/node/hooks", imports: []string{modulePath + "internal/assistant"}},
	}
	got := executionImportProblems(files)
	want := []string{
		"internal/node/agentexec/codex -> internal/node",
		"internal/node/hooks -> internal/assistant",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("forbidden edges = %v, want %v", got, want)
	}

	// The dual-host collector is registered and is not promoted into the strict
	// execution-domain set (it stays at its top-level path).
	if !slices.Contains(dualHostCollectors, "internal/usagemeter/local") {
		t.Fatal("dualHostCollectors must register internal/usagemeter/local")
	}
	for _, root := range dualHostCollectors {
		if executionDomain(root) {
			t.Errorf("dual-host collector %q must not be classified as a strict execution domain", root)
		}
	}
}
