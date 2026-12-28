package store

import (
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreRefusesOversizedSaveAndKeepsExistingFile(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	small := bkt(day("2026-11-13", 9, 0), "alpha", "cli", 10, 2)
	if _, err := s.Merge("m1", []Bucket{small}, loc); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	huge := strings.Repeat("a", int(maxUsageBytes)+1024)
	_, err = s.Merge("m1", []Bucket{{Minute: day("2026-11-13", 10, 0), Model: huge, Input: 1, Requests: 1}}, loc)
	if err == nil {
		t.Fatal("oversized usage save succeeded")
	}
	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("oversized save error = %v, want ErrFileTooLarge", err)
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("oversized save error leaked host path: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("failed oversized save changed the existing usage file")
	}
	var count int
	if err := Open(dir).View(func(st *State) error {
		for _, d := range st.Days {
			count += len(d.Buckets)
		}
		return nil
	}); err != nil {
		t.Fatalf("usage file unreadable after rejected save: %v", err)
	}
	if count != 1 {
		t.Fatalf("stored %d buckets after rejected save, want 1", count)
	}
}

func TestRememberSkipsOversizedMetadataRecords(t *testing.T) {
	base := t.TempDir()
	locPath := filepath.Join(base, "config", locName)
	old := Locator
	Locator = func() string { return locPath }
	t.Cleanup(func() { Locator = old })

	Remember(strings.Repeat("d", int(maxMetaBytes)))
	if _, err := os.Stat(locPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Remember wrote an oversized locator record: %v", err)
	}
	data := t.TempDir()
	RememberZone(data, strings.Repeat("z", int(maxMetaBytes)))
	if _, err := os.Stat(filepath.Join(data, zoneFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("RememberZone wrote an oversized zone record: %v", err)
	}
}

func TestZoneEmptyRecordFallsBackToLocal(t *testing.T) {
	old := time.Local
	local := time.FixedZone("TEST-LOCAL", 9*3600)
	time.Local = local
	t.Cleanup(func() { time.Local = old })

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, zoneFile), []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Zone(dir); got != local {
		t.Fatalf("Zone(blank record) = %v, want local %v", got, local)
	}
	if got := Zone(t.TempDir()); got != local {
		t.Fatalf("Zone(missing record) = %v, want local %v", got, local)
	}
}

func TestMergeStoresBucketWhoseTokensOverflowTotal(t *testing.T) {
	s := Open("")
	m := day("2026-11-13", 9, 0)
	b := Bucket{
		Minute: m, Model: "alpha", Launcher: "cli",
		Input: math.MaxInt64, CacheWrite: 1, CacheRead: 1, Output: math.MaxInt64,
	}
	n, err := s.Merge("m1", []Bucket{b}, loc)
	if err != nil || n != 1 {
		t.Fatalf("overflowing bucket merge changed=%d err=%v, want 1", n, err)
	}
	if err := s.View(func(st *State) error {
		if len(st.Days) != 1 || len(st.Days[0].Buckets) != 1 || st.Days[0].Buckets[0] != b {
			t.Fatalf("stored %+v, want overflowing bucket %+v", st.Days, b)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	n, err = s.Merge("m1", []Bucket{{Minute: m, Model: "alpha", Launcher: "cli"}}, loc)
	if err != nil || n != 1 {
		t.Fatalf("zero correction changed=%d err=%v, want 1", n, err)
	}
	if err := s.View(func(st *State) error {
		if len(st.Days) != 0 {
			t.Fatalf("zero correction left %+v", st.Days)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRollupSaturatesTokenAndRequestOverflow(t *testing.T) {
	s := Open("")
	old := day("2026-11-05", 9, 0)
	recent := day("2026-11-14", 9, 0)
	if _, err := s.Merge("m1", []Bucket{
		{Minute: old, Model: "alpha", Input: math.MaxInt64, Requests: math.MaxInt},
		{Minute: old + 60, Model: "alpha", Input: 10, Requests: 1},
		{Minute: recent, Model: "alpha", Input: 1, Requests: 1},
	}, loc); err != nil {
		t.Fatal(err)
	}
	if err := s.View(func(st *State) error {
		for _, d := range st.Days {
			if d.Date != "2026-11-05" {
				continue
			}
			if !d.Hourly || len(d.Buckets) != 1 {
				t.Fatalf("old day = %+v, want one hourly bucket", d)
			}
			b := d.Buckets[0]
			if b.Input != math.MaxInt64 || b.Requests != math.MaxInt {
				t.Fatalf("rolled up overflow = %+v, want MaxInt64 tokens and MaxInt requests", b)
			}
			return nil
		}
		t.Fatal("old day was not kept")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBucketTotalSaturatesOverflow(t *testing.T) {
	if got := (Bucket{Input: math.MaxInt64, Output: 1}).Total(); got != math.MaxInt64 {
		t.Fatalf("Bucket.Total() = %d, want MaxInt64", got)
	}
	if got := (Bucket{Input: math.MinInt64, Output: -1}).Total(); got != math.MinInt64 {
		t.Fatalf("Bucket.Total() min = %d, want MinInt64", got)
	}
}

func TestWriteAndLockErrorsDoNotExposeHostPaths(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, fileName)
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(target, []byte("{}")); err == nil {
		t.Fatal("writeAtomic accepted a directory path")
	} else if !strings.Contains(err.Error(), "目录") || strings.Contains(err.Error(), dir) {
		t.Fatalf("writeAtomic directory error = %v", err)
	}
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if unlock, err := LockDir(filepath.Join(blocker, "data")); err == nil {
		unlock()
		t.Fatal("LockDir succeeded under a file parent")
	} else if strings.Contains(err.Error(), blocker) || strings.Contains(err.Error(), dir) {
		t.Fatalf("LockDir error leaked host path: %v", err)
	}

	formatDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(formatDir, fileName), []byte(`{"format":99,"days":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Open(formatDir).View(func(*State) error { return nil }); err == nil {
		t.Fatal("View accepted unsupported format")
	} else if strings.Contains(err.Error(), formatDir) {
		t.Fatalf("format error leaked host path: %v", err)
	}
	dirFileDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dirFileDir, fileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Open(dirFileDir).View(func(*State) error { return nil }); err == nil {
		t.Fatal("View accepted directory usage file")
	} else if !strings.Contains(err.Error(), "不是普通文件") || strings.Contains(err.Error(), dirFileDir) {
		t.Fatalf("directory usage file error = %v", err)
	}
}

func TestReadFileBoundedAcceptsMaxInt64Limit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(path, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := ReadFileBounded(path, math.MaxInt64)
	if err != nil || string(raw) != "12345" {
		t.Fatalf("ReadFileBounded(MaxInt64) = %q, %v; want 12345", raw, err)
	}
}
