package previeworigin

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// Isolated wildcard-subdomain preview origin runtime (docs/web/preview.md "Isolated preview origin"):
//
// When preview.domain is configured, each (machine, port) gets a deterministic, unguessable origin
// https://<label>.<preview.domain>[:port] strictly separate from the hub's web origin. The runtime owns
// the one-time redemption codes, the short device-activity cache, the HKDF-derived label/session keys,
// the self-contained session tokens, the Host/Origin checks and the HTTP/WebSocket tunnel. The Hub root
// keeps only configuration, credential, machine and relay-accounting adapters through OriginDeps.

const (
	sessionTTL         = 12 * time.Hour
	codeTTL            = 30 * time.Second
	codeLimit          = 512
	defaultDialTimeout = 10 * time.Second
	deviceCacheTTL     = 30 * time.Second
	deviceCacheLimit   = 2048
	deviceLookupWait   = 5 * time.Second
	sessionVersion     = 1
)

// Request source classes reported by the root's peer-address classifier (never trusting X-Forwarded-*).
const (
	SourceLoopback = "loopback"
	SourceLAN      = "lan"
	SourcePublic   = "public"
)

// codePrivateNetworkOnly mirrors the root private-network rule code.
const codePrivateNetworkOnly = "private_network_only"

// OriginConfig is the root's configuration snapshot for preview-origin routing.
type OriginConfig = originConfig

type originConfig struct {
	PreviewDomain         string
	PreviewPort           int
	PreviewCertFile       string
	AllowedAncestors      []string
	PublicURL             string
	PublicAdvertise       []string
	PublicListen          string
	Listen                string
	PrivateNetworkOnly    bool
	PlaintextLoopbackOnly bool
	AllowPublicPlaintext  bool
	CheckPreview          func() error
	TLSPin                func() int
}

// OriginPrincipal is the credential facts the preview grant needs from the request context.
type OriginPrincipal = originPrincipal

type originPrincipal struct {
	RoleFull   bool
	DeviceID   string
	MasterHash string
}

// OriginMachine is the per-request machine adapter used by the preview proxy.
type OriginMachine = originMachine

type originMachine struct {
	ID             string
	Name           func() string
	PortAllowed    func(port int) bool
	PortStreams    func() *streams.Mux
	DialPortStream func(ctx context.Context, mux *streams.Mux, streamID string, port int) error
}

// OriginDeps binds the runtime to hub configuration, credentials, devices and relay accounting.
type OriginDeps = originDeps

type originDeps struct {
	Config            func() OriginConfig
	DeriveBoxKey      func(info string, n int) ([]byte, bool, error)
	LegacySeed        func() ([]byte, error)
	Principal         func(r *http.Request) OriginPrincipal
	IsDeviceRevoked   func(id string) bool
	CheckDeviceActive func(ctx context.Context, deviceID string) (hasStore bool, active bool, err error)
	CheckMasterHash   func(hash string) bool
	SourceOf          func(r *http.Request) string
	MachineByID       func(id string) (OriginMachine, bool)
	TrackRelayed      func(r *http.Request) (*http.Request, func())
	StreamID          func() string
	MaxStreams        int
	Now               func() time.Time
	DialTimeout       func() time.Duration
	Recover           func(http.Handler) http.Handler
}

// OriginRuntime holds the in-memory preview-origin state. Only short-lived one-time redemption codes and a
// short revocation-evicted device lookup cache live here; active sessions are self-contained and survive
// hub restarts. The zero value is ready to use.
type OriginRuntime = originRuntime

type originRuntime struct {
	mu        sync.Mutex
	codes     map[string]originCode
	devices   map[string]originDeviceEntry
	revokeGen uint64

	keysOnce   sync.Once
	labelKey   []byte
	sessionKey []byte
	keysErr    error
}

type originCode struct {
	machineID  string
	port       int
	label      string
	deviceID   string
	masterHash string // set only when granted with master token (deviceID == "")
	path       string
	ancestor   string // verified same-host hub web origin of the grant request
	expiresAt  time.Time
}

type originDeviceEntry struct {
	active    bool
	checkedAt time.Time
}

type originSession struct {
	V          int    `json:"v"`
	DeviceID   string `json:"d,omitempty"`
	MasterHash string `json:"k,omitempty"`
	MachineID  string `json:"m"`
	Port       int    `json:"p"`
	Label      string `json:"l"`
	Ancestor   string `json:"a,omitempty"`
	IssuedAt   int64  `json:"i"`
	ExpiresAt  int64  `json:"e"`
}

type originDialError struct {
	code string
	err  error
}

func (e *originDialError) Error() string { return e.err.Error() }
func (e *originDialError) Unwrap() error { return e.err }

type originStreamConn struct {
	net.Conn
	mux    *streams.Mux
	id     string
	stopMu sync.Mutex
	stop   func() bool
	closed bool
	once   sync.Once
}

func (c *originStreamConn) setStop(fn func() bool) {
	c.stopMu.Lock()
	if c.closed {
		c.stopMu.Unlock()
		if fn != nil {
			fn()
		}
		return
	}
	c.stop = fn
	c.stopMu.Unlock()
}

func (c *originStreamConn) Close() error {
	var err error
	c.once.Do(func() {
		c.stopMu.Lock()
		c.closed = true
		stop := c.stop
		c.stop = nil
		c.stopMu.Unlock()
		if stop != nil {
			stop()
		}
		err = c.Conn.Close()
		c.mux.Abort(c.id, err)
	})
	return err
}

// relayDeviceKey carries the owning device id for relay accounting across the package boundary.
type relayDeviceKey struct{}

// WithRelayDevice tags r's context with the preview session's device credential so the root's
// TrackRelayed adapter keeps the connection under that device (revocation cancels it).
func WithRelayDevice(r *http.Request, deviceID string) *http.Request {
	if deviceID == "" {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), relayDeviceKey{}, deviceID))
}

// RelayDeviceID returns the device id attached by WithRelayDevice.
func RelayDeviceID(r *http.Request) string {
	id, _ := r.Context().Value(relayDeviceKey{}).(string)
	return id
}

// Domain returns the validated preview domain, or "" when unconfigured/invalid.
func (rt *originRuntime) Domain(deps OriginDeps) string {
	cfg := deps.Config()
	if strings.TrimSpace(cfg.PreviewDomain) == "" {
		return ""
	}
	if cfg.CheckPreview != nil && cfg.CheckPreview() != nil {
		return ""
	}
	d, err := DomainOf(cfg.PreviewDomain)
	if err != nil {
		return ""
	}
	return d
}

// Enabled reports whether the isolated preview origin is configured.
func (rt *originRuntime) Enabled(deps OriginDeps) bool { return rt.Domain(deps) != "" }

// SNIMatch reports whether serverName is a single-level subdomain of preview.domain.
func (rt *originRuntime) SNIMatch(deps OriginDeps, serverName string) bool {
	domain := rt.Domain(deps)
	if domain == "" {
		return false
	}
	label, matched := HostLabel(serverName, domain)
	return matched && label != ""
}

// EphemeralSeed returns 32 random bytes for the legacy token fallback on hubs without a
// persistent token or secret box.
func EphemeralSeed() ([]byte, error) {
	seed := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, seed); err != nil {
		return nil, err
	}
	return seed, nil
}

// Keys derives separate 32-byte keys for labels and session sealing from the hub's persistent secret.key
// via HKDF-SHA256, so labels and sessions survive hub restarts. Hubs without a data directory derive from the
// configured token (or an ephemeral random seed) through the legacy fallback.
func (rt *originRuntime) Keys(deps OriginDeps) (labelKey, sessionKey []byte, err error) {
	rt.keysOnce.Do(func() {
		key, ok, derr := deps.DeriveBoxKey("persona preview label v1", 32)
		if derr != nil {
			rt.keysErr = derr
			return
		}
		if !ok {
			seed, serr := deps.LegacySeed()
			if serr != nil {
				rt.keysErr = serr
				return
			}
			rt.labelKey, rt.keysErr = hkdf.Key(sha256.New, seed, nil, "persona preview label v1", 32)
			if rt.keysErr != nil {
				return
			}
			rt.sessionKey, rt.keysErr = hkdf.Key(sha256.New, seed, nil, "persona preview session v1", 32)
			return
		}
		rt.labelKey = key
		skey, sok, serr := deps.DeriveBoxKey("persona preview session v1", 32)
		if serr != nil {
			rt.keysErr = serr
			return
		}
		if !sok || len(skey) != 32 {
			rt.keysErr = errors.New("preview session key unavailable")
			return
		}
		rt.sessionKey = skey
	})
	return rt.labelKey, rt.sessionKey, rt.keysErr
}

// Label returns the stable, unguessable DNS label for (machineID, port).
func (rt *originRuntime) Label(deps OriginDeps, machineID string, port int) (string, error) {
	labelKey, _, err := rt.Keys(deps)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, labelKey)
	fmt.Fprintf(mac, "%d:%s:%d", len(machineID), machineID, port)
	sum := mac.Sum(nil)
	encoded := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:15]))
	return "p-" + encoded, nil
}

// EffectivePort returns the external HTTPS port included in preview origins.
func (rt *originRuntime) EffectivePort(deps OriginDeps) int {
	cfg := deps.Config()
	if cfg.PreviewPort > 0 {
		return cfg.PreviewPort
	}
	if cfg.PreviewCertFile != "" {
		if cfg.TLSPin != nil {
			if port := cfg.TLSPin(); port > 0 {
				return port
			}
		}
		if p := portOfListen(cfg.PublicListen); p != "" {
			if n, err := strconv.Atoi(p); err == nil && n > 0 && n <= 65535 {
				return n
			}
		}
	}
	return 443
}

// OriginForLabel builds the canonical https://<label>.<domain>[:port] origin for a label.
func (rt *originRuntime) OriginForLabel(deps OriginDeps, label string) string {
	domain := rt.Domain(deps)
	if domain == "" || label == "" {
		return ""
	}
	host := label + "." + domain
	if port := rt.EffectivePort(deps); port != 443 {
		host = net.JoinHostPort(host, strconv.Itoa(port))
	}
	return "https://" + host
}

// FrameAncestors returns the canonical hub web origins allowed to frame preview content.
func (rt *originRuntime) FrameAncestors(deps OriginDeps, extraOrigin string) []string {
	domain := rt.Domain(deps)
	cfg := deps.Config()
	var out []string
	add := func(raw string, allowPath bool) {
		o := CanonicalOrigin(raw, allowPath)
		if o == "" {
			return
		}
		u, err := url.Parse(o)
		if err != nil || MatchesDomain(u.Hostname(), domain) {
			return
		}
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	add(cfg.PublicURL, true)
	for _, adv := range cfg.PublicAdvertise {
		if strings.Contains(adv, "://") {
			add(adv, true)
		} else if strings.TrimSpace(adv) != "" {
			add("https://"+strings.TrimSpace(adv), true)
		}
	}
	for _, anc := range cfg.AllowedAncestors {
		add(anc, false)
	}
	if extraOrigin != "" {
		add(extraOrigin, false)
	}
	return out
}

// GrantAncestorOrigin returns the canonical Origin header of a preview/grant request only when it matches
// the Host the hub received the request on (and is not itself a preview domain).
func (rt *originRuntime) GrantAncestorOrigin(deps OriginDeps, r *http.Request) string {
	orig := CanonicalOrigin(r.Header.Get("Origin"), false)
	if orig == "" {
		return ""
	}
	u, err := url.Parse(orig)
	if err != nil || MatchesDomain(u.Hostname(), rt.Domain(deps)) {
		return ""
	}
	if r.TLS != nil && u.Scheme != "https" {
		return ""
	}
	reqOrig := CanonicalOrigin(u.Scheme+"://"+r.Host, false)
	if reqOrig == "" || reqOrig != orig {
		return ""
	}
	return orig
}

// PutCode mints and stores a one-time redemption code for the grant entry.
func (rt *originRuntime) PutCode(deps OriginDeps, entry originCode) (string, error) {
	raw := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return "", err
	}
	code := base64.RawURLEncoding.EncodeToString(raw)
	now := deps.Now()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.codes == nil {
		rt.codes = map[string]originCode{}
	}
	for k, v := range rt.codes {
		if !now.Before(v.expiresAt) {
			delete(rt.codes, k)
		}
	}
	if len(rt.codes) >= codeLimit {
		var oldestKey string
		var oldestExp time.Time
		for k, v := range rt.codes {
			if oldestKey == "" || v.expiresAt.Before(oldestExp) {
				oldestKey, oldestExp = k, v.expiresAt
			}
		}
		if oldestKey != "" {
			delete(rt.codes, oldestKey)
		}
	}
	rt.codes[code] = entry
	return code, nil
}

// TakeCode atomically consumes a one-time code, validating non-expiry and label match.
func (rt *originRuntime) TakeCode(deps OriginDeps, code, reqLabel string) (originCode, bool) {
	if code == "" || len(code) > 128 || reqLabel == "" {
		return originCode{}, false
	}
	now := deps.Now()
	rt.mu.Lock()
	entry, ok := rt.codes[code]
	delete(rt.codes, code)
	rt.mu.Unlock()
	if !ok || !now.Before(entry.expiresAt) || entry.label != reqLabel {
		return originCode{}, false
	}
	return entry, true
}

// SealSessionToken encodes and authenticates a session using the derived key, bound to label via AAD.
func (rt *originRuntime) SealSessionToken(deps OriginDeps, sess originSession) (string, error) {
	_, sessionKey, err := rt.Keys(deps)
	if err != nil {
		return "", err
	}
	plain, err := json.Marshal(sess)
	if err != nil {
		return "", err
	}
	return SealSession(sessionKey, sess.Label, plain)
}

// OpenSessionToken verifies, decrypts and validates a sealed session cookie for reqLabel.
func (rt *originRuntime) OpenSessionToken(deps OriginDeps, cookieVal, reqLabel string) (originSession, bool) {
	_, sessionKey, err := rt.Keys(deps)
	if err != nil {
		return originSession{}, false
	}
	plain, ok := OpenSession(sessionKey, reqLabel, cookieVal)
	if !ok {
		return originSession{}, false
	}
	var sess originSession
	if err := json.Unmarshal(plain, &sess); err != nil {
		return originSession{}, false
	}
	if sess.V != sessionVersion || sess.Label != reqLabel || sess.MachineID == "" || sess.Port < 1 || sess.Port > 65535 {
		return originSession{}, false
	}
	if deps.Now().Unix() >= sess.ExpiresAt {
		return originSession{}, false
	}
	wantLabel, err := rt.Label(deps, sess.MachineID, sess.Port)
	if err != nil || subtle.ConstantTimeCompare([]byte(wantLabel), []byte(reqLabel)) != 1 {
		return originSession{}, false
	}
	return sess, true
}

// RevokeDevice immediately evicts id from the preview device status cache.
func (rt *originRuntime) RevokeDevice(id string) {
	if id == "" {
		return
	}
	rt.mu.Lock()
	delete(rt.devices, id)
	rt.revokeGen++
	rt.mu.Unlock()
}

// DeviceValid checks that the credential owning a preview session is still active. Revocations take effect
// immediately via the root's revoked-id set and cache eviction; across restarts the first request queries
// the device store through the root adapter.
func (rt *originRuntime) DeviceValid(deps OriginDeps, ctx context.Context, deviceID, masterHash string) (bool, error) {
	if deviceID == "" {
		return masterHash != "" && deps.CheckMasterHash(masterHash), nil
	}
	if deps.IsDeviceRevoked(deviceID) {
		return false, nil
	}
	now := deps.Now()
	rt.mu.Lock()
	entry, hit := rt.devices[deviceID]
	gen := rt.revokeGen
	rt.mu.Unlock()
	if hit {
		age := now.Sub(entry.checkedAt)
		if age >= 0 && age < deviceCacheTTL {
			if deps.IsDeviceRevoked(deviceID) {
				return false, nil
			}
			return entry.active, nil
		}
	}
	lookupCtx, cancel := context.WithTimeout(ctx, deviceLookupWait)
	hasStore, active, err := deps.CheckDeviceActive(lookupCtx, deviceID)
	cancel()
	if err != nil {
		return false, err
	}
	if !hasStore {
		return false, nil
	}
	// Fence against a revocation that raced with the database read.
	if active && deps.IsDeviceRevoked(deviceID) {
		active = false
	}
	rt.mu.Lock()
	racedRevoke := active && rt.revokeGen != gen
	if !racedRevoke {
		if rt.devices == nil {
			rt.devices = map[string]originDeviceEntry{}
		}
		if _, exists := rt.devices[deviceID]; !exists && len(rt.devices) >= deviceCacheLimit {
			for k, v := range rt.devices {
				age := now.Sub(v.checkedAt)
				if age < 0 || age >= deviceCacheTTL {
					delete(rt.devices, k)
				}
			}
			if len(rt.devices) >= deviceCacheLimit {
				var oldestKey string
				var oldestAt time.Time
				found := false
				for k, v := range rt.devices {
					if !found || v.checkedAt.Before(oldestAt) {
						oldestKey, oldestAt, found = k, v.checkedAt, true
					}
				}
				if found {
					delete(rt.devices, oldestKey)
				}
			}
		}
		rt.devices[deviceID] = originDeviceEntry{active: active, checkedAt: now}
	}
	rt.mu.Unlock()
	if racedRevoke && deps.IsDeviceRevoked(deviceID) {
		return false, nil
	}
	return active, nil
}

type originGrantResponse struct {
	URL       string `json:"url"`
	Origin    string `json:"origin"`
	ExpiresAt string `json:"expires_at"`
}

// Grant serves POST /api/v1/machines/{mid}/preview/grant {port, path?}: issues a short-lived one-time
// redemption URL on the port's isolated preview origin.
func (rt *originRuntime) Grant(deps OriginDeps, w http.ResponseWriter, r *http.Request, m OriginMachine) {
	if !rt.Enabled(deps) {
		apierr.WriteCode(w, http.StatusNotFound, "preview_origin_disabled", errors.New("preview origin is not configured on this hub"))
		return
	}
	p := deps.Principal(r)
	if !p.RoleFull {
		apierr.Write(w, http.StatusForbidden, errors.New("this device cannot open previews"))
		return
	}
	var body struct {
		Port int    `json:"port"`
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeBodyErr(w, err, errors.New("port is required"))
		return
	}
	if body.Port <= 0 || body.Port > 65535 {
		apierr.Write(w, http.StatusBadRequest, errors.New("bad port"))
		return
	}
	targetPath, err := CleanPath(body.Path)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if !m.PortAllowed(body.Port) {
		apierr.WriteCode(w, http.StatusForbidden, "port_not_allowed", fmt.Errorf("port %d is not an agent's and was not opened", body.Port))
		return
	}
	if m.PortStreams() == nil {
		apierr.Write(w, http.StatusServiceUnavailable, fmt.Errorf("%s: %w", m.Name(), apierr.ErrOffline))
		return
	}
	label, err := rt.Label(deps, m.ID, body.Port)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	origin := rt.OriginForLabel(deps, label)
	masterHash := ""
	if p.DeviceID == "" {
		masterHash = p.MasterHash
	}
	expiresAt := deps.Now().Add(codeTTL)
	code, err := rt.PutCode(deps, originCode{
		machineID:  m.ID,
		port:       body.Port,
		label:      label,
		deviceID:   p.DeviceID,
		masterHash: masterHash,
		path:       targetPath,
		ancestor:   rt.GrantAncestorOrigin(deps, r),
		expiresAt:  expiresAt,
	})
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	redeemURL := origin + AuthPath + "?" + url.Values{"code": {code}}.Encode()
	apierr.WriteJSON(w, originGrantResponse{
		URL:       redeemURL,
		Origin:    origin,
		ExpiresAt: expiresAt.UTC().Format(time.RFC3339),
	})
}

// Dispatcher intercepts all requests whose Host matches <preview.domain> or *.<preview.domain> before they can
// reach hub API, admin, sharing, or web routes. When preview.domain is not configured, it returns next untouched.
func (rt *originRuntime) Dispatcher(deps OriginDeps, next http.Handler) http.Handler {
	domain := rt.Domain(deps)
	if domain == "" {
		return next
	}
	previewHandler := deps.Recover(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt.ServeHost(deps, w, r, domain)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, matched := HostLabel(r.Host, domain); !matched {
			next.ServeHTTP(w, r)
			return
		}
		previewHandler.ServeHTTP(w, r)
	})
}

// ServeHost applies transport rules, hard-blocks /api, and routes auth versus proxy traffic.
func (rt *originRuntime) ServeHost(deps OriginDeps, w http.ResponseWriter, r *http.Request, domain string) {
	cfg := deps.Config()
	source := deps.SourceOf(r)
	// Enforce the hub's transport rules by socket peer address only (never trusting X-Forwarded-*).
	if cfg.PrivateNetworkOnly && source == SourcePublic {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", CSPFrameAncestors(rt.FrameAncestors(deps, "")))
		apierr.WriteCode(w, http.StatusForbidden, codePrivateNetworkOnly, errors.New("private network only"))
		return
	}
	if r.TLS == nil {
		if cfg.PlaintextLoopbackOnly && source != SourceLoopback {
			rt.WritePlainRefusal(deps, w, r)
			return
		}
		if !cfg.AllowPublicPlaintext && source == SourcePublic {
			rt.WritePlainRefusal(deps, w, r)
			return
		}
	}

	label, _ := HostLabel(r.Host, domain)
	if label == "" {
		rt.WriteNotFound(deps, w, "")
		return
	}

	// Hard-block /api and /api/* on preview hosts regardless of authentication or upstream routes.
	clean := path.Clean("/" + r.URL.Path)
	if clean == "/api" || strings.HasPrefix(clean, "/api/") || strings.HasPrefix(r.URL.Path, "/api/") {
		rt.WriteNotFound(deps, w, "")
		return
	}

	if r.URL.Path == AuthPath {
		rt.ServeAuth(deps, w, r, label)
		return
	}

	rt.ServeProxy(deps, w, r, label)
}

// WritePlainRefusal answers a plaintext request from a forbidden source with the TLS-required error.
func (rt *originRuntime) WritePlainRefusal(deps OriginDeps, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", CSPFrameAncestors(rt.FrameAncestors(deps, "")))
	apierr.WriteCode(w, http.StatusForbidden, "tls_required", errors.New("TLS is required"))
}

// WriteNotFound renders the preview-host 404 with framing policy.
func (rt *originRuntime) WriteNotFound(deps OriginDeps, w http.ResponseWriter, extraAncestor string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", CSPFrameAncestors(rt.FrameAncestors(deps, extraAncestor)))
	apierr.WriteCode(w, http.StatusNotFound, "not_found", errors.New("not found"))
}

// ServeAuth consumes the one-time code, validates the device and sets the self-contained session cookie.
func (rt *originRuntime) ServeAuth(deps OriginDeps, w http.ResponseWriter, r *http.Request, label string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet {
		w.Header().Set("Content-Security-Policy", CSPFrameAncestors(rt.FrameAncestors(deps, "")))
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	code := r.URL.Query().Get("code")
	entry, ok := rt.TakeCode(deps, code, label)
	if !ok {
		rt.WriteUnreachable(deps, w, r, http.StatusUnauthorized, "auth_failed", "")
		return
	}
	if entry.deviceID == "" && deps.SourceOf(r) == SourcePublic {
		rt.WriteUnreachable(deps, w, r, http.StatusForbidden, "auth_failed", entry.ancestor)
		return
	}
	valid, storeErr := rt.DeviceValid(deps, r.Context(), entry.deviceID, entry.masterHash)
	if storeErr != nil {
		rt.WriteUnreachable(deps, w, r, http.StatusServiceUnavailable, "offline", entry.ancestor)
		return
	}
	if !valid {
		rt.WriteUnreachable(deps, w, r, http.StatusUnauthorized, "auth_failed", entry.ancestor)
		return
	}
	m, found := deps.MachineByID(entry.machineID)
	if !found {
		rt.WriteUnreachable(deps, w, r, http.StatusServiceUnavailable, "offline", entry.ancestor)
		return
	}
	if !m.PortAllowed(entry.port) {
		rt.WriteUnreachable(deps, w, r, http.StatusForbidden, "port_not_allowed", entry.ancestor)
		return
	}
	now := deps.Now()
	sealed, err := rt.SealSessionToken(deps, originSession{
		V:          sessionVersion,
		DeviceID:   entry.deviceID,
		MasterHash: entry.masterHash,
		MachineID:  entry.machineID,
		Port:       entry.port,
		Label:      entry.label,
		Ancestor:   entry.ancestor,
		IssuedAt:   now.Unix(),
		ExpiresAt:  now.Add(sessionTTL).Unix(),
	})
	if err != nil {
		rt.WriteUnreachable(deps, w, r, http.StatusInternalServerError, "bad_gateway", entry.ancestor)
		return
	}
	w.Header().Set("Content-Security-Policy", CSPFrameAncestors(rt.FrameAncestors(deps, entry.ancestor)))
	SetSessionCookie(w, sealed, int(sessionTTL.Seconds()))
	w.Header().Set("Location", entry.path)
	w.WriteHeader(http.StatusFound)
}

// ServeProxy validates the session cookie and relays HTTP/WebSocket traffic to the machine's port stream.
func (rt *originRuntime) ServeProxy(deps OriginDeps, w http.ResponseWriter, r *http.Request, label string) {
	cookies := r.CookiesNamed(CookieName)
	if len(cookies) != 1 || cookies[0].Value == "" {
		rt.WriteUnreachable(deps, w, r, http.StatusUnauthorized, "auth_failed", "")
		return
	}
	sess, ok := rt.OpenSessionToken(deps, cookies[0].Value, label)
	if !ok {
		SetSessionCookie(w, "", -1)
		rt.WriteUnreachable(deps, w, r, http.StatusUnauthorized, "auth_failed", "")
		return
	}
	if sess.DeviceID == "" && deps.SourceOf(r) == SourcePublic {
		SetSessionCookie(w, "", -1)
		rt.WriteUnreachable(deps, w, r, http.StatusForbidden, "auth_failed", sess.Ancestor)
		return
	}
	valid, storeErr := rt.DeviceValid(deps, r.Context(), sess.DeviceID, sess.MasterHash)
	if storeErr != nil {
		rt.WriteUnreachable(deps, w, r, http.StatusServiceUnavailable, "offline", sess.Ancestor)
		return
	}
	if !valid {
		SetSessionCookie(w, "", -1)
		rt.WriteUnreachable(deps, w, r, http.StatusUnauthorized, "auth_failed", sess.Ancestor)
		return
	}
	m, found := deps.MachineByID(sess.MachineID)
	if !found {
		rt.WriteUnreachable(deps, w, r, http.StatusServiceUnavailable, "offline", sess.Ancestor)
		return
	}
	if !m.PortAllowed(sess.Port) {
		rt.WriteUnreachable(deps, w, r, http.StatusForbidden, "port_not_allowed", sess.Ancestor)
		return
	}

	wsUpgrade := IsWebSocketUpgrade(r)
	if wsUpgrade {
		if orig := r.Header.Get("Origin"); orig != "" && !rt.IsSameOrigin(deps, orig, label, r.Host) {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "cross-origin WebSocket rejected", http.StatusForbidden)
			return
		}
	}

	mux := m.PortStreams()
	if mux == nil {
		rt.WriteUnreachable(deps, w, r, http.StatusServiceUnavailable, "offline", sess.Ancestor)
		return
	}
	if mux.Len() >= deps.MaxStreams {
		rt.WriteUnreachable(deps, w, r, http.StatusTooManyRequests, "too_many_connections", sess.Ancestor)
		return
	}

	// Track under the owning device credential so revoking the device immediately cancels active HTTP
	// requests and open HMR WebSockets.
	r = WithRelayDevice(r, sess.DeviceID)
	r, untrack := deps.TrackRelayed(r)
	defer untrack()
	if r.Context().Err() != nil {
		rt.WriteUnreachable(deps, w, r, http.StatusUnauthorized, "auth_failed", sess.Ancestor)
		return
	}

	target := "localhost:" + strconv.Itoa(sess.Port)
	ancestors := rt.FrameAncestors(deps, sess.Ancestor)
	frameAncestorsHeader := CSPFrameAncestors(ancestors)

	tr := &http.Transport{
		Proxy:              nil,
		DisableCompression: true,
		DisableKeepAlives:  !wsUpgrade,
		ForceAttemptHTTP2:  false,
		DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			return rt.DialStream(deps, dialCtx, r.Context(), m, sess.Port)
		},
	}
	defer tr.CloseIdleConnections()

	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = target
			pr.Out.Host = target
			StripOutboundCredentials(pr.Out.Header)
			if wsUpgrade {
				pr.Out.Header.Set("Origin", "http://"+target)
			}
		},
		Transport:     tr,
		FlushInterval: -1,
		ModifyResponse: func(res *http.Response) error {
			ApplyResponseHeaders(res.Header, frameAncestorsHeader)
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			var de *originDialError
			if errors.As(err, &de) {
				status := http.StatusBadGateway
				switch de.code {
				case "offline":
					status = http.StatusServiceUnavailable
				case "timeout":
					status = http.StatusGatewayTimeout
				case "too_many_connections":
					status = http.StatusTooManyRequests
				case "port_gone":
					status = http.StatusBadGateway
				}
				rt.WriteUnreachable(deps, rw, req, status, de.code, sess.Ancestor)
				return
			}
			if errors.Is(err, context.DeadlineExceeded) {
				rt.WriteUnreachable(deps, rw, req, http.StatusGatewayTimeout, "timeout", sess.Ancestor)
				return
			}
			if errors.Is(err, context.Canceled) {
				if sess.DeviceID != "" && deps.IsDeviceRevoked(sess.DeviceID) {
					SetSessionCookie(rw, "", -1)
					rt.WriteUnreachable(deps, rw, req, http.StatusUnauthorized, "auth_failed", sess.Ancestor)
				}
				return
			}
			rt.WriteUnreachable(deps, rw, req, http.StatusBadGateway, "bad_gateway", sess.Ancestor)
		},
	}
	_ = http.NewResponseController(w).EnableFullDuplex()
	proxy.ServeHTTP(w, r)
}

// DialStream opens one stream on the machine's streams.Mux via port.dial and binds it to a net.Conn.
// When reqCtx ends (client disconnect or device revocation), the stream is closed and aborted immediately.
func (rt *originRuntime) DialStream(deps OriginDeps, dialCtx, reqCtx context.Context, m OriginMachine, port int) (net.Conn, error) {
	mux := m.PortStreams()
	if mux == nil {
		return nil, &originDialError{code: "offline", err: fmt.Errorf("%s: %w", m.Name(), apierr.ErrOffline)}
	}
	if mux.Len() >= deps.MaxStreams {
		return nil, &originDialError{code: "too_many_connections", err: errors.New("too many connections to this machine's ports")}
	}
	id := deps.StreamID()
	if err := mux.Open(id); err != nil {
		return nil, &originDialError{code: "offline", err: err}
	}
	timeout := deps.DialTimeout()
	if timeout <= 0 {
		timeout = defaultDialTimeout
	}
	dctx, cancel := context.WithTimeout(dialCtx, timeout)
	err := m.DialPortStream(dctx, mux, id, port)
	cancel()
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == "port_gone" {
			return nil, &originDialError{code: "port_gone", err: err}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &originDialError{code: "timeout", err: err}
		}
		if errors.Is(err, apierr.ErrOffline) {
			return nil, &originDialError{code: "offline", err: err}
		}
		return nil, &originDialError{code: "bad_gateway", err: err}
	}
	mine, theirs := net.Pipe()
	mux.Start(id, theirs)
	sc := &originStreamConn{Conn: mine, mux: mux, id: id}
	sc.setStop(context.AfterFunc(reqCtx, func() { _ = sc.Close() }))
	return sc, nil
}

// IsSameOrigin reports whether the WebSocket Origin equals this label's preview origin or the request Host.
func (rt *originRuntime) IsSameOrigin(deps OriginDeps, orig, label, reqHost string) bool {
	got := CanonicalOrigin(orig, false)
	if got == "" || !strings.HasPrefix(got, "https://") {
		return false
	}
	if want := rt.OriginForLabel(deps, label); want != "" && got == want {
		return true
	}
	if reqOrig := CanonicalOrigin("https://"+reqHost, false); reqOrig != "" && got == reqOrig {
		return true
	}
	return false
}

// WriteUnreachable renders either a small HTML fallback page (posting {persona_preview: "unreachable", code}
// to the allowed hub parent origins) for iframe/document navigations, or a minimal JSON error for subresources
// and non-GET requests.
func (rt *originRuntime) WriteUnreachable(deps OriginDeps, w http.ResponseWriter, r *http.Request, status int, code, extraAncestor string) {
	ancestors := rt.FrameAncestors(deps, extraAncestor)
	frameAncestors := CSPFrameAncestors(ancestors)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !WantsHTML(r) {
		w.Header().Set("Content-Security-Policy", frameAncestors)
		apierr.WriteCode(w, status, code, errors.New("preview unreachable: "+code))
		return
	}
	nonce := randomNonceHex(16)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", fmt.Sprintf("default-src 'none'; script-src 'nonce-%s'; style-src 'nonce-%s'; %s", nonce, nonce, frameAncestors))
	targetsJSON, _ := json.Marshal(ancestors)
	codeJSON, _ := json.Marshal(code)
	escapedCode := html.EscapeString(code)
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><title>Preview unavailable</title>`+
		`<style nonce="%s">body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;font-family:system-ui,-apple-system,sans-serif;background:#111;color:#eee}main{max-width:26rem;padding:1.5rem;text-align:center}p{opacity:.75;font-size:.9rem}</style>`+
		`</head><body><main><h1>Preview unavailable</h1><p>Error: <code>%s</code></p></main>`+
		`<script nonce="%s">(function(){if(window.parent&&window.parent!==window){var msg={persona_preview:"unreachable",code:%s};var targets=%s;for(var i=0;i<targets.length;i++){try{window.parent.postMessage(msg,targets[i]);}catch(e){}}}})();</script>`+
		`</body></html>`,
		nonce, escapedCode, nonce, string(codeJSON), string(targetsJSON))
}

// portOfListen extracts the port from a host:port listener address.
func portOfListen(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	return port
}

// randomNonceHex returns n random bytes as lowercase hex (32 chars for n=16).
func randomNonceHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
