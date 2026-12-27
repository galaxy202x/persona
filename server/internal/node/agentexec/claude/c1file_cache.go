package claude

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Session-file cache tuning.
const (
	FileRacyWindow = 2 * time.Second
	FileMaxBytes   = 64 << 10
)

// jsonNames returns the sorted *.json names among a raw directory listing (what
// filepath.Glob(dir/*.json) lists, as names).
func jsonNames(all []string) []string {
	names := make([]string, 0, len(all))
	for _, name := range all {
		if strings.HasSuffix(name, ".json") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// listingSettled reports whether a directory listing whose directory mtime is mod is past the
// racy window: a file added in the same tick of the file system clock would otherwise leave the
// mtime unchanged and the stale listing cached.
func listingSettled(mod time.Time, now time.Time) bool {
	return now.Sub(mod) > FileRacyWindow
}

// SameFileIdentity reports whether two FileInfos describe the same file read: the same underlying
// file and the same mode, size and modification time. It mirrors node/nodekit.SameFileRead for the
// cache core, which cannot import the node root.
func SameFileIdentity(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// sessionFileCacheable decides whether a decoded sessions/<pid>.json may be kept in the parse
// cache. st is the stat from the read that triggered the parse; handleInfo is the open file's own
// stat, already nil when the caller skipped the handle stat for a file inside the racy window.
// A missing handle identity, or a handle whose identity no longer matches st (a rename onto the
// path), means the file must not be cached.
func sessionFileCacheable(st, handleInfo os.FileInfo) bool {
	return handleInfo != nil && SameFileIdentity(handleInfo, st)
}

// ReadSessionFileBytes reads a bounded sessions/<pid>.json payload and determines whether its
// handle identity is settled and safe to cache against st. On Windows a path stat may look up its
// file ID lazily after another file is renamed onto that path, so the open handle's stat is kept
// only when the file is older than FileRacyWindow and matches st.
func ReadSessionFileBytes(path string, st os.FileInfo) (data []byte, handleInfo os.FileInfo, cacheable bool, ok bool) {
	if st == nil {
		return nil, nil, false, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, false, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, FileMaxBytes+1))
	if err != nil || len(b) > FileMaxBytes {
		return nil, nil, false, false
	}
	var info os.FileInfo
	if time.Since(st.ModTime()) > FileRacyWindow {
		info, _ = f.Stat()
	}
	return b, info, sessionFileCacheable(st, info), true
}

// dirListing is one sessions directory's sorted *.json names as listed at mod.
type dirListing struct {
	mod   time.Time
	names []string
}

// DirListingCache caches each sessions directory's sorted *.json names until its modification time
// moves past FileRacyWindow. The zero value is ready to use.
type DirListingCache struct {
	mu    sync.Mutex
	lists map[string]dirListing
}

// JSONNames returns the sorted *.json names in dir, or nil when dir cannot be read.
func (c *DirListingCache) JSONNames(dir string) []string {
	names, _ := c.JSONNamesSettled(dir)
	return names
}

// JSONNamesSettled returns JSONNames together with whether dir's listing is settled past
// FileRacyWindow (or, when dir is absent, whether its parent directory is settled).
func (c *DirListingCache) JSONNamesSettled(dir string) ([]string, bool) {
	if c == nil {
		return nil, false
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		c.mu.Lock()
		delete(c.lists, dir)
		c.mu.Unlock()
		parent, perr := os.Stat(filepath.Dir(dir))
		return nil, perr == nil && parent.IsDir() && listingSettled(parent.ModTime(), time.Now())
	}
	c.mu.Lock()
	l, hit := c.lists[dir]
	c.mu.Unlock()
	if hit && l.mod.Equal(st.ModTime()) {
		return slices.Clone(l.names), true
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, false
	}
	all, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return nil, false
	}
	names := jsonNames(all)
	settled := listingSettled(st.ModTime(), time.Now())
	c.mu.Lock()
	if c.lists == nil {
		c.lists = map[string]dirListing{}
	}
	if settled {
		c.lists[dir] = dirListing{mod: st.ModTime(), names: slices.Clone(names)}
	} else {
		delete(c.lists, dir)
	}
	c.mu.Unlock()
	return names, settled
}

// CleanPathSet returns the cleaned directory set used by the cache prune: every directory in dirs
// is filepath.Clean'ed.
func CleanPathSet(dirs []string) map[string]bool {
	clean := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		clean[filepath.Clean(d)] = true
	}
	return clean
}
