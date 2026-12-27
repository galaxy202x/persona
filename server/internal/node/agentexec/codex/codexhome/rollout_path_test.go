package codexhome_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"pgregory.net/rapid"
)

func mustSymlink(t testing.TB, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable on windows: %v", err)
		}
		t.Fatalf("os.Symlink(%q, %q): %v", target, link, err)
	}
}

func TestAssistantRolloutIn(t *testing.T) {
	home := t.TempDir()
	sessionsFile := filepath.Join(home, "sessions", "2026", "12", "14", "rollout-test.jsonl")
	archivedFile := filepath.Join(home, "archived_sessions", "rollout-old.jsonl")
	otherFile := filepath.Join(home, "other", "rollout-test.jsonl")
	outsideFile := filepath.Join(t.TempDir(), "sessions", "rollout-test.jsonl")

	for _, p := range []string{sessionsFile, archivedFile, otherFile, outsideFile} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if !codexhome.AssistantRolloutIn(home, sessionsFile) {
		t.Fatalf("sessions rollout rejected: %s", sessionsFile)
	}
	if !codexhome.AssistantRolloutIn(home, archivedFile) {
		t.Fatalf("archived_sessions rollout rejected: %s", archivedFile)
	}
	if codexhome.AssistantRolloutIn(home, otherFile) {
		t.Fatalf("non-session subdir accepted: %s", otherFile)
	}
	if codexhome.AssistantRolloutIn(home, outsideFile) {
		t.Fatalf("outside path accepted: %s", outsideFile)
	}
	if codexhome.AssistantRolloutIn(home, "") {
		t.Fatal("empty path accepted")
	}
	if codexhome.AssistantRolloutIn("", filepath.Join("sessions", "rollout-test.jsonl")) {
		t.Fatal("empty home accepted relative sessions rollout")
	}
}

func TestAssistantRolloutInSymlinkAndDotDotContainment(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(realBase, "home")
	aliasHome := filepath.Join(realBase, "home-link")
	outside := filepath.Join(realBase, "outside")
	outsideDeep := filepath.Join(outside, "deep")
	for _, d := range []string{
		filepath.Join(home, "sessions", "2026"),
		filepath.Join(home, "archived_sessions"),
		outsideDeep,
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "sessions", "2026", "ok.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mustSymlink(t, home, aliasHome)
	mustSymlink(t, outsideDeep, filepath.Join(home, "sessions", "escape_deep"))
	mustSymlink(t, filepath.Join(outside, "missing"), filepath.Join(home, "sessions", "dangling_escape"))
	mustSymlink(t, filepath.Join(home, "sessions", "future"), filepath.Join(home, "sessions", "dangling_in"))
	mustSymlink(t, "loop_b", filepath.Join(home, "sessions", "loop_a"))
	mustSymlink(t, "loop_a", filepath.Join(home, "sessions", "loop_b"))

	sep := string(filepath.Separator)
	cases := []struct {
		name string
		home string
		path string
		want bool
	}{
		{"canonical rollout against symlinked home", aliasHome, filepath.Join(home, "sessions", "2026", "ok.jsonl"), true},
		{"nonexistent rollout under dangling in-scope symlink", aliasHome, filepath.Join(home, "sessions", "dangling_in", "new.jsonl"), true},
		{"dot-dot after escaping symlink rejected (no lexical collapse)", home, filepath.Join(home, "sessions") + sep + "escape_deep" + sep + ".." + sep + "secret.jsonl", false},
		{"dangling escaping symlink rejected", home, filepath.Join(home, "sessions", "dangling_escape", "new.jsonl"), false},
		{"dot-dot after dangling symlink fails closed", home, filepath.Join(home, "sessions") + sep + "dangling_in" + sep + ".." + sep + "2026" + sep + "ok.jsonl", false},
		{"symlink loop fails closed", home, filepath.Join(home, "sessions", "loop_a", "x.jsonl"), false},
		{"nul byte fails closed", home, filepath.Join(home, "sessions", "2026", "a\x00b.jsonl"), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexhome.AssistantRolloutIn(tc.home, tc.path); got != tc.want {
				t.Fatalf("AssistantRolloutIn(%q, %q) = %v, want %v", tc.home, tc.path, got, tc.want)
			}
		})
	}
}

func TestRapidAssistantRolloutInContainment(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(realBase, "home")
	aliasHome := filepath.Join(realBase, "alias-home")
	outside := filepath.Join(realBase, "outside")
	for _, d := range []string{filepath.Join(home, "sessions"), filepath.Join(home, "archived_sessions"), outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mustSymlink(t, home, aliasHome)
	mustSymlink(t, outside, filepath.Join(home, "sessions", "escape"))
	mustSymlink(t, filepath.Join(outside, "future"), filepath.Join(home, "archived_sessions", "dangling_out"))

	leafGen := rapid.StringMatching(`rollout-[a-z0-9]{1,6}\.jsonl`)
	rapid.Check(t, func(rt *rapid.T) {
		h := rapid.SampledFrom([]string{home, aliasHome}).Draw(rt, "home")
		leaf := leafGen.Draw(rt, "leaf")
		route := rapid.IntRange(0, 4).Draw(rt, "route")
		var target string
		var want bool
		switch route {
		case 0:
			target, want = filepath.Join(home, "sessions", leaf), true
		case 1:
			target, want = filepath.Join(aliasHome, "archived_sessions", leaf), true
		case 2:
			target, want = filepath.Join(home, "sessions", "escape", leaf), false
		case 3:
			target, want = filepath.Join(aliasHome, "archived_sessions", "dangling_out", leaf), false
		case 4:
			target, want = filepath.Join(home, "other", leaf), false
		}
		if got := codexhome.AssistantRolloutIn(h, target); got != want {
			rt.Fatalf("route=%d AssistantRolloutIn(%q, %q) = %v, want %v", route, h, target, got, want)
		}
	})
}
