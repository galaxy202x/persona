//go:build unix

package main

import "syscall"

func makeTestFIFO(path string, mode uint32) error { return syscall.Mkfifo(path, mode) }
