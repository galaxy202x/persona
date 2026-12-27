package codexhistory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Migrated from node/codex_rollout_refresh_test.go (Refs #41307, W13-5D).
// Verifies that list-pass title lookups read only the published snapshot and
// never open session_index.jsonl on cold or mtime-changed reads.
func TestCodexListTitleLookupUsesPublishedSnapshot(t *testing.T) {
	home := t.TempDir()
	const id = "bef00000-0000-4000-8000-000000000010"
	path := filepath.Join(home, "session_index.jsonl")
	if err := os.WriteFile(path, []byte(fmt.Sprintf("{\"id\":%q,\"thread_name\":\"Named thread\"}\n", id)), 0o600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	restore := SwapOpenTitleIndex(func(name string) (*os.File, error) {
		if name == path {
			reads++
		}
		return os.Open(name)
	})
	t.Cleanup(restore)

	var cache TitleCache
	pinned := cache.Published()
	if got := pinned.Title(id); got != "" {
		t.Fatalf("cold list title = %q, want empty", got)
	}
	if reads != 0 {
		t.Fatalf("cold list title lookup opened the index %d times", reads)
	}
	if got := cache.Reload(home).Title(id); got != "Named thread" || reads != 1 {
		t.Fatalf("fresh title = %q after %d opens, want the indexed title after one open", got, reads)
	}
	// A newer mtime must not cause even a new list pass to open the index.
	next := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, next, next); err != nil {
		t.Fatal(err)
	}
	if got := pinned.Title(id); got != "" {
		t.Fatalf("pinned cold pass title = %q, want empty", got)
	}
	if got := cache.Published().Title(id); got != "Named thread" {
		t.Fatalf("new pass published title = %q, want %q", got, "Named thread")
	}
	if reads != 1 {
		t.Fatalf("list title lookup opened the changed index: %d total opens, want 1", reads)
	}
}

func TestTitleSnapshotTracksRenamesAndMatches(t *testing.T) {
	home := t.TempDir()
	const (
		id       = "bef00000-0000-4000-8000-000000000008"
		oldTitle = "Original name"
		newTitle = "Updated name"
	)
	path := filepath.Join(home, "session_index.jsonl")
	content := fmt.Sprintf("{\"id\":%q,\"thread_name\":%q}\n{\"id\":%q,\"thread_name\":%q}\n", id, oldTitle, id, newTitle)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	var cache TitleCache
	snap := cache.Reload(home)
	match := func(want string) func(string) bool {
		return func(title string) bool { return title == want }
	}
	if got := snap.ThreadsNamed(match(newTitle)); !slices.Equal(got, []string{id}) {
		t.Fatalf("threads named %q = %v, want [%s]", newTitle, got, id)
	}
	if !snap.FormerlyNamed(id, match(oldTitle)) || snap.FormerlyNamed(id, match(newTitle)) {
		t.Fatal("former names did not match the previous title only")
	}
}

func TestTitleCacheReloadsOnSameMtimeSizeChange(t *testing.T) {
	home := t.TempDir()
	const (
		id1 = "bef00000-0000-4000-8000-000000000011"
		id2 = "bef00000-0000-4000-8000-000000000012"
	)
	path := filepath.Join(home, "session_index.jsonl")
	fixedTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	line1 := fmt.Sprintf("{\"id\":%q,\"thread_name\":\"First\"}\n", id1)
	if err := os.WriteFile(path, []byte(line1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}

	var cache TitleCache
	if got := cache.Reload(home).Title(id1); got != "First" {
		t.Fatalf("initial title = %q, want First", got)
	}

	line2 := line1 + fmt.Sprintf("{\"id\":%q,\"thread_name\":\"Second\"}\n", id2)
	if err := os.WriteFile(path, []byte(line2), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}

	snap := cache.Reload(home)
	if got := snap.Title(id2); got != "Second" {
		t.Fatalf("after same-mtime append Title(%s) = %q, want Second", id2, got)
	}
}

func TestTitleCacheTransientOpenFailureDoesNotPoisonCache(t *testing.T) {
	home := t.TempDir()
	const id = "bef00000-0000-4000-8000-000000000013"
	path := filepath.Join(home, "session_index.jsonl")
	if err := os.WriteFile(path, []byte(fmt.Sprintf("{\"id\":%q,\"thread_name\":\"Initial\"}\n", id)), 0o600); err != nil {
		t.Fatal(err)
	}

	failOpen := true
	restore := SwapOpenTitleIndex(func(name string) (*os.File, error) {
		if name == path && failOpen {
			return nil, errors.New("transient sharing violation")
		}
		return os.Open(name)
	})
	t.Cleanup(restore)

	var cache TitleCache
	// Cold failure must not poison the cached (mtime, size) stamp.
	if got := cache.Reload(home).Title(id); got != "" {
		t.Fatalf("during cold open error Title = %q, want empty", got)
	}
	failOpen = false
	if got := cache.Reload(home).Title(id); got != "Initial" {
		t.Fatalf("after cold open recovery Title = %q, want Initial", got)
	}

	// Update file; a transient open error on refresh preserves last published
	// snapshot and still retries on the next Reload once readable.
	updated := fmt.Sprintf("{\"id\":%q,\"thread_name\":\"Initial\"}\n{\"id\":%q,\"thread_name\":\"Updated name\"}\n", id, id)
	if err := os.WriteFile(path, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	failOpen = true
	if got := cache.Reload(home).Title(id); got != "Initial" {
		t.Fatalf("during warm open error Title = %q, want previous Initial", got)
	}
	failOpen = false
	if got := cache.Reload(home).Title(id); got != "Updated name" {
		t.Fatalf("after warm open recovery Title = %q, want Updated name", got)
	}
}

func TestTitleCacheReloadsAcrossDifferentHomesWithSameStat(t *testing.T) {
	homeA, homeB := t.TempDir(), t.TempDir()
	const id = "bef00000-0000-4000-8000-000000000014"
	fixedTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		home, title string
	}{
		{homeA, "HomeA"},
		{homeB, "HomeB"},
	} {
		p := filepath.Join(tc.home, "session_index.jsonl")
		if err := os.WriteFile(p, []byte(fmt.Sprintf("{\"id\":%q,\"thread_name\":%q}\n", id, tc.title)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, fixedTime, fixedTime); err != nil {
			t.Fatal(err)
		}
	}

	var cache TitleCache
	if got := cache.Reload(homeA).Title(id); got != "HomeA" {
		t.Fatalf("homeA title = %q, want HomeA", got)
	}
	if got := cache.Reload(homeB).Title(id); got != "HomeB" {
		t.Fatalf("homeB title = %q, want HomeB", got)
	}
}

func TestRapidTitleCacheReload(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		home := t.TempDir()
		path := filepath.Join(home, "session_index.jsonl")
		ids := []string{
			"bef00000-0000-4000-8000-0000000000a1",
			"bef00000-0000-4000-8000-0000000000a2",
		}
		baseTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

		failOpen := false
		opens := 0
		restore := SwapOpenTitleIndex(func(name string) (*os.File, error) {
			if name == path {
				opens++
				if failOpen {
					return nil, errors.New("transient error")
				}
			}
			return os.Open(name)
		})
		defer restore()

		var cache TitleCache
		expected := map[string]string{}
		exists := false
		curMtime := baseTime
		content := ""
		type statKey struct {
			mtime time.Time
			size  int
		}
		seenContentByStat := map[statKey]string{}

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for range steps {
			switch rapid.IntRange(0, 5).Draw(rt, "op") {
			case 0: // append with SAME mtime (exercises size-change detection)
				id := rapid.SampledFrom(ids).Draw(rt, "id")
				name := fmt.Sprintf("t-%d-%d", rapid.IntRange(0, 50).Draw(rt, "v"), len(content))
				nextContent := content + fmt.Sprintf("{\"id\":%q,\"thread_name\":%q}\n", id, name)
				for prev, ok := seenContentByStat[statKey{curMtime, len(nextContent)}]; ok && prev != nextContent; prev, ok = seenContentByStat[statKey{curMtime, len(nextContent)}] {
					curMtime = curMtime.Add(time.Second)
				}
				content = nextContent
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					rt.Fatal(err)
				}
				if err := os.Chtimes(path, curMtime, curMtime); err != nil {
					rt.Fatal(err)
				}
				seenContentByStat[statKey{curMtime, len(content)}] = content
				exists = true
				expected[id] = name
			case 1: // rewrite with new mtime (forward or backward jump)
				id := rapid.SampledFrom(ids).Draw(rt, "id")
				name := fmt.Sprintf("r-%d", rapid.IntRange(0, 99).Draw(rt, "v"))
				nextContent := fmt.Sprintf("{\"id\":%q,\"thread_name\":%q}\n", id, name)
				dt := rapid.IntRange(-60, 60).Draw(rt, "dt")
				nextMtime := baseTime.Add(time.Duration(dt) * time.Second)
				for prev, ok := seenContentByStat[statKey{nextMtime, len(nextContent)}]; ok && prev != nextContent; prev, ok = seenContentByStat[statKey{nextMtime, len(nextContent)}] {
					nextMtime = nextMtime.Add(time.Second)
				}
				content = nextContent
				curMtime = nextMtime
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					rt.Fatal(err)
				}
				if err := os.Chtimes(path, curMtime, curMtime); err != nil {
					rt.Fatal(err)
				}
				seenContentByStat[statKey{curMtime, len(content)}] = content
				exists = true
				expected = map[string]string{id: name}
			case 2: // delete index
				_ = os.Remove(path)
				exists = false
				content = ""
				expected = map[string]string{}
			case 3: // transient open failure during Reload, then recovery
				failOpen = true
				_ = cache.Reload(home)
				failOpen = false
			case 4: // Published must never open disk
				before := opens
				_ = cache.Published().Title(ids[0])
				if opens != before {
					rt.Fatalf("Published() opened index (%d -> %d)", before, opens)
				}
			case 5: // Reload when readable must match oracle on-disk state
				snap := cache.Reload(home)
				for _, id := range ids {
					want := ""
					if exists {
						want = expected[id]
					}
					if got := snap.Title(id); got != want {
						rt.Fatalf("Reload().Title(%s) = %q, want %q (exists=%v)", id, got, want, exists)
					}
				}
			}
		}

		// Final readable Reload must always converge to on-disk oracle.
		failOpen = false
		snap := cache.Reload(home)
		for _, id := range ids {
			want := ""
			if exists {
				want = expected[id]
			}
			if got := snap.Title(id); got != want {
				rt.Fatalf("final Reload().Title(%s) = %q, want %q", id, got, want)
			}
		}
	})
}
