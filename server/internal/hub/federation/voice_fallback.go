package federation

// Standby member voice fallback (Refs #21994, #34788):
//
// When a client connects directly to a mesh member hub in standby, voice traffic still prefers the primary (center)
// hub first. If forwarding to the primary fails (primary unreachable, dial or header timeout, or the primary
// returns voice unavailable such as 404/502/503/504), the member falls back to its own local voice extension instead
// of leaving the user without voice. The orchestration, status/body predicates and response buffering live here; the
// root Hub owns authentication, its stores, the peer link and the local API handler, reached only through
// voiceFallbackDeps.
//
// Security boundaries kept intact:
//   - Auth rejections (401/403/429) and client errors (400) from the primary never trigger fallback.
//   - Local fallback always requires an authenticated roleFull principal: either validated locally by this member's
//     store/token, just verified by the primary over the authenticated mesh link (hdrPeerAuth), or cached in memory
//     from an earlier primary verification for the same (center, term) and immediately evicted on revocation.
//   - An unrecognized token during a primary outage never produces a false 401 (which apps treat as revocation): it
//     preserves the primary outage's 503 center_unreachable.
//   - Only extensions that are running locally with kind == "voice" are served by local fallback.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

// hdrPeerAuth is the wire verdict header name; the root hub owns the canonical constant and the auth writer. The
// literal is duplicated here because this package owns the response replay/forwarding side of the contract.
const (
	hdrPeerAuth     = "X-Persona-Peer-Auth"
	peerAuthRefused = "refused"

	voiceSpeakBodyLimit    = 64 << 10 // matches modules/voice/speak.go's 64 KiB JSON request limit
	voiceFallbackBodyLimit = 64 << 10 // bounded capture of center error / /info JSON bodies
)

// voiceSignedClient is the signed-URL claim subset the primary's peer-auth verdict carries across the boundary.
// It has the root signedClient's fields (url_sign.go) in the same order: the root adapter converts the whole value.
type voiceSignedClient struct {
	Exp            int64
	Platform       string
	Channel        string
	ClientProtocol int
	MinHubProtocol int
	Build          int64
	Web            bool
}

// VoiceSignedClient is the exported alias of the unexported wire record.
type VoiceSignedClient = voiceSignedClient

// voicePeerAuth is the primary hub's authenticated verdict crossing into the fallback orchestration.
type voicePeerAuth struct {
	Signed           *VoiceSignedClient
	Role             string
	ID               string
	Name             string
	RegisteredDevice bool
	ExpiresAt        time.Time
	Pair             bool
}

// VoicePeerAuth is the exported alias of the unexported verdict record.
type VoicePeerAuth = voicePeerAuth

// voiceFallbackDeps is the narrow set of root Hub capabilities the voice fallback cluster needs. The concrete Hub,
// Machine and root principal types never cross this boundary.
type voiceFallbackDeps struct {
	CenterID func() string
	NextLink func(centerID string) *Link

	// NewVoiceTransport builds the one-shot peer stream transport over the link with the bounded header timeout.
	NewVoiceTransport func(l *Link, headerTimeout time.Duration) *http.Transport
	MeshTTLOf         func(ctx context.Context) int

	RequestLang func(r *http.Request) i18n.Lang
	// HeaderTimeout returns the per-leaf response-header timeout (the speak socket/body gets a longer one).
	HeaderTimeout func(leaf string) time.Duration
	// WriteCode writes the hub's stable error body for a mesh-loop or forward failure (nil extra fields).
	WriteCode func(w http.ResponseWriter, status int, code, msg string)

	// DecodePeerAuth decodes the primary's hdrPeerAuth verdict; CachePeerAuth remembers it for an outage.
	DecodePeerAuth func(raw string) (VoicePeerAuth, bool)
	CachePeerAuth  func(token string, auth VoicePeerAuth)

	// AdmitVoiceFallback authenticates the fallback request and returns the admitted request, whether the credential
	// was local, and whether it was a signed URL credential. A nil request means replay() ran and fallback stops.
	AdmitVoiceFallback func(w http.ResponseWriter, r *http.Request, verified *VoicePeerAuth, unreachable bool, replay func()) (admitted *http.Request, local bool, signed bool)

	LocalAuthedAPIHandler    func() http.Handler
	StripUnknownLocalManager func(r *http.Request) *http.Request
	LocalRunningVoiceItems   func(ctx context.Context, r *http.Request, key, acceptLang string) ([]json.RawMessage, []string)
	ObserveLocalRequest      func(authed http.Handler, w http.ResponseWriter, r *http.Request)
	NamedManager             func(r *http.Request) string
	KnownManager             func(ctx context.Context, id string) bool
	WriteCenterUnreachable   func(w http.ResponseWriter, r *http.Request)
}

// VoiceFallbackDeps is the exported alias the root adapter constructs; the record itself stays unexported.
type VoiceFallbackDeps = voiceFallbackDeps

// IsVoiceExtensionPath matches the voice extension endpoints under /api/v1/extensions/{id}/... and legacy
// /api/v1/plugins/{id}/... that support primary-first forwarding with standby local fallback. The implementation
// and the full boundary table live in extwire.VoiceExtensionPath; this export keeps the root forwarder short.
func IsVoiceExtensionPath(path string) (extID, leaf string, ok bool) {
	return extwire.VoiceExtensionPath(path)
}

// IsExtensionListRequest matches GET /api/v1/extensions and legacy GET /api/v1/plugins.
func IsExtensionListRequest(r *http.Request) (key string, ok bool) {
	if r.Method != http.MethodGet {
		return "", false
	}
	switch r.URL.Path {
	case "/api/v1/extensions":
		return "extensions", true
	case "/api/v1/plugins":
		return "plugins", true
	default:
		return "", false
	}
}

// voiceFallbackTrigger is returned from httputil.ReverseProxy.ModifyResponse to abort writing the primary's error
// (or unconfigured /info) response so ErrorHandler can try the member's local voice extension first, while retaining
// the primary's exact response to replay if local fallback is unavailable.
type voiceFallbackTrigger struct {
	status         int
	header         http.Header
	body           []byte
	centerHadSetup bool
}

func (e *voiceFallbackTrigger) Error() string { return "voice fallback to local" }

func ShouldFallbackVoiceStatus(status int, peerAuthed bool, body []byte) bool {
	switch status {
	case http.StatusNotFound, http.StatusBadGateway, http.StatusGatewayTimeout:
		return true
	case http.StatusServiceUnavailable:
		if peerAuthed {
			return true
		}
		var e struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(body, &e) == nil {
			switch e.Code {
			case codeTokenStoreUnavailable, codeManagerOffline, codeAuthorizeUnsure:
				return false
			}
		}
		return true
	default:
		return false
	}
}

// These codes are the primary hub's 503 detail codes that must not trigger local voice fallback. They mirror the
// root hub's constants (codeManagerOffline is the shared extwire literal); the root keeps the canonical declarations.
const (
	codeTokenStoreUnavailable = "token_store_unavailable"
	codeManagerOffline        = extwire.CodeManagerOffline
	codeAuthorizeUnsure       = "manager_unreachable"
)

func VoiceInfoNeedsSetup(body []byte) bool {
	var info struct {
		Setup json.RawMessage `json:"setup"`
	}
	if json.Unmarshal(body, &info) != nil || len(info.Setup) == 0 {
		return false
	}
	var s string
	if json.Unmarshal(info.Setup, &s) == nil {
		return strings.TrimSpace(s) != ""
	}
	var list []string
	if json.Unmarshal(info.Setup, &list) == nil {
		for _, item := range list {
			if strings.TrimSpace(item) != "" {
				return true
			}
		}
	}
	return false
}

// voiceBodyRecorder buffers a local or center JSON answer for inspection. It is the moved subset of the root
// bufferedWriter used by the voice fallback paths: status/header/body only.
type voiceBodyRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newVoiceBodyRecorder() *voiceBodyRecorder {
	return &voiceBodyRecorder{header: http.Header{}}
}

func (b *voiceBodyRecorder) Header() http.Header { return b.header }

func (b *voiceBodyRecorder) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

func (b *voiceBodyRecorder) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *voiceBodyRecorder) Flush() {}

func copyHeaders(dst, src http.Header) {
	for k, v := range src {
		dst[k] = v
	}
}

// fallbackWriter buffers only response headers until WriteHeader decides whether the local voice fallback succeeded
// (2xx, 101 Switching Protocols, or definitive 400/403). On commit it streams directly to w (zero body buffering for
// /speak and full Hijacker pass-through for /ws); on local 401/404/502/503 it discards silently so the caller can
// replay the primary hub's original response.
type fallbackWriter struct {
	w         http.ResponseWriter
	header    http.Header
	decided   bool
	committed bool
	rejected  bool
	status    int
}

func newFallbackWriter(w http.ResponseWriter) *fallbackWriter {
	return &fallbackWriter{w: w, header: http.Header{}}
}

func (f *fallbackWriter) Header() http.Header {
	if f.committed {
		return f.w.Header()
	}
	return f.header
}

func (f *fallbackWriter) WriteHeader(code int) {
	if f.decided {
		return
	}
	f.decided = true
	f.status = code
	commit := code == http.StatusSwitchingProtocols || (code >= 200 && code < 300) ||
		code == http.StatusBadRequest || code == http.StatusForbidden
	if !commit {
		f.rejected = true
		return
	}
	copyHeaders(f.w.Header(), f.header)
	f.committed = true
	f.w.WriteHeader(code)
}

func (f *fallbackWriter) Write(b []byte) (int, error) {
	if !f.decided {
		f.WriteHeader(http.StatusOK)
	}
	if f.rejected {
		return len(b), nil
	}
	return f.w.Write(b)
}

func (f *fallbackWriter) Flush() {
	if f.committed {
		_ = http.NewResponseController(f.w).Flush()
	}
}

func (f *fallbackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	f.decided = true
	f.committed = true
	return http.NewResponseController(f.w).Hijack()
}

func (f *fallbackWriter) Unwrap() http.ResponseWriter { return f.w }

// WriteReplay writes a center's answer kept for a fallback that did not happen. A principal verdict was taken
// already; a refusal stays for memberForward's codeWriter, which strips it. Every other peer-auth value is stripped
// unconditionally.
func WriteReplay(w http.ResponseWriter, status int, header http.Header, body []byte) {
	for k, v := range header {
		if strings.EqualFold(k, hdrPeerAuth) && !slices.Equal(v, []string{peerAuthRefused}) {
			continue
		}
		w.Header()[k] = slices.Clone(v)
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// ServeMemberVoiceRoute handles /api/v1/{extensions,plugins}/{id}/{info,models,voices,speak,ws,avatar/ws} on a
// standby member: it tries the primary hub first with bounded dial/header timeouts and falls back to the member's
// local running voice extension when forwarding fails or the primary's voice is unavailable.
func ServeMemberVoiceRoute(w http.ResponseWriter, r, r2 *http.Request, next http.Handler, extID, leaf string, d VoiceFallbackDeps) {
	var bodyBytes []byte
	var bufferedBody bool
	if leaf == "speak" && r.Body != nil && r.Body != http.NoBody && r.ContentLength <= voiceSpeakBodyLimit {
		b, err := io.ReadAll(io.LimitReader(r.Body, voiceSpeakBodyLimit+1))
		if err == nil && len(b) <= voiceSpeakBodyLimit {
			_ = r.Body.Close()
			bodyBytes = b
			bufferedBody = true
			r2.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			r2.ContentLength = int64(len(bodyBytes))
			r2.TransferEncoding = nil
		} else if err == nil {
			// Oversized payload: stream once to primary without buffering.
			orig := r.Body
			r2.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(b), orig), orig}
		}
	}

	tok, _, _ := httpauth.Credential(r)
	var justVerified *VoicePeerAuth
	var replay *voiceFallbackTrigger
	var centerErr error
	var centerUnreachable bool
	var fallbackNeeded bool

	c := d.CenterID()
	l := d.NextLink(c)
	if l == nil || l.Proxy == nil {
		centerUnreachable = true
		fallbackNeeded = true
	} else if d.MeshTTLOf(r2.Context()) <= 1 {
		d.WriteCode(w, http.StatusLoopDetected, "mesh_loop", i18n.T(d.RequestLang(r), "hub-peer_http.loop", nil))
		return
	} else {
		headerTimeout := d.HeaderTimeout(leaf)
		tr := d.NewVoiceTransport(l, headerTimeout)
		defer tr.CloseIdleConnections()
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", "peer", "peer"
				compat.SetHeader(pr.Out.Header, hdrPeerTTL, itoa(d.MeshTTLOf(pr.In.Context())-1))
				pr.Out.Header.Del("X-Forwarded-For")
			},
			Transport:     tr,
			FlushInterval: -1,
			ModifyResponse: func(res *http.Response) error {
				if rawAuth := res.Header.Get(hdrPeerAuth); rawAuth != "" && rawAuth != peerAuthRefused { // a refusal is memberForward's
					res.Header.Del(hdrPeerAuth)
					if p, ok := d.DecodePeerAuth(rawAuth); ok {
						pCopy := p
						justVerified = &pCopy
						d.CachePeerAuth(tok, p)
					}
				}
				if res.StatusCode == http.StatusSwitchingProtocols {
					res.Header.Del(hdrPeerAuth) // written past codeWriter: no verdict of any kind goes on to the client
					return nil
				}
				if res.StatusCode == http.StatusOK {
					if leaf == "info" && res.Header.Get("Content-Encoding") == "" {
						b, err := io.ReadAll(io.LimitReader(res.Body, voiceFallbackBodyLimit+1))
						if err == nil && len(b) <= voiceFallbackBodyLimit {
							if VoiceInfoNeedsSetup(b) {
								return &voiceFallbackTrigger{
									status:         res.StatusCode,
									header:         res.Header.Clone(),
									body:           b,
									centerHadSetup: true,
								}
							}
							res.Body = io.NopCloser(bytes.NewReader(b))
						} else if err == nil {
							res.Body = struct {
								io.Reader
								io.Closer
							}{io.MultiReader(bytes.NewReader(b), res.Body), res.Body}
						}
					}
					return nil
				}
				if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusBadGateway ||
					res.StatusCode == http.StatusServiceUnavailable || res.StatusCode == http.StatusGatewayTimeout {
					b, _ := io.ReadAll(io.LimitReader(res.Body, voiceFallbackBodyLimit))
					if ShouldFallbackVoiceStatus(res.StatusCode, justVerified != nil, b) {
						return &voiceFallbackTrigger{
							status: res.StatusCode,
							header: res.Header.Clone(),
							body:   b,
						}
					}
					res.Body = io.NopCloser(bytes.NewReader(b))
				}
				return nil
			},
			ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
				if r.Context().Err() != nil {
					return
				}
				var trig *voiceFallbackTrigger
				if errors.As(err, &trig) {
					replay = trig
					fallbackNeeded = true
					return
				}
				centerErr = err
				centerUnreachable = true
				fallbackNeeded = true
			},
		}
		// Go's HTTP/1 server would close the body as the answer starts, while the proxy may still read it:
		// docs/lessons/server.md, "A reverse proxy behind an HTTP/1 server enables full duplex".
		_ = http.NewResponseController(w).EnableFullDuplex()
		proxy.ServeHTTP(w, r2)
	}

	if !fallbackNeeded || r.Context().Err() != nil {
		return
	}

	replayCenter := func() {
		switch {
		case replay != nil:
			WriteReplay(w, replay.status, replay.header, replay.body)
		case centerErr != nil:
			d.WriteCode(w, http.StatusBadGateway, "hub_unreachable", i18n.T(d.RequestLang(r), "hub-peer_http.forward_failed", i18n.Args{"err": centerErr.Error()}))
		default:
			d.WriteCenterUnreachable(w, r)
		}
	}

	admitted, local, signed := d.AdmitVoiceFallback(w, r, justVerified, centerUnreachable, replayCenter)
	if admitted == nil {
		return
	}
	r = admitted
	// Only fall back locally when extID is an actually running local voice extension (never alias or expose non-voice extensions).
	_, runningVoiceIDs := d.LocalRunningVoiceItems(r.Context(), r, "extensions", r.Header.Get("Accept-Language"))
	if !slices.Contains(runningVoiceIDs, extID) {
		replayCenter()
		return
	}

	localReq := r.Clone(r.Context())
	if !signed {
		localReq = d.StripUnknownLocalManager(localReq)
	}
	if bufferedBody {
		localReq.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		localReq.ContentLength = int64(len(bodyBytes))
		localReq.TransferEncoding = nil
	}

	invokeLocal := func(dst http.ResponseWriter) {
		if local {
			next.ServeHTTP(dst, localReq)
			return
		}
		authed := d.LocalAuthedAPIHandler()
		if authed == nil {
			dst.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		d.ObserveLocalRequest(authed, dst, localReq)
	}

	// When center returned 200 /info with setup reasons, only replace it if local /info is 200 and configured (no setup).
	if replay != nil && replay.centerHadSetup {
		bw := newVoiceBodyRecorder()
		invokeLocal(bw)
		if bw.status == http.StatusOK && !VoiceInfoNeedsSetup(bw.body.Bytes()) {
			WriteReplay(w, bw.status, bw.header, bw.body.Bytes())
			return
		}
		replayCenter()
		return
	}

	fw := newFallbackWriter(w)
	invokeLocal(fw)
	if !fw.committed {
		replayCenter()
	}
}

// localVoiceListResponse is the standby member's local voice-only extension list answer.
type localVoiceListResponse struct {
	Extensions []json.RawMessage `json:"extensions,omitempty"`
	Plugins    []json.RawMessage `json:"plugins,omitempty"`
}

// ServeMemberExtensionList handles GET /api/v1/{extensions,plugins} on a standby member:
//   - If the primary returns 200 with a running kind == "voice" extension, returns the primary's answer verbatim.
//   - If the primary returns 200 with no running voice extension (and no unknown specific manager was requested),
//     supplements the list with this member's locally running voice extension(s) so clients can discover fallback voice.
//   - If the primary is unreachable / times out / returns 502/503/504, returns 200 with this member's locally running
//     voice extension(s) (if any and the caller is authenticated), else replays the primary's original error.
func ServeMemberExtensionList(w http.ResponseWriter, r, r2 *http.Request, key string, d VoiceFallbackDeps) {
	tok, _, _ := httpauth.Credential(r)
	var justVerified *VoicePeerAuth
	var centerStatus int
	var centerHeader http.Header
	var centerBody []byte
	var centerErr error
	var centerUnreachable bool

	c := d.CenterID()
	l := d.NextLink(c)
	if l == nil || l.Proxy == nil {
		centerUnreachable = true
	} else if d.MeshTTLOf(r2.Context()) <= 1 {
		d.WriteCode(w, http.StatusLoopDetected, "mesh_loop", i18n.T(d.RequestLang(r), "hub-peer_http.loop", nil))
		return
	} else {
		tr := d.NewVoiceTransport(l, d.HeaderTimeout("list"))
		defer tr.CloseIdleConnections()
		bw := newVoiceBodyRecorder()
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", "peer", "peer"
				compat.SetHeader(pr.Out.Header, hdrPeerTTL, itoa(d.MeshTTLOf(pr.In.Context())-1))
				pr.Out.Header.Del("X-Forwarded-For")
			},
			Transport:     tr,
			FlushInterval: -1,
			ModifyResponse: func(res *http.Response) error {
				if rawAuth := res.Header.Get(hdrPeerAuth); rawAuth != "" && rawAuth != peerAuthRefused { // a refusal is memberForward's
					res.Header.Del(hdrPeerAuth)
					if p, ok := d.DecodePeerAuth(rawAuth); ok {
						pCopy := p
						justVerified = &pCopy
						d.CachePeerAuth(tok, p)
					}
				}
				return nil
			},
			ErrorHandler: func(_ http.ResponseWriter, _ *http.Request, err error) {
				if r.Context().Err() != nil {
					return
				}
				centerErr = err
				centerUnreachable = true
			},
		}
		proxy.ServeHTTP(bw, r2)
		if r.Context().Err() != nil {
			return
		}
		if !centerUnreachable {
			centerStatus = bw.status
			if centerStatus == 0 {
				centerStatus = http.StatusOK
			}
			centerHeader = bw.header
			centerBody = bw.body.Bytes()
		}
	}

	replayCenter := func() {
		switch {
		case !centerUnreachable:
			WriteReplay(w, centerStatus, centerHeader, centerBody)
		case centerErr != nil:
			d.WriteCode(w, http.StatusBadGateway, "hub_unreachable", i18n.T(d.RequestLang(r), "hub-peer_http.forward_failed", i18n.Args{"err": centerErr.Error()}))
		default:
			d.WriteCenterUnreachable(w, r)
		}
	}

	// Non-fallback responses (e.g. 401/403/400/429) pass through unchanged.
	if !centerUnreachable && centerStatus != http.StatusOK && !ShouldFallbackVoiceStatus(centerStatus, justVerified != nil, centerBody) {
		replayCenter()
		return
	}

	// Primary returned 200: check whether it already lists a running voice extension.
	if !centerUnreachable && centerStatus == http.StatusOK {
		// Respect explicit non-local single-manager queries (e.g. Settings inspecting a specific center-only manager).
		if named := d.NamedManager(r); named != "" && !d.KnownManager(r.Context(), named) {
			replayCenter()
			return
		}
		var top map[string]json.RawMessage
		var items []json.RawMessage
		if json.Unmarshal(centerBody, &top) != nil || json.Unmarshal(top[key], &items) != nil {
			replayCenter()
			return
		}
		for _, raw := range items {
			var meta struct {
				Kind   string `json:"kind"`
				Status string `json:"status"`
			}
			if json.Unmarshal(raw, &meta) == nil && meta.Kind == "voice" && meta.Status == "running" {
				replayCenter()
				return
			}
		}
		admitted, _, _ := d.AdmitVoiceFallback(w, r, justVerified, false, replayCenter)
		if admitted == nil {
			return
		}
		r = admitted
		localVoice, localIDs := d.LocalRunningVoiceItems(r.Context(), r, key, r.Header.Get("Accept-Language"))
		if len(localVoice) == 0 {
			replayCenter()
			return
		}
		merged := MergeLocalVoiceExtensions(items, localVoice, localIDs)
		listJSON, err := json.Marshal(merged)
		if err != nil {
			replayCenter()
			return
		}
		top[key] = listJSON
		out, err := json.Marshal(top)
		if err != nil {
			replayCenter()
			return
		}
		copyHeaders(w.Header(), centerHeader)
		w.Header().Del(hdrPeerAuth)
		w.Header().Del("Content-Length")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(out)
		return
	}

	// Primary unreachable or returned fallback-eligible error: serve local running voice extensions if authenticated.
	admitted, _, _ := d.AdmitVoiceFallback(w, r, justVerified, centerUnreachable, replayCenter)
	if admitted == nil {
		return
	}
	r = admitted
	localVoice, _ := d.LocalRunningVoiceItems(r.Context(), r, key, r.Header.Get("Accept-Language"))
	if len(localVoice) == 0 {
		replayCenter()
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var resp localVoiceListResponse
	if key == "plugins" {
		resp.Plugins = localVoice
	} else {
		resp.Extensions = localVoice
	}
	writeJSON(w, resp)
}

// MergeLocalVoiceExtensions overlays running local voice extensions onto a primary extension list that has no running
// voice extension: replaces any non-running voice entry with the same id and appends any remaining local voice entries.
func MergeLocalVoiceExtensions(primary, localVoice []json.RawMessage, localIDs []string) []json.RawMessage {
	byID := make(map[string]json.RawMessage, len(localIDs))
	for i, id := range localIDs {
		byID[id] = localVoice[i]
	}
	used := map[string]bool{}
	out := make([]json.RawMessage, 0, len(primary)+len(localVoice))
	for _, raw := range primary {
		var meta struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		}
		if json.Unmarshal(raw, &meta) == nil && meta.Kind == "voice" {
			if rep, ok := byID[meta.ID]; ok && !used[meta.ID] {
				out = append(out, rep)
				used[meta.ID] = true
				continue
			}
		}
		out = append(out, raw)
	}
	for i, id := range localIDs {
		if !used[id] {
			out = append(out, localVoice[i])
		}
	}
	return out
}
