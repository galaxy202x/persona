//go:build !unix && !windows

package imports

import (
	"errors"
	"os"
)

var errLockUnsupported = errors.New("当前平台不支持导入草稿文件锁")

func lockFile(*os.File) error   { return errLockUnsupported }
func unlockFile(*os.File) error { return nil }
