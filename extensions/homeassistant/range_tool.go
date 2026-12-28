package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	rangeTool        = id + "_sensor_range"
	maxRangeHours    = 168
	maxRangeValue    = 1e12
	maxRangePoints   = 12000
	maxRangeResponse = 3 << 20
)

var (
	errRangeInput   = errors.New("check the exact sensor ID, unit, lower or upper limit and past interval of up to 168 hours")
	errRangeTarget  = errors.New("could not verify the visible sensor, its unit or the selected appliance")
	errRangeHistory = errors.New("could not verify the selected history, check the connection or use a shorter interval")
	errRangeChanged = errors.New("the Home Assistant connection changed, request a fresh report")
)

//go:embed range_messages.json
var rangeMessageData []byte

type rangeLabels struct {
	Scope string `json:"scope"`
	Gaps  string `json:"gaps"`
	Joint string `json:"joint"`
	Hold  string `json:"hold"`
}

var rangeMessages = func() map[string]rangeLabels {
	var labels map[string]rangeLabels
	if err := json.Unmarshal(rangeMessageData, &labels); err != nil {
		panic(err)
	}
	return labels
}()

func rangeDefinition() tool {
	limit := func(description string) map[string]any {
		return map[string]any{"type": "number", "minimum": -maxRangeValue, "maximum": maxRangeValue, "description": description}
	}
	schema := obj([]string{"sensor_id", "unit"}, map[string]any{
		"sensor_id":    str("One exact visible sensor.* entity from Home Assistant. No patterns."),
		"unit":         str("Exact unit_of_measurement reported by that sensor. No conversion."),
		"lower":        limit("Lower inclusive limit supplied by the owner. Give at least one limit."),
		"upper":        limit("Upper inclusive limit supplied by the owner. Give at least one limit."),
		"appliance_id": str("Optional exact visible fan.* or switch.* entity to compare with the sensor."),
		"hours": map[string]any{"type": "integer", "minimum": 1, "maximum": maxRangeHours,
			"description": "Look back this many elapsed hours, default 24. Omit with explicit start and end."},
		"start": str("Start of an explicit historical interval. Use an RFC3339 timestamp with offset and whole seconds."),
		"end":   str("Exclusive end of the interval, with offset and whole seconds. No future times."),
		"max_hold_minutes": map[string]any{"type": "integer", "minimum": 1, "maximum": maxRangeHours * 60,
			"description": "Optionally stop carrying a numeric reading after this many minutes without another reported update."},
		"language": map[string]any{"type": "string", "enum": []string{"en", "zh-Hans", "ja"}, "description": "Language for report notes, default English."},
	})
	schema["additionalProperties"] = false
	return tool{Name: rangeTool, Description: "Measure recorded seconds below, inside and above an owner's range, with a time-weighted mean, longest excursions, local daily totals and optional overlap with a switch or fan. Report missing evidence and use only supplied thresholds in the sensor's unit. Explain results in the owner's language. Overlap cannot show causation. No device action or automation changes.", InputSchema: schema}
}

type rangeQuery struct {
	Sensor      string   `json:"sensor_id"`
	Appliance   string   `json:"appliance_id"`
	Unit        string   `json:"unit"`
	Low         *float64 `json:"lower"`
	High        *float64 `json:"upper"`
	Hours       int      `json:"hours"`
	Start       string   `json:"start"`
	End         string   `json:"end"`
	Hold        int      `json:"max_hold_minutes"`
	Language    string   `json:"language"`
	from, until time.Time
	zone        *time.Location
}

func rangeTimestamp(raw string) (time.Time, bool) {
	moment, err := time.Parse(time.RFC3339, raw)
	if err != nil || moment.Year() < 1 || moment.UTC().Year() < 1 || moment.UTC().Year() > 9999 ||
		moment.Format(time.RFC3339) != raw && moment.Format("2006-01-02T15:04:05-07:00") != raw {
		return time.Time{}, false
	}
	_, offset := moment.Zone()
	return moment.UTC(), offset >= -14*3600 && offset <= 14*3600
}

func parseRangeQuery(raw json.RawMessage, now time.Time, zone *time.Location) (rangeQuery, error) {
	q := rangeQuery{Hours: 24, Language: "en", zone: zone}
	var none rangeQuery
	if len(raw) > 4096 || !utf8.Valid(raw) || decodeStrictObject(raw, &q, 4096, false) != nil {
		return none, errRangeInput
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return none, errRangeInput
	}
	props := rangeDefinition().InputSchema["properties"].(map[string]any)
	for key, v := range fields {
		if props[key] == nil || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return none, errRangeInput
		}
	}
	if _, ok := rangeMessages[q.Language]; !ok || zone == nil || now.IsZero() {
		return none, errRangeInput
	}
	if len(q.Sensor) > 255 || !entityRE.MatchString(q.Sensor) || !strings.HasPrefix(q.Sensor, "sensor.") {
		return none, errRangeInput
	}
	if fields["appliance_id"] != nil && (len(q.Appliance) > 255 || !entityRE.MatchString(q.Appliance) ||
		!strings.HasPrefix(q.Appliance, "switch.") && !strings.HasPrefix(q.Appliance, "fan.")) {
		return none, errRangeInput
	}
	if q.Unit == "" || utf8.RuneCountInString(q.Unit) > 32 || strings.TrimSpace(q.Unit) != q.Unit || strings.IndexFunc(q.Unit, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError
	}) >= 0 {
		return none, errRangeInput
	}
	if q.Low == nil && q.High == nil || q.Low != nil && q.High != nil && *q.Low > *q.High ||
		q.Low != nil && math.Abs(*q.Low) > maxRangeValue || q.High != nil && math.Abs(*q.High) > maxRangeValue {
		return none, errRangeInput
	}
	if fields["max_hold_minutes"] != nil && (q.Hold < 1 || q.Hold > maxRangeHours*60) {
		return none, errRangeInput
	}
	if fields["start"] != nil || fields["end"] != nil {
		first, a := rangeTimestamp(q.Start)
		last, b := rangeTimestamp(q.End)
		if !a || !b || fields["hours"] != nil || !last.After(first) || last.After(now) ||
			last.Sub(first) > maxRangeHours*time.Hour {
			return none, errRangeInput
		}
		q.from, q.until = first, last
	} else {
		if q.Hours < 1 || q.Hours > maxRangeHours {
			return none, errRangeInput
		}
		q.until = now.UTC().Truncate(time.Second)
		q.from = q.until.Add(-time.Duration(q.Hours) * time.Hour)
	}
	return q, nil
}

func (a *app) sensorRange(ctx context.Context, raw json.RawMessage, now time.Time) (string, error) {
	source := a.rangeSource()
	q, err := parseRangeQuery(raw, now, source.zone)
	if err != nil {
		return "", err
	}
	history, err := source.read(ctx, q)
	if err != nil {
		return "", err
	}
	report, err := analyzeRange(ctx, q, history)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(report)
	if err != nil || len(data) > 32<<10 {
		return "", errRangeHistory
	}
	if err := source.active(ctx); err != nil {
		return "", err
	}
	return string(data), nil
}
