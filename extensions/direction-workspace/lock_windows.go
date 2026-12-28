//go:build windows

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

const lockfileExclusiveLock = 0x00000002

// directoryLock holds an exclusive lock on a workspace lock file. Windows
// cannot take a byte-range lock on a directory handle.
type directoryLock struct{ f *os.File }

func lockDirectory(dir string) (*directoryLock, error) {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lockFileEx(f); err != nil {
		f.Close()
		return nil, err
	}
	return &directoryLock{f}, nil
}

func lockFileEx(f *os.File) error {
	defer runtime.KeepAlive(f)
	var ol syscall.Overlapped
	r1, _, err := procLockFileEx.Call(
		f.Fd(),
		lockfileExclusiveLock,
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		if errno, ok := err.(syscall.Errno); ok && errno == 0 {
			return syscall.EINVAL
		}
		return err
	}
	return nil
}

func unlockFileEx(f *os.File) error {
	defer runtime.KeepAlive(f)
	var ol syscall.Overlapped
	r1, _, err := procUnlockFileEx.Call(
		f.Fd(),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		if errno, ok := err.(syscall.Errno); ok && errno == 0 {
			return syscall.EINVAL
		}
		return err
	}
	return nil
}

// sync has no directory handle equivalent on Windows; the state file is
// synced before the atomic replace.
func (l *directoryLock) sync() error { return nil }

func (l *directoryLock) close() error {
	unlockErr := unlockFileEx(l.f)
	closeErr := l.f.Close()
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}
