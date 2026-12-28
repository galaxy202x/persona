package egress

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const RuntimeFetchPath = "/__persona_runtime_fetch"
const RuntimeBodyMost = 8 << 20

// HEAD's entity length is metadata, not the length of the broker's POST response.
const RuntimeHeadLengthHeader = "X-Persona-Runtime-Head-Content-Length"

// runtimeFetch is a bounded bridge to the existing fixed-identity proxy policy, not
// another network policy. It is exposed only on an extension's registered unix listener.
func (p *Proxy) runtimeFetch(w http.ResponseWriter, r *http.Request, ext string, chk *check) {
	// Bound broker-owned allocations globally as well as per registration.
	p.mu.Lock()
	if p.runtimeActive == nil {
		p.runtimeActive = map[string]int{}
	}
	if p.runtimeTotal >= 8 || p.runtimeActive[ext] >= 4 {
		p.mu.Unlock()
		// Rejection happens before the admitted request's body deadline. Never
		// let net/http drain an incomplete body while flushing this response.
		w.Header().Set("Connection", "close")
		http.Error(w, "fetch broker busy", http.StatusTooManyRequests)
		return
	}
	p.runtimeTotal++
	p.runtimeActive[ext]++
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.runtimeTotal--
		p.runtimeActive[ext]--
		if p.runtimeActive[ext] == 0 {
			delete(p.runtimeActive, ext)
		}
		p.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	requestBody := r.Body
	controller := http.NewResponseController(w)
	deadline, _ := ctx.Deadline()
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline)
	afterDone := make(chan struct{})
	stopClose := context.AfterFunc(ctx, func() {
		defer close(afterDone)
		// Body.Close may wait behind a Read holding net/http's body mutex.
		// Interrupt both directions first: a raw guest may stop reading a
		// forwarded response as well as stop sending its request body.
		now := time.Now()
		_ = controller.SetReadDeadline(now)
		_ = controller.SetWriteDeadline(now)
		_ = requestBody.Close()
	})
	defer func() {
		if !stopClose() {
			<-afterDone
		}
	}()
	fail := func(msg string, code int) {
		if ctx.Err() != nil {
			w.Header().Set("Connection", "close")
		}
		http.Error(w, msg, code)
	}
	r = r.WithContext(ctx)
	if r.Method != http.MethodPost {
		fail("POST required", http.StatusMethodNotAllowed)
		return
	}
	var in struct {
		URL     string            `json:"url"`
		Method  string            `json:"method"`
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 12<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		fail("invalid fetch request", http.StatusBadRequest)
		return
	}
	u, err := url.Parse(in.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" || u.User != nil || in.Method == "CONNECT" {
		fail("invalid fetch target", http.StatusBadRequest)
		return
	}
	body, err := base64.StdEncoding.DecodeString(in.Body)
	if err != nil || len(body) > RuntimeBodyMost {
		fail("fetch body too large", http.StatusRequestEntityTooLarge)
		return
	}
	out, err := http.NewRequestWithContext(r.Context(), in.Method, u.String(), bytes.NewReader(body))
	if err != nil {
		fail("invalid fetch method", http.StatusBadRequest)
		return
	}
	for k, v := range in.Headers {
		switch http.CanonicalHeaderKey(k) {
		case "Proxy-Authorization", "Proxy-Connection", "Connection", "Upgrade", "Host", "Content-Length", "Transfer-Encoding", "Trailer":
			continue
		}
		out.Header.Set(k, v)
	}
	// HTTPS is forwarded by the same policy using a TLS connection after its approved dial.
	out = out.WithContext(context.WithValue(out.Context(), runtimeFetchKey{}, true))
	if chk != nil {
		// Only the outer broker credential selects this immutable check. Guest JSON carries no identity or targets.
		out = out.WithContext(context.WithValue(out.Context(), runtimeCheckKey{}, chk))
	}
	p.handler(ext).ServeHTTP(&boundedResponse{ResponseWriter: w, left: RuntimeBodyMost}, out)
}

type runtimeFetchKey struct{}
type runtimeCheckKey struct{}

type boundedResponse struct {
	http.ResponseWriter
	left int
}

func (w *boundedResponse) Write(b []byte) (int, error) {
	if len(b) > w.left {
		return 0, errors.New("runtime response exceeds 8 MiB")
	}
	n, err := w.ResponseWriter.Write(b)
	w.left -= n
	return n, err
}

// requestLifetime binds pending HTTP, tunnels and native relays to one registration, and to the settings check chk
// when the request came with its credential (nil: the program's own).
// Cancellation on replacement, settings changes or revocation closes only that extension's I/O; a check's revocation
// or end of time closes only the I/O opened with its credential.
func (p *Proxy) requestLifetime(parent context.Context, ext string, chk *check) (context.Context, func(), bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, nil, false
	}
	if _, ok := p.rules[ext]; !ok {
		return nil, nil, false
	}
	if chk != nil && p.liveCheckLocked(chk.cred) != chk {
		return nil, nil, false
	}
	if p.active == nil {
		p.active = map[string]map[*ioLease]struct{}{}
	}
	if p.active[ext] == nil {
		p.active[ext] = map[*ioLease]struct{}{}
	}
	if len(p.active[ext]) >= 128 {
		return nil, nil, false
	}
	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	if chk != nil {
		ctx, cancel = context.WithDeadline(parent, chk.expires)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	lease := &ioLease{cancel: cancel}
	p.active[ext][lease] = struct{}{}
	if chk != nil {
		chk.leases[lease] = struct{}{}
	}
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			cancel()
			p.mu.Lock()
			delete(p.active[ext], lease)
			if chk != nil {
				delete(chk.leases, lease)
			}
			p.mu.Unlock()
		})
	}, true
}

type ioLease struct{ cancel context.CancelFunc }

func (p *Proxy) cancelIOLocked(ext string) {
	for lease := range p.active[ext] {
		lease.cancel()
	}
	delete(p.active, ext)
}

// runtimeDial retains proxy registration policy but pins the checked DNS address
// even through an upstream CONNECT. A proxy must not resolve the hostname again.
// Every address is checked before any is dialed; dialRace then tries only those.
func (p *Proxy) runtimeDial(ctx context.Context, host, port string, configured bool) (net.Conn, error) {
	upstream := p.Upstream
	if upstream == nil {
		upstream = fromEnvironment
	}
	up, err := upstream(&url.URL{Scheme: "https", Host: net.JoinHostPort(host, port)})
	if err != nil {
		return nil, err
	}
	ips, err := p.resolveForRoute(ctx, host, up)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, errors.New("egress target has no addresses")
	}
	for _, ip := range ips {
		if configured && !p.forSettings(ip, port) {
			return nil, errNotForSettings
		}
		if !configured {
			if net.ParseIP(host) == nil {
				if !p.forSettings(ip, port) {
					return nil, errInternal
				}
			} else if p.isSelfService(ip, port) {
				return nil, errInternal
			}
		}
	}
	// The fetch transport handles both HTTP and HTTPS. Its address race uses the
	// resolver's preference: a CONNECT hint can come from a TLS alert, and the
	// transport has no tunnel failover if that address fails its handshake.
	c, err := dialRace(ctx, ips, port, p.dialAttemptFor(up))
	if err != nil {
		return nil, fmt.Errorf("egress dial failed: %w", err)
	}
	return c, nil
}

var _ io.Writer = (*boundedResponse)(nil)
