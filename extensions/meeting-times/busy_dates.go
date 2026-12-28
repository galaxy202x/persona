package main

import (
	"strconv"
	"strings"
	"time"
)

// A named wall time is safe only when one real instant maps back to it.
// Check the constant-offset spans around that civil reading, including
// both sides of a non-hour transition.
func resolveWall(wall time.Time, loc *time.Location) (time.Time, error) {
	if loc == time.UTC {
		return wall.UTC(), nil
	}
	var result time.Time
	found := false
	err := zoneSegments(wall.Add(-26*time.Hour), wall.Add(26*time.Hour), loc, func(segment interval, offset int64) error {
		at := wall.Add(-time.Duration(offset) * time.Second)
		if at.Unix() >= segment.start && at.Unix() < segment.end {
			if found {
				return errBusyClock
			}
			found, result = true, at.UTC()
		}
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	if !found {
		return time.Time{}, errBusyClock
	}
	return result, nil
}

type calendarPoint struct {
	wall, at      time.Time
	loc           *time.Location
	day, floating bool
}

func (r *busyReader) point(p busyProperty, utcOnly bool) (calendarPoint, error) {
	var none calendarPoint
	for key := range p.params {
		if key != "VALUE" && key != "TZID" {
			return none, errBusyFormat
		}
	}
	typ := strings.ToUpper(p.params["VALUE"])
	zone := p.params["TZID"]
	day := typ == "DATE"
	if !day && typ != "" && typ != "DATE-TIME" {
		return none, errBusyFormat
	}
	text := strings.ToUpper(p.value)
	utc := strings.HasSuffix(text, "Z")
	if (day && (zone != "" || utc)) || (utc && zone != "") || (utcOnly && !utc) {
		return none, errBusyFormat
	}
	layout := "20060102T150405"
	if day {
		layout = "20060102"
	}
	if utc {
		layout += "Z"
	}
	wall, err := time.Parse(layout, text)
	if err != nil || wall.Year() < 1 || wall.Year() >= 9999 || wall.Format(layout) != text {
		return none, errBusyFormat
	}
	if day {
		// Preserve a civil DATE as such. It does not imply 00:00.
		return calendarPoint{wall: wall, day: true}, nil
	}
	loc := r.home
	if utc {
		loc = time.UTC
	} else if zone != "" {
		loc = r.zones[zone]
		if loc == nil {
			if len(r.zones) >= maxBusyZones {
				return none, errBusyLimit
			}
			loc, err = namedZone(zone)
			if err != nil {
				return none, err
			}
			r.zones[zone] = loc
		}
	}
	at, err := resolveWall(wall, loc)
	if err != nil {
		return none, err
	}
	return calendarPoint{wall: wall, at: at, loc: loc, floating: !utc && zone == ""}, nil
}

// RFC 5545 treats weeks and days as calendar units followed by elapsed
// hours, minutes and seconds. A local day can span 23 or 25 hours.
func durationEnd(start calendarPoint, value string) (time.Time, error) {
	var none time.Time
	text := strings.ToUpper(strings.TrimPrefix(value, "+"))
	if !strings.HasPrefix(text, "P") {
		return none, errBusyFormat
	}
	text = text[1:]
	days, seconds := 0, 0
	inClock := false
	order := 0
	for len(text) > 0 {
		if text[0] == 'T' {
			if inClock || len(text) == 1 || start.day {
				return none, errBusyFormat
			}
			inClock = true
			text = text[1:]
			continue
		}
		i := 0
		for i < len(text) && text[i] >= '0' && text[i] <= '9' {
			i++
		}
		if i == 0 || i >= len(text) || i > 9 {
			return none, errBusyFormat
		}
		n, err := strconv.Atoi(text[:i])
		if err != nil || n > 366*86400 {
			return none, errBusyLimit
		}
		unit := text[i]
		text = text[i+1:]
		switch {
		case !inClock && unit == 'W' && order == 0 && text == "":
			days, order = n*7, 1
		case !inClock && unit == 'D' && order == 0:
			days, order = n, 1
		case inClock && unit == 'H' && order < 2:
			if n > 366*24 {
				return none, errBusyLimit
			}
			seconds += n * 3600
			order = 2
		case inClock && unit == 'M' && order < 3:
			if n > 366*1440 {
				return none, errBusyLimit
			}
			seconds += n * 60
			order = 3
		case inClock && unit == 'S' && order < 4:
			seconds += n
			order = 4
		default:
			return none, errBusyFormat
		}
		if days > 366 || seconds > 366*86400 || seconds < 0 {
			return none, errBusyLimit
		}
	}
	if days == 0 && seconds == 0 {
		return none, errBusyFormat
	}
	if days*86400+seconds > 366*86400 {
		return none, errBusyLimit
	}
	if start.day {
		return start.wall.AddDate(0, 0, days), nil
	}
	end := start.at
	if days > 0 {
		var err error
		end, err = resolveWall(start.wall.AddDate(0, 0, days), start.loc)
		if err != nil {
			return none, err
		}
	}
	return end.Add(time.Duration(seconds) * time.Second), nil
}

func (r *busyReader) event(c busyComponent) error {
	r.result.Events++
	f := c.fields
	if len(c.periods) > 0 || len(f["DURATION"].params) > 0 || len(f["TRANSP"].params) > 0 || len(f["STATUS"].params) > 0 ||
		f["DURATION"].key != "" && f["DTEND"].key != "" {
		return errBusyFormat
	}
	status, transparency := strings.ToUpper(f["STATUS"].value), strings.ToUpper(f["TRANSP"].value)
	if status == "CANCELLED" {
		r.result.Canceled++
		return nil
	}
	if status != "" && status != "TENTATIVE" && status != "CONFIRMED" {
		return errBusyFormat
	}
	if transparency == "TRANSPARENT" {
		r.result.Transparent++
		return nil
	}
	if transparency != "" && transparency != "OPAQUE" {
		return errBusyFormat
	}
	start, err := r.point(f["DTSTART"], false)
	if err != nil {
		return err
	}
	var end time.Time
	floating := start.floating
	switch {
	case f["DTEND"].key != "":
		last, err := r.point(f["DTEND"], false)
		if err != nil {
			return err
		}
		if last.day != start.day {
			return errBusyFormat
		}
		if start.day {
			end = last.wall
		} else {
			end = last.at
		}
		floating = floating || last.floating
	case f["DURATION"].key != "":
		end, err = durationEnd(start, f["DURATION"].value)
	case start.day:
		end, err = durationEnd(start, "P1D")
	default:
		// A date-time without an end or duration has zero length.
		if floating {
			r.result.Floating++
		}
		r.result.Instants++
		return nil
	}
	if err != nil {
		return err
	}
	if start.day {
		return r.includeDates(start.wall, end)
	}
	if !end.After(start.at) {
		return errBusyFormat
	}
	if floating {
		r.result.Floating++
	}
	r.include(interval{start.at.Unix(), end.Unix()})
	return nil
}
