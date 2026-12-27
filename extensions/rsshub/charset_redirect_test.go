package main

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

// decodeCharset runs charsetReader and returns the decoded reader contents.
func decodeCharset(t *testing.T, label string, data []byte) string {
	t.Helper()
	r, err := charsetReader(label, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("charsetReader(%q) returned error: %v", label, err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("reading decoded %q body failed: %v", label, err)
	}
	return string(out)
}

// TestWindows1252HighBytesMapsToPunctuation pins the 0x80..0x9F mapping. The
// defined slots are the standard CP1252 punctuation; the five undefined slots
// become U+FFFD, and no slot may survive as an invisible C1 control character.
func TestWindows1252HighBytesMapsToPunctuation(t *testing.T) {
	want := map[byte]rune{
		0x80: '€',
		0x82: '‚',
		0x83: 'ƒ',
		0x84: '„',
		0x85: '…',
		0x86: '†',
		0x87: '‡',
		0x88: 'ˆ',
		0x89: '‰',
		0x8A: 'Š',
		0x8B: '‹',
		0x8C: 'Œ',
		0x8E: 'Ž',
		0x91: '‘',
		0x92: '’',
		0x93: '“',
		0x94: '”',
		0x95: '•',
		0x96: '–',
		0x97: '—',
		0x98: '˜',
		0x99: '™',
		0x9A: 'š',
		0x9B: '›',
		0x9C: 'œ',
		0x9E: 'ž',
		0x9F: 'Ÿ',
	}
	for b := byte(0x80); b <= 0x9F; b++ {
		got := []rune(decodeCharset(t, "windows-1252", []byte{b}))
		if len(got) != 1 {
			t.Fatalf("byte %#x decoded to %d runes, want 1", b, len(got))
		}
		if exp, ok := want[b]; ok {
			if got[0] != exp {
				t.Fatalf("byte %#x decoded to U+%04X, want U+%04X", b, got[0], exp)
			}
		} else if got[0] != utf8.RuneError {
			t.Fatalf("undefined byte %#x decoded to U+%04X, want U+FFFD", b, got[0])
		}
		if got[0] >= 0x80 && got[0] <= 0x9F {
			t.Fatalf("byte %#x was left as C1 control U+%04X", b, got[0])
		}
	}

	// The cp1252 alias uses the same table.
	if got := decodeCharset(t, "cp1252", []byte{0x80, 0x93, 0x94}); got != "€“”" {
		t.Fatalf("cp1252 alias decoded %q, want €“”", got)
	}
}

// TestParseFeedWindows1252Declaration decodes a real XML feed whose declaration names
// windows-1252, end to end through parseFeed.
func TestParseFeedWindows1252Declaration(t *testing.T) {
	body := []byte(`<?xml version="1.0" encoding="windows-1252"?>` +
		`<rss version="2.0"><channel><title>Win1252</title><item><title>`)
	// € “ ” — … ‘ ’ – ™ in raw CP1252 bytes.
	body = append(body, 0x80, 0x93, 0x94, 0x97, 0x85, 0x91, 0x92, 0x96, 0x99)
	body = append(body, `</title><link>https://example.com/feed</link></item></channel></rss>`...)

	f, err := parseFeed(body)
	if err != nil {
		t.Fatalf("parseFeed returned error: %v", err)
	}
	if len(f.Entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(f.Entries))
	}
	want := "€“”—…‘’–™"
	if got := f.Entries[0].Title; got != want {
		t.Fatalf("title = %q, want %q", got, want)
	}
}

// TestCharsetReaderLatin1Unchanged keeps ISO-8859-1 (and its aliases) as direct
// code-point mapping: 0x80 stays the C1 control U+0080, not the CP1252 euro sign.
func TestCharsetReaderLatin1Unchanged(t *testing.T) {
	want := "é\u0080 "
	for _, label := range []string{"iso-8859-1", "latin1", "latin-1"} {
		if got := decodeCharset(t, label, []byte{0xE9, 0x80, 0xA0}); got != want {
			t.Fatalf("%s decoded %q, want %q", label, got, want)
		}
	}
}

// endlessReader never reaches EOF and counts how many bytes the consumer requested.
type endlessReader struct {
	read int
}

func (r *endlessReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	r.read += len(p)
	return len(p), nil
}

// TestCharsetReaderRejectsOverBodyMost proves the charset path is bounded: a stream
// larger than bodyMost is rejected and the underlying reader is never drained past
// bodyMost+1 bytes.
func TestCharsetReaderRejectsOverBodyMost(t *testing.T) {
	in := &endlessReader{}
	if _, err := charsetReader("windows-1252", in); err == nil {
		t.Fatal("expected an over-limit error for an unbounded stream")
	}
	if in.read > bodyMost+1 {
		t.Fatalf("charset reader consumed %d bytes, want at most %d", in.read, bodyMost+1)
	}
}

// TestCharsetReaderAcceptsExactlyBodyMost keeps the boundary: a body of exactly
// bodyMost bytes decodes without a limit error.
func TestCharsetReaderAcceptsExactlyBodyMost(t *testing.T) {
	data := bytes.Repeat([]byte("a"), bodyMost)
	r, err := charsetReader("iso-8859-1", bytes.NewReader(data))
	if err != nil {
		t.Fatalf("bodyMost bytes should be accepted: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != bodyMost {
		t.Fatalf("decoded length = %d, want %d", len(out), bodyMost)
	}
}

// redirectCheck builds the redirect policy client and evaluates one redirect.
// headers are set on the redirect request exactly as the transport would after
// copying the initial request's headers.
func redirectCheck(t *testing.T, initialURL, targetURL string, headers map[string]string, extraVia ...*http.Request) (*http.Request, error) {
	t.Helper()
	c := newClient(func(string) (string, bool) { return "", false })
	if c.CheckRedirect == nil {
		t.Fatal("client has no CheckRedirect policy")
	}
	initial, err := url.Parse(initialURL)
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(targetURL)
	if err != nil {
		t.Fatal(err)
	}
	req := &http.Request{Method: http.MethodGet, URL: target, Header: http.Header{}}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	via := []*http.Request{{Method: http.MethodGet, URL: initial, Header: http.Header{}}}
	via = append(via, extraVia...)
	return req, c.CheckRedirect(req, via)
}

// sensitiveHeaderNames are the credentials a cross-origin redirect must drop.
var sensitiveHeaderNames = []string{"Authorization", "Cookie", "Proxy-Authorization"}

func sensitiveHeaders() map[string]string {
	return map[string]string{
		"Authorization":       "Bearer secret-token",
		"Cookie":              "session=secret-value",
		"Proxy-Authorization": "Basic cHJveHk6cGFzcyA=",
		"X-Keep":              "same-origin-header",
	}
}

// TestCheckRedirectBlocksTrailingDotLoopback verifies a root-dot host cannot dodge
// the loopback and sandbox-host checks, including a double trailing dot.
func TestCheckRedirectBlocksTrailingDotLoopback(t *testing.T) {
	for _, target := range []string{
		"http://localhost./feed",
		"https://localhost./feed",
		"http://localhost../feed",
		"http://127.0.0.1./feed",
		"http://" + sandboxHost + "./feed",
	} {
		// Match the target scheme so the https->http downgrade rule does not fire first.
		initial := "http://example.com/feed.xml"
		if strings.HasPrefix(target, "https://") {
			initial = "https://example.com/feed.xml"
		}
		_, err := redirectCheck(t, initial, target, nil)
		if err == nil {
			t.Fatalf("redirect to %s was allowed, want loopback rejection", target)
		}
		if !strings.Contains(err.Error(), "本机") {
			t.Fatalf("redirect to %s error = %q, want a loopback message", target, err.Error())
		}
	}
}

// TestCheckRedirectStripsSensitiveHeadersCrossOrigin verifies credentials are
// removed when scheme, host or effective port changes, including subdomains.
func TestCheckRedirectStripsSensitiveHeadersCrossOrigin(t *testing.T) {
	cases := []struct {
		name    string
		initial string
		target  string
	}{
		{"different host", "https://example.com/a", "https://other.example/b"},
		{"subdomain", "https://example.com/a", "https://sub.example.com/b"},
		{"different port", "http://example.com:8080/a", "http://example.com:9090/b"},
		{"scheme upgrade", "http://example.com/a", "https://example.com/b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := redirectCheck(t, tc.initial, tc.target, sensitiveHeaders())
			if err != nil {
				t.Fatalf("unexpected redirect error: %v", err)
			}
			for _, h := range sensitiveHeaderNames {
				if got := req.Header.Get(h); got != "" {
					t.Fatalf("%s header leaked to %s: %q", h, tc.target, got)
				}
			}
			if got := req.Header.Get("X-Keep"); got != "same-origin-header" {
				t.Fatalf("non-sensitive header X-Keep = %q, want kept", got)
			}
		})
	}
}

// TestCheckRedirectKeepsHeadersSameOrigin verifies same-origin redirects (including
// default ports written explicitly) retain credentials and pass.
func TestCheckRedirectKeepsHeadersSameOrigin(t *testing.T) {
	cases := []struct {
		name    string
		initial string
		target  string
	}{
		{"path only", "https://example.com/a", "https://example.com/b"},
		{"default http port", "http://example.com:80/a", "http://example.com/b"},
		{"default https port", "https://example.com:443/a", "https://example.com/b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := redirectCheck(t, tc.initial, tc.target, sensitiveHeaders())
			if err != nil {
				t.Fatalf("same-origin redirect rejected: %v", err)
			}
			for _, h := range sensitiveHeaderNames {
				if got := req.Header.Get(h); got == "" {
					t.Fatalf("%s was stripped on same-origin redirect", h)
				}
			}
		})
	}
}

// TestCheckRedirectComparesPreviousHop covers a chain that left the initial origin
// and came back: the previous hop is cross-origin, so headers stay stripped.
func TestCheckRedirectComparesPreviousHop(t *testing.T) {
	initial, _ := url.Parse("https://a.example/a")
	previous, _ := url.Parse("https://b.example/b")

	// Target is same origin as the previous hop but not the initial request.
	target, _ := url.Parse("https://b.example/c")
	req := &http.Request{Method: http.MethodGet, URL: target, Header: http.Header{}}
	for k, v := range sensitiveHeaders() {
		req.Header.Set(k, v)
	}
	via := []*http.Request{
		{Method: http.MethodGet, URL: initial, Header: http.Header{}},
		{Method: http.MethodGet, URL: previous, Header: http.Header{}},
	}
	c := newClient(func(string) (string, bool) { return "", false })
	if err := c.CheckRedirect(req, via); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, h := range sensitiveHeaderNames {
		if got := req.Header.Get(h); got != "" {
			t.Fatalf("%s leaked after a cross-origin previous hop: %q", h, got)
		}
	}

	// Returning to the initial origin after a cross-origin hop is still unsafe.
	back, _ := url.Parse("https://a.example/d")
	req2 := &http.Request{Method: http.MethodGet, URL: back, Header: http.Header{}}
	for k, v := range sensitiveHeaders() {
		req2.Header.Set(k, v)
	}
	if err := c.CheckRedirect(req2, via); err != nil {
		t.Fatalf("unexpected error on return hop: %v", err)
	}
	for _, h := range sensitiveHeaderNames {
		if got := req2.Header.Get(h); got != "" {
			t.Fatalf("%s leaked when returning across origins: %q", h, got)
		}
	}
}

// TestFeedAddressRejectsDotSuffixSandboxHost guards the initial-address check, not
// only the redirect path.
func TestFeedAddressRejectsDotSuffixSandboxHost(t *testing.T) {
	for _, raw := range []string{
		"http://localhost./feed",
		"http://localhost../feed",
		"http://" + sandboxHost + "./feed",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := feedAddressOK(u); err == nil {
			t.Fatalf("feed address %s was accepted, want rejection", raw)
		}
	}
}

// redirectTestClient builds the same policy client the extension serves.
func redirectTestClient(t *testing.T) *http.Client {
	t.Helper()
	c := newClient(func(string) (string, bool) { return "", false })
	if c.CheckRedirect == nil {
		t.Fatal("client has no CheckRedirect policy")
	}
	return c
}

func redirectRequest(method, raw string) *http.Request {
	u, err := url.Parse(raw)
	if err != nil {
		panic(err)
	}
	return &http.Request{Method: method, URL: u, Header: http.Header{}}
}

// TestCheckRedirectBlocksHTTPDowngradeAfterHTTPSHop covers the http -> https -> http
// chain, where only the final hop is plaintext but an earlier hop was TLS.
func TestCheckRedirectBlocksHTTPDowngradeAfterHTTPSHop(t *testing.T) {
	c := redirectTestClient(t)
	via := []*http.Request{
		redirectRequest(http.MethodGet, "http://example.com/feed"),
		redirectRequest(http.MethodGet, "https://example.com/feed"),
	}
	req := redirectRequest(http.MethodGet, "http://download.example.com/file")
	err := c.CheckRedirect(req, via)
	if err == nil {
		t.Fatal("http -> https -> http downgrade was followed")
	}
	if !strings.Contains(err.Error(), "https") {
		t.Fatalf("downgrade error = %q, want the https wording", err.Error())
	}
}

// TestCheckRedirectRejectsUserInfo verifies credentials embedded in the target URL
// never travel through a redirect.
func TestCheckRedirectRejectsUserInfo(t *testing.T) {
	c := redirectTestClient(t)
	first := redirectRequest(http.MethodGet, "https://example.com/feed")
	for _, target := range []string{
		"https://user:secret@example.org/feed",
		"http://user@example.org/feed",
	} {
		req := redirectRequest(http.MethodGet, target)
		err := c.CheckRedirect(req, []*http.Request{first})
		if err == nil {
			t.Fatalf("userinfo target %s was followed", target)
		}
		if !strings.Contains(err.Error(), "跳转") {
			t.Fatalf("userinfo error %q is not a redirect message", err.Error())
		}
	}
}

// TestCheckRedirectRejectsWriteMethodReplay ensures POST/PUT/PATCH/DELETE are not
// replayed, including the POST -> GET rewrite a 301/302 would perform.
func TestCheckRedirectRejectsWriteMethodReplay(t *testing.T) {
	c := redirectTestClient(t)
	for _, initial := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		first := redirectRequest(initial, "https://example.com/feed")
		for _, nextMethod := range []string{initial, http.MethodGet} {
			req := redirectRequest(nextMethod, "https://example.com/feed")
			err := c.CheckRedirect(req, []*http.Request{first})
			if err == nil {
				t.Fatalf("%s -> %s write redirect was followed", initial, nextMethod)
			}
		}
	}
}

// TestCheckRedirectRejectsEmptyVia verifies a missing predecessor chain fails closed
// without indexing via[0] (the old implementation panicked).
func TestCheckRedirectRejectsEmptyVia(t *testing.T) {
	c := redirectTestClient(t)
	req := redirectRequest(http.MethodGet, "https://example.com/feed")
	err := c.CheckRedirect(req, nil)
	if err == nil {
		t.Fatal("empty redirect chain was followed")
	}
	if !strings.Contains(err.Error(), "跳转") {
		t.Fatalf("empty-via error %q is not a redirect message", err.Error())
	}
}

// TestCheckRedirectKeepsChineseWording pins the messages the page explains() maps.
func TestCheckRedirectKeepsChineseWording(t *testing.T) {
	c := redirectTestClient(t)

	// Hop limit: redirectMost is 5, so five predecessors are already too many.
	via := make([]*http.Request, redirectMost)
	for i := range via {
		via[i] = redirectRequest(http.MethodGet, "https://example.com/feed")
	}
	if err := c.CheckRedirect(redirectRequest(http.MethodGet, "https://example.com/next"), via); err == nil ||
		!strings.Contains(err.Error(), "跳转太多次") {
		t.Fatalf("too-many error = %v, want 跳转太多次", err)
	}

	first := redirectRequest(http.MethodGet, "https://example.com/feed")
	if err := c.CheckRedirect(redirectRequest(http.MethodGet, "ftp://example.com/x"), []*http.Request{first}); err == nil ||
		!strings.Contains(err.Error(), "不是 http(s)") {
		t.Fatalf("scheme error = %v, want 不是 http(s)", err)
	}

	httpsFirst := redirectRequest(http.MethodGet, "https://example.com/feed")
	if err := c.CheckRedirect(redirectRequest(http.MethodGet, "http://example.org/x"), []*http.Request{httpsFirst}); err == nil ||
		!strings.Contains(err.Error(), "从 https 跳转到了 http") {
		t.Fatalf("downgrade error = %v, want the downgrade wording", err)
	}
}
