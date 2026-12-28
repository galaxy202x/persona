//go:build windows

package main

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	lockfileExclusiveLock   = 0x00000002
	lockfileFailImmediately = 0x00000001
)

var procLockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

func lockExclusive(f *os.File) error {
	var overlapped syscall.Overlapped
	r1, _, err := procLockFileEx.Call(uintptr(f.Fd()), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	runtime.KeepAlive(&overlapped)
	if r1 == 0 {
		return err
	}
	return nil
}

func openNoFollow(path string) (*os.File, error) {
	for range 3 {
		linfo, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			return nil, errNotRegular
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		finfo, err := f.Stat()
		if err == nil && finfo.Mode().IsRegular() && os.SameFile(linfo, finfo) {
			return f, nil
		}
		_ = f.Close()
	}
	return nil, errNotRegular
}

func openLockFile(path string) (*os.File, error) {
	for range 3 {
		linfo, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
			if err == nil {
				finfo, serr := f.Stat()
				created, lerr := os.Lstat(path)
				if serr == nil && lerr == nil && finfo.Mode().IsRegular() &&
					created.Mode()&os.ModeSymlink == 0 && created.Mode().IsRegular() && os.SameFile(finfo, created) {
					return f, nil
				}
				_ = f.Close()
				return nil, errNotRegular
			}
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return nil, err
		}
		if err != nil {
			return nil, err
		}
		if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			return nil, errNotRegular
		}
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			return nil, err
		}
		finfo, err := f.Stat()
		if err == nil && finfo.Mode().IsRegular() && os.SameFile(linfo, finfo) {
			return f, nil
		}
		_ = f.Close()
	}
	return nil, errNotRegular
}

func syncDir(string) error {
	return nil
}
