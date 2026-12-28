package main

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"
)

const (
	busyTool            = "meetingtimes_import_busy"
	maxBusyBytes        = 64 << 10
	maxBusyComponents   = 128
	maxPublishedPeriods = 256
	maxBusyZones        = 16
)

var (
	errBusyFormat = errors.New("busy_format")
	errBusyLimit  = errors.New("busy_limit")
	errBusySeries = errors.New("busy_recurrence")
	errBusyClock  = errors.New("busy_clock")
	errBusyRange  = errors.New("busy_range")
)

type busyInput struct {
	Calendar string `json:"icalendar"`
	Zone     string `json:"zone"`
	From     string `json:"from"`
	Days     int    `json:"days,omitempty"`
	Join     int    `json:"join_gap_minutes,omitempty"`
}

type busyReport struct {
	Dates              []busyDate   `json:"dates"`
	NoElapsedWindow    bool         `json:"no_elapsed_window,omitempty"`
	PublishedSeconds   int64        `json:"published_window_seconds"`
	Zone               string       `json:"zone"`
	From               string       `json:"from"`
	Through            string       `json:"through"`
	Join               int          `json:"join_gap_minutes"`
	WindowMinutes      int          `json:"window_minutes"`
	PublishedMinutes   int          `json:"published_window_minutes"`
	PartialPublication bool         `json:"free_busy_window_incomplete,omitempty"`
	Events             int          `json:"events"`
	Canceled           int          `json:"cancelled_events"`
	Transparent        int          `json:"transparent_events"`
	Instants           int          `json:"instant_events"`
	AllDay             int          `json:"all_day_events"`
	Floating           int          `json:"floating_events"`
	FreeBusy           int          `json:"free_busy_components"`
	Periods            int          `json:"published_periods"`
	Free               int          `json:"free_periods"`
	Outside            int          `json:"outside_window"`
	Clipped            int          `json:"clipped_intervals"`
	Rounded            int          `json:"outward_rounded_intervals"`
	Segments           int          `json:"segments"`
	BusyMinutes        int          `json:"busy_minutes"`
	AddedMinutes       int          `json:"additional_minutes"`
	ReservedMinutes    int          `json:"reserved_minutes"`
	TooMany            bool         `json:"too_many_intervals"`
	Participant        *participant `json:"participant,omitempty"`
}

type busyReader struct {
	result          busyReport
	home            *time.Location
	zones           map[string]*time.Location
	windows         []interval
	dates           []importDate
	busy, published []interval
}

func (r *busyReader) include(span interval) {
	var covered int64
	rounded := false
	for _, window := range r.windows {
		clipped, ok := intersection(span, window)
		if !ok {
			continue
		}
		covered += clipped.end - clipped.start
		// Availability is minute-grained. Never expose part of an
		// occupied minute as free, including before the Unix epoch.
		start := time.Unix(clipped.start, 0).Truncate(time.Minute).Unix()
		end := time.Unix(clipped.end, 0).Truncate(time.Minute).Unix()
		if end < clipped.end {
			end += 60
		}
		rounded = rounded || start != clipped.start || end != clipped.end
		r.busy = append(r.busy, interval{start, end})
	}
	if covered == 0 {
		r.result.Outside++
	} else if covered < span.end-span.start {
		r.result.Clipped++
	}
	if rounded {
		r.result.Rounded++
	}
}

func combineBusy(spans []interval, gap int) ([]interval, int) {
	slices.SortFunc(spans, func(a, b interval) int { return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(a.end, b.end)) })
	merged := spans[:0]
	var seconds int64
	for _, part := range spans {
		if len(merged) > 0 {
			prior := &merged[len(merged)-1]
			if part.start-prior.end <= int64(gap)*60 {
				if part.end > prior.end {
					seconds += part.end - prior.end
					prior.end = part.end
				}
				continue
			}
		}
		merged = append(merged, part)
		seconds += part.end - part.start
	}
	return merged, int(seconds / 60)
}

func (r *busyReader) finish() busyReport {
	out := r.result
	published, _ := combineBusy(r.published, 0)
	exact, occupied := combineBusy(r.busy, 0)
	merged, reserved := r.joinSelected(exact)
	r.dailyBreakdown(&out, published, exact, merged)
	if out.WindowMinutes == 0 {
		out.NoElapsedWindow = true
		return out
	}
	out.BusyMinutes, out.ReservedMinutes, out.AddedMinutes = occupied, reserved, reserved-occupied
	out.Segments = len(merged)
	if len(merged) > maxBusyPeriods {
		out.TooMany = true
		return out
	}
	p := participant{Zone: out.Zone}
	for _, hold := range merged {
		p.Busy = append(p.Busy, busyPeriod{
			Start: time.Unix(hold.start, 0).UTC().Format(time.RFC3339),
			End:   time.Unix(hold.end, 0).UTC().Format(time.RFC3339),
		})
	}
	out.Participant = &p
	return out
}

func convertBusy(ctx context.Context, raw []byte) (busyReport, error) {
	var none busyReport
	if err := ctx.Err(); err != nil {
		return none, err
	}
	q := busyInput{Days: 7}
	// One decoded byte can occupy six bytes in an escaped JSON string.
	if _, err := decodeBoundedInput(raw, &q, 6*maxBusyBytes+2048); err != nil {
		return none, errBusyFormat
	}
	if len(q.Calendar) > maxBusyBytes {
		return none, errBusyLimit
	}
	from, ok := civil(q.From)
	if !ok || q.Days < 1 || q.Days > maxDates || q.Join < 0 || q.Join > 60 {
		return none, errBusyRange
	}
	until := from.AddDate(0, 0, q.Days)
	if until.Year() >= 9999 {
		return none, errBusyRange
	}
	loc, err := namedZone(q.Zone)
	if err != nil {
		return none, err
	}
	r := busyReader{home: loc, zones: map[string]*time.Location{q.Zone: loc}}
	r.result = busyReport{Zone: q.Zone, From: q.From, Through: until.AddDate(0, 0, -1).Format(time.DateOnly), Join: q.Join}
	if err := r.selectDates(from, until); err != nil {
		return none, err
	}
	if err := r.calendar(ctx, q.Calendar); err != nil {
		return none, err
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	return r.finish(), nil
}
