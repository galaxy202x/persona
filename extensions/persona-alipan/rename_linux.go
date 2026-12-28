//go:build linux

package main

import (
	"os"
	"syscall"
)

// renameRootFile atomically renames oldName to newName inside the directory
// referenced by root, using the directory descriptor so a path swap cannot
// redirect the rename.
func renameRootFile(root *os.Root, dir, oldName, newName string) error {
	df, err := root.Open(".")
	if err != nil {
		return err
	}
	defer df.Close()
	fd := int(df.Fd())
	return syscall.Renameat(fd, oldName, fd, newName)
}
