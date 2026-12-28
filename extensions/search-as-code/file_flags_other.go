//go:build !(darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd)

package main

const (
	openNoFollowFlag = 0
	openNonBlockFlag = 0
)
