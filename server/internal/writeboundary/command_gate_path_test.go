package writeboundary

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestResolveCommandGatePathFollowsSymlinksBeforeDotDot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink traversal test")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(base, "allowed")
	outside := filepath.Join(base, "outside")
	outsideSub := filepath.Join(outside, "sub")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideSub, 0o755); err != nil {
		t.Fatal(err)
	}
	// escape -> outside/sub
	if err := os.Symlink(outsideSub, filepath.Join(allowed, "escape")); err != nil {
		t.Fatal(err)
	}
	// Clean path (no ".." in input) whose symlink target uses escape/../newsecret.txt (nonexistent leaf)
	if err := os.Symlink("escape/../newsecret.txt", filepath.Join(allowed, "hop")); err != nil {
		t.Fatal(err)
	}
	// Clean path through symlinked directory whose leaf symlink climbs via ".."
	if err := os.Symlink("../newsecret2.txt", filepath.Join(outsideSub, "relup")); err != nil {
		t.Fatal(err)
	}
	// Dangling symlink whose target climbs through a nonexistent intermediate directory.
	if err := os.Symlink(allowed+"/missingdir/../escape/newsecret3.txt", filepath.Join(allowed, "missingclimb")); err != nil {
		t.Fatal(err)
	}

	fallback := func(p string) string { return p }

	// Case 1: uncleaned input with symlink/.. to nonexistent outside leaf.
	uncleaned := allowed + "/escape/../newsecret.txt"
	got, ok := ResolveCommandGatePath(uncleaned, fallback)
	want := filepath.Join(outside, "newsecret.txt")
	if !ok || got != want {
		t.Fatalf("ResolveCommandGatePath(%q) = (%q, %v), want (%q, true)", uncleaned, got, ok, want)
	}

	// Case 2: clean input /allowed/hop where hop -> escape/../newsecret.txt.
	hop := filepath.Join(allowed, "hop")
	got, ok = ResolveCommandGatePath(hop, fallback)
	if !ok || got != want {
		t.Fatalf("ResolveCommandGatePath(%q) = (%q, %v), want (%q, true)", hop, got, ok, want)
	}

	// Case 3: clean input /allowed/escape/relup where escape -> outside/sub and relup -> ../newsecret2.txt.
	relup := filepath.Join(allowed, "escape", "relup")
	got, ok = ResolveCommandGatePath(relup, fallback)
	want2 := filepath.Join(outside, "newsecret2.txt")
	if !ok || got != want2 {
		t.Fatalf("ResolveCommandGatePath(%q) = (%q, %v), want (%q, true)", relup, got, ok, want2)
	}

	// Case 4: climbing ".." through a nonexistent component must fail closed instead of lexically collapsing.
	if got, ok := ResolveCommandGatePath(filepath.Join(allowed, "missingclimb"), fallback); ok {
		t.Fatalf("ResolveCommandGatePath(missingclimb) = (%q, true), want fail-closed (false)", got)
	}
}

func TestRapidResolveCommandGatePathNeverCollapsesSymlinkDotDotIntoAllowedRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink traversal test")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(base, "allowed")
	outside := filepath.Join(base, "outside")
	outsideDeep := filepath.Join(outside, "a", "b")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDeep, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDeep, filepath.Join(allowed, "link")); err != nil {
		t.Fatal(err)
	}
	fallback := func(p string) string { return p }

	rapid.Check(t, func(t *rapid.T) {
		up := rapid.IntRange(1, 2).Draw(t, "up")
		leaf := rapid.StringMatching(`[a-z]{1,8}\.txt`).Draw(t, "leaf")
		parts := []string{allowed, "link"}
		for range up {
			parts = append(parts, "..")
		}
		parts = append(parts, leaf)
		raw := strings.Join(parts, string(filepath.Separator))

		wantDir := outsideDeep
		for range up {
			wantDir = filepath.Dir(wantDir)
		}
		want := filepath.Join(wantDir, leaf)

		got, ok := ResolveCommandGatePath(raw, fallback)
		if !ok || got != want {
			t.Fatalf("ResolveCommandGatePath(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}
		if strings.HasPrefix(got, allowed+string(filepath.Separator)) || got == allowed {
			t.Fatalf("ResolveCommandGatePath(%q) stayed inside allowed root %q: %q", raw, allowed, got)
		}
	})
}
