//go:build !(darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd)

package main

import "os/exec"

// prepareRestoreProcess leaves the default cancellation (kill the CLI process) on platforms without process groups.
func prepareRestoreProcess(*exec.Cmd) {}
