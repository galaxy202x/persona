package update

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/changelogwire"
)

func TestChangelogDelta(t *testing.T) {
	head, previous := strings.Repeat("a", 40), strings.Repeat("b", 40)
	other := "bbbbbbb" + strings.Repeat("c", 33)
	list := parseDeployedCommits(DeployedCommitsHeader + "\n# repo: nwverse/persona\n" +
		head + " feat: Show updates after an upgrade (#27)\n" + other + " ci: Adjust runner (#26)\n" +
		previous + " fix: Previous release (#25)\n")
	for _, tc := range []struct {
		name, since, wantSince string
		truncated              bool
		wantChanges            int
	}{
		{"previous", strings.ToUpper(previous), previous, false, 1},
		{"unique short SHA", head[:12], head, false, 0},
		{"same head", head, head, false, 0},
		{"absent", "", "", true, 2},
		{"unavailable", strings.Repeat("d", 40), "", true, 2},
		{"ambiguous", previous[:7], "", true, 2},
		{"malformed", "../../history", "", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			since, changes, truncated := list.ChangesSince(tc.since)
			if since != tc.wantSince || len(changes) != tc.wantChanges || truncated != tc.truncated {
				t.Fatalf("since=%q changes=%+v truncated=%t", since, changes, truncated)
			}
		})
	}
}

func TestChangelogGroupsUserFacingCommits(t *testing.T) {
	var log strings.Builder
	log.WriteString(DeployedCommitsHeader + "\n# repo: nwverse/persona\n# pr: 13 " + fmt.Sprintf("%040x", 10) + "\n")
	subjects := []string{
		"feat(web)!: Add a simpler sidebar (#21)", "fix: Keep settings after restart (#20)",
		"perf(inbox): Open messages faster (#19)", "docs(internal): Explain release setup (#18)",
		"refactor(ui): Extract a helper (#17)", "test: Exercise old behavior (#16)",
		"ci: Change build order (#15)", "chore(deps): Upgrade toolchain (#14)",
		"Merge pull request #12 from contributor/branch", "fix(server): Restore unread counts",
		"fix: Duplicate subject with the same PR (#20)", "(head of PR 999)",
	}
	for i, subject := range subjects {
		fmt.Fprintf(&log, "%040x %s\n", i+1, subject)
	}
	list := parseDeployedCommits(log.String())
	_, changes, _ := list.ChangesSince("")
	if len(changes) != 4 {
		t.Fatalf("changes = %+v", changes)
	}
	for i, want := range []changelogwire.Change{
		{Kind: changelogwire.Feature, Title: "Add a simpler sidebar", PRNumber: 21, PRURL: "https://github.com/nwverse/persona/pull/21"},
		{Kind: changelogwire.Fix, Title: "Keep settings after restart", PRNumber: 20, PRURL: "https://github.com/nwverse/persona/pull/20"},
		{Kind: changelogwire.Fix, Title: "Restore unread counts", PRNumber: 13, PRURL: "https://github.com/nwverse/persona/pull/13"},
		{Kind: changelogwire.Performance, Title: "Open messages faster", PRNumber: 19, PRURL: "https://github.com/nwverse/persona/pull/19"},
	} {
		if changes[i] != want {
			t.Errorf("change %d = %+v, want %+v", i, changes[i], want)
		}
	}
}

func TestChangelogRecentWindowDoesNotTreatReceiptAsSince(t *testing.T) {
	var log strings.Builder
	log.WriteString(DeployedCommitsHeader + "\n# repo: nwverse/persona\n")
	for i := 1; i <= changelogRecentCommits+2; i++ {
		fmt.Fprintf(&log, "%040x fix: Change %d\n", i, i)
	}
	old := strings.Repeat("a", 40)
	fmt.Fprintf(&log, "%s (head of PR 999)\n", old)
	list := parseDeployedCommits(log.String())
	resolved, changes, truncated := list.ChangesSince(old)
	if resolved != "" || !truncated || len(changes) != changelogRecentCommits || !list.Contains(old) {
		t.Fatalf("resolved=%q count=%d truncated=%t", resolved, len(changes), truncated)
	}
}

// An upstream merge-base appended as "(upstream base)" when it falls outside the history window is a real deployed
// commit for the deploy proof (it stays in the commits map), but it is not a contiguous changelog boundary: the
// window between it and the oldest listed commit is missing. Requesting changes since it must stay truncated.
func TestChangelogRecentWindowDoesNotTreatBaseMarkerAsSince(t *testing.T) {
	cases := []struct {
		name   string
		marker string
	}{
		{"base marker only", "(upstream base)"},
		{"base marker after a pr receipt", "(upstream base)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var log strings.Builder
			log.WriteString(DeployedCommitsHeader + "\n# repo: nwverse/persona\n# base: " + strings.Repeat("b", 40) + "\n")
			for i := 1; i <= changelogRecentCommits+2; i++ {
				fmt.Fprintf(&log, "%040x fix: Change %d\n", i, i)
			}
			base := strings.Repeat("a", 40)
			if tc.name == "base marker after a pr receipt" {
				fmt.Fprintf(&log, "%s (head of PR 999)\n", strings.Repeat("c", 40))
			}
			fmt.Fprintf(&log, "%s %s\n", base, tc.marker)
			list := parseDeployedCommits(log.String())
			if !list.Contains(base) {
				t.Fatal("base marker sha must remain in the commits map for the deploy proof")
			}
			resolved, changes, truncated := list.ChangesSince(base)
			if resolved != "" || !truncated || len(changes) != changelogRecentCommits {
				t.Fatalf("resolved=%q count=%d truncated=%t", resolved, len(changes), truncated)
			}
		})
	}
}

func TestChangelogDeduplicatesPRsWithoutRepoLinks(t *testing.T) {
	var log strings.Builder
	log.WriteString(DeployedCommitsHeader + "\n# repo: local\n")
	fmt.Fprintf(&log, "%040x fix: Keep settings after restart (#20)\n", 1)
	fmt.Fprintf(&log, "%040x fix: Follow-up commit for same PR (#20)\n", 2)
	fmt.Fprintf(&log, "%040x feat: Independent change (#21)\n", 3)

	list := parseDeployedCommits(log.String())
	_, changes, _ := list.ChangesSince("")
	if len(changes) != 2 {
		t.Fatalf("changes = %+v, want 2 deduplicated entries", changes)
	}
	want := []changelogwire.Change{
		{Kind: changelogwire.Feature, Title: "Independent change"},
		{Kind: changelogwire.Fix, Title: "Keep settings after restart"},
	}
	for i := range want {
		if changes[i] != want[i] {
			t.Errorf("change %d = %+v, want %+v", i, changes[i], want[i])
		}
	}
}

func TestChangelogSummaryCacheLookupNilSummarize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "summary.json")
	synctest.Test(t, func(t *testing.T) {
		var cache ChangelogSummaryCache

		draft, pending := cache.Lookup(path, 2, true, context.Background(), nil)
		if pending || len(draft.Highlights) != 0 {
			t.Fatalf("Lookup with nil summarize = (%+v, %t), want empty and pending=false", draft, pending)
		}

		called := make(chan struct{}, 1)
		_, pending = cache.Lookup(path, 2, true, context.Background(), func(context.Context) (assistantwire.ChangelogSummaryDraft, error) {
			called <- struct{}{}
			return assistantwire.ChangelogSummaryDraft{
				Highlights: []assistantwire.ChangelogHighlightDraft{{Title: "Faster startup", Description: "Reduced initial work."}},
			}, nil
		})
		if !pending {
			t.Fatal("expected subsequent Lookup with valid summarize to start work")
		}
		<-called
		synctest.Wait()

		got, stillPending := cache.Lookup(path, 2, false, context.Background(), nil)
		if stillPending || len(got.Highlights) != 1 {
			t.Fatalf("post-generate Lookup = (%+v, %t), want 1 cached highlight and pending=false", got, stillPending)
		}
	})
}

func TestChangelogSummaryCacheRetryCapEviction(t *testing.T) {
	t.Run("refreshing existing key at cap preserves live entries", func(t *testing.T) {
		var cache ChangelogSummaryCache
		now := time.Now()
		cache.retry = make(map[string]time.Time, changelogRetryKeys)
		target := filepath.Join(t.TempDir(), "target.json")
		// target is already in c.retry with a slightly newer expiry than victim, while still past due.
		victim := "live-earliest"
		cache.retry[victim] = now.Add(30 * time.Second)
		cache.retry[target] = now.Add(45 * time.Second)
		for i := 2; i < changelogRetryKeys; i++ {
			cache.retry[fmt.Sprintf("live-%02d", i)] = now.Add(time.Duration(60+i) * time.Second)
		}

		cache.generate(context.Background(), target, 1, func(context.Context) (assistantwire.ChangelogSummaryDraft, error) {
			return assistantwire.ChangelogSummaryDraft{}, errors.New("boom")
		})

		cache.mu.Lock()
		defer cache.mu.Unlock()
		if len(cache.retry) != changelogRetryKeys {
			t.Fatalf("len(retry) = %d, want %d", len(cache.retry), changelogRetryKeys)
		}
		if _, ok := cache.retry[victim]; !ok {
			t.Fatalf("refreshing existing key %q evicted live entry %q", target, victim)
		}
	})

	t.Run("inserting new key at cap sweeps expired entries before evicting live ones", func(t *testing.T) {
		var cache ChangelogSummaryCache
		now := time.Now()
		cache.retry = make(map[string]time.Time, changelogRetryKeys)
		cache.retry["expired-1"] = now.Add(-2 * time.Minute)
		cache.retry["expired-2"] = now.Add(-1 * time.Minute)
		for i := 2; i < changelogRetryKeys; i++ {
			cache.retry[fmt.Sprintf("live-%02d", i)] = now.Add(time.Duration(30+i) * time.Second)
		}
		fresh := filepath.Join(t.TempDir(), "fresh.json")

		cache.generate(context.Background(), fresh, 1, func(context.Context) (assistantwire.ChangelogSummaryDraft, error) {
			return assistantwire.ChangelogSummaryDraft{}, errors.New("boom")
		})

		cache.mu.Lock()
		defer cache.mu.Unlock()
		if _, ok := cache.retry["expired-1"]; ok {
			t.Fatal("expired-1 was not swept")
		}
		if _, ok := cache.retry["expired-2"]; ok {
			t.Fatal("expired-2 was not swept")
		}
		for i := 2; i < changelogRetryKeys; i++ {
			key := fmt.Sprintf("live-%02d", i)
			if _, ok := cache.retry[key]; !ok {
				t.Fatalf("live entry %q was evicted despite expired entries being available", key)
			}
		}
		if _, ok := cache.retry[fresh]; !ok {
			t.Fatalf("fresh key %q was not recorded in retry map", fresh)
		}
	})

	t.Run("inserting new key when all entries are live evicts oldest entry", func(t *testing.T) {
		var cache ChangelogSummaryCache
		now := time.Now()
		cache.retry = make(map[string]time.Time, changelogRetryKeys)
		cache.retry["oldest-live"] = now.Add(15 * time.Second)
		for i := 1; i < changelogRetryKeys; i++ {
			cache.retry[fmt.Sprintf("live-%02d", i)] = now.Add(time.Duration(30+i) * time.Second)
		}
		fresh := filepath.Join(t.TempDir(), "fresh-all-live.json")

		cache.generate(context.Background(), fresh, 1, func(context.Context) (assistantwire.ChangelogSummaryDraft, error) {
			return assistantwire.ChangelogSummaryDraft{}, errors.New("boom")
		})

		cache.mu.Lock()
		defer cache.mu.Unlock()
		if len(cache.retry) != changelogRetryKeys {
			t.Fatalf("len(retry) = %d, want %d", len(cache.retry), changelogRetryKeys)
		}
		if _, ok := cache.retry["oldest-live"]; ok {
			t.Fatal("oldest-live should have been evicted when all entries are live")
		}
		if _, ok := cache.retry[fresh]; !ok {
			t.Fatalf("fresh key %q was not recorded in retry map", fresh)
		}
	})
}
