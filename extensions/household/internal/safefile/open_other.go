//go:build !unix && !windows

package safefile

import "os"

func openRead(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, WithoutPath(err)
	}
	return f, nil
}
