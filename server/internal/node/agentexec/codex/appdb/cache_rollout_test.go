package appdb_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"pgregory.net/rapid"
)

func TestCatalogEmptyInitialStampAndBackwardClockRetry(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("first Get invokes loader even when sourceStamp is empty", func(t *testing.T) {
		var loads atomic.Int64
		cat := appdb.NewCatalog(time.Minute, func() time.Time { return now },
			func(context.Context, string) (appdb.Snapshot, error) {
				loads.Add(1)
				return appdb.Snapshot{}, nil
			},
			func(string) string { return "" },
		)
		if _, err := cat.Get(context.Background(), home); err != nil {
			t.Fatalf("first Get error: %v", err)
		}
		if loads.Load() != 1 {
			t.Fatalf("loads after first Get with empty stamp = %d, want 1", loads.Load())
		}
		// Second Get with unchanged empty stamp still serves from cache.
		if _, err := cat.Get(context.Background(), home); err != nil {
			t.Fatalf("second Get error: %v", err)
		}
		if loads.Load() != 1 {
			t.Fatalf("loads after cached second Get = %d, want 1", loads.Load())
		}
	})

	t.Run("failed read retries immediately after backward wall-clock step", func(t *testing.T) {
		cur := now
		var loads atomic.Int64
		fail := true
		cat := appdb.NewCatalog(time.Minute, func() time.Time { return cur },
			func(context.Context, string) (appdb.Snapshot, error) {
				loads.Add(1)
				if fail {
					return appdb.Snapshot{}, errors.New("db busy")
				}
				return appdb.Snapshot{}, nil
			},
			func(string) string { return "stamp-1" },
		)
		if _, err := cat.Get(context.Background(), home); err == nil {
			t.Fatal("expected first Get to fail")
		}
		if loads.Load() != 1 {
			t.Fatalf("loads = %d, want 1", loads.Load())
		}

		// Step clock backward 10 minutes; failed read must retry instead of stalling in TTL.
		fail = false
		cur = cur.Add(-10 * time.Minute)
		if _, err := cat.Get(context.Background(), home); err != nil {
			t.Fatalf("Get after backward clock step failed: %v", err)
		}
		if loads.Load() != 2 {
			t.Fatalf("loads after backward clock step = %d, want 2", loads.Load())
		}
	})
}

func TestSameOrCompressedRolloutPathCanonicalAndUnclean(t *testing.T) {
	t.Parallel()

	home := "/var/folders/dev/.codex"
	canon := "/private/var/folders/dev/.codex"
	rel := "sessions/2026/12/27/rollout-1.jsonl"

	cases := []struct {
		name      string
		existing  string
		raw       string
		home      string
		canonical string
		want      bool
	}{
		{"reverse direction: existing under home, raw under canonical", home + "/" + rel, canon + "/" + rel, home, canon, true},
		{"reverse direction with compressed existing", home + "/" + rel + ".zst", canon + "/" + rel, home, canon, true},
		{"trailing slash on canonical home", canon + "/" + rel, home + "/" + rel, home, canon + "/", true},
		{"redundant separator on Unix path", canon + "//" + rel, canon + "/" + rel, home, canon, true},
		{"different rollout still rejected", canon + "/sessions/other.jsonl", home + "/" + rel, home, canon, false},
		{"sibling prefix home must not falsely match", "/private/var/folders/dev/.codex-other/" + rel, home + "/" + rel, home, canon, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := appdb.SameOrCompressedRolloutPath(tc.existing, tc.raw, tc.home, tc.canonical); got != tc.want {
				t.Fatalf("SameOrCompressedRolloutPath(%q, %q, %q, %q) = %v, want %v",
					tc.existing, tc.raw, tc.home, tc.canonical, got, tc.want)
			}
		})
	}
}

func TestRapidSameOrCompressedRolloutPathHomeCanonicalSymmetry(t *testing.T) {
	t.Parallel()

	home := filepath.Join(string(filepath.Separator), "alias", "codex")
	canon := filepath.Join(string(filepath.Separator), "real", "codex")

	rapid.Check(t, func(rt *rapid.T) {
		leaf := rapid.StringMatching(`rollout-[a-z0-9]{1,8}\.jsonl`).Draw(rt, "leaf")
		compressed := rapid.Bool().Draw(rt, "compressed")
		useCanonExisting := rapid.Bool().Draw(rt, "canonExisting")
		useCanonRaw := rapid.Bool().Draw(rt, "canonRaw")

		baseExisting := home
		if useCanonExisting {
			baseExisting = canon
		}
		baseRaw := home
		if useCanonRaw {
			baseRaw = canon
		}

		existing := filepath.Join(baseExisting, "sessions", leaf)
		if compressed {
			existing += ".zst"
		}
		raw := filepath.Join(baseRaw, "sessions", leaf)

		if !appdb.SameOrCompressedRolloutPath(existing, raw, home, canon) {
			rt.Fatalf("expected match for existing=%q raw=%q", existing, raw)
		}
		other := filepath.Join(baseRaw, "sessions", "other-"+leaf)
		if appdb.SameOrCompressedRolloutPath(existing, other, home, canon) {
			rt.Fatalf("unexpected match for distinct rollout existing=%q other=%q", existing, other)
		}
	})
}
