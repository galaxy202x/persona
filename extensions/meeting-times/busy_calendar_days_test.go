package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func islandInput(from string, days int, content string) busyInput {
	return busyInput{From: from, Days: days, Zone: "America/Havana", Calendar: calendarText(content)}
}

func dateEvent(first, end string) string {
	text := "BEGIN:VEVENT\nDTSTART;VALUE=DATE:" + first + "\n"
	if end != "" {
		text += end + "\n"
	}
	return text + "END:VEVENT"
}

func TestSelectedDateCanEndAtMissingMidnight(t *testing.T) {
	q := islandInput("2026-03-07", 1, dateEvent("20260307", "DTEND;VALUE=DATE:20260308"))
	got := readBusyFixture(t, q)
	if got.WindowMinutes != 1440 || got.BusyMinutes != 1440 || got.Participant == nil || len(got.Dates) != 1 ||
		got.Dates[0].Date != q.From || got.Dates[0].BusyMinutes != 1440 || got.Dates[0].Skipped {
		t.Fatal(got)
	}
	want := []busyPeriod{{Start: "2026-03-07T05:00:00Z", End: "2026-03-08T05:00:00Z"}}
	if !slices.Equal(got.Participant.Busy, want) {
		t.Fatal(got.Participant.Busy)
	}
}

func TestSkippedAndRepeatedMidnightsBelongToTheirActualLocalDate(t *testing.T) {
	for _, tc := range []struct {
		day, stamp, next, start, end string
		minutes                      int
	}{
		{"2026-03-08", "20260308", "20260309", "2026-03-08T05:00:00Z", "2026-03-09T04:00:00Z", 1380},
		{"2025-11-02", "20251102", "20251103", "2025-11-02T04:00:00Z", "2025-11-03T05:00:00Z", 1500},
	} {
		for _, end := range []string{"", "DURATION:P1D", "DTEND;VALUE=DATE:" + tc.next} {
			q := islandInput(tc.day, 1, dateEvent(tc.stamp, end))
			got := readBusyFixture(t, q)
			if got.WindowMinutes != tc.minutes || got.BusyMinutes != tc.minutes || got.Dates[0].WindowMinutes != tc.minutes ||
				got.Dates[0].ReservedMinutes != tc.minutes || got.Participant == nil || !slices.Equal(got.Participant.Busy, []busyPeriod{{Start: tc.start, End: tc.end}}) {
				t.Fatal(tc, end, got)
			}
		}
		for _, date := range []string{"DTSTART:" + tc.stamp + "T000000", "DTSTART;TZID=America/Havana:" + tc.stamp + "T001500"} {
			timed := islandInput(tc.day, 1, "BEGIN:VEVENT\n"+date+"\nDURATION:PT10M\nEND:VEVENT")
			data, _ := json.Marshal(timed)
			if got, err := convertBusy(t.Context(), data); !errors.Is(err, errBusyClock) || got.Participant != nil {
				t.Fatal("accepted an ambiguous explicit clock", tc, date, err)
			}
		}
	}
}

func TestMissingCivilDateNeverCreatesAnEmptyParticipant(t *testing.T) {
	q := busyInput{Zone: "Pacific/Apia", From: "2011-12-30", Days: 1,
		Calendar: calendarText(dateEvent("20111230", ""))}
	empty := readBusyFixture(t, q)
	if !empty.NoElapsedWindow || empty.Participant != nil || empty.WindowMinutes != 0 || empty.Outside != 1 ||
		len(empty.Dates) != 1 || !empty.Dates[0].Skipped || empty.Dates[0].BusyMinutes != 0 {
		t.Fatal(empty)
	}
	q.From, q.Days = "2011-12-29", 3
	q.Calendar = calendarText(dateEvent("20111229", "DURATION:P3D"))
	all := readBusyFixture(t, q)
	want := []busyPeriod{{Start: "2011-12-29T10:00:00Z", End: "2011-12-31T10:00:00Z"}}
	if all.NoElapsedWindow || all.WindowMinutes != 2880 || all.BusyMinutes != 2880 || !all.Dates[1].Skipped ||
		all.Dates[0].BusyMinutes != 1440 || all.Dates[2].BusyMinutes != 1440 || all.Participant == nil || !slices.Equal(all.Participant.Busy, want) {
		t.Fatal(all)
	}
	q.Calendar = calendarText(dateEvent("20111229", "DTEND;VALUE=DATE:20111230"))
	if first := readBusyFixture(t, q); first.BusyMinutes != 1440 || first.Dates[2].BusyMinutes != 0 {
		t.Fatal(first)
	}
}

func TestMidnightRollbackCannotJoinThroughAnotherCalendarDate(t *testing.T) {
	// At 00:01 in this historical transition the clock moved back to
	// 23:01 of the previous date. Even a requested hour of gap joining
	// must not add the preceding date to the selected calendar window.
	q := busyInput{Zone: "America/St_Johns", From: "2009-11-01", Days: 1, Join: 60,
		Calendar: calendarText(dateEvent("20091101", ""))}
	got := readBusyFixture(t, q)
	want := []busyPeriod{{Start: "2009-11-01T02:30:00Z", End: "2009-11-01T02:31:00Z"},
		{Start: "2009-11-01T03:30:00Z", End: "2009-11-02T03:30:00Z"}}
	if got.WindowMinutes != 1441 || got.BusyMinutes != 1441 || got.AddedMinutes != 0 || got.Segments != 2 ||
		got.Participant == nil || !reflect.DeepEqual(got.Participant.Busy, want) {
		t.Fatal(got, got.Participant)
	}
	q.Calendar = calendarText("BEGIN:VFREEBUSY\nDTSTART:20091101T020000Z\nDTEND:20091102T040000Z\nFREEBUSY:20091101T020000Z/20091102T040000Z\nEND:VFREEBUSY")
	published := readBusyFixture(t, q)
	if published.Participant == nil || !slices.Equal(published.Participant.Busy, want) || published.Clipped != 1 ||
		published.PublishedSeconds != 1441*60 || published.PartialPublication {
		t.Fatal(published)
	}
}

func TestExactAndJoinedDailyOccupancyDoNotShareTheSameBuffer(t *testing.T) {
	// A 30-second publication on either side of a real date boundary
	// is one minute across the window. Keep the exact split per date.
	body := strings.Join([]string{
		"BEGIN:VFREEBUSY", "DTSTART:20260308T045930Z", "DTEND:20260308T050030Z", "END:VFREEBUSY",
		"BEGIN:VEVENT", "DTSTART:20260308T044000Z", "DTEND:20260308T045500Z", "END:VEVENT",
		"BEGIN:VEVENT", "DTSTART:20260308T050500Z", "DTEND:20260308T052500Z", "END:VEVENT",
		"BEGIN:VEVENT", "DTSTART:20260308T051500Z", "DTEND:20260308T052000Z", "END:VEVENT",
	}, "\n")
	q := islandInput("2026-03-07", 2, body)
	q.Join = 10
	r := readBusyFixture(t, q)
	if r.WindowMinutes != 2820 || r.BusyMinutes != 35 || r.ReservedMinutes != 45 || r.AddedMinutes != 10 ||
		r.PublishedMinutes != 1 || r.PublishedSeconds != 60 || !r.PartialPublication || r.Segments != 1 {
		t.Fatal(r)
	}
	for i, d := range r.Dates {
		if d.PublishedSeconds != 30 || d.AddedMinutes != 5 || d.BusyMinutes != []int{15, 20}[i] || d.ReservedMinutes != d.BusyMinutes+5 ||
			d.WindowMinutes != []int{1440, 1380}[i] {
			t.Fatal(d)
		}
	}
}

func TestSingleDateCoverageMatchesAnAbsoluteMinuteReference(t *testing.T) {
	for _, tc := range []struct{ zone, day string }{
		{"America/Havana", "2026-03-08"},
		{"America/Havana", "2025-11-02"},
		{"Pacific/Apia", "2011-12-30"},
		{"America/St_Johns", "2009-11-01"},
		{"America/St_Johns", "2009-10-31"},
		{"Australia/Lord_Howe", "2028-04-02"},
		{"Asia/Kathmandu", "2028-02-29"},
		{"Pacific/Kwajalein", "1969-09-30"},
		{"UTC", "2028-01-02"},
	} {
		t.Run(tc.zone+"/"+tc.day, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			date, _ := civil(tc.day)
			spans, err := dateSpans(date, loc)
			if err != nil {
				t.Fatal(err)
			}
			for stamp := date.Add(-26 * time.Hour); stamp.Before(date.Add(50 * time.Hour)); stamp = stamp.Add(time.Minute) {
				has := false
				for _, part := range spans {
					if stamp.Unix() >= part.start && stamp.Unix() < part.end {
						if has {
							t.Fatal("duplicate minute", stamp)
						}
						has = true
					}
				}
				if has != (dayKey(stamp.In(loc)) == dayKey(date)) {
					t.Fatal(stamp, has, spans)
				}
			}
		})
	}
}

func TestDayBreakdownConservesTheWholeReviewEvenWithoutParticipant(t *testing.T) {
	var events []string
	for day := 7; day <= 9; day++ {
		for hour := 7; hour <= 18; hour++ {
			events = append(events, fmt.Sprintf("BEGIN:VEVENT\nDTSTART:202603%02dT%02d0001Z\nDURATION:PT10M\nEND:VEVENT", day, hour))
		}
	}
	q := islandInput("2026-03-07", 3, strings.Join(events, "\n"))
	r := readBusyFixture(t, q)
	if r.Participant != nil || !r.TooMany || len(r.Dates) != 3 || r.Segments != 36 || r.Rounded != 36 {
		t.Fatal(r)
	}
	var minutes, busy, reserved, added int
	for _, day := range r.Dates {
		if day.BusyMinutes != 12*11 {
			t.Fatal(day)
		}
		minutes += day.WindowMinutes
		busy += day.BusyMinutes
		reserved += day.ReservedMinutes
		added += day.AddedMinutes
	}
	if minutes != r.WindowMinutes || busy != r.BusyMinutes || reserved != r.ReservedMinutes || added != r.AddedMinutes {
		t.Fatal(r)
	}
}

func TestDateClippingAndMismatchedTypesStayExplicit(t *testing.T) {
	day := islandInput("2026-03-08", 1, dateEvent("20260307", "DTEND;VALUE=DATE:20260310")+"\n"+dateEvent("20260309", ""))
	if report := readBusyFixture(t, day); report.Clipped != 1 || report.Outside != 1 || report.AllDay != 2 || report.BusyMinutes != 1380 {
		t.Fatal(report)
	}
	for _, event := range []string{
		dateEvent("20260308", "DTEND;VALUE=DATE:20260308"),
		dateEvent("20260308", "DTEND:20260309T040000Z"),
		dateEvent("20260308", "DURATION:PT1H"),
		"BEGIN:VEVENT\nDTSTART:20260307T000000\nDURATION:P1D\nEND:VEVENT",
	} {
		data, _ := json.Marshal(islandInput("2026-03-07", 2, event))
		if got, err := convertBusy(t.Context(), data); err == nil || got.Participant != nil {
			t.Error(event, err, got)
		}
	}
}
