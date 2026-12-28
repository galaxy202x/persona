package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

type errRoundTripper struct {
	fn func(*http.Request) (*http.Response, error)
}

func (e errRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return e.fn(r)
}

func TestWeatherTransportErrorRedactsProxyAndAuthSecrets(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://envuser:envP@ssSecret99@proxy.corp:8080")

	cases := []struct {
		name   string
		errMsg string
		secret string
	}{
		{
			name:   "proxy url with at-sign password",
			errMsg: `proxyconnect tcp: dial tcp http://alice:foo@barSecret@proxy.corp:8080: connection refused`,
			secret: "barSecret",
		},
		{
			name:   "socks5 url credentials",
			errMsg: `socks5://bob:topSecret77@proxy.corp:1080: no route to host`,
			secret: "topSecret77",
		},
		{
			name:   "ambient env proxy password echoed",
			errMsg: `proxy auth rejected for envP@ssSecret99`,
			secret: "envP@ssSecret99",
		},
		{
			name:   "proxy-authorization basic header",
			errMsg: `upstream rejected Proxy-Authorization: Basic dXNlcjpwYXNzMTIz`,
			secret: "dXNlcjpwYXNzMTIz",
		},
		{
			name:   "authorization bearer header",
			errMsg: `upstream rejected Authorization: Bearer tok_weather_secret_9`,
			secret: "tok_weather_secret_9",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var logs []string
			a := newApp()
			a.logf = func(format string, args ...any) {
				mu.Lock()
				logs = append(logs, fmt.Sprintf(format, args...))
				mu.Unlock()
			}
			a.client.http = &http.Client{
				Transport: errRoundTripper{fn: func(*http.Request) (*http.Response, error) {
					return nil, errors.New(tc.errMsg)
				}},
			}

			_, err := a.read(context.Background(), a.client.forecast, "/v1/forecast?x=1", 0)
			if err == nil {
				t.Fatal("expected read error")
			}
			if strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("read error leaked %q -> %q", tc.secret, err.Error())
			}
			st := a.status()
			if strings.Contains(st.Error, tc.secret) {
				t.Fatalf("status.Error leaked %q -> %q", tc.secret, st.Error)
			}
			mu.Lock()
			joinedLogs := strings.Join(logs, "\n")
			mu.Unlock()
			if strings.Contains(joinedLogs, tc.secret) {
				t.Fatalf("log output leaked %q -> %q", tc.secret, joinedLogs)
			}
		})
	}
}

func TestWeatherCanceledTransportDoesNotPoisonStatus(t *testing.T) {
	a := newApp()
	a.logf = func(string, ...any) {}
	ctx, cancel := context.WithCancel(context.Background())
	a.client.http = &http.Client{
		Transport: errRoundTripper{fn: func(*http.Request) (*http.Response, error) {
			cancel()
			return nil, errors.New("use of closed network connection")
		}},
	}

	_, err := a.read(ctx, a.client.forecast, "/v1/forecast?x=1", 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled transport err = %v, want context.Canceled", err)
	}
	if st := a.status(); st.State != "ok" {
		t.Fatalf("canceled transport flipped status to %+v, want ok", st)
	}
}

func TestWeatherErrorRedactionProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https", "socks5", "socks5h"}).Draw(rt, "scheme")
		user := rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, "user")
		p1 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p1")
		p2 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p2")
		tok := rapid.StringMatching(`[A-Za-z0-9_]{8,16}`).Draw(rt, "tok")
		host := "proxy.example:8080"

		raw := fmt.Sprintf("dial %s://%s:%s@%s@%s failed; Proxy-Authorization: Basic %s", scheme, user, p1, p2, host, tok)
		got := requestError(errors.New(raw)).Error()
		for _, secret := range []string{p1, p2, tok} {
			if strings.Contains(got, secret) {
				rt.Fatalf("requestError leaked %q from %q -> %q", secret, raw, got)
			}
		}
		if !strings.Contains(got, host) {
			rt.Fatalf("requestError stripped host %q -> %q", host, got)
		}
	})
}
