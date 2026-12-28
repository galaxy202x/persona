package travel

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const maxBuffer = 24 * 60

// Problem values are stable reason codes. The UI translates them locally.
type Problem string

const (
	Undated        Problem = "undated"
	BadDate        Problem = "invalid_date"
	Outside        Problem = "outside_trip"
	BadRange       Problem = "invalid_trip_range"
	BadClock       Problem = "invalid_clock"
	MissingZone    Problem = "missing_zone"
	BadZone        Problem = "invalid_zone"
	MissingClock   Problem = "skipped_time"
	AmbiguousClock Problem = "repeated_time"
	BadOffset      Problem = "offset_mismatch"
	Incomplete     Problem = "incomplete_times"
	Backwards      Problem = "end_before_start"
	BadBuffer      Problem = "invalid_buffer"
	Overlap        Problem = "overlap"
	Tight          Problem = "short_connection"
)

type Connection struct {
	AfterID        string  `json:"after_id"`
	AfterTitle     string  `json:"after_title"`
	Minutes        int64   `json:"minutes"`
	OverlapMinutes int64   `json:"overlap_minutes,omitempty"`
	Problem        Problem `json:"problem,omitempty"`
}

// Plan keeps civil times for display and resolved instants for comparison.
// An invalid time is never silently treated as an all-day booking.
type Plan struct {
	ID           string      `json:"id"`
	Title        string      `json:"title"`
	Kind         string      `json:"kind,omitempty"`
	Place        string      `json:"place,omitempty"`
	Cost         string      `json:"cost,omitempty"`
	Date         string      `json:"date,omitempty"`
	StartClock   string      `json:"start_time,omitempty"`
	StartZone    string      `json:"start_zone,omitempty"`
	EndDate      string      `json:"end_date,omitempty"`
	EndClock     string      `json:"end_time,omitempty"`
	EndZone      string      `json:"end_zone,omitempty"`
	AllowOverlap bool        `json:"allow_overlap,omitempty"`
	Start        time.Time   `json:"start,omitzero"`
	End          time.Time   `json:"end,omitzero"`
	Duration     int64       `json:"duration_minutes,omitempty"`
	TimeProblem  Problem     `json:"time_problem,omitempty"`
	ProblemAt    string      `json:"problem_at,omitempty"`
	Outside      bool        `json:"outside_trip,omitempty"`
	Connection   *Connection `json:"connection,omitempty"`
	created      time.Time
}

type Totals struct {
	Plans        int `json:"plans"`
	Undated      int `json:"undated"`
	DateOnly     int `json:"date_only"`
	InvalidTimes int `json:"invalid_times"`
	Outside      int `json:"outside_trip"`
	Overlaps     int `json:"overlapping_starts"`
	Tight        int `json:"short_connections"`
	Packed       int `json:"packed"`
	Bags         int `json:"packing_items"`
	Unpacked     int `json:"unpacked"`
}

type Summary struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Destination string    `json:"destination,omitempty"`
	Start       string    `json:"start,omitempty"`
	End         string    `json:"end,omitempty"`
	Zone        string    `json:"trip_zone,omitempty"`
	Enabled     bool      `json:"enabled"`
	Buffer      int       `json:"connection_min"`
	Warnings    []Problem `json:"warnings,omitempty"`
	Totals      Totals    `json:"totals"`
	Spending    Spending  `json:"spending"`
}

type Report struct {
	Summary
	Plans   []Plan
	Bags    []Bag
	tripLoc *time.Location
}

// Report is the only projection behind both tools and pages. Use departure
// dates for grouping, even when the trip crosses the international date line.
func (t *Trip) Report() Report {
	e := t.record
	r := Report{Summary: Summary{ID: e.ID, Title: e.Title, Destination: text(e, "dest"), Start: text(e, "start"),
		End: text(e, "end"), Zone: text(e, "trip_zone"), Enabled: t.Enabled()}}
	if r.End != "" && r.Start > r.End {
		r.Warnings = append(r.Warnings, BadRange)
	}
	locations := zones{}
	if r.Zone != "" {
		if loc, ok := zone(r.Zone); ok {
			locations[r.Zone] = loc
			r.tripLoc = loc
		} else {
			r.Warnings = append(r.Warnings, BadZone)
		}
	}
	if n, ok := e.Values["connection_min"].(float64); ok {
		if n < 0 || n > maxBuffer || math.Trunc(n) != n {
			r.Warnings = append(r.Warnings, BadBuffer)
		} else {
			r.Buffer = int(n)
		}
	}
	for _, src := range t.plans {
		p := r.plan(src, locations)
		r.Totals.Plans++
		switch {
		case p.TimeProblem == Undated:
			r.Totals.Undated++
		case p.TimeProblem != "":
			r.Totals.InvalidTimes++
		case p.StartClock == "":
			r.Totals.DateOnly++
		}
		if p.Outside {
			r.Totals.Outside++
		}
		r.Plans = append(r.Plans, p)
	}
	slices.SortFunc(r.Plans, func(a, b Plan) int {
		if n := emptyLast(a.Date, b.Date); n != 0 {
			return n
		}
		// A westbound flight can land before the departure clock reads
		// locally. Within a day use actual instants for all resolved stops
		// and place unresolved ones after them as a separate group.
		if a.Timed() != b.Timed() {
			if a.Timed() {
				return -1
			}
			return 1
		}
		if a.Timed() {
			if n := a.Start.Compare(b.Start); n != 0 {
				return n
			}
		}
		if n := emptyLast(a.StartClock, b.StartClock); n != 0 {
			return n
		}
		return cmp.Or(strings.Compare(a.Title, b.Title), strings.Compare(a.ID, b.ID))
	})
	r.connections()
	r.Spending = spending(e, t.unit, r.Plans)
	for _, src := range t.bags {
		bag := t.bag(src)
		r.Bags = append(r.Bags, bag)
		r.Totals.Bags++
		if bag.Packed {
			r.Totals.Packed++
		} else {
			r.Totals.Unpacked++
		}
	}
	slices.SortFunc(r.Bags, func(a, b Bag) int {
		return cmp.Or(emptyLast(a.Kind, b.Kind), strings.Compare(a.Title, b.Title), strings.Compare(a.ID, b.ID))
	})
	return r
}

func emptyLast(a, b string) int {
	if a == "" && b != "" {
		return 1
	}
	if b == "" && a != "" {
		return -1
	}
	return strings.Compare(a, b)
}

func (r *Report) plan(e *kernel.Entity, z zones) Plan {
	p := Plan{ID: e.ID, Title: e.Title, Kind: text(e, "kind"), Place: text(e, "place"), Cost: decimal(e, "cost"),
		Date: text(e, "date"), StartClock: text(e, "start_time"), EndClock: text(e, "end_time"),
		StartZone: text(e, "start_zone"), EndZone: text(e, "end_zone"), EndDate: text(e, "end_date"),
		AllowOverlap: e.Values["allow_overlap"] == true, created: e.Created}
	if p.Date == "" {
		p.TimeProblem = Undated
		return p
	}
	p.Outside = r.outside(p.Date) || (p.EndDate != "" && r.outside(p.EndDate))
	if _, ok := civil(p.Date); !ok {
		p.TimeProblem = BadDate
		return p
	}
	if p.StartClock == "" && p.EndClock == "" && p.StartZone == "" && p.EndZone == "" {
		// A DATE range stores its last included day. iCalendar uses
		// the following day as the exclusive DTEND.
		if p.EndDate != "" && (p.EndDate < p.Date || p.EndDate == "9999-12-31") {
			p.TimeProblem = BadDate
		}
		return p
	}
	if p.StartClock == "" || p.EndClock == "" {
		p.TimeProblem = Incomplete
		return p
	}
	p.StartZone = cmp.Or(p.StartZone, r.Zone)
	p.EndZone = cmp.Or(p.EndZone, p.StartZone)
	p.EndDate = cmp.Or(p.EndDate, p.Date)
	start, err := z.instant(p.Date, p.StartClock, p.StartZone)
	if err != "" {
		p.TimeProblem, p.ProblemAt = err, "start"
		return p
	}
	end, err := z.instant(p.EndDate, p.EndClock, p.EndZone)
	if err != "" {
		p.TimeProblem, p.ProblemAt = err, "end"
		return p
	}
	if !end.After(start) {
		p.TimeProblem = Backwards
		return p
	}
	p.Start, p.End = start, end
	p.Duration = (end.Unix() - start.Unix()) / 60
	// A flight can cross the date line and land on an earlier local date.
	// Only call a resolved endpoint outside when it is outside both in its
	// own zone and in the trip zone.
	p.Outside = r.outsideInterval(start, end)
	return p
}

func (r *Report) outside(day string) bool {
	return r.Start != "" && day < r.Start || r.End != "" && day > r.End
}

// outsideAt reports whether an instant falls outside the trip's civil dates,
// using the trip zone when one is set.
func (r *Report) outsideAt(at time.Time) bool {
	day := at.Format(time.DateOnly)
	if r.tripLoc != nil {
		day = at.In(r.tripLoc).Format(time.DateOnly)
	}
	return r.outside(day)
}

// outsideInterval keeps a date-line crossing inside the trip when either the
// endpoint's local date or its date in the trip zone falls within the trip.
func (r *Report) outsideInterval(start, end time.Time) bool {
	return r.outside(start.Format(time.DateOnly)) && r.outsideAt(start) ||
		r.outside(end.Format(time.DateOnly)) && r.outsideAt(end)
}

func (p Plan) Timed() bool { return p.TimeProblem == "" && p.StartClock != "" }

func (p Plan) NeedsReview() bool {
	return p.TimeProblem != "" || p.Outside || p.Connection != nil && p.Connection.Problem != ""
}

// Connection checks and delay projections use the same actual order.
// Stays marked as parallel do not consume connection time.
func (r *Report) timedSequence() []*Plan {
	var ordered []*Plan
	for i := range r.Plans {
		p := &r.Plans[i]
		if p.Timed() && !p.AllowOverlap {
			ordered = append(ordered, p)
		}
	}
	slices.SortFunc(ordered, func(a, b *Plan) int {
		return cmp.Or(a.Start.Compare(b.Start), b.End.Compare(a.End), strings.Compare(a.ID, b.ID))
	})
	return ordered
}

// Count each blocked start once against the latest outstanding finish.
// The preceding start may be nested inside a longer booking.
func (r *Report) connections() {
	var last *Plan
	for _, p := range r.timedSequence() {
		if last != nil {
			seconds := p.Start.Unix() - last.End.Unix()
			c := &Connection{AfterID: last.ID, AfterTitle: last.Title, Minutes: seconds / 60}
			switch {
			case seconds < 0:
				c.Problem = Overlap
				c.OverlapMinutes = min(-seconds/60, p.Duration)
				r.Totals.Overlaps++
			case seconds < int64(r.Buffer)*60:
				c.Problem = Tight
				r.Totals.Tight++
			}
			p.Connection = c
		}
		if last == nil || last.End.Before(p.End) {
			last = p
		}
	}
}
