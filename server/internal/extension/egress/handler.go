package egress

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
)

func (p *Proxy) handler(fixed string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ext, chk := fixed, (*check)(nil)
		switch {
		case ext == "":
			ext, chk = p.who(r)
			if ext == "" {
				w.Header().Set("Proxy-Authenticate", `Basic realm="persona"`)
				http.Error(w, "persona: this proxy is for the hub's extensions", http.StatusProxyAuthRequired)
				return
			}
		default:
			if bound, ok := r.Context().Value(runtimeCheckKey{}).(*check); ok {
				chk = bound
			} else if len(r.Header.Values("Proxy-Authorization")) > 0 {
				// A request on a fixed-identity socket with no Proxy-Authorization header is ordinary.
				// Any presented Proxy-Authorization must name a single live settings check of this
				// extension, never fall back to ordinary authority.
				chk = p.checkOf(r, fixed)
				if chk == nil {
					if r.URL.Host == "" && r.URL.Path == RuntimeFetchPath {
						// This path never enters runtimeFetch's body deadline; do not let net/http
						// drain an incomplete hostile body before rejecting it.
						w.Header().Set("Connection", "close")
					}
					http.Error(w, "persona: settings check credential unavailable", http.StatusForbidden)
					return
				}
			}
		}
		ctx, finish, live := p.requestLifetime(r.Context(), ext, chk)
		if !live {
			http.Error(w, "extension registration unavailable", http.StatusForbidden)
			return
		}
		defer finish()
		if r.Method == http.MethodConnect {
			ctx = context.WithValue(ctx, connectDialKey{}, true)
		}
		r = r.WithContext(ctx)
		if fixed != "" && r.URL.Host == "" && r.URL.Path == RuntimeFetchPath {
			p.runtimeFetch(w, r, fixed, chk)
			return
		}
		rule, ok := p.rule(ext)
		if !ok {
			http.Error(w, "persona: this extension is not running", http.StatusForbidden)
			return
		}
		if chk != nil {
			rule.Targets = chk.targets // what the proposed settings name, in place of the saved ones
		}
		broker, _ := r.Context().Value(runtimeFetchKey{}).(bool)
		hostport := r.Host
		if r.Method != http.MethodConnect {
			if r.URL.Host == "" || (r.URL.Scheme != "http" && !(broker && r.URL.Scheme == "https")) {
				http.Error(w, "persona: only http:// requests and CONNECT", http.StatusBadRequest)
				return
			}
			hostport = r.URL.Host
		}
		defaultPort := "80"
		if r.Method == http.MethodConnect || r.URL.Scheme == "https" {
			defaultPort = "443"
		}
		host, port, ok := parseRequestHostPort(hostport, defaultPort)
		if !ok {
			http.Error(w, "persona: invalid host or port", http.StatusBadRequest)
			return
		}
		connect := r.Method == http.MethodConnect || r.URL.Scheme == "https"
		route := decideHostRoute(rule, host, port, connect, p.ownPort, p.hubPort)
		p.count(ext, host, route.allowed)
		if !route.allowed {
			if route.local && p.ownPort(port) && (rule.Loopback() || isSelfIP(host)) {
				p.logf("extension %s: refused %s:%s (the proxy itself)", ext, host, port)
				http.Error(w, fmt.Sprintf("persona: %s:%s is this proxy", host, port), http.StatusForbidden)
				return
			}
			// Say it is the sandbox's egress rule, with the port, in the log and in what the program reads: a connector
			// that only reports "unreachable" is then traced to the missing grant (#15707).
			p.logf("extension %s: sandbox egress refused %s:%s (not in its permissions.network, its settings addresses or the hosts its owner allowed)", ext, host, port)
			http.Error(w, fmt.Sprintf("persona sandbox egress: %s:%s is not in this extension's permissions.network, its settings addresses or the hosts its owner allowed", host, port), http.StatusForbidden)
			return
		}
		dial := func() (net.Conn, error) {
			var c net.Conn
			var err error
			switch {
			case route.hub:
				c, err = p.dial(ctx, "tcp", p.HubAddr)
			case route.local:
				c, err = p.dial(ctx, "tcp", net.JoinHostPort(route.loopbackDial, port))
			case route.configured:
				if broker {
					c, err = p.runtimeDial(ctx, host, port, true)
				} else {
					c, err = p.dialConfigured(ctx, host, port)
				}
			default:
				if broker {
					c, err = p.runtimeDial(ctx, host, port, false)
				} else {
					c, err = p.dialOut(ctx, host, port, rule)
				}
			}
			if c != nil {
				context.AfterFunc(ctx, func() { _ = c.Close() })
			}
			return c, err
		}
		if r.Method == http.MethodConnect || isUpgrade(r) {
			p.tunnel(w, r, dial)
			return
		}
		p.forward(w, r, ext, dial)
	})
}

type hostRoute struct {
	allowed      bool
	hub          bool
	local        bool
	configured   bool
	loopbackDial string
}

func loopbackDialIP(host string) string {
	if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		return "::1"
	}
	return "127.0.0.1"
}

// decideHostRoute authorizes a canonical host:port against rule and selects its
// dial path. Explicitly allowed loopback hosts (LocalHost, localhost, 127.0.0.1,
// ::1) always dial the host loopback directly so localhost never fails DNS/SSRF
// loopback checks and literal loopback traffic never leaks to an upstream proxy.
func decideHostRoute(rule Rule, host, port string, connect bool, isOwnPort, isHubPort func(string) bool) hostRoute {
	route := hostRoute{
		hub:          host == HubHost,
		local:        host == LocalHost,
		loopbackDial: "127.0.0.1",
	}
	switch {
	case route.hub:
		route.allowed = rule.Hub
	case route.local:
		if rule.Loopback() && !isOwnPort(port) && !isHubPort(port) {
			route.allowed = true
		} else if lip, ok := rule.loopbackTarget(port, connect); ok && !isOwnPort(port) && !isHubPort(port) {
			route.allowed, route.loopbackDial = true, lip
		}
	default:
		route.allowed = Matches(host, rule.Hosts)
		selfBlocked := false
		if route.allowed && (IsLoopbackHost(host) || isSelfIP(host)) {
			if isOwnPort(port) {
				route.allowed, route.local, selfBlocked = false, true, true
			} else if isHubPort(port) {
				route.allowed, selfBlocked = false, true
			} else if IsLoopbackHost(host) {
				route.local = true
				route.loopbackDial = loopbackDialIP(host)
			}
		}
		if !route.allowed && !selfBlocked && rule.target(host, port, connect) {
			if IsLoopbackHost(host) {
				if !isOwnPort(port) && !isHubPort(port) {
					route.allowed, route.local = true, true
					route.loopbackDial = loopbackDialIP(host)
				}
			} else {
				route.allowed, route.configured = true, true
			}
		}
		// A host the owner allowed is reached the way a settings address is (dialConfigured): never this machine
		// by name, and each answer of its name checked (#5697).
		if !route.allowed && !selfBlocked && rule.owned(host, port) && !IsLoopbackHost(host) {
			route.allowed, route.configured = true, true
		}
	}
	return route
}

// farHost is the Host header a request for hostport goes on with: the hub's address for HubHost, the loopback (with
// the port as written) for LocalHost, else def.
func (p *Proxy) farHost(hostport, def string) string {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = hostport, ""
	}
	switch strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), ".")) {
	case HubHost:
		return p.HubAddr
	case LocalHost:
		if port == "" {
			return "127.0.0.1"
		}
		return net.JoinHostPort("127.0.0.1", port)
	}
	return def
}

// parseRequestHostPort strictly parses and canonicalizes a proxy target host[:port].
// It accepts at most one enclosing IPv6 bracket pair, at most one trailing dot, and
// canonical decimal ports in 1..65535 (no leading zero, sign, or service name).
func parseRequestHostPort(hostport, defaultPort string) (host, port string, ok bool) {
	if hostport == "" {
		return "", "", false
	}
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		if _, valid := parseStrictPort(p); !valid {
			return "", "", false
		}
		host, port = h, p
	} else {
		if strings.HasPrefix(hostport, "[") && strings.HasSuffix(hostport, "]") {
			inner := hostport[1 : len(hostport)-1]
			if inner == "" || strings.ContainsAny(inner, "[]%") || net.ParseIP(inner) == nil {
				return "", "", false
			}
			host, port = inner, defaultPort
		} else if !strings.ContainsAny(hostport, ":[]") {
			host, port = hostport, defaultPort
		} else {
			return "", "", false
		}
	}
	if host == "" || strings.ContainsAny(host, "[]% \t\r\n") || strings.HasSuffix(host, "..") {
		return "", "", false
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return "", "", false
	}
	return host, port, true
}

// isSelfIP reports whether host is a literal loopback or unspecified/0.0.0.0/8 IP address
// (including one carried in a fixed-layout IPv6 address) that can route back to this
// machine's loopback listener.
func isSelfIP(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if isSelfDirect(ip) {
		return true
	}
	v4, ok := embeddedIPv4(ip)
	return ok && isSelfDirect(v4)
}

func isUpgrade(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") && r.Header.Get("Upgrade") != ""
}
