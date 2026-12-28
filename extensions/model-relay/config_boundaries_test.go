package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestConfigValidationBoundaries(t *testing.T) {
	valid := []struct {
		name     string
		raw      string
		wantHost string
		wantPath string
	}{
		{"plain https", "https://api.example.com", "api.example.com", ""},
		{"trailing slash", "https://api.example.com/", "api.example.com", "/"},
		{"v1 suffix", "https://api.example.com/v1", "api.example.com", "/v1"},
		{"v1 trailing slash", "https://api.example.com/v1/", "api.example.com", "/v1/"},
		{"base path with escape", "https://api.example.com/proxy%20path/v1", "api.example.com", "/proxy path/v1"},
		{"ipv6 with port", "https://[::1]:8443/v1", "[::1]:8443", "/v1"},
		{"explicit port", "https://api.example.com:443/v1", "api.example.com:443", "/v1"},
		{"uppercase scheme", "HTTPS://api.example.com/v1", "api.example.com", "/v1"},
		{"surrounding whitespace", "  https://api.example.com/v1  ", "api.example.com", "/v1"},
		{"http loopback", "http://127.0.0.1:8080", "127.0.0.1:8080", ""},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			snap := buildSnapshot(Config{UpstreamBaseURL: tc.raw}, "sk-valid-key")
			if !snap.ready {
				t.Fatalf("valid URL %q rejected: %s", tc.raw, snap.reason)
			}
			if snap.base == nil {
				t.Fatalf("valid URL %q has nil base", tc.raw)
			}
			if snap.base.Host != tc.wantHost || snap.base.Path != tc.wantPath {
				t.Fatalf("parsed base host=%q path=%q, want host=%q path=%q",
					snap.base.Host, snap.base.Path, tc.wantHost, tc.wantPath)
			}
			if strings.Contains(snap.reason, "sk-valid-key") {
				t.Fatalf("snapshot reason leaked key: %q", snap.reason)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"whitespace", "   "},
		{"ftp scheme", "ftp://api.example.com"},
		{"missing scheme", "not-a-url"},
		{"path only", "https:///path-only"},
		{"hostless port", "https://:8080"},
		{"empty port", "https://api.example.com:"},
		{"zero port", "https://api.example.com:0"},
		{"port above range", "https://api.example.com:65536"},
		{"port far above range", "https://api.example.com:99999"},
		{"non numeric port", "https://api.example.com:abc"},
		{"userinfo", "https://user:pass@api.example.com"},
		{"query string", "https://api.example.com/v1?key=secret"},
		{"force query", "https://api.example.com/v1?"},
		{"fragment", "https://api.example.com/v1#frag"},
		{"dot dot traversal", "https://api.example.com/v1/../admin"},
		{"encoded dot dot", "https://api.example.com/%2e%2e/admin"},
		{"uppercase encoded dot dot", "https://api.example.com/%2E%2E/admin"},
		{"encoded slash", "https://api.example.com/v1%2fadmin"},
		{"encoded backslash", "https://api.example.com/v1%5cadmin"},
		{"literal backslash", "https://api.example.com/v1\\admin"},
		{"trailing dot dot", "https://api.example.com/v1/.."},
		{"root dot dot", "https://api.example.com/.."},
		{"opaque url", "https:api.example.com"},
		{"scheme relative", "//api.example.com"},
		{"encoded slash with dots", "https://api.example.com/v1/%2e%2e%2fadmin"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			snap := buildSnapshot(Config{UpstreamBaseURL: tc.raw}, "sk-valid-key")
			if snap.ready || snap.base != nil {
				t.Fatalf("URL %q accepted as ready=%v base=%v", tc.raw, snap.ready, snap.base)
			}
			if snap.reason == "" {
				t.Fatalf("URL %q rejected without a reason", tc.raw)
			}
			if strings.Contains(snap.reason, "sk-valid-key") {
				t.Fatalf("reason leaked key for %q: %q", tc.raw, snap.reason)
			}
			if strings.Contains(snap.reason, "key=secret") {
				t.Fatalf("reason leaked query for %q: %q", tc.raw, snap.reason)
			}
		})
	}
}

func TestTimeoutAndAuthModeValidationBoundaries(t *testing.T) {
	cases := []struct {
		name        string
		cfg         Config
		key         string
		wantReady   bool
		wantAuth    string
		wantTimeout int
	}{
		{
			name:        "zero timeout defaults",
			cfg:         Config{UpstreamBaseURL: "https://api.example.com"},
			key:         "sk-boundary",
			wantReady:   true,
			wantAuth:    defaultAuthMode,
			wantTimeout: defaultTimeoutSecs,
		},
		{
			name:        "blank auth mode defaults",
			cfg:         Config{UpstreamBaseURL: "https://api.example.com", AuthMode: "   ", UpstreamTimeoutSeconds: 30},
			key:         "sk-boundary",
			wantReady:   true,
			wantAuth:    defaultAuthMode,
			wantTimeout: 30,
		},
		{
			name:        "minimum timeout",
			cfg:         Config{UpstreamBaseURL: "https://api.example.com", AuthMode: "x-api-key", UpstreamTimeoutSeconds: 10},
			key:         "sk-boundary",
			wantReady:   true,
			wantAuth:    "x-api-key",
			wantTimeout: 10,
		},
		{
			name:        "maximum timeout",
			cfg:         Config{UpstreamBaseURL: "https://api.example.com", AuthMode: "bearer", UpstreamTimeoutSeconds: 600},
			key:         "sk-boundary",
			wantReady:   true,
			wantAuth:    "bearer",
			wantTimeout: 600,
		},
		{
			name:        "below minimum timeout",
			cfg:         Config{UpstreamBaseURL: "https://api.example.com", UpstreamTimeoutSeconds: 9},
			key:         "sk-boundary",
			wantReady:   false,
			wantAuth:    defaultAuthMode,
			wantTimeout: 9,
		},
		{
			name:        "above maximum timeout",
			cfg:         Config{UpstreamBaseURL: "https://api.example.com", UpstreamTimeoutSeconds: 601},
			key:         "sk-boundary",
			wantReady:   false,
			wantAuth:    defaultAuthMode,
			wantTimeout: 601,
		},
		{
			name:        "negative timeout",
			cfg:         Config{UpstreamBaseURL: "https://api.example.com", UpstreamTimeoutSeconds: -1},
			key:         "sk-boundary",
			wantReady:   false,
			wantAuth:    defaultAuthMode,
			wantTimeout: -1,
		},
		{
			name:        "unknown auth mode",
			cfg:         Config{UpstreamBaseURL: "https://api.example.com", AuthMode: "basic", UpstreamTimeoutSeconds: 30},
			key:         "sk-boundary",
			wantReady:   false,
			wantAuth:    "basic",
			wantTimeout: 30,
		},
		{
			name:        "uppercase auth mode rejected",
			cfg:         Config{UpstreamBaseURL: "https://api.example.com", AuthMode: "Bearer", UpstreamTimeoutSeconds: 30},
			key:         "sk-boundary",
			wantReady:   false,
			wantAuth:    "Bearer",
			wantTimeout: 30,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := buildSnapshot(tc.cfg, tc.key)
			if snap.ready != tc.wantReady {
				t.Fatalf("ready=%v want %v reason=%q", snap.ready, tc.wantReady, snap.reason)
			}
			if snap.cfg.AuthMode != tc.wantAuth {
				t.Fatalf("auth mode=%q want %q", snap.cfg.AuthMode, tc.wantAuth)
			}
			if snap.cfg.UpstreamTimeoutSeconds != tc.wantTimeout {
				t.Fatalf("timeout=%d want %d", snap.cfg.UpstreamTimeoutSeconds, tc.wantTimeout)
			}
			if !tc.wantReady && snap.reason == "" {
				t.Fatal("invalid snapshot missing reason")
			}
			if !tc.wantReady && snap.base != nil {
				t.Fatalf("invalid snapshot kept base: %v", snap.base)
			}
		})
	}

	inv := invalidSnapshot("configuration is invalid")
	if inv.ready || inv.apiKey != "" || inv.base != nil || inv.devices != nil {
		t.Fatalf("invalidSnapshot leaked state: %+v", inv)
	}
	if inv.reason != "configuration is invalid" {
		t.Fatalf("invalidSnapshot reason=%q", inv.reason)
	}
	if inv.cfg.AuthMode != defaultAuthMode || inv.cfg.UpstreamTimeoutSeconds != defaultTimeoutSecs {
		t.Fatalf("invalidSnapshot cfg not normalized: %+v", inv.cfg)
	}
}

func TestAPIKeyValidationBoundaries(t *testing.T) {
	valid := []struct {
		name string
		mode string
		raw  string
		want string
	}{
		{"x-api-key plain", "x-api-key", "sk-plain-key", "sk-plain-key"},
		{"x-api-key trimmed", "x-api-key", "  sk-trimmed-key\r\n", "sk-trimmed-key"},
		{"bearer plain", "bearer", "sk-bearer-key", "sk-bearer-key"},
		{"bearer trimmed", "bearer", "\tsk-bearer-trimmed  ", "sk-bearer-trimmed"},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			snap := buildSnapshot(Config{UpstreamBaseURL: "https://api.example.com", AuthMode: tc.mode}, tc.raw)
			if !snap.ready || snap.keyState != apiKeyValid || snap.apiKey != tc.want {
				t.Fatalf("snapshot ready=%v state=%v key=%q reason=%q", snap.ready, snap.keyState, snap.apiKey, snap.reason)
			}
		})
	}

	missing := []string{"", "   \n\t "}
	for _, raw := range missing {
		snap := buildSnapshot(Config{UpstreamBaseURL: "https://api.example.com"}, raw)
		if snap.ready || snap.apiKey != "" || snap.keyState != apiKeyMissing {
			t.Fatalf("missing key %q snapshot ready=%v state=%v key=%q", raw, snap.ready, snap.keyState, snap.apiKey)
		}
		if snap.reason != "upstream_api_key is not set" {
			t.Fatalf("missing key reason=%q", snap.reason)
		}
	}

	invalid := []struct {
		name string
		mode string
		raw  string
	}{
		{"x-api-key crlf", "x-api-key", "sk-leak-fragment\r\nX-Injected: 1"},
		{"x-api-key nul", "x-api-key", "sk-leak-fragment\x00tail"},
		{"x-api-key del", "x-api-key", "sk-leak-fragment\x7f"},
		{"x-api-key tab", "x-api-key", "sk-leak-fragment\tkey"},
		{"bearer newline", "bearer", "sk-leak-fragment\nsecond"},
		{"bearer internal space", "bearer", "sk-leak-fragment with-space"},
		{"bearer internal tab", "bearer", "sk-leak-fragment\twith-tab"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			snap := buildSnapshot(Config{UpstreamBaseURL: "https://api.example.com", AuthMode: tc.mode}, tc.raw)
			if snap.ready || snap.apiKey != "" || snap.keyState != apiKeyInvalid {
				t.Fatalf("invalid key snapshot ready=%v state=%v key=%q", snap.ready, snap.keyState, snap.apiKey)
			}
			if snap.reason == "" {
				t.Fatal("invalid key missing reason")
			}
			if strings.Contains(snap.reason, "sk-leak-fragment") || strings.Contains(snap.reason, "X-Injected") {
				t.Fatalf("invalid key reason leaked key material: %q", snap.reason)
			}
		})
	}
}

func TestConfigJSONNullFieldsAlignWithEncodingJSON(t *testing.T) {
	a := newApp()
	cfg := []byte(`{
		"upstream_base_url": "https://api.example.com/v1",
		"auth_mode": null,
		"allowed_devices": null,
		"enable_openai_routes": null,
		"upstream_timeout_seconds": null,
		"future_field": {"ignored": true}
	}`)
	init := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfg,
		Secrets: map[string]string{"upstream_api_key": "sk-null-fields"},
	}}
	if _, err := a.init(context.Background(), init, nil); err != nil {
		t.Fatalf("null fields should decode like encoding/json: %v", err)
	}
	snap := a.current()
	if snap == nil || !snap.ready {
		t.Fatalf("snapshot not ready: %+v", snap)
	}
	if snap.cfg.AuthMode != defaultAuthMode || snap.cfg.UpstreamTimeoutSeconds != defaultTimeoutSecs {
		t.Fatalf("defaults not applied after null fields: %+v", snap.cfg)
	}
	if snap.devices != nil || snap.cfg.EnableOpenAIRoutes {
		t.Fatalf("null fields changed set/bool state: devices=%v openAI=%v", snap.devices, snap.cfg.EnableOpenAIRoutes)
	}
}

func TestInitWithNilContextInstallsSnapshot(t *testing.T) {
	a := newApp()
	cfgJSON, err := json.Marshal(Config{UpstreamBaseURL: "https://api.example.com/v1"})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgJSON,
		Secrets: map[string]string{"upstream_api_key": "sk-nil-ctx"},
	}}
	if _, err := a.init(nil, in, nil); err != nil {
		t.Fatalf("init with nil context: %v", err)
	}
	snap := a.current()
	if snap == nil || !snap.ready || snap.apiKey != "sk-nil-ctx" {
		t.Fatalf("snapshot after nil-context init = %+v", snap)
	}
	a.mu.RLock()
	stop := a.stopClose
	a.mu.RUnlock()
	if stop != nil {
		t.Fatal("nil context registered a lifecycle stop callback")
	}
	if _, err := a.init(nil, nil, nil); err == nil {
		t.Fatal("nil init with nil context unexpectedly succeeded")
	}
	if snap := a.current(); snap == nil || snap.ready || snap.apiKey != "" {
		t.Fatalf("snapshot after nil init = %+v, want unready without key", snap)
	}
}

func TestParseDevicesSeparatorsAndDedup(t *testing.T) {
	if got := parseDevices(""); got != nil {
		t.Fatalf("empty allowlist = %v, want nil", got)
	}
	if got := parseDevices(" ,\n\r\t  "); got != nil {
		t.Fatalf("separator-only allowlist = %v, want nil", got)
	}
	got := parseDevices("device-1,device-2\ndevice-3\r\ndevice-4\tdevice-5 device-1")
	for _, want := range []string{"device-1", "device-2", "device-3", "device-4", "device-5"} {
		if _, ok := got[want]; !ok {
			t.Fatalf("device %q missing from %v", want, got)
		}
	}
	if len(got) != 5 {
		t.Fatalf("devices=%v want 5 unique entries", got)
	}
	caseSensitive := parseDevices("master, Master")
	if _, ok := caseSensitive["master"]; !ok {
		t.Fatalf("master missing from %v", caseSensitive)
	}
	if _, ok := caseSensitive["Master"]; !ok {
		t.Fatalf("Master missing from %v", caseSensitive)
	}
	if len(caseSensitive) != 2 {
		t.Fatalf("device ids should stay case-sensitive: %v", caseSensitive)
	}
}

func TestTransportKeyCredentialAndOriginIsolation(t *testing.T) {
	base := Config{
		UpstreamBaseURL:        "https://api.example.com/v1",
		AuthMode:               "x-api-key",
		UpstreamTimeoutSeconds: 30,
	}
	keyOf := func(cfg Config, key string) transportKey {
		t.Helper()
		snap := buildSnapshot(cfg, key)
		if !snap.ready {
			t.Fatalf("snapshot not ready: %s", snap.reason)
		}
		return snap.transportKey()
	}
	original := keyOf(base, "sk-key-one")
	if original != keyOf(base, "sk-key-one") {
		t.Fatal("identical configuration produced different transport keys")
	}

	keyRotated := keyOf(base, "sk-key-two")
	if keyRotated == original {
		t.Fatal("API key rotation did not change transport key")
	}

	modeRotated := keyOf(Config{UpstreamBaseURL: base.UpstreamBaseURL, AuthMode: "bearer", UpstreamTimeoutSeconds: 30}, "sk-key-one")
	if modeRotated == original {
		t.Fatal("auth mode rotation did not change transport key")
	}

	timeoutRotated := keyOf(Config{UpstreamBaseURL: base.UpstreamBaseURL, AuthMode: "x-api-key", UpstreamTimeoutSeconds: 60}, "sk-key-one")
	if timeoutRotated == original {
		t.Fatal("timeout rotation did not change transport key")
	}

	originRotated := keyOf(Config{UpstreamBaseURL: "https://other.example.com/v1", AuthMode: "x-api-key", UpstreamTimeoutSeconds: 30}, "sk-key-one")
	if originRotated == original {
		t.Fatal("origin rotation did not change transport key")
	}

	schemeRotated := keyOf(Config{UpstreamBaseURL: "http://api.example.com/v1", AuthMode: "x-api-key", UpstreamTimeoutSeconds: 30}, "sk-key-one")
	if schemeRotated == original {
		t.Fatal("scheme rotation did not change transport key")
	}

	pathChanged := keyOf(Config{UpstreamBaseURL: "https://api.example.com/proxy/v1", AuthMode: "x-api-key", UpstreamTimeoutSeconds: 30}, "sk-key-one")
	if pathChanged != original {
		t.Fatal("base path change should keep sharing the origin transport")
	}

	wantDigest := sha256.Sum256([]byte("x-api-key\x00sk-key-one"))
	if original.authDigest != wantDigest {
		t.Fatalf("auth digest mismatch: got %x want %x", original.authDigest, wantDigest)
	}
}

func TestJoinUpstreamPathBoundaries(t *testing.T) {
	cases := []struct {
		name    string
		base    string
		apiPath string
		want    string
	}{
		{"root slash", "https://api.example.com/", "/v1/messages", "https://api.example.com/v1/messages"},
		{"v1 with trailing slash", "https://api.example.com/v1/", "/v1/messages", "https://api.example.com/v1/messages"},
		{"v1 count tokens", "https://api.example.com/v1", "/v1/messages/count_tokens", "https://api.example.com/v1/messages/count_tokens"},
		{"nested path", "https://api.example.com/relay/v1", "/v1/models", "https://api.example.com/relay/v1/models"},
		{"nested path without v1", "https://api.example.com/relay", "/v1/messages", "https://api.example.com/relay/v1/messages"},
		{"escaped base path", "https://api.example.com/proxy%20path/v1", "/v1/messages", "https://api.example.com/proxy%20path/v1/messages"},
		{"ipv6 host", "https://[::1]:8443/v1", "/v1/models", "https://[::1]:8443/v1/models"},
		{"suffix not slash v1", "https://api.example.com/xv1", "/v1/messages", "https://api.example.com/xv1/v1/messages"},
		{"port host", "https://api.example.com:8443/v1", "/v1/responses", "https://api.example.com:8443/v1/responses"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, err := url.Parse(tc.base)
			if err != nil {
				t.Fatalf("parse base %q: %v", tc.base, err)
			}
			got := joinUpstreamPath(u, tc.apiPath).String()
			if got != tc.want {
				t.Fatalf("join(%q, %q) = %q, want %q", tc.base, tc.apiPath, got, tc.want)
			}
			if strings.Contains(got, "/v1/v1/") {
				t.Fatalf("duplicated /v1 segment in %q", got)
			}
		})
	}
}
