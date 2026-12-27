package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

const (
	forecastTool   = "study_forecast"
	forecastDays   = 28
	maxComparisons = 3
)

var (
	errForecastInput  = errors.New("use the forecast options, a 1 to 28 day range and a valid local time")
	errForecastRange  = errors.New("choose distinct days off within the forecast")
	errForecastCards  = errors.New("a saved card has an invalid review schedule; no forecast was made")
	errForecastLimits = errors.New("choose a daily new-card limit between 0 and 200")
)

type forecastOptions struct {
	Days    int
	Minutes int
	Seconds int
	At      string
	Rating  fsrs.Rating
	Limit   *int
	Compare []int
	Off     []string
}

func clockMinute(raw string) (int, bool) {
	if len(raw) != 5 || raw[2] != ':' || strings.IndexFunc(raw[:2]+raw[3:], func(c rune) bool { return c < '0' || c > '9' }) >= 0 {
		return 0, false
	}
	hours, _ := strconv.Atoi(raw[:2])
	minutes, _ := strconv.Atoi(raw[3:])
	if hours >= 24 || minutes >= 60 {
		return 0, false
	}
	return hours*60 + minutes, true
}

func parseForecast(raw json.RawMessage) (forecastOptions, error) {
	opt := forecastOptions{Days: 7, Minutes: 20, Seconds: 30, Rating: fsrs.Good}
	if len(raw) == 0 {
		return opt, nil
	}
	if len(raw) > 2048 || !utf8.Valid(raw) {
		return forecastOptions{}, errForecastInput
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if first, err := dec.Token(); err != nil || first != json.Delim('{') {
		return forecastOptions{}, errForecastInput
	}
	var rating string
	fields := map[string]any{"days": &opt.Days, "minutes": &opt.Minutes, "seconds_per_answer": &opt.Seconds, "session_time": &opt.At, "rating": &rating, "new_per_day": &opt.Limit, "compare_limits": &opt.Compare, "days_off": &opt.Off}
	seen := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] || fields[key] == nil {
			return forecastOptions{}, errForecastInput
		}
		seen[key] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
			return forecastOptions{}, errForecastInput
		}
		if key == "compare_limits" || key == "days_off" {
			var items []json.RawMessage
			if json.Unmarshal(value, &items) != nil || slices.ContainsFunc(items, func(item json.RawMessage) bool { return bytes.Equal(item, []byte("null")) }) {
				return forecastOptions{}, errForecastInput
			}
		}
		if json.Unmarshal(value, fields[key]) != nil {
			return forecastOptions{}, errForecastInput
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return forecastOptions{}, errForecastInput
	}
	if _, err := dec.Token(); err != io.EOF {
		return forecastOptions{}, errForecastInput
	}
	if opt.Days < 1 || opt.Days > forecastDays || opt.Minutes < 1 || opt.Minutes > 120 || opt.Seconds < 5 || opt.Seconds > 180 {
		return forecastOptions{}, errForecastInput
	}
	if _, ok := clockMinute(opt.At); seen["session_time"] && !ok {
		return forecastOptions{}, errForecastInput
	}
	if seen["rating"] {
		switch rating {
		case "good":
			opt.Rating = fsrs.Good
		case "hard":
			opt.Rating = fsrs.Hard
		case "again":
			opt.Rating = fsrs.Again
		case "easy":
			opt.Rating = fsrs.Easy
		default:
			return forecastOptions{}, errForecastInput
		}
	}
	if opt.Limit != nil && (*opt.Limit < 0 || *opt.Limit > 200) || len(opt.Compare) > maxComparisons {
		return forecastOptions{}, errForecastLimits
	}
	for i, n := range opt.Compare {
		if n < 0 || n > 200 || slices.Contains(opt.Compare[:i], n) {
			return forecastOptions{}, errForecastLimits
		}
	}
	if len(opt.Off) > opt.Days {
		return forecastOptions{}, errForecastRange
	}
	return opt, nil
}

// A civil day is represented by a UTC date for calendar arithmetic only.
// Each constant-offset segment maps a half-open range of wall-clock times
// to actual instants. A spring gap leaves a hole and a fall fold overlaps.
type wallSpan struct {
	begin, end time.Time
	offset     time.Duration
}

func spansForDate(date time.Time, loc *time.Location) []wallSpan {
	midnight := date.AddDate(0, 0, 1)
	left, right := date.Add(-24*time.Hour), midnight.Add(24*time.Hour)
	var spans []wallSpan
	for left.Before(right) {
		local := left.In(loc)
		_, delta := local.Zone()
		_, end := local.ZoneBounds()
		if end.IsZero() || end.After(right) {
			end = right
		}
		if !end.After(left) {
			break
		}
		offset := time.Duration(delta) * time.Second
		start, finish := left.Add(offset), end.Add(offset)
		if start.Before(date) {
			start = date
		}
		if finish.After(midnight) {
			finish = midnight
		}
		if start.Before(finish) {
			spans = append(spans, wallSpan{start, finish, offset})
		}
		left = end
	}
	return spans
}

type studyWindow struct {
	date                 string
	start, end, midnight time.Time
	off                  bool
	adjusted             string
}

func studyDay(date time.Time, minute int, budget time.Duration, loc *time.Location, now time.Time, off bool) studyWindow {
	window := studyWindow{date: date.Format(time.DateOnly), off: off}
	spans := spansForDate(date, loc)
	if len(spans) == 0 {
		window.off = true
		window.adjusted = "date_skipped"
		return window
	}
	final := spans[len(spans)-1]
	window.midnight = final.end.Add(-final.offset)
	desired := date.Add(time.Duration(minute) * time.Minute)
	matches := 0
	for _, part := range spans {
		if !desired.Before(part.begin) && desired.Before(part.end) {
			if matches == 0 {
				window.start = desired.Add(-part.offset)
			}
			matches++
		}
	}
	if matches > 1 {
		window.adjusted = "first_occurrence"
	}
	if matches == 0 {
		window.start = window.midnight
		for _, part := range spans {
			if part.begin.After(desired) {
				window.start = part.begin.Add(-part.offset)
				break
			}
		}
		window.adjusted = "next_valid_time"
	}
	if window.start.Before(now) {
		window.start = now
		window.adjusted = "remaining_today"
	}
	if off {
		budget = 0
	}
	window.end = window.start.Add(budget)
	if window.end.After(window.midnight) {
		window.end = window.midnight
	}
	return window
}

func forecastWindows(now time.Time, loc *time.Location, at string, opt forecastOptions) ([]studyWindow, error) {
	minute, ok := clockMinute(at)
	if !ok || loc == nil || now.IsZero() {
		return nil, errForecastInput
	}
	here := now.In(loc)
	first := time.Date(here.Year(), here.Month(), here.Day(), 0, 0, 0, 0, time.UTC)
	end := first.AddDate(0, 0, opt.Days)
	off := map[string]bool{}
	for _, label := range opt.Off {
		day, err := time.Parse(time.DateOnly, label)
		if err != nil || day.Format(time.DateOnly) != label || day.Before(first) || !day.Before(end) || off[label] {
			return nil, errForecastRange
		}
		off[label] = true
	}
	windows := make([]studyWindow, 0, opt.Days)
	for i := range opt.Days {
		day := first.AddDate(0, 0, i)
		windows = append(windows, studyDay(day, minute, time.Duration(opt.Minutes)*time.Minute, loc, now.UTC(), off[day.Format(time.DateOnly)]))
	}
	return windows, nil
}
