package archguard

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// The node interface guards over a planted tree: a method, a port or an embed that gives a package more of the root
// fails, and what is only the package's own does not.

func plantedNodeInterfaces() map[string][]byte {
	return map[string][]byte{
		"tasks/deps.go": []byte(`package tasks

import (
	locks "sync"

	"github.com/nwverse/persona/server/internal/node/agentexec/ports"
)

type Deps interface {
	ports.Clock
	readDeps
	ProcLock()
	Guard() *locks.Mutex
	Raw() (map[string]any, error)
}

type readDeps interface{ Tasks() []string }

type sealed interface{ lock() }
`),
		"tasks/deps_linux.go": []byte("//go:build linux\n\npackage tasks\n\ntype readDeps interface{ Alive() bool }\n"),
		"agentexec/ports/ports.go": []byte("package ports\n\nimport \"io\"\n\ntype Clock interface {\n\tio.Closer\n\t" +
			"Clock() int\n\tBusyLocked() bool\n\tBlocked() bool\n\tLogf() func(string, ...any)\n}\n"),
		"tasks/plain.go": []byte("package tasks\n\ntype State struct{ Lock int }\n"),
	}
}

const plantedNodeWidths = "# header\ntasks.Deps             10\nagentexec/ports.Clock  5\ntasks.readDeps         2\n"

var plantedNodeEscapes = []string{"tasks.Deps.Guard lock-type", "tasks.Deps.ProcLock lock-method",
	"tasks.Deps.Raw any-result"}

func measuredPlantedNode(t *testing.T, files map[string][]byte) []hostSurface {
	t.Helper()
	now, err := measureNodeInterfaces(files)
	if err != nil {
		t.Fatal(err)
	}
	return now
}

func judgePlantedNode(t *testing.T, files map[string][]byte) []string {
	t.Helper()
	list, problems := nodeInterfaceWidths.parse(plantedNodeWidths)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	return nodeInterfaceWidths.judge(measuredPlantedNode(t, files), list, nil).failures
}

func plantedEscapes(t *testing.T, files map[string][]byte) []string {
	t.Helper()
	now, err := nodeInterfaceEscapes(files)
	if err != nil {
		t.Fatal(err)
	}
	return now
}

func wantOneFailure(t *testing.T, failures []string, want string) {
	t.Helper()
	if len(failures) != 1 || !strings.Contains(failures[0], want) {
		t.Errorf("got %q, want one failure with %q", failures, want)
	}
}

func TestPlantedNodeInterfaceWidths(t *testing.T) {
	files := plantedNodeInterfaces()
	got := map[string]int{}
	for _, s := range measuredPlantedNode(t, files) {
		got[s.key] = len(s.methods)
	}
	// Both build variants and both embedded interfaces are folded in, io.Closer counts as one, and the sealed interface
	// is nobody else's to implement.
	if want := map[string]int{"tasks.Deps": 10, "agentexec/ports.Clock": 5, "tasks.readDeps": 2}; !maps.Equal(got, want) {
		t.Fatalf("widths %v, want %v", got, want)
	}
	if failures := judgePlantedNode(t, files); len(failures) != 0 {
		t.Fatalf("a tree at its baseline failed: %q", failures)
	}

	// A method added straight to a known interface, and the same method brought in by a new port it embeds.
	source := string(files["tasks/deps.go"])
	direct := plus(files, map[string]string{
		"tasks/deps.go": strings.Replace(source, "\tProcLock()", "\tSetTasks()\n\tProcLock()", 1)})
	wantOneFailure(t, judgePlantedNode(t, direct),
		"RULE node-interface-width internal/node/tasks.Deps declares 11 methods, above the 10 it may")
	embedded := plus(files, map[string]string{
		"tasks/deps.go": strings.Replace(source, "\treadDeps\n", "\treadDeps\n\tmoreDeps\n", 1),
		"tasks/more.go": "package tasks\n\ntype moreDeps interface{ SetTasks() }\n"})
	wantOneFailure(t, judgePlantedNode(t, embedded),
		"RULE node-interface-width internal/node/tasks.Deps declares 11 methods, above the 10 it may")

	// An interface no line knows takes the cap.
	wide := func(n int) map[string][]byte {
		return plus(files, map[string]string{"wide/wide.go": wideHost("wide", n)})
	}
	if failures := judgePlantedNode(t, wide(nodeInterfaceCap)); len(failures) != 0 {
		t.Errorf("a new interface at the cap failed: %q", failures)
	}
	wantOneFailure(t, judgePlantedNode(t, wide(nodeInterfaceCap+1)),
		"RULE node-interface-new internal/node/wide.Host declares 11 methods, above the 10 it may (no line in "+
			"testdata/node_interface_width.txt, so the 10 an interface it does not know takes")
}

func TestPlantedNodeInterfaceWidthLowers(t *testing.T) {
	now := measuredPlantedNode(t, plantedNodeInterfaces())
	got := nodeInterfaceWidths.lowered("# header\ntasks.Deps 12\ntasks.readDeps 1\ntasks.Gone 3\n", now)
	if want := "# header\ntasks.Deps 10\ntasks.readDeps 1\n"; got != want {
		t.Errorf("lowered %q, want %q", got, want)
	}
}

func TestPlantedNodeInterfaceEscapes(t *testing.T) {
	files := plantedNodeInterfaces()
	now := plantedEscapes(t, files)
	// Clock, Blocked and BusyLocked take no lock, and the func Logf returns is no any result.
	if !slices.Equal(now, plantedNodeEscapes) {
		t.Fatalf("escapes\n got %q\nwant %q", now, plantedNodeEscapes)
	}
	if problems := nodeEscapeProblems(now, plantedNodeEscapes, now, plantedNodeEscapes, true); len(problems) != 0 {
		t.Fatalf("a listed tree failed: %q", problems)
	}
	for method, want := range map[string]string{
		"ProcUnlock()":                  "ProcUnlock lock-method",
		"TryLock() bool":                "TryLock lock-method",
		"RLock()":                       "RLock lock-method",
		"WithLock(func())":              "WithLock lock-method",
		"Hold(mu *sync.RWMutex)":        "Hold lock-type",
		"Holder() func() sync.Locker":   "Holder lock-type",
		"sync.Locker":                   "sync.Locker lock-type",
		"Process(id string) any":        "Process any-result",
		"Rows() ([]interface{}, error)": "Rows any-result",
		"Session() (s map[string]any)":  "Session any-result",
	} {
		grown := plantedEscapes(t, plus(files, map[string]string{
			"queue/deps.go": "package queue\n\nimport \"sync\"\n\ntype Deps interface {\n\t" + method + "\n}\n"}))
		wantOneFailure(t, nodeEscapeProblems(grown, plantedNodeEscapes, nil, nil, false),
			"RULE node-interface-escape internal/node/queue.Deps."+want+" is new")
	}
	// The list only loses lines: one added for a new method fails, and so does a method that comes back to a stale line.
	added := append(slices.Clone(plantedNodeEscapes), "tasks.Deps.Relock lock-method")
	wantOneFailure(t, nodeEscapeProblems(now, added, now, plantedNodeEscapes, true), "it only loses lines")
	wantOneFailure(t, nodeEscapeProblems(now, plantedNodeEscapes, now[1:], plantedNodeEscapes, true),
		"tasks.Deps.Guard lock-type is back since the merge base")
	if got, want := keepListed("# header\ntasks.Deps.Guard lock-type  # why\ntasks.Deps.Gone any-result\n", now),
		"# header\ntasks.Deps.Guard lock-type  # why\n"; got != want {
		t.Errorf("kept %q, want %q", got, want)
	}
}
