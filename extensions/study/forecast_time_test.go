package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

func mustOptions(t *testing.T, raw string) forecastOptions {
	t.Helper()
	opt, err := parseForecast(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	return opt
}

func mustForecastDate(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestForecastOptionsBoundWorkAndRejectAmbiguousInput(t *testing.T) {
	defaults := mustOptions(t, `{}`)
	if defaults.Days != 7 || defaults.Minutes != 20 || defaults.Seconds != 30 || defaults.Rating != fsrs.Good || defaults.Limit != nil {
		t.Fatal(defaults)
	}
	parsed := mustOptions(t, `{"days":28,"session_time":"08:45","minutes":120,"seconds_per_answer":5,"rating":"hard","new_per_day":0,"compare_limits":[5,10,200],"days_off":["2028-02-29"]}`)
	if *parsed.Limit != 0 || !slices.Equal(parsed.Compare, []int{5, 10, 200}) || parsed.At != "08:45" || parsed.Rating != fsrs.Hard {
		t.Fatal(parsed)
	}
	for _, bad := range []string{
		`[]`, `true`, `null`, `{}{}`, `{"days":0}`, `{"days":29}`, `{"days":1.5}`, `{"days":null}`,
		`{"DayS":3}`, `{"days":3,"d\u0061ys":5}`, `{"seconds_per_answer":4}`, `{"seconds_per_answer":181}`,
		`{"minutes":0}`, `{"minutes":121}`, `{"rating":"flash"}`, `{"rating":"4"}`, `{"new_per_day":201}`,
		`{"new_per_day":-1}`, `{"new_per_day":null}`, `{"new_per_day":"10"}`, `{"compare_limits":[0,null]}`,
		`{"compare_limits":[2,2]}`, `{"compare_limits":[1,2,3,4]}`, `{"compare_limits":[-1]}`, `{"compare_limits":[201]}`,
		`{"days_off":[null]}`, `{"days":1,"days_off":["2028-01-01","2028-01-02"]}`, `{"session_time":"08:60"}`,
		`{"session_time":"24:30"}`, `{"session_time":"8:30"}`, `{"session_time":"-1:30"}`, `{"session_time":""}`,
		`{"apply":true}`, strings.Repeat(" ", 2049),
	} {
		if _, err := parseForecast(json.RawMessage(bad)); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestStudyWindowsUseLocalCivilDatesAcrossClockChanges(t *testing.T) {
	for _, tc := range []struct{ zone, start, requested, want, adjusted string }{
		{"America/New_York", "2026-03-08T00:20:00-05:00", "02:10", "2026-03-08T03:00:00-04:00", "next_valid_time"},
		{"America/New_York", "2026-11-01T00:01:00-04:00", "01:30", "2026-11-01T01:30:00-04:00", "first_occurrence"},
		{"Australia/Lord_Howe", "2026-10-04T00:30:00+10:30", "02:15", "2026-10-04T02:30:00+11:00", "next_valid_time"},
		{"Europe/London", "2026-12-31T22:00:00Z", "20:30", "2026-12-31T22:00:00Z", "remaining_today"},
		{"Asia/Kathmandu", "2028-02-29T00:01:00+05:45", "19:45", "2028-02-29T19:45:00+05:45", ""},
	} {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		now := mustForecastDate(t, tc.start)
		days, err := forecastWindows(now, loc, tc.requested, forecastOptions{Days: 2, Minutes: 80})
		if err != nil || len(days) != 2 {
			t.Fatal(err)
		}
		first := days[0]
		if first.start.In(loc).Format(time.RFC3339) != tc.want || first.adjusted != tc.adjusted || first.end.Sub(first.start) != 80*time.Minute {
			t.Fatal(tc, first)
		}
		if days[1].date != now.In(loc).AddDate(0, 0, 1).Format(time.DateOnly) || days[1].start.In(loc).Format("15:04") != tc.requested {
			t.Fatal(tc, days[1])
		}
	}
}

func TestForecastMidnightCapsAndRestDays(t *testing.T) {
	now := mustForecastDate(t, "2028-02-28T23:57:15Z")
	opt := forecastOptions{Days: 3, Minutes: 45, Off: []string{"2028-02-29"}}
	windows, err := forecastWindows(now, time.UTC, "23:10", opt)
	if err != nil || windows[0].end.Sub(windows[0].start) != 165*time.Second || !windows[1].off || !windows[1].end.Equal(windows[1].start) || windows[2].date != "2028-03-01" {
		t.Fatal(windows, err)
	}
	for _, off := range [][]string{{"2028-02-27"}, {"2028-03-02"}, {"2028-02-30"}, {"2028-02-29", "2028-02-29"}, {"not a date"}} {
		opt.Off = off
		if _, err := forecastWindows(now, time.UTC, "12:00", opt); !errors.Is(err, errForecastRange) {
			t.Fatal(off, err)
		}
	}
	apia, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Fatal(err)
	}
	skipped, err := forecastWindows(mustForecastDate(t, "2011-12-29T08:00:00-10:00"), apia, "14:00", forecastOptions{Days: 3, Minutes: 30})
	if err != nil || skipped[1].date != "2011-12-30" || !skipped[1].off || skipped[1].adjusted != "date_skipped" || skipped[2].date != "2011-12-31" {
		t.Fatal(skipped, err)
	}
}
