package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	maxTokenFileBytes = 1 << 20 // 1 MiB: credential records are small JSON
	maxAuditReadBytes = 8 << 20 // tail read stays bounded even for a long log
	maxAuditLineBytes = 1 << 16
)

// openVerifiedRoot opens dir as an os.Root and verifies the opened directory
// descriptor is the same real directory observed by Lstat, so a symlink swap
// between the check and the open cannot redirect later operations. When
// tighten is true the verified directory descriptor is chmodded to 0700.
func openVerifiedRoot(dir string, create, tighten bool) (*os.Root, error) {
	if dir == "" {
		return nil, errors.New("empty data directory")
	}
	// Clean first: a trailing separator makes Lstat follow a symlink instead
	// of reporting the link itself.
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil {
		if !create || !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		info, err = os.Lstat(dir)
		if err != nil {
			return nil, err
		}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("%s must be a real directory", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	df, err := root.Open(".")
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	finfo, serr := df.Stat()
	if serr != nil {
		_ = df.Close()
		_ = root.Close()
		return nil, serr
	}
	if !finfo.IsDir() || !os.SameFile(info, finfo) {
		_ = df.Close()
		_ = root.Close()
		return nil, fmt.Errorf("%s must be a real directory", dir)
	}
	if tighten {
		if err := df.Chmod(0o700); err != nil {
			_ = df.Close()
			_ = root.Close()
			return nil, err
		}
	}
	if err := df.Close(); err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

// ensureRealDir creates dir with owner-only permissions and refuses an
// existing symlink or non-directory, so a symlink planted at the data path
// cannot redirect token/audit writes outside the extension directory.
func ensureRealDir(dir string) error {
	root, err := openVerifiedRoot(dir, true, true)
	if err != nil {
		return err
	}
	return root.Close()
}

// ensurePrivateDir is the historical name used by credential writers.
func ensurePrivateDir(dir string) error { return ensureRealDir(dir) }

func verifyOpenedRegular(f *os.File, expected os.FileInfo, path string) (os.FileInfo, error) {
	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() || (expected != nil && !os.SameFile(expected, finfo)) {
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	return finfo, nil
}

// openRegularFile opens path without following a symlink and verifies the
// descriptor still names the same regular file observed by Lstat. The open is
// relative to the parent directory handle and nonblocking on Unix, closing the
// symlink/FIFO time-of-check/time-of-use window for files handed to the
// uploader.
func openRegularFile(path string) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s must be a regular file", path)
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, nil, err
	}
	f, err := root.OpenFile(filepath.Base(path), os.O_RDONLY|safeioOpenFlags, 0)
	_ = root.Close()
	if err != nil {
		return nil, nil, err
	}
	finfo, err := verifyOpenedRegular(f, info, path)
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, finfo, nil
}

// readRegularFile opens path only when it is a real regular file and reads at
// most max+1 bytes. Lstat plus descriptor-relative open and os.SameFile close
// the symlink/FIFO time-of-check/time-of-use window.
func readRegularFile(path string, max int64) ([]byte, error) {
	root, err := openVerifiedRoot(filepath.Dir(path), false, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	base := filepath.Base(path)
	info, err := root.Lstat(base)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	if max > 0 && info.Size() > max {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, max)
	}
	f, err := root.OpenFile(base, os.O_RDONLY|safeioOpenFlags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := verifyOpenedRegular(f, info, path); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if max > 0 && int64(len(data)) > max {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, max)
	}
	return data, nil
}

func createTempInRoot(root *os.Root) (string, *os.File, error) {
	for i := 0; i < 100; i++ {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", nil, err
		}
		name := ".persona-alipan-" + hex.EncodeToString(b[:])
		f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL|safeioOpenFlags, 0o600)
		if err == nil {
			return name, f, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", nil, err
		}
	}
	return "", nil, errors.New("could not create temporary file")
}

// writePrivateFile atomically replaces path with data, refusing a symlinked
// target or an oversized payload. The temporary file and rename happen
// relative to the verified directory handle, so concurrent readers never
// observe a truncated credential file and a directory swap cannot redirect
// the write outside it.
func writePrivateFile(path string, data []byte, max int64) error {
	if max > 0 && int64(len(data)) > max {
		return fmt.Errorf("%s payload exceeds %d bytes", path, max)
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	root, err := openVerifiedRoot(dir, true, true)
	if err != nil {
		return err
	}
	defer root.Close()
	if info, err := root.Lstat(base); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("%s must be a regular file", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmpName, tmp, err := createTempInRoot(root)
	if err != nil {
		return err
	}
	cleanup := func() { _ = root.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := renameRootFile(root, dir, tmpName, base); err != nil {
		cleanup()
		return err
	}
	return nil
}

// openAppendPrivate opens path for append-only writing after verifying the
// directory and, when present, the target is a regular non-symlink file. A
// missing target is created exclusively so a symlink planted before the open
// fails instead of being followed.
func openAppendPrivate(path string) (*os.File, error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	root, err := openVerifiedRoot(dir, true, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var expected os.FileInfo
	if st, err := root.Lstat(base); err == nil {
		if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%s must be a regular file", path)
		}
		expected = st
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	flags := os.O_APPEND | os.O_WRONLY | safeioOpenFlags
	var f *os.File
	if expected == nil {
		f, err = root.OpenFile(base, flags|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil && errors.Is(err, os.ErrExist) {
			st, lerr := root.Lstat(base)
			if lerr != nil {
				return nil, lerr
			}
			if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
				return nil, fmt.Errorf("%s must be a regular file", path)
			}
			expected = st
			f, err = root.OpenFile(base, flags, 0)
		}
	} else {
		f, err = root.OpenFile(base, flags, 0)
	}
	if err != nil {
		return nil, err
	}
	if _, err := verifyOpenedRegular(f, expected, path); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// readTailBounded reads at most max bytes from the end of a regular file. It
// refuses symlinks and avoids loading an arbitrarily large audit log.
func readTailBounded(path string, max int64) ([]byte, error) {
	root, err := openVerifiedRoot(filepath.Dir(path), false, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	base := filepath.Base(path)
	info, err := root.Lstat(base)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", path)
	}
	f, err := root.OpenFile(base, os.O_RDONLY|safeioOpenFlags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	finfo, err := verifyOpenedRegular(f, info, path)
	if err != nil {
		return nil, err
	}
	size := finfo.Size()
	start := int64(0)
	if max > 0 && size > max {
		start = size - max
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, max))
	if err != nil {
		return nil, err
	}
	return data, nil
}
