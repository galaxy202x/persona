package main

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The Feishu AppLink opens a tab in the desktop client's left navigation (Feishu 7.5+).
// The url parameter is percent-encoded the same way as JavaScript's encodeURIComponent.
const applink = "https://applink.feishu.cn/client/web_url/open?mode=appCenter&url="

var (
	errNoHubURL = errors.New("还没有 hub 的对外地址：在这个扩展的设置里填「hub 对外地址」")
	errBadPath  = errors.New("path 要是站内相对路径（以 / 开头、不是完整 URL、不含 ..）")
)

type badBaseURLError struct {
	raw string
}

func (e *badBaseURLError) Error() string {
	return fmt.Sprintf("「%s」不是 http(s) 地址", e.raw)
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func sanitizeBadBase(raw string) string {
	raw = strings.ToValidUTF8(raw, "\uFFFD")
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, redactURLToken(cur.String()))
			cur.Reset()
		}
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f {
			flush()
			continue
		}
		cur.WriteRune(r)
	}
	flush()
	return clip(strings.Join(tokens, " "), 80)
}

func redactURLToken(tok string) string {
	suffix := ""
	if idx := strings.IndexAny(tok, "?#"); idx >= 0 {
		suffix = string(tok[idx]) + "[REDACTED]"
		tok = tok[:idx]
	}
	authStart := 0
	if schemeIdx := strings.Index(tok, "://"); schemeIdx >= 0 {
		authStart = schemeIdx + 3
	}
	authEnd := len(tok)
	if slashIdx := strings.IndexAny(tok[authStart:], "/\\"); slashIdx >= 0 {
		authEnd = authStart + slashIdx
	}
	if at := strings.LastIndexByte(tok[authStart:authEnd], '@'); at >= 0 {
		tok = tok[:authStart] + "[REDACTED]" + tok[authStart+at:]
	}
	return tok + suffix
}

func validOptionalHostPort(u *url.URL) bool {
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	port := u.Port()
	if port == "" {
		return true
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func validBasePath(u *url.URL) bool {
	if u.Path == "" {
		return true
	}
	for _, seg := range strings.Split(u.EscapedPath(), "/") {
		if seg == ".." {
			return false
		}
		unesc, err := url.PathUnescape(seg)
		if err != nil || unesc == ".." || strings.ContainsAny(unesc, "/\\") || hasControlChar(unesc) {
			return false
		}
	}
	return true
}

// normalizeBase is the hub address without its trailing slash, or why it cannot be one. A path already in the
// address (a hub behind a prefix) is kept; only a trailing slash is dropped so the path below joins cleanly.
func normalizeBase(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errNoHubURL
	}
	if hasControlChar(raw) || strings.ContainsAny(raw, " \t\\") || !utf8.ValidString(raw) {
		return "", &badBaseURLError{raw: sanitizeBadBase(raw)}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#") {
		return "", &badBaseURLError{raw: sanitizeBadBase(raw)}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", &badBaseURLError{raw: sanitizeBadBase(raw)}
	}
	if !validOptionalHostPort(u) || !validBasePath(u) {
		return "", &badBaseURLError{raw: sanitizeBadBase(raw)}
	}
	u.Scheme = scheme
	return strings.TrimRight(u.String(), "/"), nil
}

// validPath says whether p is a same-site relative path: it starts with one /, is not a full or scheme-relative URL,
// and has no .. segment. Query and hash are kept as they are (a .. there is not a path step).
func validPath(p string) bool {
	if !utf8.ValidString(p) || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.Contains(p, "://") ||
		strings.Contains(p, "\\") || hasControlChar(p) {
		return false
	}
	before, _, _ := strings.Cut(p, "?")
	before, _, _ = strings.Cut(before, "#")
	for _, seg := range strings.Split(before, "/") {
		if seg == ".." {
			return false
		}
		unesc, err := url.PathUnescape(seg)
		if err != nil || unesc == ".." || strings.ContainsAny(unesc, "/\\") || hasControlChar(unesc) {
			return false
		}
	}
	return true
}

// buildLink is the Feishu applink for path (a same-site relative path) on the hub's address; target is the page it
// opens.
func (a *app) buildLink(path string) (link, target string, err error) {
	hubURL, _, _ := a.snapshot()
	return buildLinkFor(hubURL, path)
}

func buildLinkFor(hubURL, path string) (link, target string, err error) {
	base, err := normalizeBase(hubURL)
	if err != nil {
		return "", "", err
	}
	if path == "" {
		path = "/"
	}
	if !validPath(path) {
		return "", "", errBadPath
	}
	target = base + path
	return applink + uriComponent(target), target, nil
}

// uriComponent percent-encodes s the way JavaScript's encodeURIComponent does: everything but A-Z a-z 0-9 - _ . ! ~
// * ' ( ) becomes %XX, each byte of UTF-8 on its own. The applink's url parameter wants exactly this.
func uriComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if c := s[i]; uriSafe(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		}
	}
	return b.String()
}

func uriSafe(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
		c == '-' || c == '_' || c == '.' || c == '!' || c == '~' || c == '*' || c == '\'' || c == '(' || c == ')'
}

// clip cuts s to at most n characters, on a rune boundary.
func clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n == 1 {
		return "…"
	}
	return string(r[:n-1]) + "…"
}
