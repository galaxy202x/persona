package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/proto"
)

// Credential roles are the persisted device-token role wire values (docs/protocol/protocol.md "Authentication").
// They mirror the hub root's role* constants; the route package compares the principal it receives against these
// stable protocol literals rather than reaching into the root package (which would be an import cycle).
const (
	tokenRoleFull     = "full"
	tokenRoleScoped   = "scoped"
	tokenRoleAnswer   = "answer"
	tokenRoleReadOnly = "readonly"
	tokenRoleLink     = "link"
	tokenRoleLinkPair = "link_pair"
)

// urlSignMaxBatch and urlSignMaxBody bound one POST /api/v1/auth/url-sign request; they moved with the handler.
const (
	urlSignMaxBatch = 64
	urlSignMaxBody  = 64 << 10
)

// Principal is the slice of the hub root's principal the token routes need. The alias keeps the concrete record
// unexported, matching the other hub route packages' ratchet shape.
type Principal = principal

type principal struct {
	ID           string
	Role         string
	PairHash     string
	PairRedeemed bool
	Machine      string
}

// PhonePrimaryView is the "phone" object of GET /api/v1/auth/tokens and PUT /api/v1/phone/primary. It moved with
// the token list wire record; the root keeps a same-named alias for its phone routes and white-box tests.
type PhonePrimaryView = phonePrimaryView

type phonePrimaryView struct {
	// Primary is the chosen device's credential; "" is Automatic, also when the chosen credential was revoked.
	Primary string `json:"primary"`
	// Candidates are the active credentials whose device offers phone tools: the ones that can be chosen.
	Candidates []string `json:"candidates"`
}

// TokenStore is the persistence slice the token routes use. The root's larger Store satisfies it. The exported
// alias lets the root adapter name the port while the concrete interface stays unexported.
type TokenStore = tokenStore

type tokenStore interface {
	CreateDeviceToken(ctx context.Context, t db.DeviceToken, hash string) error
	RedeemPairToken(ctx context.Context, pairHash string, device db.DeviceToken, tokenHash string) (bool, error)
	DeviceTokens(ctx context.Context) ([]db.DeviceToken, error)
	RevokeDeviceToken(ctx context.Context, id string) (bool, error)
}

// TokenDeps binds the /api/v1/auth/tokens* and /api/v1/auth/url-sign routes to the Hub's state and lifecycle.
// Registration, request validation, typed wire records and error mapping live here; every method is a narrow
// state, permission or HTTP-framing collaboration the root supplies.
type TokenDeps = tokenDeps

type tokenDeps struct {
	// Principal reads the authenticated principal from the request context (the root default is full for direct
	// handler calls in white-box tests).
	Principal func(r *http.Request) Principal
	// HashToken hashes a raw credential for the store.
	HashToken func(string) string
	// RandomHex produces a random hex suffix for a token or credential id.
	RandomHex func(n int) string
	// Store returns the device-token store per request so a store swapped after route registration is observed,
	// exactly as the root handlers read h.store. Nil means no database (the handlers answer 503 where the old code did).
	Store func() TokenStore

	// ValidScopes reports whether requested Agent scopes are a nonempty distinct allowlist.
	ValidScopes func([]string) bool
	// ScopedDenied writes the stable permission_denied body for a scoped-token violation.
	ScopedDenied func(w http.ResponseWriter, scope string)

	// MachineRevoked reports whether a link machine is revoked.
	MachineRevoked func(machine string) bool
	// LinkEntry returns a link-kind machine's display name when it is known and of kind link.
	LinkEntry func(machine string) (name string, knownLink bool)
	// DefaultName builds the localized fallback device name for a blank/over-long name. The Chinese literals stay
	// in the root adapter so the existing hard-coded-text baseline keeps its per-file count.
	DefaultName func(kind, machine string) string

	// AuthFailure records a refused credential and returns the failure count and whether the response was written.
	AuthFailure func(w http.ResponseWriter, r *http.Request, extension, presented bool) (failures int, refused bool)
	// SecurityError writes the security/rate-limit error envelope.
	SecurityError func(w http.ResponseWriter, r *http.Request, status int, code string, failures int)

	// ReplaceToken retires a same-kind prior credential named by "replaces".
	ReplaceToken func(ctx context.Context, newID, kind, old string) string
	// RevokeOtherLink retires earlier link credentials bound to the same machine.
	RevokeOtherLink func(ctx context.Context, machine, keepID string)
	// MachineAudit records a link redeem in the machine audit trail.
	MachineAudit func(ctx context.Context, id, action, actor string, detail json.RawMessage)
	// NameAfterSystem adopts a computer's system name when no name was given.
	NameAfterSystem func(ctx context.Context, machine, systemName string)
	// MachinePending reports whether a link machine still awaits confirmation.
	MachinePending func(machine string) bool
	// NotifyJoining / NotifyPairing push the pairing/join notifications.
	NotifyJoining func(machine string)
	NotifyPairing func(name, id string)

	// RecoverySelfList reports the protocol-rejected device recovery list mode (only the caller's own id).
	RecoverySelfList func(r *http.Request) bool
	// PushRoutes returns per-credential push routes.
	PushRoutes func() map[string]push.Route
	// PhonePrimary builds the phone-primary projection for the token list.
	PhonePrimary func(tokens []db.DeviceToken) PhonePrimaryView
	// Online returns sorted active credential ids.
	Online func() []string

	// Revoked forgets a credential's caches and closes its connections.
	Revoked func(id string)
	// SendRevocations broadcasts reachability/credential changes after a revocation.
	SendRevocations func()

	// SignedURL reports whether the request arrived through a verified signed URL.
	SignedURL func(r *http.Request) bool
	// SignURL mints one signed URL for the caller principal.
	SignURL func(ctx context.Context, raw string, now time.Time) (signed string, expires time.Time, err error)
	// ForbiddenSignErr is the root sentinel SignURL returns when the principal may not sign a target.
	ForbiddenSignErr error

	Logf func(format string, args ...any)
}

type tokenRoutes struct {
	d tokenDeps
}

// TokenCreated is the POST /api/v1/auth/tokens response. Fields are declared in alphabetical JSON-key order so the
// typed record encodes byte-identically to the former map (encoding/json sorts map keys).
type TokenCreated = tokenCreated

type tokenCreated struct {
	ID       string   `json:"id"`
	Machine  string   `json:"machine"`
	Name     string   `json:"name"`
	Replaced string   `json:"replaced,omitempty"`
	Role     string   `json:"role"`
	Scopes   []string `json:"scopes,omitempty"`
	Token    string   `json:"token"`
}

// TokenList is the GET /api/v1/auth/tokens envelope, preserving the old field order.
type TokenList = tokenList

type tokenList struct {
	Tokens  []db.DeviceToken      `json:"tokens"`
	Current string                `json:"current"`
	Push    map[string]push.Route `json:"push"`
	Phone   phonePrimaryView      `json:"phone"`
	Online  []string              `json:"online"`
}

type currentTokenResponse struct {
	Current string `json:"current"`
}

type okResponse struct {
	OK bool `json:"ok"`
}

// URLSignRequest is POST /api/v1/auth/url-sign's body.
type URLSignRequest = urlSignRequest

type urlSignRequest struct {
	URLs []string `json:"urls"`
}

// URLSignResponse is POST /api/v1/auth/url-sign's response.
type URLSignResponse = urlSignResponse

type urlSignResponse struct {
	URLs      []string  `json:"urls"`
	ExpiresAt time.Time `json:"expires_at"`
}

// RegisterTokenRoutes mounts the device-token and URL-sign endpoints on the protected app API mux.
func RegisterTokenRoutes(api *http.ServeMux, d TokenDeps) {
	t := &tokenRoutes{d: d}
	api.HandleFunc("POST /api/v1/auth/url-sign", t.handleURLSign)
	api.HandleFunc("POST /api/v1/auth/tokens", t.createToken)
	api.HandleFunc("GET /api/v1/auth/tokens", t.listTokens)
	api.HandleFunc("DELETE /api/v1/auth/tokens/{id}", t.deleteToken)
}

// decodeJSONBody decodes at most limit bytes; it mirrors the root body helper so MaxBytesError mapping is identical.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v)
}

// writeBodyErr answers an undecodable body: 413 too_large over the limit, else 400 with the caller's message.
func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeErrCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	writeErr(w, http.StatusBadRequest, bad)
}

func (t *tokenRoutes) createToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string          `json:"name"`
		Kind     string          `json:"kind"`
		Machine  string          `json:"machine"`
		Replaces string          `json:"replaces"`
		Scopes   json.RawMessage `json:"scopes"`
		Machines json.RawMessage `json:"machines"`
		// SystemName: what a computer's system calls it (link: persona-link pair), its name when it has none yet.
		SystemName string `json:"system_name"`
	}
	if err := decodeJSONBody(w, r, &req, 4<<10); err != nil {
		writeBodyErr(w, err, err)
		return
	}
	p := t.d.Principal(r)
	if p.Role != tokenRoleFull && p.Role != tokenRoleLinkPair {
		writeErr(w, http.StatusForbidden, errors.New("this device may not add devices"))
		return
	}
	store := t.d.Store()
	if store == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	if req.Machines != nil {
		writeErrCode(w, http.StatusBadRequest, "unsupported_machine_restriction", errors.New("device token machine restrictions are not supported"))
		return
	}
	var scopes []string
	if req.Scopes != nil {
		if p.Role != tokenRoleFull || p.ID != "" || p.PairHash != "" {
			t.d.ScopedDenied(w, "")
			return
		}
		if req.Kind != "" && req.Kind != "other" || req.Machine != "" || req.Replaces != "" {
			writeErrCode(w, http.StatusBadRequest, "invalid_scoped_device", errors.New("scoped device tokens require kind other"))
			return
		}
		if json.Unmarshal(req.Scopes, &scopes) != nil || !t.d.ValidScopes(scopes) {
			writeErrCode(w, http.StatusBadRequest, "invalid_device_scopes", errors.New("provide a nonempty list of distinct Agent scopes"))
			return
		}
	}
	kind, role, machine := req.Kind, tokenRoleFull, ""
	if p.Role == tokenRoleLinkPair { // made for one machine's persona-link: that credential, and no other
		if req.Machine != "" && req.Machine != p.Machine {
			writeErr(w, http.StatusForbidden, fmt.Errorf("this pairing code is for machine %q", p.Machine))
			return
		}
		kind, req.Machine = "link", p.Machine
	}
	switch kind {
	case "link":
		machine, role = req.Machine, tokenRoleLink
		if t.d.MachineRevoked(machine) {
			writeErrCode(w, http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
			return
		}
		if _, ok := t.d.LinkEntry(machine); !ok { // hub.json's, or one its manager keeps (devices_relay.go)
			writeErr(w, http.StatusBadRequest, fmt.Errorf("no machine %q of kind link", machine))
			return
		}
	case "watch":
		role = tokenRoleAnswer
	case "phone", "web":
	default:
		kind = "other"
	}
	if len(scopes) > 0 {
		role = tokenRoleScoped
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len([]rune(name)) > 80 {
		name = t.d.DefaultName(kind, machine)
	}
	tok := "jd_" + t.d.RandomHex(24)
	dt := db.DeviceToken{ID: "dev_" + t.d.RandomHex(6), Name: name, Kind: kind, Role: role, MachineID: machine, Scopes: scopes}
	var err error
	if p.PairHash != "" {
		ok := !p.PairRedeemed // a code traded already fails as the transaction would, without running it
		if ok {
			ok, err = store.RedeemPairToken(r.Context(), p.PairHash, dt, t.d.HashToken(tok))
		}
		if err == nil && !ok {
			// A failed trade is a failed credential, refused and counted as the auth middleware does (http.go
			// authFailure): a blocked source gets 429. A member that forwarded the request already counts the 401
			// against the source (peer_http.go memberForward).
			failures, refused := t.d.AuthFailure(w, r, false, true)
			if refused {
				return
			}
			t.d.SecurityError(w, r, http.StatusUnauthorized, "", failures)
			return
		}
	} else {
		err = store.CreateDeviceToken(r.Context(), dt, t.d.HashToken(tok))
	}
	if errors.Is(err, db.ErrMachineRevoked) {
		writeErrCode(w, http.StatusForbidden, "machine_revoked", err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	t.d.Logf("device token %s for %q (%s, %s)", dt.ID, name, kind, role)
	replaced := t.d.ReplaceToken(r.Context(), dt.ID, kind, req.Replaces)
	if kind == "link" {
		t.d.RevokeOtherLink(r.Context(), machine, dt.ID)
		t.d.MachineAudit(r.Context(), machine, "redeem", dt.ID, nil)
		t.d.NameAfterSystem(r.Context(), machine, req.SystemName)
	}
	if kind == "link" && t.d.MachinePending(machine) {
		t.d.NotifyJoining(machine) // the one to confirm (machines_add.go)
	} else {
		t.d.NotifyPairing(name, dt.ID) // also when it replaced one: a credential was still made
	}
	writeJSON(w, tokenCreated{
		ID:       dt.ID,
		Token:    tok,
		Role:     role,
		Name:     name,
		Machine:  machine,
		Scopes:   scopes,
		Replaced: replaced,
	})
}

func (t *tokenRoutes) listTokens(w http.ResponseWriter, r *http.Request) {
	// A protocol-rejected device may only learn its own credential id so it can sign out.
	// Returning the full list here would expose every device on the account during recovery.
	if t.d.RecoverySelfList(r) {
		writeJSON(w, currentTokenResponse{Current: t.d.Principal(r).ID})
		return
	}
	list := []db.DeviceToken{}
	if store := t.d.Store(); store != nil {
		var err error
		if list, err = store.DeviceTokens(r.Context()); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
	}
	// push: per token, the way pushes reach the device it registered (Settings › Devices, #5998); phone: the primary
	// device for phone calls and the devices that can be it (phone_primary.go); online: credentials with a live
	// WebSocket or Persona Link right now (#15634).
	writeJSON(w, tokenList{
		Tokens:  list,
		Current: t.d.Principal(r).ID,
		Push:    t.d.PushRoutes(),
		Phone:   t.d.PhonePrimary(list),
		Online:  t.d.Online(),
	})
}

func (t *tokenRoutes) deleteToken(w http.ResponseWriter, r *http.Request) {
	store := t.d.Store()
	if store == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	id := r.PathValue("id")
	ok, err := store.RevokeDeviceToken(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("no such device"))
		return
	}
	t.d.Revoked(id)
	t.d.SendRevocations()
	writeJSON(w, okResponse{OK: true})
}

func (t *tokenRoutes) handleURLSign(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if t.d.SignedURL(r) {
		writeErrCode(w, http.StatusForbidden, "signed_url_cannot_resign", errors.New("a signed URL cannot mint new signed URLs"))
		return
	}
	p := t.d.Principal(r)
	if p.PairHash != "" || (p.Role != tokenRoleFull && p.Role != tokenRoleReadOnly && p.Role != tokenRoleScoped && p.Role != tokenRoleAnswer) {
		writeErrCode(w, http.StatusForbidden, "forbidden", t.d.ForbiddenSignErr)
		return
	}
	var req urlSignRequest
	if err := decodeJSONBody(w, r, &req, urlSignMaxBody); err != nil {
		writeBodyErr(w, err, err)
		return
	}
	if len(req.URLs) == 0 || len(req.URLs) > urlSignMaxBatch {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("urls must contain between 1 and 64 entries"))
		return
	}
	now := time.Now().UTC()
	out := make([]string, len(req.URLs))
	var minExp time.Time
	for i, raw := range req.URLs {
		signed, exp, err := t.d.SignURL(r.Context(), raw, now)
		if err != nil {
			if errors.Is(err, t.d.ForbiddenSignErr) {
				writeErrCode(w, http.StatusForbidden, "forbidden", err)
			} else {
				writeErrCode(w, http.StatusBadRequest, "bad_request", err)
			}
			return
		}
		out[i] = signed
		if minExp.IsZero() || exp.Before(minExp) {
			minExp = exp
		}
	}
	writeJSON(w, urlSignResponse{
		URLs:      out,
		ExpiresAt: minExp.UTC().Truncate(time.Second),
	})
}
