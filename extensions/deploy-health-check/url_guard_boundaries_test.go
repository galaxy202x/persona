package main

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type endpointGuardCase struct {
	name    string
	rawURL  string
	wantErr string
}

func TestEndpointURLGuardBoundaries(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"

	priv10 := netip.AddrFrom4([4]byte{10, 0, 1, 50}).String()
	priv10Zero := netip.AddrFrom4([4]byte{10, 0, 0, 1}).String()
	priv172Low := netip.AddrFrom4([4]byte{172, 16, 0, 1}).String()
	priv172High := netip.AddrFrom4([4]byte{172, 31, 255, 254}).String()
	priv192 := netip.AddrFrom4([4]byte{192, 168, 1, 1}).String()

	host63 := strings.Repeat("a", 63)
	host253 := host63 + "." + host63 + "." + host63 + "." + strings.Repeat("a", 61)
	host254 := host63 + "." + host63 + "." + host63 + "." + strings.Repeat("a", 62)
	baseURL := "https://api.acme.test/"
	maxExact := baseURL + strings.Repeat("a", maxURLBytes-len(baseURL))

	allowed := []endpointGuardCase{
		{name: "port minimum", rawURL: "https://api.acme.test:1/health"},
		{name: "port maximum", rawURL: "https://api.acme.test:65535/health"},
		{name: "ipv6 port minimum", rawURL: "https://[2001:db8::1]:1/health"},
		{name: "ipv6 port maximum", rawURL: "https://[2001:db8::1]:65535/health"},
		{name: "label 63 bytes", rawURL: "https://" + host63 + ".acme.test/health"},
		{name: "host 253 bytes", rawURL: "https://" + host253 + "/health"},
		{name: "internal hyphen label", rawURL: "https://api-a.acme.test/health"},
		{name: "trailing root dot", rawURL: "https://api.acme.test./health"},
		{name: "uppercase host", rawURL: "https://API.ACME.TEST/health"},
		{name: "localhost trailing dot https", rawURL: "https://localhost./health"},
		{name: "ipv6 public literal", rawURL: "https://[2001:db8::1]/health"},
		{name: "ipv6 public literal port", rawURL: "https://[2001:db8::1]:8443/health"},
		{name: "private lan 10", rawURL: "https://" + priv10 + "/health"},
		{name: "private lan 172 low", rawURL: "https://" + priv172Low + "/health"},
		{name: "private lan 172 high", rawURL: "https://" + priv172High + "/health"},
		{name: "private lan 192", rawURL: "https://" + priv192 + "/health"},
		{name: "cgnat low", rawURL: "https://100.64.0.1/health"},
		{name: "cgnat high", rawURL: "https://100.127.255.254/health"},
		{name: "ula fc", rawURL: "https://[fc00::1]/health"},
		{name: "ula fd", rawURL: "https://[fd12:3456:789a::1]/health"},
		{name: "ula fd00 non metadata", rawURL: "https://[fd00::1]/health"},
		{name: "documentation ipv4", rawURL: "https://198.51.100.10/health"},
		{name: "documentation ipv6", rawURL: "https://[2001:db8::42]/health"},
		{name: "ipv4 mapped private", rawURL: "https://[::ffff:" + priv10 + "]/health"},
		{name: "ipv4 mapped private 192", rawURL: "https://[::ffff:" + priv192 + "]/health"},
		{name: "ipv4 mapped cgnat", rawURL: "https://[::ffff:100.64.0.1]/health"},
		{name: "ipv4 mapped documentation", rawURL: "https://[::ffff:198.51.100.10]/health"},
		{name: "ipv4 mapped hex documentation", rawURL: "https://[::ffff:c633:640a]/health"},
		{name: "nat64 public", rawURL: "https://[64:ff9b::c633:640a]/health"},
		{name: "6to4 public", rawURL: "https://[2002:c633:640a::]/health"},
		{name: "teredo public", rawURL: "https://[2001:0:4136:e378:8000:63bf:3fff:fdd2]/health"},
		{name: "ipv4 compatible public", rawURL: "https://[::c633:640a]/health"},
		{name: "ipv4 translated public", rawURL: "https://[::ffff:0:c633:640a]/health"},
		{name: "https loopback v4", rawURL: "https://127.0.0.1/health"},
		{name: "https loopback v6", rawURL: "https://[::1]/health"},
		{name: "https loopback v6 expanded", rawURL: "https://[0:0:0:0:0:0:0:1]/health"},
		{name: "http loopback v4", rawURL: "http://127.0.0.1/health"},
		{name: "http loopback v4 port", rawURL: "http://127.0.0.1:8080/health"},
		{name: "http loopback v6", rawURL: "http://[::1]/health"},
		{name: "http loopback v6 port", rawURL: "http://[::1]:8080/health"},
		{name: "http localhost", rawURL: "http://localhost/health"},
		{name: "http localhost port", rawURL: "http://localhost:8080/health"},
		{name: "http localhost uppercase", rawURL: "http://LOCALHOST:8080/health"},
		{name: "http localhost trailing dot", rawURL: "http://localhost.:8080/health"},
		{name: "http uppercase scheme loopback", rawURL: "HTTP://127.0.0.1/health"},
		{name: "mixed case https scheme", rawURL: "HtTpS://api.acme.test/health"},
		{name: "surrounding ascii spaces", rawURL: "  https://api.acme.test/health  "},
		{name: "exact max url bytes", rawURL: maxExact},
		{name: "query string", rawURL: "https://api.acme.test/health?format=json"},
		{name: "encoded query target", rawURL: "https://api.acme.test/health?next=https%3A%2F%2Fother.acme.test%2F"},
	}

	rejected := []endpointGuardCase{
		// Embedded credentials.
		{name: "credentials user password", rawURL: "https://alice:s3cr3t-token@api.acme.test/health", wantErr: "endpoint url must not contain credentials"},
		{name: "credentials empty userinfo", rawURL: "https://@api.acme.test/health", wantErr: "endpoint url must not contain credentials"},
		{name: "credentials empty user and password", rawURL: "https://:@api.acme.test/health", wantErr: "endpoint url must not contain credentials"},
		{name: "credentials username only", rawURL: "https://alice@api.acme.test/health", wantErr: "endpoint url must not contain credentials"},
		{name: "credentials with port and loopback host", rawURL: "https://api.acme.test:443@127.0.0.1/health", wantErr: "endpoint url must not contain credentials"},
		{name: "credentials on loopback http", rawURL: "http://user:pass@localhost:8080/health", wantErr: "endpoint url must not contain credentials"},
		{name: "credentials percent encoded user", rawURL: "https://%75ser:pass@api.acme.test/health", wantErr: "endpoint url must not contain credentials"},

		// Schemes and URL structure.
		{name: "ftp scheme", rawURL: "ftp://api.acme.test/health", wantErr: "invalid endpoint url"},
		{name: "file scheme", rawURL: "file:///etc/passwd", wantErr: "invalid endpoint url"},
		{name: "gopher scheme", rawURL: "gopher://127.0.0.1:70/1", wantErr: "invalid endpoint url"},
		{name: "data scheme", rawURL: "data:text/plain,ok", wantErr: "invalid endpoint url"},
		{name: "ws scheme", rawURL: "ws://api.acme.test/health", wantErr: "invalid endpoint url"},
		{name: "wss scheme", rawURL: "wss://api.acme.test/health", wantErr: "invalid endpoint url"},
		{name: "opaque url", rawURL: "https:api.acme.test/health", wantErr: "invalid endpoint url"},
		{name: "scheme relative url", rawURL: "//api.acme.test/health", wantErr: "invalid endpoint url"},
		{name: "triple slash empty host", rawURL: "https:///health", wantErr: "invalid endpoint url"},
		{name: "empty host with port", rawURL: "https://:443/health", wantErr: "invalid endpoint url"},
		{name: "single dot host", rawURL: "https://./health", wantErr: "invalid endpoint url"},
		{name: "double dot host", rawURL: "https://../health", wantErr: "invalid endpoint url"},
		{name: "fragment", rawURL: "https://api.acme.test/health#frag", wantErr: "invalid endpoint url"},
		{name: "trailing hash", rawURL: "https://api.acme.test/health#", wantErr: "invalid endpoint url"},
		{name: "backslash in authority", rawURL: "https://api.acme.test\\health", wantErr: "invalid endpoint url"},
		{name: "backslash in path", rawURL: "https://api.acme.test/health\\", wantErr: "invalid endpoint url"},
		{name: "backslash in query", rawURL: "https://api.acme.test/health?x=\\", wantErr: "invalid endpoint url"},

		// Control, format and whitespace characters.
		{name: "crlf control", rawURL: "https://api.acme.test/health\r\nX-Injected: 1", wantErr: "invalid endpoint url"},
		{name: "nul control", rawURL: "https://api.acme.test/health\x00", wantErr: "invalid endpoint url"},
		{name: "tab control", rawURL: "https://api.acme.test/health\t", wantErr: "invalid endpoint url"},
		{name: "c1 nel control", rawURL: "https://api.acme.test/health\u0085", wantErr: "invalid endpoint url"},
		{name: "zero width space format", rawURL: "https://api.acme.test/health\u200b", wantErr: "invalid endpoint url"},
		{name: "byte order mark format", rawURL: "https://api.acme.test/health\ufeff", wantErr: "invalid endpoint url"},
		{name: "word joiner format", rawURL: "https://api.acme.test/health\u2060", wantErr: "invalid endpoint url"},
		{name: "line separator", rawURL: "https://api.acme.test/health\u2028", wantErr: "invalid endpoint url"},
		{name: "internal space", rawURL: "https://api.acme.test/health check", wantErr: "invalid endpoint url"},
		{name: "internal nbsp", rawURL: "https://api.acme.test/health\u00a0check", wantErr: "invalid endpoint url"},
		{name: "internal ideographic space", rawURL: "https://api.acme.test/health\u3000check", wantErr: "invalid endpoint url"},
		{name: "leading nbsp", rawURL: "\u00a0https://api.acme.test/health", wantErr: "invalid endpoint url"},
		{name: "invalid utf8", rawURL: "https://api.acme.test/\xff", wantErr: "invalid endpoint url"},
		{name: "oversized url", rawURL: baseURL + strings.Repeat("a", maxURLBytes), wantErr: "invalid endpoint url"},

		// Ports.
		{name: "port zero", rawURL: "https://api.acme.test:0/health", wantErr: "invalid endpoint url"},
		{name: "port overflow", rawURL: "https://api.acme.test:65536/health", wantErr: "invalid endpoint url"},
		{name: "port huge", rawURL: "https://api.acme.test:99999/health", wantErr: "invalid endpoint url"},
		{name: "port leading zero", rawURL: "https://api.acme.test:0443/health", wantErr: "invalid endpoint url"},
		{name: "port plus sign", rawURL: "https://api.acme.test:+443/health", wantErr: "invalid endpoint url"},
		{name: "port negative", rawURL: "https://api.acme.test:-1/health", wantErr: "invalid endpoint url"},
		{name: "empty trailing port", rawURL: "https://api.acme.test:/health", wantErr: "invalid endpoint url"},
		{name: "double port", rawURL: "https://api.acme.test:443:80/health", wantErr: "invalid endpoint url"},
		{name: "ipv6 empty trailing port", rawURL: "https://[::1]:/health", wantErr: "invalid endpoint url"},
		{name: "ipv6 port zero", rawURL: "https://[::1]:0/health", wantErr: "invalid endpoint url"},
		{name: "ipv6 port overflow", rawURL: "https://[::1]:65536/health", wantErr: "invalid endpoint url"},
		{name: "ipv6 port leading zero", rawURL: "https://[::1]:0443/health", wantErr: "invalid endpoint url"},

		// Hostnames and obfuscated numeric addresses.
		{name: "label 64 bytes", rawURL: "https://" + strings.Repeat("a", 64) + ".acme.test/health", wantErr: "invalid endpoint url"},
		{name: "host 254 bytes", rawURL: "https://" + host254 + "/health", wantErr: "invalid endpoint url"},
		{name: "leading hyphen label", rawURL: "https://-api.acme.test/health", wantErr: "invalid endpoint url"},
		{name: "trailing hyphen first label", rawURL: "https://api-.acme.test/health", wantErr: "invalid endpoint url"},
		{name: "leading hyphen middle label", rawURL: "https://api.-acme.test/health", wantErr: "invalid endpoint url"},
		{name: "trailing hyphen middle label", rawURL: "https://api.acme-.test/health", wantErr: "invalid endpoint url"},
		{name: "underscore in label", rawURL: "https://api_service.acme.test/health", wantErr: "invalid endpoint url"},
		{name: "trailing dot literal loopback", rawURL: "https://127.0.0.1./health", wantErr: "invalid endpoint url"},
		{name: "short loopback ip", rawURL: "https://127.1/health", wantErr: "invalid endpoint url"},
		{name: "octal loopback ip", rawURL: "https://0177.0.0.1/health", wantErr: "invalid endpoint url"},
		{name: "hex loopback ip", rawURL: "https://0x7f000001/health", wantErr: "invalid endpoint url"},
		{name: "decimal integer loopback ip", rawURL: "https://2130706433/health", wantErr: "invalid endpoint url"},
		{name: "short metadata ip", rawURL: "https://169.254.43518/health", wantErr: "invalid endpoint url"},
		{name: "zero integer ip", rawURL: "https://0/health", wantErr: "invalid endpoint url"},
		{name: "percent encoded host dot", rawURL: "https://api.acme.test%2e/health", wantErr: "invalid endpoint url"},
		{name: "ipv6 trailing junk after bracket", rawURL: "https://[2001:db8::1]x/health", wantErr: "invalid endpoint url"},
		{name: "ipv6 trailing junk after port", rawURL: "https://[2001:db8::1]:8443x/health", wantErr: "invalid endpoint url"},
		{name: "unbracketed ipv6", rawURL: "https://2001:db8::1/health", wantErr: "invalid endpoint url"},
		{name: "ipv6 zone id", rawURL: "https://[2001:db8::1%25eth0]/health", wantErr: "invalid endpoint url"},
		{name: "ipv6 zone id loopback", rawURL: "https://[::1%25lo0]/health", wantErr: "invalid endpoint url"},
		{name: "ipv6 zone id link local", rawURL: "https://[fe80::1%25eth0]/health", wantErr: "invalid endpoint url"},

		// Plain HTTP for non-canonical-loopback hosts.
		{name: "remote plain http", rawURL: "http://198.51.100.10/health", wantErr: "endpoint url must use https"},
		{name: "private lan plain http", rawURL: "http://" + priv10Zero + "/health", wantErr: "endpoint url must use https"},
		{name: "localhost lookalike plain http", rawURL: "http://localhost.evil.test/health", wantErr: "endpoint url must use https"},
		{name: "loopback lookalike host plain http", rawURL: "http://127.0.0.1.evil.test/health", wantErr: "endpoint url must use https"},

		// Blocked literal address classes.
		{name: "loopback 127.0.0.2", rawURL: "https://127.0.0.2/health", wantErr: "endpoint url host is not allowed"},
		{name: "loopback 127.1.2.3", rawURL: "https://127.1.2.3/health", wantErr: "endpoint url host is not allowed"},
		{name: "loopback high range", rawURL: "https://127.255.255.254/health", wantErr: "endpoint url host is not allowed"},
		{name: "link local first", rawURL: "https://169.254.0.1/health", wantErr: "endpoint url host is not allowed"},
		{name: "link local last", rawURL: "https://169.254.255.254/health", wantErr: "endpoint url host is not allowed"},
		{name: "link local ipv6 network", rawURL: "https://[fe80::]/health", wantErr: "endpoint url host is not allowed"},
		{name: "link local ipv6 high", rawURL: "https://[febf::1]/health", wantErr: "endpoint url host is not allowed"},
		{name: "link local ipv6 literal", rawURL: "https://[fe80::1]/health", wantErr: "endpoint url host is not allowed"},
		{name: "unspecified ipv4", rawURL: "https://0.0.0.0/health", wantErr: "endpoint url host is not allowed"},
		{name: "zero network ipv4 high", rawURL: "https://0.255.255.255/health", wantErr: "endpoint url host is not allowed"},
		{name: "unspecified ipv6", rawURL: "https://[::]/health", wantErr: "endpoint url host is not allowed"},
		{name: "multicast ipv4 low", rawURL: "https://224.0.0.1/health", wantErr: "endpoint url host is not allowed"},
		{name: "multicast ipv4 high", rawURL: "https://239.255.255.255/health", wantErr: "endpoint url host is not allowed"},
		{name: "multicast ipv6 link local", rawURL: "https://[ff02::1]/health", wantErr: "endpoint url host is not allowed"},
		{name: "multicast ipv6 interface local", rawURL: "https://[ff01::1]/health", wantErr: "endpoint url host is not allowed"},
		{name: "broadcast ipv4", rawURL: "https://255.255.255.255/health", wantErr: "endpoint url host is not allowed"},
		{name: "alibaba metadata", rawURL: "https://100.100.100.200/health", wantErr: "endpoint url host is not allowed"},
		{name: "azure wireserver", rawURL: "https://168.63.129.16/health", wantErr: "endpoint url host is not allowed"},
		{name: "oci classic metadata", rawURL: "https://192.0.0.192/health", wantErr: "endpoint url host is not allowed"},
		{name: "aws ipv6 metadata", rawURL: "https://[fd00:ec2::254]/health", wantErr: "endpoint url host is not allowed"},
		{name: "aws eks ipv6 metadata", rawURL: "https://[fd00:ec2::23]/health", wantErr: "endpoint url host is not allowed"},
		{name: "gcp ipv6 metadata", rawURL: "https://[fd20:ce::254]/health", wantErr: "endpoint url host is not allowed"},
		{name: "oci ipv6 metadata", rawURL: "https://[fd00:c1::a9fe:a9fe]/health", wantErr: "endpoint url host is not allowed"},
		{name: "scaleway ipv6 metadata", rawURL: "https://[fd00:42::42]/health", wantErr: "endpoint url host is not allowed"},
		{name: "linode ipv6 metadata", rawURL: "https://[fd00:a9fe:a9fe::1]/health", wantErr: "endpoint url host is not allowed"},
		{name: "alibaba ipv6 metadata", rawURL: "https://[fd00:100::100:200]/health", wantErr: "endpoint url host is not allowed"},

		// IPv4-mapped and transition-encoded blocked addresses.
		{name: "mapped loopback", rawURL: "https://[::ffff:127.0.0.2]/health", wantErr: "endpoint url host is not allowed"},
		{name: "mapped loopback canonical", rawURL: "https://[::ffff:127.0.0.1]/health", wantErr: "endpoint url host is not allowed"},
		{name: "mapped metadata", rawURL: "https://[::ffff:169.254.169.254]/health", wantErr: "endpoint url host is not allowed"},
		{name: "mapped alibaba metadata", rawURL: "https://[::ffff:100.100.100.200]/health", wantErr: "endpoint url host is not allowed"},
		{name: "mapped unspecified", rawURL: "https://[::ffff:0.0.0.0]/health", wantErr: "endpoint url host is not allowed"},
		{name: "mapped broadcast", rawURL: "https://[::ffff:255.255.255.255]/health", wantErr: "endpoint url host is not allowed"},
		{name: "mapped multicast", rawURL: "https://[::ffff:224.0.0.1]/health", wantErr: "endpoint url host is not allowed"},
		{name: "nat64 metadata", rawURL: "https://[64:ff9b::a9fe:a9fe]/health", wantErr: "endpoint url host is not allowed"},
		{name: "nat64 alibaba metadata", rawURL: "https://[64:ff9b::6464:64c8]/health", wantErr: "endpoint url host is not allowed"},
		{name: "nat64 unspecified", rawURL: "https://[64:ff9b::0:0]/health", wantErr: "endpoint url host is not allowed"},
		{name: "6to4 metadata", rawURL: "https://[2002:a9fe:a9fe::]/health", wantErr: "endpoint url host is not allowed"},
		{name: "6to4 loopback", rawURL: "https://[2002:7f00:1::]/health", wantErr: "endpoint url host is not allowed"},
		{name: "6to4 alibaba metadata", rawURL: "https://[2002:6464:64c8::]/health", wantErr: "endpoint url host is not allowed"},
		{name: "teredo loopback", rawURL: "https://[2001::80ff:fffe]/health", wantErr: "endpoint url host is not allowed"},
		{name: "teredo alibaba metadata", rawURL: "https://[2001::9b9b:9b37]/health", wantErr: "endpoint url host is not allowed"},
		{name: "ipv4 compatible loopback", rawURL: "https://[::7f00:1]/health", wantErr: "endpoint url host is not allowed"},
		{name: "ipv4 compatible broadcast", rawURL: "https://[::ffff:ffff]/health", wantErr: "endpoint url host is not allowed"},
		{name: "ipv4 translated metadata", rawURL: "https://[::ffff:0:a9fe:a9fe]/health", wantErr: "endpoint url host is not allowed"},
		{name: "ipv4 translated loopback", rawURL: "https://[::ffff:0:7f00:1]/health", wantErr: "endpoint url host is not allowed"},
	}

	observed := map[string]int{"allowed": 0, "rejected": 0}

	runCase := func(t *testing.T, tc endpointGuardCase, wantAllowed bool) {
		t.Helper()
		var transportCalls atomic.Int32
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			transportCalls.Add(1)
			return nil, errors.New("transport intercepted")
		})}
		v := NewVerifier(map[string]target{
			"prod:github.com/acme/api": {EndpointURL: tc.rawURL},
		}, client)
		_, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		if wantAllowed {
			assertExtError(t, err, wire.DeployErrorCodeFailed, "health endpoint unreachable")
			if got := transportCalls.Load(); got != 1 {
				t.Fatalf("allowed URL %q reached transport %d times, want 1", tc.rawURL, got)
			}
			observed["allowed"]++
			return
		}
		assertExtError(t, err, wire.DeployErrorCodeFailed, tc.wantErr)
		if got := transportCalls.Load(); got != 0 {
			t.Fatalf("rejected URL %q reached transport %d times, want 0", tc.rawURL, got)
		}
		if strings.Contains(err.Error(), "s3cr3t-token") || strings.Contains(err.Error(), "169.254.169.254") || strings.Contains(err.Error(), "100.100.100.200") {
			t.Fatalf("rejected URL %q leaked sensitive details in error %q", tc.rawURL, err.Error())
		}
		observed["rejected"]++
	}

	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) { runCase(t, tc, true) })
	}
	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) { runCase(t, tc, false) })
	}

	if observed["allowed"] != len(allowed) || observed["rejected"] != len(rejected) {
		t.Fatalf("observation mismatch: %+v want allowed=%d rejected=%d", observed, len(allowed), len(rejected))
	}
	if observed["allowed"] == 0 || observed["rejected"] == 0 {
		t.Fatal("anti-vacuity failure: both allowed and rejected branches must be exercised")
	}
}

func TestValidateEndpointURLFlagsAndSchemeNormalization(t *testing.T) {
	priv := netip.AddrFrom4([4]byte{10, 0, 1, 50}).String()
	allowed := []struct {
		raw                string
		wantScheme         string
		wantDirectLoopback bool
	}{
		{raw: "HTTP://LOCALHOST:8080/health", wantScheme: "http", wantDirectLoopback: true},
		{raw: "http://localhost./health", wantScheme: "http", wantDirectLoopback: true},
		{raw: "http://127.0.0.1/health", wantScheme: "http", wantDirectLoopback: true},
		{raw: "https://[::1]/health", wantScheme: "https", wantDirectLoopback: true},
		{raw: "https://127.0.0.1/health", wantScheme: "https", wantDirectLoopback: true},
		{raw: "HtTpS://API.ACME.TEST/health", wantScheme: "https", wantDirectLoopback: false},
		{raw: "https://" + priv + "/health", wantScheme: "https", wantDirectLoopback: false},
		{raw: "https://[fd12::1]/health", wantScheme: "https", wantDirectLoopback: false},
	}
	for _, tc := range allowed {
		got, err := validateEndpointURL(tc.raw)
		if err != nil {
			t.Fatalf("validateEndpointURL(%q) unexpected error: %v", tc.raw, err)
		}
		if got.url == nil || got.url.Scheme != tc.wantScheme || got.allowDirectLoopback != tc.wantDirectLoopback {
			t.Fatalf("validateEndpointURL(%q) = scheme=%q allowDirectLoopback=%v, want scheme=%q allowDirectLoopback=%v",
				tc.raw, got.url.Scheme, got.allowDirectLoopback, tc.wantScheme, tc.wantDirectLoopback)
		}
	}
	rejected := []struct {
		raw     string
		wantErr error
	}{
		{raw: "https://127.0.0.2/health", wantErr: errEndpointHostBlocked},
		{raw: "https://[::ffff:127.0.0.1]/health", wantErr: errEndpointHostBlocked},
		{raw: "http://" + priv + "/health", wantErr: errEndpointNotHTTPS},
		{raw: "https://user:pass@api.acme.test/health", wantErr: errEndpointCredentials},
	}
	for _, tc := range rejected {
		if _, err := validateEndpointURL(tc.raw); !errors.Is(err, tc.wantErr) {
			t.Fatalf("validateEndpointURL(%q) error = %v, want %v", tc.raw, err, tc.wantErr)
		}
	}
}

func TestNormalizeTargetURLBoundaries(t *testing.T) {
	longURL := "https://status.acme.test/" + strings.Repeat("a", maxURLBytes)
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "", want: ""},
		{name: "spaces only", raw: "   ", want: ""},
		{name: "trimmed valid", raw: "  https://status.acme.test/dash  ", want: "https://status.acme.test/dash"},
		{name: "uppercase scheme normalized", raw: "HTTPS://status.acme.test/dash", want: "https://status.acme.test/dash"},
		{name: "query preserved", raw: "https://status.acme.test/dash?format=json", want: "https://status.acme.test/dash?format=json"},
		{name: "spa fragment preserved", raw: "https://status.acme.test/app#/deployments/42", want: "https://status.acme.test/app#/deployments/42"},
		{name: "ipv4 literal", raw: "https://198.51.100.10/dash", want: "https://198.51.100.10/dash"},
		{name: "ipv6 literal with port", raw: "https://[2001:db8::1]:8443/dash", want: "https://[2001:db8::1]:8443/dash"},
		{name: "trailing root dot", raw: "https://status.acme.test./dash", want: "https://status.acme.test./dash"},
		{name: "http rejected", raw: "http://status.acme.test/dash", want: ""},
		{name: "javascript rejected", raw: "javascript:alert(1)", want: ""},
		{name: "file rejected", raw: "file:///etc/passwd", want: ""},
		{name: "opaque rejected", raw: "https:status.acme.test/dash", want: ""},
		{name: "credentials rejected", raw: "https://alice:s3cr3t-token@status.acme.test/dash", want: ""},
		{name: "empty userinfo rejected", raw: "https://@status.acme.test/dash", want: ""},
		{name: "port zero rejected", raw: "https://status.acme.test:0/dash", want: ""},
		{name: "port leading zero rejected", raw: "https://status.acme.test:0443/dash", want: ""},
		{name: "port overflow rejected", raw: "https://status.acme.test:65536/dash", want: ""},
		{name: "empty trailing port rejected", raw: "https://status.acme.test:/dash", want: ""},
		{name: "decimal integer host rejected", raw: "https://2130706433/dash", want: ""},
		{name: "hex host rejected", raw: "https://0x7f000001/dash", want: ""},
		{name: "octal host rejected", raw: "https://0177.0.0.1/dash", want: ""},
		{name: "short numeric host rejected", raw: "https://127.1/dash", want: ""},
		{name: "ipv6 zone rejected", raw: "https://[fe80::1%25eth0]/dash", want: ""},
		{name: "backslash rejected", raw: "https://api.acme.test\\@evil.test/dash", want: ""},
		{name: "control rejected", raw: "https://api.acme.test/dash\r\n", want: ""},
		{name: "format char rejected", raw: "https://api.acme.test/dash\u200b", want: ""},
		{name: "space rejected", raw: "https://api.acme.test/dash with space", want: ""},
		{name: "invalid utf8 rejected", raw: "https://api.acme.test/\xff", want: ""},
		{name: "underscore host rejected", raw: "https://status_api.acme.test/dash", want: ""},
		{name: "oversized rejected", raw: longURL, want: ""},
	}
	observed := map[string]int{"kept": 0, "dropped": 0}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeTargetURL(tc.raw)
			if got != tc.want {
				t.Fatalf("normalizeTargetURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			if got == "" {
				observed["dropped"]++
			} else {
				observed["kept"]++
			}
			if strings.Contains(got, "s3cr3t-token") || strings.Contains(got, "alice") {
				t.Fatalf("normalizeTargetURL(%q) leaked credentials: %q", tc.raw, got)
			}
		})
	}
	if observed["kept"] == 0 || observed["dropped"] == 0 {
		t.Fatalf("anti-vacuity failure: %+v", observed)
	}
	if observed["kept"]+observed["dropped"] != len(cases) {
		t.Fatalf("observation mismatch: %+v want %d", observed, len(cases))
	}
	// Confirm the parsed normalized value remains a credential-free https URL.
	for _, raw := range []string{"https://status.acme.test/app#/deployments/42", "https://[2001:db8::1]:8443/dash"} {
		got := normalizeTargetURL(raw)
		u, err := url.Parse(got)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" {
			t.Fatalf("normalized target URL %q is not a safe https URL: u=%+v err=%v", got, u, err)
		}
	}
}
