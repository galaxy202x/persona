package federation

// Standby member voice fallback (Refs #21994, #34788):
//
// When a client connects directly to a mesh member hub in standby, voice traffic still prefers the primary (center)
// hub first. If forwarding to the primary fails (primary unreachable, dial or header timeout, or the primary
// returns voice unavailable such as 404/502/503/504), the member falls back to its own local voice extension instead
// of leaving the user without voice. The orchestration, status/body predicates and response buffering live here; the
// root Hub owns admission, its stores and the local API handler, reached only through voiceFallbackDeps.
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
	"github.com/nwverse/persona/server/internal/hub/federation/voice"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

const (
	// VoiceSpeakBodyLimit matches modules/voice/speak.go's 64 KiB JSON request limit.
	VoiceSpeakBodyLimit    = 64 << 10
	voiceFallbackBodyLimit = 64 << 10 // bounded capture of center error / /info JSON bodies
)

// SpeakHeaderTimeout is PrimaryHeaderTimeout for /speak, which takes longer to its first byte.
var SpeakHeaderTimeout = 20 * time.Second

// voiceHeaderTimeout is how long the primary may take to its response headers on one of the voice routes.
func voiceHeaderTimeout(leaf string) time.Duration {
	if leaf == "speak" {
		return SpeakHeaderTimeout
	}
	return PrimaryHeaderTimeout
}

// VoiceFallback is the standby member voice fallback orchestration; the generic admission, local API
// dispatch and manager lookup it needs are Host operations. The route boundary itself is extwire's
// VoiceExtensionPath; list discovery rules live in hub/federation/voice.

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
	conn, brw, err := http.NewResponseController(f.w).Hijack()
	if err == nil {
		f.decided = true
		f.committed = true
	}
	return conn, brw, err
}

func (f *fallbackWriter) Unwrap() http.ResponseWriter { return f.w }

// localVoiceItems reads this member's local extension/plugin list through the generic local-request Host
// operation and returns only the running voice entries. The list is the same local API the fallback serves.
func (h *peer) localVoiceItems(r *http.Request, key string) (items []json.RawMessage, ids []string) {
	path := "/api/v1/extensions"
	if key == "plugins" {
		path = "/api/v1/plugins"
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, path, nil)
	if err != nil {
		return nil, nil
	}
	req.Header.Set("Accept-Language", r.Header.Get("Accept-Language"))
	rec := newVoiceBodyRecorder()
	h.Host.ServeLocalAPI(rec, req)
	if rec.status != http.StatusOK {
		return nil, nil
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(rec.body.Bytes(), &top) != nil {
		return nil, nil
	}
	var raw []json.RawMessage
	if json.Unmarshal(top[key], &raw) != nil {
		return nil, nil
	}
	return voice.RunningItems(raw)
}

// ServeMemberVoiceRoute handles /api/v1/{extensions,plugins}/{id}/{info,models,voices,speak,ws,avatar/ws} on a
// standby member: it tries the primary hub first with bounded dial/header timeouts and falls back to the member's
// local running voice extension when forwarding fails or the primary's voice is unavailable.
func (h *peer) ServeMemberVoiceRoute(w http.ResponseWriter, r, r2 *http.Request, next http.Handler, extID, leaf string) {
	var bodyBytes []byte
	var bufferedBody bool
	var speakOverflowBody io.ReadCloser
	var speakBodyUncached bool
	var speakBodyReadErr bool
	if leaf == "speak" && r.Body != nil && r.Body != http.NoBody {
		if r.ContentLength > VoiceSpeakBodyLimit {
			speakBodyUncached = true
		} else {
			b, err := io.ReadAll(io.LimitReader(r.Body, VoiceSpeakBodyLimit+1))
			if err == nil && len(b) <= VoiceSpeakBodyLimit {
				_ = r.Body.Close()
				bodyBytes = b
				bufferedBody = true
				r2.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				r2.ContentLength = int64(len(bodyBytes))
				r2.TransferEncoding = nil
			} else if err == nil {
				// Oversized payload: preserve the read prefix so either primary or local fallback sees the full stream.
				orig := r.Body
				speakOverflowBody = struct {
					io.Reader
					io.Closer
				}{io.MultiReader(bytes.NewReader(b), orig), orig}
				r2.Body = speakOverflowBody
				speakBodyUncached = true
			} else {
				speakBodyUncached = true
				speakBodyReadErr = true
			}
		}
	}

	tok, _, _ := httpauth.Credential(r)
	var justVerified *PeerIdentity
	var replay *voiceFallbackTrigger
	var centerErr error
	var centerUnreachable bool
	var fallbackNeeded bool
	var sentToPrimary bool

	l := h.nextLink(h.centerID())
	if l == nil || l.Proxy == nil {
		centerUnreachable = true
		fallbackNeeded = true
	} else if TTL(r2.Context()) <= 1 {
		h.writeMeshLoop(w, r)
		return
	} else {
		sentToPrimary = true
		tr := newPrimaryTransport(l, voiceHeaderTimeout(leaf))
		defer tr.CloseIdleConnections()
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", "peer", "peer"
				compat.SetHeader(pr.Out.Header, hdrPeerTTL, itoa(TTL(pr.In.Context())-1))
				pr.Out.Header.Del("X-Forwarded-For")
			},
			Transport:     tr,
			FlushInterval: -1,
			ModifyResponse: func(res *http.Response) error {
				justVerified = h.takeIdentity(res, tok)
				if res.StatusCode == http.StatusSwitchingProtocols {
					res.Header.Del(hdrPeerAuth) // written past codeWriter: no verdict of any kind goes on to the client
					return nil
				}
				if res.StatusCode == http.StatusOK {
					if leaf == "info" && res.Header.Get("Content-Encoding") == "" {
						orig := res.Body
						b, err := io.ReadAll(io.LimitReader(orig, voiceFallbackBodyLimit+1))
						if err != nil {
							return err
						}
						if len(b) <= voiceFallbackBodyLimit {
							if VoiceInfoNeedsSetup(b) {
								return &voiceFallbackTrigger{
									status:         res.StatusCode,
									header:         res.Header.Clone(),
									body:           b,
									centerHadSetup: true,
								}
							}
							_ = orig.Close()
							res.Body = io.NopCloser(bytes.NewReader(b))
						} else {
							res.Body = struct {
								io.Reader
								io.Closer
							}{io.MultiReader(bytes.NewReader(b), orig), orig}
						}
					}
					return nil
				}
				if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusBadGateway ||
					res.StatusCode == http.StatusServiceUnavailable || res.StatusCode == http.StatusGatewayTimeout {
					orig := res.Body
					b, err := io.ReadAll(io.LimitReader(orig, voiceFallbackBodyLimit+1))
					if err != nil {
						return err
					}
					peek := b[:min(len(b), voiceFallbackBodyLimit)]
					if ShouldFallbackVoiceStatus(res.StatusCode, justVerified != nil, peek) {
						return &voiceFallbackTrigger{
							status: res.StatusCode,
							header: res.Header.Clone(),
							body:   peek,
						}
					}
					if len(b) <= voiceFallbackBodyLimit {
						_ = orig.Close()
						res.Body = io.NopCloser(bytes.NewReader(b))
					} else {
						res.Body = struct {
							io.Reader
							io.Closer
						}{io.MultiReader(bytes.NewReader(b), orig), orig}
					}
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
			h.writeForwardFailed(w, r, centerErr)
		default:
			h.WriteCenterUnreachable(w, r)
		}
	}

	if speakBodyUncached && (sentToPrimary || speakBodyReadErr) {
		replayCenter()
		return
	}

	admitted, local, signed := h.Host.AdmitFallback(w, r, justVerified, centerUnreachable, replayCenter)
	if admitted == nil {
		return
	}
	r = admitted
	// Only fall back locally when extID is an actually running local voice extension (never alias or expose non-voice extensions).
	_, runningVoiceIDs := h.localVoiceItems(r, "extensions")
	if !slices.Contains(runningVoiceIDs, extID) {
		replayCenter()
		return
	}

	localReq := r.Clone(r.Context())
	if bufferedBody {
		localReq.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		localReq.ContentLength = int64(len(bodyBytes))
		localReq.TransferEncoding = nil
	} else if speakOverflowBody != nil {
		localReq.Body = speakOverflowBody
	}

	invokeLocal := func(dst http.ResponseWriter) {
		h.Host.ServeLocalRequest(dst, localReq, next, local, signed)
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
func (h *peer) ServeMemberExtensionList(w http.ResponseWriter, r, r2 *http.Request, key string) {
	tok, _, _ := httpauth.Credential(r)
	var justVerified *PeerIdentity
	var centerStatus int
	var centerHeader http.Header
	var centerBody []byte
	var centerErr error
	var centerUnreachable bool

	l := h.nextLink(h.centerID())
	if l == nil || l.Proxy == nil {
		centerUnreachable = true
	} else if TTL(r2.Context()) <= 1 {
		h.writeMeshLoop(w, r)
		return
	} else {
		tr := newPrimaryTransport(l, voiceHeaderTimeout("list"))
		defer tr.CloseIdleConnections()
		bw := newVoiceBodyRecorder()
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", "peer", "peer"
				compat.SetHeader(pr.Out.Header, hdrPeerTTL, itoa(TTL(pr.In.Context())-1))
				pr.Out.Header.Del("X-Forwarded-For")
			},
			Transport:     tr,
			FlushInterval: -1,
			ModifyResponse: func(res *http.Response) error {
				justVerified = h.takeIdentity(res, tok)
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
			h.writeForwardFailed(w, r, centerErr)
		default:
			h.WriteCenterUnreachable(w, r)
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
		if !h.Host.ManagerKnownForRequest(r) {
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
		admitted, _, _ := h.Host.AdmitFallback(w, r, justVerified, false, replayCenter)
		if admitted == nil {
			return
		}
		r = admitted
		localVoice, localIDs := h.localVoiceItems(r, key)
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
	admitted, _, _ := h.Host.AdmitFallback(w, r, justVerified, centerUnreachable, replayCenter)
	if admitted == nil {
		return
	}
	r = admitted
	localVoice, _ := h.localVoiceItems(r, key)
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
	n := min(len(localVoice), len(localIDs))
	byID := make(map[string]json.RawMessage, n)
	for i := range n {
		id := localIDs[i]
		if id == "" {
			continue
		}
		if _, exists := byID[id]; !exists {
			byID[id] = localVoice[i]
		}
	}
	used := make(map[string]bool, n)
	out := make([]json.RawMessage, 0, len(primary)+n)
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
	for i := range n {
		id := localIDs[i]
		if id == "" || used[id] {
			continue
		}
		out = append(out, localVoice[i])
		used[id] = true
	}
	return out
}
