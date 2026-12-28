//go:build !unix

package main

import (
	"errors"
	"os"
	"path/filepath"
)

func fileInodeKey(path string, _ os.FileInfo) (string, bool) {
	return filepath.Clean(path), true
}

func acquireScanLock(stateDir string) (*os.File, error) {
	p := filepath.Join(stateDir, "scan.lock")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil, ErrScanBusy
		}
		return nil, err
	}
	return f, nil
}

func releaseScanLock(f *os.File) {
	if f == nil {
		return
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
}

func openRegularNoFollow(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return os.Open(path)
}

func verifyStateDirOwner(os.FileInfo) error {
	return nil
}
