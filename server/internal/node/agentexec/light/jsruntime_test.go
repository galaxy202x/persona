package light

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// The runtime's environment sets ELECTRON_RUN_AS_NODE itself: once for an app binary, never for a node (dropping an
// inherited one), and the caller's slice is left as it was.
func TestJSRuntimeEnv(t *testing.T) {
	base := []string{"A=1", "ELECTRON_RUN_AS_NODE=1", "B=2"}
	if got := NewJSRuntime("node", "PATH", false).Env(base); !slices.Equal(got, []string{"A=1", "B=2"}) {
		t.Fatalf("node: %q", got)
	}
	if got := NewJSRuntime("Paseo", "Paseo's app", true).Env(base); !slices.Equal(got, []string{"A=1", "B=2", "ELECTRON_RUN_AS_NODE=1"}) {
		t.Fatalf("app binary: %q", got)
	}
	if !slices.Equal(base, []string{"A=1", "ELECTRON_RUN_AS_NODE=1", "B=2"}) {
		t.Fatalf("base changed: %q", base)
	}
}

// What runs the bridge: PERSONA_NODEJS first; an app binary (Paseo's desktop app) runs as node with
// ELECTRON_RUN_AS_NODE, and a node without it, also when the node inherited it; one too old is skipped.
func TestPaseoBridgeJSRuntime(t *testing.T) {
	t.Setenv("ELECTRON_RUN_AS_NODE", "1") // as under an Electron host, such as an editor's extension host
	dir := t.TempDir()
	fake := func(name, version string) string { // <name>.exe on Windows (#32726)
		return fakeexe.Write(t, filepath.Join(dir, name), fmt.Sprintf("#!/bin/sh\nif [ \"$ELECTRON_RUN_AS_NODE\" != \"${WANT_ELECTRON:-}\" ]; then exit 3; fi\nprintf %s\n", version))
	}
	emptyDir := t.TempDir()
	old := fake("node-old", "16.20.0")
	t.Setenv("PERSONA_NODEJS", old)
	t.Setenv("PATH", dir) // nothing else to find
	if js, err := FindPaseoJSRuntime(context.Background(), emptyDir, []string{emptyDir}, emptyDir, emptyDir, nil, nil); err == nil && js.Path() == old {
		t.Fatal("a Node.js older than the bridge needs was taken")
	}
	app := fake("Paseo", "22.20.0")
	t.Setenv("PERSONA_NODEJS", app)
	t.Setenv("WANT_ELECTRON", "1")
	js, err := FindPaseoJSRuntime(context.Background(), emptyDir, []string{emptyDir}, emptyDir, emptyDir, nil, nil)
	if err != nil || js.Path() != app || !js.Electron() || js.Version() != "22.20.0" {
		t.Fatalf("the app binary: %+v %v", js, err)
	}
	t.Setenv("WANT_ELECTRON", "")
	node := fake("node", "22.16.0")
	t.Setenv("PERSONA_NODEJS", node)
	if js, err := FindPaseoJSRuntime(context.Background(), emptyDir, []string{emptyDir}, emptyDir, emptyDir, nil, nil); err != nil || js.Path() != node || js.Electron() || js.Version() != "22.16.0" {
		t.Fatalf("node: %+v %v", js, err)
	}
}

// The Paseo daemon's runtime is its process's executable only while that daemon answers at paseo.pid's address, and
// only a Node.js or an Electron app.
func TestPaseoDaemonRuntimeOnlyWhilePaseoAnswers(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	program := func(rel string) string {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		return fakeexe.Write(t, p, fmt.Sprintf("#!/bin/sh\necho \"%s ELECTRON_RUN_AS_NODE=$ELECTRON_RUN_AS_NODE\" >> %q\nprintf 22.20.0\n", rel, ran))
	}
	other := program("bin/someapp")
	node := program("nodejs/bin/node")
	app := program("Paseo/paseo")
	_ = os.MkdirAll(filepath.Join(dir, "Paseo", "resources"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "Paseo", "resources", "app.asar"), nil, 0o600)

	exe := other
	procExec := func(int) string { return exe }
	emptyDir := t.TempDir()
	t.Setenv("PERSONA_NODEJS", "")
	t.Setenv("ELECTRON_RUN_AS_NODE", "")
	t.Setenv("PATH", emptyDir)

	home := t.TempDir()
	pidAt := func(listen string) {
		b, _ := json.Marshal(map[string]any{"pid": 4242, "listen": listen})
		_ = os.WriteFile(filepath.Join(home, "paseo.pid"), b, 0o600)
	}
	ctx := context.Background()
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pidAt(gone.Addr().String())
	_ = gone.Close()
	if js, why := PaseoDaemonRuntime(ctx, home, procExec); js.Path() != "" || why != "" {
		t.Fatalf("a Paseo that does not answer: %+v %q", js, why)
	}
	_, _ = FindPaseoJSRuntime(ctx, home, []string{emptyDir}, emptyDir, emptyDir, nil, procExec)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	pidAt(ln.Addr().String())
	if js, why := PaseoDaemonRuntime(ctx, home, procExec); js.Path() != "" || !strings.Contains(why, other) {
		t.Fatalf("Paseo answers, its pid is another program: %+v %q", js, why)
	}
	_, _ = FindPaseoJSRuntime(ctx, home, []string{emptyDir}, emptyDir, emptyDir, nil, procExec)
	if b, _ := os.ReadFile(ran); strings.Contains(string(b), "bin/someapp") {
		t.Fatalf("another program was run: %s", b)
	}

	exe = node
	if js, _ := PaseoDaemonRuntime(ctx, home, procExec); js.Path() != node || js.Electron() || js.From() != "the Paseo daemon's" {
		t.Fatalf("Paseo on a node: %+v", js)
	}
	exe = app
	if js, _ := PaseoDaemonRuntime(ctx, home, procExec); js.Path() != app || !js.Electron() {
		t.Fatalf("Paseo on its app: %+v", js)
	}
	js, err := FindPaseoJSRuntime(ctx, home, []string{emptyDir}, emptyDir, emptyDir, nil, procExec)
	if err != nil || js.Path() != app || !js.Electron() || js.Version() != "22.20.0" {
		t.Fatalf("the daemon's runtime first: %+v %v", js, err)
	}
	if b, _ := os.ReadFile(ran); !strings.Contains(string(b), "Paseo/paseo ELECTRON_RUN_AS_NODE=1") {
		t.Fatalf("the app was not run as Node.js: %s", b)
	}
}

func TestCommonNodePathsOrder(t *testing.T) {
	home := t.TempDir()
	for _, ver := range []string{"v20.10.0", "v22.15.0"} {
		p := filepath.Join(home, ".nvm", "versions", "node", ver, "bin", "node")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fnmPath := filepath.Join(home, "fnm", "v22", "node")
	got := CommonNodePaths([]string{"/opt/homebrew/bin"}, "/usr/bin", home, func(string) []string { return []string{fnmPath} })
	wantPrefix := []string{
		filepath.Join("/opt/homebrew/bin", "node"),
		filepath.Join("/usr/bin", "node"),
		filepath.Join(home, ".volta", "bin", "node"),
		filepath.Join(home, ".local", "bin", "node"),
		filepath.Join(home, ".nvm", "versions", "node", "v22.15.0", "bin", "node"),
		filepath.Join(home, ".nvm", "versions", "node", "v20.10.0", "bin", "node"),
		fnmPath,
	}
	if !slices.Equal(got, wantPrefix) {
		t.Fatalf("CommonNodePaths:\n got %v\nwant %v", got, wantPrefix)
	}
}

func TestCommonNodePathsSemverAndGlobMeta(t *testing.T) {
	home := filepath.Join(t.TempDir(), "user[1]")
	for _, ver := range []string{"v9.11.2", "v22.9.0", "v22.15.0", "v20.10.0"} {
		p := filepath.Join(home, ".nvm", "versions", "node", ver, "bin", "node")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := CommonNodePaths(nil, "/usr/bin", home, nil)
	want := []string{
		filepath.Join("/usr/bin", "node"),
		filepath.Join(home, ".volta", "bin", "node"),
		filepath.Join(home, ".local", "bin", "node"),
		filepath.Join(home, ".nvm", "versions", "node", "v22.15.0", "bin", "node"),
		filepath.Join(home, ".nvm", "versions", "node", "v22.9.0", "bin", "node"),
		filepath.Join(home, ".nvm", "versions", "node", "v20.10.0", "bin", "node"),
		filepath.Join(home, ".nvm", "versions", "node", "v9.11.2", "bin", "node"),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("CommonNodePaths(semver + glob meta):\n got %v\nwant %v", got, want)
	}
}
