//go:build unix

package main

import (
	"errors"
	"os"
	"syscall"
)

// openLedgerFile opens path read-only without following a trailing symlink and
// without blocking on a FIFO or other special file.
func openLedgerFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func isSymlinkOpenError(err error) bool {
	return errors.Is(err, syscall.ELOOP)
}

func isNotRegularOpenError(error) bool {
	return false
}
