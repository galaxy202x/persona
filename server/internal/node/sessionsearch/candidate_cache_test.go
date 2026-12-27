package sessionsearch

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestCandidateCacheInvalidatesOnSizeOrMtimeChange(t *testing.T) {
	c := NewCandidateCache()
	p := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(p, t1, t1); err != nil {
		t.Fatal(err)
	}
	st1, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, _, ok := c.Get(p, st1); ok {
		t.Fatal("empty cache must miss")
	}

	c.Put(p, st1, "id-1", "Fix retry", "/work/app", true)
	title, cwd, eligible, ok := c.Get(p, st1)
	if !ok || !eligible || title != "Fix retry" || cwd != "/work/app" {
		t.Fatalf("cache hit = (%q, %q, %v, %v), want (Fix retry, /work/app, true, true)", title, cwd, eligible, ok)
	}

	// Mtime change invalidates the entry.
	t2 := t1.Add(time.Second)
	if err := os.Chtimes(p, t2, t2); err != nil {
		t.Fatal(err)
	}
	st2, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := c.Get(p, st2); ok {
		t.Fatal("mtime change must invalidate cached candidate")
	}

	// Size change invalidates the entry even with the same mtime.
	c.Put(p, st2, "id-1", "", "", false)
	if _, _, elig, ok := c.Get(p, st2); !ok || elig {
		t.Fatalf("ineligible entry must be cached as hit with eligible=false, got (%v, %v)", elig, ok)
	}
	if err := os.WriteFile(p, []byte("hello world"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, t2, t2); err != nil {
		t.Fatal(err)
	}
	st3, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := c.Get(p, st3); ok {
		t.Fatal("size change must invalidate cached candidate")
	}
}

func TestCandidateCacheConcurrentAccess(t *testing.T) {
	c := NewCandidateCache()
	p := filepath.Join(t.TempDir(), "concurrent.jsonl")
	if err := os.WriteFile(p, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				c.Put(p, st, "id", "Title", "/work", true)
				c.Get(p, st)
			}
		}()
	}
	wg.Wait()
}

func TestCandidateCacheZeroValuePutAndGet(t *testing.T) {
	var c CandidateCache
	p := filepath.Join(t.TempDir(), "zero.jsonl")
	if err := os.WriteFile(p, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	c.Put(p, st, "id-z", "Zero Title", "/work/z", true)
	title, cwd, eligible, ok := c.Get(p, st)
	if !ok || !eligible || title != "Zero Title" || cwd != "/work/z" {
		t.Fatalf("zero-value cache Get = (%q, %q, %v, %v)", title, cwd, eligible, ok)
	}
}
