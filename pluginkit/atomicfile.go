// atomicfile.go provides a platform-level, crash-safe atomic file replacement
// primitive shared by Persona extensions.
package pluginkit

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// tempSuffix is appended after the base name of the destination. os.CreateTemp
// replaces the single '*' with its random decimal suffix, so the resulting name
// is "."+base+"."+random+".tmp".
const tempSuffix = ".*.tmp"

// maxTempBaseBytes caps the destination base embedded in the temporary name.
// os.CreateTemp's random part is a uint32 rendered in decimal (at most 10 bytes),
// and the leading dot plus ".tmp" suffix add 6 more bytes. Keeping the base at
// 230 bytes keeps the complete temporary name at or below 246 bytes, safely
// under the 255-byte NAME_MAX used by Linux and macOS, even when the
// destination base itself is near the limit. The destination is renamed with
// its full, untruncated name, so only the temporary name is shortened.
const maxTempBaseBytes = 230

// WriteFileAtomic writes data to path atomically with the given permission bits.
//
// The write goes to a temporary file created in filepath.Dir(path), fsyncs the
// contents and the file, closes it, and only then renames it over path. Readers
// therefore observe either the previous complete file or the new complete
// file; they never observe a partially written file. After a successful rename
// the parent directory is synced best-effort so the directory entry change is
// durable across a power loss.
//
// When perm is zero the file is created with 0o600. Only the low permission
// bits (perm.Perm(), i.e. 0o777) are accepted; setuid/setgid/sticky and other
// non-permission bits are rejected rather than silently applied.
//
// Paths that are empty, end with a path separator, or name an existing
// directory are rejected. A missing parent directory is an error and leaves no
// temporary file behind. Every failure after the temporary file is created
// closes and removes it, and never truncates or modifies an existing
// destination.
//
// Rename semantics for links: os.Rename replaces the final path entry
// atomically. If path itself is a symbolic link, the link is replaced (not the
// file it points to), so the write does not follow or overwrite the link
// target. The parent directory is not resolved: callers must ensure
// filepath.Dir(path) is a trusted, writable directory and must not place path
// inside a symlinked directory they do not control.
func WriteFileAtomic(path string, data []byte, perm fs.FileMode) error {
	if path == "" {
		return errors.New("pluginkit: WriteFileAtomic: empty path")
	}
	if pathEndsWithSeparator(path) {
		return fmt.Errorf("pluginkit: WriteFileAtomic: path %q must not end with a separator", path)
	}
	base := filepath.Base(path)
	if base == "." || base == ".." {
		return fmt.Errorf("pluginkit: WriteFileAtomic: path %q has special directory base %q", path, base)
	}
	// Lstat deliberately does not follow a final symbolic link: a link is a
	// replaceable entry (see the rename semantics above), while a real directory
	// cannot be renamed over and is rejected up front.
	if info, err := os.Lstat(path); err == nil && info.IsDir() {
		return fmt.Errorf("pluginkit: WriteFileAtomic: %q is a directory", path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("pluginkit: WriteFileAtomic: stat %q: %w", path, err)
	}

	mode, err := normalizeAtomicPerm(perm)
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, temporaryPattern(base))
	if err != nil {
		return fmt.Errorf("pluginkit: WriteFileAtomic: create temporary file in %q: %w", dir, err)
	}
	tmpName := f.Name()
	renamed := false
	defer func() {
		// After a successful rename tmpName no longer exists as the temp file;
		// removing it would delete the destination, so only clean up when the
		// rename did not happen. The close also releases the descriptor on the
		// paths that return early; a second close is harmless and ignored.
		if !renamed {
			_ = f.Close()
			_ = os.Remove(tmpName)
		}
	}()

	n, err := f.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return fmt.Errorf("pluginkit: WriteFileAtomic: write %q: %w", tmpName, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("pluginkit: WriteFileAtomic: sync %q: %w", tmpName, err)
	}
	// The temp file is born with mode 0o600, so there is no permissive window.
	// Apply the requested mode only after the payload is written and synced:
	// a read-only target mode such as 0o400 must not restrict the write or the
	// cleanup on filesystems that enforce the mode strictly after open.
	if err := f.Chmod(mode); err != nil {
		return fmt.Errorf("pluginkit: WriteFileAtomic: chmod %q: %w", tmpName, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("pluginkit: WriteFileAtomic: close %q: %w", tmpName, err)
	}

	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("pluginkit: WriteFileAtomic: rename %q to %q: %w", tmpName, path, err)
	}
	renamed = true

	// Best-effort directory fsync; an unsupported filesystem must not turn a
	// successful replacement into a failure.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// normalizeAtomicPerm applies the default 0o600 and rejects any bit outside the
// ordinary permission bits so setuid/setgid/sticky (and type) bits cannot be
// requested through the primitive.
func normalizeAtomicPerm(perm fs.FileMode) (fs.FileMode, error) {
	if perm == 0 {
		return 0o600, nil
	}
	if perm&^fs.ModePerm != 0 {
		return 0, fmt.Errorf("pluginkit: WriteFileAtomic: perm %#o contains bits outside permission bits 0o777", perm)
	}
	return perm.Perm(), nil
}

// temporaryPattern builds the CreateTemp pattern for the destination base,
// truncating an over-long base at a UTF-8 rune boundary so the temporary name
// stays valid UTF-8 and creation cannot fail with ENAMETOOLONG or EINVAL.
func temporaryPattern(base string) string {
	return "." + truncateBaseName(base) + tempSuffix
}

// truncateBaseName caps base at maxTempBaseBytes without splitting a UTF-8
// rune. If no complete rune fits (for example an all-invalid byte name), it
// falls back to the short ASCII name "tmp".
func truncateBaseName(base string) string {
	if len(base) <= maxTempBaseBytes {
		return base
	}
	cut := maxTempBaseBytes
	for cut > 0 {
		r, size := utf8.DecodeLastRuneInString(base[:cut])
		if r != utf8.RuneError || size != 1 {
			break
		}
		cut--
	}
	if cut == 0 {
		return "tmp"
	}
	return base[:cut]
}

// pathEndsWithSeparator reports whether path's final byte is a path separator
// on the current platform. '/' is also a separator on Windows.
func pathEndsWithSeparator(path string) bool {
	if strings.HasSuffix(path, "/") {
		return true
	}
	return os.PathSeparator == '\\' && strings.HasSuffix(path, "\\")
}
