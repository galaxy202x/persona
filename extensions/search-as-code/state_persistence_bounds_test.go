package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRecordRunPersistsBoundedState(t *testing.T) {
	oldMax := maxStateFileBytes
	t.Cleanup(func() { maxStateFileBytes = oldMax })
	maxStateFileBytes = 64 << 10
	dir := t.TempDir()
	s := newStore(dir)

	huge := strings.Repeat("x", 1<<20)
	res := &ExecutionResult{
		Program: SearchProgram{Title: "run", Query: "alpha", Scope: "conversation", CodeListing: `scan_sessions(query="alpha")`},
		Hits: []*SearchHit{{
			ID: "session:s1", SessionID: "s1", SourceKind: "session",
			Title: huge, Project: huge, CWD: huge, Branch: huge, Model: huge, Harness: "claude-code",
			UpdatedAt:  t0,
			Files:      []string{huge},
			Snippets:   []EvidenceSnippet{{Role: "User", Text: huge}},
			Correlated: []CorrelatedRef{{ID: "session:s2", Title: huge, SharedKey: huge, Reason: huge}},
		}},
		TotalMatches: 1,
		RanAt:        t0,
	}
	if err := s.update(func(st *State, now time.Time) error {
		st.recordRun(res, now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(raw)) > maxStateFileBytes {
		t.Fatalf("persisted state is %d bytes, above limit %d", len(raw), maxStateFileBytes)
	}
	var got *State
	if err := s.read(func(st *State) { got = st }); err != nil {
		t.Fatal(err)
	}
	if got.LastRun == nil || len(got.LastRun.Hits) != 1 {
		t.Fatalf("last run hits were not persisted: %+v", got.LastRun)
	}
	hit := got.LastRun.Hits[0]
	if utf8.RuneCountInString(hit.Title) > maxPersistedFieldRunes ||
		utf8.RuneCountInString(hit.Project) > maxPersistedFieldRunes ||
		utf8.RuneCountInString(hit.CWD) > maxPersistedPathRunes ||
		utf8.RuneCountInString(hit.Branch) > maxPersistedFieldRunes ||
		utf8.RuneCountInString(hit.Model) > maxPersistedFieldRunes ||
		len(hit.Files) == 0 || utf8.RuneCountInString(hit.Files[0]) > maxPersistedPathRunes ||
		len(hit.Snippets) == 0 || utf8.RuneCountInString(hit.Snippets[0].Text) > maxPersistedSnippetRunes ||
		len(hit.Correlated) == 0 || utf8.RuneCountInString(hit.Correlated[0].Reason) > maxPersistedSnippetRunes {
		t.Fatalf("persisted hit metadata was not bounded: %+v", hit)
	}
	if len(res.Hits[0].Title) != len(huge) {
		t.Fatal("recordRun mutated the caller's result")
	}

	// The state stays readable and writable after recording the huge result.
	if err := s.update(func(st *State, _ time.Time) error {
		st.DefaultScope = "all"
		st.LastRun = nil
		return nil
	}); err != nil {
		t.Fatalf("update after bounded recordRun: %v", err)
	}
	if err := newStore(dir).read(func(st *State) {
		if st.DefaultScope != "all" || st.LastRun != nil {
			t.Fatalf("state after clearing last run: %+v", st)
		}
	}); err != nil {
		t.Fatalf("load after update: %v", err)
	}
}

func TestPersistedStateDropsRegenerableLastRunWhenOverLimit(t *testing.T) {
	oldMax := maxStateFileBytes
	t.Cleanup(func() { maxStateFileBytes = oldMax })
	maxStateFileBytes = 8 << 10
	dir := t.TempDir()
	s := newStore(dir)
	if err := s.update(func(st *State, now time.Time) error {
		_, err := st.upsertRecipe(RecipeInput{ID: "keep-recipe", Name: "Keep", Code: `scan_sessions(query="alpha")`}, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	huge := strings.Repeat("y", 4096)
	hits := make([]*SearchHit, 50)
	for i := range hits {
		hits[i] = &SearchHit{
			ID: fmt.Sprintf("session:s%d", i), SessionID: fmt.Sprintf("s%d", i), SourceKind: "session",
			Title: huge, Project: huge, CWD: huge, Branch: huge, Model: huge, UpdatedAt: t0,
			Snippets: []EvidenceSnippet{{Role: "User", Text: huge}},
		}
	}
	if err := s.update(func(st *State, now time.Time) error {
		st.recordRun(&ExecutionResult{
			Program: SearchProgram{Title: "run", Query: "alpha", Scope: "conversation", CodeListing: `scan_sessions(query="alpha")`},
			Hits:    hits, TotalMatches: len(hits), RanAt: t0,
		}, now)
		return nil
	}); err != nil {
		t.Fatalf("update with regenerable oversized result: %v", err)
	}
	raw, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(raw)) > maxStateFileBytes {
		t.Fatalf("persisted state is %d bytes, above limit %d", len(raw), maxStateFileBytes)
	}
	if err := s.read(func(st *State) {
		if st.recipe("keep-recipe") == nil {
			t.Fatal("recipe was lost while dropping the regenerable result")
		}
		if st.LastRun != nil && len(st.LastRun.Hits) != 0 {
			t.Fatalf("oversized last run hits were not dropped: %d", len(st.LastRun.Hits))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.update(func(st *State, _ time.Time) error {
		st.DefaultScope = "all"
		return nil
	}); err != nil {
		t.Fatalf("update after dropping result: %v", err)
	}
}

func TestSaveRejectsOversizedNonRegenerableState(t *testing.T) {
	oldMax := maxStateFileBytes
	t.Cleanup(func() { maxStateFileBytes = oldMax })
	maxStateFileBytes = 256
	dir := t.TempDir()
	s := newStore(dir)
	if err := s.update(func(st *State, _ time.Time) error {
		st.DefaultScope = "all"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(before)) > maxStateFileBytes {
		t.Fatalf("fixture state is %d bytes, above limit %d", len(before), maxStateFileBytes)
	}
	seenBefore := s.seen

	huge := strings.Repeat("z", 4096)
	// Even after the regenerable LastRun is dropped, the oversized sources keep the state above the limit.
	big := &State{
		DefaultScope: "all",
		SessionDirs:  []string{huge},
		Recipes:      []*Recipe{},
		LastRun: &ExecutionResult{
			Program: SearchProgram{Title: "run", Query: "alpha", Scope: "conversation"},
			Hits:    []*SearchHit{{ID: "session:x", Title: huge, CWD: huge}},
			RanAt:   t0,
		},
	}
	if err := s.save(big); !errors.Is(err, errFileTooLarge) {
		t.Fatalf("oversized save err = %v, want errFileTooLarge", err)
	}
	if s.seen != seenBefore {
		t.Fatal("failed save polluted the store's seen stamp")
	}
	if err := s.update(func(st *State, now time.Time) error {
		st.SessionDirs = []string{huge}
		st.recordRun(&ExecutionResult{
			Program: SearchProgram{Title: "run", Scope: "conversation"},
			Hits:    []*SearchHit{{ID: "session:x", Title: huge, CWD: huge}},
			RanAt:   t0,
		}, now)
		return nil
	}); !errors.Is(err, errFileTooLarge) {
		t.Fatalf("oversized update err = %v, want errFileTooLarge", err)
	}
	after, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("failed save overwrote the readable state file")
	}
	if tmps, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(tmps) != 0 {
		t.Fatalf("temporary files left behind: %v", tmps)
	}
	var got *State
	if err := s.read(func(st *State) { got = st }); err != nil {
		t.Fatalf("load after failed save: %v", err)
	}
	if got.DefaultScope != "all" || len(got.SessionDirs) != 0 || got.LastRun != nil {
		t.Fatalf("state after failed save = %+v", got)
	}
	if err := s.update(func(st *State, _ time.Time) error {
		st.DefaultScope = "conversation"
		return nil
	}); err != nil {
		t.Fatalf("normal update after failed save: %v", err)
	}
	if err := s.read(func(st *State) {
		if st.DefaultScope != "conversation" {
			t.Fatalf("default scope after update = %q", st.DefaultScope)
		}
	}); err != nil {
		t.Fatal(err)
	}

	// The in-memory store enforces the same limit without replacing its saved state.
	mem := newStore("")
	if err := mem.update(func(st *State, _ time.Time) error {
		st.DefaultScope = "all"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	memBefore := slicesCloneBytes(mem.mem)
	if err := mem.update(func(st *State, _ time.Time) error {
		st.SessionDirs = []string{huge}
		return nil
	}); !errors.Is(err, errFileTooLarge) {
		t.Fatalf("in-memory oversized update err = %v, want errFileTooLarge", err)
	}
	if !bytes.Equal(mem.mem, memBefore) {
		t.Fatal("failed in-memory save replaced the stored state")
	}
	if err := mem.read(func(st *State) { got = st }); err != nil {
		t.Fatal(err)
	}
	if got.DefaultScope != "all" || len(got.SessionDirs) != 0 {
		t.Fatalf("in-memory state after failed save = %+v", got)
	}
}

func slicesCloneBytes(b []byte) []byte { return append([]byte(nil), b...) }
