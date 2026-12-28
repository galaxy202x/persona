package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func rangeInstant(t *testing.T, stamp string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func rangeNumber(value float64) *float64 { return &value }

func rangeFixture(t *testing.T) (rangeQuery, rangeHistory) {
	t.Helper()
	start := rangeInstant(t, "2028-03-07T12:00:00Z")
	q := rangeQuery{Sensor: "sensor.indoor", Unit: "°C", Appliance: "fan.study", Low: rangeNumber(20), High: rangeNumber(24),
		from: start, until: start.Add(100 * time.Minute), zone: time.UTC, Language: "en"}
	point := func(minute int, state, unit string) rangePoint {
		return rangePoint{at: start.Add(time.Duration(minute) * time.Minute), state: state, unit: unit}
	}
	return q, rangeHistory{
		sensor: []rangePoint{
			point(10, "18", "°C"), point(20, "20", "°C"), point(40, "26", "°C"), point(50, "27", "°C"),
			point(70, "unavailable", "°C"), point(80, "28", "°F"), point(90, "22", "°C"),
		},
		appliance: []rangePoint{point(0, "off", ""), point(45, "on", ""), point(65, "unknown", ""), point(90, "off", "")},
	}
}

func TestSensorRangeWeightsElapsedTimeAndKeepsJointCoverage(t *testing.T) {
	q, h := rangeFixture(t)
	report, err := analyzeRange(t.Context(), q, h)
	if err != nil {
		t.Fatal(err)
	}
	total := report.Total
	if total.Elapsed != 6000 || total.Known != 4200 || total.Unknown != 1800 || total.Below != 600 || total.Within != 1800 ||
		total.Above != 1800 || total.Mean == nil || math.Abs(*total.Mean-160.0/7) > 0.00001 || *total.Min != 18 || *total.Max != 27 {
		t.Fatal(total)
	}
	if total.Gaps.Leading != 600 || total.Gaps.Unavailable != 600 || total.Gaps.Unit != 600 || !report.Partial {
		t.Fatal(total.Gaps)
	}
	joint := total.Appliance
	if joint == nil || joint.Above.On != 1200 || joint.Above.Off != 300 || joint.Above.Unknown != 300 ||
		joint.Within.Off != 1800 || joint.Below.Off != 600 || joint.NoReading.Unknown != 1200 || joint.NoReading.Off != 600 {
		t.Fatal(joint)
	}
	if report.LongestHigh == nil || report.LongestHigh.Seconds != 1800 || report.LongestHigh.Extreme != 27 ||
		!report.LongestHigh.Start.Equal(h.sensor[2].at) || !report.LongestHigh.End.Equal(h.sensor[4].at) {
		t.Fatal(report)
	}
	data, err := json.Marshal(report)
	if err != nil || strings.Contains(string(data), q.Sensor) || strings.Contains(string(data), q.Appliance) {
		t.Fatal("raw entity leaked")
	}
}

func TestRangeUsesOnlyMeasuredTimeAndStopsCarryingOldReadings(t *testing.T) {
	q, _ := rangeFixture(t)
	q.Appliance = ""
	q.until = q.from.Add(time.Hour)
	q.Hold = 15
	h := rangeHistory{sensor: []rangePoint{
		{q.from.Add(-10 * time.Minute), "26", q.Unit},
		{q.from.Add(20 * time.Minute), "26", q.Unit},
		{q.from.Add(30 * time.Minute), "26", q.Unit},
		{q.from.Add(50 * time.Minute), "n/a", q.Unit},
		{q.until, "18", q.Unit},
	}}
	out, err := analyzeRange(t.Context(), q, h)
	if err != nil || out.Total.Known != 1800 || out.Total.Gaps.Stale != 1200 || out.Total.Gaps.Invalid != 600 ||
		out.Total.Appliance != nil || out.Total.Within != 0 || *out.Total.Mean != 26 || out.LongestHigh.Seconds != 1500 ||
		out.LongestHigh.AtStart || out.LongestHigh.AtEnd || !out.LongestHigh.Start.Equal(q.from.Add(20*time.Minute)) {
		t.Fatal(out, err)
	}
	if out.LongestLow != nil || len(out.Dates) != 1 || out.Dates[0].Known != out.Total.Known {
		t.Fatal(out)
	}
}

func TestRangeUnknownHistoryDoesNotImplyZeroOrOff(t *testing.T) {
	q, _ := rangeFixture(t)
	empty, err := analyzeRange(t.Context(), q, rangeHistory{})
	if err != nil || !empty.Partial || empty.Total.Unknown != 6000 || empty.Total.Mean != nil || empty.Total.Min != nil ||
		empty.Total.Max != nil || empty.Total.Gaps.Leading != 6000 || empty.Total.Appliance.NoReading.Unknown != 6000 {
		t.Fatal(empty, err)
	}
	h := rangeHistory{sensor: []rangePoint{{q.from, "0", q.Unit}, {q.from.Add(2 * time.Second), "-1.5", q.Unit}}}
	out, err := analyzeRange(t.Context(), q, h)
	if err != nil || out.Total.Below != 6000 || !out.Partial || out.Total.Unknown != 0 || *out.Total.Max != 0 ||
		out.Total.Appliance.Below.Unknown != 6000 || !out.LongestLow.AtStart || !out.LongestLow.AtEnd ||
		out.LongestLow.Extreme != -1.5 {
		t.Fatal(err, out)
	}
}

func TestThresholdEqualityAndSimultaneousFractionalUpdates(t *testing.T) {
	q, _ := rangeFixture(t)
	q.until = q.from.Add(2 * time.Second)
	at := func(d time.Duration) time.Time { return q.from.Add(d) }
	h := rangeHistory{
		sensor:    []rangePoint{{q.from, "20", "°C"}, {at(250 * time.Millisecond), "26", "°C"}, {at(1750 * time.Millisecond), "24", "°C"}},
		appliance: []rangePoint{{q.from, "off", ""}, {at(250 * time.Millisecond), "on", ""}, {at(1750 * time.Millisecond), "off", ""}},
	}
	out, err := analyzeRange(t.Context(), q, h)
	if err != nil || out.Partial || out.Total.Within != .5 || out.Total.Above != 1.5 ||
		out.Total.Appliance.Above.On != 1.5 || out.Total.Appliance.Within.Off != .5 ||
		out.Total.Appliance.Above.Off != 0 || *out.Total.Mean != 25 {
		t.Fatal(out, err)
	}
	q.Low = nil
	h.sensor[0].state = "-3.2e1"
	if report, err := analyzeRange(t.Context(), q, h); err != nil || report.Total.Within != .5 || *report.Total.Min != -32 {
		t.Fatal(report, err)
	}
}

func TestElapsedDailyRangesCoverOffsetChangesAndSkippedDates(t *testing.T) {
	for _, tc := range []struct {
		zone, start, end string
		labels           []string
		hours            []float64
	}{
		{"America/New_York", "2028-03-11T23:00:00-05:00", "2028-03-13T01:00:00-04:00", []string{"2028-03-11", "2028-03-12", "2028-03-13"}, []float64{1, 23, 1}},
		{"America/New_York", "2028-11-04T23:00:00-04:00", "2028-11-06T00:00:00-05:00", []string{"2028-11-04", "2028-11-05"}, []float64{1, 25}},
		{"Pacific/Apia", "2011-12-29T23:00:00-10:00", "2011-12-31T01:00:00+14:00", []string{"2011-12-29", "2011-12-31"}, []float64{1, 1}},
	} {
		q, _ := rangeFixture(t)
		zone, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		q.zone, q.from, q.until = zone, rangeInstant(t, tc.start), rangeInstant(t, tc.end)
		h := rangeHistory{sensor: []rangePoint{{q.from, "25", q.Unit}}, appliance: []rangePoint{{q.from, "on", ""}}}
		out, err := analyzeRange(t.Context(), q, h)
		if err != nil || len(out.Dates) != len(tc.hours) || out.Partial || out.LongestHigh.Seconds != q.until.Sub(q.from).Seconds() {
			t.Fatal(tc.zone, out, err)
		}
		var sum float64
		for i, row := range out.Dates {
			if row.Date != tc.labels[i] || row.Elapsed != tc.hours[i]*3600 || row.Appliance.Above.On != row.Elapsed ||
				row.Above != row.Known || *row.Mean != 25 {
				t.Fatal(i, row)
			}
			sum += row.Elapsed
		}
		if sum != out.Total.Known || out.LongestHigh.Seconds != sum {
			t.Fatal(sum, out)
		}
	}
}

func TestRangeInputUsesExplicitUnitsOffsetsAndBounds(t *testing.T) {
	now := rangeInstant(t, "2028-03-07T15:00:00.3Z")
	valid := `"sensor_id":"sensor.cool","unit":"°C","upper":0`
	q, err := parseRangeQuery(json.RawMessage("{"+valid+"}"), now, time.UTC)
	if err != nil || q.High == nil || *q.High != 0 || q.Low != nil || q.Hours != 24 || q.until.Nanosecond() != 0 || q.until.Sub(q.from) != 24*time.Hour {
		t.Fatal(q, err)
	}
	explicit := `,"start":"2028-03-01T12:00:00+01:00","end":"2028-03-01T14:00:00+02:00"`
	q, err = parseRangeQuery(json.RawMessage("{"+valid+explicit+"}"), now, time.UTC)
	if err != nil || q.until.Sub(q.from) != time.Hour {
		t.Fatal(q, err)
	}
	for _, part := range []string{
		`,"hours":0`, `,"hours":169`, `,"max_hold_minutes":0`, `,"max_hold_minutes":10081`,
		`,"upper":3`, `,"lower":1`, `,"Upper":1`, `,"lower":null`, `,"lower":-1e18`,
		`,"appliance_id":"lock.door"`, `,"appliance_id":"fan.*"`, `,"appliance_id":"fan.a,switch.b"`,
		`,"appliance_id":""`, `,"details":true`, `,"start":"2028-03-01"`, `,"end":"2028-03-01T13:00:00Z"`,
		`,"start":"2028-03-01T10:00:00Z","end":"2028-03-10T10:00:00Z"`,
		`,"start":"2028-02-01T10:00:00Z","end":"2028-03-01T10:00:00Z"`,
		`,"start":"2028-03-01T00:00:00","end":"2028-03-01T12:00:00"`, explicit + `,"hours":4`,
	} {
		if _, err := parseRangeQuery(json.RawMessage("{"+valid+part+"}"), now, time.UTC); !errors.Is(err, errRangeInput) {
			t.Fatal(part, err)
		}
	}
	for _, raw := range []string{`{}`, `null`, `{"sensor_id":"sensor.a","unit":"W"}`, `{"sensor_id":"sensor.a","lower":2}`,
		`{"sensor_id":"switch.a","unit":"W","lower":2}`, `{"sensor_id":"sensor./bad","unit":"W","upper":2}`,
		`{"sensor_id":"sensor.a","unit":"W ","upper":2}`} {
		if _, err := parseRangeQuery(json.RawMessage(raw), now, time.UTC); err == nil {
			t.Fatal(raw)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := analyzeRange(ctx, q, rangeHistory{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
