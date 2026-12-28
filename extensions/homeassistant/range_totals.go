package main

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	rangeUnknown = iota
	rangeBelow
	rangeWithin
	rangeAbove
	rangeBandCount
)
const (
	deviceUnknown = iota
	deviceOff
	deviceOn
	deviceStateCount
)
const (
	gapLeading = iota
	gapUnavailable
	gapInvalid
	gapUnit
	gapStale
	gapCount
)

var rangeDecimal = regexp.MustCompile(`^[+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?$`)

type sensorValue struct {
	band, reason int
	number       float64
}

func (q rangeQuery) value(p rangePoint) sensorValue {
	if p.at.IsZero() {
		return sensorValue{reason: gapLeading}
	}
	state := strings.TrimSpace(p.state)
	if state == "unavailable" || state == "unknown" || state == "" {
		return sensorValue{reason: gapUnavailable}
	}
	if !rangeDecimal.MatchString(state) {
		return sensorValue{reason: gapInvalid}
	}
	number, err := strconv.ParseFloat(state, 64)
	if err != nil || math.Abs(number) > maxRangeValue {
		return sensorValue{reason: gapInvalid}
	}
	if p.unit != q.Unit {
		return sensorValue{reason: gapUnit}
	}
	result := sensorValue{band: rangeWithin, number: number}
	switch {
	case q.Low != nil && number < *q.Low:
		result.band = rangeBelow
	case q.High != nil && number > *q.High:
		result.band = rangeAbove
	}
	return result
}

func applianceValue(p rangePoint) int {
	switch p.state {
	case "on":
		return deviceOn
	case "off":
		return deviceOff
	default:
		return deviceUnknown
	}
}

type coverageGaps struct {
	Leading     float64 `json:"before_first_reading_seconds"`
	Unavailable float64 `json:"unavailable_seconds"`
	Invalid     float64 `json:"invalid_reading_seconds"`
	Unit        float64 `json:"other_or_missing_unit_seconds"`
	Stale       float64 `json:"hold_expired_seconds"`
}

type deviceTimes struct {
	On      float64 `json:"on_seconds"`
	Off     float64 `json:"off_seconds"`
	Unknown float64 `json:"unknown_seconds"`
}

type jointTimes struct {
	Below     deviceTimes `json:"below"`
	Within    deviceTimes `json:"within"`
	Above     deviceTimes `json:"above"`
	NoReading deviceTimes `json:"no_reading"`
}

type rangeSummary struct {
	Elapsed   float64      `json:"elapsed_seconds"`
	Known     float64      `json:"measured_seconds"`
	Unknown   float64      `json:"unknown_seconds"`
	Below     float64      `json:"below_seconds"`
	Within    float64      `json:"within_seconds"`
	Above     float64      `json:"above_seconds"`
	Mean      *float64     `json:"time_weighted_mean"`
	Min       *float64     `json:"minimum"`
	Max       *float64     `json:"maximum"`
	Gaps      coverageGaps `json:"missing_coverage"`
	Appliance *jointTimes  `json:"appliance,omitempty"`
}

type rangeTotals struct {
	elapsed, measured time.Duration
	bands             [rangeBandCount]time.Duration
	missing           [gapCount]time.Duration
	together          [rangeBandCount][deviceStateCount]time.Duration
	mean, min, max    float64
}

func (t *rangeTotals) add(span time.Duration, v sensorValue, device int) {
	t.elapsed += span
	t.bands[v.band] += span
	t.together[v.band][device] += span
	if v.band == rangeUnknown {
		t.missing[v.reason] += span
		return
	}
	if t.measured == 0 {
		t.min, t.max, t.mean = v.number, v.number, v.number
	} else {
		t.min = min(t.min, v.number)
		t.max = max(t.max, v.number)
		t.mean += (v.number - t.mean) * (float64(span) / float64(t.measured+span))
	}
	t.measured += span
}

func (t *rangeTotals) device(band int) deviceTimes {
	values := t.together[band]
	return deviceTimes{On: values[deviceOn].Seconds(), Off: values[deviceOff].Seconds(), Unknown: values[deviceUnknown].Seconds()}
}

func (t *rangeTotals) summary(withAppliance bool) rangeSummary {
	row := rangeSummary{
		Elapsed: t.elapsed.Seconds(), Known: t.measured.Seconds(), Unknown: t.bands[rangeUnknown].Seconds(),
		Below: t.bands[rangeBelow].Seconds(), Within: t.bands[rangeWithin].Seconds(), Above: t.bands[rangeAbove].Seconds(),
		Gaps: coverageGaps{
			Leading: t.missing[gapLeading].Seconds(), Unavailable: t.missing[gapUnavailable].Seconds(),
			Invalid: t.missing[gapInvalid].Seconds(), Unit: t.missing[gapUnit].Seconds(), Stale: t.missing[gapStale].Seconds(),
		},
	}
	if t.measured > 0 {
		mean, lo, hi := t.mean, t.min, t.max
		row.Mean, row.Min, row.Max = &mean, &lo, &hi
	}
	if withAppliance {
		row.Appliance = &jointTimes{
			Below: t.device(rangeBelow), Within: t.device(rangeWithin),
			Above: t.device(rangeAbove), NoReading: t.device(rangeUnknown),
		}
	}
	return row
}
