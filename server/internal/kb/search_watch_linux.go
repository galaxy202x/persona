package kb

import (
	"encoding/binary"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// Drain the kernel queue synchronously before taking a snapshot. An
// asynchronous callback could still be queued behind the search it protects.
func newSearchWatch(root string) *searchWatch {
	var fs unix.Statfs_t
	if unix.Statfs(root, &fs) != nil {
		return nil
	}
	switch uint32(fs.Type) {
	case unix.EXT4_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC, unix.TMPFS_MAGIC, unix.OVERLAYFS_SUPER_MAGIC:
	default:
		return nil // remote changes need not produce local events
	}
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return nil
	}
	// File owns the descriptor, including when the entire Store is released.
	return &searchWatch{file: os.NewFile(uintptr(fd), "search watch"), dirs: make(map[int32]string)}
}

func (w *searchWatch) add(path, rel string) bool {
	if w == nil || w.file == nil {
		return false
	}
	const flags = unix.IN_ONLYDIR | unix.IN_DONT_FOLLOW | unix.IN_CREATE | unix.IN_DELETE | unix.IN_ATTRIB | unix.IN_MODIFY | unix.IN_CLOSE_WRITE | unix.IN_MOVE | unix.IN_MOVE_SELF | unix.IN_DELETE_SELF
	w.bytes += 128 + len(rel)
	if w.bytes > 12<<20 {
		return false
	}
	raw, err := w.file.SyscallConn()
	if err != nil {
		return false
	}
	var wd int
	if raw.Control(func(fd uintptr) { wd, err = unix.InotifyAddWatch(int(fd), path, flags) }) != nil || err != nil {
		return false
	}
	if _, duplicate := w.dirs[int32(wd)]; duplicate {
		return false
	}
	w.dirs[int32(wd)] = strings.Clone(rel)
	return true
}

func (w *searchWatch) drain(dirty map[string]bool) bool {
	if w.file == nil {
		return false
	}
	raw, err := w.file.SyscallConn()
	if err != nil {
		return false
	}
	var buf [8192]byte
	for range 32 {
		var n int
		if raw.Control(func(fd uintptr) { n, err = unix.Read(int(fd), buf[:]) }) != nil {
			return false
		}
		if err == unix.EAGAIN {
			return true
		}
		if err != nil || n <= 0 {
			return false
		}
		w.change++
		for events := buf[:n]; len(events) > 0; {
			if len(events) < unix.SizeofInotifyEvent {
				return false
			}
			dir, ok := w.dirs[int32(binary.NativeEndian.Uint32(events))]
			mask := binary.NativeEndian.Uint32(events[4:])
			end := unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(events[12:]))
			if !ok || end <= unix.SizeofInotifyEvent || end > len(events) || mask&(unix.IN_ISDIR|unix.IN_Q_OVERFLOW|unix.IN_IGNORED|unix.IN_UNMOUNT) != 0 {
				return false
			}
			name, _, _ := strings.Cut(string(events[unix.SizeofInotifyEvent:end]), "\x00")
			events = events[end:]
			if name == "" || strings.Contains(name, "/") {
				return false
			}
			if strings.HasPrefix(dir, KindRecording+"/") {
				// A journal, metadata or segment edit may change both projections.
				dirty[dir+"/meta.json"], dirty[dir+"/transcript.md"] = true, true
			}
			if d := newDirEnt(dir, name, false); d.file || d.day {
				dirty[d.rel] = true
			}
			if len(dirty) > maxSearchDirty {
				return false
			}
		}
	}
	return false
}
