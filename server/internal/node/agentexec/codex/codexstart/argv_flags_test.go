package codexstart

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestOwnProcessTerminatorAndAttachedShortFlags(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"attached -c config flag", []string{"codex", "-cmodel=o3"}, "-c"},
		{"attached -c with equals", []string{"codex", "-c=model=o3"}, "-c"},
		{"attached -p profile flag", []string{"codex", "-pprod"}, "-p"},
		{"attached -p with equals", []string{"codex", "-p=prod"}, "-p"},
		{"uppercase -C cd flag is not -c", []string{"codex", "-C/tmp/work"}, ""},
		{"config flag after -- terminator ignored", []string{"codex", "--", "-c", "model=o3"}, ""},
		{"attached short flag after -- terminator ignored", []string{"codex", "--", "-pprod"}, ""},
		{"long config flag after -- terminator ignored", []string{"codex", "--", "--profile=prod"}, ""},
		{"remote before -- still wins over config flag", []string{"codex", "-cmodel=o3", "--remote=ws://host"}, ""},
		{"remote after -- does not mask own-process flag before --", []string{"codex", "-cmodel=o3", "--", "--remote=ws://host"}, "-c"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := OwnProcess(tc.argv); got != tc.want {
				t.Fatalf("OwnProcess(%q) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
}

func TestWithoutDefaultModelAllSpellings(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		argv []string
		want []string
	}{
		{"--model=default", []string{"codex", "--model=default", "--yolo"}, []string{"codex", "--yolo"}},
		{"--model default", []string{"codex", "--model", "default", "--yolo"}, []string{"codex", "--yolo"}},
		{"-m default", []string{"codex", "-m", "default", "--yolo"}, []string{"codex", "--yolo"}},
		{"-m=default", []string{"codex", "-m=default", "--yolo"}, []string{"codex", "--yolo"}},
		{"-mdefault", []string{"codex", "-mdefault", "--yolo"}, []string{"codex", "--yolo"}},
		{"real model prefixed with default preserved", []string{"codex", "-mdefault-v2", "-m=default-v3"}, []string{"codex", "-mdefault-v2", "-m=default-v3"}},
		{"default placeholder after -- preserved", []string{"codex", "-mdefault", "--", "-m=default", "-mdefault", "--model", "default"}, []string{"codex", "--", "-m=default", "-mdefault", "--model", "default"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := WithoutDefaultModel(tc.argv); !slices.Equal(got, tc.want) {
				t.Fatalf("WithoutDefaultModel(%q) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
}

func TestRapidOwnProcessAndWithoutDefaultModel(t *testing.T) {
	t.Parallel()

	t.Run("flags after -- never trigger OwnProcess", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			flag := rapid.SampledFrom(ConfigFlags).Draw(rt, "flag")
			val := rapid.StringMatching(`[a-z0-9_=-]{1,10}`).Draw(rt, "val")
			trailing := []string{"--", flag, val, flag + val, flag + "=" + val}
			argv := append([]string{"codex", "--model", "gpt-5"}, trailing...)
			if got := OwnProcess(argv); got != "" {
				rt.Fatalf("OwnProcess(%q) = %q, want empty", argv, got)
			}
		})
	})

	t.Run("attached short config flags always detected before --", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			short := rapid.SampledFrom([]string{"-c", "-p"}).Draw(rt, "short")
			val := rapid.StringMatching(`[a-z][a-z0-9_=-]{0,10}`).Draw(rt, "val")
			sep := rapid.SampledFrom([]string{"", "="}).Draw(rt, "sep")
			argv := []string{"codex", short + sep + val}
			if got := OwnProcess(argv); got != short {
				rt.Fatalf("OwnProcess(%q) = %q, want %q", argv, got, short)
			}
		})
	})

	t.Run("WithoutDefaultModel strips all placeholder spellings before -- and preserves suffix", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			spellings := [][]string{
				{"--model=default"},
				{"--model", "default"},
				{"-m", "default"},
				{"-m=default"},
				{"-mdefault"},
			}
			chosen := rapid.SampledFrom(spellings).Draw(rt, "spelling")
			suffix := rapid.SampledFrom(spellings).Draw(rt, "suffix")
			argv := append([]string{"codex"}, chosen...)
			argv = append(argv, "--")
			argv = append(argv, suffix...)
			want := append([]string{"codex", "--"}, suffix...)
			if got := WithoutDefaultModel(argv); !slices.Equal(got, want) {
				rt.Fatalf("WithoutDefaultModel(%q) = %q, want %q", argv, got, want)
			}
		})
	})

	t.Run("PlanArgs rejects inline values on boolean flags", func(t *testing.T) {
		ports := NewPorts(func(string) int { return 0 }, func(string) (string, bool) { return "", false })
		rapid.Check(t, func(rt *rapid.T) {
			flag := rapid.SampledFrom([]string{
				"--yolo",
				"--dangerously-bypass-approvals-and-sandbox",
				"--no-alt-screen",
			}).Draw(rt, "flag")
			val := rapid.SampledFrom([]string{"", "false", "true", "0", "1", "never"}).Draw(rt, "val")
			argv := []string{"codex", flag + "=" + val}
			if plan := PlanArgs(argv, "/work", NewExecution("", "", ""), ports); plan.OK() {
				rt.Fatalf("PlanArgs(%q) unexpectedly accepted inline boolean value", argv)
			}
		})
	})
}

func TestPlanArgsRejectsInlineBooleanFlags(t *testing.T) {
	t.Parallel()

	ports := NewPorts(func(string) int { return 0 }, func(string) (string, bool) { return "", false })
	for _, argv := range [][]string{
		{"codex", "--yolo=false"},
		{"codex", "--yolo=true"},
		{"codex", "--yolo="},
		{"codex", "--dangerously-bypass-approvals-and-sandbox=false"},
		{"codex", "--no-alt-screen=false"},
		{"codex", "--no-alt-screen=1"},
	} {
		if plan := PlanArgs(argv, "/work", NewExecution("", "", ""), ports); plan.OK() {
			t.Errorf("PlanArgs(%q) = ok, want !ok", argv)
		}
	}

	// Bare boolean flags remain accepted.
	if plan := PlanArgs([]string{"codex", "--no-alt-screen", "--yolo"}, "/work", NewExecution("", "", ""), ports); !plan.OK() {
		t.Fatal("PlanArgs bare --no-alt-screen --yolo should remain ok")
	}
}

func TestBuildManagedLaunchArgvAttachedShortModelFlag(t *testing.T) {
	t.Parallel()

	stripModel := func(args []string) []string {
		out := make([]string, 0, len(args))
		for i := 0; i < len(args); i++ {
			if args[i] == "--" {
				out = append(out, args[i:]...)
				break
			}
			if args[i] == "-m" || args[i] == "--model" {
				if i+1 < len(args) && args[i+1] != "--" {
					i++
				}
				continue
			}
			if strings.HasPrefix(args[i], "--model=") || strings.HasPrefix(args[i], "-m=") {
				continue
			}
			out = append(out, args[i])
		}
		return out
	}

	cases := []struct {
		name     string
		args     []string
		respArgs []string
		want     []string
	}{
		{
			name:     "caller -m= overrides respModel and strips respArgs model",
			args:     []string{"-m=gpt-5", "--", "hello"},
			respArgs: []string{"-m", "launcher-model", "--"},
			want:     []string{"codex", "-m=gpt-5", "--", "hello"},
		},
		{
			name:     "caller attached -m overrides respModel and strips respArgs model",
			args:     []string{"-mgpt-5", "--", "hello"},
			respArgs: []string{"--model=launcher-model", "--"},
			want:     []string{"codex", "-mgpt-5", "--", "hello"},
		},
		{
			name:     "respArgs -m= suppresses duplicate respModel injection",
			args:     []string{"--", "hello"},
			respArgs: []string{"-m=launcher-model", "--"},
			want:     []string{"codex", "-m=launcher-model", "--", "hello"},
		},
		{
			name:     "respArgs attached -m suppresses duplicate respModel injection",
			args:     []string{"--", "hello"},
			respArgs: []string{"-mlauncher-model", "--"},
			want:     []string{"codex", "-mlauncher-model", "--", "hello"},
		},
		{
			name:     "attached -m after -- separator is prompt text, not a model flag",
			args:     []string{"--", "-m=not-a-flag"},
			respArgs: []string{"--"},
			want:     []string{"codex", "-m", "default-model", "--", "-m=not-a-flag"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BuildManagedLaunchArgv(
				"codex",
				tc.args,
				tc.respArgs,
				"",
				"default-model",
				stripModel,
				func(argv []string, _ int, _ string) []string { return argv },
				func([]string) []string { return nil },
				testCodexValueFlags,
				func() string { return "" },
			)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("BuildManagedLaunchArgv = %q, want %q", got, tc.want)
			}
		})
	}
}
