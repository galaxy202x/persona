//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package store

import (
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadFileBoundedAndLockDirDoNotBlockOnFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	readDone := make(chan error, 1)
	go func() {
		_, err := ReadFileBounded(fifo, 1024)
		readDone <- err
	}()
	select {
	case err := <-readDone:
		if err == nil {
			t.Fatal("ReadFileBounded accepted a FIFO")
		}
		if !errors.Is(err, ErrNotRegularFile) {
			t.Fatalf("FIFO read error = %v, want ErrNotRegularFile", err)
		}
		if strings.Contains(err.Error(), dir) {
			t.Fatalf("FIFO read error leaked host path: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ReadFileBounded blocked opening a FIFO")
	}

	lockDir := t.TempDir()
	lockFIFO := filepath.Join(lockDir, lockName)
	if err := syscall.Mkfifo(lockFIFO, 0o600); err != nil {
		t.Fatal(err)
	}
	lockDone := make(chan error, 1)
	go func() {
		unlock, err := LockDir(lockDir)
		if unlock != nil {
			unlock()
		}
		lockDone <- err
	}()
	select {
	case err := <-lockDone:
		if err == nil {
			t.Fatal("LockDir accepted a FIFO lock file")
		}
		if !errors.Is(err, ErrNotRegularFile) {
			t.Fatalf("LockDir FIFO error = %v, want ErrNotRegularFile", err)
		}
		if strings.Contains(err.Error(), lockDir) {
			t.Fatalf("LockDir error leaked host path: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("LockDir blocked opening a FIFO lock file")
	}
}
