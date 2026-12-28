package main

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

var (
	errNotRegularFile = errors.New("不是普通文件")
	errFileTooLarge   = errors.New("文件太大")
)

// withoutPath strips the host filesystem path from an OS path, link or syscall error while keeping its cause so
// errors.Is and errors.As keep working.
func withoutPath(err error) error {
	if err == nil {
		return nil
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		if pe.Err != nil {
			return pe.Err
		}
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		if le.Err != nil {
			return le.Err
		}
	}
	var se *os.SyscallError
	if errors.As(err, &se) {
		if se.Err != nil {
			return se.Err
		}
	}
	return err
}

// openRegularFile opens path read-only only when it is a regular file that is not a symlink, directory, FIFO or
// device, and the opened descriptor still names the same file Lstat saw. On Unix the open is non-blocking and
// refuses a trailing symlink, so a file swapped for a FIFO cannot hang the caller. An atomic replacement between
// Lstat and open is retried so concurrent state writes do not look like a non-regular file.
func openRegularFile(path string) (*os.File, error) {
	var lastErr error
	for range 8 {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, withoutPath(err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, errNotRegularFile
		}
		f, err := os.OpenFile(path, os.O_RDONLY|openNoFollowFlag|openNonBlockFlag, 0)
		if err != nil {
			return nil, withoutPath(err)
		}
		opened, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, withoutPath(err)
		}
		if opened.Mode().IsRegular() && os.SameFile(info, opened) {
			return f, nil
		}
		_ = f.Close()
		if !opened.Mode().IsRegular() {
			return nil, errNotRegularFile
		}
		lastErr = errNotRegularFile
	}
	return nil, lastErr
}

// readRegularFileBounded reads path only when it is a regular file of at most maxBytes bytes. Errors never carry
// the host path.
func readRegularFileBounded(path string, maxBytes int64) ([]byte, error) {
	f, err := openRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, withoutPath(err)
	}
	if info.Size() > maxBytes {
		return nil, errFileTooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, withoutPath(err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, errFileTooLarge
	}
	return raw, nil
}

// writeFileAtomic replaces path with data through a fresh temporary sibling in the same directory and a rename.
// Errors never carry the host path.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return withoutPath(err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return withoutPath(err)
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return withoutPath(err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return withoutPath(err)
	}
	cleanup = false
	return nil
}
