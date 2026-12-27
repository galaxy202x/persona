//go:build !windows

package kbhistory

import (
	"io/fs"
	"syscall"
)

func anchorStampFromInfo(info fs.FileInfo) anchorFileStamp {
	st := anchorFileStamp{
		size:    info.Size(),
		modUnix: info.ModTime().UnixNano(),
	}
	if raw, ok := info.Sys().(*syscall.Stat_t); ok {
		st.dev = uint64(raw.Dev)
		st.ino = uint64(raw.Ino)
		st.hasInode = true
	}
	return st
}
