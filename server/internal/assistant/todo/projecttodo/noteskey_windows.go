//go:build windows

package projecttodo

import "io/fs"

// ownedByUs: Windows has no owner uid in FileInfo; the permission bits check is all there is.
func ownedByUs(fs.FileInfo) bool { return true }
