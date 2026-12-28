package main

import (
	"cmp"
	"context"
	"slices"
	"time"
)

type itinerarySource struct {
	city         string
	alternatives []routePlace
	problem      string
	series       outingSeries
	readAt       time.Time
}

type itineraryRow struct {
	Number      int          `json:"number"`
	Label       string       `json:"label,omitempty"`
	City        string       `json:"city,omitempty"`
	Zone        string       `json:"time_zone,omitempty"`
	Places      []routePlace `json:"candidate_places,omitempty"`
	SameChoices int          `json:"same_candidates_as_stop,omitempty"`
	ReadAt      time.Time    `json:"read_at,omitzero"`
	Transfer    int          `json:"minimum_transfer_minutes"`
	OriginalGap int          `json:"original_gap_minutes"`
	Flex        int          `json:"flex_minutes"`
	Original    outingChoice `json:"original"`
	Considered  int          `json:"starts_considered"`
	Matches     int          `json:"matching_starts"`
	Incomplete  int          `json:"incomplete_starts"`
	Outside     int          `json:"outside_forecast"`
	Excluded    int          `json:"outside_preferences"`
}

type routeChoice struct {
	outingChoice
	Shift int `json:"shift_minutes"`
	Gap   int `json:"gap_from_previous_minutes"`
}

type transferConflict struct {
	EarliestEnd time.Time `json:"earliest_reachable_previous_end"`
	LatestStart time.Time `json:"latest_matching_start"`
	Gap         int       `json:"largest_gap_minutes"`
	Required    int       `json:"required_minutes"`
	Shortfall   int       `json:"shortfall_minutes"`
}

type itineraryReport struct {
	Conflict        *transferConflict `json:"transfer_conflict,omitempty"`
	AsOf            time.Time         `json:"as_of"`
	Source          string            `json:"source"`
	Mode            string            `json:"mode"`
	Limits          outingLimits      `json:"preferences"`
	TemperatureUnit string            `json:"temperature_unit"`
	GustUnit        string            `json:"gust_unit"`
	Status          string            `json:"status"`
	OriginalMatches int               `json:"original_matches"`
	BlockedAt       int               `json:"first_blocked_stop,omitempty"`
	Moved           int               `json:"stops_moved"`
	TotalShift      int               `json:"total_absolute_shift_minutes"`
	Stops           []itineraryRow    `json:"stops"`
	Proposed        []routeChoice     `json:"proposed,omitempty"`
}

type routePath struct {
	stops          []routeChoice
	minutes, moved int
	rain, gust     float64
}

func (p routePath) extend(c routeChoice) routePath {
	if len(p.stops) > 0 {
		c.Gap = int((c.Start.Unix() - p.stops[len(p.stops)-1].End.Unix()) / 60)
	}
	p.stops = append(slices.Clone(p.stops), c)
	if c.Shift != 0 {
		p.moved++
	}
	p.minutes += max(c.Shift, -c.Shift)
	p.rain += c.Values.Precipitation
	p.gust += c.rawGust
	return p
}

// Peak probabilities are preference scores for ranking a fixed set of
// stops. The sum is never presented as a probability for the trip.
func (p routePath) betterThan(other routePath, mode string) bool {
	weather := cmp.Or(cmp.Compare(p.rain, other.rain), cmp.Compare(p.gust, other.gust))
	change := cmp.Or(cmp.Compare(p.minutes, other.minutes), cmp.Compare(p.moved, other.moved))
	if mode == "drier" {
		change, weather = weather, change
	}
	if d := cmp.Or(change, weather); d != 0 {
		return d < 0
	}
	for i, stop := range p.stops {
		if d := stop.Start.Compare(other.stops[i].Start); d != 0 {
			return d < 0
		}
	}
	return false
}

func localDateEqual(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

func candidatesAt(number int, stop itineraryStop, source itinerarySource, now time.Time, limits outingLimits, cfg Config) (itineraryRow, []routeChoice) {
	row := itineraryRow{Number: number, Label: stop.label, City: source.city, Places: source.alternatives,
		Transfer: stop.transfer, Flex: stop.flex, ReadAt: source.readAt.UTC()}
	if source.problem != "" {
		row.Original = outingChoice{Start: stop.window.start, End: stop.window.end, Status: source.problem}
		return row, nil
	}
	series := source.series
	row.Zone = series.zone.String()
	row.Original = series.evaluate(stop.window, now, limits, cfg)
	if row.Original.Status == "past" {
		return row, nil
	}
	var matches []routeChoice
	for move := -stop.flex; move <= stop.flex; move += routeStep {
		delta := time.Duration(move) * time.Minute
		start, end := row.Original.Start.Add(delta), row.Original.End.Add(delta)
		if start.Before(now) || !localDateEqual(row.Original.Start, start) || !localDateEqual(row.Original.End, end) {
			continue
		}
		row.Considered++
		choice := row.Original
		if move != 0 {
			choice = series.evaluate(outingInterval{start, end}, now, limits, cfg)
		}
		switch choice.Status {
		case "outside_forecast":
			row.Outside++
		case "incomplete":
			row.Incomplete++
		case "outside_preferences":
			row.Excluded++
		case "match":
			row.Matches++
			choice.Number = number
			matches = append(matches, routeChoice{outingChoice: choice, Shift: move})
		}
	}
	return row, matches
}

// For one new start every feasible prefix gets the same additional
// costs. Its finish time alone constrains the following stop. Keep one
// best prefix per start and never discard a necessary earlier arrival.
func connectStops(prefixes []routePath, choices []routeChoice, transfer int, mode string) []routePath {
	var next []routePath
	for _, choice := range choices {
		best := -1
		for i, path := range prefixes {
			if n := len(path.stops); n > 0 && choice.Start.Unix()-path.stops[n-1].End.Unix() < int64(transfer)*60 {
				continue
			}
			if best < 0 || path.betterThan(prefixes[best], mode) {
				best = i
			}
		}
		if best >= 0 {
			next = append(next, prefixes[best].extend(choice))
		}
	}
	return next
}

func planItinerary(ctx context.Context, q itineraryRequest, sources []itinerarySource, now time.Time, cfg Config) (itineraryReport, error) {
	if len(q.stops) == 0 || len(q.stops) != len(sources) {
		return itineraryReport{}, errItinerary
	}
	report := itineraryReport{AsOf: now.UTC(), Source: "Open-Meteo", Limits: q.limits, Mode: q.mode,
		TemperatureUnit: cfg.tempUnit().tempLabel(), GustUnit: cfg.windUnit().windLabel()}
	frontier := []routePath{{}}
	alternatives := map[string]int{}
	for i, stop := range q.stops {
		if err := ctx.Err(); err != nil {
			return itineraryReport{}, err
		}
		row, options := candidatesAt(i+1, stop, sources[i], now, q.limits, cfg)
		if len(row.Places) > 0 {
			key := stop.locationKey()
			if previous := alternatives[key]; previous != 0 {
				row.Places = nil
				row.SameChoices = previous
			} else {
				alternatives[key] = row.Number
				row.City = clip(row.City, 80)
			}
		}
		if i > 0 {
			row.OriginalGap = int((stop.window.start.Unix() - q.stops[i-1].window.end.Unix()) / 60)
		}
		report.Stops = append(report.Stops, row)
		if row.Original.Status == "match" {
			report.OriginalMatches++
		}
		if report.BlockedAt != 0 {
			continue
		}
		previous := frontier
		frontier = connectStops(previous, options, stop.transfer, q.mode)
		if len(frontier) == 0 {
			report.BlockedAt = i + 1
			switch {
			case sources[i].problem != "":
				report.Status = "source_unavailable"
			case row.Original.Status == "past":
				report.Status = "already_started"
			case row.Matches > 0:
				report.Status = "transfer_conflict"
				// Starts are enumerated in elapsed order, and each stop
				// has a fixed duration. The first reachable end and last
				// matching start give the largest possible transfer gap.
				end := previous[0].stops[i-1].End
				start := options[len(options)-1].Start
				gap := int((start.Unix() - end.Unix()) / 60)
				report.Conflict = &transferConflict{EarliestEnd: end, LatestStart: start, Gap: gap, Required: stop.transfer, Shortfall: stop.transfer - gap}
			case row.Excluded > 0:
				report.Status = "no_match"
			default:
				report.Status = "insufficient_forecast"
			}
		}
	}
	if report.BlockedAt != 0 {
		return report, nil
	}
	best := frontier[0]
	for _, p := range frontier[1:] {
		if p.betterThan(best, q.mode) {
			best = p
		}
	}
	report.Proposed, report.TotalShift, report.Moved = best.stops, best.minutes, best.moved
	report.Status = "unchanged"
	if best.moved != 0 {
		report.Status = "adjusted"
	}
	return report, ctx.Err()
}
