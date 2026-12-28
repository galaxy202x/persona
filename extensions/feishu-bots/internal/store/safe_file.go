package store

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

var errNotRegularFile = errors.New("not a regular file")

// wrapStorePathError keeps the underlying cause (so errors.Is works for
// fs.ErrNotExist, permission errors and our sentinels) without exposing any
// host filesystem path in the returned message.
func wrapStorePathError(op string, err error) error {
	if err == nil {
		return nil
	}
	var pe *os.PathError
	if errors.As(err, &pe) && pe != nil {
		return fmt.Errorf("store: %s: %w", op, pe.Err)
	}
	var le *os.LinkError
	if errors.As(err, &le) && le != nil {
		return fmt.Errorf("store: %s: %w", op, le.Err)
	}
	var se *os.SyscallError
	if errors.As(err, &se) && se != nil {
		return fmt.Errorf("store: %s: %w", op, se.Err)
	}
	if errors.Is(err, errNotRegularFile) {
		return fmt.Errorf("store: %s: %w", op, err)
	}
	return fmt.Errorf("store: %s: %v", op, err)
}

func isRegularFileInfo(fi os.FileInfo) bool {
	return fi != nil && fi.Mode()&os.ModeSymlink == 0 && fi.Mode().IsRegular()
}

func notRegularPathError(path string) error {
	return &os.PathError{Op: "open", Path: path, Err: errNotRegularFile}
}

// openRegularInRoot opens name under root for reading only when it is an
// existing regular file (never a symlink, directory, device or FIFO) and the
// opened descriptor still refers to the same file.
func openRegularInRoot(root *os.Root, name string) (*os.File, error) {
	fi, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !isRegularFileInfo(fi) {
		return nil, notRegularPathError(name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|openNoFollowFlag|openNonBlockFlag, 0)
	if err != nil {
		return nil, err
	}
	ffi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !isRegularFileInfo(ffi) || !os.SameFile(fi, ffi) {
		_ = f.Close()
		return nil, notRegularPathError(name)
	}
	return f, nil
}

// openAppendRegularInRoot opens or creates name under root for appending only
// when it is a regular file; O_EXCL creation avoids following a planted symlink.
func openAppendRegularInRoot(root *os.Root, name string) (*os.File, error) {
	for {
		fi, err := root.Lstat(name)
		if err == nil {
			if !isRegularFileInfo(fi) {
				return nil, notRegularPathError(name)
			}
			f, err := root.OpenFile(name, os.O_WRONLY|os.O_APPEND|openNoFollowFlag|openNonBlockFlag, 0)
			if err != nil {
				return nil, err
			}
			ffi, err := f.Stat()
			if err != nil {
				_ = f.Close()
				return nil, err
			}
			if !isRegularFileInfo(ffi) || !os.SameFile(fi, ffi) {
				_ = f.Close()
				return nil, notRegularPathError(name)
			}
			return f, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_APPEND|os.O_CREATE|os.O_EXCL|openNoFollowFlag|openNonBlockFlag, 0o600)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
}

func readRegularFile(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := openRegularInRoot(root, filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func openRootTempFile(root *os.Root, prefix string, flag int, perm os.FileMode) (*os.File, string, error) {
	for attempt := 0; attempt < 8; attempt++ {
		name := prefix + "-" + NewID("t")
		f, err := root.OpenFile(name, flag|os.O_CREATE|os.O_EXCL|openNoFollowFlag|openNonBlockFlag, perm)
		if err == nil {
			return f, name, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, "", err
		}
	}
	return nil, "", fmt.Errorf("could not create unique temp file")
}

// writeAtomicFile writes data to a fresh 0600 temp file in path's directory and
// renames it over path. The temp name is created with O_EXCL inside an os.Root,
// so a symlink or replaced directory can never redirect the write.
func writeAtomicFile(path string, data []byte) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	base := filepath.Base(path)
	f, tmpName, err := openRootTempFile(root, base+".tmp", os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmpName)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpName, base); err != nil {
		return err
	}
	cleanup = false
	syncDirectory(filepath.Dir(path))
	return nil
}

func syncDirectory(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
