package codexstart_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/osproc"
)

// machOHeader is the start of a 64-bit Mach-O program, enough for codexdiscovery.IsNativeExecutable.
const machOHeader = "\xcf\xfa\xed\xfe\x00\x00\x00\x00"

func writeEffortFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mkdirEffort(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func codexBinaryOnPath(t *testing.T, home string) string {
	t.Helper()
	bin := filepath.Join(home, "native-bin")
	exe := filepath.Join(bin, "codex")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte(machOHeader), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return exe
}

func testEffortPorts(home string) codexstart.EffortPorts {
	codexHome := func() string {
		if h := os.Getenv("CODEX_HOME"); h != "" {
			return h
		}
		return filepath.Join(home, ".codex")
	}
	shellProgram := func() string {
		if sh := filepath.Base(os.Getenv("SHELL")); sh == "bash" || sh == "zsh" {
			if _, err := exec.LookPath(sh); err == nil {
				return sh
			}
		}
		if _, err := exec.LookPath("bash"); err == nil {
			return "bash"
		}
		return "zsh"
	}
	shellFlag := func(shell string) string {
		if filepath.Base(shell) == "zsh" {
			return "-ic"
		}
		return "-ic"
	}
	return codexstart.EffortPorts{
		ConfigPath: func() string { return filepath.Join(codexHome(), "config.toml") },
		ConfigEffort: func(text string) (string, bool) {
			for _, e := range codexmodel.TomlTopLevelEntries(text) {
				if e.Key() == "model_reasoning_effort" {
					v, ok := e.Value().(string)
					return v, ok
				}
			}
			return "", false
		},
		NoProjectEffort: func(dir string) bool { return codexdiscovery.NoProjectEffort(dir, codexHome()) },
		CodexHome:       codexHome,
		ResolveCLI: func(ctx context.Context, words, pane, assignments []string, cwd string) (string, string) {
			exe, resolvedHome, _ := codexstart.ResolveCLI(ctx, words, pane, assignments, cwd, codexstart.CLIResolvePorts{
				LookPath:       exec.LookPath,
				StartProgram:   codexstart.StartProgram,
				IsCLI:          codexdiscovery.IsCLIExecutable,
				ShellProgram:   shellProgram,
				ShellFlag:      shellFlag,
				Command:        exec.CommandContext,
				OneShot:        osproc.NewOneShot,
				CodexHome:      codexHome,
				Marker:         codexstart.StartMarker,
				ResolveTimeout: 2 * time.Second,
			})
			return exe, resolvedHome
		},
		SameDir: localpath.SameDir,
	}
}

// Migrated verbatim from node/codex_start_purpose_effort_test.go (Refs #41307, W13-5F).
func TestCodexEffortInheritedKeepsTheFlagWhenShellResolutionIsUncertain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Codex starts do not resolve shell functions on Windows")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	for _, tc := range []struct {
		name, rc string
		cancel   bool
	}{
		{name: "shell startup failed", rc: "exit 7\n"},
		{name: "caller canceled", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", "")
			t.Setenv("HOME", home)
			t.Setenv("ZDOTDIR", home)
			t.Setenv("SHELL", "/bin/bash")
			writeEffortFile(t, filepath.Join(home, ".bashrc"), tc.rc)
			writeEffortFile(t, filepath.Join(home, ".codex", "config.toml"), "model_reasoning_effort = \"high\"\n")
			cwd := mkdirEffort(t, filepath.Join(home, "repo"))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			if codexstart.EffortInherited(ctx, []string{"codex"}, nil, cwd, "high", testEffortPorts(home)) {
				t.Fatal("uncertain shell resolution dropped the tier effort")
			}
		})
	}
}

// Migrated verbatim from node/codex_start_purpose_effort_test.go (Refs #41307, W13-5F).
func TestCodexEffortInheritedChecksTheLaunchEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Codex starts do not resolve shell functions on Windows")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	outer := t.TempDir()
	home := mkdirEffort(t, filepath.Join(outer, "home"))
	t.Setenv("CODEX_HOME", "")
	writeEffortFile(t, filepath.Join(outer, ".codex", "config.toml"), "model_reasoning_effort = \"low\"\n")
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("SHELL", "/bin/bash")
	writeEffortFile(t, filepath.Join(home, ".bashrc"), `
if [ "${PERSONA_TEST_CODEX_FUNCTION-}" = yes ] && [ "$PWD" = "$HOME/repo" ]; then
  codex() { command codex -p fast "$@"; }
fi
`)
	writeEffortFile(t, filepath.Join(home, ".codex", "config.toml"), "model_reasoning_effort = \"high\"\n")
	codexBinaryOnPath(t, home)
	cwd := mkdirEffort(t, filepath.Join(home, "repo"))
	// Keep ancestor config outside this checkout's launch-environment check.
	writeEffortFile(t, filepath.Join(cwd, ".git", "HEAD"), "ref: refs/heads/main\n")
	for _, on := range []bool{false, true} {
		argv := []string{"codex"}
		if on {
			argv = append([]string{"PERSONA_TEST_CODEX_FUNCTION=yes"}, argv...)
		}
		if inherited := codexstart.EffortInherited(context.Background(), argv, nil, cwd, "high", testEffortPorts(home)); inherited == on {
			t.Fatalf("function enabled %v: inherited %v", on, inherited)
		}
	}
}

// Migrated verbatim from node/codex_start_purpose_effort_test.go (Refs #41307, W13-5F).
// EffortInherited holds only when nothing between the user's config.toml and a -c override could choose another
// effort, and the launcher would otherwise run on the shared app-server; any doubt keeps the flag.
func TestCodexEffortInherited(t *testing.T) {
	const high = "model_reasoning_effort = \"high\"\n"
	low := map[string]string{"repo/.codex/config.toml": "model_reasoning_effort = \"low\"\n"}
	for _, tc := range []struct {
		name    string
		argv    []string
		user    string            // ~/.codex/config.toml; "-" for none
		files   map[string]string // more files, relative to the temp home
		cwd     string            // relative to the temp home; "" for repo, a Git checkout
		inherit bool
	}{
		{name: "plain codex", argv: []string{"codex"}, user: high, inherit: true},
		{name: "an alias with a model and its environment", argv: []string{"HTTPS_PROXY=http://proxy.example:8080", "codex", "--model", "gpt-6"}, user: high, inherit: true},
		{name: "codex by its path", argv: []string{"<native>"}, user: high, inherit: true},
		{name: "a project config without an effort", argv: []string{"codex"}, user: high, files: map[string]string{"repo/.codex/config.toml": "[features]\nhooks = true\n"}, inherit: true},
		{name: "a config above the project's root", argv: []string{"codex"}, user: high, cwd: "outer/repo2",
			files: map[string]string{"outer/.codex/config.toml": "model_reasoning_effort = \"low\"\n", "outer/repo2/.git": "gitdir: /elsewhere\n"}, inherit: true},
		{name: "another effort", argv: []string{"codex"}, user: "model_reasoning_effort = \"low\"\n"},
		{name: "no effort in config.toml", argv: []string{"codex"}, user: "model = \"gpt-6\"\n"},
		{name: "no config.toml", argv: []string{"codex"}, user: "-"},
		{name: "the effort only in a table", argv: []string{"codex"}, user: "[profiles.deep]\n" + high},
		{name: "a profile", argv: []string{"codex"}, user: "profile = \"deep\"\n" + high + "[profiles.deep]\nmodel_reasoning_effort = \"low\"\n"},
		{name: "its own project markers", argv: []string{"codex"}, user: high + "project_root_markers = [\".hg\"]\n"},
		{name: "a -c of the launcher", argv: []string{"codex", "-c", "model=\"gpt-6\""}, user: high},
		{name: "--no-daemon", argv: []string{"codex", "--no-daemon"}, user: high},
		{name: "--profile", argv: []string{"codex", "--profile", "deep"}, user: high},
		{name: "--remote", argv: []string{"codex", "--remote", "ws://127.0.0.1:9"}, user: high},
		{name: "its own CODEX_HOME", argv: []string{"CODEX_HOME=/elsewhere", "codex"}, user: high},
		{name: "another home", argv: []string{"HOME=/elsewhere", "codex"}, user: high},
		{name: "other shell startup files", argv: []string{"ZDOTDIR=/elsewhere", "codex"}, user: high},
		{name: "another shell", argv: []string{"SHELL=/elsewhere", "codex"}, user: high},
		{name: "another executable path", argv: []string{"PATH=/elsewhere", "codex"}, user: high},
		{name: "another working directory environment", argv: []string{"PWD=/elsewhere", "codex"}, user: high},
		{name: "a managed launcher", argv: []string{"/opt/persona/personad", "launch", "team-codex"}, user: high},
		{name: "another agent", argv: []string{"traex"}, user: high},
		{name: "the project's config sets an effort", argv: []string{"codex"}, user: high, files: low},
		{name: "a config between the directory and the root sets one", argv: []string{"codex"}, user: high, cwd: "repo/pkg/sub", files: low},
		{name: "the project's config selects a profile", argv: []string{"codex"}, user: high, files: map[string]string{"repo/.codex/config.toml": "profile = \"deep\"\n"}},
		{name: "an unreadable project config", argv: []string{"codex"}, user: high, files: map[string]string{"repo/.codex/config.toml/x": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("CODEX_HOME", "")
			t.Setenv("HOME", home)
			t.Setenv("ZDOTDIR", home)
			writeEffortFile(t, filepath.Join(home, "repo", ".git", "HEAD"), "ref: refs/heads/main\n")
			native := codexBinaryOnPath(t, home)
			argv := tc.argv
			if len(argv) == 1 && argv[0] == "<native>" {
				argv = []string{native}
			}
			if tc.user != "-" {
				writeEffortFile(t, filepath.Join(home, ".codex", "config.toml"), tc.user)
			}
			for p, body := range tc.files {
				writeEffortFile(t, filepath.Join(home, p), body)
			}
			cwd := filepath.Join(home, "repo")
			if tc.cwd != "" {
				cwd = mkdirEffort(t, filepath.Join(home, tc.cwd))
			}
			if got := codexstart.EffortInherited(context.Background(), argv, nil, cwd, "high", testEffortPorts(home)); got != tc.inherit {
				t.Fatalf("inherited %v, want %v", got, tc.inherit)
			}
		})
	}
}

// Migrated verbatim from node/codex_start_purpose_effort_test.go (Refs #41307, W13-5F).
// Without a project root above it, Codex reads only the directory's own .codex/config.toml; the check reads every
// directory above as well, so a parent's effort keeps the flag (whether or not a .git above the temp directory ends
// the walk).
func TestCodexEffortInheritedWithoutAProjectRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", "")
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	writeEffortFile(t, filepath.Join(home, ".codex", "config.toml"), "model_reasoning_effort = \"high\"\n")
	writeEffortFile(t, filepath.Join(home, "loose", ".codex", "config.toml"), "model_reasoning_effort = \"low\"\n")
	cwd := mkdirEffort(t, filepath.Join(home, "loose", "dir"))
	if codexstart.EffortInherited(context.Background(), []string{"codex"}, nil, cwd, "high", testEffortPorts(home)) {
		t.Fatal("a parent's effort did not keep the flag")
	}
}
