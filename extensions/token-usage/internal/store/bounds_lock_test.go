package store

import (
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeTruncatedFile(t *testing.T, path string, size int64) {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cerr := fh.Close(); cerr != nil {
			t.Errorf("close %s: %v", path, cerr)
		}
	}()
	if err := fh.Truncate(size); err != nil {
		t.Fatal(err)
	}
}

func TestStoreRefusesOversizedUsageFileAndBoundsMetadataReads(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	usagePath := filepath.Join(dir, fileName)
	writeTruncatedFile(t, usagePath, (64<<20)+1)
	err := s.View(func(*State) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "超过大小限制") {
		t.Fatalf("expected oversized usage file rejection, got err=%v", err)
	}
	if info, err := os.Stat(usagePath); err != nil || info.Size() != (64<<20)+1 {
		t.Fatalf("oversized usage file was altered: info=%v err=%v", info, err)
	}

	// Exact ReadFileBounded boundary: size == limit succeeds, size == limit+1 returns ErrFileTooLarge.
	exactPath := filepath.Join(dir, "exact")
	if err := os.WriteFile(exactPath, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if raw, err := ReadFileBounded(exactPath, 5); err != nil || string(raw) != "12345" {
		t.Fatalf("ReadFileBounded exact limit = (%q, %v), want (12345, nil)", raw, err)
	}
	if _, err := ReadFileBounded(exactPath, 4); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("ReadFileBounded over limit = %v, want ErrFileTooLarge", err)
	}
	if _, err := ReadFileBounded(exactPath, -1); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("ReadFileBounded negative limit = %v, want ErrFileTooLarge", err)
	}

	// Oversized zone file falls back cleanly to time.Local without reading unbounded bytes.
	zoneDir := t.TempDir()
	writeTruncatedFile(t, filepath.Join(zoneDir, zoneFile), (64<<10)+1)
	if got := Zone(zoneDir); got != time.Local {
		t.Fatalf("Zone(oversized) = %v, want time.Local", got)
	}

	// Oversized locator file falls back cleanly to default data subdir under locator dir.
	locBase := t.TempDir()
	locPath := filepath.Join(locBase, locName)
	writeTruncatedFile(t, locPath, (64<<10)+1)
	oldLocator := Locator
	Locator = func() string { return locPath }
	t.Cleanup(func() { Locator = oldLocator })
	t.Setenv(envData, "")
	gotDir, err := Resolve("")
	if err != nil {
		t.Fatalf("Resolve(oversized locator): %v", err)
	}
	wantDir := filepath.Join(locBase, dataSub)
	if gotDir != wantDir {
		t.Fatalf("Resolve(oversized locator) = %q, want %q", gotDir, wantDir)
	}
}

func TestStoreConcurrentMergeViewAndLockDir(t *testing.T) {
	dir := t.TempDir()
	base := day("2026-11-13", 9, 0)

	start := make(chan struct{})
	var wg sync.WaitGroup
	const writers = 6
	const perWriter = 15
	for w := 0; w < writers; w++ {
		w := w
		wg.Go(func() {
			<-start
			st := Open(dir)
			machine := "m-" + string(rune('a'+w))
			for j := 0; j < perWriter; j++ {
				if _, err := st.Merge(machine, []Bucket{
					bkt(base+int64(j)*60, "alpha", "cli", int64(10+j), 1),
				}, loc); err != nil {
					t.Errorf("writer %d merge %d: %v", w, j, err)
				}
			}
		})
	}
	for r := 0; r < 3; r++ {
		wg.Go(func() {
			<-start
			st := Open(dir)
			for j := 0; j < perWriter; j++ {
				if err := st.View(func(state *State) error {
					if state == nil {
						t.Error("nil state")
					}
					return nil
				}); err != nil {
					t.Errorf("reader view %d: %v", j, err)
				}
			}
		})
	}
	close(start)
	wg.Wait()

	var machines int
	var total int64
	if err := Open(dir).View(func(st *State) error {
		for _, d := range st.Days {
			machines++
			for _, b := range d.Buckets {
				total += b.Total()
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wantTotal := int64(writers * 270)
	if machines != writers || total != wantTotal {
		t.Fatalf("concurrent merge result: machines=%d total=%d, want machines=%d total=%d",
			machines, total, writers, wantTotal)
	}
}

func TestStoreMergeDeduplicationAndRollupProperties(t *testing.T) {
	const numSeeds = 16
	zones := []*time.Location{
		time.UTC,
		time.FixedZone("UTC-8", -8*3600),
		time.FixedZone("UTC+8", 8*3600),
		time.FixedZone("UTC+05:30", 5*3600+30*60),
	}
	var hitShiftMove, hitZeroDelete, hitRollup, hitIdempotent int

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*19+3))
		s := Open("")
		oracle := map[key]Bucket{}
		z1 := zones[rng.IntN(len(zones))]
		z2 := zones[(rng.IntN(len(zones)-1)+1)%len(zones)]
		if z1 == z2 {
			z2 = zones[0]
		}
		base := time.Date(2026, time.November, 13, 22, 0, 0, 0, time.UTC).Unix()

		var batch []Bucket
		for i := 0; i < 20; i++ {
			minute := base + int64(rng.IntN(6))*3600 + int64(rng.IntN(4))*60
			model := []string{"alpha", "beta"}[rng.IntN(2)]
			launcher := []string{"", "cli"}[rng.IntN(2)]
			b := Bucket{
				Minute:     minute,
				Model:      model,
				Launcher:   launcher,
				Input:      int64(1 + rng.IntN(500)),
				Output:     int64(rng.IntN(200)),
				CacheRead:  int64(rng.IntN(300)),
				CacheWrite: int64(rng.IntN(100)),
				Requests:   1 + rng.IntN(3),
			}
			batch = append(batch, b)
			oracle[keyOf(b)] = b
		}
		if _, err := s.Merge("m1", batch, z1); err != nil {
			t.Fatalf("seed=%d merge z1: %v", seed, err)
		}

		var shifted []Bucket
		for _, b := range oracle {
			shifted = append(shifted, b)
		}
		n, err := s.Merge("m1", shifted, z2)
		if err != nil {
			t.Fatalf("seed=%d merge z2: %v", seed, err)
		}
		if n > 0 {
			hitShiftMove++
		}
		if n2, err := s.Merge("m1", shifted, z2); err != nil || n2 != 0 {
			t.Fatalf("seed=%d idempotent re-merge: changed=%d err=%v", seed, n2, err)
		}
		hitIdempotent++

		var victim key
		for k := range oracle {
			victim = k
			break
		}
		delete(oracle, victim)
		if n, err := s.Merge("m1", []Bucket{{Minute: victim.minute, Model: victim.model, Launcher: victim.launcher}}, z2); err != nil || n != 1 {
			t.Fatalf("seed=%d zero delete: changed=%d err=%v", seed, n, err)
		}
		hitZeroDelete++

		var wantTotal int64
		for _, b := range oracle {
			wantTotal += b.Total()
		}
		checkTotal := func(stage string) {
			var gotTotal int64
			if err := s.View(func(st *State) error {
				for _, d := range st.Days {
					for _, b := range d.Buckets {
						gotTotal += b.Total()
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("seed=%d %s View: %v", seed, stage, err)
			}
			if gotTotal != wantTotal {
				t.Fatalf("seed=%d %s total=%d, want %d", seed, stage, gotTotal, wantTotal)
			}
		}
		checkTotal("post-delete")

		later := Bucket{Minute: base + 12*24*3600, Model: "gamma", Input: 77, Requests: 1}
		wantTotal += later.Total()
		if _, err := s.Merge("m1", []Bucket{later}, z2); err != nil {
			t.Fatalf("seed=%d rollup trigger merge: %v", seed, err)
		}
		var hourlyCount int
		if err := s.View(func(st *State) error {
			for _, d := range st.Days {
				if d.Hourly {
					hourlyCount++
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		checkTotal("post-rollup")
		if hourlyCount > 0 {
			hitRollup++
		}
	}

	if hitShiftMove < numSeeds/2 || hitZeroDelete < numSeeds || hitRollup < numSeeds || hitIdempotent < numSeeds {
		t.Fatalf("insufficient store property coverage: shiftMove=%d zeroDelete=%d rollup=%d idempotent=%d",
			hitShiftMove, hitZeroDelete, hitRollup, hitIdempotent)
	}
}
