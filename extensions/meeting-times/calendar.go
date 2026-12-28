package main

import (
	"strings"
	"time"
	"unicode/utf8"
)

// RFC 5545 folds physical lines at 75 octets. A continuation starts with
// a space. Keep every Unicode code point intact across the fold.
func writeLine(out *strings.Builder, text string) {
	width := 0
	for _, r := range text {
		n := utf8.RuneLen(r)
		if width+n > 75 {
			out.WriteString("\r\n ")
			width = 1
		}
		out.WriteRune(r)
		width += n
	}
	out.WriteString("\r\n")
}

type calendarEvent struct {
	id, title  string
	start, end time.Time
}

func calendar(choice option, title string, now time.Time) string {
	return calendarEvents([]calendarEvent{{id: choice.Preview[:32], start: choice.Start, end: choice.End}}, title, now)
}

// This is local calendar text for explicit choices. No organizer,
// attendee, availability rule, address, alarm or external link is added.
func calendarEvents(events []calendarEvent, title string, now time.Time) string {
	escape := strings.NewReplacer("\\", "\\\\", ",", "\\,", ";", "\\;", "\r\n", "\\n", "\r", "\\n", "\n", "\\n")
	stamp := func(t time.Time) string { return t.UTC().Format("20060102T150405Z") }
	var out strings.Builder
	for _, line := range []string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Persona//Meeting Times//EN",
	} {
		writeLine(&out, line)
	}
	for _, event := range events {
		summary := title
		if event.title != "" {
			summary = event.title
		}
		for _, line := range []string{
			"BEGIN:VEVENT", "UID:" + event.id + "@persona.invalid",
			"DTSTAMP:" + stamp(now), "DTSTART:" + stamp(event.start), "DTEND:" + stamp(event.end),
			"CLASS:PRIVATE", "SUMMARY:" + escape.Replace(summary), "END:VEVENT",
		} {
			writeLine(&out, line)
		}
	}
	writeLine(&out, "END:VCALENDAR")
	return out.String()
}
