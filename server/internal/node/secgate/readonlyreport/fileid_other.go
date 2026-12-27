//go:build !unix

package readonlyreport

import (
	"fmt"
	"os"
)

func fileIDOf(os.FileInfo) (dev, ino uint64, ok bool) {
	return 0, 0, false
}

func checkPrivateDirOwner(dir string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("grant directory %q is a symlink", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("grant directory %q is not a directory", dir)
	}
	return nil
}

func checkPrivateFileOwner(path string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("grant file %q is a symlink", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("grant file %q is not a regular file", path)
	}
	return nil
}

func openNoFollowReadOnly(path string) (*os.File, error) {
	return os.Open(path)
}
