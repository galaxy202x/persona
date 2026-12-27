package doctor

import (
	"encoding/binary"
	"slices"
	"testing"
)

// A Mac process's executable is KERN_PROCARGS2's executable path, never its name: Paseo's supervisor renames itself
// ("Paseo Supervisor"), which rewrites its arguments (and what ps -o comm= says), not that path.
func TestDarwinExecPathIsWhatTheKernelRan(t *testing.T) {
	exe := "/Applications/Paseo.app/Contents/MacOS/Paseo"
	data := make([]byte, 4)
	binary.NativeEndian.PutUint32(data, 2)
	data = append(data, []byte(exe+"\x00\x00\x00\x00")...)
	data = append(data, []byte("Paseo Supervisor\x00\x00\x00\x00\x00\x00PASEO_HOME=/x\x00")...) // the title over its arguments
	if got, err := ParseDarwinExecPath(data); err != nil || got != exe {
		t.Fatalf("got %q %v", got, err)
	}
	for _, bad := range [][]byte{nil, data[:3], data[:4], append(slices.Clone(data[:4]), 0, 'x')} {
		if got, err := ParseDarwinExecPath(bad); err == nil {
			t.Fatalf("%q read from %q", got, bad)
		}
	}
}
