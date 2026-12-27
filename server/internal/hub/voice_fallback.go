package hub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Standby member voice fallback (Refs #21994): the primary-first forwarding orchestration, status predicates, replay
// and local-list merging moved to the existing hub/federation package (voice_fallback.go). This file keeps the parts
// coupled to *Hub, the root principal and the peer link, plus the thin forwarders peer_http.go, voice_origin.go and
// the white-box tests call.

const (
	// hdrPeerAuth carries the primary hub's auth verdict back to the forwarding member over the authenticated mesh
	// link so the member can serve local voice fallback for primary-issued device tokens without writing them to its
	// own store. Stripped unconditionally before any response reaches a client.
	hdrPeerAuth = "X-Persona-Peer-Auth"
	// peerAuthRefused is hdrPeerAuth's other verdict: the primary's auth layer checked the credential the request
	// presented and refused it (authFailure). It is the only center 401 a member counts against the source
	// (memberForward): a center that did not see a credential (one sent in a form it cannot read, a version older than
	// the member) or a 401 from further on says nothing. Older members strip it as they strip every verdict, and it
	// never decodes as a principal (decodePeerAuth).
	peerAuthRefused = "refused"
	// hdrPeerLocal marks a request originated on a member hub's loopback with that member's master token (for example
	// the member's local voice subprocess querying sessions/machines while the primary is online but its voice is
	// unavailable). Stripped unconditionally from client requests and trusted only from a paired member of this group.
	hdrPeerLocal = "X-Persona-Peer-Local"

	// voiceSpeakBodyLimit matches modules/voice/speak.go's 64 KiB JSON request limit; the federation fallback core
	// mirrors the same literal for its buffering decision.
	voiceSpeakBodyLimit = 64 << 10
	peerAuthCacheLimit  = 256
)

// Timeouts for primary-first voice forwarding before falling back to local voice (variables so tests can shorten them).
// Dial timeout bounds stream open on dead/black-holed links; header timeout bounds waiting for HTTP response headers
// and never interrupts an established /ws connection or a streaming /speak body after 200/101 headers arrive.
var (
	voiceForwardDialTimeout   = 5 * time.Second
	voiceForwardHeaderTimeout = 8 * time.Second
	voiceSpeakHeaderTimeout   = 20 * time.Second
)

// forwardedLocalKey marks a peer-forwarded request that originated on a member hub's own loopback with its master token.
type forwardedLocalKey struct{}

func forwardedLocal(r *http.Request) bool {
	ok, _ := r.Context().Value(forwardedLocalKey{}).(bool)
	return ok
}

// peerAuthVerdict records the principal authenticated by the primary hub's auth middleware on a peer-forwarded
// request, or that it refused the credential the request presented.
type peerAuthVerdict struct {
	mu      sync.Mutex
	set     bool
	p       principal
	refused bool
}

type peerAuthVerdictKey struct{}

func notePeerAuth(ctx context.Context, p principal) {
	v, ok := ctx.Value(peerAuthVerdictKey{}).(*peerAuthVerdict)
	if !ok || v == nil {
		return
	}
	v.mu.Lock()
	v.set = true
	v.p = p
	v.mu.Unlock()
}

// notePeerAuthRefused records that the auth layer refused the credential a peer-forwarded request presented.
func notePeerAuthRefused(ctx context.Context) {
	v, ok := ctx.Value(peerAuthVerdictKey{}).(*peerAuthVerdict)
	if !ok || v == nil {
		return
	}
	v.mu.Lock()
	v.refused = true
	v.mu.Unlock()
}

type wirePeerAuth struct {
	Signed *signedClient `json:"signed,omitempty"`
	Role   string        `json:"r"`
	ID     string        `json:"id,omitempty"`
	Name   string        `json:"n,omitempty"`
	Reg    bool          `json:"reg,omitempty"`
	Exp    int64         `json:"exp,omitempty"`
	Pair   bool          `json:"p,omitempty"`
}

func encodePeerAuth(p principal) string {
	w := wirePeerAuth{
		Signed: p.signed,
		Role:   p.Role,
		ID:     p.ID,
		Name:   p.Name,
		Reg:    p.registeredDevice,
		Pair:   p.PairHash != "",
	}
	if !p.ExpiresAt.IsZero() {
		w.Exp = p.ExpiresAt.UnixNano()
	}
	b, err := json.Marshal(w)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodePeerAuth(raw string) (principal, bool) {
	if raw == "" {
		return principal{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return principal{}, false
	}
	var w wirePeerAuth
	if json.Unmarshal(b, &w) != nil || w.Role == "" {
		return principal{}, false
	}
	p := principal{
		signed:           w.Signed,
		ID:               w.ID,
		Name:             w.Name,
		Role:             w.Role,
		registeredDevice: w.Reg,
	}
	if w.Exp > 0 {
		p.ExpiresAt = time.Unix(0, w.Exp)
	}
	if w.Pair {
		p.PairHash = "peer"
	}
	return p, true
}

// peerAuthWriter wraps a servePeerHTTP ResponseWriter on the primary hub so hdrPeerAuth is emitted if and only if
// the hub's own auth middleware verified the request (stripping any value written by downstream handlers/extensions).
type peerAuthWriter struct {
	http.ResponseWriter
	verdict *peerAuthVerdict
	sent    bool
}

func (w *peerAuthWriter) stamp(final bool) {
	if w.sent {
		return
	}
	w.ResponseWriter.Header().Del(hdrPeerAuth)
	if w.verdict != nil {
		w.verdict.mu.Lock()
		set, p, refused := w.verdict.set, w.verdict.p, w.verdict.refused
		w.verdict.mu.Unlock()
		if refused { // even after the auth layer took it: a pairing code traded already is refused by its handler
			w.ResponseWriter.Header().Set(hdrPeerAuth, peerAuthRefused)
		} else if set {
			if enc := encodePeerAuth(p); enc != "" {
				w.ResponseWriter.Header().Set(hdrPeerAuth, enc)
			}
		}
	}
	w.sent = final
}

func (w *peerAuthWriter) WriteHeader(code int) {
	w.stamp(code >= 200 || code == http.StatusSwitchingProtocols)
	w.ResponseWriter.WriteHeader(code)
}

func (w *peerAuthWriter) Write(b []byte) (int, error) {
	w.stamp(true)
	return w.ResponseWriter.Write(b)
}

func (w *peerAuthWriter) Flush() {
	w.stamp(true)
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *peerAuthWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type cachedPeerAuth struct {
	center string
	term   int64
	p      principal
	at     time.Time
}

// cachePeerAuth remembers a primary-verified full device credential in memory on a member hub for the current
// (center, term), so direct voice fallback continues working if the primary later becomes unreachable.
func (h *Hub) cachePeerAuth(tok string, p principal) {
	if tok == "" || p.signed != nil || !p.registeredDevice || p.Role != roleFull || p.ID == "" || !p.ExpiresAt.IsZero() {
		return
	}
	if h.isDeviceRevoked(p.ID) {
		return
	}
	hash := hashToken(tok)
	g := h.group()
	if g.Center == "" || g.Center == h.hubID() {
		return
	}
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.peerAuthRevoked != nil {
		if _, gone := ms.peerAuthRevoked[p.ID]; gone {
			return
		}
		if _, gone := ms.peerAuthRevoked[hash]; gone {
			return
		}
	}
	if ms.peerAuth == nil {
		ms.peerAuth = map[string]cachedPeerAuth{}
	}
	if len(ms.peerAuth) >= peerAuthCacheLimit {
		oldestKey := ""
		var oldest time.Time
		for k, v := range ms.peerAuth {
			if oldestKey == "" || v.at.Before(oldest) {
				oldestKey, oldest = k, v.at
			}
		}
		if oldestKey != "" {
			delete(ms.peerAuth, oldestKey)
		}
	}
	ms.peerAuth[hash] = cachedPeerAuth{center: g.Center, term: g.Term, p: p, at: time.Now()}
}

func (h *Hub) lookupPeerAuth(tok string) (principal, bool) {
	if tok == "" {
		return principal{}, false
	}
	hash := hashToken(tok)
	g := h.group()
	ms := &h.mesh
	ms.mu.Lock()
	entry, ok := ms.peerAuth[hash]
	if ok && ms.peerAuthRevoked != nil {
		if _, gone := ms.peerAuthRevoked[hash]; gone {
			ok = false
		} else if _, gone := ms.peerAuthRevoked[entry.p.ID]; gone {
			ok = false
		}
	}
	ms.mu.Unlock()
	if !ok || entry.center != g.Center || entry.term != g.Term {
		return principal{}, false
	}
	if h.isDeviceRevoked(entry.p.ID) {
		return principal{}, false
	}
	return entry.p, true
}

func (h *Hub) forgetPeerAuthDevice(id string) {
	if id == "" {
		return
	}
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.peerAuthRevoked == nil {
		ms.peerAuthRevoked = map[string]struct{}{}
	}
	ms.peerAuthRevoked[id] = struct{}{}
	for k, v := range ms.peerAuth {
		if v.p.ID == id {
			delete(ms.peerAuth, k)
		}
	}
}

func (h *Hub) revokePeerAuth(list []db.ExportedToken) {
	if len(list) == 0 {
		return
	}
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.peerAuthRevoked == nil {
		ms.peerAuthRevoked = map[string]struct{}{}
	}
	for _, t := range list {
		if t.ID != "" {
			ms.peerAuthRevoked[t.ID] = struct{}{}
		}
		if t.Hash != "" {
			ms.peerAuthRevoked[t.Hash] = struct{}{}
			delete(ms.peerAuth, t.Hash)
		}
	}
	for k, v := range ms.peerAuth {
		if _, gone := ms.peerAuthRevoked[v.p.ID]; gone {
			delete(ms.peerAuth, k)
		}
	}
}

func (h *Hub) isPeerAuthRevoked(id string) bool {
	if h.isDeviceRevoked(id) {
		return true
	}
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	_, ok := ms.peerAuthRevoked[id]
	return ok
}

// isVoiceExtensionPath is the thin root forwarder peer_http.go and voice_origin.go call; the predicate and its full
// boundary table live in hub/federation (backed by extwire.VoiceExtensionPath).
func isVoiceExtensionPath(path string) (extID, leaf string, ok bool) {
	return federation.IsVoiceExtensionPath(path)
}

// isExtensionListRequest is the thin root forwarder peer_http.go calls.
func isExtensionListRequest(r *http.Request) (key string, ok bool) {
	return federation.IsExtensionListRequest(r)
}

// newPeerVoiceTransport creates a one-shot peer stream transport bounded by dial and response-header timeouts.
// ResponseHeaderTimeout stops applying once 200 or 101 headers arrive, so streaming /speak responses and upgraded
// /ws connections are never interrupted after setup.
func newPeerVoiceTransport(l *peerLink, headerTimeout time.Duration) *http.Transport {
	dialTimeout := voiceForwardDialTimeout
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dctx, cancel := context.WithTimeout(ctx, dialTimeout)
			defer cancel()
			return l.DialStream(dctx)
		},
		DisableKeepAlives:     true,
		DisableCompression:    true,
		ResponseHeaderTimeout: headerTimeout,
	}
}

// The primary's signed verdict belongs only to this response. A signature must
// never enter the bearer cache or select a different manager during fallback.
func (h *Hub) admitVoiceFallback(w http.ResponseWriter, r *http.Request, verified *principal, unreachable bool, replay func()) (*http.Request, bool) {
	tok, signed, cleaned := httpauth.Credential(r)
	if signed {
		manager := namedManager(r)
		if verified == nil || verified.signed == nil || time.Now().Unix() >= verified.signed.Exp ||
			manager != "" && !h.knownManager(r.Context(), manager) {
			replay()
			return nil, false
		}
	} else if tok == "" {
		if unreachable {
			h.securityError(w, r, http.StatusUnauthorized, "", 0)
		} else {
			replay()
		}
		return nil, false
	}
	var p principal
	var local bool
	if tok != "" {
		p, local, _ = h.lookupToken(r.Context(), tok)
	}
	if !local {
		switch {
		case verified != nil:
			p = *verified
		case unreachable && !signed:
			p, _ = h.lookupPeerAuth(tok)
		}
		if p.Role != roleFull || h.isDeviceRevoked(p.ID) {
			replay()
			return nil, false
		}
	}
	if h.sourceOf(r) == sourcePublic && p.ID == "" {
		h.securityError(w, r, http.StatusForbidden, "master_token_local_only", 0)
		return nil, false
	}
	if !allowed(p, r.Method, r.URL.Path) {
		writeErr(w, http.StatusForbidden, errors.New("this device can only read and answer"))
		return nil, false
	}
	if !local {
		r = cleaned
	}
	return h.admitClient(w, r, p), local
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

// localRunningVoiceItems queries this member's own extmgr for locally running kind == "voice" extensions.
func (h *Hub) localRunningVoiceItems(ctx context.Context, p principal, key string, acceptLang string) ([]json.RawMessage, []string) {
	authed := h.localAuthedAPIHandler()
	if authed == nil {
		return nil, nil
	}
	path := "/api/v1/extensions"
	if key == "plugins" {
		path = "/api/v1/plugins"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, nil
	}
	if acceptLang != "" {
		req.Header.Set("Accept-Language", acceptLang)
	}
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, p))
	bw := newBufferedWriter()
	authed.ServeHTTP(bw, req)
	if bw.status != http.StatusOK {
		return nil, nil
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(bw.body.Bytes(), &top) != nil {
		return nil, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(top[key], &items) != nil {
		return nil, nil
	}
	var out []json.RawMessage
	var ids []string
	for _, raw := range items {
		var meta struct {
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Status string `json:"status"`
		}
		if json.Unmarshal(raw, &meta) == nil && meta.Kind == "voice" && meta.Status == "running" && meta.ID != "" {
			out = append(out, raw)
			ids = append(ids, meta.ID)
		}
	}
	return out, ids
}

// writeReplay is the thin root forwarder member_skew_test.go uses; the header-stripping replay primitive lives in
// hub/federation.WriteReplay.
func writeReplay(w http.ResponseWriter, status int, header http.Header, body []byte) {
	federation.WriteReplay(w, status, header, body)
}

func (h *Hub) writeCenterUnreachable(w http.ResponseWriter, r *http.Request) {
	c := h.centerID()
	name := h.hubNameOf(c)
	if name == "" {
		name = shortID(c)
	}
	writeCode(w, http.StatusServiceUnavailable, "center_unreachable", i18n.T(h.requestLang(r), "hub-peer_http.center_unreachable", i18n.Args{"name": name}),
		map[string]any{"center": map[string]any{"hub_id": c, "name": name}})
}

// serveMemberVoiceRoute is the thin root forwarder peer_http.go calls; the primary-first forwarding and local
// fallback orchestration lives in hub/federation.ServeMemberVoiceRoute.
func (h *Hub) serveMemberVoiceRoute(w http.ResponseWriter, r, r2 *http.Request, next http.Handler, extID, leaf string) {
	federation.ServeMemberVoiceRoute(w, r, r2, next, extID, leaf, h.voiceFallbackDeps())
}

// serveMemberExtensionList is the thin root forwarder peer_http.go calls; the list merge orchestration lives in
// hub/federation.ServeMemberExtensionList.
func (h *Hub) serveMemberExtensionList(w http.ResponseWriter, r, r2 *http.Request, key string) {
	federation.ServeMemberExtensionList(w, r, r2, key, h.voiceFallbackDeps())
}

// peerAuthToWire projects the root verdict principal onto the federation boundary record. It is the inverse of
// peerAuthFromWire for the fields the primary header carries.
func peerAuthToWire(p principal) federation.VoicePeerAuth {
	w := federation.VoicePeerAuth{
		Role:             p.Role,
		ID:               p.ID,
		Name:             p.Name,
		RegisteredDevice: p.registeredDevice,
		ExpiresAt:        p.ExpiresAt,
		Pair:             p.PairHash != "",
	}
	if p.signed != nil {
		signed := federation.VoiceSignedClient(*p.signed) // a field missing on either side does not compile
		w.Signed = &signed
	}
	return w
}

func peerAuthFromWire(w federation.VoicePeerAuth) principal {
	p := principal{
		ID:               w.ID,
		Name:             w.Name,
		Role:             w.Role,
		registeredDevice: w.RegisteredDevice,
		ExpiresAt:        w.ExpiresAt,
	}
	if w.Pair {
		p.PairHash = "peer"
	}
	if w.Signed != nil {
		signed := signedClient(*w.Signed)
		p.signed = &signed
	}
	return p
}

// voiceFallbackDeps adapts the root Hub to the narrow federation voice fallback port. The Hub, its machines and the
// root principal never cross into the federation package.
func (h *Hub) voiceFallbackDeps() federation.VoiceFallbackDeps {
	return federation.VoiceFallbackDeps{
		CenterID: h.centerID,
		NextLink: func(hubID string) *federation.Link { return h.peerComponent().NextLink(hubID) },
		NewVoiceTransport: func(l *federation.Link, headerTimeout time.Duration) *http.Transport {
			return newPeerVoiceTransport(l, headerTimeout)
		},
		MeshTTLOf:   meshTTLOf,
		RequestLang: h.requestLang,
		HeaderTimeout: func(leaf string) time.Duration {
			if leaf == "speak" {
				return voiceSpeakHeaderTimeout
			}
			return voiceForwardHeaderTimeout
		},
		WriteCode: func(w http.ResponseWriter, status int, code, msg string) {
			writeCode(w, status, code, msg, nil)
		},
		DecodePeerAuth: func(raw string) (federation.VoicePeerAuth, bool) {
			p, ok := decodePeerAuth(raw)
			if !ok {
				return federation.VoicePeerAuth{}, false
			}
			return peerAuthToWire(p), true
		},
		CachePeerAuth: func(tok string, auth federation.VoicePeerAuth) {
			h.cachePeerAuth(tok, peerAuthFromWire(auth))
		},
		AdmitVoiceFallback: func(w http.ResponseWriter, r *http.Request, verified *federation.VoicePeerAuth, unreachable bool, replay func()) (*http.Request, bool, bool) {
			var vp *principal
			if verified != nil {
				p := peerAuthFromWire(*verified)
				vp = &p
			}
			admitted, local := h.admitVoiceFallback(w, r, vp, unreachable, replay)
			if admitted == nil {
				return nil, false, false
			}
			return admitted, local, principalOf(admitted.Context()).signed != nil
		},
		LocalAuthedAPIHandler:    h.localAuthedAPIHandler,
		StripUnknownLocalManager: h.stripUnknownLocalManager,
		LocalRunningVoiceItems: func(ctx context.Context, r *http.Request, key, acceptLang string) ([]json.RawMessage, []string) {
			return h.localRunningVoiceItems(ctx, principalOf(r.Context()), key, acceptLang)
		}, ObserveLocalRequest: func(authed http.Handler, w http.ResponseWriter, r *http.Request) {
			p := principalOf(r.Context())
			h.observeClientRequest(authed, httpauth.AuthenticatedWriter(w, p.signed != nil), r, p)
		},
		NamedManager:           namedManager,
		KnownManager:           h.knownManager,
		WriteCenterUnreachable: h.writeCenterUnreachable,
	}
}
