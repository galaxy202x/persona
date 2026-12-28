package egress

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

func TestRuleHostsLoopbackRouting(t *testing.T) {
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "ok %s %s", r.Host, r.URL.Path)
	}))
	t.Cleanup(localSrv.Close)
	_, localPort, err := net.SplitHostPort(localSrv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hub-secret"))
	}))
	t.Cleanup(hubSrv.Close)
	hubAddr := hubSrv.Listener.Addr().String()
	_, hubPort, err := net.SplitHostPort(hubAddr)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var dialed []string
	var resolved []string
	var upstreamCalls []string
	resetObs := func() {
		mu.Lock()
		dialed = nil
		resolved = nil
		upstreamCalls = nil
		mu.Unlock()
	}

	p := &Proxy{
		HubAddr: hubAddr,
		Resolve: func(_ context.Context, host string) ([]net.IP, error) {
			mu.Lock()
			resolved = append(resolved, host)
			mu.Unlock()
			if host == "localhost" {
				return []net.IP{net.ParseIP("127.0.0.1")}, nil
			}
			return nil, fmt.Errorf("unexpected resolve(%s)", host)
		},
		Upstream: func(u *url.URL) (*url.URL, error) {
			mu.Lock()
			upstreamCalls = append(upstreamCalls, u.Host)
			mu.Unlock()
			return url.Parse("http://198.51.100.10:3128")
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			mu.Lock()
			dialed = append(dialed, addr)
			mu.Unlock()
			if strings.HasPrefix(addr, "198.51.100.10:") {
				return nil, errors.New("loopback request leaked to upstream proxy")
			}
			if addr == net.JoinHostPort("::1", localPort) {
				a, b := net.Pipe()
				go func() {
					_, _ = io.Copy(io.Discard, b)
					_ = b.Close()
				}()
				return a, nil
			}
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	_, ownPort, err := net.SplitHostPort(p.Addr())
	if err != nil {
		t.Fatal(err)
	}

	rawRequest := func(purl, reqLine, hostHeader string) (int, string) {
		t.Helper()
		u, err := url.Parse(purl)
		if err != nil {
			t.Fatal(err)
		}
		pw, _ := u.User.Password()
		auth := base64.StdEncoding.EncodeToString([]byte(u.User.Username() + ":" + pw))
		c, err := net.Dial("tcp", u.Host)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "%s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic %s\r\nConnection: close\r\n\r\n", reqLine, hostHeader, auth)
		method, _, _ := strings.Cut(reqLine, " ")
		resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: method})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(body)
	}

	runtimeGet := func(ext, targetURL string) (int, string) {
		t.Helper()
		rawBody, _ := json.Marshal(map[string]any{
			"url":     targetURL,
			"method":  "GET",
			"headers": map[string]string{},
			"body":    "",
		})
		req := httptest.NewRequest(http.MethodPost, RuntimeFetchPath, bytes.NewReader(rawBody))
		rec := httptest.NewRecorder()
		p.handler(ext).ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	t.Run("http_proxy_localhost_in_hosts", func(t *testing.T) {
		resetObs()
		purl := p.Register("ext-localhost-http", Rule{Hosts: []string{"localhost"}})
		target := net.JoinHostPort("localhost", localPort)
		code, body := rawRequest(purl, "GET http://"+target+"/ping", target)
		if code != http.StatusOK || body != "ok "+target+" /ping" {
			t.Fatalf("GET http://%s/ping = %d (%q), want 200 %q", target, code, body, "ok "+target+" /ping")
		}
		// Canonicalized uppercase + trailing-dot localhost also routes directly to loopback.
		upperTarget := net.JoinHostPort("LOCALHOST.", localPort)
		code, body = rawRequest(purl, "GET http://"+upperTarget+"/upper", upperTarget)
		if code != http.StatusOK || body != "ok "+upperTarget+" /upper" {
			t.Fatalf("GET http://%s/upper = %d (%q), want 200 %q", upperTarget, code, body, "ok "+upperTarget+" /upper")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(resolved) != 0 || len(upstreamCalls) != 0 {
			t.Fatalf("localhost triggered DNS/upstream: resolved=%v upstream=%v", resolved, upstreamCalls)
		}
		wantDial := net.JoinHostPort("127.0.0.1", localPort)
		if len(dialed) != 2 || dialed[0] != wantDial || dialed[1] != wantDial {
			t.Fatalf("dialed = %v, want [%s %s]", dialed, wantDial, wantDial)
		}
	})

	t.Run("connect_localhost_in_hosts", func(t *testing.T) {
		resetObs()
		purl := p.Register("ext-localhost-connect", Rule{Hosts: []string{"localhost"}})
		target := net.JoinHostPort("localhost", localPort)
		if code := connectStatus(t, purl, target); code != http.StatusOK {
			t.Fatalf("CONNECT %s = %d, want 200", target, code)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(resolved) != 0 || len(upstreamCalls) != 0 {
			t.Fatalf("CONNECT localhost triggered DNS/upstream: resolved=%v upstream=%v", resolved, upstreamCalls)
		}
		if len(dialed) != 1 || dialed[0] != net.JoinHostPort("127.0.0.1", localPort) {
			t.Fatalf("dialed = %v, want [%s]", dialed, net.JoinHostPort("127.0.0.1", localPort))
		}
	})

	t.Run("runtime_fetch_localhost_in_hosts", func(t *testing.T) {
		resetObs()
		p.Register("ext-localhost-rt", Rule{Hosts: []string{"localhost"}})
		target := net.JoinHostPort("localhost", localPort)
		code, body := runtimeGet("ext-localhost-rt", "http://"+target+"/rt")
		if code != http.StatusOK || body != "ok "+target+" /rt" {
			t.Fatalf("runtimeFetch(http://%s/rt) = %d (%q), want 200 %q", target, code, body, "ok "+target+" /rt")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(resolved) != 0 || len(upstreamCalls) != 0 {
			t.Fatalf("runtimeFetch localhost triggered DNS/upstream: resolved=%v upstream=%v", resolved, upstreamCalls)
		}
	})

	t.Run("hosts_localhost_does_not_break_configured_target", func(t *testing.T) {
		resetObs()
		purl := p.Register("ext-both", Rule{
			Hosts:   []string{"localhost"},
			Targets: []Target{{Host: "localhost", Port: localPort, HTTP: true}},
		})
		target := net.JoinHostPort("localhost", localPort)
		code, body := rawRequest(purl, "GET http://"+target+"/both", target)
		if code != http.StatusOK || body != "ok "+target+" /both" {
			t.Fatalf("GET http://%s/both = %d (%q), want 200", target, code, body)
		}
		code, body = runtimeGet("ext-both", "http://"+target+"/both-rt")
		if code != http.StatusOK || body != "ok "+target+" /both-rt" {
			t.Fatalf("runtimeFetch(http://%s/both-rt) = %d (%q), want 200", target, code, body)
		}
	})

	t.Run("literal_ipv4_and_ipv6_loopback_bypass_upstream_proxy", func(t *testing.T) {
		resetObs()
		purl := p.Register("ext-lit", Rule{Hosts: []string{"127.0.0.1", "::1"}})
		v4 := net.JoinHostPort("127.0.0.1", localPort)
		code, body := rawRequest(purl, "GET http://"+v4+"/v4", v4)
		if code != http.StatusOK || body != "ok "+v4+" /v4" {
			t.Fatalf("GET http://%s/v4 = %d (%q), want 200", v4, code, body)
		}
		v6 := net.JoinHostPort("::1", localPort)
		if code := connectStatus(t, purl, v6); code != http.StatusOK {
			t.Fatalf("CONNECT %s = %d, want 200", v6, code)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(upstreamCalls) != 0 {
			t.Fatalf("literal loopback consulted upstream proxy: %v", upstreamCalls)
		}
		if len(dialed) != 2 || dialed[0] != v4 || dialed[1] != v6 {
			t.Fatalf("dialed = %v, want [%s %s]", dialed, v4, v6)
		}
	})

	t.Run("localhost_in_hosts_still_blocks_own_and_hub_ports", func(t *testing.T) {
		resetObs()
		purl := p.Register("ext-block", Rule{
			Hosts:   []string{"localhost"},
			Targets: []Target{{Host: "localhost", Port: hubPort, HTTP: true}},
		})
		ownTarget := net.JoinHostPort("localhost", ownPort)
		code, body := rawRequest(purl, "GET http://"+ownTarget+"/", ownTarget)
		if code != http.StatusForbidden || !strings.Contains(body, "is this proxy") {
			t.Fatalf("ownPort raw = %d (%q), want 403 'is this proxy'", code, body)
		}
		code, body = runtimeGet("ext-block", "http://"+ownTarget+"/")
		if code != http.StatusForbidden || !strings.Contains(body, "is this proxy") {
			t.Fatalf("ownPort runtimeFetch = %d (%q), want 403 'is this proxy'", code, body)
		}
		hubTarget := net.JoinHostPort("localhost", hubPort)
		code, body = rawRequest(purl, "GET http://"+hubTarget+"/api", hubTarget)
		if code != http.StatusForbidden || !strings.Contains(body, "persona sandbox egress:") {
			t.Fatalf("hubPort raw = %d (%q), want 403 sandbox egress", code, body)
		}
		code, body = runtimeGet("ext-block", "http://"+hubTarget+"/api")
		if code != http.StatusForbidden || !strings.Contains(body, "persona sandbox egress:") {
			t.Fatalf("hubPort runtimeFetch = %d (%q), want 403 sandbox egress", code, body)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(dialed) != 0 {
			t.Fatalf("blocked own/hub port was dialed: %v", dialed)
		}
	})

	t.Run("unlisted_localhost_still_denied", func(t *testing.T) {
		resetObs()
		target := net.JoinHostPort("localhost", localPort)
		purlIP := p.Register("ext-ip-only", Rule{Hosts: []string{"127.0.0.1"}})
		if code, _ := rawRequest(purlIP, "GET http://"+target+"/", target); code != http.StatusForbidden {
			t.Fatalf("Hosts:[127.0.0.1] allowed literal localhost: %d", code)
		}
		purlOwner := p.Register("ext-owner-only", Rule{Owner: []Target{{Host: "localhost", Port: localPort}}})
		if code, _ := rawRequest(purlOwner, "GET http://"+target+"/", target); code != http.StatusForbidden {
			t.Fatalf("Owner:[localhost] allowed literal localhost: %d", code)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(dialed) != 0 {
			t.Fatalf("denied localhost was dialed: %v", dialed)
		}
	})
}

func TestDecideHostRouteProperties(t *testing.T) {
	allHosts := []string{
		HubHost, LocalHost, "localhost", "127.0.0.1", "::1",
		"127.0.0.2", "0.0.0.0", "::", "api.example.com", "sub.localhost",
	}
	allPorts := []string{"80", "443", "8443", "18660", "51000"}

	rapid.Check(t, func(t *rapid.T) {
		host := rapid.SampledFrom(allHosts).Draw(t, "host")
		port := rapid.SampledFrom(allPorts).Draw(t, "port")
		connect := rapid.Bool().Draw(t, "connect")
		ownPort := rapid.Bool().Draw(t, "own_port")
		hubPort := rapid.Bool().Draw(t, "hub_port")

		var hosts []string
		for _, h := range allHosts {
			if rapid.Bool().Draw(t, "allow_host_"+h) {
				hosts = append(hosts, h)
			}
		}
		var targets []Target
		if rapid.Bool().Draw(t, "has_target") {
			targets = append(targets, Target{
				Host: rapid.SampledFrom(allHosts).Draw(t, "target_host"),
				Port: rapid.SampledFrom(allPorts).Draw(t, "target_port"),
				HTTP: rapid.Bool().Draw(t, "target_http"),
			})
		}
		var owners []Target
		if rapid.Bool().Draw(t, "has_owner") {
			ownerPort := ""
			if rapid.Bool().Draw(t, "owner_has_port") {
				ownerPort = rapid.SampledFrom(allPorts).Draw(t, "owner_port")
			}
			owners = append(owners, Target{
				Host: rapid.SampledFrom(allHosts).Draw(t, "owner_host"),
				Port: ownerPort,
			})
		}
		rule := Rule{
			Hosts:   hosts,
			Hub:     rapid.Bool().Draw(t, "hub"),
			Targets: targets,
			Owner:   owners,
		}
		isOwn := func(string) bool { return ownPort }
		isHub := func(string) bool { return hubPort }

		route := decideHostRoute(rule, host, port, connect, isOwn, isHub)

		// 1. Self-protection: proxy own port and hub port are never allowed directly on loopback/self-IP hosts
		// (for non-loopback self-IPs like 0.0.0.0 or ::, Targets/Owner may only route through configured/forSettings,
		// never through local or unguarded dialOut).
		if (host == LocalHost || IsLoopbackHost(host)) && (ownPort || hubPort) {
			if route.allowed {
				t.Fatalf("allowed loopback host %s on own=%v hub=%v: %+v", host, ownPort, hubPort, route)
			}
		}
		if isSelfIP(host) && (ownPort || hubPort) && route.allowed && !route.configured {
			t.Fatalf("allowed self-IP %s on own=%v hub=%v outside configured/forSettings path: %+v", host, ownPort, hubPort, route)
		}

		// 2. Every allowed loopback host routes directly via local loopback dial, never external DNS/upstream.
		if route.allowed && (host == LocalHost || IsLoopbackHost(host)) {
			if !route.local || route.hub || route.configured {
				t.Fatalf("allowed loopback host %s did not route locally: %+v", host, route)
			}
			if route.loopbackDial != "127.0.0.1" && route.loopbackDial != "::1" {
				t.Fatalf("invalid loopbackDial %q for host %s", route.loopbackDial, host)
			}
			if host == "::1" && route.loopbackDial != "::1" {
				t.Fatalf("IPv6 loopback host ::1 dialed %q, want ::1", route.loopbackDial)
			}
			if (host == "127.0.0.1" || host == "localhost") && route.loopbackDial != "127.0.0.1" {
				t.Fatalf("loopback host %s dialed %q, want 127.0.0.1", host, route.loopbackDial)
			}
		}

		// 3. Adding an explicit loopback host to Rule.Hosts never breaks an already-allowed loopback route.
		if route.allowed && IsLoopbackHost(host) && host != LocalHost {
			withHost := rule
			withHost.Hosts = append(append([]string(nil), rule.Hosts...), host)
			after := decideHostRoute(withHost, host, port, connect, isOwn, isHub)
			if !after.allowed || !after.local || after.loopbackDial != route.loopbackDial {
				t.Fatalf("adding %s to Rule.Hosts broke allowed loopback route: before=%+v after=%+v", host, route, after)
			}
		}

		// 4. Owner-only allowlists never grant HubHost, LocalHost, or loopback hosts.
		ownerOnly := Rule{Owner: owners}
		if host == HubHost || host == LocalHost || IsLoopbackHost(host) {
			if r := decideHostRoute(ownerOnly, host, port, connect, isOwn, isHub); r.allowed {
				t.Fatalf("owner-only rule allowed restricted host %s: %+v", host, r)
			}
		}

		// 5. External non-loopback hosts never set local or hub routing.
		if host != HubHost && host != LocalHost && !IsLoopbackHost(host) {
			if route.hub {
				t.Fatalf("non-hub host %s routed to hub: %+v", host, route)
			}
			if route.allowed && route.local {
				t.Fatalf("non-loopback allowed host %s routed locally: %+v", host, route)
			}
		}
	})
}
