//go:build !windows && !(darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd)

package main

import (
	"errors"
	"os"
)

var errLockUnsupported = errors.New("file locking is not supported on this platform")

func lockFileExclusive(*os.File) error            { return errLockUnsupported }
func tryLockFileExclusive(*os.File) (bool, error) { return false, errLockUnsupported }
func unlockFile(*os.File) error                   { return nil }
