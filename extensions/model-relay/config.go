package main

import (
	"crypto/sha256"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Config is the extension's settings as the hub sends them in initialize.
type Config struct {
	UpstreamBaseURL        string `json:"upstream_base_url"`
	AuthMode               string `json:"auth_mode"`
	AllowedDevices         string `json:"allowed_devices"`
	EnableOpenAIRoutes     bool   `json:"enable_openai_routes"`
	UpstreamTimeoutSeconds int    `json:"upstream_timeout_seconds"`
}

// Defaults applied before validation. The manifest declares the same defaults;
// applying them here keeps direct handler tests and older hubs well behaved.
const (
	defaultAuthMode    = "x-api-key"
	defaultTimeoutSecs = 300
	minTimeoutSecs     = 10
	maxTimeoutSecs     = 600
)

type apiKeyState uint8

const (
	apiKeyMissing apiKeyState = iota
	apiKeyValid
	apiKeyInvalid
)

// normalized returns a copy with empty values filled by their defaults.
func (c Config) normalized() Config {
	if strings.TrimSpace(c.AuthMode) == "" {
		c.AuthMode = defaultAuthMode
	}
	if c.UpstreamTimeoutSeconds == 0 {
		c.UpstreamTimeoutSeconds = defaultTimeoutSecs
	}
	return c
}

// parseDevices splits the comma/newline-separated allowlist into a set.
// An empty result means every authenticated full-role caller is allowed.
func parseDevices(raw string) map[string]struct{} {
	devices := make(map[string]struct{})
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == '\t' || r == ' '
	}) {
		id := strings.TrimSpace(part)
		if id != "" {
			devices[id] = struct{}{}
		}
	}
	if len(devices) == 0 {
		return nil
	}
	return devices
}

// snapshot is the validated, immutable view of the configuration the proxy uses.
type snapshot struct {
	cfg      Config
	devices  map[string]struct{}
	base     *url.URL
	apiKey   string
	keyState apiKeyState

	// ready is false when the relay cannot serve: missing or malformed upstream
	// configuration. reason is a public, non-secret explanation for the UI and 503.
	ready  bool
	reason string
}

func (s *snapshot) transportKey() transportKey {
	origin := ""
	if s.base != nil {
		origin = s.base.Scheme + "://" + s.base.Host
	}
	var authDigest [sha256.Size]byte
	if s.apiKey != "" || s.cfg.AuthMode != "" {
		authDigest = sha256.Sum256([]byte(s.cfg.AuthMode + "\x00" + s.apiKey))
	}
	return transportKey{
		origin:     origin,
		timeout:    time.Duration(s.cfg.UpstreamTimeoutSeconds) * time.Second,
		authDigest: authDigest,
	}
}

func validateUpstreamURL(raw string) (*url.URL, string) {
	rawBase := strings.TrimSpace(raw)
	if rawBase == "" {
		return nil, "upstream_base_url is not set"
	}
	u, err := url.Parse(rawBase)
	if err != nil {
		return nil, "upstream_base_url is not a valid URL"
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, "upstream_base_url must use http or https"
	}
	if u.Opaque != "" {
		return nil, "upstream_base_url must not be an opaque URL"
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, "upstream_base_url must include a host"
	}
	if strings.HasSuffix(u.Host, ":") {
		return nil, "upstream_base_url has an empty port"
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, "upstream_base_url has an invalid port"
		}
	}
	if u.User != nil {
		return nil, "upstream_base_url must not contain user credentials"
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, "upstream_base_url must not contain a query string or fragment"
	}
	if bad := validatePathEncoding(u.EscapedPath()); bad != "" {
		return nil, "upstream_base_url path is invalid: " + bad
	}
	return u, ""
}

func validateAPIKey(authMode, raw string) (string, apiKeyState, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", apiKeyMissing, "upstream_api_key is not set"
	}
	for i := 0; i < len(trimmed); i++ {
		b := trimmed[i]
		if b < 0x20 || b == 0x7f {
			return "", apiKeyInvalid, "upstream_api_key contains invalid header characters"
		}
		if authMode == "bearer" && (b == ' ' || b == '\t') {
			return "", apiKeyInvalid, "upstream_api_key must not contain whitespace in bearer mode"
		}
	}
	return trimmed, apiKeyValid, ""
}

// buildSnapshot validates the configuration and seals the secret into the
// snapshot. The API key is never copied into logs, views or error messages.
func buildSnapshot(cfg Config, apiKey string) *snapshot {
	cfg = cfg.normalized()
	key, keyState, keyReason := validateAPIKey(cfg.AuthMode, apiKey)
	s := &snapshot{
		cfg:      cfg,
		devices:  parseDevices(cfg.AllowedDevices),
		apiKey:   key,
		keyState: keyState,
	}

	if cfg.AuthMode != "x-api-key" && cfg.AuthMode != "bearer" {
		s.reason = "auth_mode must be x-api-key or bearer"
		return s
	}
	if cfg.UpstreamTimeoutSeconds < minTimeoutSecs || cfg.UpstreamTimeoutSeconds > maxTimeoutSecs {
		s.reason = "upstream_timeout_seconds must be between 10 and 600"
		return s
	}

	u, urlReason := validateUpstreamURL(cfg.UpstreamBaseURL)
	if urlReason != "" {
		s.reason = urlReason
		return s
	}
	if keyReason != "" {
		s.reason = keyReason
		return s
	}

	s.base = u
	s.ready = true
	return s
}

// counters are the in-memory totals shown on the status page. They reset with
// the process; the extension is stateless between restarts.
type counters struct {
	requestsTotal       atomic.Int64
	requestsDenied      atomic.Int64
	requestsUpstreamErr atomic.Int64
}

func (c *counters) snapshot() (total, denied, upstreamErr int64) {
	return c.requestsTotal.Load(), c.requestsDenied.Load(), c.requestsUpstreamErr.Load()
}
