package ical

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func file(body string) string {
	return "BEGIN:VCALENDAR\nVERSION:2.0\n" + body + "\nEND:VCALENDAR\n"
}

func booking(s string) string {
	return "BEGIN:VEVENT\nUID:event-1\nSUMMARY:Train\n" + s + "\nEND:VEVENT"
}

func readOne(t *testing.T, body, floating string) Event {
	t.Helper()
	events, err := Read(strings.NewReader(file(body)), floating)
	if err != nil || len(events) != 1 {
		t.Fatalf("events %+v, error %v", events, err)
	}
	return events[0]
}

func TestBoundariesAreRequiredAndReadsAreBounded(t *testing.T) {
	for _, raw := range []string{
		"", file(""), file(booking("")) + file(booking("")), file("BEGIN:VEVENT\nEND:VTODO"),
		file("BEGIN:VTODO\n" + booking("") + "\nEND:VTODO"), file(booking("") + "\nVERSION:2.0"),
		"BEGIN:VCALENDAR\n" + booking("") + "\nEND:VCALENDAR", file(booking("")) + "junk",
		" BEGIN:VCALENDAR\nVERSION:2.0\nEND:VCALENDAR", file(booking("LOCATION:x\x00y")),
	} {
		_, err := Read(strings.NewReader(raw), "UTC")
		if !errors.Is(err, ErrStructure) {
			t.Errorf("accepted corrupt calendar %q: %v", raw, err)
		}
	}
	for _, raw := range []string{
		strings.Repeat(" ", MaxBytes+1), strings.Repeat("\n", maxLines+1),
		file(strings.Repeat(booking("")+"\n", MaxEvents+1)), file(booking("DESCRIPTION:" + strings.Repeat("z", maxLine))),
		file(booking(strings.Repeat("X:one\n", 1) + strings.Repeat(" next\n", maxLine/3))),
		file(strings.Repeat("BEGIN:VALARM\n", maxDepth+1)),
	} {
		if _, err := Read(strings.NewReader(raw), ""); !errors.Is(err, ErrSize) {
			t.Errorf("bad bound %d: %v", len(raw), err)
		}
	}
	if _, err := Read(strings.NewReader(file("METHOD:REPLY\n"+booking(""))), ""); !errors.Is(err, ErrMethod) {
		t.Fatal(err)
	}
}

func TestFoldedTextQuotedParametersAndNestedAlarms(t *testing.T) {
	raw := "BEGIN:VEVENT\nuid:ID-1\nsummary;LANGUAGE=en:Rail\\, bus\\; ferry\\" + "\\\n next\\nplatform\n" +
		"LOCATION;ALTREP=\"https://example.com/x;a\":Pier\n\t 4\n" +
		"DTSTART;TZID=\"Europe/London\":20270508T083000\nDTEND;TZID=Europe/Paris:20270508T120000\n" +
		"BEGIN:VALARM\nSUMMARY:Ignored\nACTION:DISPLAY\nEND:VALARM\n" +
		"URL:https://example.com/trip\nATTACH:https://example.com/file\nDESCRIPTION:Private text\nEND:VEVENT"
	e := readOne(t, strings.ReplaceAll(raw, "\n", "\r\n"), "")
	if e.Problem != "" || e.Title != "Rail, bus; ferry\\next\nplatform" || e.Place != "Pier 4" || e.UID != "ID-1" ||
		e.Period.End.Sub(e.Period.Start) != 150*time.Minute || e.Period.StartZone != "Europe/London" || e.Period.EndZone != "Europe/Paris" {
		t.Fatal(e)
	}
	folded := strings.ReplaceAll(booking("DTSTART;VALUE=DATE:20270509"), "Train", "A\xe2\n \x98\x95")
	if e := readOne(t, folded, ""); e.Title != "A☕" || e.Problem != "" {
		t.Fatal(e)
	}
}

func TestUnresolvedAndRecurringEventsAreNotFlattened(t *testing.T) {
	for _, tt := range []struct {
		input string
		why   Issue
	}{
		{"DTSTART:20260331T100000\nDTEND:20260331T110000", NeedsZone},
		{"DTSTART:20260331T100001Z\nDURATION:PT1H", InexactMinute},
		{"DTSTART;TZID=Europe/Paris:20260331T100000Z\nDURATION:PT1H", InvalidZone},
		{"DTSTART;TZID=Local:20260331T100000\nDURATION:PT1H", InvalidZone},
		{"DTSTART;TZID=America/New_York:20260308T023000\nDURATION:PT1H", NonexistentTime},
		{"DTSTART;TZID=America/New_York:20261101T013000\nDURATION:PT1H", AmbiguousTime},
		{"DTSTART;VALUE=DATE:20260231", InvalidDates},
		{"DTSTART;VALUE=DATE:20260220\nDTEND:20260221T120000Z", InvalidDates},
		{"DTSTART;VALUE=DATE:20260220\nDURATION:PT1H", InvalidDuration},
		{"DTSTART:20260220T120000Z", MissingEnd},
		{"DTSTART:20260220T120000Z\nDURATION:P", InvalidDuration},
		{"DTSTART:20260220T120000Z\nDURATION:PT0S", InvalidDuration},
		{"DTSTART:20260220T120000Z\nDURATION:PT61S", InexactMinute},
		{"DTSTART:20260220T120000Z\nDURATION:P1D\nDTEND:20260221T120000Z", InvalidDuration},
		{"DTSTART:20260220T120000Z\nDURATION:P0D", InvalidDuration},
		{"DTSTART:20260220T120000Z\nDTEND:20260220T115900Z", InvalidDates},
		{"DTSTART;VALUE=DATE:20260220\nRRULE:FREQ=YEARLY", UnsupportedSeries},
		{"RECURRENCE-ID:20260220T120000Z", UnsupportedSeries},
		{"DTSTAMP:20260230T000000Z", InvalidRevision},
		{"SEQUENCE:-2", InvalidSequence}, {"SEQUENCE:2147483648", InvalidSequence},
		{"SUMMARY:second", DuplicateProperty}, {"UID:value", DuplicateProperty},
		{"LOCATION;ENCODING=BASE64:ZXhhbXBsZQ==", BadEncoding},
		{"LOCATION;ENCODING=one;ENCODING=two:unexpected", BadProperty},
	} {
		if got := readOne(t, booking(tt.input), ""); got.Problem != tt.why {
			t.Errorf("%s: got %q, want %q", tt.input, got.Problem, tt.why)
		}
	}
}

func TestCivilAndElapsedDurations(t *testing.T) {
	for _, tt := range []struct {
		duration string
		hours    int
		end      string
	}{
		{"P1D", 23, "12:00"}, {"PT24H", 24, "13:00"}, {"P1DT2H", 25, "14:00"}, {"P1W", 167, "12:00"},
	} {
		got := readOne(t, booking("DTSTART:20260307T120000\nDURATION:"+tt.duration), "America/New_York")
		if got.Problem != "" || got.Period.End.Sub(got.Period.Start) != time.Duration(tt.hours)*time.Hour || got.Period.End.Format("15:04") != tt.end {
			t.Error(got)
		}
	}
	day := readOne(t, booking("DTSTART;VALUE=DATE:20260228\nDTEND;VALUE=DATE:20260303"), "")
	if !day.Period.AllDay || day.Period.End.Sub(day.Period.Start) != 72*time.Hour {
		t.Fatal(day)
	}
	date := readOne(t, booking("DTSTART;VALUE=DATE:20260228"), "")
	if !date.Period.AllDay || date.Period.End.Sub(date.Period.Start) != 24*time.Hour {
		t.Fatal(date)
	}
}

func TestCancelNeedsOnlyIdentityAndExplicitAuthority(t *testing.T) {
	e := readOne(t, "BEGIN:VEVENT\nUID:reservation\nSEQUENCE:4\nEND:VEVENT\nMETHOD:CANCEL", "")
	if !e.Canceled || e.Problem != "" || e.Sequence != 4 {
		t.Fatal(e)
	}
	e = readOne(t, booking("STATUS:CANCELLED\nDTSTAMP:20260220T100000Z\nLAST-MODIFIED:20260220T101000Z"), "")
	if !e.Canceled || e.Modified != "20260220T101000Z" || e.Problem != "" {
		t.Fatal(e)
	}
	e = readOne(t, "BEGIN:VEVENT\nSTATUS:CANCELLED\nEND:VEVENT", "")
	if e.Problem != MissingID {
		t.Fatal(e)
	}
}

func FuzzReadCalendar(f *testing.F) {
	f.Add(file(booking("DTSTART;VALUE=DATE:20270201")))
	f.Add("BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nSUMMARY;LANGUAGE=\"\r\nEND:VCALENDAR")
	f.Fuzz(func(t *testing.T, raw string) {
		events, err := Read(strings.NewReader(raw), "UTC")
		if err != nil {
			return
		}
		if len(events) == 0 || len(events) > MaxEvents {
			t.Fatalf("%d events", len(events))
		}
		for _, e := range events {
			if e.Problem == "" && !e.Canceled && !e.Period.Start.Before(e.Period.End) {
				t.Error(e)
			}
		}
	})
}

func TestCancellationIgnoresUnusedLocation(t *testing.T) {
	cancel := func(location string) string {
		return "BEGIN:VEVENT\nUID:rail\nSEQUENCE:2\nSTATUS:CANCELLED\n" + location + "\nEND:VEVENT"
	}
	for _, location := range []string{"LOCATION:" + strings.Repeat("x", 2001), `LOCATION:bad\escape`} {
		e := readOne(t, cancel(location), "UTC")
		if e.Problem != "" || !e.Canceled || e.UID != "rail" || e.Sequence != 2 {
			t.Fatalf("cancellation with %q: %+v", location, e)
		}
		active := readOne(t, booking("DTSTART:20260331T100000Z\nDURATION:PT1H\n"+location), "UTC")
		if active.Problem != InvalidLocation {
			t.Fatalf("active event accepted %q: %+v", location, active)
		}
	}
}
