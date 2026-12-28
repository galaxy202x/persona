package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxOutingChoices = 12
	maxOutingHours   = 12
	maxOutingDays    = 7
)

var errOutingInput = errors.New("choose either 1 to 12 timestamped windows or a daily search of 1 to 12 hours with valid preferences")

func outingDefinition() Tool {
	integer := func(low, high int, desc string) map[string]any {
		return map[string]any{"type": "integer", "minimum": low, "maximum": high, "description": desc}
	}
	number := func(low, high int, desc string) map[string]any {
		return map[string]any{"type": "number", "minimum": low, "maximum": high, "description": desc}
	}
	clock := map[string]any{"type": "string", "description": "RFC 3339 timestamp with explicit UTC offset or Z, on an exact minute."}
	slot := map[string]any{"type": "object", "properties": map[string]any{"start": clock, "end": clock}, "required": []string{"start", "end"}, "additionalProperties": false}
	fields := map[string]any{
		"city": map[string]any{"type": "string", "description": "Only a city name or saved city label. Omit for the default."},
		"windows": map[string]any{"type": "array", "minItems": 1, "maxItems": maxOutingChoices, "items": slot,
			"description": "Compare these specific intervals, each up to 12 elapsed hours. Omit all daily search fields."},
		"hours":                     integer(1, maxOutingHours, "Daily search duration in elapsed hours. Omit when comparing specific windows."),
		"days":                      integer(1, maxOutingDays, "Local dates to search starting today, default 3."),
		"start_hour":                integer(0, 23, "Earliest local hour to start, default 8."),
		"end_hour":                  integer(1, 24, "Latest local finish, default 20. Use 24 for midnight."),
		"min_c":                     number(-100, 80, "Minimum sampled temperature in Celsius."),
		"max_c":                     number(-100, 80, "Maximum sampled temperature in Celsius."),
		"max_gust_kmh":              number(0, 500, "Upper preference for peak gusts in km/h."),
		"max_precipitation_percent": number(0, 100, "Maximum precipitation probability for any individual overlapping hour."),
	}
	return Tool{Name: "weather_outings",
		Description: "Compare exact candidate times or find one preferred outing per day. Supply either windows or hours. Rank complete matches by lower peak hourly precipitation probability, then lower peak gust and earlier start. Explain missing periods and units in the user's language. The peak is not the chance for the entire outing. Cite Open-Meteo. Never infer safety or issue an alert.",
		InputSchema: map[string]any{"type": "object", "properties": fields, "additionalProperties": false}}
}

type outingRequest struct {
	city                     string
	hours, days, first, last int
	windows                  []outingInterval
	limits                   outingLimits
}

type outingLimits struct {
	Minimum       *float64 `json:"min_c,omitempty"`
	Maximum       *float64 `json:"max_c,omitempty"`
	Gust          *float64 `json:"max_gust_kmh,omitempty"`
	Precipitation *float64 `json:"max_precipitation_percent,omitempty"`
}

type outingInterval struct{ start, end time.Time }

// Inspect original object keys, including the individual candidate intervals.
// Ordinary struct decoding would accept a second, case-folded start or limit.
func outingFields(raw json.RawMessage, limit int) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return nil, false
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || name == "" || fields[name] != nil || len(fields) >= limit {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
			return nil, false
		}
		fields[name] = value
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return nil, false
	}
	_, err := d.Token()
	return fields, err == io.EOF
}

func outingClock(raw json.RawMessage) (time.Time, bool) {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, text)
	if err != nil || at.Year() < 1 || at.Second() != 0 || at.Nanosecond() != 0 || at.IsZero() ||
		(text != at.Format(time.RFC3339) && text != at.Format("2006-01-02T15:04:05-07:00")) {
		return time.Time{}, false
	}
	_, offset := at.Zone()
	return at, offset >= -14*3600 && offset <= 14*3600
}

func parseOutingRequest(raw json.RawMessage) (outingRequest, error) {
	invalid := outingRequest{}
	if len(raw) == 0 || len(raw) > 8<<10 || !utf8.Valid(raw) {
		return invalid, errOutingInput
	}
	fields, ok := outingFields(raw, 10)
	if !ok {
		return invalid, errOutingInput
	}
	q := outingRequest{days: 3, first: 8, last: 20}
	var daily bool
	for key, value := range fields {
		switch key {
		case "city":
			if json.Unmarshal(value, &q.city) != nil || strings.TrimSpace(q.city) == "" || len(q.city) > 160 ||
				strings.IndexFunc(q.city, unicode.IsControl) >= 0 || strings.ContainsAny(q.city, "/\\?#@") {
				return invalid, errOutingInput
			}
			q.city = strings.TrimSpace(q.city)
		case "windows":
			var items []json.RawMessage
			if json.Unmarshal(value, &items) != nil || len(items) < 1 || len(items) > maxOutingChoices {
				return invalid, errOutingInput
			}
			for _, item := range items {
				m, ok := outingFields(item, 2)
				if !ok {
					return invalid, errOutingInput
				}
				start, a := outingClock(m["start"])
				end, b := outingClock(m["end"])
				if !a || !b || !end.After(start) || end.Sub(start) > maxOutingHours*time.Hour {
					return invalid, errOutingInput
				}
				q.windows = append(q.windows, outingInterval{start, end})
			}
		case "hours", "days", "start_hour", "end_hour":
			daily = true
			dst := map[string]*int{"hours": &q.hours, "days": &q.days, "start_hour": &q.first, "end_hour": &q.last}[key]
			if json.Unmarshal(value, dst) != nil {
				return invalid, errOutingInput
			}
		case "min_c", "max_c", "max_gust_kmh", "max_precipitation_percent":
			if !setOutingLimit(&q.limits, key, value) {
				return invalid, errOutingInput
			}
		default:
			return invalid, errOutingInput
		}
	}
	if q.limits.Minimum != nil && q.limits.Maximum != nil && *q.limits.Minimum > *q.limits.Maximum {
		return invalid, errOutingInput
	}
	if len(q.windows) > 0 {
		if daily {
			return invalid, errOutingInput
		}
	} else if q.hours < 1 || q.hours > maxOutingHours || q.days < 1 || q.days > maxOutingDays ||
		q.first < 0 || q.last > 24 || q.last <= q.first {
		return invalid, errOutingInput
	}
	return q, nil
}

func setOutingLimit(limits *outingLimits, key string, value json.RawMessage) bool {
	var n float64
	if json.Unmarshal(value, &n) != nil {
		return false
	}
	switch key {
	case "min_c", "max_c":
		if n < -100 || n > 80 {
			return false
		}
		if key == "min_c" {
			limits.Minimum = &n
		} else {
			limits.Maximum = &n
		}
	case "max_gust_kmh":
		if n < 0 || n > 500 {
			return false
		}
		limits.Gust = &n
	case "max_precipitation_percent":
		if n < 0 || n > 100 {
			return false
		}
		limits.Precipitation = &n
	default:
		return false
	}
	return true
}
