package main

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func makeTestSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func TestStoreStateFileRequiresRegularFile(t *testing.T) {
	outside := t.TempDir()
	real := filepath.Join(outside, "outside.json")
	if err := os.WriteFile(real, []byte(`{"default_scope":"all","recipes":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	makeTestSymlink(t, real, filepath.Join(dir, stateFile))
	called := false
	if err := newStore(dir).read(func(*State) { called = true }); err == nil {
		t.Fatal("symlinked state file was read")
	}
	if called {
		t.Fatal("read callback ran for a symlinked state file")
	}
	if err := newStore(dir).update(func(*State, time.Time) error { called = true; return nil }); err == nil {
		t.Fatal("update accepted a symlinked state file")
	}
	if called {
		t.Fatal("update callback ran for a symlinked state file")
	}

	// A directory in place of the state file is refused too.
	dirPath := t.TempDir()
	if err := os.Mkdir(filepath.Join(dirPath, stateFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := newStore(dirPath).read(func(*State) {}); err == nil {
		t.Fatal("directory state path was accepted")
	}
}

func TestAPIReportsStateLoadFailureAsServerError(t *testing.T) {
	outside := t.TempDir()
	real := filepath.Join(outside, "outside.json")
	if err := os.WriteFile(real, []byte(`{"default_scope":"conversation","recipes":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	makeTestSymlink(t, real, filepath.Join(dir, stateFile))
	a := newApp(dir)
	code, out := get(t, a.handler(), "GET", "/search/hub/all/conversation?q=alpha")
	if code != 500 || out["code"] != "state" {
		t.Fatalf("state load failure = %d %v, want 500 state", code, out)
	}
	if strings.Contains(fmt.Sprint(out), dir) {
		t.Fatalf("API state error leaked host path: %v", out)
	}
}

func TestStoreStateFileRejectsOversizedFile(t *testing.T) {
	dir := t.TempDir()
	body := append([]byte(`{"default_scope":"all","recipes":[]}`), bytes.Repeat([]byte(" "), int(maxStateFileBytes))...)
	if err := os.WriteFile(filepath.Join(dir, stateFile), body, 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := newStore(dir).read(func(*State) { called = true }); err == nil {
		t.Fatal("oversized state file was read")
	}
	if called {
		t.Fatal("read callback ran for an oversized state file")
	}
}

func TestStoreMalformedStateErrorOmitsHostPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := newStore(dir).read(func(*State) {})
	if err == nil {
		t.Fatal("malformed state must fail")
	}
	if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), stateFile) {
		t.Fatalf("state error leaked host path: %v", err)
	}
}

func TestDataDirIgnoresSymlinkedLocator(t *testing.T) {
	oldLocator := locatorFile
	t.Cleanup(func() { locatorFile = oldLocator })
	loc := filepath.Join(t.TempDir(), "data-dir")
	locatorFile = func() string { return loc }

	existing := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside-locator")
	if err := os.WriteFile(outside, []byte(existing+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	makeTestSymlink(t, outside, loc)
	t.Setenv("PERSONA_SEARCH_AS_CODE_DATA", "")
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("AppData", cfg)
	t.Setenv("HOME", cfg)
	got, err := dataDir("")
	if err != nil {
		t.Fatalf("dataDir fallback: %v", err)
	}
	if got == existing {
		t.Fatal("dataDir followed a symlinked locator file")
	}
}

func TestMachineCacheRejectsSymlinkAndOversizedFile(t *testing.T) {
	dir := t.TempDir()
	f := newFleet(nil, nil, dir, nil)
	if err := os.MkdirAll(filepath.Join(dir, "machines"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.json")
	valid := `{"machine_id":"m-1","sessions":[{"session_id":"s1","turns":[{"line":1,"role":"user","text":"ok"}]}]}`
	if err := os.WriteFile(outside, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	makeTestSymlink(t, outside, f.cachePath("m-1"))
	if c := f.loadCache("m-1"); c != nil {
		t.Fatal("loadCache followed a symlinked cache file")
	}
	if err := os.Remove(f.cachePath("m-1")); err != nil {
		t.Fatal(err)
	}

	oldMax := maxMachineCacheBytes
	t.Cleanup(func() { maxMachineCacheBytes = oldMax })
	maxMachineCacheBytes = 64
	padded := valid + strings.Repeat(" ", 64)
	if err := os.WriteFile(f.cachePath("m-1"), []byte(padded), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := f.loadCache("m-1"); c != nil {
		t.Fatal("loadCache read an oversized cache file")
	}
	maxMachineCacheBytes = oldMax
	if err := os.WriteFile(f.cachePath("m-1"), []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := f.loadCache("m-1"); c == nil || len(c.Sessions) != 1 || c.Sessions[0].SessionID != "s1" {
		t.Fatalf("regular cache did not load: %+v", c)
	}
}

func TestVectorIndexRejectsSymlinkAndOversizedFile(t *testing.T) {
	dir := t.TempDir()
	e := hashEmbedder{dim: hashDim}
	vp := vectorPath(dir, e)
	if err := os.MkdirAll(filepath.Dir(vp), 0o700); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(&vecFile{Format: vecFormat, Embedder: e.ID(), Sessions: []*vecSession{{Machine: "", SessionID: "s1"}}}); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.gob")
	if err := os.WriteFile(outside, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	makeTestSymlink(t, outside, vp)
	if got := openVectorIndex(dir, e).stats().Sessions; got != 0 {
		t.Fatalf("openVectorIndex followed a symlinked index: %d sessions", got)
	}
	if err := os.Remove(vp); err != nil {
		t.Fatal(err)
	}

	oldMax := maxVectorIndexBytes
	t.Cleanup(func() { maxVectorIndexBytes = oldMax })
	maxVectorIndexBytes = int64(len(buf.Bytes()) - 1)
	if err := os.WriteFile(vp, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := openVectorIndex(dir, e).stats().Sessions; got != 0 {
		t.Fatalf("openVectorIndex read an oversized index: %d sessions", got)
	}
	maxVectorIndexBytes = oldMax
	if got := openVectorIndex(dir, e).stats().Sessions; got != 1 {
		t.Fatalf("regular vector index did not load: %d sessions", got)
	}
}
