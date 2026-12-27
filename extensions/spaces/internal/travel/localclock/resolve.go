// Package localclock resolves named wall clocks for itinerary editing and calendar import.
package localclock

import (
	"regexp"
	"strings"
	"time"
	_ "time/tzdata"
)

// Keep machine-specific Local and zoneinfo paths out of a portable itinerary.
var zoneName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z0-9_+-]+)+$`)
var clockText = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]([+-]([01][0-9]|2[0-3]):[0-5][0-9])?$`)

func Load(name string) (*time.Location, bool) {
	if name == "UTC" {
		return time.UTC, true
	}
	if len(name) > 96 || !zoneName.MatchString(name) || strings.HasPrefix(name, "right/") || strings.HasPrefix(name, "posix/") {
		return nil, false
	}
	loc, err := time.LoadLocation(name)
	return loc, err == nil
}

// A request can contain many stops in the same city. Cache only within the
// current read so arbitrary owner input cannot grow a process-wide cache.
type Cache map[string]*time.Location

// Resolve checks the wall time against every zone interval that could
// contain it. time.Date alone normalizes missing minutes or picks a side of a
// repeated hour. Offset suffixes disambiguate a fold and must match the zone.
func (z Cache) Resolve(day, clock, name string) (time.Time, Problem) {
	if !clockText.MatchString(clock) {
		return time.Time{}, BadClock
	}
	wall, err := time.Parse("2006-01-02 15:04", day+" "+clock[:5])
	if err != nil || wall.Year() < 1 {
		return time.Time{}, BadDate
	}
	if name == "" {
		return time.Time{}, MissingZone
	}
	loc, seen := z[name]
	if !seen {
		loc, _ = Load(name)
		z[name] = loc
	}
	if loc == nil {
		return time.Time{}, BadZone
	}

	found := false
	var selected time.Time
	// Every IANA UTC offset is strictly inside this window, including
	// historical changes across the date line and half-hour transitions.
	until := wall.Add(26 * time.Hour)
	for cursor := wall.Add(-26 * time.Hour).In(loc); !cursor.After(until); {
		_, seconds := cursor.Zone()
		candidate := wall.Add(-time.Duration(seconds) * time.Second).In(loc)
		_, actual := candidate.Zone()
		if seconds == actual && (len(clock) == 5 || candidate.Format("-07:00") == clock[5:]) {
			if found && !selected.Equal(candidate) {
				return time.Time{}, AmbiguousClock
			}
			selected, found = candidate, true
		}
		_, next := cursor.ZoneBounds()
		if next.IsZero() || !next.After(cursor) {
			break
		}
		cursor = next
	}
	if !found {
		if len(clock) > 5 {
			return time.Time{}, BadOffset
		}
		return time.Time{}, MissingClock
	}
	if selected.UTC().Year() < 1 || selected.UTC().Year() > 9999 {
		return time.Time{}, BadDate
	}
	return selected, ""
}

type Problem string

const (
	BadClock       Problem = "invalid_clock"
	BadDate        Problem = "invalid_date"
	MissingZone    Problem = "missing_zone"
	BadZone        Problem = "invalid_zone"
	AmbiguousClock Problem = "repeated_time"
	MissingClock   Problem = "skipped_time"
	BadOffset      Problem = "offset_mismatch"
)
