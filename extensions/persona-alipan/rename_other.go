//go:build !linux

package main

import (
	"os"
	"path/filepath"
)

// renameRootFile falls back to os.Rename on platforms without a direct
// directory-descriptor rename wrapper in syscall.
func renameRootFile(root *os.Root, dir, oldName, newName string) error {
	return os.Rename(filepath.Join(dir, oldName), filepath.Join(dir, newName))
}
