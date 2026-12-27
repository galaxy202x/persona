package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestEndpointURLCredentialsNeverSent(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	var hit atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit.Store(true)
		_, _ = w.Write([]byte(`{"commit":"` + sha + `"}`))
	}))
	defer srv.Close()

	withCreds := strings.Replace(srv.URL, "http://", "http://alice:s3cr3t-token@", 1)
	v := NewVerifier(map[string]target{
		"prod:github.com/acme/api": {EndpointURL: withCreds},
	}, srv.Client())
	_, err := v.Check(context.Background(), wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "github.com/acme/api",
		Commit:       sha,
	})
	assertExtError(t, err, wire.DeployErrorCodeFailed, "endpoint url must not contain credentials")
	if hit.Load() {
		t.Fatal("endpoint with embedded credentials must not be contacted")
	}
	if strings.Contains(err.Error(), "s3cr3t-token") || strings.Contains(err.Error(), "alice") {
		t.Fatalf("error leaked credentials: %q", err.Error())
	}
}

func TestValidateEndpointURLSecurityBoundaries(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"

	rejected := []struct {
		name    string
		rawURL  string
		wantMsg string
	}{
		{"remote plain http", "http://prod.acme.example/health", "endpoint url must use https"},
		{"remote ip plain http", "http://198.51.100.10/health", "endpoint url must use https"},
		{"private LAN plain http", "http://" + netip.AddrFrom4([4]byte{10, 0, 1, 50}).String() + "/health", "endpoint url must use https"},
		{"userinfo https", "https://alice:s3cr3t-token@prod.acme.example/health", "endpoint url must not contain credentials"},
		{"empty userinfo", "https://@prod.acme.example/health", "endpoint url must not contain credentials"},
		{"ftp scheme", "ftp://prod.acme.example/health", "invalid endpoint url"},
		{"file scheme", "file:///etc/passwd", "invalid endpoint url"},
		{"gopher scheme", "gopher://127.0.0.1:70/1", "invalid endpoint url"},
		{"opaque url", "https:prod.acme.example/health", "invalid endpoint url"},
		{"fragment", "https://prod.acme.example/health#frag", "invalid endpoint url"},
		{"trailing hash", "https://prod.acme.example/health#", "invalid endpoint url"},
		{"backslash", `https://prod.acme.example\health`, "invalid endpoint url"},
		{"crlf control", "https://prod.acme.example/health\r\nX-Injected: 1", "invalid endpoint url"},
		{"c1 nel control", "https://prod.acme.example/health\u0085", "invalid endpoint url"},
		{"bidi format char", "https://prod.acme.example/\u202ehealth", "invalid endpoint url"},
		{"internal space", "https://prod.acme.example/health check", "invalid endpoint url"},
		{"oversized url", "https://prod.acme.example/" + strings.Repeat("a", maxURLBytes), "invalid endpoint url"},
		{"port zero", "https://prod.acme.example:0/health", "invalid endpoint url"},
		{"port overflow", "https://prod.acme.example:65536/health", "invalid endpoint url"},
		{"port leading zero", "https://prod.acme.example:0443/health", "invalid endpoint url"},
		{"empty trailing port", "https://prod.acme.example:/health", "invalid endpoint url"},
		{"ipv6 empty trailing port", "https://[::1]:/health", "invalid endpoint url"},
		{"ipv6 zone id link-local", "https://[fe80::1%25eth0]/health", "invalid endpoint url"},
		{"ipv6 zone id loopback", "https://[::1%25lo0]/health", "invalid endpoint url"},
		{"decimal integer metadata ip", "https://2852039166/health", "invalid endpoint url"},
		{"decimal integer loopback ip", "https://2130706433/health", "invalid endpoint url"},
		{"hex loopback ip", "https://0x7f000001/health", "invalid endpoint url"},
		{"octal loopback ip", "https://0177.0.0.1/health", "invalid endpoint url"},
		{"short metadata ip", "https://169.254.43518/health", "invalid endpoint url"},
		{"short loopback ip", "https://127.1/health", "invalid endpoint url"},
		{"zero integer ip", "https://0/health", "invalid endpoint url"},
		{"trailing dot literal ip", "https://127.0.0.1./health", "invalid endpoint url"},
		{"aws/gcp link-local metadata", "https://169.254.169.254/latest/meta-data/", "endpoint url host is not allowed"},
		{"alibaba metadata", "https://100.100.100.200/latest/meta-data/", "endpoint url host is not allowed"},
		{"azure wireserver", "https://168.63.129.16/machine", "endpoint url host is not allowed"},
		{"oci classic metadata", "https://192.0.0.192/opc/v2/instance/", "endpoint url host is not allowed"},
		{"aws ipv6 metadata", "https://[fd00:ec2::254]/latest/meta-data/", "endpoint url host is not allowed"},
		{"aws eks pod identity ipv6", "https://[fd00:ec2::23]/v1/credentials", "endpoint url host is not allowed"},
		{"gcp ipv6 metadata", "https://[fd20:ce::254]/computeMetadata/v1/", "endpoint url host is not allowed"},
		{"link-local ipv6", "https://[fe80::1]/health", "endpoint url host is not allowed"},
		{"unspecified ipv4", "https://0.0.0.0/health", "endpoint url host is not allowed"},
		{"zero network ipv4", "https://0.1.2.3/health", "endpoint url host is not allowed"},
		{"unspecified ipv6", "https://[::]/health", "endpoint url host is not allowed"},
		{"multicast ipv4", "https://224.0.0.1/health", "endpoint url host is not allowed"},
		{"multicast ipv6", "https://[ff02::1]/health", "endpoint url host is not allowed"},
		{"broadcast ipv4", "https://255.255.255.255/health", "endpoint url host is not allowed"},
		{"non-canonical loopback 127.0.0.2", "https://127.0.0.2/health", "endpoint url host is not allowed"},
		{"ipv4-mapped loopback", "https://[::ffff:127.0.0.1]/health", "endpoint url host is not allowed"},
		{"ipv4-mapped metadata", "https://[::ffff:169.254.169.254]/health", "endpoint url host is not allowed"},
		{"ipv4-mapped unspecified", "https://[::ffff:0.0.0.0]/health", "endpoint url host is not allowed"},
		{"nat64 metadata", "https://[64:ff9b::169.254.169.254]/health", "endpoint url host is not allowed"},
		{"nat64 loopback", "https://[64:ff9b::127.0.0.1]/health", "endpoint url host is not allowed"},
		{"6to4 metadata", "https://[2002:a9fe:a9fe::1]/health", "endpoint url host is not allowed"},
		{"teredo metadata", "https://[2001::5601:5601]/health", "endpoint url host is not allowed"},
		{"ipv4-compatible metadata", "https://[::a9fe:a9fe]/health", "endpoint url host is not allowed"},
		{"ipv4-translated metadata", "https://[::ffff:0:a9fe:a9fe]/health", "endpoint url host is not allowed"},
	}

	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			var called atomic.Bool
			client := &http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					called.Store(true)
					return nil, errors.New("must not reach transport")
				}),
			}
			v := NewVerifier(map[string]target{
				"prod:github.com/acme/api": {EndpointURL: tc.rawURL},
			}, client)
			_, err := v.Check(context.Background(), wire.DeployCheckParams{
				Contribution: contributionID,
				Environment:  "prod",
				Repository:   "github.com/acme/api",
				Commit:       sha,
			})
			assertExtError(t, err, wire.DeployErrorCodeFailed, tc.wantMsg)
			if called.Load() {
				t.Fatalf("rejected URL %q reached transport", tc.rawURL)
			}
			if strings.Contains(err.Error(), "169.254.169.254") || strings.Contains(err.Error(), "s3cr3t-token") {
				t.Fatalf("error message leaked sensitive target details: %q", err.Error())
			}
		})
	}

	allowed := []string{
		"https://api.acme.test/health",
		"HTTPS://API.ACME.TEST:8443/health?format=json",
		"https://198.51.100.10/health",
		"https://" + netip.AddrFrom4([4]byte{10, 0, 1, 50}).String() + ":8443/health",
		"https://[2001:db8::1]:8443/health",
		"http://127.0.0.1:8080/health",
		"http://[::1]:8080/health",
		"http://localhost:8080/health",
	}
	for _, rawURL := range allowed {
		t.Run("allow/"+rawURL, func(t *testing.T) {
			if _, err := validateEndpointURL(rawURL); err != nil {
				t.Fatalf("expected valid endpoint URL %q, got error: %v", rawURL, err)
			}
		})
	}
}

func TestSafeDialBlocksDNSRebindingPinsIPAndHonorsSandboxProxy(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"

	t.Run("default client configures dedicated hardened transport", func(t *testing.T) {
		v := NewVerifier(nil, nil)
		tr, ok := v.client.Transport.(*http.Transport)
		if !ok || tr == nil {
			t.Fatalf("expected dedicated *http.Transport, got %T", v.client.Transport)
		}
		if tr.DialContext == nil {
			t.Fatal("expected safe DialContext on default transport")
		}
		if tr.TLSHandshakeTimeout <= 0 || tr.ResponseHeaderTimeout <= 0 {
			t.Fatalf("expected bounded transport timeouts, got handshake=%v header=%v", tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout)
		}
		if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion < tls.VersionTLS12 {
			t.Fatalf("expected TLS MinVersion >= 1.2, got %+v", tr.TLSClientConfig)
		}
	})

	blockedResolutions := []struct {
		name  string
		url   string
		addrs []netip.Addr
	}{
		{"domain resolves to loopback v4", "https://rebind.acme.test/health", []netip.Addr{netip.MustParseAddr("127.0.0.1")}},
		{"domain resolves to loopback v6", "https://rebind.acme.test/health", []netip.Addr{netip.MustParseAddr("::1")}},
		{"domain resolves to ipv4-mapped loopback", "https://rebind.acme.test/health", []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.1")}},
		{"domain resolves to metadata", "https://rebind.acme.test/health", []netip.Addr{netip.MustParseAddr("169.254.169.254")}},
		{"domain resolves to nat64 metadata", "https://rebind.acme.test/health", []netip.Addr{netip.MustParseAddr("64:ff9b::169.254.169.254")}},
		{"domain resolves to link-local v6", "https://rebind.acme.test/health", []netip.Addr{netip.MustParseAddr("fe80::1")}},
		{"domain resolves to unspecified", "https://rebind.acme.test/health", []netip.Addr{netip.MustParseAddr("0.0.0.0")}},
		{"domain resolves to aws ipv6 metadata", "https://rebind.acme.test/health", []netip.Addr{netip.MustParseAddr("fd00:ec2::254")}},
		{"mixed public and metadata fails closed", "https://rebind.acme.test/health", []netip.Addr{netip.MustParseAddr("198.51.100.10"), netip.MustParseAddr("169.254.169.254")}},
		{"localhost poisoned to metadata", "http://localhost:8080/health", []netip.Addr{netip.MustParseAddr("169.254.169.254")}},
		{"localhost mixed loopback and public", "http://localhost:8080/health", []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("198.51.100.10")}},
	}

	for _, tc := range blockedResolutions {
		t.Run(tc.name, func(t *testing.T) {
			var dialed atomic.Bool
			v := NewVerifier(map[string]target{
				"prod:github.com/acme/api": {EndpointURL: tc.url},
			}, nil)
			v.proxyFunc = func(*http.Request) (*url.URL, error) { return nil, nil }
			v.lookupIP = func(context.Context, string) ([]netip.Addr, error) { return tc.addrs, nil }
			v.dialRaw = func(context.Context, string, string) (net.Conn, error) {
				dialed.Store(true)
				return nil, errors.New("must not dial blocked ip")
			}

			_, err := v.Check(context.Background(), wire.DeployCheckParams{
				Contribution: contributionID,
				Environment:  "prod",
				Repository:   "github.com/acme/api",
				Commit:       sha,
			})
			assertExtError(t, err, wire.DeployErrorCodeFailed, "endpoint url host is not allowed")
			if dialed.Load() {
				t.Fatalf("blocked DNS resolution %v was dialed", tc.addrs)
			}
			for _, a := range tc.addrs {
				if strings.Contains(err.Error(), a.String()) {
					t.Fatalf("error leaked resolved IP %s: %q", a.String(), err.Error())
				}
			}
		})
	}

	t.Run("safe dial pins resolved numeric IP instead of re-resolving hostname", func(t *testing.T) {
		var dialedAddr string
		v := NewVerifier(map[string]target{
			"prod:github.com/acme/api": {EndpointURL: "https://health.acme.test:8443/health"},
		}, nil)
		v.proxyFunc = func(*http.Request) (*url.URL, error) { return nil, nil }
		v.lookupIP = func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("198.51.100.42")}, nil
		}
		v.dialRaw = func(_ context.Context, _ string, addr string) (net.Conn, error) {
			dialedAddr = addr
			return nil, errors.New("dial intercepted")
		}

		_, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health endpoint unreachable")
		if dialedAddr != "198.51.100.42:8443" {
			t.Fatalf("dialed address = %q, want pinned numeric IP %q", dialedAddr, "198.51.100.42:8443")
		}
	})

	t.Run("configured proxy routes HTTPS target to proxy address without blocking loopback proxy", func(t *testing.T) {
		var dialedAddr string
		var sawConnect atomic.Value
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodConnect {
				sawConnect.Store(r.Host)
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer proxySrv.Close()

		proxyURL, err := url.Parse(proxySrv.URL)
		if err != nil {
			t.Fatal(err)
		}
		v := NewVerifier(map[string]target{
			"prod:github.com/acme/api": {EndpointURL: "https://health.acme.test:8443/health"},
		}, nil)
		v.proxyFunc = func(*http.Request) (*url.URL, error) { return proxyURL, nil }
		v.dialRaw = func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialedAddr = addr
			return defaultDialRaw(ctx, network, addr)
		}

		_, err = v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   "github.com/acme/api",
			Commit:       sha,
		})
		assertExtError(t, err, wire.DeployErrorCodeFailed, "health endpoint unreachable")
		if dialedAddr != proxyURL.Host {
			t.Fatalf("dialed proxy = %q, want %q", dialedAddr, proxyURL.Host)
		}
		if got, _ := sawConnect.Load().(string); got != "health.acme.test:8443" {
			t.Fatalf("proxy CONNECT target = %q, want %q", got, "health.acme.test:8443")
		}
	})
}
