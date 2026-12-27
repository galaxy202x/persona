package codexhome

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
)

// AssistantRolloutIn reports whether path lies inside home's sessions or
// archived_sessions directory after resolving symlinks and Windows directory
// junctions component-by-component without lexical dot-dot collapse.
func AssistantRolloutIn(home, path string) bool {
	if strings.TrimSpace(home) == "" || strings.TrimSpace(path) == "" {
		return false
	}
	resolvedHome, ok := resolveScopePath(home)
	if !ok {
		return false
	}
	resolvedPath, ok := resolveScopePath(path)
	if !ok {
		return false
	}
	if !localpath.Within(resolvedPath, resolvedHome) {
		return false
	}
	if sessionsRoot, ok := resolveScopePath(filepath.Join(resolvedHome, "sessions")); ok && localpath.Within(resolvedPath, sessionsRoot) {
		return true
	}
	if archivedRoot, ok := resolveScopePath(filepath.Join(resolvedHome, "archived_sessions")); ok && localpath.Within(resolvedPath, archivedRoot) {
		return true
	}
	return false
}

func hasRemainingScopeSegment(pending []string) bool {
	for _, seg := range pending {
		if seg != "" {
			return true
		}
	}
	return false
}

// resolveScopePath walks raw component-by-component, following symlinks and
// Windows directory junctions before applying ".." segments so lexical cleanup
// never disagrees with the OS target. Once a component does not exist on disk,
// any subsequent ".." fails closed; link loops, non-directory traversal,
// unreadable components, and NUL bytes also fail closed.
func resolveScopePath(raw string) (string, bool) {
	if raw == "" || strings.ContainsRune(raw, 0) {
		return "", false
	}
	p := raw
	if runtime.GOOS == "windows" {
		norm, ok := localpath.NormalizeWinLinkTarget(p)
		if !ok {
			return "", false
		}
		p = norm
	} else {
		p = localpath.StripWinExtendedPath(p)
	}
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			return "", false
		}
		if runtime.GOOS == "windows" && localpath.IsWinDriveRooted(p) {
			vol := filepath.VolumeName(wd)
			if vol == "" {
				return "", false
			}
			p = vol + p
		} else {
			p = wd + string(filepath.Separator) + p
		}
	}
	vol := filepath.VolumeName(p)
	done := vol + string(filepath.Separator)
	pending := localpath.SplitPath(p[len(vol):])
	links := 0
	unresolved := false
	for len(pending) > 0 {
		c := pending[0]
		pending = pending[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			if unresolved {
				return "", false
			}
			done = filepath.Dir(done)
			continue
		}
		if runtime.GOOS == "windows" && strings.TrimRight(c, ". ") != c {
			return "", false
		}
		if unresolved {
			done = filepath.Join(done, c)
			continue
		}
		next := filepath.Join(done, c)
		if runtime.GOOS == "windows" && strings.Contains(c, "~") {
			next = localpath.LongPath(next)
		}
		st, err := os.Lstat(next)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				unresolved = true
				done = next
				continue
			}
			return "", false
		}
		target, isLink, err := localpath.ReadPathLink(next, st, len(pending) == 0)
		if err != nil {
			return "", false
		}
		if isLink {
			if links++; links > localpath.MaxLinks {
				return "", false
			}
			if filepath.IsAbs(target) {
				if runtime.GOOS == "windows" {
					normTarget, ok := localpath.NormalizeWinLinkTarget(target)
					if !ok {
						return "", false
					}
					target = normTarget
				}
				v := filepath.VolumeName(target)
				done, target = v+string(filepath.Separator), target[len(v):]
			} else if runtime.GOOS == "windows" && localpath.IsWinDriveRooted(target) {
				done = filepath.VolumeName(done) + string(filepath.Separator)
			}
			pending = append(localpath.SplitPath(target), pending...)
			continue
		}
		if !st.IsDir() && hasRemainingScopeSegment(pending) {
			return "", false
		}
		done = next
	}
	return filepath.Clean(localpath.StripWinExtendedPath(done)), true
}
