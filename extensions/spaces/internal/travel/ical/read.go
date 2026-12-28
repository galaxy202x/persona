// Package ical reads the bounded subset of RFC 5545 used by one-off
// reservations. It never resolves URIs, reads files or evaluates alarms.
package ical

import (
	"bytes"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	MaxBytes  = 256 << 10
	MaxEvents = 100
	maxLine   = 16 << 10
	maxDepth  = 8
	maxLines  = 8192
)

var (
	ErrSize      = errors.New("The calendar exceeds the import limits.")
	ErrStructure = errors.New("Expected one complete iCalendar 2.0 document with at least one event.")
	ErrMethod    = errors.New("Use a published calendar, an invitation or a cancellation.")
)

type Issue string

const (
	MissingID         Issue = "missing_uid"
	BadProperty       Issue = "invalid_property"
	DuplicateProperty Issue = "duplicate_property"
	UnsupportedSeries Issue = "recurring_event"
	InvalidSequence   Issue = "invalid_sequence"
	InvalidRevision   Issue = "invalid_revision_time"
	InvalidTitle      Issue = "invalid_title"
	InvalidLocation   Issue = "invalid_location"
	InvalidDates      Issue = "invalid_dates"
	InvalidDuration   Issue = "invalid_duration"
	InvalidZone       Issue = "unsupported_zone"
	AmbiguousTime     Issue = "ambiguous_local_time"
	NonexistentTime   Issue = "nonexistent_local_time"
	NeedsZone         Issue = "floating_time_needs_zone"
	InexactMinute     Issue = "subminute_time"
	MissingEnd        Issue = "missing_end"
	BadEncoding       Issue = "unsupported_encoding"
	BadStatus         Issue = "unsupported_status"
)

type Event struct {
	Number      int
	UID         string
	Title       string
	Place       string
	Sequence    int
	Modified    string
	Canceled    bool
	Transparent bool
	Period      Period
	Problem     Issue
}

type property struct {
	value  string
	params map[string]string
}

type component struct {
	fields  map[string]property
	problem Issue
}

func (c *component) reject(p Issue) {
	if c.problem == "" {
		c.problem = p
	}
}

func (c *component) add(name string, p property) {
	switch name {
	case "RRULE", "RECURRENCE-ID", "RDATE", "EXDATE", "EXRULE":
		c.reject(UnsupportedSeries)
	case "UID", "SUMMARY", "LOCATION", "DTSTART", "DTEND", "DURATION", "SEQUENCE", "DTSTAMP", "LAST-MODIFIED", "STATUS", "TRANSP":
		if _, ok := c.fields[name]; ok {
			c.reject(DuplicateProperty)
			return
		}
		if p.params["ENCODING"] != "" || (p.params["CHARSET"] != "" && !strings.EqualFold(p.params["CHARSET"], "UTF-8")) {
			c.reject(BadEncoding)
		}
		c.fields[name] = p
	}
}

// ContentLines unfolds before decoding text. The limit is on the unfolded
// line as well as the document so a long continuation cannot grow unbounded.
func contentLines(r io.Reader) ([]string, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxBytes || bytes.Count(raw, []byte{'\n'}) > maxLines {
		return nil, ErrSize
	}
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	var out []string
	var line []byte
	flush := func() error {
		if len(line) == 0 {
			return nil
		}
		if !utf8.Valid(line) || bytes.IndexByte(line, 0) >= 0 || bytes.IndexByte(line, '\r') >= 0 {
			return ErrStructure
		}
		out = append(out, string(line))
		line = line[:0]
		return nil
	}
	for _, piece := range bytes.Split(raw, []byte{'\n'}) {
		piece = bytes.TrimSuffix(piece, []byte{'\r'})
		if len(piece) > 0 && (piece[0] == ' ' || piece[0] == '\t') {
			if len(line) == 0 {
				return nil, ErrStructure
			}
			piece = piece[1:]
		} else if err := flush(); err != nil {
			return nil, err
		}
		if len(line)+len(piece) > maxLine {
			return nil, ErrSize
		}
		line = append(line, piece...)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

// Delimiters inside a quoted parameter are part of that parameter.
func cut(s string, delim byte) (string, string, bool) {
	quoted := false
	for i := 0; i < len(s); i++ {
		if s[i] == '"' {
			quoted = !quoted
		}
		if !quoted && s[i] == delim {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func token(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func parseProperty(line string) (string, property, bool) {
	head, value, found := cut(line, ':')
	if !found {
		return "", property{}, false
	}
	key, tail, _ := strings.Cut(head, ";")
	name := strings.ToUpper(key)
	if !token(name) {
		return "", property{}, false
	}
	p := property{value: value}
	for tail != "" {
		part, rest, _ := cut(tail, ';')
		tail = rest
		k, v, ok := strings.Cut(part, "=")
		k = strings.ToUpper(k)
		if !ok || !token(k) || len(p.params) >= 32 {
			return name, p, false
		}
		if strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`) && len(v) >= 2 {
			v = v[1 : len(v)-1]
		}
		if v == "" || strings.Contains(v, `"`) {
			return name, p, false
		}
		if p.params == nil {
			p.params = map[string]string{}
		}
		if _, ok := p.params[k]; ok {
			return name, p, false
		}
		p.params[k] = v
	}
	return name, p, true
}

// Read rejects broken document boundaries. An invalid booking inside a valid
// document is reported with its one-based position so other bookings can be
// reviewed safely. Metadata after VEVENT still applies to the whole file.
func Read(r io.Reader, floating string) ([]Event, error) {
	lines, err := contentLines(r)
	if err != nil {
		return nil, err
	}
	var stack []string
	var events []component
	var current *component
	var done, version bool
	var method string
	for _, line := range lines {
		name, p, ok := parseProperty(line)
		if done {
			return nil, ErrStructure
		}
		if !ok {
			if current == nil || name == "BEGIN" || name == "END" {
				return nil, ErrStructure
			}
			current.reject(BadProperty)
			continue
		}
		switch name {
		case "BEGIN", "END":
			value := strings.ToUpper(p.value)
			if !token(value) || len(p.params) > 0 {
				return nil, ErrStructure
			}
			if name == "BEGIN" {
				if len(stack) == maxDepth {
					return nil, ErrSize
				}
				if (len(stack) == 0) != (value == "VCALENDAR") {
					return nil, ErrStructure
				}
				if value == "VEVENT" {
					if len(stack) != 1 {
						return nil, ErrStructure
					}
					if len(events) == MaxEvents {
						return nil, ErrSize
					}
					current = &component{fields: make(map[string]property)}
				}
				stack = append(stack, value)
			} else {
				if len(stack) == 0 || stack[len(stack)-1] != value {
					return nil, ErrStructure
				}
				if value == "VEVENT" {
					events = append(events, *current)
					current = nil
				}
				stack = stack[:len(stack)-1]
				done = len(stack) == 0
			}
		default:
			switch {
			case len(stack) == 0:
				return nil, ErrStructure
			case len(stack) == 1:
				switch name {
				case "VERSION":
					if version || p.value != "2.0" {
						return nil, ErrStructure
					}
					version = true
				case "METHOD":
					if method != "" {
						return nil, ErrStructure
					}
					method = strings.ToUpper(p.value)
					switch method {
					case "PUBLISH", "REQUEST", "CANCEL":
					default:
						return nil, ErrMethod
					}
				}
			case len(stack) == 2 && current != nil:
				current.add(name, p)
			}
		}
	}
	if !done || !version || len(events) == 0 {
		return nil, ErrStructure
	}
	out := make([]Event, len(events))
	locs := locations{}
	for i, c := range events {
		out[i] = c.event(i+1, method, floating, locs)
	}
	return out, nil
}

func unescape(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			if i == len(s) {
				return "", false
			}
			switch s[i] {
			case 'n', 'N':
				b.WriteByte('\n')
				continue
			case '\\', ',', ';':
			default:
				return "", false
			}
		}
		if s[i] < 32 && s[i] != '\t' || s[i] == 127 {
			return "", false
		}
		b.WriteByte(s[i])
	}
	return b.String(), true
}

func (c *component) event(index int, method, floating string, locs locations) Event {
	v := func(name string) string { return c.fields[name].value }
	uid, ok := unescape(v("UID"))
	e := Event{Number: index, UID: uid}
	if !ok || strings.TrimSpace(uid) == "" || strings.TrimSpace(uid) != uid || strings.ContainsAny(uid, "\n\t") || len(uid) > 512 {
		c.reject(MissingID)
	}
	if p, exists := c.fields["SEQUENCE"]; exists {
		n, err := strconv.ParseUint(p.value, 10, 31)
		if err != nil {
			c.reject(InvalidSequence)
		}
		e.Sequence = int(n)
	}
	for _, key := range []string{"DTSTAMP", "LAST-MODIFIED"} {
		if p, exists := c.fields[key]; exists {
			if !validStamp(p.value) {
				c.reject(InvalidRevision)
			}
			e.Modified = p.value
		}
	}
	status := strings.ToUpper(v("STATUS"))
	switch status {
	case "", "TENTATIVE", "CONFIRMED", "CANCELLED":
	default:
		c.reject(BadStatus)
	}
	if method == "CANCEL" && status != "" && status != "CANCELLED" {
		c.reject(BadStatus)
	}
	e.Canceled = method == "CANCEL" || status == "CANCELLED"
	switch strings.ToUpper(v("TRANSP")) {
	case "TRANSPARENT":
		e.Transparent = true
	case "", "OPAQUE":
	default:
		c.reject(BadStatus)
	}
	title, valid := unescape(v("SUMMARY"))
	e.Title = strings.TrimSpace(title)
	if !e.Canceled && (!valid || e.Title == "" || utf8.RuneCountInString(e.Title) > 200) {
		c.reject(InvalidTitle)
	}
	place, valid := unescape(v("LOCATION"))
	e.Place = strings.TrimSpace(place)
	if !valid || utf8.RuneCountInString(e.Place) > 2000 {
		if e.Canceled {
			// A cancellation does not write a location, so a malformed one
			// must not drop the cancellation itself.
			e.Place = ""
		} else {
			c.reject(InvalidLocation)
		}
	}
	if !e.Canceled && c.problem == "" {
		period, problem := readPeriod(c.fields, floating, locs)
		if problem != "" {
			c.reject(problem)
		}
		e.Period = period
	}
	e.Problem = c.problem
	return e
}
