package main

import (
	"errors"
	"fmt"
	"strconv"
	"time"
)

const (
	defaultHistoryWeeks = 4
	maxHistoryWeeks     = 12
)

var (
	errBadPeriod          = errors.New("choose a valid ISO week in YYYY-Www form and a history of 2 to 12 weeks")
	errArchiveChanged     = errors.New("saved reviews changed during this read")
	errArchiveUnavailable = errors.New("saved reviews are unavailable")
	errInvalidArchive     = errors.New("inconsistent saved review index")
	errNoHistory          = errors.New("no weekly reviews have been saved")
)

type weekWindow struct {
	id          reviewID
	from, to    time.Time
	first, last time.Time // civil dates normalized to midnight UTC for calendar arithmetic only
	cutoff      int       // minutes into the final date, including 1440 at midnight
}

func isoWeek(at time.Time) reviewID {
	year, w := at.ISOWeek()
	return weekID(fmt.Sprintf("%04d-W%02d", year, w))
}

// January 4 always belongs to the first ISO week. Walk by civil days so
// December, leap years and a 53rd ISO week need no special-case subtraction.
func monday(id reviewID) (time.Time, error) {
	raw := id.String()
	if !validWeek(raw) {
		return time.Time{}, errBadPeriod
	}
	year, _ := strconv.Atoi(raw[:4])
	week, _ := strconv.Atoi(raw[6:])
	anchor := time.Date(year, time.January, 4, 0, 0, 0, 0, time.UTC)
	day := anchor.AddDate(0, 0, 7*(week-1)-(int(anchor.Weekday())+6)%7)
	if isoWeek(day) != id {
		return time.Time{}, errBadPeriod
	}
	return day, nil
}

func weeksEnding(id reviewID, n int) ([]reviewID, error) {
	if n < 2 || n > maxHistoryWeeks {
		return nil, errBadPeriod
	}
	last, err := monday(id)
	if err != nil {
		return nil, err
	}
	result := make([]reviewID, n)
	for i := range n {
		result[i] = isoWeek(last.AddDate(0, 0, 7*(i+1-n)))
		if !validWeek(result[i].String()) {
			return nil, errBadPeriod
		}
	}
	return result, nil
}

func civilDate(at time.Time) time.Time {
	return time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
}

// Keep the offsets in the stored timestamps. Reinterpreting saved data in
// today's home zone could move a review to the following day or ISO year.
// A midnight spring-forward gap starts the civil day at 01:00 local instead
// of 00:00, so the first instant may be the 01:00 hour boundary.
func savedWindow(data reviewData) (weekWindow, bool) {
	from, fromErr := time.Parse(time.RFC3339, data.From)
	to, toErr := time.Parse(time.RFC3339, data.To)
	if fromErr != nil || toErr != nil || !to.After(from) || from.Hour() > 1 || from.Minute() != 0 ||
		from.Second() != 0 || from.Nanosecond() != 0 || to.Second() != 0 || to.Nanosecond() != 0 {
		return weekWindow{}, false
	}
	first := civilDate(from)
	last := civilDate(to.Add(-time.Nanosecond))
	if !first.AddDate(0, 0, windowDays-1).Equal(last) || isoWeek(last) != data.ID {
		return weekWindow{}, false
	}
	cutoff := to.Hour()*60 + to.Minute()
	if cutoff == 0 {
		cutoff = 1440
	}
	return weekWindow{id: data.ID, from: from, to: to, first: first, last: last, cutoff: cutoff}, true
}

type comparability string

const (
	aligned           comparability = "aligned"
	unavailableWindow comparability = "window_missing"
	overlappingWindow comparability = "window_overlap"
	differentSchedule comparability = "window_different"
)

func compareWindows(earlier, later weekWindow) comparability {
	if earlier.id.String() == "" || later.id.String() == "" {
		return unavailableWindow
	}
	if earlier.to.After(later.from) || !earlier.last.Before(later.first) {
		return overlappingWindow
	}
	if earlier.first.Weekday() != later.first.Weekday() || earlier.cutoff != later.cutoff {
		return differentSchedule
	}
	return aligned
}

func (w weekWindow) label() string {
	if w.cutoff == 1440 {
		return w.first.Format(time.DateOnly) + " – " + w.last.Format(time.DateOnly)
	}
	return w.first.Format(time.DateOnly) + " – " + w.to.Format("2006-01-02 15:04")
}
