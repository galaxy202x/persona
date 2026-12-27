package kbhistory

import "io/fs"

func anchorStampFromInfo(info fs.FileInfo) anchorFileStamp {
	return anchorFileStamp{
		size:    info.Size(),
		modUnix: info.ModTime().UnixNano(),
	}
}
