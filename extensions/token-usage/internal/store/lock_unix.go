//go:build unix

package store

import (
	"errors"
	"os"
	"runtime"
	"syscall"
)

func lockFile(f *os.File) error {
	return flock(f, syscall.LOCK_EX)
}

func unlockFile(f *os.File) error {
	return flock(f, syscall.LOCK_UN)
}

// flock applies a flock operation and retries when a signal interrupts it.
func flock(f *os.File, how int) error {
	defer runtime.KeepAlive(f)
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
