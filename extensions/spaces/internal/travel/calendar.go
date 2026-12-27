package travel

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	calendarBytes = 48 << 10
	utcStamp      = "20060102T150405Z"
)

var ErrPage = errors.New("Request a page within this trip and include the original revision when continuing.")

// CalendarPart is a self-contained iCalendar file. Offset counts input
// records, including those we could not turn into events.
type CalendarPart struct {
	Revision string `json:"revision"`
	Events   int    `json:"events"`
	Skipped  int    `json:"skipped"`
	Next     int    `json:"next_offset,omitempty"`
	Text     string `json:"icalendar,omitempty"`
}

func (t *Trip) Calendar(now time.Time, offset int, revision string) (CalendarPart, error) {
	if offset < 0 || offset > 0 && (offset >= len(t.plans) || revision == "") {
		return CalendarPart{}, ErrPage
	}
	part := CalendarPart{Revision: t.Revision()}
	if revision != "" && revision != part.Revision {
		return CalendarPart{}, ErrStale
	}
	var out strings.Builder
	out.WriteString("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Persona//Spaces//EN\r\n")
	const end = "END:VCALENDAR\r\n"
	plans := t.Report().Plans
	for i := offset; i < len(plans); i++ {
		p := plans[i]
		if p.TimeProblem != "" {
			part.Skipped++
			continue
		}
		event := t.event(now, p)
		if out.Len()+len(event)+len(end) > calendarBytes {
			if part.Events == 0 {
				return CalendarPart{}, ErrPage
			}
			part.Next = i
			break
		}
		out.WriteString(event)
		part.Events++
	}
	if part.Events > 0 {
		out.WriteString(end)
		part.Text = out.String()
	}
	return part, nil
}

func (t *Trip) calendarUID(p Plan) string {
	return digest(t.space.ID, t.record.ID, t.record.Created.UTC(), p.ID, p.created.UTC()) + "@spaces.invalid"
}

func (t *Trip) event(now time.Time, p Plan) string {
	var b strings.Builder
	b.WriteString("BEGIN:VEVENT\r\n")
	// Keep identity stable across reschedules. Do not expose owner notes,
	// packing details, booking references from other fields or costs.
	fold(&b, "UID:"+t.calendarUID(p))
	fold(&b, "DTSTAMP:"+now.UTC().Format(utcStamp))
	if p.Timed() {
		fold(&b, "DTSTART:"+p.Start.UTC().Format(utcStamp))
		fold(&b, "DTEND:"+p.End.UTC().Format(utcStamp))
	} else {
		// RFC 5545 defines a DATE without DTEND as one local day.
		fold(&b, "DTSTART;VALUE=DATE:"+strings.ReplaceAll(p.Date, "-", ""))
		if p.EndDate != "" {
			last, _ := civil(p.EndDate)
			fold(&b, "DTEND;VALUE=DATE:"+last.AddDate(0, 0, 1).Format("20060102"))
		}
	}
	fold(&b, "SUMMARY:"+calendarText(p.Title))
	if p.Place != "" {
		fold(&b, "LOCATION:"+calendarText(p.Place))
	}
	if p.AllowOverlap {
		fold(&b, "TRANSP:TRANSPARENT")
	}
	b.WriteString("END:VEVENT\r\n")
	return b.String()
}

func calendarText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\r', '\n':
			b.WriteString(`\n`)
		case '\\', ';', ',':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			if r >= 0x20 && r != 0x7f || r == '\t' {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// Fold on UTF-8 boundaries. The space that marks a continuation counts
// against its 75-octet line too.
func fold(b *strings.Builder, line string) {
	n := 0
	for _, r := range line {
		size := utf8.RuneLen(r)
		if n+size > 75 {
			b.WriteString("\r\n ")
			n = 1
		}
		b.WriteRune(r)
		n += size
	}
	b.WriteString("\r\n")
}
