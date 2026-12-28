// Package store keeps the extension's long history in one JSON file under its data directory, guarded by an
// exclusive flock. It keeps 400 calendar days of usage per machine, model and launcher, with minute buckets
// for the newest nine days and hourly totals for older days.
//
// The hub sends a minute's whole total, so merging it again replaces the stored minute. Once a day is rolled up,
// its hourly totals are final. Updates reread the file under the lock and replace it atomically only when it changes.
package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	fileName     = "usage.json"
	lockName     = "usage.lock"
	legacyFormat = 1
	format       = 2
	dayLayout    = "2006-01-02"
	// KeepDays is how many days of history the file holds. A day older than this, counted from the newest day
	// with usage, is dropped on the next write.
	KeepDays = 400
	// MinuteDays keeps minute resolution for the hub's rolling week of history. Seven 24-hour periods can
	// touch nine calendar dates when the hub's clock moves forward for daylight saving time.
	MinuteDays = 9

	maxUsageBytes int64 = 64 << 20
	maxMetaBytes  int64 = 64 << 10
)

// ErrFileTooLarge is returned by ReadFileBounded when a file exceeds its size limit, and by saves that would write
// more than their read limit.
var ErrFileTooLarge = errors.New("file exceeds size limit")

// ErrNotRegularFile is returned when a path is a symlink, directory, FIFO or other non-regular file.
var ErrNotRegularFile = errors.New("not a regular file")

// WithoutPath strips the host filesystem path from an OS path, link or syscall error while keeping its cause so
// errors.Is and errors.As keep working.
func WithoutPath(err error) error {
	if err == nil {
		return nil
	}
	var pe *os.PathError
	if errors.As(err, &pe) && pe.Err != nil {
		return pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) && le.Err != nil {
		return le.Err
	}
	var se *os.SyscallError
	if errors.As(err, &se) && se.Err != nil {
		return se.Err
	}
	return err
}

// openRegularFile opens path read-only only when it is a regular file that is not a symlink, directory, FIFO or
// device, and the opened descriptor still names the same file Lstat saw. On Unix the open is non-blocking and
// refuses a trailing symlink, so a file swapped for a FIFO cannot hang the caller. An atomic replacement between
// Lstat and open is retried so concurrent state writes do not look like a non-regular file.
func openRegularFile(path string) (*os.File, error) {
	var lastErr error
	for range 8 {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, WithoutPath(err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, ErrNotRegularFile
		}
		f, err := os.OpenFile(path, os.O_RDONLY|openNoFollowFlag|openNonBlockFlag, 0)
		if err != nil {
			return nil, WithoutPath(err)
		}
		opened, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, WithoutPath(err)
		}
		if opened.Mode().IsRegular() && os.SameFile(info, opened) {
			return f, nil
		}
		_ = f.Close()
		if !opened.Mode().IsRegular() {
			return nil, ErrNotRegularFile
		}
		lastErr = ErrNotRegularFile
	}
	return nil, lastErr
}

// ReadFileBounded reads at most maxBytes from a regular file, rejecting symlinks, FIFOs, directories and larger
// files without blocking or unbounded allocation. Errors never carry the host path.
func ReadFileBounded(path string, maxBytes int64) ([]byte, error) {
	if maxBytes < 0 {
		return nil, ErrFileTooLarge
	}
	f, err := openRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, WithoutPath(err)
	}
	if info.Size() > maxBytes {
		return nil, ErrFileTooLarge
	}
	var reader io.Reader = f
	if maxBytes < math.MaxInt64 {
		reader = io.LimitReader(f, maxBytes+1)
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		return nil, WithoutPath(err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, ErrFileTooLarge
	}
	return raw, nil
}

// satAddInt64 adds two signed 64-bit counts, clamping at the range instead of wrapping.
func satAddInt64(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

// satAddInt adds two signed counts, clamping at the int range instead of wrapping.
func satAddInt(a, b int) int {
	if b > 0 && a > math.MaxInt-b {
		return math.MaxInt
	}
	if b < 0 && a < math.MinInt-b {
		return math.MinInt
	}
	return a + b
}

// Bucket counts the four kinds of tokens and the replies for one model and launcher on one machine.
// Minute is the bucket's start in Unix seconds. On an hourly day it is the start of the clock-hour bucket.
// An empty launcher is usage with no launcher (typed in a terminal).
type Bucket struct {
	Minute     int64  `json:"minute"`
	Model      string `json:"model"`
	Launcher   string `json:"launcher,omitempty"`
	Input      int64  `json:"in,omitempty"`
	CacheWrite int64  `json:"cache_write,omitempty"`
	CacheRead  int64  `json:"cache_read,omitempty"`
	Output     int64  `json:"out,omitempty"`
	Requests   int    `json:"req,omitempty"`
}

// Total is every token, cache reads included, clamped at the int64 range instead of wrapping.
func (b Bucket) Total() int64 {
	return satAddInt64(satAddInt64(satAddInt64(b.Input, b.CacheWrite), b.CacheRead), b.Output)
}

// key identifies a bucket by its start time, model and launcher within a machine and day.
type key struct {
	minute   int64
	model    string
	launcher string
}

// Day is one machine's usage on a calendar day in the hub's time zone. Hourly days no longer accept minute updates.
type Day struct {
	Date    string   `json:"date"` // YYYY-MM-DD
	Machine string   `json:"machine"`
	Hourly  bool     `json:"hourly,omitempty"`
	Buckets []Bucket `json:"buckets"`
}

// State is the whole file.
type State struct {
	Format int   `json:"format"`
	Days   []Day `json:"days"`
}

// Store is the file in dir, or memory when dir is "".
type Store struct {
	dir string

	mu  sync.Mutex
	mem []byte // the file contents when dir is ""; nil before the first write
}

// Open returns the store in dir; dir "" keeps the state in memory. Open reads nothing.
func Open(dir string) *Store { return &Store{dir: dir} }

// View runs f on the current state. f must not keep s or change it.
func (s *Store) View(f func(st *State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return err
	}
	return f(st)
}

// Update runs f on the current state under the lock. A true result reports a change and triggers retention and
// an atomic save. A false result or an error leaves the store untouched. loc is the hub's time zone.
func (s *Store) Update(loc *time.Location, f func(st *State) (bool, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := LockDir(s.dir)
	if err != nil {
		return err
	}
	defer unlock()
	st, err := s.load()
	if err != nil {
		return err
	}
	changed, err := f(st)
	if err != nil || !changed {
		return err
	}
	retain(st, loc)
	return s.save(st)
}

// Merge applies one machine's minute buckets. The last value for a key replaces the stored minute, or deletes it
// when its correction is zero. Minutes for hourly days are ignored because their individual values are gone.
// loc is the hub's time zone. Merge returns how many minute buckets were added, replaced or deleted.
func (s *Store) Merge(machine string, buckets []Bucket, loc *time.Location) (int, error) {
	if machine == "" {
		return 0, errors.New("a machine has no id")
	}
	changed := 0
	err := s.Update(loc, func(st *State) (bool, error) {
		if len(buckets) == 0 {
			return false, nil
		}
		oldest := windowStart(newestDay(st), KeepDays)
		byDay := map[string]int{}
		indexes := map[string]map[key]int{}
		keyDates := map[key][]string{}
		for i, d := range st.Days {
			if d.Machine != machine {
				continue
			}
			byDay[d.Date] = i
			if d.Hourly {
				continue
			}
			idx := make(map[key]int, len(d.Buckets))
			for j, stored := range d.Buckets {
				sk := keyOf(stored)
				idx[sk] = j
				keyDates[sk] = append(keyDates[sk], d.Date)
			}
			indexes[d.Date] = idx
		}
		removeFromDay := func(dayDate string, k key) bool {
			dayIdx, ok := byDay[dayDate]
			if !ok || st.Days[dayIdx].Hourly {
				return false
			}
			idx := indexes[dayDate]
			pos, exists := idx[k]
			if !exists {
				return false
			}
			day := &st.Days[dayIdx]
			day.Buckets = append(day.Buckets[:pos], day.Buckets[pos+1:]...)
			delete(idx, k)
			for storedKey, j := range idx {
				if j > pos {
					idx[storedKey] = j - 1
				}
			}
			return true
		}
		last := make(map[key]int, len(buckets))
		for i, b := range buckets {
			last[keyOf(b)] = i
		}
		for i, b := range buckets {
			k := keyOf(b)
			if b.Minute <= 0 || last[k] != i {
				continue
			}
			date := time.Unix(b.Minute, 0).In(loc).Format(dayLayout)
			if date < oldest {
				continue
			}
			if dayIdx, ok := byDay[date]; ok && st.Days[dayIdx].Hourly {
				continue
			}
			bucketChanged := false
			if prevDates := keyDates[k]; len(prevDates) > 0 {
				for _, otherDate := range prevDates {
					if otherDate == date {
						continue
					}
					if removeFromDay(otherDate, k) {
						bucketChanged = true
					}
				}
				delete(keyDates, k)
			}
			zero := b.Input == 0 && b.CacheWrite == 0 && b.CacheRead == 0 && b.Output == 0 && b.Requests == 0
			dayIndex, ok := byDay[date]
			if !ok {
				if zero {
					if bucketChanged {
						changed++
					}
					continue
				}
				st.Days = append(st.Days, Day{Date: date, Machine: machine})
				dayIndex = len(st.Days) - 1
				byDay[date] = dayIndex
				indexes[date] = map[key]int{}
			}
			d := &st.Days[dayIndex]
			index := indexes[date]
			pos, exists := index[k]
			switch {
			case zero && exists:
				if removeFromDay(date, k) {
					bucketChanged = true
				}
			case zero:
				// An empty correction for an unknown minute has nothing to delete.
			case !exists:
				index[k] = len(d.Buckets)
				d.Buckets = append(d.Buckets, b)
				bucketChanged = true
			case d.Buckets[pos] != b:
				d.Buckets[pos] = b
				bucketChanged = true
			}
			if bucketChanged {
				changed++
			}
		}
		return changed > 0, nil
	})
	return changed, err
}

func keyOf(b Bucket) key { return key{b.Minute, b.Model, b.Launcher} }

func newestDay(st *State) string {
	newest := ""
	for _, d := range st.Days {
		if len(d.Buckets) > 0 && d.Date > newest {
			newest = d.Date
		}
	}
	return newest
}

func windowStart(newest string, days int) string {
	date, err := time.Parse(dayLayout, newest)
	if err != nil {
		return ""
	}
	return date.AddDate(0, 0, -(days - 1)).Format(dayLayout)
}

// retain prunes empty and expired days, then rolls up days outside the minute window.
func retain(st *State, loc *time.Location) {
	newest := newestDay(st)
	oldest := windowStart(newest, KeepDays)
	minuteFrom := windowStart(newest, MinuteDays)
	out := st.Days[:0]
	for _, d := range st.Days {
		if d.Date < oldest || len(d.Buckets) == 0 {
			continue
		}
		if d.Date < minuteFrom && !d.Hourly {
			d.Buckets = rollUp(d.Buckets, loc)
			d.Hourly = true
		}
		out = append(out, d)
	}
	st.Days = out
}

// rollUp sums one machine's buckets for a day, keeping the first-seen order of the hour, model and launcher keys.
func rollUp(buckets []Bucket, loc *time.Location) []Bucket {
	var out []Bucket
	index := map[key]int{}
	for _, b := range buckets {
		at := time.Unix(b.Minute, 0).In(loc)
		start := at.Add(-time.Duration(at.Minute()*60+at.Second()) * time.Second)
		// An offset change can cut a clock hour short. Keep its start in the same offset interval as the input.
		if zoneStart, _ := at.ZoneBounds(); !zoneStart.IsZero() && start.Before(zoneStart) {
			start = zoneStart
		}
		b.Minute = start.Unix()
		k := keyOf(b)
		if i, ok := index[k]; ok {
			sum := &out[i]
			sum.Input = satAddInt64(sum.Input, b.Input)
			sum.CacheWrite = satAddInt64(sum.CacheWrite, b.CacheWrite)
			sum.CacheRead = satAddInt64(sum.CacheRead, b.CacheRead)
			sum.Output = satAddInt64(sum.Output, b.Output)
			sum.Requests = satAddInt(sum.Requests, b.Requests)
			continue
		}
		index[k] = len(out)
		out = append(out, b)
	}
	return out
}

// load returns the current state, or an empty state when there is no saved data. The caller holds mu.
func (s *Store) load() (*State, error) {
	raw, ok, err := s.read()
	if err != nil {
		return nil, err
	}
	return decode(s.name(), raw, ok)
}

// save writes st. The caller holds mu and, for a file, the lock.
func (s *Store) save(st *State) error {
	st.Format = format
	if st.Days == nil {
		st.Days = []Day{}
	}
	out, err := json.Marshal(st)
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if s.dir == "" {
		s.mem = out
		return nil
	}
	if int64(len(out)) > maxUsageBytes {
		return fmt.Errorf("用量文件 %s 超过大小限制，未写入：%w", fileName, ErrFileTooLarge)
	}
	return writeAtomic(s.path(), out)
}

// decode reads both the legacy minute-only format and the current format. Unsupported formats, unknown fields
// and trailing content are refused, leaving the file untouched.
func decode(name string, raw []byte, ok bool) (*State, error) {
	if !ok {
		return &State{Format: format, Days: []Day{}}, nil
	}
	var head struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, refuse(name, "不是合法的 JSON", err)
	}
	if head.Format != legacyFormat && head.Format != format {
		return nil, refuse(name, fmt.Sprintf("的格式是 %d，只能读取格式 %d–%d", head.Format, legacyFormat, format), nil)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var st State
	if err := dec.Decode(&st); err != nil {
		return nil, refuse(name, "不能解析", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, refuse(name, "含有多余内容", nil)
	}
	if st.Days == nil {
		st.Days = []Day{}
	}
	return &st, nil
}

// refuse is the error for a file that is not read. The file is then left as it is.
func refuse(name, why string, err error) error {
	if err != nil {
		return fmt.Errorf("用量文件 %s %s，已拒绝读取，且不会覆盖它：%w", name, why, err)
	}
	return fmt.Errorf("用量文件 %s %s，已拒绝读取，且不会覆盖它", name, why)
}

// read returns the stored bytes; ok is false when there is no stored state yet.
func (s *Store) read() (raw []byte, ok bool, err error) {
	if s.dir == "" {
		return s.mem, s.mem != nil, nil
	}
	raw, err = ReadFileBounded(s.path(), maxUsageBytes)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case errors.Is(err, ErrFileTooLarge):
		return nil, false, refuse(s.name(), "超过大小限制", nil)
	case errors.Is(err, ErrNotRegularFile):
		return nil, false, refuse(s.name(), "不是普通文件", nil)
	case err != nil:
		return nil, false, fmt.Errorf("无法读取用量文件 %s：%w", s.name(), err)
	}
	return raw, true, nil
}

// writeAtomic writes data to a temporary file beside path, syncs it and renames it over path. The file is created
// with mode 0600.
func writeAtomic(path string, data []byte) error {
	if info, err := os.Lstat(path); err == nil && info.IsDir() {
		return fmt.Errorf("无法写入用量文件 %s：路径是一个目录", fileName)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("无法创建用量目录：%w", WithoutPath(err))
	}
	if err := pluginkit.WriteFileAtomic(path, data, 0o600); err != nil {
		return fmt.Errorf("无法写入用量文件 %s：%w", fileName, WithoutPath(err))
	}
	return nil
}

// openLockFile opens the lock file read-write, creating it with mode 0600, only when it is a regular file and not
// a symlink or FIFO.
func openLockFile(path string) (*os.File, error) {
	var lastErr error
	for range 8 {
		info, err := os.Lstat(path)
		existed := err == nil
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, WithoutPath(err)
		}
		if existed && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
			return nil, ErrNotRegularFile
		}
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|openNoFollowFlag|openNonBlockFlag, 0o600)
		if err != nil {
			return nil, WithoutPath(err)
		}
		opened, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, WithoutPath(err)
		}
		if !opened.Mode().IsRegular() {
			_ = f.Close()
			return nil, ErrNotRegularFile
		}
		if !existed {
			info, err = os.Lstat(path)
			if err != nil {
				_ = f.Close()
				return nil, WithoutPath(err)
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !os.SameFile(info, opened) {
				_ = f.Close()
				return nil, ErrNotRegularFile
			}
			return f, nil
		}
		if os.SameFile(info, opened) {
			return f, nil
		}
		_ = f.Close()
		lastErr = ErrNotRegularFile
	}
	return nil, lastErr
}

// LockDir serializes usage and budget writers across processes. The lock file stays in place
// when either data file is replaced. In-memory stores have no shared directory to lock.
func LockDir(dir string) (func(), error) {
	if dir == "" {
		return func() {}, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("无法创建数据目录：%w", WithoutPath(err))
	}
	f, err := openLockFile(filepath.Join(dir, lockName))
	if err != nil {
		return nil, fmt.Errorf("无法打开数据锁：%w", err)
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("无法锁定数据目录：%w", err)
	}
	return func() {
		_ = unlockFile(f)
		_ = f.Close()
	}, nil
}

func (s *Store) path() string { return filepath.Join(s.dir, fileName) }

// name identifies the state in error messages without exposing the host directory.
func (s *Store) name() string {
	if s.dir == "" {
		return "（内存中的用量）"
	}
	return fileName
}

// --- the data directory the assistant's server finds ---

const (
	envData  = "PERSONA_TOKEN_USAGE_DATA"
	dataSub  = "data"
	locName  = "data-dir"
	zoneFile = "zone"
	appDir   = "persona-token-usage"
	noConfig = "找不到用户配置目录，请用 --data 指定数据目录"
)

// Locator is the file that records the data directory of the hub-run extension, so that `token-usage mcp` finds the
// same records. It is a variable so that tests never touch the real configuration directory.
var Locator = func() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, appDir, locName)
}

// Resolve returns the data directory: the flag, then PERSONA_TOKEN_USAGE_DATA, then the directory recorded in the
// locator file when it exists, then <UserConfigDir>/persona-token-usage/data.
func Resolve(flag string) (string, error) {
	if flag != "" {
		return flag, nil
	}
	if env := os.Getenv(envData); env != "" {
		return env, nil
	}
	loc := Locator()
	if loc == "" {
		return "", errors.New(noConfig)
	}
	raw, err := ReadFileBounded(loc, maxMetaBytes)
	if err == nil {
		if dir := strings.TrimSpace(string(raw)); dir != "" {
			if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
				return dir, nil
			}
		}
	} else if errors.Is(err, ErrNotRegularFile) {
		return "", fmt.Errorf("数据目录记录 %s 不是普通文件，已拒绝读取", locName)
	}
	return filepath.Join(filepath.Dir(loc), dataSub), nil
}

// Remember writes the data directory to the locator file atomically. It is best effort: failures are ignored.
func Remember(dir string) {
	loc := Locator()
	if dir == "" || loc == "" || int64(len(dir))+1 > maxMetaBytes {
		return
	}
	if err := os.MkdirAll(filepath.Dir(loc), 0o700); err != nil {
		return
	}
	_ = pluginkit.WriteFileAtomic(loc, []byte(dir+"\n"), 0o600)
}

// RememberZone writes the IANA name of the hub's time zone to the zone file in dir atomically, so that
// `token-usage mcp` counts days the same way as the hub-run extension. It is best effort: failures are ignored.
func RememberZone(dir, name string) {
	if dir == "" || name == "" || int64(len(name))+1 > maxMetaBytes {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	_ = pluginkit.WriteFileAtomic(filepath.Join(dir, zoneFile), []byte(name+"\n"), 0o600)
}

// Zone reads the hub's time zone from the zone file in dir. Without a readable record it is the local zone.
func Zone(dir string) *time.Location {
	loc, _ := ZoneChecked(dir)
	return loc
}

// ZoneChecked is like Zone but reports a zone record that exists as a non-regular file instead of silently
// falling back to the local zone.
func ZoneChecked(dir string) (*time.Location, error) {
	raw, err := ReadFileBounded(filepath.Join(dir, zoneFile), maxMetaBytes)
	if errors.Is(err, ErrNotRegularFile) {
		return time.Local, fmt.Errorf("时区记录 %s 不是普通文件，已拒绝读取", zoneFile)
	}
	if err != nil {
		return time.Local, nil
	}
	name := strings.TrimSpace(string(raw))
	if name == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.Local, nil
	}
	return loc, nil
}
