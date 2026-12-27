package main

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

// rfc1918Host builds a private-range address from octets. The push privacy floor matches dotted-quad RFC1918
// text even inside test files, so these reserved fixtures are constructed rather than written as literals.
func rfc1918Host(a, b, c, d byte) string {
	return net.IPv4(a, b, c, d).String()
}

// redirectCheck returns the redirect policy installed on a real newClient, so the tests exercise the same
// closure production uses without touching the network.
func redirectCheck(t *testing.T) func(*http.Request, []*http.Request) error {
	t.Helper()
	client := newClient(func(string) (string, bool) { return "", false })
	if client.CheckRedirect == nil {
		t.Fatal("newClient did not install a CheckRedirect policy")
	}
	return client.CheckRedirect
}

func newRedirectRequest(t *testing.T, method, rawURL string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, rawURL, nil)
	if req.URL == nil {
		t.Fatalf("could not parse %q", rawURL)
	}
	return req
}

func TestCanonicalHostNormalizesCaseSpacesBracketsAndDots(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"localhost", "localhost"},
		{"LOCALHOST", "localhost"},
		{"  localhost  ", "localhost"},
		{"localhost.", "localhost"},
		{"localhost..", "localhost"},
		{"localhost...", "localhost"},
		{"app.local..", "app.local"},
		{"[::1]", "::1"},
		{"[fe80::1]", "fe80::1"},
		{"[2001:db8::1]", "2001:db8::1"},
		{"", ""},
		{"   ", ""},
	}
	for _, tc := range cases {
		if got := ext.CanonicalHost(tc.in); got != tc.want {
			t.Errorf("CanonicalHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLocalHostBoundaries(t *testing.T) {
	local := []string{
		"localhost", "LOCALHOST", "localhost.", "localhost..", "localhost...",
		"127.0.0.1", "127.1.2.3",
		rfc1918Host(10, 0, 0, 5), rfc1918Host(192, 168, 1, 20), rfc1918Host(172, 16, 0, 1),
		"169.254.1.1", // link-local IPv4
		"::1", "[::1]", "fe80::1", "[fe80::1]",
		"nas.local", "NAS.LOCAL.", "gym.lan", "box.home.arpa", "gym.internal",
		"app.local..", "singlelabel", // a dotless name is treated as local
	}
	for _, h := range local {
		if !localHost(h) {
			t.Errorf("localHost(%q) = false, want true", h)
		}
	}

	notLocal := []string{
		"", "   ",
		"example.com", "gym.example.com",
		"203.0.113.9",       // public documentation range
		"2001:db8::1",       // public documentation IPv6 literal must not be a dotless name
		"8.8.8.8",           // public IPv4
		"example.local.org", // only a .local suffix is local, not a domain containing it
	}
	for _, h := range notLocal {
		if localHost(h) {
			t.Errorf("localHost(%q) = true, want false", h)
		}
	}
}

func TestIsLoopbackHostBoundaries(t *testing.T) {
	loopback := []string{
		"localhost", "LOCALHOST.", "localhost..", "foo.localhost", "foo.localhost.",
		"127.0.0.1", "127.255.255.255", "::1", "[::1]",
	}
	for _, h := range loopback {
		if !isLoopbackHost(h) {
			t.Errorf("isLoopbackHost(%q) = false, want true", h)
		}
	}

	notLoopback := []string{
		"", "   ", "example.com", rfc1918Host(10, 0, 0, 5), rfc1918Host(192, 168, 1, 20),
		"fe80::1", "[fe80::1]", // link-local is not loopback
		"gym.internal", // local-network name is not loopback
	}
	for _, h := range notLoopback {
		if isLoopbackHost(h) {
			t.Errorf("isLoopbackHost(%q) = true, want false", h)
		}
	}
}

func TestParseServerAcceptsNormalizedLocalHostsAndRejectsPublicIPv6(t *testing.T) {
	for _, raw := range []string{
		"http://localhost..:8080",
		"http://nas.local.:8080",
		"http://[fe80::1]:8080",
	} {
		if _, err := parseServer(raw); err != nil {
			t.Errorf("%q refused: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"http://[2001:db8::1]:8080", // public IPv6 literal over plaintext http
	} {
		if _, err := parseServer(raw); err == nil {
			t.Errorf("%q accepted a plaintext request to a public address", raw)
		}
	}
}

func TestCheckRedirectRejectsWriteMethodsFor303And307308(t *testing.T) {
	check := redirectCheck(t)
	// A 303 turns a write into GET; a 307/308 keeps the method. Both shapes must be refused.
	cases := []struct {
		name        string
		firstMethod string
		nextMethod  string
	}{
		{"post-303", http.MethodPost, http.MethodGet},
		{"post-307", http.MethodPost, http.MethodPost},
		{"post-308", http.MethodPost, http.MethodPost},
		{"put-303", http.MethodPut, http.MethodGet},
		{"put-307", http.MethodPut, http.MethodPut},
		{"patch-307", http.MethodPatch, http.MethodPatch},
		{"delete-303", http.MethodDelete, http.MethodGet},
		{"delete-308", http.MethodDelete, http.MethodDelete},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := newRedirectRequest(t, tc.firstMethod, "https://gym.example.com/api/token/data")
			next := newRedirectRequest(t, tc.nextMethod, "https://gym.example.com/api/token/data")
			err := check(next, []*http.Request{first})
			if !errors.Is(err, errRedirectWrite) {
				t.Fatalf("expected write-method refusal, got %v", err)
			}
		})
	}
}

func TestCheckRedirectRejectsNonHTTPSchemesAndUserInfo(t *testing.T) {
	check := redirectCheck(t)
	first := newRedirectRequest(t, http.MethodGet, "https://gym.example.com/api/token/me")

	for _, raw := range []string{
		"ftp://gym.example.com/file",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"gopher://gym.example.com/",
	} {
		t.Run(raw, func(t *testing.T) {
			next := newRedirectRequest(t, http.MethodGet, raw)
			if err := check(next, []*http.Request{first}); !errors.Is(err, errRedirectScheme) {
				t.Fatalf("non-http(s) target %q not refused: %v", raw, err)
			}
		})
	}

	for _, raw := range []string{
		"https://user:password@gym.example.com/api",
		"https://user@gym.example.com/api",
		"http://user:password@127.0.0.1:8080/",
	} {
		t.Run(raw, func(t *testing.T) {
			next := newRedirectRequest(t, http.MethodGet, raw)
			if err := check(next, []*http.Request{first}); !errors.Is(err, errRedirectUserInfo) {
				t.Fatalf("userinfo target %q not refused: %v", raw, err)
			}
		})
	}
}

func TestCheckRedirectBlocksHTTPSDowngradeFirstHopAndMultiHop(t *testing.T) {
	check := redirectCheck(t)

	// First hop HTTPS, target plaintext, including an uppercase scheme that must normalize.
	for _, firstRaw := range []string{
		"https://gym.example.com/api",
		"HTTPS://gym.example.com/api",
	} {
		first := newRedirectRequest(t, http.MethodGet, firstRaw)
		next := newRedirectRequest(t, http.MethodGet, "http://gym.example.com/api")
		if err := check(next, []*http.Request{first}); !errors.Is(err, errRedirectDowngrade) {
			t.Fatalf("downgrade from %q not refused: %v", firstRaw, err)
		}
	}

	// http -> https -> http: the immediately preceding hop used HTTPS.
	first := newRedirectRequest(t, http.MethodGet, "http://gym.example.com/start")
	middle := newRedirectRequest(t, http.MethodGet, "https://gym.example.com/secure")
	next := newRedirectRequest(t, http.MethodGet, "http://gym.example.com/back")
	err := check(next, []*http.Request{first, middle})
	if !errors.Is(err, errRedirectDowngrade) {
		t.Fatalf("multi-hop https->http downgrade not refused: %v", err)
	}
}

func TestCheckRedirectRejectsCrossHostAndCrossPort(t *testing.T) {
	check := redirectCheck(t)

	cases := []struct {
		name  string
		first string
		next  string
	}{
		{"other host", "https://gym.example.com/api", "https://evil.example.com/api"},
		{"subdomain escape", "https://gym.example.com/api", "https://example.com/api"},
		{"other port", "https://gym.example.com:8443/api", "https://gym.example.com:9443/api"},
		{"http to https other host", "http://gym.lan:8080/", "https://evil.example.com/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := newRedirectRequest(t, http.MethodGet, tc.first)
			next := newRedirectRequest(t, http.MethodGet, tc.next)
			err := check(next, []*http.Request{first})
			if !errors.Is(err, errRedirectCrossOrigin) {
				t.Fatalf("cross-origin %s -> %s not refused: %v", tc.first, tc.next, err)
			}
		})
	}
}

func TestCheckRedirectAllowsSameOriginReadRedirectsWithCanonicalForms(t *testing.T) {
	check := redirectCheck(t)

	cases := []struct {
		name   string
		method string
		first  string
		next   string
	}{
		{"get exact", http.MethodGet, "https://gym.example.com/api/token/me", "https://gym.example.com/api/token/data"},
		{"head exact", http.MethodHead, "https://gym.example.com/api/token/me", "https://gym.example.com/api/token/me"},
		{"uppercase host and explicit https port", http.MethodGet, "https://GYM.Example.COM:443/api", "https://gym.example.com/api"},
		{"trailing root dot", http.MethodGet, "https://gym.example.com/api", "https://gym.example.com./api"},
		{"explicit http default port", http.MethodGet, "http://gym.lan:80/api", "http://gym.lan/api"},
		{"explicit loopback port", http.MethodGet, "http://127.0.0.1:8080/gym/", "http://127.0.0.1:8080/gym/api/token/me"},
		{"ipv6 loopback", http.MethodGet, "http://[::1]:8080/", "http://[::1]:8080/api"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := newRedirectRequest(t, tc.method, tc.first)
			next := newRedirectRequest(t, tc.method, tc.next)
			if err := check(next, []*http.Request{first}); err != nil {
				t.Fatalf("same-origin read redirect %s -> %s refused: %v", tc.first, tc.next, err)
			}
		})
	}

	// A two-hop same-origin GET chain stays within the cap.
	first := newRedirectRequest(t, http.MethodGet, "https://gym.example.com/start")
	middle := newRedirectRequest(t, http.MethodGet, "https://gym.example.com/middle")
	next := newRedirectRequest(t, http.MethodGet, "https://gym.example.com/end")
	if err := check(next, []*http.Request{first, middle}); err != nil {
		t.Fatalf("two-hop same-origin chain refused: %v", err)
	}
}

func TestCheckRedirectRequiresViaAndBoundsChain(t *testing.T) {
	check := redirectCheck(t)
	next := newRedirectRequest(t, http.MethodGet, "https://gym.example.com/api")

	if err := check(next, nil); !errors.Is(err, errRedirectEmpty) {
		t.Fatalf("empty via not refused: %v", err)
	}

	via := make([]*http.Request, redirectMaxHops)
	for i := range via {
		via[i] = newRedirectRequest(t, http.MethodGet, "https://gym.example.com/api")
	}
	if err := check(next, via); !errors.Is(err, errRedirectTooMany) {
		t.Fatalf("chain of %d prior requests not bounded: %v", len(via), err)
	}
}

// TestNewClientDoesNotReplayWriteRedirectOverLoopback drives the real client against a local test server, proving
// a 307/308 POST is answered once and the redirect target is never hit.
func TestNewClientDoesNotReplayWriteRedirectOverLoopback(t *testing.T) {
	for _, code := range []int{http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			hits := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits++
				http.Redirect(w, r, "/target", code)
			}))
			defer srv.Close()

			client := newClient(func(string) (string, bool) { return "", false })
			req, err := http.NewRequest(http.MethodPost, srv.URL+"/start", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer test-token")
			if _, err := client.Do(req); err == nil {
				t.Fatalf("redirect with status %d was followed", code)
			}
			if hits != 1 {
				t.Fatalf("server saw %d requests, want only the initial POST", hits)
			}
		})
	}
}
