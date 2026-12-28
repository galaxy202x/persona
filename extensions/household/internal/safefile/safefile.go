// Package safefile reads and writes the extension's state files with bounded
// sizes, regular-file checks, atomic replacement and path-free errors.
package safefile

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	// ErrNotRegular refuses symlinks, directories and other non-regular files.
	ErrNotRegular = errors.New("不是普通文件")
	// ErrNotDir refuses a symlinked or non-directory parent directory.
	ErrNotDir = errors.New("不是普通目录")
	// ErrTooLarge refuses a state file above the caller's size bound.
	ErrTooLarge = errors.New("文件太大")
)

// checkDir refuses a parent directory that is a symlink or not a directory.
// A missing directory is reported as fs.ErrNotExist.
func checkDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return WithoutPath(err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return ErrNotDir
	}
	return nil
}

// ReadFile reads path only when it is a regular file of at most limit bytes.
// Symlinks and non-regular files are refused, and the opened descriptor must
// still name the same regular file. Errors never contain the host path.
func ReadFile(path string, limit int64) ([]byte, error) {
	if err := checkDir(filepath.Dir(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, WithoutPath(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	if info.Size() > limit {
		return nil, ErrTooLarge
	}
	f, err := openRead(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, WithoutPath(err)
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, ErrNotRegular
	}
	if opened.Size() > limit {
		return nil, ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, WithoutPath(err)
	}
	if int64(len(data)) > limit {
		return nil, ErrTooLarge
	}
	return data, nil
}

// WriteAtomic replaces path with data through a temporary sibling and a
// rename. An existing symlink or non-regular target is refused, and errors
// never contain the host path.
func WriteAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	if err := checkDir(dir); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return WithoutPath(err)
		}
		if err := checkDir(dir); err != nil {
			return err
		}
	}
	if info, lerr := os.Lstat(path); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return ErrNotRegular
		}
	} else if !errors.Is(lerr, fs.ErrNotExist) {
		return WithoutPath(lerr)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return WithoutPath(err)
	}
	name := tmp.Name()
	closed := false
	defer func() {
		if err != nil {
			if !closed {
				_ = tmp.Close()
			}
			_ = os.Remove(name)
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return WithoutPath(err)
	}
	if err = tmp.Sync(); err != nil {
		return WithoutPath(err)
	}
	if err = tmp.Close(); err != nil {
		return WithoutPath(err)
	}
	closed = true
	if err = os.Rename(name, path); err != nil {
		return WithoutPath(err)
	}
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// WithoutPath returns the cause of an OS path or link error without the path.
func WithoutPath(err error) error {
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
	return err
}

var statePathRE = regexp.MustCompile("(^|[\\s：:（(「\"'`])((?:[A-Za-z]:)?[\\\\/](?:[^\\\\/\\r\\n]*[\\\\/])*((?:spaces|imports|mcp_receipts|remind)\\.json|(?:spaces|imports)\\.lock|zone|data-dir))")

// Scrub removes directory prefixes before the extension's known state file
// names, so a storage error never shows a host path.
func Scrub(msg string) string {
	if msg == "" {
		return msg
	}
	return statePathRE.ReplaceAllString(msg, "${1}${3}")
}

// RedactDir removes the given data directory (and its common spellings) from
// a message.
func RedactDir(msg, dir string) string {
	if msg == "" || dir == "" {
		return msg
	}
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.TrimRight(v, `/\`)
		if v == "" || v == "." || v == string(filepath.Separator) || seen[v] {
			return
		}
		seen[v] = true
	}
	add(dir)
	if abs, err := filepath.Abs(dir); err == nil {
		add(abs)
	}
	add(filepath.Clean(dir))
	add(filepath.ToSlash(dir))
	for v := range seen {
		for _, sep := range []string{string(filepath.Separator), "/", `\`} {
			msg = strings.ReplaceAll(msg, v+sep, "")
		}
		if filepath.IsAbs(v) || strings.ContainsAny(v, `/\`) {
			msg = strings.ReplaceAll(msg, v, "")
		}
	}
	return msg
}

type scrubbedError struct {
	err error
	msg string
}

func (e *scrubbedError) Error() string { return e.msg }
func (e *scrubbedError) Unwrap() error { return e.err }

// Sanitize returns err with host paths removed while preserving its error
// chain for errors.Is and errors.As.
func Sanitize(err error, dir string) error {
	if err == nil {
		return nil
	}
	original := err.Error()
	msg := original
	if dir != "" {
		msg = RedactDir(msg, dir)
	}
	var pe *fs.PathError
	if errors.As(err, &pe) && pe.Path != "" && (filepath.IsAbs(pe.Path) || strings.ContainsAny(pe.Path, `/\`)) {
		msg = strings.ReplaceAll(msg, pe.Path, filepath.Base(pe.Path))
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		for _, p := range []string{le.Old, le.New} {
			if p != "" && (filepath.IsAbs(p) || strings.ContainsAny(p, `/\`)) {
				msg = strings.ReplaceAll(msg, p, filepath.Base(p))
			}
		}
	}
	msg = Scrub(msg)
	if msg == original {
		return err
	}
	return &scrubbedError{err: err, msg: msg}
}
