//go:build windows

package main

// safeioOpenFlags has no Unix no-follow/nonblocking bits on Windows; os.Root
// keeps opens inside the verified root and callers still verify the opened
// descriptor is a regular file.
const safeioOpenFlags = 0
