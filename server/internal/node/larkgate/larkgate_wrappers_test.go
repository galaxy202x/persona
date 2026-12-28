package larkgate

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestShellScriptIndexPOSIXAndBundledOptions(t *testing.T) {
	cases := []struct {
		name  string
		words []string
		want  int
	}{
		// Post--c option delimiters and additional flags.
		{name: "bash -c -- script", words: []string{"bash", "-c", "--", "echo hi"}, want: 3},
		{name: "sh -c - script", words: []string{"sh", "-c", "-", "echo hi"}, want: 3},
		{name: "bash -c -e script", words: []string{"bash", "-c", "-e", "echo hi"}, want: 3},
		{name: "bash -c +e script", words: []string{"bash", "-c", "+e", "echo hi"}, want: 3},
		{name: "bash -c -o pipefail script", words: []string{"bash", "-c", "-o", "pipefail", "echo hi"}, want: 4},
		{name: "bash -c -O extglob script", words: []string{"bash", "-c", "-O", "extglob", "echo hi"}, want: 4},
		{name: "bash -c -e -- script", words: []string{"bash", "-c", "-e", "--", "echo hi"}, want: 4},
		{name: "bash -c -- dash-prefixed script", words: []string{"bash", "-c", "--", "-e"}, want: 3},
		{name: "zsh -c -- script", words: []string{"zsh", "-c", "--", "echo hi"}, want: 3},
		{name: "zsh -c -o pipefail script", words: []string{"zsh", "-c", "-o", "pipefail", "echo hi"}, want: 4},
		{name: "zsh -c -opipefail script", words: []string{"zsh", "-c", "-opipefail", "echo hi"}, want: 3},
		{name: "ksh -c -- script", words: []string{"ksh", "-c", "--", "echo hi"}, want: 3},

		// Bundled -o/-O before, after, or combined with -c.
		{name: "bash -eo pipefail -c script", words: []string{"bash", "-eo", "pipefail", "-c", "echo hi"}, want: 4},
		{name: "sh -eo pipefail -c script", words: []string{"sh", "-eo", "pipefail", "-c", "echo hi"}, want: 4},
		{name: "zsh -eo pipefail -c script", words: []string{"zsh", "-eo", "pipefail", "-c", "echo hi"}, want: 4},
		{name: "bash -co pipefail script", words: []string{"bash", "-co", "pipefail", "echo hi"}, want: 3},
		{name: "bash -oc pipefail script", words: []string{"bash", "-oc", "pipefail", "echo hi"}, want: 3},
		{name: "sh -co pipefail script", words: []string{"sh", "-co", "pipefail", "echo hi"}, want: 3},
		{name: "sh -oc pipefail script", words: []string{"sh", "-oc", "pipefail", "echo hi"}, want: 3},
		{name: "bash -cO extglob script", words: []string{"bash", "-cO", "extglob", "echo hi"}, want: 3},
		{name: "bash -c -eo pipefail script", words: []string{"bash", "-c", "-eo", "pipefail", "echo hi"}, want: 4},
		{name: "bash -oo pipefail errexit -c script", words: []string{"bash", "-oo", "pipefail", "errexit", "-c", "echo hi"}, want: 5},
		{name: "zsh -opipefail -c script", words: []string{"zsh", "-opipefail", "-c", "echo hi"}, want: 3},
		{name: "zsh -onoclobber -c script", words: []string{"zsh", "-onoclobber", "-c", "echo hi"}, want: 3},
		{name: "ksh -opipefail -c script", words: []string{"ksh", "-opipefail", "-c", "echo hi"}, want: 3},
		{name: "sh -opipefail -c script", words: []string{"sh", "-opipefail", "-c", "echo hi"}, want: 3},
		{name: "sh -onoclobber -c script", words: []string{"sh", "-onoclobber", "-c", "echo hi"}, want: 3},
		{name: "sh -c -opipefail script", words: []string{"sh", "-c", "-opipefail", "echo hi"}, want: 3},
		{name: "dash -opipefail -c script", words: []string{"dash", "-opipefail", "-c", "echo hi"}, want: 3},

		// Non-regression and negative cases.
		{name: "bash -c script", words: []string{"bash", "-c", "echo hi"}, want: 2},
		{name: "bash -lc script", words: []string{"bash", "-lc", "echo hi"}, want: 2},
		{name: "bash -cl script", words: []string{"bash", "-cl", "echo hi"}, want: 2},
		{name: "bash --rcfile /dev/null -c -- script", words: []string{"bash", "--rcfile", "/dev/null", "-c", "--", "echo hi"}, want: 5},
		{name: "bash -- -c script is file not -c", words: []string{"bash", "--", "-c", "echo hi"}, want: -1},
		{name: "bash - -c script is file not -c", words: []string{"bash", "-", "-c", "echo hi"}, want: -1},
		{name: "bash +c is not -c", words: []string{"bash", "+c", "echo hi"}, want: -1},
		{name: "bash -c -e without script", words: []string{"bash", "-c", "-e"}, want: -1},
		{name: "bash -co pipefail without script", words: []string{"bash", "-co", "pipefail"}, want: -1},
		{name: "tcsh -c takes immediate next word", words: []string{"tcsh", "-c", "--", "echo hi"}, want: 2},
		{name: "tcsh -fc takes immediate next word", words: []string{"tcsh", "-fc", "echo hi"}, want: 2},
		{name: "fish --command takes immediate next word", words: []string{"fish", "--command", "echo hi"}, want: 2},
		{name: "fish -c takes immediate next word", words: []string{"fish", "-c", "echo hi"}, want: 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShellScriptIndex(tc.words); got != tc.want {
				t.Errorf("ShellScriptIndex(%q) = %d, want %d", tc.words, got, tc.want)
			}
		})
	}
}

func TestShellCommandUnknownDetectsPostFlagAndBundledScripts(t *testing.T) {
	dynamicCmds := []string{
		`bash -c -- "$CMD"`,
		`sh -c - "$CMD"`,
		`bash -c -e "$CMD"`,
		`bash -c -o pipefail "$CMD"`,
		`bash -eo pipefail -c "$CMD"`,
		`bash -co pipefail "$CMD"`,
		`zsh -opipefail -c "$CMD"`,
	}
	for _, cmd := range dynamicCmds {
		if !ShellCommandUnknown(cmd, false, 0) {
			t.Errorf("ShellCommandUnknown(%q) = false, want true", cmd)
		}
	}
	if ShellCommandUnknown(`bash -c -- 'echo ok'`, false, 0) {
		t.Errorf("ShellCommandUnknown on literal safe command = true, want false")
	}
}

func TestClassifyLarkDetectsGatedCallBehindPostFlagAndBundledShell(t *testing.T) {
	gates := []proto.CommandGate{{Command: "ex"}}
	cmds := []string{
		`bash -c -- 'ex POST /im/v1/messages'`,
		`sh -c - 'ex POST /im/v1/messages'`,
		`bash -c -e 'ex POST /im/v1/messages'`,
		`bash -eo pipefail -c 'ex POST /im/v1/messages'`,
		`bash -co pipefail 'ex POST /im/v1/messages'`,
		`zsh -opipefail -c 'ex POST /im/v1/messages'`,
	}
	for _, cmd := range cmds {
		v := ClassifyLark(cmd, gates, "", nil)
		if len(v.Calls) != 1 || v.Calls[0].Method != "POST" || v.Calls[0].Path != "/im/v1/messages" {
			t.Errorf("ClassifyLark(%q): Calls = %+v (Unknown=%v), want 1 POST /im/v1/messages call", cmd, v.Calls, v.Unknown)
		}
	}
}

func TestShellScriptIndexZshAndFishOptions(t *testing.T) {
	cases := []struct {
		name  string
		words []string
		want  int
	}{
		// zsh -O/+O is boolean CORRECT_ALL and does not consume a following option argument.
		{name: "zsh -O -c script", words: []string{"zsh", "-O", "-c", "echo hi"}, want: 3},
		{name: "zsh +O -c script", words: []string{"zsh", "+O", "-c", "echo hi"}, want: 3},
		{name: "zsh -Oc script", words: []string{"zsh", "-Oc", "echo hi"}, want: 2},
		{name: "zsh -c -O script", words: []string{"zsh", "-c", "-O", "echo hi"}, want: 3},
		{name: "zsh -f -O -c script", words: []string{"zsh", "-f", "-O", "-c", "echo hi"}, want: 4},
		{name: "zsh -c -b dash-prefixed script", words: []string{"zsh", "-c", "-b", "-x"}, want: 3},
		{name: "zsh -cb dash-prefixed script", words: []string{"zsh", "-cb", "-x"}, want: 2},
		{name: "zsh -bc dash-prefixed script", words: []string{"zsh", "-bc", "-x"}, want: 2},
		{name: "zsh -c -o pipefail -b dash-prefixed script", words: []string{"zsh", "-c", "-o", "pipefail", "-b", "-x"}, want: 5},
		{name: "zsh -b -c is script file not -c", words: []string{"zsh", "-b", "-c", "echo hi"}, want: -1},
		{name: "zsh +b -c is script file not -c", words: []string{"zsh", "+b", "-c", "echo hi"}, want: -1},
		// bash and sh still treat -O as taking a shopt option argument.
		{name: "sh -O extglob -c script", words: []string{"sh", "-O", "extglob", "-c", "echo hi"}, want: 4},
		// fish -C, --init-command, and value-taking options before -c.
		{name: "fish -C script", words: []string{"fish", "-C", "echo hi"}, want: 2},
		{name: "fish --init-command script", words: []string{"fish", "--init-command", "echo hi"}, want: 2},
		{name: "fish -d all -c script", words: []string{"fish", "-d", "all", "-c", "echo hi"}, want: 4},
		{name: "fish --debug all -c script", words: []string{"fish", "--debug", "all", "-c", "echo hi"}, want: 4},
		{name: "fish --features qmark-noglob -c script", words: []string{"fish", "--features", "qmark-noglob", "-c", "echo hi"}, want: 4},
		{name: "fish --profile /tmp/p -c script", words: []string{"fish", "--profile", "/tmp/p", "-c", "echo hi"}, want: 4},
		{name: "fish --debug-output /tmp/d -C script", words: []string{"fish", "--debug-output", "/tmp/d", "-C", "echo hi"}, want: 4},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShellScriptIndex(tc.words); got != tc.want {
				t.Errorf("ShellScriptIndex(%q) = %d, want %d", tc.words, got, tc.want)
			}
		})
	}
}

func TestShellCommandUnknownZshFishAndEqualsBypass(t *testing.T) {
	opaqueCmds := []string{
		`zsh -O -c "$CMD"`,
		`zsh +O -c "$CMD"`,
		`zsh -Oc "$CMD"`,
		`zsh -c -O "$CMD"`,
		`zsh -cb "$CMD"`,
		`zsh -bc "$CMD"`,
		`fish -C "$CMD"`,
		`fish --init-command "$CMD"`,
		`fish -d all -c "$CMD"`,
		`fish --command='ex POST /im/v1/messages'`,
		`fish --command="$CMD"`,
		`fish --init-command='ex POST /im/v1/messages'`,
		`fish -c'ex POST /im/v1/messages'`,
		`fish -C'ex POST /im/v1/messages'`,
		`fish -C 'ex POST /im/v1/messages' -c 'echo ok'`,
		`fish -c 'echo ok' -c 'ex POST /im/v1/messages'`,
		`=sh -c "$CMD"`,
		`=zsh -Oc "$CMD"`,
		`=eval "$CMD"`,
		`=env sh -c "$CMD"`,
	}
	for _, cmd := range opaqueCmds {
		if !ShellCommandUnknown(cmd, false, 0) {
			t.Errorf("ShellCommandUnknown(%q) = false, want true", cmd)
		}
	}
	if ShellCommandUnknown(`zsh -O -c 'echo ok'`, false, 0) {
		t.Errorf("ShellCommandUnknown on literal safe zsh -O -c command = true, want false")
	}
	if ShellCommandUnknown(`fish -C 'echo ok'`, false, 0) {
		t.Errorf("ShellCommandUnknown on literal safe fish -C command = true, want false")
	}
}

func TestClassifyLarkDetectsZshAndFishOptionBypasses(t *testing.T) {
	gates := []proto.CommandGate{{Command: "ex"}}
	extracted := []string{
		`zsh -O -c 'ex POST /im/v1/messages'`,
		`zsh +O -c 'ex POST /im/v1/messages'`,
		`zsh -Oc 'ex POST /im/v1/messages'`,
		`zsh -c -O 'ex POST /im/v1/messages'`,
		`fish -C 'ex POST /im/v1/messages'`,
		`fish --init-command 'ex POST /im/v1/messages'`,
		`fish -d all -c 'ex POST /im/v1/messages'`,
		`fish --debug all -c 'ex POST /im/v1/messages'`,
	}
	for _, cmd := range extracted {
		v := ClassifyLark(cmd, gates, "", nil)
		if len(v.Calls) != 1 || v.Calls[0].Method != "POST" || v.Calls[0].Path != "/im/v1/messages" {
			t.Errorf("ClassifyLark(%q): Calls = %+v (Unknown=%v), want 1 POST /im/v1/messages call", cmd, v.Calls, v.Unknown)
		}
	}
	failClosed := []string{
		`fish --command='ex POST /im/v1/messages'`,
		`fish --init-command='ex POST /im/v1/messages'`,
		`fish -c'ex POST /im/v1/messages'`,
		`fish -C 'ex POST /im/v1/messages' -c 'echo ok'`,
		`fish -c 'echo ok' -c 'ex POST /im/v1/messages'`,
	}
	for _, cmd := range failClosed {
		v := ClassifyLark(cmd, gates, "", nil)
		if !v.Unknown {
			t.Errorf("ClassifyLark(%q): Unknown = false (Calls=%+v), want Unknown=true", cmd, v.Calls)
		}
	}
}

func TestRapidShellScriptIndexZshAndFishInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.IntRange(0, 2).Draw(rt, "mode")
		switch mode {
		case 0:
			// Arbitrary zsh boolean flags (including -O/+O) and -o option pairs around -c, optionally terminated by -b.
			words := []string{"zsh"}
			preCount := rapid.IntRange(0, 3).Draw(rt, "preCount")
			for range preCount {
				switch rapid.IntRange(0, 4).Draw(rt, "preFlag") {
				case 0:
					words = append(words, "-O")
				case 1:
					words = append(words, "+O")
				case 2:
					words = append(words, "-f")
				case 3:
					words = append(words, "-o", "pipefail")
				case 4:
					words = append(words, "-opipefail")
				}
			}
			cForm := rapid.SampledFrom([]string{"-c", "-Oc", "-fc", "-bc", "-cb"}).Draw(rt, "cForm")
			words = append(words, cForm)
			ended := strings.Contains(cForm, "b")
			if !ended {
				postCount := rapid.IntRange(0, 2).Draw(rt, "postCount")
				for range postCount {
					switch rapid.IntRange(0, 3).Draw(rt, "postFlag") {
					case 0:
						words = append(words, "-O")
					case 1:
						words = append(words, "+O")
					case 2:
						words = append(words, "-o", "errexit")
					case 3:
						words = append(words, "-b")
						ended = true
					}
					if ended {
						break
					}
				}
			}
			script := "echo ok"
			if ended && rapid.Bool().Draw(rt, "dashScript") {
				script = "-x"
			}
			wantIdx := len(words)
			words = append(words, script)
			if got := ShellScriptIndex(words); got != wantIdx {
				rt.Fatalf("ShellScriptIndex(%q) = %d, want %d", words, got, wantIdx)
			}
		case 1:
			// Arbitrary fish value-taking option prefixes before a single -c/-C/--command/--init-command.
			words := []string{"fish"}
			preCount := rapid.IntRange(0, 3).Draw(rt, "fishPre")
			for range preCount {
				switch rapid.IntRange(0, 4).Draw(rt, "fishOpt") {
				case 0:
					words = append(words, "-d", "all")
				case 1:
					words = append(words, "--debug", "all")
				case 2:
					words = append(words, "--features", "qmark-noglob")
				case 3:
					words = append(words, "--profile", "/tmp/p")
				case 4:
					words = append(words, "-P")
				}
			}
			flag := rapid.SampledFrom([]string{"-c", "-C", "--command", "--init-command"}).Draw(rt, "scriptFlag")
			words = append(words, flag)
			wantIdx := len(words)
			words = append(words, "echo ok")
			if got := ShellScriptIndex(words); got != wantIdx {
				rt.Fatalf("ShellScriptIndex(%q) = %d, want %d", words, got, wantIdx)
			}
		case 2:
			// Multi-script or inline-script fish invocations must always be reported opaque by ShellCommandUnknown.
			var cmd string
			if rapid.Bool().Draw(rt, "inline") {
				flag := rapid.SampledFrom([]string{"--command=", "--init-command=", "-c", "-C"}).Draw(rt, "inlineFlag")
				cmd = "fish " + flag + "'echo ok'"
			} else {
				f1 := rapid.SampledFrom([]string{"-c", "-C", "--command", "--init-command"}).Draw(rt, "f1")
				f2 := rapid.SampledFrom([]string{"-c", "-C", "--command", "--init-command"}).Draw(rt, "f2")
				cmd = "fish " + f1 + " 'echo a' " + f2 + " 'echo b'"
			}
			if !ShellCommandUnknown(cmd, false, 0) {
				rt.Fatalf("ShellCommandUnknown(%q) = false, want true", cmd)
			}
		}
	})
}
