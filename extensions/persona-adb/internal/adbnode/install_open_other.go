//go:build !linux && !darwin

package adbnode

import "os"

func openInstallFileNoFollow(path string) (*os.File, error) {
	return os.Open(path)
}
