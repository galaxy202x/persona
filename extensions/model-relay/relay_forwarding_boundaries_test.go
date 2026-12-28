package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type capturedRequest struct {
	method   string
	path     string
	rawQuery string
	host     string
	header   http.Header
	body     string
}

type upstreamCapture struct {
	mu      sync.Mutex
	reqs    []capturedRequest
	respond func(*http.Request) (*http.Response, error)
}

func (c *upstreamCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	c.mu.Lock()
	c.reqs = append(c.reqs, capturedRequest{
		method:   req.Method,
		path:     req.URL.EscapedPath(),
		rawQuery: req.URL.RawQuery,
		host:     req.Host,
		header:   req.Header.Clone(),
		body:     string(body),
	})
	c.mu.Unlock()
	if c.respond != nil {
		return c.respond(req)
	}
	return jsonUpstreamResponse(req, http.StatusOK, `{"ok":true}`), nil
}

func (c *upstreamCapture) snapshot() []capturedRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]capturedRequest(nil), c.reqs...)
}

func jsonUpstreamResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func newCaptureRelay(t *testing.T, cfg Config, key string, respond func(*http.Request) (*http.Response, error)) (*relay, *counters, *upstreamCapture) {
	t.Helper()
	if cfg.UpstreamBaseURL == "" {
		cfg.UpstreamBaseURL = "https://upstream.example.com"
	}
	snap := buildSnapshot(cfg, key)
	if !snap.ready {
		t.Fatalf("capture relay snapshot not ready: %s", snap.reason)
	}
	counts := &counters{}
	rl := newRelay(func() *snapshot { return snap }, counts, "")
	capture := &upstreamCapture{respond: respond}
	rl.upstreamTransport = &upstreamRoundTripper{snap: snap, base: capture}
	return rl, counts, capture
}

func newStaticRelay(cfg Config, key string) (*relay, *counters, *upstreamCapture) {
	snap := buildSnapshot(cfg, key)
	counts := &counters{}
	rl := newRelay(func() *snapshot { return snap }, counts, "")
	capture := &upstreamCapture{}
	rl.upstreamTransport = &upstreamRoundTripper{snap: snap, base: capture}
	return rl, counts, capture
}

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestRequestHeaderSanitizationBoundaries(t *testing.T) {
	rl, counts, capture := newCaptureRelay(t, Config{AuthMode: "x-api-key"}, "sk-sealed-upstream", nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/messages?beta=true", strings.NewReader(anthropicBody))
	req.Header = http.Header{
		"authorization":       {"Bearer inbound-token"},
		"x-api-key":           {"sk-inbound-key"},
		"cookie":              {"session=inbound-cookie"},
		"proxy-authorization": {"Basic placeholder"},
		"proxy-connection":    {"keep-alive"},
		"keep-alive":          {"timeout=5"},
		"te":                  {"trailers"},
		"trailer":             {"X-Trailer"},
		"forwarded":           {"for=192.0.2.10"},
		"x-forwarded-for":     {"192.0.2.11"},
		"x-forwarded-host":    {"inbound.example.com"},
		"x-forwarded-proto":   {"https"},
		"x-forwarded-port":    {"443"},
		"x-persona-role":      {"full"},
		"x-persona-device":    {"device-1"},
		"x-persona-lang":      {"en"},
		"connection":          {"X-Hop-One, x-hop-two"},
		"X-Hop-One":           {"one"},
		"x-hop-two":           {"two"},
		"accept-encoding":     {"gzip"},
		"Accept-Encoding":     {"br"},
		"Content-Type":        {"application/json"},
		"Anthropic-Version":   {"2023-06-01"},
		"Anthropic-Beta":      {"messages-2024"},
		"OpenAI-Organization": {"org-example"},
		"X-Request-Id":        {"req-123"},
		"User-Agent":          {"persona-test/1.0"},
	}
	origHeader := req.Header.Clone()

	rec := serveRecorder(rl, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !reflect.DeepEqual(req.Header, origHeader) {
		t.Fatalf("inbound request headers mutated: %v", req.Header)
	}
	if _, denied, ue := counts.snapshot(); denied != 0 || ue != 0 {
		t.Fatalf("counters denied=%d upstreamErr=%d, want 0/0", denied, ue)
	}

	reqs := capture.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("upstream requests=%d want 1", len(reqs))
	}
	got := reqs[0]
	if got.method != http.MethodPost || got.path != "/v1/messages" || got.rawQuery != "beta=true" || got.host != "upstream.example.com" {
		t.Fatalf("upstream request line method=%q path=%q query=%q host=%q", got.method, got.path, got.rawQuery, got.host)
	}
	if got.body != anthropicBody {
		t.Fatalf("upstream body=%q want %q", got.body, anthropicBody)
	}

	for _, forbidden := range []string{
		"authorization", "cookie", "proxy-authorization", "proxy-connection",
		"keep-alive", "te", "trailer", "forwarded",
		"x-forwarded-for", "x-forwarded-host", "x-forwarded-proto", "x-forwarded-port",
		"x-persona-role", "x-persona-device", "x-persona-lang",
		"connection", "x-hop-one", "x-hop-two",
	} {
		if vals := headerValuesFold(got.header, forbidden); len(vals) != 0 {
			t.Fatalf("forbidden header %q reached upstream: %v", forbidden, vals)
		}
	}

	apiKeyKeys := 0
	for name, vals := range got.header {
		if strings.EqualFold(name, "x-api-key") {
			apiKeyKeys++
			if name != "X-Api-Key" || len(vals) != 1 || vals[0] != "sk-sealed-upstream" {
				t.Fatalf("injected api key header %q=%v", name, vals)
			}
		}
	}
	if apiKeyKeys != 1 {
		t.Fatalf("x-api-key header key count=%d want 1", apiKeyKeys)
	}

	encodingKeys := 0
	for name, vals := range got.header {
		if strings.EqualFold(name, "accept-encoding") {
			encodingKeys++
			if name != "Accept-Encoding" || len(vals) != 1 || vals[0] != "identity" {
				t.Fatalf("accept-encoding header %q=%v", name, vals)
			}
		}
	}
	if encodingKeys != 1 {
		t.Fatalf("accept-encoding header key count=%d want 1", encodingKeys)
	}

	for name, want := range map[string]string{
		"Content-Type":        "application/json",
		"Anthropic-Version":   "2023-06-01",
		"Anthropic-Beta":      "messages-2024",
		"OpenAI-Organization": "org-example",
		"X-Request-Id":        "req-123",
		"User-Agent":          "persona-test/1.0",
	} {
		if vals := headerValuesFold(got.header, name); len(vals) != 1 || vals[0] != want {
			t.Fatalf("safe header %s=%v want [%q]", name, vals, want)
		}
	}
}

func TestAuthHeaderInjectionPerMode(t *testing.T) {
	t.Run("x-api-key mode replaces inbound credentials", func(t *testing.T) {
		rl, _, capture := newCaptureRelay(t, Config{AuthMode: "x-api-key"}, "sk-key-mode", nil)
		req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
			HeaderRole:      "full",
			"Authorization": "Bearer inbound",
			"X-Api-Key":     "sk-inbound",
		})
		req.Header["authorization"] = []string{"Bearer lowercase-inbound"}
		if rec := serveRecorder(rl, req); rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		got := capture.snapshot()[0].header
		if vals := headerValuesFold(got, "authorization"); len(vals) != 0 {
			t.Fatalf("authorization leaked in x-api-key mode: %v", vals)
		}
		count := 0
		for name, vals := range got {
			if strings.EqualFold(name, "x-api-key") {
				count++
				if name != "X-Api-Key" || len(vals) != 1 || vals[0] != "sk-key-mode" {
					t.Fatalf("x-api-key header %q=%v", name, vals)
				}
			}
		}
		if count != 1 {
			t.Fatalf("x-api-key header count=%d want 1", count)
		}
	})

	t.Run("bearer mode replaces inbound credentials", func(t *testing.T) {
		rl, _, capture := newCaptureRelay(t, Config{AuthMode: "bearer"}, "sk-bearer-mode", nil)
		req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
			HeaderRole:      "full",
			"Authorization": "Bearer inbound",
			"X-Api-Key":     "sk-inbound",
		})
		req.Header["x-api-key"] = []string{"sk-lowercase-inbound"}
		if rec := serveRecorder(rl, req); rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		got := capture.snapshot()[0].header
		if vals := headerValuesFold(got, "x-api-key"); len(vals) != 0 {
			t.Fatalf("x-api-key leaked in bearer mode: %v", vals)
		}
		count := 0
		for name, vals := range got {
			if strings.EqualFold(name, "authorization") {
				count++
				if name != "Authorization" || len(vals) != 1 || vals[0] != "Bearer sk-bearer-mode" {
					t.Fatalf("authorization header %q=%v", name, vals)
				}
			}
		}
		if count != 1 {
			t.Fatalf("authorization header count=%d want 1", count)
		}
	})
}

func TestConnectionTokensCannotRemoveInjectedCredential(t *testing.T) {
	t.Run("x-api-key mode", func(t *testing.T) {
		rl, _, capture := newCaptureRelay(t, Config{AuthMode: "x-api-key"}, "sk-connection-sealed", nil)
		req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
			HeaderRole:      "full",
			"X-Api-Key":     "sk-inbound",
			"Authorization": "Bearer inbound",
		})
		req.Header["connection"] = []string{"X-Api-Key, Authorization"}
		if rec := serveRecorder(rl, req); rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		got := capture.snapshot()[0].header
		if vals := headerValuesFold(got, "x-api-key"); len(vals) != 1 || vals[0] != "sk-connection-sealed" {
			t.Fatalf("x-api-key=%v want injected key", vals)
		}
		if vals := headerValuesFold(got, "authorization"); len(vals) != 0 {
			t.Fatalf("authorization=%v want none", vals)
		}
		if vals := headerValuesFold(got, "connection"); len(vals) != 0 {
			t.Fatalf("connection=%v want none", vals)
		}
	})

	t.Run("bearer mode", func(t *testing.T) {
		rl, _, capture := newCaptureRelay(t, Config{AuthMode: "bearer"}, "sk-connection-bearer", nil)
		req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
			HeaderRole:      "full",
			"Connection":    "Authorization",
			"Authorization": "Bearer inbound",
		})
		if rec := serveRecorder(rl, req); rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		got := capture.snapshot()[0].header
		if vals := headerValuesFold(got, "authorization"); len(vals) != 1 || vals[0] != "Bearer sk-connection-bearer" {
			t.Fatalf("authorization=%v want injected bearer", vals)
		}
	})
}

func TestResponseStatusAndHeaderBoundaries(t *testing.T) {
	passCases := []struct {
		name       string
		status     int
		body       string
		wantUE     int64
		wantHeader map[string]string
	}{
		{"ok strips response credentials", http.StatusOK, `{"ok":true}`, 0, map[string]string{"Content-Type": "application/json", "X-Request-Id": "up-1"}},
		{"created passes", http.StatusCreated, `{"id":"x"}`, 0, map[string]string{"Content-Type": "application/json"}},
		{"no content passes", http.StatusNoContent, "", 0, nil},
		{"bad request passes", http.StatusBadRequest, `{"error":"bad"}`, 0, map[string]string{"Content-Type": "application/json"}},
		{"rate limited passes", http.StatusTooManyRequests, `{"error":"rate_limit"}`, 0, map[string]string{"Content-Type": "application/json"}},
		{"server error passes and counts", http.StatusInternalServerError, `{"error":"internal"}`, 1, map[string]string{"Content-Type": "application/json"}},
		{"service unavailable passes and counts", http.StatusServiceUnavailable, `{"error":"unavailable"}`, 1, map[string]string{"Content-Type": "application/json"}},
	}
	for _, tc := range passCases {
		t.Run(tc.name, func(t *testing.T) {
			rl, counts, _ := newCaptureRelay(t, Config{}, "sk-response-secret", func(req *http.Request) (*http.Response, error) {
				header := http.Header{"Content-Type": {"application/json"}}
				if tc.status == http.StatusNoContent {
					header = http.Header{}
				}
				for k, v := range tc.wantHeader {
					header.Set(k, v)
				}
				header.Set("Set-Cookie", "sid=secret")
				header["set-cookie"] = []string{"sid=lower-secret"}
				header.Set("Location", "https://evil.example/upper")
				header["location"] = []string{"https://evil.example/lower"}
				header.Set("X-Request-Id", "up-1")
				body := tc.body
				if tc.status == http.StatusNoContent {
					return &http.Response{StatusCode: tc.status, Header: header, Body: http.NoBody, Request: req}, nil
				}
				return &http.Response{StatusCode: tc.status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})

			rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
			if rec.Code != tc.status {
				t.Fatalf("status=%d want %d body=%s", rec.Code, tc.status, rec.Body.String())
			}
			if rec.Body.String() != tc.body {
				t.Fatalf("body=%q want %q", rec.Body.String(), tc.body)
			}
			for k, want := range tc.wantHeader {
				if got := rec.Header().Get(k); got != want {
					t.Fatalf("header %s=%q want %q", k, got, want)
				}
			}
			if vals := headerValuesFold(rec.Header(), "Set-Cookie"); len(vals) != 0 {
				t.Fatalf("Set-Cookie leaked: %v", vals)
			}
			if vals := headerValuesFold(rec.Header(), "Location"); len(vals) != 0 {
				t.Fatalf("Location leaked: %v", vals)
			}
			if _, _, ue := counts.snapshot(); ue != tc.wantUE {
				t.Fatalf("upstreamErr=%d want %d", ue, tc.wantUE)
			}
		})
	}

	redirectStatuses := []int{
		http.StatusMultipleChoices,
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusNotModified,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	}
	for _, status := range redirectStatuses {
		t.Run(fmt.Sprintf("redirect_%d", status), func(t *testing.T) {
			body := &closeTrackingBody{Reader: strings.NewReader("redirect payload")}
			rl, counts, _ := newCaptureRelay(t, Config{}, "sk-redirect-secret", func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: status,
					Header: http.Header{
						"Location":        {"https://evil.example/steal?key=sk-redirect-secret"},
						"Set-Cookie":      {"sid=secret"},
						"Refresh":         {"0; url=https://evil.example/meta"},
						"Link":            {"<https://evil.example/next>; rel=next"},
						"X-Upstream-Leak": {"sk-redirect-secret"},
					},
					Trailer: http.Header{"X-Evil-Trailer": nil},
					Body:    body,
					Request: req,
				}, nil
			})

			rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status=%d want 502 body=%s", rec.Code, rec.Body.String())
			}
			if !body.closed.Load() {
				t.Fatal("redirect response body was not closed")
			}
			for _, forbidden := range []string{"Location", "Set-Cookie", "Refresh", "Link", "X-Upstream-Leak", "Trailer"} {
				if vals := rec.Header().Values(forbidden); len(vals) != 0 {
					t.Fatalf("redirect leaked response header %s=%v", forbidden, vals)
				}
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control=%q want no-store", got)
			}
			if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
				t.Fatalf("Content-Type=%q want application/json", got)
			}
			var env relayErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode error body: %v", err)
			}
			if env.Error.Type != "bad_gateway" || !strings.Contains(env.Error.Message, "redirects") {
				t.Fatalf("unexpected error envelope: %+v", env)
			}
			raw := rec.Body.String()
			for _, forbidden := range []string{"evil.example", "sk-redirect-secret", "redirect payload"} {
				if strings.Contains(raw, forbidden) {
					t.Fatalf("error body leaked %q: %s", forbidden, raw)
				}
			}
			if _, _, ue := counts.snapshot(); ue != 1 {
				t.Fatalf("upstreamErr=%d want 1", ue)
			}
		})
	}

	t.Run("switching protocols rejected", func(t *testing.T) {
		body := &closeTrackingBody{Reader: strings.NewReader("raw-tunnel")}
		rl, counts, _ := newCaptureRelay(t, Config{}, "sk-upgrade-secret", func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusSwitchingProtocols,
				Status:     "101 Switching Protocols",
				Header: http.Header{
					"Upgrade":    {"websocket"},
					"Connection": {"Upgrade"},
				},
				Body:    body,
				Request: req,
			}, nil
		})
		rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d want 502 body=%s", rec.Code, rec.Body.String())
		}
		if !body.closed.Load() {
			t.Fatal("101 response body was not closed")
		}
		for _, forbidden := range []string{"Upgrade", "Connection"} {
			if vals := rec.Header().Values(forbidden); len(vals) != 0 {
				t.Fatalf("101 response leaked header %s=%v", forbidden, vals)
			}
		}
		if strings.Contains(rec.Body.String(), "raw-tunnel") {
			t.Fatalf("101 body leaked upstream payload: %s", rec.Body.String())
		}
		if _, _, ue := counts.snapshot(); ue != 1 {
			t.Fatalf("upstreamErr=%d want 1", ue)
		}
	})
}

func TestResponseBodyClosedAcrossTerminalStatuses(t *testing.T) {
	cases := []struct {
		status   int
		wantUE   int64
		wantBody string
	}{
		{http.StatusOK, 0, "payload"},
		{http.StatusBadRequest, 0, "payload"},
		{http.StatusTooManyRequests, 0, "payload"},
		{http.StatusInternalServerError, 1, "payload"},
		{http.StatusFound, 1, "redirects"},
		{http.StatusSwitchingProtocols, 1, "upgrades"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("status_%d", tc.status), func(t *testing.T) {
			body := &closeTrackingBody{Reader: strings.NewReader("payload")}
			rl, counts, _ := newCaptureRelay(t, Config{}, "sk-body-secret", func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tc.status,
					Header:     http.Header{"Content-Type": {"text/plain"}},
					Body:       body,
					Request:    req,
				}, nil
			})
			rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
			if !body.closed.Load() {
				t.Fatalf("status %d response body was not closed", tc.status)
			}
			if !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Fatalf("status %d body=%q want substring %q", tc.status, rec.Body.String(), tc.wantBody)
			}
			if _, _, ue := counts.snapshot(); ue != tc.wantUE {
				t.Fatalf("status %d upstreamErr=%d want %d", tc.status, ue, tc.wantUE)
			}
		})
	}
}

func TestPathAndMethodBoundaryMatrix(t *testing.T) {
	type matrixCase struct {
		name         string
		openAI       bool
		method       string
		target       string
		body         string
		headers      map[string]string
		wantStatus   int
		wantUpstream bool
		wantAllow    string
		wantQuery    string
	}
	withHeader := func(base map[string]string, key, value string) map[string]string {
		out := make(map[string]string, len(base)+1)
		for k, v := range base {
			out[k] = v
		}
		out[key] = value
		return out
	}
	cases := []matrixCase{
		{"bare messages", false, http.MethodPost, "/v1/messages", anthropicBody, fullHeaders(), http.StatusOK, true, "", ""},
		{"extension prefix messages", false, http.MethodPost, extensionPrefix + "/v1/messages", anthropicBody, fullHeaders(), http.StatusOK, true, "", ""},
		{"plugin prefix messages", false, http.MethodPost, pluginPrefix + "/v1/messages", anthropicBody, fullHeaders(), http.StatusOK, true, "", ""},
		{"messages query preserved", false, http.MethodPost, "/v1/messages?beta=true", anthropicBody, fullHeaders(), http.StatusOK, true, "", "beta=true"},
		{"count tokens", false, http.MethodPost, "/v1/messages/count_tokens", `{"model":"m"}`, fullHeaders(), http.StatusOK, true, "", ""},
		{"models get with query", false, http.MethodGet, "/v1/models?limit=5", "", fullHeaders(), http.StatusOK, true, "", "limit=5"},
		{"openai chat disabled", false, http.MethodPost, "/v1/chat/completions", `{}`, fullHeaders(), http.StatusNotFound, false, "", ""},
		{"openai responses disabled", false, http.MethodPost, "/v1/responses", `{}`, fullHeaders(), http.StatusNotFound, false, "", ""},
		{"openai chat enabled", true, http.MethodPost, "/v1/chat/completions", `{}`, fullHeaders(), http.StatusOK, true, "", ""},
		{"openai responses enabled", true, http.MethodPost, "/v1/responses", `{}`, fullHeaders(), http.StatusOK, true, "", ""},
		{"models wrong method", false, http.MethodPost, "/v1/models", `{}`, fullHeaders(), http.StatusMethodNotAllowed, false, "GET", ""},
		{"messages wrong method", false, http.MethodGet, "/v1/messages", "", fullHeaders(), http.StatusMethodNotAllowed, false, "POST", ""},
		{"chat wrong method enabled", true, http.MethodGet, "/v1/chat/completions", "", fullHeaders(), http.StatusMethodNotAllowed, false, "POST", ""},
		{"unknown v1 path", false, http.MethodPost, "/v1/unknown", `{}`, fullHeaders(), http.StatusNotFound, false, "", ""},
		{"unknown extension path", false, http.MethodPost, extensionPrefix + "/admin", `{}`, fullHeaders(), http.StatusNotFound, false, "", ""},
		{"exact prefix", false, http.MethodPost, extensionPrefix, `{}`, fullHeaders(), http.StatusNotFound, false, "", ""},
		{"prefix trailing slash", false, http.MethodPost, extensionPrefix + "/", `{}`, fullHeaders(), http.StatusNotFound, false, "", ""},
		{"lookalike prefix", false, http.MethodPost, extensionPrefix + "-extra/v1/messages", anthropicBody, fullHeaders(), http.StatusNotFound, false, "", ""},
		{"outside prefix", false, http.MethodPost, "/admin", `{}`, fullHeaders(), http.StatusNotFound, false, "", ""},
		{"traversal literal", false, http.MethodPost, "/v1/../etc/passwd", `{}`, fullHeaders(), http.StatusBadRequest, false, "", ""},
		{"traversal encoded dot", false, http.MethodPost, "/v1/%2e%2e/%2e%2e/etc", `{}`, fullHeaders(), http.StatusBadRequest, false, "", ""},
		{"traversal encoded slash", false, http.MethodPost, "/v1/messages%2f..%2fsecret", `{}`, fullHeaders(), http.StatusBadRequest, false, "", ""},
		{"traversal uppercase encoded slash", false, http.MethodPost, "/v1/messages%2F..%2Fsecret", `{}`, fullHeaders(), http.StatusBadRequest, false, "", ""},
		{"traversal literal backslash", false, http.MethodPost, "/v1/messages\\..\\secret", `{}`, fullHeaders(), http.StatusBadRequest, false, "", ""},
		{"traversal encoded backslash", false, http.MethodPost, "/v1/messages%5c..%5csecret", `{}`, fullHeaders(), http.StatusBadRequest, false, "", ""},
		{"prefix traversal", false, http.MethodPost, extensionPrefix + "/v1/%2e%2e/admin", `{}`, fullHeaders(), http.StatusBadRequest, false, "", ""},
		{"models with body", false, http.MethodGet, "/v1/models", `{"x":1}`, fullHeaders(), http.StatusBadRequest, false, "", ""},
		{"upgrade header", false, http.MethodPost, "/v1/messages", anthropicBody, withHeader(fullHeaders(), "Upgrade", "websocket"), http.StatusBadRequest, false, "", ""},
		{"upgrade via connection", false, http.MethodPost, "/v1/messages", anthropicBody, withHeader(fullHeaders(), "Connection", "keep-alive, Upgrade"), http.StatusBadRequest, false, "", ""},
		{"upgrade on wrong method", false, http.MethodGet, "/v1/messages", "", withHeader(fullHeaders(), "Upgrade", "websocket"), http.StatusMethodNotAllowed, false, "POST", ""},
		{"upgrade on unknown path", false, http.MethodPost, "/v1/unknown", "{}", withHeader(fullHeaders(), "Upgrade", "websocket"), http.StatusNotFound, false, "", ""},
		{"unauthenticated known path", false, http.MethodPost, "/v1/messages", anthropicBody, map[string]string{HeaderRole: "extension"}, http.StatusForbidden, false, "", ""},
		{"unauthenticated unknown v1 path", false, http.MethodPost, "/v1/unknown", "{}", map[string]string{HeaderRole: "extension"}, http.StatusForbidden, false, "", ""},
		{"unauthenticated outside prefix", false, http.MethodPost, "/admin", "{}", map[string]string{HeaderRole: "extension"}, http.StatusNotFound, false, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rl, counts, capture := newCaptureRelay(t, Config{EnableOpenAIRoutes: tc.openAI}, "sk-matrix-secret", nil)
			var req *http.Request
			if tc.body == "" {
				req = httptest.NewRequest(tc.method, tc.target, nil)
			} else {
				req = httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.body))
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := serveRecorder(rl, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantAllow != "" {
				if got := rec.Header().Get("Allow"); got != tc.wantAllow {
					t.Fatalf("Allow=%q want %q", got, tc.wantAllow)
				}
			}
			reqs := capture.snapshot()
			if tc.wantUpstream {
				if len(reqs) != 1 {
					t.Fatalf("upstream calls=%d want 1", len(reqs))
				}
				if tc.wantQuery != "" && reqs[0].rawQuery != tc.wantQuery {
					t.Fatalf("upstream query=%q want %q", reqs[0].rawQuery, tc.wantQuery)
				}
			} else if len(reqs) != 0 {
				t.Fatalf("rejected request reached upstream %d times", len(reqs))
			}
			total, denied, ue := counts.snapshot()
			wantDenied := int64(0)
			switch tc.wantStatus {
			case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed:
				wantDenied = 1
			}
			if total != 1 || denied != wantDenied || ue != 0 {
				t.Fatalf("counters total=%d denied=%d upstreamErr=%d, want 1/%d/0", total, denied, ue, wantDenied)
			}
		})
	}

	t.Run("chunked empty models get succeeds", func(t *testing.T) {
		rl, counts, capture := newCaptureRelay(t, Config{}, "sk-matrix-secret", nil)
		req := httptest.NewRequest(http.MethodGet, "/v1/models", strings.NewReader(""))
		req.Header.Set(HeaderRole, "full")
		req.ContentLength = -1
		req.TransferEncoding = []string{"chunked"}
		rec := serveRecorder(rl, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if len(capture.snapshot()) != 1 {
			t.Fatalf("upstream calls=%d want 1", len(capture.snapshot()))
		}
		if total, denied, _ := counts.snapshot(); total != 1 || denied != 0 {
			t.Fatalf("counters total=%d denied=%d want 1/0", total, denied)
		}
	})
}

func TestClientCancellationAndDeadlineClassification(t *testing.T) {
	t.Run("client cancellation before headers", func(t *testing.T) {
		started := make(chan struct{})
		rl, counts, _ := newCaptureRelay(t, Config{}, "sk-cancel-secret", func(req *http.Request) (*http.Response, error) {
			close(started)
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()).WithContext(ctx)
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			rl.ServeHTTP(rec, req)
		}()
		waitSignal(t, started, "upstream request start")
		cancel()
		waitSignal(t, done, "ServeHTTP exit after cancel")
		if rec.Code != statusClientClosedRequest {
			t.Fatalf("status=%d want %d body=%s", rec.Code, statusClientClosedRequest, rec.Body.String())
		}
		var env relayErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode error: %v", err)
		}
		if env.Error.Type != "request_canceled" {
			t.Fatalf("error.type=%q want request_canceled", env.Error.Type)
		}
		total, denied, ue := counts.snapshot()
		if total != 1 || denied != 0 || ue != 0 {
			t.Fatalf("counters total=%d denied=%d upstreamErr=%d want 1/0/0", total, denied, ue)
		}
	})

	t.Run("request deadline exceeded", func(t *testing.T) {
		rl, counts, _ := newCaptureRelay(t, Config{}, "sk-deadline-secret", func(req *http.Request) (*http.Response, error) {
			return nil, req.Context().Err()
		})
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()).WithContext(ctx)
		rec := serveRecorder(rl, req)
		if rec.Code != http.StatusGatewayTimeout {
			t.Fatalf("status=%d want 504 body=%s", rec.Code, rec.Body.String())
		}
		var env relayErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode error: %v", err)
		}
		if env.Error.Type != "gateway_timeout" || !strings.Contains(env.Error.Message, "deadline") {
			t.Fatalf("unexpected error envelope: %+v", env)
		}
		total, denied, ue := counts.snapshot()
		if total != 1 || denied != 0 || ue != 0 {
			t.Fatalf("counters total=%d denied=%d upstreamErr=%d want 1/0/0", total, denied, ue)
		}
	})

	t.Run("generic upstream error hides details", func(t *testing.T) {
		rl, counts, _ := newCaptureRelay(t, Config{}, "sk-upstream-secret", func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp upstream.example.com:443 failed for sk-upstream-secret")
		})
		rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d want 502 body=%s", rec.Code, rec.Body.String())
		}
		var env relayErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode error: %v", err)
		}
		if env.Error.Type != "bad_gateway" || env.Error.Message != "upstream request failed" {
			t.Fatalf("unexpected error envelope: %+v", env)
		}
		raw := rec.Body.String()
		for _, forbidden := range []string{"upstream.example.com", "sk-upstream-secret", "dial tcp"} {
			if strings.Contains(raw, forbidden) {
				t.Fatalf("error body leaked %q: %s", forbidden, raw)
			}
		}
		if _, _, ue := counts.snapshot(); ue != 1 {
			t.Fatalf("upstreamErr=%d want 1", ue)
		}
	})

	t.Run("upstream timeout classification", func(t *testing.T) {
		rl, counts, _ := newCaptureRelay(t, Config{}, "sk-timeout-secret", func(*http.Request) (*http.Response, error) {
			return nil, timeoutNetError{}
		})
		rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
		if rec.Code != http.StatusGatewayTimeout {
			t.Fatalf("status=%d want 504 body=%s", rec.Code, rec.Body.String())
		}
		var env relayErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode error: %v", err)
		}
		if env.Error.Type != "gateway_timeout" || !strings.Contains(env.Error.Message, "timeout") {
			t.Fatalf("unexpected error envelope: %+v", env)
		}
		if strings.Contains(rec.Body.String(), "sk-timeout-secret") {
			t.Fatalf("error body leaked secret: %s", rec.Body.String())
		}
		if _, _, ue := counts.snapshot(); ue != 1 {
			t.Fatalf("upstreamErr=%d want 1", ue)
		}
	})
}

type timeoutNetError struct{}

func (timeoutNetError) Error() string   { return "upstream timeout sk-timeout-secret" }
func (timeoutNetError) Timeout() bool   { return true }
func (timeoutNetError) Temporary() bool { return true }

type chunkRecorder struct {
	mu          sync.Mutex
	header      http.Header
	status      int
	body        strings.Builder
	flushes     int
	flushedData chan int
}

func newChunkRecorder() *chunkRecorder {
	return &chunkRecorder{
		header:      make(http.Header),
		flushedData: make(chan int, 8),
	}
}

func (c *chunkRecorder) Header() http.Header { return c.header }

func (c *chunkRecorder) WriteHeader(status int) {
	c.mu.Lock()
	if c.status == 0 {
		c.status = status
	}
	c.mu.Unlock()
}

func (c *chunkRecorder) Write(p []byte) (int, error) {
	c.mu.Lock()
	if c.status == 0 {
		c.status = http.StatusOK
	}
	n, err := c.body.Write(p)
	c.mu.Unlock()
	return n, err
}

func (c *chunkRecorder) Flush() {
	c.mu.Lock()
	c.flushes++
	n := c.body.Len()
	c.mu.Unlock()
	if n > 0 {
		select {
		case c.flushedData <- n:
		default:
		}
	}
}

func (c *chunkRecorder) snapshot() (status, flushes int, body string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status, c.flushes, c.body.String()
}

type gatedSSEBody struct {
	chunks [][]byte
	idx    int
	gate   <-chan struct{}
	closed atomic.Bool
}

func (b *gatedSSEBody) Read(p []byte) (int, error) {
	switch b.idx {
	case 0:
		b.idx++
		return copy(p, b.chunks[0]), nil
	case 1:
		b.idx++
		<-b.gate
		return copy(p, b.chunks[1]), nil
	default:
		return 0, io.EOF
	}
}

func (b *gatedSSEBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestStreamingResponseFlushesBeforeCompletion(t *testing.T) {
	gate := make(chan struct{})
	firstChunk := []byte("event: message_start\ndata: {\"type\":\"message_start\"}\n\n")
	secondChunk := []byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	body := &gatedSSEBody{chunks: [][]byte{firstChunk, secondChunk}, gate: gate}
	rl, counts, _ := newCaptureRelay(t, Config{}, "sk-stream-secret", func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       body,
			Request:    req,
		}, nil
	})

	w := newChunkRecorder()
	req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())
	done := make(chan struct{})
	go func() {
		defer close(done)
		rl.ServeHTTP(w, req)
	}()

	select {
	case <-w.flushedData:
	case <-time.After(5 * time.Second):
		t.Fatal("first SSE chunk was not flushed before the upstream body completed")
	}
	status, flushes, partial := w.snapshot()
	if status != http.StatusOK {
		t.Fatalf("status=%d want 200", status)
	}
	if !strings.Contains(partial, "message_start") {
		t.Fatalf("partial body=%q missing first chunk", partial)
	}
	if strings.Contains(partial, "message_stop") {
		t.Fatalf("second chunk arrived before upstream release: %q", partial)
	}
	if flushes == 0 {
		t.Fatal("flush count is zero after first chunk")
	}

	close(gate)
	waitSignal(t, done, "streaming request completion")
	status, flushes, full := w.snapshot()
	if status != http.StatusOK {
		t.Fatalf("final status=%d want 200", status)
	}
	if !strings.Contains(full, "message_start") || !strings.Contains(full, "message_stop") {
		t.Fatalf("final body=%q missing SSE events", full)
	}
	if flushes < 2 {
		t.Fatalf("flush count=%d want at least 2", flushes)
	}
	if !body.closed.Load() {
		t.Fatal("upstream streaming body was not closed")
	}
	if _, _, ue := counts.snapshot(); ue != 0 {
		t.Fatalf("upstreamErr=%d want 0", ue)
	}
}

func TestLargeRequestBodyAndErrorResponseStreamThrough(t *testing.T) {
	const payloadSize = 1 << 20
	requestPayload := strings.Repeat("q", payloadSize)
	responsePayload := strings.Repeat("e", payloadSize)
	rl, counts, capture := newCaptureRelay(t, Config{}, "sk-large-secret", func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": {"text/plain"}},
			Body:       io.NopCloser(strings.NewReader(responsePayload)),
			Request:    req,
		}, nil
	})
	rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", requestPayload, fullHeaders()))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d want 400", rec.Code)
	}
	reqs := capture.snapshot()
	if len(reqs) != 1 || len(reqs[0].body) != payloadSize {
		t.Fatalf("upstream request body length=%d want %d", len(reqs[0].body), payloadSize)
	}
	if reqs[0].body != requestPayload {
		t.Fatal("large request body was altered in transit")
	}
	if rec.Body.Len() != payloadSize || rec.Body.String() != responsePayload {
		t.Fatalf("error response body length=%d want %d", rec.Body.Len(), payloadSize)
	}
	total, denied, ue := counts.snapshot()
	if total != 1 || denied != 0 || ue != 0 {
		t.Fatalf("counters total=%d denied=%d upstreamErr=%d want 1/0/0", total, denied, ue)
	}
}

func TestStatusViewRedactsHostPathQueryAndSecrets(t *testing.T) {
	cases := []struct {
		name      string
		cfg       Config
		key       string
		wantHost  string
		wantTitle string
		forbidden []string
	}{
		{
			name: "ready snapshot hides path and key",
			cfg: Config{
				UpstreamBaseURL:        "https://relay-upstream.example.com/tenant/secret/v1",
				AuthMode:               "bearer",
				AllowedDevices:         "device-1, device-2",
				EnableOpenAIRoutes:     true,
				UpstreamTimeoutSeconds: 120,
			},
			key:       "sk-super-secret-value",
			wantHost:  "relay-upstream.example.com",
			wantTitle: "Ready",
			forbidden: []string{"sk-super-secret-value", "/tenant/secret", "upstream_base_url"},
		},
		{
			name: "invalid url with query hides query and key",
			cfg: Config{
				UpstreamBaseURL: "https://relay-upstream.example.com/hook?token=abc123",
			},
			key:       "sk-query-secret-value",
			wantHost:  "relay-upstream.example.com",
			wantTitle: "Not ready",
			forbidden: []string{"sk-query-secret-value", "token=abc123", "/hook"},
		},
		{
			name: "hostless url renders invalid marker",
			cfg: Config{
				UpstreamBaseURL: "https://:8080",
			},
			key:       "sk-hostless-secret",
			wantHost:  "invalid URL",
			wantTitle: "Not ready",
			forbidden: []string{"sk-hostless-secret", ":8080"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp()
			a.mu.Lock()
			a.snap = buildSnapshot(tc.cfg, tc.key)
			a.hubBase = "https://hub.example.com"
			a.mu.Unlock()
			view, err := a.renderStatus(context.Background(), nil)
			if err != nil {
				t.Fatalf("renderStatus: %v", err)
			}
			if err := wire.CheckView(view); err != nil {
				t.Fatalf("CheckView: %v", err)
			}
			raw, err := json.Marshal(view)
			if err != nil {
				t.Fatalf("marshal view: %v", err)
			}
			text := string(raw)
			if !strings.Contains(text, tc.wantTitle) {
				t.Fatalf("view missing readiness title %q: %s", tc.wantTitle, text)
			}
			if !strings.Contains(text, tc.wantHost) {
				t.Fatalf("view missing host %q: %s", tc.wantHost, text)
			}
			for _, bad := range tc.forbidden {
				if strings.Contains(text, bad) {
					t.Fatalf("view leaked %q: %s", bad, text)
				}
			}
		})
	}
}
