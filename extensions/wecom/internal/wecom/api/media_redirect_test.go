package api

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

// newMediaTestClient builds a Client with the default media hosts and an injected, untouched
// HTTP client, so tests exercise mediaClient's redirect policy without any network access.
func newMediaTestClient(t *testing.T, hosts ...string) *Client {
	t.Helper()
	opt := Options{
		BotID:  "test-bot",
		Secret: "test-secret",
		URL:    "wss://openws.work.weixin.qq.com/",
		HTTP:   &http.Client{},
	}
	if len(hosts) > 0 {
		opt.MediaHosts = hosts
	}
	c, err := New(opt)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func mediaRequest(t *testing.T, method, rawURL string, header http.Header) *http.Request {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse %q: %v", rawURL, err)
	}
	if header == nil {
		header = make(http.Header)
	}
	return &http.Request{Method: method, URL: u, Header: header}
}

func mediaVia(t *testing.T, method, rawURL string) []*http.Request {
	t.Helper()
	return []*http.Request{mediaRequest(t, method, rawURL, nil)}
}

// signedReferer is what net/http fills in before CheckRedirect: the previous hop's full URL,
// including the signed media query that must not leave the origin.
const signedReferer = "https://a.qpic.cn/media?sign=signed-query-token"

// withSensitiveHeaders puts the credential headers and the signed-URL Referer a redirect could
// copy onto a request.
func withSensitiveHeaders(h http.Header) http.Header {
	h.Set("Authorization", "Bearer media-token")
	h.Set("Cookie", "media-session=secret")
	h.Set("Proxy-Authorization", "Basic cHJveHktYXV0aA==")
	h.Set("Referer", signedReferer)
	return h
}

func assertSensitiveHeadersPresent(t *testing.T, req *http.Request) {
	t.Helper()
	for _, kv := range []struct{ key, want string }{
		{"Authorization", "Bearer media-token"},
		{"Cookie", "media-session=secret"},
		{"Proxy-Authorization", "Basic cHJveHktYXV0aA=="},
		{"Referer", signedReferer},
	} {
		if got := req.Header.Get(kv.key); got != kv.want {
			t.Fatalf("same-origin redirect kept %s = %q, want %q", kv.key, got, kv.want)
		}
	}
}

func assertSensitiveHeadersAbsent(t *testing.T, req *http.Request) {
	t.Helper()
	for _, key := range []string{"Authorization", "Cookie", "Proxy-Authorization", "Referer"} {
		if got := req.Header.Get(key); got != "" {
			t.Fatalf("cross-origin redirect still carried %s = %q", key, got)
		}
	}
}

func TestHostAllowedCanonicalizesAndRejectsMalformed(t *testing.T) {
	tests := []struct {
		name  string
		host  string
		hosts []string
		want  bool
	}{
		{"exact host", "dl.wework.qq.com", DefaultMediaHosts, true},
		{"uppercase host", "DL.WEWORK.QQ.COM", DefaultMediaHosts, true},
		{"surrounding whitespace", "  dl.wework.qq.com ", DefaultMediaHosts, true},
		{"single trailing dot", "dl.wework.qq.com.", DefaultMediaHosts, true},
		{"multiple trailing dots", "dl.wework.qq.com..", DefaultMediaHosts, true},
		{"many trailing dots", "a.qpic.cn...", DefaultMediaHosts, true},
		{"wildcard single label", "a.qpic.cn", DefaultMediaHosts, true},
		{"wildcard multiple labels", "a.b.qpic.cn", DefaultMediaHosts, true},
		{"wildcard upper and trailing dots", "A.B.QPIC.CN..", DefaultMediaHosts, true},
		{"ipv6 brackets on both sides", "[::1]", []string{"[::1]"}, true},
		{"ipv6 bare host against bracketed entry", "::1", []string{"[::1]"}, true},
		{"exact custom host", "media.example.org", []string{"media.example.org"}, true},
		{"trailing dot allowlist entry", "media.example.org", []string{"media.example.org."}, true},

		{"empty host", "", DefaultMediaHosts, false},
		{"leading dot empty subdomain", ".qpic.cn", DefaultMediaHosts, false},
		{"leading dot against wildcard", ".example.com", []string{"*.example.com"}, false},
		{"double dot label", "a..qpic.cn", DefaultMediaHosts, false},
		{"degenerate wildcard host", "*.", DefaultMediaHosts, false},
		{"degenerate wildcard entry", "a.qpic.cn", []string{"*."}, false},
		{"malformed wildcard suffix", "a.example.com", []string{"*..example.com"}, false},
		{"apex does not match wildcard", "example.com", []string{"*.example.com"}, false},
		{"empty subdomain does not match wildcard", ".example.com", []string{"*.example.com"}, false},
		{"suffix spoof without dot boundary", "evilqq.com", DefaultMediaHosts, false},
		{"unrelated host", "evil.example.org", DefaultMediaHosts, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hostAllowed(tt.host, tt.hosts); got != tt.want {
				t.Fatalf("hostAllowed(%q, %v) = %v, want %v", tt.host, tt.hosts, got, tt.want)
			}
		})
	}
}

func TestMediaRedirectSameOriginKeepsCredentials(t *testing.T) {
	tests := []struct {
		name string
		from string
		to   string
	}{
		{"same host", "https://a.qpic.cn/start", "https://a.qpic.cn/next"},
		{"explicit default port", "https://a.qpic.cn/start", "https://a.qpic.cn:443/next"},
		{"uppercase scheme and host", "https://a.qpic.cn/start", "HTTPS://A.QPIC.CN/next"},
		{"trailing dot normalized", "https://a.qpic.cn/start", "https://a.qpic.cn./next"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := newMediaTestClient(t).mediaClient().CheckRedirect
			req := mediaRequest(t, http.MethodGet, tt.to, withSensitiveHeaders(make(http.Header)))
			if err := check(req, mediaVia(t, http.MethodGet, tt.from)); err != nil {
				t.Fatalf("same-origin redirect rejected: %v", err)
			}
			assertSensitiveHeadersPresent(t, req)
		})
	}
}

func TestMediaRedirectCrossOriginStripsCredentials(t *testing.T) {
	tests := []struct {
		name string
		via  []*http.Request
		to   string
	}{
		{
			"sibling subdomain",
			mediaVia(t, http.MethodGet, "https://a.qpic.cn/start"),
			"https://b.qpic.cn/next",
		},
		{
			"different port same host",
			mediaVia(t, http.MethodGet, "https://a.qpic.cn/start"),
			"https://a.qpic.cn:8443/next",
		},
		{
			"different parent suffix",
			mediaVia(t, http.MethodGet, "https://a.qpic.cn/start"),
			"https://img.myqcloud.com/next",
		},
		{
			"later hop differs from first",
			[]*http.Request{
				mediaRequest(t, http.MethodGet, "https://a.qpic.cn/start", nil),
				mediaRequest(t, http.MethodGet, "https://c.myqcloud.com/hop", nil),
			},
			"https://d.qpic.cn/next",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := newMediaTestClient(t).mediaClient().CheckRedirect
			req := mediaRequest(t, http.MethodGet, tt.to, withSensitiveHeaders(make(http.Header)))
			if err := check(req, tt.via); err != nil {
				t.Fatalf("allowed cross-host redirect rejected: %v", err)
			}
			assertSensitiveHeadersAbsent(t, req)
		})
	}
}

func TestMediaRedirectRejectsUnsafeTargets(t *testing.T) {
	tests := []struct {
		name   string
		method string
		to     string
	}{
		{"plain http", http.MethodGet, "http://a.qpic.cn/next"},
		{"userinfo in url", http.MethodGet, "https://user:pass@b.qpic.cn/next"},
		{"host outside allowlist", http.MethodGet, "https://evil.example.org/next"},
		{"suffix spoof host", http.MethodGet, "https://qpic.cn.evil.example/next"},
		{"empty subdomain host", http.MethodGet, "https://.qpic.cn/next"},
		{"post method", http.MethodPost, "https://b.qpic.cn/next"},
		{"put method", http.MethodPut, "https://b.qpic.cn/next"},
		{"delete method", http.MethodDelete, "https://b.qpic.cn/next"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := newMediaTestClient(t).mediaClient().CheckRedirect
			req := mediaRequest(t, tt.method, tt.to, nil)
			if err := check(req, mediaVia(t, http.MethodGet, "https://a.qpic.cn/start")); err == nil {
				t.Fatalf("followed unsafe redirect to %s (%s)", tt.to, tt.method)
			}
		})
	}
}

// An uppercase HTTPS scheme is accepted (scheme comparison is case-insensitive); only plain HTTP
// is refused.
func TestMediaRedirectAcceptsUppercaseHTTPS(t *testing.T) {
	check := newMediaTestClient(t).mediaClient().CheckRedirect
	req := mediaRequest(t, http.MethodGet, "HTTPS://b.qpic.cn/next", nil)
	if err := check(req, mediaVia(t, http.MethodGet, "https://a.qpic.cn/start")); err != nil {
		t.Fatalf("uppercase HTTPS scheme rejected: %v", err)
	}
}

func TestMediaRedirectRejectsNonGETFirstHop(t *testing.T) {
	check := newMediaTestClient(t).mediaClient().CheckRedirect
	via := []*http.Request{mediaRequest(t, http.MethodPost, "https://a.qpic.cn/start", nil)}
	req := mediaRequest(t, http.MethodGet, "https://b.qpic.cn/next", nil)
	if err := check(req, via); err == nil {
		t.Fatal("followed a chain whose first request was POST")
	}
}

func TestMediaRedirectHopLimit(t *testing.T) {
	check := newMediaTestClient(t).mediaClient().CheckRedirect
	validVia := func(n int) []*http.Request {
		via := make([]*http.Request, n)
		for i := range via {
			via[i] = mediaRequest(t, http.MethodGet, "https://a.qpic.cn/hop", nil)
		}
		return via
	}
	req := mediaRequest(t, http.MethodGet, "https://a.qpic.cn/next", nil)

	if err := check(req, validVia(9)); err != nil {
		t.Fatalf("nine prior redirects should be allowed: %v", err)
	}
	if err := check(req, validVia(10)); err == nil {
		t.Fatal("accepted ten prior redirects")
	}
}

func TestMediaRedirectAllowsHead(t *testing.T) {
	check := newMediaTestClient(t).mediaClient().CheckRedirect
	req := mediaRequest(t, http.MethodHead, "https://a.qpic.cn/next", withSensitiveHeaders(make(http.Header)))
	if err := check(req, mediaVia(t, http.MethodGet, "https://a.qpic.cn/start")); err != nil {
		t.Fatalf("HEAD redirect rejected: %v", err)
	}
	assertSensitiveHeadersPresent(t, req)
}

// mediaClient installs its policy on a shallow copy and must not mutate the caller's client.
func TestMediaClientDoesNotMutateInjectedClient(t *testing.T) {
	shared := &http.Client{}
	c, err := New(Options{
		BotID:  "test-bot",
		Secret: "test-secret",
		URL:    "wss://openws.work.weixin.qq.com/",
		HTTP:   shared,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_ = c.mediaClient()
	if shared.CheckRedirect != nil {
		t.Fatal("mediaClient modified the injected HTTP client's CheckRedirect")
	}
}

// mediaE2EClient builds a client that trusts the given loopback HTTPS servers and allows the
// loopback host, so a real redirect chain runs offline over TLS.
func mediaE2EClient(t *testing.T, servers ...*httptest.Server) *Client {
	t.Helper()
	pool := x509.NewCertPool()
	for _, srv := range servers {
		pool.AddCert(srv.Certificate())
	}
	c, err := New(Options{
		BotID:  "test-bot",
		Secret: "test-secret",
		URL:    "wss://openws.work.weixin.qq.com/",
		HTTP: &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool},
		}},
		MediaHosts: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// refererRecorder records how often the target was hit and the Referer it received.
type refererRecorder struct {
	hits    atomic.Int64
	referer atomic.Value
}

// TestMediaRedirectCrossOriginDoesNotForwardSignedReferer runs a real HTTPS redirect to a
// different loopback port and proves the signed query in the previous URL does not arrive.
func TestMediaRedirectCrossOriginDoesNotForwardSignedReferer(t *testing.T) {
	rec := &refererRecorder{}
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		rec.hits.Add(1)
		rec.referer.Store(req.Header.Get("Referer"))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)

	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, target.URL+"/media", http.StatusFound)
	}))
	t.Cleanup(source.Close)

	c := mediaE2EClient(t, source, target)
	req, err := http.NewRequest(http.MethodGet, source.URL+"/media?sign=secret-signed-query", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.mediaClient().Do(req)
	if err != nil {
		t.Fatalf("follow the cross-origin redirect: %v", err)
	}
	resp.Body.Close()

	if got := rec.hits.Load(); got != 1 {
		t.Fatalf("cross-origin target was hit %d times, want 1", got)
	}
	if got, _ := rec.referer.Load().(string); got != "" {
		t.Fatalf("cross-origin target received Referer %q; the signed media URL leaked", got)
	}
}

// TestMediaRedirectSameOriginForwardsReferer preserves the existing same-origin behavior: the
// signed previous URL is sent to the same origin's next hop.
func TestMediaRedirectSameOriginForwardsReferer(t *testing.T) {
	rec := &refererRecorder{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/start":
			http.Redirect(w, req, "/target", http.StatusFound)
		case "/target":
			rec.hits.Add(1)
			rec.referer.Store(req.Header.Get("Referer"))
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	c := mediaE2EClient(t, srv)
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/start?sign=secret-signed-query", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.mediaClient().Do(req)
	if err != nil {
		t.Fatalf("follow the same-origin redirect: %v", err)
	}
	resp.Body.Close()

	if got := rec.hits.Load(); got != 1 {
		t.Fatalf("same-origin target was hit %d times, want 1", got)
	}
	want := srv.URL + "/start?sign=secret-signed-query"
	if got, _ := rec.referer.Load().(string); got != want {
		t.Fatalf("same-origin Referer = %q, want %q", got, want)
	}
}
