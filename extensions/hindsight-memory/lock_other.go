//go:build !windows && !linux && !android && !darwin && !ios && !dragonfly && !freebsd && !netbsd && !openbsd && !illumos

package main

import (
	"errors"
	"os"
)

func lockExclusive(*os.File) error {
	return errors.New("file locking is not supported on this platform")
}

func openNoFollow(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	return os.Open(path)
}

func openLockFile(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, errNotRegular
		}
		return os.OpenFile(path, os.O_RDWR, 0)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
}

func syncDir(string) error {
	return nil
}
