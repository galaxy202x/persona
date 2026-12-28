package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	_ "time/tzdata"
)

var errOutingForecast = errors.New("hourly weather data could not be verified, refresh the forecast")

const (
	outingFeedDays        = 8 // the last trip date also needs the following hour boundary
	maxOutingPoints       = outingFeedDays*24 + 2
	secondsPerHour  int64 = 3600
)

// The request varies only with the resolved city. Candidate times, limits
// and the rest of an itinerary stay in the caller's process.
func outingURL(c City) string {
	return "/v1/forecast?latitude=" + coord(c.Latitude) + "&longitude=" + coord(c.Longitude) +
		"&hourly=temperature_2m,precipitation_probability,wind_gusts_10m" +
		"&timeformat=unixtime&timezone=auto&forecast_days=8&temperature_unit=celsius&wind_speed_unit=kmh"
}

type outingPoint struct {
	temperature, precipitation, gust nullableFloat
}

type outingSeries struct {
	zone        *time.Location
	first, last int64
	points      map[int64]outingPoint
}

func parseOutingSeries(data []byte) (outingSeries, error) {
	bad := outingSeries{}
	if len(data) > 128<<10 {
		return bad, errOutingForecast
	}
	top, ok := outingFields(data, 32)
	if !ok {
		return bad, errOutingForecast
	}
	var name string
	if json.Unmarshal(top["timezone"], &name) != nil || name == "" || len(name) > 96 || name == "Local" ||
		strings.Contains(name, "..") || strings.HasPrefix(name, "/") || strings.ContainsAny(name, ":\\") {
		return bad, errOutingForecast
	}
	zone, err := time.LoadLocation(name)
	if err != nil {
		return bad, errOutingForecast
	}
	units, ok := outingFields(top["hourly_units"], 12)
	if !ok {
		return bad, errOutingForecast
	}
	for key, want := range map[string]string{"time": "unixtime", "precipitation_probability": "%", "temperature_2m": "°C", "wind_gusts_10m": "km/h"} {
		var got string
		if json.Unmarshal(units[key], &got) != nil || got != want {
			return bad, errOutingForecast
		}
	}
	h, ok := outingFields(top["hourly"], 12)
	if !ok {
		return bad, errOutingForecast
	}
	var times []int64
	if json.Unmarshal(h["time"], &times) != nil || len(times) < 2 || len(times) > maxOutingPoints {
		return bad, errOutingForecast
	}
	var temp, precip, gust []nullableFloat
	for key, values := range map[string]*[]nullableFloat{"temperature_2m": &temp, "precipitation_probability": &precip, "wind_gusts_10m": &gust} {
		if json.Unmarshal(h[key], values) != nil || len(*values) != len(times) {
			return bad, errOutingForecast
		}
	}
	s := outingSeries{zone: zone, first: times[0], last: times[len(times)-1], points: make(map[int64]outingPoint, len(times))}
	// Leave room for conversion to the city's offset at the end of the calendar.
	endLimit := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	for i, at := range times {
		// Keep gaps as gaps. Repeated local clock readings at a fall-back
		// transition have distinct increasing Unix timestamps.
		if at <= 0 || at >= endLimit || at%60 != 0 || at-s.first > maxOutingPoints*secondsPerHour ||
			(i > 0 && (at <= times[i-1] || (at-times[i-1])%secondsPerHour != 0)) {
			return bad, errOutingForecast
		}
		if (precip[i].OK && (precip[i].Value < 0 || precip[i].Value > 100)) ||
			(gust[i].OK && (gust[i].Value < 0 || gust[i].Value > 1000)) ||
			(temp[i].OK && (temp[i].Value < -150 || temp[i].Value > 100)) {
			return bad, errOutingForecast
		}
		s.points[at] = outingPoint{temperature: temp[i], precipitation: precip[i], gust: gust[i]}
	}
	return s, nil
}

// A complete JSON object may still contain mismatched units or arrays.
// Drop only that cached response. Do not evict a newer successful fetch
// or retain any of the provider's error body in connection status.
func (a *app) rejectOutingRead(path string, rd reading) {
	a.client.rejectRead(a.client.forecast+path, rd)
}

func (c *client) rejectRead(key string, rd reading) {
	c.mu.Lock()
	if cached, ok := c.cache[key]; ok && cached.at.Equal(rd.at) && bytes.Equal(cached.body, rd.body) {
		delete(c.cache, key)
	}
	c.mu.Unlock()
}

func (a *app) toolOutings(ctx context.Context, raw json.RawMessage, clock func() time.Time) (string, error) {
	q, err := parseOutingRequest(raw)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	c, err := a.resolveCity(ctx, q.city)
	if err != nil {
		return "", err
	}
	path := outingURL(c)
	rd, err := a.client.get(ctx, a.client.forecast, path, cacheFor)
	if err != nil {
		a.recordRead(rd, err)
		return "", err
	}
	series, err := parseOutingSeries(rd.body)
	if err != nil {
		a.rejectOutingRead(path, rd)
		a.recordRead(rd, err)
		return "", err
	}
	a.recordRead(rd, nil)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	cfg, _, _ := a.snapshotConfig()
	report := series.compare(q, clock(), cfg)
	report.City, report.ReadAt = clip(oneLine(c.Name), 100), rd.at.UTC()
	data, err := json.Marshal(report)
	return string(data), err
}
