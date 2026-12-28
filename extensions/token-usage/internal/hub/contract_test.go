package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestUsageRejectsZeroSeriesStep(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"usage":{"step":0,"points":[{"t":1700000000,"in":100}]}}`)
	}))
	defer srv.Close()

	_, err := New(srv.URL, "tok", nil).Usage(context.Background(), "m1", "24h", "alpha", "cli")
	if err == nil {
		t.Fatal("step 0 was accepted, want bad answer error")
	}
	var he *Error
	if !errors.As(err, &he) || he.Kind != ErrKindBadAnswer {
		t.Fatalf("step 0 error = %v, want *Error with ErrKindBadAnswer", err)
	}
}

func TestHubAcceptsNullSlicesAndUnknownFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/machines":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"machines":   []map[string]any{{"id": "m-a", "name": "desk", "online": true, "future_field": 7}},
				"future_top": map[string]any{"x": 1},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"usage": map[string]any{
					"machine_id": "m-a", "range": "24h", "step": 600,
					"points": nil, "models": nil, "launchers": nil,
					"online": true, "total": map[string]any{"in": 0}, "launchers_known": false, "future_field": "ok",
				},
			})
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "tok", nil)
	machines, err := c.Machines(context.Background())
	if err != nil || len(machines) != 1 || machines[0].ID != "m-a" {
		t.Fatalf("Machines = %+v, %v", machines, err)
	}
	models, launchers, err := c.Shares(context.Background(), "m-a", "24h")
	if err != nil || len(models) != 0 || len(launchers) != 0 {
		t.Fatalf("Shares = %+v, %+v, %v", models, launchers, err)
	}
	series, err := c.Usage(context.Background(), "m-a", "24h", "alpha", "cli")
	if err != nil || series.Step != 600 || len(series.Points) != 0 {
		t.Fatalf("Usage = %+v, %v", series, err)
	}
	buckets, err := c.Pull(context.Background(), "m-a", "24h")
	if err != nil || len(buckets) != 0 {
		t.Fatalf("Pull = %+v, %v", buckets, err)
	}
}

func TestPullPreservesProviderModelNames(t *testing.T) {
	models := []Share{
		{Name: "claude-sonnet-4-5-20250929", In: 100},
		{Name: "gpt-5.1-codex", In: 100},
		{Name: "google/gemini-2.5-pro", In: 100},
		{Name: "deepseek-ai/DeepSeek-V3.1", In: 100},
		{Name: "qwen3:32b@2026", In: 100},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if !q.Has("model") && !q.Has("launcher") {
			write(w, map[string]any{"usage": map[string]any{
				"models": models, "launchers": []Share{{Name: "claude-code"}},
			}})
			return
		}
		write(w, series(60, 60, 100, 0))
	}))
	defer srv.Close()

	got, err := New(srv.URL, "tok", nil).Pull(context.Background(), "m-a", "1h")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, b := range got {
		seen[b.Model] = true
	}
	for _, m := range models {
		if !seen[m.Name] {
			t.Errorf("model %q was dropped during pull", m.Name)
		}
	}
	if len(seen) != len(models) {
		t.Fatalf("pulled %d model names %v, want %d", len(seen), seen, len(models))
	}
}

func TestUsageRejectsOverflowingSeriesTimestamp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"usage":{"step":600,"points":[{"t":%d,"in":100}]}}`, int64(math.MaxInt64-100))
	}))
	defer srv.Close()

	_, err := New(srv.URL, "tok", nil).Usage(context.Background(), "m1", "24h", "alpha", "cli")
	if err == nil {
		t.Fatal("overflowing series timestamp was accepted")
	}
	var he *Error
	if !errors.As(err, &he) || he.Kind != ErrKindBadAnswer {
		t.Fatalf("overflowing timestamp error = %v, want *Error with ErrKindBadAnswer", err)
	}

	got := bucketsOf(Series{Step: 600, Points: []Point{{T: math.MaxInt64 - 30, Step: 600, In: 100}}}, "alpha", "cli", true)
	if len(got) != 0 {
		t.Fatalf("bucketsOf overflow defense = %+v, want the overflowing point skipped", got)
	}
}
