package codexdiscovery_test

import (
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
)

func TestScriptInArgvJSAndShellFlags(t *testing.T) {
	dir := t.TempDir()
	codexJS := filepath.Join(dir, "codex.js")
	codexMJS := filepath.Join(dir, "codex.mjs")
	codexCJS := filepath.Join(dir, "codex.cjs")
	codexBin := filepath.Join(dir, "codex")
	preload := filepath.Join(dir, "preload.js")
	for _, p := range []string{codexJS, codexMJS, codexCJS, codexBin, preload} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name string
		argv []string
		want string
	}{
		{
			name: "node with -r preload before codex.js",
			argv: []string{"/usr/local/bin/node", "-r", preload, codexJS, "resume"},
			want: codexJS,
		},
		{
			name: "node with --require and --import before codex.mjs",
			argv: []string{"/usr/local/bin/node", "--require", preload, "--import", "file:///loader.mjs", codexMJS},
			want: codexMJS,
		},
		{
			name: "nodejs with attached -r value before codex.cjs",
			argv: []string{"/usr/bin/nodejs", "-r" + preload, codexCJS},
			want: codexCJS,
		},
		{
			name: "bun with --preload before codex.js",
			argv: []string{"/usr/local/bin/bun", "--preload", preload, codexJS},
			want: codexJS,
		},
		{
			name: "node with bundled -pe inline eval must be rejected",
			argv: []string{"/usr/local/bin/node", "-pe", codexJS},
			want: "",
		},
		{
			name: "node with --eval= inline flag must be rejected",
			argv: []string{"/usr/local/bin/node", "--eval=1", codexJS},
			want: "",
		},
		{
			name: "node after -- treats next arg literally (not as flag)",
			argv: []string{"/usr/local/bin/node", "--", "-v", codexJS},
			want: "",
		},
		{
			name: "bash with -o pipefail before codex script",
			argv: []string{"/bin/bash", "-o", "pipefail", codexBin, "resume"},
			want: codexBin,
		},
		{
			name: "sh with bundled -euo pipefail before codex script",
			argv: []string{"/bin/sh", "-euo", "pipefail", codexBin},
			want: codexBin,
		},
		{
			name: "bash with --rcfile before codex script",
			argv: []string{"/bin/bash", "--rcfile", preload, codexBin},
			want: codexBin,
		},
		{
			name: "sh with bundled -ec inline command must be rejected",
			argv: []string{"/bin/sh", "-ec", codexBin},
			want: "",
		},
		{
			name: "sh after -- treats next arg literally (not as flag)",
			argv: []string{"/bin/sh", "--", "-x", codexBin},
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexdiscovery.ScriptInArgv(tc.argv); got != tc.want {
				t.Fatalf("ScriptInArgv(%q) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
}

func TestJSRuntimeScriptIndexBundledAndBunPreload(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
	}{
		{
			name: "bun --preload skips preload argument",
			args: []string{"bun", "--preload", "./setup.js", "/opt/codex/bin/codex.js", "app-server"},
			want: 3,
		},
		{
			name: "node -pe rejects inline print-eval",
			args: []string{"node", "-pe", "1+1", "/opt/codex/bin/codex.js"},
			want: -1,
		},
		{
			name: "node -ep rejects inline eval-print",
			args: []string{"node", "-ep", "1+1", "/opt/codex/bin/codex.js"},
			want: -1,
		},
		{
			name: "node attached -rpreload.js still locates script",
			args: []string{"node", "-rpreload.js", "/opt/codex/bin/codex.js"},
			want: 2,
		},
		{
			name: "node attached -Cproduction still locates script",
			args: []string{"node", "-Cproduction", "/opt/codex/bin/codex.js"},
			want: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexdiscovery.JSRuntimeScriptIndex(tc.args); got != tc.want {
				t.Fatalf("JSRuntimeScriptIndex(%q) = %d, want %d", tc.args, got, tc.want)
			}
		})
	}
}

func TestNoProjectEffortBOMAndSingleQuotedProfile(t *testing.T) {
	home := t.TempDir()
	cases := []struct {
		name string
		cfg  string
		want bool
	}{
		{name: "utf8 bom profile", cfg: "\ufeffprofile = \"fast\"\n", want: false},
		{name: "single quoted profile", cfg: "'profile' = \"fast\"\n", want: false},
		{name: "double quoted profile with bom", cfg: "\ufeff\"profile\" = \"fast\"\n", want: false},
		{name: "unrelated key with bom", cfg: "\ufeffmodel = \"gpt-5.5\"\n", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			if err := os.WriteFile(filepath.Join(project, ".git"), []byte("gitdir: /tmp/x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			dotCodex := filepath.Join(project, ".codex")
			if err := os.MkdirAll(dotCodex, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dotCodex, "config.toml"), []byte(tc.cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := codexdiscovery.NoProjectEffort(project, home); got != tc.want {
				t.Fatalf("NoProjectEffort(%q) = %v, want %v", tc.cfg, got, tc.want)
			}
		})
	}
}

func TestRapidScriptInArgvOptionValueFlags(t *testing.T) {
	dir := t.TempDir()
	codexJS := filepath.Join(dir, "codex.mjs")
	codexBin := filepath.Join(dir, "codex")
	for _, p := range []string{codexJS, codexBin} {
		if err := os.WriteFile(p, []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		isJS := rapid.Bool().Draw(rt, "isJS")
		nFlags := rapid.IntRange(0, 4).Draw(rt, "nFlags")
		if isJS {
			runtimeBin := rapid.SampledFrom([]string{"/usr/bin/node", "/usr/bin/nodejs", "/usr/local/bin/bun"}).Draw(rt, "rt")
			argv := []string{runtimeBin}
			for i := 0; i < nFlags; i++ {
				switch rapid.IntRange(0, 3).Draw(rt, "flagKind") {
				case 0:
					argv = append(argv, "--no-warnings")
				case 1:
					flag := rapid.SampledFrom([]string{"-r", "--require", "--import", "--preload", "--env-file", "-C"}).Draw(rt, "valFlag")
					argv = append(argv, flag, "./dep.js")
				case 2:
					argv = append(argv, "--require=./dep.js")
				default:
					argv = append(argv, "-r./dep.js")
				}
			}
			if rapid.Bool().Draw(rt, "dashDash") {
				argv = append(argv, "--")
			}
			argv = append(argv, codexJS, "resume")
			if got := codexdiscovery.ScriptInArgv(argv); got != codexJS {
				rt.Fatalf("ScriptInArgv(%q) = %q, want %q", argv, got, codexJS)
			}
			return
		}
		shellBin := rapid.SampledFrom([]string{"/bin/sh", "/bin/bash", "/bin/zsh", "/bin/dash"}).Draw(rt, "shell")
		argv := []string{shellBin}
		for i := 0; i < nFlags; i++ {
			switch rapid.IntRange(0, 3).Draw(rt, "shFlag") {
			case 0:
				argv = append(argv, "-e")
			case 1:
				argv = append(argv, "-o", "pipefail")
			case 2:
				argv = append(argv, "-euo", "errexit")
			default:
				argv = append(argv, "+o", "noglob")
			}
		}
		if rapid.Bool().Draw(rt, "dashDash") {
			argv = append(argv, "--")
		}
		argv = append(argv, codexBin, "resume")
		if got := codexdiscovery.ScriptInArgv(argv); got != codexBin {
			rt.Fatalf("ScriptInArgv(%q) = %q, want %q", argv, got, codexBin)
		}
	})
}
