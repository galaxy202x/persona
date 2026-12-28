package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStoreMalformedStateFailsClosedAndPreservesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stateFile)
	orig := []byte(`{"recipes": [{"id": "broken"`)
	if err := os.WriteFile(path, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	s := newStore(dir)
	called := false
	if err := s.read(func(*State) { called = true }); err == nil {
		t.Fatal("malformed state must fail closed")
	}
	if called {
		t.Fatal("read callback must not run on a malformed state")
	}
	called = false
	if err := s.update(func(*State, time.Time) error { called = true; return nil }); err == nil {
		t.Fatal("update must refuse a malformed state")
	}
	if called {
		t.Fatal("update callback must not run on a malformed state")
	}
	if got, err := os.ReadFile(path); err != nil || !slices.Equal(got, orig) {
		t.Fatalf("malformed state file was modified: %q, %v", got, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}

	// A JSON value of the wrong type is refused the same way.
	if err := os.WriteFile(path, []byte(`{"default_scope": 5}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := newStore(dir).read(func(*State) {}); err == nil {
		t.Fatal("wrongly typed state must be refused")
	}

	// Valid JSON with null entries loads, drops the nulls, and repairs an unknown default scope.
	body := `{"default_scope":"bogus","recipes":[null,{"id":"ok","name":"n","scope":"conversation","code":"scan_sessions(query=\"x\")"}],"last_run":{"hits":[null,{"id":"session:x"}]}}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var got *State
	if err := newStore(dir).read(func(st *State) { got = st }); err != nil {
		t.Fatal(err)
	}
	if got.DefaultScope != "conversation" || len(got.Recipes) != 1 || got.Recipes[0].ID != "ok" {
		t.Fatalf("repaired state: scope=%q recipes=%+v", got.DefaultScope, got.Recipes)
	}
	if got.LastRun == nil || len(got.LastRun.Hits) != 1 || got.LastRun.Hits[0].ID != "session:x" {
		t.Fatalf("null hit was not dropped: %+v", got.LastRun)
	}

	// A missing state file yields the defaults.
	var fresh *State
	if err := newStore(t.TempDir()).read(func(st *State) { fresh = st }); err != nil {
		t.Fatal(err)
	}
	if fresh.DefaultScope != "conversation" || len(fresh.Recipes) != 0 || len(fresh.History) != 0 {
		t.Fatalf("fresh state defaults: %+v", fresh)
	}
}

func TestStoreSaveAtomicAndConcurrentUpdates(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	const writers, each = 8, 3
	start := make(chan struct{})
	ready := sync.WaitGroup{}
	ready.Add(writers)
	errs := make(chan error, writers*each+16)
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			ready.Done()
			<-start
			for j := 0; j < each; j++ {
				id := fmt.Sprintf("r-%d-%d", w, j)
				if err := s.update(func(st *State, now time.Time) error {
					_, err := st.upsertRecipe(RecipeInput{
						ID: id, Name: id, Code: `scan_sessions(query="alpha") |> limit(n=5)`,
					}, now)
					return err
				}); err != nil {
					errs <- err
				}
			}
		}(w)
	}
	done := make(chan struct{})
	readers := sync.WaitGroup{}
	var readerErrOnce sync.Once
	reportReaderErr := func(err error) {
		readerErrOnce.Do(func() { errs <- err })
	}
	for r := 0; r < 4; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				if err := s.read(func(st *State) {
					if !isValidScope(st.DefaultScope) {
						reportReaderErr(fmt.Errorf("corrupted default scope %q", st.DefaultScope))
					}
				}); err != nil {
					reportReaderErr(err)
				}
			}
		}()
	}
	ready.Wait()
	close(start)
	wg.Wait()
	close(done)
	readers.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	var st *State
	if err := s.read(func(x *State) { st = x }); err != nil {
		t.Fatal(err)
	}
	if len(st.Recipes) != writers*each {
		t.Fatalf("recipes after concurrent updates = %d, want %d", len(st.Recipes), writers*each)
	}
	seen := map[string]bool{}
	for _, r := range st.Recipes {
		if seen[r.ID] {
			t.Fatalf("duplicate recipe %q after concurrent updates", r.ID)
		}
		seen[r.ID] = true
	}
	raw, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	var decoded State
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("saved state is not valid JSON: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}

	// An in-memory store (no directory) persists between update and read without touching disk.
	mem := newStore("")
	if err := mem.update(func(st *State, _ time.Time) error {
		st.DefaultScope = "all"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var scope string
	if err := mem.read(func(st *State) { scope = st.DefaultScope }); err != nil || scope != "all" {
		t.Fatalf("memory store scope = %q, %v", scope, err)
	}
}

func TestStoreRecipeValidationAndCaps(t *testing.T) {
	now := t0
	st := &State{Recipes: []*Recipe{}}
	validCode := `scan_sessions(query="x") |> limit(n=5)`
	bad := []RecipeInput{
		{ID: "Bad", Name: "n", Code: validCode},
		{ID: "a", Name: "n", Code: validCode},
		{ID: "ok", Name: "", Code: validCode},
		{ID: "ok", Name: strings.Repeat("长", 81), Code: validCode},
		{ID: "ok", Name: "n", Scope: "bogus", Code: validCode},
		{ID: "ok", Name: "n", Code: "   "},
		{ID: "ok", Name: "n", Code: strings.Repeat("x", maxCodeLen+1)},
		{ID: "ok", Name: "n", Code: "scan_sessions("},
		{ID: "ok", Name: "n", Code: `where(role="user")`},
	}
	for i, in := range bad {
		if _, err := st.upsertRecipe(in, now); err == nil {
			t.Fatalf("case %d (%+v) must be refused", i, in)
		}
	}
	if len(st.Recipes) != 0 {
		t.Fatalf("invalid recipes were stored: %+v", st.Recipes)
	}

	// Missing ID derives a slug from the name; defaults fill scope and an unknown icon falls back to "code".
	r, err := st.upsertRecipe(RecipeInput{Name: "Quota Triage!", Icon: "not-an-icon", Code: validCode}, now)
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != "recipe-quota-triage" || r.Icon != "code" || r.Scope != "conversation" || !r.UpdatedAt.Equal(now) {
		t.Fatalf("derived recipe = %+v", r)
	}
	if _, err := st.upsertRecipe(RecipeInput{ID: "r-icon", Name: "n", Icon: "star", Code: validCode}, now); err != nil {
		t.Fatal(err)
	}
	if got := st.recipe("r-icon"); got == nil || got.Icon != "star" {
		t.Fatalf("known icon not kept: %+v", got)
	}
	// A non-ASCII name still produces a valid ID.
	rn, err := st.upsertRecipe(RecipeInput{Name: "中文名称", Code: validCode}, now)
	if err != nil || !validID.MatchString(rn.ID) || !strings.HasPrefix(rn.ID, "recipe-") {
		t.Fatalf("non-ASCII slug = %+v, %v", rn, err)
	}
	// Updating an existing recipe keeps its identity and count.
	later := now.Add(time.Minute)
	upd, err := st.upsertRecipe(RecipeInput{ID: "r-icon", Name: "renamed", Icon: "star", Code: `scan_sessions(query="y")`}, later)
	if err != nil || upd.Name != "renamed" || !upd.UpdatedAt.Equal(later) {
		t.Fatalf("update = %+v, %v", upd, err)
	}
	count := len(st.Recipes)

	// Built-in recipes can be overridden and then deleted, revealing the original again.
	if _, err := st.upsertRecipe(RecipeInput{ID: "error-triage", Name: "我的报错", Code: validCode}, now); err != nil {
		t.Fatal(err)
	}
	all := st.allRecipes()
	if len(all) != 6 || all[0].ID != "error-triage" || all[0].Name != "我的报错" || !all[0].Builtin ||
		all[1].ID != "cross-session-context" || all[2].ID != "model-harness-audit" {
		t.Fatalf("builtin override = %+v", all)
	}
	if got := st.recipe("error-triage"); got == nil || got.Name != "我的报错" {
		t.Fatalf("recipe lookup after override = %+v", got)
	}
	if err := st.deleteRecipe(" error-triage "); err != nil {
		t.Fatal(err)
	}
	if got := st.recipe("error-triage"); got == nil || got.Name != "最近的报错" || !got.Builtin {
		t.Fatalf("builtin not restored after deleting override: %+v", got)
	}
	if err := st.deleteRecipe("error-triage"); err == nil {
		t.Fatal("unmodified builtin must not be deletable")
	}
	if err := st.deleteRecipe("does-not-exist"); err == nil {
		t.Fatal("unknown recipe deletion must fail")
	}
	if len(st.Recipes) != count {
		t.Fatalf("override cycle changed custom recipe count: %d vs %d", len(st.Recipes), count)
	}

	// The custom recipe cap refuses a new ID but still allows updates.
	capSt := &State{Recipes: []*Recipe{}}
	for i := 0; i < maxRecipes; i++ {
		id := fmt.Sprintf("cap-%02d", i)
		if _, err := capSt.upsertRecipe(RecipeInput{ID: id, Name: id, Code: validCode}, now); err != nil {
			t.Fatalf("fill recipe %d: %v", i, err)
		}
	}
	if _, err := capSt.upsertRecipe(RecipeInput{ID: "cap-extra", Name: "extra", Code: validCode}, now); err == nil {
		t.Fatal("recipe over the cap must be refused")
	}
	if _, err := capSt.upsertRecipe(RecipeInput{ID: "cap-00", Name: "updated", Code: validCode}, now); err != nil {
		t.Fatalf("updating an existing recipe at the cap: %v", err)
	}

	// recordRun keeps only the newest history entries and stores the last result.
	hist := &State{Recipes: []*Recipe{}}
	for i := 0; i < maxHistory+5; i++ {
		hist.recordRun(&ExecutionResult{
			Program:      SearchProgram{Title: fmt.Sprintf("run-%d", i), Scope: "conversation"},
			TotalMatches: i, StepTraces: []StepTrace{{Op: "scan_sessions"}},
		}, now.Add(time.Duration(i)*time.Second))
	}
	if len(hist.History) != maxHistory || hist.History[0].Title != fmt.Sprintf("run-%d", maxHistory+4) {
		t.Fatalf("history cap: len=%d first=%q", len(hist.History), hist.History[0].Title)
	}
	if hist.LastRun == nil || hist.LastRun.TotalMatches != maxHistory+4 || hist.History[0].StepCount != 1 {
		t.Fatalf("recordRun summary: %+v %+v", hist.LastRun, hist.History[0])
	}

	// Restore notices replace by entry, keep the newest first, and cap at maxRestoreNotices.
	rest := &State{}
	for i := 0; i < maxRestoreNotices+2; i++ {
		rest.setRestore(RestoreNotice{EntryID: fmt.Sprintf("e%d", i), Running: true})
	}
	if len(rest.Restores) != maxRestoreNotices || rest.Restores[0].EntryID != "e6" {
		t.Fatalf("restore notice cap: %+v", rest.Restores)
	}
	if !rest.restoreRunning("e6") || rest.restoreRunning("e0") {
		t.Fatalf("restoreRunning mismatch: %+v", rest.Restores)
	}
	rest.setRestore(RestoreNotice{EntryID: "e5", Running: false, OK: true})
	if rest.Restores[0].EntryID != "e5" || rest.Restores[0].Running || !rest.Restores[0].OK {
		t.Fatalf("restore notice replacement: %+v", rest.Restores)
	}
	if rest.restoreRunning("e5") {
		t.Fatal("a finished restore must not report running")
	}
}

func TestPruneIndexesOnlyRemovesDerivedFiles(t *testing.T) {
	dir := t.TempDir()
	machinesDir := filepath.Join(dir, "machines")
	vectorsDir := filepath.Join(dir, "vectors")
	for _, d := range []string{machinesDir, vectorsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	keepName := cacheFileName("m-keep")
	dropName := cacheFileName("m-drop")
	hexStem := strings.Repeat("a", 16)
	vecName := hexStem + ".gob"
	keepPath := filepath.Join(machinesDir, keepName)
	dropPath := filepath.Join(machinesDir, dropName)
	vecPath := filepath.Join(vectorsDir, vecName)
	unrelated := []string{
		filepath.Join(dir, "notes.txt"),
		filepath.Join(machinesDir, "notes.txt"),
		filepath.Join(machinesDir, "abc.json"),
		filepath.Join(machinesDir, strings.Repeat("A", 16)+".json"),
		filepath.Join(vectorsDir, strings.Repeat("B", 16)+".gob"),
		filepath.Join(vectorsDir, hexStem+".json"),
	}
	for _, p := range append([]string{keepPath, vecPath}, unrelated...) {
		write(p)
	}
	// A directory whose name looks like a derived cache file must never be removed or read as a file.
	dirTrap := filepath.Join(machinesDir, strings.Repeat("b", 16)+".json")
	if err := os.Mkdir(dirTrap, 0o755); err != nil {
		t.Fatal(err)
	}

	s := newStore(dir)
	st := &State{Recipes: []*Recipe{}, LastRun: &ExecutionResult{Machines: []MachineRun{{ID: "m-keep"}}}}
	if err := s.pruneIndexes(st, []string{"m-keep"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keepPath); err != nil {
		t.Fatalf("selected machine cache removed: %v", err)
	}
	if _, err := os.Stat(vecPath); err != nil {
		t.Fatalf("vectors removed when no machine cache was dropped: %v", err)
	}
	if st.LastRun == nil {
		t.Fatal("last run of a still-selected machine was cleared")
	}
	for _, p := range unrelated {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("unrelated file %s removed: %v", p, err)
		}
	}
	if fi, err := os.Stat(dirTrap); err != nil || !fi.IsDir() {
		t.Fatalf("directory trap was touched: %v %v", fi, err)
	}

	// Dropping a deselected machine's cache also drops derived vectors, keeping the selected cache.
	write(dropPath)
	if err := s.pruneIndexes(st, []string{"m-keep"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dropPath); !os.IsNotExist(err) {
		t.Fatalf("deselected machine cache kept: %v", err)
	}
	if _, err := os.Stat(keepPath); err != nil {
		t.Fatalf("selected machine cache removed: %v", err)
	}
	if _, err := os.Stat(vecPath); !os.IsNotExist(err) {
		t.Fatalf("vectors kept after dropping a machine cache: %v", err)
	}
	for _, p := range unrelated {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("unrelated file %s removed with a cache drop: %v", p, err)
		}
	}

	// A changed source set drops every derived machine cache and all vectors, still leaving unrelated files alone.
	write(vecPath)
	if err := s.pruneIndexes(st, []string{"m-keep"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keepPath); !os.IsNotExist(err) {
		t.Fatalf("machine cache survived a source change: %v", err)
	}
	if _, err := os.Stat(vecPath); !os.IsNotExist(err) {
		t.Fatalf("vector index survived a source change: %v", err)
	}
	for _, p := range unrelated {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("unrelated file %s removed on source change: %v", p, err)
		}
	}

	// A last run naming a computer no longer selected is cleared, which also drops derived files.
	write(keepPath)
	write(vecPath)
	st2 := &State{Recipes: []*Recipe{}, LastRun: &ExecutionResult{Machines: []MachineRun{{ID: "m-other"}}}}
	if err := s.pruneIndexes(st2, []string{"m-keep"}, false); err != nil {
		t.Fatal(err)
	}
	if st2.LastRun != nil {
		t.Fatalf("last run of a deselected machine was kept: %+v", st2.LastRun)
	}
	if _, err := os.Stat(vecPath); !os.IsNotExist(err) {
		t.Fatalf("vectors kept after clearing the last run: %v", err)
	}

	// A store without a data directory and a missing cache directory are both harmless.
	if err := newStore("").pruneIndexes(&State{}, []string{"m"}, false); err != nil {
		t.Fatalf("memory store prune: %v", err)
	}
	empty := newStore(t.TempDir())
	if err := empty.pruneIndexes(&State{}, []string{"m"}, false); err != nil {
		t.Fatalf("missing cache directories: %v", err)
	}
}

func TestSplitDirsAndDataDirResolution(t *testing.T) {
	if got := splitDirs(" a , b;c\n a ,, ; "); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("splitDirs = %q", got)
	}
	if got := splitDirs("   "); len(got) != 0 {
		t.Fatalf("splitDirs blank = %q", got)
	}
	if runtime.GOOS != "windows" {
		home := t.TempDir()
		t.Setenv("HOME", home)
		got := splitDirs("~/one, ~/one, two")
		want := []string{filepath.Join(home, "one"), "two"}
		if !slices.Equal(got, want) {
			t.Fatalf("splitDirs tilde = %q, want %q", got, want)
		}
	}

	oldLocator := locatorFile
	t.Cleanup(func() { locatorFile = oldLocator })
	loc := filepath.Join(t.TempDir(), "data-dir")
	locatorFile = func() string { return loc }

	// An explicit flag wins unchanged over environment and locator.
	t.Setenv("PERSONA_SEARCH_AS_CODE_DATA", "from-env")
	if got, err := dataDir("from-flag"); err != nil || got != "from-flag" {
		t.Fatalf("flag data dir = %q, %v", got, err)
	}
	// The environment wins over the locator, trimmed.
	t.Setenv("PERSONA_SEARCH_AS_CODE_DATA", "  from-env  ")
	if got, err := dataDir(""); err != nil || got != "from-env" {
		t.Fatalf("env data dir = %q, %v", got, err)
	}
	// The locator is used only when it names an existing directory.
	t.Setenv("PERSONA_SEARCH_AS_CODE_DATA", "")
	existing := t.TempDir()
	rememberDataDir(existing)
	if got, err := dataDir(""); err != nil || got != existing {
		t.Fatalf("locator data dir = %q, %v", got, err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(loc); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("locator file mode: %v %v", fi, err)
		}
	}
	// A locator pointing at a missing directory falls back to the config directory.
	if err := os.WriteFile(loc, []byte(filepath.Join(t.TempDir(), "missing")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("AppData", cfg)
	t.Setenv("HOME", cfg)
	fallback, err := dataDir("")
	if err != nil || fallback == "" || fallback == existing {
		t.Fatalf("fallback data dir = %q, %v", fallback, err)
	}
	if runtime.GOOS == "linux" {
		if want := filepath.Join(cfg, "persona-search-as-code", "data"); fallback != want {
			t.Fatalf("fallback data dir = %q, want %q", fallback, want)
		}
	}
	// An empty directory name is never written to the locator.
	_ = os.Remove(loc)
	rememberDataDir("")
	if _, err := os.Stat(loc); !os.IsNotExist(err) {
		t.Fatalf("empty data dir wrote a locator: %v", err)
	}
}

func TestStateScanStateSourcesAndChangeDetection(t *testing.T) {
	st := &State{
		SessionDirs: []string{"s1"}, RepoDirs: []string{"r1"}, ColdTextDirs: []string{"c1"},
		DefaultScope: "all", LastRun: &ExecutionResult{},
	}
	scan := st.scanState()
	if !slices.Equal(scan.SessionDirs, []string{"s1"}) || !slices.Equal(scan.RepoDirs, []string{"r1"}) ||
		!slices.Equal(scan.ColdTextDirs, []string{"c1"}) {
		t.Fatalf("scanState copies = %+v", scan)
	}
	scan.SessionDirs[0], scan.RepoDirs[0], scan.ColdTextDirs[0] = "x", "y", "z"
	if st.SessionDirs[0] != "s1" || st.RepoDirs[0] != "r1" || st.ColdTextDirs[0] != "c1" {
		t.Fatal("scanState must deep-copy the directory slices")
	}
	if scan.DefaultScope != "" || scan.LastRun != nil {
		t.Fatalf("scanState must carry only the directories: %+v", scan)
	}

	if !st.sameSources(&State{SessionDirs: []string{"s1"}, RepoDirs: []string{"r1"}, ColdTextDirs: []string{"c1"}}) {
		t.Fatal("identical sources must compare equal")
	}
	if st.sameSources(&State{SessionDirs: []string{"s1"}}) {
		t.Fatal("different sources must not compare equal")
	}
	if st.setSources("s1", "r1", "c1") || st.LastRun == nil {
		t.Fatal("unchanged sources must keep the last run")
	}
	if st.setSources("s1", "r2", "c1") {
		t.Fatal("changing only repository dirs is not a replaced transcript/archive source")
	}
	if st.LastRun != nil {
		t.Fatal("any source change must clear the last run")
	}
	st.LastRun = &ExecutionResult{}
	if !st.setSources("s2,r3", "r2", "c1") {
		t.Fatal("changing session dirs must report a replaced source")
	}
	if !slices.Equal(st.SessionDirs, []string{"s2", "r3"}) || st.LastRun != nil {
		t.Fatalf("setSources sessions = %q lastRun=%v", st.SessionDirs, st.LastRun)
	}
	if !st.setSources("", "", "") || len(st.SessionDirs)+len(st.RepoDirs)+len(st.ColdTextDirs) != 0 {
		t.Fatalf("clearing sources: %+v", st)
	}
	fresh := &State{}
	if fresh.setSources("a", "", "") {
		t.Fatal("first-time sources are not a replacement")
	}

	// Store change detection notices an external state write and stays quiet when nothing changed.
	dir := t.TempDir()
	s := newStore(dir)
	if s.changed() {
		t.Fatal("a store with no state file yet has not changed")
	}
	path := filepath.Join(dir, stateFile)
	if err := os.WriteFile(path, []byte(`{"default_scope":"all","recipes":[]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !s.changed() || s.changed() {
		t.Fatal("an external state write must be reported exactly once")
	}
	if err := s.update(func(st *State, _ time.Time) error {
		st.DefaultScope = "conversation"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if s.changed() {
		t.Fatal("the store's own save must update its seen stamp")
	}
	if err := os.WriteFile(path, []byte(`{"default_scope":"conversation","recipes":[],"history":[{"id":"run-1"}]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !s.changed() {
		t.Fatal("a later external write must be noticed")
	}

	if !isValidScope("conversation") || !isValidScope("all") || !isValidScope("user") ||
		!isValidScope("assistant") || !isValidScope("errors") {
		t.Fatal("every documented scope must be valid")
	}
	for _, bad := range []string{"", "ALL", "all ", "unknown"} {
		if isValidScope(bad) {
			t.Fatalf("scope %q must be refused", bad)
		}
	}
	for _, scope := range scopes {
		if scopeLabels[scope] == "" {
			t.Fatalf("scope %q has no label", scope)
		}
	}
	ids := map[string]bool{
		"ab": true, "a_b-c9": true, strings.Repeat("a", 48): true,
		"a": false, "Ab": false, "9ab": false, "a.": false, "a b": false, strings.Repeat("a", 49): false, "": false,
	}
	for id, want := range ids {
		if got := validID.MatchString(id); got != want {
			t.Fatalf("validID(%q) = %v, want %v", id, got, want)
		}
	}
}
