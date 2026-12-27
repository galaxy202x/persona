package ical

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/localclock"
)

type locations = localclock.Cache

const (
	dateLayout     = "20060102"
	dateTimeLayout = "20060102T150405"
)

// End is exclusive, including for all-day events. Zone names are retained
// separately because a fixed offset is insufficient when moving a trip.
type Period struct {
	Start, End         time.Time
	StartZone, EndZone string
	AllDay             bool
}

func validStamp(s string) bool {
	at, err := time.Parse(dateTimeLayout+"Z", s)
	return err == nil && at.Year() > 0 && at.Format(dateTimeLayout+"Z") == s
}

func resolve(locs locations, day, clock, name string) (time.Time, Issue) {
	at, problem := locs.Resolve(day, clock, name)
	switch problem {
	case "":
		return at, ""
	case localclock.BadZone:
		return time.Time{}, InvalidZone
	case localclock.MissingZone:
		return time.Time{}, NeedsZone
	case localclock.AmbiguousClock:
		return time.Time{}, AmbiguousTime
	case localclock.MissingClock:
		return time.Time{}, NonexistentTime
	default:
		return time.Time{}, InvalidDates
	}
}

type point struct {
	at   time.Time
	name string
	day  bool
}

func parsePoint(p property, floating string, locs locations) (point, Issue) {
	kind := strings.ToUpper(p.params["VALUE"])
	name := p.params["TZID"]
	if kind == "DATE" {
		d, err := time.Parse(dateLayout, p.value)
		if err != nil || d.Year() < 1 || name != "" {
			return point{}, InvalidDates
		}
		return point{at: d, day: true}, ""
	}
	if kind != "" && kind != "DATE-TIME" {
		return point{}, InvalidDates
	}
	raw, utc := strings.CutSuffix(p.value, "Z")
	d, err := time.Parse(dateTimeLayout, raw)
	if err != nil || d.Year() < 1 || d.Format(dateTimeLayout) != raw {
		return point{}, InvalidDates
	}
	if d.Second() != 0 {
		return point{}, InexactMinute
	}
	if utc {
		if name != "" {
			return point{}, InvalidZone
		}
		return point{at: d, name: "UTC"}, ""
	}
	if name == "" {
		name = floating
	}
	at, why := resolve(locs, d.Format(time.DateOnly), d.Format("15:04"), name)
	return point{at: at, name: name}, why
}

func readPeriod(fields map[string]property, floating string, locs locations) (Period, Issue) {
	start, issue := parsePoint(fields["DTSTART"], floating, locs)
	if issue != "" {
		return Period{}, issue
	}
	finish, hasEnd := fields["DTEND"]
	duration, hasDuration := fields["DURATION"]
	period := Period{Start: start.at, StartZone: start.name, AllDay: start.day}
	switch {
	case hasEnd && hasDuration:
		return Period{}, InvalidDuration
	case hasEnd:
		end, why := parsePoint(finish, floating, locs)
		if why != "" {
			return Period{}, why
		}
		if start.day != end.day {
			return Period{}, InvalidDates
		}
		period.End, period.EndZone = end.at, end.name
	case hasDuration:
		end, why := addDuration(start, duration.value, locs)
		if why != "" {
			return Period{}, why
		}
		period.End, period.EndZone = end, start.name
	case start.day:
		period.End = start.at.AddDate(0, 0, 1)
	default:
		return Period{}, MissingEnd
	}
	if !period.End.After(period.Start) || period.End.Year() > 9999 || period.End.UTC().Year() > 9999 {
		return Period{}, InvalidDates
	}
	return period, ""
}

var durationText = regexp.MustCompile(`^\+?P(?:(\d{1,5})W|(?:(\d{1,5})D)?(?:T(?:(\d{1,6})H)?(?:(\d{1,6})M)?(?:(\d{1,6})S)?)?)$`)

// Calendar days advance the wall date, hours and minutes advance elapsed
// time. For example, P1D and PT24H can end an hour apart.
func addDuration(start point, value string, locs locations) (time.Time, Issue) {
	m := durationText.FindStringSubmatch(value)
	if m == nil || strings.HasSuffix(value, "T") || start.day && strings.Contains(value, "T") {
		return time.Time{}, InvalidDuration
	}
	number := func(i int) int { n, _ := strconv.Atoi(m[i]); return n }
	days, seconds := number(1)*7+number(2), number(5)
	if seconds%60 != 0 {
		return time.Time{}, InexactMinute
	}
	minutes := int64(number(3))*60 + int64(number(4)) + int64(seconds/60)
	if days == 0 && minutes == 0 {
		return time.Time{}, InvalidDuration
	}
	at := start.at
	if days != 0 {
		civil := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, days)
		if civil.Year() > 9999 {
			return time.Time{}, InvalidDuration
		}
		if start.day {
			return civil, ""
		}
		var problem Issue
		at, problem = resolve(locs, civil.Format(time.DateOnly), at.Format("15:04"), start.name)
		if problem != "" {
			return time.Time{}, problem
		}
	}
	return at.Add(time.Duration(minutes) * time.Minute), ""
}
