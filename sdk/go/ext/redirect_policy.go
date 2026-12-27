package ext

import (
	"net/http"
	"net/url"
	"strings"
)

// CanonicalHost normalizes a host for origin comparison: surrounding whitespace
// is trimmed, IPv6 square brackets are removed, every trailing root-label dot is
// removed, and the result is lower-cased. For example " [API.Example.COM.] "
// becomes "api.example.com". The host is expected to be host-only; pass
// (*url.URL).Hostname() when a URL may carry a port.
func CanonicalHost(host string) string {
	host = strings.TrimSpace(host)
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	for strings.HasSuffix(host, ".") {
		host = strings.TrimSuffix(host, ".")
	}
	return strings.ToLower(host)
}

// canonicalScheme normalizes a URL scheme for comparison.
func canonicalScheme(scheme string) string {
	return strings.ToLower(strings.TrimSpace(scheme))
}

// effectivePort returns the port a URL connects to when Port() is empty: the
// default port for http (80) or https (443). Other schemes fall back to "".
func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch canonicalScheme(u.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

// SameOrigin reports whether a and b share scheme, canonical host and effective
// port. An explicit default port (http://host:80, https://host:443) is equal to
// the omitted form, and a trailing root dot or IPv6 brackets do not change the
// host. A nil URL is never same-origin.
func SameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return canonicalScheme(a.Scheme) == canonicalScheme(b.Scheme) &&
		CanonicalHost(a.Hostname()) == CanonicalHost(b.Hostname()) &&
		effectivePort(a) == effectivePort(b)
}

// RedirectReason identifies which safety invariant a redirect violated. It lets
// a caller translate the generic rejection into its own wording while keeping
// the decision and the fail-closed checks here.
type RedirectReason string

const (
	// RedirectInvalidChain means the request or its redirect chain is malformed:
	// no predecessor, a nil request/URL, or a nil first/last predecessor.
	RedirectInvalidChain RedirectReason = "invalid_chain"
	// RedirectTooMany means the chain reached MaxRedirects.
	RedirectTooMany RedirectReason = "too_many"
	// RedirectWriteMethod means the first or current request used a write method.
	RedirectWriteMethod RedirectReason = "write_method"
	// RedirectUnsupportedScheme means the target scheme is neither http nor https.
	RedirectUnsupportedScheme RedirectReason = "unsupported_scheme"
	// RedirectUserInfo means the target URL embeds credentials in userinfo.
	RedirectUserInfo RedirectReason = "userinfo"
	// RedirectDowngrade means an https hop was followed by a plaintext target.
	RedirectDowngrade RedirectReason = "https_downgrade"
	// RedirectCrossOrigin means a cross-origin target was not allowed by policy.
	RedirectCrossOrigin RedirectReason = "cross_origin"
)

// RedirectRejectError is returned by NewRedirectCheck when the policy did not
// override ErrorOnReject. Reason names the invariant that failed. Callers that
// configured ErrorOnReject receive that exact error instead (so http.ErrUseLastResponse
// keeps its identity for the standard library's direct comparison).
type RedirectRejectError struct {
	Reason RedirectReason
}

// Error implements error.
func (e *RedirectRejectError) Error() string {
	return "ext: redirect rejected: " + string(e.Reason)
}

// RedirectPolicy configures the safe read-only redirect check built by
// NewRedirectCheck. The zero value is not usable on its own: a nil MaxRedirects
// falls back to 10 and cross-origin redirects are denied by default.
type RedirectPolicy struct {
	// MaxRedirects bounds the number of redirect hops. A non-positive value
	// defaults to 10. A chain with len(via) >= MaxRedirects is refused.
	MaxRedirects int

	// AllowCrossOrigin permits a read redirect to a different origin. When false
	// every cross-origin target is refused.
	AllowCrossOrigin bool

	// AllowCrossOriginHead permits a HEAD request to follow a cross-origin
	// redirect. When false, a cross-origin redirect is refused unless the initial
	// request was GET. Same-origin HEAD redirects are always allowed.
	AllowCrossOriginHead bool

	// ErrorOnTooMany is returned verbatim when the hop limit is reached. When nil
	// the check returns a *RedirectRejectError with Reason RedirectTooMany.
	ErrorOnTooMany error

	// ErrorOnReject is returned verbatim for every invariant failure other than
	// the hop limit. When nil the check returns a *RedirectRejectError carrying
	// the specific Reason. Set it to http.ErrUseLastResponse to make the standard
	// client return the 3xx response instead of an error.
	ErrorOnReject error

	// CheckTarget, when non-nil, runs after every built-in invariant passes. A
	// non-nil error rejects the redirect and is returned verbatim, which lets a
	// domain add host or network guards with its own wording.
	CheckTarget func(req *http.Request, via []*http.Request) error
}

// NewRedirectCheck returns an http.Client.CheckRedirect function that enforces a
// strict, fail-closed read-only redirect policy. It never follows write methods,
// non-http(s) targets, URLs carrying userinfo, or an https-to-http downgrade on
// any hop. Cross-origin redirects are compared against both the first and the
// immediately preceding hop so an A -> B -> A chain cannot sneak credentials
// back to the first origin. Cross-origin follow-ups strip Authorization, Cookie,
// Proxy-Authorization and Referer headers.
func NewRedirectCheck(policy RedirectPolicy) func(*http.Request, []*http.Request) error {
	maxRedirects := policy.MaxRedirects
	if maxRedirects <= 0 {
		maxRedirects = 10
	}
	return func(req *http.Request, via []*http.Request) error {
		last := len(via) - 1
		if req == nil || req.URL == nil || len(via) == 0 ||
			via[0] == nil || via[0].URL == nil ||
			last < 0 || via[last] == nil || via[last].URL == nil {
			return policy.reject(RedirectInvalidChain)
		}
		if len(via) >= maxRedirects {
			if policy.ErrorOnTooMany != nil {
				return policy.ErrorOnTooMany
			}
			return &RedirectRejectError{Reason: RedirectTooMany}
		}
		if !isReadMethod(via[0].Method) || !isReadMethod(req.Method) {
			return policy.reject(RedirectWriteMethod)
		}

		targetScheme := canonicalScheme(req.URL.Scheme)
		if targetScheme != "http" && targetScheme != "https" {
			return policy.reject(RedirectUnsupportedScheme)
		}
		if req.URL.User != nil {
			return policy.reject(RedirectUserInfo)
		}

		// Check every predecessor so http -> https -> http is rejected as well as
		// a first-hop HTTPS downgrade.
		for _, previous := range via {
			if previous != nil && previous.URL != nil &&
				canonicalScheme(previous.URL.Scheme) == "https" && targetScheme != "https" {
				return policy.reject(RedirectDowngrade)
			}
		}

		// Compare with both the first hop and the last predecessor: a chain that
		// leaves the first origin and returns to it must still drop credentials on
		// the return leg.
		crossOrigin := !SameOrigin(req.URL, via[0].URL) || !SameOrigin(req.URL, via[last].URL)
		if crossOrigin {
			if !policy.AllowCrossOrigin {
				return policy.reject(RedirectCrossOrigin)
			}
			if !policy.AllowCrossOriginHead && via[0].Method != http.MethodGet {
				return policy.reject(RedirectCrossOrigin)
			}
			for _, name := range sensitiveRedirectHeaders {
				req.Header.Del(name)
			}
		}

		if policy.CheckTarget != nil {
			if err := policy.CheckTarget(req, via); err != nil {
				return err
			}
		}
		return nil
	}
}

// reject returns the configured rejection error or the default reason-bearing error.
func (p RedirectPolicy) reject(reason RedirectReason) error {
	if p.ErrorOnReject != nil {
		return p.ErrorOnReject
	}
	return &RedirectRejectError{Reason: reason}
}

// sensitiveRedirectHeaders are headers that must never follow a cross-origin redirect. The
// standard library drops some credential headers automatically, but keeps them for
// subdomains and omits Proxy-Authorization, so the policy removes them explicitly. Referer is
// removed as well: before invoking CheckRedirect net/http fills it with the previous hop's
// full URL, which on an HTTPS -> HTTPS redirect can carry a signed query string that must not
// reach another origin.
var sensitiveRedirectHeaders = []string{
	"Authorization",
	"Cookie",
	"Proxy-Authorization",
	"Referer",
}

func isReadMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}
