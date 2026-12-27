//go:build unix

package readonlyreport

import (
	"fmt"
	"os"
	"syscall"
)

func fileIDOf(info os.FileInfo) (dev, ino uint64, ok bool) {
	if info == nil {
		return 0, 0, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0, false
	}
	return uint64(st.Dev), uint64(st.Ino), true
}

func checkPrivateDirOwner(dir string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("grant directory %q is a symlink", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("grant directory %q is not a directory", dir)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("grant directory %q has unsafe permissions %#o", dir, info.Mode().Perm())
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return fmt.Errorf("grant directory %q owner unavailable", dir)
	}
	if st.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("grant directory %q owned by uid %d, want %d", dir, st.Uid, os.Geteuid())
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
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("grant file %q has unsafe permissions %#o", path, info.Mode().Perm())
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return fmt.Errorf("grant file %q owner unavailable", path)
	}
	if st.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("grant file %q owned by uid %d, want %d", path, st.Uid, os.Geteuid())
	}
	return nil
}

func openNoFollowReadOnly(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}
