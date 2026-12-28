package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

func assertErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var rpcErr *ext.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != code {
		t.Fatalf("error = %v, want code %q", err, code)
	}
}

func probeClient(t *testing.T, handler http.HandlerFunc, timeoutSeconds int) *hindsightClient {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	cfg, err := normalizeConfig(config{Endpoint: server.URL, Enabled: true, OwnerID: "test-owner", TimeoutSeconds: timeoutSeconds}, "")
	if err != nil {
		t.Fatal(err)
	}
	return newClient(t.Context(), cfg, "", server.Client())
}

func TestNormalizeConfigRejectsUnsafeEndpointsAndBounds(t *testing.T) {
	defaults, err := normalizeConfig(config{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if defaults.BankPrefix != "persona" || defaults.DatasetID != "default" || defaults.TimeoutSeconds != 120 || defaults.Endpoint != "" {
		t.Fatalf("unexpected defaults: %+v", defaults)
	}
	trimmed, err := normalizeConfig(config{Endpoint: "https://hindsight.example/", Enabled: true, OwnerID: "owner"}, "")
	if err != nil || trimmed.Endpoint != "https://hindsight.example" {
		t.Fatalf("trailing slash trim: %+v %v", trimmed, err)
	}
	validEndpoints := []string{
		"https://hindsight.example",
		"http://127.0.0.1:8080",
		"http://127.0.0.2:9000",
		"http://[::1]:8080",
		"http://host.persona.internal:8080",
		"https://host.persona.internal",
	}
	for _, endpoint := range validEndpoints {
		if _, err := normalizeConfig(config{Endpoint: endpoint, Enabled: true, OwnerID: "owner", TimeoutSeconds: 600}, ""); err != nil {
			t.Fatalf("valid endpoint %q rejected: %v", endpoint, err)
		}
	}
	invalidConfigs := []struct {
		name string
		cfg  config
		key  string
	}{
		{"uppercase prefix", config{BankPrefix: "Persona"}, ""},
		{"dash prefix", config{BankPrefix: "-persona"}, ""},
		{"long prefix", config{BankPrefix: strings.Repeat("a", 25)}, ""},
		{"control dataset", config{DatasetID: "bad\x00dataset"}, ""},
		{"long dataset", config{DatasetID: strings.Repeat("a", 129)}, ""},
		{"padded dataset", config{DatasetID: " padded "}, ""},
		{"negative timeout", config{TimeoutSeconds: -1}, ""},
		{"large timeout", config{TimeoutSeconds: 601}, ""},
		{"endpoint credentials", config{Endpoint: "https://user:pass@hindsight.example", Enabled: true, OwnerID: "owner"}, ""},
		{"endpoint query", config{Endpoint: "https://hindsight.example?token=1", Enabled: true, OwnerID: "owner"}, ""},
		{"endpoint fragment", config{Endpoint: "https://hindsight.example#frag", Enabled: true, OwnerID: "owner"}, ""},
		{"endpoint path", config{Endpoint: "https://hindsight.example/api", Enabled: true, OwnerID: "owner"}, ""},
		{"remote plaintext", config{Endpoint: "http://hindsight.example", Enabled: true, OwnerID: "owner"}, ""},
		{"named localhost alias", config{Endpoint: "http://localhost:8080", Enabled: true, OwnerID: "owner"}, ""},
		{"missing host", config{Endpoint: "https:///path", Enabled: true, OwnerID: "owner"}, ""},
		{"enabled without owner", config{Endpoint: "https://hindsight.example", Enabled: true}, ""},
		{"writes without enabled", config{Endpoint: "https://hindsight.example", AllowWrites: true}, ""},
		{"key newline", config{Endpoint: "https://hindsight.example", Enabled: true, OwnerID: "owner"}, "synthetic\r\nkey"},
		{"key padded", config{Endpoint: "https://hindsight.example", Enabled: true, OwnerID: "owner"}, " synthetic-key "},
	}
	for _, tc := range invalidConfigs {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalizeConfig(tc.cfg, tc.key); err == nil {
				t.Fatalf("config accepted: %+v", tc.cfg)
			} else {
				assertErrorCode(t, err, "invalid")
			}
		})
	}
}

func TestLoopbackAndLocalEndpointRejectAliases(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "127.0.0.2", "::1"} {
		if !loopback(host) {
			t.Fatalf("%q must be numeric loopback", host)
		}
	}
	for _, host := range []string{"", "localhost", "127.0.0.1.nip.io", "203.0.113.10", "host.persona.internal"} {
		if loopback(host) {
			t.Fatalf("%q must not be treated as numeric loopback", host)
		}
	}
	for _, host := range []string{"host.persona.internal", "HOST.PERSONA.INTERNAL.", "127.0.0.1"} {
		if !localEndpoint(host) {
			t.Fatalf("%q must be a local endpoint", host)
		}
	}
	for _, host := range []string{"host.persona.internal.evil", "localhost", "hindsight.example"} {
		if localEndpoint(host) {
			t.Fatalf("%q must not be a local endpoint", host)
		}
	}
}

func TestClientRequestStatusAndResponseBounds(t *testing.T) {
	const secretBody = "SYNTHETIC-UPSTREAM-SECRET"
	oversized := `{"pad":"` + strings.Repeat("a", 8<<20) + `"}`
	var authSeen atomic.Value
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		authSeen.Store(r.Header.Values("Authorization"))
		switch r.URL.Path {
		case "/ok":
			_, _ = io.WriteString(w, `{"value":"ok"}`)
		case "/empty":
			w.WriteHeader(http.StatusOK)
		case "/badjson":
			_, _ = io.WriteString(w, `{"value":`)
		case "/oversized":
			_, _ = io.WriteString(w, oversized)
		case "/server-error":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, secretBody)
		case "/missing":
			http.NotFound(w, r)
		case "/redirect":
			w.Header().Set("Location", "/ok")
			w.WriteHeader(http.StatusFound)
		case "/no-content":
			w.WriteHeader(http.StatusNoContent)
		case "/slow":
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	cfg, err := normalizeConfig(config{Endpoint: server.URL, Enabled: true, OwnerID: "owner", TimeoutSeconds: 5}, "")
	if err != nil {
		t.Fatal(err)
	}
	client := newClient(t.Context(), cfg, "synthetic-key", server.Client())

	var ok struct {
		Value string `json:"value"`
	}
	if err := client.request(t.Context(), http.MethodGet, "/ok", nil, &ok); err != nil || ok.Value != "ok" {
		t.Fatalf("ok request: %+v %v", ok, err)
	}
	if got := authSeen.Load().([]string); len(got) != 1 || got[0] != "Bearer synthetic-key" {
		t.Fatalf("authorization header = %v", got)
	}
	if err := client.request(t.Context(), http.MethodGet, "/no-content", nil, nil); err != nil {
		t.Fatalf("no-content with nil out: %v", err)
	}
	if err := client.request(t.Context(), http.MethodGet, "/empty", nil, &ok); err == nil {
		t.Fatal("empty body accepted for JSON output")
	} else {
		assertErrorCode(t, err, "failed")
	}
	if err := client.request(t.Context(), http.MethodGet, "/badjson", nil, &ok); err == nil {
		t.Fatal("malformed JSON accepted")
	} else {
		assertErrorCode(t, err, "failed")
	}
	if err := client.request(t.Context(), http.MethodGet, "/oversized", nil, &ok); err == nil {
		t.Fatal("oversized response accepted")
	} else {
		assertErrorCode(t, err, "failed")
		if strings.Contains(err.Error(), secretBody) || strings.Contains(err.Error(), server.URL) {
			t.Fatal("response error leaked provider content or endpoint")
		}
	}
	if err := client.request(t.Context(), http.MethodGet, "/server-error", nil, &ok); err == nil {
		t.Fatal("HTTP 500 accepted")
	} else {
		var failure *httpFailure
		if !errors.As(err, &failure) || failure.status != http.StatusInternalServerError {
			t.Fatalf("HTTP 500 error = %v", err)
		}
		if missing(err) || strings.Contains(err.Error(), secretBody) || strings.Contains(err.Error(), "synthetic-key") {
			t.Fatalf("HTTP 500 error leaked content or was treated as missing: %v", err)
		}
	}
	if err := client.request(t.Context(), http.MethodGet, "/missing", nil, &ok); !missing(err) {
		t.Fatalf("404 must be reported as missing: %v", err)
	}
	if err := client.request(t.Context(), http.MethodGet, "/redirect", nil, &ok); err == nil {
		t.Fatal("redirect followed")
	} else {
		var failure *httpFailure
		if !errors.As(err, &failure) || failure.status != http.StatusFound {
			t.Fatalf("redirect error = %v", err)
		}
	}
	if err := client.request(t.Context(), http.MethodPost, "/ok", make(chan int), &ok); err == nil {
		t.Fatal("unencodable body accepted")
	} else {
		assertErrorCode(t, err, "invalid")
	}

	noKey, err := normalizeConfig(config{Endpoint: server.URL, Enabled: true, OwnerID: "owner", TimeoutSeconds: 5}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := newClient(t.Context(), noKey, "", server.Client()).request(t.Context(), http.MethodGet, "/ok", nil, &ok); err != nil {
		t.Fatal(err)
	}
	if got := authSeen.Load().([]string); len(got) != 0 {
		t.Fatalf("empty key still sent authorization header: %v", got)
	}

	before := requests.Load()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	err = client.request(canceled, http.MethodGet, "/slow", nil, &ok)
	if err == nil {
		t.Fatal("canceled request succeeded")
	}
	assertErrorCode(t, err, "not_ready")
	if strings.Contains(err.Error(), server.URL) || strings.Contains(err.Error(), "synthetic-key") {
		t.Fatalf("transport error leaked endpoint or key: %v", err)
	}
	if requests.Load() != before {
		t.Fatal("canceled request reached the provider")
	}
}

func TestClientConstructionCopiesHTTPClient(t *testing.T) {
	base := &http.Client{}
	cfg := config{Endpoint: "https://hindsight.example", Enabled: true, OwnerID: "owner", TimeoutSeconds: 7}
	client := newClient(t.Context(), cfg, "synthetic-key", base)
	if base.Timeout != 0 || base.CheckRedirect != nil {
		t.Fatalf("base client mutated: %+v", base)
	}
	if client.http == base {
		t.Fatal("client must be a copy")
	}
	if client.http.Timeout != 7*time.Second {
		t.Fatalf("timeout = %s, want 7s", client.http.Timeout)
	}
	if err := client.http.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("redirect policy = %v", err)
	}
	if client.base != "https://hindsight.example" {
		t.Fatalf("base = %q", client.base)
	}
}

func TestClientProxyDetectionEdgeCases(t *testing.T) {
	target, err := url.Parse("http://127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	if clientUsesProxy(t.Context(), nil, target) {
		t.Fatal("nil client reported proxy")
	}
	if clientUsesProxy(t.Context(), &http.Client{Transport: &http.Transport{}}, target) {
		t.Fatal("nil proxy function reported proxy")
	}
	if clientUsesProxy(t.Context(), &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unused")
	})}, target) {
		t.Fatal("non-http transport reported proxy")
	}
	failing := &http.Client{Transport: &http.Transport{Proxy: func(*http.Request) (*url.URL, error) {
		return nil, errors.New("proxy unavailable")
	}}}
	if clientUsesProxy(t.Context(), failing, target) {
		t.Fatal("proxy error reported proxy")
	}
	remote, _ := url.Parse("https://hindsight.example")
	if got := dialURL(t.Context(), remote, failing); got != remote {
		t.Fatalf("remote dial URL rewritten: %v", got)
	}
	httpsLocal, _ := url.Parse("https://127.0.0.1:8080")
	proxy := &http.Client{Transport: &http.Transport{Proxy: func(*http.Request) (*url.URL, error) {
		return &url.URL{Scheme: "http", Host: "proxy.example:3128"}, nil
	}}}
	if got := dialURL(t.Context(), httpsLocal, proxy); got != httpsLocal {
		t.Fatalf("HTTPS dial URL rewritten: %v", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestClientBankListPaginationGuards(t *testing.T) {
	cases := []struct {
		name     string
		pages    map[string]string
		want     []string
		conflict bool
		failed   bool
	}{
		{
			name: "two pages",
			pages: map[string]string{
				"0": `{"banks":[{"bank_id":"a"},{"bank_id":"b"}],"total":3,"offset":0}`,
				"2": `{"banks":[{"bank_id":"c"}],"total":3,"offset":2}`,
			},
			want: []string{"a", "b", "c"},
		},
		{name: "missing total", pages: map[string]string{"0": `{"banks":[],"offset":0}`}, conflict: true},
		{name: "offset mismatch", pages: map[string]string{"0": `{"banks":[],"total":0,"offset":5}`}, conflict: true},
		{name: "total above cap", pages: map[string]string{"0": `{"banks":[],"total":100001,"offset":0}`}, conflict: true},
		{name: "page exceeds total", pages: map[string]string{"0": `{"banks":[{"bank_id":"a"},{"bank_id":"b"}],"total":1,"offset":0}`}, conflict: true},
		{name: "empty page before total", pages: map[string]string{"0": `{"banks":[],"total":2,"offset":0}`}, conflict: true},
		{name: "empty bank id", pages: map[string]string{"0": `{"banks":[{"bank_id":""}],"total":1,"offset":0}`}, conflict: true},
		{name: "provider failure", pages: map[string]string{"0": ``}, failed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := probeClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.failed {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				body, ok := tc.pages[r.URL.Query().Get("offset")]
				if !ok {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, body)
			}, 5)
			ids, err := client.bankIDs(t.Context())
			if tc.failed {
				var failure *httpFailure
				if !errors.As(err, &failure) || failure.status != http.StatusBadGateway {
					t.Fatalf("provider failure = %v", err)
				}
				return
			}
			if tc.conflict {
				if err != errConflict || ids != nil {
					t.Fatalf("pagination guard: ids=%v err=%v", ids, err)
				}
				return
			}
			if err != nil || strings.Join(ids, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("ids=%v err=%v, want %v", ids, err, tc.want)
			}
		})
	}
}

func TestClientOperationStatusValidationAndTerminalStates(t *testing.T) {
	var calls atomic.Int64
	client := probeClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		id := strings.TrimPrefix(r.URL.Path, "/v1/default/banks/b/operations/")
		switch id {
		case "mismatch":
			_, _ = io.WriteString(w, `{"operation_id":"other","status":"completed"}`)
		case "unknown":
			_, _ = io.WriteString(w, `{"operation_id":"unknown","status":"mystery"}`)
		case "completed":
			_, _ = io.WriteString(w, `{"operation_id":"completed","status":"completed"}`)
		case "failed":
			_, _ = io.WriteString(w, `{"operation_id":"failed","status":"failed"}`)
		case "cancelled":
			_, _ = io.WriteString(w, `{"operation_id":"cancelled","status":"cancelled"}`)
		case "gone":
			_, _ = io.WriteString(w, `{"operation_id":"gone","status":"not_found"}`)
		case "missing":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}, 5)
	for _, id := range []string{"", "-leading", "has space", "slash/id", strings.Repeat("a", 129)} {
		if _, err := client.operationStatus(t.Context(), "/v1/default/banks/b", id); err == nil {
			t.Fatalf("invalid provider ID %q accepted", id)
		} else {
			assertErrorCode(t, err, "invalid")
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid provider IDs reached the provider: %d", calls.Load())
	}
	if _, err := client.operationStatus(t.Context(), "/v1/default/banks/b", "mismatch"); err == nil {
		t.Fatal("mismatched operation ID accepted")
	} else {
		assertErrorCode(t, err, "invalid")
	}
	if op, err := client.waitOperation(t.Context(), "/v1/default/banks/b", "completed"); err != nil || op.Status != "completed" {
		t.Fatalf("completed operation: %+v %v", op, err)
	}
	for _, status := range []string{"unknown", "failed", "cancelled", "gone"} {
		if _, err := client.waitOperation(t.Context(), "/v1/default/banks/b", status); err == nil {
			t.Fatalf("status %q accepted", status)
		}
	}
	if _, err := client.waitOperation(t.Context(), "/v1/default/banks/b", "missing"); !missing(err) {
		t.Fatalf("404 operation must be reported as missing: %v", err)
	}
	before := calls.Load()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := client.waitOperation(canceled, "/v1/default/banks/b", "completed"); err == nil {
		t.Fatal("canceled waitOperation succeeded")
	}
	if calls.Load() != before {
		t.Fatal("canceled waitOperation reached the provider")
	}
}

func TestOperationUUIDAndDigestDeterminism(t *testing.T) {
	first := operationUUID("synthetic-key")
	if first != operationUUID("synthetic-key") {
		t.Fatal("operationUUID not deterministic")
	}
	if first == operationUUID("synthetic-key-2") {
		t.Fatal("operationUUID collision")
	}
	if len(first) != 36 || first[8] != '-' || first[13] != '-' || first[18] != '-' || first[23] != '-' {
		t.Fatalf("operationUUID format: %q", first)
	}
	if first[14] != '5' {
		t.Fatalf("operationUUID version nibble: %q", first)
	}
	if !strings.ContainsRune("89ab", rune(first[19])) {
		t.Fatalf("operationUUID variant nibble: %q", first)
	}
	value := map[string]any{"a": 1, "b": []string{"x", "y"}}
	if digest(value) != digest(map[string]any{"b": []string{"x", "y"}, "a": 1}) {
		t.Fatal("digest depends on map insertion order")
	}
	if digest(value) == digest(map[string]any{"a": 2, "b": []string{"x", "y"}}) {
		t.Fatal("digest ignores values")
	}
	var nilOut struct{}
	encoded, err := json.Marshal(nilOut)
	if err != nil {
		t.Fatal(err)
	}
	if digest(nilOut) != digest(struct{}{}) || string(encoded) != "{}" {
		t.Fatal("digest of empty struct")
	}
}
