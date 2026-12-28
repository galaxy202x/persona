package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type storePropRNG uint64

func (r *storePropRNG) next() uint64 {
	x := uint64(*r)
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	*r = storePropRNG(x)
	return x
}

func (r *storePropRNG) intn(n int) int {
	if n <= 0 {
		return 0
	}
	return int(r.next() % uint64(n))
}

// TestStoreStateMachineBoundedProperty runs a deterministic bounded sequence of store transitions per seed and
// checks the persisted state invariants after every step, including recipe updates, history eviction, restore
// notice replacement, source changes and fail-closed validation.
func TestStoreStateMachineBoundedProperty(t *testing.T) {
	const seeds = 16
	const steps = 20
	var (
		upserts, deletes, runs, sourceChanges, restores, rejected, evictions    int
		readsWithRecipes, readsWithHistory, readsWithRestores, readsWithSources int
		sanitizedRuns                                                           int
	)
	validCode := `scan_sessions(query="alpha") |> limit(n=5)`
	for seed := 0; seed < seeds; seed++ {
		dir := t.TempDir()
		s := newStore(dir)
		rng := storePropRNG(uint64(seed+1)*0x9e3779b97f4a7c15 | 1)
		lastSources := []string{}
		for i := 0; i < steps; i++ {
			action := rng.intn(6)
			id := fmt.Sprintf("r-%02d-%d", seed, rng.intn(6))
			err := s.update(func(st *State, now time.Time) error {
				switch action {
				case 0, 1:
					desc := "desc"
					code := validCode
					switch rng.intn(7) {
					case 0:
						code = "bogus("
					case 1:
						desc = strings.Repeat("a", maxDescriptionRunes+1)
					}
					if _, err := st.upsertRecipe(RecipeInput{ID: id, Name: "n-" + id, Description: desc, Code: code}, now); err != nil {
						rejected++
						return nil
					}
					upserts++
				case 2:
					if err := st.deleteRecipe(id); err == nil {
						deletes++
					} else {
						rejected++
					}
				case 3:
					st.recordRun(&ExecutionResult{
						Program: SearchProgram{Title: "run", Query: "alpha", Scope: "conversation", CodeListing: validCode},
						Hits:    []*SearchHit{{ID: "session:" + id}},
					}, now)
					runs++
				case 4:
					next := []string{fmt.Sprintf("/work/%d", rng.intn(3))}
					if slices.Equal(lastSources, next) {
						next = append(next, "/work/extra")
					}
					st.SessionDirs = next
					lastSources = slices.Clone(next)
					sourceChanges++
				case 5:
					entry := fmt.Sprintf("entry-%d", rng.intn(3))
					st.setRestore(RestoreNotice{EntryID: entry, Running: rng.intn(2) == 0, OK: rng.intn(2) == 0})
					restores++
				}
				return nil
			})
			if err != nil {
				t.Fatalf("seed %d step %d: update: %v", seed, i, err)
			}
			var got *State
			if err := s.read(func(st *State) { got = st }); err != nil {
				t.Fatalf("seed %d step %d: read: %v", seed, i, err)
			}
			if len(got.Recipes) > 0 {
				readsWithRecipes++
			}
			if len(got.History) > 0 {
				readsWithHistory++
			}
			if len(got.Restores) > 0 {
				readsWithRestores++
			}
			if len(got.SessionDirs) > 0 {
				readsWithSources++
			}
			if !isValidScope(got.DefaultScope) {
				t.Fatalf("seed %d step %d: invalid default scope %q", seed, i, got.DefaultScope)
			}
			if len(got.Recipes) > maxRecipes || len(got.History) > maxHistory || len(got.Restores) > maxRestoreNotices {
				t.Fatalf("seed %d step %d: caps exceeded: recipes=%d history=%d restores=%d",
					seed, i, len(got.Recipes), len(got.History), len(got.Restores))
			}
			seen := map[string]bool{}
			for _, r := range got.Recipes {
				if r == nil || r.ID == "" || seen[r.ID] {
					t.Fatalf("seed %d step %d: duplicate or empty recipe %+v", seed, i, r)
				}
				seen[r.ID] = true
			}
			if !slices.Equal(got.SessionDirs, lastSources) {
				t.Fatalf("seed %d step %d: sources = %v, want %v", seed, i, got.SessionDirs, lastSources)
			}
			if tmps, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(tmps) != 0 {
				t.Fatalf("seed %d step %d: leftover temp files: %v", seed, i, tmps)
			}
		}
		if seed%4 == 0 {
			for i := 0; i < maxHistory+2; i++ {
				if err := s.update(func(st *State, now time.Time) error {
					st.recordRun(&ExecutionResult{
						Program: SearchProgram{Title: fmt.Sprintf("evict-%d", i), Scope: "conversation"},
					}, now)
					return nil
				}); err != nil {
					t.Fatalf("seed %d eviction step %d: %v", seed, i, err)
				}
				runs++
			}
			var got *State
			if err := s.read(func(st *State) { got = st }); err != nil {
				t.Fatal(err)
			}
			if len(got.History) != maxHistory || got.History[0].Title != fmt.Sprintf("evict-%d", maxHistory+1) {
				t.Fatalf("seed %d: history cap = %d first=%q", seed, len(got.History), got.History[0].Title)
			}
			evictions++
		}

		huge := strings.Repeat("m", maxPersistedPathRunes*2)
		res := &ExecutionResult{
			Program: SearchProgram{Title: huge, Query: "alpha", Scope: "conversation", CodeListing: `scan_sessions(query="alpha")`},
			Hits: []*SearchHit{{
				ID: "session:big", SessionID: "big", SourceKind: "session",
				Title: huge, Project: huge, CWD: huge, Branch: huge, Model: huge, Harness: "claude-code", UpdatedAt: t0,
				Files:      []string{huge},
				Snippets:   []EvidenceSnippet{{Role: "User", Text: huge}},
				Correlated: []CorrelatedRef{{ID: "session:other", Title: huge, SharedKey: huge, Reason: huge}},
			}},
			TotalMatches: 1,
			RanAt:        t0,
		}
		if err := s.update(func(st *State, now time.Time) error {
			st.recordRun(res, now)
			return nil
		}); err != nil {
			t.Fatalf("seed %d persisted metadata step: %v", seed, err)
		}
		var persisted *State
		if err := s.read(func(st *State) { persisted = st }); err != nil {
			t.Fatal(err)
		}
		if persisted.LastRun == nil || len(persisted.LastRun.Hits) != 1 {
			t.Fatalf("seed %d: persisted last run = %+v", seed, persisted.LastRun)
		}
		hit := persisted.LastRun.Hits[0]
		if utf8.RuneCountInString(hit.Title) > maxPersistedFieldRunes ||
			utf8.RuneCountInString(hit.Project) > maxPersistedFieldRunes ||
			utf8.RuneCountInString(hit.CWD) > maxPersistedPathRunes ||
			utf8.RuneCountInString(hit.Branch) > maxPersistedFieldRunes ||
			utf8.RuneCountInString(hit.Model) > maxPersistedFieldRunes ||
			len(hit.Files) == 0 || utf8.RuneCountInString(hit.Files[0]) > maxPersistedPathRunes ||
			len(hit.Snippets) == 0 || utf8.RuneCountInString(hit.Snippets[0].Text) > maxPersistedSnippetRunes ||
			len(hit.Correlated) == 0 || utf8.RuneCountInString(hit.Correlated[0].Reason) > maxPersistedSnippetRunes {
			t.Fatalf("seed %d: persisted hit metadata was not bounded: %+v", seed, hit)
		}
		if utf8.RuneCountInString(persisted.LastRun.Program.Title) > maxPersistedFieldRunes {
			t.Fatalf("seed %d: persisted program title was not bounded: %q", seed, persisted.LastRun.Program.Title)
		}
		if persisted.History == nil || len(persisted.History) == 0 || utf8.RuneCountInString(persisted.History[0].Title) > maxPersistedFieldRunes {
			t.Fatalf("seed %d: persisted history title was not bounded: %+v", seed, persisted.History)
		}
		raw, err := os.ReadFile(s.path())
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(raw)) > maxStateFileBytes {
			t.Fatalf("seed %d: state file is %d bytes, above limit %d", seed, len(raw), maxStateFileBytes)
		}
		if len(res.Hits[0].Title) != len(huge) {
			t.Fatalf("seed %d: recordRun mutated the caller's result", seed)
		}
		sanitizedRuns++
	}
	if readsWithRecipes == 0 || readsWithHistory == 0 || readsWithRestores == 0 || readsWithSources == 0 {
		t.Fatalf("anti-vacuity: observed states recipes=%d history=%d restores=%d sources=%d",
			readsWithRecipes, readsWithHistory, readsWithRestores, readsWithSources)
	}
	if upserts == 0 || deletes == 0 || runs == 0 || sourceChanges == 0 || restores == 0 || rejected == 0 {
		t.Fatalf("anti-vacuity: upserts=%d deletes=%d runs=%d sources=%d restores=%d rejected=%d",
			upserts, deletes, runs, sourceChanges, restores, rejected)
	}
	if evictions == 0 {
		t.Fatal("anti-vacuity: history eviction never exercised")
	}
	if sanitizedRuns != seeds {
		t.Fatalf("anti-vacuity: persisted metadata sanitized for %d of %d seeds", sanitizedRuns, seeds)
	}
}
