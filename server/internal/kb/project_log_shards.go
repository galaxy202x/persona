package kb

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const projectLogArchiveDir = "logs"

// validProjectLogShardName reports whether name is a safe, plain Markdown archive shard filename
// directly under projects/<slug>/logs/.
func validProjectLogShardName(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") || len(name) <= len(".md") {
		return false
	}
	if filepath.Base(name) != name || strings.ContainsAny(name, "/\\") || strings.Contains(name, "..") {
		return false
	}
	return true
}

// isProjectLogShardRel reports whether a store-relative slash path names a project archive log shard
// at projects/<slug>/logs/<shard>.md.
func isProjectLogShardRel(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 4 || parts[0] != KindProject || parts[1] == "" || strings.HasPrefix(parts[1], ".") {
		return false
	}
	return parts[2] == projectLogArchiveDir && validProjectLogShardName(parts[3])
}

// isProjectLogShardPath reports whether a filesystem or store-relative path ends with logs/<shard>.md.
func isProjectLogShardPath(path string) bool {
	return filepath.Base(filepath.Dir(path)) == projectLogArchiveDir && validProjectLogShardName(filepath.Base(path))
}

// validProjectSlug reports whether slug is a single non-traversal project directory identifier.
// Internal double dots preserved by SafeID (such as "team..archive") are allowed because path
// separators and exact "." / ".." components are rejected.
func validProjectSlug(slug string) bool {
	if slug == "" || slug == "." || slug == ".." || strings.ContainsAny(slug, "/\\") {
		return false
	}
	id := SafeID(slug)
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\")
}

// openRegularFileStrict opens path only if path itself is a regular file (never a symlink) and
// the opened descriptor matches the Lstat inode.
func openRegularFileStrict(path string) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, &fs.PathError{Op: "open", Path: path, Err: errors.New("not a regular file")}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	fInfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !fInfo.Mode().IsRegular() || !os.SameFile(info, fInfo) {
		_ = f.Close()
		return nil, nil, &fs.PathError{Op: "open", Path: path, Err: errors.New("file changed during open")}
	}
	return f, fInfo, nil
}

// projectLogShardsInDir returns the sorted, regular, non-empty Markdown archive shards directly
// under <projectDir>/logs/. Symlinked project or logs directories return an error; symlinked or
// non-regular entries inside logs/ and empty shards are skipped.
func projectLogShardsInDir(projectDir string) ([]string, error) {
	pInfo, err := os.Lstat(projectDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if pInfo.Mode()&os.ModeSymlink != 0 || !pInfo.IsDir() {
		return nil, &fs.PathError{Op: "stat", Path: projectDir, Err: errors.New("not a regular directory")}
	}
	logsDir := filepath.Join(projectDir, projectLogArchiveDir)
	lInfo, err := os.Lstat(logsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if lInfo.Mode()&os.ModeSymlink != 0 || !lInfo.IsDir() {
		return nil, &fs.PathError{Op: "stat", Path: logsDir, Err: errors.New("not a regular directory")}
	}
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if !validProjectLogShardName(name) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || entry.IsDir() {
			continue
		}
		full := filepath.Join(logsDir, name)
		if filepath.Dir(full) != logsDir {
			continue
		}
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = filepath.Join(logsDir, name)
	}
	return paths, nil
}

func (s *Store) projectLogShardPaths(slug string) ([]string, error) {
	if !validProjectSlug(slug) {
		return nil, nil
	}
	return projectLogShardsInDir(s.path(KindProject, slug))
}

// projectActiveLog reads only the active log.md timeline entries in chronological order.
func (s *Store) projectActiveLog(slug string) []string {
	if !validProjectSlug(slug) {
		return nil
	}
	s.lockArchive()
	_, _ = s.settleLogLocked(slug)
	s.unlockArchive()
	file, info, err := openRegularFileStrict(s.path(KindProject, slug, "log.md"))
	if err != nil {
		return nil
	}
	defer file.Close()
	if info.Size() == 0 {
		return nil
	}
	var lines []string
	_ = scanLogFile(file, info.Size(), func(line []byte) bool {
		lines = append(lines, string(line))
		return true
	})
	slices.Reverse(lines)
	return lines
}

// projectShardLog reads only the historical archive shard timeline entries in chronological order.
func (s *Store) projectShardLog(slug string) ([]string, error) {
	if !validProjectSlug(slug) {
		return nil, nil
	}
	shards, err := s.projectLogShardPaths(slug)
	if err != nil {
		return nil, err
	}
	var lines []string
	for i := len(shards) - 1; i >= 0; i-- {
		file, info, err := openRegularFileStrict(shards[i])
		if err != nil {
			continue
		}
		if info.Size() > 0 {
			_ = scanLogFile(file, info.Size(), func(line []byte) bool {
				lines = append(lines, string(line))
				return true
			})
		}
		_ = file.Close()
	}
	slices.Reverse(lines)
	return lines, nil
}

// readProjectLogLinesFromDir reads all lines in chronological order across a project directory's
// archive shards and active log.md without following symlinks or merging lines across shard boundaries.
func readProjectLogLinesFromDir(projectDir string) ([]string, bool) {
	shards, err := projectLogShardsInDir(projectDir)
	if err != nil {
		return nil, false
	}
	var lines []string
	foundAny := false
	appendLines := func(path string) {
		raw, ok, err := readRegularFileStrict(path)
		if err != nil || !ok || len(raw) == 0 {
			return
		}
		foundAny = true
		trimmed := strings.TrimRight(string(raw), "\n")
		if trimmed == "" {
			return
		}
		lines = append(lines, strings.Split(trimmed, "\n")...)
	}
	for _, shard := range shards {
		appendLines(shard)
	}
	appendLines(filepath.Join(projectDir, "log.md"))
	return lines, foundAny
}
