//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestOpenFileNoFollowDoesNotBlockOnFIFO(t *testing.T) {
	p := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	cases := []struct {
		name string
		flag int
		perm os.FileMode
	}{
		{"read", os.O_RDONLY, 0},
		{"append", os.O_CREATE | os.O_APPEND | os.O_WRONLY, 0o600},
	}
	for _, tc := range cases {
		done := make(chan error, 1)
		go func() {
			f, err := openFileNoFollow(p, tc.flag, tc.perm)
			if err == nil {
				fi, statErr := f.Stat()
				_ = f.Close()
				if statErr != nil {
					err = statErr
				} else if fi.Mode().IsRegular() {
					err = nil
				} else {
					err = os.ErrInvalid
				}
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%s: openFileNoFollow returned a regular-file result for a FIFO", tc.name)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: openFileNoFollow blocked on a FIFO", tc.name)
		}
	}
}
