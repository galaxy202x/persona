//go:build linux || darwin

package adbnode

import (
	"os"
	"syscall"
)

func openInstallFileNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
