package httpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// readOnlyCredentialRole is the persisted role/kind wire value for temporary read-only verification credentials.
const readOnlyCredentialRole = "readonly"

// readOnlyAdminAuthKey marks a request that passed the signed-in admin-session path for the read-only management
// surface. The root auth middleware sets it via WithReadOnlyAdminAuth; the issuance gate reads it here so the key
// stays owned by the package that owns the routes.
type readOnlyAdminAuthKey struct{}

// WithReadOnlyAdminAuth returns r carrying the verified admin-session marker.
func WithReadOnlyAdminAuth(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), readOnlyAdminAuthKey{}, true))
}

// ReadOnlyAdminAuth reports whether the request was authenticated through a signed-in admin session.
func ReadOnlyAdminAuth(r *http.Request) bool {
	ok, _ := r.Context().Value(readOnlyAdminAuthKey{}).(bool)
	return ok
}

// ReadOnlySessionCreateRequest is POST /api/v1/auth/readonly-sessions's body.
type ReadOnlySessionCreateRequest = readOnlySessionCreateRequest

type readOnlySessionCreateRequest struct {
	Label      string   `json:"label"`
	TTL        string   `json:"ttl"`
	TTLSeconds *int     `json:"ttl_seconds"`
	Scopes     []string `json:"scopes"`
}

// ReadOnlySessionView is one read-only session in the list response.
type ReadOnlySessionView = readOnlySessionView

type readOnlySessionView struct {
	ID        string     `json:"id"`
	Label     string     `json:"label"`
	Role      string     `json:"role"`
	Kind      string     `json:"kind"`
	Scopes    []string   `json:"scopes"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	LastSeen  *time.Time `json:"last_seen,omitempty"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	Active    bool       `json:"active"`
}

// ReadOnlySessionCreated is the create response.
type ReadOnlySessionCreated = readOnlySessionCreated

type readOnlySessionCreated struct {
	ID        string    `json:"id"`
	Token     string    `json:"token"`
	Label     string    `json:"label"`
	Role      string    `json:"role"`
	Kind      string    `json:"kind"`
	Scopes    []string  `json:"scopes"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ReadOnlySessionListResponse is the list envelope.
type ReadOnlySessionListResponse = readOnlySessionListResponse

type readOnlySessionListResponse struct {
	Sessions []readOnlySessionView `json:"sessions"`
	Active   int                   `json:"active"`
	Limit    int                   `json:"limit"`
}

// ReadOnlySessionRevokeResponse is the revoke-all/one response.
type ReadOnlySessionRevokeResponse = readOnlySessionRevokeResponse

type readOnlySessionRevokeResponse struct {
	OK      bool   `json:"ok"`
	ID      string `json:"id,omitempty"`
	Revoked int    `json:"revoked"`
}

// ReadOnlyErrorResponse is the stable error body for the read-only management surface.
type ReadOnlyErrorResponse = readOnlyErrorResponse

type readOnlyErrorResponse struct {
	Error string `json:"error"`
	Code  string `json:"code"`
	Scope string `json:"scope,omitempty"`
}

// WriteReadOnlyError writes the read-only surface's JSON error envelope.
func WriteReadOnlyError(w http.ResponseWriter, status int, code, message, scope string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(readOnlyErrorResponse{Error: message, Code: code, Scope: scope})
}

// ReadOnlyDeps binds the read-only session management routes to the Hub.
type ReadOnlyDeps = readOnlyDeps

type readOnlyDeps struct {
	// MasterLoopback reports the master token over loopback (the second allowed caller besides an admin session).
	MasterLoopback func(r *http.Request) bool
	// SessionsAllowed reports security.allow_readonly_sessions.
	SessionsAllowed func() bool
	// Store returns the device-token store per request so a store swapped after route registration is observed.
	Store func() TokenStore
	// Mu is the Hub's readonlyMu: it serializes active-cap checks with revocation and must be the shared lock.
	Mu sync.Locker
	// RandomHex / HashToken generate and hash the new credential.
	RandomHex func(n int) string
	HashToken func(string) string

	Logf func(format string, args ...any)
	// Revoked forgets a credential's caches and closes its connections.
	Revoked func(id string)
	// DisconnectClients closes live read-only WebSockets and drops their relayed calls after revoke-all.
	DisconnectClients func()
	// SendRevocations broadcasts reachability changes after revocation.
	SendRevocations func()
}

type readOnlySessionHandlers struct {
	d readOnlyDeps
}

// RegisterReadOnlySessionRoutes mounts the read-only verification session management surface.
func RegisterReadOnlySessionRoutes(api *http.ServeMux, d ReadOnlyDeps) {
	r := &readOnlySessionHandlers{d: d}
	api.HandleFunc("POST /api/v1/auth/readonly-sessions", r.create)
	api.HandleFunc("GET /api/v1/auth/readonly-sessions", r.list)
	api.HandleFunc("DELETE /api/v1/auth/readonly-sessions", r.revokeAll)
	api.HandleFunc("DELETE /api/v1/auth/readonly-sessions/{id}", r.revokeOne)
}

// callerAllowed enforces the issuance/management gate: only the master token over loopback or a verified signed-in
// admin session may manage read-only verification sessions.
func (r *readOnlySessionHandlers) callerAllowed(w http.ResponseWriter, req *http.Request) bool {
	if ReadOnlyAdminAuth(req) {
		return true
	}
	if r.d.MasterLoopback(req) {
		return true
	}
	WriteReadOnlyError(w, http.StatusForbidden, "readonly_admin_required",
		"read-only sessions require the master token over loopback or a signed-in admin session", "")
	return false
}

func (r *readOnlySessionHandlers) create(w http.ResponseWriter, req *http.Request) {
	if !r.callerAllowed(w, req) {
		return
	}
	if !r.d.SessionsAllowed() {
		WriteReadOnlyError(w, http.StatusForbidden, "readonly_sessions_disabled", "read-only sessions are disabled", "")
		return
	}
	store := r.d.Store()
	if store == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	b, readErr := io.ReadAll(http.MaxBytesReader(w, req.Body, 4<<10))
	if readErr != nil {
		writeBodyErr(w, readErr, readErr)
		return
	}
	var reqBody readOnlySessionCreateRequest
	if len(bytes.TrimSpace(b)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&reqBody); err != nil {
			WriteReadOnlyError(w, http.StatusBadRequest, "bad_request", "invalid request body: "+err.Error(), "")
			return
		}
		var trailing json.RawMessage
		if err := dec.Decode(&trailing); err != io.EOF {
			WriteReadOnlyError(w, http.StatusBadRequest, "bad_request", "invalid trailing request body", "")
			return
		}
	}
	label := strings.TrimSpace(reqBody.Label)
	if label == "" {
		label = ReadOnlyDefaultName
	}
	if !ValidReadOnlyLabel(label) {
		WriteReadOnlyError(w, http.StatusBadRequest, "invalid_label", "label must be at most 80 characters without control line breaks", "")
		return
	}
	ttl, err := ParseReadOnlyTTL(reqBody.TTL, reqBody.TTLSeconds)
	if err != nil {
		WriteReadOnlyError(w, http.StatusBadRequest, "invalid_ttl", err.Error(), "")
		return
	}
	scopes := slices.Clone(reqBody.Scopes)
	if scopes == nil {
		scopes = []string{}
	}
	if !ValidReadOnlyScopes(scopes) {
		WriteReadOnlyError(w, http.StatusBadRequest, "invalid_readonly_scopes", "scopes may contain only distinct values from [health, usage]", "")
		return
	}

	r.d.Mu.Lock()
	defer r.d.Mu.Unlock()

	list, err := store.DeviceTokens(req.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	now := time.Now().UTC()
	active := 0
	for _, t := range list {
		if t.Role == readOnlyCredentialRole && t.RevokedAt == nil && t.ExpiresAt != nil && now.Before(*t.ExpiresAt) {
			active++
		}
	}
	if active >= ReadOnlyMaxActive {
		WriteReadOnlyError(w, http.StatusTooManyRequests, "readonly_session_limit", "maximum active read-only sessions reached", "")
		return
	}

	tok := "jd_" + r.d.RandomHex(24)
	expiresAt := now.Add(ttl)
	dt := db.DeviceToken{
		ID:        "dev_" + r.d.RandomHex(6),
		Name:      label,
		Kind:      readOnlyCredentialRole,
		Role:      readOnlyCredentialRole,
		Scopes:    scopes,
		CreatedAt: now,
		ExpiresAt: &expiresAt,
	}
	if err := store.CreateDeviceToken(req.Context(), dt, r.d.HashToken(tok)); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	r.d.Logf("read-only session %s created for %q (expires %s, scopes=%v)", dt.ID, label, expiresAt.Format(time.RFC3339), scopes)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, readOnlySessionCreated{
		ID:        dt.ID,
		Token:     tok,
		Label:     label,
		Role:      readOnlyCredentialRole,
		Kind:      readOnlyCredentialRole,
		Scopes:    scopes,
		CreatedAt: now,
		ExpiresAt: expiresAt,
	})
}

func (r *readOnlySessionHandlers) list(w http.ResponseWriter, req *http.Request) {
	if !r.callerAllowed(w, req) {
		return
	}
	resp := readOnlySessionListResponse{
		Sessions: []readOnlySessionView{},
		Limit:    ReadOnlyMaxActive,
	}
	if store := r.d.Store(); store != nil {
		list, err := store.DeviceTokens(req.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		now := time.Now().UTC()
		for _, t := range list {
			if t.Role != readOnlyCredentialRole {
				continue
			}
			scopes := slices.Clone(t.Scopes)
			if scopes == nil {
				scopes = []string{}
			}
			active := t.RevokedAt == nil && t.ExpiresAt != nil && now.Before(*t.ExpiresAt)
			if active {
				resp.Active++
			}
			resp.Sessions = append(resp.Sessions, readOnlySessionView{
				ID:        t.ID,
				Label:     t.Name,
				Role:      t.Role,
				Kind:      t.Kind,
				Scopes:    scopes,
				CreatedAt: t.CreatedAt,
				ExpiresAt: t.ExpiresAt,
				LastSeen:  t.LastSeen,
				RevokedAt: t.RevokedAt,
				Active:    active,
			})
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, resp)
}

func (r *readOnlySessionHandlers) revokeAll(w http.ResponseWriter, req *http.Request) {
	if !r.callerAllowed(w, req) {
		return
	}
	store := r.d.Store()
	if store == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	r.d.Mu.Lock()
	defer r.d.Mu.Unlock()

	list, err := store.DeviceTokens(req.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	revoked := 0
	for _, t := range list {
		if t.Role != readOnlyCredentialRole || t.RevokedAt != nil {
			continue
		}
		ok, err := store.RevokeDeviceToken(req.Context(), t.ID)
		if err != nil {
			if revoked > 0 {
				r.d.DisconnectClients()
				r.d.SendRevocations()
				r.d.Logf("revoked %d read-only sessions before error: %v", revoked, err)
			}
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		if ok {
			r.d.Revoked(t.ID)
			revoked++
		}
	}
	r.d.DisconnectClients()
	if revoked > 0 {
		r.d.SendRevocations()
	}
	r.d.Logf("revoked %d read-only sessions", revoked)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, readOnlySessionRevokeResponse{OK: true, Revoked: revoked})
}

func (r *readOnlySessionHandlers) revokeOne(w http.ResponseWriter, req *http.Request) {
	if !r.callerAllowed(w, req) {
		return
	}
	store := r.d.Store()
	if store == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	id := req.PathValue("id")
	r.d.Mu.Lock()
	defer r.d.Mu.Unlock()
	list, err := store.DeviceTokens(req.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	idx := slices.IndexFunc(list, func(t db.DeviceToken) bool { return t.ID == id })
	if idx < 0 || list[idx].Role != readOnlyCredentialRole {
		WriteReadOnlyError(w, http.StatusNotFound, "not_found", "no such read-only session", "")
		return
	}
	ok, err := store.RevokeDeviceToken(req.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		WriteReadOnlyError(w, http.StatusNotFound, "not_found", "no such read-only session", "")
		return
	}
	r.d.Revoked(id)
	r.d.SendRevocations()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, readOnlySessionRevokeResponse{OK: true, ID: id, Revoked: 1})
}
