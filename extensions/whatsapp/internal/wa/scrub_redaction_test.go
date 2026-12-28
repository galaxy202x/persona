package wa

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestScrubErrorTextRedactsAtPasswordAndProxyAuth(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		secret string
	}{
		{
			name:   "proxy password containing at sign",
			input:  `proxyconnect tcp: dial tcp: socks5://alice:s3cr@tP@ss99@proxy.example:1080/connect failed`,
			secret: "tP@ss99",
		},
		{
			name:   "proxy password tail after first at sign",
			input:  `Get https://example.com: proxyconnect http://bob:foo@barSecret@corp.proxy:8080`,
			secret: "barSecret",
		},
		{
			name:   "proxy-authorization basic header",
			input:  `Proxy-Authorization: Basic dXNlcjpzZWNyZXRwYXNz`,
			secret: "dXNlcjpzZWNyZXRwYXNz",
		},
		{
			name:   "authorization basic header",
			input:  `Authorization: Basic c2VjcmV0dG9rZW4xMjM=`,
			secret: "c2VjcmV0dG9rZW4xMjM=",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scrubErrorText(tc.input)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("scrubErrorText(%q) leaked %q -> %q", tc.input, tc.secret, got)
			}
		})
	}
}

func TestScrubErrorTextURLPasswordProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https", "socks5", "socks5h"}).Draw(rt, "scheme")
		user := rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, "user")
		p1 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p1")
		p2 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p2")
		secret := p1 + "@" + p2
		host := "proxy.example:1080"
		msg := "dial " + scheme + "://" + user + ":" + secret + "@" + host + "/path failed"
		got := scrubErrorText(msg)
		if strings.Contains(got, p1) || strings.Contains(got, p2) || strings.Contains(got, secret) {
			rt.Fatalf("scrubErrorText leaked password components from %q -> %q", msg, got)
		}
		if !strings.Contains(got, host) {
			rt.Fatalf("scrubErrorText stripped host %q -> %q", msg, got)
		}
	})
}
