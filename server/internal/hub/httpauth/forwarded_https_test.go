package httpauth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestForwardedHTTPSUsesRightmostProxyEntryAndStrictQuotes(t *testing.T) {
	cases := []struct {
		name      string
		xfp       []string
		forwarded []string
		want      bool
	}{
		{
			name: "spoofed leftmost X-Forwarded-Proto rejected",
			xfp:  []string{"https, http"},
			want: false,
		},
		{
			name: "spoofed earlier X-Forwarded-Proto header rejected",
			xfp:  []string{"https", "http"},
			want: false,
		},
		{
			name: "rightmost comma X-Forwarded-Proto https accepted",
			xfp:  []string{"http, https"},
			want: true,
		},
		{
			name: "rightmost X-Forwarded-Proto header https accepted",
			xfp:  []string{"http", "https"},
			want: true,
		},
		{
			name: "trailing empty X-Forwarded-Proto entry rejected",
			xfp:  []string{"https, "},
			want: false,
		},
		{
			name:      "empty X-Forwarded-Proto falls back to Forwarded",
			xfp:       []string{""},
			forwarded: []string{"proto=https"},
			want:      true,
		},
		{
			name:      "spoofed leftmost Forwarded element rejected",
			forwarded: []string{"proto=https, proto=http"},
			want:      false,
		},
		{
			name:      "spoofed earlier Forwarded header rejected",
			forwarded: []string{"proto=https", "proto=http"},
			want:      false,
		},
		{
			name:      "rightmost Forwarded element without proto does not fall back",
			forwarded: []string{"proto=https", "for=192.0.2.1"},
			want:      false,
		},
		{
			name:      "rightmost Forwarded element with quoted https accepted",
			forwarded: []string{"proto=http", `for=192.0.2.1;proto="https"`},
			want:      true,
		},
		{
			name:      "quoted comma inside Forwarded parameter ignored when splitting hops",
			forwarded: []string{`proto=http, by="edge,1";proto=https`},
			want:      true,
		},
		{
			name:      "quoted semicolon inside Forwarded parameter ignored when splitting params",
			forwarded: []string{`by="edge;proto=http";proto=https`},
			want:      true,
		},
		{
			name:      "rightmost X-Forwarded-Proto http overrides Forwarded https",
			xfp:       []string{"https, http"},
			forwarded: []string{"proto=https"},
			want:      false,
		},
		{
			name:      "unterminated quote cannot swallow proxy-appended http hop",
			forwarded: []string{`proto=https;by="x, for=198.51.100.2;proto=http`},
			want:      false,
		},
		{
			name:      "unterminated quote after proto fails closed",
			forwarded: []string{`proto=https;by="unterminated`},
			want:      false,
		},
		{
			name:      "unterminated quote in proto value fails closed",
			forwarded: []string{`for=203.0.113.1;proto="https`},
			want:      false,
		},
		{
			name:      "trailing backslash escape in quoted parameter fails closed",
			forwarded: []string{`proto=https;by="abc\`},
			want:      false,
		},
		{
			name:      "unterminated quote in earlier Forwarded header fails closed",
			forwarded: []string{`by="unterminated`, "proto=https"},
			want:      false,
		},
		{
			name:      "stray trailing characters after quoted proto fail closed",
			forwarded: []string{`proto="https"extra`},
			want:      false,
		},
		{
			name:      "stray trailing quote on unquoted proto fails closed",
			forwarded: []string{`proto=https"`},
			want:      false,
		},
		{
			name:      "double-quoted proto fails closed",
			forwarded: []string{`proto=""https""`},
			want:      false,
		},
		{
			name:      "duplicate proto parameters in rightmost element fail closed",
			forwarded: []string{"proto=https;proto=http"},
			want:      false,
		},
		{
			name:      "duplicate https proto parameters in rightmost element fail closed",
			forwarded: []string{"proto=https;proto=https"},
			want:      false,
		},
		{
			name:      "escaped quoted-pair in quoted proto value accepted",
			forwarded: []string{`for=192.0.2.1;proto="http\s"`},
			want:      true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://hub.example/api/v1/auth/password/state", nil)
			if tc.xfp != nil {
				req.Header["X-Forwarded-Proto"] = append([]string(nil), tc.xfp...)
			}
			if tc.forwarded != nil {
				req.Header["Forwarded"] = append([]string(nil), tc.forwarded...)
			}
			if got := ForwardedHTTPS(req); got != tc.want {
				t.Fatalf("ForwardedHTTPS() = %v, want %v (X-Forwarded-Proto=%q Forwarded=%q)", got, tc.want, tc.xfp, tc.forwarded)
			}
		})
	}
}

func TestForwardedHTTPSProperty(t *testing.T) {
	t.Run("x_forwarded_proto_uses_only_rightmost_hop", func(t *testing.T) {
		schemeGen := rapid.SampledFrom([]string{"https", "HTTPS", "http", "HTTP", "ws", ""})
		rapid.Check(t, func(rt *rapid.T) {
			n := rapid.IntRange(1, 5).Draw(rt, "hops")
			hops := make([]string, n)
			for i := range hops {
				hops[i] = schemeGen.Draw(rt, "hop")
			}
			rightmost := rapid.SampledFrom([]string{"https", "HTTPS", "http", "ws", ""}).Draw(rt, "rightmost")
			hops = append(hops, rightmost)

			req := httptest.NewRequest(http.MethodGet, "http://hub.example/api/v1/auth/password/state", nil)
			if rapid.Bool().Draw(rt, "commaJoined") {
				req.Header["X-Forwarded-Proto"] = []string{strings.Join(hops, ", ")}
			} else {
				req.Header["X-Forwarded-Proto"] = hops
			}
			if rapid.Bool().Draw(rt, "withForwardedHTTPS") {
				req.Header.Set("Forwarded", "proto=https")
			}

			// Determine expected value according to rightmost non-empty header's last comma token.
			want := false
			foundNonEmpty := false
			for i := len(req.Header["X-Forwarded-Proto"]) - 1; i >= 0; i-- {
				v := strings.TrimSpace(req.Header["X-Forwarded-Proto"][i])
				if v == "" {
					continue
				}
				foundNonEmpty = true
				last := v
				if comma := strings.LastIndexByte(v, ','); comma >= 0 {
					last = strings.TrimSpace(v[comma+1:])
				}
				want = strings.EqualFold(last, "https")
				break
			}
			if !foundNonEmpty && req.Header.Get("Forwarded") == "proto=https" {
				want = true
			}
			if got := ForwardedHTTPS(req); got != want {
				rt.Fatalf("ForwardedHTTPS(%v) = %v, want %v", req.Header["X-Forwarded-Proto"], got, want)
			}
		})
	})

	t.Run("forwarded_rightmost_and_malformed_quotes_fail_closed", func(t *testing.T) {
		tokenGen := rapid.StringMatching(`[a-z0-9._-]{1,8}`)
		rapid.Check(t, func(rt *rapid.T) {
			spoofCount := rapid.IntRange(0, 3).Draw(rt, "spoofCount")
			var elems []string
			for range spoofCount {
				elems = append(elems, fmt.Sprintf(`for=%s;proto=https`, tokenGen.Draw(rt, "spoofFor")))
			}
			unterminated := rapid.Bool().Draw(rt, "unterminated")
			duplicateProto := rapid.Bool().Draw(rt, "duplicateProto")
			rightHTTPS := rapid.Bool().Draw(rt, "rightHTTPS")
			quotedProto := rapid.Bool().Draw(rt, "quotedProto")

			if unterminated {
				// Client injects an unclosed quote before proxy appends its element.
				spoof := fmt.Sprintf(`proto=https;by="%s`, tokenGen.Draw(rt, "unclosed"))
				elems = append(elems, spoof)
			}
			rightScheme := "http"
			if rightHTTPS {
				rightScheme = "https"
			}
			protoExpr := "proto=" + rightScheme
			if quotedProto {
				protoExpr = fmt.Sprintf(`proto="%s"`, rightScheme)
			}
			byVal := fmt.Sprintf(`"%s,%s;%s"`, tokenGen.Draw(rt, "byA"), tokenGen.Draw(rt, "byB"), tokenGen.Draw(rt, "byC"))
			rightElem := fmt.Sprintf(`by=%s;%s`, byVal, protoExpr)
			if duplicateProto {
				rightElem += ";proto=" + rapid.SampledFrom([]string{"http", "https"}).Draw(rt, "dupProto")
			}
			elems = append(elems, rightElem)

			req := httptest.NewRequest(http.MethodGet, "http://hub.example/api/v1/auth/password/state", nil)
			req.Header["Forwarded"] = []string{strings.Join(elems, ", ")}

			want := rightHTTPS && !unterminated && !duplicateProto
			if got := ForwardedHTTPS(req); got != want {
				rt.Fatalf("ForwardedHTTPS(%q) = %v, want %v", req.Header["Forwarded"][0], got, want)
			}
		})
	})
}
