package httpauth

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestBrowserLoginOriginDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		origin, forwarded, site, content, reason string
	}{
		{"https://example.com:8443", "", "same-origin", "application/json", ""},
		{"https://example.com:8443", "example.com:8443", "same-origin", "application/json", ""},
		{"https://", "other.example", "same-origin", "application/json", "origin_mismatch"},
		{"https://other.example", "other.example", "same-origin", "application/json", "origin_mismatch"},
		{"https://example.com:8443", "other.example", "cross-site", "application/json", "fetch_site"},
		{"chrome-extension://abcdefghijklmnopabcdefghijklmnop", "other.example", "cross-site", "text/plain", "content_type"},
	} {
		r := httptest.NewRequest(http.MethodPost, "https://example.com:8443/api/v1/auth/browser-login/start", nil)
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("X-Forwarded-Host", tc.forwarded)
		r.Header.Set("Sec-Fetch-Site", tc.site)
		r.Header.Set("Content-Type", tc.content)
		r.Header.Set("Cookie", "private-marker")
		r.Header.Set("Authorization", "Bearer private-marker")
		code, err := BrowserLoginWriteCheck(r, false)
		if tc.reason == "" {
			if err != nil {
				t.Fatalf("same origin: %v", err)
			}
			continue
		}
		if code != "csrf" || BrowserWriteReason(err) != tc.reason {
			t.Fatalf("expected %s, got %s: %v", tc.reason, code, err)
		}
		got := BrowserRefusal(r, BrowserWriteReason(err))
		if strings.Contains(got, "origin=absent") || !strings.Contains(got, "forwarded_host=different") || strings.Contains(got, "example") || strings.Contains(got, "private-marker") {
			t.Fatalf("unexpected refusal: %q", got)
		}
	}
}

func TestBrowserLoginInvalidOrigins(t *testing.T) {
	for _, bad := range []string{
		"chrome-extension://",
		"chrome-extension://abc/path",
		"chrome-extension://user@abc",
		"chrome-extension://abc?x=1",
		"chrome-extension://abc#frag",
		"chrome-extension://abc def",
		"https://untrusted.example",
		"null",
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/browser-login/start", nil)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", bad)
		if code, err := BrowserLoginWriteCheck(r, false); err == nil || code != "csrf" {
			t.Fatalf("bad origin %q accepted", bad)
		}
	}
}

func TestWriteCheckRejectsMultiHeaderAndSchemeBypass(t *testing.T) {
	t.Run("multiple_origin_headers_with_empty_or_matching_first", func(t *testing.T) {
		for _, origins := range [][]string{
			{"", "https://evil.example"},
			{"https://hub.example.com:8443", "https://evil.example"},
		} {
			r := httptest.NewRequest(http.MethodPost, "https://hub.example.com:8443/api/v1/admin/login", nil)
			r.Header.Set("Content-Type", "application/json")
			r.Header["Origin"] = origins
			if code, err := WriteCheck(r, false); err == nil || code != "csrf" {
				t.Fatalf("Origin=%v accepted (code=%q err=%v)", origins, code, err)
			}
		}
	})

	t.Run("extension_origin_with_second_origin_header_rejected", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "https://hub.example.com:8443/api/v1/auth/browser-login/start", nil)
		r.Header.Set("Content-Type", "application/json")
		r.Header["Origin"] = []string{"chrome-extension://abcdefghijklmnopabcdefghijklmnop", "https://evil.example"}
		if code, err := BrowserLoginWriteCheck(r, false); err == nil || code != "csrf" {
			t.Fatalf("multi-Origin extension request accepted (code=%q err=%v)", code, err)
		}
	})

	t.Run("multiple_sec_fetch_site_headers_with_cross_site", func(t *testing.T) {
		for _, sites := range [][]string{
			{"", "cross-site"},
			{"same-origin", "cross-site"},
		} {
			r := httptest.NewRequest(http.MethodPost, "https://hub.example.com:8443/api/v1/admin/login", nil)
			r.Header.Set("Content-Type", "application/json")
			r.Header["Sec-Fetch-Site"] = sites
			if code, err := WriteCheck(r, false); err == nil || code != "csrf" || BrowserWriteReason(err) != "fetch_site" {
				t.Fatalf("Sec-Fetch-Site=%v got code=%q err=%v", sites, code, err)
			}
		}
	})

	t.Run("cross_scheme_and_non_http_origins_rejected", func(t *testing.T) {
		for _, origin := range []string{
			"http://hub.example.com:8443",
			"javascript://hub.example.com:8443",
			"ftp://hub.example.com:8443",
			"hub.example.com:8443",
		} {
			r := httptest.NewRequest(http.MethodPost, "https://hub.example.com:8443/api/v1/admin/login", nil)
			r.TLS = &tls.ConnectionState{}
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", origin)
			if code, err := WriteCheck(r, false); err == nil || code != "csrf" || BrowserWriteReason(err) != "origin_mismatch" {
				t.Fatalf("TLS request with Origin=%q got code=%q err=%v", origin, code, err)
			}
		}
	})

	t.Run("malformed_content_type_prefix_and_duplicate_headers_rejected", func(t *testing.T) {
		for _, cts := range [][]string{
			{"application/json-evil"},
			{"application/jsonx"},
			{"application/json", "text/plain"},
		} {
			r := httptest.NewRequest(http.MethodPost, "https://hub.example.com:8443/api/v1/admin/login", nil)
			r.Header["Content-Type"] = cts
			if code, err := WriteCheck(r, false); err == nil || code != "csrf" || BrowserWriteReason(err) != "content_type" {
				t.Fatalf("Content-Type=%v got code=%q err=%v", cts, code, err)
			}
		}
	})
}

func TestWriteCheckOriginAndHeaderInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		host := rapid.SampledFrom([]string{"hub.example.com", "hub.example.com:8443", "localhost:18660"}).Draw(t, "host")
		useTLS := rapid.Bool().Draw(t, "useTLS")
		reqURL := "http://" + host + "/api/v1/admin/login"
		if useTLS {
			reqURL = "https://" + host + "/api/v1/admin/login"
		}

		// Valid same-origin request must succeed.
		scheme := rapid.SampledFrom([]string{"http", "https"}).Draw(t, "originScheme")
		r := httptest.NewRequest(http.MethodPost, reqURL, nil)
		if !useTLS {
			r.TLS = nil
		}
		ct := rapid.SampledFrom([]string{"application/json", "application/json; charset=utf-8"}).Draw(t, "ct")
		r.Header.Set("Content-Type", ct)
		r.Header.Set("Origin", scheme+"://"+host)
		r.Header.Set("Sec-Fetch-Site", rapid.SampledFrom([]string{"", "same-origin", "none"}).Draw(t, "site"))
		_, err := WriteCheck(r, false)
		wantOK := !useTLS || scheme == "https"
		if (err == nil) != wantOK {
			t.Fatalf("WriteCheck(tls=%v, origin=%s://%s) err=%v, wantOK=%v", useTLS, scheme, host, err, wantOK)
		}

		// Appending a second Origin header must always be rejected.
		r2 := httptest.NewRequest(http.MethodPost, reqURL, nil)
		if !useTLS {
			r2.TLS = nil
		}
		r2.Header.Set("Content-Type", ct)
		secondOrigin := rapid.SampledFrom([]string{"https://evil.example", "https://" + host, ""}).Draw(t, "secondOrigin")
		r2.Header["Origin"] = []string{"https://" + host, secondOrigin}
		if code, err := WriteCheck(r2, false); err == nil || code != "csrf" {
			t.Fatalf("duplicate Origin=%v accepted", r2.Header["Origin"])
		}

		// Any non-http(s) scheme in Origin must always be rejected by WriteCheck.
		badScheme := rapid.SampledFrom([]string{"ftp", "javascript", "file", "data", "chrome-extension"}).Draw(t, "badScheme")
		r3 := httptest.NewRequest(http.MethodPost, reqURL, nil)
		if !useTLS {
			r3.TLS = nil
		}
		r3.Header.Set("Content-Type", ct)
		r3.Header.Set("Origin", badScheme+"://"+host)
		if code, err := WriteCheck(r3, false); err == nil || code != "csrf" {
			t.Fatalf("non-http(s) Origin=%q accepted", r3.Header.Get("Origin"))
		}
	})
}
