package main

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	itineraryName  = "weather_itinerary"
	maxRoutePlaces = 6
	maxRouteStops  = 12
	routeStep      = 15
	maxShift       = 180
)

var errItinerary = errors.New("supply 1 to 12 ordered stops in up to six locations, exact timestamps, valid preferences and feasible transfer times")

type itineraryRequest struct {
	stops  []itineraryStop
	limits outingLimits
	mode   string
}

type itineraryStop struct {
	city, label    string
	lat, lon       float64
	window         outingInterval
	flex, transfer int
}

func (s itineraryStop) locationKey() string {
	if s.city != "" {
		return "name/" + s.city
	}
	return "point/" + coord(s.lat) + "/" + coord(s.lon)
}

func safeStopText(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 160 && strings.IndexFunc(s, func(c rune) bool {
		return c == utf8.RuneError || unicode.IsControl(c) || unicode.In(c, unicode.Cf, unicode.Zl, unicode.Zp)
	}) < 0
}

func parseStop(raw json.RawMessage, previous *itineraryStop) (itineraryStop, bool) {
	var s itineraryStop
	fields, ok := outingFields(raw, 8)
	if !ok {
		return s, false
	}
	for key, value := range fields {
		switch key {
		case "city":
			if json.Unmarshal(value, &s.city) != nil || !safeStopText(s.city) || strings.ContainsAny(s.city, "/\\?#@") {
				return s, false
			}
			s.city = strings.TrimSpace(s.city)
		case "latitude":
			if json.Unmarshal(value, &s.lat) != nil || s.lat < -90 || s.lat > 90 {
				return s, false
			}
		case "longitude":
			if json.Unmarshal(value, &s.lon) != nil || s.lon < -180 || s.lon > 180 {
				return s, false
			}
		case "label":
			if json.Unmarshal(value, &s.label) != nil || !safeStopText(s.label) || utf8.RuneCountInString(s.label) > 80 {
				return s, false
			}
			s.label = strings.TrimSpace(s.label)
		case "start", "end":
			// Parsed below once both required properties are available.
		case "flex_minutes":
			if json.Unmarshal(value, &s.flex) != nil || s.flex < 0 || s.flex > maxShift || s.flex%routeStep != 0 {
				return s, false
			}
		case "transfer_minutes":
			if previous == nil || json.Unmarshal(value, &s.transfer) != nil || s.transfer < 0 || s.transfer > 1440 {
				return s, false
			}
		default:
			return s, false
		}
	}
	coordinates := fields["latitude"] != nil && fields["longitude"] != nil
	if s.city == "" && !coordinates || s.city != "" && (fields["latitude"] != nil || fields["longitude"] != nil) {
		return s, false
	}
	start, a := outingClock(fields["start"])
	end, b := outingClock(fields["end"])
	if !a || !b || start.Year() >= 9999 || end.Year() >= 9999 || !end.After(start) || end.Unix()-start.Unix() > maxOutingHours*secondsPerHour {
		return s, false
	}
	s.window = outingInterval{start, end}
	if previous != nil {
		gap := (start.Unix() - previous.window.end.Unix()) / 60
		if gap < 0 || gap < int64(s.transfer) {
			return s, false
		}
		if fields["transfer_minutes"] == nil {
			s.transfer = int(gap)
		}
	}
	return s, true
}

func parseItinerary(raw json.RawMessage) (itineraryRequest, error) {
	var none itineraryRequest
	if len(raw) > 16<<10 || !utf8.Valid(raw) {
		return none, errItinerary
	}
	fields, ok := outingFields(raw, 6)
	if !ok {
		return none, errItinerary
	}
	q := itineraryRequest{mode: "closest"}
	for key, value := range fields {
		switch key {
		case "stops":
			var all []json.RawMessage
			if json.Unmarshal(value, &all) != nil || len(all) < 1 || len(all) > maxRouteStops {
				return none, errItinerary
			}
			places := map[string]bool{}
			var previous *itineraryStop
			for _, entry := range all {
				stop, valid := parseStop(entry, previous)
				if !valid {
					return none, errItinerary
				}
				places[stop.locationKey()] = true
				if len(places) > maxRoutePlaces {
					return none, errItinerary
				}
				q.stops = append(q.stops, stop)
				previous = &q.stops[len(q.stops)-1]
			}
		case "mode":
			if json.Unmarshal(value, &q.mode) != nil || q.mode != "closest" && q.mode != "drier" {
				return none, errItinerary
			}
		default:
			if !setOutingLimit(&q.limits, key, value) {
				return none, errItinerary
			}
		}
	}
	if len(q.stops) == 0 || q.limits.Minimum != nil && q.limits.Maximum != nil && *q.limits.Minimum > *q.limits.Maximum {
		return none, errItinerary
	}
	return q, nil
}

func itineraryDefinition() Tool {
	base := outingDefinition().InputSchema["properties"].(map[string]any)
	stamp := map[string]any{"type": "string", "description": "Full RFC 3339 timestamp including seconds 00 and an explicit offset or Z."}
	stop := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"start", "end"},
		"properties": map[string]any{
			"city":      map[string]any{"type": "string", "minLength": 1, "maxLength": 160, "description": "Exact saved city or public city name for lookup, never an activity or hotel. Omit when supplying a coordinate pair."},
			"latitude":  map[string]any{"type": "number", "minimum": -90, "maximum": 90, "description": "Latitude to use with longitude instead of city."},
			"longitude": map[string]any{"type": "number", "minimum": -180, "maximum": 180, "description": "Longitude to use with latitude instead of city."},
			"label":     map[string]any{"type": "string", "minLength": 1, "maxLength": 80, "description": "Optional local stop label. Never sent to the weather provider."},
			"start":     stamp, "end": stamp,
			"flex_minutes": map[string]any{"type": "integer", "minimum": 0, "maximum": maxShift, "multipleOf": routeStep,
				"description": "Optional allowance earlier or later, in 15 minute steps. Default zero, suitable for a booking."},
			"transfer_minutes": map[string]any{"type": "integer", "minimum": 0, "maximum": 1440,
				"description": "Minimum gap from the preceding stop. Omit for the first stop. Defaults to the full original gap. Never shorten it without explicit information."},
		}}
	fields := map[string]any{"stops": map[string]any{"type": "array", "minItems": 1, "maxItems": maxRouteStops, "items": stop,
		"description": "Ordered, non-overlapping intervals up to 12 hours each, across up to six locations."},
		"mode": map[string]any{"type": "string", "enum": []string{"closest", "drier"}, "description": "Minimize changes by default. Drier prioritizes lower peaks across the trip."}}
	for _, k := range []string{"min_c", "max_c", "max_gust_kmh", "max_precipitation_percent"} {
		fields[k] = base[k]
	}
	return Tool{Name: itineraryName, Description: "Review forecast windows for a timed itinerary and find one feasible schedule across the chosen stops. Use supplied coordinates or explicit city names only. Respect fixed bookings and transfers. Explain incomplete forecasts and ambiguous places in the user's language. Never treat hourly probabilities as a trip probability. No travel time lookup, safety guarantees, warnings or bookings. Cite Open-Meteo.",
		InputSchema: map[string]any{"type": "object", "properties": fields, "required": []string{"stops"}, "additionalProperties": false}}
}
