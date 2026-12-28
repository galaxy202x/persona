//go:build windows

package main

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

const (
	lockfileExclusiveLock   = 0x00000002
	lockfileFailImmediately = 0x00000001
	errorLockViolation      = syscall.Errno(33)
)

// lockFileExclusive waits for an exclusive lock on f. Closing f releases it.
func lockFileExclusive(f *os.File) error { return lockFileEx(f, 0) }

// tryLockFileExclusive takes f's exclusive lock without waiting: false when another holder has it.
func tryLockFileExclusive(f *os.File) (bool, error) {
	err := lockFileEx(f, lockfileFailImmediately)
	if errors.Is(err, errorLockViolation) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func lockFileEx(f *os.File, flags uintptr) error {
	defer runtime.KeepAlive(f)
	var ol syscall.Overlapped
	r1, _, err := procLockFileEx.Call(
		f.Fd(),
		lockfileExclusiveLock|flags,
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

// unlockFile releases a lock taken by lockFileExclusive or tryLockFileExclusive.
func unlockFile(f *os.File) error {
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
