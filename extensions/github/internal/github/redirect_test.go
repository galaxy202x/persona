package github

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

func TestCheckGitHubRedirectNeverReplaysAWrite(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			first := httptest.NewRequest(method, "https://api.github.com/repos/o/r/issues/1/comments", nil)
			next := httptest.NewRequest(method, first.URL.String(), nil)
			err := checkGitHubRedirect(next, []*http.Request{first})
			if !errors.Is(err, http.ErrUseLastResponse) {
				t.Fatalf("%s redirect was not stopped: %v", method, err)
			}
		})
	}

	// A 301/302 POST becomes GET by Go; that must not turn a comment or review POST into a read.
	first := httptest.NewRequest(http.MethodPost, "https://api.github.com/repos/o/r/issues/1/comments", nil)
	next := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/issues/1/comments", nil)
	if err := checkGitHubRedirect(next, []*http.Request{first}); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("POST-to-GET redirect was allowed: %v", err)
	}
}

func TestCheckGitHubRedirectStripsAuthorizationAcrossOrigins(t *testing.T) {
	first := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	next := httptest.NewRequest(http.MethodGet, "https://pipelines.actions.githubusercontent.com/logs", nil)
	next.Header.Set("Authorization", "Bearer secret")
	if err := checkGitHubRedirect(next, []*http.Request{first}); err != nil {
		t.Fatal(err)
	}
	if got := next.Header.Get("Authorization"); got != "" {
		t.Fatal("the GitHub authorization header followed a cross-origin log redirect")
	}

	same := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	same.Header.Set("Authorization", "Bearer secret")
	if err := checkGitHubRedirect(same, []*http.Request{first}); err != nil {
		t.Fatal(err)
	}
	if got := same.Header.Get("Authorization"); got != "Bearer secret" {
		t.Fatalf("same-origin redirect lost authorization: %q", got)
	}
}

func TestCheckGitHubRedirectRejectsNonReadInitialMethods(t *testing.T) {
	writeMethods := []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	for _, initial := range writeMethods {
		for _, nextMethod := range []string{http.MethodGet, initial} {
			name := initial + "-to-" + nextMethod
			t.Run(name, func(t *testing.T) {
				first := httptest.NewRequest(initial, "https://api.github.com/repos/o/r/issues/1", nil)
				next := httptest.NewRequest(nextMethod, "https://api.github.com/repos/o/r/issues/1", nil)
				err := checkGitHubRedirect(next, []*http.Request{first})
				if !errors.Is(err, http.ErrUseLastResponse) {
					t.Fatalf("write method %s followed a redirect as %s: %v", initial, nextMethod, err)
				}
			})
		}
	}
}

func TestCheckGitHubRedirectHandlesEmptyVia(t *testing.T) {
	next := httptest.NewRequest(http.MethodGet, "https://api.github.com/", nil)
	if err := checkGitHubRedirect(next, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("empty redirect chain was followed: %v", err)
	}
}

func TestCheckGitHubRedirectStopsAfterTenHops(t *testing.T) {
	via := make([]*http.Request, 10)
	for i := range via {
		via[i] = httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	}
	next := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	if err := checkGitHubRedirect(next, via); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("redirect chain longer than ten hops was followed: %v", err)
	}
}

func TestCheckGitHubRedirectBlocksHTTPDowngrade(t *testing.T) {
	cases := []struct {
		name   string
		first  string
		target string
	}{
		{"https to http", "https", "http://download.example.com/logs"},
		{"uppercase https to http", "HTTPS", "http://download.example.com/logs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first := httptest.NewRequest(http.MethodGet, tc.first+"://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
			next := httptest.NewRequest(http.MethodGet, tc.target, nil)
			err := checkGitHubRedirect(next, []*http.Request{first})
			if !errors.Is(err, http.ErrUseLastResponse) {
				t.Fatalf("HTTPS to HTTP downgrade was followed: %v", err)
			}
		})
	}
}

func TestCheckGitHubRedirectBlocksUnsupportedSchemeAndUserinfo(t *testing.T) {
	first := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	for _, raw := range []string{
		"ftp://download.example.com/file",
		"file:///etc/passwd",
		"javascript:alert(1)",
	} {
		t.Run(raw, func(t *testing.T) {
			next := httptest.NewRequest(http.MethodGet, raw, nil)
			if err := checkGitHubRedirect(next, []*http.Request{first}); !errors.Is(err, http.ErrUseLastResponse) {
				t.Fatalf("non-http(s) scheme %q was followed: %v", raw, err)
			}
		})
	}

	// Embedded userinfo is rejected even on the otherwise same GitHub origin.
	userinfo := httptest.NewRequest(http.MethodGet, "https://token:secret@api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	if err := checkGitHubRedirect(userinfo, []*http.Request{first}); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("redirect target with URL userinfo was followed: %v", err)
	}
}

func TestCheckGitHubRedirectStripsSensitiveHeadersAcrossOrigin(t *testing.T) {
	first := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	next := httptest.NewRequest(http.MethodGet, "https://pipelines.actions.githubusercontent.com/logs", nil)
	next.Header.Set("Authorization", "Bearer secret")
	next.Header.Set("Cookie", "session=abc")
	next.Header.Set("Proxy-Authorization", "Basic cHJveHk6cHJveHk=")

	if err := checkGitHubRedirect(next, []*http.Request{first}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		if got := next.Header.Get(name); got != "" {
			t.Fatalf("%s survived a cross-origin redirect: %q", name, got)
		}
	}
}

func TestCheckGitHubRedirectKeepsSensitiveHeadersSameOrigin(t *testing.T) {
	first := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	next := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/2/logs", nil)
	next.Header.Set("Authorization", "Bearer secret")
	next.Header.Set("Cookie", "session=abc")
	next.Header.Set("Proxy-Authorization", "Basic cHJveHk6cHJveHk=")

	if err := checkGitHubRedirect(next, []*http.Request{first}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"Authorization":       "Bearer secret",
		"Cookie":              "session=abc",
		"Proxy-Authorization": "Basic cHJveHk6cHJveHk=",
	} {
		if got := next.Header.Get(name); got != want {
			t.Fatalf("%s was changed on same-origin redirect: got %q want %q", name, got, want)
		}
	}
}

func TestCheckGitHubRedirectStripsOnReturnToFirstOrigin(t *testing.T) {
	firstURL := "https://api.github.com/repos/o/r/actions/jobs/1/logs"
	otherURL := "https://pipelines.actions.githubusercontent.com/logs"
	first := httptest.NewRequest(http.MethodGet, firstURL, nil)
	other := httptest.NewRequest(http.MethodGet, otherURL, nil)

	// A -> B: credentials leave the GitHub origin.
	other.Header.Set("Authorization", "Bearer secret")
	other.Header.Set("Cookie", "session=abc")
	if err := checkGitHubRedirect(other, []*http.Request{first}); err != nil {
		t.Fatal(err)
	}

	// B -> A: the target matches the first origin but still differs from the previous hop, so the headers must be
	// dropped again when they are present on the new request.
	back := httptest.NewRequest(http.MethodGet, firstURL, nil)
	back.Header.Set("Authorization", "Bearer secret")
	back.Header.Set("Cookie", "session=abc")
	back.Header.Set("Proxy-Authorization", "Basic cHJveHk6cHJveHk=")
	if err := checkGitHubRedirect(back, []*http.Request{first, other}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		if got := back.Header.Get(name); got != "" {
			t.Fatalf("%s survived an A -> B -> A redirect: %q", name, got)
		}
	}
}

func TestCheckGitHubRedirectCanonicalizesOrigin(t *testing.T) {
	tests := []struct {
		name         string
		first        string
		target       string
		wantStripped bool
	}{
		{"trailing dot host is same origin", "https://api.github.com/x", "https://api.github.com./y", false},
		{"explicit https default port is same origin", "https://api.github.com/x", "https://api.github.com:443/y", false},
		{"uppercase host is same origin", "https://api.github.com/x", "https://API.GITHUB.COM/y", false},
		{"http explicit default port is same origin", "http://localhost/x", "http://localhost:80/y", false},
		{"non-default https port is cross origin", "https://api.github.com/x", "https://api.github.com:8443/y", true},
		{"non-default http port is cross origin", "http://localhost/x", "http://localhost:8080/y", true},
		{"different host is cross origin", "https://api.github.com/x", "https://pipelines.actions.githubusercontent.com/y", true},
		{"trailing dot on foreign host is cross origin", "https://api.github.com/x", "https://evil.example./y", true},
		{"http to https upgrade is cross origin", "http://api.github.com/x", "https://api.github.com/y", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			first := httptest.NewRequest(http.MethodGet, tc.first, nil)
			next := httptest.NewRequest(http.MethodGet, tc.target, nil)
			next.Header.Set("Authorization", "Bearer secret")
			next.Header.Set("Cookie", "session=abc")

			if err := checkGitHubRedirect(next, []*http.Request{first}); err != nil {
				t.Fatalf("redirect rejected unexpectedly: %v", err)
			}
			got := next.Header.Get("Authorization")
			if tc.wantStripped && got != "" {
				t.Fatalf("cross-origin headers kept: %q", got)
			}
			if !tc.wantStripped && got != "Bearer secret" {
				t.Fatalf("same-origin headers lost: %q", got)
			}
			if tc.wantStripped && next.Header.Get("Cookie") != "" {
				t.Fatal("Cookie survived a cross-origin redirect")
			}
		})
	}
}

func TestCanonicalHostStripsBracketsAndRootDots(t *testing.T) {
	cases := map[string]string{
		"api.github.com":       "api.github.com",
		"API.GITHUB.COM.":      "api.github.com",
		"  api.github.com..  ": "api.github.com",
		"[api.github.com]":     "api.github.com",
	}
	for input, want := range cases {
		if got := ext.CanonicalHost(input); got != want {
			t.Fatalf("CanonicalHost(%q) = %q, want %q", input, got, want)
		}
	}

	// The shared origin comparison treats an explicit default port as the same
	// origin; bracket stripping is covered by CanonicalHost above.
	explicitPort := httptest.NewRequest(http.MethodGet, "https://api.github.com:443/x", nil).URL
	plain := httptest.NewRequest(http.MethodGet, "https://api.github.com/y", nil).URL
	if !ext.SameOrigin(explicitPort, plain) {
		t.Fatal("host with explicit :443 was not same origin")
	}
}

func TestCheckGitHubRedirectRejectsHeadAcrossOrigin(t *testing.T) {
	first := httptest.NewRequest(http.MethodHead, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	next := httptest.NewRequest(http.MethodHead, "https://pipelines.actions.githubusercontent.com/logs", nil)
	next.Header.Set("Authorization", "Bearer secret")

	if err := checkGitHubRedirect(next, []*http.Request{first}); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("HEAD cross-origin redirect was followed: %v", err)
	}
}

func TestCheckGitHubRedirectAllowsHeadSameOrigin(t *testing.T) {
	first := httptest.NewRequest(http.MethodHead, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	next := httptest.NewRequest(http.MethodHead, "https://api.github.com/repos/o/r/actions/jobs/2/logs", nil)
	next.Header.Set("Authorization", "Bearer secret")

	if err := checkGitHubRedirect(next, []*http.Request{first}); err != nil {
		t.Fatalf("same-origin HEAD redirect was stopped: %v", err)
	}
	if got := next.Header.Get("Authorization"); got != "Bearer secret" {
		t.Fatalf("same-origin HEAD lost authorization: %q", got)
	}
}

func TestCheckGitHubRedirectBlocksDowngradeAfterAnHTTPSHop(t *testing.T) {
	first := httptest.NewRequest(http.MethodGet, "http://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	upgraded := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	next := httptest.NewRequest(http.MethodGet, "http://download.example.com/logs", nil)

	// http -> https -> http must be rejected even though the first hop was plaintext.
	if err := checkGitHubRedirect(next, []*http.Request{first, upgraded}); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("http to https to http downgrade was followed: %v", err)
	}

	// An all-plaintext local chain stays allowed.
	localFirst := httptest.NewRequest(http.MethodGet, "http://localhost/start", nil)
	localNext := httptest.NewRequest(http.MethodGet, "http://localhost/final", nil)
	if err := checkGitHubRedirect(localNext, []*http.Request{localFirst}); err != nil {
		t.Fatalf("plaintext same-origin chain was stopped: %v", err)
	}
}

func TestCheckGitHubRedirectFailsClosedOnNilRequestsOrURLs(t *testing.T) {
	valid := httptest.NewRequest(http.MethodGet, "https://api.github.com/", nil)
	tests := []struct {
		name string
		req  *http.Request
		via  []*http.Request
	}{
		{"nil request", nil, []*http.Request{valid}},
		{"nil request url", &http.Request{Method: http.MethodGet}, []*http.Request{valid}},
		{"nil first url", valid, []*http.Request{{Method: http.MethodGet}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkGitHubRedirect(tc.req, tc.via); !errors.Is(err, http.ErrUseLastResponse) {
				t.Fatalf("malformed redirect chain was followed: %v", err)
			}
		})
	}
}

func TestCheckGitHubRedirectAllowsSignedHTTPSDownload(t *testing.T) {
	first := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	signed := "https://pipelines.actions.githubusercontent.com/abc/logs?" +
		"X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=deadbeef&X-Amz-Expires=3600"
	next := httptest.NewRequest(http.MethodGet, signed, nil)
	next.Header.Set("Authorization", "Bearer secret")

	if err := checkGitHubRedirect(next, []*http.Request{first}); err != nil {
		t.Fatalf("signed HTTPS download redirect was rejected: %v", err)
	}
	if got := next.URL.Query().Get("X-Amz-Signature"); got != "deadbeef" {
		t.Fatalf("signed download query string was altered: signature %q", got)
	}
	if got := next.Header.Get("Authorization"); got != "" {
		t.Fatal("Authorization followed the signed download host")
	}
}

func TestCheckGitHubRedirectFollowsLocalHTTPRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			_, _ = io.WriteString(w, "final-body")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	client := &http.Client{CheckRedirect: checkGitHubRedirect}
	resp, err := client.Get(srv.URL + "/start")
	if err != nil {
		t.Fatalf("local http to http redirect was stopped: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "final-body" {
		t.Fatalf("body = %q, want final-body", body)
	}
}
