package localclock

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// scanResolve finds every instant whose local wall clock equals day/clock by
// trying every whole-second offset a zone can have in the window.
func scanResolve(t *testing.T, day, clock, name string) (time.Time, Problem) {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(name, err)
	}
	wall, err := time.Parse("2006-01-02 15:04", day+" "+clock[:5])
	if err != nil || wall.Year() < 1 {
		return time.Time{}, BadDate
	}
	var candidates []time.Time
	for off := -17 * 3600; off <= 17*3600; off++ {
		cand := wall.Add(-time.Duration(off) * time.Second)
		local := cand.In(loc)
		if local.Second() != 0 || local.Nanosecond() != 0 || local.Format("2006-01-02 15:04") != day+" "+clock[:5] {
			continue
		}
		if len(clock) > 5 && local.Format("-07:00") != clock[5:] {
			continue
		}
		if !slices.ContainsFunc(candidates, func(x time.Time) bool { return x.Equal(cand) }) {
			candidates = append(candidates, cand)
		}
	}
	switch {
	case len(candidates) == 0 && len(clock) > 5:
		return time.Time{}, BadOffset
	case len(candidates) == 0:
		return time.Time{}, MissingClock
	case len(candidates) > 1:
		return time.Time{}, AmbiguousClock
	default:
		return candidates[0], ""
	}
}

func TestResolveMatchesIndependentSecondScan(t *testing.T) {
	curated := [][3]string{
		{"2026-03-08", "02:15", "America/New_York"},
		{"2026-03-08", "03:15", "America/New_York"},
		{"2026-11-01", "01:15", "America/New_York"},
		{"2026-11-01", "01:15-04:00", "America/New_York"},
		{"2026-11-01", "01:15-05:00", "America/New_York"},
		{"2026-11-01", "01:15-03:00", "America/New_York"},
		{"2026-04-05", "01:50", "Australia/Lord_Howe"},
		{"2026-10-04", "02:15", "Australia/Lord_Howe"},
		{"2011-12-30", "09:30", "Pacific/Apia"},
		{"2011-12-31", "09:30", "Pacific/Apia"},
		{"2026-03-08", "10:45", "Asia/Kathmandu"},
		{"1970-01-01", "10:00", "Africa/Monrovia"},
		{"1900-01-01", "10:00", "Europe/Paris"},
		{"2026-03-29", "02:30", "Europe/Paris"},
		{"2026-10-25", "02:30", "Europe/Paris"},
		{"2018-11-04", "00:30", "America/Sao_Paulo"},
		{"2026-03-29", "00:30", "Asia/Beirut"},
		{"2026-03-29", "01:00", "Antarctica/Troll"},
		{"2026-10-25", "02:00", "Antarctica/Troll"},
		{"2026-03-08", "09:00", "Etc/GMT+5"},
		{"2026-03-08", "09:00", "UTC"},
		{"0001-01-01", "00:00", "UTC"},
		{"9999-12-31", "23:59", "Pacific/Kiritimati"},
	}
	zones := []string{"UTC", "America/New_York", "Europe/Paris", "Asia/Tokyo", "Australia/Lord_Howe", "Asia/Kathmandu", "Pacific/Apia", "Africa/Monrovia", "America/Sao_Paulo"}
	dates := []string{"2026-03-08", "2026-03-29", "2026-04-05", "2026-10-04", "2026-10-25", "2026-11-01", "1970-01-01", "2026-06-15"}
	clocks := []string{"00:00", "00:30", "01:15", "01:45", "02:10", "02:30", "03:00", "09:00", "12:34", "23:59"}
	coverage := map[string]int{}
	cache := Cache{}
	check := func(day, clock, name string) {
		t.Helper()
		got, problem := cache.Resolve(day, clock, name)
		want, wantProblem := scanResolve(t, day, clock, name)
		if problem != wantProblem || (problem == "" && !got.Equal(want)) {
			t.Fatalf("%s %s %s: got (%v, %s), want (%v, %s)", day, clock, name, got, problem, want, wantProblem)
		}
		coverage[string(problem)]++
		if problem == "" && len(clock) > 5 {
			coverage["offset_resolved"]++
		}
	}
	for _, tc := range curated {
		check(tc[0], tc[1], tc[2])
	}
	for seed := uint64(0); seed < 12; seed++ {
		rng := rand.New(rand.NewPCG(7001, seed+1))
		for i := 0; i < 3; i++ {
			day := dates[rng.IntN(len(dates))]
			name := zones[rng.IntN(len(zones))]
			clock := clocks[rng.IntN(len(clocks))]
			if rng.IntN(3) == 0 {
				clock += []string{"-04:00", "-05:00", "+01:00", "+02:00", "+05:45", "+00:00"}[rng.IntN(6)]
			}
			check(day, clock, name)
		}
		coverage["seeds"]++
	}
	for _, key := range []string{"", "repeated_time", "skipped_time", "offset_mismatch", "offset_resolved", "seeds"} {
		if coverage[key] == 0 {
			t.Fatalf("vacuous coverage %q: %v", key, coverage)
		}
	}
	if coverage["seeds"] != 12 {
		t.Fatalf("seeds = %d", coverage["seeds"])
	}
	t.Logf("coverage %v", coverage)
}

func TestResolveRejectsMalformedAndUnportableInput(t *testing.T) {
	cache := Cache{}
	cases := []struct {
		day, clock, zone string
		want             Problem
	}{
		{"2026-03-08", "9:00", "UTC", BadClock},
		{"2026-03-08", "24:00", "UTC", BadClock},
		{"2026-03-08", "09:60", "UTC", BadClock},
		{"2026-02-30", "09:00", "UTC", BadDate},
		{"0000-01-01", "09:00", "UTC", BadDate},
		{"2026-03-08", "09:00", "", MissingZone},
		{"2026-03-08", "09:00", "Local", BadZone},
		{"2026-03-08", "09:00", "../../zoneinfo", BadZone},
		{"2026-03-08", "09:00", "Nowhere/Here", BadZone},
		{"2026-03-08", "09:00", "right/UTC", BadZone},
		{"2026-03-08", "09:00", "posix/UTC", BadZone},
	}
	for _, tc := range cases {
		if _, got := cache.Resolve(tc.day, tc.clock, tc.zone); got != tc.want {
			t.Fatalf("%+v: got %s want %s", tc, got, tc.want)
		}
	}
	if _, ok := Load("UTC"); !ok {
		t.Fatal("UTC")
	}
	if _, ok := Load("Local"); ok {
		t.Fatal("Local accepted")
	}
}
