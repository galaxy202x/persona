package hub

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/federation/voice"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/peercount"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
)

// Authenticated peer streams carry node upgrades and member HTTP requests toward their destination.
const (
	hdrPeerTTL    = "X-Persona-Peer-Ttl"
	hdrPeerSource = "X-Persona-Peer-Source" // a forwarded app request: "<lan|public> <client address> <tls|plain>"
	hdrPeerNode   = "X-Persona-Peer-Node"   // a node stream: "<hub_id>/<machine id>", asked by hdrPeerFrom
	hdrPeerTunnel = "X-Persona-Peer-Tunnel" // a raw-TLS Persona Link tunnel: "<primary hub_id>", asked by hdrPeerFrom
	hdrPeerClient = "X-Persona-Peer-Client" // the observed client IP for a tunneled Persona Link connection
	hdrPeerFrom   = "X-Persona-Peer-From"
	// hdrPeerLocal marks a request originated on a member hub's loopback with that member's master token (for example
	// the member's local voice subprocess querying sessions/machines while the primary is online but its voice is
	// unavailable). Stripped unconditionally from client requests and trusted only from a paired member of this group.
	hdrPeerLocal = "X-Persona-Peer-Local"
)

type incomingPeerKey struct{}

// Only acceptPeerStream can put a connection on the peer listener.
type incomingPeerConn struct {
	net.Conn
	link *federation.Link
}

// forwardedLocalKey marks a peer-forwarded request that originated on a member hub's own loopback with its master token.
type forwardedLocalKey struct{}

func forwardedLocal(r *http.Request) bool {
	ok, _ := r.Context().Value(forwardedLocalKey{}).(bool)
	return ok
}

// peerIdentityOf is what this hub's verdict tells a member about p.
func peerIdentityOf(p principal) federation.PeerIdentity {
	id := federation.PeerIdentity{Role: p.Role, ID: p.ID, Name: p.Name, RegisteredDevice: p.registeredDevice,
		ExpiresAt: p.ExpiresAt, Pair: p.PairHash != ""}
	if p.signed != nil {
		signed := federation.SignedClient(*p.signed) // a field missing on either side does not compile
		id.Signed = &signed
	}
	return id
}

// principalOfPeer is the caller the primary verified, as this member serves it.
func principalOfPeer(id federation.PeerIdentity) principal {
	p := principal{ID: id.ID, Name: id.Name, Role: id.Role, registeredDevice: id.RegisteredDevice, ExpiresAt: id.ExpiresAt}
	if id.Pair {
		p.PairHash = "peer"
	}
	if id.Signed != nil {
		signed := signedClient(*id.Signed)
		p.signed = &signed
	}
	return p
}

// forwardedKey marks a request a member passed on: the source it judged (ingress.go reads it).
type forwardedKey struct{}

type forwardedSource struct {
	src source
	ip  netip.Addr
	tls bool
}

func forwardedOf(r *http.Request) (forwardedSource, bool) {
	f, ok := r.Context().Value(forwardedKey{}).(forwardedSource)
	return f, ok
}

// peerServer serves the streams other hubs open: each is one HTTP connection to this hub.
type peerServer struct{ ln *chanListener }

type chanListener struct {
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return pipeAddr{} }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "peer" }

func (h *Hub) startPeerServer(ctx context.Context) {
	ms := &h.mesh
	ms.mu.Lock()
	if ms.server != nil {
		ms.mu.Unlock()
		return
	}
	ps := &peerServer{ln: &chanListener{ch: make(chan net.Conn), done: make(chan struct{})}}
	srv := &http.Server{Handler: http.HandlerFunc(h.servePeerHTTP), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
		BaseContext: func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, incomingPeerKey{}, c.(incomingPeerConn).link)
		}}
	ms.server = ps
	ms.mu.Unlock()
	context.AfterFunc(ctx, func() { _ = srv.Close() })
	go srv.Serve(ps.ln)
}

// acceptPeerStream takes a stream the other hub opened: one connection to this hub's peer server.
func (h *Hub) acceptPeerStream(l *federation.Link, id string) error {
	ms := &h.mesh
	ms.mu.Lock()
	ps := ms.server
	ms.mu.Unlock()
	if ps == nil {
		return errors.New("not serving other hubs")
	}
	if err := l.Mux.Open(id); err != nil {
		return err
	}
	mine, theirs := net.Pipe()
	l.Mux.Start(id, theirs)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case ps.ln.ch <- incomingPeerConn{mine, l}:
		return nil
	case <-ps.ln.done:
	case <-l.Ctx.Done():
	case <-timer.C:
	}
	_ = mine.Close()
	return errors.New("not serving other hubs")
}

type peerCopyPool struct{ pool sync.Pool }

var peerCopyBuffers = peerCopyPool{pool: sync.Pool{New: func() any { return new([32 << 10]byte) }}}

func (p *peerCopyPool) Get() []byte  { return p.pool.Get().(*[32 << 10]byte)[:] }
func (p *peerCopyPool) Put(b []byte) { p.pool.Put((*[32 << 10]byte)(b)) }

// Proxy HTTP/1.1 over streams opened on this link.
func (h *Hub) setupPeerHTTP(l *federation.Link) {
	l.Transport = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return l.DialStream(ctx)
		},
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
	}
	l.Proxy = &httputil.ReverseProxy{
		BufferPool: &peerCopyBuffers,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", "peer", "peer"
			compat.SetHeader(pr.Out.Header, hdrPeerTTL, strconv.Itoa(federation.TTL(pr.In.Context())-1))
			pr.Out.Header.Del("X-Forwarded-For")
		},
		Transport:      l.Transport,
		FlushInterval:  -1,
		ModifyResponse: finishUpgrade,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return
			}
			if strings.HasPrefix(r.URL.Path, publicshare.AgentSharePrefix) {
				publicshare.ShareHeaders(w)
				publicshare.ShareNotFound(w)
				return
			}
			if isPublicArtifactStateRoute(r.URL.Path) {
				h.artifactStateUnavailable(w, r) // the page retries; a 404 would say the page is gone
				return
			}
			if isPublicArtifactRoute(r.URL.Path) {
				artifactNotFound(w, r)
				return
			}
			if isArtifactAPIRoute(r.URL.Path) {
				h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
				return
			}
			writeCode(w, http.StatusBadGateway, "hub_unreachable", i18n.T(h.requestLang(r), "hub-peer_http.forward_failed", i18n.Args{"err": err.Error()}), nil)
		},
	}
}

func (h *Hub) meshLoopError(w http.ResponseWriter, r *http.Request) {
	writeCode(w, http.StatusLoopDetected, "mesh_loop", i18n.T(h.requestLang(r), "hub-peer_http.loop"), nil)
}

// Only the authenticated peer listener accepts these forwarding headers.
func (h *Hub) servePeerHTTP(w http.ResponseWriter, r *http.Request) {
	for _, header := range [...]string{hdrPeerTTL, hdrPeerSource, hdrPeerNode, hdrPeerTunnel, hdrPeerClient, hdrPeerFrom, hdrPeerLocal, federation.PeerAuthHeader} {
		if compat.HeaderConflict(r.Header, header) {
			writeErr(w, http.StatusBadRequest, errors.New("conflicting peer headers"))
			return
		}
	}
	incoming, _ := r.Context().Value(incomingPeerKey{}).(*federation.Link)
	if incoming != nil && !h.peerComponent().ActivePeer(incoming) {
		writeErr(w, http.StatusForbidden, federation.ErrLinkUnpaired)
		return
	}
	ttl, err := strconv.Atoi(compat.Header(r.Header, hdrPeerTTL))
	if err != nil || ttl <= 0 || ttl > federation.MeshTTL {
		h.meshLoopError(w, r)
		return
	}
	r = r.WithContext(federation.WithTTL(r.Context(), ttl))
	if target := compat.Header(r.Header, hdrPeerNode); target != "" {
		// Reject a node stream that has returned to its opener, including requests from legacy members.
		if compat.Header(r.Header, hdrPeerFrom) == h.hubID() {
			h.meshLoopError(w, r)
			return
		}
		hub, mid, _ := strings.Cut(target, "/")
		if hub != h.hubID() {
			if !h.meshForwardTo(w, r, hub) {
				writeCode(w, http.StatusServiceUnavailable, "hub_unreachable", i18n.T(h.requestLang(r), "hub-peer_http.unreachable"), nil)
			}
			return
		}
		h.serveNodeOpen(w, r, compat.Header(r.Header, hdrPeerFrom), mid)
		return
	}
	if target := compat.Header(r.Header, hdrPeerTunnel); target != "" {
		if compat.Header(r.Header, hdrPeerFrom) == h.hubID() {
			h.meshLoopError(w, r)
			return
		}
		if target != h.hubID() {
			if !h.meshForwardTo(w, r, target) {
				writeCode(w, http.StatusServiceUnavailable, "hub_unreachable", i18n.T(h.requestLang(r), "hub-peer_http.unreachable"), nil)
			}
			return
		}
		h.peerComponent().ServeTunnelOpen(w, r, compat.Header(r.Header, hdrPeerFrom))
		return
	}
	fs, ok := parseForwardedSource(compat.Header(r.Header, hdrPeerSource))
	if !ok || !strings.HasPrefix(r.URL.Path, "/api/") {
		writeErr(w, http.StatusBadRequest, errors.New("not a request another hub may pass on"))
		return
	}
	if !h.peerComponent().IsCenter() {
		compat.DelHeader(r.Header, hdrPeerLocal)
		compat.DelHeader(r.Header, federation.PeerAuthHeader)
		h.forwardToCenter(w, r) // on the way to the center
		return
	}
	api, _ := h.mesh.centerAPI.Load().(http.Handler)
	if api == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("not serving yet"))
		return
	}
	localHub := compat.Header(r.Header, hdrPeerLocal)
	compat.DelHeader(r.Header, hdrPeerSource)
	compat.DelHeader(r.Header, hdrPeerTTL)
	compat.DelHeader(r.Header, hdrPeerLocal)
	compat.DelHeader(r.Header, federation.PeerAuthHeader)
	r.RemoteAddr = net.JoinHostPort(fs.ip.String(), "0")
	if fs.tls {
		r.TLS = &tls.ConnectionState{HandshakeComplete: true} // it reached the member over TLS
	}
	r = r.WithContext(context.WithValue(r.Context(), forwardedKey{}, fs))
	if localHub != "" && fs.src == sourceLAN && incoming != nil && localHub == incoming.HubID && r.Header.Get("Authorization") == "" {
		if rec := h.peerComponent().RecordOf(localHub); rec != nil && rec.Center == h.hubID() {
			r = r.WithContext(context.WithValue(r.Context(), forwardedLocalKey{}, true))
		}
	}
	h.privateNetworkOnly(api).ServeHTTP(federation.WithPeerVerdict(w, r))
}

func parseForwardedSource(v string) (forwardedSource, bool) {
	f := strings.Fields(v)
	if len(f) != 3 || f[2] != "tls" && f[2] != "plain" {
		return forwardedSource{}, false
	}
	if f[0] != "lan" && f[0] != "public" {
		return forwardedSource{}, false
	}
	ip, err := netip.ParseAddr(f[1])
	if err != nil {
		return forwardedSource{}, false
	}
	src := sourceLAN
	if f[0] == "public" {
		src = sourcePublic
	}
	return forwardedSource{src: src, ip: ip, tls: f[2] == "tls"}, true
}

// meshForwardTo passes the request on toward hub `to`; false (nothing written) when there is no way there.
func (h *Hub) meshForwardTo(w http.ResponseWriter, r *http.Request, to string) bool {
	l := h.peerComponent().NextLink(to)
	if l == nil || l.Proxy == nil {
		return false
	}
	from, _ := r.Context().Value(incomingPeerKey{}).(*federation.Link)
	if federation.TTL(r.Context()) <= 1 || from != nil && from.HubID == l.HubID {
		h.meshLoopError(w, r)
		return true
	}
	// Go's HTTP/1 server would close the body as the answer starts, while the proxy may still read it:
	// docs/lessons/server.md, "A reverse proxy behind an HTTP/1 server enables full duplex".
	_ = http.NewResponseController(w).EnableFullDuplex()
	l.Proxy.ServeHTTP(w, r)
	return true
}

// Members serve health, administration, mesh links, and their own machine pairing endpoints.
func (h *Hub) servedByMember(r *http.Request) bool {
	switch r.URL.Path {
	case "/api/v1/health", "/api/v1/ready", "/api/v1/health/deep", link.Path, link.StreamPath, federation.PeerPath, federation.PeerPairPath, "/api/v1/auth/pair-codes":
		return true
	case "/api/v1/auth/tokens":
		// A persona-link trading this hub's code for its credential (a code made for one of its link machines).
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if strings.HasPrefix(tok, "jp_") && h.store != nil {
			pt, err := h.store.PairTokenByHash(r.Context(), hashToken(tok))
			return err == nil && pt != nil && pt.MachineID != ""
		}
		return false
	}
	return strings.HasPrefix(r.URL.Path, "/api/v1/admin/")
}

// Pass the observed source to the primary and charge public authentication failures at ingress.
func (h *Hub) memberForward(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.peerComponent().IsMember() || h.servedByMember(r) {
			next.ServeHTTP(w, r)
			return
		}
		if h.isWebBundleOwnerRoute(r) {
			refuseWebBundleOwner(w)
			return
		}
		if isShareClaimRoute(r) {
			h.sharing().ShareTransportError(w, r, http.StatusConflict, "member_hub")
			return
		}
		public := h.sourceOf(r) == sourcePublic
		kind := "lan"
		if public {
			kind = "public"
		}
		ip := remoteIP(r)
		if !ip.IsValid() {
			ip = netip.IPv4Unspecified()
		}
		tlsWord := "plain"
		if r.TLS != nil {
			tlsWord = "tls"
		}
		ctx, cancel := context.WithCancel(r.Context())
		untrack := h.peerComponent().TrackProxied(&cancel)
		defer func() {
			untrack()
			cancel()
		}()
		forward := r.WithContext(ctx)
		// Replace whole header entries before any proxy sees them. The proxy clones their values before writing.
		forward.Header = maps.Clone(r.Header)
		keepCredentials(forward.Header)
		compat.DelHeader(forward.Header, hdrPeerNode)
		compat.DelHeader(forward.Header, hdrPeerTunnel)
		compat.DelHeader(forward.Header, hdrPeerClient)
		compat.DelHeader(forward.Header, hdrPeerFrom)
		compat.DelHeader(forward.Header, hdrPeerLocal)
		compat.DelHeader(forward.Header, federation.PeerAuthHeader)
		compat.SetHeader(forward.Header, hdrPeerSource, kind+" "+ip.Unmap().String()+" "+tlsWord)
		var to toClient
		if h.fromThisMachine(r) {
			// The primary can verify this member's mesh identity. The member keeps its own master token local.
			compat.SetHeader(forward.Header, hdrPeerLocal, h.hubID())
			forward.Header.Del("Authorization")
		} else {
			forward, to.protocol = httpauth.WSAuthForCenter(forward)
		}
		// What the center will read, after the member's own changes: only that decides how a blocked source is met.
		cred := httpauth.PresentedCredential(forward)
		ext := strings.HasPrefix(cred, extTokenPrefix)
		if public && h.refuseBlockedSource(w, r, cred, ext) {
			return
		}
		tok, _, _ := httpauth.Credential(r)
		accepted := func(id federation.PeerIdentity) {
			h.peerComponent().RememberIdentity(tok, id)
			h.devtok.vouched.add(cred, time.Now(), id.ExpiresAt)
		}
		cw := &codeWriter{ResponseWriter: w, onPeerAuth: accepted}
		to.verdict = func(raw string) {
			if id, ok := federation.DecodePeerAuth(raw); ok {
				accepted(id)
			}
		}
		forward = forward.WithContext(context.WithValue(forward.Context(), toClientKey{}, to))
		// A published page's routes answer 401 to visitors with an ended sign-in: that is no device-token guess.
		if public && !isPublicArtifactRoute(r.URL.Path) {
			cw.onRefused = func() bool {
				h.devtok.vouched.drop(cred)
				return h.chargeRefusal(w, r, ext)
			}
		}
		if extID, leaf, ok := extwire.VoiceExtensionPath(r.URL.Path); ok {
			h.peerComponent().ServeMemberVoiceRoute(cw, r, forward, next, extID, leaf)
		} else if key, ok := voice.ListRequest(r); ok {
			h.peerComponent().ServeMemberExtensionList(cw, r, forward, key)
		} else {
			h.forwardToCenter(cw, forward)
		}
	})
}

// keepCredentials takes the headers that carry a credential out of the hop-by-hop list a client may give in
// Connection. httputil.ReverseProxy drops the headers Connection names, so the center would see a request without the
// credential the member read in it: a blocked source's guess would pass the member, the owner's token would not reach
// the center (#28863).
func keepCredentials(hd http.Header) {
	var kept []string
	dropped := false
	for _, v := range hd.Values("Connection") {
		for item := range strings.SplitSeq(v, ",") {
			name := strings.TrimSpace(item)
			switch {
			case name == "":
			case strings.EqualFold(name, "Authorization"), strings.EqualFold(name, "Sec-WebSocket-Protocol"),
				strings.EqualFold(name, extwire.HeaderManagerProof):
				dropped = true
			default:
				kept = append(kept, name)
			}
		}
	}
	switch {
	case !dropped:
	case len(kept) == 0:
		hd.Del("Connection")
	default:
		hd.Set("Connection", strings.Join(kept, ", "))
	}
}

// blockedCheckLimits: how many credentials it has not seen accepted a blocked source may still have the center check
// (refuseBlockedSource), 6 a minute and then none for a minute.
func blockedCheckLimits(s SecurityConfig) SecurityConfig {
	s.AuthFailures, s.AuthWindowSeconds, s.AuthBlockSeconds = 6, 60, 60
	return s
}

// sourceRetry is how long a public source is blocked for; an extension's token is also blocked by the extensions'
// own failures, which block nothing else (http.go authRateLimited).
func (h *Hub) sourceRetry(key string, now time.Time, ext bool) time.Duration {
	retry := h.devtok.failures.retry(key, now, h.cfg.Security)
	if ext {
		retry = max(retry, h.devtok.extFailures.retry(key, now, h.cfg.Security))
	}
	return retry
}

// refuseBlockedSource answers 429 to a blocked public source (true: answered). Nothing without a credential is worth
// the center's time. A credential the center accepted through this member lately (vouched) goes on as often as it
// comes: a valid token next to whatever tripped the block is served, as the center serves its own (http.go
// authFailure). Any other credential the center checks a few times a minute at most (blockedCheckLimits), so a
// blocked address cannot have the center look credentials up without end.
func (h *Hub) refuseBlockedSource(w http.ResponseWriter, r *http.Request, cred string, ext bool) bool {
	key, now := authSourceKey(r), time.Now()
	retry := h.sourceRetry(key, now, ext)
	switch {
	case retry <= 0:
		return false
	case cred == "":
	case h.devtok.vouched.has(cred, now):
		return false
	default:
		limits := blockedCheckLimits(h.cfg.Security)
		if h.devtok.blockedChecks.retry(key, now, limits) <= 0 {
			h.devtok.blockedChecks.fail(key, now, limits)
			return false
		}
	}
	retryAfter(w, retry)
	h.securityError(w, r, http.StatusTooManyRequests, "rate_limited", 0)
	return true
}

// chargeRefusal: the center refused the credential a public request presented (peerAuthRefused). A source blocked
// already is answered 429 in the center's stead, as the center answers its own (authFailure), and true says the
// center's answer is dropped; otherwise the failure counts against the source, an extension's in the extensions'
// bucket.
func (h *Hub) chargeRefusal(w http.ResponseWriter, r *http.Request, ext bool) bool {
	key, now := authSourceKey(r), time.Now()
	if retry := h.sourceRetry(key, now, ext); retry > 0 {
		for _, name := range [...]string{"Content-Length", "Content-Encoding", "Content-Type", "Content-Range", "Etag", "Last-Modified", "Trailer"} {
			w.Header().Del(name) // the center's body is not the one written
		}
		retryAfter(w, retry)
		h.securityError(w, r, http.StatusTooManyRequests, "rate_limited", 0)
		return true
	}
	failed := &h.devtok.failures
	if ext {
		failed = &h.devtok.extFailures
	}
	failed.fail(key, now, h.cfg.Security)
	return false
}

// toClient marks a request memberForward passes on for a client of this hub (not one an intermediate hub relays):
// protocol is the WebSocket subprotocol httpauth.WSAuthForCenter kept for the browser, which the 101 must name, and verdict
// takes the center's hdrPeerAuth on the 101 before it comes off (finishUpgrade).
type toClient struct {
	protocol string
	verdict  func(raw string)
}

type toClientKey struct{}

// finishUpgrade completes a 101 on its way to a client of this hub. ReverseProxy writes an upgrade's answer without
// WriteHeader, so codeWriter never sees it: the peer-only verdict comes off here, and the subprotocol httpauth.WSAuthForCenter
// kept for the browser is named when the center named none.
func finishUpgrade(res *http.Response) error {
	if res.StatusCode != http.StatusSwitchingProtocols || res.Request == nil {
		return nil
	}
	to, ok := res.Request.Context().Value(toClientKey{}).(toClient)
	if !ok {
		return nil // an intermediate hop: the hub that forwarded it for its client still reads the verdict
	}
	if raw := res.Header.Get(federation.PeerAuthHeader); raw != "" && to.verdict != nil {
		to.verdict(raw)
	}
	res.Header.Del(federation.PeerAuthHeader)
	if to.protocol != "" && res.Header.Get("Sec-WebSocket-Protocol") == "" {
		res.Header.Set("Sec-WebSocket-Protocol", to.protocol)
	}
	return nil
}

// forwardToCenter passes a request on toward the center, or answers 503 center_unreachable.
func (h *Hub) forwardToCenter(w http.ResponseWriter, r *http.Request) {
	c := h.peerComponent().CenterID()
	if h.meshForwardTo(w, r, c) {
		return
	}
	if strings.HasPrefix(r.URL.Path, publicshare.AgentSharePrefix) {
		publicshare.ShareHeaders(w)
		publicshare.ShareNotFound(w)
		return
	}
	if isPublicArtifactStateRoute(r.URL.Path) {
		h.artifactStateUnavailable(w, r)
		return
	}
	if isPublicArtifactRoute(r.URL.Path) {
		artifactNotFound(w, r)
		return
	}
	if isArtifactAPIRoute(r.URL.Path) {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return
	}
	h.peerComponent().WriteCenterUnreachable(w, r)
}

// admitFallback admits a request this member answers in the primary's stead: by a credential of its own (local), by
// what the primary said just now (verified) or, with the primary unreachable, by what it said before. nil: answered.
// The primary's signed verdict belongs only to this response: a signature never enters the remembered identities nor
// selects a different manager.
func (h *Hub) admitFallback(w http.ResponseWriter, r *http.Request, verified *federation.PeerIdentity, unreachable bool, replay func()) (admitted *http.Request, local, isSigned bool) {
	tok, signed, cleaned := httpauth.Credential(r)
	if signed {
		manager := namedManager(r)
		if verified == nil || verified.Signed == nil || time.Now().Unix() >= verified.Signed.Exp ||
			manager != "" && !h.knownManager(r.Context(), manager) {
			replay()
			return nil, false, false
		}
	} else if tok == "" {
		if unreachable {
			h.securityError(w, r, http.StatusUnauthorized, "", 0)
		} else {
			replay()
		}
		return nil, false, false
	}
	var p principal
	if tok != "" {
		p, local, _ = h.lookupToken(r.Context(), tok)
	}
	if !local {
		switch {
		case verified != nil:
			p = principalOfPeer(*verified)
		case unreachable && !signed:
			known, _ := h.peerComponent().KnownIdentity(tok)
			p = principalOfPeer(known)
		}
		if p.Role != roleFull || h.isDeviceRevoked(p.ID) {
			replay()
			return nil, false, false
		}
	}
	if h.sourceOf(r) == sourcePublic && p.ID == "" {
		h.securityError(w, r, http.StatusForbidden, "master_token_local_only", 0)
		return nil, false, false
	}
	if !allowed(p, r.Method, r.URL.Path) {
		writeErr(w, http.StatusForbidden, errors.New("this device can only read and answer"))
		return nil, false, false
	}
	if !local {
		r = cleaned
	}
	if r = h.admitClient(w, r, p); r == nil {
		return nil, false, false
	}
	return r, local, principalOf(r.Context()).signed != nil
}

// localAuthedAPIHandler returns the member hub's local post-auth API handler (quiesceGate -> extensionAPIs -> api).
func (h *Hub) localAuthedAPIHandler() http.Handler {
	api, _ := h.mesh.localAuthedAPI.Load().(http.Handler)
	return api
}

// stripUnknownLocalManager removes X-Persona-Manager / ?manager= if the request names a manager not present on this
// member hub (for example a center-only manager cached by a client before fallback), so fallback routes to this
// member's local default voice extension.
func (h *Hub) stripUnknownLocalManager(r *http.Request) *http.Request {
	named := namedManager(r)
	if named == "" || h.knownManager(r.Context(), named) {
		return r
	}
	r2 := r.Clone(r.Context())
	r2.Header.Del(ManagerHeader)
	if q := r2.URL.Query(); q.Has(ManagerQuery) {
		q.Del(ManagerQuery)
		r2.URL.RawQuery = q.Encode()
	}
	return r2
}

func isArtifactAPIRoute(path string) bool {
	return path == "/api/v1/artifacts" ||
		strings.HasPrefix(path, "/api/v1/artifacts/") ||
		path == "/api/v1/artifact-drafts" ||
		strings.HasPrefix(path, "/api/v1/artifact-drafts/")
}

func isPublicArtifactRoute(path string) bool {
	return strings.HasPrefix(path, publicArtifactSitePrefix) ||
		strings.HasPrefix(path, publicArtifactPreviewPrefix)
}

// isPublicArtifactStateRoute is a one-line forwarder to artifactrules.IsPublicStateRoute.
func isPublicArtifactStateRoute(path string) bool { return artifactrules.IsPublicStateRoute(path) }

// codeWriter remembers the final status written (and lets WebSocket upgrades through), stripping the peer-only auth
// verdict header before any response reaches a client.
type codeWriter struct {
	http.ResponseWriter
	code       int
	onPeerAuth func(federation.PeerIdentity)
	// onRefused runs on a final answer whose verdict is peerAuthRefused (a 401, or 403 extension_token_local_only);
	// true: it answered instead, and the center's answer is dropped.
	onRefused func() bool
	answered  bool
}

func (c *codeWriter) WriteHeader(code int) {
	if c.answered {
		return
	}
	if code < http.StatusOK && code != http.StatusSwitchingProtocols { // informational: the final answer follows
		c.Header().Del(federation.PeerAuthHeader)
		c.ResponseWriter.WriteHeader(code)
		return
	}
	refused := false
	if raw := c.Header().Get(federation.PeerAuthHeader); raw != "" {
		c.Header().Del(federation.PeerAuthHeader)
		if raw == federation.PeerAuthRefused {
			refused = true
		} else if c.onPeerAuth != nil {
			if id, ok := federation.DecodePeerAuth(raw); ok {
				c.onPeerAuth(id)
			}
		}
	}
	if c.code == 0 {
		c.code = code
		if refused && code >= http.StatusBadRequest && c.onRefused != nil && c.onRefused() {
			c.answered = true
			return
		}
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *codeWriter) Write(b []byte) (int, error) {
	if c.code == 0 {
		c.WriteHeader(http.StatusOK)
	}
	if c.answered {
		return len(b), nil
	}
	return c.ResponseWriter.Write(b)
}

func (c *codeWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// ResponseController follows Unwrap to flush the underlying stream.
func (c *codeWriter) Flush() { _ = http.NewResponseController(c.ResponseWriter).Flush() }

// registerPeerAdmin mounts the signed-in administrator peers/mesh/routes endpoints through the federation package,
// which owns registration, request validation and error mapping (docs/archive/operations/plan-hub-mesh.md 2.7).
func (h *Hub) registerPeerAdmin(mux *http.ServeMux) {
	federation.RegisterAdminRoutes(mux, h.peerAdminDeps())
}

// peerAdminDeps binds the federation admin routes to this Hub's pairing, mesh and HTTP-framing state.
func (h *Hub) peerAdminDeps() federation.AdminDeps {
	return federation.AdminDeps{
		Peers:            func() []federation.PeerItem { return h.peerComponent().PeerItems() },
		Discovered:       h.discoveredHubs,
		Join:             h.peerComponent().JoinPeer,
		NewCode:          h.peerComponent().NewPeerCode,
		Unpair:           h.peerComponent().UnpairPeer,
		LinkTo:           h.peerComponent().PeerLinkTo,
		WaitMesh:         h.peerComponent().Wait,
		HubID:            h.hubID,
		InGroup:          h.inGroup,
		SetCenter:        h.peerComponent().SetCenter,
		CenterOffline:    federation.ErrCenterOffline,
		WriteMeshSummary: func(w http.ResponseWriter) { writeJSON(w, h.meshSummary()) },
		Routes:           func() federation.MeshRoutes { return h.peerComponent().MeshRoutes() },
		CLIAuthorized: func(r *http.Request) bool {
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			return remoteIP(r).IsLoopback() && tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(h.cfg.Token)) == 1
		},
		RegisterCLI: func(mux *http.ServeMux) {
			httpauth.RegisterDRRoutes(mux, h.drHandlerDeps)
			httpauth.RegisterTLSRoutes(mux, h.tlsHandlerDeps)
			httpauth.RegisterNodeRevokeCLIRoutes(mux, h.machineRevokeDeps)
		},
		WrapCLI: func(mux *http.ServeMux) http.Handler { return jsonRouteErrors(mux) },
	}
}

// meshSummary is GET /api/v1/admin/mesh: this hub's role, the center, the term, and every hub of the group.
func (h *Hub) meshSummary() map[string]any {
	g, self, role := h.peerComponent().Group(), h.hubID(), "center"
	if g.Center != self {
		role = "member"
	}
	center := map[string]any{"hub_id": g.Center, "name": h.hubNameOf(g.Center), "online": g.Center == self || h.topologyView().Reachable(g.Center)}
	hubs := []federation.MeshHubItem{}
	for _, mh := range h.meshHubs() {
		it := federation.MeshHubItem{HubID: mh.HubID, Name: mh.Name, Role: "member", Online: mh.Online, Self: mh.Self}
		if mh.Center {
			it.Role = "center"
		}
		_, it.Paired = h.peerComponent().PairedWith(mh.HubID)
		hubs = append(hubs, it)
	}
	return map[string]any{"role": role, "center": center, "term": g.Term, "hubs": hubs}
}

// inGroup: hub is paired with this one, or can be reached (through another hub of the group).
func (h *Hub) inGroup(hub string) bool {
	_, ok := h.peerComponent().PairedWith(hub)
	return ok || h.topologyView().Reachable(hub)
}

// peerCLIRoutes serve the peers API to `personad hub pair --peer` and `personad hub peer …` on the hub's machine, under
// /api/v1/admin/cli/: the master token, over loopback (like the admin UI's reload), no admin session.
func (h *Hub) peerCLIRoutes(open *http.ServeMux) {
	federation.RegisterCLIRoutes(open, h.peerAdminDeps())
}

// indexPeerMachines records this hub's current machines for the federation peer-count projection.
func (h *Hub) indexPeerMachines(idx *peercount.Index) {
	for _, m := range h.machinesNow() {
		if !h.machineLeaving(m.cfg.ID) {
			m.mu.Lock()
			idx.Record(m.derived, m.paths)
			m.mu.Unlock()
		}
	}
}

// routeMachines is the local-computer rows of the admin routing picture, in the apps' machine-list order.
func (h *Hub) routeMachines() []federation.RouteMachine {
	var out []federation.RouteMachine
	for _, m := range h.machineList() {
		mm := h.localMachine(m.ID)
		if mm == nil {
			continue
		}
		out = append(out, federation.RouteMachine{ID: m.ID, UID: m.MachineUID, Name: m.Name, Paths: h.pathInfos(mm)})
	}
	return out
}

// Plaintext hub links (docs/server/mesh.md "Plaintext links", #4514): off unless hub.json lists mesh.plaintext.allow. Then pairing
// and the link may also go over http:// and ws://, in and out, but only with the addresses listed; everything else
// still needs TLS. Nothing on such a link is encrypted or pinned: the peer credential, the apps' requests a member
// passes on (with their credentials) and node streams can be read and changed on the way. The credentials each hub
// issued the other are all that is checked.

// plainRules is mesh.plaintext.allow parsed. Each entry is one of:
//   - "*": every address;
//   - a network or an address ("192.0.2.0/24", "2001:db8::/32", "192.0.2.7");
//   - an IPv4 address with trailing wildcard octets ("192.0.2.*", "198.51.*.*"), the same as its network;
//   - a host name ("hub.example.com") or a name wildcard ("*.example.com": any name under it, not the name itself).
//
// Addresses apply both ways; names only to dialing, since an incoming connection has an address and no name (and a
// reverse lookup says whatever its owner wants).
type plainRules struct {
	prefixes []netip.Prefix
	names    []string // lower case; "*.example.com" or "hub.example.com"
	any      bool
}

func (r plainRules) on() bool { return r.any || len(r.prefixes) > 0 || len(r.names) > 0 }

func parsePlainRules(list []string) (plainRules, error) {
	var r plainRules
	for _, raw := range list {
		s := strings.ToLower(strings.TrimSpace(raw))
		switch {
		case s == "":
		case s == "*":
			r.any = true
		case strings.Contains(s, "*") && !strings.HasPrefix(s, "*."):
			p, err := octetWildcard(s)
			if err != nil {
				return plainRules{}, err
			}
			r.prefixes = append(r.prefixes, p)
		default:
			if ps, err := parseCIDRs([]string{s}); err == nil {
				r.prefixes = append(r.prefixes, ps...)
			} else if validHostPattern(s) {
				r.names = append(r.names, strings.TrimSuffix(s, "."))
			} else {
				return plainRules{}, fmt.Errorf("not a network, an address or a host name: %q", raw)
			}
		}
	}
	return r, nil
}

// octetWildcard: "192.0.2.*" is 192.0.2.0/24, "198.51.*.*" 198.51.0.0/16; a * only after the fixed octets.
func octetWildcard(s string) (netip.Prefix, error) {
	parts := strings.Split(s, ".")
	bad := fmt.Errorf("a wildcard address is like 192.0.2.* (trailing * octets only): %q", s)
	if len(parts) != 4 {
		return netip.Prefix{}, bad
	}
	var b [4]byte
	fixed := 0
	for i, p := range parts {
		if p == "*" {
			continue
		}
		if fixed != i {
			return netip.Prefix{}, bad
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 || p != strconv.Itoa(n) {
			return netip.Prefix{}, bad
		}
		b[i] = byte(n)
		fixed++
	}
	return netip.PrefixFrom(netip.AddrFrom4(b), fixed*8), nil
}

// validHostPattern: a DNS name, optionally starting with "*." (and at least two labels after it).
func validHostPattern(s string) bool {
	s = strings.TrimSuffix(s, ".")
	if rest, ok := strings.CutPrefix(s, "*."); ok {
		if !strings.Contains(rest, ".") {
			return false // "*.com" would be most of the internet
		}
		s = rest
	}
	if s == "" || len(s) > 253 {
		return false
	}
	if last := s[strings.LastIndexByte(s, '.')+1:]; strings.Trim(last, "0123456789") == "" {
		return false // "192.0.2" is a mistyped address, not a name
	}
	for _, l := range strings.Split(s, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// matchName: host (a name, not an address) matches one of the name patterns.
func (r plainRules) matchName(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, n := range r.names {
		if rest, ok := strings.CutPrefix(n, "*"); ok {
			if strings.HasSuffix(host, rest) && len(host) > len(rest) {
				return true
			}
		} else if host == n {
			return true
		}
	}
	return false
}

// plainPeerRules are mesh.plaintext.allow; none (plaintext off) when any entry does not parse, so a typo never
// opens more than was meant.
func (h *Hub) plainPeerRules() plainRules {
	if len(h.cfg.Mesh.Plaintext.Allow) == 0 {
		return plainRules{}
	}
	r, err := parsePlainRules(h.cfg.Mesh.Plaintext.Allow)
	if err != nil {
		return plainRules{}
	}
	return r
}

// plainPeersOn: plaintext links are allowed with something.
func (h *Hub) plainPeersOn() bool { return h.plainPeerRules().on() }

// checkPlainPeers logs, once at start, what mesh.plaintext does.
func (h *Hub) checkPlainPeers() {
	if len(h.cfg.Mesh.Plaintext.Allow) == 0 {
		return
	}
	r, err := parsePlainRules(h.cfg.Mesh.Plaintext.Allow)
	if err != nil {
		h.logf("mesh.plaintext.allow: %v; links to other hubs stay TLS only until it is fixed", err)
		return
	}
	if r.any {
		h.logf("WARNING: mesh.plaintext.allow has \"*\": links with other hubs anywhere, the internet included, may go without TLS (unencrypted, unpinned)")
		return
	}
	h.logf("WARNING: mesh.plaintext.allow is set; links with other hubs at %s may go without TLS (unencrypted, unpinned)",
		strings.Join(h.cfg.Mesh.Plaintext.Allow, ", "))
}

// plainPeerAllowed: ip is in mesh.plaintext.allow. A container's gateway never is: it relays connections from
// anywhere (admin_gateway.go), so allowing it would allow everyone.
func (h *Hub) plainPeerAllowed(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	if !ip.IsValid() || h.adminGateway(ip) {
		return false
	}
	r := h.plainPeerRules()
	if r.any {
		return true
	}
	for _, p := range r.prefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// plainPeerRequest: a plaintext request for pairing or a link (and nothing else) from an allowed address.
func (h *Hub) plainPeerRequest(r *http.Request) bool {
	if r.TLS != nil || (r.URL.Path != federation.PeerPath && r.URL.Path != federation.PeerPairPath) {
		return false
	}
	if _, passed := forwardedOf(r); passed { // a member's link stream: never a pairing or a link of its own
		return false
	}
	return h.plainPeerAllowed(remoteIP(r))
}

func isPlainEndpoint(e string) bool { return strings.HasPrefix(e, "http://") }

// plainBase is raw as an http:// base URL (scheme and host only), if it is one.
func plainBase(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" ||
		u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return "http://" + u.Host, true
}

// plainEndpoints are the http:// addresses other hubs may use to reach this one without TLS: mesh.plaintext.advertise
// and, with no TLS listener, this hub's own plaintext addresses. None while plaintext links are off.
func (h *Hub) plainEndpoints() []string {
	if !h.plainPeersOn() {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		if b, ok := plainBase(raw); ok && !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	for _, raw := range h.cfg.Mesh.Plaintext.Advertise {
		add(raw)
	}
	for _, e := range h.endpointList() {
		if e.Scheme == "http" {
			add(e.URL)
		}
	}
	return out
}

// peerDialable drops the http:// candidates this hub may not dial: all of them while plaintext links are off, and
// those at an address not allowed (a name not matching a name rule is checked once it is resolved, plainPeerDial).
func (h *Hub) peerDialable(eps []string) []string {
	on := h.plainPeersOn()
	var out []string
	for _, e := range eps {
		if isPlainEndpoint(e) {
			if !on {
				continue
			}
			if u, err := url.Parse(e); err != nil {
				continue
			} else if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !h.plainPeerAllowed(ip) {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

// plainPeerDial connects to a peer's http:// address, to an allowed one only. A name matching a name rule may go to
// whatever it resolves to (that rule trusts the name, and so the DNS answer); any other name is resolved here and
// only its allowed addresses are used.
func (h *Hub) plainPeerDial(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	byName := false
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		if !h.plainPeersOn() {
			return nil, federation.ErrPlainNotAllowed
		}
		byName = h.plainPeerRules().matchName(host)
		if ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host); err != nil {
			return nil, err
		}
	}
	var errs []error
	for _, ip := range ips {
		if !byName && !h.plainPeerAllowed(ip) {
			continue
		}
		c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().WithZone("").String(), port))
		if err == nil {
			return c, nil
		}
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return nil, federation.ErrPlainNotAllowed
	}
	return nil, errors.Join(errs...)
}

// httpsOnly keeps the https candidates: what apps are shown (hello's mesh) never includes a plaintext address.
func httpsOnly(eps []string) []string {
	out := []string{}
	for _, e := range eps {
		if strings.HasPrefix(e, "https://") {
			out = append(out, e)
		}
	}
	return out
}
