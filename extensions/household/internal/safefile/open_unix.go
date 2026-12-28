//go:build unix

package safefile

import (
	"errors"
	"os"
	"syscall"
)

func openRead(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.EMLINK) {
			return nil, ErrNotRegular
		}
		return nil, WithoutPath(err)
	}
	return f, nil
}
