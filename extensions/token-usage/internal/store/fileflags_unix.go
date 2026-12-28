//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package store

import "syscall"

const (
	openNoFollowFlag = syscall.O_NOFOLLOW
	openNonBlockFlag = syscall.O_NONBLOCK
)
