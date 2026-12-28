package iphone

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

func TestStartInstallRejectsMalformedAndHostlessURLs(t *testing.T) {
	_, src := releaseBuild(t, "persona-iphone-bridge 9.9.9 (wire 1)")
	m := New(filepath.Join(t.TempDir(), "iphone"))
	t.Cleanup(m.Close)

	badURLs := []string{
		"",
		"   ",
		"https://",
		"http://",
		"https:///bridge.gz",
		"http:///bridge.gz",
		"https://user@/bridge.gz",
		"https://:8080/bridge.gz",
		"https://example.com\n/bridge.gz",
		"ftp://example.com/bridge.gz",
		"file:///etc/passwd",
		"javascript:alert(1)",
	}
	for _, u := range badURLs {
		bad := src
		bad.URLs = []string{u}
		if err := m.StartInstall(bad); Code(err) != "bad_request" {
			t.Fatalf("StartInstall(%q) = %v, want bad_request", u, err)
		}
	}
}

func TestInstallRefusesHTTPSDowngradeRedirect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the build is a shell script")
	}
	good, src := releaseBuild(t, "persona-iphone-bridge 9.9.9 (wire 1)")

	var httpHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		_, _ = w.Write(good)
	}))
	defer plain.Close()

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/bridge.gz", http.StatusFound)
	}))
	defer tlsSrv.Close()

	savedClient := installClient
	cloned := *installClient
	cloned.Transport = tlsSrv.Client().Transport
	installClient = &cloned
	t.Cleanup(func() { installClient = savedClient })

	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv(BridgeEnv, "")
	t.Setenv("PATH", t.TempDir())
	m := New(filepath.Join(home, "iphone"))
	t.Cleanup(m.Close)
	m.logf = t.Logf

	src.URLs = []string{tlsSrv.URL + "/release.gz"}
	if err := m.StartInstall(src); err != nil {
		t.Fatalf("StartInstall: %v", err)
	}
	j := waitJob(t, m)
	if j.State != JobFailed || j.Code != CodeDownloadFailed {
		t.Fatalf("job = %+v, want failed download_failed on https->http downgrade", j)
	}
	if httpHits.Load() != 0 {
		t.Fatalf("downgraded plain HTTP server received %d requests, want 0", httpHits.Load())
	}
}

func TestInstallDownloadDisablesTransparentGzipDecompression(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the build is a shell script")
	}
	good, src := releaseBuild(t, "persona-iphone-bridge 9.9.9 (wire 1)")

	var gotAcceptEncoding atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAcceptEncoding.Store(r.Header.Get("Accept-Encoding"))
		// Mirrors/CDNs serving .gz archives often attach Content-Encoding: gzip.
		// Without Accept-Encoding: identity, Go's http.Transport unpacks the body
		// transparently, breaking both size and SHA256 verification.
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(good)
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv(BridgeEnv, "")
	t.Setenv("PATH", t.TempDir())
	m := New(filepath.Join(home, "iphone"))
	t.Cleanup(m.Close)
	m.logf = t.Logf

	// Also verify uppercase HTTP scheme is accepted after URL normalization.
	src.URLs = []string{strings.Replace(srv.URL, "http://", "HTTP://", 1) + "/bridge.gz"}
	if err := m.StartInstall(src); err != nil {
		t.Fatalf("StartInstall: %v", err)
	}
	j := waitJob(t, m)
	if j.State != JobDone {
		t.Fatalf("job = %+v, want done when mirror sends Content-Encoding: gzip", j)
	}
	if got, _ := gotAcceptEncoding.Load().(string); got != "identity" {
		t.Fatalf("Accept-Encoding = %q, want %q", got, "identity")
	}
}

func TestRapidInstallRedirectPolicyInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		if installClient.CheckRedirect == nil {
			rt.Fatalf("installClient.CheckRedirect is nil")
		}
		hops := rapid.IntRange(1, 12).Draw(rt, "hops")
		via := make([]*http.Request, 0, hops)
		sawHTTPS := false
		for i := 0; i < hops; i++ {
			scheme := rapid.SampledFrom([]string{"http", "https", "HTTP", "HTTPS"}).Draw(rt, "prev_scheme")
			if strings.EqualFold(scheme, "https") {
				sawHTTPS = true
			}
			u := &url.URL{Scheme: scheme, Host: "releases.example.com", Path: "/hop"}
			via = append(via, &http.Request{URL: u})
		}

		nextScheme := rapid.SampledFrom([]string{"http", "https", "HTTP", "HTTPS", "ftp", "file", ""}).Draw(rt, "next_scheme")
		nextHost := rapid.SampledFrom([]string{"cdn.example.com", "127.0.0.1:8080", ":8080", ""}).Draw(rt, "next_host")
		req := &http.Request{URL: &url.URL{Scheme: nextScheme, Host: nextHost, Path: "/bridge.gz"}}

		err := installClient.CheckRedirect(req, via)
		wantReject := len(via) >= 10 ||
			(!strings.EqualFold(nextScheme, "http") && !strings.EqualFold(nextScheme, "https")) ||
			nextHost == "" || nextHost == ":8080" ||
			(sawHTTPS && !strings.EqualFold(nextScheme, "https"))

		if wantReject && err == nil {
			rt.Fatalf("expected reject for hops=%d sawHTTPS=%v next=%s://%s, got nil", len(via), sawHTTPS, nextScheme, nextHost)
		}
		if !wantReject && err != nil {
			rt.Fatalf("expected allow for hops=%d sawHTTPS=%v next=%s://%s, got %v", len(via), sawHTTPS, nextScheme, nextHost, err)
		}
	})
}
