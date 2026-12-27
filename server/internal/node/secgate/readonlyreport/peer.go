package readonlyreport

import "os"

// Peer reads, for a local socket caller's pid, what PeerTrusted checks: the
// program it runs and its arguments. NodePeer builds the platform's Peer.
type Peer struct {
	// image returns the file the process is running, as the kernel holds it.
	// Where it is set (Linux) it is the only identity checked, compared by
	// device and inode with the issued and current binaries; no path is used.
	image func(pid int) (os.FileInfo, error)
	// imageDigest returns the SHA-256 hex digest of the file the process is
	// running (Linux /proc/<pid>/exe), used only when a persisted grant's
	// original binary was unlinked before a node hot restart.
	imageDigest func(pid int) (string, error)
	// openImage opens and stats the process's running executable so a verified
	// restored image can be held open on Linux.
	openImage func(pid int) (*os.File, os.FileInfo, error)
	// execPath returns the executable path the kernel recorded at exec. Where
	// image is unset (macOS) the caller is checked by path: the file now at
	// that path, and at argv[0], must be an allowed binary.
	execPath func(pid int) (string, error)
	argv     func(pid int) ([]string, error)
}
