package light

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// minNodeMajor is the oldest Node.js the Paseo bridge runs on.
const minNodeMajor = 22

// JSRuntime describes a JavaScript runtime selected to run a bridge: node, or an Electron app binary run as node.
type JSRuntime struct {
	path     string
	electron bool
	version  string
	from     string
}

// NewJSRuntime constructs a JSRuntime candidate.
func NewJSRuntime(path, from string, electron bool) JSRuntime {
	return JSRuntime{path: path, electron: electron, from: from}
}

// Path returns the runtime executable path.
func (js JSRuntime) Path() string { return js.path }

// Electron reports whether the binary requires ELECTRON_RUN_AS_NODE=1.
func (js JSRuntime) Electron() bool { return js.electron }

// Version returns the reported Node.js version string.
func (js JSRuntime) Version() string { return js.version }

// From returns the source label describing where the runtime was found.
func (js JSRuntime) From() string { return js.from }

// Env returns a new environment slice derived from base with ELECTRON_RUN_AS_NODE stripped for node binaries and
// set to 1 for Electron binaries.
func (js JSRuntime) Env(base []string) []string {
	return JSRuntimeEnv(base, js.electron)
}

// JSRuntimeEnv returns base in a new slice with ELECTRON_RUN_AS_NODE=1 set when electron is true and stripped when
// false. A node started from an Electron host inherits the variable; stripping it keeps child Electron apps from
// running as bare Node.js.
func JSRuntimeEnv(base []string, electron bool) []string {
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if !strings.HasPrefix(kv, "ELECTRON_RUN_AS_NODE=") {
			out = append(out, kv)
		}
	}
	if electron {
		out = append(out, "ELECTRON_RUN_AS_NODE=1")
	}
	return out
}

func compareVersionNames(a, b string) int {
	pa := strings.Split(strings.TrimPrefix(a, "v"), ".")
	pb := strings.Split(strings.TrimPrefix(b, "v"), ".")
	n := max(len(pa), len(pb))
	for i := 0; i < n; i++ {
		var va, vb int
		if i < len(pa) {
			va, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			vb, _ = strconv.Atoi(pb[i])
		}
		if va != vb {
			if va > vb {
				return 1
			}
			return -1
		}
	}
	return strings.Compare(a, b)
}

func nvmBinPaths(home, bin string) []string {
	versionsDir := filepath.Join(home, ".nvm", "versions", "node")
	entries, err := os.ReadDir(versionsDir)
	if err != nil {
		return nil
	}
	type verPath struct {
		ver  string
		path string
	}
	var items []verPath
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		p := filepath.Join(versionsDir, name, "bin", bin)
		if _, err := os.Lstat(p); err == nil {
			items = append(items, verPath{ver: name, path: p})
		}
	}
	slices.SortFunc(items, func(a, b verPath) int {
		return compareVersionNames(b.ver, a.ver)
	})
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.path
	}
	return out
}

// CommonNodePaths lists standard locations where Node.js installers put node, newest nvm/fnm versions first.
func CommonNodePaths(systemDirs []string, distroDir, home string, fnmPaths func(string) []string) []string {
	var out []string
	for _, dir := range systemDirs { // Homebrew, /usr/local
		out = append(out, filepath.Join(dir, "node"))
	}
	out = append(out, filepath.Join(distroDir, "node"), filepath.Join(home, ".volta", "bin", "node"),
		filepath.Join(home, ".local", "bin", "node"))
	out = append(out, nvmBinPaths(home, "node")...)
	if fnmPaths != nil {
		out = append(out, fnmPaths(home)...)
	}
	return out
}

// PaseoDaemonRuntime is the runtime the Paseo daemon of home runs on: the executable of the process its paseo.pid
// names, as reported by procExec. Only while that daemon answers there (Reachable), and only a Node.js or an Electron
// app: a stale paseo.pid from a crashed daemon may now name an unrelated program.
func PaseoDaemonRuntime(ctx context.Context, home string, procExec func(int) string) (js JSRuntime, why string) {
	p, ok := readPid(home)
	if !ok || p.PID <= 0 || !Reachable(ctx, home) || procExec == nil {
		return JSRuntime{}, ""
	}
	exe := procExec(p.PID)
	switch {
	case exe == "":
		return JSRuntime{}, ""
	case IsNodeBinary(exe):
		return JSRuntime{path: exe, from: "the Paseo daemon's"}, ""
	case IsElectronApp(exe):
		return JSRuntime{path: exe, electron: true, from: "the Paseo daemon's"}, ""
	}
	return JSRuntime{}, exe + ": the Paseo daemon runs on it, and it is neither a Node.js nor an Electron app"
}

// FindPaseoJSRuntime selects the JavaScript runtime for the Paseo bridge: PERSONA_NODEJS when set; the runtime the
// Paseo daemon of home runs on; node on PATH or installer locations; Paseo's desktop app last on macOS. Each candidate
// is queried for its Node.js version and skipped if older than minNodeMajor.
func FindPaseoJSRuntime(ctx context.Context, home string, systemDirs []string, distroDir, userHome string, fnmPaths func(string) []string, procExec func(int) string) (JSRuntime, error) {
	var cands []JSRuntime
	var tried []string
	if p := strings.TrimSpace(os.Getenv("PERSONA_NODEJS")); p != "" {
		cands = append(cands, JSRuntime{path: p, electron: !IsNodeBinary(p), from: "PERSONA_NODEJS"})
	}
	if js, why := PaseoDaemonRuntime(ctx, home, procExec); js.path != "" {
		cands = append(cands, js)
	} else if why != "" {
		tried = append(tried, why)
	}
	if p, err := exec.LookPath("node"); err == nil {
		cands = append(cands, JSRuntime{path: p, from: "PATH"})
	}
	for _, p := range CommonNodePaths(systemDirs, distroDir, userHome, fnmPaths) {
		cands = append(cands, JSRuntime{path: p, from: "installed"})
	}
	for _, p := range AppPaths(runtime.GOOS, userHome) {
		cands = append(cands, JSRuntime{path: p, electron: true, from: "Paseo's app"})
	}
	return pickJSRuntime(ctx, cands, tried)
}

func pickJSRuntime(ctx context.Context, cands []JSRuntime, tried []string) (JSRuntime, error) {
	seen := map[string]bool{}
	for _, c := range cands {
		if seen[c.path] {
			continue
		}
		seen[c.path] = true
		if st, err := os.Stat(c.path); err != nil || st.IsDir() {
			continue
		}
		v, err := jsVersion(ctx, c)
		if err != nil {
			tried = append(tried, c.path+": "+err.Error())
			continue
		}
		if major, _ := strconv.Atoi(strings.SplitN(strings.TrimPrefix(v, "v"), ".", 2)[0]); major < minNodeMajor {
			tried = append(tried, fmt.Sprintf("%s: Node.js %s is older than %d", c.path, v, minNodeMajor))
			continue
		}
		c.version = v
		return c, nil
	}
	if len(tried) > 0 {
		return JSRuntime{}, fmt.Errorf("no usable Node.js (%s)", strings.Join(tried, "; "))
	}
	return JSRuntime{}, errors.New("no Node.js found (set PERSONA_NODEJS)")
}

func jsVersion(ctx context.Context, js JSRuntime) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, js.path, "-e", "process.stdout.write(process.versions.node)")
	cmd.Env = js.Env(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(out))
	if v == "" {
		return "", errors.New("no version")
	}
	return v, nil
}
