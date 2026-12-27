package osproc

import (
	"sync"

	"golang.org/x/sys/unix"
)

// The static linux-arm64 binaries also run under HiShell. Ask the kernel
// directly: PATH and os-release need not exist when a service starts.
var harmony = sync.OnceValue(func() bool {
	var u unix.Utsname
	return unix.Uname(&u) == nil && harmonyKernel(unix.ByteSliceToString(u.Sysname[:]))
})

func harmonyKernel(name string) bool { return name == "HarmonyOS" || name == "OpenHarmony" }
func IsHarmonyOS() bool              { return harmony() }
