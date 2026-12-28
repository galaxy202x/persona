//go:build unix

package main

import (
	"errors"
	"os"
	"syscall"
)

// directoryLock holds an exclusive lock on a workspace directory inode.
type directoryLock struct{ f *os.File }

func lockDirectory(dir string) (*directoryLock, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return &directoryLock{f}, nil
}

// sync flushes the directory entry after the state file is replaced.
func (l *directoryLock) sync() error { return l.f.Sync() }

// close releases the lock and its descriptor.
func (l *directoryLock) close() error { return l.f.Close() }
