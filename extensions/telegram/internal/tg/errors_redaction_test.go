package telegram

import (
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestSanitizeErrorLineRedactsAtPasswordAndAuthHeaders(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		secret string
	}{
		{
			name:   "proxy password with at sign",
			input:  `dial tcp: http://alice:foo@barSecret@proxy.example:8080/connect failed`,
			secret: "barSecret",
		},
		{
			name:   "socks5 password with multiple at signs",
			input:  `socks5://u:a@b@cSecret@proxy.example:1080 refused`,
			secret: "cSecret",
		},
		{
			name:   "proxy-authorization basic header",
			input:  `proxy rejected Proxy-Authorization: Basic dXNlcjpzZWNyZXQ=`,
			secret: "dXNlcjpzZWNyZXQ=",
		},
		{
			name:   "authorization bearer header",
			input:  `Authorization: Bearer tok_live_9876543210`,
			secret: "tok_live_9876543210",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := explain(errors.New(tc.input))
			if strings.Contains(got, tc.secret) {
				t.Fatalf("explain(%q) leaked %q -> %q", tc.input, tc.secret, got)
			}
		})
	}
}

func TestSanitizeErrorLineURLPasswordProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https", "socks5", "socks5h"}).Draw(rt, "scheme")
		user := rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, "user")
		p1 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p1")
		p2 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p2")
		host := "proxy.example:8080"
		msg := "proxy " + scheme + "://" + user + ":" + p1 + "@" + p2 + "@" + host + "/tunnel failed"
		got := sanitizeErrorLine(msg)
		if strings.Contains(got, p1) || strings.Contains(got, p2) {
			rt.Fatalf("sanitizeErrorLine leaked password components from %q -> %q", msg, got)
		}
		if !strings.Contains(got, host) {
			rt.Fatalf("sanitizeErrorLine dropped host %q -> %q", msg, got)
		}
	})
}
