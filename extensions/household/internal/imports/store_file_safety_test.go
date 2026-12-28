package imports

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const oversizedDraftFileBytes = 16 << 20

func TestStoreRefusesSymlinkedDraftFile(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.json")
	if err := os.WriteFile(real, []byte(`{"version":1,"drafts":[],"applied":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, "imports.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	imp := openTestStore(dir)
	if err := imp.View(func(*State) error { return nil }); err == nil {
		t.Fatal("a symlinked draft file was read")
	}
}

func TestStoreRefusesOversizedDraftFile(t *testing.T) {
	dir := t.TempDir()
	body := `{"version":1,"drafts":[],"applied":[],"pad":"` + strings.Repeat("a", oversizedDraftFileBytes) + `"}`
	if err := os.WriteFile(filepath.Join(dir, "imports.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	imp := openTestStore(dir)
	if err := imp.View(func(*State) error { return nil }); err == nil {
		t.Fatal("an oversized draft file was read")
	}
}

func TestStoreErrorsDoNotExposeHostPaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "imports.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	imp := openTestStore(dir)
	err := imp.View(func(*State) error { return nil })
	if err == nil {
		t.Fatal("a broken draft file was accepted")
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("draft error exposed the host path: %v", err)
	}
}

func TestStoreConcurrentUpdatesAreSerialized(t *testing.T) {
	dir := t.TempDir()
	const workers = 24
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			imp := Open(dir)
			errs <- imp.Update(func(st *State, _ time.Time) error {
				st.Seq++
				return nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	imp := openTestStore(dir)
	var seq int
	if err := imp.View(func(st *State) error { seq = st.Seq; return nil }); err != nil {
		t.Fatal(err)
	}
	if seq != workers {
		t.Fatalf("seq = %d, want %d", seq, workers)
	}
}
