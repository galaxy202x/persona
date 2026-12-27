package netdiag_test

import (
	"net"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/netdiag"
	"pgregory.net/rapid"
)

func TestProxyAddr(t *testing.T) {
	for raw, want := range map[string]string{
		"http://127.0.0.1:7890":       "127.0.0.1:7890",
		"127.0.0.1:7890":              "127.0.0.1:7890",
		"user:pw@proxy.example:808":   "proxy.example:808",
		"http://[::1]:7890":           "[::1]:7890",
		"http://[fe80::1%25en0]:7897": "[fe80::1%en0]:7897",
		"http://[fe80::1%25en0]":      "[fe80::1%en0]:80",
		"https://proxy.example":       "proxy.example:443",
		"http://proxy.example":        "proxy.example:80",
		"socks4://proxy.example":      "proxy.example:1080",
		"socks4a://proxy.example":     "proxy.example:1080",
		"socks5h://proxy.example":     "proxy.example:1080",
		"ftp://proxy.example":         "",
		"http://:8080":                "",
		":8080":                       "",
		"http://[]:8080":              "",
		"http://":                     "",
		"http://proxy.example:bad":    "",
		"":                            "",
	} {
		if got := netdiag.ProxyAddr(raw); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
	// FormatProxyURL link-local IPv6 output must round-trip through ProxyAddr into a dialable host:port.
	formatted := netdiag.FormatProxyURL("http", "fe80::1%en0", "7897")
	if got := netdiag.ProxyAddr(formatted); got != "[fe80::1%en0]:7897" {
		t.Errorf("ProxyAddr(FormatProxyURL(fe80::1%%en0, 7897)) = %q, want %q", got, "[fe80::1%en0]:7897")
	}
}

func TestWithoutDeadProxiesDuplicateEnvVarsUseEffectiveLastValue(t *testing.T) {
	startTCP := func(t *testing.T) string {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				_ = conn.Close()
			}
		}()
		return ln.Addr().String()
	}
	deadPort := func(t *testing.T) string {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		return addr
	}

	gw := startTCP(t)
	live := startTCP(t)
	dead := deadPort(t)
	t.Cleanup(netdiag.ResetProxyChecks)

	t.Run("shadowed dead entry overridden by live later entry is untouched", func(t *testing.T) {
		netdiag.ResetProxyChecks()
		env := []string{"PATH=/bin", "HTTP_PROXY=http://" + dead, "HTTP_PROXY=http://" + live}
		var warns []string
		got := netdiag.WithoutDeadProxies(env, nil, "http://"+gw, func(msg string) { warns = append(warns, msg) })
		if len(warns) != 0 {
			t.Fatalf("expected no warnings when effective HTTP_PROXY is live, got %v", warns)
		}
		if netdiag.LastEnvValue(got, "HTTP_PROXY") != "http://"+live || len(got) != len(env) {
			t.Fatalf("env unexpectedly altered: got %v, want %v", got, env)
		}
	})

	t.Run("shadowed dead entry cleared by empty later entry is untouched", func(t *testing.T) {
		netdiag.ResetProxyChecks()
		env := []string{"PATH=/bin", "HTTP_PROXY=http://" + dead, "HTTP_PROXY="}
		var warns []string
		got := netdiag.WithoutDeadProxies(env, nil, "http://"+gw, func(msg string) { warns = append(warns, msg) })
		if len(warns) != 0 {
			t.Fatalf("expected no warnings when effective HTTP_PROXY is empty, got %v", warns)
		}
		if len(got) != len(env) {
			t.Fatalf("env unexpectedly altered: got %v, want %v", got, env)
		}
	})

	t.Run("dead effective entry removes all earlier shadowed entries of the same key", func(t *testing.T) {
		netdiag.ResetProxyChecks()
		env := []string{"PATH=/bin", "HTTP_PROXY=http://" + live, "HTTP_PROXY=http://" + dead}
		var warns []string
		got := netdiag.WithoutDeadProxies(env, nil, "http://"+gw, func(msg string) { warns = append(warns, msg) })
		if len(warns) != 1 || !strings.Contains(warns[0], dead) {
			t.Fatalf("warnings = %v, want single warning for %s", warns, dead)
		}
		for _, kv := range got {
			if strings.HasPrefix(kv, "HTTP_PROXY=") {
				t.Fatalf("shadowed HTTP_PROXY entry leaked back into env: %v", got)
			}
		}
	})
}

func TestProxyShownEdgeCases(t *testing.T) {
	for raw, want := range map[string]string{
		"http://user:pass@127.0.0.1:7890": "http://127.0.0.1:7890",
		"//user:pass@127.0.0.1:8080":      "127.0.0.1:8080",
		"//user:pass@proxy.example":       "",
		"http://:8080":                    "",
		"127.0.0.1:7890":                  "127.0.0.1:7890",
		"user:pw@proxy.example:808":       "proxy.example:808",
	} {
		if got := netdiag.ProxyShown(raw); got != want {
			t.Errorf("ProxyShown(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestDialAnswersClampsNonPositiveTries(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	for _, tries := range []int{0, -3} {
		netdiag.ResetProxyChecks()
		if !netdiag.DialAnswers(ln.Addr().String(), tries) {
			t.Fatalf("DialAnswers(%q, %d) = false, want true", ln.Addr().String(), tries)
		}
	}
	netdiag.ResetProxyChecks()
}

func TestProxyAddrAndShownInvariants_Rapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		scheme := rapid.SampledFrom([]string{"", "http://", "https://", "socks4://", "socks4a://", "socks5://", "//", "ftp://"}).Draw(t, "scheme")
		auth := rapid.SampledFrom([]string{"", "secretuser:secretpass@", "tok@"}).Draw(t, "auth")
		host := rapid.SampledFrom([]string{"", "127.0.0.1", "proxy.example", "[::1]", "[fe80::1%25en0]", "[]"}).Draw(t, "host")
		port := rapid.SampledFrom([]string{"", ":8080", ":7890"}).Draw(t, "port")
		raw := scheme + auth + host + port

		addr := netdiag.ProxyAddr(raw)
		if addr != "" {
			if strings.Contains(addr, "%25") {
				t.Fatalf("ProxyAddr(%q) = %q left percent-encoded IPv6 zone", raw, addr)
			}
			h, p, err := net.SplitHostPort(addr)
			if err != nil || h == "" || p == "" {
				t.Fatalf("ProxyAddr(%q) = %q is not a valid host:port (err=%v)", raw, addr, err)
			}
		}

		shown := netdiag.ProxyShown(raw)
		if strings.Contains(shown, "secretuser") || strings.Contains(shown, "secretpass") || strings.Contains(shown, "@") {
			t.Fatalf("ProxyShown(%q) = %q leaked credentials", raw, shown)
		}
		if strings.HasPrefix(shown, "://") {
			t.Fatalf("ProxyShown(%q) = %q has empty scheme prefix", raw, shown)
		}
		if strings.HasPrefix(shown, ":") {
			t.Fatalf("ProxyShown(%q) = %q has empty host", raw, shown)
		}
	})
}

func TestWithoutDeadProxiesEffectiveValueInvariants_Rapid(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	liveAddr := ln.Addr().String()

	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dead: %v", err)
	}
	deadAddr := deadLn.Addr().String()
	_ = deadLn.Close()

	// Warm dial cache once so rapid iterations stay fast and deterministic.
	netdiag.ResetProxyChecks()
	t.Cleanup(netdiag.ResetProxyChecks)
	_ = netdiag.ProxyAnswers("http://" + liveAddr)
	_ = netdiag.ProxyAnswers("http://" + deadAddr)

	keys := []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"}
	vals := []string{"", "http://" + liveAddr, "http://" + deadAddr}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "n")
		env := []string{"PATH=/bin"}
		lastVal := map[string]string{}
		for range n {
			k := rapid.SampledFrom(keys).Draw(rt, "k")
			v := rapid.SampledFrom(vals).Draw(rt, "v")
			env = append(env, k+"="+v)
			lastVal[k] = v
		}
		var own []string
		ownSet := map[string]bool{}
		for _, k := range keys {
			if rapid.Bool().Draw(rt, "own-"+k) {
				own = append(own, k+"=http://"+liveAddr)
				ownSet[k] = true
			}
		}

		var warns []string
		got := netdiag.WithoutDeadProxies(env, own, "http://"+liveAddr, func(msg string) { warns = append(warns, msg) })

		expectedDrops := 0
		for _, k := range keys {
			v, present := lastVal[k]
			shouldDrop := present && !ownSet[k] && v == "http://"+deadAddr
			if shouldDrop {
				expectedDrops++
				for _, kv := range got {
					if strings.HasPrefix(kv, k+"=") {
						rt.Fatalf("dead key %s still present in %v", k, got)
					}
				}
			} else if present {
				if netdiag.LastEnvValue(got, k) != v {
					rt.Fatalf("key %s effective value = %q, want %q (got=%v)", k, netdiag.LastEnvValue(got, k), v, got)
				}
			}
		}
		if len(warns) != expectedDrops {
			rt.Fatalf("warnings=%d (%v), want %d", len(warns), warns, expectedDrops)
		}
	})
}
