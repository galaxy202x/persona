package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

type closeTrackingBody struct {
	io.Reader
	closed atomic.Bool
}

func (b *closeTrackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

type errReader struct {
	err error
}

func (e errReader) Read([]byte) (int, error) {
	return 0, e.err
}

func (e errReader) Close() error {
	return nil
}

func TestNonCanonicalRoleAndDeviceHeadersFailClosed(t *testing.T) {
	up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	t.Run("non-canonical role headers fail closed", func(t *testing.T) {
		rl, _ := newTestRelay(t, Config{}, "k", srv.URL)
		cases := []struct {
			name   string
			header http.Header
		}{
			{
				name:   "canonical full plus lowercase extension",
				header: http.Header{HeaderRole: {"full"}, "x-persona-role": {"extension"}},
			},
			{
				name:   "canonical full plus lowercase full duplicate",
				header: http.Header{HeaderRole: {"full"}, "x-persona-role": {"full"}},
			},
			{
				name:   "lowercase whitespace full",
				header: http.Header{"x-persona-role": {" full "}},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(anthropicBody))
				req.Header = tc.header.Clone()
				rec := serveRecorder(rl, req)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("code=%d want 403", rec.Code)
				}
			})
		}
	})

	t.Run("multi-value, non-canonical and whitespace device headers fail closed", func(t *testing.T) {
		rl, _ := newTestRelay(t, Config{AllowedDevices: "allowed-device, master"}, "k", srv.URL)
		cases := []struct {
			name   string
			header http.Header
		}{
			{
				name:   "duplicate canonical allowed plus disallowed",
				header: http.Header{HeaderRole: {"full"}, HeaderDevice: {"allowed-device", "other-device"}},
			},
			{
				name:   "duplicate canonical empty plus disallowed",
				header: http.Header{HeaderRole: {"full"}, HeaderDevice: {"", "other-device"}},
			},
			{
				name:   "canonical allowed plus lowercase disallowed",
				header: http.Header{HeaderRole: {"full"}, HeaderDevice: {"allowed-device"}, "x-persona-device": {"other-device"}},
			},
			{
				name:   "canonical allowed plus lowercase duplicate allowed",
				header: http.Header{HeaderRole: {"full"}, HeaderDevice: {"allowed-device"}, "x-persona-device": {"allowed-device"}},
			},
			{
				name:   "whitespace-only does not impersonate master",
				header: http.Header{HeaderRole: {"full"}, HeaderDevice: {"   "}},
			},
			{
				name:   "whitespace-padded device id rejected",
				header: http.Header{HeaderRole: {"full"}, HeaderDevice: {" allowed-device "}},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(anthropicBody))
				req.Header = tc.header.Clone()
				rec := serveRecorder(rl, req)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("code=%d want 403", rec.Code)
				}
			})
		}
	})

	if hits, _, _, _ := up.snapshot(); hits != 0 {
		t.Fatalf("upstream hits=%d, want 0 for all rejected identity headers", hits)
	}
}

func TestNonCanonicalInboundHeadersStrippedWithoutMutatingCaller(t *testing.T) {
	snap := buildSnapshot(Config{UpstreamBaseURL: "https://upstream.example.com", AuthMode: "x-api-key"}, "sk-sealed")
	var captured http.Header
	rt := &upstreamRoundTripper{
		snap: snap,
		base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			captured = req.Header.Clone()
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
		}),
	}

	req := httptest.NewRequest(http.MethodPost, "https://upstream.example.com/v1/messages", strings.NewReader(anthropicBody))
	req.Header = http.Header{
		"authorization":       {"Bearer inbound-secret"},
		"x-api-key":           {"sk-inbound-secret"},
		"cookie":              {"sid=inbound-cookie"},
		"proxy-authorization": {"Basic placeholder"},
		"forwarded":           {"for=192.0.2.1"},
		"x-forwarded-for":     {"192.0.2.2"},
		"x-persona-role":      {"full"},
		"x-persona-device":    {"allowed-device"},
		"connection":          {"X-Custom-Hop"},
		"x-custom-hop":        {"hop-secret"},
		"accept-encoding":     {"gzip"},
		"Anthropic-Version":   {"2023-06-01"},
	}
	origCopy := req.Header.Clone()

	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()

	// Caller's header map must remain untouched.
	if len(req.Header) != len(origCopy) || req.Header["authorization"][0] != "Bearer inbound-secret" {
		t.Fatalf("RoundTrip mutated caller headers: %v", req.Header)
	}

	// Verify no forbidden canonical or non-canonical keys reached the base transport.
	for k, vals := range captured {
		lower := strings.ToLower(k)
		switch {
		case lower == "authorization",
			lower == "cookie",
			lower == "proxy-authorization",
			lower == "forwarded",
			lower == "connection",
			lower == "x-custom-hop",
			strings.HasPrefix(lower, "x-forwarded-"),
			strings.HasPrefix(lower, "x-persona-"):
			t.Fatalf("forbidden header %q=%v leaked to upstream", k, vals)
		case lower == "x-api-key":
			if k != "X-Api-Key" || len(vals) != 1 || vals[0] != "sk-sealed" {
				t.Fatalf("unexpected x-api-key entry %q=%v", k, vals)
			}
		case lower == "accept-encoding":
			if k != "Accept-Encoding" || len(vals) != 1 || vals[0] != "identity" {
				t.Fatalf("unexpected accept-encoding entry %q=%v", k, vals)
			}
		}
	}
	if got := captured.Get("X-Api-Key"); got != "sk-sealed" {
		t.Fatalf("X-Api-Key=%q want sk-sealed", got)
	}
	if got := captured.Get("Anthropic-Version"); got != "2023-06-01" {
		t.Fatalf("Anthropic-Version=%q want 2023-06-01", got)
	}
}

func TestQuerySmugglingSemicolonStripped(t *testing.T) {
	var seenQueries []string
	_, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		seenQueries = append(seenQueries, r.URL.RawQuery)
		_, _ = w.Write([]byte(`{"data":[]}`))
	})
	rl, _ := newTestRelay(t, Config{}, "k", srv.URL)

	// Clean query passes through intact.
	rec := serveRecorder(rl, testRequest(http.MethodGet, "/v1/models?limit=20&after_id=abc", "", fullHeaders()))
	if rec.Code != http.StatusOK {
		t.Fatalf("clean query code=%d", rec.Code)
	}

	// Semicolon-smuggled parameter is dropped by ReverseProxy's cleanQueryParams.
	rec = serveRecorder(rl, testRequest(http.MethodGet, "/v1/models?limit=20;injected=1&after_id=abc", "", fullHeaders()))
	if rec.Code != http.StatusOK {
		t.Fatalf("semicolon query code=%d", rec.Code)
	}

	if len(seenQueries) != 2 {
		t.Fatalf("seenQueries=%v want 2 entries", seenQueries)
	}
	if seenQueries[0] != "limit=20&after_id=abc" {
		t.Fatalf("clean query = %q, want limit=20&after_id=abc", seenQueries[0])
	}
	if strings.Contains(seenQueries[1], ";") || strings.Contains(seenQueries[1], "injected") {
		t.Fatalf("semicolon-smuggled query leaked upstream: %q", seenQueries[1])
	}
	if seenQueries[1] != "after_id=abc" {
		t.Fatalf("sanitized query = %q, want after_id=abc", seenQueries[1])
	}
}

func TestProtocolUpgradeRequestsAndUpstream101Rejected(t *testing.T) {
	t.Run("inbound upgrade headers rejected before upstream", func(t *testing.T) {
		up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		})
		rl, counts := newTestRelay(t, Config{}, "k", srv.URL)

		cases := []http.Header{
			{HeaderRole: {"full"}, "Connection": {"Upgrade"}, "Upgrade": {"websocket"}},
			{HeaderRole: {"full"}, "upgrade": {"h2c"}},
			{HeaderRole: {"full"}, "connection": {"keep-alive, Upgrade"}},
			{HeaderRole: {"full"}, "Connection": {"Upgrade"}, "Upgrade": {"\x00bad"}},
		}
		for i, hdr := range cases {
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(anthropicBody))
			req.Header = hdr
			rec := serveRecorder(rl, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("case %d code=%d want 400 body=%s", i, rec.Code, rec.Body.String())
			}
		}
		if hits, _, _, _ := up.snapshot(); hits != 0 {
			t.Fatalf("upstream hits=%d want 0", hits)
		}
		_, denied, ue := counts.snapshot()
		if denied != int64(len(cases)) || ue != 0 {
			t.Fatalf("denied=%d upstreamErr=%d want %d/0", denied, ue, len(cases))
		}
	})

	t.Run("upstream 101 switching protocols rejected and closed", func(t *testing.T) {
		body := &closeTrackingBody{Reader: strings.NewReader("raw-tunnel")}
		snap := buildSnapshot(Config{UpstreamBaseURL: "https://upstream.example.com"}, "k")
		counts := &counters{}
		rl := newRelay(func() *snapshot { return snap }, counts, "")
		rl.upstreamTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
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
			t.Fatalf("code=%d want 502 body=%s", rec.Code, rec.Body.String())
		}
		if !body.closed.Load() {
			t.Fatal("upstream 101 response body was not closed")
		}
		if _, _, ue := counts.snapshot(); ue != 1 {
			t.Fatalf("upstreamErr=%d want 1", ue)
		}
	})
}

func TestUpstreamRedirectStripsAllHeadersTrailersAndClosesBody(t *testing.T) {
	body := &closeTrackingBody{Reader: strings.NewReader("redirect payload")}
	snap := buildSnapshot(Config{UpstreamBaseURL: "https://upstream.example.com"}, "k")
	counts := &counters{}
	rl := newRelay(func() *snapshot { return snap }, counts, "")
	rl.upstreamTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Status:     "302 Found",
			Header: http.Header{
				"Location":        {"https://evil.example/steal"},
				"Set-Cookie":      {"a=b; Path=/"},
				"Refresh":         {"0; url=https://evil.example/meta"},
				"Link":            {"<https://evil.example/next>; rel=next"},
				"X-Upstream-Leak": {"sensitive-upstream-header"},
				"Cache-Control":   {"public, max-age=3600"},
			},
			Trailer: http.Header{"X-Evil-Trailer": nil},
			Body:    body,
			Request: req,
		}, nil
	})

	rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("code=%d want 502", rec.Code)
	}
	if !body.closed.Load() {
		t.Fatal("upstream 3xx body was not closed")
	}
	for _, forbidden := range []string{"Location", "Set-Cookie", "Refresh", "Link", "X-Upstream-Leak", "Trailer"} {
		if got := rec.Header().Values(forbidden); len(got) != 0 {
			t.Fatalf("3xx response leaked header %s=%v", forbidden, got)
		}
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q want no-store", got)
	}
	var env relayErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error JSON: %v", err)
	}
	if env.Error.Type != "bad_gateway" || !strings.Contains(env.Error.Message, "redirects") {
		t.Fatalf("unexpected error body: %+v", env)
	}
	if _, _, ue := counts.snapshot(); ue != 1 {
		t.Fatalf("upstreamErr=%d want 1", ue)
	}
}

func TestNonCanonicalResponseSetCookieAndLocationStripped(t *testing.T) {
	snap := buildSnapshot(Config{UpstreamBaseURL: "https://upstream.example.com"}, "k")
	rl := newRelay(func() *snapshot { return snap }, &counters{}, "")
	rl.upstreamTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"set-cookie":   {"sid=secret"},
				"location":     {"https://evil.example"},
				"Content-Type": {"application/json"},
			},
			Body:    io.NopCloser(strings.NewReader(`{"ok":true}`)),
			Request: req,
		}, nil
	})

	rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200", rec.Code)
	}
	for k := range rec.Header() {
		if strings.EqualFold(k, "Set-Cookie") || strings.EqualFold(k, "Location") {
			t.Fatalf("response leaked header %q", k)
		}
	}
}

func TestClientCancellationPropagatesAndSkipsUpstreamErrorCounter(t *testing.T) {
	t.Run("pre-header client cancellation", func(t *testing.T) {
		upstreamStarted := make(chan struct{})
		upstreamCanceled := make(chan struct{})
		_, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
			close(upstreamStarted)
			<-r.Context().Done()
			close(upstreamCanceled)
		})
		rl, counts := newTestRelay(t, Config{}, "k", srv.URL)

		ctx, cancel := context.WithCancel(context.Background())
		req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()).WithContext(ctx)
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			rl.ServeHTTP(rec, req)
		}()

		select {
		case <-upstreamStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("upstream did not receive request")
		}
		cancel()

		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("ServeHTTP did not exit after client cancel")
		}
		select {
		case <-upstreamCanceled:
		case <-time.After(3 * time.Second):
			t.Fatal("upstream context was not canceled")
		}
		if rec.Code != statusClientClosedRequest {
			t.Fatalf("code=%d want %d", rec.Code, statusClientClosedRequest)
		}
		if _, _, ue := counts.snapshot(); ue != 0 {
			t.Fatalf("requestsUpstreamErr=%d want 0 on client cancel", ue)
		}
	})

	t.Run("mid-stream SSE client disconnect cancels upstream", func(t *testing.T) {
		upstreamCanceled := make(chan struct{})
		_, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl := w.(http.Flusher)
			fmt.Fprint(w, "event: first\ndata: hello\n\n")
			fl.Flush()
			<-r.Context().Done()
			close(upstreamCanceled)
		})
		rl, counts := newTestRelay(t, Config{}, "k", srv.URL)
		proxySrv := httptest.NewServer(rl)
		t.Cleanup(proxySrv.Close)

		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, proxySrv.URL+"/v1/messages", strings.NewReader(anthropicBody))
		req.Header.Set(HeaderRole, "full")
		client := &http.Client{Transport: &http.Transport{}}
		t.Cleanup(client.CloseIdleConnections)

		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("stream request: %v", err)
		}
		buf := make([]byte, 256)
		n, err := resp.Body.Read(buf)
		if err != nil || !strings.Contains(string(buf[:n]), "first") {
			t.Fatalf("first chunk read n=%d err=%v data=%q", n, err, buf[:n])
		}
		// Abort client stream mid-response.
		cancel()
		_ = resp.Body.Close()

		select {
		case <-upstreamCanceled:
		case <-time.After(3 * time.Second):
			t.Fatal("mid-stream client disconnect did not cancel upstream request")
		}
		if _, _, ue := counts.snapshot(); ue != 0 {
			t.Fatalf("requestsUpstreamErr=%d want 0 on mid-stream client disconnect", ue)
		}
	})
}

func TestUpstreamHeaderTimeoutReturns504(t *testing.T) {
	upstreamDone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
		close(upstreamDone)
	}))
	t.Cleanup(srv.Close)

	snap := buildSnapshot(Config{UpstreamBaseURL: srv.URL, UpstreamTimeoutSeconds: 10}, "k")
	counts := &counters{}
	rl := newRelay(func() *snapshot { return snap }, counts, "")
	rl.pool.factory = func(time.Duration) pooledTransport {
		tr := newUpstreamTransport(50 * time.Millisecond)
		tr.Proxy = nil
		return tr
	}
	t.Cleanup(rl.CloseIdleConnections)

	rec := serveRecorder(rl, testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders()))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("code=%d want 504 body=%s", rec.Code, rec.Body.String())
	}
	var env relayErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if env.Error.Type != "gateway_timeout" {
		t.Fatalf("error.type=%q want gateway_timeout", env.Error.Type)
	}
	if _, _, ue := counts.snapshot(); ue != 1 {
		t.Fatalf("requestsUpstreamErr=%d want 1", ue)
	}
	select {
	case <-upstreamDone:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream request did not terminate after header timeout")
	}
}

func TestGetModelsEmptyBodyReadErrorAndChunkedNormalization(t *testing.T) {
	var seenCL []int64
	var seenTE [][]string
	up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		seenCL = append(seenCL, r.ContentLength)
		seenTE = append(seenTE, append([]string(nil), r.TransferEncoding...))
		_, _ = w.Write([]byte(`{"data":[]}`))
	})
	rl, counts := newTestRelay(t, Config{}, "k", srv.URL)

	// 1. Failing body reader on chunked GET /v1/models must fail closed with 400.
	badReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	badReq.Header.Set(HeaderRole, "full")
	badReq.ContentLength = -1
	badReq.Body = errReader{err: errors.New("corrupt chunk")}
	rec := serveRecorder(rl, badReq)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("read error code=%d want 400", rec.Code)
	}

	// 2. Canceled context during body probe returns 499 and does not hit upstream.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	canceledReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil).WithContext(ctx)
	canceledReq.Header.Set(HeaderRole, "full")
	canceledReq.ContentLength = -1
	canceledReq.Body = errReader{err: context.Canceled}
	rec = serveRecorder(rl, canceledReq)
	if rec.Code != statusClientClosedRequest {
		t.Fatalf("canceled body probe code=%d want %d", rec.Code, statusClientClosedRequest)
	}

	// 3. Truly empty chunked GET /v1/models succeeds and reaches upstream without Transfer-Encoding: chunked.
	emptyChunked := httptest.NewRequest(http.MethodGet, "/v1/models", strings.NewReader(""))
	emptyChunked.Header.Set(HeaderRole, "full")
	emptyChunked.ContentLength = -1
	emptyChunked.TransferEncoding = []string{"chunked"}
	rec = serveRecorder(rl, emptyChunked)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty chunked GET code=%d body=%s", rec.Code, rec.Body.String())
	}

	if hits, _, _, _ := up.snapshot(); hits != 1 {
		t.Fatalf("upstream hits=%d want 1", hits)
	}
	if len(seenCL) != 1 || seenCL[0] != 0 || len(seenTE[0]) != 0 {
		t.Fatalf("upstream saw ContentLength=%v TransferEncoding=%v, want 0/empty", seenCL, seenTE)
	}
	_, denied, ue := counts.snapshot()
	if denied != 1 || ue != 0 {
		t.Fatalf("denied=%d upstreamErr=%d want 1/0", denied, ue)
	}
}

func TestConfigAndUIValidationHardening(t *testing.T) {
	invalidURLs := []string{
		"https://api.example.com:",
		"https://api.example.com:0",
		"https://api.example.com:65536",
		"https://api.example.com:99999",
		"https://api.example.com/v1?key=secret",
		"https://api.example.com/v1?",
		"https://api.example.com/v1#frag",
		"https://api.example.com/v1/../admin",
		"https://api.example.com/v1%2fadmin",
		"https://:8080",
	}
	for _, raw := range invalidURLs {
		snap := buildSnapshot(Config{UpstreamBaseURL: raw}, "sk-valid")
		if snap.ready {
			t.Fatalf("URL %q should be rejected as not ready", raw)
		}
	}

	// Whitespace-only secret must not report "configured" in status UI.
	wsSnap := buildSnapshot(Config{UpstreamBaseURL: "https://api.example.com"}, "   \n\t ")
	if wsSnap.ready || wsSnap.apiKey != "" || wsSnap.keyState != apiKeyMissing {
		t.Fatalf("whitespace key snapshot = ready:%v key:%q state:%v", wsSnap.ready, wsSnap.apiKey, wsSnap.keyState)
	}
	a := newApp()
	a.mu.Lock()
	a.snap = wsSnap
	a.mu.Unlock()
	view, err := a.renderStatus(context.Background(), nil)
	if err != nil {
		t.Fatalf("renderStatus: %v", err)
	}
	rawView, _ := json.Marshal(view)
	if strings.Contains(string(rawView), `"text":"configured"`) {
		t.Fatalf("whitespace-only API key rendered as configured: %s", rawView)
	}

	// Leading/trailing whitespace around a valid key is trimmed cleanly.
	trimSnap := buildSnapshot(Config{UpstreamBaseURL: "https://api.example.com"}, "  sk-trimmed-key\r\n")
	if !trimSnap.ready || trimSnap.apiKey != "sk-trimmed-key" || trimSnap.keyState != apiKeyValid {
		t.Fatalf("trimmed key snapshot = ready:%v key:%q state:%v reason:%q",
			trimSnap.ready, trimSnap.apiKey, trimSnap.keyState, trimSnap.reason)
	}

	// Embedded CR/LF/NUL and bearer-mode internal whitespace are rejected and never leaked in UI.
	badKeys := []struct {
		mode string
		key  string
	}{
		{"x-api-key", "sk-leak-check\r\nX-Injected: 1"},
		{"x-api-key", "sk-leak-check\x00tail"},
		{"bearer", "sk-leak-check\nsecond-line"},
		{"bearer", "sk-token with-space"},
	}
	for _, tc := range badKeys {
		snap := buildSnapshot(Config{UpstreamBaseURL: "https://api.example.com", AuthMode: tc.mode}, tc.key)
		if snap.ready || snap.apiKey != "" || snap.keyState != apiKeyInvalid {
			t.Fatalf("bad key (%s, %q) snapshot = ready:%v key:%q state:%v",
				tc.mode, tc.key, snap.ready, snap.apiKey, snap.keyState)
		}
		a.mu.Lock()
		a.snap = snap
		a.mu.Unlock()
		v, err := a.renderStatus(context.Background(), nil)
		if err != nil {
			t.Fatalf("renderStatus: %v", err)
		}
		raw, _ := json.Marshal(v)
		text := string(raw)
		if strings.Contains(text, "sk-leak-check") || strings.Contains(text, "X-Injected") || strings.Contains(text, "sk-token") {
			t.Fatalf("status UI leaked invalid key material: %s", text)
		}
		if !strings.Contains(text, `"text":"invalid"`) {
			t.Fatalf("status UI should report invalid key state: %s", text)
		}
	}

	// Hostless URL with port shows "invalid URL" rather than ":8080".
	a.mu.Lock()
	a.snap = buildSnapshot(Config{UpstreamBaseURL: "https://:8080"}, "sk-valid")
	a.mu.Unlock()
	v, err := a.renderStatus(context.Background(), nil)
	if err != nil {
		t.Fatalf("renderStatus: %v", err)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), `":8080"`) || !strings.Contains(string(raw), `"invalid URL"`) {
		t.Fatalf("hostless URL should render as invalid URL: %s", raw)
	}
}
