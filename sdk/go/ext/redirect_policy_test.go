package ext

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func mustURLT(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil {
		panic(err)
	}
	return u
}

func reqFor(method, raw string) *http.Request {
	return &http.Request{Method: method, URL: mustURLT(raw), Header: http.Header{}}
}

func viaForT(method string, raw ...string) []*http.Request {
	via := make([]*http.Request, 0, len(raw))
	for _, u := range raw {
		via = append(via, &http.Request{Method: method, URL: mustURLT(u), Header: http.Header{}})
	}
	return via
}

func TestCanonicalHost(t *testing.T) {
	cases := map[string]string{
		"api.example.com":       "api.example.com",
		"  API.Example.COM  ":   "api.example.com",
		"API.EXAMPLE.COM.":      "api.example.com",
		"  api.example.com..  ": "api.example.com",
		"[api.example.com]":     "api.example.com",
		"[2001:db8::1]":         "2001:db8::1",
		"[API.Example.COM.]":    "api.example.com",
		"example.com.:443":      "example.com.:443", // ports are handled by SameOrigin
		"":                      "",
	}
	for input, want := range cases {
		if got := CanonicalHost(input); got != want {
			t.Errorf("CanonicalHost(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSameOrigin(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		want bool
	}{
		{"path only", "https://example.com/a", "https://example.com/b", true},
		{"explicit default https port", "https://example.com/a", "https://example.com:443/b", true},
		{"explicit default http port", "http://example.com/a", "http://example.com:80/b", true},
		{"uppercase scheme and host", "HTTPS://EXAMPLE.COM/a", "https://example.com/b", true},
		{"trailing dot host", "https://example.com/a", "https://example.com./b", true},
		{"bracketed ipv6", "http://[::1]:80/a", "http://[::1]/b", true},
		{"different host", "https://example.com/a", "https://other.example.com/b", false},
		{"different scheme", "http://example.com/a", "https://example.com/b", false},
		{"non-default port", "https://example.com/a", "https://example.com:8443/b", false},
		{"default vs non-default port", "http://example.com:80/a", "http://example.com:8080/b", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := SameOrigin(mustURLT(tc.a), mustURLT(tc.b)); got != tc.want {
				t.Fatalf("SameOrigin(%s, %s) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
	if SameOrigin(nil, mustURLT("https://example.com")) || SameOrigin(mustURLT("https://example.com"), nil) {
		t.Fatal("nil URL must not be same-origin")
	}
	if SameOrigin(nil, nil) {
		t.Fatal("both nil URLs must not be same-origin")
	}
}

func TestRedirectRejectsMalformedChainWithoutPanic(t *testing.T) {
	check := NewRedirectCheck(RedirectPolicy{ErrorOnReject: http.ErrUseLastResponse})
	valid := reqFor(http.MethodGet, "https://api.example.com/")
	tests := []struct {
		name string
		req  *http.Request
		via  []*http.Request
	}{
		{"nil request", nil, viaForT(http.MethodGet, "https://api.example.com/")},
		{"nil request URL", &http.Request{Method: http.MethodGet}, viaForT(http.MethodGet, "https://api.example.com/")},
		{"empty via", valid, nil},
		{"nil first predecessor", valid, []*http.Request{nil}},
		{"nil first URL", valid, []*http.Request{{Method: http.MethodGet}}},
		{"nil last predecessor", valid, []*http.Request{nil, valid}},
		{"nil last URL", valid, []*http.Request{valid, {Method: http.MethodGet}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := check(tc.req, tc.via); err != http.ErrUseLastResponse {
				t.Fatalf("malformed chain was followed: %v", err)
			}
		})
	}
}

func TestRedirectHopLimit(t *testing.T) {
	// Default max is 10.
	check := NewRedirectCheck(RedirectPolicy{
		AllowCrossOrigin: true,
		ErrorOnTooMany:   http.ErrUseLastResponse,
	})
	origin := "https://api.example.com/"
	if err := check(reqFor(http.MethodGet, origin), viaForT(http.MethodGet, origin, origin, origin, origin, origin, origin, origin, origin, origin)); err != nil {
		t.Fatalf("9 hops should be allowed: %v", err)
	}
	if err := check(reqFor(http.MethodGet, origin), viaForT(http.MethodGet,
		origin, origin, origin, origin, origin, origin, origin, origin, origin, origin)); err != http.ErrUseLastResponse {
		t.Fatalf("10 hops should be refused: %v", err)
	}

	// A non-positive limit falls back to 10; a custom limit is honored.
	custom := NewRedirectCheck(RedirectPolicy{MaxRedirects: 2, ErrorOnTooMany: http.ErrUseLastResponse})
	if err := custom(reqFor(http.MethodGet, origin), viaForT(http.MethodGet, origin)); err != nil {
		t.Fatalf("1 hop should be allowed with limit 2: %v", err)
	}
	if err := custom(reqFor(http.MethodGet, origin), viaForT(http.MethodGet, origin, origin)); err != http.ErrUseLastResponse {
		t.Fatalf("2 hops should be refused with limit 2: %v", err)
	}
}

func TestRedirectOnlyReadMethods(t *testing.T) {
	check := NewRedirectCheck(RedirectPolicy{AllowCrossOrigin: true, ErrorOnReject: http.ErrUseLastResponse})
	origin := "https://api.example.com/"
	// A write on the first request is refused even if the redirect target is GET.
	first := reqFor(http.MethodPost, origin)
	next := reqFor(http.MethodGet, origin)
	if err := check(next, []*http.Request{first}); err != http.ErrUseLastResponse {
		t.Fatalf("POST -> GET was allowed: %v", err)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		via := []*http.Request{reqFor(method, origin)}
		if err := check(reqFor(method, origin), via); err != http.ErrUseLastResponse {
			t.Fatalf("%s redirect was allowed: %v", method, err)
		}
	}
	// GET and HEAD on both legs are allowed same-origin.
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		via := []*http.Request{reqFor(method, origin)}
		if err := check(reqFor(method, origin+"/next"), via); err != nil {
			t.Fatalf("%s same-origin redirect rejected: %v", method, err)
		}
	}
}

func TestRedirectSchemeAndUserInfo(t *testing.T) {
	check := NewRedirectCheck(RedirectPolicy{ErrorOnReject: http.ErrUseLastResponse})
	first := reqFor(http.MethodGet, "https://api.example.com/")
	for _, raw := range []string{
		"ftp://download.example.com/file",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"gopher://example.com/",
	} {
		if err := check(reqFor(http.MethodGet, raw), []*http.Request{first}); err != http.ErrUseLastResponse {
			t.Fatalf("non-http(s) target %q was allowed: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"http://token:secret@example.com/",
		"https://user@example.com/",
	} {
		if err := check(reqFor(http.MethodGet, raw), []*http.Request{first}); err != http.ErrUseLastResponse {
			t.Fatalf("userinfo target %q was allowed: %v", raw, err)
		}
	}
	// Scheme casing and surrounding whitespace normalize. Match the predecessor
	// scheme so the downgrade rule does not fire first.
	for _, tc := range []struct{ first, raw string }{
		{"http://api.example.com/", "HTTP://api.example.com/"},
		{"https://api.example.com/", "HTTPS://api.example.com/"},
	} {
		u := mustURLT(tc.raw)
		u.Scheme = " " + u.Scheme + " "
		err := check(&http.Request{Method: http.MethodGet, URL: u},
			[]*http.Request{reqFor(http.MethodGet, tc.first)})
		if err != nil {
			t.Fatalf("normalized scheme %q rejected: %v", u.Scheme, err)
		}
	}
}

func TestRedirectBlocksDowngradeOnAnyHop(t *testing.T) {
	check := NewRedirectCheck(RedirectPolicy{AllowCrossOrigin: true, ErrorOnReject: http.ErrUseLastResponse})
	httpsFirst := reqFor(http.MethodGet, "https://api.example.com/start")
	if err := check(reqFor(http.MethodGet, "http://download.example.com/file"), []*http.Request{httpsFirst}); err != http.ErrUseLastResponse {
		t.Fatalf("https -> http was allowed: %v", err)
	}
	upper := reqFor(http.MethodGet, "HTTPS://api.example.com/start")
	if err := check(reqFor(http.MethodGet, "http://download.example.com/file"), []*http.Request{upper}); err != http.ErrUseLastResponse {
		t.Fatalf("uppercase HTTPS -> http was allowed: %v", err)
	}
	// http -> https -> http must be caught even though the first hop was plaintext.
	httpFirst := reqFor(http.MethodGet, "http://api.example.com/start")
	httpsHop := reqFor(http.MethodGet, "https://api.example.com/upgraded")
	if err := check(reqFor(http.MethodGet, "http://download.example.com/file"),
		[]*http.Request{httpFirst, httpsHop}); err != http.ErrUseLastResponse {
		t.Fatalf("http -> https -> http was allowed: %v", err)
	}
	// All-plaintext and all-TLS chains stay allowed.
	if err := check(reqFor(http.MethodGet, "http://localhost/final"),
		[]*http.Request{reqFor(http.MethodGet, "http://localhost/start")}); err != nil {
		t.Fatalf("all-http chain rejected: %v", err)
	}
	if err := check(reqFor(http.MethodGet, "https://api.example.com/final"),
		[]*http.Request{httpsFirst}); err != nil {
		t.Fatalf("all-https chain rejected: %v", err)
	}
}

func TestRedirectCrossOriginPolicy(t *testing.T) {
	firstURL := "https://api.example.com/logs"
	otherURL := "https://pipelines.example.com/logs"

	t.Run("denied by default", func(t *testing.T) {
		check := NewRedirectCheck(RedirectPolicy{ErrorOnReject: http.ErrUseLastResponse})
		first := reqFor(http.MethodGet, firstURL)
		next := reqFor(http.MethodGet, otherURL)
		if err := check(next, []*http.Request{first}); err != http.ErrUseLastResponse {
			t.Fatalf("cross-origin allowed when not permitted: %v", err)
		}
	})

	t.Run("GET allowed and strips credentials", func(t *testing.T) {
		check := NewRedirectCheck(RedirectPolicy{
			AllowCrossOrigin:     true,
			AllowCrossOriginHead: false,
		})
		first := reqFor(http.MethodGet, firstURL)
		next := reqFor(http.MethodGet, otherURL)
		next.Header.Set("Authorization", "Bearer secret")
		next.Header.Set("Cookie", "session=abc")
		next.Header.Set("Proxy-Authorization", "Basic x")
		next.Header.Set("Referer", "https://api.example.com/with?sign=signed-query")
		next.Header.Set("X-Keep", "yes")
		if err := check(next, []*http.Request{first}); err != nil {
			t.Fatal(err)
		}
		for _, name := range sensitiveRedirectHeaders {
			if got := next.Header.Get(name); got != "" {
				t.Fatalf("%s survived cross-origin redirect: %q", name, got)
			}
		}
		if got := next.Header.Get("X-Keep"); got != "yes" {
			t.Fatalf("non-sensitive header changed: %q", got)
		}
	})

	t.Run("HEAD cross-origin rejected unless allowed", func(t *testing.T) {
		first := reqFor(http.MethodHead, firstURL)
		next := reqFor(http.MethodHead, otherURL)
		deny := NewRedirectCheck(RedirectPolicy{AllowCrossOrigin: true, AllowCrossOriginHead: false, ErrorOnReject: http.ErrUseLastResponse})
		if err := deny(next, []*http.Request{first}); err != http.ErrUseLastResponse {
			t.Fatalf("cross-origin HEAD followed: %v", err)
		}
		allow := NewRedirectCheck(RedirectPolicy{AllowCrossOrigin: true, AllowCrossOriginHead: true})
		next2 := reqFor(http.MethodHead, otherURL)
		if err := allow(next2, []*http.Request{first}); err != nil {
			t.Fatalf("cross-origin HEAD rejected when allowed: %v", err)
		}
	})

	t.Run("same-origin HEAD allowed and keeps headers", func(t *testing.T) {
		check := NewRedirectCheck(RedirectPolicy{AllowCrossOrigin: true, AllowCrossOriginHead: false})
		first := reqFor(http.MethodHead, firstURL)
		next := reqFor(http.MethodHead, "https://api.example.com/other")
		next.Header.Set("Authorization", "Bearer secret")
		if err := check(next, []*http.Request{first}); err != nil {
			t.Fatalf("same-origin HEAD rejected: %v", err)
		}
		if got := next.Header.Get("Authorization"); got != "Bearer secret" {
			t.Fatalf("authorization changed same-origin: %q", got)
		}
	})

	t.Run("return to first origin after cross hop still strips", func(t *testing.T) {
		check := NewRedirectCheck(RedirectPolicy{AllowCrossOrigin: true})
		first := reqFor(http.MethodGet, firstURL)
		other := reqFor(http.MethodGet, otherURL)
		back := reqFor(http.MethodGet, firstURL)
		back.Header.Set("Authorization", "Bearer secret")
		if err := check(back, []*http.Request{first, other}); err != nil {
			t.Fatal(err)
		}
		if got := back.Header.Get("Authorization"); got != "" {
			t.Fatalf("A -> B -> A leaked credentials: %q", got)
		}
	})

	t.Run("canonical origins compare equal", func(t *testing.T) {
		check := NewRedirectCheck(RedirectPolicy{AllowCrossOrigin: false})
		cases := []struct{ first, target string }{
			{"https://api.example.com/x", "https://api.example.com./y"},
			{"https://api.example.com/x", "https://api.example.com:443/y"},
			{"https://api.example.com/x", "https://API.EXAMPLE.COM/y"},
			{"http://localhost/x", "http://localhost:80/y"},
		}
		for _, tc := range cases {
			first := reqFor(http.MethodGet, tc.first)
			next := reqFor(http.MethodGet, tc.target)
			next.Header.Set("Authorization", "Bearer secret")
			if err := check(next, []*http.Request{first}); err != nil {
				t.Fatalf("canonical same-origin %s -> %s rejected: %v", tc.first, tc.target, err)
			}
			if got := next.Header.Get("Authorization"); got != "Bearer secret" {
				t.Fatalf("credential dropped on canonical same origin: %q", got)
			}
		}
	})
}

func TestRedirectCheckTargetRunsAfterInvariants(t *testing.T) {
	var called bool
	targetErr := errors.New("target refused")
	check := NewRedirectCheck(RedirectPolicy{
		CheckTarget: func(req *http.Request, via []*http.Request) error {
			called = true
			if len(via) != 1 || req.URL == nil {
				t.Fatal("CheckTarget received an unexpected chain")
			}
			return targetErr
		},
	})
	first := reqFor(http.MethodGet, "https://api.example.com/")
	err := check(reqFor(http.MethodGet, "https://api.example.com/next"), []*http.Request{first})
	if !called || !errors.Is(err, targetErr) {
		t.Fatalf("CheckTarget not honored: called=%v err=%v", called, err)
	}

	// A base invariant failure must not invoke the domain hook.
	called = false
	bad := NewRedirectCheck(RedirectPolicy{
		ErrorOnReject: http.ErrUseLastResponse,
		CheckTarget: func(*http.Request, []*http.Request) error {
			called = true
			return nil
		},
	})
	if err := bad(reqFor(http.MethodGet, "ftp://x/"), []*http.Request{first}); err != http.ErrUseLastResponse {
		t.Fatalf("base failure changed error: %v", err)
	}
	if called {
		t.Fatal("CheckTarget ran after a base invariant failed")
	}
}

func TestRedirectConfiguredErrorsAreReturnedVerbatim(t *testing.T) {
	reject := errors.New("custom reject")
	tooMany := errors.New("custom too many")
	first := reqFor(http.MethodGet, "https://api.example.com/")

	// Cross-origin denial uses ErrorOnReject directly (within the default hop limit).
	deny := NewRedirectCheck(RedirectPolicy{ErrorOnReject: reject})
	if err := deny(reqFor(http.MethodGet, "https://other.example.com/"), []*http.Request{first}); err != reject {
		t.Fatalf("ErrorOnReject not returned verbatim: %v", err)
	}
	// Hop limit uses ErrorOnTooMany directly.
	hops := NewRedirectCheck(RedirectPolicy{MaxRedirects: 1, ErrorOnTooMany: tooMany})
	if err := hops(reqFor(http.MethodGet, "https://api.example.com/a"), []*http.Request{first, first}); err != tooMany {
		t.Fatalf("ErrorOnTooMany not returned verbatim: %v", err)
	}

	// Defaults carry the reason.
	def := NewRedirectCheck(RedirectPolicy{})
	err := def(reqFor(http.MethodGet, "ftp://x/"), []*http.Request{first})
	var rejected *RedirectRejectError
	if !errors.As(err, &rejected) || rejected.Reason != RedirectUnsupportedScheme {
		t.Fatalf("default rejection = %v, want RedirectUnsupportedScheme", err)
	}
}

func TestRedirectUsesLastResponseIdentityWithRealClient(t *testing.T) {
	// The standard library compares CheckRedirect's error by direct equality, so a
	// wrapped ErrUseLastResponse would break the 3xx passthrough.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://other.example.invalid/elsewhere", http.StatusFound)
	}))
	defer srv.Close()

	client := &http.Client{CheckRedirect: NewRedirectCheck(RedirectPolicy{
		ErrorOnReject: http.ErrUseLastResponse,
	})}
	resp, err := client.Get(srv.URL + "/start")
	if err != nil {
		t.Fatalf("cross-origin redirect should return the response: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	_, _ = io.Copy(io.Discard, resp.Body)

	// Same-origin redirects are followed.
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "done")
	}))
	defer ok.Close()
	okClient := &http.Client{CheckRedirect: NewRedirectCheck(RedirectPolicy{})}
	resp2, err := okClient.Get(ok.URL + "/start")
	if err != nil {
		t.Fatalf("same-origin redirect failed: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp2.StatusCode)
	}
}

func TestRedirectReasonErrorText(t *testing.T) {
	err := &RedirectRejectError{Reason: RedirectDowngrade}
	if !strings.Contains(err.Error(), string(RedirectDowngrade)) {
		t.Fatalf("error text %q missing reason", err.Error())
	}
}

// tlsClient builds a client that trusts every given test TLS server and uses the supplied
// redirect policy. Different loopback ports are distinct origins for the policy.
func tlsClient(t *testing.T, policy RedirectPolicy, servers ...*httptest.Server) *http.Client {
	t.Helper()
	pool := x509.NewCertPool()
	for _, srv := range servers {
		pool.AddCert(srv.Certificate())
	}
	return &http.Client{
		CheckRedirect: NewRedirectCheck(policy),
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool},
		},
	}
}

func TestRedirectRefererCrossOriginStrippedOverTLS(t *testing.T) {
	// Two TLS servers on different ports are cross-origin. The source URL carries a signed
	// query; net/http fills Referer with that full URL before CheckRedirect runs.
	var gotReferer atomicString
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReferer.Set(r.Header.Get("Referer"))
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/landed", http.StatusFound)
	}))
	defer source.Close()

	client := tlsClient(t, RedirectPolicy{AllowCrossOrigin: true}, source, target)
	resp, err := client.Get(source.URL + "/media?sign=signed-query-token")
	if err != nil {
		t.Fatalf("cross-origin redirect was not followed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := gotReferer.Get(); got != "" {
		t.Fatalf("cross-origin target received Referer %q; signed URL leaked", got)
	}
}

func TestRedirectRefererSameOriginPreservedOverTLS(t *testing.T) {
	var gotReferer atomicString
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/target", http.StatusFound)
			return
		}
		gotReferer.Set(r.Header.Get("Referer"))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := tlsClient(t, RedirectPolicy{}, srv)
	resp, err := client.Get(srv.URL + "/start?sign=signed-query-token")
	if err != nil {
		t.Fatalf("same-origin redirect was not followed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	want := srv.URL + "/start?sign=signed-query-token"
	if got := gotReferer.Get(); got != want {
		t.Fatalf("same-origin Referer = %q, want %q", got, want)
	}
}

func TestRedirectMultiHopBounceStripsCredentialsOverTLS(t *testing.T) {
	// A -> B -> A/hop1 -> A/final: once the chain leaves origin A via B, net/http
	// still copies Authorization/Cookie/Proxy-Authorization from via[0] onto A/final
	// because A/final matches both via[0] and via[last]. The redirect check must
	// inspect every predecessor in via so credentials stay stripped.
	var gotAuth, gotCookie, gotProxyAuth, gotReferer atomicString
	var originAURL atomicString

	originB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, originAURL.Get()+"/hop1", http.StatusFound)
	}))
	defer originB.Close()

	originA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, originB.URL+"/bounce", http.StatusFound)
		case "/hop1":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			gotAuth.Set(r.Header.Get("Authorization"))
			gotCookie.Set(r.Header.Get("Cookie"))
			gotProxyAuth.Set(r.Header.Get("Proxy-Authorization"))
			gotReferer.Set(r.Header.Get("Referer"))
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer originA.Close()
	originAURL.Set(originA.URL)

	client := tlsClient(t, RedirectPolicy{AllowCrossOrigin: true}, originA, originB)
	req, err := http.NewRequest(http.MethodGet, originA.URL+"/start", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer top-secret")
	req.Header.Set("Cookie", "session=secret-cookie")
	req.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("multi-hop redirect chain failed: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	for _, check := range []struct {
		name string
		got  string
	}{
		{"Authorization", gotAuth.Get()},
		{"Cookie", gotCookie.Get()},
		{"Proxy-Authorization", gotProxyAuth.Get()},
		{"Referer", gotReferer.Get()},
	} {
		if check.got != "" {
			t.Fatalf("A -> B -> A1 -> A2 leaked %s: %q", check.name, check.got)
		}
	}
}

// atomicString is a tiny concurrency-safe holder for a header observed by a handler.
type atomicString struct {
	loaded atomic.Value
}

func (a *atomicString) Set(v string) { a.loaded.Store(v) }

func (a *atomicString) Get() string {
	if v, ok := a.loaded.Load().(string); ok {
		return v
	}
	return ""
}
