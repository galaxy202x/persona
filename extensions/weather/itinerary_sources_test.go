package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

type itineraryTransport func(*http.Request) (*http.Response, error)

func (f itineraryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func routeApp(t *testing.T, fetch func(string, url.Values) (int, string)) *app {
	t.Helper()
	a := newApp()
	a.logf = t.Logf
	a.cities = []City{{Name: "Pinned location", Latitude: 52.52, Longitude: 13.41}}
	a.client.geo = "https://geo.example.com"
	a.client.forecast = "https://weather.example.com"
	a.client.http.Transport = itineraryTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Body != nil {
			t.Fatal("unexpected itinerary operation")
		}
		if r.URL.Path == "/v1/search" && r.URL.Host != "geo.example.com" || r.URL.Path == "/v1/forecast" && r.URL.Host != "weather.example.com" {
			t.Fatal("wrong service")
		}
		code, data := fetch(r.URL.Path, r.URL.Query())
		return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	return a
}

func TestItinerarySourcesDeduplicateCoordinatesAndKeepPrivateLabelsLocal(t *testing.T) {
	at := outingInstant(t, "2028-03-06T00:00:00Z")
	data := string(outingTestBody(t, "Europe/Berlin", at, 48, nil))
	search, forecast := 0, 0
	a := routeApp(t, func(path string, q url.Values) (int, string) {
		switch path {
		case "/v1/search":
			search++
			if !reflect.DeepEqual(q, url.Values{"name": {"Berlin"}, "count": {"5"}, "language": {"zh"}}) {
				t.Fatal(q)
			}
			return 200, `{"results":[{"name":"Berlin","country":"Germany","latitude":52.52,"longitude":13.41}]}`
		case "/v1/forecast":
			forecast++
			expected := url.Values{"latitude": {"52.5200"}, "longitude": {"13.4100"}, "hourly": {"temperature_2m,precipitation_probability,wind_gusts_10m"},
				"timeformat": {"unixtime"}, "timezone": {"auto"}, "forecast_days": {"8"}, "temperature_unit": {"celsius"}, "wind_speed_unit": {"kmh"}}
			if !reflect.DeepEqual(q, expected) {
				t.Fatalf("unexpected provider fields: %v", q)
			}
			return 200, data
		default:
			t.Fatal(path)
			return 404, ""
		}
	})
	raw := json.RawMessage(`{"stops":[
        {"city":"Pinned location","start":"2028-03-06T08:15:00Z","end":"2028-03-06T09:00:00Z","label":"Private activity"},
        {"latitude":52.52,"longitude":13.41,"start":"2028-03-06T10:15:00Z","end":"2028-03-06T11:00:00Z","transfer_minutes":30},
        {"city":"Berlin","start":"2028-03-06T12:15:00Z","end":"2028-03-06T13:00:00Z"},
        {"city":"Berlin","start":"2028-03-06T14:15:00Z","end":"2028-03-06T15:00:00Z","flex_minutes":15}],
        "max_gust_kmh":50}`)
	clock := at
	for i := range 2 {
		text, err := a.toolItinerary(t.Context(), raw, func() time.Time { return clock })
		var reply itineraryReport
		if err != nil || json.Unmarshal([]byte(text), &reply) != nil || len(reply.Stops) != 4 || reply.Stops[0].Label != "Private activity" ||
			reply.Stops[2].City != "Berlin, Germany" || reply.Stops[0].ReadAt.IsZero() || reply.Source != "Open-Meteo" {
			t.Fatal(text, err)
		}
		if i == 0 {
			if reply.Status != "unchanged" || reply.Proposed[1].Gap != 75 || reply.Stops[1].Transfer != 30 {
				t.Fatal(reply)
			}
		} else if reply.Status != "already_started" || reply.Stops[0].Original.Status != "past" {
			t.Fatal(reply)
		}
		clock = clock.Add(9 * time.Hour)
	}
	if search != 1 || forecast != 1 || a.status().State != "ok" || a.status().LastSync == nil {
		t.Fatal(search, forecast, a.status())
	}
}

func TestUnknownLocationAndIncompleteWeatherDoNotEraseOtherStops(t *testing.T) {
	at := outingInstant(t, "2028-03-06T00:00:00Z")
	clock := func() time.Time { return at }
	data := string(outingTestBody(t, "UTC", at, 36, nil))
	raw := strings.Replace(twoStops, `"city":"London"`, `"city":"Pinned location"`, 1)
	for _, problem := range []string{"ambiguous_place", "place_not_found", "lookup_unavailable", "invalid_forecast", "forecast_unavailable", "rate_limited"} {
		t.Run(problem, func(t *testing.T) {
			lookups, forecasts := 0, 0
			a := routeApp(t, func(path string, q url.Values) (int, string) {
				if path == "/v1/search" {
					lookups++
					switch problem {
					case "ambiguous_place":
						return 200, `{"results":[{"name":"First","latitude":1,"longitude":2},{"name":"Second","latitude":3,"longitude":4}]}`
					case "place_not_found":
						return 200, `{"results":[]}`
					case "lookup_unavailable":
						return 200, `{"results":[{"name":"Missing location","latitude":1}]}`
					case "rate_limited":
						return 429, "private upstream error"
					}
					return 200, `{"results":[{"name":"Paris","latitude":48.8,"longitude":2.3}]}`
				}
				forecasts++
				if q.Get("latitude") == "48.8000" {
					if problem == "forecast_unavailable" {
						return 503, "private upstream error"
					}
					return 200, strings.Replace(data, "unixtime", "private upstream error", 1)
				}
				return 200, data
			})
			text, err := a.toolItinerary(t.Context(), json.RawMessage(raw), clock)
			var r itineraryReport
			if err != nil || json.Unmarshal([]byte(text), &r) != nil || len(r.Proposed) != 0 || r.Status != "source_unavailable" ||
				r.BlockedAt != 1 || r.Stops[0].Original.Status != problem || strings.Contains(text, "private upstream") || lookups != 1 {
				t.Fatal(text, err, lookups)
			}
			if problem == "rate_limited" {
				if forecasts != 0 || r.Stops[1].Original.Status != "rate_limited" {
					t.Fatal(forecasts, text)
				}
			} else if r.Stops[1].Original.Status != "match" || r.Stops[1].Original.Values == nil {
				t.Fatal(text)
			}
			if problem == "ambiguous_place" && (len(r.Stops[0].Places) != 2 || forecasts != 1) {
				t.Fatal(forecasts, text)
			}
			wantError := problem != "ambiguous_place" && problem != "place_not_found"
			if st := a.status(); (st.State == "error") != wantError || strings.Contains(st.Error, "private upstream") || (st.LastSync == nil) != wantError {
				t.Fatal(st)
			}
			if problem == "invalid_forecast" || problem == "lookup_unavailable" {
				if _, err := a.toolItinerary(t.Context(), json.RawMessage(raw), clock); err != nil {
					t.Fatal(err)
				}
				if problem == "invalid_forecast" && forecasts != 3 || problem == "lookup_unavailable" && lookups != 2 {
					t.Fatal("bad response remained cached", forecasts, lookups)
				}
			}
		})
	}
}

func TestItineraryCancellationAndConfigurationReplacement(t *testing.T) {
	for _, mode := range []string{"before", "during", "config"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			seen := 0
			var a *app
			a = routeApp(t, func(path string, q url.Values) (int, string) {
				seen++
				if mode == "during" {
					cancel()
				}
				if mode == "config" {
					a.mu.Lock()
					a.cfg.WindUnit = "ms"
					a.mu.Unlock()
				}
				return 200, `{"results":[{"name":"Place","latitude":1,"longitude":2}]}`
			})
			if mode == "before" {
				cancel()
			}
			text, err := a.callTool(ctx, itineraryName, []byte(twoStops))
			if text != "" || err == nil || (mode != "config" && !errors.Is(err, context.Canceled)) ||
				(mode == "before" && seen != 0) || (mode != "before" && seen != 1) || a.status().LastSync != nil {
				t.Fatal(seen, text, err)
			}
		})
	}
}

func TestDuplicateCandidatesAndInvalidStopsRemainBounded(t *testing.T) {
	count := 0
	a := routeApp(t, func(path string, q url.Values) (int, string) {
		count++
		if path != "/v1/search" {
			t.Fatal("guessed an ambiguous city")
		}
		return 200, `{"results":[{"name":"City","latitude":1,"longitude":2},
            {"name":"City alias","latitude":1.0,"longitude":2.0},{"name":"Elsewhere","latitude":3,"longitude":4}]}`
	})
	for _, bad := range []string{`{"stops":[{"label":"Local only"}]}`, strings.Replace(twoStops, "London", "https://example.com", 1)} {
		if text, err := a.callTool(t.Context(), itineraryName, []byte(bad)); text != "" || !errors.Is(err, errItinerary) || count != 0 {
			t.Fatal(text, err, count)
		}
	}
	raw := strings.Replace(twoStops, "London", "Paris", 1)
	got, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"contribution":"weather","name":"weather_itinerary","args":`+raw+"}"))
	if err != nil {
		t.Fatal(err)
	}
	var report itineraryReport
	if json.Unmarshal([]byte(got.(map[string]any)["text"].(string)), &report) != nil || count != 1 || len(report.Stops[0].Places) != 2 ||
		len(report.Stops[1].Places) != 0 || report.Stops[1].SameChoices != 1 {
		t.Fatal(report, count)
	}
}
