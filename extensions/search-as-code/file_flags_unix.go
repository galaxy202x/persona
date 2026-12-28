//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package main

import "syscall"

const (
	openNoFollowFlag = syscall.O_NOFOLLOW
	openNonBlockFlag = syscall.O_NONBLOCK
)
