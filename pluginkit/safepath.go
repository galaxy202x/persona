// safePath.go provides a shared, fail-closed path confinement primitive for
// extensions that join untrusted relative names or resolve user-supplied
// targets against a private root directory.
package pluginkit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrPathEscape is returned when a path cannot be confined to a designated
// root: the root is empty, a fragment is absolute or contains NUL bytes, a
// relative ".." sequence climbs out of the root, or a symbolic link in the
// resolved path points outside the root. Callers can use errors.Is to treat
// every confinement failure uniformly while keeping their own user-facing
// error mapping.
var ErrPathEscape = errors.New("pluginkit: path escapes the allowed root")

// escapeError wraps ErrPathEscape with a concrete reason so logs and tests can
// distinguish the cause without exposing internal paths to callers.
func escapeError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrPathEscape, fmt.Sprintf(format, args...))
}

// isDriveRef reports whether ref begins with a Windows drive/volume label such
// as "C:" or "C:\". It is checked independently of the host OS so that a
// Windows-style reference is rejected even when the extension runs on Unix.
func isDriveRef(ref string) bool {
	return len(ref) >= 2 && isASCIILetter(ref[0]) && ref[1] == ':'
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// isAbsoluteRef reports whether ref is an absolute reference on either the
// host platform or the common slash/backslash conventions. A leading "/" or
// "\" covers POSIX absolute paths and UNC paths ("\\server\share"), and a
// drive label covers Windows paths.
func isAbsoluteRef(ref string) bool {
	if ref == "" {
		return false
	}
	if ref[0] == '/' || ref[0] == '\\' {
		return true
	}
	if isDriveRef(ref) {
		return true
	}
	return filepath.IsAbs(ref)
}

// normalizeRoot returns the cleaned absolute form of root. The root itself is
// trusted configuration, but an empty or NUL-containing root can never be a
// confinement base.
func normalizeRoot(root string) (string, error) {
	if strings.IndexByte(root, 0) >= 0 {
		return "", escapeError("root contains a NUL byte")
	}
	if strings.TrimSpace(root) == "" {
		return "", escapeError("root must not be empty")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", escapeError("cannot make root absolute: %v", err)
	}
	return filepath.Clean(abs), nil
}

// existingAncestor returns the deepest existing ancestor of p. p itself is
// returned when it exists, including when it is a symbolic link; the caller
// then resolves it with EvalSymlinks. Walking up instead of requiring the full
// path to exist lets the last component be a file or directory that has not
// been created yet.
func existingAncestor(p string) string {
	cur := filepath.Clean(p)
	for {
		if _, err := os.Lstat(cur); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur
		}
		cur = parent
	}
}

// canonicalPath resolves symbolic links in the longest existing prefix of p
// and re-appends the non-existing tail. The result is an absolute, cleaned
// path whose existing components are the real paths the operating system would
// use. It never requires the final component to exist.
func canonicalPath(p string) (string, error) {
	existing := existingAncestor(p)
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", err
	}
	real = filepath.Clean(real)
	rel, err := filepath.Rel(existing, p)
	if err != nil {
		return "", err
	}
	if rel == "." {
		return real, nil
	}
	return filepath.Join(real, rel), nil
}

// within reports whether p is equal to root or located beneath it. The check
// uses filepath.Rel, so a sibling directory sharing a string prefix (for
// example "/tmp/app" versus "/tmp/app-evil") is correctly rejected instead of
// being accepted by a naive strings.HasPrefix.
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// joinSegments validates and combines the untrusted elems under rootAbs.
// Backslashes are treated as path separators in addition to the host
// separator so that Windows-style traversal cannot slip through on Unix.
func joinSegments(rootAbs string, elems []string) (string, error) {
	segments := make([]string, 0, len(elems))
	for _, elem := range elems {
		if strings.IndexByte(elem, 0) >= 0 {
			return "", escapeError("path fragment contains a NUL byte")
		}
		if isAbsoluteRef(elem) {
			return "", escapeError("absolute path fragment is not allowed: %q", elem)
		}
		normalized := strings.ReplaceAll(elem, `\`, `/`)
		for _, segment := range strings.Split(normalized, "/") {
			if segment == "" {
				continue
			}
			segments = append(segments, filepath.FromSlash(segment))
		}
	}
	return filepath.Clean(filepath.Join(append([]string{rootAbs}, segments...)...)), nil
}

// assertContained verifies both the lexical and the symbolic-link-resolved
// location of target against the canonical form of root.
func assertContained(rootAbs, target string) error {
	if !within(rootAbs, target) {
		return escapeError("path %q is outside root %q", target, rootAbs)
	}
	rootCanon, err := canonicalPath(rootAbs)
	if err != nil {
		return escapeError("cannot resolve root %q: %v", rootAbs, err)
	}
	targetCanon, err := canonicalPath(target)
	if err != nil {
		return escapeError("cannot resolve path %q: %v", target, err)
	}
	if !within(rootCanon, targetCanon) {
		return escapeError("path %q resolves outside root %q", target, rootAbs)
	}
	return nil
}

// JoinUnder joins one or more relative path fragments beneath root and
// returns the cleaned absolute path. It rejects an empty root, NUL bytes,
// absolute fragments (leading "/", leading "\" or a Windows volume label),
// ".." traversal that leaves root, and symbolic links that resolve outside
// root. A ".." segment that cleans back inside root (for example "a/../b") is
// allowed. Paths are checked lexically before and after symbolic-link
// resolution, and non-existing final components are allowed so callers can
// create new files and directories.
//
// The returned path is the cleaned lexical absolute location under root; it is
// not rewritten to the symbolic-link-resolved physical path. JoinUnder and
// ResolveUnder both return this lexical form. To obtain the physical location
// after resolving symlinks, call filepath.EvalSymlinks on the returned path.
func JoinUnder(root string, elems ...string) (string, error) {
	rootAbs, err := normalizeRoot(root)
	if err != nil {
		return "", err
	}
	target, err := joinSegments(rootAbs, elems)
	if err != nil {
		return "", err
	}
	if err := assertContained(rootAbs, target); err != nil {
		return "", err
	}
	return target, nil
}

// ResolveUnder resolves target against root and returns its cleaned absolute
// location. target may be relative (resolved beneath root) or absolute (used as
// given, then required to stay inside root); the same-prefix sibling bypass
// is rejected via filepath.Rel. The normalized lexical path and the path
// obtained by resolving symlinks in the longest existing ancestor are both
// checked against root, so a symlinked directory pointing outside root is
// rejected even when the final component does not exist yet. The final file or
// directory may be missing; only existing prefixes are evaluated.
//
// Resolving root itself (target equal to root, including ".") is allowed and
// returns root's cleaned absolute path. The returned path is the cleaned
// lexical absolute location, not the symbolic-link-resolved physical path;
// call filepath.EvalSymlinks on it when the physical location is required.
//
// On a non-Windows host, a Windows drive label (such as "C:/x") or a leading
// backslash is rejected outright: filepath.Abs would otherwise treat it as a
// relative path and anchor it at the process working directory, which could
// sit inside root.
func ResolveUnder(root, target string) (string, error) {
	rootAbs, err := normalizeRoot(root)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(target) == "" {
		return "", escapeError("target must not be empty")
	}
	if strings.IndexByte(target, 0) >= 0 {
		return "", escapeError("target contains a NUL byte")
	}
	// Reject Windows-only absolute references on non-Windows hosts before
	// filepath.Abs can anchor them at the working directory. On Windows these
	// are genuine absolute paths and are handled below.
	if filepath.Separator != '\\' {
		if isDriveRef(target) || (len(target) > 0 && target[0] == '\\') {
			return "", escapeError("Windows-style absolute path is not allowed: %q", target)
		}
	}

	normalized := strings.ReplaceAll(target, `\`, `/`)
	var absTarget string
	if isAbsoluteRef(normalized) {
		absTarget = filepath.Clean(filepath.FromSlash(normalized))
	} else {
		absTarget = filepath.Clean(filepath.Join(rootAbs, filepath.FromSlash(normalized)))
	}
	if !filepath.IsAbs(absTarget) {
		// filepath.Join with a relative root should not happen after
		// normalizeRoot, but keep a hard guarantee that every returned path is
		// absolute.
		abs, err := filepath.Abs(absTarget)
		if err != nil {
			return "", escapeError("cannot make target absolute: %v", err)
		}
		absTarget = filepath.Clean(abs)
	}
	if err := assertContained(rootAbs, absTarget); err != nil {
		return "", err
	}
	return absTarget, nil
}
