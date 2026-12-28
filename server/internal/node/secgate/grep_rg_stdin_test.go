package secgate

import (
	"testing"

	"pgregory.net/rapid"
)

func TestCheckRGChecksCwdWhenStdinConsumedByFlag(t *testing.T) {
	const sensitiveCwd = "/home/user"
	allowFile := func(arg, _ string, _ bool) bool { return arg != ".env" }
	denySensitiveCwd := func(arg, _ string, _ bool) bool { return arg != sensitiveCwd }

	// When piped stdin is consumed by -f / --file / --ignore-file with "-", ripgrep
	// falls back to recursively searching baseCwd instead of stdin. Layer 3 must
	// therefore check allowSearchPath(baseCwd, baseCwd, true) even when pipedIn is true.
	mustDenyOnSensitiveCwd := [][]string{
		{"-f", "-"},
		{"-f-"},
		{"-if-"},
		{"--file", "-"},
		{"--file=-"},
		{"--ignore-file", "-", "secret"},
		{"--ignore-file=-", "secret"},
		{"-f", "-", "-"},
	}
	for _, args := range mustDenyOnSensitiveCwd {
		searchChecked := false
		searchFn := func(arg, base string, rec bool) bool {
			searchChecked = true
			return denySensitiveCwd(arg, base, rec)
		}
		if CheckRG(args, sensitiveCwd, true, allowFile, searchFn) {
			t.Errorf("CheckRG(%q, pipedIn=true) = true on sensitive cwd, want false", args)
		}
		if !searchChecked {
			t.Errorf("CheckRG(%q, pipedIn=true) did not invoke allowSearchPath on baseCwd", args)
		}
	}

	// On an allowed cwd, the same commands remain permitted.
	allowAll := func(string, string, bool) bool { return true }
	for _, args := range mustDenyOnSensitiveCwd {
		if !CheckRG(args, "/work/safe", true, allowAll, allowAll) {
			t.Errorf("CheckRG(%q, pipedIn=true) = false on safe cwd, want true", args)
		}
	}

	// Ordinary piped filtering that does NOT consume stdin via flag still skips cwd search.
	if !CheckRG([]string{"pattern"}, sensitiveCwd, true, allowFile, denySensitiveCwd) {
		t.Errorf("CheckRG([pattern], pipedIn=true) = false, want true when stdin is not consumed by a flag")
	}
}

func TestRapidCheckRGStdinConsumedAlwaysGuardsImplicitCwd(t *testing.T) {
	flagForms := rapid.SampledFrom([][]string{
		{"-f", "-"},
		{"-f-"},
		{"-if-"},
		{"--file", "-"},
		{"--file=-"},
		{"--ignore-file", "-"},
		{"--ignore-file=-"},
	})
	extraFlags := rapid.SampledFrom([][]string{
		{"-i"},
		{"-n"},
		{"--hidden"},
		{"--no-ignore"},
		{"-C", "2"},
		{"-e", "needle"},
	})

	rapid.Check(t, func(t *rapid.T) {
		var args []string
		stdinConsumed := rapid.Bool().Draw(t, "stdinConsumed")
		consumesPattern := false
		if stdinConsumed {
			f := flagForms.Draw(t, "stdinFlag")
			args = append(args, f...)
			if f[0] != "--ignore-file" && f[0] != "--ignore-file=-" {
				consumesPattern = true
			}
		}
		nExtra := rapid.IntRange(0, 2).Draw(t, "nExtra")
		for i := 0; i < nExtra; i++ {
			ef := extraFlags.Draw(t, "extra")
			if ef[0] == "-e" {
				consumesPattern = true
			}
			args = append(args, ef...)
		}
		if !consumesPattern {
			args = append(args, "needle")
		}
		pipedIn := rapid.Bool().Draw(t, "pipedIn")
		cwdAllowed := rapid.Bool().Draw(t, "cwdAllowed")

		var checkedArgs []string
		got := CheckRG(
			args,
			"/cwd",
			pipedIn,
			func(string, string, bool) bool { return true },
			func(arg, _ string, rec bool) bool {
				checkedArgs = append(checkedArgs, arg)
				if !rec {
					t.Fatalf("expected recursive=true for rg search check on %q", arg)
				}
				return cwdAllowed
			},
		)
		needsCwdCheck := !pipedIn || stdinConsumed
		if needsCwdCheck {
			if len(checkedArgs) == 0 {
				t.Fatalf("args=%q pipedIn=%v: allowSearchPath was not called for implicit cwd", args, pipedIn)
			}
			if got != cwdAllowed {
				t.Fatalf("args=%q pipedIn=%v cwdAllowed=%v: got %v, want %v", args, pipedIn, cwdAllowed, got, cwdAllowed)
			}
		} else if !got {
			t.Fatalf("args=%q pipedIn=true without stdin-consuming flag: got false, want true", args)
		}
	})
}
