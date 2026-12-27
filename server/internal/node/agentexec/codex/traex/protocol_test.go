package traex

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"pgregory.net/rapid"
)

const (
	testThreadMain     = "01a00000-0000-7000-8000-00000000000a"
	testThreadGuardian = "01a00000-0000-7000-8000-00000000000b"
	testThreadOld      = "01a00000-0000-7000-8000-00000000000c"
	testThreadNew      = "01a00000-0000-7000-8000-00000000000d"
)

func testIsShell(prog string) bool {
	if host.ShellProgram(prog) {
		return true
	}
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(prog)), ".exe")
	return base == "powershell" || base == "pwsh"
}

func TestTraexResumedIDFromArgsAndAppServerDetection(t *testing.T) {
	const id = testThreadMain
	managed := func(name string) bool { return filepath.Base(name) == "my-trae" }

	resumeCases := []struct {
		name            string
		argv            []string
		allowAnyProgram bool
		want            string
	}{
		{"traex resume", []string{"traex", "resume", id}, false, id},
		{"traecli resume", []string{"/usr/local/bin/traecli", "resume", id}, false, id},
		{"trae-cli flags before resume", []string{"trae-cli", "--profile", "dev", "-C", "/work/app", "resume", id}, false, id},
		{"flags after resume", []string{"traecli", "resume", "--full-auto", "--model", "gpt-5", id}, false, id},
		{"double dash before id", []string{"traecli", "resume", "--", id}, false, id},
		{"resume flag value", []string{"traecli", "--resume", id}, false, id},
		{"resume flag equals", []string{"traecli", "--resume=" + id}, false, id},
		{"resume subcommand session-id", []string{"traecli", "resume", "--session-id", id}, false, id},
		{"resume subcommand thread-id equals", []string{"traecli", "resume", "--thread-id=" + id}, false, id},
		{"node script wrapper", []string{"node", "--no-warnings", "/opt/traecli/bin/traecli.js", "resume", id}, false, id},
		{"env wrapper", []string{"env", "TRAE_HOME=/tmp/x", "traecli", "resume", id}, false, id},
		{"managed launcher", []string{"/opt/bin/my-trae", "resume", id}, false, id},
		{"custom launcher allowed on host traex pane", []string{"tx", "resume", id}, true, id},
		{"custom launcher rejected on unknown pane", []string{"tx", "resume", id}, false, ""},
		{"claude rejected on unknown pane", []string{"claude", "--resume", id}, false, ""},
		{"codex rejected on unknown pane", []string{"codex", "resume", id}, false, ""},
		{"shell always rejected", []string{"-zsh", "resume", id}, true, ""},
		{"pwsh shell always rejected", []string{"pwsh.exe", "resume", id}, true, ""},
		{"uuid in prompt ignored", []string{"traecli", "inspect " + id}, false, ""},
		{"exec subcommand ignored", []string{"traecli", "exec", "resume", id}, false, ""},
		{"resume last ignored", []string{"traecli", "resume", "--last"}, false, ""},
		{"app-server ignored", []string{"traecli", "app-server", "--listen", "unix:///tmp/trae.sock"}, false, ""},
		{"invalid id ignored", []string{"traecli", "resume", "not-a-valid-uuid"}, false, ""},
	}
	for _, tc := range resumeCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResumedIDFromArgs(tc.argv, tc.allowAnyProgram, managed, testIsShell); got != tc.want {
				t.Fatalf("ResumedIDFromArgs(%q, %v) = %q, want %q", tc.argv, tc.allowAnyProgram, got, tc.want)
			}
		})
	}

	serverCases := []struct {
		name string
		argv []string
		want bool
	}{
		{"traecli app-server", []string{"traecli", "app-server", "--listen", "unix:///tmp/trae.sock"}, true},
		{"traex with config flag", []string{"/opt/bin/traex", "-c", "model=x", "app-server"}, true},
		{"node app-server", []string{"node", "/opt/traecli/cli.js", "app-server", "--stdio"}, true},
		{"dedicated app-server binary", []string{"/opt/bin/trae-app-server", "--stdio"}, true},
		{"resume client", []string{"traecli", "resume", id}, false},
		{"prompt mentioning app-server", []string{"traecli", "fix app-server startup"}, false},
		{"positional after double dash", []string{"traecli", "--", "app-server"}, false},
	}
	for _, tc := range serverCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AppServerArgs(tc.argv); got != tc.want {
				t.Fatalf("AppServerArgs(%q) = %v, want %v", tc.argv, got, tc.want)
			}
		})
	}
}

func TestUnwrapRunnerRejectsInlineExecutionAndSkipsWrapperFlags(t *testing.T) {
	const id = testThreadMain
	managed := func(name string) bool { return filepath.Base(name) == "my-trae" }

	t.Run("inline eval, module, check, and stdin invocations never unwrap to trailing args", func(t *testing.T) {
		inlineCases := []struct {
			name string
			argv []string
		}{
			{"node -e", []string{"node", "-e", "console.log(1)", "traex", "resume", id}},
			{"node -e app-server", []string{"node", "-e", "console.log(1)", "traex", "app-server"}},
			{"node --eval", []string{"node", "--eval", "1+1", "traex", "resume", id}},
			{"node --eval=", []string{"node", "--eval=1+1", "traex", "app-server"}},
			{"node -p", []string{"node", "-p", "1+1", "traex", "resume", id}},
			{"node --print", []string{"node", "--print", "1+1", "traex", "app-server"}},
			{"node -pe combined", []string{"node", "-pe", "1+1", "traex", "app-server"}},
			{"node --check", []string{"node", "--check", "/opt/traecli/bin/traecli.js", "resume", id}},
			{"node -c syntax check", []string{"node", "-c", "/opt/traecli/bin/traecli.js", "app-server"}},
			{"node stdin dash", []string{"node", "-", "traex", "app-server"}},
			{"nodejs -e", []string{"nodejs", "-e", "1", "traex", "app-server"}},
			{"bun -e", []string{"bun", "-e", "1", "traex", "resume", id}},
			{"bun stdin dash", []string{"bun", "-", "traex", "app-server"}},
			{"deno eval", []string{"deno", "eval", "console.log(1)", "traex", "app-server"}},
			{"deno stdin dash", []string{"deno", "run", "-", "traex", "app-server"}},
			{"python3 -c", []string{"python3", "-c", "print(1)", "traex", "app-server"}},
			{"python3 -c resume", []string{"python3", "-c", "print(1)", "traex", "resume", id}},
			{"python3 -uc combined", []string{"python3", "-uc", "print(1)", "traex", "app-server"}},
			{"python3 -c attached", []string{"python3", "-cprint(1)", "traex", "app-server"}},
			{"python3 -m", []string{"python3", "-m", "http.server", "traex", "app-server"}},
			{"python3 -Bm combined", []string{"python3", "-Bm", "pytest", "traex", "resume", id}},
			{"python3 stdin dash", []string{"python3", "-", "traex", "app-server"}},
			{"python3.12 -c", []string{"python3.12", "-c", "print(1)", "traex", "app-server"}},
			{"env wrapping node -e", []string{"env", "NODE_ENV=test", "node", "-e", "1", "traex", "app-server"}},
			{"env wrapping python3 -c", []string{"env", "--unset", "FOO", "python3", "-c", "1", "traex", "resume", id}},
		}
		for _, tc := range inlineCases {
			t.Run(tc.name, func(t *testing.T) {
				if got := UnwrapRunner(tc.argv); len(got) != 0 {
					t.Fatalf("UnwrapRunner(%q) = %q, want nil/empty", tc.argv, got)
				}
				if AppServerArgs(tc.argv) {
					t.Fatalf("AppServerArgs(%q) = true, want false", tc.argv)
				}
				if got := ResumedIDFromArgs(tc.argv, true, managed, testIsShell); got != "" {
					t.Fatalf("ResumedIDFromArgs(%q) = %q, want empty", tc.argv, got)
				}
			})
		}
	})

	t.Run("wrapped TRAE invocations with value-taking runner flags unwrap cleanly", func(t *testing.T) {
		wrappedCases := []struct {
			name          string
			argv          []string
			wantFirst     string
			wantResume    string
			wantAppServer bool
		}{
			{
				name:       "env --unset",
				argv:       []string{"env", "--unset", "FOO", "traex", "resume", id},
				wantFirst:  "traex",
				wantResume: id,
			},
			{
				name:          "env --chdir",
				argv:          []string{"env", "--chdir", "/work", "traex", "app-server"},
				wantFirst:     "traex",
				wantAppServer: true,
			},
			{
				name:       "env combined -iu",
				argv:       []string{"env", "-iu", "FOO", "traecli", "resume", id},
				wantFirst:  "traecli",
				wantResume: id,
			},
			{
				name:       "env assignment after double dash",
				argv:       []string{"env", "--", "TRAE_HOME=/tmp/x", "traex", "resume", id},
				wantFirst:  "traex",
				wantResume: id,
			},
			{
				name:       "env preserves command path containing equals",
				argv:       []string{"env", "FOO=1", "/opt/a=b/traex", "resume", id},
				wantFirst:  "/opt/a=b/traex",
				wantResume: id,
			},
			{
				name:       "node --loader",
				argv:       []string{"node", "--loader", "./hook.mjs", "/opt/traecli/bin/traecli.js", "resume", id},
				wantFirst:  "/opt/traecli/bin/traecli.js",
				wantResume: id,
			},
			{
				name:          "node --env-file",
				argv:          []string{"node", "--env-file", ".env", "/opt/traecli/cli.js", "app-server"},
				wantFirst:     "/opt/traecli/cli.js",
				wantAppServer: true,
			},
			{
				name:       "nodejs binary with -C conditions",
				argv:       []string{"nodejs", "-C", "development", "/opt/traecli/bin/traecli.js", "resume", id},
				wantFirst:  "/opt/traecli/bin/traecli.js",
				wantResume: id,
			},
			{
				name:          "bun -c config file",
				argv:          []string{"bun", "-c", "bunfig.toml", "/opt/traecli/cli.js", "app-server"},
				wantFirst:     "/opt/traecli/cli.js",
				wantAppServer: true,
			},
			{
				name:          "deno run with allow flag and config",
				argv:          []string{"deno", "run", "--config", "deno.json", "--allow-all", "/opt/traecli/cli.js", "app-server"},
				wantFirst:     "/opt/traecli/cli.js",
				wantAppServer: true,
			},
			{
				name:       "python3 -W ignore and -X utf8",
				argv:       []string{"python3", "-W", "ignore", "-X", "utf8", "/opt/bin/traex", "resume", id},
				wantFirst:  "/opt/bin/traex",
				wantResume: id,
			},
			{
				name:          "nested env and node wrapper",
				argv:          []string{"env", "--unset", "DEBUG", "node", "--env-file", ".env", "/opt/traecli/cli.js", "app-server"},
				wantFirst:     "/opt/traecli/cli.js",
				wantAppServer: true,
			},
		}
		for _, tc := range wrappedCases {
			t.Run(tc.name, func(t *testing.T) {
				got := UnwrapRunner(tc.argv)
				if len(got) == 0 || got[0] != tc.wantFirst {
					t.Fatalf("UnwrapRunner(%q) = %q, want first %q", tc.argv, got, tc.wantFirst)
				}
				if gotID := ResumedIDFromArgs(tc.argv, false, managed, testIsShell); gotID != tc.wantResume {
					t.Fatalf("ResumedIDFromArgs(%q) = %q, want %q", tc.argv, gotID, tc.wantResume)
				}
				if gotSrv := AppServerArgs(tc.argv); gotSrv != tc.wantAppServer {
					t.Fatalf("AppServerArgs(%q) = %v, want %v", tc.argv, gotSrv, tc.wantAppServer)
				}
			})
		}
	})
}

func TestUnwrapRunnerProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		target := []string{"/opt/traecli/bin/traecli.js", "resume", testThreadMain}
		kind := rapid.SampledFrom([]string{"inline_node", "inline_python", "inline_deno", "wrapped_env_node", "wrapped_python"}).Draw(rt, "kind")
		switch kind {
		case "inline_node":
			bin := rapid.SampledFrom([]string{"node", "nodejs", "bun", "/usr/local/bin/node"}).Draw(rt, "bin")
			flags := []string{"-e", "-p", "-pe", "--eval", "--print", "--eval=1", "--print=1", "-"}
			if bin != "bun" {
				flags = append(flags, "-c", "--check")
			}
			flag := rapid.SampledFrom(flags).Draw(rt, "flag")
			argv := []string{bin, flag}
			if flag != "-" && !strings.Contains(flag, "=") {
				argv = append(argv, "console.log(1)")
			}
			argv = append(argv, target...)
			if got := UnwrapRunner(argv); len(got) != 0 {
				rt.Fatalf("inline JS %q unwrapped to %q", argv, got)
			}
			if AppServerArgs(append(slices.Clone(argv[:len(argv)-2]), "app-server")) {
				rt.Fatalf("inline JS falsely matched AppServerArgs: %q", argv)
			}
		case "inline_python":
			bin := rapid.SampledFrom([]string{"python", "python3", "python3.12", "/usr/bin/python3"}).Draw(rt, "bin")
			flag := rapid.SampledFrom([]string{"-c", "-m", "-uc", "-Bm", "-c1", "-mhttp.server", "-"}).Draw(rt, "flag")
			argv := []string{bin, flag}
			if flag == "-c" || flag == "-m" || flag == "-uc" || flag == "-Bm" {
				argv = append(argv, "code_or_mod")
			}
			argv = append(argv, target...)
			if got := UnwrapRunner(argv); len(got) != 0 {
				rt.Fatalf("inline Python %q unwrapped to %q", argv, got)
			}
		case "inline_deno":
			sub := rapid.SampledFrom([]string{"eval", "repl", "check", "test"}).Draw(rt, "sub")
			argv := []string{"deno", sub, "1", "traex", "app-server"}
			if got := UnwrapRunner(argv); len(got) != 0 {
				rt.Fatalf("inline Deno %q unwrapped to %q", argv, got)
			}
		case "wrapped_env_node":
			envOpt := rapid.SampledFrom([]string{"-u", "--unset", "-C", "--chdir", "-iu"}).Draw(rt, "envOpt")
			nodeOpt := rapid.SampledFrom([]string{"-r", "--require", "--import", "--loader", "--env-file", "-C", "--conditions"}).Draw(rt, "nodeOpt")
			useDD := rapid.Bool().Draw(rt, "useDD")
			argv := []string{"env", envOpt, "VAL"}
			if useDD {
				argv = append(argv, "--")
			}
			argv = append(argv, "FOO=bar", "node", nodeOpt, "mod.mjs")
			argv = append(argv, target...)
			got := UnwrapRunner(argv)
			if !slices.Equal(got, target) {
				rt.Fatalf("UnwrapRunner(%q) = %q, want %q", argv, got, target)
			}
		case "wrapped_python":
			opt := rapid.SampledFrom([]string{"-W", "-X", "--check-hash-based-pycs"}).Draw(rt, "opt")
			argv := []string{"python3", "-u", opt, "ignore", "/opt/bin/traex", "resume", testThreadMain}
			got := UnwrapRunner(argv)
			if !slices.Equal(got, []string{"/opt/bin/traex", "resume", testThreadMain}) {
				rt.Fatalf("UnwrapRunner(%q) = %q", argv, got)
			}
		}
	})
}
