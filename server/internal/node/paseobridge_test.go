package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/proto"
)

// Pure Paseo package store, JS runtime selection/env, Electron layouts, app paths, bridge error lines, logLines,
// version notes, and monitor backoff tests live in server/internal/node/agentexec/light/.
// The tests below cover root processExecutable, darwinExecPath, RuntimeHost pipe/mcpConfig args, and Node engine
// lifecycle integration.

// The Paseo daemon's runtime is its process's executable only while that daemon answers at paseo.pid's address, and
// only a Node.js or an Electron app: verifies root's processExecutable hook through light.FindPaseoJSRuntime.
func TestPaseoDaemonRuntimeOnlyWhilePaseoAnswers(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	program := func(rel string) string { // says Node.js 22 and notes how it was run
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(fmt.Sprintf("#!/bin/sh\necho \"$0 ELECTRON_RUN_AS_NODE=$ELECTRON_RUN_AS_NODE\" >> %q\nprintf 22.20.0\n", ran)), 0o755)
		return p
	}
	other := program("bin/someapp")
	node := program("nodejs/bin/node")
	app := program("Paseo/paseo") // Paseo's app on Linux: its resources beside its binary
	_ = os.MkdirAll(filepath.Join(dir, "Paseo", "resources"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "Paseo", "resources", "app.asar"), nil, 0o600)
	exe := other
	old := processExecutable
	processExecutable = func(int) string { return exe }
	t.Cleanup(func() { processExecutable = old })
	t.Setenv("PERSONA_NODEJS", "")
	t.Setenv("ELECTRON_RUN_AS_NODE", "")

	home := t.TempDir()
	pidAt := func(listen string) {
		b, _ := json.Marshal(map[string]any{"pid": 4242, "listen": listen})
		_ = os.WriteFile(filepath.Join(home, "paseo.pid"), b, 0o600)
	}
	findJS := func(ctx context.Context) (light.JSRuntime, error) {
		return light.FindPaseoJSRuntime(ctx, home, agentSystemDirs, distroNodeDir, light.Home(), fnmNodePaths, processExecutable)
	}
	ctx := context.Background()
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pidAt(gone.Addr().String())
	_ = gone.Close() // nothing answers there: the Paseo that wrote it is gone
	if js, why := light.PaseoDaemonRuntime(ctx, home, processExecutable); js.Path() != "" || why != "" {
		t.Fatalf("a Paseo that does not answer: %+v %q", js, why)
	}
	_, _ = findJS(ctx)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	pidAt(ln.Addr().String())
	if js, why := light.PaseoDaemonRuntime(ctx, home, processExecutable); js.Path() != "" || !strings.Contains(why, other) {
		t.Fatalf("Paseo answers, its pid is another program: %+v %q", js, why)
	}
	_, _ = findJS(ctx)
	if b, _ := os.ReadFile(ran); strings.Contains(string(b), other) {
		t.Fatalf("another program was run: %s", b)
	}

	exe = node
	if js, _ := light.PaseoDaemonRuntime(ctx, home, processExecutable); js.Path() != node || js.Electron() || js.From() != "the Paseo daemon's" {
		t.Fatalf("Paseo on a node: %+v", js)
	}
	exe = app
	if js, _ := light.PaseoDaemonRuntime(ctx, home, processExecutable); js.Path() != app || !js.Electron() {
		t.Fatalf("Paseo on its app: %+v", js)
	}
	js, err := findJS(ctx)
	if err != nil || js.Path() != app || !js.Electron() || js.Version() != "22.20.0" {
		t.Fatalf("the daemon's runtime first: %+v %v", js, err)
	}
	if b, _ := os.ReadFile(ran); !strings.Contains(string(b), app+" ELECTRON_RUN_AS_NODE=1") {
		t.Fatalf("the app was not run as Node.js: %s", b)
	}
}

// The bridge is told the node's mcp.json, the one beside the runtime socket, to give its new Agents the Persona tools,
// and which of them its Agents call without a card: the same as a Claude Agent's start allows (#4966). On Windows it
// dials the runtime pipe, but mcp.json still sits beside the socket, not in \\.\pipe.
func TestPaseoBridgeArgsNameTheNodesMCPConfig(t *testing.T) {
	sock := filepath.FromSlash("/data/persona/runtime.sock")
	for _, pipe := range []string{"", `\\.\pipe\persona-runtime-0123456789abcdef`} {
		rh := &RuntimeHost{dataDir: filepath.FromSlash("/data/persona"), path: sock, pipe: pipe}
		got := light.PaseoBridgeArgs("/pkg", rh.dialPath(), rh.mcpConfig(), "/home/u/.paseo")
		want := []string{filepath.FromSlash("/pkg/paseo/bridge.mjs"), "--socket", rh.dialPath(), "--paseo-home", "/home/u/.paseo",
			"--mcp-config", filepath.FromSlash("/data/persona/mcp.json"), "--allow-tools", ownToolsRule}
		if !slices.Equal(got, want) {
			t.Fatalf("pipe %q: got %q, want %q", pipe, got, want)
		}
	}
}

// fakeBridge makes the bridge a shell script that marks each start in dir and lives until stopped (or exits at once
// when quit is set).
func fakeBridge(t *testing.T, rh *RuntimeHost, quit bool) string {
	t.Helper()
	dir := t.TempDir()
	old := paseoBridgeCommand
	t.Cleanup(func() { paseoBridgeCommand = old })
	paseoBridgeCommand = func(ctx context.Context, rh *RuntimeHost) (*exec.Cmd, error) {
		script := fmt.Sprintf("echo started >> %q; echo hello from the bridge", filepath.Join(dir, "starts"))
		if !quit { // the trap first, as in markedUntilTerm
			script = fmt.Sprintf("trap 'echo stopped >> %q; exit 0' TERM; %s; while :; do sleep 0.05; done", filepath.Join(dir, "starts"), script)
		}
		return exec.Command("/bin/sh", "-c", script), nil
	}
	rh.paseo().mon.SetRestartMin(20 * time.Millisecond)
	return filepath.Join(dir, "starts")
}

func starts(path string) []string {
	b, _ := os.ReadFile(path)
	return strings.Fields(string(b))
}

// markedUntilTerm is a fake companion: a shell that appends mark to the file marks (read with starts), then runs
// until a TERM, which appends "stopped" and ends it. The trap is set before the mark is written, so a test that sees
// the mark and stops the companion at once always finds "stopped" after it. The other way round, a TERM landing
// between the two lines ended the shell by default, with no "stopped", and the test failed under load (#30743).
func markedUntilTerm(marks, mark string) *exec.Cmd {
	script := fmt.Sprintf("trap 'echo stopped >> %q; exit 0' TERM; echo %s >> %q; while :; do sleep 0.02; done", marks, mark, marks)
	return exec.Command("/bin/sh", "-c", script)
}

// The bridge runs while the engine is Paseo: engine.use starts it, another engine stops it; one that exits is run
// again.
func TestPaseoBridgeFollowsTheEngine(t *testing.T) {
	n, _ := runtimeNode(t)
	marks := fakeBridge(t, n.runtimeHost, false)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EnginePaseo}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the bridge started", func() bool { return len(starts(marks)) == 1 })
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EnginePaseo}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if len(starts(marks)) != 1 {
		t.Fatal("started twice for the same engine")
	}
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineHerdr}); err != nil {
		t.Fatal(err)
	}
	if got := starts(marks); len(got) != 2 || got[1] != "stopped" {
		t.Fatalf("not stopped: %v", got)
	}

	quitting := fakeBridge(t, n.runtimeHost, true)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EnginePaseo}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "run again after it exited", func() bool { return len(starts(quitting)) >= 2 })
	n.runtimeHost.setPaseoBridge(false)
}

// node.info's Paseo: available when its daemon answers at paseo.pid's address, or its bridge is connected (then with
// Paseo's version). Never at a default port: that may be another home's daemon.
func TestPaseoEngineDetected(t *testing.T) {
	n, _ := runtimeNode(t)
	home := t.TempDir()
	t.Setenv("PASEO_HOME", home)
	e := n.paseoEngine(context.Background())
	if e.ID != proto.EnginePaseo || e.Name != "Paseo" || e.Available {
		t.Fatalf("without Paseo: %+v", e)
	}
	_ = os.WriteFile(filepath.Join(home, "paseo.pid"), []byte(`{"pid":1,"listen":null}`), 0o600)
	if e := n.paseoEngine(context.Background()); e.Available {
		t.Fatalf("a Paseo still starting: %+v", e)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	b, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "listen": ln.Addr().String()})
	_ = os.WriteFile(filepath.Join(home, "paseo.pid"), b, 0o600)
	if e := n.paseoEngine(context.Background()); !e.Available {
		t.Fatalf("Paseo listening: %+v", e)
	}
	hello := paseoEngineHello()
	hello["version"] = "0.14.0"
	dialRuntime(t, n, hello)
	if e := n.paseoEngine(context.Background()); !e.Available || e.Version != "0.14.0" {
		t.Fatalf("bridge connected: %+v", e)
	}
	found := false
	for _, x := range n.engines(context.Background(), "") {
		found = found || x.ID == proto.EnginePaseo
	}
	if !found {
		t.Fatal("node.info's engines leave Paseo out")
	}
}

// scriptBridge makes the bridge a shell script (run again soon after it exits).
func scriptBridge(t *testing.T, rh *RuntimeHost, script string) {
	t.Helper()
	old := paseoBridgeCommand
	t.Cleanup(func() { paseoBridgeCommand = old })
	paseoBridgeCommand = func(ctx context.Context, rh *RuntimeHost) (*exec.Cmd, error) {
		return exec.Command("/bin/sh", "-c", script), nil
	}
	rh.paseo().mon.SetRestartMin(20 * time.Millisecond)
}

// paseoAnswering is a Paseo home whose daemon answers at its paseo.pid's address, as PASEO_HOME.
func paseoAnswering(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	home := t.TempDir()
	b, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "listen": ln.Addr().String()})
	_ = os.WriteFile(filepath.Join(home, "paseo.pid"), b, 0o600)
	t.Setenv("PASEO_HOME", home)
}

// A bridge that exits says why in node.info's note: the error Node.js printed, without its source line, stack and
// trailer, rather than "exited: exit status 1". It is the canonical Chinese the hub words for each reader.
func TestPaseoBridgeExitSaysWhy(t *testing.T) {
	paseoAnswering(t)
	n, _ := runtimeNode(t)
	scriptBridge(t, n.runtimeHost, `{ echo 'file:///pkg/paseo/bridge.mjs:7'; echo "import { parseArgs } from 'node:util'"; echo '         ^^^^^^^^^';
echo "SyntaxError: The requested module 'node:util' does not provide an export named 'parseArgs'";
echo '    at ModuleJob._instantiate (node:internal/modules/esm/module_job:123:21)'; echo; echo 'Node.js v16.20.2'; } >&2; exit 1`)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EnginePaseo}); err != nil {
		t.Fatal(err)
	}
	defer n.runtimeHost.setPaseoBridge(false)
	want := i18n.T(i18n.Default, "node-engine.paseo_unreachable",
		i18n.Args{"reason": "SyntaxError: The requested module 'node:util' does not provide an export named 'parseArgs'"})
	waitFor(t, "the bridge's error as the note", func() bool { return n.paseoEngine(context.Background()).Note == want })
	if e := n.paseoEngine(context.Background()); !e.Available {
		t.Fatalf("Paseo answers: %+v", e)
	}
}

// A bridge that runs without connecting says so once it has had its time, with the last thing it printed; before that,
// and once it is connected, there is no note.
func TestPaseoBridgeRunningButNotConnectedSaysSo(t *testing.T) {
	paseoAnswering(t)
	n, _ := runtimeNode(t)
	scriptBridge(t, n.runtimeHost, `echo 'paseo: Paseo refused the connection (4401 unauthorized); trying again' >&2; trap 'exit 0' TERM; while :; do sleep 0.05; done`)
	n.runtimeHost.paseo().mon.SetConnectWait(time.Hour)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EnginePaseo}); err != nil {
		t.Fatal(err)
	}
	defer n.runtimeHost.setPaseoBridge(false)
	waitFor(t, "the bridge's line", func() bool { return n.runtimeHost.paseo().mon.TailLen() == 1 })
	if e := n.paseoEngine(context.Background()); !e.Available || e.Note != "" {
		t.Fatalf("a bridge still starting: %+v", e)
	}
	n.runtimeHost.paseo().mon.SetConnectWait(0)
	want := i18n.T(i18n.Default, "node-engine.paseo_not_connected_why",
		i18n.Args{"reason": "paseo: Paseo refused the connection (4401 unauthorized); trying again"})
	if e := n.paseoEngine(context.Background()); !e.Available || e.Note != want {
		t.Fatalf("a bridge that does not connect: %+v", e)
	}
	n.runtimeHost.paseo().mon.ClearTail() // one that printed nothing
	if e := n.paseoEngine(context.Background()); e.Note != i18n.T(i18n.Default, "node-engine.paseo_not_connected") {
		t.Fatalf("a silent bridge: %+v", e)
	}
	hello := paseoEngineHello()
	hello["version"] = "0.15.4"
	dialRuntime(t, n, hello)
	if e := n.paseoEngine(context.Background()); !e.Available || e.Version != "0.15.4" || e.Note != "" {
		t.Fatalf("connected: %+v", e)
	}
}

// A Paseo older than the oldest Persona is tested with still works, with a note asking to update it.
func TestPaseoOutdatedNote(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := paseoEngineHello()
	hello["version"] = "0.14.0"
	dialRuntime(t, n, hello)
	want := i18n.T(i18n.Default, "node-engine.paseo_outdated", i18n.Args{"version": "0.14.0", "minimum": "0.15.0"})
	if e := n.paseoEngine(context.Background()); !e.Available || e.Version != "0.14.0" || e.Note != want {
		t.Fatalf("Paseo 0.14.0: %+v", e)
	}
}
