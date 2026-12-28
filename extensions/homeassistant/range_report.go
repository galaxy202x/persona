package main

import (
	"context"
	"slices"
	"time"
)

type rangeDay struct {
	Date string `json:"date"`
	rangeSummary
}

type rangeExcursion struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Seconds float64   `json:"seconds"`
	Extreme float64   `json:"extreme"`
	AtStart bool      `json:"touches_start"`
	AtEnd   bool      `json:"touches_end"`
}

type rangeReport struct {
	From        time.Time       `json:"start"`
	Until       time.Time       `json:"end"`
	Zone        string          `json:"time_zone"`
	Unit        string          `json:"unit"`
	Lower       *float64        `json:"lower,omitempty"`
	Upper       *float64        `json:"upper,omitempty"`
	Hold        int             `json:"max_hold_minutes,omitempty"`
	Partial     bool            `json:"partial_coverage"`
	Total       rangeSummary    `json:"total"`
	Dates       []rangeDay      `json:"dates"`
	LongestHigh *rangeExcursion `json:"longest_above,omitempty"`
	LongestLow  *rangeExcursion `json:"longest_below,omitempty"`
	Notes       []string        `json:"notes"`
}

type rangeRun struct {
	band       int
	start, end time.Time
	extreme    float64
}

func (r *rangeRun) add(q rangeQuery, out *rangeReport, at, end time.Time, v sensorValue) {
	if v.band != rangeAbove && v.band != rangeBelow {
		r.band = rangeUnknown
		return
	}
	if r.band != v.band || !r.end.Equal(at) {
		*r = rangeRun{band: v.band, start: at, extreme: v.number}
	}
	r.end = end
	best := &out.LongestHigh
	if v.band == rangeAbove {
		r.extreme = max(r.extreme, v.number)
	} else {
		best = &out.LongestLow
		r.extreme = min(r.extreme, v.number)
	}
	span := r.end.Sub(r.start)
	if *best != nil && span <= (*best).End.Sub((*best).Start) {
		return
	}
	*best = &rangeExcursion{
		Start: r.start.In(q.zone), End: end.In(q.zone), Seconds: span.Seconds(), Extreme: r.extreme,
		AtStart: r.start.Equal(q.from), AtEnd: end.Equal(q.until),
	}
}

// Split only at a real midnight or an offset change, whichever comes
// first. When a clock rolls back into yesterday, later spans rejoin
// the same date's bucket. A skipped date contributes no elapsed time.
func rangeDayBoundary(at, end time.Time, zone *time.Location) (string, time.Time) {
	local := at.In(zone)
	year, month, day := local.Date()
	_, offset := local.Zone()
	midnight := time.Date(year, month, day+1, 0, 0, 0, 0, time.UTC).Add(-time.Duration(offset) * time.Second)
	if midnight.Before(end) {
		end = midnight
	}
	_, transition := local.ZoneBounds()
	if transition.After(at) && transition.Before(end) {
		end = transition
	}
	return local.Format(time.DateOnly), end
}

type rangeCursor struct {
	points  []rangePoint
	current rangePoint
}

func (c *rangeCursor) advance(at, end time.Time) time.Time {
	for len(c.points) > 0 && !c.points[0].at.After(at) {
		c.current = c.points[0]
		c.points = c.points[1:]
	}
	if len(c.points) > 0 && c.points[0].at.Before(end) {
		end = c.points[0].at
	}
	return end
}

// Merge the two ordered streams on real instants. Apply simultaneous
// updates together, then account for the following half-open interval.
func analyzeRange(ctx context.Context, q rangeQuery, h rangeHistory) (rangeReport, error) {
	out := rangeReport{
		From: q.from.In(q.zone), Until: q.until.In(q.zone), Zone: q.zone.String(), Unit: q.Unit,
		Lower: q.Low, Upper: q.High, Hold: q.Hold,
	}
	var total rangeTotals
	var run rangeRun
	days := map[string]*rangeTotals{}
	var dates []string
	sensor, appliance := rangeCursor{points: h.sensor}, rangeCursor{points: h.appliance}
	joint := q.Appliance != ""
	for at := q.from; at.Before(q.until); {
		if err := ctx.Err(); err != nil {
			return rangeReport{}, err
		}
		next := sensor.advance(at, q.until)
		next = appliance.advance(at, next)
		reading := q.value(sensor.current)
		if q.Hold > 0 && reading.band != rangeUnknown {
			expires := sensor.current.at.Add(time.Duration(q.Hold) * time.Minute)
			if !expires.After(at) {
				reading = sensorValue{reason: gapStale}
			} else if expires.Before(next) {
				next = expires
			}
		}
		date, next := rangeDayBoundary(at, next, q.zone)
		if !next.After(at) {
			return rangeReport{}, errRangeHistory
		}
		if days[date] == nil {
			dates = append(dates, date)
			days[date] = &rangeTotals{}
		}
		device := applianceValue(appliance.current)
		if reading.band == rangeUnknown || joint && device == deviceUnknown {
			out.Partial = true
		}
		span := next.Sub(at)
		days[date].add(span, reading, device)
		total.add(span, reading, device)
		run.add(q, &out, at, next, reading)
		at = next
	}
	if total.elapsed != q.until.Sub(q.from) {
		return rangeReport{}, errRangeHistory
	}
	slices.Sort(dates)
	for _, date := range dates {
		out.Dates = append(out.Dates, rangeDay{date, days[date].summary(joint)})
	}
	out.Total = total.summary(joint)
	labels := rangeMessages[q.Language]
	out.Notes = []string{labels.Scope}
	if out.Partial {
		out.Notes = append(out.Notes, labels.Gaps)
	}
	if joint {
		out.Notes = append(out.Notes, labels.Joint)
	}
	if q.Hold > 0 {
		out.Notes = append(out.Notes, labels.Hold)
	}
	return out, nil
}
