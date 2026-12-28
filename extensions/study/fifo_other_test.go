//go:build !unix

package main

import "errors"

func makeTestFIFO(string, uint32) error {
	return errors.New("named pipes are not supported on this platform")
}
