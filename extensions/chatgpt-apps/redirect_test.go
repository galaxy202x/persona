package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// redirectHit is one request a test server received, with the headers and body a
// redirect must never carry to another origin.
type redirectHit struct {
	method      string
	path        string
	auth        string
	accountID   string
	contentType string
	body        []byte
}

// redirectRecorder guards every slice with a mutex; the body-close counter is atomic.
type redirectRecorder struct {
	mu     sync.Mutex
	source []redirectHit
	target []redirectHit
}

func (r *redirectRecorder) record(which string, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(body))
	hit := redirectHit{
		method:      req.Method,
		path:        req.URL.Path,
		auth:        req.Header.Get("Authorization"),
		accountID:   req.Header.Get("chatgpt-account-id"),
		contentType: req.Header.Get("Content-Type"),
		body:        body,
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if which == "source" {
		r.source = append(r.source, hit)
	} else {
		r.target = append(r.target, hit)
	}
}

func (r *redirectRecorder) snapshot(which string) []redirectHit {
	r.mu.Lock()
	defer r.mu.Unlock()
	in := r.source
	if which == "target" {
		in = r.target
	}
	return append([]redirectHit(nil), in...)
}

// redirectBodyCounter wraps the transport to count response bodies the client closed.
type redirectBodyCounter struct {
	base   http.RoundTripper
	closed atomic.Int64
}

func (c *redirectBodyCounter) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := c.base.RoundTrip(req)
	if err != nil || resp.Body == nil {
		return resp, err
	}
	resp.Body = &redirectCountedBody{ReadCloser: resp.Body, counter: &c.closed}
	return resp, nil
}

type redirectCountedBody struct {
	io.ReadCloser
	counter *atomic.Int64
}

func (b *redirectCountedBody) Close() error {
	b.counter.Add(1)
	return b.ReadCloser.Close()
}

// redirectHarness is a source origin that answers with redirects and a separate target
// origin that records every request it receives.
type redirectHarness struct {
	t      *testing.T
	rec    *redirectRecorder
	source *httptest.Server
	target *httptest.Server
	bodies *redirectBodyCounter
}

func newRedirectHarness(t *testing.T) *redirectHarness {
	t.Helper()
	h := &redirectHarness{t: t, rec: &redirectRecorder{}}
	h.target = httptest.NewServer(http.HandlerFunc(h.serveTarget))
	h.source = httptest.NewServer(http.HandlerFunc(h.serveSource))
	t.Cleanup(h.source.Close)
	t.Cleanup(h.target.Close)
	return h
}

func (h *redirectHarness) serveSource(w http.ResponseWriter, r *http.Request) {
	h.rec.record("source", r)
	switch {
	case r.URL.Path == "/backend-api/redir-302":
		http.Redirect(w, r, h.target.URL+"/landed-backend", http.StatusFound)
	case r.URL.Path == "/backend-api/redir-307":
		http.Redirect(w, r, h.target.URL+"/landed-backend", http.StatusTemporaryRedirect)
	case r.URL.Path == "/oauth/token":
		_ = r.ParseForm()
		status := http.StatusTemporaryRedirect
		if r.FormValue("redirect_status") == "308" {
			status = http.StatusPermanentRedirect
		}
		http.Redirect(w, r, h.target.URL+"/oauth/token", status)
	case r.URL.Path == "/bundles/example.tgz":
		http.Redirect(w, r, h.target.URL+"/bundles/example.tgz", http.StatusFound)
	default:
		http.NotFound(w, r)
	}
}

func (h *redirectHarness) serveTarget(w http.ResponseWriter, r *http.Request) {
	h.rec.record("target", r)
	if strings.HasPrefix(r.URL.Path, "/bundles/") {
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(bundle(h.t, false))
		return
	}
	if r.URL.Path == "/oauth/token" {
		writeJSON(w, http.StatusOK, map[string]string{
			"access_token":  "target-access-token",
			"refresh_token": "target-refresh-token",
			"id_token":      "target-id-token",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// app builds a signed-in App whose shared client goes through the counting transport.
func (h *redirectHarness) app() *App {
	a := newApp(endpoints{API: h.source.URL + "/backend-api", Auth: h.source.URL})
	close(a.loaded) // waitLoaded returns immediately; no hub loads tokens in this test
	a.loadTimeout = time.Second
	h.bodies = &redirectBodyCounter{base: http.DefaultTransport}
	a.http.Transport = h.bodies
	a.tok = &tokens{
		AccessToken:  jwt(map[string]any{"exp": time.Now().Add(time.Hour).Unix()}),
		RefreshToken: "test-refresh-token",
		AccountID:    fakeAccount,
	}
	return a
}

func (h *redirectHarness) assertNoTargetHits() {
	h.t.Helper()
	if hits := h.rec.snapshot("target"); len(hits) != 0 {
		h.t.Fatalf("redirect target received %d request(s), want 0: %+v", len(hits), hits)
	}
}

// assertNoLeak fails if any request reached the target carrying credentials or secrets.
func (h *redirectHarness) assertNoLeak(secrets ...string) {
	h.t.Helper()
	for _, hit := range h.rec.snapshot("target") {
		if hit.auth != "" || hit.accountID != "" {
			h.t.Fatalf("target received credential headers: Authorization=%q account=%q", hit.auth, hit.accountID)
		}
		for _, secret := range secrets {
			if bytes.Contains(hit.body, []byte(secret)) {
				h.t.Fatalf("target received secret %q in body: %s", secret, hit.body)
			}
		}
	}
}

func (h *redirectHarness) soleSourceHit() redirectHit {
	h.t.Helper()
	hits := h.rec.snapshot("source")
	if len(hits) != 1 {
		h.t.Fatalf("source received %d requests, want 1: %+v", len(hits), hits)
	}
	return hits[0]
}

// TestAuthenticatedBackendDoesNotFollowRedirects covers the Bearer and account-id calls
// a.send makes to the backend: 302 and 307 must come back as HTTP errors without reaching
// the redirect target.
func TestAuthenticatedBackendDoesNotFollowRedirects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		path   string
	}{
		{"302", http.StatusFound, "/redir-302"},
		{"307", http.StatusTemporaryRedirect, "/redir-307"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRedirectHarness(t)
			a := h.app()

			var answer map[string]any
			err := a.backend(context.Background(), http.MethodGet, tc.path, nil, &answer)

			var he *httpError
			if !errors.As(err, &he) {
				t.Fatalf("backend error = %v, want HTTP %d error", err, tc.status)
			}
			if he.Status != tc.status {
				t.Fatalf("error status = %d, want %d", he.Status, tc.status)
			}
			h.assertNoTargetHits()
			src := h.soleSourceHit()
			if src.auth != "Bearer "+a.tok.AccessToken {
				t.Fatalf("source Authorization = %q, want the bearer token", src.auth)
			}
			if src.accountID != fakeAccount {
				t.Fatalf("source chatgpt-account-id = %q, want %q", src.accountID, fakeAccount)
			}
			if got := h.bodies.closed.Load(); got != 1 {
				t.Fatalf("closed response bodies = %d, want exactly the 3xx body closed", got)
			}
			h.assertNoLeak(a.tok.AccessToken, fakeAccount)
			// The shared client keeps the follow-redirect policy for unauthenticated CDN
			// downloads (explicit now so the outbound guard sees it); the guarded copy is separate.
			if a.http.CheckRedirect == nil {
				t.Fatal("a.http.CheckRedirect must be the explicit CDN follow policy")
			}
			if err := a.http.CheckRedirect(nil, nil); err != nil {
				t.Fatalf("shared client must follow the first redirect hop: %v", err)
			}
		})
	}
}

// TestOAuthTokenRequestDoesNotFollowRedirects covers the form POSTs that carry
// refresh_token and code_verifier: 307 and 308 must not replay the form at the target.
func TestOAuthTokenRequestDoesNotFollowRedirects(t *testing.T) {
	cases := []struct {
		name   string
		status int
		values url.Values
		secret string
	}{
		{
			name:   "refresh-token-307",
			status: http.StatusTemporaryRedirect,
			values: url.Values{
				"grant_type":      {"refresh_token"},
				"refresh_token":   {"test-refresh-token"},
				"redirect_status": {"307"},
			},
			secret: "test-refresh-token",
		},
		{
			name:   "authorization-code-308",
			status: http.StatusPermanentRedirect,
			values: url.Values{
				"grant_type":      {"authorization_code"},
				"code":            {"test-authorization-code"},
				"code_verifier":   {"test-code-verifier"},
				"redirect_status": {"308"},
			},
			secret: "test-code-verifier",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newRedirectHarness(t)
			a := h.app()

			_, err := a.tokenRequest(context.Background(), tc.values)

			var he *httpError
			if !errors.As(err, &he) {
				t.Fatalf("tokenRequest error = %v, want HTTP %d error", err, tc.status)
			}
			if he.Status != tc.status {
				t.Fatalf("error status = %d, want %d", he.Status, tc.status)
			}
			h.assertNoTargetHits()
			src := h.soleSourceHit()
			if !bytes.Contains(src.body, []byte(tc.secret)) {
				t.Fatalf("source request did not carry %q: %s", tc.secret, src.body)
			}
			if got := h.bodies.closed.Load(); got != 1 {
				t.Fatalf("closed response bodies = %d, want exactly the 3xx body closed", got)
			}
			h.assertNoLeak(tc.secret)
			// The shared client keeps the follow-redirect policy for unauthenticated CDN
			// downloads (explicit now so the outbound guard sees it); the guarded copy is separate.
			if a.http.CheckRedirect == nil {
				t.Fatal("a.http.CheckRedirect must be the explicit CDN follow policy")
			}
			if err := a.http.CheckRedirect(nil, nil); err != nil {
				t.Fatalf("shared client must follow the first redirect hop: %v", err)
			}
		})
	}
}

// TestUnauthenticatedBundleDownloadFollowsRedirect keeps the CDN-compatible path:
// plugin package downloads use the shared a.http and still follow a 302, with no
// credential headers attached.
func TestUnauthenticatedBundleDownloadFollowsRedirect(t *testing.T) {
	h := newRedirectHarness(t)
	a := h.app()
	a.mu.Lock()
	a.dataDir = t.TempDir()
	a.mu.Unlock()

	p := pluginDetail{Name: "example-notes"}
	p.Release.Version = "1.2.0"
	p.Release.BundleDownloadURL = h.source.URL + "/bundles/example.tgz"

	skills, err := a.download(context.Background(), p)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if len(skills) != 1 || skills[0] != "notes" {
		t.Fatalf("skills = %v, want [notes]", skills)
	}
	if hits := h.rec.snapshot("source"); len(hits) != 1 {
		t.Fatalf("source requests = %d, want 1", len(hits))
	}
	target := h.rec.snapshot("target")
	if len(target) != 1 {
		t.Fatalf("target requests = %d, want 1 (redirect followed)", len(target))
	}
	for _, hit := range target {
		if hit.auth != "" || hit.accountID != "" {
			t.Fatalf("bundle download carried credentials: Authorization=%q account=%q", hit.auth, hit.accountID)
		}
	}
}

// TestAuthHTTPFallbackWithoutSharedClient covers the nil shared client branch.
func TestAuthHTTPFallbackWithoutSharedClient(t *testing.T) {
	a := &App{}
	client := a.authHTTP()
	if client == nil || client.CheckRedirect == nil {
		t.Fatal("authHTTP() must return a client with a redirect guard even without a shared client")
	}
	if err := client.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect error = %v, want http.ErrUseLastResponse", err)
	}
	if a.http != nil {
		t.Fatal("authHTTP() must not initialize the shared client")
	}
}

// TestAuthHTTPIsShallowCopyWithoutMutatingSharedClient pins the copy contract.
func TestAuthHTTPIsShallowCopyWithoutMutatingSharedClient(t *testing.T) {
	shared := &http.Client{Timeout: time.Minute}
	a := &App{http: shared}
	guarded := a.authHTTP()
	if guarded == shared {
		t.Fatal("authHTTP() must return a shallow copy, not the shared client")
	}
	if shared.CheckRedirect != nil {
		t.Fatal("the shared client's CheckRedirect was modified")
	}
	if guarded.Timeout != shared.Timeout {
		t.Fatalf("timeout not copied: %v vs %v", guarded.Timeout, shared.Timeout)
	}
	if guarded.CheckRedirect == nil {
		t.Fatal("guarded client has no CheckRedirect")
	}
	if guarded.Jar != shared.Jar || guarded.Transport != shared.Transport {
		t.Fatal("shallow copy must share Jar and Transport")
	}
	if err := guarded.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect error = %v, want http.ErrUseLastResponse", err)
	}
}

// TestFollowRedirectsRejectsUnsafeTargets covers the shared policy's fail-closed invariants at the
// configured CDN client: HTTPS downgrade, write-method replay and userinfo are refused with
// http.ErrUseLastResponse so the 3xx response is handed back to the caller.
func TestFollowRedirectsRejectsUnsafeTargets(t *testing.T) {
	cases := []struct {
		name        string
		firstMethod string
		nextMethod  string
		firstURL    string
		nextURL     string
	}{
		{"https downgrade", http.MethodGet, http.MethodGet, "https://example.com/start", "http://example.net/next"},
		{"post 303 replay", http.MethodPost, http.MethodGet, "https://example.com/start", "https://example.net/next"},
		{"post 307 replay", http.MethodPost, http.MethodPost, "https://example.com/start", "https://example.net/next"},
		{"put replay", http.MethodPut, http.MethodPut, "https://example.com/start", "https://example.net/next"},
		{"userinfo", http.MethodGet, http.MethodGet, "https://example.com/start", "https://user:pass@example.net/next"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := httptest.NewRequest(tc.firstMethod, tc.firstURL, nil)
			next := httptest.NewRequest(tc.nextMethod, tc.nextURL, nil)
			err := followRedirects(next, []*http.Request{first})
			if !errors.Is(err, http.ErrUseLastResponse) {
				t.Fatalf("followRedirects = %v, want http.ErrUseLastResponse", err)
			}
		})
	}
}

// TestFollowRedirectsStripsHeadersCrossOrigin keeps the CDN boundary: leaving the first origin
// removes credentials and the signed-URL Referer, while same-origin hops keep every header.
func TestFollowRedirectsStripsHeadersCrossOrigin(t *testing.T) {
	sensitive := []string{"Authorization", "Cookie", "Proxy-Authorization", "Referer"}

	t.Run("cross-origin", func(t *testing.T) {
		first := httptest.NewRequest(http.MethodGet, "https://example.com/download", nil)
		next := httptest.NewRequest(http.MethodGet, "https://example.net/landed", nil)
		for _, name := range sensitive {
			next.Header.Set(name, "secret-value")
		}
		next.Header.Set("X-Keep", "yes")
		if err := followRedirects(next, []*http.Request{first}); err != nil {
			t.Fatalf("cross-origin GET should be allowed: %v", err)
		}
		for _, name := range sensitive {
			if got := next.Header.Get(name); got != "" {
				t.Fatalf("%s survived cross-origin redirect: %q", name, got)
			}
		}
		if got := next.Header.Get("X-Keep"); got != "yes" {
			t.Fatalf("non-sensitive header changed: %q", got)
		}
	})

	t.Run("same-origin", func(t *testing.T) {
		first := httptest.NewRequest(http.MethodGet, "https://example.com/download", nil)
		next := httptest.NewRequest(http.MethodGet, "https://example.com/landed", nil)
		for _, name := range sensitive {
			next.Header.Set(name, "secret-value")
		}
		if err := followRedirects(next, []*http.Request{first}); err != nil {
			t.Fatalf("same-origin GET should be allowed: %v", err)
		}
		for _, name := range sensitive {
			if got := next.Header.Get(name); got != "secret-value" {
				t.Fatalf("%s changed on same-origin redirect: %q", name, got)
			}
		}
	})
}

// TestFollowRedirectsNilRequestCompatibilityAndHopLimit pins the probe contract used by the
// outbound guard and the ten-hop cap.
func TestFollowRedirectsNilRequestCompatibilityAndHopLimit(t *testing.T) {
	if err := followRedirects(nil, nil); err != nil {
		t.Fatalf("nil request with no via must be accepted: %v", err)
	}

	via := make([]*http.Request, 10)
	for i := range via {
		via[i] = httptest.NewRequest(http.MethodGet, "https://example.com/start", nil)
	}
	if err := followRedirects(nil, via); !errors.Is(err, errRedirectTooMany) {
		t.Fatalf("nil request at the hop limit = %v, want %v", err, errRedirectTooMany)
	}
	next := httptest.NewRequest(http.MethodGet, "https://example.com/next", nil)
	if err := followRedirects(next, via); !errors.Is(err, errRedirectTooMany) {
		t.Fatalf("tenth hop = %v, want %v", err, errRedirectTooMany)
	}
}

// TestCDNDownloadCrossOriginDoesNotForwardReferer drives the wired shared client against two
// local servers: the redirect target is a different origin and must not receive the source URL,
// whose query can be signed.
func TestCDNDownloadCrossOriginDoesNotForwardReferer(t *testing.T) {
	var referer atomic.Value
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		referer.Store(r.Header.Get("Referer"))
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/landed", http.StatusFound)
	}))
	defer source.Close()

	a := newApp(endpoints{API: source.URL, Auth: source.URL})
	resp, err := a.http.Get(source.URL + "/bundles/example.tgz?sign=signed-query")
	if err != nil {
		t.Fatalf("follow cross-origin redirect: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got, _ := referer.Load().(string); got != "" {
		t.Fatalf("target received Referer %q; signed source URL leaked", got)
	}
}
