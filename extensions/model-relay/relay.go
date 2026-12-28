package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// HeaderRole is the hub-injected caller role (wire.HeaderRole).
	HeaderRole = "X-Persona-Role"
	// HeaderDevice is the hub-injected device id the caller authenticated with.
	HeaderDevice = "X-Persona-Device"

	// masterDevice is the canonical device identity for calls made with the
	// hub's own master token (an empty X-Persona-Device).
	masterDevice = "master"

	// extensionID is the manifest id, used to build the hub route prefixes.
	extensionID = "model-relay"

	extensionPrefix = "/api/v1/extensions/" + extensionID
	pluginPrefix    = "/api/v1/plugins/" + extensionID

	// statusClientClosedRequest reports a client-aborted request without
	// misclassifying it as an upstream failure.
	statusClientClosedRequest = 499
)

var (
	errUpstreamRedirect = errors.New("upstream redirects are not followed")
	errUpstreamUpgrade  = errors.New("upstream protocol upgrades are not supported")
	discardLogger       = log.New(io.Discard, "", 0)
)

// route is one allowlisted upstream endpoint.
type route struct {
	method string
	path   string
	openAI bool // only served when enable_openai_routes is on
}

// anthropicRoutes are always available.
var anthropicRoutes = []route{
	{http.MethodPost, "/v1/messages", false},
	{http.MethodPost, "/v1/messages/count_tokens", false},
	{http.MethodGet, "/v1/models", false},
}

// openAIRoutes are opt-in.
var openAIRoutes = []route{
	{http.MethodPost, "/v1/chat/completions", true},
	{http.MethodPost, "/v1/responses", true},
}

// routeTable maps an allowlisted path to the methods it accepts, honoring the
// OpenAI switch.
func routeTable(openAI bool) map[string][]string {
	table := make(map[string][]string)
	for _, rt := range anthropicRoutes {
		table[rt.path] = append(table[rt.path], rt.method)
	}
	if openAI {
		for _, rt := range openAIRoutes {
			table[rt.path] = append(table[rt.path], rt.method)
		}
	}
	return table
}

// droppedRequestHeaders are lowercase inbound header names that must never
// reach the upstream: caller credentials, cookies, proxy forwarding metadata
// and hop-by-hop headers.
var droppedRequestHeaders = map[string]struct{}{
	"authorization":       {},
	"x-api-key":           {},
	"cookie":              {},
	"proxy-authorization": {},
	"proxy-connection":    {},
	"keep-alive":          {},
	"te":                  {},
	"trailer":             {},
	"upgrade":             {},
	"forwarded":           {},
}

// isDroppedHeader reports whether a header name (canonical or non-canonical)
// must be stripped before reaching the upstream.
func isDroppedHeader(name string) bool {
	lower := strings.ToLower(name)
	if _, ok := droppedRequestHeaders[lower]; ok {
		return true
	}
	if strings.HasPrefix(lower, "x-forwarded-") {
		return true
	}
	if strings.HasPrefix(lower, "x-persona-") {
		return true
	}
	return false
}

// headerValuesFold returns every value sent for target across both canonical
// and non-canonical header map keys.
func headerValuesFold(h http.Header, target string) []string {
	var vals []string
	for k, vv := range h {
		if strings.EqualFold(k, target) {
			vals = append(vals, vv...)
		}
	}
	return vals
}

// deleteHeaderFold removes every canonical and non-canonical key matching
// target from h.
func deleteHeaderFold(h http.Header, target string) {
	for k := range h {
		if strings.EqualFold(k, target) {
			delete(h, k)
		}
	}
}

// pooledTransport is an upstream RoundTripper whose idle connections can be
// closed without interrupting active streaming requests.
type pooledTransport interface {
	http.RoundTripper
	CloseIdleConnections()
}

type transportKey struct {
	origin     string
	timeout    time.Duration
	authDigest [32]byte
}

type transportEntry struct {
	key         transportKey
	transport   pooledTransport
	active      int
	retired     bool
	finalClosed bool
}

// transportPool shares one upstream transport across concurrent requests for
// the active (origin, timeout) pair and closes retired transports' idle
// connections without interrupting in-flight streams.
type transportPool struct {
	mu      sync.Mutex
	factory func(time.Duration) pooledTransport
	current *transportEntry
}

func (p *transportPool) build(timeout time.Duration) pooledTransport {
	if p.factory != nil {
		return p.factory(timeout)
	}
	return newUpstreamTransport(timeout)
}

func (p *transportPool) acquire(key transportKey) (pooledTransport, func()) {
	var toClose pooledTransport
	p.mu.Lock()
	entry := p.current
	if entry == nil || entry.retired || entry.key != key {
		if entry != nil && !entry.retired {
			entry.retired = true
			toClose = entry.transport
			if entry.active == 0 {
				entry.finalClosed = true
			}
		}
		entry = &transportEntry{
			key:       key,
			transport: p.build(key.timeout),
		}
		p.current = entry
	}
	entry.active++
	rt := entry.transport
	p.mu.Unlock()

	if toClose != nil {
		toClose.CloseIdleConnections()
	}
	var once sync.Once
	return rt, func() {
		once.Do(func() {
			p.release(entry)
		})
	}
}

func (p *transportPool) release(entry *transportEntry) {
	var toClose pooledTransport
	p.mu.Lock()
	entry.active--
	if entry.retired && entry.active == 0 && !entry.finalClosed {
		entry.finalClosed = true
		toClose = entry.transport
	}
	p.mu.Unlock()

	if toClose != nil {
		toClose.CloseIdleConnections()
	}
}

func (p *transportPool) detachRetired(keep *transportKey) pooledTransport {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.current
	if entry == nil || entry.retired || (keep != nil && entry.key == *keep) {
		return nil
	}
	entry.retired = true
	p.current = nil
	if entry.active == 0 {
		entry.finalClosed = true
	}
	return entry.transport
}

func (p *transportPool) retire(keep *transportKey) {
	if toClose := p.detachRetired(keep); toClose != nil {
		toClose.CloseIdleConnections()
	}
}

// relay is the HTTP front door: access control, path allowlist and the
// streaming reverse proxy.
type relay struct {
	current func() *snapshot
	counts  *counters
	hubURL  string

	pool transportPool

	// upstreamTransport is overridable in tests; nil uses the shared pool.
	upstreamTransport http.RoundTripper
}

func newRelay(current func() *snapshot, counts *counters, hubURL string) *relay {
	return &relay{current: current, counts: counts, hubURL: hubURL}
}

// CloseIdleConnections retires the current pooled upstream transport and closes
// its idle keep-alive sockets once in-flight requests drain.
func (rl *relay) CloseIdleConnections() {
	rl.pool.retire(nil)
}

func (rl *relay) detachStaleTransport(snap *snapshot) pooledTransport {
	if snap == nil || !snap.ready {
		return rl.pool.detachRetired(nil)
	}
	key := snap.transportKey()
	return rl.pool.detachRetired(&key)
}

// ServeHTTP implements http.Handler.
func (rl *relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rl.counts.requestsTotal.Add(1)

	if r.URL.RawPath != "" {
		if bad := validatePathEncoding(r.URL.RawPath); bad != "" {
			rl.deny(w, http.StatusBadRequest, bad)
			return
		}
	}
	escaped := r.URL.EscapedPath()
	if bad := validatePathEncoding(escaped); bad != "" {
		rl.deny(w, http.StatusBadRequest, bad)
		return
	}
	rest, hadPrefix := stripRelayPrefix(escaped)
	if !hadPrefix && !strings.HasPrefix(rest, "/v1/") {
		// The hub normally strips the extension prefix before forwarding to
		// the socket; anything else is outside the relay's route surface.
		rl.deny(w, http.StatusNotFound, "not found")
		return
	}

	// Authentication comes before configuration state and routing: an
	// unauthenticated caller must not learn whether the relay is configured.
	if !rl.checkRole(w, r) {
		return
	}

	snap := rl.current()
	if snap == nil {
		writeRelayError(w, http.StatusServiceUnavailable, "configuration_error", "relay is starting")
		return
	}

	// The device allowlist is enforced before readiness so a denied device is
	// rejected even while the upstream settings are incomplete.
	if !rl.checkDevice(w, r, snap) {
		return
	}

	if !snap.ready {
		reason := "relay is not configured"
		if snap.reason != "" {
			reason = snap.reason
		}
		writeRelayError(w, http.StatusServiceUnavailable, "configuration_error", reason)
		return
	}

	table := routeTable(snap.cfg.EnableOpenAIRoutes)
	methods, pathKnown := table[rest]
	if !pathKnown {
		rl.deny(w, http.StatusNotFound, "not found")
		return
	}
	if !containsMethod(methods, r.Method) {
		w.Header().Set("Allow", strings.Join(methods, ", "))
		rl.deny(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if hasUpgradeRequest(r.Header) {
		rl.deny(w, http.StatusBadRequest, "protocol upgrades are not supported")
		return
	}

	if rest == "/v1/models" && r.Method == http.MethodGet {
		if !rl.requireEmptyBody(w, r) {
			return
		}
	}

	rl.proxy(w, r, snap, rest)
}

// deny records a rejected request and writes a JSON error.
func (rl *relay) deny(w http.ResponseWriter, status int, message string) {
	rl.counts.requestsDenied.Add(1)
	writeRelayError(w, status, http.StatusText(status), message)
}

// checkRole enforces exactly one full-role caller. It writes the response
// and returns false when the request must stop.
func (rl *relay) checkRole(w http.ResponseWriter, r *http.Request) bool {
	roles := headerValuesFold(r.Header, HeaderRole)
	// Exact single-value match across all case variants: the hub sends one
	// canonical role header; multi-value or whitespace variants fail closed.
	if len(roles) != 1 || roles[0] != "full" {
		rl.deny(w, http.StatusForbidden, "full-role device token required")
		return false
	}
	return true
}

// checkDevice enforces the optional device allowlist. An absent or single empty
// device id is canonicalized to master, which is allowed only when explicitly
// listed. Multi-value, non-canonical duplicate, or whitespace-padded headers
// fail closed.
func (rl *relay) checkDevice(w http.ResponseWriter, r *http.Request, snap *snapshot) bool {
	if len(snap.devices) == 0 {
		return true
	}
	values := headerValuesFold(r.Header, HeaderDevice)
	if len(values) > 1 {
		rl.deny(w, http.StatusForbidden, "device is not allowed to use the relay")
		return false
	}
	device := masterDevice
	if len(values) == 1 && values[0] != "" {
		device = values[0]
	}
	if _, ok := snap.devices[device]; !ok {
		rl.deny(w, http.StatusForbidden, "device is not allowed to use the relay")
		return false
	}
	return true
}

// hasUpgradeRequest reports whether the inbound request attempts an HTTP
// protocol upgrade (for example WebSocket or h2c), which this HTTP/SSE relay
// does not permit.
func hasUpgradeRequest(h http.Header) bool {
	for _, v := range headerValuesFold(h, "Upgrade") {
		if strings.TrimSpace(v) != "" {
			return true
		}
	}
	for _, v := range headerValuesFold(h, "Connection") {
		for token := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

// validatePathEncoding rejects traversal segments and encoded slashes that
// could smuggle a different path past the allowlist. It returns a public
// reason, or "" when the path is clean.
func validatePathEncoding(escaped string) string {
	lower := strings.ToLower(escaped)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return "encoded path separators are not allowed"
	}
	if strings.Contains(escaped, "\\") {
		return "backslash paths are not allowed"
	}
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		return "invalid URL encoding"
	}
	for segment := range strings.SplitSeq(decoded, "/") {
		if segment == ".." {
			return "path traversal is not allowed"
		}
	}
	return ""
}

// stripRelayPrefix removes an exact extension/plugin prefix. The second
// return reports whether a known prefix was present; when false, the first
// return is the unchanged path for bare-path handling.
func stripRelayPrefix(escaped string) (string, bool) {
	for _, prefix := range []string{extensionPrefix, pluginPrefix} {
		if escaped == prefix {
			return "/", true
		}
		if strings.HasPrefix(escaped, prefix+"/") {
			return escaped[len(prefix):], true
		}
	}
	return escaped, false
}

func containsMethod(methods []string, method string) bool {
	return slices.Contains(methods, method)
}

// requireEmptyBody ensures a GET /v1/models request carries no body. A positive
// Content-Length is rejected immediately; unknown-length bodies are probed for
// one byte and fail closed on any non-EOF read error.
func (rl *relay) requireEmptyBody(w http.ResponseWriter, r *http.Request) bool {
	if r.ContentLength > 0 {
		rl.deny(w, http.StatusBadRequest, "GET /v1/models must not carry a request body")
		return false
	}
	if r.ContentLength == 0 || r.Body == nil {
		return true
	}
	var buf [1]byte
	n, err := io.ReadFull(r.Body, buf[:])
	if n > 0 {
		rl.deny(w, http.StatusBadRequest, "GET /v1/models must not carry a request body")
		return false
	}
	if errors.Is(err, io.EOF) {
		return true
	}
	if ctxErr := r.Context().Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.Canceled) {
			writeRelayError(w, statusClientClosedRequest, "request_canceled", "client canceled request")
			return false
		}
		writeRelayError(w, http.StatusRequestTimeout, "request_timeout", "request body timed out")
		return false
	}
	rl.deny(w, http.StatusBadRequest, "GET /v1/models request body could not be read")
	return false
}

// joinUpstreamPath maps an allowlisted API path onto the configured base URL
// without duplicating a trailing /v1 segment.
func joinUpstreamPath(base *url.URL, apiPath string) *url.URL {
	basePath := strings.TrimRight(base.Path, "/")
	suffix := apiPath
	if basePath == "/v1" || strings.HasSuffix(basePath, "/v1") {
		// The base already names the API version root; apiPath starts with /v1/.
		suffix = strings.TrimPrefix(apiPath, "/v1")
	}
	target := *base
	if basePath == "" {
		target.Path = apiPath
	} else {
		target.Path = basePath + suffix
	}
	target.RawPath = "" // let url.URL re-encode the clean path
	return &target
}

// newUpstreamTransport builds the pooled transport for streaming reverse
// proxies. Connection setup, TLS handshake, idle connection lifetime and
// response headers are bounded while streaming bodies remain uncapped.
func newUpstreamTransport(responseHeaderTimeout time.Duration) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		DisableCompression:    true,
	}
}

// proxy builds the ReverseProxy bound to the validated snapshot.
func (rl *relay) proxy(w http.ResponseWriter, r *http.Request, snap *snapshot, apiPath string) {
	target := joinUpstreamPath(snap.base, apiPath)

	transport := rl.upstreamTransport
	if transport == nil {
		base, release := rl.pool.acquire(snap.transportKey())
		defer release()
		transport = &upstreamRoundTripper{
			snap: snap,
			base: base,
		}
	}

	proxy := &httputil.ReverseProxy{
		FlushInterval: -1, // flush each SSE chunk immediately
		Transport:     transport,
		ErrorLog:      discardLogger,
		Rewrite: func(pr *httputil.ProxyRequest) {
			out := pr.Out
			out.URL.Scheme = target.Scheme
			out.URL.Host = target.Host
			out.URL.Path = target.Path
			out.URL.RawPath = target.RawPath
			out.Host = target.Host
			if apiPath == "/v1/models" && r.Method == http.MethodGet {
				out.Body = nil
				out.ContentLength = 0
				out.TransferEncoding = nil
			}
			// Preserve pr.Out.URL.RawQuery as cleaned by ReverseProxy before
			// Rewrite so semicolon-delimited query smuggling is not re-introduced.
			// Header sanitization and credential injection happen in the
			// RoundTripper, the final boundary before bytes leave the process.
		},
		ModifyResponse: func(resp *http.Response) error {
			// Never pass cookies or redirect locations back to the client.
			deleteHeaderFold(resp.Header, "Set-Cookie")
			deleteHeaderFold(resp.Header, "Location")
			if resp.StatusCode == http.StatusSwitchingProtocols {
				return errUpstreamUpgrade
			}
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				return errUpstreamRedirect
			}
			if resp.StatusCode >= 500 {
				rl.counts.requestsUpstreamErr.Add(1)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, errUpstreamRedirect) {
				rl.counts.requestsUpstreamErr.Add(1)
				writeRelayError(w, http.StatusBadGateway, "bad_gateway", "upstream redirects are not followed")
				return
			}
			if errors.Is(err, errUpstreamUpgrade) {
				rl.counts.requestsUpstreamErr.Add(1)
				writeRelayError(w, http.StatusBadGateway, "bad_gateway", "upstream protocol upgrades are not supported")
				return
			}
			if ctxErr := r.Context().Err(); ctxErr != nil {
				if errors.Is(ctxErr, context.Canceled) {
					writeRelayError(w, statusClientClosedRequest, "request_canceled", "client canceled request")
					return
				}
				writeRelayError(w, http.StatusGatewayTimeout, "gateway_timeout", "request deadline exceeded")
				return
			}
			rl.counts.requestsUpstreamErr.Add(1)
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				writeRelayError(w, http.StatusGatewayTimeout, "gateway_timeout", "upstream response header timeout")
				return
			}
			writeRelayError(w, http.StatusBadGateway, "bad_gateway", "upstream request failed")
		},
	}

	// True full-duplex streaming so SSE chunks reach the client as produced.
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.EnableFullDuplex()
	}

	proxy.ServeHTTP(w, r)
}

// filterRequestHeaders removes every inbound header that must not reach the
// upstream (across both canonical and non-canonical map keys) while leaving
// safe protocol headers intact.
func filterRequestHeaders(h http.Header) {
	var connTokens []string
	for name, vals := range h {
		if strings.EqualFold(name, "connection") {
			for _, v := range vals {
				for token := range strings.SplitSeq(v, ",") {
					if t := strings.ToLower(strings.TrimSpace(token)); t != "" {
						connTokens = append(connTokens, t)
					}
				}
			}
			delete(h, name)
			continue
		}
		if isDroppedHeader(name) {
			delete(h, name)
		}
	}
	if len(connTokens) > 0 {
		tokenSet := make(map[string]struct{}, len(connTokens))
		for _, t := range connTokens {
			tokenSet[t] = struct{}{}
		}
		for name := range h {
			if _, ok := tokenSet[strings.ToLower(name)]; ok {
				delete(h, name)
			}
		}
	}
}

// injectAuth sets exactly one upstream credential header per auth mode.
func injectAuth(h http.Header, snap *snapshot) {
	switch snap.cfg.AuthMode {
	case "bearer":
		h.Set("Authorization", "Bearer "+snap.apiKey)
	default:
		h.Set("X-Api-Key", snap.apiKey)
	}
}

// upstreamRoundTripper is the single header boundary: it strips every inbound
// credential and forwarding header, injects the sealed upstream credential,
// and removes any X-Forwarded-* metadata ReverseProxy may append. Doing this
// here (rather than in Rewrite) guarantees the injected key is never removed
// by a second filtering pass and that no forbidden header reaches the wire.
type upstreamRoundTripper struct {
	snap *snapshot
	base http.RoundTripper
}

func (rt *upstreamRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	filterRequestHeaders(out.Header)
	deleteHeaderFold(out.Header, "Accept-Encoding")
	injectAuth(out.Header, rt.snap)
	// Identity encoding keeps upstream bytes untouched and stops the transport
	// from requesting gzip that would buffer an SSE stream.
	out.Header.Set("Accept-Encoding", "identity")
	if rt.base != nil {
		return rt.base.RoundTrip(out)
	}
	return http.DefaultTransport.RoundTrip(out)
}

type relayErrorBody struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type relayErrorEnvelope struct {
	Error relayErrorBody `json:"error"`
}

// writeRelayError writes a stable JSON error body. It never includes the
// upstream URL, key or any request detail.
func writeRelayError(w http.ResponseWriter, status int, errType, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(relayErrorEnvelope{
		Error: relayErrorBody{
			Type:    errType,
			Message: message,
		},
	})
}
