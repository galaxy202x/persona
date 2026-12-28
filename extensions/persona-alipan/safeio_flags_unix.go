//go:build !windows

package main

import "syscall"

// safeioOpenFlags makes descriptor-relative opens reject symlink targets and
// return immediately for FIFOs instead of blocking the caller.
const safeioOpenFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
