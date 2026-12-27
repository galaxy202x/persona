package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func writeSessionRegistration(t *testing.T, sessions string, pid int, procStart string) string {
	t.Helper()
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"pid":%d,"sessionId":"0bd545f1-681d-4d98-bf5a-%012d","cwd":"/work/app","procStart":%q,"kind":"interactive",`+
		`"entrypoint":"cli","status":"idle"}`, pid, pid, procStart)
	path := filepath.Join(sessions, fmt.Sprintf("%d.json", pid))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(path, old, old)
	return path
}

// Relocated from server/internal/node/claudefiles_leftovers_test.go:
// A sessions directory is listed again only when its modification time moved, and never kept from a listing made
// within FileRacyWindow of that time (a file created in the same clock tick would leave it as it was).
func TestClaudeFilesListsADirectoryAgainOnlyWhenItChanged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	writeSessionRegistration(t, dir, 101, "1")
	old := time.Now().Add(-time.Minute).Truncate(time.Second)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	var c DirListingCache
	if got := c.JSONNames(dir); !slices.Equal(got, []string{"101.json"}) {
		t.Fatalf("first listing %v", got)
	}

	// A file added with the directory's time put back: the kept listing is what this call returns.
	writeSessionRegistration(t, dir, 102, "1")
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	if got := c.JSONNames(dir); !slices.Equal(got, []string{"101.json"}) {
		t.Fatalf("unchanged directory listed again: %v", got)
	}

	// Its time moved: listed again, sorted, other names left out.
	if err := os.WriteFile(filepath.Join(dir, "102.0123.key"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	moved := old.Add(10 * time.Second)
	if err := os.Chtimes(dir, moved, moved); err != nil {
		t.Fatal(err)
	}
	if got := c.JSONNames(dir); !slices.Equal(got, []string{"101.json", "102.json"}) {
		t.Fatalf("changed directory listed %v, want both files", got)
	}

	// Modified just now: listed every time until the time is older than FileRacyWindow.
	writeSessionRegistration(t, dir, 103, "1")
	now := time.Now()
	if err := os.Chtimes(dir, now, now); err != nil {
		t.Fatal(err)
	}
	c.JSONNames(dir)
	writeSessionRegistration(t, dir, 104, "1")
	if err := os.Chtimes(dir, now, now); err != nil {
		t.Fatal(err)
	}
	if got := c.JSONNames(dir); len(got) != 4 {
		t.Fatalf("racy listing kept: %v", got)
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if got := c.JSONNames(dir); got != nil {
		t.Fatalf("removed directory listed %v", got)
	}
}

func TestDirListingCacheMissingDirParentSettled(t *testing.T) {
	parent := t.TempDir()
	missing := filepath.Join(parent, "sessions")
	var c DirListingCache

	now := time.Now()
	if err := os.Chtimes(parent, now, now); err != nil {
		t.Fatal(err)
	}
	if names, settled := c.JSONNamesSettled(missing); names != nil || settled {
		t.Fatalf("racy parent missing dir: names=%v settled=%v, want nil false", names, settled)
	}

	old := now.Add(-time.Minute)
	if err := os.Chtimes(parent, old, old); err != nil {
		t.Fatal(err)
	}
	if names, settled := c.JSONNamesSettled(missing); names != nil || !settled {
		t.Fatalf("settled parent missing dir: names=%v settled=%v, want nil true", names, settled)
	}
}

func TestReadSessionFileBytesBoundsAndRacyWindow(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-time.Hour).Truncate(time.Second)

	quiet := filepath.Join(dir, "1.json")
	if err := os.WriteFile(quiet, []byte(`{"sessionId":"s1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(quiet, old, old); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(quiet)
	if err != nil {
		t.Fatal(err)
	}
	data, info, cacheable, ok := ReadSessionFileBytes(quiet, st)
	if !ok || !cacheable || info == nil || string(data) != `{"sessionId":"s1"}` {
		t.Fatalf("quiet file: ok=%v cacheable=%v info=%v data=%q", ok, cacheable, info, data)
	}

	// File written within FileRacyWindow is readable but must not be cached.
	racy := filepath.Join(dir, "2.json")
	if err := os.WriteFile(racy, []byte(`{"sessionId":"s2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	racySt, err := os.Stat(racy)
	if err != nil {
		t.Fatal(err)
	}
	data, info, cacheable, ok = ReadSessionFileBytes(racy, racySt)
	if !ok || cacheable || info != nil || string(data) != `{"sessionId":"s2"}` {
		t.Fatalf("racy file: ok=%v cacheable=%v info=%v data=%q", ok, cacheable, info, data)
	}

	// Oversized file (> FileMaxBytes) is rejected.
	huge := filepath.Join(dir, "3.json")
	if err := os.WriteFile(huge, []byte(strings.Repeat("x", FileMaxBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	hugeSt, err := os.Stat(huge)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := ReadSessionFileBytes(huge, hugeSt); ok {
		t.Fatal("oversized file must be rejected")
	}

	// Replaced file with same size and mtime is not cacheable against the old FileInfo.
	replacement := filepath.Join(dir, "replacement.json")
	if err := os.WriteFile(replacement, []byte(`{"sessionId":"s9"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, quiet); err != nil {
		t.Fatal(err)
	}
	data, _, cacheable, ok = ReadSessionFileBytes(quiet, st)
	if !ok || cacheable || string(data) != `{"sessionId":"s9"}` {
		t.Fatalf("replaced file against stale stat: ok=%v cacheable=%v data=%q", ok, cacheable, data)
	}
}

func TestCleanPathSet(t *testing.T) {
	got := CleanPathSet([]string{"/a/b/.", "/c/d/"})
	if !got[filepath.Clean("/a/b")] || !got[filepath.Clean("/c/d")] || len(got) != 2 {
		t.Fatalf("CleanPathSet = %v", got)
	}
}

func TestDirListingCacheSliceIsolationAndNilGuards(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	writeSessionRegistration(t, dir, 101, "1")
	writeSessionRegistration(t, dir, 102, "1")
	old := time.Now().Add(-time.Minute).Truncate(time.Second)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	var c DirListingCache
	first, settled := c.JSONNamesSettled(dir)
	if !settled || !slices.Equal(first, []string{"101.json", "102.json"}) {
		t.Fatalf("first = (%v, %v)", first, settled)
	}
	// Mutating the returned slice must not corrupt the cache.
	first[0] = "corrupted.json"
	second, settled := c.JSONNamesSettled(dir)
	if !settled || !slices.Equal(second, []string{"101.json", "102.json"}) {
		t.Fatalf("cache corrupted by caller mutation: second = %v", second)
	}
	// Mutating the cache-hit slice must also not corrupt subsequent reads.
	second[1] = "corrupted2.json"
	third := c.JSONNames(dir)
	if !slices.Equal(third, []string{"101.json", "102.json"}) {
		t.Fatalf("cache hit slice aliased internal state: third = %v", third)
	}

	// Nil cache receivers and nil FileInfo arguments must not panic.
	var nilCache *DirListingCache
	if names, ok := nilCache.JSONNamesSettled(dir); names != nil || ok {
		t.Fatalf("nil DirListingCache.JSONNamesSettled = (%v, %v), want (nil, false)", names, ok)
	}
	if names := nilCache.JSONNames(dir); names != nil {
		t.Fatalf("nil DirListingCache.JSONNames = %v, want nil", names)
	}
	if SameFileIdentity(nil, nil) {
		t.Fatal("SameFileIdentity(nil, nil) must be false")
	}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if SameFileIdentity(st, nil) || SameFileIdentity(nil, st) {
		t.Fatal("SameFileIdentity with nil arg must be false")
	}
	if _, _, _, ok := ReadSessionFileBytes(filepath.Join(dir, "101.json"), nil); ok {
		t.Fatal("ReadSessionFileBytes(nil st) must return ok=false")
	}
	var nilEC *entrypointCache
	if f, l := nilEC.lookup("any.jsonl", st); f != "" || l != "" {
		t.Fatalf("nil entrypointCache.lookup = (%q, %q), want empty", f, l)
	}
	if f, l := CachedEntrypoints("any.jsonl", nil); f != "" || l != "" {
		t.Fatalf("CachedEntrypoints(nil st) = (%q, %q), want empty", f, l)
	}
}

func TestRapidDirListingCacheIsolation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := filepath.Join(t.TempDir(), "sessions")
		n := rapid.IntRange(1, 5).Draw(rt, "n")
		want := make([]string, 0, n)
		for i := 1; i <= n; i++ {
			writeSessionRegistration(t, dir, 200+i, "1")
			want = append(want, fmt.Sprintf("%d.json", 200+i))
		}
		slices.Sort(want)
		old := time.Now().Add(-time.Minute).Truncate(time.Second)
		if err := os.Chtimes(dir, old, old); err != nil {
			rt.Fatal(err)
		}
		var c DirListingCache
		for step := range 3 {
			got, settled := c.JSONNamesSettled(dir)
			if !settled || !slices.Equal(got, want) {
				rt.Fatalf("step %d: got (%v, %v), want (%v, true)", step, got, settled, want)
			}
			idx := rapid.IntRange(0, len(got)-1).Draw(rt, fmt.Sprintf("idx_%d", step))
			got[idx] = "mutated.json"
		}
	})
}
