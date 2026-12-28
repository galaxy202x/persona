package main

import (
	"errors"
	"math/rand"
	"testing"
	"time"
)

func TestTimezoneSpansMatchMinuteScan(t *testing.T) {
	zones := []string{
		"UTC", "Europe/London", "America/New_York", "America/Havana",
		"America/St_Johns", "Australia/Lord_Howe", "Australia/Sydney", "Asia/Kathmandu",
		"Pacific/Apia", "Pacific/Chatham", "America/Santiago", "Asia/Gaza",
		"Africa/Casablanca", "Europe/Dublin", "Antarctica/Troll", "Asia/Tehran",
	}
	dates := []string{
		"2026-03-08", "2025-11-02", "2028-03-12", "2028-11-05",
		"2028-12-29", "2028-12-30", "2028-12-31", "2029-01-01",
		"2038-01-18", "2038-01-19", "2038-01-20",
		"2040-03-25", "2040-10-28", "2040-12-29", "2040-12-30", "2040-12-31",
		"2041-01-01", "2044-12-31", "2048-12-31", "2011-12-30", "2009-11-01",
	}
	const seeds = 16
	pairs, observations := 0, 0
	for seed := 0; seed < seeds; seed++ {
		zone := zones[seed]
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(zone, err)
		}
		rng := rand.New(rand.NewSource(int64(seed + 1)))
		for _, index := range rng.Perm(len(dates)) {
			date := dates[index]
			pairs++
			day, ok := civil(date)
			if !ok {
				t.Fatal(date)
			}
			spans, err := dateSpans(day, loc)
			if err != nil {
				t.Fatal(seed, zone, date, err)
			}
			for stamp := day.Add(-30 * time.Hour); stamp.Before(day.Add(50 * time.Hour)); stamp = stamp.Add(time.Minute) {
				observations++
				inside := false
				for _, part := range spans {
					if stamp.Unix() >= part.start && stamp.Unix() < part.end {
						inside = true
						break
					}
				}
				if want := dayKey(stamp.In(loc)) == dayKey(day); inside != want {
					t.Fatal(seed, zone, date, stamp.UTC(), inside, want, spans)
				}
			}
			wall := day.Add(time.Duration(rng.Intn(1440)) * time.Minute)
			observations++
			checkWall(t, seed, loc, wall)
		}
	}
	missing, repeated := 0, 0
	for _, tc := range []struct {
		zone, wall string
		missing    bool
	}{
		{"America/New_York", "2028-03-12T02:30:00", true},
		{"America/New_York", "2028-11-05T01:30:00", false},
		{"America/Havana", "2026-03-08T00:15:00", true},
		{"America/Havana", "2025-11-02T00:15:00", false},
		{"Australia/Lord_Howe", "2028-10-01T02:15:00", true},
		{"Australia/Lord_Howe", "2028-04-02T01:45:00", false},
		{"Pacific/Apia", "2011-12-30T12:00:00", true},
	} {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(tc.zone, err)
		}
		wall, err := time.Parse("2006-01-02T15:04:05", tc.wall)
		if err != nil {
			t.Fatal(tc.wall, err)
		}
		observations++
		count := checkWall(t, 0, loc, wall)
		if tc.missing {
			if count != 0 {
				t.Fatalf("%s %s: found %d instants, want missing", tc.zone, tc.wall, count)
			}
			missing++
		} else {
			if count < 2 {
				t.Fatalf("%s %s: found %d instants, want repeated", tc.zone, tc.wall, count)
			}
			repeated++
		}
	}
	if missing == 0 || repeated == 0 {
		t.Fatalf("missing=%d repeated=%d", missing, repeated)
	}
	if pairs != seeds*len(dates) || observations < pairs*4800 {
		t.Fatalf("pairs=%d observations=%d", pairs, observations)
	}
}

// checkWall compares resolveWall with an independent minute scan and
// returns the number of matching instants the scan found.
func checkWall(t *testing.T, seed int, loc *time.Location, wall time.Time) int {
	t.Helper()
	got, gotErr := resolveWall(wall, loc)
	var found []time.Time
	for at := wall.Add(-26 * time.Hour); at.Before(wall.Add(26 * time.Hour)); at = at.Add(time.Minute) {
		local := at.In(loc)
		if local.Year() == wall.Year() && local.Month() == wall.Month() && local.Day() == wall.Day() &&
			local.Hour() == wall.Hour() && local.Minute() == wall.Minute() && local.Second() == 0 {
			found = append(found, at.UTC())
		}
	}
	switch len(found) {
	case 0:
		if !errors.Is(gotErr, errBusyClock) {
			t.Fatal("resolved missing wall time", seed, loc, wall, got, gotErr)
		}
	case 1:
		if gotErr != nil || !got.Equal(found[0]) {
			t.Fatal("wall resolution differs", seed, loc, wall, got, gotErr, found)
		}
	default:
		if !errors.Is(gotErr, errBusyClock) {
			t.Fatal("resolved repeated wall time", seed, loc, wall, got, gotErr, found)
		}
	}
	return len(found)
}
