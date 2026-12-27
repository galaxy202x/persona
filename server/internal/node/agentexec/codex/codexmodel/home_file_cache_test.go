package codexmodel_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
)

type testEffort struct{ Level string }

func TestHomeFileCacheReusesAndReloadsOnChange(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, "models_cache.json")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := codexmodel.NewHomeFileCache[testEffort]()
	loads := 0
	load := func(string) map[string]testEffort {
		loads++
		return map[string]testEffort{"gpt-a": {Level: "low"}}
	}

	e, ok := cache.Lookup(file, home, "gpt-a", load)
	if !ok || e.Level != "low" {
		t.Fatalf("lookup = %+v %v", e, ok)
	}
	if _, ok := cache.Lookup(file, home, "gpt-a", load); !ok || loads != 1 {
		t.Fatalf("unchanged file reloaded %d times", loads)
	}

	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(file, future, future); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.Lookup(file, home, "gpt-a", load); !ok || loads != 2 {
		t.Fatalf("changed file not reloaded: loads=%d ok=%v", loads, ok)
	}

	if _, ok := cache.Lookup(file, home, "missing", load); ok {
		t.Fatal("missing model must report listed=false")
	}
	if _, ok := cache.Lookup(file, "", "gpt-a", load); ok {
		t.Fatal("empty home must report listed=false")
	}
	if _, ok := cache.Lookup(file, home, "", load); ok {
		t.Fatal("empty model must report listed=false")
	}
}

func TestHomeFileCacheMissingFile(t *testing.T) {
	cache := codexmodel.NewHomeFileCache[testEffort]()
	loads := 0
	_, ok := cache.Lookup(filepath.Join(t.TempDir(), "absent.json"), t.TempDir(), "gpt-a",
		func(string) map[string]testEffort { loads++; return nil })
	if ok || loads != 0 {
		t.Fatalf("missing file: ok=%v loads=%d", ok, loads)
	}
}

func TestHomeFileCacheZeroValueNilLoadFileSwitchAndMissingEviction(t *testing.T) {
	home := t.TempDir()
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	fileA := filepath.Join(home, "a.json")
	fileB := filepath.Join(home, "b.json")
	for _, f := range []string{fileA, fileB} {
		if err := os.WriteFile(f, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(f, t0, t0); err != nil {
			t.Fatal(err)
		}
	}

	// Zero-value cache must work without NewHomeFileCache and must not panic on nil load.
	var zero codexmodel.HomeFileCache[testEffort]
	if _, ok := zero.Lookup(fileA, home, "gpt-a", nil); ok {
		t.Fatal("nil load must report listed=false")
	}
	e, ok := zero.Lookup(fileA, home, "gpt-a", func(string) map[string]testEffort {
		return map[string]testEffort{"gpt-a": {Level: "from-a"}}
	})
	if !ok || e.Level != "from-a" {
		t.Fatalf("zero-value lookup fileA = (%+v, %v), want from-a", e, ok)
	}

	// Switching file path for the same home (with identical mtime and size) must reload instead of returning stale fileA data.
	e, ok = zero.Lookup(fileB, home, "gpt-a", func(string) map[string]testEffort {
		return map[string]testEffort{"gpt-a": {Level: "from-b"}}
	})
	if !ok || e.Level != "from-b" {
		t.Fatalf("file switch lookup fileB = (%+v, %v), want from-b", e, ok)
	}

	// Removing fileB and recreating it with identical mtime/size must not serve the stale pre-removal entry.
	if err := os.Remove(fileB); err != nil {
		t.Fatal(err)
	}
	if _, ok := zero.Lookup(fileB, home, "gpt-a", func(string) map[string]testEffort {
		return map[string]testEffort{"gpt-a": {Level: "should-not-run"}}
	}); ok {
		t.Fatal("deleted file returned listed=true")
	}
	if err := os.WriteFile(fileB, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(fileB, t0, t0); err != nil {
		t.Fatal(err)
	}
	e, ok = zero.Lookup(fileB, home, "gpt-a", func(string) map[string]testEffort {
		return map[string]testEffort{"gpt-a": {Level: "recreated"}}
	})
	if !ok || e.Level != "recreated" {
		t.Fatalf("recreated fileB = (%+v, %v), want recreated", e, ok)
	}
}
