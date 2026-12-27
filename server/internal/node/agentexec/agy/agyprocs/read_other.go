//go:build !linux && !darwin

package agyprocs

import "errors"

func read() ([]process, bool, error) {
	return nil, false, errors.New("not known on this system")
}
