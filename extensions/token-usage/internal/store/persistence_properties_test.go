package store

import (
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"
)

func TestFileStoreMergeReloadProperties(t *testing.T) {
	const numSeeds = 16
	zones := []*time.Location{
		time.UTC,
		time.FixedZone("UTC-8", -8*3600),
		time.FixedZone("UTC+8", 8*3600),
		time.FixedZone("UTC+05:30", 5*3600+30*60),
	}
	var hitMerge, hitUpdate, hitUnchanged, hitShift, hitZeroDelete, hitReload, hitReadable, hitRollup int
	base := time.Date(2026, time.November, 13, 22, 0, 0, 0, time.UTC).Unix()

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*37+11))
		dir := t.TempDir()
		z1 := zones[rng.IntN(len(zones))]
		oracle := map[key]Bucket{}
		var order []key
		expectedDate := map[key]string{}
		var batch []Bucket
		for i := 0; i < 8; i++ {
			b := Bucket{
				Minute:     base + int64(i)*300 + int64(rng.IntN(4))*60,
				Model:      []string{"alpha", "beta"}[rng.IntN(2)],
				Launcher:   []string{"", "cli"}[rng.IntN(2)],
				Input:      int64(1 + rng.IntN(100)),
				Output:     int64(rng.IntN(50)),
				CacheWrite: int64(rng.IntN(20)),
				CacheRead:  int64(rng.IntN(30)),
				Requests:   1 + rng.IntN(2),
			}
			batch = append(batch, b)
			k := keyOf(b)
			if _, exists := oracle[k]; !exists {
				order = append(order, k)
			}
			oracle[k] = b
		}
		for k := range oracle {
			expectedDate[k] = time.Unix(k.minute, 0).In(z1).Format(dayLayout)
		}
		s := Open(dir)
		if n, err := s.Merge("m1", batch, z1); err != nil || n != len(oracle) {
			t.Fatalf("seed=%d initial merge changed=%d err=%v, want %d", seed, n, err, len(oracle))
		}
		hitMerge++

		updated := oracle[order[0]]
		updated.Input += 7
		if _, err := s.Merge("m1", []Bucket{updated}, z1); err != nil {
			t.Fatalf("seed=%d update merge: %v", seed, err)
		}
		oracle[order[0]] = updated
		hitUpdate++

		if n, err := s.Merge("m1", []Bucket{updated}, z1); err != nil || n != 0 {
			t.Fatalf("seed=%d unchanged merge changed=%d err=%v, want 0", seed, n, err)
		}
		hitUnchanged++

		z2 := zones[0]
		moved := 0
		for _, cand := range zones {
			m := 0
			for k := range oracle {
				if time.Unix(k.minute, 0).In(cand).Format(dayLayout) != expectedDate[k] {
					m++
				}
			}
			if m > 0 {
				z2, moved = cand, m
				break
			}
		}
		if moved == 0 {
			t.Fatalf("seed=%d no candidate zone moves any bucket date", seed)
		}
		shifted := make([]Bucket, 0, len(oracle))
		for _, k := range order {
			if b, ok := oracle[k]; ok {
				shifted = append(shifted, b)
			}
		}
		if _, err := s.Merge("m1", shifted, z2); err != nil {
			t.Fatalf("seed=%d timezone shift merge: %v", seed, err)
		}
		for k := range oracle {
			expectedDate[k] = time.Unix(k.minute, 0).In(z2).Format(dayLayout)
		}
		hitShift++

		victim := oracle[order[1]]
		delete(oracle, order[1])
		delete(expectedDate, order[1])
		if n, err := s.Merge("m1", []Bucket{{Minute: victim.Minute, Model: victim.Model, Launcher: victim.Launcher}}, z2); err != nil || n != 1 {
			t.Fatalf("seed=%d zero delete changed=%d err=%v, want 1", seed, n, err)
		}
		hitZeroDelete++

		flat := map[key]Bucket{}
		storedBuckets := 0
		var dupKey key
		hasDup := false
		wrongDate := ""
		if err := Open(dir).View(func(st *State) error {
			for _, d := range st.Days {
				for _, b := range d.Buckets {
					k := keyOf(b)
					if want := expectedDate[k]; d.Date != want {
						wrongDate = d.Date + " != " + want
					}
					if _, dup := flat[k]; dup {
						dupKey, hasDup = k, true
						continue
					}
					flat[k] = b
					storedBuckets++
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("seed=%d reload view: %v", seed, err)
		}
		hitReload++
		if hasDup {
			t.Fatalf("seed=%d duplicate bucket %+v after timezone shift", seed, dupKey)
		}
		if wrongDate != "" {
			t.Fatalf("seed=%d bucket stored on wrong date %s", seed, wrongDate)
		}
		if len(flat) != len(oracle) || storedBuckets != len(oracle) {
			t.Fatalf("seed=%d reloaded %d buckets in %d keys, want %d", seed, storedBuckets, len(flat), len(oracle))
		}
		for k, want := range oracle {
			if flat[k] != want {
				t.Fatalf("seed=%d bucket %+v = %+v, want %+v", seed, k, flat[k], want)
			}
		}

		raw, err := ReadFileBounded(filepath.Join(dir, fileName), maxUsageBytes)
		if err != nil || int64(len(raw)) > maxUsageBytes {
			t.Fatalf("seed=%d saved file unreadable: len=%d err=%v", seed, len(raw), err)
		}
		hitReadable++

		var wantTotal int64
		for _, b := range oracle {
			wantTotal += b.Total()
		}
		later := Bucket{Minute: base + 12*24*3600, Model: "gamma", Input: 77, Requests: 1}
		wantTotal += later.Total()
		if _, err := s.Merge("m1", []Bucket{later}, z2); err != nil {
			t.Fatalf("seed=%d rollup trigger merge: %v", seed, err)
		}
		var gotTotal int64
		hourlyDays := 0
		if err := Open(dir).View(func(st *State) error {
			for _, d := range st.Days {
				if d.Hourly {
					hourlyDays++
				}
				for _, b := range d.Buckets {
					gotTotal += b.Total()
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("seed=%d post-rollup view: %v", seed, err)
		}
		if gotTotal != wantTotal || hourlyDays == 0 {
			t.Fatalf("seed=%d post-rollup total=%d want %d hourlyDays=%d", seed, gotTotal, wantTotal, hourlyDays)
		}
		hitRollup++
	}

	if hitMerge < numSeeds || hitUpdate < numSeeds || hitUnchanged < numSeeds || hitShift < numSeeds ||
		hitZeroDelete < numSeeds || hitReload < numSeeds || hitReadable < numSeeds || hitRollup < numSeeds {
		t.Fatalf("insufficient file store property coverage: merge=%d update=%d unchanged=%d shift=%d zeroDelete=%d reload=%d readable=%d rollup=%d",
			hitMerge, hitUpdate, hitUnchanged, hitShift, hitZeroDelete, hitReload, hitReadable, hitRollup)
	}
}
