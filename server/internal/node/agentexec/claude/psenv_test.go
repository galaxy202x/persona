// White-box rule tests moved from the node root package; the PS-env
// process parser tests move with the pure parser core they cover.

package claude

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestParsePSEnv(t *testing.T) {
	out := ParsePSEnv("" +
		"  101 /home/me/.local/bin/claude --settings /p/a/settings.json --mcp-config /h/.persona/mcp.json --allowedTools x TERM=xterm CLAUDE_CONFIG_DIR=/p/a SHELL=/bin/zsh\n" +
		"  102 claude --resume x HOME=/home/me\n" + // the default directory: kept for its command line (offlauncher.go)
		"  103 node /usr/lib/node_modules/@anthropic-ai/claude-code/cli.js CLAUDE_CONFIG_DIR=/p/b\n" +
		"  104 /bin/zsh -c run CLAUDE_CONFIG_DIR=/p/c\n" + // a shell a claude started: not claude
		"garbage\n")
	want := map[int]ProcEnv{
		101: {ConfigDir: "/p/a", Cmd: true, MCPConfig: "/h/.persona/mcp.json", Settings: "/p/a/settings.json"}, // its --settings (#22771)
		102: {Cmd: true},
		103: {ConfigDir: "/p/b", Cmd: true},
	}
	if len(out) != len(want) || out[101] != want[101] || out[102] != want[102] || out[103] != want[103] {
		t.Fatalf("got %v", out)
	}
}

func TestParsePSEnvChecked(t *testing.T) {
	if _, complete := ParsePSEnvChecked("  101 claude CLAUDE_CONFIG_DIR=/p/a\n"); !complete {
		t.Fatal("a well-formed process line made the scan incomplete")
	}
	if _, complete := ParsePSEnvChecked("  101 claude CLAUDE_CONFIG_DIR=/p/a\ngarbage\n"); complete {
		t.Fatal("an unparsed non-empty line was treated as complete")
	}
}

func TestParsePSEnvLauncherVars(t *testing.T) {
	out := ParsePSEnv("" +
		"  201 claude --resume x ANTHROPIC_BASE_URL=https://gw.example.com/api ANTHROPIC_MODEL=model-a HOME=/home/me\n" +
		"  202 claude ANTHROPIC_BASE_URL=https://gw.example.com/api CLAUDE_CONFIG_DIR=/p/a\n" +
		"  203 claude MY_ANTHROPIC_MODEL=nope HOME=/home/me\n" + // another variable's suffix: not ours
		"  204 /bin/zsh ANTHROPIC_MODEL=model-a\n") // not claude
	want := map[int]ProcEnv{
		201: {BaseURL: "https://gw.example.com/api", Model: "model-a", Cmd: true},
		202: {ConfigDir: "/p/a", BaseURL: "https://gw.example.com/api", Cmd: true},
		203: {Cmd: true},
	}
	if len(out) != len(want) || out[201] != want[201] || out[202] != want[202] || out[203] != want[203] {
		t.Fatalf("got %v", out)
	}
	// /proc/<pid>/environ is NUL-separated.
	if e := ParseProcEnv("HOME=/h\x00ANTHROPIC_MODEL=model-b\x00ANTHROPIC_BASE_URL=https://other.example.com\x00"); e != (ProcEnv{BaseURL: "https://other.example.com", Model: "model-b"}) {
		t.Fatalf("environ: %+v", e)
	}
}

func TestParseProcEnvPreservesSpacesAndIgnoresEmbeddedMatches(t *testing.T) {
	// NUL-separated /proc/<pid>/environ preserves spaces and ignores embedded KEY=VALUE inside other vars.
	nulEnv := strings.Join([]string{
		"CMD=env CLAUDE_CONFIG_DIR=/tmp/wrong ANTHROPIC_BASE_URL=http://wrong claude",
		"CLAUDE_CONFIG_DIR=/Users/Jane Doe/My Claude Config",
		"ANTHROPIC_BASE_URL=https://gw.example.com/v1",
		"ANTHROPIC_MODEL=claude-sonnet-4",
		"CLAUDE_CODE_USE_VERTEX=true",
		"HOME=/Users/Jane Doe",
	}, "\x00") + "\x00"
	got := ParseProcEnv(nulEnv)
	want := ProcEnv{
		ConfigDir: "/Users/Jane Doe/My Claude Config",
		BaseURL:   "https://gw.example.com/v1",
		Model:     "claude-sonnet-4",
		Vertex:    true,
	}
	if got != want {
		t.Fatalf("ParseProcEnv(NUL) = %+v, want %+v", got, want)
	}

	// Space/tab-separated ps -E preserves spaces in CLAUDE_CONFIG_DIR up to the next env assignment.
	psLine := "  301 claude --resume x CLAUDE_CONFIG_DIR=/Users/Jane Doe/My Claude Config\tANTHROPIC_MODEL=claude-opus-4 PATH=/usr/bin\n"
	out := ParsePSEnv(psLine)
	wantPS := ProcEnv{
		ConfigDir: "/Users/Jane Doe/My Claude Config",
		Model:     "claude-opus-4",
		Cmd:       true,
	}
	if out[301] != wantPS {
		t.Fatalf("ParsePSEnv(spaces + tab) = %+v, want %+v", out[301], wantPS)
	}
}

func TestParsePSEnvMCPConfigStopsBeforeEnvAndSupportsEquals(t *testing.T) {
	out := ParsePSEnv("" +
		"  401 /usr/local/bin/claude --mcp-config /Users/Jane Doe/.persona/mcp.json TERM=xterm CLAUDE_CONFIG_DIR=/p/a SHELL=/bin/zsh\n" +
		"  402 claude --mcp-config=/p/one.json --mcp-config /p/two.json -- --mcp-config /p/ignored.json HOME=/h\n")
	if got := out[401]; got.MCPConfig != "/Users/Jane Doe/.persona/mcp.json" || got.ConfigDir != "/p/a" {
		t.Fatalf("401 = %+v, want MCPConfig=/Users/Jane Doe/.persona/mcp.json ConfigDir=/p/a", got)
	}
	if got := out[402]; got.MCPConfig != "/p/one.json\x00/p/two.json" {
		t.Fatalf("402 MCPConfig = %q, want %q", got.MCPConfig, "/p/one.json\x00/p/two.json")
	}
}

func TestRapidParseProcEnvNULRoundTrip(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		seg := rapid.StringMatching(`[A-Za-z0-9._-]+`)
		cfgDir := "/" + seg.Draw(rt, "d1") + " " + seg.Draw(rt, "d2") + "/" + seg.Draw(rt, "d3")
		baseURL := "https://" + seg.Draw(rt, "host") + ".example.com/" + seg.Draw(rt, "path")
		model := seg.Draw(rt, "model")
		decoy := "CMD=env CLAUDE_CONFIG_DIR=/decoy/path ANTHROPIC_MODEL=decoy claude"
		entries := []string{
			decoy,
			"CLAUDE_CONFIG_DIR=" + cfgDir,
			"ANTHROPIC_BASE_URL=" + baseURL,
			"ANTHROPIC_MODEL=" + model,
		}
		got := ParseProcEnv(strings.Join(entries, "\x00") + "\x00")
		if got.ConfigDir != cfgDir || got.BaseURL != baseURL || got.Model != model {
			rt.Fatalf("ParseProcEnv mismatch: got=%+v want=(%q, %q, %q)", got, cfgDir, baseURL, model)
		}
	})
}

func TestRapidParsePSEnvSpacePathsAndMCPConfig(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		seg := rapid.StringMatching(`[A-Za-z0-9._]+`)
		cfgDir := "/" + seg.Draw(rt, "c1") + " " + seg.Draw(rt, "c2")
		mcpPath := "/" + seg.Draw(rt, "m1") + " " + seg.Draw(rt, "m2") + "/mcp.json"
		model := seg.Draw(rt, "model")
		sep := rapid.SampledFrom([]string{" ", "\t"}).Draw(rt, "sep")
		flagForm := rapid.SampledFrom([]string{" --mcp-config ", " --mcp-config="}).Draw(rt, "flag")
		line := "  505 /usr/local/bin/claude" + flagForm + mcpPath + sep + "CLAUDE_CONFIG_DIR=" + cfgDir + sep + "ANTHROPIC_MODEL=" + model + " HOME=/h\n"
		out := ParsePSEnv(line)
		got, ok := out[505]
		if !ok || got.ConfigDir != cfgDir || got.MCPConfig != mcpPath || got.Model != model {
			rt.Fatalf("ParsePSEnv(%q) = %+v (ok=%v), want cfg=%q mcp=%q model=%q", line, got, ok, cfgDir, mcpPath, model)
		}
	})
}
