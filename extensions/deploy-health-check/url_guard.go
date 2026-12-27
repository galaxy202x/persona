package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	maxURLBytes            = 2048
	maxHostBytes           = 253
	maxHostLabelBytes      = 63
	defaultDialTimeout     = 5 * time.Second
	defaultHeaderTimeout   = 5 * time.Second
	defaultIdleConnTimeout = 30 * time.Second
)

var (
	errInvalidEndpointURL  = errors.New("invalid endpoint url")
	errEndpointCredentials = errors.New("endpoint url must not contain credentials")
	errEndpointNotHTTPS    = errors.New("endpoint url must use https")
	errEndpointHostBlocked = errors.New("endpoint url host is not allowed")
)

// metadataAddrs lists well-known cloud metadata service endpoints outside RFC 3927
// link-local space (169.254.0.0/16 is already rejected via IsLinkLocalUnicast).
var metadataAddrs = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"),    // AWS/GCP/Azure/OpenStack IMDS
	netip.MustParseAddr("100.100.100.200"),    // Alibaba Cloud metadata
	netip.MustParseAddr("168.63.129.16"),      // Azure WireServer
	netip.MustParseAddr("192.0.0.192"),        // Oracle Cloud Classic metadata
	netip.MustParseAddr("fd00:ec2::254"),      // AWS IPv6 IMDS
	netip.MustParseAddr("fd00:ec2::23"),       // AWS EKS Pod Identity
	netip.MustParseAddr("fd20:ce::254"),       // Google Cloud IPv6 metadata
	netip.MustParseAddr("fd00:c1::a9fe:a9fe"), // Oracle Cloud IPv6 metadata
	netip.MustParseAddr("fd00:42::42"),        // Scaleway IPv6 metadata
	netip.MustParseAddr("fd00:a9fe:a9fe::1"),  // Akamai / Linode IPv6 metadata
	netip.MustParseAddr("fd00:100::100:200"),  // Alibaba Cloud IPv6 metadata
}

type dialContextKey struct{}

type dialTargetPolicy struct {
	viaProxy            bool
	proxyHostPort       string
	allowDirectLoopback bool
}

type validatedEndpoint struct {
	url                 *url.URL
	allowDirectLoopback bool
}

func containsControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
}

func containsAnySpace(s string) bool {
	return strings.ContainsFunc(s, unicode.IsSpace)
}

// parseStrictPort parses a canonical ASCII decimal TCP port in 1..65535
// (no leading zero, sign, or non-digit characters).
func parseStrictPort(port string) bool {
	if len(port) == 0 || len(port) > 5 || port[0] == '0' {
		return false
	}
	var n uint32
	for i := 0; i < len(port); i++ {
		c := port[i]
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + uint32(c-'0')
	}
	return n >= 1 && n <= 65535
}

// validateHostPort ensures u.Host has no trailing empty port and that any explicit
// port is a canonical TCP port in 1..65535.
func validateHostPort(u *url.URL) bool {
	hostPort := u.Host
	if hostPort == "" || strings.HasSuffix(hostPort, ":") {
		return false
	}
	if strings.HasPrefix(hostPort, "[") {
		end := strings.IndexByte(hostPort, ']')
		if end < 0 {
			return false
		}
		rest := hostPort[end+1:]
		if rest == "" {
			return true
		}
		if rest[0] != ':' {
			return false
		}
		return parseStrictPort(rest[1:])
	}
	if !strings.Contains(hostPort, ":") {
		return true
	}
	_, port, err := net.SplitHostPort(hostPort)
	return err == nil && parseStrictPort(port)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isHexPrefixedNumber(s string) bool {
	if len(s) <= 2 || (s[0] != '0') || (s[1] != 'x' && s[1] != 'X') {
		return false
	}
	for i := 2; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// isValidDNSName verifies a canonical lowercase hostname without trailing dots and
// rejects numeric/hex/octal IPv4 obfuscations whose final label is numeric or 0x-hex.
func isValidDNSName(host string) bool {
	if len(host) == 0 || len(host) > maxHostBytes {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > maxHostLabelBytes {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			isAlnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
			if !isAlnum && c != '-' {
				return false
			}
			if (i == 0 || i == len(label)-1) && c == '-' {
				return false
			}
		}
	}
	last := labels[len(labels)-1]
	if isAllDigits(last) || isHexPrefixedNumber(last) {
		return false
	}
	return true
}

// isExplicitLoopbackAddr matches only canonical 127.0.0.1 or ::1 (excluding 127.0.0.2,
// IPv4-mapped ::ffff:127.0.0.1, and any zoned IPv6 literal).
func isExplicitLoopbackAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" || addr.Is4In6() {
		return false
	}
	if addr.Is4() {
		return addr.As4() == [4]byte{127, 0, 0, 1}
	}
	return addr.IsLoopback()
}

// embeddedIPv4 extracts an IPv4 address carried inside fixed-layout IPv6 transition
// prefixes (NAT64 well-known 64:ff9b::/96, 6to4 2002::/16, Teredo 2001::/32,
// IPv4-compatible ::/96, and IPv4-translated ::ffff:0:0:0/96).
func embeddedIPv4(addr netip.Addr) (netip.Addr, bool) {
	if !addr.Is6() || addr.Is4In6() {
		return netip.Addr{}, false
	}
	b := addr.As16()
	if b[0] == 0x20 && b[1] == 0x02 { // 6to4
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	}
	if b[0] == 0x20 && b[1] == 0x01 && b[2] == 0 && b[3] == 0 { // Teredo
		return netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]}), true
	}
	if b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b &&
		b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 &&
		b[8] == 0 && b[9] == 0 && b[10] == 0 && b[11] == 0 { // NAT64 well-known
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	}
	if b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0 &&
		b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 &&
		b[8] == 0 && b[9] == 0 && b[10] == 0 && b[11] == 0 { // IPv4-compatible ::/96
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	}
	if b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0 &&
		b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 &&
		b[8] == 0xff && b[9] == 0xff && b[10] == 0 && b[11] == 0 { // IPv4-translated
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	}
	return netip.Addr{}, false
}

func isBlockedDirectAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	if addr.IsLoopback() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	if addr.Is4() {
		b := addr.As4()
		if b[0] == 0 || b == [4]byte{255, 255, 255, 255} {
			return true
		}
	}
	for _, meta := range metadataAddrs {
		if addr == meta {
			return true
		}
	}
	return false
}

// isBlockedIP reports whether addr targets a disallowed destination class
// (loopback, link-local, cloud metadata, unspecified/0.0.0.0/8, multicast,
// broadcast, zoned IPv6, or any IPv4-mapped/transition IPv6 carrying one).
func isBlockedIP(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	unmapped := addr.Unmap()
	if isBlockedDirectAddr(unmapped) {
		return true
	}
	if v4, ok := embeddedIPv4(unmapped); ok {
		return isBlockedDirectAddr(v4)
	}
	return false
}

// validateEndpointURL validates a configured health endpoint URL before any request
// is issued. Remote endpoints must use HTTPS without embedded credentials, control
// characters, malformed ports, obfuscated numeric IPs, or blocked literal addresses.
// Plain HTTP is permitted only for explicit canonical loopback hosts (127.0.0.1, ::1,
// or localhost).
func validateEndpointURL(raw string) (validatedEndpoint, error) {
	if !utf8.ValidString(raw) || containsControl(raw) {
		return validatedEndpoint{}, errInvalidEndpointURL
	}
	raw = strings.Trim(raw, " ")
	if raw == "" || len(raw) > maxURLBytes || containsAnySpace(raw) {
		return validatedEndpoint{}, errInvalidEndpointURL
	}
	if strings.ContainsAny(raw, "\\#") {
		return validatedEndpoint{}, errInvalidEndpointURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Fragment != "" {
		return validatedEndpoint{}, errInvalidEndpointURL
	}
	if u.User != nil {
		return validatedEndpoint{}, errEndpointCredentials
	}
	if !validateHostPort(u) {
		return validatedEndpoint{}, errInvalidEndpointURL
	}

	rawHost := u.Hostname()
	if rawHost == "" || strings.Contains(rawHost, "%") || strings.ContainsAny(rawHost, " \t") {
		return validatedEndpoint{}, errInvalidEndpointURL
	}

	var explicitHTTPAllowed bool
	var allowDirectLoopback bool
	if addr, parseErr := netip.ParseAddr(rawHost); parseErr == nil {
		if addr.Zone() != "" {
			return validatedEndpoint{}, errEndpointHostBlocked
		}
		if isExplicitLoopbackAddr(addr) {
			explicitHTTPAllowed = true
			allowDirectLoopback = true
		} else if isBlockedIP(addr) {
			return validatedEndpoint{}, errEndpointHostBlocked
		}
	} else {
		if strings.Contains(rawHost, ":") {
			return validatedEndpoint{}, errInvalidEndpointURL
		}
		canonHost := ext.CanonicalHost(rawHost)
		if !isValidDNSName(canonHost) {
			return validatedEndpoint{}, errInvalidEndpointURL
		}
		if canonHost == "localhost" {
			explicitHTTPAllowed = true
			allowDirectLoopback = true
		}
	}

	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "https":
	case "http":
		if !explicitHTTPAllowed {
			return validatedEndpoint{}, errEndpointNotHTTPS
		}
	default:
		return validatedEndpoint{}, errInvalidEndpointURL
	}

	cp := *u
	cp.Scheme = scheme
	return validatedEndpoint{
		url:                 &cp,
		allowDirectLoopback: allowDirectLoopback,
	}, nil
}

// normalizeTargetURL returns a safe credential-free HTTPS dashboard URL within the
// wire schema length limit, or "" when raw is empty or invalid.
func normalizeTargetURL(raw string) string {
	if !utf8.ValidString(raw) || containsControl(raw) {
		return ""
	}
	raw = strings.Trim(raw, " ")
	if raw == "" || len(raw) > maxURLBytes || containsAnySpace(raw) {
		return ""
	}
	if strings.Contains(raw, "\\") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Host == "" || u.User != nil {
		return ""
	}
	if strings.ToLower(u.Scheme) != "https" || !validateHostPort(u) {
		return ""
	}
	rawHost := u.Hostname()
	if rawHost == "" || strings.Contains(rawHost, "%") || strings.ContainsAny(rawHost, " \t") {
		return ""
	}
	if addr, parseErr := netip.ParseAddr(rawHost); parseErr == nil {
		if addr.Zone() != "" {
			return ""
		}
	} else {
		if strings.Contains(rawHost, ":") || !isValidDNSName(ext.CanonicalHost(rawHost)) {
			return ""
		}
	}
	cp := *u
	cp.Scheme = "https"
	out := cp.String()
	if len(out) > maxURLBytes {
		return ""
	}
	return out
}

func canonicalProxyAddr(u *url.URL) string {
	if u == nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "http":
			port = "80"
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		}
	}
	if port == "" {
		return u.Host
	}
	return net.JoinHostPort(u.Hostname(), port)
}

func newDefaultTransport(
	dial func(ctx context.Context, network, addr string) (net.Conn, error),
	proxy func(*http.Request) (*url.URL, error),
) *http.Transport {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			TLSHandshakeTimeout: 5 * time.Second,
		}
	}
	if proxy != nil {
		tr.Proxy = proxy
	}
	tr.DialContext = dial
	tr.TLSHandshakeTimeout = 5 * time.Second
	tr.ResponseHeaderTimeout = defaultHeaderTimeout
	tr.IdleConnTimeout = defaultIdleConnTimeout
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		cfg := tr.TLSClientConfig.Clone()
		if cfg.MinVersion < tls.VersionTLS12 {
			cfg.MinVersion = tls.VersionTLS12
		}
		tr.TLSClientConfig = cfg
	}
	return tr
}

func defaultLookupIP(ctx context.Context, host string) ([]netip.Addr, error) {
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		addr, ok := netip.AddrFromSlice(ip.IP)
		if !ok {
			continue
		}
		if ip.Zone != "" {
			addr = addr.WithZone(ip.Zone)
		}
		out = append(out, addr)
	}
	return out, nil
}

func defaultDialRaw(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{
		Timeout:   defaultDialTimeout,
		KeepAlive: 30 * time.Second,
	}
	return d.DialContext(ctx, network, addr)
}

// safeDialContext resolves target hosts, rejects any resolution containing a
// disallowed IP class (preventing DNS rebinding and localhost poisoning), and
// dials only validated numeric IP addresses (IP pinning).
func (v *Verifier) safeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	policy, ok := ctx.Value(dialContextKey{}).(dialTargetPolicy)
	dialFn := v.dialRaw
	if dialFn == nil {
		dialFn = defaultDialRaw
	}
	if ok && policy.viaProxy && policy.proxyHostPort != "" && strings.EqualFold(addr, policy.proxyHostPort) {
		return dialFn(ctx, network, addr)
	}

	host, port, err := net.SplitHostPort(addr)
	if err != nil || !parseStrictPort(port) {
		return nil, errEndpointHostBlocked
	}

	var validated []netip.Addr
	if literal, parseErr := netip.ParseAddr(host); parseErr == nil {
		if literal.Zone() != "" {
			return nil, errEndpointHostBlocked
		}
		if policy.allowDirectLoopback && isExplicitLoopbackAddr(literal) {
			validated = []netip.Addr{literal}
		} else if isBlockedIP(literal) {
			return nil, errEndpointHostBlocked
		} else {
			validated = []netip.Addr{literal.Unmap()}
		}
	} else {
		lookupFn := v.lookupIP
		if lookupFn == nil {
			lookupFn = defaultLookupIP
		}
		addrs, lookupErr := lookupFn(ctx, host)
		if lookupErr != nil {
			return nil, lookupErr
		}
		if len(addrs) == 0 {
			return nil, errors.New("no resolved addresses")
		}
		canonHost := ext.CanonicalHost(host)
		validated = make([]netip.Addr, 0, len(addrs))
		for _, a := range addrs {
			if !a.IsValid() || a.Zone() != "" {
				return nil, errEndpointHostBlocked
			}
			if canonHost == "localhost" && policy.allowDirectLoopback {
				if !isExplicitLoopbackAddr(a) {
					return nil, errEndpointHostBlocked
				}
				validated = append(validated, a)
				continue
			}
			if isBlockedIP(a) {
				return nil, errEndpointHostBlocked
			}
			validated = append(validated, a.Unmap())
		}
	}

	var lastErr error
	for _, ip := range validated {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, dialErr := dialFn(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	if lastErr == nil {
		return nil, errEndpointHostBlocked
	}
	return nil, lastErr
}
