//go:build !(darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd)

package store

const (
	openNoFollowFlag = 0
	openNonBlockFlag = 0
)
