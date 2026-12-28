package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestAPIRedactsProxyUserinfoEnvAndAuthHeaders(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss88@proxy.internal:8080")

	proxyURL, err := parseProxy("http://TokenOnlyUser99@proxy.internal:8080")
	if err != nil {
		t.Fatalf("parseProxy token-only: %v", err)
	}
	netCfg := network{proxy: proxyURL}
	hc := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, &url.Error{
				Op:  "Get",
				URL: r.URL.String(),
				Err: errors.New(`proxyconnect tcp: http://alice:p@ssword42@proxy.internal:8080 TokenOnlyUser99 envuser p%20ss88 Proxy-Authorization: Basic "YWxpY2U6cEBzcw==" Basic "cXVvdGVkU2VjcmV0" Authorization: Bot "MTIz.abc.xyz" Bearer 'singleQuotedTok'`),
			}
		}),
	}

	a := newAPI("https://discord.example/api/v10", "bot-secret-tok", "0.1.2", hc, netCfg.proxySecrets()...)
	var out any
	_, err = a.get(context.Background(), "/applications/@me", nil, &out)
	if err == nil {
		t.Fatal("get succeeded, want transport error")
	}
	msg := err.Error()
	for _, secret := range []string{
		"alice", "p@ssword42", "ssword42", "TokenOnlyUser99",
		"envuser", "p%20ss88", "p ss88",
		"YWxpY2U6cEBzcw==", "cXVvdGVkU2VjcmV0", "MTIz.abc.xyz", "singleQuotedTok", "bot-secret-tok",
	} {
		if strings.Contains(msg, secret) {
			t.Errorf("api.get error leaked %q in %q", secret, msg)
		}
	}
}

func TestParseProxyRejectsControlCharsBackslashesAndInvalidUTF8(t *testing.T) {
	for _, bad := range []string{
		"http://user:pass\r\n@proxy.local:8080",
		"http://proxy.local:8080\\evil",
		"http://proxy.local:8080\x00",
		"http://user:\xff@proxy.local:8080",
	} {
		if u, err := parseProxy(bad); err == nil {
			t.Errorf("parseProxy(%q) succeeded with %v, want error", bad, u)
		}
	}
}

func TestNilContextAndLogoutPreChecksPreserveSession(t *testing.T) {
	f := newFakeDiscord(t)
	g := f.addGuild("Example Server")
	f.addChannel(g, "general", chText)
	r := start(t, f)
	r.signIn()

	// api.get with nil context must not panic.
	if _, err := r.c.session().api.inAnyGuild(nil); err != nil {
		t.Fatalf("inAnyGuild(nil ctx): %v", err)
	}

	// loginStep with nil context (initial step prompt) must not panic.
	if pr, err := r.c.loginStep(nil, wire.ConnectorLoginParams{}); err != nil || pr.Step != "token" {
		t.Fatalf("loginStep(nil) = (%+v, %v)", pr, err)
	}

	// logout with an already-canceled context must fail WITHOUT tearing down the active session.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.c.logout(canceledCtx, wire.ConnectorParams{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("logout(canceled) err = %v, want context.Canceled", err)
	}
	if r.c.session() == nil {
		t.Fatal("logout(canceled) tore down active session before checking ctx.Err()")
	}

	// logout when connector is uninitialized (hub == nil) must not mutate state.
	uninit := newConn(endpoints{API: "https://discord.example/api/v10", Web: "https://discord.example"}, func(string, ...any) {})
	if _, err := uninit.logout(context.Background(), wire.ConnectorParams{}); err == nil {
		t.Fatal("logout on uninitialized conn succeeded, want error")
	}
	uninit.mu.Lock()
	loaded := uninit.loaded
	gen := uninit.gen
	uninit.mu.Unlock()
	if loaded || gen != 0 {
		t.Fatalf("logout on uninitialized conn mutated state: loaded=%v gen=%d", loaded, gen)
	}
}

func TestRapidAPIRedactEliminatesAllEmbeddedCredentials(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https", "socks5", "socks5h"}).Draw(rt, "scheme")
		user := rapid.StringMatching(`[A-Za-z][A-Za-z0-9]{5,12}`).Draw(rt, "user")
		pass := rapid.StringMatching(`[A-Za-z0-9@]{8,16}`).Draw(rt, "pass")
		token := rapid.StringMatching(`[A-Za-z0-9._-]{12,24}`).Draw(rt, "token")
		hdrVal := rapid.StringMatching(`[A-Za-z0-9._=-]{10,20}`).Draw(rt, "hdrVal")
		quotedVal := rapid.StringMatching(`[A-Za-z0-9._=-]{10,20}`).Draw(rt, "quotedVal")
		quote := rapid.SampledFrom([]string{`"`, `'`}).Draw(rt, "quote")

		a := newAPI("https://discord.example/api/v10", token, "0.1.2", &http.Client{})
		raw := "Get failed via " + scheme + "://" + user + ":" + pass + "@proxy.internal:8080" +
			" Authorization: Bot " + token +
			" Proxy-Authorization: Basic " + quote + quotedVal + quote +
			" Basic " + quote + hdrVal + quote
		scrubbed := a.redact(raw)
		for _, secret := range []string{user, pass, token, hdrVal, quotedVal} {
			if strings.Contains(scrubbed, secret) {
				rt.Fatalf("api.redact leaked %q in %q", secret, scrubbed)
			}
		}
	})
}

func TestRapidParseProxyNeverEchoesCredentialsAndRejectsUnsafeInputs(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		user := rapid.StringMatching(`[A-Za-z][A-Za-z0-9]{5,12}`).Draw(rt, "user")
		pass := rapid.StringMatching(`[A-Za-z0-9]{8,16}`).Draw(rt, "pass")
		kind := rapid.IntRange(0, 4).Draw(rt, "kind")
		var raw string
		switch kind {
		case 0: // control char inside userinfo
			raw = "http://" + user + ":" + pass + "\r\n@proxy.local:8080"
		case 1: // backslash
			raw = "http://" + user + ":" + pass + "@proxy.local:8080\\path"
		case 2: // disallowed scheme
			raw = "ftp://" + user + ":" + pass + "@proxy.local:8080"
		case 3: // out-of-range port
			port := rapid.SampledFrom([]string{"0", "65536", "99999", ""}).Draw(rt, "port")
			raw = "http://" + user + ":" + pass + "@proxy.local:" + port
		case 4: // query or path
			raw = "http://" + user + ":" + pass + "@proxy.local:8080/api?k=v"
		}
		if u, err := parseProxy(raw); err == nil {
			rt.Fatalf("parseProxy(%q) unexpectedly succeeded with %v", raw, u)
		} else {
			msg := err.Error()
			if strings.Contains(msg, user) || strings.Contains(msg, pass) {
				rt.Fatalf("parseProxy error %q leaked credentials from %q", msg, raw)
			}
		}
	})
}
