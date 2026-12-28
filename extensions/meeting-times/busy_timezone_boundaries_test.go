package main

import (
	"slices"
	"testing"
)

func TestBusyImportKeepsDatesAcrossZoneSentinelsAndLeapYearEnds(t *testing.T) {
	cases := []struct {
		name        string
		input       busyInput
		window      int
		busyMinutes int
		periods     []busyPeriod
	}{
		{
			name: "sentinel boundary",
			input: busyInput{Zone: "Asia/Kathmandu", From: "2038-01-19", Days: 1,
				Calendar: calendarText("BEGIN:VEVENT\nDTSTART:20380119T100000Z\nDURATION:PT30M\nEND:VEVENT")},
			window:      1440,
			busyMinutes: 30,
			periods:     []busyPeriod{{Start: "2038-01-19T10:00:00Z", End: "2038-01-19T10:30:00Z"}},
		},
		{
			name: "southern sentinel boundary",
			input: busyInput{Zone: "Australia/Lord_Howe", From: "2038-01-19", Days: 1,
				Calendar: calendarText("BEGIN:VEVENT\nDTSTART:20380119T000000Z\nDURATION:PT30M\nEND:VEVENT")},
			window:      1440,
			busyMinutes: 30,
			periods:     []busyPeriod{{Start: "2038-01-19T00:00:00Z", End: "2038-01-19T00:30:00Z"}},
		},
		{
			name: "london leap year end",
			input: busyInput{Zone: "Europe/London", From: "2040-12-30", Days: 3,
				Calendar: calendarText("BEGIN:VEVENT\nDTSTART:20401231T120000\nDURATION:PT30M\nEND:VEVENT\n" +
					"BEGIN:VEVENT\nDTSTART;TZID=Europe/London:20401231T130000\nDURATION:PT30M\nEND:VEVENT\n" +
					"BEGIN:VEVENT\nDTSTART;VALUE=DATE:20410101\nEND:VEVENT")},
			window:      3 * 1440,
			busyMinutes: 30 + 30 + 1440,
			periods: []busyPeriod{
				{Start: "2040-12-31T12:00:00Z", End: "2040-12-31T12:30:00Z"},
				{Start: "2040-12-31T13:00:00Z", End: "2040-12-31T13:30:00Z"},
				{Start: "2041-01-01T00:00:00Z", End: "2041-01-02T00:00:00Z"},
			},
		},
		{
			name: "new york leap year end",
			input: busyInput{Zone: "America/New_York", From: "2040-12-30", Days: 3,
				Calendar: calendarText("BEGIN:VEVENT\nDTSTART:20401231T120000\nDURATION:PT30M\nEND:VEVENT")},
			window:      3 * 1440,
			busyMinutes: 30,
			periods:     []busyPeriod{{Start: "2040-12-31T17:00:00Z", End: "2040-12-31T17:30:00Z"}},
		},
		{
			name: "sydney leap year end",
			input: busyInput{Zone: "Australia/Sydney", From: "2040-12-30", Days: 3,
				Calendar: calendarText("BEGIN:VEVENT\nDTSTART:20401231T120000\nDURATION:PT30M\nEND:VEVENT")},
			window:      3 * 1440,
			busyMinutes: 30,
			periods:     []busyPeriod{{Start: "2040-12-31T01:00:00Z", End: "2040-12-31T01:30:00Z"}},
		},
		{
			name: "london spring transition",
			input: busyInput{Zone: "Europe/London", From: "2040-03-25", Days: 1,
				Calendar: calendarText("BEGIN:VEVENT\nDTSTART:20400325T120000Z\nDURATION:PT30M\nEND:VEVENT")},
			window:      23 * 60,
			busyMinutes: 30,
			periods:     []busyPeriod{{Start: "2040-03-25T12:00:00Z", End: "2040-03-25T12:30:00Z"}},
		},
		{
			name: "london autumn transition",
			input: busyInput{Zone: "Europe/London", From: "2040-10-28", Days: 1,
				Calendar: calendarText("BEGIN:VEVENT\nDTSTART:20401028T120000Z\nDURATION:PT30M\nEND:VEVENT")},
			window:      25 * 60,
			busyMinutes: 30,
			periods:     []busyPeriod{{Start: "2040-10-28T12:00:00Z", End: "2040-10-28T12:30:00Z"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := readBusyFixture(t, tc.input)
			if got.WindowMinutes != tc.window || got.BusyMinutes != tc.busyMinutes ||
				got.Participant == nil || !slices.Equal(got.Participant.Busy, tc.periods) || len(got.Dates) != tc.input.Days {
				t.Fatal(got, got.Participant)
			}
			total := 0
			for _, day := range got.Dates {
				total += day.WindowMinutes
			}
			if total != tc.window {
				t.Fatal("daily window total", total, got.Dates)
			}
		})
	}
}
