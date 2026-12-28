//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func makeTestFIFO(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
}

func TestStateCacheAndVectorReadsRejectFIFO(t *testing.T) {
	t.Run("state", func(t *testing.T) {
		dir := t.TempDir()
		makeTestFIFO(t, filepath.Join(dir, stateFile))
		done := make(chan error, 1)
		go func() {
			done <- newStore(dir).read(func(*State) {})
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("FIFO state file was accepted")
			}
			if errors.Is(err, os.ErrNotExist) {
				t.Fatalf("FIFO state file reported as missing: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("store read blocked on a FIFO state file")
		}
	})

	t.Run("machine cache", func(t *testing.T) {
		dir := t.TempDir()
		f := newFleet(nil, nil, dir, nil)
		if err := os.MkdirAll(filepath.Join(dir, "machines"), 0o700); err != nil {
			t.Fatal(err)
		}
		makeTestFIFO(t, f.cachePath("m-1"))
		done := make(chan *machineCache, 1)
		go func() { done <- f.loadCache("m-1") }()
		select {
		case c := <-done:
			if c != nil {
				t.Fatalf("FIFO cache was loaded: %+v", c)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("loadCache blocked on a FIFO cache file")
		}
	})

	t.Run("session symlink to FIFO", func(t *testing.T) {
		outside := t.TempDir()
		fifo := filepath.Join(outside, "blocked.jsonl")
		makeTestFIFO(t, fifo)
		root := t.TempDir()
		dir := filepath.Join(root, ".claude", "projects", "-work-blocked")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		makeTestSymlink(t, fifo, filepath.Join(dir, "linked.jsonl"))
		done := make(chan int, 1)
		go func() {
			sessions, _ := loadSessions(&State{SessionDirs: []string{root}})
			done <- len(sessions)
		}()
		select {
		case n := <-done:
			if n != 0 {
				t.Fatalf("symlink to FIFO loaded %d sessions", n)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("loadSessions blocked on a symlinked FIFO transcript")
		}
	})

	t.Run("vector index", func(t *testing.T) {
		dir := t.TempDir()
		e := hashEmbedder{dim: hashDim}
		vp := vectorPath(dir, e)
		if err := os.MkdirAll(filepath.Dir(vp), 0o700); err != nil {
			t.Fatal(err)
		}
		makeTestFIFO(t, vp)
		done := make(chan int, 1)
		go func() { done <- openVectorIndex(dir, e).stats().Sessions }()
		select {
		case n := <-done:
			if n != 0 {
				t.Fatalf("FIFO vector index reported %d sessions", n)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("openVectorIndex blocked on a FIFO file")
		}
	})
}
