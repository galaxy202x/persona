package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func tripQuery(t *testing.T, text string) itineraryRequest {
	t.Helper()
	q, err := parseItinerary(json.RawMessage(text))
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func tripWeather(t *testing.T, zone string, at time.Time, n int, changes func(map[string][]any)) itinerarySource {
	t.Helper()
	data := outingTestBody(t, zone, at, n, changes)
	s, err := parseOutingSeries(data)
	if err != nil {
		t.Fatal(err)
	}
	return itinerarySource{series: s, readAt: at.Add(-time.Minute)}
}

const twoStops = `{"max_precipitation_percent":40,"stops":[
    {"city":"Paris","start":"2028-03-06T10:00:00+01:00","end":"2028-03-06T11:00:00+01:00","flex_minutes":60},
    {"city":"London","start":"2028-03-06T11:00:00Z","end":"2028-03-06T12:00:00Z","flex_minutes":60}
]}`

func TestJointSearchKeepsTheTransferEvenWhenTheLocalBestStartsConflict(t *testing.T) {
	q := tripQuery(t, twoStops)
	at := outingInstant(t, "2028-03-06T00:00:00Z")
	first := tripWeather(t, "Europe/Paris", at, 25, func(h map[string][]any) {
		h["precipitation_probability"][9] = 35
		h["precipitation_probability"][10] = 90
		h["precipitation_probability"][11] = 5
	})
	second := tripWeather(t, "Europe/London", at, 25, func(h map[string][]any) {
		h["precipitation_probability"][11] = 5
		h["precipitation_probability"][12] = 90
		h["precipitation_probability"][13] = 90
	})
	result, err := planItinerary(t.Context(), q, []itinerarySource{first, second}, at, Config{})
	if err != nil || result.Status != "adjusted" || result.OriginalMatches != 0 || len(result.Proposed) != 2 ||
		result.Moved != 2 || result.TotalShift != 120 || result.Stops[0].Matches != 2 || result.Stops[1].Matches != 1 ||
		result.Stops[1].Transfer != 60 || result.Proposed[1].Gap != 60 {
		t.Fatal(result, err)
	}
	if a, b := result.Proposed[0], result.Proposed[1]; a.Shift != -60 || b.Shift != -60 ||
		a.Start.Format(time.RFC3339) != "2028-03-06T09:00:00+01:00" || b.Start.Format(time.RFC3339) != "2028-03-06T10:00:00Z" ||
		a.End.After(b.Start) || a.Values.Precipitation != 35 {
		t.Fatal(a, b)
	}
	// Restrict the first place to the later opening. Each stop still
	// has a match, yet neither allowed gap can connect these two choices.
	first.series.points[at.Add(9*time.Hour).Unix()] = outingPoint{}
	none, err := planItinerary(t.Context(), q, []itinerarySource{first, second}, at, Config{})
	if err != nil || none.Status != "transfer_conflict" || none.BlockedAt != 2 || len(none.Proposed) != 0 ||
		none.Stops[0].Matches != 1 || none.Stops[1].Matches != 1 || none.Conflict == nil ||
		none.Conflict.Gap != -60 || none.Conflict.Required != 60 || none.Conflict.Shortfall != 120 {
		t.Fatal(none, err)
	}
}

func TestFixedScheduleAndExplicitFlexibilityModes(t *testing.T) {
	at := outingInstant(t, "2028-03-06T00:00:00Z")
	source := tripWeather(t, "UTC", at, 30, func(h map[string][]any) {
		h["precipitation_probability"][10] = 25
		h["precipitation_probability"][11] = 1
		h["precipitation_probability"][12] = 2
	})
	q := tripQuery(t, twoStops)
	other := tripWeather(t, "UTC", at, 30, func(h map[string][]any) {
		h["precipitation_probability"][12] = 2
		h["precipitation_probability"][13] = 70
	})
	sources := []itinerarySource{source, other}
	closest, err := planItinerary(t.Context(), q, sources, at, Config{})
	if err != nil || closest.Status != "unchanged" || closest.OriginalMatches != 2 || closest.Moved != 0 || closest.TotalShift != 0 {
		t.Fatal(closest, err)
	}
	q.mode = "drier"
	better, err := planItinerary(t.Context(), q, sources, at, Config{})
	if err != nil || better.Status != "adjusted" || better.TotalShift != 60 || better.Proposed[0].Shift != -60 ||
		better.Proposed[1].Shift != 0 {
		t.Fatal(better, err)
	}
	relaxed := tripQuery(t, strings.Replace(twoStops, `"city":"London"`, `"city":"London","transfer_minutes":0`, 1))
	relaxed.mode = "drier"
	shifted, err := planItinerary(t.Context(), relaxed, sources, at, Config{})
	if err != nil || shifted.Proposed[0].Shift != 60 || shifted.Proposed[1].Shift != 0 || shifted.Proposed[1].Gap != 0 {
		t.Fatal(shifted, err)
	}
}

func TestRouteDateBoundariesPastStopsAndMissingEvidence(t *testing.T) {
	at := outingInstant(t, "2028-03-06T00:00:00Z")
	base := tripQuery(t, twoStops)
	good := tripWeather(t, "UTC", at, 48, nil)
	bad := tripWeather(t, "UTC", at, 48, func(h map[string][]any) {
		for i := 8; i <= 14; i++ {
			h["temperature_2m"][i] = nil
		}
	})
	for _, tc := range []struct {
		second itinerarySource
		status string
	}{
		{bad, "insufficient_forecast"},
		{itinerarySource{problem: "ambiguous_place"}, "source_unavailable"},
		{tripWeather(t, "UTC", at, 5, nil), "insufficient_forecast"},
		{tripWeather(t, "UTC", at, 48, func(h map[string][]any) {
			for i := range h["precipitation_probability"] {
				h["precipitation_probability"][i] = 90
			}
		}), "no_match"},
	} {
		r, err := planItinerary(t.Context(), base, []itinerarySource{good, tc.second}, at, Config{})
		if err != nil || r.Status != tc.status || r.BlockedAt != 2 || len(r.Proposed) != 0 || r.OriginalMatches != 1 ||
			r.Stops[0].Original.Values == nil || r.Stops[1].Matches != 0 {
			t.Fatal(tc.status, r, err)
		}
	}
	partlyStarted, err := planItinerary(t.Context(), base, []itinerarySource{good, good}, at.Add(9*time.Hour+time.Minute), Config{})
	if err != nil || partlyStarted.Status != "already_started" || len(partlyStarted.Proposed) > 0 ||
		partlyStarted.Stops[0].Considered != 0 || partlyStarted.Stops[1].Matches == 0 {
		t.Fatal(partlyStarted, err)
	}
	nearMidnight := tripQuery(t, `{"stops":[{"latitude":0,"longitude":0,"start":"2028-03-07T00:15:00Z","end":"2028-03-07T01:15:00Z","flex_minutes":60}]}`)
	r, err := planItinerary(t.Context(), nearMidnight, []itinerarySource{good}, at, Config{})
	if err != nil || r.Stops[0].Considered != 6 || r.Proposed[0].Shift != 0 {
		t.Fatal(r, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := planItinerary(ctx, base, []itinerarySource{good, good}, at, Config{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestTravelDuringTheRepeatedHourPreservesElapsedDurationsAndDisplayUnits(t *testing.T) {
	at := outingInstant(t, "2028-11-05T00:00:00Z")
	q := tripQuery(t, `{"stops":[
        {"city":"First","start":"2028-11-05T01:15:00-04:00","end":"2028-11-05T01:15:00-05:00"},
        {"city":"Second","start":"2028-11-05T06:45:00Z","end":"2028-11-05T07:45:00Z"}]}`)
	locations := []itinerarySource{tripWeather(t, "America/New_York", at, 24, nil), tripWeather(t, "Asia/Kathmandu", at, 24, nil)}
	r, err := planItinerary(t.Context(), q, locations, at, Config{TemperatureUnit: "fahrenheit", WindUnit: "ms"})
	if err != nil || r.Status != "unchanged" || len(r.Proposed) != 2 || r.GustUnit != "m/s" || r.TemperatureUnit != "°F" {
		t.Fatal(r, err)
	}
	a, b := r.Proposed[0], r.Proposed[1]
	if a.End.Sub(a.Start) != time.Hour || a.Start.Format("15:04-07:00") != "01:15-04:00" || a.End.Format("15:04-07:00") != "01:15-05:00" ||
		b.Start.Format("15:04-07:00") != "12:30+05:45" || b.Gap != 30 || a.Hours != 2 || a.Values.Gust != 5 || math.Abs(a.Values.Low-59) > 1e-9 {
		t.Fatal(a, b)
	}
}

func TestItineraryStrictInputRejectsOverlapsUnknownKeysAndBadTransfers(t *testing.T) {
	valid := `"city":"First","start":"2028-03-06T10:00:00Z","end":"2028-03-06T11:00:00Z"`
	for _, text := range []string{
		"", "null", `{}`, `{"stops":[]}`, twoStops + "{}",
		strings.Replace(twoStops, "40", "101", 1),
		strings.Replace(twoStops, `"stops"`, `"mode":"fast","stops"`, 1),
		strings.Replace(twoStops, `"stops"`, `"min_c":10,"max_c":2,"stops"`, 1),
		strings.Replace(twoStops, `"stops"`, `"limit":2,"stops"`, 1),
		strings.Replace(twoStops, `"city":"London"`, `"city":"London","transfer_minutes":61`, 1),
		strings.Replace(twoStops, `"city":"London"`, `"city":"London","transfer_minutes":-1`, 1),
		strings.Replace(twoStops, `11:00:00Z`, `09:50:00Z`, 1),
		strings.Replace(twoStops, `"city":"Paris"`, `"city":"https://example.com/place"`, 1),
		strings.Replace(twoStops, `"city":"Paris"`, `"city":"Paris","transfer_minutes":0`, 1),
		strings.Replace(twoStops, `"city":"Paris"`, `"latitude":-91,"longitude":0`, 1),
		strings.Replace(twoStops, `"city":"Paris"`, `"latitude":45`, 1),
		strings.Replace(twoStops, `"city":"Paris"`, `"latitude":45,"city":"Paris"`, 1),
		strings.Replace(twoStops, `"flex_minutes":60`, `"flex_minutes":20`, 1),
		strings.Replace(twoStops, `"flex_minutes":60`, `"flex_minutes":195`, 1),
		strings.Replace(twoStops, `"city"`, `"City"`, 1),
		strings.Replace(twoStops, `"city"`, `"city":"A","city"`, 1),
		`{"stops":[{` + valid + `,"label":null}]}`,
	} {
		if _, err := parseItinerary([]byte(text)); !errors.Is(err, errItinerary) {
			t.Error("accepted invalid request", text)
		}
	}
	var stops []string
	for i := 0; i < 7; i++ {
		stops = append(stops, fmt.Sprintf(`{"city":"Place %d","start":"2028-03-01T%02d:00:00Z","end":"2028-03-01T%02d:00:00Z"}`, i, i, i+1))
	}
	if _, err := parseItinerary([]byte(`{"stops":[` + strings.Join(stops, ",") + `]}`)); err == nil {
		t.Fatal("accepted seven places")
	}
}

// Enumerate small complete travel plans independently of the prefix
// optimizer. This checks that an initially expensive choice stays
// available when a later transfer eliminates all cheaper arrivals.
func TestItineraryChoiceMatchesSmallCompleteEnumeration(t *testing.T) {
	start := outingInstant(t, "2028-02-29T08:00:00Z")
	for _, mode := range []string{"closest", "drier"} {
		for seed := range 10 {
			var groups [][]routeChoice
			var budgets []int
			for i := range 4 {
				var group []routeChoice
				at := start.Add(time.Duration(i) * 90 * time.Minute)
				for j, delta := range []int{-15, 0, 15} {
					if (seed+i*3+j*2)%7 == 0 {
						continue
					}
					begin := at.Add(time.Duration(delta) * time.Minute)
					rain := float64((seed + 9*i + 7*j) % 26)
					wind := float64((2*seed + 3*i + 4*j) % 16)
					row := outingChoice{Number: i + 1, Start: begin, End: begin.Add(time.Hour), Status: "match", rawGust: wind,
						Values: &outingValues{Precipitation: rain, Gust: wind}}
					group = append(group, routeChoice{outingChoice: row, Shift: delta})
				}
				groups = append(groups, group)
				budgets = append(budgets, 15*(1+(i+seed)%2))
			}
			frontier := []routePath{{}}
			for i, choices := range groups {
				frontier = connectStops(frontier, choices, budgets[i], mode)
			}
			var chosen []int
			if len(frontier) > 0 {
				best := frontier[0]
				for _, path := range frontier[1:] {
					if path.betterThan(best, mode) {
						best = path
					}
				}
				for _, c := range best.stops {
					chosen = append(chosen, c.Shift)
				}
			}
			var want, cost []int
			var inspect func([]routeChoice)
			inspect = func(path []routeChoice) {
				i := len(path)
				if i < len(groups) {
					for _, next := range groups[i] {
						if i > 0 && next.Start.Sub(path[i-1].End) < time.Duration(budgets[i])*time.Minute {
							continue
						}
						inspect(append(path, next))
					}
					return
				}
				minutes, moves, rain, wind := 0, 0, 0, 0
				var sequence []int
				for _, stop := range path {
					minutes += int(math.Abs(float64(stop.Shift)))
					if stop.Shift != 0 {
						moves++
					}
					rain += int(stop.Values.Precipitation)
					wind += int(stop.Values.Gust)
					sequence = append(sequence, stop.Shift)
				}
				key := []int{minutes, moves, rain, wind}
				if mode == "drier" {
					key = []int{rain, wind, minutes, moves}
				}
				key = append(key, sequence...)
				if cost == nil || slices.Compare(key, cost) < 0 {
					cost, want = key, sequence
				}
			}
			inspect(nil)
			if !reflect.DeepEqual(chosen, want) {
				t.Error(mode, seed, chosen, want)
			}
		}
	}
}
