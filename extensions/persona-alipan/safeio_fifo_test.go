//go:build !windows

package main

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestSafeIORejectsFIFOWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	checks := []struct {
		name string
		fn   func() error
	}{
		{"readRegularFile", func() error {
			_, err := readRegularFile(fifo, 1024)
			return err
		}},
		{"openRegularFile", func() error {
			f, _, err := openRegularFile(fifo)
			if f != nil {
				_ = f.Close()
			}
			return err
		}},
		{"readTailBounded", func() error {
			_, err := readTailBounded(fifo, 1024)
			return err
		}},
		{"openAppendPrivate", func() error {
			f, err := openAppendPrivate(fifo)
			if f != nil {
				_ = f.Close()
			}
			return err
		}},
	}
	for _, tc := range checks {
		done := make(chan error, 1)
		go func(fn func() error) { done <- fn() }(tc.fn)
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%s accepted a FIFO", tc.name)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s blocked on a FIFO", tc.name)
		}
	}
}
