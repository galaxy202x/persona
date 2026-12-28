package httpauth

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"pgregory.net/rapid"
)

func TestRequestAddrsFailsClosedOnEmptyAndMultiHeaderProxyMarkers(t *testing.T) {
	remote := netip.MustParseAddr("127.0.0.1")

	cases := []struct {
		name    string
		headers http.Header
	}{
		{
			name:    "empty X-Forwarded-For",
			headers: http.Header{"X-Forwarded-For": {""}},
		},
		{
			name:    "whitespace and comma X-Forwarded-For",
			headers: http.Header{"X-Forwarded-For": {" ,  , "}},
		},
		{
			name:    "empty X-Real-Ip",
			headers: http.Header{"X-Real-Ip": {""}},
		},
		{
			name:    "whitespace X-Real-Ip",
			headers: http.Header{"X-Real-Ip": {"   "}},
		},
		{
			name:    "empty Forwarded",
			headers: http.Header{"Forwarded": {""}},
		},
		{
			name:    "duplicate Via with empty first value",
			headers: http.Header{"Via": {"", "1.1 edge-proxy"}},
		},
		{
			name:    "duplicate X-Forwarded-Proto with empty first value",
			headers: http.Header{"X-Forwarded-Proto": {"", "https"}},
		},
		{
			name:    "duplicate X-Forwarded-Host with empty first value",
			headers: http.Header{"X-Forwarded-Host": {"", "hub.example.test"}},
		},
		{
			name:    "duplicate X-Forwarded-Port with empty first value",
			headers: http.Header{"X-Forwarded-Port": {"", "443"}},
		},
		{
			name:    "duplicate X-Forwarded-Server with empty first value",
			headers: http.Header{"X-Forwarded-Server": {"", "proxy.example.test"}},
		},
		{
			name:    "X-Forwarded-Prefix without address",
			headers: http.Header{"X-Forwarded-Prefix": {"/admin"}},
		},
		{
			name:    "duplicate Forwarded with empty first value and no for param",
			headers: http.Header{"Forwarded": {"", "proto=https"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/admin", nil)
			r.Header = tc.headers.Clone()
			if addrs, ok := RequestAddrs(r, remote); ok {
				t.Fatalf("RequestAddrs(%v) = (%v, true), want fail-closed (ok=false)", tc.headers, addrs)
			}
		})
	}
}

func TestRequestAddrsForwardedQuoteAwareAndStrictParsing(t *testing.T) {
	remote := netip.MustParseAddr("127.0.0.1")

	t.Run("rejects spoofed for inside quoted host parameter", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/admin", nil)
		r.Header.Set("Forwarded", `proto=https;host="hub.example.test;for=127.0.0.1"`)
		if addrs, ok := RequestAddrs(r, remote); ok {
			t.Fatalf("quoted semicolon injected for=127.0.0.1: got (%v, true), want ok=false", addrs)
		}
	})

	t.Run("rejects multi-hop Forwarded when one hop omits for and no XFF present", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/admin", nil)
		r.Header.Set("Forwarded", `proto=https, for=127.0.0.1`)
		if addrs, ok := RequestAddrs(r, remote); ok {
			t.Fatalf("missing for on earlier Forwarded hop passed: got (%v, true), want ok=false", addrs)
		}
	})

	t.Run("rejects malformed Forwarded quotes and bare for parameter", func(t *testing.T) {
		malformed := []string{
			`host="unterminated;for=127.0.0.1`,
			`for="127.0.0.1\"`,
			`for="127.0.0.1"junk`,
			`for=127.0.0.1;host="unterminated`,
			`for="\"127.0.0.1\""`,
			`for`,
			`for;proto=https`,
			`for=`,
			`for=""`,
		}
		for _, hdr := range malformed {
			r := httptest.NewRequest(http.MethodGet, "/admin", nil)
			r.Header.Set("Forwarded", hdr)
			if addrs, ok := RequestAddrs(r, remote); ok {
				t.Fatalf("malformed Forwarded %q passed: got (%v, true), want ok=false", hdr, addrs)
			}
		}
	})

	t.Run("accepts valid quoted parameters and IPv6 literals", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/admin", nil)
		r.Header.Set("Forwarded", `for="198.51.100.10:8443";host="hub.example.test;a,b";proto=https, for="[2001:db8:7::1]:443";by=198.51.100.2`)
		addrs, ok := RequestAddrs(r, remote)
		if !ok {
			t.Fatal("expected valid RFC 7239 Forwarded header to succeed")
		}
		want := []netip.Addr{
			remote,
			netip.MustParseAddr("198.51.100.10"),
			netip.MustParseAddr("2001:db8:7::1"),
		}
		if len(addrs) != len(want) {
			t.Fatalf("addrs = %v, want %v", addrs, want)
		}
		for i := range want {
			if addrs[i] != want[i] {
				t.Fatalf("addrs[%d] = %v, want %v", i, addrs[i], want[i])
			}
		}
	})

	t.Run("allows Forwarded without for when X-Forwarded-For supplies client address", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/admin", nil)
		r.Header.Set("X-Forwarded-For", "198.51.100.15")
		r.Header.Set("Forwarded", "proto=https;host=hub.example.test")
		addrs, ok := RequestAddrs(r, remote)
		if !ok {
			t.Fatal("expected X-Forwarded-For + Forwarded(proto=https) to succeed")
		}
		if len(addrs) != 2 || addrs[1] != netip.MustParseAddr("198.51.100.15") {
			t.Fatalf("addrs = %v, want [127.0.0.1 198.51.100.15]", addrs)
		}
	})
}

func TestForwardedIPStrictBracketsAndQuotes(t *testing.T) {
	valid := map[string]string{
		"198.51.100.5":          "198.51.100.5",
		`"198.51.100.5"`:        "198.51.100.5",
		`"198.51.100.5:8080"`:   "198.51.100.5",
		"2001:db8::1":           "2001:db8::1",
		"[2001:db8::1]":         "2001:db8::1",
		`"[2001:db8::1]:443"`:   "2001:db8::1",
		`" [2001:db8::1]:443 "`: "", // whitespace inside quotes is invalid
	}
	for raw, want := range valid {
		got := ForwardedIP(raw)
		if want == "" {
			if got.IsValid() {
				t.Fatalf("ForwardedIP(%q) = %v, want invalid", raw, got)
			}
			continue
		}
		if !got.IsValid() || got.String() != want {
			t.Fatalf("ForwardedIP(%q) = %v, want %s", raw, got, want)
		}
	}

	invalid := []string{
		"",
		`"`,
		`""`,
		`"198.51.100.5`,
		`198.51.100.5"`,
		`"198.51.100.5"extra`,
		`""198.51.100.5""`,
		`[198.51.100.5`,
		`198.51.100.5]`,
		`[198.51.100.5]`,
		`[2001:db8::1`,
		`2001:db8::1]`,
		`unknown`,
	}
	for _, raw := range invalid {
		if got := ForwardedIP(raw); got.IsValid() {
			t.Fatalf("ForwardedIP(%q) = %v, want invalid", raw, got)
		}
	}
}

func TestRequestAddrsFailClosedRapid(t *testing.T) {
	remote := netip.MustParseAddr("127.0.0.1")
	proxyHeaders := []string{
		"Via",
		"X-Forwarded-For",
		"X-Real-Ip",
		"X-Forwarded-Host",
		"X-Forwarded-Proto",
		"X-Forwarded-Port",
		"X-Forwarded-Server",
		"X-Forwarded-Prefix",
		"Forwarded",
	}

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 3).Draw(rt, "kind")
		r := httptest.NewRequest(http.MethodGet, "/admin", nil)

		switch kind {
		case 0:
			// Any proxy marker header with blank/comma values (optionally preceded by empty values)
			// must never fail open when no valid forwarding address is supplied.
			hdr := rapid.SampledFrom(proxyHeaders).Draw(rt, "header")
			leadingEmpty := rapid.IntRange(0, 2).Draw(rt, "leadingEmpty")
			for range leadingEmpty {
				r.Header.Add(hdr, "")
			}
			val := rapid.SampledFrom([]string{"", "   ", ",", " , ", "1.1 proxy", "https"}).Draw(rt, "val")
			r.Header.Add(hdr, val)
			if addrs, ok := RequestAddrs(r, remote); ok {
				rt.Fatalf("proxy header %s=%q failed open with addrs=%v", hdr, r.Header.Values(hdr), addrs)
			}

		case 1:
			// A quoted non-for Forwarded parameter containing ";for=127.0.0.1" must never inject an address.
			param := rapid.SampledFrom([]string{"host", "by", "proto"}).Draw(rt, "param")
			payload := rapid.SampledFrom([]string{
				"a;for=127.0.0.1",
				"a,for=127.0.0.1",
				`x\";for=127.0.0.1`,
			}).Draw(rt, "payload")
			r.Header.Set("Forwarded", param+`="`+payload+`"`)
			if addrs, ok := RequestAddrs(r, remote); ok {
				rt.Fatalf("quoted Forwarded %q failed open with addrs=%v", r.Header.Get("Forwarded"), addrs)
			}

		case 2:
			// Valid Forwarded elements with every hop specifying a valid for= IPv4 address always
			// extract remote followed by every hop's address in order.
			n := rapid.IntRange(1, 4).Draw(rt, "hops")
			var want []netip.Addr
			want = append(want, remote)
			var elems []string
			for i := range n {
				octet := rapid.IntRange(1, 254).Draw(rt, "octet")
				ip := netip.AddrFrom4([4]byte{198, 51, 100, byte(octet)})
				want = append(want, ip)
				quoted := rapid.Bool().Draw(rt, "quoted")
				token := ip.String()
				if quoted {
					token = `"` + token + `"`
				}
				if i%2 == 0 {
					elems = append(elems, `for=`+token+`;host="h;for=203.0.113.9,z"`)
				} else {
					elems = append(elems, `proto=https;for=`+token)
				}
			}
			for _, e := range elems {
				r.Header.Add("Forwarded", e)
			}
			addrs, ok := RequestAddrs(r, remote)
			if !ok {
				rt.Fatalf("valid Forwarded %v rejected", elems)
			}
			if len(addrs) != len(want) {
				rt.Fatalf("addrs=%v, want %v", addrs, want)
			}
			for i := range want {
				if addrs[i] != want[i] {
					rt.Fatalf("addrs[%d]=%v, want %v", i, addrs[i], want[i])
				}
			}

		case 3:
			// Absence of all forwarding headers returns [remote], true.
			addrs, ok := RequestAddrs(r, remote)
			if !ok || len(addrs) != 1 || addrs[0] != remote {
				rt.Fatalf("direct request = (%v, %v), want ([%v], true)", addrs, ok, remote)
			}
		}
	})
}
