package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type closeCountRT struct {
	closes atomic.Int32
}

func (rt *closeCountRT) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unused")
}

func (rt *closeCountRT) CloseIdleConnections() {
	rt.closes.Add(1)
}

func TestRedactSecretsAtPasswordQuotedAuthAndAmbientProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss%40word@proxy.corp:8080")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")

	token := "mm_tok/with+special=chars"
	raw := strings.Join([]string{
		"dial https://alice:p@ssword123@proxy.corp:8080/api/v4",
		"proxy failed user=envuser",
		"decoded=p ss@word",
		"query=" + url.QueryEscape("p ss@word"),
		"path=" + url.PathEscape("p ss@word"),
		"raw=p%20ss%40word",
		`Basic "YWxpY2U6cEBz cw=="`,
		`Bearer "quoted tok val"`,
		`Authorization: "raw-quoted-token"`,
		`Proxy-Authorization: Basic "cHJveHk6c2VjcmV0"`,
		`X-API-Key: "header-secret-val"`,
		"tokquery=" + url.QueryEscape(token),
		"tokpath=" + url.PathEscape(token),
	}, "; ")

	got := redactSecrets(raw, token)
	for _, leaked := range []string{
		"alice",
		"ssword123",
		"envuser",
		"p ss@word",
		"p+ss%40word",
		"p%20ss@word",
		"p%20ss%40word",
		"YWxpY2U6cEBz",
		"cw==",
		"quoted tok val",
		"raw-quoted-token",
		"cHJveHk6c2VjcmV0",
		"header-secret-val",
		token,
		url.QueryEscape(token),
		url.PathEscape(token),
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("secret fragment %q leaked in %q", leaked, got)
		}
	}
	if !strings.Contains(got, "https://[REDACTED]@proxy.corp:8080/api/v4") {
		t.Fatalf("expected redacted authority with host preserved, got %q", got)
	}
}

func TestCustomHTTPClientBlocksRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `[]`)
	}))
	t.Cleanup(target.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/v4/users/me/teams", http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	c := newClient(origin.URL, testToken)
	// Plain http.Client without CheckRedirect must still have redirects refused.
	c.http = &http.Client{Timeout: 5 * time.Second}
	_, err := c.teams(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("want HTTP 302 refusal, got %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target contacted %d times", targetHits.Load())
	}
}

func TestInitClosesPreviousClientIdleConnections(t *testing.T) {
	f := newFakeMattermost(t)
	a := newApp()

	old := newClient(f.srv.URL, "old-token")
	rt := &closeCountRT{}
	old.http = &http.Client{Transport: rt}
	a.mu.Lock()
	a.client = old
	a.mu.Unlock()

	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f.srv.URL)),
		Secrets: map[string]string{"api_token": testToken},
	}}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatalf("re-init: %v", err)
	}
	if got := rt.closes.Load(); got != 1 {
		t.Fatalf("old client CloseIdleConnections calls = %d, want 1", got)
	}

	// Clearing credentials must also close the replaced client's idle connections.
	rt2 := &closeCountRT{}
	a.mu.Lock()
	a.client.http = &http.Client{Transport: rt2}
	a.mu.Unlock()

	clearIn := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{}`),
		Secrets: map[string]string{},
	}}
	if _, err := a.init(context.Background(), clearIn, nil); err != nil {
		t.Fatalf("clear init: %v", err)
	}
	if got := rt2.closes.Load(); got != 1 {
		t.Fatalf("cleared client CloseIdleConnections calls = %d, want 1", got)
	}
}

func TestMattermostRedactionAndClientCleanupRapidProperty(t *testing.T) {
	var (
		totalAtPasswords int
		totalQuotedAuth  int
		totalRotations   int
		totalClears      int
	)

	rapid.Check(t, func(rt *rapid.T) {
		// 1. URL passwords containing '@' must never leak prefix or suffix.
		user := rapid.StringMatching(`[a-z]{4,8}`).Draw(rt, "user")
		p1 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p1")
		p2 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p2")
		urlMsg := fmt.Sprintf("dial https://%s:%s@%s@proxy.example.com:8080/api/v4?q=ok@keep", user, p1, p2)
		gotURL := redactSecrets(urlMsg, "")
		if strings.Contains(gotURL, user) || strings.Contains(gotURL, p1) || strings.Contains(gotURL, p2) {
			rt.Fatalf("userinfo leaked in %q", gotURL)
		}
		if !strings.Contains(gotURL, "proxy.example.com:8080/api/v4?q=ok@keep") {
			rt.Fatalf("host/query damaged in %q", gotURL)
		}
		totalAtPasswords++

		// 2. Quoted auth values and headers with multi-byte prefix must never leak.
		secret := rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "secret")
		hdrMsg := fmt.Sprintf("\u0130 Authorization: Basic \"%s %s\" Bearer \"%s %s\" X-API-Key: \"%s\"", secret, secret, secret, secret, secret)
		gotHdr := redactSecrets(hdrMsg, "")
		if strings.Contains(gotHdr, secret) {
			rt.Fatalf("quoted auth secret %q leaked in %q", secret, gotHdr)
		}
		totalQuotedAuth++

		// 3. Re-init rotation and clearing must close every replaced client's idle connections.
		a := newApp()
		var transports []*closeCountRT
		steps := rapid.IntRange(4, 10).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			tr := &closeCountRT{}
			a.mu.Lock()
			if a.client != nil {
				a.client.http = &http.Client{Transport: tr}
				transports = append(transports, tr)
			}
			a.mu.Unlock()

			if rapid.Bool().Draw(rt, "rotateOrClear") {
				in := &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{"instance_url":"https://mm.example.com"}`),
					Secrets: map[string]string{"api_token": fmt.Sprintf("tok-%d", step)},
				}}
				if _, err := a.init(context.Background(), in, nil); err != nil {
					rt.Fatalf("init rotate: %v", err)
				}
				totalRotations++
			} else {
				in := &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{}`),
					Secrets: map[string]string{},
				}}
				if _, err := a.init(context.Background(), in, nil); err != nil {
					rt.Fatalf("init clear: %v", err)
				}
				totalClears++
			}
		}
		for i, tr := range transports {
			if got := tr.closes.Load(); got != 1 {
				rt.Fatalf("replaced transport #%d closes=%d want 1", i, got)
			}
		}
	})

	if totalAtPasswords == 0 || totalQuotedAuth == 0 || totalRotations == 0 || totalClears == 0 {
		t.Fatalf("anti-vacuity failed: atPasswords=%d quotedAuth=%d rotations=%d clears=%d",
			totalAtPasswords, totalQuotedAuth, totalRotations, totalClears)
	}
}
