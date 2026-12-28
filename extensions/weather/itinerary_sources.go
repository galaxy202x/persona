package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

var errRouteSource = errors.New("Open-Meteo could not supply all itinerary forecasts")

type routePlace struct {
	Name      string  `json:"name"`
	Region    string  `json:"region,omitempty"`
	Country   string  `json:"country,omitempty"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

func routePlaces(data []byte) ([]routePlace, error) {
	if len(data) > 64<<10 {
		return nil, errBadAnswer
	}
	top, ok := outingFields(data, 16)
	if !ok {
		return nil, errBadAnswer
	}
	if top["results"] == nil {
		return nil, errNoCity
	}
	var records []json.RawMessage
	if json.Unmarshal(top["results"], &records) != nil || len(records) > 5 {
		return nil, errBadAnswer
	}
	if len(records) == 0 {
		return nil, errNoCity
	}
	var out []routePlace
	seen := map[string]bool{}
	for _, raw := range records {
		fields, ok := outingFields(raw, 48)
		var place routePlace
		if !ok || json.Unmarshal(fields["name"], &place.Name) != nil || !safeStopText(place.Name) ||
			json.Unmarshal(fields["latitude"], &place.Latitude) != nil || place.Latitude < -90 || place.Latitude > 90 ||
			json.Unmarshal(fields["longitude"], &place.Longitude) != nil || place.Longitude < -180 || place.Longitude > 180 {
			return nil, errBadAnswer
		}
		for k, dest := range map[string]*string{"admin1": &place.Region, "country": &place.Country} {
			if v := fields[k]; v != nil && (json.Unmarshal(v, dest) != nil || *dest != "" && !safeStopText(*dest)) {
				return nil, errBadAnswer
			}
		}
		place.Name = clip(oneLine(place.Name), 36)
		place.Country = clip(oneLine(place.Country), 36)
		place.Region = clip(oneLine(place.Region), 36)
		point := coord(place.Latitude) + "/" + coord(place.Longitude)
		if !seen[point] {
			seen[point] = true
			out = append(out, place)
		}
	}
	return out, nil
}

type routeReader struct {
	app       *app
	cfg       Config
	cities    []City
	cache     map[string]itinerarySource
	forecasts map[string]itinerarySource
	failure   error
	readAt    time.Time
}

func (r *routeReader) current() bool {
	cfg, cities, _ := r.app.snapshotConfig()
	return slices.Equal(cities, r.cities) && cfg.windUnit() == r.cfg.windUnit() && cfg.tempUnit() == r.cfg.tempUnit()
}

func (r *routeReader) unavailable(err error, kind string) itinerarySource {
	if errors.Is(err, errWeatherRate) {
		r.failure = errWeatherRate
		return itinerarySource{problem: "rate_limited"}
	}
	if kind == "lookup_unavailable" && errors.Is(err, errNoCity) {
		return itinerarySource{problem: "place_not_found"}
	}
	// Keep a sanitized failure for the whole read. A successful final
	// city cannot conceal a malformed or failed response for another.
	r.failure = errRouteSource
	return itinerarySource{problem: kind}
}

func (r *routeReader) fetch(ctx context.Context, stop itineraryStop) (itinerarySource, error) {
	if err := ctx.Err(); err != nil {
		return itinerarySource{}, err
	}
	if !r.current() {
		return itinerarySource{}, errItinerary
	}
	if existing, ok := r.cache[stop.locationKey()]; ok {
		return existing, nil
	}
	source, err := r.location(ctx, stop)
	if err != nil {
		return itinerarySource{}, err
	}
	r.cache[stop.locationKey()] = source
	return source, nil
}

func (r *routeReader) location(ctx context.Context, stop itineraryStop) (itinerarySource, error) {
	client := r.app.client
	city := City{Latitude: stop.lat, Longitude: stop.lon}
	if stop.city != "" {
		saved, found := cityByName(r.cities, stop.city)
		if found && !saved.lookup {
			city = saved
		} else {
			if r.failure == errWeatherRate {
				return itinerarySource{problem: "rate_limited"}, nil
			}
			path := geoURL(stop.city)
			result, err := client.get(ctx, client.geo, path, cacheFor)
			if ctx.Err() != nil {
				return itinerarySource{}, ctx.Err()
			}
			if err != nil {
				return r.unavailable(err, "lookup_unavailable"), nil
			}
			places, err := routePlaces(result.body)
			if err != nil {
				if err != errNoCity {
					client.rejectRead(client.geo+path, result)
				}
				return r.unavailable(err, "lookup_unavailable"), nil
			}
			// An unfamiliar city can have several plausible destinations.
			// Return the choices and withhold weather for that stop.
			if len(places) > 1 {
				return itinerarySource{city: stop.city, problem: "ambiguous_place", alternatives: places}, nil
			}
			hit := places[0]
			labels := []string{hit.Name}
			if hit.Region != "" {
				labels = append(labels, hit.Region)
			}
			if hit.Country != "" {
				labels = append(labels, hit.Country)
			}
			city = City{Name: strings.Join(labels, ", "), Latitude: hit.Latitude, Longitude: hit.Longitude}
		}
	}
	if !r.current() {
		return itinerarySource{}, errItinerary
	}
	if ctx.Err() != nil {
		return itinerarySource{}, ctx.Err()
	}
	path := outingURL(city)
	source, ok := r.forecasts[path]
	if !ok {
		if r.failure == errWeatherRate {
			return itinerarySource{problem: "rate_limited"}, nil
		}
		rd, err := client.get(ctx, client.forecast, path, cacheFor)
		if ctx.Err() != nil {
			return itinerarySource{}, ctx.Err()
		}
		if err != nil {
			source = r.unavailable(err, "forecast_unavailable")
		} else if series, err := parseOutingSeries(rd.body); err != nil {
			r.app.rejectOutingRead(path, rd)
			source = r.unavailable(err, "invalid_forecast")
		} else {
			source = itinerarySource{series: series, readAt: rd.at}
			if rd.at.After(r.readAt) {
				r.readAt = rd.at
			}
		}
		r.forecasts[path] = source
	}
	source.city = clip(oneLine(city.Name), 80)
	return source, nil
}

func (a *app) toolItinerary(ctx context.Context, raw json.RawMessage, clock func() time.Time) (string, error) {
	q, err := parseItinerary(raw)
	if err != nil {
		return "", err
	}
	cfg, cities, _ := a.snapshotConfig()
	reader := routeReader{app: a, cfg: cfg, cities: cities,
		cache: map[string]itinerarySource{}, forecasts: map[string]itinerarySource{}}
	sources := make([]itinerarySource, 0, len(q.stops))
	for _, stop := range q.stops {
		s, err := reader.fetch(ctx, stop)
		if err != nil {
			return "", err
		}
		sources = append(sources, s)
	}
	// Capture one clock after all reads. A cached result cannot make an
	// already started stop look available on a later request.
	report, err := planItinerary(ctx, q, sources, clock(), cfg)
	if err != nil {
		return "", err
	}
	if !reader.current() {
		return "", errItinerary
	}
	if reader.failure != nil {
		a.recordRead(reading{}, reader.failure)
	} else if !reader.readAt.IsZero() {
		a.recordRead(reading{at: reader.readAt}, nil)
	}
	data, err := json.Marshal(report)
	if err != nil || len(data) > 48<<10 {
		return "", errItinerary
	}
	return string(data), nil
}
