package main

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// network is how the extension reaches Discord: through the proxy the user set (the secret proxy: http://,
// https://, socks5:// or socks5h://, which Go's HTTP client speaks), else as the environment says (HTTPS_PROXY; in the sandbox
// that is the hub's egress proxy, which lets only the manifest's hosts through). A proxy that does not work fails
// every request rather than being bypassed.
type network struct {
	proxy *url.URL
}

// parseProxy reads the proxy secret. Its errors never repeat the value, which can carry a password.
func parseProxy(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !utf8.ValidString(trimmed) || strings.Contains(trimmed, "\\") {
		return nil, errors.New("not a URL")
	}
	for _, r := range trimmed {
		if r <= 0x20 || r == 0x7f {
			return nil, errors.New("not a URL")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, errors.New("not a URL")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, errors.New("not http://, https://, socks5:// or socks5h://") // never echo it: a pasted "user:password@host" parses as a scheme
	}
	if u.Hostname() == "" || u.Port() == "" {
		return nil, errors.New("no host or port")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("invalid port")
	}
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("a path or query")
	}
	return u, nil
}

// proxyURLSecrets returns every decoded and URL-encoded form (query-escaped,
// path/userinfo-escaped, and raw Userinfo encoding) of both username and
// password embedded in u, longest first so shorter substrings do not partially
// mask longer encoded values.
func proxyURLSecrets(u *url.URL) []string {
	if u == nil || u.User == nil {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	addVariant := func(v string) {
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	add := func(s string) {
		if s == "" {
			return
		}
		addVariant(s)
		addVariant(url.QueryEscape(s))
		addVariant(url.PathEscape(s))
	}
	if pw, ok := u.User.Password(); ok {
		add(pw)
	}
	if user := u.User.Username(); user != "" {
		add(user)
	}
	if rawUser, rawPass, hasPass := strings.Cut(u.User.String(), ":"); hasPass {
		addVariant(rawUser)
		addVariant(rawPass)
	} else {
		addVariant(rawUser)
	}
	slices.SortFunc(out, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return out
}

// proxySecrets returns sensitive credential values embedded in the proxy URL for error redaction.
func (n network) proxySecrets() []string {
	return proxyURLSecrets(n.proxy)
}

// httpClient is the client for Discord's REST API. Every request also has the deadline of its call.
func (n network) httpClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone() // Proxy: the environment's
	if n.proxy != nil {
		tr.Proxy = http.ProxyURL(n.proxy)
	}
	return &http.Client{
		Transport: tr,
		Timeout:   45 * time.Second,
		// A redirect is not followed: Go would send the Bot token on to another origin.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
