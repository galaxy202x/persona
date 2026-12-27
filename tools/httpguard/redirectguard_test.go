package httpguard

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// redirectGuardScanSources is a test helper around the cross-file scanner.
func redirectGuardScanSources(t *testing.T, sources map[string]string) []Finding {
	t.Helper()
	findings, err := RedirectGuardScanSources(sources)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return findings
}

func redirectGuardHasKind(findings []Finding, kind FindingKind) bool {
	for _, f := range findings {
		if f.Kind == kind {
			return true
		}
	}
	return false
}

// TestRedirectGuardBaselineConstants pins the baseline file name/path so the
// ratchet and `git show` base comparison agree.
func TestRedirectGuardBaselineConstants(t *testing.T) {
	if RedirectGuardBaselineFilename != "insecure_redirect_baseline.json" {
		t.Fatalf("filename = %q", RedirectGuardBaselineFilename)
	}
	if want := "tools/httpguard/insecure_redirect_baseline.json"; RedirectGuardBaselinePath != want {
		t.Fatalf("path = %q, want %q", RedirectGuardBaselinePath, want)
	}
}

// TestRedirectGuardUnsafeCheckRedirectCopiesHeaders covers rule (a): copying
// sensitive headers inside a custom CheckRedirect without an origin/scheme
// guard or a direct ErrUseLastResponse return is reported.
func TestRedirectGuardUnsafeCheckRedirectCopiesHeaders(t *testing.T) {
	tests := []struct {
		name string
		src  string
	}{
		{
			name: "set authorization then return nil",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		req.Header.Set("Authorization", "Bearer secret")
		return nil
	}}
}`,
		},
		{
			name: "set cookie",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		req.Header.Set("Cookie", "a=b")
		return nil
	}}
}`,
		},
		{
			name: "range copy of prior headers",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		for k, v := range via[0].Header {
			req.Header[k] = v
		}
		return nil
	}}
}`,
		},
		{
			name: "replace header map from prior request",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		req.Header = via[len(via)-1].Header.Clone()
		return nil
	}}
}`,
		},
		{
			name: "map index write",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		req.Header["Authorization"] = []string{"Bearer secret"}
		return nil
	}}
}`,
		},
		{
			name: "assigned later to client.CheckRedirect",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	c := &http.Client{}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		req.Header.Set("X-Api-Key", "k")
		return nil
	}
	return c
}`,
		},
		{
			name: "named helper without validation",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: copyHeaders}
}
func copyHeaders(req *http.Request, via []*http.Request) error {
	req.Header.Set("Proxy-Authorization", "Basic x")
	return nil
}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": tt.src})
			if !redirectGuardHasKind(findings, RedirectGuardKindUnsafeCheckRedirect) {
				t.Fatalf("want unsafe_check_redirect finding, got %+v", findings)
			}
		})
	}
}

// TestRedirectGuardSafeCheckRedirectPolicies ensures the gate never flags the
// accepted protections: direct refusal, same-origin check, anti-downgrade
// check, the shared ext policy, and validated same-package helpers.
func TestRedirectGuardSafeCheckRedirectPolicies(t *testing.T) {
	tests := []struct {
		name string
		src  string
	}{
		{
			name: "direct ErrUseLastResponse",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}`,
		},
		{
			name: "same origin host and scheme then copy",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`,
		},
		{
			name: "scheme hostname and port comparison helper",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme ||
			req.URL.Hostname() != via[0].URL.Hostname() ||
			req.URL.Port() != via[0].URL.Port() {
			return http.ErrUseLastResponse
		}
		req.Header.Set("Authorization", "Bearer k")
		return nil
	}}
}`,
		},
		{
			name: "named validating helper",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: check}
}
func check(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
		return http.ErrUseLastResponse
	}
	req.Header.Set("X-Api-Key", "k")
	return nil
}`,
		},
		{
			name: "ext.SameOrigin helper guard",
			src: `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if !ext.SameOrigin(req.URL, via[0].URL) {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`,
		},
		{
			name: "ext.NewRedirectCheck local variable",
			src: `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func makeClient() *http.Client {
	check := ext.NewRedirectCheck(ext.RedirectPolicy{})
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if err := check(req, via); err != nil {
			return err
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`,
		},
		{
			name: "ext.NoRedirectCheck value",
			src: `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: ext.NoRedirectCheck}
}`,
		},
		{
			name: "named refusal function",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: noRedirect}
}
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": tt.src})
			for _, f := range findings {
				t.Fatalf("unexpected finding %s:%d %s: %s", f.File, f.Line, f.Kind, f.Detail)
			}
		})
	}
}

// TestRedirectGuardCustomAuthUnprotected covers rule (b): a custom credential
// header through a client without a safe policy.
func TestRedirectGuardCustomAuthUnprotected(t *testing.T) {
	headers := []string{
		"X-API-Key",
		"X-Auth-Token",
		"Private-Token",
		"Api-Key",
		"X-Access-Token",
		"X-Token",
	}
	for _, header := range headers {
		t.Run(header, func(t *testing.T) {
			src := `package p
import "net/http"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("` + header + `", "secret")
	c.Do(req)
}`
			findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
			if !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
				t.Fatalf("want custom_auth_unprotected for %s, got %+v", header, findings)
			}
		})
	}

	t.Run("default client", func(t *testing.T) {
		src := `package p
import "net/http"
func run() {
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "secret")
	http.DefaultClient.Do(req)
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("want finding for DefaultClient, got %+v", findings)
		}
	})

	t.Run("bare literal client", func(t *testing.T) {
		src := `package p
import "net/http"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "secret")
	c.Do(req)
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("want finding for bare client, got %+v", findings)
		}
	})
}

// TestRedirectGuardStdlibRetainedHeadersReported ensures the standard
// credential headers net/http copies to same-domain and subdomain redirect
// targets (without considering scheme or port) are covered by rule (b) when
// the client has no safe CheckRedirect. A verified same-origin guard still
// exempts them.
func TestRedirectGuardStdlibRetainedHeadersReported(t *testing.T) {
	for _, header := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		t.Run(header+" unprotected client", func(t *testing.T) {
			src := `package p
import "net/http"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("` + header + `", "secret")
	c.Do(req)
}`
			findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
			if !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
				t.Fatalf("%s must be reported for an unprotected client, got %+v", header, findings)
			}
		})

		t.Run(header+" safe same-origin guard", func(t *testing.T) {
			src := `package p
import "net/http"
func run() {
	c := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("` + header + `", "secret")
	c.Do(req)
}`
			if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
				t.Fatalf("verified origin guard must exempt %s, got %+v", header, findings)
			}
		})

		t.Run(header+" NoRedirectCheck", func(t *testing.T) {
			src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run() {
	c := &http.Client{CheckRedirect: ext.NoRedirectCheck}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("` + header + `", "secret")
	c.Do(req)
}`
			if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
				t.Fatalf("NoRedirectCheck must exempt %s, got %+v", header, findings)
			}
		})
	}
}

// TestRedirectGuardLoopbackExcluded covers static loopback URLs.
func TestRedirectGuardLoopbackExcluded(t *testing.T) {
	for _, raw := range []string{
		"http://127.0.0.1:8080/api",
		"http://[::1]:9000/",
		"http://localhost:9000/",
	} {
		src := `package p
import "net/http"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", "` + raw + `", nil)
	req.Header.Set("X-Api-Key", "secret")
	c.Do(req)
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("loopback %s must be excluded, got %+v", raw, findings)
		}
	}

	// A non-loopback documentation host (RFC 5737) must still be reported.
	src := `package p
import "net/http"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", "http://203.0.113.5:9000/", nil)
	req.Header.Set("X-Api-Key", "secret")
	c.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("private non-loopback host must be reported, got %+v", findings)
	}
}

// TestRedirectGuardStaticLoopbackConstant resolves a package constant URL.
func TestRedirectGuardStaticLoopbackConstant(t *testing.T) {
	files := map[string]string{
		"ext/x/a.go": `package p
import "net/http"
const host = "http://localhost:9000"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", host+"/x", nil)
	req.Header.Set("X-Api-Key", "secret")
	c.Do(req)
}`,
	}
	if findings := redirectGuardScanSources(t, files); redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("constant loopback URL must be excluded, got %+v", findings)
	}
}

// TestRedirectGuardCrossFileStructFieldAndConstructor exercises package-level
// aggregation across files: the http.Client field and its constructor.
func TestRedirectGuardCrossFileStructFieldAndConstructor(t *testing.T) {
	t.Run("guarded constructor in another file", func(t *testing.T) {
		files := map[string]string{
			"ext/x/client.go": `package p
import "net/http"
type client struct{ http *http.Client }
func newClient() *client {
	return &client{http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}`,
			"ext/x/api.go": `package p
import "net/http"
func (c *client) run() {
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.http.Do(req)
}`,
		}
		findings := redirectGuardScanSources(t, files)
		if len(findings) != 0 {
			t.Fatalf("guarded cross-file field must not be flagged: %+v", findings)
		}
	})

	t.Run("unguarded constructor in another file", func(t *testing.T) {
		files := map[string]string{
			"ext/x/client.go": `package p
import "net/http"
type client struct{ http *http.Client }
func newClient() *client { return &client{http: &http.Client{}} }`,
			"ext/x/api.go": `package p
import "net/http"
func (c *client) run() {
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.http.Do(req)
}`,
		}
		findings := redirectGuardScanSources(t, files)
		if !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("unguarded cross-file field must be flagged, got %+v", findings)
		}
	})

	t.Run("constructor call returning guarded client", func(t *testing.T) {
		files := map[string]string{
			"ext/x/client.go": `package p
import "net/http"
func newHC() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}`,
			"ext/x/api.go": `package p
import "net/http"
func run() {
	cl := newHC()
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	cl.Do(req)
}`,
		}
		if findings := redirectGuardScanSources(t, files); len(findings) != 0 {
			t.Fatalf("constructor-returned guarded client must pass: %+v", findings)
		}
	})

	t.Run("ext safe constructor", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run() {
	cl := ext.NewSafeHTTPClient(30)
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	cl.Do(req)
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("ext.NewSafeHTTPClient must pass: %+v", findings)
		}
	})
}

// TestRedirectGuardBranchMerge ensures a guard on only one branch (missing
// else) is not treated as safe after the merge, while guards on both paths are.
func TestRedirectGuardBranchMerge(t *testing.T) {
	unguarded := `package p
import "net/http"
func run(flag bool) {
	cl := &http.Client{}
	if flag {
		cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	cl.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": unguarded}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("missing else branch must not whitelist the client, got %+v", findings)
	}

	bothSafe := `package p
import "net/http"
func run(flag bool) {
	cl := &http.Client{}
	if flag {
		cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	} else {
		cl.CheckRedirect = noRedirect
	}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	cl.Do(req)
}
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": bothSafe}); len(findings) != 0 {
		t.Fatalf("safe policy on both branches must pass: %+v", findings)
	}
}

// TestRedirectGuardClosureIsolation ensures a closure is analyzed with its own
// scope and does not leak local state back to the outer function.
func TestRedirectGuardClosureIsolation(t *testing.T) {
	src := `package p
import "net/http"
func run() {
	c := &http.Client{}
	go func() {
		req, _ := http.NewRequest("GET", "https://example.com", nil)
		req.Header.Set("X-Api-Key", "k")
		c.Do(req)
	}()
}`
	findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
	if !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("closure Do sink must be analyzed, got %+v", findings)
	}
}

// TestRedirectGuardImportAliasesAndShadowing covers explicit aliases, dot
// imports, and a local variable shadowing the net/http package name.
func TestRedirectGuardImportAliasesAndShadowing(t *testing.T) {
	alias := `package p
import h "net/http"
func run() {
	http := 1
	_ = http
	req, _ := h.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Token", "k")
	h.DefaultClient.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": alias}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("aliased import with local shadow must still resolve, got %+v", findings)
	}

	dot := `package p
import . "net/http"
func run() {
	c := &Client{}
	req, _ := NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Token", "k")
	c.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": dot}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("dot import must resolve, got %+v", findings)
	}
}

// TestRedirectGuardBaselineMergeRefusesRaise verifies the shrink-only update
// rule.
func TestRedirectGuardBaselineMergeRefusesRaise(t *testing.T) {
	prev := map[string]int{"extensions/x/a.go": 1}
	if _, err := redirectGuardMergeBaseline(prev, map[string]int{"extensions/x/a.go": 2}); err == nil {
		t.Fatal("expected raised count to be refused")
	}
	if _, err := redirectGuardMergeBaseline(prev, map[string]int{"extensions/x/b.go": 1}); err == nil {
		t.Fatal("expected a new finding-bearing file to be refused")
	}
	merged, err := redirectGuardMergeBaseline(prev, map[string]int{"extensions/x/a.go": 0})
	if err != nil {
		t.Fatalf("lowering count must be allowed: %v", err)
	}
	if merged["extensions/x/a.go"] != 0 {
		t.Fatalf("merged = %v", merged)
	}
}

// TestRedirectGuardCrossFileLoopbackConstant resolves a loopback URL constant
// defined in a sibling file through transitive string concatenation.
func TestRedirectGuardCrossFileLoopbackConstant(t *testing.T) {
	files := map[string]string{
		"ext/x/const.go": `package p
const scheme = "http://"
const host = "localhost:9000"
const baseURL = scheme + host
`,
		"ext/x/api.go": `package p
import "net/http"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", baseURL+"/x", nil)
	req.Header.Set("X-Api-Key", "secret")
	c.Do(req)
}`,
	}
	if findings := redirectGuardScanSources(t, files); redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("cross-file constant loopback URL must be excluded, got %+v", findings)
	}
}

// TestRedirectGuardValueReceiverResolvesField ensures value receivers resolve
// the same-package http.Client field as pointer receivers do.
func TestRedirectGuardValueReceiverResolvesField(t *testing.T) {
	files := map[string]string{
		"ext/x/client.go": `package p
import "net/http"
type client struct{ http *http.Client }
func newClient() client {
	return client{http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}`,
		"ext/x/api.go": `package p
import "net/http"
func (c client) run() {
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.http.Do(req)
}`,
	}
	if findings := redirectGuardScanSources(t, files); len(findings) != 0 {
		t.Fatalf("value receiver field must resolve as guarded: %+v", findings)
	}
}

// redirectGuardLineOf returns the 1-based line of the first source line
// containing needle.
func redirectGuardLineOf(src, needle string) int {
	for i, line := range strings.Split(src, "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	return -1
}

// TestRedirectGuardOriginGuardOrdering pins the P1-1a rework: a scheme-only
// HTTPS check is not an origin guard, the copy must not precede the guard, and
// a copy on the reject branch is still flagged. Host comparisons (including
// strings.EqualFold) before the copy stay accepted.
func TestRedirectGuardOriginGuardOrdering(t *testing.T) {
	unsafe := []struct {
		name   string
		src    string
		needle string
	}{
		{
			name: "scheme only https is insufficient",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`,
			needle: `req.Header.Set("X-Api-Key", "k")`,
		},
		{
			name: "copy before host check",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		req.Header.Set("X-Api-Key", "k")
		if req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		return nil
	}}
}`,
			needle: `req.Header.Set("X-Api-Key", "k")`,
		},
		{
			name: "copy on the reject branch",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Host != via[0].URL.Host {
			req.Header.Set("X-Api-Key", "evil")
			return http.ErrUseLastResponse
		}
		return nil
	}}
}`,
			needle: `req.Header.Set("X-Api-Key", "evil")`,
		},
		{
			name: "inverted equality return does not protect later copy",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Host == via[0].URL.Host {
			return nil
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`,
			needle: `req.Header.Set("X-Api-Key", "k")`,
		},
		{
			name: "host only check without scheme is insufficient",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Token", "k")
		return nil
	}}
}`,
			needle: `req.Header.Set("X-Token", "k")`,
		},
		{
			name: "hostname only check without scheme or port is insufficient",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Hostname() != via[0].URL.Hostname() {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Token", "k")
		return nil
	}}
}`,
			needle: `req.Header.Set("X-Token", "k")`,
		},
		{
			name: "scheme and hostname check without port is insufficient",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Hostname() != via[0].URL.Hostname() {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Token", "k")
		return nil
	}}
}`,
			needle: `req.Header.Set("X-Token", "k")`,
		},
		{
			name: "EqualFold host only check without scheme is insufficient",
			src: `package p
import (
	"net/http"
	"strings"
)
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if !strings.EqualFold(req.URL.Hostname(), via[0].URL.Hostname()) {
			return http.ErrUseLastResponse
		}
		req.Header.Set("Authorization", "k")
		return nil
	}}
}`,
			needle: `req.Header.Set("Authorization", "k")`,
		},
	}
	for _, tt := range unsafe {
		t.Run(tt.name, func(t *testing.T) {
			findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": tt.src})
			var got *Finding
			for i := range findings {
				if findings[i].Kind == RedirectGuardKindUnsafeCheckRedirect {
					got = &findings[i]
					break
				}
			}
			if got == nil {
				t.Fatalf("want unsafe_check_redirect, got %+v", findings)
			}
			if want := redirectGuardLineOf(tt.src, tt.needle); got.Line != want {
				t.Fatalf("finding line = %d, want copy line %d: %+v", got.Line, want, got)
			}
		})
	}

	safe := []struct {
		name string
		src  string
	}{
		{
			name: "scheme and host check then copy",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Token", "k")
		return nil
	}}
}`,
		},
		{
			name: "scheme and EqualFold hostport check then copy",
			src: `package p
import (
	"net/http"
	"strings"
)
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme ||
			!strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			return http.ErrUseLastResponse
		}
		req.Header.Set("Authorization", "k")
		return nil
	}}
}`,
		},
		{
			name: "equality match branch with rejecting else",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme == via[0].URL.Scheme && req.URL.Host == via[0].URL.Host {
			req.Header.Set("Authorization", "k")
		} else {
			return http.ErrUseLastResponse
		}
		return nil
	}}
}`,
		},
	}
	for _, tt := range safe {
		t.Run(tt.name, func(t *testing.T) {
			if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": tt.src}); len(findings) != 0 {
				t.Fatalf("host guard before copy must pass, got %+v", findings)
			}
		})
	}
}

// TestRedirectGuardCallbackCustomVendorHeaders ensures the callback sensitive
// set reuses the custom-auth predicate, including vendor token/auth headers.
func TestRedirectGuardCallbackCustomVendorHeaders(t *testing.T) {
	for _, header := range []string{"X-Token", "X-Emby-Token", "X-Sentry-Auth"} {
		src := `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		req.Header.Set("` + header + `", "k")
		return nil
	}}
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if !redirectGuardHasKind(findings, RedirectGuardKindUnsafeCheckRedirect) {
			t.Fatalf("header %s must be reported in a callback, got %+v", header, findings)
		}
	}
}

// TestRedirectGuardNamedCallbackAttributedToDeclaringFile ensures a named
// CheckRedirect callback declared in another file is reported with that
// file's path and line, not the file that references it.
func TestRedirectGuardNamedCallbackAttributedToDeclaringFile(t *testing.T) {
	files := map[string]string{
		"ext/x/client.go": `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: copyHeaders}
}`,
		"ext/x/helper.go": `package p
import "net/http"
func copyHeaders(req *http.Request, via []*http.Request) error {
	req.Header.Set("X-Api-Key", "k")
	return nil
}`,
	}
	findings := redirectGuardScanSources(t, files)
	var got *Finding
	for i := range findings {
		if findings[i].Kind == RedirectGuardKindUnsafeCheckRedirect {
			got = &findings[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("want named-callback finding, got %+v", findings)
	}
	if got.File != "ext/x/helper.go" {
		t.Fatalf("file = %q, want ext/x/helper.go", got.File)
	}
	wantLine := redirectGuardLineOf(files["ext/x/helper.go"], `req.Header.Set("X-Api-Key"`)
	if got.Line != wantLine {
		t.Fatalf("line = %d, want %d", got.Line, wantLine)
	}
}

// TestRedirectGuardStructFieldsDisambiguatedByReceiver covers P1-3: two
// structs declaring the same httpClient field are resolved through the
// method receiver type, so a guarded one stays clean and the unguarded one is
// reported at its own sink.
func TestRedirectGuardStructFieldsDisambiguatedByReceiver(t *testing.T) {
	files := map[string]string{
		"ext/x/client.go": `package p
import "net/http"

type guardedClient struct{ httpClient *http.Client }
type unguardedClient struct{ httpClient *http.Client }

func newGuarded() *guardedClient {
	return &guardedClient{httpClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}}
}

func newUnguarded() *unguardedClient {
	return &unguardedClient{httpClient: &http.Client{}}
}`,
		"ext/x/api.go": `package p
import "net/http"

func (g *guardedClient) run() {
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	g.httpClient.Do(req)
}

func (u *unguardedClient) run() {
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	u.httpClient.Do(req)
}`,
	}
	findings := redirectGuardScanSources(t, files)
	if len(findings) != 1 {
		t.Fatalf("want exactly one finding for the unguarded receiver, got %+v", findings)
	}
	wantLine := redirectGuardLineOf(files["ext/x/api.go"], "u.httpClient.Do(req)")
	if findings[0].Line != wantLine {
		t.Fatalf("finding line = %d, want unguarded sink line %d (%+v)", findings[0].Line, wantLine, findings[0])
	}
}

// TestRedirectGuardIfMergeImplicitElse covers P1-4: a guard installed only on
// the if branch must not make the client safe after the merge, and resetting
// CheckRedirect to nil on one branch after an earlier safe assignment must
// merge back to unsafe rather than unknown.
func TestRedirectGuardIfMergeImplicitElse(t *testing.T) {
	guardOnly := `package p
import "net/http"
func run(flag bool) {
	cl := &http.Client{}
	if flag {
		cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	cl.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": guardOnly}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("guard only in then branch must not whitelist the client, got %+v", findings)
	}

	resetInBranch := `package p
import "net/http"
func run(flag bool) {
	cl := &http.Client{}
	cl.CheckRedirect = noRedirect
	if flag {
		cl.CheckRedirect = nil
	}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	cl.Do(req)
}
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": resetInBranch}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("nil CheckRedirect on one branch must merge to unsafe, got %+v", findings)
	}
}

// TestRedirectGuardSwitchCasesIndependent covers P1-4: each case is analyzed
// from the same pre-switch snapshot and a missing default keeps the
// pre-switch state possible.
func TestRedirectGuardSwitchCasesIndependent(t *testing.T) {
	oneCaseGuard := `package p
import "net/http"
func run(n int) {
	cl := &http.Client{}
	switch n {
	case 1:
		cl.CheckRedirect = noRedirect
	case 2:
		cl.CheckRedirect = noRedirect
	}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	cl.Do(req)
}
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": oneCaseGuard}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("switch without default must keep the unguarded path, got %+v", findings)
	}

	allGuarded := `package p
import "net/http"
func run(n int) {
	cl := &http.Client{}
	switch n {
	case 1:
		cl.CheckRedirect = noRedirect
	default:
		cl.CheckRedirect = noRedirect
	}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	cl.Do(req)
}
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": allGuarded}); len(findings) != 0 {
		t.Fatalf("safe policy on every case and default must pass, got %+v", findings)
	}
}

// TestRedirectGuardReassignmentClearsStaleState covers P2-5: reassigning a
// tracked client/request to an unresolvable value drops the old verdict.
func TestRedirectGuardReassignmentClearsStaleState(t *testing.T) {
	pf := &redirectGuardFile{
		rel:  "ext/x/a.go",
		dir:  "ext/x",
		pkg:  "p",
		file: &ast.File{Name: &ast.Ident{Name: "p"}},
		imp:  redirectGuardImportInfo{aliases: map[string]bool{"http": true}},
	}
	pkg := redirectGuardBuildPkg([]*redirectGuardFile{pf})
	an := redirectGuardNewAnalyzer(pf, pkg)
	flow := redirectGuardNewFlow()
	flow.clients["cl"] = &redirectGuardClientVal{safety: redirectGuardSafe}
	flow.reqs["req"] = &redirectGuardReqVal{headers: map[string]int{"x-api-key": 1}}

	unknownCall := func(name string) ast.Expr {
		return &ast.CallExpr{Fun: &ast.Ident{Name: name}}
	}
	an.bindLHS(&ast.Ident{Name: "cl"}, unknownCall("buildClient"), token.ASSIGN, flow)
	an.bindLHS(&ast.Ident{Name: "req"}, unknownCall("nextRequest"), token.ASSIGN, flow)

	if _, ok := flow.clients["cl"]; ok {
		t.Fatal("stale client verdict must be cleared on unknown reassignment")
	}
	if _, ok := flow.reqs["req"]; ok {
		t.Fatal("stale request headers must be cleared on unknown reassignment")
	}

	// End-to-end: a request re-derived from an unknown helper must not inherit
	// the headers the previous request carried.
	src := `package p
import "net/http"
func run() {
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	req = nextRequest()
	c := &http.Client{}
	c.Do(req)
}
func nextRequest() *http.Request { return nil }`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
		t.Fatalf("reassigned unknown request must not inherit stale headers, got %+v", findings)
	}
}

// TestRedirectGuardDotImportDefaultClient covers P2-5: a dot-imported
// http.DefaultClient is resolved without a package qualifier.
func TestRedirectGuardDotImportDefaultClient(t *testing.T) {
	src := `package p
import . "net/http"
func run() {
	req, _ := NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	DefaultClient.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("dot-imported DefaultClient must be flagged, got %+v", findings)
	}
}

// TestRedirectGuardHeaderNameConstant covers P2-5: the header name may come
// from a package string constant.
func TestRedirectGuardHeaderNameConstant(t *testing.T) {
	src := `package p
import "net/http"
const apiKeyHeader = "X-Api-Key"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set(apiKeyHeader, "secret")
	c.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("constant header name must resolve, got %+v", findings)
	}
}

// TestRedirectGuardAmbiguousConstantIgnored covers P2-5: a package constant
// declared twice is treated as ambiguous instead of guessing a value, so a
// URL that only looks loopback cannot be exempted.
func TestRedirectGuardAmbiguousConstantIgnored(t *testing.T) {
	files := map[string]string{
		"ext/x/a.go": `package p
const apiBase = "http://localhost:9000"
`,
		"ext/x/b.go": `package p
const apiBase = "http://localhost:9001"
`,
		"ext/x/api.go": `package p
import "net/http"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", apiBase+"/x", nil)
	req.Header.Set("X-Api-Key", "secret")
	c.Do(req)
}`,
	}
	if findings := redirectGuardScanSources(t, files); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("ambiguous URL constant must not grant loopback exemption, got %+v", findings)
	}
}

// TestRedirectGuardReviewFindings covers the ma-review P1/P2 items:
// permissive ext policies, checks that do not control the redirect,
// mismatched URL components, and constructor return aggregation.
func TestRedirectGuardReviewFindings(t *testing.T) {
	t.Run("permissive NewRedirectCheck is not safe", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run() {
	c := &http.Client{CheckRedirect: ext.NewRedirectCheck(ext.RedirectPolicy{
		AllowCrossOrigin: true,
	})}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.Do(req)
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("AllowCrossOrigin policy without CheckTarget must not be safe, got %+v", findings)
		}
	})

	t.Run("positional permissive policy literal is not safe", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run() {
	c := &http.Client{CheckRedirect: ext.NewRedirectCheck(ext.RedirectPolicy{10, true, true, nil, nil, nil})}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.Do(req)
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("positional AllowCrossOrigin policy must be inspected, got %+v", findings)
		}
	})

	t.Run("default NewRedirectCheck policy is safe", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run() {
	c := &http.Client{CheckRedirect: ext.NewRedirectCheck(ext.RedirectPolicy{})}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.Do(req)
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("default-deny policy must be safe, got %+v", findings)
		}
	})

	t.Run("permissive policy with same-origin CheckTarget is safe", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run() {
	c := &http.Client{CheckRedirect: ext.NewRedirectCheck(ext.RedirectPolicy{
		AllowCrossOrigin: true,
		CheckTarget: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
				return http.ErrUseLastResponse
			}
			return nil
		},
	})}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.Do(req)
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("same-origin CheckTarget must make the policy safe, got %+v", findings)
		}
	})

	t.Run("mere comparison does not guard a later copy", func(t *testing.T) {
		src := `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		_ = req.URL.Host == via[0].URL.Host
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if !redirectGuardHasKind(findings, RedirectGuardKindUnsafeCheckRedirect) {
			t.Fatalf("unused comparison must not whitelist the copy, got %+v", findings)
		}
	})

	t.Run("mismatched URL components are not an origin check", func(t *testing.T) {
		src := `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Host == via[0].URL.Scheme {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if !redirectGuardHasKind(findings, RedirectGuardKindUnsafeCheckRedirect) {
			t.Fatalf("Host == Scheme comparison must not count, got %+v", findings)
		}
	})

	t.Run("constructor unknown return prevents safe aggregate", func(t *testing.T) {
		src := `package p
import "net/http"
func newClient(flag bool, param *http.Client) *http.Client {
	if flag {
		return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	return param
}`
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "ext/x/a.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		pf := &redirectGuardFile{rel: "ext/x/a.go", dir: "ext/x", pkg: "p", fset: fset, file: file, imp: redirectGuardParseImports(file)}
		pkg := redirectGuardBuildPkg([]*redirectGuardFile{pf})
		fn := pkg.funcs["newClient"]
		if fn == nil {
			t.Fatal("newClient not indexed")
		}
		if got := pkg.resolveFuncSafety("newClient", pf, map[string]bool{}); got != redirectGuardUnknown {
			t.Fatalf("mixed safe/unknown returns must aggregate unknown, got %v", got)
		}
	})

	t.Run("constructor missing return still flags despite a safe branch", func(t *testing.T) {
		files := map[string]string{
			"ext/x/client.go": `package p
import "net/http"
func newClient(flag bool) *http.Client {
	if flag {
		return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &http.Client{}
}`,
			"ext/x/api.go": `package p
import "net/http"
func run(flag bool) {
	c := newClient(flag)
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.Do(req)
}`,
		}
		if findings := redirectGuardScanSources(t, files); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("a missing return branch must not be masked by a safe branch, got %+v", findings)
		}
	})
}

// redirectGuardParseFirstFuncBody parses src and returns the body of the
// first function declaration for white-box predicate tests.
func redirectGuardParseFirstFuncBody(t *testing.T, src string) *ast.BlockStmt {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "ext/x/a.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			return fn.Body
		}
	}
	t.Fatal("no function body")
	return nil
}

// TestRedirectGuardRound2Termination pins the reject-termination predicate:
// a single-arm conditional return is not unconditional, and `return nil`
// permits the redirect rather than rejecting it.
func TestRedirectGuardRound2Termination(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want bool
	}{
		{"direct error return", `package p
func f(err error) { return err }`, true},
		{"nil return does not reject", `package p
func f() { return nil }`, false},
		{"single arm if without else", `package p
func f(x bool, err error) { if x { return err } }`, false},
		{"both arms return", `package p
func f(x bool, err, err2 error) { if x { return err } else { return err2 } }`, true},
		{"single arm if then nil return", `package p
func f(x bool, err error) { if x { return err }; return nil }`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := redirectGuardParseFirstFuncBody(t, tc.src)
			if got := redirectGuardBlockReturns(body); got != tc.want {
				t.Fatalf("blockReturns = %v, want %v", got, tc.want)
			}
		})
	}

	// End-to-end: an origin mismatch branch that returns nil is not a guard.
	src := `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Host != via[0].URL.Host {
			return nil
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); !redirectGuardHasKind(findings, RedirectGuardKindUnsafeCheckRedirect) {
		t.Fatalf("return nil on mismatch must not whitelist the copy, got %+v", findings)
	}

	// `if err := check(); err == nil { return nil }` also permits the
	// redirect on the success path and must not dominate the copy.
	errSrc := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func makeClient() *http.Client {
	check := ext.NewRedirectCheck(ext.RedirectPolicy{})
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if err := check(req, via); err == nil {
			return nil
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": errSrc}); !redirectGuardHasKind(findings, RedirectGuardKindUnsafeCheckRedirect) {
		t.Fatalf("err==nil return must not be an aborting guard, got %+v", findings)
	}
}

// TestRedirectGuardRound2ConditionComposition pins the && / || polarity
// rules for origin guards.
func TestRedirectGuardRound2ConditionComposition(t *testing.T) {
	unsafe := []struct {
		name string
		src  string
	}{
		{
			name: "mismatch AND other condition is not a reject guard",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Host != via[0].URL.Host && req.URL.Scheme == "https" {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`,
		},
		{
			name: "same-origin OR other condition is not a match guard",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Host == via[0].URL.Host || req.URL.Scheme == "https" {
			req.Header.Set("X-Api-Key", "k")
		} else {
			return http.ErrUseLastResponse
		}
		return nil
	}}
}`,
		},
	}
	for _, tc := range unsafe {
		t.Run(tc.name, func(t *testing.T) {
			findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": tc.src})
			if !redirectGuardHasKind(findings, RedirectGuardKindUnsafeCheckRedirect) {
				t.Fatalf("expected unsafe_check_redirect, got %+v", findings)
			}
		})
	}
}

// TestRedirectGuardRound2GuardedLoops ensures copies in a range header or a
// for-init/post after an effective origin guard are not reported again.
func TestRedirectGuardRound2GuardedLoops(t *testing.T) {
	guardedRange := `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		for _, h := range via[0].Header {
			req.Header.Set(h, "x")
		}
		return nil
	}}
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": guardedRange}); len(findings) != 0 {
		t.Fatalf("range after origin guard must pass, got %+v", findings)
	}

	guardedFor := `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		for req.Header.Set("X-Api-Key", "k"); false; req.Header.Set("X-Token", "z") {
			_ = via
		}
		return nil
	}}
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": guardedFor}); len(findings) != 0 {
		t.Fatalf("for-init/post after origin guard must pass, got %+v", findings)
	}
}

// TestRedirectGuardRound2MergeFlowsSafeBranch ensures all-safe branches keep
// Safe instead of being seeded with Unknown.
func TestRedirectGuardRound2MergeFlowsSafeBranch(t *testing.T) {
	pf := &redirectGuardFile{
		rel:  "ext/x/a.go",
		dir:  "ext/x",
		pkg:  "p",
		file: &ast.File{Name: &ast.Ident{Name: "p"}},
		imp:  redirectGuardImportInfo{aliases: map[string]bool{"http": true}},
	}
	pkg := redirectGuardBuildPkg([]*redirectGuardFile{pf})
	an := redirectGuardNewAnalyzer(pf, pkg)

	parent := redirectGuardNewFlow()
	parent.clients["c"] = &redirectGuardClientVal{safety: redirectGuardSafe}
	thenFlow := redirectGuardNewFlow()
	thenFlow.clients["c"] = &redirectGuardClientVal{safety: redirectGuardSafe}
	elseFlow := redirectGuardNewFlow()
	elseFlow.clients["c"] = &redirectGuardClientVal{safety: redirectGuardSafe}
	an.mergeFlows(parent, thenFlow, elseFlow)
	if got := parent.clients["c"].safety; got != redirectGuardSafe {
		t.Fatalf("all-safe branches merged to %v, want Safe", got)
	}

	// A branch that lacks the binding (implicit path) merges to Unknown.
	parent2 := redirectGuardNewFlow()
	parent2.clients["c"] = &redirectGuardClientVal{safety: redirectGuardSafe}
	an.mergeFlows(parent2, thenFlow, redirectGuardNewFlow())
	if got := parent2.clients["c"].safety; got != redirectGuardUnknown {
		t.Fatalf("missing branch binding merged to %v, want Unknown", got)
	}
}

// TestRedirectGuardRound2AllowCrossOriginNonLiteral ensures a non-literal
// AllowCrossOrigin value cannot be assumed false.
func TestRedirectGuardRound2AllowCrossOriginNonLiteral(t *testing.T) {
	unknown := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run(allow bool) {
	c := &http.Client{CheckRedirect: ext.NewRedirectCheck(ext.RedirectPolicy{
		AllowCrossOrigin: allow,
	})}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": unknown}); !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
		t.Fatalf("non-literal AllowCrossOrigin must require CheckTarget, got %+v", findings)
	}

	literalFalse := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run() {
	c := &http.Client{CheckRedirect: ext.NewRedirectCheck(ext.RedirectPolicy{
		AllowCrossOrigin: false,
	})}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": literalFalse}); len(findings) != 0 {
		t.Fatalf("literal false must deny cross-origin and pass, got %+v", findings)
	}
}

// redirectGuardFindRepoRoot walks up from the test working directory until it
// finds the repository root marker (extensions/ next to tools/httpguard).
// It stays independent of -trimpath, which only affects compiled positions.
func redirectGuardFindRepoRoot() string {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	dir := cwd
	for i := 0; i < 25; i++ {
		if _, err := os.Stat(filepath.Join(dir, "extensions")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "tools", "httpguard")); err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return cwd
}

// TestExtensionsNoNewInsecureRedirect scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_REDIRECTGUARD_BASELINE=1 to
// regenerate it; raising an existing count or adding a new file is refused.
func TestExtensionsNoNewInsecureRedirect(t *testing.T) {
	repoRoot := redirectGuardFindRepoRoot()
	findings, checked, err := RedirectGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("RedirectGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	baselinePath := filepath.Join(repoRoot, RedirectGuardBaselinePath)

	var baseline Baseline
	if os.Getenv(redirectGuardUpdateEnv) == "1" {
		actual := CountByFile(findings)
		prevFiles := map[string]int{}
		description := redirectGuardBaselineDescription
		if prev, err := LoadBaseline(baselinePath); err == nil {
			prevFiles = prev.Files
			description = prev.Description
		}
		merged, err := redirectGuardMergeBaseline(prevFiles, actual)
		if err != nil {
			t.Fatalf("refusing baseline update: %v", err)
		}
		baseline = Baseline{Description: description, Files: merged}
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselinePath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s with %d file(s)", baselinePath, len(merged))
		return
	}

	baseline, err = LoadBaseline(baselinePath)
	if err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}

	t.Logf("checked %d non-test Go files under extensions/: %d insecure redirect credential finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	if baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA")); baseRef != "" {
		if prev, ok := redirectGuardBaselineAtBase(t, repoRoot, baseRef); ok {
			for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
				t.Error(problem)
			}
		}
	}

	problems, notices := RedirectGuardEvaluateBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Log(notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func redirectGuardBaselineAtBase(t *testing.T, repoRoot, baseRef string) (Baseline, bool) {
	t.Helper()
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+RedirectGuardBaselinePath)
	out, err := cmd.Output()
	if err != nil {
		// The baseline did not exist at base (the PR introducing the ratchet).
		return Baseline{}, false
	}
	var b Baseline
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatalf("parse base baseline at %s: %v", baseRef, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, true
}

// Follow-up tests pin the five review findings from the merged gate.

// TestRedirectGuardOriginRequiresSchemeAndHostPort covers P1-1: a same
// origin guard must prove scheme together with host and port. A Hostname()-only
// comparison misses a port change and URL.Host without scheme misses an HTTPS
// downgrade; both must be rejected.
func TestRedirectGuardOriginRequiresSchemeAndHostPort(t *testing.T) {
	unsafe := []struct {
		name   string
		src    string
		needle string
	}{
		{
			name: "host without scheme allows downgrade",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`,
			needle: `req.Header.Set("X-Api-Key", "k")`,
		},
		{
			name: "hostname with scheme but no port allows port change",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Hostname() != via[0].URL.Hostname() {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`,
			needle: `req.Header.Set("X-Api-Key", "k")`,
		},
		{
			name: "hostname and port without scheme allows downgrade",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Hostname() != via[0].URL.Hostname() || req.URL.Port() != via[0].URL.Port() {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`,
			needle: `req.Header.Set("X-Api-Key", "k")`,
		},
	}
	for _, tt := range unsafe {
		t.Run("unsafe/"+tt.name, func(t *testing.T) {
			findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": tt.src})
			var got *Finding
			for i := range findings {
				if findings[i].Kind == RedirectGuardKindUnsafeCheckRedirect {
					got = &findings[i]
					break
				}
			}
			if got == nil {
				t.Fatalf("want unsafe_check_redirect, got %+v", findings)
			}
			if want := redirectGuardLineOf(tt.src, tt.needle); got.Line != want {
				t.Fatalf("line = %d, want %d: %+v", got.Line, want, got)
			}
		})
	}

	safe := []struct {
		name string
		src  string
	}{
		{
			name: "scheme plus URL.Host",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`,
		},
		{
			name: "scheme plus Hostname and Port",
			src: `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme ||
			req.URL.Hostname() != via[0].URL.Hostname() ||
			req.URL.Port() != via[0].URL.Port() {
			return http.ErrUseLastResponse
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}`,
		},
	}
	for _, tt := range safe {
		t.Run("safe/"+tt.name, func(t *testing.T) {
			if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": tt.src}); len(findings) != 0 {
				t.Fatalf("complete origin guard must pass, got %+v", findings)
			}
		})
	}
}

// TestRedirectGuardStdlibCredentialsSubdomain covers P1-2: net/http
// keeps Authorization, Cookie and Proxy-Authorization on same-domain and
// subdomain redirects regardless of scheme or port, so a permissive
// CheckRedirect must not exempt them from rule (b).
func TestRedirectGuardStdlibCredentialsSubdomain(t *testing.T) {
	for _, header := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		t.Run(header+" permissive callback", func(t *testing.T) {
			src := `package p
import "net/http"
func run() {
	c := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return nil
	}}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("` + header + `", "secret")
	c.Do(req)
}`
			findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
			var got *Finding
			for i := range findings {
				if findings[i].Kind == RedirectGuardKindCustomAuthUnprotected {
					got = &findings[i]
					break
				}
			}
			if got == nil {
				t.Fatalf("permissive callback must not exempt %s, got %+v", header, findings)
			}
			if want := redirectGuardLineOf(src, "c.Do(req)"); got.Line != want {
				t.Fatalf("finding line = %d, want %d: %+v", got.Line, want, got)
			}
		})

		t.Run(header+" default client", func(t *testing.T) {
			src := `package p
import "net/http"
func run() {
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("` + header + `", "secret")
	http.DefaultClient.Do(req)
}`
			findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
			if !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
				t.Fatalf("default client must be flagged for %s, got %+v", header, findings)
			}
		})
	}

	t.Run("strict same-origin callback exempts", func(t *testing.T) {
		src := `package p
import "net/http"
func run() {
	c := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("Authorization", "secret")
	c.Do(req)
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("verified origin guard must exempt Authorization, got %+v", findings)
		}
	})
}

// TestRedirectGuardValidatorConditionPolarity covers P1-3: an init
// validator call only proves a guard when its condition rejects on the
// validator error alone. `err != nil && reject` is weakened by the unrelated
// boolean and must not dominate later header copies.
func TestRedirectGuardValidatorConditionPolarity(t *testing.T) {
	validator := `
func checkOrigin(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
		return http.ErrUseLastResponse
	}
	return nil
}
`
	t.Run("and weakened condition is unsafe", func(t *testing.T) {
		src := `package p
import "net/http"
func makeClient(reject bool) *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if err := checkOrigin(req, via); err != nil && reject {
			return err
		}
		req.Header.Set("Authorization", "k")
		return nil
	}}
}` + validator
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		var got *Finding
		for i := range findings {
			if findings[i].Kind == RedirectGuardKindUnsafeCheckRedirect {
				got = &findings[i]
				break
			}
		}
		if got == nil {
			t.Fatalf("weakened AND condition must not guard the copy, got %+v", findings)
		}
		if want := redirectGuardLineOf(src, `req.Header.Set("Authorization", "k")`); got.Line != want {
			t.Fatalf("line = %d, want %d: %+v", got.Line, want, got)
		}
	})

	t.Run("error alone rejects is safe", func(t *testing.T) {
		src := `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if err := checkOrigin(req, via); err != nil {
			return err
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}` + validator
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("validator error condition must guard, got %+v", findings)
		}
	})

	t.Run("or condition rejects on error alone", func(t *testing.T) {
		src := `package p
import "net/http"
func makeClient(reject bool) *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if err := checkOrigin(req, via); err != nil || reject {
			return err
		}
		req.Header.Set("X-Api-Key", "k")
		return nil
	}}
}` + validator
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("OR condition must accept the validator guard, got %+v", findings)
		}
	})
}

// TestRedirectGuardMapIndexHeaderWrite covers P1-4: direct
// req.Header["..."] = ... writes on the request assignment path are tracked
// the same as Header.Set calls for rule (b).
func TestRedirectGuardMapIndexHeaderWrite(t *testing.T) {
	for _, header := range []string{"X-Api-Key", "Authorization", "Cookie"} {
		t.Run(header, func(t *testing.T) {
			src := `package p
import "net/http"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header["` + header + `"] = []string{"secret"}
	c.Do(req)
}`
			findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
			var got *Finding
			for i := range findings {
				if findings[i].Kind == RedirectGuardKindCustomAuthUnprotected {
					got = &findings[i]
					break
				}
			}
			if got == nil {
				t.Fatalf("map-index write of %s must be tracked, got %+v", header, findings)
			}
			if want := redirectGuardLineOf(src, "c.Do(req)"); got.Line != want {
				t.Fatalf("finding line = %d, want %d: %+v", got.Line, want, got)
			}
		})
	}

	t.Run("non credential index write is ignored", func(t *testing.T) {
		src := `package p
import "net/http"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header["X-Request-Id"] = []string{"id"}
	c.Do(req)
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("non credential header must not be flagged, got %+v", findings)
		}
	})
}

// TestRedirectGuardLocalFnVarCheckRedirect covers P1-5: a local function
// variable referenced as CheckRedirect must be resolved as the local closure
// first; a same-named package-level function must not override it.
func TestRedirectGuardLocalFnVarCheckRedirect(t *testing.T) {
	t.Run("local unsafe closure is reported", func(t *testing.T) {
		src := `package p
import "net/http"
func makeClient() *http.Client {
	check := func(req *http.Request, via []*http.Request) error {
		req.Header.Set("Authorization", "k")
		return nil
	}
	return &http.Client{CheckRedirect: check}
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		var got *Finding
		for i := range findings {
			if findings[i].Kind == RedirectGuardKindUnsafeCheckRedirect {
				got = &findings[i]
				break
			}
		}
		if got == nil {
			t.Fatalf("local closure must be inspected, got %+v", findings)
		}
		if want := redirectGuardLineOf(src, `req.Header.Set("Authorization", "k")`); got.Line != want {
			t.Fatalf("line = %d, want %d: %+v", got.Line, want, got)
		}
	})

	t.Run("local safe closure shadows unsafe package function", func(t *testing.T) {
		src := `package p
import "net/http"
func check(req *http.Request, via []*http.Request) error {
	req.Header.Set("X-Api-Key", "k")
	return nil
}
func makeClient() *http.Client {
	check := func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		return nil
	}
	return &http.Client{CheckRedirect: check}
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("local safe closure must win over package function, got %+v", findings)
		}
	})

	t.Run("local unsafe closure shadows safe package function", func(t *testing.T) {
		src := `package p
import "net/http"
func check(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
		return http.ErrUseLastResponse
	}
	return nil
}
func makeClient() *http.Client {
	check := func(req *http.Request, via []*http.Request) error {
		req.Header.Set("Authorization", "k")
		return nil
	}
	return &http.Client{CheckRedirect: check}
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if !redirectGuardHasKind(findings, RedirectGuardKindUnsafeCheckRedirect) {
			t.Fatalf("local unsafe closure must win over safe package function, got %+v", findings)
		}
	})
}

// TestRedirectGuardExtPolicyVarResolution covers the package-level
// ext.NewRedirectCheck policy variables used by real extensions (GitHub,
// openGym). A cross-origin-allow policy strips the standard credential headers
// on cross-origin hops, so Authorization/Cookie are exempt while custom
// vendor headers remain findings.
func TestRedirectGuardExtPolicyVarResolution(t *testing.T) {
	crossOriginVar := `
var checkCrossOrigin = ext.NewRedirectCheck(ext.RedirectPolicy{
	MaxRedirects:    10,
	AllowCrossOrigin: true,
})
`
	denyVar := `
var checkDeny = ext.NewRedirectCheck(ext.RedirectPolicy{MaxRedirects: 10})
`

	t.Run("direct policy var strips standard headers", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run() {
	c := &http.Client{CheckRedirect: checkCrossOrigin}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("Authorization", "k")
	c.Do(req)
}` + crossOriginVar
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("Authorization is stripped cross-origin by the ext policy, got %+v", findings)
		}
	})

	t.Run("direct policy var keeps custom header finding", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run() {
	c := &http.Client{CheckRedirect: checkCrossOrigin}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.Do(req)
}` + crossOriginVar
		if !redirectGuardHasKind(redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}), RedirectGuardKindCustomAuthUnprotected) {
			t.Fatal("custom headers survive the ext strip and must be reported")
		}
	})

	t.Run("constructor field chain strips standard headers", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
type connector struct{ client *http.Client }
func newConnector() *connector {
	return &connector{client: &http.Client{CheckRedirect: checkCrossOrigin}}
}
func (c *connector) run() {
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("Authorization", "k")
	c.client.Do(req)
}` + crossOriginVar
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("field client policy must resolve the package var, got %+v", findings)
		}
	})

	t.Run("default deny var behind error-mapping closure is safe", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func mapErr(err error) error { return err }
func newClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if err := checkDeny(req, via); err != nil {
			return mapErr(err)
		}
		return nil
	}}
}
func run(c *http.Client) {
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("Authorization", "k")
	c.Do(req)
}` + denyVar
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("default-deny ext policy must be safe, got %+v", findings)
		}
	})
}

// TestRedirectGuardLocalAliasToPackageCallback pins the alias resolution fix:
// when check := unsafeHelper and CheckRedirect: check, the final identifier
// after following the local alias must be inspected, not the original name.
func TestRedirectGuardLocalAliasToPackageCallback(t *testing.T) {
	t.Run("alias to unsafe package callback is reported", func(t *testing.T) {
		src := `package p
import "net/http"
func unsafeCopy(req *http.Request, via []*http.Request) error {
	req.Header.Set("Authorization", "k")
	return nil
}
func makeClient() *http.Client {
	check := unsafeCopy
	return &http.Client{CheckRedirect: check}
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		var got *Finding
		for i := range findings {
			if findings[i].Kind == RedirectGuardKindUnsafeCheckRedirect {
				got = &findings[i]
				break
			}
		}
		if got == nil {
			t.Fatalf("alias to unsafe package callback must be inspected, got %+v", findings)
		}
		if want := redirectGuardLineOf(src, `req.Header.Set("Authorization", "k")`); got.Line != want {
			t.Fatalf("line = %d, want %d: %+v", got.Line, want, got)
		}
	})

	t.Run("local alias shadows a safe same-named package function", func(t *testing.T) {
		src := `package p
import "net/http"
func check(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
		return http.ErrUseLastResponse
	}
	return nil
}
func unsafeCopy(req *http.Request, via []*http.Request) error {
	req.Header.Set("X-Api-Key", "k")
	return nil
}
func makeClient() *http.Client {
	check := unsafeCopy
	return &http.Client{CheckRedirect: check}
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if !redirectGuardHasKind(findings, RedirectGuardKindUnsafeCheckRedirect) {
			t.Fatalf("local unsafe alias must win over the safe package function, got %+v", findings)
		}
	})

	t.Run("alias to safe package callback passes", func(t *testing.T) {
		src := `package p
import "net/http"
func safeCheck(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
		return http.ErrUseLastResponse
	}
	return nil
}
func makeClient() *http.Client {
	check := safeCheck
	return &http.Client{CheckRedirect: check}
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("alias to a safe callback must pass, got %+v", findings)
		}
	})
}

// TestRedirectGuardPackageVarReassignment pins that a package-level policy
// variable reassigned after its safe initializer (or declared twice) is not
// trusted.
func TestRedirectGuardPackageVarReassignment(t *testing.T) {
	t.Run("reassignment in a function invalidates the initial policy", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
var policy = ext.NoRedirectCheck
func unsafeCallback(req *http.Request, via []*http.Request) error { return nil }
func reassign() {
	policy = unsafeCallback
}
func run() {
	c := &http.Client{CheckRedirect: policy}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("Authorization", "k")
	c.Do(req)
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("mutated package policy must not be trusted, got %+v", findings)
		}
	})

	t.Run("reassignment in init invalidates the initial policy", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
var policy = ext.NoRedirectCheck
func init() {
	policy = func(req *http.Request, via []*http.Request) error { return nil }
}
func run() {
	c := &http.Client{CheckRedirect: policy}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("Cookie", "a=b")
	c.Do(req)
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("init reassignment must invalidate the policy, got %+v", findings)
		}
	})

	t.Run("duplicate package declaration is ambiguous", func(t *testing.T) {
		files := map[string]string{
			"ext/x/a.go": `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
var policy = ext.NoRedirectCheck
func run() {
	c := &http.Client{CheckRedirect: policy}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("Authorization", "k")
	c.Do(req)
}`,
			"ext/x/b.go": `package p
func unsafeCallback(req *http.Request, via []*http.Request) error { return nil }
var policy = unsafeCallback`,
		}
		findings := redirectGuardScanSources(t, files)
		if !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("duplicate package var declaration must be rejected, got %+v", findings)
		}
	})

	t.Run("unreassigned package policy still exempts standard headers", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
var policy = ext.NewRedirectCheck(ext.RedirectPolicy{AllowCrossOrigin: true})
func run() {
	c := &http.Client{CheckRedirect: policy}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("Authorization", "k")
	c.Do(req)
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("unmutated stripping policy must be trusted, got %+v", findings)
		}
	})
}

// TestRedirectGuardMergeSafetyKeepsStripped pins rank-based merging so a
// stripping policy is never upgraded to fully safe or collapsed to unsafe.
func TestRedirectGuardMergeSafetyKeepsStripped(t *testing.T) {
	cases := []struct {
		a, b, want redirectGuardSafety
	}{
		{redirectGuardSafe, redirectGuardSensitiveStripped, redirectGuardSensitiveStripped},
		{redirectGuardSensitiveStripped, redirectGuardSafe, redirectGuardSensitiveStripped},
		{redirectGuardSensitiveStripped, redirectGuardSensitiveStripped, redirectGuardSensitiveStripped},
		{redirectGuardUnsafe, redirectGuardSensitiveStripped, redirectGuardUnsafe},
		{redirectGuardSensitiveStripped, redirectGuardMissing, redirectGuardMissing},
		{redirectGuardSafe, redirectGuardUnsafe, redirectGuardUnsafe},
		{redirectGuardUnknown, redirectGuardSensitiveStripped, redirectGuardSensitiveStripped},
		{redirectGuardSensitiveStripped, redirectGuardUnknown, redirectGuardSensitiveStripped},
		{redirectGuardUnknown, redirectGuardSafe, redirectGuardUnknown},
	}
	for _, tc := range cases {
		if got := redirectGuardMergeSafety(tc.a, tc.b); got != tc.want {
			t.Errorf("merge(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// TestRedirectGuardMergeLoopKeepsStripped ensures loop-back state only worsens
// by rank, so a stripping child downgrades a safe parent but never upgrades a
// missing/unsafe parent.
func TestRedirectGuardMergeLoopKeepsStripped(t *testing.T) {
	a := &redirectGuardAnalyzer{}
	parent := redirectGuardNewFlow()
	child := redirectGuardNewFlow()
	parent.clients["c"] = &redirectGuardClientVal{safety: redirectGuardSafe}
	child.clients["c"] = &redirectGuardClientVal{safety: redirectGuardSensitiveStripped}
	a.mergeLoop(parent, child)
	if got := parent.clients["c"].safety; got != redirectGuardSensitiveStripped {
		t.Fatalf("safe parent after stripped loop = %v, want stripped", got)
	}

	parent2 := redirectGuardNewFlow()
	child2 := redirectGuardNewFlow()
	parent2.clients["c"] = &redirectGuardClientVal{safety: redirectGuardMissing}
	child2.clients["c"] = &redirectGuardClientVal{safety: redirectGuardSensitiveStripped}
	a.mergeLoop(parent2, child2)
	if got := parent2.clients["c"].safety; got != redirectGuardMissing {
		t.Fatalf("missing parent after stripped loop = %v, want missing", got)
	}

	// A Safe loop body must not upgrade an unknown back-edge state.
	parent3 := redirectGuardNewFlow()
	child3 := redirectGuardNewFlow()
	parent3.clients["c"] = &redirectGuardClientVal{safety: redirectGuardUnknown}
	child3.clients["c"] = &redirectGuardClientVal{safety: redirectGuardSafe}
	a.mergeLoop(parent3, child3)
	if got := parent3.clients["c"].safety; got != redirectGuardUnknown {
		t.Fatalf("unknown parent after safe loop = %v, want unknown", got)
	}
}

// TestRedirectGuardBranchMergeSafeAndStripped covers the if/else merge path:
// a safe branch merged with a stripping branch stays stripping, which exempts
// standard headers but still reports custom vendor headers.
func TestRedirectGuardBranchMergeSafeAndStripped(t *testing.T) {
	src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
var crossPolicy = ext.NewRedirectCheck(ext.RedirectPolicy{AllowCrossOrigin: true})
func run(flag bool) {
	c := &http.Client{}
	if flag {
		c.CheckRedirect = crossPolicy
	} else {
		c.CheckRedirect = ext.NoRedirectCheck
	}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("Authorization", "k")
	c.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
		t.Fatalf("safe+stripped merge must keep the standard header exempt, got %+v", findings)
	}

	srcCustom := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
var crossPolicy = ext.NewRedirectCheck(ext.RedirectPolicy{AllowCrossOrigin: true})
func run(flag bool) {
	c := &http.Client{}
	if flag {
		c.CheckRedirect = crossPolicy
	} else {
		c.CheckRedirect = ext.NoRedirectCheck
	}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.Do(req)
}`
	if !redirectGuardHasKind(redirectGuardScanSources(t, map[string]string{"ext/x/a.go": srcCustom}), RedirectGuardKindCustomAuthUnprotected) {
		t.Fatal("custom header must remain reported after safe+stripped merge")
	}
}

// TestRedirectGuardConstructorUnknownReturnKeepsStripped verifies a constructor
// with one stripping return and one unresolved return keeps the concrete
// stripping state instead of collapsing to unknown.
func TestRedirectGuardConstructorUnknownReturnKeepsStripped(t *testing.T) {
	src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func newClient(flag bool, param *http.Client) *http.Client {
	if flag {
		return &http.Client{CheckRedirect: ext.NewRedirectCheck(ext.RedirectPolicy{AllowCrossOrigin: true})}
	}
	return param
}
func run(flag bool) {
	c := newClient(flag, nil)
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("Authorization", "k")
	c.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
		t.Fatalf("stripped constructor path must exempt the standard header, got %+v", findings)
	}

	srcCustom := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func newClient(flag bool, param *http.Client) *http.Client {
	if flag {
		return &http.Client{CheckRedirect: ext.NewRedirectCheck(ext.RedirectPolicy{AllowCrossOrigin: true})}
	}
	return param
}
func run(flag bool) {
	c := newClient(flag, nil)
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.Do(req)
}`
	if !redirectGuardHasKind(redirectGuardScanSources(t, map[string]string{"ext/x/a.go": srcCustom}), RedirectGuardKindCustomAuthUnprotected) {
		t.Fatal("custom header must be reported even with an unresolved constructor return")
	}
}

// TestRedirectGuardFnVarCycleDoesNotHang ensures a cyclic local alias chain
// resolves to unsafe instead of recursing forever.
func TestRedirectGuardFnVarCycleDoesNotHang(t *testing.T) {
	flow := redirectGuardNewFlow()
	a := &ast.Ident{Name: "a"}
	b := &ast.Ident{Name: "b"}
	flow.fnVars["a"] = b
	flow.fnVars["b"] = a
	got := redirectGuardCallbackSafety(nil, nil, a, flow, map[string]bool{})
	if got != redirectGuardUnsafe {
		t.Fatalf("cyclic fnVar chain = %v, want unsafe", got)
	}
}

// TestRedirectGuardSetBasicAuthAndAddCookie tracks the two request methods
// that write standard credential headers without going through Header.Set.
func TestRedirectGuardSetBasicAuthAndAddCookie(t *testing.T) {
	t.Run("SetBasicAuth on bare client", func(t *testing.T) {
		src := `package p
import "net/http"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.SetBasicAuth("user", "pass")
	c.Do(req)
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		var got *Finding
		for i := range findings {
			if findings[i].Kind == RedirectGuardKindCustomAuthUnprotected {
				got = &findings[i]
				break
			}
		}
		if got == nil {
			t.Fatalf("SetBasicAuth must be tracked, got %+v", findings)
		}
		if want := redirectGuardLineOf(src, "c.Do(req)"); got.Line != want {
			t.Fatalf("line = %d, want %d: %+v", got.Line, want, got)
		}
	})

	t.Run("AddCookie on bare client", func(t *testing.T) {
		src := `package p
import "net/http"
func run() {
	c := &http.Client{}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.AddCookie(&http.Cookie{Name: "s", Value: "v"})
	c.Do(req)
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if !redirectGuardHasKind(findings, RedirectGuardKindCustomAuthUnprotected) {
			t.Fatalf("AddCookie must be tracked, got %+v", findings)
		}
	})

	t.Run("SetBasicAuth with no-redirect policy passes", func(t *testing.T) {
		src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run() {
	c := &http.Client{CheckRedirect: ext.NoRedirectCheck}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.SetBasicAuth("user", "pass")
	c.Do(req)
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("safe client must exempt SetBasicAuth, got %+v", findings)
		}
	})
}

// TestRedirectGuardUnknownBranchKeepsStripped pins the merge between a
// stripping branch and an unresolved parameter branch: the concrete stripped
// policy must survive, so custom headers are still reported.
func TestRedirectGuardUnknownBranchKeepsStripped(t *testing.T) {
	src := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run(flag bool, param *http.Client) {
	var c *http.Client
	if flag {
		c = &http.Client{CheckRedirect: ext.NewRedirectCheck(ext.RedirectPolicy{AllowCrossOrigin: true})}
	} else {
		c = param
	}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("X-Api-Key", "k")
	c.Do(req)
}`
	if !redirectGuardHasKind(redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}), RedirectGuardKindCustomAuthUnprotected) {
		t.Fatal("stripped+unknown merge must still report custom headers")
	}

	stdlib := `package p
import (
	"net/http"
	"github.com/nwverse/persona/sdk/go/ext"
)
func run(flag bool, param *http.Client) {
	var c *http.Client
	if flag {
		c = &http.Client{CheckRedirect: ext.NewRedirectCheck(ext.RedirectPolicy{AllowCrossOrigin: true})}
	} else {
		c = param
	}
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	req.Header.Set("Authorization", "k")
	c.Do(req)
}`
	if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": stdlib}); len(findings) != 0 {
		t.Fatalf("stripped+unknown merge must keep the standard header exempt, got %+v", findings)
	}
}

// TestRedirectGuardCallbackRequestCredentialMethods ensures rule (a) sees
// SetBasicAuth and AddCookie inside a CheckRedirect callback.
func TestRedirectGuardCallbackRequestCredentialMethods(t *testing.T) {
	t.Run("SetBasicAuth is a copy", func(t *testing.T) {
		src := `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		req.SetBasicAuth("user", "pass")
		return nil
	}}
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		var got *Finding
		for i := range findings {
			if findings[i].Kind == RedirectGuardKindUnsafeCheckRedirect {
				got = &findings[i]
				break
			}
		}
		if got == nil {
			t.Fatalf("SetBasicAuth in callback must be reported, got %+v", findings)
		}
		if want := redirectGuardLineOf(src, `req.SetBasicAuth("user", "pass")`); got.Line != want {
			t.Fatalf("line = %d, want %d: %+v", got.Line, want, got)
		}
	})

	t.Run("AddCookie is a copy", func(t *testing.T) {
		src := `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		req.AddCookie(&http.Cookie{Name: "s", Value: "v"})
		return nil
	}}
}`
		findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src})
		if !redirectGuardHasKind(findings, RedirectGuardKindUnsafeCheckRedirect) {
			t.Fatalf("AddCookie in callback must be reported, got %+v", findings)
		}
	})

	t.Run("guarded SetBasicAuth passes", func(t *testing.T) {
		src := `package p
import "net/http"
func makeClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		req.SetBasicAuth("user", "pass")
		return nil
	}}
}`
		if findings := redirectGuardScanSources(t, map[string]string{"ext/x/a.go": src}); len(findings) != 0 {
			t.Fatalf("origin-guarded SetBasicAuth must pass, got %+v", findings)
		}
	})
}
