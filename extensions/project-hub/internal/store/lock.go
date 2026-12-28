package store

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// FileStamp identifies a version snapshot of a data file on disk for lightweight cross-process change detection.
type FileStamp struct {
	Exists  bool
	ModTime time.Time
	Size    int64
}

// Same reports whether two file stamps represent the same file version.
func (a FileStamp) Same(b FileStamp) bool {
	return a.Exists == b.Exists && a.Size == b.Size && a.ModTime.Equal(b.ModTime)
}

// StatFile reads a lightweight file stamp for path, returning Exists=false on missing file or error.
func StatFile(path string) FileStamp {
	if path == "" {
		return FileStamp{}
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return FileStamp{}
	}
	return FileStamp{Exists: true, ModTime: fi.ModTime(), Size: fi.Size()}
}

// lockFile acquires an exclusive cross-process flock on the named lock file under dir and returns a release function.
func lockFile(dir, lockName string) (func(), error) {
	if dir == "" {
		return func() {}, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flockRetry(f, syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = flockRetry(f, syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func flockRetry(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// writeAtomic writes data to a same-directory temp file (0600), fsyncs, advances mtime strictly past after, atomically renames over the target, and syncs the parent directory.
func writeAtomic(path string, data []byte, after time.Time) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if !after.IsZero() {
		mt := time.Now()
		if !mt.After(after) {
			mt = after.Add(time.Nanosecond)
		}
		if err = os.Chtimes(tmpName, mt, mt); err != nil {
			return err
		}
	}
	if err = os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
