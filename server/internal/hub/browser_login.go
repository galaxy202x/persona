package hub

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Browser sign-in (#6862, #10291; docs/protocol/protocol.md "Browser QR sign-in"): a browser on the sign-in page
// asks for a code, a signed-in full device scans it and allows it, the device then shows a two-digit number, and
// the browser must type that number before it gets its own web credential. A wrong number voids the request.
//
// The HTTP registration, parsing, validation, wire records and error mapping moved to hub/httpauth (H12, #34788);
// the root keeps the in-memory handshake map/locks, its own rate budgets and the owner auto-enroll collaboration.

type browserLoginState struct {
	mu    sync.Mutex
	flows map[string]*httpauth.BrowserFlow
	// Its own limits (#10291): opening the sign-in page, refreshing its code or polling it never counts against
	// password sign-in (passwordLimited), and a block here leaves password sign-in open.
	starts, global, misses authLimiter
}

// Protocol values, not measured capacity: a person refreshes a code a few times a minute at most, and a browser
// that polls its own code never misses.
var (
	browserStartLimits = SecurityConfig{AuthFailures: 20, AuthWindowSeconds: 60, AuthBlockSeconds: 60}  // starts per source
	browserStartGlobal = SecurityConfig{AuthFailures: 200, AuthWindowSeconds: 60, AuthBlockSeconds: 60} // starts, all sources
	browserPollMisses  = SecurityConfig{AuthFailures: 20, AuthWindowSeconds: 60, AuthBlockSeconds: 60}  // unknown id or wrong secret, per source
)

// browserLimited answers 429 for a source (or, for starts, everyone) over browser sign-in's own limits. A start is
// counted here; a poll or a confirm counts only when it misses.
func (h *Hub) browserLimited(w http.ResponseWriter, r *http.Request, start bool) bool {
	now, key, s := time.Now(), authSourceKey(r), &h.browserLogin
	type check struct {
		limiter *authLimiter
		key     string
		cfg     SecurityConfig
	}
	checks := []check{{&s.misses, key, browserPollMisses}}
	if start {
		checks = []check{{&s.starts, key, browserStartLimits}, {&s.global, "all", browserStartGlobal}}
	}
	for _, c := range checks {
		if d := c.limiter.retry(c.key, now, c.cfg); d > 0 {
			retryAfter(w, d)
			writeErrCode(w, http.StatusTooManyRequests, "rate_limited", i18n.Err("hub-password_login.rate_limited"))
			return true
		}
	}
	if start {
		s.starts.fail(key, now, browserStartLimits)
		s.global.fail("all", now, browserStartGlobal)
	}
	return false
}

func (h *Hub) browserMiss(r *http.Request) {
	h.browserLogin.misses.fail(authSourceKey(r), time.Now(), browserPollMisses)
}

// browserNetwork says in one word where a request came from, for the device asked to allow it: "internet", "lan", or
// "unknown" when the connection's address says nothing about the browser: a container's gateway, or a proxy on this
// machine or the LAN (any forwarding header on a request that isn't from the internet). Forwarding headers are never
// believed for the answer, only taken as a sign that something relayed the request.
func (h *Hub) browserNetwork(r *http.Request) string {
	if ip := remoteIP(r); ip.IsValid() && h.adminGateway(ip) {
		return "unknown"
	}
	if h.sourceOf(r) == sourcePublic {
		return "internet"
	}
	for _, k := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host", "X-Real-Ip", "Via"} {
		if r.Header.Get(k) != "" {
			return "unknown"
		}
	}
	return "lan"
}

type ownerAutoEnrollStore interface {
	AutoEnrollSingleOwnerBrowserDevice(ctx context.Context, issuer, newDeviceID, approverID string) (*db.OwnerBinding, error)
}

func (h *Hub) ownerAutoEnrollStore() ownerAutoEnrollStore {
	s, _ := h.store.(ownerAutoEnrollStore)
	return s
}

func (h *Hub) autoEnrollBrowserLogin(ctx context.Context, deviceID string, approver *db.DeviceToken) {
	if h.peerComponent().IsMember() || h.hubID() == "" || deviceID == "" || approver == nil || approver.ID == "" {
		return
	}
	store := h.ownerAutoEnrollStore()
	if store == nil {
		return
	}
	enrollCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	binding, err := store.AutoEnrollSingleOwnerBrowserDevice(enrollCtx, h.hubID(), deviceID, approver.ID)
	if err != nil {
		h.logf("browser sign-in auto-enroll skipped for %s: %v", deviceID, err)
		return
	}
	if binding != nil {
		h.logf("device token %s auto-enrolled to sole sharing owner via QR approval from device %s %q", deviceID, approver.ID, approver.Name)
	}
}

// browserLoginRoutes mounts the browser QR surface through hub/httpauth (H12, #34788).
func (h *Hub) browserLoginRoutes(mux *http.ServeMux) {
	h.registerBrowserLoginRoutes(mux, h.browserLoginHandler())
}

func (h *Hub) browserLoginHandler() http.Handler {
	return httpauth.NewBrowserLoginHandler(h.browserDeps())
}

func (h *Hub) registerBrowserLoginRoutes(mux *http.ServeMux, handler http.Handler) {
	httpauth.RegisterBrowserPrefix(mux, h.browserDeps(), handler)
}

// browserDeps binds the httpauth browser routes to this Hub's handshake map, limiters, auth chain and
// credential side effects.
func (h *Hub) browserDeps() httpauth.BrowserDeps {
	return httpauth.BrowserDeps{
		Store: func() httpauth.BrowserStore {
			if h.store == nil {
				return nil
			}
			return h.store
		},
		Limited: h.browserLimited,
		Lock:    func() { h.browserLogin.mu.Lock() },
		Unlock:  func() { h.browserLogin.mu.Unlock() },
		// Called with the handshake mutex held; initialize the map once, as the old start handler did.
		Flows: func() map[string]*httpauth.BrowserFlow {
			if h.browserLogin.flows == nil {
				h.browserLogin.flows = map[string]*httpauth.BrowserFlow{}
			}
			return h.browserLogin.flows
		},
		Miss: h.browserMiss,

		RandomToken: randomToken,
		RandomHex:   randomHex,
		HashToken:   hashToken,

		HubID: h.hubID,
		Logf:  h.logf,

		Forwarded: func(r *http.Request) bool {
			_, forwarded := forwardedOf(r)
			return forwarded
		},
		SourceIP:     func(r *http.Request) string { return remoteIP(r).String() },
		MaskedSource: maskedSource,
		Network:      h.browserNetwork,
		NewQR: func(link string) (httpauth.QRImage, error) {
			qr, err := newQRImage(link)
			if err != nil {
				return httpauth.QRImage{}, err
			}
			return httpauth.QRImage{Size: qr.Size, Rows: qr.Rows}, nil
		},
		Approver: func(r *http.Request) httpauth.BrowserApprover {
			who := principalOf(r.Context())
			return httpauth.BrowserApprover{ID: who.ID, Name: who.Name, Allowed: mayTrust(who)}
		},
		Auth: h.auth,

		AutoEnroll:    h.autoEnrollBrowserLogin,
		ReplaceToken:  h.replaceDeviceToken,
		NotifyPairing: h.notifyPairing,

		IsWrite:       isWriteRequest,
		DRQuarantined: h.drQuarantined,
		DRErrorCode:   func() string { return h.admin.dr.ErrorCode() },
		QuiesceBegin:  func() bool { return h.quiesce.begin() },
		QuiesceEnd:    func() { h.quiesce.end() },

		MemberForward: func(next http.Handler) http.Handler { return h.memberForward(next) },
		Gate:          h.gate,
	}
}
