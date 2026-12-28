//go:build !unix

package adbnode

import "os"

func createTestFIFO(string) error {
	return os.ErrInvalid
}
