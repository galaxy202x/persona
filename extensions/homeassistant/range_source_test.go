package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func rangeState(entity, value, unit, updated string) map[string]any {
	return map[string]any{
		"entity_id": entity, "state": value, "last_changed": updated,
		"attributes": map[string]any{"unit_of_measurement": unit, "friendly_name": "private display name", "unrelated": "private attribute"},
	}
}

func TestRangeHistoryReaderUsesReportedUpdatesAndExactGroups(t *testing.T) {
	q, _ := rangeFixture(t)
	stamp := func(offset int) string { return q.from.Add(time.Duration(offset) * time.Minute).Format(time.RFC3339) }
	held := rangeState(q.Sensor, "25", q.Unit, stamp(-20))
	changed := rangeState(q.Sensor, "23", q.Unit, stamp(10))
	changed["last_updated"] = stamp(40)
	fan := rangeState(q.Appliance, "on", "", stamp(20))
	raw, _ := json.Marshal([]any{[]any{fan}, []any{held, held, changed}})
	h, err := decodeRangeHistory(t.Context(), raw, q)
	if err != nil || len(h.sensor) != 2 || len(h.appliance) != 1 || !h.sensor[1].at.Equal(q.from.Add(40*time.Minute)) {
		t.Fatal(h, err)
	}
	report, err := analyzeRange(t.Context(), q, h)
	if err != nil || report.Total.Above != 2400 || report.Total.Within != 3600 ||
		report.Total.Appliance.Above.Unknown != 1200 || report.Total.Appliance.Above.On != 1200 {
		t.Fatal(report, err)
	}
	encoded, _ := json.Marshal(report)
	if strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), q.Sensor) {
		t.Fatal("leaked attributes")
	}
}

func TestRangeHistoryRejectsUnknownGroupsAndContradictions(t *testing.T) {
	q, _ := rangeFixture(t)
	start := q.from.Format(time.RFC3339)
	earlier := rangeState(q.Sensor, "23", q.Unit, start)
	later := rangeState(q.Sensor, "24", q.Unit, q.until.Format(time.RFC3339))
	other := rangeState(q.Appliance, "on", "", start)
	for _, bad := range []any{
		"invalid shape", nil, []any{nil}, []any{earlier}, []any{[]any{earlier, other}}, []any{[]any{earlier}, []any{earlier}},
		[]any{[]any{later, earlier}}, []any{[]any{earlier, rangeState(q.Sensor, "2", q.Unit, start)}},
		[]any{[]any{rangeState("sensor.elsewhere", "21", q.Unit, start)}},
		[]any{[]any{rangeState(q.Sensor, "21", q.Unit, "invalid")}},
		[]any{[]any{rangeState(q.Sensor, "21", q.Unit, q.until.Add(time.Minute).Format(time.RFC3339))}},
		[]any{[]any{map[string]any{"entity_id": q.Sensor, "last_changed": start}}},
		[]any{[]any{}, []any{}, []any{}},
	} {
		data, _ := json.Marshal(bad)
		if _, err := decodeRangeHistory(t.Context(), data, q); !errors.Is(err, errRangeHistory) {
			t.Fatal("invalid history accepted", bad, err)
		}
	}
	for _, bad := range []string{
		`[[{"entity_id":"sensor.indoor","state":"15","state":"16","last_changed":"2028-03-07T12:00:00Z"}]]`,
		`[[{"entity_id":"sensor.indoor","state":"15","State":"16","last_changed":"2028-03-07T12:00:00Z"}]]`,
		`[] []`,
	} {
		if _, err := decodeRangeHistory(t.Context(), []byte(bad), q); err == nil {
			t.Fatal(bad)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	raw, _ := json.Marshal([]any{[]any{earlier}})
	if _, err := decodeRangeHistory(ctx, raw, q); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func rangeServer(t *testing.T, mode string) (*app, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	const key = "fixture-only"
	const first = "2020-01-01T00:00:00Z"
	const last = "2020-01-01T02:00:00Z"
	a := newApp(nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("unexpected authorization")
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		encode := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		switch r.URL.Path {
		case "/api/states/sensor.indoor":
			if r.Method != http.MethodGet {
				t.Error("unexpected method")
			}
			sensor := "sensor.indoor"
			if mode == "wrong_entity" {
				sensor = "sensor.elsewhere"
			}
			encode(rangeState(sensor, "999", "°C", last))
		case "/api/states/fan.study":
			if r.Method != http.MethodGet {
				t.Error("unexpected method")
			}
			encode(rangeState("fan.study", "off", "", last))
		case "/api/template":
			var payload map[string]string
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&payload) != nil ||
				len(payload) != 1 || payload["template"] != areasTemplate {
				t.Error("unexpected template request")
			}
			switch mode {
			case "hidden":
				encode([]any{[]any{"private", "Private", []string{"sensor.indoor"}}, []any{"room", "Study", []string{"fan.study"}}})
			case "unmapped":
				encode([]any{})
			case "forbidden":
				w.WriteHeader(http.StatusForbidden)
			case "invalid_areas":
				io.WriteString(w, `[["room"]]`)
			default:
				encode([]any{[]any{"room", "Study", []string{"fan.study", "sensor.indoor"}}})
			}
		case "/api/history/period/" + first:
			requests.Add(1)
			query := r.URL.Query()
			ids := "sensor.indoor,fan.study"
			if mode == "alone" {
				ids = "sensor.indoor"
			}
			if r.Method != http.MethodGet || query.Get("filter_entity_id") != ids || query.Get("end_time") != last ||
				query.Get("significant_changes_only") != "0" || len(query) != 3 {
				t.Error("unexpected history scope", query)
			}
			switch mode {
			case "replaced":
				a.configure(Config{URL: "https://other.example.com"}, "replacement")
			case "error":
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, "private response")
				return
			case "alone":
				encode([]any{[]any{rangeState("sensor.indoor", "18", "°C", first)}})
				return
			}
			encode([]any{
				[]any{rangeState("fan.study", "on", "", first)},
				[]any{rangeState("sensor.indoor", "20", "°C", first), rangeState("sensor.indoor", "27", "°C", "2020-01-01T01:00:00Z")},
			})
		default:
			t.Errorf("unexpected home endpoint %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := Config{URL: srv.URL, HiddenAreas: []string{"private"}}
	if mode == "alone" {
		cfg.HiddenAreas = nil
	}
	a.configure(cfg, key)
	a.mu.Lock()
	a.tz = time.UTC
	a.mu.Unlock()
	return a, &requests
}

func sensorRequest() map[string]any {
	return map[string]any{
		"sensor_id": "sensor.indoor", "unit": "°C", "lower": 19, "upper": 25, "appliance_id": "fan.study",
		"start": "2020-01-01T00:00:00Z", "end": "2020-01-01T02:00:00Z",
	}
}

func TestSensorRangeConnectorShowsOnlyAggregatedHistory(t *testing.T) {
	a, count := rangeServer(t, "ok")
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		q := sensorRequest()
		q["language"] = lang
		raw := callT(t, a, rangeTool, q)
		var out rangeReport
		if err := json.Unmarshal([]byte(raw), &out); err != nil || out.Partial || out.Total.Within != 3600 ||
			out.Total.Above != 3600 || out.Total.Appliance == nil || out.Total.Appliance.Above.On != 3600 ||
			*out.Total.Mean != 23.5 || out.LongestHigh.Seconds != 3600 {
			t.Fatal(err, raw)
		}
		for _, private := range []string{"sensor.indoor", "fan.study", "private display", "private attribute", "fixture-only", "999"} {
			if strings.Contains(raw, private) {
				t.Fatal("private state or current value in report", private)
			}
		}
		labels := rangeMessages[lang]
		if labels.Scope == "" || labels.Gaps == "" || labels.Joint == "" || labels.Hold == "" ||
			!slices.Contains(out.Notes, labels.Scope) || !slices.Contains(out.Notes, labels.Joint) {
			t.Fatal(lang, out.Notes)
		}
	}
	if count.Load() != 3 {
		t.Fatal("unexpected history request count", count.Load())
	}
	if !slices.ContainsFunc(tools, func(d tool) bool { return d.Name == rangeTool && d.InputSchema["additionalProperties"] == false }) ||
		slices.ContainsFunc(actions, func(d tool) bool { return d.Name == rangeTool }) {
		t.Fatal("unregistered read or unexpected action")
	}
}

func TestHiddenOrUnknownAreaCannotReturnSensorHistory(t *testing.T) {
	for _, mode := range []string{"hidden", "unmapped", "invalid_areas", "forbidden", "wrong_entity", "unit"} {
		a, count := rangeServer(t, mode)
		args := sensorRequest()
		if mode == "unit" {
			args["unit"] = "°F"
		}
		raw, _ := json.Marshal(args)
		text, err := a.sensorRange(t.Context(), raw, time.Now())
		if err != errRangeTarget || text != "" || count.Load() != 0 {
			t.Fatal(mode, err, text, count.Load())
		}
	}
}

func TestRangeReconfigurationAndFailuresHaveNoPartialOutput(t *testing.T) {
	for _, mode := range []string{"replaced", "error", "alone"} {
		a, count := rangeServer(t, mode)
		q := sensorRequest()
		if mode == "alone" {
			delete(q, "appliance_id")
		}
		raw, _ := json.Marshal(q)
		text, err := a.sensorRange(t.Context(), raw, time.Now())
		if count.Load() != 1 {
			t.Fatal(mode, count.Load())
		}
		switch mode {
		case "replaced":
			if !errors.Is(err, errRangeChanged) || text != "" {
				t.Fatal(mode, err, text)
			}
		case "error":
			if !errors.Is(err, errRangeHistory) || text != "" || strings.Contains(err.Error(), "private") {
				t.Fatal(mode, err, text)
			}
		case "alone":
			var out rangeReport
			if err != nil || json.Unmarshal([]byte(text), &out) != nil || out.Total.Appliance != nil || out.Partial || out.Total.Below != 7200 {
				t.Fatal(err, text)
			}
		}
	}
}
