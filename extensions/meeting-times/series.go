package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

const (
	seriesTool         = "meetingtimes_series"
	seriesCalendarTool = "meetingtimes_series_calendar"
	maxOccurrences     = 12
	seriesStep         = 15
)

var (
	errSeries          = errors.New("series")
	errSeriesSelection = errors.New("series_selection")
)

type seriesRules struct {
	People   []participant `json:"participants"`
	From     string        `json:"from"`
	At       string        `json:"at"`
	Count    int           `json:"count"`
	Interval int           `json:"interval_weeks,omitempty"`
	Minutes  int           `json:"duration_minutes,omitempty"`
	Flex     int           `json:"flex_minutes,omitempty"`
}

type seriesRequest struct {
	seriesRules
	Starts  []string `json:"starts,omitempty"`
	Preview string   `json:"preview,omitempty"`
	Title   string   `json:"title,omitempty"`
}

type seriesPerson struct {
	Number int    `json:"participant"`
	Label  string `json:"label,omitempty"`
	Zone   string `json:"zone"`
}

type seriesLocal struct {
	Person   int        `json:"participant"`
	Start    time.Time  `json:"start"`
	End      time.Time  `json:"end"`
	Reason   string     `json:"reason,omitempty"`
	Conflict *time.Time `json:"first_conflict,omitempty"`
	Shift    int        `json:"local_shift_minutes,omitempty"`
}

type seriesTime struct {
	Start      time.Time     `json:"start"`
	End        time.Time     `json:"end"`
	Selectable bool          `json:"selectable"`
	Past       bool          `json:"already_started,omitempty"`
	Move       int           `json:"move_minutes,omitempty"`
	Margin     int           `json:"minimum_margin_minutes"`
	Local      []seriesLocal `json:"local"`
}

type seriesDate struct {
	Date        string       `json:"date"`
	Clock       string       `json:"clock"`
	ComparedTo  string       `json:"compared_to,omitempty"`
	Requested   []seriesTime `json:"requested"`
	Alternative *seriesTime  `json:"alternative,omitempty"`
}

type seriesReport struct {
	People       []seriesPerson `json:"participants"`
	At           string         `json:"organizer_time"`
	Minutes      int            `json:"duration_minutes"`
	Interval     int            `json:"interval_weeks"`
	Flex         int            `json:"flex_minutes"`
	Exact        int            `json:"exact_dates"`
	Alternatives int            `json:"alternative_dates"`
	Unresolved   int            `json:"unresolved_dates"`
	Dates        []seriesDate   `json:"dates"`
	Preview      string         `json:"preview,omitempty"`
	Exported     []time.Time    `json:"exported_starts,omitempty"`
	Calendar     string         `json:"icalendar,omitempty"`
}

func parseSeries(tool string, raw []byte) (seriesRequest, error) {
	q := seriesRequest{seriesRules: seriesRules{Minutes: 30, Interval: 1}}
	keys, err := decodeInput(raw, &q)
	if err != nil || len(q.People) < 2 || len(q.People) > maxPeople || q.Minutes < 1 || q.Minutes > maxMinutes {
		return seriesRequest{}, errInput
	}
	start, valid := civil(q.From)
	_, ok := clockValue(q.At, false)
	if !valid || !ok || q.Count < 2 || q.Count > maxOccurrences || q.Interval < 1 || q.Interval > 4 ||
		q.Flex < 0 || q.Flex > 180 || q.Flex%seriesStep != 0 ||
		start.AddDate(0, 0, (q.Count-1)*7*q.Interval+1).Year() >= 9999 {
		return seriesRequest{}, errSeries
	}
	switch tool {
	case seriesTool:
		if keys["preview"] || keys["starts"] || keys["title"] {
			return seriesRequest{}, errInput
		}
	case seriesCalendarTool:
		if len(q.Preview) != 64 || !labelOK(q.Title, 100) || q.Title == "" || len(q.Starts) < 1 || len(q.Starts) > q.Count {
			return seriesRequest{}, errSeriesSelection
		}
	default:
		return seriesRequest{}, errInput
	}
	return q, nil
}

func calculateSeries(ctx context.Context, tool string, raw []byte, now time.Time) (seriesReport, error) {
	if err := ctx.Err(); err != nil {
		return seriesReport{}, err
	}
	q, err := parseSeries(tool, raw)
	if err != nil {
		return seriesReport{}, err
	}
	result := seriesReport{At: q.At, Minutes: q.Minutes, Interval: q.Interval, Flex: q.Flex}
	normalized, people, err := resolveSchedules(q.People)
	if err != nil {
		return seriesReport{}, err
	}
	q.People = normalized
	for i, person := range q.People {
		result.People = append(result.People, seriesPerson{Number: i + 1, Zone: person.Zone, Label: person.Label})
	}
	base, _ := civil(q.From)
	minute, _ := clockValue(q.At, false)
	previous := -1
	for i := 0; i < q.Count; i++ {
		date := base.AddDate(0, 0, 7*i*q.Interval)
		day, err := checkDate(ctx, people, date, now, minute, q.Minutes, q.Flex)
		if err != nil {
			return seriesReport{}, err
		}
		// A skipped or repeated time has no unique reference instant.
		// Compare the next ordinary date with the last ordinary date.
		if len(day.Requested) == 1 {
			if previous >= 0 {
				day.compare(result.Dates[previous])
			}
			previous = i
		}
		switch {
		case day.hasExact():
			result.Exact++
		case day.Alternative != nil:
			result.Alternatives++
		default:
			result.Unresolved++
		}
		result.Dates = append(result.Dates, day)
	}
	if err := ctx.Err(); err != nil {
		return seriesReport{}, err
	}
	if result.Exact+result.Alternatives > 0 {
		// Bind both rules and resolved instants. Title and selection are
		// provided only after review. No preview is stored by the service.
		bytes, err := json.Marshal([]any{"meeting-times-series-v1", q.seriesRules, result})
		if err != nil {
			return seriesReport{}, errScope
		}
		digest := sha256.Sum256(bytes)
		result.Preview = hex.EncodeToString(digest[:])
	}
	if tool == seriesCalendarTool {
		if err := result.export(q, now); err != nil {
			return seriesReport{}, err
		}
	}
	return result, nil
}

func (d seriesDate) hasExact() bool {
	for _, slot := range d.Requested {
		if slot.Selectable {
			return true
		}
	}
	return false
}

// Compare offset differences, so a date change in a participant's zone
// can be a one-hour shift rather than a 23-hour jump. Replacement times
// have their own explicit move and never alter the reference clock.
func (d *seriesDate) compare(earlier seriesDate) {
	before, after := earlier.Requested[0].Local, d.Requested[0].Local
	_, oldHome := before[0].Start.Zone()
	_, newHome := after[0].Start.Zone()
	for i := range after {
		_, oldOffset := before[i].Start.Zone()
		_, newOffset := after[i].Start.Zone()
		shift := ((newOffset - newHome) - (oldOffset - oldHome)) / 60
		if shift != 0 {
			d.ComparedTo = earlier.Date
			after[i].Shift = shift
		}
	}
}
