package codexdesktop

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"pgregory.net/rapid"
)

func TestMatchProjectDeterministicTieBreakAndPathNormalization(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sub := filepath.Join(root, "pkg")

	projects := map[string]appdb.CodexAppProject{
		"p-zeta":  appdb.NewCodexAppProject("Zeta", []string{root}),
		"p-alpha": appdb.NewCodexAppProject("Alpha", []string{root}),
		"p-empty": appdb.NewCodexAppProject("", []string{root, ""}),
		"p-beta":  appdb.NewCodexAppProject("Beta", []string{root}),
	}
	// Run enough iterations that Go's randomized map iteration would hit multiple winners if non-deterministic.
	for i := 0; i < 64; i++ {
		gotID, gotName := MatchProject(nil, projects, "t1", sub)
		if gotID != "p-alpha" || gotName != "Alpha" {
			t.Fatalf("iter %d: MatchProject = (%q, %q), want (p-alpha, Alpha)", i, gotID, gotName)
		}
	}

	// Empty cwd must not match an empty root path turned into ".".
	if gotID, gotName := MatchProject(nil, map[string]appdb.CodexAppProject{
		"p-blank": appdb.NewCodexAppProject("Blank", []string{""}),
	}, "t1", ""); gotID != "" || gotName != "" {
		t.Fatalf("MatchProject(empty cwd) = (%q, %q), want empty", gotID, gotName)
	}

	// Windows extended-length prefix on cwd must normalize the same as root.
	winProjects := map[string]appdb.CodexAppProject{
		"p-win": appdb.NewCodexAppProject("Win", []string{`\\?\` + root}),
	}
	if gotID, gotName := MatchProject(nil, winProjects, "t1", `\\?\`+sub); gotID != "p-win" || gotName != "Win" {
		t.Fatalf("MatchProject(extended cwd) = (%q, %q), want (p-win, Win)", gotID, gotName)
	}
}

func TestFolderIndexMatchesTrailingSlashAndUncleanedPaths(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		realRoot = root
	}
	projects := map[string]appdb.CodexAppProject{
		"p1": appdb.NewCodexAppProject("Workspace", []string{realRoot}),
	}
	idx := NewFolderIndex([]string{"p1"}, projects)

	dirty := realRoot + string(filepath.Separator)
	if got := idx.Name(dirty); got != "Workspace" {
		t.Fatalf("FolderIndex.Name(%q) = %q, want Workspace", dirty, got)
	}
	if got := idx.Place(dirty); got != 1 {
		t.Fatalf("FolderIndex.Place(%q) = %d, want 1", dirty, got)
	}
	if got := FolderKey(""); got != "" {
		t.Fatalf("FolderKey(\"\") = %q, want empty", got)
	}
}

func TestVerifyEditEntriesBoundsChecksTarget(t *testing.T) {
	t.Parallel()

	// Empty queue + target 0 must return changed=true rather than panicking.
	if changed, unsupported := VerifyEditEntries(nil, nil, 0); !changed || unsupported {
		t.Fatalf("VerifyEditEntries(nil, nil, 0) = (%v, %v), want (true, false)", changed, unsupported)
	}
	entries := []QueueItem{{id: "id-1", input: []queueInput{{Type: "text", Text: "hello"}}}}
	for _, bad := range []int{-1, 1, 99} {
		if changed, unsupported := VerifyEditEntries(entries, []string{"hello"}, bad); !changed || unsupported {
			t.Fatalf("VerifyEditEntries(target=%d) = (%v, %v), want (true, false)", bad, changed, unsupported)
		}
	}
	if got := RemainingEditTexts([]string{"a", "b"}, []int{-1, 1, 5}); len(got) != 1 || got[0] != "b" {
		t.Fatalf("RemainingEditTexts out-of-range keep = %v, want [b]", got)
	}
}

func TestRapidMatchProjectIsDeterministicAcrossCalls(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 6).Draw(rt, "n")
		projects := make(map[string]appdb.CodexAppProject, n)
		for i := 0; i < n; i++ {
			id := rapid.StringMatching(`p[0-9]{1,3}`).Draw(rt, "id")
			name := rapid.SampledFrom([]string{"", "Alpha", "Beta", "Gamma", "Delta"}).Draw(rt, "name")
			projects[id] = appdb.NewCodexAppProject(name, []string{root})
		}
		sub := filepath.Join(root, "child")
		firstID, firstName := MatchProject(nil, projects, "thread", sub)
		for range 12 {
			gotID, gotName := MatchProject(nil, projects, "thread", sub)
			if gotID != firstID || gotName != firstName {
				rt.Fatalf("non-deterministic MatchProject: first=(%q,%q) got=(%q,%q)", firstID, firstName, gotID, gotName)
			}
		}
	})
}
