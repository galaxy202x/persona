package httpauth

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Error text is part of the invalid_ttl API response; keep the exact messages the root emitted.
var (
	errReadOnlyTTLConflict = errors.New("specify either ttl or ttl_seconds, not both")
	errReadOnlyTTLDuration = errors.New("ttl must be a valid Go duration (e.g. 30m)")
	errReadOnlyTTLBound    = errors.New("ttl must be positive and at most 4h")
)

// Pure admission rules for opt-in read-only verification sessions. The stateful books, HTTP
// handlers and WebSocket framing stay in the hub root; these predicates are the single source
// for the TTL/scope/label/route/command boundaries the handlers and ingress enforce (#34788
// Phase 2a). They take only values, so their table tests need no hub or database fixture.

const (
	// ReadOnlyDefaultTTL is the lifetime a read-only session gets when the request omits ttl.
	ReadOnlyDefaultTTL = 30 * time.Minute
	// ReadOnlyMaxTTL is the longest lifetime the issuance endpoint accepts.
	ReadOnlyMaxTTL = 4 * time.Hour
	// ReadOnlyMaxActive bounds live read-only credentials, not measured concurrency.
	ReadOnlyMaxActive = 8
	// ReadOnlyDefaultName labels a session whose request omits a label.
	ReadOnlyDefaultName = "Read-only verification"
)

// ReadOnlySessionRoute reports whether path is the read-only-session management surface
// (/api/v1/auth/readonly-sessions or a sub-resource).
func ReadOnlySessionRoute(path string) bool {
	return path == "/api/v1/auth/readonly-sessions" || strings.HasPrefix(path, "/api/v1/auth/readonly-sessions/")
}

// ValidReadOnlyScopes reports whether every scope is one of the closed health/usage set and no
// scope repeats. Order is irrelevant; an empty list is valid (an unscoped session).
func ValidReadOnlyScopes(scopes []string) bool {
	for i, s := range scopes {
		if (s != ReadOnlyScopeHealth && s != ReadOnlyScopeUsage) || slices.Contains(scopes[:i], s) {
			return false
		}
	}
	return true
}

// ParseReadOnlyTTL resolves the requested lifetime. ttl is a Go duration string; ttlSeconds is
// the numeric alternative. Specifying both is rejected, as are non-positive or over-long
// lifetimes. The error text is part of the API contract (the handler maps it to invalid_ttl).
func ParseReadOnlyTTL(ttl string, ttlSeconds *int) (time.Duration, error) {
	ttlStr := strings.TrimSpace(ttl)
	if ttlStr != "" && ttlSeconds != nil {
		return 0, errReadOnlyTTLConflict
	}
	parsed := ReadOnlyDefaultTTL
	switch {
	case ttlStr != "":
		d, err := time.ParseDuration(ttlStr)
		if err != nil {
			return 0, errReadOnlyTTLDuration
		}
		parsed = d
	case ttlSeconds != nil:
		parsed = time.Duration(*ttlSeconds) * time.Second
	}
	if parsed <= 0 || parsed > ReadOnlyMaxTTL {
		return 0, errReadOnlyTTLBound
	}
	return parsed, nil
}

// ValidReadOnlyLabel reports whether a (already trimmed) label fits the stored/JSON boundary:
// at most 80 runes and no control line breaks or NUL. The empty label is valid because the
// handler substitutes ReadOnlyDefaultName before validating.
func ValidReadOnlyLabel(label string) bool {
	return utf8.RuneCountInString(label) <= 80 && !strings.ContainsAny(label, "\n\r\x00")
}

// ReadOnlySocketCommand is the strict uplink WebSocket message allowlist for roleReadOnly.
// Every other command is dropped before the frame reaches the session engine.
func ReadOnlySocketCommand(command string) bool {
	switch command {
	case "client_hello", "ping", "subscribe", "unsubscribe":
		return true
	default:
		return false
	}
}

// readOnlyAllowedSocketEvents is the default-deny allowlist of core WebSocket event types
// forwarded unchanged to roleReadOnly clients. Event types that require scope, space-session,
// or private-card filtering are handled explicitly in the hub's readOnlySocketFrame; every unlisted
// event type (including custom third-party extension events and non-core manager broadcasts)
// is dropped by default.
var readOnlyAllowedSocketEvents = map[string]bool{
	// Transport / protocol
	"hello":            true,
	"client_hello_ack": true,
	"features_changed": true, // the features its hello had, never the placements owner
	"pong":             true,
	"error":            true,
	"hub_restarting":   true,

	// Shell bootstrap (Group A)
	"machines":   true,
	"managers":   true,
	"endpoints":  true,
	"navigation": true,
	"fleet":      true,
	"desktops":   true,

	// Core views (Group B)
	"directions":           true,
	"todos":                true,
	"inbox":                true,
	"agents":               true,
	"agents.prefs":         true,
	"agents.triage":        true,
	"mutes":                true,
	"pins":                 true,
	"interaction_resolved": true,
}

// ReadOnlySocketEvent reports whether a core event goes to a roleReadOnly socket unchanged.
func ReadOnlySocketEvent(event string) bool { return readOnlyAllowedSocketEvents[event] }

// readOnlyScopedSocketEvents declares events that reach a read-only socket only with the named scope.
var readOnlyScopedSocketEvents = map[string]string{
	"health_intake":   ReadOnlyScopeHealth,
	"health_items":    ReadOnlyScopeHealth,
	"health_strength": ReadOnlyScopeHealth,
}

// ReadOnlySocketEventAccess classifies an event for a read-only socket: allowed is true when it may be sent, and
// scoped is true when the event is scope-gated (a missing scope drops it). Unknown events fall through to the
// caller's event filtering.
func ReadOnlySocketEventAccess(event string, scopes []string) (allowed, scoped bool) {
	if readOnlyAllowedSocketEvents[event] {
		return true, false
	}
	scope, ok := readOnlyScopedSocketEvents[event]
	if !ok {
		return false, false
	}
	return slices.Contains(scopes, scope), true
}

// ScopedSocketCommand: scoped sockets can follow conversations and check connectivity.
func ScopedSocketCommand(command string) bool {
	switch command {
	case "subscribe", "unsubscribe", "ping":
		return true
	default:
		return false
	}
}

// ScopedSocketEvent recognizes frames supported by a scoped chat socket.
func ScopedSocketEvent(event string) bool {
	switch event {
	case "hello", "pong", "sessions", "items", "delta", "live":
		return true
	default:
		return false
	}
}
