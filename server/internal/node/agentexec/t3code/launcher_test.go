package t3code

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestT3CodeClaudeProcessLauncher(t *testing.T) {
	const server, launcher, claude = 10, 11, 12
	state := ServerState{PID: server}
	for _, tc := range []struct {
		name                string
		parent, grandparent int
		exe                 string
		args                []string
		want                bool
	}{
		{"direct", server, 1, "", nil, true},
		{"launcher", launcher, server, "/bin/t3", []string{"t3", "__process-launcher"}, true},
		{"different command", launcher, server, "/bin/t3", []string{"t3", "worker"}, false},
		{"spoofed argv", launcher, server, "/other/t3", []string{"t3", "__process-launcher"}, false},
		{"extra argument", launcher, server, "/bin/t3", []string{"t3", "__process-launcher", "worker"}, false},
		{"nested", launcher, 13, "/bin/t3", []string{"t3", "__process-launcher"}, false},
		{"unknown executable", launcher, server, "", []string{"t3", "__process-launcher"}, false},
	} {
		parent := func(pid int) (int, error) {
			if pid == claude {
				return tc.parent, nil
			}
			return tc.grandparent, nil
		}
		argv := func(pid int) ([]string, error) {
			if pid != launcher {
				t.Fatalf("%s: unexpected argv lookup %d", tc.name, pid)
			}
			return tc.args, nil
		}
		exe := func(pid int) string {
			if pid == server {
				return "/bin/t3"
			}
			return tc.exe
		}
		if got := state.LaunchedClaude(claude, parent, argv, exe); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestT3CodeCodexProcessLauncher(t *testing.T) {
	const server, launcher, codex, shell, cli = 10, 11, 12, 13, 14
	state := ServerState{PID: server}
	for _, tc := range []struct {
		name    string
		line    []int
		parents map[int]int
		argvs   map[int][]string
		exes    map[int]string
		want    bool
	}{
		{
			name:    "direct codex app-server",
			line:    []int{cli, shell, codex, server},
			parents: map[int]int{cli: shell, shell: codex, codex: server},
			argvs:   map[int][]string{codex: {"/usr/local/bin/codex", "app-server", "-c", "thread_unload_delay_secs=0"}},
			exes:    map[int]string{server: "/bin/t3", codex: "/usr/local/bin/codex"},
			want:    true,
		},
		{
			name:    "linux process launcher codex app-server",
			line:    []int{cli, shell, codex, launcher, server},
			parents: map[int]int{cli: shell, shell: codex, codex: launcher, launcher: server},
			argvs: map[int][]string{
				launcher: {"t3", "__process-launcher"},
				codex:    {"node", "/opt/codex/bin/codex.js", "app-server"},
			},
			exes: map[int]string{server: "/bin/t3", launcher: "/bin/t3", codex: "/usr/bin/node"},
			want: true,
		},
		{
			name:    "custom codex executable path with app-server",
			line:    []int{cli, codex, server},
			parents: map[int]int{cli: codex, codex: server},
			argvs:   map[int][]string{codex: {"custom-wrapper", "app-server"}},
			exes:    map[int]string{server: "/bin/t3", codex: "/opt/bin/codex-custom"},
			want:    true,
		},
		{
			name:    "t3 claude thread spoofing codex env",
			line:    []int{cli, shell, codex, server},
			parents: map[int]int{cli: shell, shell: codex, codex: server},
			argvs:   map[int][]string{codex: {"/usr/local/bin/claude", "--output-format", "stream-json"}},
			exes:    map[int]string{server: "/bin/t3", codex: "/usr/local/bin/claude"},
			want:    false,
		},
		{
			name:    "t3 integrated terminal spoofing codex env",
			line:    []int{cli, shell, server},
			parents: map[int]int{cli: shell, shell: server},
			argvs:   map[int][]string{shell: {"/bin/zsh", "-l"}},
			exes:    map[int]string{server: "/bin/t3", shell: "/bin/zsh"},
			want:    false,
		},
		{
			name:    "t3 integrated terminal running non-app-server codex",
			line:    []int{cli, codex, shell, server},
			parents: map[int]int{cli: codex, codex: shell, shell: server},
			argvs:   map[int][]string{shell: {"/bin/zsh"}, codex: {"codex", "exec", "hi"}},
			exes:    map[int]string{server: "/bin/t3", shell: "/bin/zsh", codex: "/usr/local/bin/codex"},
			want:    false,
		},
		{
			name:    "spoofed launcher executable",
			line:    []int{cli, codex, launcher, server},
			parents: map[int]int{cli: codex, codex: launcher, launcher: server},
			argvs:   map[int][]string{launcher: {"t3", "__process-launcher"}, codex: {"codex", "app-server"}},
			exes:    map[int]string{server: "/bin/t3", launcher: "/other/t3", codex: "/usr/local/bin/codex"},
			want:    false,
		},
		{
			name:    "spoofed launcher extra arg",
			line:    []int{cli, codex, launcher, server},
			parents: map[int]int{cli: codex, codex: launcher, launcher: server},
			argvs:   map[int][]string{launcher: {"t3", "__process-launcher", "extra"}, codex: {"codex", "app-server"}},
			exes:    map[int]string{server: "/bin/t3", launcher: "/bin/t3", codex: "/usr/local/bin/codex"},
			want:    false,
		},
		{
			name:    "external codex app-server outside t3 server",
			line:    []int{cli, shell, codex, 999},
			parents: map[int]int{cli: shell, shell: codex, codex: 999},
			argvs:   map[int][]string{codex: {"codex", "app-server"}},
			exes:    map[int]string{server: "/bin/t3", codex: "/usr/local/bin/codex"},
			want:    false,
		},
	} {
		parent := func(pid int) (int, error) {
			if p, ok := tc.parents[pid]; ok {
				return p, nil
			}
			return 1, nil
		}
		argv := func(pid int) ([]string, error) {
			return tc.argvs[pid], nil
		}
		exe := func(pid int) string {
			return tc.exes[pid]
		}
		isCodex := func(args []string, exe string) bool {
			return slices.Contains(args[1:], "app-server") && (strings.HasPrefix(filepath.Base(exe), "codex") || (filepath.Base(args[0]) == "node" && len(args) > 1 && strings.Contains(args[1], "codex")))
		}
		if got := state.LaunchedCodex(tc.line, parent, argv, exe, isCodex); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
