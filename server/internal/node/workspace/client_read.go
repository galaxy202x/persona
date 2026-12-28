package workspace

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type boundaryRPCError struct {
	err error
}

func (e boundaryRPCError) Error() string { return e.err.Error() }
func (e boundaryRPCError) Unwrap() error { return e.err }
func (e boundaryRPCError) As(target any) bool {
	if dst, ok := target.(**rpc.Error); ok {
		*dst = &rpc.Error{Code: proto.CodeMachineFileBoundary, Message: e.err.Error()}
		return true
	}
	return false
}

// ReadMissing is the error of a method that reads what a client asked for (file.read, file.chunk, thumbnails, the
// listings, the Files page's reads) as it goes back to the hub: when that path, or a folder above it, is not there,
// proto.CodeNotFound with the same words, which the hub answers as 404 not_found and the apps show as a file that is
// gone, not as a service that failed (#18227); when it hits the off-limits secret boundary (localpath.ErrOffLimits),
// proto.CodeMachineFileBoundary so the hub answers 403 forbidden instead of 502 while internal callers still match
// errors.Is(err, localpath.ErrOffLimits) (#45523). Any other error is err.
func ReadMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return &rpc.Error{Code: proto.CodeNotFound, Message: err.Error()}
	}
	var re *rpc.Error
	if errors.Is(err, localpath.ErrOffLimits) && !errors.As(err, &re) {
		return boundaryRPCError{err: err}
	}
	return err
}

// maxReadRoots is how many folders one read may be confined to (InsideVisible).
const maxReadRoots = 8

// InsideVisible reports whether a client may read path (absolute and clean, links not followed) when it confines the
// read to roots (file/download's within, docs/protocol/protocol.md): path lies below one of roots, and the file it
// names with links followed (real) lies below one of roots with links followed, each with no folder or file name
// below that root starting with a dot, and the real file keeps path's extension. A wide root (wideRoots: the computer's
// home folder, the file system's root or a folder above home) confines to the files directly in it, on both sides, so
// a link beside the file cannot reach a subfolder; so does every root when home is unknown ("" or not followable). No
// roots: nothing is confined (true). A root that is not absolute, more than maxReadRoots, or a path real cannot
// follow: false.
func InsideVisible(path string, roots []string, home string, real func(string) (string, error)) bool {
	if len(roots) == 0 {
		return true
	}
	if len(roots) > maxReadRoots || !filepath.IsAbs(path) {
		return false
	}
	file, err := real(path)
	if err != nil || !strings.EqualFold(filepath.Ext(path), filepath.Ext(file)) {
		return false
	}
	wide := wideRoots(home, real)
	asked, followed := false, false
	for _, root := range roots {
		if !filepath.IsAbs(root) {
			return false
		}
		root = filepath.Clean(root)
		realRoot, err := real(root)
		direct := err != nil || wide(root, realRoot)
		asked = asked || visibleBelow(root, path, direct)
		if err == nil {
			followed = followed || visibleBelow(realRoot, file, direct)
		}
	}
	return asked && followed
}

// wideRoots returns whether a root, as asked and with links followed, is wide: the file system's root, the home folder
// or a folder above it. Names come first (wideFolder against each spelling of home; a cheaper check); then file
// identity: the root is the same folder (os.SameFile) as the home folder, as written or with links followed, or any
// folder above either, so no spelling (letter case, Unicode composition, a link anywhere on the way) makes a wide
// folder narrow. A home that is unknown, or a root or a home folder that cannot be looked at, counts as wide.
func wideRoots(home string, real func(string) (string, error)) func(root, realRoot string) bool {
	if home == "" {
		return func(string, string) bool { return true }
	}
	h, err := real(home)
	if err != nil { // a home its links cannot be followed for is unknown: every root is wide
		return func(string, string) bool { return true }
	}
	spellings := []string{filepath.Clean(home), h}
	var above []os.FileInfo
	for _, h := range spellings {
		for p := h; ; p = filepath.Dir(p) {
			st, err := os.Stat(p)
			if err != nil {
				return func(string, string) bool { return true }
			}
			above = append(above, st)
			if filepath.Dir(p) == p {
				break
			}
		}
	}
	return func(root, realRoot string) bool {
		for _, h := range spellings {
			if wideFolder(root, h) || wideFolder(realRoot, h) {
				return true
			}
		}
		st, err := os.Stat(root)
		if err != nil {
			return true
		}
		return slices.ContainsFunc(above, func(a os.FileInfo) bool { return os.SameFile(a, st) })
	}
}

// wideFolder reports whether dir is the file system's root, home or a folder above home, by name. Names compare
// folded (identity.FoldName), as the default file systems of macOS and Windows compare them; on a case-sensitive
// file system that only counts more folders as wide.
func wideFolder(dir, home string) bool {
	if filepath.Dir(dir) == dir {
		return true
	}
	d, h := identity.FoldName(filepath.Clean(dir)), identity.FoldName(filepath.Clean(home))
	return d == h || strings.HasPrefix(h, d+string(filepath.Separator))
}

// visibleBelow reports whether p lies below dir with no name on the way there, p's own included, starting with a
// dot (so no "..", no .git, no .env); direct: only directly in dir.
func visibleBelow(dir, p string, direct bool) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil || rel == "." {
		return false
	}
	names := strings.Split(rel, string(filepath.Separator))
	if direct && len(names) != 1 {
		return false
	}
	for _, name := range names {
		if name == "" || strings.HasPrefix(name, ".") {
			return false
		}
	}
	return true
}
