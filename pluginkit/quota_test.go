package pluginkit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func f64ptr(v float64) *float64 { return &v }

func TestQuotaQuerySendAndKeyPlaceholder(t *testing.T) {
	if KeyPlaceholder != "${launcher_key}" {
		t.Fatalf("KeyPlaceholder = %q, want %q", KeyPlaceholder, "${launcher_key}")
	}

	type capturedCall struct {
		QueryID string            `json:"query_id"`
		Method  string            `json:"method"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	}
	var captured capturedCall

	h := startRPCHarness(t, Plugin{
		ID: "quota-demo",
		Handlers: map[string]Handler{
			"quota.query": func(ctx context.Context, hub *Hub, params json.RawMessage) (any, error) {
				var q QuotaQuery
				if err := json.Unmarshal(params, &q); err != nil {
					return nil, err
				}
				resp, err := q.Send(ctx, hub, http.MethodPost, "/v1/quota/check", map[string]string{
					"Authorization": "Bearer " + KeyPlaceholder,
					"X-Tenant":      "demo",
				}, `{"key":"`+KeyPlaceholder+`"}`)
				if err != nil {
					return nil, err
				}
				var parsed struct {
					Remaining float64 `json:"remaining"`
				}
				if err := resp.JSON(&parsed); err != nil {
					return nil, err
				}
				return map[string]any{
					"remaining": parsed.Remaining,
					"cookies":   resp.Cookies(),
				}, nil
			},
		},
	}, func(method string, params json.RawMessage) (any, *Error) {
		if method != "quota.http" {
			return nil, &Error{Code: CodeUnknownMethod, Message: "unexpected " + method}
		}
		if err := json.Unmarshal(params, &captured); err != nil {
			return nil, &Error{Message: err.Error()}
		}
		if captured.QueryID == "fail-query" {
			return nil, &Error{Code: CodeUnsupported, Message: "gateway key unavailable"}
		}
		// Hub strips any real secret and returns the proxied gateway response.
		return Response{
			Status: http.StatusOK,
			Headers: map[string][]string{
				"Set-Cookie": {"session=abc123; Path=/; HttpOnly", "theme=dark; SameSite=Lax"},
			},
			Body: `{"remaining":42.5}`,
		}, nil
	})

	if resp := h.call("initialize", map[string]any{"protocol": Protocol}); resp.Error != nil {
		t.Fatalf("initialize: %+v", resp.Error)
	}

	// 1. Happy path: verify quota.http receives KeyPlaceholder untouched (plugin never sees raw key).
	reply := h.call("quota.query", QuotaQuery{
		Contribution: "demo-gw",
		QueryID:      "q-100",
		BaseURL:      "https://gateway.example.com",
		TZ:           "UTC",
	})
	if reply.Error != nil {
		t.Fatalf("quota.query error: %+v", reply.Error)
	}
	if captured.QueryID != "q-100" ||
		captured.Method != http.MethodPost ||
		captured.URL != "/v1/quota/check" ||
		captured.Headers["Authorization"] != "Bearer ${launcher_key}" ||
		captured.Headers["X-Tenant"] != "demo" ||
		captured.Body != `{"key":"${launcher_key}"}` {
		t.Fatalf("unexpected quota.http payload: %+v", captured)
	}
	var out struct {
		Remaining float64 `json:"remaining"`
		Cookies   string  `json:"cookies"`
	}
	if err := json.Unmarshal(reply.Result, &out); err != nil {
		t.Fatalf("unmarshal reply: %v", err)
	}
	if out.Remaining != 42.5 || out.Cookies != "session=abc123; theme=dark" {
		t.Fatalf("unexpected query output: %+v", out)
	}

	// 2. Hub coded error propagates as *pluginkit.Error across quota.query.
	failReply := h.call("quota.query", QuotaQuery{QueryID: "fail-query"})
	if failReply.Error == nil || failReply.Error.Code != CodeUnsupported || failReply.Error.Message != "gateway key unavailable" {
		t.Fatalf("expected unsupported error, got %+v", failReply)
	}

	// 3. Direct Send without connected hub or with nil hub fails safely without panic.
	q := QuotaQuery{QueryID: "q-local"}
	for _, hub := range []*Hub{nil, {}} {
		_, err := q.Send(context.Background(), hub, http.MethodGet, "/status", nil, "")
		var pe *Error
		if !errors.As(err, &pe) || pe.Code != CodeUnknownMethod {
			t.Errorf("Send(%v) error = %v, want code %s", hub, err, CodeUnknownMethod)
		}
	}
}

func TestResponseJSON(t *testing.T) {
	t.Run("2xx decodes body", func(t *testing.T) {
		for _, status := range []int{200, 201, 299} {
			r := Response{Status: status, Body: `{"ok":true,"count":3}`}
			var out struct {
				OK    bool `json:"ok"`
				Count int  `json:"count"`
			}
			if err := r.JSON(&out); err != nil {
				t.Fatalf("status %d: unexpected error %v", status, err)
			}
			if !out.OK || out.Count != 3 {
				t.Errorf("status %d: got %+v", status, out)
			}
		}

		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{name: "200 malformed json", status: 200, body: `{bad`},
			{name: "204 empty body", status: 204, body: ``},
		} {
			var out map[string]any
			if err := (Response{Status: tc.status, Body: tc.body}).JSON(&out); err == nil {
				t.Errorf("%s: expected decode error, got nil", tc.name)
			}
		}
	})

	t.Run("non-2xx formats gateway error message", func(t *testing.T) {
		cases := []struct {
			name   string
			status int
			body   string
			want   string
		}{
			{
				name:   "top-level message",
				status: 401,
				body:   `{"message":"invalid api key"}`,
				want:   "HTTP 401：invalid api key",
			},
			{
				name:   "nested error object message",
				status: 403,
				body:   `{"error":{"message":"quota suspended"}}`,
				want:   "HTTP 403：quota suspended",
			},
			{
				name:   "nested error.message takes precedence over top-level message",
				status: 400,
				body:   `{"message":"outer","error":{"message":"inner"}}`,
				want:   "HTTP 400：inner",
			},
			{
				name:   "empty nested error.message preserves top-level message",
				status: 400,
				body:   `{"message":"outer","error":{"message":""}}`,
				want:   "HTTP 400：outer",
			},
			{
				name:   "string error used when top-level message empty",
				status: 429,
				body:   `{"error":"rate limited"}`,
				want:   "HTTP 429：rate limited",
			},
			{
				name:   "top-level message preferred over string error",
				status: 429,
				body:   `{"message":"slow down","error":"rate_limit_exceeded"}`,
				want:   "HTTP 429：slow down",
			},
			{
				name:   "non-string error falls back to status text",
				status: 500,
				body:   `{"error":12345}`,
				want:   "HTTP 500：Internal Server Error",
			},
			{
				name:   "html body falls back to status text",
				status: 502,
				body:   `<html><body>Bad Gateway</body></html>`,
				want:   "HTTP 502：Bad Gateway",
			},
			{
				name:   "redirect status is non-2xx",
				status: 302,
				body:   ``,
				want:   "HTTP 302：Found",
			},
			{
				name:   "1xx status is non-2xx",
				status: 100,
				body:   ``,
				want:   "HTTP 100：Continue",
			},
			{
				name:   "unknown status code empty status text",
				status: 599,
				body:   `{}`,
				want:   "HTTP 599：",
			},
			{
				name:   "zero status",
				status: 0,
				body:   ``,
				want:   "HTTP 0：",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var out map[string]any
				err := (Response{Status: tc.status, Body: tc.body}).JSON(&out)
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if err.Error() != tc.want {
					t.Errorf("JSON() error = %q, want %q", err.Error(), tc.want)
				}
			})
		}
	})
}

func TestResponseCookies(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string][]string
		want    string
	}{
		{name: "nil headers", headers: nil, want: ""},
		{name: "no set-cookie", headers: map[string][]string{"Content-Type": {"application/json"}}, want: ""},
		{
			name:    "single cookie with attributes",
			headers: map[string][]string{"Set-Cookie": {"sid=xyz; Path=/; HttpOnly; Secure"}},
			want:    "sid=xyz",
		},
		{
			name:    "single cookie without attributes",
			headers: map[string][]string{"set-cookie": {"token=123"}},
			want:    "token=123",
		},
		{
			name: "multiple cookies trimmed and empty fragments skipped",
			headers: map[string][]string{
				"SET-COOKIE": {
					"  a=1 ; Path=/",
					"",
					"; Path=/",
					"   ; HttpOnly",
					"   ",
					"b=2; Max-Age=60",
				},
				"X-Cookie": {"ignored=true"},
			},
			want: "a=1; b=2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := (Response{Headers: tc.headers}).Cookies()
			if got != tc.want {
				t.Errorf("Cookies() = %q, want %q", got, tc.want)
			}
		})
	}

	// Multiple distinct case-variant Set-Cookie keys are all collected regardless of map iteration order.
	r := Response{Headers: map[string][]string{
		"Set-Cookie": {"first=1; Path=/"},
		"set-cookie": {"second=2; Secure"},
	}}
	parts := strings.Split(r.Cookies(), "; ")
	if len(parts) != 2 || !((parts[0] == "first=1" && parts[1] == "second=2") || (parts[0] == "second=2" && parts[1] == "first=1")) {
		t.Errorf("case-variant Cookies() = %q", r.Cookies())
	}
}

func TestDedupeWindows(t *testing.T) {
	if got := Dedupe(nil); len(got) != 0 {
		t.Fatalf("Dedupe(nil) = %+v, want empty", got)
	}
	if got := Dedupe([]Window{{Label: "empty"}, {Label: "used-only", Used: f64ptr(5)}}); len(got) != 0 {
		t.Fatalf("Dedupe(uninformative) = %+v, want empty", got)
	}

	input := []Window{
		{Label: "drop", Used: f64ptr(10)},                                         // score 0, not exhausted -> dropped
		{Label: "daily", Exhausted: true},                                         // score 0, exhausted -> kept initially
		{Label: "daily", Limit: f64ptr(100)},                                      // score 1 > 0 -> replaces
		{Label: "daily", UsedRatio: f64ptr(0.5)},                                  // score 2 > 1 -> replaces
		{Label: "daily", UsedRatio: f64ptr(0.9)},                                  // score 2 == 2 -> ignored (keep first)
		{Label: "daily", UsedRatio: f64ptr(0.75), Limit: f64ptr(100), Unit: "cr"}, // score 3 > 2 -> replaces
		{Label: "daily", Limit: f64ptr(200)},                                      // score 1 < 3 -> ignored
		{Label: "exhausted-only", Exhausted: true},                                // score 0, exhausted -> kept
		{Label: "weekly", Limit: f64ptr(50)},                                      // score 1 -> kept
	}

	got := Dedupe(input)
	if len(got) != 3 {
		t.Fatalf("len(Dedupe) = %d, want 3: %+v", len(got), got)
	}
	if got[0].Label != "daily" || *got[0].UsedRatio != 0.75 || *got[0].Limit != 100 || got[0].Unit != "cr" {
		t.Errorf("got[0] = %+v, want highest-score daily window", got[0])
	}
	if got[1].Label != "exhausted-only" || !got[1].Exhausted {
		t.Errorf("got[1] = %+v, want exhausted-only", got[1])
	}
	if got[2].Label != "weekly" || *got[2].Limit != 50 {
		t.Errorf("got[2] = %+v, want weekly", got[2])
	}
}

func TestSortWindows(t *testing.T) {
	// Empty and single-element slices must not panic.
	SortWindows(nil)
	single := []Window{{Label: "custom"}}
	SortWindows(single)
	if single[0].Label != "custom" {
		t.Fatalf("single mutated: %+v", single)
	}

	ws := []Window{
		{Label: "unknown-b"},
		{Label: "每月额度"},
		{Label: "每周"},
		{Label: "5 小时额度"},
		{Label: "每天"},
		{Label: "unknown-a"},
		{Label: "1 小时"},
		{Label: "5 小时"},
		{Label: "每周额度"},
		{Label: "每月"},
		{Label: ""},
	}
	SortWindows(ws)

	got := make([]string, len(ws))
	for i, w := range ws {
		got[i] = w.Label
	}
	// Equal-rank labels ("5 小时额度"/"5 小时", "每周"/"每周额度", "每月额度"/"每月", and unknown labels)
	// must keep their original relative order via sort.SliceStable.
	want := []string{
		"1 小时",
		"5 小时额度",
		"5 小时",
		"每天",
		"每周",
		"每周额度",
		"每月额度",
		"每月",
		"unknown-b",
		"unknown-a",
		"",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SortWindows() order = %#v\nwant                  %#v", got, want)
	}
}

func TestReportJSONRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	reset := now.Add(5 * time.Hour)
	in := Report{
		Gateway:     "gw-1",
		GatewayName: "Example Gateway",
		KeyName:     "primary",
		Usage: []Usage{
			{Label: "today", Requests: 12, Tokens: 4500, CostUSD: f64ptr(0.18)},
		},
		Budget: []Window{
			{Label: "每月", UsedRatio: f64ptr(0.25), Used: f64ptr(25), Limit: f64ptr(100), Unit: "USD", ResetsAt: &reset},
		},
		Pools: []Pool{
			{
				Name:   "default",
				State:  "ok",
				Detail: "healthy",
				Windows: []Window{
					{Label: "5 小时", Exhausted: true},
				},
				Models: []ModelWindows{
					{Model: "model-a", Windows: []Window{{Label: "1 小时", UsedRatio: f64ptr(0.1)}}},
				},
			},
		},
		Note:      "ok",
		CheckedAt: now,
	}

	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal Report: %v", err)
	}
	var out Report
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal Report: %v", err)
	}
	if !reflect.DeepEqual(out, in) {
		t.Fatalf("round-trip mismatch:\ngot  %+v\nwant %+v", out, in)
	}
}
