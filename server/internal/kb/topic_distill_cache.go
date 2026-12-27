package kb

// The topics scan caches persisted marks, hashes of trimmed chat summaries and project timeline line counts (#26351).
// Each lookup checks the path because another Store, process or hand edit can change or replace a file. Entries
// keep derived values and their file stamps, and a scan drops entries whose sources have disappeared.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultDistillFileCacheBytes = int64(4 << 20)
	distillFileCacheEnvBytes     = "KB_DISTILL_FILE_CACHE_BYTES"
	distillEntryFixedBytes       = int64(192)
)

// distillSourceKey identifies one source across scans. A project and a chat can have the same ID.
type distillSourceKey struct{ kind, id string }

// distillFileStamp adds the file mode to the size, mtime and inode used by metaCache. A chmod can make an
// otherwise unchanged file unreadable, so it must invalidate the value read under the old permissions.
type distillFileStamp struct {
	version metaStamp
	mode    os.FileMode
}

// distillStamp records the file identity, version and mode from one stat.
func distillStamp(info os.FileInfo) distillFileStamp {
	return distillFileStamp{stampOf(info), info.Mode()}
}

// distillFileValue ties a derived value to the version of the open file it was read from.
type distillFileValue[T any] struct {
	stamp distillFileStamp
	value T
	size  int64
}

// distillFileCache holds one value per source. Its mutex is a leaf lock. bytes and maxBytes are guarded by mu; a zero
// maxBytes uses defaultDistillFileCacheBytes. Once full, new sources are read but not retained (admit-until-full).
type distillFileCache[T any] struct {
	mu         sync.Mutex
	entries    map[distillSourceKey]distillFileValue[T]
	bytes      int64
	maxBytes   int64
	reads      uint64            // file reads observed by tests
	beforeOpen func(path string) // test hook between the path stat and open in fill
}

func (c *distillFileCache[T]) configureFromEnv() {
	c.maxBytes = itemMetaEnvLimit(distillFileCacheEnvBytes, defaultDistillFileCacheBytes)
}

func (c *distillFileCache[T]) byteLimitLocked() int64 {
	if c.maxBytes > 0 {
		return c.maxBytes
	}
	return defaultDistillFileCacheBytes
}

func distillValueBytes[T any](key distillSourceKey, value T) int64 {
	n := distillEntryFixedBytes + int64(len(key.kind)+len(key.id))
	switch v := any(value).(type) {
	case string:
		n += int64(len(v))
	case topicMark:
		n += int64(len(v.Summary) + len(v.ShardSig))
	case *topicMark:
		if v != nil {
			n += int64(len(v.Summary) + len(v.ShardSig))
		}
	case distillLogCount:
		n += int64(len(v.header))
		for _, sh := range v.shards {
			n += int64(len(sh.name)) + 48
		}
	}
	return n
}

// forgetLocked removes key and its accounted bytes. The caller holds mu.
func (c *distillFileCache[T]) forgetLocked(key distillSourceKey) {
	old, ok := c.entries[key]
	if !ok {
		return
	}
	c.bytes -= old.size
	if c.bytes < 0 {
		c.bytes = 0
	}
	delete(c.entries, key)
}

// read holds mu from the path stat through any refill, so a lookup and a write-through cannot race to publish an
// entry. The decoder receives the read error so callers can preserve their existing treatment of partial reads.
func (c *distillFileCache[T]) read(key distillSourceKey, path string, decode func([]byte, error) T) T {
	c.mu.Lock()
	defer c.mu.Unlock()
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		c.forgetLocked(key)
		var zero T
		return zero
	}
	if err == nil {
		if value, ok := c.match(key, info); ok {
			return value
		}
	}
	return c.fill(key, path, decode)
}

// match returns the saved value if the path still names the version read. The caller holds mu.
func (c *distillFileCache[T]) match(key distillSourceKey, info os.FileInfo) (T, bool) {
	saved, ok := c.entries[key]
	return saved.value, ok && info.Mode().IsRegular() && saved.stamp == distillStamp(info)
}

// fill reads through one handle so a replacement between the path stat and open cannot pair a value with the
// wrong stamp. The caller holds mu.
func (c *distillFileCache[T]) fill(key distillSourceKey, path string, decode func([]byte, error) T) T {
	c.forgetLocked(key)
	c.reads++
	if c.beforeOpen != nil {
		c.beforeOpen(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return decode(nil, err)
	}
	defer f.Close()
	before, statErr := f.Stat()
	raw, err := io.ReadAll(f)
	value := decode(raw, err)
	if err == nil && statErr == nil && int64(len(raw)) == before.Size() {
		c.remember(key, f, before, value)
	}
	return value
}

// remember keeps a complete read only if the regular file has the same stamp before and after it. The caller holds mu.
func (c *distillFileCache[T]) remember(key distillSourceKey, f *os.File, before os.FileInfo, value T) {
	if !before.Mode().IsRegular() {
		return
	}
	stamp := distillStamp(before)
	if after, err := f.Stat(); err != nil || distillStamp(after) != stamp {
		return
	}
	if c.entries == nil {
		c.entries = make(map[distillSourceKey]distillFileValue[T])
	}
	size := distillValueBytes(key, value)
	if c.bytes+size > c.byteLimitLocked() {
		return
	}
	c.entries[key] = distillFileValue[T]{stamp: stamp, value: value, size: size}
	c.bytes += size
}

// discard drops an entry after the scan can no longer stat its path.
func (c *distillFileCache[T]) discard(key distillSourceKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forgetLocked(key)
}

// prune drops entries for sources that disappeared from the listing and will no longer look up their paths.
func (c *distillFileCache[T]) prune(seen map[distillSourceKey]struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.entries {
		if _, ok := seen[key]; !ok {
			c.forgetLocked(key)
		}
	}
}

// pruneDistillFiles uses the scan's source listings to bound all three caches.
func (s *Store) pruneDistillFiles(projects []*Project, chats []*Chat) {
	seen := make(map[distillSourceKey]struct{}, len(projects)+len(chats))
	for _, p := range projects {
		seen[distillSourceKey{KindProject, p.Slug}] = struct{}{}
	}
	for _, c := range chats {
		seen[distillSourceKey{KindChat, c.ID}] = struct{}{}
	}
	s.topicMarks.prune(seen)
	s.distillHashes.prune(seen)
	s.distillLogCounts.prune(seen)
}

// topicMark reads a source's persisted progress, with a zero mark for a missing file.
func (s *Store) topicMark(kind, id string) topicMark {
	return s.topicMarks.read(distillSourceKey{kind, id}, s.path(kind, id, topicMarkFile), decodeTopicMark)
}

// putTopicMark writes progress and reads it back under the cache lock. The value then comes from the stamped file
// even if another writer replaced it, and matches disk decoding (for example, At loses its monotonic clock reading).
// The caller holds topicMu and then takes the leaf cache lock here.
func (s *Store) putTopicMark(kind, id string, m topicMark) error {
	path := s.path(kind, id, topicMarkFile)
	c := &s.topicMarks
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := writeJSON(path, m); err != nil {
		return err
	}
	c.fill(distillSourceKey{kind, id}, path, decodeTopicMark)
	return nil
}

// decodeTopicMark preserves readJSON's zero value on I/O errors and any fields that Unmarshal decoded on a type error.
func decodeTopicMark(raw []byte, err error) topicMark {
	var mark topicMark
	if err == nil {
		_ = json.Unmarshal(raw, &mark)
	}
	return mark
}

// distillSummaryHash reads a chat summary's digest without keeping its text in the cache.
func (s *Store) distillSummaryHash(id string) string {
	return s.distillHashes.read(distillSourceKey{KindChat, id}, s.path(KindChat, id, "summary.md"), hashDistillSummary)
}

// hashDistillSummary uses any bytes returned with a read error, as Store.Summary does. An empty summary has no digest.
func hashDistillSummary(raw []byte, _ error) string {
	sum := strings.TrimSpace(string(raw))
	if sum == "" {
		return ""
	}
	return summaryHash(sum)
}

type namedDistillStamp struct {
	name  string
	stamp distillFileStamp
}

type projectDistillFile struct {
	name  string
	path  string
	info  os.FileInfo
	stamp distillFileStamp
}

type projectDistillMeta struct {
	active    *projectDistillFile
	shards    []projectDistillFile
	totalSize int64
	latestMod time.Time
	shardSig  string
}

func (s *Store) projectDistillTimelineMeta(slug string) (projectDistillMeta, bool, error) {
	var meta projectDistillMeta
	if !validProjectSlug(slug) {
		return meta, false, nil
	}
	shards, err := s.projectLogShardPaths(slug)
	if err != nil {
		return meta, false, err
	}
	if len(shards) > 0 {
		digest := sha256.New()
		for _, shardPath := range shards {
			info, err := os.Lstat(shardPath)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return meta, false, err
			}
			if !info.Mode().IsRegular() || info.Size() == 0 {
				continue
			}
			name := filepath.Base(shardPath)
			meta.shards = append(meta.shards, projectDistillFile{
				name:  name,
				path:  shardPath,
				info:  info,
				stamp: distillStamp(info),
			})
			meta.totalSize += info.Size()
			if info.ModTime().After(meta.latestMod) {
				meta.latestMod = info.ModTime()
			}
			_, _ = digest.Write([]byte(name))
			_, _ = digest.Write([]byte{':'})
			_, _ = digest.Write([]byte(strconv.FormatInt(info.Size(), 10)))
			_, _ = digest.Write([]byte{'\n'})
		}
		if len(meta.shards) > 0 {
			meta.shardSig = hex.EncodeToString(digest.Sum(nil))
		}
	}
	activePath := s.path(KindProject, slug, "log.md")
	if info, err := os.Lstat(activePath); err == nil {
		if !info.Mode().IsRegular() {
			return meta, false, &fs.PathError{Op: "stat", Path: activePath, Err: errors.New("not a regular file")}
		}
		meta.active = &projectDistillFile{
			name:  "log.md",
			path:  activePath,
			info:  info,
			stamp: distillStamp(info),
		}
		meta.totalSize += info.Size()
		if info.ModTime().After(meta.latestMod) {
			meta.latestMod = info.ModTime()
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return meta, false, err
	}
	if meta.active == nil && len(meta.shards) == 0 {
		return meta, false, nil
	}
	return meta, true, nil
}

// distillLogCount keeps the number of project timeline entries across archive shards and active log.md,
// the archive zone header (logHeader), and the shard stamps observed when counted.
type distillLogCount struct {
	lines     int
	header    string
	hasActive bool
	shards    []namedDistillStamp
}

func (c distillLogCount) matchesMeta(savedStamp distillFileStamp, meta projectDistillMeta, header string) bool {
	if c.header != header || c.hasActive != (meta.active != nil) || len(c.shards) != len(meta.shards) {
		return false
	}
	if meta.active != nil && savedStamp != meta.active.stamp {
		return false
	}
	for i, sh := range meta.shards {
		if c.shards[i].name != sh.name || c.shards[i].stamp != sh.stamp {
			return false
		}
	}
	return true
}

// distillLogLines reuses the scan's path stats and checks the zone so a hit can skip even the header read. On a miss
// it settles the active log and opens it under the archive locks, then releases them before scanning the open files.
func (s *Store) distillLogLines(slug string, meta projectDistillMeta) int {
	key := distillSourceKey{KindProject, slug}
	c := &s.distillLogCounts
	s.lockArchive()
	c.mu.Lock()
	defer c.mu.Unlock()
	header := logHeader(s.zoneLocked())
	if saved, ok := c.entries[key]; ok && saved.value.matchesMeta(saved.stamp, meta, header) {
		s.unlockArchive()
		return saved.value.lines
	}
	c.forgetLocked(key)
	c.reads++
	_, settleErr := s.settleLogLocked(slug)
	var activeFile *os.File
	var activeBefore os.FileInfo
	var activeErr error
	if meta.active != nil {
		activeFile, activeBefore, activeErr = openRegularFileStrict(meta.active.path)
	}
	s.unlockArchive()

	count := distillLogCount{
		header:    header,
		hasActive: meta.active != nil,
	}
	stable := settleErr == nil
	var scanErr error
	if activeFile != nil {
		defer activeFile.Close()
		if activeBefore.Size() > 0 {
			if err := scanLogFile(activeFile, activeBefore.Size(), func([]byte) bool {
				count.lines++
				return true
			}); err != nil {
				scanErr = err
			}
		}
		if after, err := activeFile.Stat(); err != nil || !after.Mode().IsRegular() || distillStamp(after) != distillStamp(activeBefore) {
			stable = false
		}
	} else if meta.active != nil {
		if activeErr != nil {
			scanErr = activeErr
		}
		stable = false
	}

	if len(meta.shards) > 0 {
		count.shards = make([]namedDistillStamp, 0, len(meta.shards))
		for _, sh := range meta.shards {
			f, before, err := openRegularFileStrict(sh.path)
			if err != nil {
				stable = false
				continue
			}
			if before.Size() > 0 {
				if err := scanLogFile(f, before.Size(), func([]byte) bool {
					count.lines++
					return true
				}); err != nil {
					scanErr = err
				}
			}
			after, statErr := f.Stat()
			_ = f.Close()
			if statErr != nil || !after.Mode().IsRegular() || distillStamp(after) != distillStamp(before) {
				stable = false
				continue
			}
			count.shards = append(count.shards, namedDistillStamp{name: sh.name, stamp: distillStamp(before)})
		}
		if len(count.shards) != len(meta.shards) {
			stable = false
		}
	}

	// The scan still uses lines read after a failed settle or before a read error, as scanLog does.
	if stable && scanErr == nil {
		var activeStamp distillFileStamp
		if activeBefore != nil {
			activeStamp = distillStamp(activeBefore)
		}
		if c.entries == nil {
			c.entries = make(map[distillSourceKey]distillFileValue[distillLogCount])
		}
		size := distillValueBytes(key, count)
		if c.bytes+size <= c.byteLimitLocked() {
			c.entries[key] = distillFileValue[distillLogCount]{stamp: activeStamp, value: count, size: size}
			c.bytes += size
		}
	}
	return count.lines
}
