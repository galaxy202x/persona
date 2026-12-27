//go:build !unix

package main

import (
	"errors"
	"os"
)

var (
	errLedgerSymlink    = errors.New("release ledger must not be a symlink")
	errLedgerNotRegular = errors.New("release ledger must be a regular file")
)

func openLedgerFile(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errLedgerSymlink
	}
	if !info.Mode().IsRegular() {
		return nil, errLedgerNotRegular
	}
	return os.Open(path)
}

func isSymlinkOpenError(err error) bool {
	return errors.Is(err, errLedgerSymlink)
}

func isNotRegularOpenError(err error) bool {
	return errors.Is(err, errLedgerNotRegular)
}
